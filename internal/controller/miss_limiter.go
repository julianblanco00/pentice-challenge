package controller

import (
	"sync"
	"time"
)

// MissLimiter blocks a client that looks up too many unknown codes in a fixed window, to slow down code guessing.
type MissLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	now       func() time.Time
	byClient  map[string]missWindow
	lastPrune time.Time
}

type missWindow struct {
	start  time.Time
	misses int
}

func NewMissLimiter(limit int, window time.Duration, now func() time.Time) *MissLimiter {
	return &MissLimiter{limit: limit, window: window, now: now, byClient: map[string]missWindow{}}
}

// Blocked reports whether the client has used up its misses, and for how long it stays blocked.
func (l *MissLimiter) Blocked(client string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.current(client)
	if !ok || w.misses < l.limit {
		return 0, false
	}
	return w.start.Add(l.window).Sub(l.now()), true
}

func (l *MissLimiter) Miss(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	w, ok := l.current(client)
	if !ok {
		w = missWindow{start: l.now()}
	}
	w.misses++
	l.byClient[client] = w
}

func (l *MissLimiter) current(client string) (missWindow, bool) {
	w, ok := l.byClient[client]
	return w, ok && l.now().Sub(w.start) < l.window
}

// prune drops expired windows at most once per window, so the map only holds recently active clients.
func (l *MissLimiter) prune() {
	now := l.now()
	if now.Sub(l.lastPrune) < l.window {
		return
	}
	for client, w := range l.byClient {
		if now.Sub(w.start) >= l.window {
			delete(l.byClient, client)
		}
	}
	l.lastPrune = now
}
