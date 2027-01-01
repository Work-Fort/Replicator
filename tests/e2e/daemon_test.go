//go:build linux

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ---- ports ----

// A daemon is told its port, so the harness has to find a free one first and
// let go of it for the daemon to bind: for a moment the port belongs to
// nobody. The tests run in parallel, and everything else in the suite that
// listens (the fake printers, the taps) asks the kernel
// for a free port too, which may well be the one just let go of. Three
// things keep that from breaking a test:
//
//   - listenMu: a daemon holds it shared from picking its port until it
//     listens there; everything else that listens holds it exclusively for
//     the listen call (see listening). So nothing in the suite takes a
//     daemon's port in between, also not between two daemons on one port
//     (see daemon.down);
//   - claimed: the ports handed to daemons, so that two daemons starting at
//     the same time never get the same one;
//   - a daemon counts as started only when the daemon's own process listens
//     on the port (see listens). A connection that is accepted proves
//     nothing: something else may have the port.
//
// Other processes on the machine can still take a port in that moment. A
// daemon that then fails to bind is started again on another port.
var (
	listenMu sync.RWMutex

	claimedMu sync.Mutex
	claimed   = map[int]bool{}
)

// listening runs listen, which opens a listener on a port the kernel picks,
// while no daemon is between picking its port and binding it.
func listening(listen func()) {
	listenMu.Lock()
	defer listenMu.Unlock()
	listen()
}

// boundSocket binds a TCP socket to a port of 127.0.0.1 that the kernel
// picks, without listening on it: a connection to the port is refused. It
// returns the socket and the port.
func boundSocket(t *testing.T) (fd, port int) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	return fd, sa.(*syscall.SockaddrInet4).Port
}

// freePort finds a free port on 127.0.0.1 by binding a socket to port 0 and
// closing it again. The socket never listens, so nothing can mistake it for
// a daemon. The caller holds listenMu (shared).
func freePort(t *testing.T) int {
	t.Helper()
	for {
		fd, port := boundSocket(t)
		_ = syscall.Close(fd)
		claimedMu.Lock()
		taken := claimed[port]
		claimed[port] = true
		claimedMu.Unlock()
		if !taken {
			t.Cleanup(func() {
				claimedMu.Lock()
				delete(claimed, port)
				claimedMu.Unlock()
			})
			return port
		}
	}
}

// listens reports whether the process pid holds a TCP socket that listens
// on port of the IPv4 address bind. The kernel's socket table has the
// listening sockets with their inodes; the process's descriptors name theirs.
func listens(pid int, bind string, port int) (bool, error) {
	ip := net.ParseIP(bind).To4()
	if ip == nil {
		return false, fmt.Errorf("%q is not an IPv4 address", bind)
	}
	table, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return false, err
	}
	// The address is the four bytes in memory order, printed as one number.
	little := fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[3], ip[2], ip[1], ip[0], port)
	big := fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[0], ip[1], ip[2], ip[3], port)
	sockets := map[string]bool{}
	for _, line := range strings.Split(string(table), "\n") {
		// sl local_address rem_address st tx:rx tr:when retrnsmt uid timeout inode ...
		f := strings.Fields(line)
		if len(f) >= 10 && (f[1] == little || f[1] == big) && f[3] == "0A" { // 0A: LISTEN
			sockets["socket:["+f[9]+"]"] = true
		}
	}
	if len(sockets) == 0 {
		return false, nil
	}
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	// No descriptors to read: the process is gone, which the caller sees.
	fds, _ := os.ReadDir(dir)
	for _, fd := range fds {
		if link, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && sockets[link] {
			return true, nil
		}
	}
	return false, nil
}

// closedPort returns a port of 127.0.0.1 that refuses connections for the
// rest of the test: a socket is bound to it and never listens, so nothing
// else can be given the port either.
func closedPort(t *testing.T) int {
	t.Helper()
	var fd, port int
	listening(func() { fd, port = boundSocket(t) })
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return port
}

// closedURL is the base URL of a daemon that is not running.
func closedURL(t *testing.T) string {
	t.Helper()
	return "http://127.0.0.1:" + strconv.Itoa(closedPort(t))
}

