package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
	"github.com/Work-Fort/Replicator/internal/infra/sealbox"
)

const (
	staticCode  = "St4ticCode"
	rotatedCode = "R0tatedCode"
	typoCode    = "Typ0Code"
)

// credentialRig is a daemon with a sealing key, the whole of a fake printer and
// people who are signed in. Its configured access code is staticCode, which the
// printer does not take.
type credentialRig struct {
	*cc2Rig
	device *printertest.Device
	dsn    string

	mu      sync.Mutex
	answers strings.Builder // every answer about credentials
}

var sealingKey = config.NewSecret(strings.Repeat("k", 32))

func startCredentials(t *testing.T, iss *oidctest.Issuer, dsn string, mod func(*ServerConfig)) *credentialRig {
	t.Helper()
	r := &credentialRig{cc2Rig: &cc2Rig{files: map[string]string{}, iss: iss}, device: printertest.NewDevice(t), dsn: dsn}
	r.testDaemon = startDaemonWith(t, cc2State(domain.StateIdle, 0, ""), nil, func(cfg *ServerConfig) {
		all := []string{"*"}
		cfg.DSN, cfg.PrinterID, cfg.PrinterHTTPPort = dsn, "prt_real", r.device.HTTPPort
		cfg.AccessCode, cfg.SealingKey = config.NewSecret(staticCode), sealingKey
		cfg.PrinterSerial = config.NewSecret(printertest.SerialNumber)
		cfg.Artifacts = config.ArtifactSettings{Dir: t.TempDir()}
		cfg.PrinterOptions = func(o *printer.Options) {
			o.DiscoveryPort = r.device.DiscoveryPort
		}
		cfg.OIDC = config.OIDCSettings{Issuer: iss.URL, Grants: []config.OIDCGrant{
			{Subject: "usr_kim", Printers: all, Permissions: all},
			{Subject: "usr_configure", Printers: []string{"prt_real"}, Permissions: []string{domain.PermPrinterConfigure}},
			{Subject: "usr_elsewhere", Printers: []string{"prt_other"}, Permissions: []string{domain.PermPrinterConfigure}},
			{Subject: "usr_status", Printers: all, Permissions: []string{domain.PermStatusRead}},
			{Subject: "usr_queue", Printers: all, Permissions: domain.QueuePermissions},
			{Subject: "usr_bridge", Printers: all, Permissions: []string{domain.PermPrinterBridge}},
			{Subject: "flow-worker", Printers: all, Permissions: all},
		}}
		if mod != nil {
			mod(cfg)
		}
	})
	r.person = r.token("usr_kim", "user")
	r.within("the daemon", func() bool { return r.do(http.MethodGet, "/v1/printers", nil, nil) == 200 })
	return r
}

// change sends a change of an access code, and returns the HTTP status with the
// answer or the code of the refusal.
func (r *credentialRig) change(printerID, body string) (int, *replicatorv1.UpdatePrinterCredentialsResponse, string) {
	r.t.Helper()
	status, raw := r.raw(http.MethodPost, printerID, r.person, body)
	out, problem := &replicatorv1.UpdatePrinterCredentialsResponse{}, &commonv1.Problem{}
	if status == 200 {
		if err := protojson.Unmarshal(raw, out); err != nil {
			r.t.Errorf("%v in %s", err, raw)
		}
	} else if err := protojson.Unmarshal(raw, problem); err != nil {
		r.t.Errorf("%v in %s", err, raw)
	}
	return status, out, problem.GetCode()
}

func (r *credentialRig) raw(method, printerID, token, body string) (int, []byte) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, r.url+"/v1/printers/"+printerID+"/credentials", strings.NewReader(body))
	if err != nil {
		r.t.Error(err)
		return 0, nil
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Error(err)
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
		r.t.Errorf("Cache-Control %q", got)
	}
	r.mu.Lock()
	r.answers.Write(b)
	r.mu.Unlock()
	return resp.StatusCode, b
}

func access(code string, force bool) string {
	return fmt.Sprintf(`{"access_code":%q,"force":%t}`, code, force)
}

