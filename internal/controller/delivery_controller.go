package controller

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/notifier"
	"pentice-booking/internal/service"
)

type DeliveryController struct {
	svc           *service.DeliveryService
	receiptSecret []byte
	log           *slog.Logger
}

func NewDeliveryController(svc *service.DeliveryService, receiptSecret []byte, log *slog.Logger) *DeliveryController {
	return &DeliveryController{svc: svc, receiptSecret: receiptSecret, log: log}
}

// Ack is called by the guest's app. Knowing the code proves the confirmation arrived.
func (c *DeliveryController) Ack(w http.ResponseWriter, r *http.Request) {
	code := domain.NormalizeCode(r.PathValue("code"))
	if !domain.ValidCode(code) {
		writeError(w, http.StatusBadRequest, "invalid confirmation code")
		return
	}
	err := c.svc.Ack(r.Context(), code)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown confirmation code")
	case err != nil:
		c.log.Error("ack failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": string(domain.DeliveryDelivered)})
	}
}

// Receipt is the SMS/email provider's status callback. It must be signed, or anyone could
// mark a confirmation delivered. A receipt for an unknown, old or repeated message still gets
// 200, because providers retry anything else.
func (c *DeliveryController) Receipt(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body too large")
		return
	}
	if !notifier.VerifySignature(c.receiptSecret, body, r.Header.Get(notifier.SignatureHeader)) {
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	var rc notifier.Receipt
	if err := json.Unmarshal(body, &rc); err != nil || rc.ID == "" || (rc.Status != notifier.ReceiptDelivered && rc.Status != notifier.ReceiptUndelivered) {
		writeError(w, http.StatusBadRequest, "invalid receipt")
		return
	}
	err = c.svc.Receipt(r.Context(), r.PathValue("reservationId"), rc.ID, rc.Status == notifier.ReceiptDelivered)
	switch {
	case errors.Is(err, domain.ErrSendInProgress):
		w.Header().Set("Retry-After", retryAfterSendSeconds)
		writeError(w, http.StatusServiceUnavailable, "send not recorded yet, retry")
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrUnknownMessage):
		c.log.Warn("receipt for an unknown message ignored", "reservationId", r.PathValue("reservationId"), "providerId", rc.ID)
		writeJSON(w, http.StatusOK, map[string]string{"result": "ignored"})
	case err != nil:
		c.log.Error("record receipt failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error") // the provider retries
	default:
		writeJSON(w, http.StatusOK, map[string]string{"result": "recorded"})
	}
}
