package service

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Page sizes of every list.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// pageSize is the size of a page that was asked for as size, 0 for the
// default. It fails with domain.ErrBadPage.
func pageSize(size int) (int, error) {
	switch {
	case size == 0:
		return DefaultPageSize, nil
	case size < 0 || size > MaxPageSize:
		return 0, domain.ErrBadPage
	}
	return size, nil
}

// pageTokens makes the page tokens of one list. A token is where the page
// ended and a MAC over that and the caller, so it is good for that caller and
// list only, until the daemon restarts.
type pageTokens struct{ key [sha256.Size]byte }

func newPageTokens() pageTokens {
	var p pageTokens
	_, _ = rand.Read(p.key[:]) // it never fails
	return p
}

func (p pageTokens) mac(c domain.Caller, cursor string) []byte {
	m := hmac.New(sha256.New, p.key[:])
	m.Write([]byte(cursor + "\x00" + c.Issuer + "\x00" + c.Subject)) // a cursor and an issuer have no NUL
	return m.Sum(nil)
}

func (p pageTokens) seal(c domain.Caller, cursor string) string {
	return base64.RawURLEncoding.EncodeToString(append(p.mac(c, cursor), cursor...))
}

func (p pageTokens) open(c domain.Caller, token string) (string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) <= sha256.Size {
		return "", false
	}
	cursor := string(b[sha256.Size:])
	return cursor, !strings.Contains(cursor, "\x00") && hmac.Equal(b[:sha256.Size], p.mac(c, cursor))
}
