package domain_test

import (
	"testing"

	"pentice-booking/internal/domain"
)

func TestRandomCodeFormat(t *testing.T) {
	for range 1000 {
		c, err := domain.RandomCode()
		if err != nil {
			t.Fatal(err)
		}
		if !domain.ValidCode(c) {
			t.Fatalf("invalid code %q", c)
		}
	}
}

func TestValidCode(t *testing.T) {
	for code, want := range map[string]bool{
		"a2b34":  true,
		"A2B34":  false,
		"a2b3":   false,
		"a2b345": false,
		"a2b-4":  false,
	} {
		if got := domain.ValidCode(code); got != want {
			t.Errorf("ValidCode(%q) = %v, want %v", code, got, want)
		}
	}
}
