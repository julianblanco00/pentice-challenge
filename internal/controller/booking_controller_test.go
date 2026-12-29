package controller_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	srv := httptest.NewServer(controller.NewRouter(
		controller.NewBookingController(bookings, log),
		controller.NewDeliveryController(deliveries, log),
		controller.NewDeviceController(service.NewDeviceService(deviceRepo, time.Now), log),
	))
	t.Cleanup(srv.Close)
	return srv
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
