package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// A daemon from before the backups were reported sends no "backups": status
// leaves the line out rather than saying "none".
func TestStatusBackupsOlderDaemon(t *testing.T) {
	u := &httpapi.SpoolUsage{ActiveSpool: 2, Spools: []httpapi.SpoolTally{{Spool: 2, Active: true, Basis: "none"}}}
	if err := json.Unmarshal([]byte(`{"enabled":true,"reason":"why"}`), &u.JamFallback); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	printMaterial(&b, u, nil)
	if strings.Contains(b.String(), "backup") {
		t.Errorf("a backup line from a daemon that reports none:\n%s", b.String())
	}
	u.JamFallback.Backups = []int{}
	b.Reset()
	printMaterial(&b, u, nil)
	if !strings.Contains(b.String(), "backup        none\n") {
		t.Errorf("no backup line from a daemon that reports an empty list:\n%s", b.String())
	}
}
