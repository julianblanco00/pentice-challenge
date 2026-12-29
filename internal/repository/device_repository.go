package repository

import (
	"context"
	"encoding/json"
	"fmt"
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
	data, err := p.Load(ctx, devicesTable)
	if err != nil {
		return nil, fmt.Errorf("load devices: %w", err)
	}
	if data != nil {
		if err := json.Unmarshal(data, &r.byGuest); err != nil {
			return nil, fmt.Errorf("decode devices: %w", err)
		}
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
	key := domain.GuestKey(d.Guest)
	old, had := r.byGuest[key]
	r.byGuest[key] = d

	data, err := json.MarshalIndent(r.byGuest, "", "  ")
	if err == nil {
		err = r.persister.Save(ctx, devicesTable, data)
	}
	if err != nil {
		if had {
			r.byGuest[key] = old
		} else {
			delete(r.byGuest, key)
		}
		return fmt.Errorf("save devices: %w", err)
	}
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
