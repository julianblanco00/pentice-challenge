// Package device simulates the guest's phone: it receives confirmations and acks them.
package device

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/storage"
)

const inboxTable = "inbox"

type Notification struct {
	Confirmation domain.Confirmation `json:"confirmation"`
	ReceivedAt   time.Time           `json:"receivedAt"`
}

// Inbox keeps one notification per confirmation code. Duplicates are dropped,
// so the guest sees each confirmation once however many times it is sent.
type Inbox struct {
	persister storage.Persister
	mu        sync.Mutex
	byCode    map[string]Notification
}

func OpenInbox(ctx context.Context, p storage.Persister) (*Inbox, error) {
	in := &Inbox{persister: p, byCode: map[string]Notification{}}
	data, err := p.Load(ctx, inboxTable)
	if err != nil {
		return nil, fmt.Errorf("load inbox: %w", err)
	}
	if data != nil {
		if err := json.Unmarshal(data, &in.byCode); err != nil {
			return nil, fmt.Errorf("decode inbox: %w", err)
		}
	}
	return in, nil
}

// Receive stores c and returns true only the first time its code arrives.
// Check and insert share one lock, so concurrent duplicates can't both win.
func (in *Inbox) Receive(ctx context.Context, c domain.Confirmation, now time.Time) (bool, error) {
	in.mu.Lock()
	defer in.mu.Unlock()

	if _, seen := in.byCode[c.Code]; seen {
		return false, nil
	}
	in.byCode[c.Code] = Notification{Confirmation: c, ReceivedAt: now.UTC()}
	data, err := json.MarshalIndent(in.byCode, "", "  ")
	if err == nil {
		err = in.persister.Save(ctx, inboxTable, data)
	}
	if err != nil {
		delete(in.byCode, c.Code)
		return false, fmt.Errorf("save inbox: %w", err)
	}
	return true, nil
}

// List returns the guest's notifications, oldest first.
func (in *Inbox) List() []Notification {
	in.mu.Lock()
	defer in.mu.Unlock()
	list := make([]Notification, 0, len(in.byCode))
	for _, n := range in.byCode {
		list = append(list, n)
	}
	slices.SortFunc(list, func(a, b Notification) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return list
}
