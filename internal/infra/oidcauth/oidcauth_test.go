package oidcauth

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

type claims = oidctest.Claims

const aud = "scope-web"

func verifier(t *testing.T, cfg Config) *Verifier {
	t.Helper()
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVerifiedCallers(t *testing.T) {
	iss := oidctest.New(t)
	v := verifier(t, Config{Issuer: iss.URL, Audience: aud})
	const human, agent, service = domain.ActorHuman, domain.ActorAgent, domain.ActorService
	for name, tc := range map[string]struct {
		key    string
		claims claims
		want   domain.ActorType
	}{
		"RS256":                  {"rsa", claims{}, human},
		"ES256":                  {"ec", claims{}, human},
		"EdDSA":                  {"ed", claims{}, human},
		"id token":               {"rsa", claims{"aud": []string{aud, "other"}, "azp": aud, "nonce": "n"}, human},
		"user":                   {"rsa", claims{"type": "user"}, human},
		"Human":                  {"rsa", claims{"type": "User", "actor_type": "HUMAN"}, human},
		"agent":                  {"rsa", claims{"type": "agent"}, agent},
		"user, but agent":        {"rsa", claims{"type": "user", "actor_type": "Agent"}, agent},
		"service":                {"rsa", claims{"type": "service"}, service},
		"machine":                {"rsa", claims{"type": "machine"}, service},
		"bot":                    {"rsa", claims{"actor_type": "bot"}, service},
		"API key":                {"rsa", claims{"type": "api_key"}, service},
		"unknown type":           {"rsa", claims{"type": "superuser"}, service},
		"empty type":             {"rsa", claims{"type": ""}, service},
		"type is a list":         {"rsa", claims{"type": []string{"user"}}, service},
		"delegated":              {"rsa", claims{"type": "user", "act": map[string]string{"sub": "agent-7"}}, service},
		"subject is client_id":   {"rsa", claims{"client_id": "usr_kim"}, service},
		"subject is azp":         {"rsa", claims{"azp": "usr_kim"}, service},
		"subject is audience":    {"rsa", claims{"aud": []string{aud, "usr_kim"}}, service},
		"client credentials":     {"rsa", claims{"gty": "client-credentials"}, service},
		"client credentials (2)": {"rsa", claims{"gty": []string{"client_credentials"}}, service},
		"client subject":         {"rsa", claims{"sub": "client-bot"}, service},
		"Pocket ID": {"rsa", claims{
			"type": "id-token", "aud": []string{aud}, "azp": aud, "amr": []string{"passkey"},
			"preferred_username": "kim", "name": "Kim", "email": "kim@example.com", "email_verified": true,
			"groups": []string{"admin"},
		}, human},
		"ID-Token":                     {"rsa", claims{"type": "ID-Token"}, human},
		"ID token, agent":              {"rsa", claims{"type": "id-token", "actor_type": "agent"}, agent},
		"ID token, service":            {"rsa", claims{"type": "id-token", "actor_type": "service"}, service},
		"ID token, delegated":          {"rsa", claims{"type": "id-token", "act": map[string]string{"sub": "agent-7"}}, service},
		"ID token, client credentials": {"rsa", claims{"type": "id-token", "gty": "client-credentials"}, service},
		"ID token as actor type":       {"rsa", claims{"actor_type": "id-token"}, service},
	} {
		t.Run(name, func(t *testing.T) {
			all := claims{"sub": "usr_kim", "aud": aud}
			for k, c := range tc.claims {
				all[k] = c
			}
			c, err := v.VerifyToken(t.Context(), iss.Sign(tc.key, all))
			if err != nil {
				t.Fatal(err)
			}
			want := domain.Caller{Issuer: iss.URL, Subject: all["sub"].(string), Type: tc.want, DirectHumanSession: tc.want == human}
			if name == "Pocket ID" {
				want.Name = "Kim"
			}
			if c != want || c.InteractiveHuman() != (tc.want == human) {
				t.Errorf("caller %+v, want %+v", c, want)
			}
		})
	}
	if n := iss.Fetches(); n != 1 {
		t.Errorf("the keys were fetched %d times", n)
	}
}

// Only a person has a name, and never one that gives away more than that.
func TestPersonNames(t *testing.T) {
	iss := oidctest.New(t)
	v := verifier(t, Config{Issuer: iss.URL, Audience: aud})
	for name, tc := range map[string]struct {
		claims claims
		want   string
	}{
		"name":                 {claims{"name": "Kim Lee", "preferred_username": "kim"}, "Kim Lee"},
		"user name":            {claims{"preferred_username": "kim"}, "kim"},
		"name is an address":   {claims{"name": "kim@example.com", "preferred_username": "kim"}, "kim"},
		"name is the subject":  {claims{"name": "usr_kim"}, ""},
		"only an address":      {claims{"preferred_username": "kim@example.com", "email": "kim@example.com"}, ""},
		"address without an @": {claims{"name": "Kim.Example", "email": "kim.example"}, ""},
		"no string":            {claims{"name": []string{"Kim"}}, ""},
		"none":                 {claims{}, ""},
		"agent":                {claims{"name": "Kim", "type": "agent"}, ""},
		"service":              {claims{"name": "Kim", "type": "service"}, ""},
		"on behalf":            {claims{"name": "Kim", "act": map[string]string{"sub": "agent-7"}}, ""},
	} {
		all := claims{"sub": "usr_kim", "aud": aud}
		for k, c := range tc.claims {
			all[k] = c
		}
		c, err := v.VerifyToken(t.Context(), iss.Sign("ed", all))
		if err != nil {
			t.Fatal(err)
		}
		if c.Name != tc.want || c.Person().Name != tc.want {
			t.Errorf("%s: %q, want %q", name, c.Name, tc.want)
		}
		if !c.InteractiveHuman() && c.Person() != (domain.Person{}) {
			t.Errorf("%s: %+v is no person", name, c.Person())
		}
	}
}

func TestRefusedTokens(t *testing.T) {
	iss, other := oidctest.New(t), oidctest.New(t)
	var log bytes.Buffer
	v := verifier(t, Config{Issuer: iss.URL, Audience: aud, Logger: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	now := time.Now()
	good := claims{"sub": "usr_kim", "aud": aud}
	with := func(more claims) claims {
		out := claims{}
		for _, m := range []claims{good, more} {
			for k, c := range m {
				out[k] = c
			}
		}
		return out
	}
	full := with(claims{"iss": iss.URL, "exp": now.Add(time.Hour).Unix()})
	signed := func(m jwt.SigningMethod, key any, header map[string]any) string {
		tok := jwt.NewWithClaims(m, full)
		for k, h := range header {
			tok.Header[k] = h
		}
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	pub, err := x509.MarshalPKIXPublicKey(iss.Public("rsa"))
	if err != nil {
		t.Fatal(err)
	}
	token := iss.Sign("rsa", good)
	parts := strings.Split(token, ".")
	for name, bad := range map[string]string{
		"empty": "", "no JWT": "abc", "no signature": parts[0] + "." + parts[1] + ".",
		"another's signature":      parts[0] + "." + parts[1] + "." + strings.Split(iss.Sign("rsa", with(claims{"sub": "x"})), ".")[2],
		"none":                     signed(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, nil),
		"HMAC with the public key": signed(jwt.SigningMethodHS256, pub, map[string]any{"kid": "rsa"}),
		"expired":                  iss.Sign("rsa", with(claims{"exp": now.Add(-time.Minute).Unix()})),
		"no expiry":                iss.Sign("rsa", with(claims{"exp": nil})),
		"not yet valid":            iss.Sign("rsa", with(claims{"nbf": now.Add(time.Minute).Unix()})),
		"no subject":               iss.Sign("rsa", with(claims{"sub": nil})),
		"empty subject":            iss.Sign("rsa", with(claims{"sub": ""})),
		"wrong audience":           iss.Sign("rsa", with(claims{"aud": "other"})),
		"no audience":              iss.Sign("rsa", with(claims{"aud": nil})),
		"issuer with a slash":      iss.Sign("rsa", with(claims{"iss": iss.URL + "/"})),
		"no issuer":                iss.Sign("rsa", with(claims{"iss": nil})),
		"another issuer":           other.Sign("rsa", good),
		"another issuer's key":     other.Sign("rsa", with(claims{"iss": iss.URL})),
	} {
		c, err := v.VerifyToken(t.Context(), bad)
		if !errors.Is(err, domain.ErrUnauthenticated) || c != (domain.Caller{}) {
			t.Errorf("%s: %+v, %v", name, c, err)
		}
	}
	if _, err := v.VerifyToken(t.Context(), token); err != nil {
		t.Errorf("the good one: %v", err)
	}
	// The clocks may be a little apart.
	if _, err := v.VerifyToken(t.Context(), iss.Sign("ed", with(claims{"exp": now.Add(-5 * time.Second).Unix(), "nbf": now.Add(5 * time.Second).Unix()}))); err != nil {
		t.Errorf("clock skew: %v", err)
	}
	for _, secret := range append(parts[1:], token) {
		if strings.Contains(log.String(), secret) {
			t.Error("the log has a part of a token")
		}
	}
	if other.Fetches() != 0 {
		t.Error("the keys of another issuer were asked for")
	}
}

// clock is a time that a test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// A new key is found, by one request for everybody, and tokens with made-up key
// IDs do not cause one each.
func TestKeysAreRefreshed(t *testing.T) {
	iss := oidctest.New(t)
	at := &clock{t: time.Now()}
	v := verifier(t, Config{Issuer: iss.URL, Now: at.now})
	all := claims{"sub": "usr_kim", "exp": time.Now().Add(100 * time.Hour).Unix()}
	verify := func(key string) error {
		_, err := v.VerifyToken(t.Context(), iss.Sign(key, all))
		return err
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := verify("rsa"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := iss.Fetches(); n != 1 {
		t.Errorf("%d fetches for the first tokens", n)
	}
	iss.AddKey("new")
	for range 5 {
		if err := verify("new"); err == nil {
			t.Error("a key was fetched too early")
		}
	}
	at.add(DefaultMinRefresh)
	if err := verify("new"); err != nil || iss.Fetches() != 2 {
		t.Errorf("the new key: %v after %d fetches", err, iss.Fetches())
	}
	// Without the issuer the keys work on, but not for ever.
	iss.SetDown(true)
	at.add(time.Hour)
	if err := verify("new"); err != nil {
		t.Errorf("while the issuer is down: %v", err)
	}
	at.add(expireAfter)
	if err := verify("new"); err == nil {
		t.Error("the keys never expire")
	}
	iss.SetDown(false)
	at.add(DefaultMinRefresh)
	if err := verify("new"); err != nil {
		t.Errorf("the issuer is back: %v", err)
	}
}

func TestKeySources(t *testing.T) {
	iss := oidctest.New(t)
	doc := map[string]string{}
	hits := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(doc) })
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, iss.URL+"/keys", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	token := iss.Sign("rsa", claims{"sub": "usr_kim", "iss": srv.URL})
	for name, tc := range map[string]struct {
		issuer, uri, jwks string
		ok                bool
	}{
		"discovered":             {srv.URL, iss.URL + "/keys", "", true},
		"configured":             {"", "", iss.URL + "/keys", true},
		"another's document":     {iss.URL, iss.URL + "/keys", "", false},
		"a file":                 {srv.URL, "file:///etc/passwd", "", false},
		"redirected":             {srv.URL, srv.URL + "/away", "", false},
		"redirected, configured": {"", "", srv.URL + "/away", false},
		"no key set":             {srv.URL, srv.URL + "/.well-known/openid-configuration", "", false},
	} {
		doc["issuer"], doc["jwks_uri"] = tc.issuer, tc.uri
		_, err := verifier(t, Config{Issuer: srv.URL, JWKSURL: tc.jwks}).VerifyToken(t.Context(), token)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if hits != 2 {
		t.Errorf("%d requests to the redirect", hits)
	}
	for _, cfg := range []Config{{}, {Issuer: "id.example.com"}, {Issuer: "https://a:b@id.example.com"}, {Issuer: "x", JWKSURL: "ftp://id.example.com"}} {
		if _, err := New(cfg); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
}
