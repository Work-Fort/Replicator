package cli

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// isolate points HOME and the XDG directories at temporary directories and
// removes every variable the configuration reads: every command creates
// its directories and loads the configuration. It returns the XDG config
// and state homes.
func isolate(t *testing.T) (configHome, stateHome string) {
	t.Helper()
	base := t.TempDir()
	configHome, stateHome = filepath.Join(base, "config"), filepath.Join(base, "state")
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "REPLICATOR_") || name == "ELEGOO_SLICER" {
			// Setenv registers the restore; the variable itself must be gone.
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	return configHome, stateHome
}

// setVersion sets the build version for one test.
func setVersion(t *testing.T, v string) {
	t.Helper()
	old := Version
	Version = v
	t.Cleanup(func() { Version = old })
}

// stubFiles is the printer's files as the REST API reads them, with one
// file.
type stubFiles struct{}

func (stubFiles) ListFiles(_ context.Context, p domain.FileListParams) (*domain.FileList, error) {
	return &domain.FileList{
		Files:  []domain.FileInfo{{Filename: "bracket.gcode", Type: "file", Layer: 50}},
		Offset: p.Offset, Total: 1,
	}, nil
}

// FileDetail is not asked for by these commands.
func (stubFiles) FileDetail(context.Context, domain.Storage, string, string) (*domain.FileDetail, error) {
	return nil, domain.ErrFileNotFound
}

// noPrinter is the printer ports of the REST API these commands never
// reach (the full status, the Canvas): a
// call is answered as by a daemon without a printer.
type noPrinter struct{}

func (noPrinter) Status(context.Context) (*domain.Status, error) {
	return nil, domain.ErrNotConnected
}
func (noPrinter) LatestStatus(context.Context) *domain.Status { return nil }
func (noPrinter) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	return nil, domain.ErrNotConnected
}

// newFakeDaemon stands in for the daemon: the real REST handlers over a
// feed whose printer (printer.example) is printing bracket.gcode at layer
// 4. It returns the daemon's URL.
func newFakeDaemon(t *testing.T) string {
	t.Helper()
	feed := service.NewStatusFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"})
	st := &domain.Status{}
	st.MachineStatus.Status = domain.StatePrinting
	st.PrintStatus.Filename = "bracket.gcode"
	st.PrintStatus.CurrentLayer = 4
	feed.Observe(st)

	access, err := service.NewAccessControl("", nil)
	if err != nil {
		t.Fatal(err)
	}
	printers := service.NewPrinterRegistry(access, time.Hour)
	if err := printers.Add(domain.PrinterInfo{ID: "prt_test", Driver: domain.DriverElegooCC2}, feed); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-daemon", Feed: feed, Printers: printers, Files: stubFiles{},
		Status: noPrinter{}, Canvas: noPrinter{},
	})
	srv := httptest.NewServer(httpapi.WithAccess(access, mux))
	// Cleanups run last first: release the held long polls, then close.
	t.Cleanup(srv.Close)
	t.Cleanup(feed.Close)
	return srv.URL
}

// unusedURL is the URL of a loopback port nothing listens on.
func unusedURL(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// runCLI runs the root command as the binary does.
func runCLI(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = Run(args, &o, &e)
	return code, o.String(), e.String()
}

const reachedLine = "layer 4 of 50 reached (bracket.gcode)\n"

// Exit codes and output that need no daemon.
func TestRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		// wantStderr is a prefix; wantStdout must be contained. Empty: the
		// stream must be empty.
		wantCode   int
		wantStderr string
		wantStdout string
	}{
		{"version flag", []string{"--version"}, exit.OK, "", "v1.2.3\n"},
		{"version command", []string{"version"}, exit.OK, "", "v1.2.3\n"},
		{"version command with an argument", []string{"version", "extra"}, exit.Usage,
			"replicator version: unexpected argument \"extra\"\nUsage:", ""},
		{"help", []string{"--help"}, exit.OK, "", "Usage:"},
		{"help, shorthand", []string{"wait", "-h"}, exit.OK, "", "Usage:\n  replicator wait [flags]"},
		{"help of a command", []string{"wait", "--help"}, exit.OK, "", "Usage:\n  replicator wait [flags]"},
		{"no command", nil, exit.OK, "", "Usage:"},
		{"unknown command", []string{"bogus"}, exit.Usage, "replicator: unknown command \"bogus\" for \"replicator\"\nUsage:", ""},
		{"unknown flag", []string{"wait", "--bogus"}, exit.Usage, "replicator wait: unknown flag: --bogus\nUsage:", ""},
		{"unknown flag at the root", []string{"--bogus"}, exit.Usage, "replicator: unknown flag: --bogus\nUsage:", ""},
		{"bad flag value", []string{"wait", "--layer", "four"}, exit.Usage,
			"replicator wait: invalid argument \"four\" for \"--layer\" flag", ""},
		{"usage error of a command", []string{"wait"}, exit.Usage,
			"replicator wait: --layer N (N >= 1), --state finished, --idle, --bed-below N or --bed-above N is required\nUsage:", ""},
		{"usage error: unexpected argument", []string{"status", "extra"}, exit.Usage,
			"replicator status: unexpected argument \"extra\"\nUsage:", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			setVersion(t, "v1.2.3")
			code, stdout, stderr := runCLI(tc.args...)
			if code != tc.wantCode {
				t.Errorf("exit %d, want %d", code, tc.wantCode)
			}
			if !strings.HasPrefix(stderr, tc.wantStderr) || (tc.wantStderr == "" && stderr != "") {
				t.Errorf("stderr %q, want prefix %q", stderr, tc.wantStderr)
			}
			if !strings.Contains(stdout, tc.wantStdout) || (tc.wantStdout == "" && stdout != "") {
				t.Errorf("stdout %q, want %q", stdout, tc.wantStdout)
			}
		})
	}
}

