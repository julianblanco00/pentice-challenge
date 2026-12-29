package controller

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/service"
)

const (
	maxBodyBytes         = 1 << 16
	maxReservationIDSize = 64
	maxGuestSize         = 254
)

type BookingController struct {
	svc *service.BookingService
	log *slog.Logger
}

func NewBookingController(svc *service.BookingService, log *slog.Logger) *BookingController {
	return &BookingController{svc: svc, log: log}
}

type createBookingRequest struct {
	ReservationID string `json:"reservationId"`
	Guest         string `json:"guest"`
}

// validate trims the fields in place and returns a client-facing message if invalid.
func (r *createBookingRequest) validate() string {
	r.ReservationID = strings.TrimSpace(r.ReservationID)
	r.Guest = strings.TrimSpace(r.Guest)
	switch {
	case r.ReservationID == "":
		return "reservationId is required"
	case len(r.ReservationID) > maxReservationIDSize:
		return "reservationId is too long"
	case r.Guest == "":
		return "guest is required"
	case len(r.Guest) > maxGuestSize:
		return "guest is too long"
	}
	return ""
}

// No confirmation code here: it is delivered to the guest out-of-band.
type createBookingResponse struct {
	ReservationID string `json:"reservationId"`
	Status        string `json:"status"`
}

func (c *BookingController) Create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var req createBookingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if msg := req.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	b, created, err := c.svc.Create(r.Context(), service.CreateBookingInput{
		ReservationID: req.ReservationID,
		Guest:         req.Guest,
	})
	switch {
	case errors.Is(err, domain.ErrCodeSpaceExhausted):
		c.log.Error("code space exhausted", "reservationId", req.ReservationID)
		writeError(w, http.StatusServiceUnavailable, "could not allocate a confirmation code, retry later")
		return
	case err != nil:
		c.log.Error("create booking failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	c.log.Info("booking stored", "reservationId", b.ReservationID, "created", created)
	writeJSON(w, status, createBookingResponse{ReservationID: b.ReservationID, Status: "pending_delivery"})
}
