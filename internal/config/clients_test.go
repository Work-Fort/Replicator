package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestClients(t *testing.T) {
	dir := isolate(t)
	path := filepath.Join(dir, "config.yaml")
	const yaml = "auth:\n  oidc:\n    issuer: https://id.example.com\n  clients:\n    cad:\n      token: secret-cad\n" +
		"      permissions: [status:read, queue:enqueue]\n      printers: [prt_a, unassigned]\n"
	writeFile(t, path, yaml, 0o644)
	if err := Load(); err == nil {
		t.Error("tokens in a file that others can read were accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPLICATOR_AUTH_CLIENTS_BOT_TOKEN", "secret-bot")
	t.Setenv("REPLICATOR_AUTH_CLIENTS_BOT_PERMISSIONS", "replicator:artifacts:read, queue:read")
	t.Setenv("REPLICATOR_AUTH_CLIENTS_BOT_PRINTERS", "prt_b")
	mustLoad(t)
	c := Clients()
	if len(c) != 2 ||
		c[0].Name != "bot" || c[0].Token.Reveal() != "secret-bot" || !slices.Equal(c[0].Permissions, []string{"replicator:artifacts:read", "queue:read"}) || !slices.Equal(c[0].Printers, []string{"prt_b"}) ||
		c[1].Name != "cad" || c[1].Token.Reveal() != "secret-cad" || !slices.Equal(c[1].Permissions, []string{"status:read", "queue:enqueue"}) || !slices.Equal(c[1].Printers, []string{"prt_a", "unassigned"}) {
		t.Errorf("clients %+v", c)
	}
	if o, err := OIDC(); err != nil || o.Issuer != "https://id.example.com" {
		t.Errorf("the issuer beside them: %+v (%v)", o, err)
	}
}
