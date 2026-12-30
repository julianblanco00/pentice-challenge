package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pentice-booking/internal/domain"
)

func TestDeliveryExpedite(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	tests := []struct {
		name string
		d    domain.Delivery
		want bool
	}{
		{"pending with future schedule is brought forward", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: future}, true},
		{"pending already due is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past}, false},
		{"pending scheduled exactly now is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: now}, false},
		{"leased with past schedule is stamped so the sender retries", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past, LeaseUntil: future}, true},
		{"leased with future schedule is brought forward", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: future, LeaseUntil: future}, true},
		{"expired lease with past schedule is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past, LeaseUntil: past}, false},
		{"delivered is left alone", domain.Delivery{Status: domain.DeliveryDelivered, NextAttemptAt: future}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.d
			got := tt.d.Expedite(now)
			if got != tt.want {
				t.Fatalf("Expedite = %v, want %v", got, tt.want)
			}
			if got && !tt.d.NextAttemptAt.Equal(now) {
				t.Fatalf("NextAttemptAt = %v, want now", tt.d.NextAttemptAt)
			}
			if !got && !reflect.DeepEqual(tt.d, before) {
				t.Fatalf("changed without reporting: %+v", tt.d)
			}
			if tt.d.LeaseUntil != before.LeaseUntil {
				t.Fatal("lease was touched")
			}
		})
	}
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func sentTo(address, providerID string) domain.Delivery {
	d := domain.Delivery{Status: domain.DeliveryPending, Address: address, ContactVersion: 1}
	d.MarkSent(providerID, 1, address, t0)
	return d
}

func TestMarkSentRecordsTheMessageAndStopsRetries(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	if d.Status != domain.DeliverySent || d.Due(t0.Add(time.Hour)) {
		t.Fatalf("want sent and never due again, got %+v", d)
	}
	if len(d.Messages) != 1 || d.Messages[0] != (domain.SentMessage{ProviderID: "SM1", ContactVersion: 1, Address: "+5491111111111", Status: domain.MessageAccepted, AcceptedAt: t0}) {
		t.Fatalf("messages: %+v", d.Messages)
	}
}

func TestChangeAddress(t *testing.T) {
	inFlight := domain.Delivery{Status: domain.DeliveryPending, Address: "+5491111111111", ContactVersion: 1, LeaseUntil: t0.Add(time.Second)}
	delivered := sentTo("+5491111111111", "SM1")
	delivered.Receipt("SM1", true, t0)
	failed := sentTo("+5491111111111", "SM1")
	failed.Receipt("SM1", false, t0)
	tests := []struct {
		name        string
		d           domain.Delivery
		wantErr     error
		wantChanged bool
		wantVersion int
	}{
		{"sent, awaiting receipt", sentTo("+5491111111111", "SM1"), nil, true, 2},
		{"failed", failed, nil, true, 2},
		{"pending between retries", domain.Delivery{Status: domain.DeliveryPending, Address: "+5491111111111", ContactVersion: 1, NextAttemptAt: t0.Add(time.Minute)}, nil, true, 2},
		{"not used yet", domain.Delivery{}, nil, true, 1},
		{"same address", sentTo("+5492222222222", "SM1"), nil, false, 1},
		{"send in flight", inFlight, domain.ErrSendInProgress, false, 1},
		{"delivered", delivered, domain.ErrAlreadyAcknowledged, false, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.d
			changed, err := d.ChangeAddress("+5492222222222", t0)
			if !errors.Is(err, tt.wantErr) || changed != tt.wantChanged || d.ContactVersion != tt.wantVersion {
				t.Fatalf("changed=%v err=%v version=%d", changed, err, d.ContactVersion)
			}
			if changed && (d.Address != "+5492222222222" || !d.Due(t0) || d.Status != domain.DeliveryPending) {
				t.Fatalf("want pending to the new address and due now, got %+v", d)
			}
		})
	}
}