// ---- the daemon ----

// daemon is a running `replicator daemon`.
type daemon struct {
	*proc
	t    *testing.T
	sb   *sandbox
	args []string
	// bind is the address the daemon listens on: 127.0.0.1 unless the test
	// asks for another loopback address (see withBind and boundTo).
	bind string
	// bindFlag is what --bind is given.
	bindFlag string
	port     int
	// url is the daemon's base URL, for --url and REPLICATOR_URL.
	url string

	// release lets go of the port kept by down, once.
	release func()
}

type daemonConfig struct {
	args     []string
	bind     string // where the daemon listens; default 127.0.0.1
	bindFlag string // what --bind is given; default bind
	port     int
	held     bool // the caller holds listenMu (see daemon.down)
}

// daemonOption adjusts how startDaemon runs the daemon.
type daemonOption func(*daemonConfig)

// withArgs adds command-line arguments after --bind and --port.
func withArgs(args ...string) daemonOption {
	return func(c *daemonConfig) { c.args = append(c.args, args...) }
}

// withBind has the daemon listen on another loopback address than
// 127.0.0.1, given with --bind.
func withBind(addr string) daemonOption {
	return func(c *daemonConfig) { c.bind, c.bindFlag = addr, addr }
}

// boundTo tells the harness that the daemon listens on addr although --bind
// says 127.0.0.1: the sandbox sets the address another way (REPLICATOR_BIND, bind
// in the config file), which beats the flag.
func boundTo(addr string) daemonOption {
	return func(c *daemonConfig) { c.bind, c.bindFlag = addr, "127.0.0.1" }
}

// loopbackAddr returns a loopback address other than 127.0.0.1, picked at
// random from 127.0.0.0/8: all of it is this machine, and nothing else
// listens there. It stands for the address of a daemon on another machine.
func loopbackAddr() string {
	return fmt.Sprintf("127.%d.%d.%d", 1+rand.IntN(254), rand.IntN(256), 2+rand.IntN(253))
}

// startDaemon runs `replicator daemon` in sb on a free loopback port and returns
// once it accepts connections. When the test ends the daemon is stopped with
// SIGTERM, must exit 0, and fails the test if it reported a data race.
func startDaemon(t *testing.T, sb *sandbox, opts ...daemonOption) *daemon {
	t.Helper()
	var cfg daemonConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if !cfg.held {
		listenMu.RLock()
		defer listenMu.RUnlock()
	}
	if cfg.bind == "" {
		cfg.bind, cfg.bindFlag = "127.0.0.1", "127.0.0.1"
	}
	// Every daemon has a database nobody shares, whatever the backend.
	sb.useFreshDB()
	for attempt := 1; ; attempt++ {
		port := cfg.port
		if port == 0 {
			port = freePort(t)
		}
		d := &daemon{t: t, sb: sb, args: cfg.args, bind: cfg.bind, bindFlag: cfg.bindFlag, port: port,
			url: "http://" + net.JoinHostPort(cfg.bind, strconv.Itoa(port)), release: func() {}}
		d.proc = sb.start(append([]string{"daemon", "--bind", cfg.bindFlag, "--port", strconv.Itoa(port)}, cfg.args...)...)
		if d.awaitListening() {
			t.Cleanup(d.cleanup)
			return d
		}
		out := d.stdoutText() + d.stderrText()
		// Something outside the suite took the port in between.
		if cfg.port == 0 && attempt < 5 && strings.Contains(out, "address already in use") {
			continue
		}
		t.Fatalf("the daemon exited with code %d before it listened on port %d:\n%s", d.code, port, out)
	}
}

