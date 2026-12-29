package controller

import "net/http"

func NewRouter(bookings *BookingController, deliveries *DeliveryController, devices *DeviceController) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /bookings", bookings.Create)
	mux.HandleFunc("GET /{code}", bookings.Get)
	mux.HandleFunc("POST /deliveries/{code}/ack", deliveries.Ack)
	mux.HandleFunc("PUT /devices", devices.Register)
	return mux
}
