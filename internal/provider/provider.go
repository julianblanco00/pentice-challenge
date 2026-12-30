// Package provider simulates the third party behind SMS and email, like Twilio or SendGrid.
// It accepts a message, delivers it to the recipient's inbox (holding it while the recipient
// is unreachable, like a carrier's store-and-forward), and reports the outcome to the
// sender's status callback, signed. Once accepted, a message can't be recalled.
package provider

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
)

type RecipientState string

const (
	Reachable   RecipientState = "reachable"
	Unreachable RecipientState = "unreachable" // phone off: messages are held
	Invalid     RecipientState = "invalid"     // no such number or mailbox: reported undelivered
)

type Message struct {
	ID          string         `json:"id"`
	Channel     domain.Channel `json:"channel"`
	To          string         `json:"to"`
	Body        string         `json:"body"`
	DeliveredAt time.Time      `json:"deliveredAt"`
	callback    string
}

type Provider struct {
	secret []byte
	client *http.Client
	log    *slog.Logger
	ctx    context.Context
	stop   context.CancelFunc
	sends  sync.WaitGroup

	mu     sync.Mutex
	held   map[string][]Message // recipient -> accepted, not delivered yet
	inbox  map[string][]Message // recipient -> delivered
	states map[string]RecipientState
}

func New(secret []byte, log *slog.Logger) *Provider {
	ctx, stop := context.WithCancel(context.Background())
	return &Provider{
		secret: secret, client: &http.Client{Timeout: 5 * time.Second}, log: log, ctx: ctx, stop: stop,
		held: map[string][]Message{}, inbox: map[string][]Message{}, states: map[string]RecipientState{},
	}
}

// Close stops retrying receipts and waits for the ones in flight.
func (p *Provider) Close() {
	p.stop()
	p.sends.Wait()
}

func (p *Provider) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /messages", p.accept)
	mux.HandleFunc("GET /inbox/{channel}/{to}", p.listInbox)
	mux.HandleFunc("PUT /recipients/{channel}/{to}", p.setRecipient)
	return mux
}

func key(ch domain.Channel, to string) string { return string(ch) + ":" + to }

func (p *Provider) accept(w http.ResponseWriter, r *http.Request) {
	var req notifier.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.To == "" || req.Body == "" || req.StatusCallback == "" ||
		(req.Channel != domain.ChannelSMS && req.Channel != domain.ChannelEmail) {
		http.Error(w, "invalid message", http.StatusBadRequest)
		return
	}
	m := Message{ID: string(req.Channel) + "_" + rand.Text(), Channel: req.Channel, To: req.To, Body: req.Body, callback: req.StatusCallback}
	p.log.Info("message accepted", "id", m.ID, "channel", m.Channel, "to", m.To)

	p.mu.Lock()
	k := key(m.Channel, m.To)
	p.held[k] = append(p.held[k], m)
	p.mu.Unlock()
	p.flush(k)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": m.ID})
}

// SetState changes how a recipient behaves; making it reachable delivers what was held.
func (p *Provider) SetState(ch domain.Channel, to string, s RecipientState) {
	p.mu.Lock()
	p.states[key(ch, to)] = s
	p.mu.Unlock()
	p.log.Info("recipient state changed", "channel", ch, "to", to, "state", s)
	p.flush(key(ch, to))
}

// Inbox returns what the recipient received, oldest first.
func (p *Provider) Inbox(ch domain.Channel, to string) []Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.inbox[key(ch, to)])
}

// flush delivers (or fails) what is held for a recipient, unless it is unreachable.
func (p *Provider) flush(k string) {
	p.mu.Lock()
	state := cmp.Or(p.states[k], Reachable)
	if state == Unreachable {
		p.mu.Unlock()
		return
	}
	msgs := p.held[k]
	delete(p.held, k)
	status := notifier.ReceiptUndelivered
	if state == Reachable {
		now := time.Now().UTC()
		for i := range msgs {
			msgs[i].DeliveredAt = now
		}
		p.inbox[k] = append(p.inbox[k], msgs...)
		status = notifier.ReceiptDelivered
	}
	p.mu.Unlock()

	for _, m := range msgs {
		p.log.Info("message "+string(status), "id", m.ID, "to", m.To)
		p.sends.Go(func() { p.report(m.callback, notifier.Receipt{ID: m.ID, Status: status}) })
	}
}

// report posts a signed receipt, retrying with backoff until the sender answers 2xx, like real providers' webhooks.
func (p *Provider) report(callback string, rc notifier.Receipt) {
	body, _ := json.Marshal(rc)
	signature := notifier.Sign(p.secret, body)
	for wait := 200 * time.Millisecond; ; wait = min(2*wait, 30*time.Second) {
		req, err := http.NewRequestWithContext(p.ctx, http.MethodPost, callback, bytes.NewReader(body))
		if err != nil {
			p.log.Error("bad status callback", "url", callback, "err", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(notifier.SignatureHeader, signature)
		resp, err := p.client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return
			}
		}
		p.log.Warn("receipt not accepted, retrying", "id", rc.ID, "err", err, "in", wait)
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (p *Provider) listInbox(w http.ResponseWriter, r *http.Request) {
	msgs := p.Inbox(domain.Channel(r.PathValue("channel")), r.PathValue("to"))
	if msgs == nil {
		msgs = []Message{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(msgs)
}

func (p *Provider) setRecipient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State RecipientState `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !slices.Contains([]RecipientState{Reachable, Unreachable, Invalid}, req.State) {
		http.Error(w, `state must be "reachable", "unreachable" or "invalid"`, http.StatusBadRequest)
		return
	}
	p.SetState(domain.Channel(r.PathValue("channel")), r.PathValue("to"), req.State)
	w.WriteHeader(http.StatusNoContent)
}
