package domain

import (
	"errors"
	"strings"
	"time"
)

// Device is where a guest receives confirmations. One per guest: the latest registration wins.
type Device struct {
	Guest        string    `json:"guest"`
	Endpoint     string    `json:"endpoint"`
	RegisteredAt time.Time `json:"registeredAt"`
}

var ErrNoDevice = errors.New("guest has no registered device")

// GuestKey normalizes a guest contact so "Ana@Example.com" and "ana@example.com" match.
func GuestKey(guest string) string {
	return strings.ToLower(strings.TrimSpace(guest))
}
