package service_test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

var testConfig = service.DeliveryConfig{
	PollInterval: time.Second,
	SendTimeout:  2 * time.Second,
	BaseBackoff:  time.Second,
	MaxBackoff:   8 * time.Second,
	Concurrency:  4,
	ReceiptURL:   "http://server/receipts",
}

const (
	ana      = "ana@example.com"
	anaPhone = "http://ana-phone/notifications"
)

// fakeDevice records sends. It fails the first failFirst calls and can be slow.
type fakeDevice struct {
	mu          sync.Mutex
	calls       int
	times       []time.Time
	sentTo      map[string]string // code -> endpoint
	failFirst   int
	delay       time.Duration
	inFlight    int
	maxInFlight int
	onReceive   func(domain.Confirmation)
	offline     bool
}

// SetOffline switches every send to fail (or succeed again) from now on.
func (d *fakeDevice) SetOffline(offline bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offline = offline
}

func (d *fakeDevice) Notify(ctx context.Context, endpoint string, c domain.Confirmation) error {
	d.mu.Lock()
	d.calls++
	call := d.calls
	d.times = append(d.times, time.Now())
	if d.sentTo == nil {
		d.sentTo = map[string]string{}
	}
	d.sentTo[c.Code] = endpoint
	d.inFlight++
	d.maxInFlight = max(d.maxInFlight, d.inFlight)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.inFlight--
		d.mu.Unlock()
	}()

	select {
	case <-time.After(d.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	d.mu.Lock()
	offline := d.offline
	d.mu.Unlock()
	if call <= d.failFirst || offline {
		return errors.New("device offline")
	}
	if d.onReceive != nil {
		d.onReceive(c)
	}
	return nil
}

func (d *fakeDevice) Calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *fakeDevice) Times() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]time.Time(nil), d.times...)
}

func (d *fakeDevice) MaxInFlight() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.maxInFlight
}

func (d *fakeDevice) SentTo(code string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sentTo[code]
}

type harness struct {
	provider   *fakeProvider
	repo       *repository.BookingRepository
	devices    *service.DeviceService
	bookings   *service.BookingService
	deliveries *service.DeliveryService
}

// newHarness wires the services on p. Ana's phone is registered unless the test opts out.
func newHarness(t *testing.T, p storage.Persister, device service.Notifier, registerAna bool) harness {
	t.Helper()
	return newHarnessWith(t, p, device, registerAna, testConfig)
}

func newHarnessWith(t *testing.T, p storage.Persister, device service.Notifier, registerAna bool, cfg service.DeliveryConfig) harness {
	t.Helper()
	repo, err := repository.OpenBookingRepository(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	deviceRepo, err := repository.OpenDeviceRepository(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	h := harness{provider: &fakeProvider{}}
	deliveries := service.NewDeliveryService(repo, deviceRepo, device, h.provider, cfg, log, time.Now)
	h = harness{
		provider:   h.provider,
		repo:       repo,
		devices:    service.NewDeviceService(deviceRepo, deliveries.Expedite, log, time.Now),
		bookings:   service.NewBookingService(repo, fixedCodes("aaaaa", "bbbbb", "ccccc"), time.Now, deliveries.Wake),
		deliveries: deliveries,
	}
	if registerAna {
		h.register(t, ana, anaPhone)
	}
	return h
}

func (h harness) register(t *testing.T, guest, endpoint string) {
	t.Helper()
	if _, err := h.devices.Register(t.Context(), guest, endpoint); err != nil {
		t.Fatal(err)
	}
}

// startWorker runs the delivery worker until the test ends.
func (h harness) startWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.deliveries.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func (h harness) book(t *testing.T, reservationID, guest string) domain.Booking {
	t.Helper()
	b, _, err := h.bookings.Create(t.Context(), service.CreateBookingInput{ReservationID: reservationID, Guest: guest})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (h harness) delivery(t *testing.T, reservationID string) domain.Delivery {
	t.Helper()
	b, err := h.repo.FindByReservation(t.Context(), reservationID)
	if err != nil {
		t.Fatal(err)
	}
	return b.Deliveries.App
}

func TestKeepsRetryingUntilAcked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{failFirst: 3}
		h := newHarness(t, storage.NewMemoryPersister(), device, true)
		h.startWorker(t)
		b := h.book(t, "R1", ana)

		time.Sleep(time.Minute)
		synctest.Wait()
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryPending || device.Calls() < 5 || d.Attempts != device.Calls() {
			t.Fatalf("without ack: status=%s attempts=%d calls=%d", d.Status, d.Attempts, device.Calls())
		}

		if err := h.deliveries.Ack(t.Context(), b.Code); err != nil {
			t.Fatal(err)
		}
		callsAtAck := device.Calls()
		time.Sleep(time.Minute)
		synctest.Wait()
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryDelivered || d.DeliveredAt == nil {
			t.Fatalf("after ack: %+v", d)
		}
		if device.Calls() != callsAtAck {
			t.Fatalf("kept sending after ack: %d -> %d", callsAtAck, device.Calls())
		}
	})
}

func TestDeviceThatAcksGetsOneSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{}
		h := newHarness(t, storage.NewMemoryPersister(), device, true)
		device.onReceive = func(c domain.Confirmation) {
			if err := h.deliveries.Ack(context.Background(), c.Code); err != nil {
				t.Error(err)
			}
		}
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(time.Minute)
		synctest.Wait()
		if device.Calls() != 1 {
			t.Fatalf("want 1 send, got %d", device.Calls())
		}
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryDelivered || d.LastError != "" {
			t.Fatalf("delivery: %+v", d)
		}
	})
}

func TestSendsToOneDeviceNeverOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{delay: time.Hour} // every send hangs until SendTimeout
		h := newHarness(t, storage.NewMemoryPersister(), device, true)
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(time.Minute)
		synctest.Wait()
		if device.Calls() < 3 || device.MaxInFlight() != 1 {
			t.Fatalf("calls=%d maxInFlight=%d", device.Calls(), device.MaxInFlight())
		}
		if d := h.delivery(t, "R1"); d.LastError == "" {
			t.Fatal("timed-out attempt left no error recorded")
		}
	})
}

func TestLeaseThenBackoffTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{delay: time.Hour}
		h := newHarness(t, storage.NewMemoryPersister(), device, true)
		h.startWorker(t)
		claimedAt := time.Now()
		h.book(t, "R1", ana)

		time.Sleep(time.Second)
		synctest.Wait()
		if d := h.delivery(t, "R1"); !d.LeaseUntil.Equal(claimedAt.Add(2 * testConfig.SendTimeout)) {
			t.Fatalf("lease: leaseUntil=%v, claimed at %v", d.LeaseUntil, claimedAt)
		}

		time.Sleep(testConfig.SendTimeout - time.Second)
		synctest.Wait()
		now := time.Now()
		d := h.delivery(t, "R1")
		if d.Attempts != 1 || d.LastError == "" {
			t.Fatalf("send did not time out and record: %+v", d)
		}
		lo, hi := now.Add(testConfig.BaseBackoff/2), now.Add(testConfig.BaseBackoff)
		if d.NextAttemptAt.Before(lo) || d.NextAttemptAt.After(hi) {
			t.Fatalf("backoff: nextAttemptAt=%v, want within [%v, %v]", d.NextAttemptAt, lo, hi)
		}
	})
}

// neverAcks makes the fake device fail every send in the test.
const neverAcks = 1 << 30

func TestFailedAttemptRetriesAfterBackoffNotAfterLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := service.DeliveryConfig{
			PollInterval: 50 * time.Millisecond,
			SendTimeout:  3 * time.Second,
			BaseBackoff:  100 * time.Millisecond,
			MaxBackoff:   200 * time.Millisecond,
			Concurrency:  4,
		}
		device := &fakeDevice{failFirst: 1}
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(time.Second) // well past the backoff, well inside the 2*SendTimeout lease
		synctest.Wait()
		if device.Calls() < 2 {
			t.Fatalf("calls=%d after 1s, want a retry within the backoff window (lease is %v)", device.Calls(), 2*cfg.SendTimeout)
		}
	})
}

var phaseConfig = service.DeliveryConfig{
	PollInterval:   100 * time.Millisecond,
	SendTimeout:    time.Second,
	BaseBackoff:    time.Second,
	MaxBackoff:     2 * time.Second,
	FastWindow:     time.Minute,
	SlowMaxBackoff: time.Minute,
	Concurrency:    4,
}

func TestRetriesStayWithinMaxBackoffInsideFastWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := phaseConfig
		device := &fakeDevice{failFirst: neverAcks}
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(cfg.FastWindow - 5*time.Second)
		synctest.Wait()
		times := device.Times()
		if len(times) < 10 {
			t.Fatalf("only %d attempts in the fast window", len(times))
		}
		for i := 1; i < len(times); i++ {
			if gap := times[i].Sub(times[i-1]); gap > cfg.MaxBackoff+cfg.PollInterval {
				t.Fatalf("gap %d is %v, want at most MaxBackoff %v", i, gap, cfg.MaxBackoff)
			}
		}
	})
}

