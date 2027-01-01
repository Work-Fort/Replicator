// Package sealbox encrypts the printers' access codes for the database:
// AES-256-GCM, with a key that is not in the database.
package sealbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// KeySize is the size of a key in bytes.
const KeySize = 32

// What is encrypted is bound to this purpose and to one printer, so a row does
// not work for another printer.
const aadPrefix = "workfort.replicator.v1.printer_credentials\x00"

var errOpen = errors.New("sealbox: the credential was made with another key or for another printer, or is damaged")

// Box implements domain.CredentialSealer.
type Box struct {
	aead  cipher.AEAD
	keyID string
}

var _ domain.CredentialSealer = (*Box)(nil)

// New returns a Box for a key of KeySize random bytes.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("sealbox: the key is not %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// The ID tells keys apart and says nothing of the key.
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte("workfort.replicator.v1.sealing_key_id"))
	return &Box{aead: aead, keyID: "k1_" + hex.EncodeToString(m.Sum(nil)[:8])}, nil
}

// payload is what is encrypted.
type payload struct {
	AccessCode   string `json:"access_code"`
	SerialNumber string `json:"serial_number,omitempty"`
}

// Seal implements domain.CredentialSealer. Every call uses a new random nonce.
func (b *Box) Seal(printerID string, c domain.PrinterCredential) (domain.SealedCredential, error) {
	plain, err := json.Marshal(payload(c))
	if err != nil {
		return domain.SealedCredential{}, errors.New("sealbox: encoding the credential failed")
	}
	nonce := make([]byte, b.aead.NonceSize())
	_, _ = rand.Read(nonce) // it never fails
	return domain.SealedCredential{
		PrinterID: printerID, KeyID: b.keyID, Nonce: nonce,
		Ciphertext: b.aead.Seal(nil, nonce, plain, []byte(aadPrefix+printerID)),
	}, nil
}

// Open implements domain.CredentialSealer.
func (b *Box) Open(s domain.SealedCredential) (domain.PrinterCredential, error) {
	if s.KeyID != b.keyID || len(s.Nonce) != b.aead.NonceSize() {
		return domain.PrinterCredential{}, errOpen
	}
	plain, err := b.aead.Open(nil, s.Nonce, s.Ciphertext, []byte(aadPrefix+s.PrinterID))
	if err != nil {
		return domain.PrinterCredential{}, errOpen
	}
	var p payload
	if json.Unmarshal(plain, &p) != nil || p.AccessCode == "" {
		return domain.PrinterCredential{}, errOpen
	}
	return domain.PrinterCredential(p), nil
}
