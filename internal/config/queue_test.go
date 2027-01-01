package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestQueueClients(t *testing.T) {
	const token = "queue-0123456789-0123456789-0123456789"
	isolate(t)
	file := filepath.Join(t.TempDir(), "secrets.yaml")
	if err := os.WriteFile(file, []byte("queue:\n  clients:\n    planner:\n      token: "+token+"\n      permissions: [queue:read, queue:enqueue]\n      printers: [prt_a]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPLICATOR_SECRETS_FILE", file)
	mustLoad(t)
	got := QueueClients()
	if len(got) != 1 || got[0].Name != "planner" || got[0].Token.Reveal() != token ||
		!reflect.DeepEqual(got[0].Permissions, []string{"queue:read", "queue:enqueue"}) || !reflect.DeepEqual(got[0].Printers, []string{"prt_a"}) {
		t.Errorf("queue clients %+v", got)
	}
	for _, newID := range []func() string{NewJobID, NewAttemptID} {
		if a, b := newID(), newID(); a == b || !strings.Contains(a, "_") {
			t.Errorf("IDs %q and %q", a, b)
		}
	}
}

func TestActuationIsOptIn(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true} {
		isolate(t)
		if value != "" {
			t.Setenv("REPLICATOR_ACTUATION_ENABLE", value)
		}
		mustLoad(t)
		if got, err := Actuation(); err != nil || got != want {
			t.Errorf("%q: %v, %v", value, got, err)
		}
	}
	t.Setenv("REPLICATOR_ACTUATION_ENABLE", "maybe")
	mustLoad(t)
	if on, err := Actuation(); err == nil || on {
		t.Errorf("maybe: %v, %v", on, err)
	}
}