// The provider can't recall a message it accepted, so a receipt for the old contact must not count.
func TestReceiptForTheOldContactIsRecordedButIsNotTheAck(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	if _, err := d.ChangeAddress("+5492222222222", t0); err != nil {
		t.Fatal(err)
	}
	d.MarkSent("SM2", 2, "+5492222222222", t0)

	if acked, _, err := d.Receipt("SM1", true, t0); err != nil || acked || d.Status != domain.DeliverySent {
		t.Fatalf("old receipt: acked=%v err=%v status=%s", acked, err, d.Status)
	}
	if d.Messages[0].Status != domain.MessageDelivered {
		t.Fatalf("old message status not recorded: %+v", d.Messages[0])
	}
	if acked, _, err := d.Receipt("SM2", true, t0); err != nil || !acked || d.Status != domain.DeliveryDelivered || d.DeliveredAt == nil {
		t.Fatalf("current receipt: acked=%v err=%v %+v", acked, err, d)
	}
	if acked, _, err := d.Receipt("SM2", true, t0); err != nil || acked {
		t.Fatalf("repeated receipt: acked=%v err=%v", acked, err)
	}
	if _, _, err := d.Receipt("SM9", true, t0); !errors.Is(err, domain.ErrUnknownMessage) {
		t.Fatalf("unknown message: want ErrUnknownMessage, got %v", err)
	}
}

func TestMessageAcceptedForAnOldVersionIsOnlyRecorded(t *testing.T) {
	d := domain.Delivery{Status: domain.DeliveryPending, Address: "+5492222222222", ContactVersion: 2}
	d.MarkSent("SM1", 1, "+5491111111111", t0)
	if d.Status != domain.DeliveryPending || len(d.Messages) != 1 || d.Messages[0].ContactVersion != 1 {
		t.Fatalf("want still pending for v2 with the v1 message recorded, got %+v", d)
	}
	if acked, _, _ := d.Receipt("SM1", true, t0); acked {
		t.Fatal("receipt for the old version acked")
	}
}

func TestFailedReceiptFailsTheDeliveryWithoutResending(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	if _, _, err := d.Receipt("SM1", false, t0); err != nil {
		t.Fatal(err)
	}
	if d.Status != domain.DeliveryFailed || d.Due(t0.Add(time.Hour)) {
		t.Fatalf("want failed and never due, got %+v", d)
	}
}

// Bookings are copied out of the repository; changing a copy must not touch the original.
func TestChangingACopyLeavesTheOriginalAlone(t *testing.T) {
	orig := sentTo("+5491111111111", "SM1")
	cp := orig
	cp.Receipt("SM1", true, t0)
	cp.MarkSent("SM2", 1, "+5491111111111", t0)
	if orig.Messages[0].Status != domain.MessageAccepted || len(orig.Messages) != 1 {
		t.Fatalf("original changed through the copy: %+v", orig.Messages)
	}
}

func TestDueChannelsAndChannelsInUse(t *testing.T) {
	b := domain.Booking{Deliveries: domain.Deliveries{
		App:   domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: t0},
		Email: domain.Delivery{Status: domain.DeliveryPending, Address: "ana@example.com", ContactVersion: 1, NextAttemptAt: t0.Add(time.Minute)},
	}}
	if got := b.DueChannels(t0); !slices.Equal(got, []domain.Channel{domain.ChannelApp}) {
		t.Fatalf("due: %v", got)
	}
	if got := b.Channels(); !slices.Equal(got, []domain.Channel{domain.ChannelApp, domain.ChannelEmail}) {
		t.Fatalf("in use: %v", got)
	}
}

func TestBookingSavedBeforeChannelsLoadsAsTheApp(t *testing.T) {
	var b domain.Booking
	if err := json.Unmarshal([]byte(`{"confirmationCode":"aaaaa","delivery":{"status":"pending","attempts":3}}`), &b); err != nil {
		t.Fatal(err)
	}
	if b.Code != "aaaaa" || b.Deliveries.App.Attempts != 3 || b.Deliveries.App.Status != domain.DeliveryPending {
		t.Fatalf("not upgraded: %+v", b)
	}
	out, _ := json.Marshal(b)
	if strings.Contains(string(out), `"delivery"`) {
		t.Fatalf("legacy field written back: %s", out)
	}
}

func TestHasDue(t *testing.T) {
	b := domain.Booking{Deliveries: domain.Deliveries{App: domain.Delivery{Status: domain.DeliveryDelivered}, SMS: domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: t0}}}
	if !b.HasDue(t0) || b.HasDue(t0.Add(-time.Second)) {
		t.Fatal("HasDue wrong")
	}
}

