package controller

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"pentice-booking/internal/service"
)

const maxEndpointSize = 2048

type DeviceController struct {
	svc *service.DeviceService
	log *slog.Logger
}

func NewDeviceController(svc *service.DeviceService, log *slog.Logger) *DeviceController {
	return &DeviceController{svc: svc, log: log}
}

type registerDeviceRequest struct {
	Guest    string `json:"guest"`
	Endpoint string `json:"endpoint"`
}

func (r *registerDeviceRequest) validate() string {
	r.Guest = strings.TrimSpace(r.Guest)
	r.Endpoint = strings.TrimSpace(r.Endpoint)
	switch {
	case r.Guest == "":
		return "guest is required"
	case len(r.Guest) > maxGuestSize:
		return "guest is too long"
	case len(r.Endpoint) > maxEndpointSize:
		return "endpoint is too long"
	}
	u, err := url.ParseRequestURI(r.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "endpoint must be an http(s) URL"
	}
	return ""
}

// Register is called by the guest's app on startup, like registering a push token.
func (c *DeviceController) Register(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var req registerDeviceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if msg := req.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	d, err := c.svc.Register(r.Context(), req.Guest, req.Endpoint)
	if err != nil {
		c.log.Error("register device failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	c.log.Info("device registered", "guest", d.Guest, "endpoint", d.Endpoint)
	writeJSON(w, http.StatusOK, d)
}