// awaitListening waits until the daemon listens on its port and accepts TCP
// connections there. It returns false if the daemon exited instead.
func (d *daemon) awaitListening() bool {
	d.t.Helper()
	addr := net.JoinHostPort(d.bind, strconv.Itoa(d.port))
	deadline := time.Now().Add(eventTimeout)
	for {
		if d.exited() {
			return false
		}
		ok, err := listens(d.cmd.Process.Pid, d.bind, d.port)
		if err != nil {
			d.kill()
			d.t.Fatalf("looking for the daemon's listener: %v", err)
		}
		if ok {
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", addr)
			if err != nil {
				d.kill()
				d.t.Fatalf("the daemon listens on %s and does not accept a connection: %v", addr, err)
			}
			_ = conn.Close()
			return true
		}
		if time.Now().After(deadline) {
			d.kill()
			d.t.Fatalf("the daemon did not listen on %s within %s:\n%s", addr, eventTimeout, d.stdoutText()+d.stderrText())
		}
		time.Sleep(pollInterval)
	}
}

// cleanup stops a daemon the test left running.
func (d *daemon) cleanup() {
	d.release()
	if d.exited() {
		return
	}
	d.signal(syscall.SIGTERM)
	select {
	case <-d.done:
		if d.code != 0 {
			d.t.Errorf("the daemon exited with code %d after SIGTERM, want 0", d.code)
		}
	case <-time.After(stopTimeout):
		d.t.Errorf("the daemon did not exit within %s of SIGTERM", stopTimeout)
	}
}

// stopClean stops the daemon with SIGTERM and checks that it exits 0.
func (d *daemon) stopClean() {
	d.t.Helper()
	if code := d.stop(); code != 0 {
		d.t.Errorf("the daemon exited with code %d after SIGTERM, want 0", code)
	}
}

// down stops the daemon and keeps its port for up: until then nothing else
// in the suite is given a port. The test must not start a daemon or anything
// that listens (a fake printer, a tap) before it calls up.
func (d *daemon) down() {
	d.t.Helper()
	listenMu.RLock()
	var once sync.Once
	d.release = func() { once.Do(listenMu.RUnlock) }
	d.stopClean()
}

// up starts a daemon again in the same sandbox, on the same port and with
// the same arguments, after down.
func (d *daemon) up() *daemon {
	d.t.Helper()
	defer d.release()
	return startDaemon(d.t, d.sb, func(c *daemonConfig) {
		c.args, c.bind, c.bindFlag, c.port, c.held = d.args, d.bind, d.bindFlag, d.port, true
	})
}

// rig is a daemon with its fake printer and its sandbox.
type rig struct {
	t  *testing.T
	fp *fakePrinter
	sb *sandbox
	*daemon
}

// newRig sets up a fake printer whose status is status and the daemon's
// environment, without starting the daemon.
func newRig(t *testing.T, status string) *rig {
	t.Helper()
	fp := newPrinter(t, status)
	return &rig{t: t, fp: fp, sb: newSandbox(t).usePrinter(fp)}
}

// run starts the daemon and waits until it follows the printer.
func (n *rig) run() {
	n.t.Helper()
	n.daemon = startDaemon(n.t, n.sb)
	n.awaitConnected()
}

// pushState sends a status push and waits until the daemon has merged it.
func (n *rig) pushState(delta, what string, shown func(apiStatus) bool) {
	n.t.Helper()
	n.fp.push(delta)
	n.awaitReading(what, func(r apiReading) bool { return r.Status != nil && shown(*r.Status) })
}

// startJob has the printer start bracket.gcode, and finishJob end it.
func (n *rig) startJob() {
	n.t.Helper()
	n.pushState(deltaStart, "the print to start", func(s apiStatus) bool { return s.State == "printing" })
}

func (n *rig) finishJob() {
	n.t.Helper()
	n.pushState(deltaCompleted, "the print to finish", func(s apiStatus) bool { return s.Progress == 100 })
}

// ---- the daemon's REST API ----

// httpClient makes every request on a connection of its own, so no idle
// connection is left to a daemon that is being stopped.
var httpClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// response is an HTTP response read to its end.
type response struct {
	status int
	header http.Header
	body   string
}

// request sends a GET request to the daemon. header is key, value, ...; the
// key "Host" sets the request's Host header.
func (d *daemon) request(path string, header ...string) (response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url+path, nil)
	if err != nil {
		return response{}, err
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
		} else {
			req.Header.Set(header[i], header[i+1])
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return response{}, err
	}
	return response{status: resp.StatusCode, header: resp.Header, body: string(body)}, nil
}