func TestRetriesSlowDownAfterFastWindowWithoutRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := phaseConfig
		device := &fakeDevice{failFirst: neverAcks}
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.startWorker(t)
		start := time.Now()
		h.book(t, "R1", ana)

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		times := device.Times()
		slowGaps := 0
		for i := 1; i < len(times); i++ {
			if times[i-1].Sub(start) < cfg.FastWindow {
				continue
			}
			slowGaps++
			gap := times[i].Sub(times[i-1])
			if gap < cfg.SlowMaxBackoff/2 || gap > cfg.SlowMaxBackoff+cfg.PollInterval {
				t.Fatalf("slow-phase gap %d is %v, want within [%v, %v]", i, gap, cfg.SlowMaxBackoff/2, cfg.SlowMaxBackoff)
			}
		}
		if slowGaps < 3 {
			t.Fatalf("only %d slow-phase gaps in 10 minutes", slowGaps)
		}
	})
}

func TestZeroSlowMaxBackoffKeepsMaxBackoffAfterFastWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := phaseConfig
		cfg.SlowMaxBackoff = 0
		device := &fakeDevice{failFirst: neverAcks}
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(3 * cfg.FastWindow)
		synctest.Wait()
		times := device.Times()
		if len(times) < 60 {
			t.Fatalf("only %d attempts, want MaxBackoff pacing throughout", len(times))
		}
		for i := 1; i < len(times); i++ {
			if gap := times[i].Sub(times[i-1]); gap > cfg.MaxBackoff+cfg.PollInterval {
				t.Fatalf("gap %d is %v, want at most MaxBackoff %v", i, gap, cfg.MaxBackoff)
			}
		}
	})
}

func TestBackoffStaysWithinMaxForHugeAttemptCounts(t *testing.T) {
	for _, attempts := range []int{29, 30, 31, 63, 64, 1000, math.MaxInt32} {
		t.Run(strconv.Itoa(attempts), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				device := &fakeDevice{failFirst: neverAcks}
				h := newHarness(t, storage.NewMemoryPersister(), device, true)
				start := time.Now()
				h.book(t, "R1", ana)
				seed := func(b *domain.Booking) bool { b.Deliveries.App.Attempts = attempts; return true }
				if _, _, err := h.repo.Update(t.Context(), "R1", seed); err != nil {
					t.Fatal(err)
				}
				h.startWorker(t)

				time.Sleep(time.Millisecond)
				synctest.Wait()
				d := h.delivery(t, "R1")
				lo, hi := start.Add(testConfig.MaxBackoff/2), start.Add(testConfig.MaxBackoff)
				if device.Calls() != 1 || d.NextAttemptAt.Before(lo) || d.NextAttemptAt.After(hi) {
					t.Fatalf("calls=%d nextAttemptAt=%v, want within [%v, %v]", device.Calls(), d.NextAttemptAt, lo, hi)
				}
			})
		})
	}
}

var wakeConfig = service.DeliveryConfig{
	PollInterval:   100 * time.Millisecond,
	SendTimeout:    5 * time.Second,
	BaseBackoff:    time.Second,
	MaxBackoff:     2 * time.Second,
	FastWindow:     5 * time.Minute,
	SlowMaxBackoff: 15 * time.Minute,
	Concurrency:    4,
}

func TestRegisteringAfterLongOfflineDeliversWithinSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := wakeConfig
		device := &fakeDevice{}
		device.SetOffline(true)
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		device.onReceive = func(c domain.Confirmation) {
			if err := h.deliveries.Ack(context.Background(), c.Code); err != nil {
				t.Error(err)
			}
		}
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryPending {
			t.Fatalf("delivered while offline: %+v", d)
		}

		device.SetOffline(false)
		registeredAt := time.Now()
		h.register(t, ana, anaPhone)
		within := 2*cfg.PollInterval + time.Second
		time.Sleep(within)
		synctest.Wait()
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryDelivered || d.DeliveredAt.Sub(registeredAt) > within {
			t.Fatalf("not delivered within seconds of registering: %+v", d)
		}
	})
}

func TestRegisteringDuringSendNeverOverlapsAndRetriesRightAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := wakeConfig
		cfg.BaseBackoff, cfg.MaxBackoff = time.Minute, time.Minute
		const delay = 3 * time.Second
		device := &fakeDevice{delay: delay}
		device.SetOffline(true)
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.startWorker(t)
		start := time.Now()
		h.book(t, "R1", ana)

		time.Sleep(time.Second) // the first send is in flight
		synctest.Wait()
		h.register(t, ana, anaPhone)
		time.Sleep(5 * time.Second)
		synctest.Wait()

		times := device.Times()
		if len(times) < 2 {
			t.Fatalf("no retry after the failed send: %d sends", len(times))
		}
		if gap := times[1].Sub(start.Add(delay)); gap > 2*cfg.PollInterval {
			t.Fatalf("retry came %v after the failed send, want right after", gap)
		}
		if device.MaxInFlight() != 1 {
			t.Fatalf("maxInFlight=%d", device.MaxInFlight())
		}
	})
}

