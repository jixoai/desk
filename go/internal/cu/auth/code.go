package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// generatePairingCode returns 8 Crockford Base32 characters (40 bits of
// entropy) formatted as XXXX-XXXX.
func generatePairingCode() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var builder strings.Builder
	for index, value := range raw {
		if index == 4 {
			builder.WriteByte('-')
		}
		builder.WriteByte(codeAlphabet[int(value)%len(codeAlphabet)])
	}
	return builder.String(), nil
}

// NormalizePairingCode accepts case-insensitive input and an optional hyphen.
func NormalizePairingCode(code string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
}

func hashSecret(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}

func hashPairingCode(code string) string {
	digest := sha256.Sum256([]byte(NormalizePairingCode(code)))
	return hex.EncodeToString(digest[:])
}

func equalHash(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func newTokenID() (string, error) {
	var raw [3]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "tok_" + hex.EncodeToString(raw[:]), nil
}

func newTokenSecret(id string) (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "dcu1_" + strings.TrimPrefix(id, "tok_") + "_" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
