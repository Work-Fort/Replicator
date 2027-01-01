// Package oidctest is an OpenID Connect issuer for tests.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Claims are the claims of a token.
type Claims = jwt.MapClaims

// Issuer serves a discovery document and its keys. It has one key for each
// signature: "rsa", "ec" and "ed".
type Issuer struct {
	URL string

	t       testing.TB
	mu      sync.Mutex
	keys    map[string]crypto.Signer
	fetches int
	down    bool
}

// New starts an issuer.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{t: t, keys: map[string]crypto.Signer{}}
	i.keys["rsa"] = must(rsa.GenerateKey(rand.Reader, 2048))
	i.AddKey("ec")
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	i.keys["ed"] = ed
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.URL, "jwks_uri": i.URL + "/keys"})
	})
	mux.HandleFunc("GET /keys", i.serveKeys)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	i.URL = srv.URL
	return i
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// AddKey makes a new ES256 key with that ID.
func (i *Issuer) AddKey(id string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys[id] = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
}

// SetDown makes the issuer refuse to give its keys.
func (i *Issuer) SetDown(down bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.down = down
}

// Fetches is how often the keys were asked for.
func (i *Issuer) Fetches() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.fetches
}

func (i *Issuer) serveKeys(w http.ResponseWriter, _ *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.fetches++
	if i.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	b64 := base64.RawURLEncoding.EncodeToString
	// One that nobody can use, and one for another purpose.
	keys := []map[string]string{{"kty": "oct", "kid": "shared", "k": "AAAA"}, {"kty": "RSA", "use": "enc", "kid": "enc", "n": "AQAB", "e": "AQAB"}}
	for id, k := range i.keys {
		switch pub := k.Public().(type) {
		case *rsa.PublicKey:
			keys = append(keys, map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": id, "n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())})
		case *ecdsa.PublicKey:
			raw := must(pub.Bytes())
			keys = append(keys, map[string]string{"kty": "EC", "crv": "P-256", "kid": id, "x": b64(raw[1:33]), "y": b64(raw[33:])})
		case ed25519.PublicKey:
			keys = append(keys, map[string]string{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "kid": id, "x": b64(pub)})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

// Public is the public key with that ID.
func (i *Issuer) Public(id string) crypto.PublicKey {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.keys[id].Public()
}

// Sign makes a token of the issuer for an hour, signed with the key. Claims
// replaces and adds to its claims; one that is nil is left out.
func (i *Issuer) Sign(keyID string, claims Claims) string {
	i.t.Helper()
	i.mu.Lock()
	k := i.keys[keyID]
	i.mu.Unlock()
	now := time.Now()
	all := Claims{"iss": i.URL, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	for name, v := range claims {
		all[name] = v
		if v == nil {
			delete(all, name)
		}
	}
	var method jwt.SigningMethod = jwt.SigningMethodES256
	switch k.(type) {
	case *rsa.PrivateKey:
		method = jwt.SigningMethodRS256
	case ed25519.PrivateKey:
		method = jwt.SigningMethodEdDSA
	}
	token := jwt.NewWithClaims(method, all)
	token.Header["kid"] = keyID
	s, err := token.SignedString(k)
	if err != nil {
		i.t.Fatal(err)
	}
	return s
}
