package controller_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"pentice-booking/internal/controller"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	return newServerWith(t, controller.NewMissLimiter(100, time.Minute, time.Now))
}

func newServerWith(t *testing.T, misses *controller.MissLimiter) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(newHandler(t, misses))
	t.Cleanup(srv.Close)
	return srv
}

func newHandler(t *testing.T, misses *controller.MissLimiter) http.Handler {
	t.Helper()
	repo, err := repository.OpenBookingRepository(t.Context(), storage.NewMemoryPersister())
	if err != nil {
		t.Fatal(err)
	}
	deviceRepo, err := repository.OpenDeviceRepository(t.Context(), storage.NewMemoryPersister())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	deliveries := service.NewDeliveryService(repo, deviceRepo, nil, service.DeliveryConfig{}, log, time.Now)
	bookings := service.NewBookingService(repo, func() (string, error) { return "a2b34", nil }, time.Now, nil)
	return controller.NewRouter(
		controller.NewBookingController(bookings, misses, log),
		controller.NewDeliveryController(deliveries, log),
		controller.NewDeviceController(service.NewDeviceService(deviceRepo, nil, log, time.Now), log),
	)
}

func post(t *testing.T, srv *httptest.Server, body string) (int, string) {
	t.Helper()
	return postTo(t, srv, "/bookings", body)
}

func postTo(t *testing.T, srv *httptest.Server, path, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestCreateBooking(t *testing.T) {
	srv := newServer(t)
	body := `{"reservationId":"R123","guest":"ana@example.com"}`

	status, resp := post(t, srv, body)
	if status != http.StatusCreated {
		t.Fatalf("status %d, body %s", status, resp)
	}
	if strings.Contains(resp, "a2b34") {
		t.Fatalf("POST response leaked the confirmation code: %s", resp)
	}
	if status, _ := post(t, srv, body); status != http.StatusOK {
		t.Fatalf("repeat POST: want 200, got %d", status)
	}
}

func TestRepeatedCreateReportsTheCurrentDeliveryStatus(t *testing.T) {
	srv := newServer(t)
	body := `{"reservationId":"R1","guest":"ana@example.com"}`
	if _, resp := post(t, srv, body); !strings.Contains(resp, `"status":"pending"`) {
		t.Fatalf("new booking: want pending, got %s", resp)
	}
	if status, resp := postTo(t, srv, "/deliveries/a2b34/ack", ""); status != http.StatusOK {
		t.Fatalf("ack: status %d, body %s", status, resp)
	}
	if _, resp := post(t, srv, body); !strings.Contains(resp, `"status":"delivered"`) {
		t.Fatalf("repeat after delivery: want delivered, got %s", resp)
	}
}

func TestCreateBookingWithSameReservationForAnotherGuestConflicts(t *testing.T) {
	srv := newServer(t)
	if status, resp := post(t, srv, `{"reservationId":"R1","guest":"ana@example.com"}`); status != http.StatusCreated {
		t.Fatalf("first POST: status %d, body %s", status, resp)
	}
	if status, resp := post(t, srv, `{"reservationId":"R1","guest":"bob@example.com"}`); status != http.StatusConflict {
		t.Fatalf("other guest: want 409, got %d (%s)", status, resp)
	}
	if status, resp := post(t, srv, `{"reservationId":"R1","guest":" ANA@example.com "}`); status != http.StatusOK {
		t.Fatalf("same guest written differently: want 200, got %d (%s)", status, resp)
	}
}

func TestCreateBookingRejectsBadInput(t *testing.T) {
	srv := newServer(t)
	for _, body := range []string{
		`not json`,
		`{"guest":"ana@example.com"}`,
		`{"reservationId":"   ","guest":"ana@example.com"}`,
		`{"reservationId":"R1"}`,
		`{"reservationId":"` + strings.Repeat("x", 65) + `","guest":"ana@example.com"}`,
	} {
		if status, resp := post(t, srv, body); status != http.StatusBadRequest {
			t.Fatalf("body %q: want 400, got %d (%s)", body, status, resp)
		}
	}
}

func TestAckDelivery(t *testing.T) {
	srv := newServer(t)
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	for _, c := range []struct {
		path string
		want int
	}{
		{"/deliveries/a2b34/ack", http.StatusOK},
		{"/deliveries/a2b34/ack", http.StatusOK}, // repeated ack
		{"/deliveries/A2B34/ack", http.StatusOK}, // case-insensitive
		{"/deliveries/zzzzz/ack", http.StatusNotFound},
		{"/deliveries/bad!/ack", http.StatusBadRequest},
	} {
		if status, resp := postTo(t, srv, c.path, ""); status != c.want {
			t.Fatalf("%s: want %d, got %d (%s)", c.path, c.want, status, resp)
		}
	}
}

func TestRegisterDevice(t *testing.T) {
	srv := newServer(t)
	for body, want := range map[string]int{
		`{"guest":"ana@example.com","endpoint":"http://localhost:4000/notifications"}`: http.StatusOK,
		`{"guest":"ana@example.com","endpoint":"https://phone.example/push"}`:          http.StatusOK,
		`{"guest":"","endpoint":"http://localhost:4000/notifications"}`:                http.StatusBadRequest,
		`{"guest":"ana@example.com","endpoint":"ftp://localhost/x"}`:                   http.StatusBadRequest,
		`{"guest":"ana@example.com","endpoint":"not a url"}`:                           http.StatusBadRequest,
		`{"guest":"ana@example.com"}`:                                                  http.StatusBadRequest,
	} {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/devices", strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: want %d, got %d", body, want, resp.StatusCode)
		}
	}
}