// get sends a GET request that must be answered.
func (d *daemon) get(path string, header ...string) response {
	d.t.Helper()
	r, err := d.request(path, header...)
	if err != nil {
		d.t.Fatalf("GET %s: %v", path, err)
	}
	return r
}

// getJSON sends a GET request that must be answered with 200 and decodes
// the body into out.
func (d *daemon) getJSON(path string, out any) {
	d.t.Helper()
	r := d.get(path)
	if r.status != http.StatusOK {
		d.t.Fatalf("GET %s: HTTP %d: %s", path, r.status, r.body)
	}
	if err := json.Unmarshal([]byte(r.body), out); err != nil {
		d.t.Fatalf("GET %s: decoding %s: %v", path, r.body, err)
	}
}

// apiLink is the daemon's printer connection as the API shows it.
type apiLink struct {
	State     string `json:"state"`
	Connected bool   `json:"connected"`
	Host      string `json:"host"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
}

// apiInfo is the body of GET /v1/info.
type apiInfo struct {
	Version  string  `json:"version"`
	Printer  apiLink `json:"printer"`
	Features struct {
		Notifier bool `json:"notifier"`
	} `json:"features"`
}

// apiStatus is the part of the printer's status the tests look at.
type apiStatus struct {
	State        string `json:"state"`
	SubState     string `json:"sub_state"`
	Progress     int    `json:"progress_pct"`
	File         string `json:"file"`
	JobID        string `json:"job_id"`
	CurrentLayer int    `json:"current_layer"`
	Bed          struct {
		Current float64 `json:"current"`
		Target  float64 `json:"target"`
	} `json:"bed"`
}

// apiReading is the body of GET /v1/status.
type apiReading struct {
	Seq    uint64     `json:"seq"`
	Link   apiLink    `json:"link"`
	Status *apiStatus `json:"status"`
}

// info asks GET /v1/info.
func (d *daemon) info() apiInfo {
	d.t.Helper()
	var out apiInfo
	d.getJSON("/v1/info", &out)
	return out
}

// reading asks GET /v1/status: at once with after 0, else as a long poll
// held for up to wait seconds.
func (d *daemon) reading(after uint64, wait int) apiReading {
	d.t.Helper()
	path := "/v1/status"
	if after != 0 {
		path += fmt.Sprintf("?after=%d&wait=%d", after, wait)
	}
	var out apiReading
	d.getJSON(path, &out)
	return out
}

// awaitReading follows the status feed with the long poll until cond holds.
func (d *daemon) awaitReading(what string, cond func(apiReading) bool) apiReading {
	d.t.Helper()
	deadline := time.Now().Add(eventTimeout)
	var after uint64
	for {
		r := d.reading(after, 1)
		if cond(r) {
			return r
		}
		if time.Now().After(deadline) {
			d.t.Fatalf("timed out waiting for %s; the last reading: %+v", what, r)
		}
		after = r.Seq
	}
}

// awaitConnected waits until the daemon is connected to the printer and has
// its full status. From then on it merges every status push.
func (d *daemon) awaitConnected() apiReading {
	d.t.Helper()
	return d.awaitReading("the daemon's printer connection", func(r apiReading) bool {
		return r.Link.Connected && r.Status != nil
	})
}

// awaitDown waits until the daemon's printer connection is down for reason
// (see the API's link.reason) and returns the link.
func (d *daemon) awaitDown(reason string) apiLink {
	d.t.Helper()
	return d.awaitReading("the printer connection to be down ("+reason+")", func(r apiReading) bool {
		return r.Link.State == "down" && r.Link.Reason == reason
	}).Link
}

// ---- the daemon's log ----

// logLine is one line of the daemon's log: a JSON object.
type logLine map[string]any

func (l logLine) str(key string) string {
	s, _ := l[key].(string)
	return s
}

// logLines parses the daemon's stdout. A line that is not a JSON object
// fails the test, except the last one while the daemon still runs: it may
// not be written to its end yet.
func (d *daemon) logLines() []logLine {
	d.t.Helper()
	running := !d.exited()
	raw := lines(d.stdoutText())
	out := make([]logLine, 0, len(raw))
	for i, l := range raw {
		var m logLine
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			if running && i == len(raw)-1 {
				break
			}
			d.t.Errorf("the daemon wrote a line to stdout that is not JSON: %q", l)
			continue
		}
		out = append(out, m)
	}
	return out
}

// logged returns the log lines with the message msg.
func (d *daemon) logged(msg string) []logLine {
	d.t.Helper()
	var out []logLine
	for _, l := range d.logLines() {
		if l.str("msg") == msg {
			out = append(out, l)
		}
	}
	return out
}

// awaitLog waits until the daemon has logged msg.
func (d *daemon) awaitLog(msg string) {
	d.t.Helper()
	eventually(d.t, "the daemon to log "+strconv.Quote(msg), func() bool { return len(d.logged(msg)) > 0 })
}

// wantLog checks that the daemon logged msg at level.
func (d *daemon) wantLog(level, msg string) {
	d.t.Helper()
	for _, l := range d.logged(msg) {
		if l.str("level") == level {
			return
		}
	}
	d.t.Errorf("the daemon's log has no %q at %s:\n%s", msg, level, d.stdoutText())
}

// ---- a tap on the daemon's API ----

// tap is a reverse proxy in front of a daemon that records the requests it
// passes on. A command pointed at it (--url) talks to the daemon as it
// would directly, and the test sees what it asks. While the daemon is down
// the tap drops the connection without an answer, as close as a proxy gets
// to a daemon that is not there.
type tap struct {
	t *testing.T
	// URL is the tap's base URL.
	URL string

	mu   sync.Mutex
	seen []*url.URL
}

// tap starts a tap on the daemon's address. It keeps working for a daemon
// started again on the same port.
func (d *daemon) tap() *tap {
	d.t.Helper()
	target, err := url.Parse(d.url)
	if err != nil {
		d.t.Fatal(err)
	}
	tp := &tap{t: d.t}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	proxy.FlushInterval = -1
	proxy.ErrorLog = nil
	proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	var srv *httptest.Server
	listening(func() {
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := *r.URL
			tp.mu.Lock()
			tp.seen = append(tp.seen, &u)
			tp.mu.Unlock()
			proxy.ServeHTTP(w, r)
		}))
	})
	d.t.Cleanup(srv.Close)
	tp.URL = srv.URL
	return tp
}

// requests returns the requests seen so far.
func (tp *tap) requests() []*url.URL {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return append([]*url.URL(nil), tp.seen...)
}

// following reports whether a long poll of the status feed was seen: the
// command has taken its first reading and waits for the next one, so it
// sees whatever the printer does from now on as a change.
func (tp *tap) following() bool {
	for _, u := range tp.requests() {
		if u.Path == "/v1/status" && u.Query().Get("after") != "" {
			return true
		}
	}
	return false
}

// awaitFollowing waits until the command follows the status feed.
func (tp *tap) awaitFollowing() {
	tp.t.Helper()
	eventually(tp.t, "a long poll of the status feed", tp.following)
}

// awaitRequests waits until n requests were seen in total.
func (tp *tap) awaitRequests(n int) {
	tp.t.Helper()
	eventually(tp.t, strconv.Itoa(n)+" request(s) through the tap", func() bool { return len(tp.requests()) >= n })
}

// runDaemon runs `replicator daemon` in sb for a start that is expected to fail:
// it returns the result once the daemon has exited on its own. The daemon is
// still given a free port, so that a start that wrongly succeeds binds
// nothing a real daemon uses.
func runDaemon(t *testing.T, sb *sandbox, args ...string) result {
	t.Helper()
	listenMu.RLock()
	defer listenMu.RUnlock()
	port := freePort(t)
	return sb.run(append([]string{"daemon", "--bind", "127.0.0.1", "--port", strconv.Itoa(port)}, args...)...)
}
