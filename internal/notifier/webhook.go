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
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", c.Code)

	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("device responded %s", resp.Status)
	}
	return nil
}
