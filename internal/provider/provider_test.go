package provider_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
	"pentice-booking/internal/provider"
)

var secret = []byte("test-secret")

// receipts plays the booking server's receipt endpoint; it refuses the first failFirst calls.
type receipts struct {
	mu        sync.Mutex
	got       []notifier.Receipt
	calls     int
	failFirst int
}

func (rs *receipts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.calls++
	if !notifier.VerifySignature(secret, body, r.Header.Get(notifier.SignatureHeader)) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	if rs.calls <= rs.failFirst {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	var rc notifier.Receipt
	_ = json.Unmarshal(body, &rc)
	rs.got = append(rs.got, rc)
}

func (rs *receipts) wait(t *testing.T, n int) []notifier.Receipt {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		rs.mu.Lock()
		got := append([]notifier.Receipt(nil), rs.got...)
		rs.mu.Unlock()
		if len(got) >= n {
			return got
		}
	}
	t.Fatalf("want %d receipts", n)
	return nil
}

func start(t *testing.T, rs *receipts) (*provider.Provider, *notifier.ProviderClient, string) {
	t.Helper()
	p := provider.New(secret, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(p.Handler())
	cb := httptest.NewServer(rs)
	t.Cleanup(func() {
		srv.Close()
		p.Close()
		cb.Close()
	})
	return p, notifier.NewProviderClient(srv.URL), cb.URL
}

func TestAcceptedMessageIsDeliveredAndReportedSigned(t *testing.T) {
	rs := &receipts{failFirst: 1} // the first receipt is refused, so the provider must retry it
	p, client, cb := start(t, rs)
	id, err := client.Send(t.Context(), domain.ChannelSMS, "+5491111111111", "code abc12", cb)
	if err != nil {
		t.Fatal(err)
	}
	got := rs.wait(t, 1)
	if got[0] != (notifier.Receipt{ID: id, Status: notifier.ReceiptDelivered}) {
		t.Fatalf("receipt: %+v", got[0])
	}
	if inbox := p.Inbox(domain.ChannelSMS, "+5491111111111"); len(inbox) != 1 || inbox[0].Body != "code abc12" {
		t.Fatalf("inbox: %+v", inbox)
	}
}

func TestUnreachableRecipientGetsTheMessageWhenBackAndNotBefore(t *testing.T) {
	rs := &receipts{}
	p, client, cb := start(t, rs)
	p.SetState(domain.ChannelEmail, "ana@example.com", provider.Unreachable)
	if _, err := client.Send(t.Context(), domain.ChannelEmail, "ana@example.com", "code abc12", cb); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if len(p.Inbox(domain.ChannelEmail, "ana@example.com")) != 0 {
		t.Fatal("delivered while unreachable")
	}
	p.SetState(domain.ChannelEmail, "ana@example.com", provider.Reachable)
	if got := rs.wait(t, 1); got[0].Status != notifier.ReceiptDelivered || len(p.Inbox(domain.ChannelEmail, "ana@example.com")) != 1 {
		t.Fatalf("receipt %+v", got)
	}
}

func TestInvalidRecipientIsReportedUndelivered(t *testing.T) {
	rs := &receipts{}
	p, client, cb := start(t, rs)
	p.SetState(domain.ChannelSMS, "+5490000000000", provider.Invalid)
	if _, err := client.Send(t.Context(), domain.ChannelSMS, "+5490000000000", "code abc12", cb); err != nil {
		t.Fatal(err)
	}
	if got := rs.wait(t, 1); got[0].Status != notifier.ReceiptUndelivered || len(p.Inbox(domain.ChannelSMS, "+5490000000000")) != 0 {
		t.Fatalf("receipt %+v", got)
	}
}

func TestMalformedMessageIsRejectedForGood(t *testing.T) {
	_, client, cb := start(t, &receipts{})
	if _, err := client.Send(t.Context(), domain.ChannelApp, "x", "code", cb); !errors.Is(err, domain.ErrMessageRejected) {
		t.Fatalf("want ErrMessageRejected, got %v", err)
	}
}

func TestSignatureVerification(t *testing.T) {
	body := []byte(`{"id":"sms_1","status":"delivered"}`)
	sig := notifier.Sign(secret, body)
	if !notifier.VerifySignature(secret, body, sig) {
		t.Fatal("valid signature refused")
	}
	for name, ok := range map[string]bool{
		"other body":   notifier.VerifySignature(secret, []byte(`{"id":"sms_2","status":"delivered"}`), sig),
		"other secret": notifier.VerifySignature([]byte("x"), body, sig),
		"not hex":      notifier.VerifySignature(secret, body, "zz"),
		"empty":        notifier.VerifySignature(secret, body, ""),
	} {
		if ok {
			t.Errorf("%s: accepted", name)
		}
	}
}
