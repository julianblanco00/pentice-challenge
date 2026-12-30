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

func TestNormalizeEmail(t *testing.T) {
	for in, want := range map[string]string{"ana@example.com": "ana@example.com", " Ana@Example.com ": "ana@example.com"} {
		if got, err := domain.NormalizeEmail(in); err != nil || got != want {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ana", "ana@", "a@b@c", "Ana <ana@example.com>", "+5491122334455"} {
		if got, err := domain.NormalizeEmail(in); err == nil {
			t.Errorf("NormalizeEmail(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{"+54 9 11 2233-4455": "+5491122334455", "5491122334455": "+5491122334455", "+1 (555) 010-9999": "+15550109999"} {
		if got, err := domain.NormalizePhone(in); err != nil || got != want {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "+12345", "+1234567890123456", "+54 abc 1122334455", "ana@example.com"} {
		if got, err := domain.NormalizePhone(in); err == nil {
			t.Errorf("NormalizePhone(%q) = %q, want error", in, got)
		}
	}
}