// The old commands (cc2-wait among them) took -help and -version with one
// dash, like their other long flags, and so does replicator.
func TestRunOneDashHelpAndVersion(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantStdout string
	}{
		{"help of a command", []string{"wait", "-help"}, "Usage:\n  replicator wait [flags]"},
		{"help", []string{"-help"}, "Usage:"},
		{"version", []string{"-version"}, "v1.2.3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			setVersion(t, "v1.2.3")
			code, stdout, stderr := runCLI(tc.args...)
			if code != exit.OK || stderr != "" || !strings.Contains(stdout, tc.wantStdout) {
				t.Errorf("exit %d stdout %q stderr %q, want exit 0 and %q on stdout", code, stdout, stderr, tc.wantStdout)
			}
		})
	}
}

// The version is the bare version, nothing around it.
func TestRunVersionIsBare(t *testing.T) {
	isolate(t)
	setVersion(t, "v9.8.7")
	for _, args := range [][]string{{"--version"}, {"version"}} {
		if code, stdout, stderr := runCLI(args...); code != exit.OK || stdout != "v9.8.7\n" || stderr != "" {
			t.Errorf("%q: exit %d stdout %q stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestVersionDefault(t *testing.T) {
	if Version != "dev" {
		t.Errorf("Version %q, want the default dev", Version)
	}
}

// The usage that follows a usage error is the command's own, and it is the
// whole of what follows the message.
func TestRunUsageErrorOutput(t *testing.T) {
	isolate(t)
	code, stdout, stderr := runCLI("wait", "--bogus")
	if code != exit.Usage || stdout != "" {
		t.Fatalf("exit %d stdout %q", code, stdout)
	}
	msg, usage, _ := strings.Cut(stderr, "\n")
	if msg != "replicator wait: unknown flag: --bogus" {
		t.Errorf("first line %q", msg)
	}
	for _, want := range []string{"Usage:\n  replicator wait [flags]", "--layer", "--timeout", "--url"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage lacks %q:\n%s", want, usage)
		}
	}
	if !strings.HasPrefix(usage, "Usage:") {
		t.Errorf("the usage does not start with Usage: %q", usage)
	}
}

// A command reached through Run: its stdout line and its exit code are
// passed on, with either spelling of the long flags.
func TestRunWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		// args; {url} is the fake daemon's URL.
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"two dashes", []string{"wait", "--layer", "4", "--url", "{url}"}, exit.OK, reachedLine, ""},
		{"one dash", []string{"wait", "-layer", "4", "-url", "{url}"}, exit.OK, reachedLine, ""},
		{"one dash with =", []string{"wait", "-layer=4", "-url={url}"}, exit.OK, reachedLine, ""},
		{"mixed", []string{"wait", "-layer", "4", "--url={url}", "-timeout", "30s"}, exit.OK, reachedLine, ""},
		{"host, one dash", []string{"wait", "-layer", "4", "-url", "{url}", "-host", "printer.example"}, exit.OK, reachedLine, ""},
		{"host, two dashes with =", []string{"wait", "--layer=4", "--url={url}", "--host=printer.example"}, exit.OK, reachedLine, ""},
		// The flag reaches the command: another host is refused by it.
		{"another host, one dash", []string{"wait", "-layer", "4", "-url", "{url}", "-host", "other.example"}, exit.Usage, "",
			"replicator wait: the daemon's printer is printer.example, not other.example\n"},
		{"not reached", []string{"wait", "-layer", "9", "-timeout", "300ms", "-url", "{url}"}, exit.Failure,
			"timeout at layer 4 (bracket.gcode)\n", ""},
		{"status", []string{"status", "-url", "{url}"}, exit.OK,
			"file          bracket.gcode\nspools        could not be read: the daemon has no spool tracking (an older build?)\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			url := newFakeDaemon(t)
			args := slices.Clone(tc.args)
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], "{url}", url)
			}
			code, stdout, stderr := runCLI(args...)
			if code != tc.wantCode {
				t.Errorf("exit %d, want %d", code, tc.wantCode)
			}
			if !strings.HasSuffix(stdout, tc.wantStdout) || (tc.wantStdout == "" && stdout != "") {
				t.Errorf("stdout %q, want it to end with %q", stdout, tc.wantStdout)
			}
			if stderr != tc.wantStderr {
				t.Errorf("stderr %q, want %q", stderr, tc.wantStderr)
			}
		})
	}
}

