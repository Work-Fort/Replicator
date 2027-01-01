package service

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestQueueClients(t *testing.T) {
	const token, token2, op = "queue-0123456789-0123456789-01234", "other-0123456789-0123456789-01234", "operator-0123456789-0123456789-0"
	a, err := NewAccessControl(op, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]QueueClient{
		"no name": {Token: token}, "short token": {Name: "a", Token: "short"}, "operator's token": {Name: "b", Token: op},
		"no permission": {Name: "c", Token: token2, Permissions: []string{"queue:everything"}}, "printer": {Name: "d", Token: token2 + "x", Printers: []string{"bad id"}},
	} {
		if err := a.AddQueueClients(c); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := a.AddQueueClients(QueueClient{Name: "planner", Token: token, Permissions: []string{domain.PermQueueRead}, Printers: []string{"prt_a"}}); err != nil {
		t.Fatal(err)
	}
	c, err := a.Authenticate(t.Context(), token)
	if err != nil || c.InteractiveHuman() || c.Operator || c.Type != domain.ActorService {
		t.Fatalf("caller %+v (%v)", c, err)
	}
	for _, tc := range []struct {
		perm, printer string
		want          bool
	}{{domain.PermQueueRead, "prt_a", true}, {domain.PermQueueRead, "prt_b", false}, {domain.PermQueueControl, "prt_a", false}} {
		if got := a.MayUseQueue(t.Context(), c, tc.perm, tc.printer); got != tc.want {
			t.Errorf("%s at %s: %v", tc.perm, tc.printer, got)
		}
	}
	if a.MayReadStatus(t.Context(), c, "prt_a") || a.MayCreateArtifacts(t.Context(), c) {
		t.Error("a queue client may do more than use the queue")
	}
	if o, err := a.Authenticate(t.Context(), op); err != nil || o.InteractiveHuman() || !a.MayUseQueue(t.Context(), o, domain.PermQueueConfirmStart, "prt_a") {
		t.Errorf("operator %+v (%v)", o, err)
	}
}