func TestRepeatedReceiptChangesNothing(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	if _, changed, _ := d.Receipt("SM1", true, t0); !changed {
		t.Fatal("first receipt changed nothing")
	}
	if _, changed, _ := d.Receipt("SM1", true, t0); changed {
		t.Fatal("repeated receipt reported a change")
	}
}

// A→B→A: A already has the SMS, so going back to it must not send it again.
func TestChangingBackToAnAddressThatHasTheMessageDoesNotResend(t *testing.T) {
	for name, receipt := range map[string]func(*domain.Delivery){
		"still awaiting its receipt":  func(*domain.Delivery) {},
		"its receipt came while on B": func(d *domain.Delivery) { d.Receipt("SM1", true, t0) },
	} {
		t.Run(name, func(t *testing.T) {
			d := sentTo("+5491111111111", "SM1")
			if _, err := d.ChangeAddress("+5492222222222", t0); err != nil {
				t.Fatal(err)
			}
			receipt(&d)
			if _, err := d.ChangeAddress("+5491111111111", t0); err != nil {
				t.Fatal(err)
			}
			if d.Due(t0) || d.ContactVersion != 3 || d.Messages[0].ContactVersion != 3 {
				t.Fatalf("want the earlier message adopted as current and nothing due, got %+v", d)
			}
			if d.Messages[0].Status == domain.MessageDelivered && d.Status != domain.DeliveryDelivered {
				t.Fatalf("A has it delivered, so the channel is delivered: %+v", d)
			}
			if d.Messages[0].Status == domain.MessageAccepted {
				if acked, _, _ := d.Receipt("SM1", true, t0); !acked {
					t.Fatal("the adopted message's receipt is the ack")
				}
			}
		})
	}
}

func TestChangingBackToAnAddressWhoseMessageFailedResends(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	d.Receipt("SM1", false, t0)
	if _, err := d.ChangeAddress("+5492222222222", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ChangeAddress("+5491111111111", t0); err != nil || !d.Due(t0) {
		t.Fatalf("want a fresh send, got %+v err=%v", d, err)
	}
}

func TestRepeatingTheAddressOfAFailedChannelRetriesIt(t *testing.T) {
	d := domain.Delivery{Status: domain.DeliveryPending, Address: "+5491111111111", ContactVersion: 1}
	d.Fail("provider rejected")
	changed, err := d.ChangeAddress("+5491111111111", t0)
	if err != nil || !changed || !d.Due(t0) || d.ContactVersion != 2 {
		t.Fatalf("changed=%v err=%v %+v", changed, err, d)
	}
}

func TestALaterReceiptNeverDowngradesADeliveredMessage(t *testing.T) {
	d := sentTo("+5491111111111", "SM1")
	d.Receipt("SM1", true, t0)
	d.Receipt("SM1", false, t0)
	if d.Messages[0].Status != domain.MessageDelivered || d.Status != domain.DeliveryDelivered {
		t.Fatalf("downgraded: %+v", d)
	}
}

func TestApplyReceiptFindsTheChannel(t *testing.T) {
	b := domain.Booking{Deliveries: domain.Deliveries{SMS: sentTo("+5491111111111", "sms_1"), Email: sentTo("ana@example.com", "email_1")}}
	out, err := b.ApplyReceipt("email_1", true, t0)
	if err != nil || out != (domain.ReceiptOutcome{Channel: domain.ChannelEmail, Acked: true, Changed: true}) || b.Deliveries.SMS.Status != domain.DeliverySent {
		t.Fatalf("%+v err=%v %+v", out, err, b.Deliveries)
	}
	if _, err := b.ApplyReceipt("x", true, t0); !errors.Is(err, domain.ErrUnknownMessage) {
		t.Fatalf("want ErrUnknownMessage, got %v", err)
	}
}

// The provider may report before the send is recorded: that receipt must be retried, not lost.
func TestReceiptBeforeTheSendIsRecordedAsksToRetry(t *testing.T) {
	b := domain.Booking{Deliveries: domain.Deliveries{SMS: domain.Delivery{Status: domain.DeliveryPending, Address: "+5491111111111", ContactVersion: 1, LeaseUntil: t0.Add(time.Second)}}}
	if _, err := b.ApplyReceipt("sms_1", true, t0); !errors.Is(err, domain.ErrSendInProgress) {
		t.Fatalf("want ErrSendInProgress, got %v", err)
	}
}
