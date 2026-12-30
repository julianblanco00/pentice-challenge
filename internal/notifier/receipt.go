package notifier

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// SignatureHeader carries the HMAC-SHA256 of a receipt body, like Twilio's X-Twilio-Signature.
const SignatureHeader = "X-Signature"

type Receipt struct {
	ID     string        `json:"id"`
	Status ReceiptStatus `json:"status"`
}

type ReceiptStatus string

const (
	ReceiptDelivered   ReceiptStatus = "delivered"
	ReceiptUndelivered ReceiptStatus = "undelivered"
)

// Sign returns the hex HMAC-SHA256 of body, as the provider sends it in SignatureHeader.
func Sign(secret, body []byte) string { return hex.EncodeToString(sum(secret, body)) }

// VerifySignature checks a receipt's signature in constant time.
func VerifySignature(secret, body []byte, signature string) bool {
	got, err := hex.DecodeString(signature)
	return err == nil && hmac.Equal(got, sum(secret, body))
}

func sum(secret, body []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return mac.Sum(nil)
}
