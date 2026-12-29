package domain

import (
	"errors"
	"time"
)

type Booking struct {
	Code          string    `json:"confirmationCode"`
	ReservationID string    `json:"reservationId"`
	Guest         string    `json:"guest"`
	CreatedAt     time.Time `json:"createdAt"`
	Delivery      Delivery  `json:"delivery"`
}

type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliveryDelivered DeliveryStatus = "delivered"
)

// Delivery lives inside the booking so both are saved atomically: the booking is its own outbox.
type Delivery struct {
	Status        DeliveryStatus `json:"status"`
	Attempts      int            `json:"attempts"`
	NextAttemptAt time.Time      `json:"nextAttemptAt"`
	LeaseUntil    time.Time      `json:"leaseUntil,omitzero"`
	LastError     string         `json:"lastError,omitempty"`
	DeliveredAt   *time.Time     `json:"deliveredAt,omitempty"`
}

// Confirmation is what the guest's device receives.
type Confirmation struct {
	Code          string `json:"confirmationCode"`
	ReservationID string `json:"reservationId"`
	Guest         string `json:"guest"`
}

func (b Booking) Confirmation() Confirmation {
	return Confirmation{Code: b.Code, ReservationID: b.ReservationID, Guest: b.Guest}
}

var (
	ErrCodeTaken          = errors.New("confirmation code already in use")
	ErrReservationExists  = errors.New("reservation already booked")
	ErrNotFound           = errors.New("booking not found")
	ErrCodeSpaceExhausted = errors.New("could not generate a unique confirmation code")
)

func (d Delivery) Due(now time.Time) bool {
	return d.Status == DeliveryPending && !d.NextAttemptAt.After(now) && !d.LeaseUntil.After(now)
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
