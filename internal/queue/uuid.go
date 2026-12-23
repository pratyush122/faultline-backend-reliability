package queue

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

var uuidRegex = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NewUUID generates a lowercase RFC 4122 version-4 UUID using crypto/rand.
func NewUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:]), nil
}

// IsValidUUID reports whether s is a canonical lowercase UUID.
func IsValidUUID(s string) bool {
	return uuidRegex.MatchString(s)
}

// ErrInvalidUUID is returned when a path or body UUID parameter is malformed.
var ErrInvalidUUID = errors.New("invalid UUID format")

// NormalizeUUID lowercases and validates a UUID string.
func NormalizeUUID(s string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(s))
	if !IsValidUUID(clean) {
		return "", ErrInvalidUUID
	}
	return clean, nil
}
