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
	a, err := app.New(t.Context(), storage.NewMemoryPersister(), fastRetries, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(a.Handler)
	t.Cleanup(server.Close)
	go a.Deliveries.Run(t.Context())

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

	if anas.Delivery.Attempts < 3 {
		t.Errorf("ana: want >=3 attempts (2 acks lost), got %d", anas.Delivery.Attempts)
	}
	if bobs.Delivery.Attempts < 2 {
		t.Errorf("bob: want >=2 attempts (started offline), got %d", bobs.Delivery.Attempts)
	}
	assertInbox(t, "ana", ana, anas.Code)
	assertInbox(t, "bob", bob, bobs.Code)

	assertLookup(t, server.URL, anas, "a***@example.com", "ana@example.com")
	assertLookup(t, server.URL, bobs, "b***@example.com", "bob@example.com")
}

// A phone that was offline past the fast window gets its confirmation right after it re-registers.
func TestReconnectedPhoneIsDeliveredWithoutWaitingForSlowRetry(t *testing.T) {
	a, err := app.New(t.Context(), storage.NewMemoryPersister(), wakeRetries, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(a.Handler)
	t.Cleanup(server.Close)
	go a.Deliveries.Run(t.Context())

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
	if before.Delivery.Status != domain.DeliveryPending || before.Delivery.Attempts < 1 {
		t.Fatalf("before re-registering, want pending with >=1 failed attempt, got %+v", before.Delivery)
	}

	cara.dev.SetOnline(true)
	if err := device.Register(t.Context(), server.URL, "cara@example.com", cara.url); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := a.Bookings.FindByReservation(t.Context(), "R3")
		if err == nil && b.Delivery.Status == domain.DeliveryDelivered {
			assertInbox(t, "cara", cara, b.Code)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("R3 not delivered within 2s of re-registering: %+v", b.Delivery)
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
		Delivery      struct {
			Status      string  `json:"status"`
			DeliveredAt *string `json:"deliveredAt"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Delivery.Status != "delivered" || got.Delivery.DeliveredAt == nil {
		t.Errorf("%s: want delivered with deliveredAt, got %+v", b.Code, got.Delivery)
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
		if err == nil && b.Delivery.Status == domain.DeliveryDelivered {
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
