package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

type Booking struct {
	Code          string     `json:"confirmationCode"`
	ReservationID string     `json:"reservationId"`
	Guest         string     `json:"guest"` // the in-app push goes to the device registered for this guest
	CreatedAt     time.Time  `json:"createdAt"`
	Deliveries    Deliveries `json:"deliveries"`
}

// UnmarshalJSON also reads bookings saved before there were channels: their single delivery
// was the app's, the only channel there was.
func (b *Booking) UnmarshalJSON(data []byte) error {
	type plain Booking
	var v struct {
		plain
		Legacy *Delivery `json:"delivery"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*b = Booking(v.plain)
	if v.Legacy != nil && b.Deliveries.App.Status == "" {
		b.Deliveries.App = *v.Legacy
	}
	return nil
}

type Channel string

const (
	ChannelApp   Channel = "app"
	ChannelSMS   Channel = "sms"
	ChannelEmail Channel = "email"
)

// Deliveries holds one delivery per channel. Every booking uses the app; SMS and email only
// when the guest gave that contact. Plain values, so copying a booking copies them.
type Deliveries struct {
	App   Delivery `json:"app"`
	SMS   Delivery `json:"sms,omitzero"`
	Email Delivery `json:"email,omitzero"`
}

type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliverySent      DeliveryStatus = "sent" // SMS/email: the provider accepted it, waiting for its receipt
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryFailed    DeliveryStatus = "failed" // SMS/email: rejected or undeliverable, not retried
)

// Delivery lives inside the booking so both are saved atomically: the booking is its own outbox.
type Delivery struct {
	Status DeliveryStatus `json:"status"`
	// Address and ContactVersion are for SMS and email; the version goes up on every address change.
	Address        string        `json:"address,omitempty"`
	ContactVersion int           `json:"contactVersion,omitempty"`
	Attempts       int           `json:"attempts"`
	NextAttemptAt  time.Time     `json:"nextAttemptAt"`
	LeaseUntil     time.Time     `json:"leaseUntil,omitzero"`
	LastError      string        `json:"lastError,omitempty"`
	DeliveredAt    *time.Time    `json:"deliveredAt,omitempty"`
	Messages       []SentMessage `json:"messages,omitempty"`
}

type MessageStatus string

const (
	MessageAccepted    MessageStatus = "accepted"
	MessageDelivered   MessageStatus = "delivered"
	MessageUndelivered MessageStatus = "undelivered"
)

// SentMessage is one SMS or email the provider accepted. Kept after an address change,
// because the provider can't recall it and its receipt may still arrive.
type SentMessage struct {
	ProviderID     string        `json:"providerId"`
	ContactVersion int           `json:"contactVersion"`
	Address        string        `json:"address"`
	Status         MessageStatus `json:"status"`
	AcceptedAt     time.Time     `json:"acceptedAt"`
}

// Delivery returns the channel's delivery, to read or change in place.
func (b *Booking) Delivery(ch Channel) *Delivery {
	switch ch {
	case ChannelApp:
		return &b.Deliveries.App
	case ChannelSMS:
		return &b.Deliveries.SMS
	case ChannelEmail:
		return &b.Deliveries.Email
	}
	panic("unknown channel " + string(ch))
}

var (
	// ProviderChannels go through a third-party provider; the app is pushed directly.
	ProviderChannels = []Channel{ChannelSMS, ChannelEmail}
	allChannels      = []Channel{ChannelApp, ChannelSMS, ChannelEmail}
)

func (b *Booking) Channels() []Channel {
	return slices.DeleteFunc(slices.Clone(allChannels), func(ch Channel) bool { return b.Delivery(ch).Status == "" })
}

func (b *Booking) DueChannels(now time.Time) []Channel {
	return slices.DeleteFunc(slices.Clone(allChannels), func(ch Channel) bool { return !b.Delivery(ch).Due(now) })
}

// HasDue reports whether any channel is due, without allocating: it runs on every poll.
func (b *Booking) HasDue(now time.Time) bool {
	for _, ch := range allChannels {
		if b.Delivery(ch).Due(now) {
			return true
		}
	}
	return false
}

// Confirmation is what the guest's app receives.
type Confirmation struct {
	Code          string `json:"confirmationCode"`
	ReservationID string `json:"reservationId"`
	Guest         string `json:"guest"`
}

func (b *Booking) Confirmation() Confirmation {
	return Confirmation{Code: b.Code, ReservationID: b.ReservationID, Guest: b.Guest}
}

// Message is the SMS or email text.
func (b *Booking) Message() string {
	return fmt.Sprintf("Your booking %s is confirmed. Confirmation code: %s", b.ReservationID, b.Code)
}

// ReceiptOutcome is what a receipt did: Acked if it was the channel's ack, Changed if it
// changed anything at all (a repeated receipt doesn't, and needs no save).
type ReceiptOutcome struct {
	Channel        Channel
	Acked, Changed bool
}

// ApplyReceipt records a provider receipt on the channel that sent the message. An unknown
// message while a send is in flight returns ErrSendInProgress: the receipt beat the recording
// of the send, and must be retried.
func (b *Booking) ApplyReceipt(providerID string, delivered bool, now time.Time) (ReceiptOutcome, error) {
	inFlight := false
	for _, ch := range ProviderChannels {
		d := b.Delivery(ch)
		acked, changed, err := d.Receipt(providerID, delivered, now)
		if !errors.Is(err, ErrUnknownMessage) {
			return ReceiptOutcome{Channel: ch, Acked: acked, Changed: changed}, err
		}
		inFlight = inFlight || d.LeaseUntil.After(now)
	}
	if inFlight {
		return ReceiptOutcome{}, ErrSendInProgress
	}
	return ReceiptOutcome{}, ErrUnknownMessage
}

var (
	ErrCodeTaken           = errors.New("confirmation code already in use")
	ErrReservationExists   = errors.New("reservation already booked")
	ErrReservationConflict = errors.New("reservation already booked for another guest")
	ErrNotFound            = errors.New("booking not found")
	ErrCodeSpaceExhausted  = errors.New("could not generate a unique confirmation code")
	ErrAlreadyAcknowledged = errors.New("the confirmation was already delivered on this channel")
	ErrSendInProgress      = errors.New("a send to the current contact is in progress")
	ErrUnknownMessage      = errors.New("no message with that provider id")
	ErrMessageRejected     = errors.New("the provider rejected the message")
)

func (d Delivery) Due(now time.Time) bool {
	return d.Status == DeliveryPending && !d.NextAttemptAt.After(now) && !d.LeaseUntil.After(now)
}

// Expedite makes a pending delivery due at now and reports whether it changed. A future
// schedule is brought forward; a leased (in-flight) attempt has a past one, which is stamped
// with now so the sender sees the move and retries right after. LeaseUntil is never touched.
func (d *Delivery) Expedite(now time.Time) bool {
	scheduledLater := d.NextAttemptAt.After(now)
	inFlight := d.LeaseUntil.After(now) && d.NextAttemptAt.Before(now)
	if d.Status == DeliveryPending && (scheduledLater || inFlight) {
		d.NextAttemptAt = now
		return true
	}
	return false
}

// MarkDelivered reports false if it was already delivered.
func (d *Delivery) MarkDelivered(now time.Time) bool {
	if d.Status == DeliveryDelivered {
		return false
	}
	d.Status = DeliveryDelivered
	d.DeliveredAt = &now
	d.LeaseUntil = time.Time{}
	d.LastError = ""
	return true
}

// MarkSent records a message the provider accepted for the given address and version. If
// that is still the current one, no more attempts follow: delivering it is now the provider's
// job, and its receipt is the ack. Otherwise it is only recorded, so its receipt is recognized.
func (d *Delivery) MarkSent(providerID string, version int, address string, now time.Time) {
	d.Messages = append(slices.Clip(d.Messages), SentMessage{
		ProviderID: providerID, ContactVersion: version, Address: address, Status: MessageAccepted, AcceptedAt: now,
	})
	if version == d.ContactVersion && d.Status == DeliveryPending {
		d.Status = DeliverySent
		d.LeaseUntil = time.Time{}
		d.LastError = ""
	}
}

// RetryLater ends a failed attempt: only the schedule gates the next one.
func (d *Delivery) RetryLater(next time.Time, reason string) {
	d.LeaseUntil = time.Time{}
	d.NextAttemptAt = next
	d.LastError = reason
}

// Fail ends the delivery without retrying, e.g. when the provider rejects the address.
func (d *Delivery) Fail(reason string) {
	d.Status = DeliveryFailed
	d.LeaseUntil = time.Time{}
	d.LastError = reason
}

// ChangeAddress sends to address from the next attempt on, and starts a channel not used yet.
// Refused once delivered, and while a send is in flight (its outcome is still unknown). Going
// back to an address that already got the message reuses it instead of resending.
func (d *Delivery) ChangeAddress(address string, now time.Time) (bool, error) {
	switch {
	case d.Status == DeliveryDelivered:
		return false, ErrAlreadyAcknowledged
	case d.LeaseUntil.After(now):
		return false, ErrSendInProgress
	case d.Status != "" && d.Status != DeliveryFailed && d.Address == address:
		return false, nil
	}
	d.Address = address
	d.ContactVersion++
	d.Attempts = 0
	d.LastError = ""
	i := slices.IndexFunc(d.Messages, func(m SentMessage) bool { return m.Address == address && m.Status != MessageUndelivered })
	if i < 0 {
		d.Status = DeliveryPending
		d.NextAttemptAt = now
		return true, nil
	}
	d.Messages = slices.Clone(d.Messages)
	d.Messages[i].ContactVersion = d.ContactVersion
	d.Status = DeliverySent
	if d.Messages[i].Status == MessageDelivered {
		d.MarkDelivered(now)
	}
	return true, nil
}

// Receipt records the provider's outcome for one message and reports whether it was the ack,
// and whether it changed anything. Only a message to the current address counts; one to an
// old address is recorded and ignored. A later receipt never downgrades a delivered message.
func (d *Delivery) Receipt(providerID string, delivered bool, now time.Time) (acked, changed bool, err error) {
	i := slices.IndexFunc(d.Messages, func(m SentMessage) bool { return m.ProviderID == providerID })
	if i < 0 {
		return false, false, ErrUnknownMessage
	}
	status := MessageUndelivered
	if delivered || d.Messages[i].Status == MessageDelivered {
		status = MessageDelivered
	}
	current := d.Messages[i].ContactVersion == d.ContactVersion && d.Status == DeliverySent
	if status == d.Messages[i].Status && !current {
		return false, false, nil
	}
	d.Messages = slices.Clone(d.Messages) // the backing array is shared with copies of this booking
	d.Messages[i].Status = status
	if !current {
		return false, true, nil
	}
	if !delivered {
		d.Fail("provider could not deliver to " + MaskContact(d.Address))
		return false, true, nil
	}
	return d.MarkDelivered(now), true, nil
}
