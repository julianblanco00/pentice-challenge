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
	repo      *repository.BookingRepository
	newCode   domain.CodeGenerator
	now       func() time.Time
	onCreated func() // wakes the delivery worker; may be nil
}

func NewBookingService(repo *repository.BookingRepository, newCode domain.CodeGenerator, now func() time.Time, onCreated func()) *BookingService {
	return &BookingService{repo: repo, newCode: newCode, now: now, onCreated: onCreated}
}

// CreateBookingInput must already be validated by the caller.
type CreateBookingInput struct {
	ReservationID string
	Guest         string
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
			Delivery:      domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: now},
		}
		err = s.repo.Create(ctx, b)
		switch {
		case err == nil:
			if s.onCreated != nil {
				s.onCreated()
			}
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
