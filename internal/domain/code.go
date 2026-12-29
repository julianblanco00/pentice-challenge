package domain

import (
	"crypto/rand"
	"math/big"
	"strings"
)

const (
	CodeLength   = 5
	codeAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789" // 36^5 ≈ 60M codes
)

type CodeGenerator func() (string, error)

// RandomCode uses crypto/rand so codes can't be guessed. Uniqueness is enforced by the repository.
func RandomCode() (string, error) {
	var sb strings.Builder
	sb.Grow(CodeLength)
	max := big.NewInt(int64(len(codeAlphabet)))
	for range CodeLength {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		sb.WriteByte(codeAlphabet[n.Int64()])
	}
	return sb.String(), nil
}

func NormalizeCode(code string) string {
	return strings.ToLower(strings.TrimSpace(code))
}

func ValidCode(code string) bool {
	return len(code) == CodeLength && strings.Trim(code, codeAlphabet) == ""
}
