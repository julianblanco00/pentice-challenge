package notifier_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
)

func TestOnlyFinalClientErrorsRejectTheMessage(t *testing.T) {
	for status, final := range map[int]bool{
		http.StatusBadRequest: true, http.StatusNotFound: true, http.StatusUnprocessableEntity: true,
		http.StatusTooManyRequests: false, http.StatusUnauthorized: false, http.StatusForbidden: false,
		http.StatusRequestTimeout: false, http.StatusServiceUnavailable: false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		_, err := notifier.NewProviderClient(srv.URL).Send(t.Context(), domain.ChannelSMS, "+5491111111111", "hi", "http://cb")
		srv.Close()
		if err == nil || errors.Is(err, domain.ErrMessageRejected) != final {
			t.Errorf("%d: want final=%v, got %v", status, final, err)
		}
	}
}
