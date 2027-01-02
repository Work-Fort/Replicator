package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// isolate points HOME and the XDG directories at temporary directories and
// removes every variable the configuration reads, so a test sees neither
// the machine's configuration nor its environment. It returns the replicator
// config directory (not yet created).
func isolate(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "REPLICATOR_") || legacyEnv[name] != "" {
			// Setenv registers the restore; the variable itself must be gone.
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	return filepath.Join(base, "config", "replicator")
}

// writeFile writes body to path with exactly mode, creating its directory.
func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode is subject to the umask.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mustLoad(t *testing.T) {
	t.Helper()
	if err := Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

const fakeSecret = "s3cr3t-value"

func TestLoadDefaults(t *testing.T) {
	dir := isolate(t)
	mustLoad(t)
	if keys := K.Keys(); len(keys) != 0 {
		t.Errorf("keys %q, want none: nothing is built in", keys)
	}
	if AccessCode().Set() {
		t.Error("a secret is set without any source")
	}
	if got, want := ClientURL(nil), "http://127.0.0.1:3266"; got != want {
		t.Errorf("ClientURL %q, want %q", got, want)
	}
	if got, want := ConfigPath(), filepath.Join(dir, "config.yaml"); got != want {
		t.Errorf("ConfigPath %q, want %q", got, want)
	}
	if got, want := SecretsPath(), filepath.Join(dir, "secrets.yaml"); got != want {
		t.Errorf("SecretsPath %q, want %q", got, want)
	}
	if got, want := StatePath(), filepath.Join(os.Getenv("XDG_STATE_HOME"), "replicator"); got != want {
		t.Errorf("StatePath %q, want %q", got, want)
	}
}

// Without the XDG variables the paths are under HOME.
func TestPathsUnderHome(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if got, want := ConfigPath(), filepath.Join(home, ".config", "replicator", "config.yaml"); got != want {
		t.Errorf("ConfigPath %q, want %q", got, want)
	}
	if got, want := StatePath(), filepath.Join(home, ".local", "state", "replicator"); got != want {
		t.Errorf("StatePath %q, want %q", got, want)
	}
}

const fileYAML = `host: printer.example:1883
http:
  port: 8080
printer:
  list: /srv/list.json
slicer: /opt/slicer
log:
  level: debug
bind: 192.0.2.1
port: 4000
shutdown:
  timeout: 5
url: http://192.0.2.1:4000
`

func TestLoadSources(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string // config.yaml, mode 0644
		env  map[string]string
		want map[string]string
	}{
		{
			name: "YAML file",
			file: fileYAML,
			want: map[string]string{
				KeyHost: "printer.example:1883", KeyHTTPPort: "8080", KeyPrinterList: "/srv/list.json", KeySlicer: "/opt/slicer",
				KeyLogLevel: "debug",
				KeyBind:     "192.0.2.1", KeyPort: "4000", KeyShutdownTimeout: "5", KeyURL: "http://192.0.2.1:4000",
			},
		},
		{
			name: "env overrides file",
			file: fileYAML,
			env:  map[string]string{"REPLICATOR_HOST": "192.0.2.10", "REPLICATOR_HTTP_PORT": "8081", "REPLICATOR_LOG_LEVEL": "warn", "REPLICATOR_PORT": "4001"},
			want: map[string]string{
				KeyHost: "192.0.2.10", KeyHTTPPort: "8081", KeyLogLevel: "warn", KeyPort: "4001",
				// Untouched keys keep the file's value.
				KeyBind: "192.0.2.1",
			},
		},
		{
			name: "legacy unprefixed variables",
			env: map[string]string{
				"ELEGOO_SLICER": "/opt/slicer",
			},
			want: map[string]string{
				KeySlicer: "/opt/slicer",
			},
		},
		{
			name: "legacy variables override the file",
			file: fileYAML,
			env:  map[string]string{"ELEGOO_SLICER": "/usr/bin/slicer"},
			want: map[string]string{KeySlicer: "/usr/bin/slicer"},
		},
		{
			name: "prefixed variables",
			env: map[string]string{
				"REPLICATOR_HOST": "192.0.2.10:1884", "REPLICATOR_HTTP_PORT": "8082", "REPLICATOR_ACCESS_CODE": fakeSecret, "REPLICATOR_PRINTER_LIST": "/srv/list.json",
				"REPLICATOR_LOG_LEVEL": "error", "REPLICATOR_BIND": "0.0.0.0", "REPLICATOR_PORT": "4002", "REPLICATOR_SHUTDOWN_TIMEOUT": "7",
				"REPLICATOR_URL": "http://127.0.0.1:4002", "REPLICATOR_SLICER": "/opt/slicer",
			},
			want: map[string]string{
				KeyHost: "192.0.2.10:1884", KeyHTTPPort: "8082", KeyAccessCode: fakeSecret, KeyPrinterList: "/srv/list.json",
				KeyLogLevel: "error", KeyBind: "0.0.0.0", KeyPort: "4002", KeyShutdownTimeout: "7",
				KeyURL: "http://127.0.0.1:4002", KeySlicer: "/opt/slicer",
			},
		},
		{
			name: "prefixed beats legacy",
			env: map[string]string{
				"ELEGOO_SLICER": "/legacy/slicer", "REPLICATOR_SLICER": "/opt/slicer",
			},
			want: map[string]string{KeySlicer: "/opt/slicer"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			if tc.file != "" {
				writeFile(t, filepath.Join(dir, "config.yaml"), tc.file, 0o644)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			for key, want := range tc.want {
				if got := K.String(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestLoadTypedValues(t *testing.T) {
	dir := isolate(t)
	writeFile(t, filepath.Join(dir, "config.yaml"), fileYAML, 0o644)
	t.Setenv("REPLICATOR_SHUTDOWN_TIMEOUT", "9")
	mustLoad(t)
	if got := K.Int(KeyPort); got != 4000 {
		t.Errorf("port from the file = %d, want 4000", got)
	}
	if got := K.Int(KeyShutdownTimeout); got != 9 {
		t.Errorf("shutdown.timeout from the environment = %d, want 9", got)
	}
	if got := K.Int(KeyHTTPPort); got != 8080 {
		t.Errorf("http.port from the file = %d, want 8080", got)
	}
}

// The port of the printer's HTTP service is its own key: it is not the
// daemon's port, and unset it is 0 (the standard port).
func TestLoadHTTPPort(t *testing.T) {
	for _, tc := range []struct {
		name     string
		file     string
		env      map[string]string
		want     int
		wantPort int // the daemon's own port
	}{
		{name: "unset", want: 0},
		{name: "from the file", file: "http:\n  port: 8080\nport: 4000\n", want: 8080, wantPort: 4000},
		{name: "from the environment", env: map[string]string{"REPLICATOR_HTTP_PORT": "8081"}, want: 8081},
		{name: "the environment beats the file", file: "http:\n  port: 8080\n", env: map[string]string{"REPLICATOR_HTTP_PORT": "8081"}, want: 8081},
		{name: "the daemon's port is another key", env: map[string]string{"REPLICATOR_PORT": "4001"}, want: 0, wantPort: 4001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			if tc.file != "" {
				writeFile(t, filepath.Join(dir, "config.yaml"), tc.file, 0o644)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			if got := K.Int(KeyHTTPPort); got != tc.want {
				t.Errorf("http.port = %d, want %d", got, tc.want)
			}
			if got := K.Int(KeyPort); got != tc.wantPort {
				t.Errorf("port = %d, want %d", got, tc.wantPort)
			}
		})
	}
}

// Load starts from nothing each time: a key of an earlier Load is gone.
func TestLoadResets(t *testing.T) {
	isolate(t)
	t.Setenv("REPLICATOR_HOST", "192.0.2.10")
	mustLoad(t)
	if !K.Exists(KeyHost) {
		t.Fatal("host not loaded")
	}
	if err := os.Unsetenv("REPLICATOR_HOST"); err != nil {
		t.Fatal(err)
	}
	mustLoad(t)
	if K.Exists(KeyHost) {
		t.Errorf("host %q survived a second Load", K.String(KeyHost))
	}
}

func TestSecretsFile(t *testing.T) {
	const secrets = "access:\n  code: from-secrets\n"
	for _, tc := range []struct {
		name string
		// set prepares the files and the environment; dir is the config
		// directory, other a directory outside it.
		set      func(t *testing.T, dir, other string)
		wantCode string
	}{
		{
			name: "loaded from the default path",
			set: func(t *testing.T, dir, _ string) {
				writeFile(t, filepath.Join(dir, "secrets.yaml"), secrets, 0o600)
			},
			wantCode: "from-secrets",
		},
		{
			name: "beats config.yaml",
			set: func(t *testing.T, dir, _ string) {
				writeFile(t, filepath.Join(dir, "config.yaml"), "access:\n  code: from-config\n", 0o600)
				writeFile(t, filepath.Join(dir, "secrets.yaml"), "access:\n  code: from-secrets\n", 0o600)
			},
			wantCode: "from-secrets",
		},
		{
			name: "the environment beats it",
			set: func(t *testing.T, dir, _ string) {
				writeFile(t, filepath.Join(dir, "secrets.yaml"), secrets, 0o600)
				t.Setenv("REPLICATOR_ACCESS_CODE", "from-env")
			},
			wantCode: "from-env",
		},
		{
			name: "REPLICATOR_SECRETS_FILE",
			set: func(t *testing.T, dir, other string) {
				// The default path is not read then.
				writeFile(t, filepath.Join(dir, "secrets.yaml"), "access:\n  code: from-default\n", 0o600)
				p := filepath.Join(other, "elsewhere.yaml")
				writeFile(t, p, secrets, 0o600)
				t.Setenv("REPLICATOR_SECRETS_FILE", p)
			},
			wantCode: "from-secrets",
		},
		{
			name: "secrets.file in config.yaml",
			set: func(t *testing.T, dir, other string) {
				p := filepath.Join(other, "elsewhere.yaml")
				writeFile(t, p, secrets, 0o600)
				writeFile(t, filepath.Join(dir, "config.yaml"), "secrets:\n  file: "+p+"\n", 0o644)
			},
			wantCode: "from-secrets",
		},
		{
			name: "REPLICATOR_SECRETS_FILE beats secrets.file",
			set: func(t *testing.T, dir, other string) {
				a, b := filepath.Join(other, "a.yaml"), filepath.Join(other, "b.yaml")
				writeFile(t, a, "access:\n  code: from-a\n", 0o600)
				writeFile(t, b, "access:\n  code: from-b\n", 0o600)
				writeFile(t, filepath.Join(dir, "config.yaml"), "secrets:\n  file: "+a+"\n", 0o644)
				t.Setenv("REPLICATOR_SECRETS_FILE", b)
			},
			wantCode: "from-b",
		},
		{
			name: "a missing secrets file is not an error",
			set: func(t *testing.T, _, other string) {
				t.Setenv("REPLICATOR_SECRETS_FILE", filepath.Join(other, "none.yaml"))
			},
			wantCode: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			tc.set(t, dir, t.TempDir())
			mustLoad(t)
			if got := AccessCode().Reveal(); got != tc.wantCode {
				t.Errorf("access code %q, want %q", got, tc.wantCode)
			}
		})
	}
}

func TestSecretFileModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string // in the config directory
		body string
		mode os.FileMode
		ok   bool
	}{
		{"secrets file 0600", "secrets.yaml", "access:\n  code: " + fakeSecret + "\n", 0o600, true},
		{"secrets file 0400", "secrets.yaml", "access:\n  code: " + fakeSecret + "\n", 0o400, true},
		{"secrets file 0644", "secrets.yaml", "access:\n  code: " + fakeSecret + "\n", 0o644, false},
		{"secrets file 0640", "secrets.yaml", "access:\n  code: " + fakeSecret + "\n", 0o640, false},
		{"secrets file 0604", "secrets.yaml", "access:\n  code: " + fakeSecret + "\n", 0o604, false},
		{"secrets file 0644 without a secret", "secrets.yaml", "host: printer.example\n", 0o644, false},
		{"config.yaml with access.code 0644", "config.yaml", "access:\n  code: " + fakeSecret + "\n", 0o644, false},
		{"config.yaml with access.code 0600", "config.yaml", "access:\n  code: " + fakeSecret + "\n", 0o600, true},
		{"config.yaml without a secret 0644", "config.yaml", "host: printer.example\n", 0o644, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			path := filepath.Join(dir, tc.file)
			writeFile(t, path, tc.body, tc.mode)
			err := Load()
			if tc.ok {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Load accepted a secret readable by others")
			}
			for _, want := range []string{path, "chmod 600", fmt.Sprintf("%#o", tc.mode)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
			if strings.Contains(err.Error(), fakeSecret) {
				t.Errorf("error %q holds the secret", err)
			}
			if K.Exists(KeyAccessCode) || K.Exists(KeyHost) {
				t.Error("the refused file was loaded all the same")
			}
		})
	}
}

func TestLoadUnparsableFile(t *testing.T) {
	for _, file := range []string{"config.yaml", "secrets.yaml"} {
		t.Run(file, func(t *testing.T) {
			dir := isolate(t)
			path := filepath.Join(dir, file)
			writeFile(t, path, "host: [unclosed\n\tbad: : :\n", 0o600)
			err := Load()
			if err == nil {
				t.Fatal("Load accepted a file that is not YAML")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}

func TestInitStateDir(t *testing.T) {
	dir := isolate(t)
	for range 2 { // again, on an existing directory
		if err := InitStateDir(); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(StatePath())
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, want a directory with 0700", fi.Mode())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the config directory was made, too: %v", err)
	}
}

func TestInitStateDirFails(t *testing.T) {
	isolate(t)
	// A file where the state directory's parent should be.
	blocker := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocker, "", 0o600)
	t.Setenv("XDG_STATE_HOME", blocker)
	err := InitStateDir()
	if err == nil || !strings.Contains(err.Error(), filepath.Join(blocker, "replicator")) {
		t.Errorf("err %v, want one naming the directory", err)
	}
}

func testFlags(t *testing.T, args ...string) *pflag.FlagSet {
	t.Helper()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("host", "flag-default.example", "")
	fs.String("log-level", "info", "")
	fs.Int("port", DefaultPort, "")
	fs.Int("shutdown-timeout", 60, "")
	fs.String("url", "", "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestStringAndInt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		env         map[string]string
		args        []string
		wantHost    string
		wantLevel   string
		wantPort    int
		wantTimeout int
	}{
		{"flag defaults when the keys are unset", nil, nil, "flag-default.example", "info", DefaultPort, 60},
		{"flags given, keys unset", nil,
			[]string{"--host", "printer.example", "--log-level", "debug", "--port", "4000", "--shutdown-timeout", "5"},
			"printer.example", "debug", 4000, 5},
		{"koanf beats the flag", map[string]string{
			"REPLICATOR_HOST": "192.0.2.10", "REPLICATOR_LOG_LEVEL": "warn", "REPLICATOR_PORT": "4001", "REPLICATOR_SHUTDOWN_TIMEOUT": "7",
		},
			[]string{"--host", "printer.example", "--log-level", "debug", "--port", "4000", "--shutdown-timeout", "5"},
			"192.0.2.10", "warn", 4001, 7},
		{"koanf beats the flag's default", map[string]string{"REPLICATOR_PORT": "4001"}, nil,
			"flag-default.example", "info", 4001, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			fs := testFlags(t, tc.args...)
			if got := String(fs, "host"); got != tc.wantHost {
				t.Errorf("host %q, want %q", got, tc.wantHost)
			}
			// A dash in the flag is a dot in the key.
			if got := String(fs, "log-level"); got != tc.wantLevel {
				t.Errorf("log-level %q, want %q", got, tc.wantLevel)
			}
			if got := Int(fs, "port"); got != tc.wantPort {
				t.Errorf("port %d, want %d", got, tc.wantPort)
			}
			if got := Int(fs, "shutdown-timeout"); got != tc.wantTimeout {
				t.Errorf("shutdown-timeout %d, want %d", got, tc.wantTimeout)
			}
		})
	}
}

func TestSecretNeverPrints(t *testing.T) {
	s := NewSecret(fakeSecret)
	if s.Reveal() != fakeSecret || !s.Set() {
		t.Fatal("Reveal/Set do not give the value")
	}
	type holder struct {
		Name  string
		Token Secret
		Ptr   *Secret
	}
	h := holder{Name: "n", Token: s, Ptr: &s}

	var text, jsonLog bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("msg", "secret", s, "ptr", &s, "holder", h, slog.Any("any", s))
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("msg", "secret", s, "ptr", &s, "holder", h, slog.Any("any", s))
	marshaled, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	marshaledBare, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, got    string
		wantRedacted bool
	}{
		{"%v", fmt.Sprintf("%v", s), true},
		{"%+v", fmt.Sprintf("%+v", s), true},
		{"%#v", fmt.Sprintf("%#v", s), true},
		{"%s", fmt.Sprintf("<%s>", s), true},
		{"%q", fmt.Sprintf("%q", s), true},
		{"%v pointer", fmt.Sprintf("%v", &s), true},
		{"%v in a struct", fmt.Sprintf("%v", h), true},
		{"%+v in a struct", fmt.Sprintf("%+v", h), true},
		{"%#v in a struct", fmt.Sprintf("%#v", h), true},
		{"Sprint", fmt.Sprint(s), true},
		{"String", s.String(), true},
		{"slog text", text.String(), true},
		{"slog JSON", jsonLog.String(), true},
		{"json.Marshal of a struct", string(marshaled), true},
		{"json.Marshal", string(marshaledBare), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.got, fakeSecret) {
				t.Errorf("the secret is in %q", tc.got)
			}
			if tc.wantRedacted && !strings.Contains(tc.got, "[redacted]") {
				t.Errorf("%q has no [redacted] placeholder", tc.got)
			}
		})
	}
}

// An empty secret prints as nothing, so "not set" is told from "hidden".
func TestSecretEmpty(t *testing.T) {
	var s Secret
	if s.Set() || s.Reveal() != "" {
		t.Error("the zero Secret is set")
	}
	if got := fmt.Sprintf("%v", s); got != "" {
		t.Errorf("%%v of an empty secret = %q", got)
	}
	b, err := json.Marshal(struct{ S Secret }{})
	if err != nil || string(b) != `{"S":""}` {
		t.Errorf("json %s, %v", b, err)
	}
}

func TestSecretAccessors(t *testing.T) {
	isolate(t)
	t.Setenv("REPLICATOR_ACCESS_CODE", fakeSecret)
	mustLoad(t)
	if got := AccessCode(); got.Reveal() != fakeSecret || got.String() != "[redacted]" {
		t.Errorf("AccessCode: reveal %q, string %q", got.Reveal(), got.String())
	}
}

func TestClientURL(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		args    []string
		noFlags bool
		want    string
	}{
		{name: "default", want: "http://127.0.0.1:3266"},
		{name: "no flag set at all", noFlags: true, want: "http://127.0.0.1:3266"},
		{name: "url key", env: map[string]string{"REPLICATOR_URL": "http://192.0.2.1:4000"}, want: "http://192.0.2.1:4000"},
		{name: "url key beats the flag", env: map[string]string{"REPLICATOR_URL": "http://192.0.2.1:4000"},
			args: []string{"--url", "http://192.0.2.2:5000"}, want: "http://192.0.2.1:4000"},
		{name: "flag", args: []string{"--url", "http://192.0.2.2:5000"}, want: "http://192.0.2.2:5000"},
		{name: "flag beats bind and port", env: map[string]string{"REPLICATOR_BIND": "192.0.2.1", "REPLICATOR_PORT": "4000"},
			args: []string{"--url", "http://192.0.2.2:5000"}, want: "http://192.0.2.2:5000"},
		{name: "trailing slashes are dropped", args: []string{"--url", "http://192.0.2.2:5000//"}, want: "http://192.0.2.2:5000"},
		{name: "derived from port", env: map[string]string{"REPLICATOR_PORT": "4000"}, want: "http://127.0.0.1:4000"},
		{name: "derived from bind", env: map[string]string{"REPLICATOR_BIND": "192.0.2.1"}, want: "http://192.0.2.1:3266"},
		{name: "derived from bind and port", env: map[string]string{"REPLICATOR_BIND": "192.0.2.1", "REPLICATOR_PORT": "4000"}, want: "http://192.0.2.1:4000"},
		{name: "0.0.0.0 is reached over loopback", env: map[string]string{"REPLICATOR_BIND": "0.0.0.0", "REPLICATOR_PORT": "4000"}, want: "http://127.0.0.1:4000"},
		{name: ":: is reached over loopback", env: map[string]string{"REPLICATOR_BIND": "::"}, want: "http://127.0.0.1:3266"},
		{name: "IPv6 bind is bracketed", env: map[string]string{"REPLICATOR_BIND": "::1"}, want: "http://[::1]:3266"},
		{name: "host name bind", env: map[string]string{"REPLICATOR_BIND": "localhost"}, want: "http://localhost:3266"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			var fs *pflag.FlagSet
			if !tc.noFlags {
				fs = testFlags(t, tc.args...)
			}
			if got := ClientURL(fs); got != tc.want {
				t.Errorf("ClientURL = %q, want %q", got, tc.want)
			}
		})
	}
}

