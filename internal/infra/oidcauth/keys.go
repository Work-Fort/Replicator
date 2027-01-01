package oidcauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// methods are the signatures that are accepted: none with a shared secret, and
// not "none".
var methods = []string{"RS256", "ES256", "EdDSA"}

const (
	maxDocument = 1 << 20
	minRSABits  = 2048
)

var errUnknownKey = errors.New("the issuer has no such key")

// key is a public key of the issuer, for one kind of signature.
type key struct {
	id, alg string
	public  jwt.VerificationKey
}

// keyCache is the issuer's keys as they were fetched last.
type keyCache struct {
	mu             sync.Mutex
	keys           []key
	fetched, tried time.Time
	fetching       chan struct{} // closed when the fetch under way is over, nil without one
}

// keysFor gives the keys a token with that key ID ("" for none) and signature
// can be made with. It asks the issuer where it knows of none: one request at a
// time for everybody, and not more often than MinRefresh.
func (v *Verifier) keysFor(ctx context.Context, id, alg string) (any, error) {
	c := &v.keys
	c.mu.Lock()
	age := v.cfg.Now().Sub(c.fetched)
	found := c.find(id, alg)
	if len(found) > 0 && age < expireAfter {
		if age >= refreshAfter {
			v.refresh(ctx)
		}
		c.mu.Unlock()
		return jwt.VerificationKeySet{Keys: found}, nil
	}
	wait := v.refresh(ctx)
	c.mu.Unlock()
	if wait == nil {
		return nil, errUnknownKey
	}
	select {
	case <-wait:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if found = c.find(id, alg); len(found) == 0 || v.cfg.Now().Sub(c.fetched) >= expireAfter {
		return nil, errUnknownKey
	}
	return jwt.VerificationKeySet{Keys: found}, nil
}

func (c *keyCache) find(id, alg string) []jwt.VerificationKey {
	var out []jwt.VerificationKey
	for _, k := range c.keys {
		if k.alg == alg && (id == "" || k.id == id) {
			out = append(out, k.public)
		}
	}
	return out
}

// refresh starts to fetch the keys and returns what is closed at the end, or
// nil when it is too early for that. The caller holds the lock.
func (v *Verifier) refresh(ctx context.Context) <-chan struct{} {
	c, now := &v.keys, v.cfg.Now()
	if c.fetching != nil {
		return c.fetching
	}
	if !c.tried.IsZero() && now.Sub(c.tried) < v.cfg.MinRefresh {
		return nil
	}
	done := make(chan struct{})
	c.tried, c.fetching = now, done
	// It is for everybody who waits, not only for the request that began it.
	ctx = context.WithoutCancel(ctx)
	go func() {
		keys, err := v.fetch(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			v.cfg.Logger.Warn("the keys of the issuer (auth.oidc) cannot be fetched", "error", err)
		} else {
			c.keys, c.fetched = keys, now
		}
		c.fetching = nil
		close(done)
	}()
	return done
}

func (v *Verifier) fetch(ctx context.Context) ([]key, error) {
	at := v.cfg.JWKSURL
	if at == "" {
		var doc struct {
			Issuer string `json:"issuer"`
			JWKS   string `json:"jwks_uri"`
		}
		if err := v.get(ctx, strings.TrimRight(v.cfg.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
			return nil, fmt.Errorf("the discovery document: %w", err)
		}
		if doc.Issuer != v.cfg.Issuer {
			return nil, errors.New("the discovery document is that of another issuer")
		}
		if err := checkURL(doc.JWKS); err != nil {
			return nil, fmt.Errorf("the jwks_uri of the discovery document: %w", err)
		}
		if !v.Plaintext() && !strings.HasPrefix(strings.ToLower(doc.JWKS), "https:") {
			return nil, errors.New("the jwks_uri of the discovery document is not https")
		}
		at = doc.JWKS
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := v.get(ctx, at, &set); err != nil {
		return nil, fmt.Errorf("the keys: %w", err)
	}
	if set.Keys == nil {
		return nil, errors.New("the keys: the answer is no key set")
	}
	var out []key
	for _, raw := range set.Keys {
		// Keys for other purposes, or of a kind that is not known, are normal.
		if k, ok := parseKey(raw); ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func (v *Verifier) get(ctx context.Context, at string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil {
		return err
	}
	if len(b) > maxDocument {
		return errors.New("the answer is too large")
	}
	return json.Unmarshal(b, into)
}

// parseKey reads a JSON Web Key (RFC 7517) that verifies one of methods.
func parseKey(raw []byte) (key, bool) {
	var j struct {
		Kty, Use, Alg, Kid, Crv string
		N, E, X, Y              string
	}
	if json.Unmarshal(raw, &j) != nil || (j.Use != "" && j.Use != "sig") {
		return key{}, false
	}
	b64 := func(s string) []byte {
		b, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		return b
	}
	out := key{id: j.Kid}
	switch {
	case j.Kty == "RSA":
		n, e := new(big.Int).SetBytes(b64(j.N)), new(big.Int).SetBytes(b64(j.E))
		if n.BitLen() < minRSABits || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 || e.Bit(0) == 0 {
			return key{}, false
		}
		out.alg, out.public = "RS256", &rsa.PublicKey{N: n, E: int(e.Int64())}
	case j.Kty == "EC" && j.Crv == "P-256":
		x, y := b64(j.X), b64(j.Y)
		if len(x) != 32 || len(y) != 32 {
			return key{}, false
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return key{}, false
		}
		out.alg, out.public = "ES256", pub
	case j.Kty == "OKP" && j.Crv == "Ed25519":
		x := b64(j.X)
		if len(x) != ed25519.PublicKeySize {
			return key{}, false
		}
		out.alg, out.public = "EdDSA", ed25519.PublicKey(x)
	default:
		return key{}, false
	}
	return out, j.Alg == "" || j.Alg == out.alg || j.Alg == "Ed25519" && out.alg == "EdDSA"
}
