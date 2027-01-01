//go:build linux

package e2e_test

import (
	"os"
	"strings"
	"testing"
)

// TestHelp: --help prints the usage and exits 0, for the root command, the
// daemon and status as for wait (see TestWaitHelp), without creating
// anything or asking a daemon.
func TestHelp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"replicator --help", []string{"--help"}, []string{usageLine, "replicator [command]", "daemon", "wait", "status", "version", "--version"}},
		{"replicator -h", []string{"-h"}, []string{usageLine, "replicator [command]"}},
		{"replicator", nil, []string{usageLine, "replicator [command]", "daemon", "wait", "status"}},
		{"replicator help daemon", []string{"help", "daemon"}, []string{usageLine, "replicator daemon"}},
		{"replicator daemon --help", []string{"daemon", "--help"}, []string{
			usageLine, "replicator daemon", "--bind", "--port", "--host", "--printer-list", "--log-level", "--shutdown-timeout",
			"the config file and the environment override it",
		}},
		{"replicator daemon -help", []string{"daemon", "-help"}, []string{usageLine, "replicator daemon", "--host"}},
		{"replicator status --help", []string{"status", "--help"}, []string{usageLine, "replicator status", "--url", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url, uncalled := newUncalled(t)
			sb := newSandbox(t).set("REPLICATOR_URL", url)
			r := sb.run(tc.args...)
			r.wantExit(t, 0)
			for _, want := range tc.want {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("help does not mention %q:\n%s", want, r.stdout)
				}
			}
			if r.stderr != "" {
				t.Errorf("stderr: %q, want none", r.stderr)
			}
			uncalled()
		})
	}
}

// TestVersion: --version (also with one dash) and the version command print
// the build version, and nothing else, and exit.
func TestVersion(t *testing.T) {
	t.Parallel()
	want := buildVersion(t)
	if want == "" || strings.ContainsAny(want, " \n") {
		t.Fatalf("replicator version printed %q, want the bare version", want)
	}
	for _, args := range [][]string{{"--version"}, {"-version"}, {"-v"}, {"version"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			sb := newSandbox(t)
			r := sb.run(args...)
			r.wantExit(t, 0)
			r.wantStdout(t, want)
			if r.stderr != "" {
				t.Errorf("stderr: %q, want none", r.stderr)
			}
		})
	}

	t.Run("version creates nothing", func(t *testing.T) {
		t.Parallel()
		sb := newSandbox(t)
		sb.run("version").wantExit(t, 0)
		if _, err := os.Stat(sb.configDir()); !os.IsNotExist(err) {
			t.Errorf("replicator version created %s (stat: %v)", sb.configDir(), err)
		}
	})
}

// TestStateDirectories: a command that does something creates its
// configuration and state directories, for the owner only.
func TestStateDirectories(t *testing.T) {
	t.Parallel()
	sb := newSandbox(t)
	d := startDaemon(t, sb)
	for _, dir := range []string{sb.configDir(), sb.env["XDG_STATE_HOME"] + "/replicator"} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Errorf("the daemon did not create %s: %v", dir, err)
			continue
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v, want a directory with mode 0700", dir, fi.Mode())
		}
	}
	d.stopClean()
}
