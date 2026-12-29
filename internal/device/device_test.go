package device_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"pentice-booking/internal/device"
	"pentice-booking/internal/notifier"
	"pentice-booking/internal/storage"
)

type ackRecorder struct {
	mu    sync.Mutex
	codes []string
}

func (a *ackRecorder) ack(_ context.Context, code string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.codes = append(a.codes, code)
	return nil
}

func newDevice(t *testing.T) (*device.Device, *httptest.Server, *ackRecorder) {
	t.Helper()
	acks := &ackRecorder{}
	dev := device.New(openInbox(t, storage.NewMemoryPersister()), acks.ack, nil, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(dev.Handler())
	t.Cleanup(srv.Close)
	return dev, srv, acks
}

func TestRepeatedSendsShowOnceAndAckEveryTime(t *testing.T) {
	dev, srv, acks := newDevice(t)
	push := notifier.NewWebhook()
	for range 3 {
		if err := push.Notify(t.Context(), srv.URL+"/notifications", confirmation); err != nil {
			t.Fatal(err)
		}
	}
	dev.Close()

	resp, err := http.Get(srv.URL + "/inbox")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var inbox []device.Notification
	if err := json.NewDecoder(resp.Body).Decode(&inbox); err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 {
		t.Fatalf("guest has %d notifications, want 1", len(inbox))
	}
	if len(acks.codes) != 3 {
		t.Fatalf("want an ack per arrival (3), got %d", len(acks.codes))
	}
}

func TestOfflineDeviceIsUnreachable(t *testing.T) {
	dev, srv, acks := newDevice(t)
	dev.SetOnline(false)
	if err := notifier.NewWebhook().Notify(t.Context(), srv.URL+"/notifications", confirmation); err == nil {
		t.Fatal("want error while offline")
	}
	dev.Close()
	if len(acks.codes) != 0 {
		t.Fatal("offline device acked")
	}
}

func TestRejectsInvalidPayload(t *testing.T) {
	_, srv, _ := newDevice(t)
	resp, err := http.Post(srv.URL+"/notifications", "application/json", strings.NewReader(`{"confirmationCode":"!!"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", resp.StatusCode)
	}
}
