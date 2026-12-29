package service_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"pentice-booking/internal/repository"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

func TestRegisterSucceedsAndSavesDeviceWhenCallbackFails(t *testing.T) {
	repo, err := repository.OpenDeviceRepository(t.Context(), storage.NewMemoryPersister())
	if err != nil {
		t.Fatal(err)
	}
	failing := func(context.Context, string) error { return errors.New("boom") }
	svc := service.NewDeviceService(repo, failing, slog.New(slog.DiscardHandler), time.Now)

	if _, err := svc.Register(t.Context(), ana, anaPhone); err != nil {
		t.Fatalf("register failed because of the callback: %v", err)
	}
	got, err := repo.FindByGuest(t.Context(), ana)
	if err != nil || got.Endpoint != anaPhone {
		t.Fatalf("device not saved: %+v, %v", got, err)
	}
}
