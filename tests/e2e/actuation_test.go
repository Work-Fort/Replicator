package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

// methodStop is the printer's emergency stop.
const methodStop = 1007

// TestActuationIsOptIn: an emergency stop reaches the printer only where
// actuation.enable is set. Without it nothing but reads does.
func TestActuationIsOptIn(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		fp := newPrinter(t, statusIdle)
		sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_PRINTER_ID", "prt_real")
		sb.writeSecrets("operator:\n  token: " + operatorToken + "\n")
		want, stops := http.StatusServiceUnavailable, 0
		if on {
			sb.writeConfig("actuation:\n  enable: true\n")
			want, stops = http.StatusNoContent, 1
		}
		d := startDaemon(t, sb)
		awaitPrinter(d)
		d.sendAs(operatorToken, http.MethodPost, "/v1/printers/prt_real/emergency-stop", "application/json", "", want, nil)
		if n := len(fp.RequestsFor(methodStop)); n != stops {
			t.Errorf("actuation %v: %d stops reached the printer, want %d", on, n, stops)
		}
		if !on {
			fp.wantOnlyReads()
		}
		if got := strings.Contains(d.stdoutText(), "actuation.enable is set"); got != on {
			t.Errorf("actuation %v: the log says that it is on: %v", on, got)
		}
	}
}
