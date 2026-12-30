// Package app wires every layer together. Used by cmd/server and by the end-to-end tests.
package app

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"pentice-booking/internal/controller"
	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
	"pentice-booking/internal/repository"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

type App struct {
	Handler    http.Handler
	Deliveries *service.DeliveryService
	Bookings   *repository.BookingRepository
}

// Providers is how to reach the SMS/email provider: its API, and the secret it signs receipts with.
type Providers struct {
	URL    string
	Secret []byte
}

func New(ctx context.Context, p storage.Persister, cfg service.DeliveryConfig, providers Providers, log *slog.Logger) (*App, error) {
	bookingRepo, err := repository.OpenBookingRepository(ctx, p)
	if err != nil {
		return nil, err
	}
	deviceRepo, err := repository.OpenDeviceRepository(ctx, p)
	if err != nil {
		return nil, err
	}

	deliveries := service.NewDeliveryService(bookingRepo, deviceRepo, notifier.NewWebhook(), notifier.NewProviderClient(providers.URL), cfg, log, time.Now)
	bookings := service.NewBookingService(bookingRepo, domain.RandomCode, time.Now, deliveries.Wake)
	devices := service.NewDeviceService(deviceRepo, deliveries.Expedite, log, time.Now)

	return &App{
		Handler: controller.NewRouter(
			controller.NewBookingController(bookings, controller.NewMissLimiter(10, time.Minute, time.Now), log),
			controller.NewDeliveryController(deliveries, providers.Secret, log),
			controller.NewDeviceController(devices, log),
		),
		Deliveries: deliveries,
		Bookings:   bookingRepo,
	}, nil
}
