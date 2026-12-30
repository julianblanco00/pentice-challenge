package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
)

const maxCodeAttempts = 10

type BookingService struct {
	repo    *repository.BookingRepository
	newCode domain.CodeGenerator
	now     func() time.Time
	wake    func() // wakes the delivery worker; may be nil
}

func NewBookingService(repo *repository.BookingRepository, newCode domain.CodeGenerator, now func() time.Time, wake func()) *BookingService {
	return &BookingService{repo: repo, newCode: newCode, now: now, wake: wake}
}

// CreateBookingInput must already be validated by the caller.
type CreateBookingInput struct {
	ReservationID string
	Guest         string
	Email, Phone  string // optional, normalized; each one turns on its channel
}

// Create is idempotent per reservation: a repeated call returns the existing booking with created=false,
// or domain.ErrReservationConflict if it names another guest.
func (s *BookingService) Create(ctx context.Context, in CreateBookingInput) (domain.Booking, bool, error) {
	for range maxCodeAttempts {
		code, err := s.newCode()
		if err != nil {
			return domain.Booking{}, false, fmt.Errorf("generate code: %w", err)
		}
		now := s.now().UTC()
		b := domain.Booking{
			Code:          code,
			ReservationID: in.ReservationID,
			Guest:         in.Guest,
			CreatedAt:     now,
			Deliveries:    domain.Deliveries{App: domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: now}},
		}
		for ch, address := range map[domain.Channel]string{domain.ChannelSMS: in.Phone, domain.ChannelEmail: in.Email} {
			if address != "" {
				b.Delivery(ch).ChangeAddress(address, now) // on an unused channel this starts it
			}
		}
		err = s.repo.Create(ctx, b)
		switch {
		case err == nil:
			s.wakeWorker()
			return b, true, nil
		case errors.Is(err, domain.ErrCodeTaken):
			continue
		case errors.Is(err, domain.ErrReservationExists):
			existing, err := s.repo.FindByReservation(ctx, in.ReservationID)
			if err != nil {
				return domain.Booking{}, false, fmt.Errorf("load existing booking: %w", err)
			}
			if domain.GuestKey(existing.Guest) != domain.GuestKey(in.Guest) {
				return domain.Booking{}, false, domain.ErrReservationConflict
			}
			return existing, false, nil
		default:
			return domain.Booking{}, false, fmt.Errorf("insert booking: %w", err)
		}
	}
	return domain.Booking{}, false, domain.ErrCodeSpaceExhausted
}

// FindByCode expects a normalized, valid code; it returns domain.ErrNotFound if unknown.
func (s *BookingService) FindByCode(ctx context.Context, code string) (domain.Booking, error) {
	return s.repo.FindByCode(ctx, code)
}

// ChangeContact sends the channel's confirmation (SMS or email) to address from the next
// attempt on. Expects a normalized address. Returns domain.ErrNotFound, domain.ErrSendInProgress
// (retry shortly) or domain.ErrAlreadyAcknowledged.
func (s *BookingService) ChangeContact(ctx context.Context, reservationID string, ch domain.Channel, address string) (domain.Booking, error) {
	var changeErr error
	b, changed, err := s.repo.Update(ctx, reservationID, func(b *domain.Booking) bool {
		changed, err := b.Delivery(ch).ChangeAddress(address, s.now().UTC())
		changeErr = err
		return changed
	})
	switch {
	case err != nil:
		return domain.Booking{}, err
	case changeErr != nil:
		return domain.Booking{}, changeErr
	case changed:
		s.wakeWorker()
	}
	return b, nil
}

func (s *BookingService) wakeWorker() {
	if s.wake != nil {
		s.wake()
	}
}
