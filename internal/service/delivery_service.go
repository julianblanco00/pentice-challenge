package service

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
)

// Notifier sends a confirmation to the guest's device. A nil error means it was
// handed over, not that the guest has it: only an ack marks it delivered.
type Notifier interface {
	Notify(ctx context.Context, endpoint string, c domain.Confirmation) error
}

type DeliveryConfig struct {
	PollInterval time.Duration
	SendTimeout  time.Duration
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	// FastWindow is how long after booking the cap is MaxBackoff (zero: no slow phase).
	FastWindow time.Duration
	// SlowMaxBackoff caps backoff once the booking is older than FastWindow (zero: MaxBackoff).
	SlowMaxBackoff time.Duration
	Concurrency    int
}

type DeliveryService struct {
	repo     *repository.BookingRepository
	devices  *repository.DeviceRepository
	notifier Notifier
	cfg      DeliveryConfig
	log      *slog.Logger
	now      func() time.Time
	wake     chan struct{}
}

func NewDeliveryService(repo *repository.BookingRepository, devices *repository.DeviceRepository, notifier Notifier, cfg DeliveryConfig, log *slog.Logger, now func() time.Time) *DeliveryService {
	return &DeliveryService{
		repo:     repo,
		devices:  devices,
		notifier: notifier,
		cfg:      cfg,
		log:      log,
		now:      now,
		wake:     make(chan struct{}, 1),
	}
}

// Wake makes the worker look for due deliveries now instead of at the next tick.
func (s *DeliveryService) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Expedite makes the guest's pending deliveries due now and wakes the worker.
func (s *DeliveryService) Expedite(ctx context.Context, guest string) error {
	n, err := s.repo.ExpediteGuest(ctx, guest, s.now().UTC())
	if err != nil {
		return fmt.Errorf("expedite deliveries: %w", err)
	}
	if n > 0 {
		s.Wake()
	}
	return nil
}

// Run delivers pending confirmations until ctx is cancelled, then waits for in-flight sends.
func (s *DeliveryService) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, s.cfg.Concurrency)

	for {
		s.dispatchDue(ctx, &wg, slots)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

func (s *DeliveryService) dispatchDue(ctx context.Context, wg *sync.WaitGroup, slots chan struct{}) {
	due, err := s.repo.ListDueDeliveries(ctx, s.now())
	if err != nil {
		s.log.Error("list due deliveries", "err", err)
		return
	}
	for _, b := range due {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		claimed, ok, err := s.claim(ctx, b.ReservationID)
		if err != nil || !ok {
			<-slots
			if err != nil {
				s.log.Error("claim delivery", "reservationId", b.ReservationID, "err", err)
			}
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			s.send(ctx, claimed)
		})
	}
}

// claim leases the booking before sending: the lease outlasts the send timeout plus
// recording its result, so sends of one booking never overlap and a crash mid-send still retries.
func (s *DeliveryService) claim(ctx context.Context, reservationID string) (domain.Booking, bool, error) {
	return s.repo.Update(ctx, reservationID, func(b *domain.Booking) bool {
		now := s.now().UTC()
		if !b.Delivery.Due(now) {
			return false
		}
		b.Delivery.Attempts++
		b.Delivery.LeaseUntil = now.Add(2 * s.cfg.SendTimeout)
		return true
	})
}

func (s *DeliveryService) send(ctx context.Context, b domain.Booking) {
	sendCtx, cancel := context.WithTimeout(ctx, s.cfg.SendTimeout)
	defer cancel()
	// Looked up on every attempt, so a guest who registers or switches phones gets the next retry.
	device, sendErr := s.devices.FindByGuest(sendCtx, b.Guest)
	if sendErr == nil {
		sendErr = s.notifier.Notify(sendCtx, device.Endpoint, b.Confirmation())
	}

	lastError, level, msg := "", slog.LevelInfo, "confirmation sent, awaiting ack"
	if sendErr != nil {
		lastError, level, msg = sendErr.Error(), slog.LevelWarn, "delivery attempt failed"
	}
	updated, ok, err := s.repo.Update(context.WithoutCancel(ctx), b.ReservationID, func(cur *domain.Booking) bool {
		if cur.Delivery.Status != domain.DeliveryPending {
			return false // acked meanwhile: nothing to record
		}
		cur.Delivery.LeaseUntil = time.Time{} // the attempt is over: only backoff gates the next one
		now := s.now().UTC()
		next := now.Add(s.backoff(cur.CreatedAt, cur.Delivery.Attempts))
		if cur.Delivery.NextAttemptAt.After(b.Delivery.NextAttemptAt) {
			next = now // expedited mid-send: the schedule moved since the claim, so retry right away
		}
		cur.Delivery.NextAttemptAt = next
		cur.Delivery.LastError = lastError
		return true
	})
	log := s.log.With("reservationId", b.ReservationID, "attempt", b.Delivery.Attempts)
	if err != nil {
		log.Error("record delivery attempt", "err", err)
	}
	if ok {
		log = log.With("nextAttemptAt", updated.Delivery.NextAttemptAt)
	}
	log.Log(ctx, level, msg, "err", sendErr)
}

// backoff is exponential with jitter. The cap is MaxBackoff while the booking is younger than
// FastWindow and SlowMaxBackoff after. Jitter spreads retries so devices coming back online
// at once don't all get hit at the same instant.
func (s *DeliveryService) backoff(createdAt time.Time, attempt int) time.Duration {
	limit := s.cfg.MaxBackoff
	if s.cfg.FastWindow > 0 && s.cfg.SlowMaxBackoff > 0 && s.now().Sub(createdAt) >= s.cfg.FastWindow {
		limit = s.cfg.SlowMaxBackoff
	}
	d := limit
	if shift := attempt - 1; shift < 30 {
		d = min(s.cfg.BaseBackoff<<shift, limit)
	}
	return d/2 + rand.N(d/2+1)
}

// Ack marks the confirmation as delivered. Repeated acks are accepted and change nothing.
func (s *DeliveryService) Ack(ctx context.Context, code string) error {
	b, changed, err := s.repo.UpdateByCode(ctx, code, func(b *domain.Booking) bool {
		return b.Delivery.MarkDelivered(s.now().UTC())
	})
	if err == nil && changed {
		s.log.Info("confirmation acknowledged", "reservationId", b.ReservationID, "attempts", b.Delivery.Attempts)
	}
	return err
}
