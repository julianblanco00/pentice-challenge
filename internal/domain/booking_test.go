package domain_test

import (
	"testing"
	"time"

	"pentice-booking/internal/domain"
)

func TestDeliveryExpedite(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	tests := []struct {
		name string
		d    domain.Delivery
		want bool
	}{
		{"pending with future schedule is brought forward", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: future}, true},
		{"pending already due is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past}, false},
		{"pending scheduled exactly now is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: now}, false},
		{"leased with past schedule is stamped so the sender retries", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past, LeaseUntil: future}, true},
		{"leased with future schedule is brought forward", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: future, LeaseUntil: future}, true},
		{"expired lease with past schedule is left alone", domain.Delivery{Status: domain.DeliveryPending, NextAttemptAt: past, LeaseUntil: past}, false},
		{"delivered is left alone", domain.Delivery{Status: domain.DeliveryDelivered, NextAttemptAt: future}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.d
			got := tt.d.Expedite(now)
			if got != tt.want {
				t.Fatalf("Expedite = %v, want %v", got, tt.want)
			}
			if got && !tt.d.NextAttemptAt.Equal(now) {
				t.Fatalf("NextAttemptAt = %v, want now", tt.d.NextAttemptAt)
			}
			if !got && tt.d != before {
				t.Fatalf("changed without reporting: %+v", tt.d)
			}
			if tt.d.LeaseUntil != before.LeaseUntil {
				t.Fatal("lease was touched")
			}
		})
	}
}
