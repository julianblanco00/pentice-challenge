package repository_test

import (
	"errors"
	"testing"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/storage"
)

func TestDeviceRegistration(t *testing.T) {
	ctx := t.Context()
	p := storage.NewFilePersister(t.TempDir())
	repo, err := repository.OpenDeviceRepository(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByGuest(ctx, "ana@example.com"); !errors.Is(err, domain.ErrNoDevice) {
		t.Fatalf("want ErrNoDevice, got %v", err)
	}
	for _, endpoint := range []string{"http://old", "http://new"} {
		if err := repo.Save(ctx, domain.Device{Guest: "Ana@Example.com", Endpoint: endpoint}); err != nil {
			t.Fatal(err)
		}
	}

	reopened, err := repository.OpenDeviceRepository(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := reopened.FindByGuest(ctx, " ana@example.com"); err != nil || d.Endpoint != "http://new" {
		t.Fatalf("want latest device after restart, got %+v %v", d, err)
	}
}
