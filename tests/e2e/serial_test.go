//go:build linux

package e2e_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// TestMQTTPortOnly: a daemon that is given the serial number connects without
// a request to the printer's HTTP service, so the MQTT port is all it has to
// reach. The serial number shows neither in the output nor in the API.
func TestMQTTPortOnly(t *testing.T) {
	t.Parallel()
	const codeFile = "access:\n  code: " + printertest.AccessCode + "\n"
	for _, tc := range []struct {
		name  string
		setup func(sb *sandbox, fp *fakePrinter)
	}{
		{"REPLICATOR_PRINTER_SERIAL, no printer list", func(sb *sandbox, fp *fakePrinter) {
			sb.set("REPLICATOR_HOST", fp.addr(), "REPLICATOR_PRINTER_SERIAL", printertest.SerialNumber)
		}},
		{"printer.serial in the config file, no printer list", func(sb *sandbox, fp *fakePrinter) {
			sb.writeConfig(fmt.Sprintf("host: %q\nprinter:\n  serial: %q\n", fp.addr(), printertest.SerialNumber))
		}},
		{"a printer list entry without an access code", func(sb *sandbox, fp *fakePrinter) {
			entry := entryFor(fp)
			entry.AccessCode = ""
			sb.set("REPLICATOR_HOST", fp.addr(), "REPLICATOR_PRINTER_LIST", sb.writeList(filepath.Join(sb.dir, "list.json"), entry))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fp, web := newPrinter(t, statusIdle), newPrinterHTTP(t)
			sb := web.use(newSandbox(t)).writeSecrets(codeFile).set("REPLICATOR_LOG_LEVEL", "debug")
			tc.setup(sb, fp)
			d := startDaemon(t, sb)
			d.awaitConnected()
			wantNoSecrets(t, d, printertest.SerialNumber, printertest.AccessCode)
			d.stopClean()
			web.wantNoWrites(t) // GET /system/info would count as one
			if out := d.stdoutText() + d.stderrText(); strings.Contains(out, printertest.SerialNumber) {
				t.Errorf("the output holds the serial number:\n%s", out)
			}
		})
	}
}
