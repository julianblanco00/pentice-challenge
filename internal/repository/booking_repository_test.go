package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/storage"
)

func openRepo(t *testing.T, p storage.Persister) *repository.BookingRepository {
	t.Helper()
	repo, err := repository.OpenBookingRepository(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestUniqueness(t *testing.T) {
	ctx := t.Context()
	repo := openRepo(t, storage.NewMemoryPersister())
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, domain.Booking{Code: "bbbbb", ReservationID: "R1"}); !errors.Is(err, domain.ErrReservationExists) {
		t.Fatalf("want ErrReservationExists, got %v", err)
	}
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R2"}); !errors.Is(err, domain.ErrCodeTaken) {
		t.Fatalf("want ErrCodeTaken, got %v", err)
	}
	if got, err := repo.FindByCode(ctx, "aaaaa"); err != nil || got.ReservationID != "R1" {
		t.Fatalf("FindByCode: %+v %v", got, err)
	}
	if _, err := repo.FindByReservation(ctx, "R2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("rejected booking was stored: %v", err)
	}
}

type failingPersister struct{ storage.Persister }

func (failingPersister) Save(context.Context, string, []byte) error { return errors.New("disk full") }

func TestFailedCreateKeepsPreviousState(t *testing.T) {
	ctx := t.Context()
	repo := openRepo(t, failingPersister{storage.NewMemoryPersister()})
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1"}); err == nil {
		t.Fatal("want error from failing persister")
	}
	if _, err := repo.FindByReservation(ctx, "R1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("booking kept after failed save")
	}
	if _, err := repo.FindByCode(ctx, "aaaaa"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("code kept after failed save")
	}
}

func TestCancelledContextStoresNothing(t *testing.T) {
	repo := openRepo(t, storage.NewMemoryPersister())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if _, err := repo.FindByReservation(t.Context(), "R1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("cancelled create was stored")
	}
}

// Reopening on the same persister simulates a restart.
func TestSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	p := storage.NewFilePersister(t.TempDir())
	if err := openRepo(t, p).Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1", Guest: "ana"}); err != nil {
		t.Fatal(err)
	}
	reopened := openRepo(t, p)
	if got, err := reopened.FindByCode(ctx, "aaaaa"); err != nil || got.Guest != "ana" {
		t.Fatalf("after restart: %+v %v", got, err)
	}
	if err := reopened.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R2"}); !errors.Is(err, domain.ErrCodeTaken) {
		t.Fatalf("code index lost after restart: %v", err)
	}
}

func TestUpdateAndListDue(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	repo := openRepo(t, storage.NewMemoryPersister())
	for id, next := range map[string]time.Time{"due": now, "later": now.Add(time.Hour)} {
		b := domain.Booking{Code: id[:1] + "aaaa", ReservationID: id, Deliveries: domain.Deliveries{App: domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: next}}}
		if err := repo.Create(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	due, err := repo.ListDueDeliveries(ctx, now)
	if err != nil || len(due) != 1 || due[0].ReservationID != "due" {
		t.Fatalf("due: %+v %v", due, err)
	}

	if _, changed, err := repo.Update(ctx, "due", func(b *domain.Booking) bool {
		b.Deliveries.App.Status = domain.DeliveryDelivered
		return true
	}); err != nil || !changed {
		t.Fatalf("update: %v %v", changed, err)
	}
	if due, _ := repo.ListDueDeliveries(ctx, now); len(due) != 0 {
		t.Fatalf("delivered booking still due: %+v", due)
	}

	if _, changed, err := repo.Update(ctx, "later", func(b *domain.Booking) bool {
		b.Deliveries.App.Attempts = 99
		return false
	}); err != nil || changed {
		t.Fatalf("want no change and no error, got %v %v", changed, err)
	}
	if b, _ := repo.FindByReservation(ctx, "later"); b.Deliveries.App.Attempts != 0 {
		t.Fatal("aborted update was applied")
	}
}

func TestFailedUpdateKeepsPreviousState(t *testing.T) {
	ctx := t.Context()
	p := &toggledPersister{Persister: storage.NewMemoryPersister()}
	repo := openRepo(t, p)
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1"}); err != nil {
		t.Fatal(err)
	}
	p.fail = true
	if _, _, err := repo.Update(ctx, "R1", func(b *domain.Booking) bool {
		b.Deliveries.App.Attempts = 1
		return true
	}); err == nil {
		t.Fatal("want save error")
	}
	if b, _ := repo.FindByReservation(ctx, "R1"); b.Deliveries.App.Attempts != 0 {
		t.Fatal("failed update kept in memory")
	}
}

func TestUpdateByCode(t *testing.T) {
	ctx := t.Context()
	repo := openRepo(t, storage.NewMemoryPersister())
	if err := repo.Create(ctx, domain.Booking{Code: "aaaaa", ReservationID: "R1"}); err != nil {
		t.Fatal(err)
	}
	b, changed, err := repo.UpdateByCode(ctx, "aaaaa", func(b *domain.Booking) bool {
		b.Deliveries.App.Attempts = 3
		return true
	})
	if err != nil || !changed || b.Deliveries.App.Attempts != 3 {
		t.Fatalf("update: %+v %v %v", b, changed, err)
	}
	if got, _ := repo.FindByReservation(ctx, "R1"); got.Deliveries.App.Attempts != 3 {
		t.Fatal("update by code not stored")
	}
	if _, _, err := repo.UpdateByCode(ctx, "zzzzz", func(*domain.Booking) bool { return true }); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

type toggledPersister struct {
	storage.Persister
	fail bool
}

func (p *toggledPersister) Save(ctx context.Context, table string, data []byte) error {
	if p.fail {
		return errors.New("disk full")
	}
	return p.Persister.Save(ctx, table, data)
}

// Bookings saved before there were channels keep delivering, in the app.
func TestBookingsSavedBeforeChannelsAreUpgradedOnLoad(t *testing.T) {
	p := storage.NewMemoryPersister()
	legacy := `{"R1":{"confirmationCode":"aaaaa","reservationId":"R1","guest":"ana@example.com","delivery":{"status":"pending","attempts":3}}}`
	if err := p.Save(t.Context(), "bookings", []byte(legacy)); err != nil {
		t.Fatal(err)
	}
	b, err := openRepo(t, p).FindByReservation(t.Context(), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if b.Deliveries.App.Status != domain.DeliveryPending || b.Deliveries.App.Attempts != 3 {
		t.Fatalf("not upgraded: %+v", b)
	}
}
