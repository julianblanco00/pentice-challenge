package domain

import (
	"errors"
	"net/mail"
	"strings"
)

// MaskContact hides most of a contact (email or phone) for display.
func MaskContact(contact string) string {
	contact = strings.TrimSpace(contact)
	if local, host, ok := strings.Cut(contact, "@"); ok && local != "" && host != "" && !strings.Contains(host, "@") {
		return string([]rune(local)[:1]) + "***@" + host
	}
	r := []rune(contact)
	if len(r) > 4 {
		return string(r[:1]) + "***" + string(r[len(r)-2:])
	}
	return "***"
}

var errInvalidContact = errors.New("invalid contact")

// NormalizeEmail accepts a bare address and lowercases it.
func NormalizeEmail(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s {
		return "", errInvalidContact
	}
	return strings.ToLower(s), nil
}

// NormalizePhone returns the number as "+" and 7 to 15 digits (E.164), ignoring spaces, dashes and parentheses.
func NormalizePhone(raw string) (string, error) {
	digits := strings.TrimPrefix(strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(raw)), "+")
	if len(digits) < 7 || len(digits) > 15 || strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) {
		return "", errInvalidContact
	}
	return "+" + digits, nil
}
