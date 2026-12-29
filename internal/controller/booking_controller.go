package controller

import (
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"pentice-booking/internal/domain"
	"pentice-booking/internal/service"
)

const (
	maxBodyBytes         = 1 << 16
	maxReservationIDSize = 64
	maxGuestSize         = 254
)

type BookingController struct {
	svc    *service.BookingService
	misses *MissLimiter
	log    *slog.Logger
}

func NewBookingController(svc *service.BookingService, misses *MissLimiter, log *slog.Logger) *BookingController {
	return &BookingController{svc: svc, misses: misses, log: log}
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
	ReservationID string                `json:"reservationId"`
	Status        domain.DeliveryStatus `json:"status"`
}

func (c *BookingController) Create(w http.ResponseWriter, r *http.Request) {
	var req createBookingRequest
	if !decodeJSON(w, r, &req) {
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
	case errors.Is(err, domain.ErrReservationConflict):
		writeError(w, http.StatusConflict, "reservationId is already booked for another guest")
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
	writeJSON(w, status, createBookingResponse{ReservationID: b.ReservationID, Status: b.Delivery.Status})
}

type deliveryView struct {
	Status      domain.DeliveryStatus `json:"status"`
	DeliveredAt *time.Time            `json:"deliveredAt,omitempty"`
}

// bookingView is the public shape of a booking: no retry internals, guest contact masked.
type bookingView struct {
	Code          string       `json:"confirmationCode"`
	ReservationID string       `json:"reservationId"`
	Guest         string       `json:"guest"`
	CreatedAt     time.Time    `json:"createdAt"`
	Delivery      deliveryView `json:"delivery"`
}

func (c *BookingController) Get(w http.ResponseWriter, r *http.Request) {
	client := clientIP(r)
	if wait, blocked := c.misses.Blocked(client); blocked {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "too many unknown codes, retry later")
		return
	}
	code := domain.NormalizeCode(r.PathValue("code"))
	if !domain.ValidCode(code) {
		writeError(w, http.StatusBadRequest, "invalid confirmation code")
		return
	}
	b, err := c.svc.FindByCode(r.Context(), code)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		c.misses.Miss(client)
		writeError(w, http.StatusNotFound, "unknown confirmation code")
	case err != nil:
		c.log.Error("get booking failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, bookingView{
			Code:          b.Code,
			ReservationID: b.ReservationID,
			Guest:         domain.MaskContact(b.Guest),
			CreatedAt:     b.CreatedAt,
			Delivery:      deliveryView{Status: b.Delivery.Status, DeliveredAt: b.Delivery.DeliveredAt},
		})
	}
}

// clientIP keys a client by its connection address (X-Forwarded-For is spoofable without a trusted-proxy list).
// IPv6 is keyed by /64, since one host can rotate through a whole /64.
func clientIP(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr := ap.Addr().Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}
