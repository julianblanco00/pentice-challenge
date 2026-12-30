package notifier

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"pentice-booking/internal/domain"
)

// ProviderClient sends SMS and email through a provider's HTTP API (simulated by internal/provider).
type ProviderClient struct {
	baseURL string
	client  *http.Client
}

func NewProviderClient(baseURL string) *ProviderClient {
	return &ProviderClient{baseURL: baseURL, client: &http.Client{}}
}

type SendRequest struct {
	Channel        domain.Channel `json:"channel"`
	To             string         `json:"to"`
	Body           string         `json:"body"`
	StatusCallback string         `json:"statusCallback"`
}

// retryable4xx are client errors that can pass: auth (a key being rotated), timeouts and throttling.
var retryable4xx = []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests}

// Send returns the provider's message id. Any other 4xx means the provider will never take this
// message (domain.ErrMessageRejected); anything else failed may be retried.
func (p *ProviderClient) Send(ctx context.Context, ch domain.Channel, to, body, callback string) (string, error) {
	resp, err := postJSON(ctx, p.client, p.baseURL+"/messages", SendRequest{Channel: ch, To: to, Body: body, StatusCallback: callback})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 4 && !slices.Contains(retryable4xx, resp.StatusCode):
		return "", fmt.Errorf("%w: provider responded %s", domain.ErrMessageRejected, resp.Status)
	case resp.StatusCode/100 != 2:
		return "", fmt.Errorf("provider responded %s", resp.Status)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil || created.ID == "" {
		return "", fmt.Errorf("provider response without a message id: %v", err)
	}
	return created.ID, nil
}
