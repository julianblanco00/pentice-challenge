package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/storage"
)

const bookingsTable = "bookings"

// BookingRepository keeps bookings in memory and saves every write before returning.
// One write lock makes the uniqueness checks and the save atomic.
type BookingRepository struct {
	persister storage.Persister

	mu            sync.RWMutex
	byReservation map[string]domain.Booking
	byCode        map[string]string // code -> reservationID
}

func OpenBookingRepository(ctx context.Context, p storage.Persister) (*BookingRepository, error) {
	r := &BookingRepository{
		persister:     p,
		byReservation: map[string]domain.Booking{},
		byCode:        map[string]string{},
	}
	data, err := p.Load(ctx, bookingsTable)
	if err != nil {
		return nil, fmt.Errorf("load bookings: %w", err)
	}
	if data != nil {
		if err := json.Unmarshal(data, &r.byReservation); err != nil {
			return nil, fmt.Errorf("decode bookings: %w", err)
		}
	}
	for id, b := range r.byReservation {
		r.byCode[b.Code] = id
	}
	return r, nil
}

func (r *BookingRepository) Create(ctx context.Context, b domain.Booking) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := r.byReservation[b.ReservationID]; ok {
		return domain.ErrReservationExists
	}
	if _, ok := r.byCode[b.Code]; ok {
		return domain.ErrCodeTaken
	}

	r.byReservation[b.ReservationID] = b
	if err := r.saveLocked(ctx); err != nil {
		delete(r.byReservation, b.ReservationID)
		return err
	}
	r.byCode[b.Code] = b.ReservationID
	return nil
}

func (r *BookingRepository) FindByCode(ctx context.Context, code string) (domain.Booking, error) {
	if err := ctx.Err(); err != nil {
		return domain.Booking{}, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byCode[code]
	if !ok {
		return domain.Booking{}, domain.ErrNotFound
	}
	return r.byReservation[id], nil
}

func (r *BookingRepository) FindByReservation(ctx context.Context, reservationID string) (domain.Booking, error) {
	if err := ctx.Err(); err != nil {
		return domain.Booking{}, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.byReservation[reservationID]
	if !ok {
		return domain.Booking{}, domain.ErrNotFound
	}
	return b, nil
}

// Update applies fn to a copy of the booking and saves it. If fn returns an error nothing is saved.
func (r *BookingRepository) Update(ctx context.Context, reservationID string, fn func(*domain.Booking) error) (domain.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return domain.Booking{}, err
	}
	old, ok := r.byReservation[reservationID]
	if !ok {
		return domain.Booking{}, domain.ErrNotFound
	}
	updated := old
	if err := fn(&updated); err != nil {
		return domain.Booking{}, err
	}
	if updated.Code != old.Code || updated.ReservationID != old.ReservationID {
		return domain.Booking{}, errors.New("update must not change code or reservationId")
	}

	r.byReservation[reservationID] = updated
	if err := r.saveLocked(ctx); err != nil {
		r.byReservation[reservationID] = old
		return domain.Booking{}, err
	}
	return updated, nil
}

// ListDueDeliveries returns pending deliveries whose next attempt is at or before now.
func (r *BookingRepository) ListDueDeliveries(ctx context.Context, now time.Time) ([]domain.Booking, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var due []domain.Booking
	for _, b := range r.byReservation {
		if b.Delivery.Status == domain.DeliveryPending && !b.Delivery.NextAttemptAt.After(now) {
			due = append(due, b)
		}
	}
	return due, nil
}

func (r *BookingRepository) saveLocked(ctx context.Context) error {
	data, err := json.MarshalIndent(r.byReservation, "", "  ")
	if err != nil {
		return fmt.Errorf("encode bookings: %w", err)
	}
	if err := r.persister.Save(ctx, bookingsTable, data); err != nil {
		return fmt.Errorf("save bookings: %w", err)
	}
	return nil
}
