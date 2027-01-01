package config

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestOIDC(t *testing.T) {
	want := OIDCSettings{Issuer: "https://id.example.com", JWKSURL: "https://id.example.com/keys", Audience: "scope-web", Grants: []OIDCGrant{
		{Subject: "*", Printers: oneOrMore{"*"}, Permissions: oneOrMore{"*"}},
		{Subject: "usr_kim", Printers: oneOrMore{"prt_a", "unassigned"}, Permissions: oneOrMore{"queue:read"}},
	}}
	check := func(t *testing.T) {
		t.Helper()
		mustLoad(t)
		if got, err := OIDC(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v", got, err)
		}
	}
	t.Run("file", func(t *testing.T) {
		// Nothing in it is a secret.
		writeFile(t, filepath.Join(isolate(t), "config.yaml"), `auth:
  oidc:
    issuer: https://id.example.com
    jwks_url: https://id.example.com/keys
    audience: scope-web
    grants:
      - subject: "*"
        printers: "*"
        permissions: ["*"]
      - subject: usr_kim
        printers: [prt_a, unassigned]
        permissions: [queue:read]
`, 0o644)
		check(t)
	})
	t.Run("environment", func(t *testing.T) {
		isolate(t)
		t.Setenv("REPLICATOR_AUTH_OIDC_ISSUER", want.Issuer)
		t.Setenv("REPLICATOR_AUTH_OIDC_JWKS_URL", want.JWKSURL)
		t.Setenv("REPLICATOR_AUTH_OIDC_AUDIENCE", want.Audience)
		t.Setenv("REPLICATOR_AUTH_OIDC_GRANTS", `[{"subject":"*","printers":["*"],"permissions":"*"},{"subject":"usr_kim","printers":["prt_a","unassigned"],"permissions":["queue:read"]}]`)
		check(t)
	})
	t.Run("none", func(t *testing.T) {
		isolate(t)
		mustLoad(t)
		if got, err := OIDC(); err != nil || got.Enabled() {
			t.Errorf("got %+v, %v", got, err)
		}
	})
	for name, grants := range map[string]string{
		"no list": `{"subject":"*"}`, "unknown field": `[{"subject":"*","printer":["*"]}]`, "more": `[] []`, "no JSON": "x",
		"no issuer": `[{"subject":"*"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			if name != "no issuer" {
				t.Setenv("REPLICATOR_AUTH_OIDC_ISSUER", want.Issuer)
			}
			t.Setenv("REPLICATOR_AUTH_OIDC_GRANTS", grants)
			mustLoad(t)
			if got, err := OIDC(); err == nil {
				t.Errorf("got %+v", got)
			}
		})
	}
}
