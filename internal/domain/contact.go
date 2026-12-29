package domain

import "strings"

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
