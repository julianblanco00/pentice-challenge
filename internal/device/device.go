package device

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"pentice-booking/internal/domain"
)

// Acker tells the server a confirmation arrived.
type Acker func(ctx context.Context, code string) error

type Device struct {
	inbox   *Inbox
	ack     Acker
	dropAck func() bool // chaos: simulate the ack getting lost
	log     *slog.Logger
	online  atomic.Bool
	acks    sync.WaitGroup
}

func New(inbox *Inbox, ack Acker, dropAck func() bool, log *slog.Logger) *Device {
	d := &Device{inbox: inbox, ack: ack, dropAck: dropAck, log: log}
	d.online.Store(true)
	return d
}

// SetOnline simulates losing and regaining connectivity.
func (d *Device) SetOnline(online bool) {
	d.online.Store(online)
	d.log.Info("connectivity changed", "online", online)
}

func (d *Device) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /notifications", d.receive)
	mux.HandleFunc("GET /inbox", d.listInbox)
	return mux
}

// Close waits for in-flight acks.
func (d *Device) Close() { d.acks.Wait() }

func (d *Device) receive(w http.ResponseWriter, r *http.Request) {
	if !d.online.Load() {
		dropConnection(w)
		return
	}
	var c domain.Confirmation
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil || !domain.ValidCode(c.Code) {
		http.Error(w, "invalid confirmation", http.StatusBadRequest)
		return
	}

	isNew, err := d.inbox.Receive(r.Context(), c, time.Now())
	if err != nil {
		d.log.Error("could not store notification", "err", err)
		http.Error(w, "storage error", http.StatusInternalServerError) // no ack: server will retry
		return
	}
	if isNew {
		d.log.Info("NEW notification shown to guest", "code", c.Code, "reservationId", c.ReservationID)
	} else {
		d.log.Info("duplicate suppressed, re-acking", "code", c.Code)
	}
	w.WriteHeader(http.StatusAccepted)

	// Ack on every arrival: if a duplicate came in, the previous ack was probably lost.
	d.acks.Go(func() { d.sendAck(c.Code) })
}

func (d *Device) sendAck(code string) {
	if d.dropAck != nil && d.dropAck() {
		d.log.Warn("ack lost (simulated)", "code", code)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := d.ack(ctx, code); err != nil {
		d.log.Warn("ack failed, server will resend", "code", code, "err", err)
		return
	}
	d.log.Info("ack sent", "code", code)
}

func (d *Device) listInbox(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(d.inbox.List())
}

// dropConnection closes the socket without a response, like a phone losing signal.
func dropConnection(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			conn.Close()
			return
		}
	}
	http.Error(w, "offline", http.StatusServiceUnavailable)
}

// HTTPAcker acks by calling the booking server.
func HTTPAcker(serverURL string) Acker {
	client := &http.Client{}
	return func(ctx context.Context, code string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/deliveries/"+code+"/ack", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("server responded %s", resp.Status)
		}
		return nil
	}
}

// Register tells the server where this device receives confirmations for guest.
func Register(ctx context.Context, serverURL, guest, endpoint string) error {
	body, err := json.Marshal(map[string]string{"guest": guest, "endpoint": endpoint})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, serverURL+"/devices", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server responded %s", resp.Status)
	}
	return nil
}