// A flag set without a url flag (the daemon's) does not break ClientURL.
func TestClientURLWithoutURLFlag(t *testing.T) {
	isolate(t)
	mustLoad(t)
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.Int("port", 1, "")
	if got, want := ClientURL(fs), "http://127.0.0.1:3266"; got != want {
		t.Errorf("ClientURL = %q, want %q", got, want)
	}
}

func TestNewLogger(t *testing.T) {
	for _, tc := range []struct {
		name   string
		level  string // REPLICATOR_LOG_LEVEL; "" leaves it unset
		def    string
		format string
		// wantLogged are the levels that come out.
		wantDebug, wantInfo, wantWarn bool
		wantErr                       bool
	}{
		{name: "default info", def: "info", format: FormatJSON, wantInfo: true, wantWarn: true},
		{name: "default warn", def: "warn", format: FormatText, wantWarn: true},
		{name: "configured debug beats the default", level: "debug", def: "warn", format: FormatJSON, wantDebug: true, wantInfo: true, wantWarn: true},
		{name: "configured error", level: "error", def: "info", format: FormatText},
		{name: "level names are case-insensitive", level: "WARN", def: "info", format: FormatText, wantWarn: true},
		{name: "unknown level", level: "chatty", def: "info", format: FormatJSON, wantErr: true},
		{name: "unknown default", def: "chatty", format: FormatJSON, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			if tc.level != "" {
				t.Setenv("REPLICATOR_LOG_LEVEL", tc.level)
			}
			mustLoad(t)
			var buf bytes.Buffer
			log, err := NewLogger(&buf, tc.format, tc.def)
			if tc.wantErr {
				if err == nil {
					t.Fatal("no error for an unknown level")
				}
				for _, want := range []string{"REPLICATOR_LOG_LEVEL", "log.level"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not mention %s", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			log.Debug("at-debug")
			log.Info("at-info")
			log.Warn("at-warn")
			log.Error("at-error")
			out := buf.String()
			for msg, want := range map[string]bool{
				"at-debug": tc.wantDebug, "at-info": tc.wantInfo, "at-warn": tc.wantWarn, "at-error": true,
			} {
				if got := strings.Contains(out, msg); got != want {
					t.Errorf("%s logged: %v, want %v (output %q)", msg, got, want, out)
				}
			}
			// The format: JSON objects, or key=value text.
			first, _, _ := strings.Cut(out, "\n")
			isJSON := json.Valid([]byte(first))
			if isJSON != (tc.format == FormatJSON) {
				t.Errorf("format %s, but the first line is %q", tc.format, first)
			}
		})
	}
}

func TestRedactedURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://service.example/path", "https://service.example/path"},
		{"https://user:" + fakeSecret + "@service.example/path", "https://service.example/path"},
		{"https://user@service.example:8443/x?y=1", "https://service.example:8443/x?y=1"},
		{"http://127.0.0.1:3266", "http://127.0.0.1:3266"},
		{"", ""},
		{"http://user:" + fakeSecret + "@[::1", "(unparsable URL)"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got := RedactedURL(tc.in)
			if got != tc.want {
				t.Errorf("RedactedURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if strings.Contains(got, fakeSecret) {
				t.Errorf("the password is in %q", got)
			}
		})
	}
}