// saved is a change that must succeed.
func (r *credentialRig) saved(code string, force, wantVerified bool) {
	r.t.Helper()
	status, out, refusal := r.change("prt_real", access(code, force))
	if status != 200 || out.GetVerified() != wantVerified || out.GetForced() == wantVerified || out.GetPrinterId() != "prt_real" {
		r.t.Fatalf("HTTP %d %s, %v; want it saved, verified %t\n%s", status, refusal, out, wantVerified, r.log)
	}
}

// refused is a change that must fail and change nothing.
func (r *credentialRig) refused(what, body string, wantStatus int, wantCode string) {
	r.t.Helper()
	before := r.stored()
	if status, _, code := r.change("prt_real", body); status != wantStatus || code != wantCode {
		r.t.Errorf("%s: HTTP %d %q, want %d %q", what, status, code, wantStatus, wantCode)
	}
	if after := r.stored(); after != before {
		r.t.Errorf("%s: the stored credential or its audit log has changed", what)
	}
}

func (r *credentialRig) db() *sql.DB {
	r.t.Helper()
	driver, dsn := "sqlite", r.dsn+"?_pragma=busy_timeout(5000)"
	if strings.HasPrefix(r.dsn, "postgres") {
		driver, dsn = "pgx", r.dsn
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	return db
}

// stored is everything that the database has on credentials, as text.
func (r *credentialRig) stored() string {
	r.t.Helper()
	db := r.db()
	defer func() { _ = db.Close() }()
	var out strings.Builder
	for _, q := range []string{
		`SELECT printer_id, kid, nonce, ciphertext FROM printer_credentials ORDER BY printer_id`,
		`SELECT entity_type || ' ' || entity_id, actor_issuer || ' ' || actor_subject || ' ' || actor_type, metadata_json, '' FROM state_transitions WHERE trigger = 'credentials_updated' ORDER BY id`,
	} {
		rows, err := db.QueryContext(r.t.Context(), q)
		if err != nil {
			r.t.Fatal(err)
		}
		for rows.Next() {
			var a, b string
			var c, d []byte
			if err := rows.Scan(&a, &b, &c, &d); err != nil {
				r.t.Fatal(err)
			}
			_, _ = fmt.Fprintf(&out, "%s|%s|%s|%s\n", a, b, c, d)
		}
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
		_ = rows.Close()
	}
	return out.String()
}

func (r *credentialRig) link(printerID string) *replicatorv1.PrinterStatus {
	r.t.Helper()
	out := &replicatorv1.PrinterStatusResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers/"+printerID+"/status", nil, out), 200)
	return out.GetStatus()
}

func (r *credentialRig) awaitLink(phase replicatorv1.LinkPhase, reason string) {
	r.t.Helper()
	r.within(phase.String()+" "+reason, func() bool {
		l := r.link("prt_real").GetLink()
		return l.GetPhase() == phase && l.GetReason() == reason
	})
}

// signedInWith waits until the printer's connection was made with the code.
func (r *credentialRig) signedInWith(code string) {
	r.t.Helper()
	r.within("a connection with the access code", func() bool {
		all := r.fp.Connects()
		return len(all) > 0 && all[len(all)-1].Password == code && r.link("prt_real").GetLink().GetPhase() == up
	})
}

const (
	up   = replicatorv1.LinkPhase_LINK_PHASE_UP
	down = replicatorv1.LinkPhase_LINK_PHASE_DOWN
)

// wantNoLeak checks that no answer and no log line has an access code or the
// serial number, and no answer the address.
func (r *credentialRig) wantNoLeak(codes ...string) {
	r.t.Helper()
	r.mu.Lock()
	answers := r.answers.String()
	r.mu.Unlock()
	log := r.log.String()
	for _, secret := range append(codes, staticCode, printertest.AccessCode, printertest.SerialNumber, "F01OTHERSERIAL2") {
		if strings.Contains(answers, secret) {
			r.t.Errorf("an answer holds %q: %s", secret, answers)
		}
		if strings.Contains(log, secret) {
			r.t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	if strings.Contains(answers, "127.0.0.1") {
		r.t.Errorf("an answer holds the address: %s", answers)
	}
	if r.device.Leaked() {
		r.t.Error("an access code was sent over UDP")
	}
}

func sqliteFile(t *testing.T) string { return filepath.Join(t.TempDir(), "replicator.db") }

func TestPrinterCredentialsAuthAndBridgeBoundary(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	const static = "static-0123456789-0123456789-0123456789-"
	var tokens []string
	r := startCredentials(t, iss, sqliteFile(t), func(cfg *ServerConfig) {
		token := func(name string) config.Secret {
			tokens = append(tokens, static+name)
			return config.NewSecret(static + name)
		}
		both := []string{"prt_real", bridged}
		cfg.OperatorToken = token("operator")
		cfg.StatusReaders = []config.StatusReader{{Name: "dash", Token: token("reader"), Printers: both}}
		cfg.QueueClients = []config.QueueClient{{Name: "queue", Token: token("queue"), Permissions: domain.QueuePermissions, Printers: both}}
		cfg.Clients = []config.Client{{Name: "svc", Token: token("client"), Permissions: append([]string{domain.PermStatusRead}, domain.QueuePermissions...), Printers: both}}
		cfg.FakePrinters = []string{"prt_fake"}
	})
	r.bridge(r.token("usr_kim", "user"), hello(false))

	// What a client reads before it asks anybody for an access code.
	list := &replicatorv1.ListPrintersResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers", nil, list), 200)
	modes := map[string]replicatorv1.PrinterManagementMode{}
	for _, p := range list.GetPrinters() {
		modes[p.GetPrinterId()] = p.GetManagementMode()
	}
	for id, want := range map[string]replicatorv1.PrinterManagementMode{
		"prt_real": replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_DIRECT,
		bridged:    replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_BRIDGED,
		"prt_fake": replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_UNSPECIFIED,
	} {
		if got := r.link(id).GetManagementMode(); modes[id] != want || got != want {
			t.Errorf("%s is %v in the list and %v in its status, want %v", id, modes[id], got, want)
		}
	}

	_, want := r.raw(http.MethodPost, "prt_none", r.person, access(rotatedCode, true))
	before := r.stored()
	callers := map[string]string{
		"agent with *":     r.token("flow-worker", "agent"),
		"service with *":   r.token("flow-worker", "service"),
		"worker with *":    r.token("flow-worker", "worker"),
		"API key with *":   r.token("usr_kim", "api_key"),
		"on behalf with *": iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user", "act": map[string]any{"sub": "flow-worker"}}),
		"status only":      r.token("usr_status", "user"),
		"queue only":       r.token("usr_queue", "user"),
		"bridge only":      r.token("usr_bridge", "user"),
		"no grant":         r.token("usr_nobody", "user"),
		"another printer":  r.token("usr_elsewhere", "user"),
	}
	for _, token := range tokens {
		callers[strings.TrimPrefix(token, static)] = token
	}
	for name, token := range callers {
		for _, id := range []string{"prt_real", bridged, "prt_none", "prt_fake", "not-an-id"} {
			// The body is not looked at: a bad one is no other answer.
			for _, body := range []string{access(rotatedCode, true), `{"host":"printer.example"`} {
				if status, got := r.raw(http.MethodPost, id, token, body); status != 404 || !bytes.Equal(got, want) {
					t.Errorf("%s at %s: HTTP %d %s, want 404 %s", name, id, status, got, want)
				}
			}
		}
	}
	// A person who may does not learn more of what there is not.
	for _, id := range []string{"prt_none", "prt_fake", "not-an-id"} {
		if status, got := r.raw(http.MethodPost, id, r.person, `{`); status != 404 || !bytes.Equal(got, want) {
			t.Errorf("%s: HTTP %d %s, want 404", id, status, got)
		}
	}
	for _, token := range []string{"", "nonsense"} {
		if status, _ := r.raw(http.MethodPost, bridged, token, access(rotatedCode, true)); status != 401 {
			t.Errorf("without a valid token: HTTP %d, want 401", status)
		}
	}
	// Only who may configure it is told that it is bridged, whatever the body.
	for _, body := range []string{access(rotatedCode, false), access(rotatedCode, true), `{`} {
		if status, _, code := r.change(bridged, body); status != 409 || code != "managed_by_bridge" {
			t.Errorf("bridged: HTTP %d %q, want 409 managed_by_bridge", status, code)
		}
	}
	if r.stored() != before {
		t.Error("something was stored for a caller that was refused")
	}
	if got := r.device.Tokens(); len(got) != 0 {
		t.Errorf("the printer was sent %q", got)
	}
	for _, body := range []string{``, `{}`, `{"access_code":""}`, `{"access_code":"  "}`, `{"access_code":"a\nb"}`, `{"force":true}`,
		`{"access_code":"x","host":"printer.example"}`, `{"access_code":"x","port":80}`, access(strings.Repeat("x", 5000), false)} {
		r.refused(body[:min(len(body), 40)], body, 400, "")
	}

	// The explicit permission is enough, and "*" is too.
	for _, sub := range []string{"usr_configure", "usr_kim"} {
		r.as(r.token(sub, "user"), func() { r.saved(printertest.AccessCode, false, true) })
	}
	r.signedInWith(printertest.AccessCode)
	r.wantNoLeak(rotatedCode)
}

// databases are an empty SQLite database and, where there is a server, a
// PostgreSQL one.
func databases(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{"sqlite": sqliteFile(t)}
	dsn := os.Getenv("REPLICATOR_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Log("REPLICATOR_TEST_POSTGRES_DSN not set: SQLite only")
		return out
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("REPLICATOR_TEST_POSTGRES_DSN is not a URL")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "replicator_daemon_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close()
	})
	u.Path = "/" + name
	out["postgres"] = u.String()
	return out
}

func TestPrinterCredentialsSealedAndRedacted(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	for name, dsn := range databases(t) {
		t.Run(name, func(t *testing.T) {
			// Without a key nothing is saved, and nothing is sent to the printer.
			r := startCredentials(t, iss, dsn, func(cfg *ServerConfig) { cfg.SealingKey = config.Secret{} })
			for _, force := range []bool{false, true} {
				r.refused("no key", access(printertest.AccessCode, force), 503, "sealing_key_unconfigured")
			}
			if got := r.device.Tokens(); len(got) != 0 {
				t.Errorf("the printer was sent %q", got)
			}
			r.wantNoLeak()
			_ = r.stop()

			r = startCredentials(t, iss, dsn, nil)
			r.saved(printertest.AccessCode, false, true)
			first := r.stored()
			r.saved(printertest.AccessCode, false, true)
			second := r.stored()
			if row, _, _ := strings.Cut(first, "\n"); strings.Contains(second, row) {
				t.Error("the same access code is stored as the same bytes twice")
			}
			for _, secret := range []string{printertest.AccessCode, printertest.SerialNumber} {
				if strings.Contains(second, secret) {
					t.Errorf("the database holds %q: %q", secret, second)
				}
			}
			if want := "printer prt_real|" + iss.URL + ` usr_kim human|{"forced":"false","verified":"true"}|` + "\n"; strings.Count(second, want) != 2 {
				t.Errorf("the audit log is %q, want %q twice", second, want)
			}
			r.signedInWith(printertest.AccessCode)
			r.wantNoLeak()
			_ = r.stop()
			if name == "sqlite" {
				for _, suffix := range []string{"", "-wal"} {
					if b, _ := os.ReadFile(dsn + suffix); bytes.Contains(b, []byte(printertest.AccessCode)) {
						t.Errorf("the file %s holds the access code", suffix)
					}
				}
			}

			// A row that cannot be read is never passed over for the configured
			// code, here the right one.
			unreadable := func(what string, mod func(*ServerConfig)) *credentialRig {
				t.Helper()
				r := startCredentials(t, iss, dsn, func(cfg *ServerConfig) {
					cfg.AccessCode = config.NewSecret(printertest.AccessCode)
					if mod != nil {
						mod(cfg)
					}
				})
				r.awaitLink(down, "credential_unreadable")
				time.Sleep(100 * time.Millisecond) // a few more attempts
				if n := len(r.fp.Connects()); n != 0 || len(r.device.Tokens()) != 0 {
					t.Errorf("%s: the printer got %d connections and codes %q, want none", what, n, r.device.Tokens())
				}
				r.wantNoLeak()
				return r
			}
			_ = unreadable("no key", func(cfg *ServerConfig) { cfg.SealingKey = config.Secret{} }).stop()
			_ = unreadable("another key", func(cfg *ServerConfig) { cfg.SealingKey = config.NewSecret(strings.Repeat("x", 32)) }).stop()

			// The row of another printer, sealed with the same key.
			box, err := sealbox.New([]byte(sealingKey.Reveal()))
			if err != nil {
				t.Fatal(err)
			}
			other, err := box.Seal("prt_other", domain.PrinterCredential{AccessCode: printertest.AccessCode, SerialNumber: printertest.SerialNumber})
			if err != nil {
				t.Fatal(err)
			}
			q := `UPDATE printer_credentials SET kid = ?, nonce = ?, ciphertext = ? WHERE printer_id = 'prt_real'`
			if name == "postgres" {
				q = `UPDATE printer_credentials SET kid = $1, nonce = $2, ciphertext = $3 WHERE printer_id = 'prt_real'`
			}
			db := r.db()
			res, err := db.ExecContext(t.Context(), q, other.KeyID, other.Nonce, other.Ciphertext)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("%d rows changed, %v, want 1", n, err)
			}
			_ = db.Close()
			r = unreadable("the row of another printer", nil)
			// Entering the code again mends it, without a restart.
			r.saved(printertest.AccessCode, false, true)
			r.signedInWith(printertest.AccessCode)
			r.wantNoLeak()
		})
	}
}

func TestPrinterCredentialsProbeHotReloadAndForce(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	dsn := sqliteFile(t)
	r := startCredentials(t, iss, dsn, nil)
	r.awaitLink(down, "unauthorized") // the configured one is wrong

	// A right code is used at once, and after a restart in place of the
	// configured one.
	r.saved(printertest.AccessCode, false, true)
	r.signedInWith(printertest.AccessCode)
	_ = r.stop()
	r = startCredentials(t, iss, dsn, nil)
	r.signedInWith(printertest.AccessCode)
	if n := len(r.fp.Connects()); n != 1 {
		t.Errorf("%d connections after the restart, want 1: the configured code was tried", n)
	}

	// None of these changes anything, forced or not, and the connection stays.
	trap := &httpService{}
	trapPort := trap.start(t)
	for _, force := range []bool{false, true} {
		r.refused("a wrong code", access(typoCode, force), 422, "auth_failed")
		for what, h := range map[string]http.HandlerFunc{
			"error_code 1000": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"error_code":1000}`) },
			"HTTP 403":        func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) },
		} {
			r.device.SetHandler(h)
			r.refused(what, access(typoCode, force), 422, "auth_failed")
		}
		for what, h := range map[string]http.HandlerFunc{
			"a redirect": func(w http.ResponseWriter, req *http.Request) {
				http.Redirect(w, req, fmt.Sprintf("http://127.0.0.1:%d/system/info", trapPort), http.StatusTemporaryRedirect)
			},
			"no system info": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) },
			"a web page":     func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `<html>`) },
			"HTTP 404":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) },
		} {
			r.device.SetHandler(h)
			r.refused(what, access(typoCode, force), 409, "serial_mismatch")
		}
		r.device.SetHandler(nil)
		r.device.SetSerial(printertest.SerialNumber, "F01OTHERSERIAL2")
		r.refused("another serial number over HTTP", access(printertest.AccessCode, force), 409, "serial_mismatch")

		// Another device at the address: it gets no code at all.
		sent := len(r.device.Tokens())
		r.device.SetSerial("F01OTHERSERIAL2", "F01OTHERSERIAL2")
		r.refused("another device", access(rotatedCode, force), 409, "serial_mismatch")
		if got := r.device.Tokens(); len(got) != sent {
			t.Errorf("another device was sent %q", got[sent:])
		}
		r.device.SetSerial(printertest.SerialNumber, printertest.SerialNumber)
	}
	if got := trap.requests(); len(got) != 0 {
		t.Errorf("a redirect was followed: %v", got)
	}
	r.device.SetSilent(true)
	sent := len(r.device.Tokens())
	r.refused("no answer", access(rotatedCode, false), 503, "unreachable")
	if got := r.device.Tokens(); len(got) != sent {
		t.Errorf("a device that does not say who it is was sent %q", got[sent:])
	}
	r.device.SetSilent(false)
	if n := len(r.fp.Connects()); n != 1 || r.link("prt_real").GetLink().GetPhase() != up {
		t.Errorf("%d connections, want the first one to be up still", n)
	}

	// The printer has a new code: the open connection is made anew with it.
	r.device.SetAccessCode(rotatedCode)
	r.fp.SetAccessCode(rotatedCode)
	r.saved(rotatedCode, false, true)
	r.signedInWith(rotatedCode)
	if strings.Contains(r.stored(), `"forced":"true"`) {
		t.Error("a change is in the audit log as forced")
	}

	// Changes at the same time come one after the other, and each is tried.
	r.device.SetAccessCode("")
	r.device.SetDelay(30 * time.Millisecond)
	sent = len(r.device.Tokens())
	codes := []string{"c0de-a", "c0de-b", "c0de-c", "c0de-d"}
	r.fp.SetAccessCode("")
	var wg sync.WaitGroup
	for _, code := range codes {
		wg.Go(func() {
			if status, out, refusal := r.change("prt_real", access(code, false)); status != 200 || !out.GetVerified() {
				t.Errorf("%s: HTTP %d %s", code, status, refusal)
			}
		})
	}
	wg.Wait()
	tried := r.device.Tokens()[sent:]
	last := tried[len(tried)-1]
	slices.Sort(tried)
	if !slices.Equal(tried, codes) || r.device.Most() != 1 {
		t.Errorf("tried %q, up to %d at a time; want each once, one at a time", tried, r.device.Most())
	}
	r.device.SetDelay(0)
	// The one that was tried last is the one that is saved and used.
	r.fp.SetAccessCode(last)
	r.signedInWith(last)

	// The printer is off. The code is saved unchecked, and tried by itself once
	// the printer is back, but not on another device.
	r.device.SetSilent(true)
	r.device.SetAccessCode(rotatedCode)
	r.fp.SetAccessCode(rotatedCode)
	connects := len(r.fp.Connects())
	r.saved(rotatedCode, true, false)
	if got := r.stored(); strings.Count(got, `{"forced":"true","verified":"false"}`) != 1 {
		t.Errorf("the audit log is %q, want one forced change", got)
	}
	r.awaitLink(down, "endpoint_unverified")
	r.device.SetSerial("F01OTHERSERIAL2", "F01OTHERSERIAL2")
	r.device.SetSilent(false)
	r.awaitLink(down, "serial_mismatch")
	if n := len(r.fp.Connects()); n != connects {
		t.Errorf("another device was sent a code %d times", n-connects)
	}
	r.device.SetSerial(printertest.SerialNumber, printertest.SerialNumber)
	r.signedInWith(rotatedCode)
	r.wantNoLeak(append(codes, rotatedCode, typoCode)...)
}

// Where no serial number is configured, the one of the printer that took the code
// counts from then on, also after a restart. Without any, a code that was never
// tried goes to nobody.
func TestPrinterCredentialsWithoutConfiguredSerialNumber(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	noSerial := func(cfg *ServerConfig) { cfg.PrinterSerial = config.Secret{} }
	dsn := sqliteFile(t)
	r := startCredentials(t, iss, dsn, noSerial)
	r.awaitLink(down, "unauthorized")
	r.saved(printertest.AccessCode, false, true)
	r.signedInWith(printertest.AccessCode)
	_ = r.stop()

	r = startCredentials(t, iss, dsn, func(cfg *ServerConfig) {
		noSerial(cfg)
		cfg.Host = "127.0.0.1:1" // not up, so only the database knows the printer
	})
	r.device.SetSerial("F01OTHERSERIAL2", "F01OTHERSERIAL2")
	for _, force := range []bool{false, true} {
		r.refused("another device", access(rotatedCode, force), 409, "serial_mismatch")
	}
	if got := r.device.Tokens(); len(got) != 0 {
		t.Errorf("another device was sent %q", got)
	}
	_ = r.stop()

	r = startCredentials(t, iss, sqliteFile(t), func(cfg *ServerConfig) {
		noSerial(cfg)
		cfg.AccessCode = config.Secret{}
	})
	r.awaitLink(down, "config_error")
	r.device.SetSilent(true)
	r.saved(printertest.AccessCode, true, false)
	r.device.SetSilent(false)
	r.awaitLink(down, "endpoint_unverified")
	if n := len(r.fp.Connects()); n != 0 || len(r.device.Tokens()) != 0 {
		t.Errorf("a printer that nobody knows got %d connections and codes %q", n, r.device.Tokens())
	}
	r.saved(printertest.AccessCode, false, true) // tried now, which settles who it is
	r.signedInWith(printertest.AccessCode)
	r.wantNoLeak(rotatedCode)
}
