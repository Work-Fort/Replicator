package config

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// sealingKeySize is the size of the sealing key in bytes.
const sealingKeySize = 32

// SealingKey is the configured sealing key as its raw bytes, if there is one. It
// fails on a value that is no key, and never repeats it.
func SealingKey() (Secret, error) {
	text := strings.TrimSpace(K.String(KeySealingKey))
	if text == "" {
		return Secret{}, nil
	}
	if b, err := hex.DecodeString(text); err == nil && len(b) == sealingKeySize {
		return NewSecret(string(b)), nil
	}
	// Either alphabet of base64, with or without padding.
	plain := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(text, "="))
	if b, err := base64.RawStdEncoding.DecodeString(plain); err == nil && len(b) == sealingKeySize {
		return NewSecret(string(b)), nil
	}
	return Secret{}, fmt.Errorf("%s: want %d random bytes in base64 or hex", KeySealingKey, sealingKeySize)
}