func get(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func decodeMap(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return m
}

func keys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func TestGetBookingReturnsPublicFieldsOnly(t *testing.T) {
	srv := newServer(t)
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	status, body := get(t, srv, "/a2b34")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	m := decodeMap(t, body)
	if got, want := keys(m), []string{"confirmationCode", "createdAt", "delivery", "guest", "reservationId"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	if m["confirmationCode"] != "a2b34" || m["reservationId"] != "R123" {
		t.Fatalf("unexpected identity fields: %s", body)
	}
	if g, _ := m["guest"].(string); g == "" || g == "ana@example.com" {
		t.Fatalf("guest not masked: %q", g)
	}
	for _, leak := range []string{"ana@example.com", "attempts", "nextAttemptAt", "lastError"} {
		if strings.Contains(body, leak) {
			t.Fatalf("body leaks %q: %s", leak, body)
		}
	}
}

func TestGetBookingDeliveryState(t *testing.T) {
	srv := newServer(t)
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	_, body := get(t, srv, "/a2b34")
	d := decodeMap(t, body)["delivery"].(map[string]any)
	if d["status"] != "pending" {
		t.Fatalf("want pending, got %v", d["status"])
	}
	if _, ok := d["deliveredAt"]; ok {
		t.Fatalf("deliveredAt present while pending: %s", body)
	}

	postTo(t, srv, "/deliveries/a2b34/ack", "")

	_, body = get(t, srv, "/a2b34")
	d = decodeMap(t, body)["delivery"].(map[string]any)
	if d["status"] != "delivered" {
		t.Fatalf("want delivered, got %v", d["status"])
	}
	if at, _ := d["deliveredAt"].(string); at == "" {
		t.Fatalf("deliveredAt missing after ack: %s", body)
	}
	if got := keys(d); !slices.Equal(got, []string{"deliveredAt", "status"}) {
		t.Fatalf("delivery keys %v", got)
	}
}

func TestGetBookingNormalizesCode(t *testing.T) {
	srv := newServer(t)
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	for _, path := range []string{"/A2B34", "/%20a2b34%20"} {
		if status, body := get(t, srv, path); status != http.StatusOK {
			t.Fatalf("%s: want 200, got %d (%s)", path, status, body)
		}
	}
}

func TestGetBookingRejectsMalformedCode(t *testing.T) {
	srv := newServer(t)
	for _, path := range []string{"/bad!!", "/abc", "/a2b345"} {
		status, body := get(t, srv, path)
		if status != http.StatusBadRequest || body != "{\"error\":\"invalid confirmation code\"}\n" {
			t.Fatalf("%s: got %d %q", path, status, body)
		}
	}
}

func TestGetBookingUnknownCode(t *testing.T) {
	srv := newServer(t)
	status, body := get(t, srv, "/zzzzz")
	if status != http.StatusNotFound || body != "{\"error\":\"unknown confirmation code\"}\n" {
		t.Fatalf("got %d %q", status, body)
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func TestGetBookingBlocksAClientAfterTooManyUnknownCodes(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	srv := newServerWith(t, controller.NewMissLimiter(3, time.Minute, clock.Now))
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	for range 3 {
		if status, body := get(t, srv, "/zzzzz"); status != http.StatusNotFound {
			t.Fatalf("miss within limit: want 404, got %d (%s)", status, body)
		}
	}
	for _, path := range []string{"/zzzzz", "/a2b34"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "60" {
			t.Fatalf("%s while blocked: got %d, Retry-After %q", path, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}

	clock.Advance(time.Minute)
	if status, body := get(t, srv, "/a2b34"); status != http.StatusOK {
		t.Fatalf("after the window: want 200, got %d (%s)", status, body)
	}
}

func TestGetBookingDoesNotCountKnownOrMalformedCodes(t *testing.T) {
	srv := newServerWith(t, controller.NewMissLimiter(1, time.Minute, time.Now))
	post(t, srv, `{"reservationId":"R123","guest":"ana@example.com"}`)

	for range 5 {
		get(t, srv, "/a2b34")
		get(t, srv, "/bad!!")
	}
	if status, body := get(t, srv, "/zzzzz"); status != http.StatusNotFound {
		t.Fatalf("first miss: want 404, got %d (%s)", status, body)
	}
	if status, _ := get(t, srv, "/zzzzz"); status != http.StatusTooManyRequests {
		t.Fatalf("second miss: want 429, got %d", status)
	}
}

func TestGetBookingCountsAnIPv6NetworkAsOneClient(t *testing.T) {
	h := newHandler(t, controller.NewMissLimiter(2, time.Minute, time.Now))
	lookup := func(remoteAddr string) int {
		req := httptest.NewRequest(http.MethodGet, "/zzzzz", nil)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	lookup("[2001:db8:1:2::1]:1000")
	lookup("[2001:db8:1:2::2]:1000")
	if got := lookup("[2001:db8:1:2:ffff::3]:1000"); got != http.StatusTooManyRequests {
		t.Fatalf("third address in the same /64: want 429, got %d", got)
	}
	if got := lookup("[2001:db8:1:3::1]:1000"); got != http.StatusNotFound {
		t.Fatalf("another /64: want 404, got %d", got)
	}
	if got := lookup("192.0.2.1:1000"); got != http.StatusNotFound {
		t.Fatalf("IPv4 client: want 404, got %d", got)
	}
}
