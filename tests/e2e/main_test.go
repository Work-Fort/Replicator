//go:build linux

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// replicatorBin is the binary under test, built once per run by TestMain.
var replicatorBin string

func TestMain(m *testing.M) { os.Exit(run(m)) }

// run builds replicator with the race detector into a temporary directory, runs the tests and removes the directory again. The harness fails any test
// whose child process reports a data race.
func run(m *testing.M) int {
	tmp, err := os.MkdirTemp("", "replicator-e2e-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	bin := filepath.Join(tmp, "replicator")
	cmd := exec.CommandContext(context.Background(), "go", "build", "-race", "-o", bin, ".")
	cmd.Dir = filepath.Join("..", "..")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: building replicator: %v\n%s", err, out)
		return 1
	}
	replicatorBin = bin

	return m.Run()
}
