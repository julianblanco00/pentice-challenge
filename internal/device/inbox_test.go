package device_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pentice-booking/internal/device"
	"pentice-booking/internal/domain"
	"pentice-booking/internal/storage"
)

var confirmation = domain.Confirmation{Code: "a2b34", ReservationID: "R123", Guest: "ana@example.com"}

func openInbox(t *testing.T, p storage.Persister) *device.Inbox {
	t.Helper()
	in, err := device.OpenInbox(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestDuplicateIsNotNew(t *testing.T) {
	in := openInbox(t, storage.NewMemoryPersister())
	first, err := in.Receive(t.Context(), confirmation, time.Now())
	if err != nil || !first {
		t.Fatalf("first: new=%v err=%v", first, err)
	}
	altered := confirmation
	altered.ReservationID = "TAMPERED"
	again, err := in.Receive(t.Context(), altered, time.Now())
	if err != nil || again {
		t.Fatalf("duplicate: new=%v err=%v", again, err)
	}
	if list := in.List(); len(list) != 1 || list[0].Confirmation != confirmation {
		t.Fatalf("want only the original, got %+v", list)
	}
}

func TestConcurrentDuplicatesOnlyOneWins(t *testing.T) {
	in := openInbox(t, storage.NewMemoryPersister())
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			isNew, err := in.Receive(t.Context(), confirmation, time.Now())
			if err != nil {
				t.Error(err)
			}
			if isNew {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || len(in.List()) != 1 {
		t.Fatalf("wins=%d notifications=%d", wins.Load(), len(in.List()))
	}
}

// A device restart must not show an old confirmation again.
func TestInboxSurvivesRestart(t *testing.T) {
	p := storage.NewFilePersister(t.TempDir())
	if _, err := openInbox(t, p).Receive(t.Context(), confirmation, time.Now()); err != nil {
		t.Fatal(err)
	}
	isNew, err := openInbox(t, p).Receive(t.Context(), confirmation, time.Now())
	if err != nil || isNew {
		t.Fatalf("after restart: new=%v err=%v", isNew, err)
	}
}

type failingPersister struct{ storage.Persister }

func (failingPersister) Save(context.Context, string, []byte) error { return errors.New("disk full") }

// If it can't be stored it isn't shown, so the next resend can still be the first.
func TestFailedSaveIsNotRecorded(t *testing.T) {
	in := openInbox(t, failingPersister{storage.NewMemoryPersister()})
	if _, err := in.Receive(t.Context(), confirmation, time.Now()); err == nil {
		t.Fatal("want save error")
	}
	if len(in.List()) != 0 {
		t.Fatal("unsaved notification kept")
	}
}