func TestRegisteringOneGuestDoesNotBringForwardAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := wakeConfig
		// Every gap is at least 30 min (half of the 1h cap), so Bob's natural retry cannot fall in the ~10 min watched.
		cfg.BaseBackoff, cfg.MaxBackoff, cfg.SlowMaxBackoff = time.Hour, time.Hour, time.Hour
		device := &fakeDevice{}
		device.SetOffline(true)
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		h.register(t, "bob@example.com", "http://bob-phone/notifications")
		h.startWorker(t)
		h.book(t, "R2", "bob@example.com")

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		callsBefore := device.Calls()

		h.register(t, ana, anaPhone)
		time.Sleep(2*cfg.PollInterval + time.Second)
		synctest.Wait()
		if d := h.delivery(t, "R2"); d.Status != domain.DeliveryPending || device.Calls() != callsBefore {
			t.Fatalf("bob's delivery moved: status %v, calls %d -> %d", d.Status, callsBefore, device.Calls())
		}
	})
}

func TestRegisteringWithDifferentlyWrittenAddressStillExpedites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := wakeConfig
		device := &fakeDevice{}
		device.SetOffline(true)
		h := newHarnessWith(t, storage.NewMemoryPersister(), device, true, cfg)
		device.onReceive = func(c domain.Confirmation) {
			if err := h.deliveries.Ack(context.Background(), c.Code); err != nil {
				t.Error(err)
			}
		}
		h.startWorker(t)
		h.book(t, "R1", ana)
		time.Sleep(10 * time.Minute)
		synctest.Wait()

		device.SetOffline(false)
		h.register(t, "  ANA@Example.com ", anaPhone)
		time.Sleep(2*cfg.PollInterval + time.Second)
		synctest.Wait()
		if d := h.delivery(t, "R1"); d.Status != domain.DeliveryDelivered {
			t.Fatalf("not expedited by a differently written address: %+v", d)
		}
	})
}

func TestEachGuestGetsTheirOwnDevice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{}
		h := newHarness(t, storage.NewMemoryPersister(), device, true)
		h.register(t, "bob@example.com", "http://bob-phone/notifications")
		h.startWorker(t)
		anas := h.book(t, "R1", ana)
		bobs := h.book(t, "R2", "Bob@Example.com")

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := device.SentTo(anas.Code); got != anaPhone {
			t.Errorf("ana's confirmation went to %q", got)
		}
		if got := device.SentTo(bobs.Code); got != "http://bob-phone/notifications" {
			t.Errorf("bob's confirmation went to %q", got)
		}
	})
}

func TestWaitsUntilGuestRegistersADevice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := &fakeDevice{}
		h := newHarness(t, storage.NewMemoryPersister(), device, false)
		h.startWorker(t)
		h.book(t, "R1", ana)

		time.Sleep(30 * time.Second)
		synctest.Wait()
		d := h.delivery(t, "R1")
		if device.Calls() != 0 || d.Attempts == 0 || !strings.Contains(d.LastError, "no registered device") {
			t.Fatalf("before registering: calls=%d delivery=%+v", device.Calls(), d)
		}

		h.register(t, ana, anaPhone)
		time.Sleep(time.Minute)
		synctest.Wait()
		if device.SentTo("aaaaa") != anaPhone {
			t.Fatal("not delivered after the guest registered a device")
		}
	})
}

func TestResumesPendingDeliveriesAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := storage.NewMemoryPersister()
		newHarness(t, p, &fakeDevice{}, true).book(t, "R1", ana) // stored, never sent: server "crashed"

		device := &fakeDevice{}
		h := newHarness(t, p, device, false) // device registration was persisted too
		h.startWorker(t)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if device.Calls() == 0 {
			t.Fatal("pending delivery not resumed after restart")
		}
	})
}

func TestAckIsIdempotent(t *testing.T) {
	h := newHarness(t, storage.NewMemoryPersister(), &fakeDevice{}, true)
	b := h.book(t, "R1", ana)
	for range 2 {
		if err := h.deliveries.Ack(t.Context(), b.Code); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.deliveries.Ack(t.Context(), "zzzzz"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown code: want ErrNotFound, got %v", err)
	}
}
