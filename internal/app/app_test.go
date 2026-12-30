package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pentice-booking/internal/app"
	"pentice-booking/internal/device"
	"pentice-booking/internal/domain"
	"pentice-booking/internal/provider"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

var fastRetries = service.DeliveryConfig{
	PollInterval: 10 * time.Millisecond,
	SendTimeout:  200 * time.Millisecond,
	BaseBackoff:  20 * time.Millisecond,
	MaxBackoff:   100 * time.Millisecond,
	Concurrency:  4,
}

// wakeRetries keeps the fast phase short and the slow phase minutes long, so only a re-registration can deliver quickly.
var wakeRetries = service.DeliveryConfig{
	PollInterval:   10 * time.Millisecond,
	SendTimeout:    200 * time.Millisecond,
	BaseBackoff:    20 * time.Millisecond,
	MaxBackoff:     20 * time.Millisecond,
	FastWindow:     300 * time.Millisecond,
	SlowMaxBackoff: time.Minute,
	Concurrency:    4,
}

var secret = []byte("test-secret")

// startSystem runs the booking server, its delivery worker and the simulated SMS/email provider.
func startSystem(t *testing.T, cfg service.DeliveryConfig) (*app.App, *httptest.Server, *provider.Provider) {
	t.Helper()
	prov := provider.New(secret, slog.New(slog.DiscardHandler))
	provSrv := httptest.NewServer(prov.Handler())
	var handler http.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	cfg.ReceiptURL = server.URL + "/receipts"
	a, err := app.New(t.Context(), storage.NewMemoryPersister(), cfg, app.Providers{URL: provSrv.URL, Secret: secret}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	handler = a.Handler
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Deliveries.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		provSrv.Close()
		prov.Close()
		server.Close()
	})
	return a, server, prov
}

type phone struct {
	dev   *device.Device
	inbox *device.Inbox
	url   string
}

