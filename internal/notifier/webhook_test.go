package notifier_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
)

func TestWebhook(t *testing.T) {
	var got domain.Confirmation
	var key string
	status := http.StatusAccepted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	c := domain.Confirmation{Code: "a2b34", ReservationID: "R123", Guest: "ana@example.com"}
	if err := notifier.NewWebhook().Notify(t.Context(), srv.URL, c); err != nil {
		t.Fatal(err)
	}
	if got != c || key != "a2b34" {
		t.Fatalf("got %+v key=%q", got, key)
	}

	status = http.StatusServiceUnavailable
	if err := notifier.NewWebhook().Notify(t.Context(), srv.URL, c); err == nil {
		t.Fatal("want error on 503")
	}
}

func TestWebhookUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if err := notifier.NewWebhook().Notify(t.Context(), url, domain.Confirmation{}); err == nil {
		t.Fatal("want error when device is offline")
	}
}
