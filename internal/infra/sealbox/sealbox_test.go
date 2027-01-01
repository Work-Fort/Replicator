package sealbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func box(t *testing.T, b byte) *Box {
	t.Helper()
	out, err := New(bytes.Repeat([]byte{b}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBox(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := New(make([]byte, n)); err == nil {
			t.Errorf("a key of %d bytes is taken", n)
		}
	}
	a := box(t, 1)
	want := domain.PrinterCredential{AccessCode: "s3cret", SerialNumber: "F01SERIAL"}
	s, err := a.Seal("prt_a", want)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := box(t, 1).Open(s); err != nil || got != want {
		t.Errorf("opened %v, %v", got, err)
	}
	again, _ := a.Seal("prt_a", want)
	if len(s.Nonce) != 12 || bytes.Equal(s.Nonce, again.Nonce) || bytes.Equal(s.Ciphertext, again.Ciphertext) {
		t.Error("the nonce is not a new one of 96 bits every time")
	}

	// The format is the one that was agreed, whoever reads it.
	block, _ := aes.NewCipher(bytes.Repeat([]byte{1}, KeySize))
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, s.Nonce, s.Ciphertext, []byte("workfort.replicator.v1.printer_credentials\x00prt_a"))
	if err != nil || !strings.Contains(string(plain), want.AccessCode) {
		t.Errorf("%q, %v", plain, err)
	}

	flip := func(b []byte) []byte { b = bytes.Clone(b); b[0] ^= 1; return b }
	for name, change := range map[string]func(*domain.SealedCredential){
		"another printer":    func(s *domain.SealedCredential) { s.PrinterID = "prt_b" },
		"another key ID":     func(s *domain.SealedCredential) { s.KeyID = box(t, 2).keyID },
		"another nonce":      func(s *domain.SealedCredential) { s.Nonce = flip(s.Nonce) },
		"a short nonce":      func(s *domain.SealedCredential) { s.Nonce = s.Nonce[:5] },
		"other ciphertext":   func(s *domain.SealedCredential) { s.Ciphertext = flip(s.Ciphertext) },
		"no ciphertext":      func(s *domain.SealedCredential) { s.Ciphertext = nil },
		"without its author": func(s *domain.SealedCredential) { *s = domain.SealedCredential{} },
	} {
		bad := s
		change(&bad)
		if got, err := a.Open(bad); err == nil || got != (domain.PrinterCredential{}) || strings.Contains(err.Error(), want.AccessCode) {
			t.Errorf("%s: %v", name, err)
		}
	}
	other := s
	other.KeyID = box(t, 2).keyID
	if _, err := box(t, 2).Open(other); err == nil {
		t.Error("another key opens it")
	}
	if text := fmt.Sprintf("%v %+v %#v %s", want, want, want, want); strings.Contains(text, "s3cret") || strings.Contains(text, "F01") {
		t.Errorf("a credential prints as %s", text)
	}
}
