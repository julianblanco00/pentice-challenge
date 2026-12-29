package service_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

func newService(t *testing.T, gen domain.CodeGenerator) *service.BookingService {
	t.Helper()
	repo, err := repository.OpenBookingRepository(t.Context(), storage.NewMemoryPersister())
	if err != nil {
		t.Fatal(err)
	}
	return service.NewBookingService(repo, gen, time.Now, nil)
}

func fixedCodes(codes ...string) domain.CodeGenerator {
	var mu sync.Mutex
	i := 0
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		c := codes[i%len(codes)]
		i++
		return c, nil
	}
}

func TestCreateRetriesOnCodeCollision(t *testing.T) {
	svc := newService(t, fixedCodes("aaaaa", "aaaaa", "bbbbb"))
	ctx := t.Context()

	first, _, err := svc.Create(ctx, service.CreateBookingInput{ReservationID: "R1", Guest: "a@x.com"})
	if err != nil || first.Code != "aaaaa" {
		t.Fatalf("first: code=%q err=%v", first.Code, err)
	}
	second, created, err := svc.Create(ctx, service.CreateBookingInput{ReservationID: "R2", Guest: "b@x.com"})
	if err != nil || !created || second.Code != "bbbbb" {
		t.Fatalf("second: code=%q created=%v err=%v", second.Code, created, err)
	}
}

func TestCreateGivesUpWhenEveryCodeCollides(t *testing.T) {
	svc := newService(t, fixedCodes("aaaaa"))
	ctx := t.Context()
	if _, _, err := svc.Create(ctx, service.CreateBookingInput{ReservationID: "R1", Guest: "a"}); err != nil {
		t.Fatal(err)
	}
	_, _, err := svc.Create(ctx, service.CreateBookingInput{ReservationID: "R2", Guest: "b"})
	if !errors.Is(err, domain.ErrCodeSpaceExhausted) {
		t.Fatalf("want ErrCodeSpaceExhausted, got %v", err)
	}
}

// A fixed code makes the repeat collide on both reservation and code.
func TestCreateIsIdempotentPerReservation(t *testing.T) {
	svc := newService(t, fixedCodes("aaaaa"))
	ctx := t.Context()
	in := service.CreateBookingInput{ReservationID: "R1", Guest: "a@x.com"}

	first, created1, err := svc.Create(ctx, in)
	if err != nil || !created1 {
		t.Fatalf("first: created=%v err=%v", created1, err)
	}
	again, created2, err := svc.Create(ctx, in)
	if err != nil || created2 {
		t.Fatalf("again: created=%v err=%v", created2, err)
	}
	if again.Code != first.Code {
		t.Fatalf("got a second code %q for the same reservation (first %q)", again.Code, first.Code)
	}
}

// Tiny code space under concurrency: no code may be handed out twice.
func TestConcurrentCreatesNeverShareACode(t *testing.T) {
	svc := newService(t, fixedCodes("aaaaa", "bbbbb", "ccccc", "ddddd", "eeeee"))
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]string{}
	for i := range 5 {
		wg.Go(func() {
			id := string(rune('A' + i))
			b, _, err := svc.Create(t.Context(), service.CreateBookingInput{ReservationID: id, Guest: "g"})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if other, dup := seen[b.Code]; dup {
				t.Errorf("code %s given to %s and %s", b.Code, other, id)
			}
			seen[b.Code] = id
		})
	}
	wg.Wait()
}

func TestConcurrentCreatesForOneReservationShareABooking(t *testing.T) {
	svc := newService(t, fixedCodes("aaaaa"))
	var wg sync.WaitGroup
	created := make(chan bool, 10)
	for range 10 {
		wg.Go(func() {
			b, c, err := svc.Create(t.Context(), service.CreateBookingInput{ReservationID: "R1", Guest: "g"})
			if err != nil || b.Code != "aaaaa" {
				t.Errorf("code=%q err=%v", b.Code, err)
			}
			created <- c
		})
	}
	wg.Wait()
	close(created)
	n := 0
	for c := range created {
		if c {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want exactly 1 creation, got %d", n)
	}
}
