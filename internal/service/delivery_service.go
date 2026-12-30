package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"sync"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
)

// Notifier sends the in-app push to the guest's device. A nil error means it was handed
// over, not that the guest has it: only the device's ack marks it delivered.
type Notifier interface {
	Notify(ctx context.Context, endpoint string, c domain.Confirmation) error
}

// Provider hands an SMS or email to a third party, which then delivers it and reports a
// receipt to callback. It returns the provider's message id. domain.ErrMessageRejected means
// it will never be accepted; any other error may be retried.
type Provider interface {
	Send(ctx context.Context, ch domain.Channel, to, body, callback string) (string, error)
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
	// ReceiptURL is where providers post receipts; the reservation id is appended.
	ReceiptURL string
}

type DeliveryService struct {
	repo     *repository.BookingRepository
	devices  *repository.DeviceRepository
	notifier Notifier
	provider Provider
	cfg      DeliveryConfig
	log      *slog.Logger
	now      func() time.Time
	wake     chan struct{}
}

func NewDeliveryService(repo *repository.BookingRepository, devices *repository.DeviceRepository, notifier Notifier, provider Provider, cfg DeliveryConfig, log *slog.Logger, now func() time.Time) *DeliveryService {
	return &DeliveryService{
		repo:     repo,
		devices:  devices,
		notifier: notifier,
		provider: provider,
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
		for _, ch := range b.DueChannels(s.now()) {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			claimed, ok, err := s.claim(ctx, b.ReservationID, ch)
			if err != nil || !ok {
				<-slots
				if err != nil {
					s.log.Error("claim delivery", "reservationId", b.ReservationID, "channel", ch, "err", err)
				}
				continue
			}
			wg.Go(func() {
				defer func() { <-slots }()
				if ch == domain.ChannelApp {
					s.sendApp(ctx, claimed)
				} else {
					s.sendProvider(ctx, claimed, ch)
				}
			})
		}
	}
}

// claim leases one channel of the booking before sending: the lease outlasts the send timeout
// plus recording its result, so sends on a channel never overlap and a crash mid-send still retries.
func (s *DeliveryService) claim(ctx context.Context, reservationID string, ch domain.Channel) (domain.Booking, bool, error) {
	return s.repo.Update(ctx, reservationID, func(b *domain.Booking) bool {
		now := s.now().UTC()
		d := b.Delivery(ch)
		if !d.Due(now) {
			return false
		}
		d.Attempts++
		d.LeaseUntil = now.Add(2 * s.cfg.SendTimeout)
		return true
	})
}

// sendApp pushes to the guest's device, retrying until the device acks.
func (s *DeliveryService) sendApp(ctx context.Context, b domain.Booking) {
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
	claimed := b.Deliveries.App
	updated, ok, err := s.repo.Update(context.WithoutCancel(ctx), b.ReservationID, func(cur *domain.Booking) bool {
		d := &cur.Deliveries.App
		if d.Status != domain.DeliveryPending {
			return false // acked meanwhile: nothing to record
		}
		now := s.now().UTC()
		next := now.Add(s.backoff(cur.CreatedAt, d.Attempts))
		if d.NextAttemptAt.After(claimed.NextAttemptAt) {
			next = now // expedited mid-send: the schedule moved since the claim, so retry right away
		}
		d.RetryLater(next, lastError)
		return true
	})
	log := s.log.With("reservationId", b.ReservationID, "channel", domain.ChannelApp, "attempt", claimed.Attempts)
	if err != nil {
		log.Error("record delivery attempt", "err", err)
	}
	if ok {
		log = log.With("nextAttemptAt", updated.Deliveries.App.NextAttemptAt)
	}
	log.Log(ctx, level, msg, "err", sendErr)
}

// sendProvider hands an SMS or email to the provider. It retries only until the provider
// accepts it: after that the provider delivers it, and resending would reach the guest twice.
func (s *DeliveryService) sendProvider(ctx context.Context, b domain.Booking, ch domain.Channel) {
	claimed := *b.Delivery(ch)
	sendCtx, cancel := context.WithTimeout(ctx, s.cfg.SendTimeout)
	defer cancel()
	callback := s.cfg.ReceiptURL + "/" + url.PathEscape(b.ReservationID)
	id, sendErr := s.provider.Send(sendCtx, ch, claimed.Address, b.Message(), callback)

	log := s.log.With("reservationId", b.ReservationID, "channel", ch, "attempt", claimed.Attempts, "contactVersion", claimed.ContactVersion)
	_, _, err := s.repo.Update(context.WithoutCancel(ctx), b.ReservationID, func(cur *domain.Booking) bool {
		d, now := cur.Delivery(ch), s.now().UTC()
		switch {
		case sendErr == nil:
			d.MarkSent(id, claimed.ContactVersion, claimed.Address, now)
		case d.ContactVersion != claimed.ContactVersion || d.Status != domain.DeliveryPending:
			return false
		case errors.Is(sendErr, domain.ErrMessageRejected):
			d.Fail(sendErr.Error())
		default:
			d.RetryLater(now.Add(s.backoff(cur.CreatedAt, d.Attempts)), sendErr.Error())
		}
		return true
	})
	if err != nil {
		log.Error("record send", "err", err)
	}
	switch {
	case sendErr == nil:
		log.Info("accepted by provider, awaiting receipt", "providerId", id)
	case errors.Is(sendErr, domain.ErrMessageRejected):
		log.Warn("provider rejected the message, not retrying", "err", sendErr)
	default:
		log.Warn("provider unavailable, retrying", "err", sendErr)
	}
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

// Ack marks the in-app confirmation as delivered. Repeated acks are accepted and change nothing.
func (s *DeliveryService) Ack(ctx context.Context, code string) error {
	b, changed, err := s.repo.UpdateByCode(ctx, code, func(b *domain.Booking) bool {
		return b.Deliveries.App.MarkDelivered(s.now().UTC())
	})
	if err == nil && changed {
		s.log.Info("confirmation acknowledged", "reservationId", b.ReservationID, "channel", domain.ChannelApp, "attempts", b.Deliveries.App.Attempts)
	}
	return err
}

// Receipt records a provider's report for one of the booking's messages (see Booking.ApplyReceipt).
// Returns domain.ErrNotFound, domain.ErrUnknownMessage or domain.ErrSendInProgress.
func (s *DeliveryService) Receipt(ctx context.Context, reservationID, providerID string, delivered bool) error {
	var out domain.ReceiptOutcome
	var applyErr error
	b, _, err := s.repo.Update(ctx, reservationID, func(b *domain.Booking) bool {
		out, applyErr = b.ApplyReceipt(providerID, delivered, s.now().UTC())
		return out.Changed // a repeated receipt saves nothing
	})
	switch {
	case err != nil:
		return err
	case applyErr != nil:
		return applyErr
	}
	d := b.Delivery(out.Channel)
	log := s.log.With("reservationId", reservationID, "channel", out.Channel, "providerId", providerID, "delivered", delivered)
	switch {
	case out.Acked:
		log.Info("confirmation acknowledged", "contactVersion", d.ContactVersion)
	case d.Status == domain.DeliveryFailed:
		log.Warn("provider could not deliver, not retrying")
	default:
		log.Info("receipt recorded, not the ack (old contact or repeated)")
	}
	return nil
}