// Exit 2 and one line on stderr when there is no daemon.
func TestRunNoDaemon(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"replicator wait", []string{"wait", "-layer", "4"}},
		{"replicator status", []string{"status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			url := unusedURL(t)
			code, stdout, stderr := runCLI(append(tc.args, "--url", url)...)
			want := tc.name + ": the replicator daemon is not reachable at " + url + "; start it with `replicator daemon` (or its systemd unit)\n"
			if code != exit.Usage || stdout != "" || stderr != want {
				t.Errorf("exit %d stdout %q stderr %q, want exit 2 and %q", code, stdout, stderr, want)
			}
		})
	}
}

// The environment beats the flag: REPLICATOR_URL names the daemon even when --url
// names another.
func TestRunURLFromEnvironment(t *testing.T) {
	isolate(t)
	t.Setenv("REPLICATOR_URL", newFakeDaemon(t))
	if code, stdout, stderr := runCLI("wait", "--layer", "4", "--url", unusedURL(t)); code != exit.OK || stdout != reachedLine || stderr != "" {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// An error that is neither a usage error nor an exit code is printed after
// the command's name, without the usage, and exits 1.
func TestRunError(t *testing.T) {
	configHome, _ := isolate(t)
	dir := filepath.Join(configHome, "replicator")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("host: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI("wait", "--layer", "4", "--url", unusedURL(t))
	if code != exit.Failure || stdout != "" {
		t.Errorf("exit %d stdout %q, want exit 1 and no output", code, stdout)
	}
	if !strings.HasPrefix(stderr, "replicator wait: config file "+path+": ") || strings.Contains(stderr, "Usage:") ||
		strings.Count(stderr, "\n") != 1 {
		t.Errorf("stderr %q, want one line naming the command and the file", stderr)
	}
}

// Every command creates the config and state directories, for the owner
// only; version does not.
func TestRunCreatesDirs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"wait", []string{"wait", "--layer", "4", "--url", "{url}"}, true},
		{"status", []string{"status", "--url", "{url}"}, true},
		{"version", []string{"version"}, false},
		{"--version", []string{"--version"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configHome, stateHome := isolate(t)
			url := unusedURL(t)
			args := slices.Clone(tc.args)
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], "{url}", url)
			}
			runCLI(args...)
			for _, d := range []string{filepath.Join(configHome, "replicator"), filepath.Join(stateHome, "replicator")} {
				fi, err := os.Stat(d)
				if !tc.want {
					if err == nil {
						t.Errorf("%s was created", d)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s was not created: %v", d, err)
					continue
				}
				if fi.Mode().Perm() != 0o700 {
					t.Errorf("%s has mode %v, want 0700", d, fi.Mode().Perm())
				}
			}
		})
	}
}

func TestRootCommands(t *testing.T) {
	root := NewRootCmd()
	var got []string
	for _, c := range root.Commands() {
		got = append(got, c.Name())
	}
	slices.Sort(got)
	want := []string{"artifacts", "cad", "daemon", "lifetime", "maintenance", "printers", "queue", "spools", "status", "storage-usage", "timelapse", "version", "wait"}
	if !slices.Equal(got, want) {
		t.Errorf("commands %q, want %q", got, want)
	}
	if root.Name() != "replicator" || !root.SilenceUsage || !root.SilenceErrors {
		t.Errorf("root %q: silence usage %v, errors %v", root.Name(), root.SilenceUsage, root.SilenceErrors)
	}
}