func startPhone(t *testing.T, serverURL string, dropAck func() bool) phone {
	t.Helper()
	inbox, err := device.OpenInbox(t.Context(), storage.NewMemoryPersister())
	if err != nil {
		t.Fatal(err)
	}
	ack := device.HTTPAcker(serverURL)
	if dropAck != nil {
		real := ack
		ack = func(ctx context.Context, code string) error {
			if dropAck() {
				return errors.New("ack lost (simulated)")
			}
			return real(ctx, code)
		}
	}
	dev := device.New(inbox, ack, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(dev.Handler())
	t.Cleanup(func() {
		srv.Close()
		dev.Close()
	})
	return phone{dev: dev, inbox: inbox, url: srv.URL + "/notifications"}
}

// dropFirst loses the first n acks.
func dropFirst(n int32) func() bool {
	var calls atomic.Int32
	return func() bool { return calls.Add(1) <= n }
}

// The guest must see exactly one notification even though the server sends several times.
func TestGuestSeesOneNotificationDespiteRetries(t *testing.T) {
	a, server, _ := startSystem(t, fastRetries)

	ana := startPhone(t, server.URL, dropFirst(2))
	bob := startPhone(t, server.URL, nil)
	bob.dev.SetOnline(false)
	for guest, p := range map[string]phone{"ana@example.com": ana, "bob@example.com": bob} {
		if err := device.Register(t.Context(), server.URL, guest, p.url); err != nil {
			t.Fatal(err)
		}
	}

	for _, body := range []string{
		`{"reservationId":"R1","guest":"ana@example.com"}`,
		`{"reservationId":"R2","guest":"bob@example.com"}`,
	} {
		resp, err := http.Post(server.URL+"/bookings", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	time.Sleep(300 * time.Millisecond) // bob misses a few attempts while offline
	bob.dev.SetOnline(true)

	anas := waitDelivered(t, a, "R1")
	bobs := waitDelivered(t, a, "R2")

	if anas.Deliveries.App.Attempts < 3 {
		t.Errorf("ana: want >=3 attempts (2 acks lost), got %d", anas.Deliveries.App.Attempts)
	}
	if bobs.Deliveries.App.Attempts < 2 {
		t.Errorf("bob: want >=2 attempts (started offline), got %d", bobs.Deliveries.App.Attempts)
	}
	assertInbox(t, "ana", ana, anas.Code)
	assertInbox(t, "bob", bob, bobs.Code)

	assertLookup(t, server.URL, anas, "a***@example.com", "ana@example.com")
	assertLookup(t, server.URL, bobs, "b***@example.com", "bob@example.com")
}

// A phone that was offline past the fast window gets its confirmation right after it re-registers.
func TestReconnectedPhoneIsDeliveredWithoutWaitingForSlowRetry(t *testing.T) {
	a, server, _ := startSystem(t, wakeRetries)

	cara := startPhone(t, server.URL, nil)
	if err := device.Register(t.Context(), server.URL, "cara@example.com", cara.url); err != nil {
		t.Fatal(err)
	}
	cara.dev.SetOnline(false)

	resp, err := http.Post(server.URL+"/bookings", "application/json", strings.NewReader(`{"reservationId":"R3","guest":"cara@example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	time.Sleep(time.Second) // past FastWindow, next retry is minutes away

	before, err := a.Bookings.FindByReservation(t.Context(), "R3")
	if err != nil {
		t.Fatal(err)
	}
	if before.Deliveries.App.Status != domain.DeliveryPending || before.Deliveries.App.Attempts < 1 {
		t.Fatalf("before re-registering, want pending with >=1 failed attempt, got %+v", before.Deliveries.App)
	}

	cara.dev.SetOnline(true)
	if err := device.Register(t.Context(), server.URL, "cara@example.com", cara.url); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := a.Bookings.FindByReservation(t.Context(), "R3")
		if err == nil && b.Deliveries.App.Status == domain.DeliveryDelivered {
			assertInbox(t, "cara", cara, b.Code)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("R3 not delivered within 2s of re-registering: %+v", b.Deliveries.App)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertLookup(t *testing.T, baseURL string, b domain.Booking, wantGuest, rawEmail string) {
	t.Helper()
	resp, err := http.Get(baseURL + "/" + b.Code)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: want 200, got %d", b.Code, resp.StatusCode)
	}
	var got struct {
		ReservationID string `json:"reservationId"`
		Guest         string `json:"guest"`
		Deliveries    map[string]struct {
			Status      string  `json:"status"`
			DeliveredAt *string `json:"deliveredAt"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if d := got.Deliveries["app"]; d.Status != "delivered" || d.DeliveredAt == nil {
		t.Errorf("%s: want delivered with deliveredAt, got %+v", b.Code, got.Deliveries)
	}
	if got.ReservationID != b.ReservationID {
		t.Errorf("reservationId: want %s, got %s", b.ReservationID, got.ReservationID)
	}
	if got.Guest != wantGuest {
		t.Errorf("guest: want %s, got %s", wantGuest, got.Guest)
	}
	if strings.Contains(string(raw), rawEmail) {
		t.Errorf("body leaks raw email: %s", raw)
	}
}

func waitDelivered(t *testing.T, a *app.App, reservationID string) domain.Booking {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := a.Bookings.FindByReservation(t.Context(), reservationID)
		if err == nil && b.Deliveries.App.Status == domain.DeliveryDelivered {
			return b
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was never delivered", reservationID)
	return domain.Booking{}
}

func assertInbox(t *testing.T, name string, p phone, wantCode string) {
	t.Helper()
	list := p.inbox.List()
	if len(list) != 1 || list[0].Confirmation.Code != wantCode {
		t.Fatalf("%s's inbox: want exactly 1 notification with %s, got %+v", name, wantCode, list)
	}
}

func waitChannel(t *testing.T, a *app.App, reservationID string, ch domain.Channel, want domain.DeliveryStatus) domain.Booking {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if b, err := a.Bookings.FindByReservation(t.Context(), reservationID); err == nil && b.Delivery(ch).Status == want {
			return b
		}
	}
	b, _ := a.Bookings.FindByReservation(t.Context(), reservationID)
	t.Fatalf("%s %s: want %s, got %+v", reservationID, ch, want, *b.Delivery(ch))
	return domain.Booking{}
}

func request(t *testing.T, method, url, body string) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Ana's old phone is off, so the carrier holds the SMS. She changes number: the new phone gets
// its own SMS, and only its receipt is the ack. When the old phone comes back the held SMS still
// arrives (no provider can recall it), but its receipt changes nothing and nothing is resent.
func TestChangedNumberGetsTheSMSAndOnlyItsReceiptCounts(t *testing.T) {
	a, server, prov := startSystem(t, fastRetries)
	const oldPhone, newPhone, email = "+5491111111111", "+5492222222222", "ana@example.com"
	prov.SetState(domain.ChannelSMS, oldPhone, provider.Unreachable)

	if s := request(t, http.MethodPost, server.URL+"/bookings", `{"reservationId":"R1","guest":"ana","phone":"`+oldPhone+`","email":"`+email+`"}`); s != http.StatusCreated {
		t.Fatalf("create: %d", s)
	}
	waitChannel(t, a, "R1", domain.ChannelEmail, domain.DeliveryDelivered)
	waitChannel(t, a, "R1", domain.ChannelSMS, domain.DeliverySent) // held by the carrier

	if s := request(t, http.MethodPut, server.URL+"/bookings/R1/contact", `{"phone":"+54 9 2222 222222"}`); s != http.StatusOK {
		t.Fatalf("change number: %d", s)
	}
	b := waitChannel(t, a, "R1", domain.ChannelSMS, domain.DeliveryDelivered)
	if d := b.Delivery(domain.ChannelSMS); d.ContactVersion != 2 || d.Address != newPhone {
		t.Fatalf("acked by the wrong number: %+v", d)
	}

	prov.SetState(domain.ChannelSMS, oldPhone, provider.Reachable)
	time.Sleep(500 * time.Millisecond) // the old SMS arrives and its receipt is posted
	b, _ = a.Bookings.FindByReservation(t.Context(), "R1")
	sms := b.Delivery(domain.ChannelSMS)
	if len(sms.Messages) != 2 || sms.Messages[0].Status != domain.MessageDelivered || sms.Status != domain.DeliveryDelivered || sms.ContactVersion != 2 {
		t.Fatalf("old receipt: want recorded on the old message and nothing else changed, got %+v", sms)
	}
	for to, ch := range map[string]domain.Channel{newPhone: domain.ChannelSMS, email: domain.ChannelEmail, oldPhone: domain.ChannelSMS} {
		if inbox := prov.Inbox(ch, to); len(inbox) != 1 || !strings.Contains(inbox[0].Body, b.Code) {
			t.Fatalf("%s %s: want exactly one message with the code, got %+v", ch, to, inbox)
		}
	}
	if s := request(t, http.MethodPut, server.URL+"/bookings/R1/contact", `{"phone":"`+oldPhone+`"}`); s != http.StatusConflict {
		t.Fatalf("change after the ack: want 409, got %d", s)
	}
}

func TestUndeliverableNumberFailsWithoutResending(t *testing.T) {
	a, server, prov := startSystem(t, fastRetries)
	prov.SetState(domain.ChannelSMS, "+5490000000000", provider.Invalid)
	request(t, http.MethodPost, server.URL+"/bookings", `{"reservationId":"R1","guest":"ana","phone":"+5490000000000"}`)
	waitChannel(t, a, "R1", domain.ChannelSMS, domain.DeliveryFailed)
	time.Sleep(300 * time.Millisecond)
	if b, _ := a.Bookings.FindByReservation(t.Context(), "R1"); b.Deliveries.SMS.Attempts != 1 {
		t.Fatalf("resent after failure: %+v", b.Deliveries.SMS)
	}
	// The guest fixes the number, and the SMS goes out again to it.
	if s := request(t, http.MethodPut, server.URL+"/bookings/R1/contact", `{"phone":"+5493333333333"}`); s != http.StatusOK {
		t.Fatalf("change number: %d", s)
	}
	waitChannel(t, a, "R1", domain.ChannelSMS, domain.DeliveryDelivered)
}
