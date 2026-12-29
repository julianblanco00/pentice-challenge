package service

import (
	"context"
	"log/slog"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
)

type DeviceService struct {
	repo         *repository.DeviceRepository
	onRegistered func(ctx context.Context, guest string) error
	log          *slog.Logger
	now          func() time.Time
}

// NewDeviceService takes an optional onRegistered callback, run after a device is saved.
func NewDeviceService(repo *repository.DeviceRepository, onRegistered func(ctx context.Context, guest string) error, log *slog.Logger, now func() time.Time) *DeviceService {
	return &DeviceService{repo: repo, onRegistered: onRegistered, log: log, now: now}
}

// Register expects validated input. Registering is the device's sign of life: the guest's
// pending deliveries are made due right away. A failing callback is logged, not returned,
// because the device is saved and the slow retries remain as a safety net.
func (s *DeviceService) Register(ctx context.Context, guest, endpoint string) (domain.Device, error) {
	d := domain.Device{Guest: guest, Endpoint: endpoint, RegisteredAt: s.now().UTC()}
	if err := s.repo.Save(ctx, d); err != nil {
		return d, err
	}
	if s.onRegistered != nil {
		if err := s.onRegistered(ctx, guest); err != nil {
			s.log.Error("wake deliveries after registration", "guest", guest, "err", err)
		}
	}
	return d, nil
}
