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
	contactRequest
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
	return r.contactRequest.validate()
}

type contactRequest struct {
	Email string `json:"email"`
	Phone string `json:"phone"`
}

// validate normalizes the fields in place; a blank field counts as absent.
func (r *contactRequest) validate() string {
	var err error
	r.Email, r.Phone = strings.TrimSpace(r.Email), strings.TrimSpace(r.Phone)
	if r.Email != "" {
		if r.Email, err = domain.NormalizeEmail(r.Email); err != nil {
			return "email is not a valid address"
		}
	}
	if r.Phone != "" {
		if r.Phone, err = domain.NormalizePhone(r.Phone); err != nil {
			return "phone must be a number with country code, e.g. +5491122334455"
		}
	}
	return ""
}

func deliveryStatuses(b domain.Booking) map[domain.Channel]domain.DeliveryStatus {
	m := map[domain.Channel]domain.DeliveryStatus{}
	for _, ch := range b.Channels() {
		m[ch] = b.Delivery(ch).Status
	}
	return m
}

// No confirmation code here: it is delivered to the guest out-of-band.
type createBookingResponse struct {
	ReservationID string                                   `json:"reservationId"`
	Deliveries    map[domain.Channel]domain.DeliveryStatus `json:"deliveries"`
}

func (c *BookingController) Create(w http.ResponseWriter, r *http.Request) {
	var req createBookingRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	b, created, err := c.svc.Create(r.Context(), service.CreateBookingInput{
		ReservationID: req.ReservationID,
		Guest:         req.Guest,
		Email:         req.Email,
		Phone:         req.Phone,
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
	c.log.Info("booking stored", "reservationId", b.ReservationID, "created", created, "channels", b.Channels())
	writeJSON(w, status, createBookingResponse{ReservationID: b.ReservationID, Deliveries: deliveryStatuses(b)})
}

type changeContactRequest struct{ contactRequest }

func (r *changeContactRequest) validate() string {
	if (strings.TrimSpace(r.Email) == "") == (strings.TrimSpace(r.Phone) == "") {
		return "send exactly one of email or phone"
	}
	return r.contactRequest.validate()
}

// ChangeContact is called by the booking system when the guest updates their email or phone.
func (c *BookingController) ChangeContact(w http.ResponseWriter, r *http.Request) {
	var req changeContactRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ch, address := domain.ChannelEmail, req.Email
	if req.Phone != "" {
		ch, address = domain.ChannelSMS, req.Phone
	}
	b, err := c.svc.ChangeContact(r.Context(), r.PathValue("reservationId"), ch, address)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown reservationId")
	case errors.Is(err, domain.ErrAlreadyAcknowledged):
		writeError(w, http.StatusConflict, "the confirmation was already delivered on this channel")
	case errors.Is(err, domain.ErrSendInProgress):
		w.Header().Set("Retry-After", retryAfterSendSeconds)
		writeError(w, http.StatusConflict, "a send to the current contact is in progress, retry shortly")
	case err != nil:
		c.log.Error("change contact failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		d := b.Delivery(ch)
		c.log.Info("contact changed", "reservationId", b.ReservationID, "channel", ch, "contactVersion", d.ContactVersion)
		writeJSON(w, http.StatusOK, map[string]any{"reservationId": b.ReservationID, "channel": ch, "to": domain.MaskContact(d.Address), "status": d.Status})
	}
}

type deliveryView struct {
	Status      domain.DeliveryStatus `json:"status"`
	To          string                `json:"to,omitempty"` // masked; SMS and email only
	DeliveredAt *time.Time            `json:"deliveredAt,omitempty"`
}

// bookingView is the public shape of a booking: no retry internals, contacts masked.
type bookingView struct {
	Code          string                          `json:"confirmationCode"`
	ReservationID string                          `json:"reservationId"`
	Guest         string                          `json:"guest"`
	CreatedAt     time.Time                       `json:"createdAt"`
	Deliveries    map[domain.Channel]deliveryView `json:"deliveries"`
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
			Deliveries:    deliveryViews(b),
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

func deliveryViews(b domain.Booking) map[domain.Channel]deliveryView {
	m := map[domain.Channel]deliveryView{}
	for _, ch := range b.Channels() {
		d := b.Delivery(ch)
		v := deliveryView{Status: d.Status, DeliveredAt: d.DeliveredAt}
		if d.Address != "" {
			v.To = domain.MaskContact(d.Address)
		}
		m[ch] = v
	}
	return m
}
