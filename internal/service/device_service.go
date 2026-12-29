package service

import (
	"context"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/repository"
)

type DeviceService struct {
	repo *repository.DeviceRepository
	now  func() time.Time
}

func NewDeviceService(repo *repository.DeviceRepository, now func() time.Time) *DeviceService {
	return &DeviceService{repo: repo, now: now}
}

// Register expects validated input. Pending deliveries reach the new device on their next retry.
func (s *DeviceService) Register(ctx context.Context, guest, endpoint string) (domain.Device, error) {
	d := domain.Device{Guest: guest, Endpoint: endpoint, RegisteredAt: s.now().UTC()}
	return d, s.repo.Save(ctx, d)
}
