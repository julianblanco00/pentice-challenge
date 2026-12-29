package domain_test

import (
	"testing"

	"pentice-booking/internal/domain"
)

func TestMaskContact(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"email", "ana@example.com", "a***@example.com"},
		{"email one-char local", "a@example.com", "a***@example.com"},
		{"email trimmed", "  ana@example.com ", "a***@example.com"},
		{"phone", "+5491122334455", "+***55"},
		{"four chars", "1234", "***"},
		{"five chars", "12345", "1***45"},
		{"empty", "", "***"},
		{"whitespace only", "   ", "***"},
		{"empty local", "@x.com", "@***om"},
		{"empty domain", "ana@", "***"},
		{"two at signs", "a@b@c", "a***@c"},
		{"non-ascii email", "ñandú@example.com", "ñ***@example.com"},
		{"non-ascii text", "ñandúes", "ñ***es"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := domain.MaskContact(tt.in); got != tt.want {
				t.Errorf("MaskContact(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
