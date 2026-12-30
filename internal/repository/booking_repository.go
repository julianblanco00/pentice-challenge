package repository

import (
	"context"
	"fmt"
	"maps"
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
	if err := storage.LoadJSON(ctx, p, bookingsTable, &r.byReservation); err != nil {
		return nil, fmt.Errorf("load bookings: %w", err)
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

	next := maps.Clone(r.byReservation)
	next[b.ReservationID] = b
	if err := r.save(ctx, next); err != nil {
		return err
	}
	r.byReservation = next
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

// Update applies fn to a copy of the booking and saves it. If fn returns false nothing is saved.
func (r *BookingRepository) Update(ctx context.Context, reservationID string, fn func(*domain.Booking) bool) (domain.Booking, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updateLocked(ctx, reservationID, fn)
}

// UpdateByCode is Update addressed by confirmation code, under a single lock.
func (r *BookingRepository) UpdateByCode(ctx context.Context, code string, fn func(*domain.Booking) bool) (domain.Booking, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.byCode[code]
	if !ok {
		return domain.Booking{}, false, domain.ErrNotFound
	}
	return r.updateLocked(ctx, id, fn)
}

func (r *BookingRepository) updateLocked(ctx context.Context, reservationID string, fn func(*domain.Booking) bool) (domain.Booking, bool, error) {
	if err := ctx.Err(); err != nil {
		return domain.Booking{}, false, err
	}
	orig, ok := r.byReservation[reservationID]
	if !ok {
		return domain.Booking{}, false, domain.ErrNotFound
	}
	b := orig
	if !fn(&b) {
		return orig, false, nil
	}
	next := maps.Clone(r.byReservation)
	next[reservationID] = b
	if err := r.save(ctx, next); err != nil {
		return domain.Booking{}, false, err
	}
	r.byReservation = next
	return b, true, nil
}

// ListDueDeliveries returns the bookings with a channel whose next attempt is at or before now.
func (r *BookingRepository) ListDueDeliveries(ctx context.Context, now time.Time) ([]domain.Booking, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var due []domain.Booking
	for _, b := range r.byReservation {
		if b.HasDue(now) {
			due = append(due, b)
		}
	}
	return due, nil
}

// ExpediteGuest expedites the guest's in-app deliveries (matched by GuestKey), saves once, and
// returns how many changed.
func (r *BookingRepository) ExpediteGuest(ctx context.Context, guest string, now time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	key := domain.GuestKey(guest)
	var next map[string]domain.Booking
	changed := 0
	for id, b := range r.byReservation {
		if domain.GuestKey(b.Guest) != key || !b.Deliveries.App.Expedite(now) {
			continue
		}
		if next == nil {
			next = maps.Clone(r.byReservation)
		}
		next[id] = b
		changed++
	}
	if next == nil {
		return 0, nil
	}
	if err := r.save(ctx, next); err != nil {
		return 0, err
	}
	r.byReservation = next
	return changed, nil
}

func (r *BookingRepository) save(ctx context.Context, m map[string]domain.Booking) error {
	if err := storage.SaveJSON(ctx, r.persister, bookingsTable, m); err != nil {
		return fmt.Errorf("save bookings: %w", err)
	}
	return nil
}
