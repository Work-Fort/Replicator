// Package oidcauth verifies the signed tokens (JWTs) of one OpenID Connect
// issuer, such as Scope's or Passport's, and tells a person who is signed in
// from an agent, a service and a token that acts on behalf of somebody.
package oidcauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	// DefaultTimeout bounds one request to the issuer.
	DefaultTimeout = 5 * time.Second
	// DefaultMinRefresh is the time between two fetches of the keys, whatever
	// the tokens say.
	DefaultMinRefresh = 10 * time.Second
	// refreshAfter is the age at which the keys are fetched again, and
	// expireAfter the one at which they are no longer used.
	refreshAfter = 15 * time.Minute
	expireAfter  = 24 * time.Hour
	// leeway is how far the clocks may be apart.
	leeway = 30 * time.Second
)

// Config is the issuer.
type Config struct {
	// Issuer is the exact "iss" of its tokens.
	Issuer string
	// JWKSURL is where its keys are. Empty: the discovery document below Issuer
	// says.
	JWKSURL string
	// Audience is the "aud" a token must have. Empty: any.
	Audience string
	// Logger defaults to discard.
	Logger *slog.Logger

	// Now, Timeout and MinRefresh are for tests.
	Now                 func() time.Time
	Timeout, MinRefresh time.Duration
}

// Verifier implements domain.TokenVerifier.
type Verifier struct {
	cfg    Config
	parser *jwt.Parser
	http   *http.Client
	keys   keyCache
}

var _ domain.TokenVerifier = (*Verifier)(nil)

// New returns a verifier. It does not reach out to the issuer: the keys are
// fetched when the first token needs them.
func New(cfg Config) (*Verifier, error) {
	if cfg.Issuer == "" {
		return nil, domain.Invalidf("the issuer is empty")
	}
	if cfg.JWKSURL != "" {
		if err := checkURL(cfg.JWKSURL); err != nil {
			return nil, domain.Explain(err, "the address of the keys")
		}
	} else if err := checkURL(cfg.Issuer); err != nil {
		return nil, domain.Explain(err, "the issuer, without an address of the keys")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MinRefresh <= 0 {
		cfg.MinRefresh = DefaultMinRefresh
	}
	opts := []jwt.ParserOption{
		jwt.WithValidMethods(methods), jwt.WithIssuer(cfg.Issuer), jwt.WithExpirationRequired(),
		jwt.WithLeeway(leeway), jwt.WithTimeFunc(cfg.Now),
	}
	if cfg.Audience != "" {
		opts = append(opts, jwt.WithAudience(cfg.Audience))
	}
	return &Verifier{cfg: cfg, parser: jwt.NewParser(opts...), http: &http.Client{
		Timeout: cfg.Timeout,
		// The keys come from the configured address, or the one the issuer
		// names, and from nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Plaintext reports whether the keys are fetched without TLS.
func (v *Verifier) Plaintext() bool {
	at := v.cfg.JWKSURL
	if at == "" {
		at = v.cfg.Issuer
	}
	return !strings.HasPrefix(strings.ToLower(at), "https:")
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return domain.Invalidf("want http:// or https:// and a host, without a user or a fragment")
	}
	return nil
}

// VerifyToken implements domain.TokenVerifier.
func (v *Verifier) VerifyToken(ctx context.Context, token string) (domain.Caller, error) {
	claims := jwt.MapClaims{}
	_, err := v.parser.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		// Nothing is proven yet. A token that says it is somebody else's is not
		// worth a request to the issuer.
		if iss, _ := claims["iss"].(string); iss != v.cfg.Issuer {
			return nil, jwt.ErrTokenInvalidIssuer
		}
		if _, ok := t.Header["crit"]; ok {
			return nil, errors.New("the token needs an extension that is not known")
		}
		kid, _ := t.Header["kid"].(string)
		return v.keysFor(ctx, kid, t.Method.Alg())
	})
	if err != nil {
		v.cfg.Logger.Debug("a signed token was refused", "reason", err)
		return domain.Caller{}, fmt.Errorf("%w: the signed token is not valid", domain.ErrUnauthenticated)
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return domain.Caller{}, fmt.Errorf("%w: the signed token has no subject", domain.ErrUnauthenticated)
	}
	c := domain.Caller{Issuer: v.cfg.Issuer, Subject: sub, Type: actorType(claims, sub)}
	c.DirectHumanSession = c.Type == domain.ActorHuman
	if c.DirectHumanSession {
		c.Name = personName(claims, sub)
	}
	return c, nil
}

// personName is what others may see of the person with verified claims, "" if
// there is nothing. An email address is never a name.
func personName(claims jwt.MapClaims, sub string) string {
	for _, claim := range []string{"name", "preferred_username"} {
		v, _ := claims[claim].(string)
		if email, _ := claims["email"].(string); email != "" && strings.EqualFold(strings.TrimSpace(v), email) {
			continue
		}
		if name := domain.SafeDisplayName(v, sub); name != "" {
			return name
		}
	}
	return ""
}

// actorType is the kind of the caller with verified claims. It is a person
// only where nothing says otherwise.
func actorType(claims jwt.MapClaims, sub string) domain.ActorType {
	out := domain.ActorHuman
	for _, name := range []string{"type", "actor_type"} {
		v, ok := claims[name]
		if !ok {
			continue
		}
		// What is not a string is not known, and so no person.
		switch s, _ := v.(string); strings.ToLower(s) {
		case "user", "human":
		case "agent":
			return domain.ActorAgent
		case "id-token":
			// Pocket ID says here what kind of token it is, and an ID token is
			// that of a person who signed in. It is no kind of actor.
			if name != "type" {
				out = domain.ActorService
			}
		default:
			out = domain.ActorService
		}
	}
	_, delegated := claims["act"]
	isSub := func(s string) bool { return s == sub }
	if delegated || strings.HasPrefix(sub, "client-") ||
		slices.ContainsFunc(texts(claims["client_id"]), isSub) || slices.ContainsFunc(texts(claims["azp"]), isSub) ||
		slices.ContainsFunc(texts(claims["aud"]), isSub) ||
		slices.ContainsFunc(texts(claims["gty"]), func(s string) bool {
			return strings.EqualFold(strings.ReplaceAll(s, "_", "-"), "client-credentials")
		}) {
		return domain.ActorService
	}
	return out
}

// texts are the strings of a claim that is one or a list of them.
func texts(claim any) []string {
	switch v := claim.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
