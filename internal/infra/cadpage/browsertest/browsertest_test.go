// SPDX-License-Identifier: Apache-2.0

package browsertest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDevToolsPort(t *testing.T) {
	profile := t.TempDir()
	exited := make(chan struct{})
	if port, err := devToolsPort(profile, exited, 10*time.Millisecond); err == nil {
		t.Errorf("a browser that does not start has port %q", port)
	}

	// A browser that exits is reported without waiting for the timeout.
	close(exited)
	start := time.Now()
	if port, err := devToolsPort(profile, exited, time.Minute); err == nil {
		t.Errorf("a browser that exited has port %q", port)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("the exit was noticed after %v", took)
	}

	if err := os.WriteFile(filepath.Join(profile, "DevToolsActivePort"), []byte("4321\n/devtools/browser/x"), 0o600); err != nil {
		t.Fatal(err)
	}
	port, err := devToolsPort(profile, make(chan struct{}), time.Minute)
	if err != nil || port != "4321" {
		t.Errorf("port %q, %v", port, err)
	}
}
