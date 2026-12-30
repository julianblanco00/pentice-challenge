package service_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

const (
	anaOldPhone = "+5491111111111"
	anaNewPhone = "+5492222222222"
	anaEmail    = "ana@example.com"
)

type providerSend struct {
	id, to, body, callback string
	ch                     domain.Channel
}

// fakeProvider records sends. It fails the first failFirst calls, rejects when reject is set,
// and can be slow.
type fakeProvider struct {
	mu        sync.Mutex
	sends     []providerSend
	failFirst int
	reject    bool
	delay     time.Duration
}

func (p *fakeProvider) Send(ctx context.Context, ch domain.Channel, to, body, callback string) (string, error) {
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return "", ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failFirst > 0 {
		p.failFirst--
		return "", errors.New("provider unavailable")
	}
	if p.reject {
		return "", fmt.Errorf("%w: invalid number", domain.ErrMessageRejected)
	}
	s := providerSend{id: fmt.Sprintf("%s_%d", ch, len(p.sends)+1), ch: ch, to: to, body: body, callback: callback}
	p.sends = append(p.sends, s)
	return s.id, nil
}

func (p *fakeProvider) Sends() []providerSend {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]providerSend(nil), p.sends...)
}

func (h harness) bookWith(t *testing.T, reservationID, phone, email string) domain.Booking {
	t.Helper()
	b, _, err := h.bookings.Create(t.Context(), service.CreateBookingInput{ReservationID: reservationID, Guest: ana, Phone: phone, Email: email})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (h harness) channel(t *testing.T, reservationID string, ch domain.Channel) domain.Delivery {
	t.Helper()
	b, err := h.repo.FindByReservation(t.Context(), reservationID)
	if err != nil {
		t.Fatal(err)
	}
	return *b.Delivery(ch)
}

// The provider delivers what it accepted, so resending would reach the guest twice.
func TestSMSAndEmailAreSentOnceAndNeverResent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.startWorker(t)
		b := h.bookWith(t, "R1", anaOldPhone, anaEmail)
		time.Sleep(time.Hour)
		synctest.Wait()

		sends := h.provider.Sends()
		if len(sends) != 2 {
			t.Fatalf("want one SMS and one email, got %+v", sends)
		}
		for _, s := range sends {
			if s.callback != "http://server/receipts/R1" || s.body != b.Message() {
				t.Fatalf("send: %+v", s)
			}
		}
		for _, ch := range []domain.Channel{domain.ChannelSMS, domain.ChannelEmail} {
			if d := h.channel(t, "R1", ch); d.Status != domain.DeliverySent || len(d.Messages) != 1 {
				t.Fatalf("%s: want sent with one message, got %+v", ch, d)
			}
		}
	})
}

func TestProviderOutageIsRetriedUntilAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.provider.failFirst = 3
		h.startWorker(t)
		h.bookWith(t, "R1", anaOldPhone, "")
		time.Sleep(time.Hour)
		synctest.Wait()

		if d := h.channel(t, "R1", domain.ChannelSMS); d.Status != domain.DeliverySent || d.Attempts != 4 || len(h.provider.Sends()) != 1 {
			t.Fatalf("want accepted on the 4th attempt and sent once, got %+v sends=%d", d, len(h.provider.Sends()))
		}
	})
}

func TestRejectedMessageFailsWithoutRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.provider.reject = true
		h.startWorker(t)
		h.bookWith(t, "R1", anaOldPhone, "")
		time.Sleep(time.Hour)
		synctest.Wait()

		if d := h.channel(t, "R1", domain.ChannelSMS); d.Status != domain.DeliveryFailed || d.Attempts != 1 {
			t.Fatalf("want failed after one attempt, got %+v", d)
		}
	})
}

func TestReceiptAcksOnlyItsChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, false)
		h.startWorker(t)
		h.bookWith(t, "R1", anaOldPhone, anaEmail)
		time.Sleep(time.Second)
		synctest.Wait()

		sms := h.provider.Sends()[0]
		if sms.ch != domain.ChannelSMS {
			sms = h.provider.Sends()[1]
		}
		if err := h.deliveries.Receipt(t.Context(), "R1", sms.id, true); err != nil {
			t.Fatal(err)
		}
		if d := h.channel(t, "R1", domain.ChannelSMS); d.Status != domain.DeliveryDelivered {
			t.Fatalf("sms: %+v", d)
		}
		if d := h.channel(t, "R1", domain.ChannelEmail); d.Status != domain.DeliverySent {
			t.Fatalf("email changed by the SMS receipt: %+v", d)
		}
		if d := h.channel(t, "R1", domain.ChannelApp); d.Status != domain.DeliveryPending {
			t.Fatalf("app changed by the SMS receipt: %+v", d)
		}
		if err := h.deliveries.Receipt(t.Context(), "R1", "sms_99", true); !errors.Is(err, domain.ErrUnknownMessage) {
			t.Fatalf("unknown message: want ErrUnknownMessage, got %v", err)
		}
	})
}

// The guest changes number after the provider accepted the SMS to the old one: that SMS can't
// be recalled, so the new number gets its own and only its receipt counts.
func TestNumberChangedWhileAwaitingTheReceiptGoesToTheNewNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.startWorker(t)
		h.bookWith(t, "R1", anaOldPhone, "")
		time.Sleep(time.Second)
		synctest.Wait()

		if _, err := h.bookings.ChangeContact(t.Context(), "R1", domain.ChannelSMS, anaNewPhone); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		sends := h.provider.Sends()
		if len(sends) != 2 || sends[0].to != anaOldPhone || sends[1].to != anaNewPhone {
			t.Fatalf("want one SMS to each number, old first: %+v", sends)
		}

		if err := h.deliveries.Receipt(t.Context(), "R1", sends[0].id, true); err != nil {
			t.Fatal(err)
		}
		if d := h.channel(t, "R1", domain.ChannelSMS); d.Status != domain.DeliverySent {
			t.Fatalf("the old number's receipt acked: %+v", d)
		}
		if err := h.deliveries.Receipt(t.Context(), "R1", sends[1].id, true); err != nil {
			t.Fatal(err)
		}
		if d := h.channel(t, "R1", domain.ChannelSMS); d.Status != domain.DeliveryDelivered || d.ContactVersion != 2 {
			t.Fatalf("the new number's receipt did not ack: %+v", d)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(h.provider.Sends()) != 2 {
			t.Fatalf("sent again after the ack: %+v", h.provider.Sends())
		}
		if _, err := h.bookings.ChangeContact(t.Context(), "R1", domain.ChannelSMS, anaOldPhone); !errors.Is(err, domain.ErrAlreadyAcknowledged) {
			t.Fatalf("change after the ack: want ErrAlreadyAcknowledged, got %v", err)
		}
	})
}

// While the provider call is in flight, its outcome is unknown: the change waits for it.
func TestNumberChangeDuringASendIsRefusedUntilItEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.provider.delay = time.Second
		h.startWorker(t)
		h.bookWith(t, "R1", anaOldPhone, "")
		time.Sleep(500 * time.Millisecond)

		if _, err := h.bookings.ChangeContact(t.Context(), "R1", domain.ChannelSMS, anaNewPhone); !errors.Is(err, domain.ErrSendInProgress) {
			t.Fatalf("during the send: want ErrSendInProgress, got %v", err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if _, err := h.bookings.ChangeContact(t.Context(), "R1", domain.ChannelSMS, anaNewPhone); err != nil {
			t.Fatalf("after the send: %v", err)
		}
		if _, err := h.bookings.ChangeContact(t.Context(), "R404", domain.ChannelSMS, anaNewPhone); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("unknown reservation: want ErrNotFound, got %v", err)
		}
	})
}

func TestAddingAContactLaterStartsItsChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
		h.startWorker(t)
		h.bookWith(t, "R1", "", "")
		if _, err := h.bookings.ChangeContact(t.Context(), "R1", domain.ChannelEmail, anaEmail); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if sends := h.provider.Sends(); len(sends) != 1 || sends[0].ch != domain.ChannelEmail || sends[0].to != anaEmail {
			t.Fatalf("sends: %+v", sends)
		}
	})
}
