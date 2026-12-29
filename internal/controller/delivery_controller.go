package controller

import (
	"errors"
	"log/slog"
	"net/http"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/service"
)

type DeliveryController struct {
	svc *service.DeliveryService
	log *slog.Logger
}

func NewDeliveryController(svc *service.DeliveryService, log *slog.Logger) *DeliveryController {
	return &DeliveryController{svc: svc, log: log}
}

// Ack is called by the guest's device. Knowing the code proves the confirmation arrived.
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
