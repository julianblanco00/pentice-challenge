// Package notifier holds the delivery channels. Webhook simulates a push provider.
package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"pentice-booking/internal/domain"
)

type Webhook struct {
	client *http.Client
}

// NewWebhook returns a notifier that POSTs to each device's endpoint. Timeouts come from the caller's context.
func NewWebhook() *Webhook {
	return &Webhook{client: &http.Client{}}
}

func (w *Webhook) Notify(ctx context.Context, endpoint string, c domain.Confirmation) error {
	resp, err := postJSON(ctx, w.client, endpoint, c)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("device responded %s", resp.Status)
	}
	return nil
}

// postJSON POSTs v as JSON. The caller closes the body.
func postJSON(ctx context.Context, client *http.Client, url string, v any) (*http.Response, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	// Drain what the caller doesn't read, so the connection can be reused.
	resp.Body = drainOnClose{resp.Body}
	return resp, nil
}

type drainOnClose struct{ io.ReadCloser }

func (d drainOnClose) Close() error {
	_, _ = io.Copy(io.Discard, d.ReadCloser)
	return d.ReadCloser.Close()
}
