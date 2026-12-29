package repository

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/storage"
)

const devicesTable = "devices"

type DeviceRepository struct {
	persister storage.Persister

	mu      sync.RWMutex
	byGuest map[string]domain.Device // GuestKey -> device
}

func OpenDeviceRepository(ctx context.Context, p storage.Persister) (*DeviceRepository, error) {
	r := &DeviceRepository{persister: p, byGuest: map[string]domain.Device{}}
	if err := storage.LoadJSON(ctx, p, devicesTable, &r.byGuest); err != nil {
		return nil, fmt.Errorf("load devices: %w", err)
	}
	return r, nil
}

// Save registers d for its guest, replacing any previous device.
func (r *DeviceRepository) Save(ctx context.Context, d domain.Device) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	next := maps.Clone(r.byGuest)
	next[domain.GuestKey(d.Guest)] = d
	if err := storage.SaveJSON(ctx, r.persister, devicesTable, next); err != nil {
		return fmt.Errorf("save devices: %w", err)
	}
	r.byGuest = next
	return nil
}

func (r *DeviceRepository) FindByGuest(ctx context.Context, guest string) (domain.Device, error) {
	if err := ctx.Err(); err != nil {
		return domain.Device{}, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.byGuest[domain.GuestKey(guest)]
	if !ok {
		return domain.Device{}, domain.ErrNoDevice
	}
	return d, nil
}
