package bambu_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/bambuprinter/bambutest"
	"github.com/Work-Fort/Replicator/pkg/driver"
	"github.com/Work-Fort/Replicator/pkg/driver/bambu"
)

const (
	attemptID = "attempt_01234567-89ab-4def-8123-456789abcdef"
	fileName  = attemptID + ".gcode"
	gcode     = "G28\nG1 X1 Y1\n"

	accepted  = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED
	refused   = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED
	unsentOut = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT
	unknown   = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN

	readOnly     = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_READ_ONLY
	mismatch     = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_GENERATION_MISMATCH
	disconnected = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED

	up   = replicatorv1.LinkPhase_LINK_PHASE_UP
	down = replicatorv1.LinkPhase_LINK_PHASE_DOWN

	available = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE
	watchOnly = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY
	devOff    = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_DEVELOPER_MODE_OFF
	noControl = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNAVAILABLE
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(b)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// rig is a driver with everything that it told.
type rig struct {
	*bambu.Driver
	allow atomic.Bool
	log   *syncBuffer

	mu        sync.Mutex
	links     []*replicatorv1.BridgeLinkUpdate
	causes    []error
	telemetry []*replicatorv1.BridgeTelemetry
}

func config(fp *bambutest.Printer) bambu.Config {
	return bambu.Config{
		Host: fp.IP, PinnedSerial: bambutest.Serial, PinnedCertSHA256: fp.CertSHA256, AccessCode: bambutest.AccessCode,
		ReconnectInterval: 20 * time.Millisecond, ConnectTimeout: 2 * time.Second, DiscoveryTimeout: -1,
		MQTTPort: fp.MQTTPort, FTPSPort: fp.FTPSPort,
	}
}

// start runs a driver with control allowed.
func start(t *testing.T, cfg bambu.Config) *rig {
	t.Helper()
	r := &rig{log: &syncBuffer{}}
	r.allow.Store(true)
	cfg.AllowControl, cfg.Logger = r.allow.Load, slog.New(slog.NewTextHandler(r.log, nil))
	d, err := bambu.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Driver = d
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx, bambu.Handler{
			OnLink: func(u *replicatorv1.BridgeLinkUpdate, cause error) {
				if u.GetLink().GetPhase() == up && u.GetLink().GetReason() != "" {
					t.Errorf("a link that is up has the reason %q", u.GetLink().GetReason())
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				r.links, r.causes = append(r.links, u), append(r.causes, cause)
			},
			OnTelemetry: func(b *replicatorv1.BridgeTelemetry) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.telemetry = append(r.telemetry, b)
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if strings.Contains(r.log.String(), bambutest.AccessCode) {
			t.Error("the access code is in the log")
		}
	})
	return r
}

func (r *rig) last() *replicatorv1.BridgeTelemetry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.telemetry) == 0 {
		return nil
	}
	return r.telemetry[len(r.telemetry)-1]
}

// failures counts the attempts that failed like target.
func (r *rig) failures(target error) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, err := range r.causes {
		if errors.Is(err, target) {
			n++
		}
	}
	return n
}

func (r *rig) await(t *testing.T, want replicatorv1.PrinterControlAvailability) uint64 {
	t.Helper()
	eventually(t, want.String(), func() bool { return r.Link().GetControlAvailability() == want && r.last() != nil })
	return r.Link().GetLocalLinkGen()
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (r *rig) put(t *testing.T, gen uint64, name string) error {
	return r.Upload(t.Context(), gen, strings.NewReader(gcode), name, int64(len(gcode)))
}

func startCommand() *replicatorv1.BridgeStartCommand {
	return &replicatorv1.BridgeStartCommand{AttemptId: attemptID, Filename: fileName, Options: &replicatorv1.PrintOptions{
		BedType: "Textured PEI Plate", BedLeveling: true, SlotMap: []*replicatorv1.SlotMapping{{Tool: 1, UnitId: 1, SlotId: 2}},
	}}
}

func wait(t *testing.T) func(*bambu.Pending, error) error {
	return func(p *bambu.Pending, err error) error {
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return p.Wait(ctx)
	}
}

// verbs are all seven, each run to its outcome.
func (r *rig) verbs(t *testing.T) map[string]func(gen uint64) error {
	w := wait(t)
	return map[string]func(uint64) error{
		"upload":          func(g uint64) error { return r.put(t, g, fileName) },
		"set_auto_refill": func(g uint64) error { return w(r.SetAutoRefill(g, true)) },
		"start":           func(g uint64) error { return w(r.Start(g, startCommand())) },
		"pause":           func(g uint64) error { return w(r.Pause(g)) },
		"resume":          func(g uint64) error { return w(r.Resume(g)) },
		"cancel":          func(g uint64) error { return w(r.Cancel(g)) },
		"emergency_stop":  func(g uint64) error { return w(r.EmergencyStop(g)) },
	}
}

func wantReply(t *testing.T, what string, err error, o replicatorv1.BridgeCommandOutcome, reason replicatorv1.BridgeNotSentReason, code string) {
	t.Helper()
	if got := driver.Reply("c", err); got.Outcome != o || got.NotSentReason != reason || got.ErrorCode != code {
		t.Errorf("%s: %v, want %v, %v, %q (%v)", what, got, o, reason, code, err)
	}
	if errors.Is(err, driver.ErrNotSent) != (o == unsentOut) {
		t.Errorf("%s: ErrNotSent does not go with %v: %v", what, o, err)
	}
}

// untouched checks that nothing was written to the printer.
func untouched(t *testing.T, fp *bambutest.Printer) {
	t.Helper()
	if c, f := fp.Commands(), fp.Files(); len(c) != 0 || len(f) != 0 {
		t.Errorf("the printer got the commands %v and the files %v", c, f)
	}
}

// announce sends what a printer at from broadcasts, until the test ends.
func announce(t *testing.T, from, to, serial string) {
	t.Helper()
	c, err := (&net.Dialer{LocalAddr: &net.UDPAddr{IP: net.ParseIP(from)}}).DialContext(t.Context(), "udp4", to)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = c.Close() }()
		for t.Context().Err() == nil {
			_, _ = fmt.Fprintf(c, "NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nServer: UPnP/1.0\r\nLocation: 192.0.2.99\r\nNT: urn:bambulab-com:device:3dprinter:1\r\nUSN: %s\r\nDevModel.bambu.com: C12\r\nDevName.bambu.com: Workshop\r\n\r\n", serial)
			time.Sleep(10 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
}

// freeUDP is a UDP address that is free.
func freeUDP(t *testing.T) string {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	return pc.LocalAddr().String()
}

// The access code and the files go only to the certificate that was paired, over
// both protocols and both connections of FTPS. Nothing but Repair pairs another.
func TestBambuPairedTLS(t *testing.T) {
	t.Run("paired", func(t *testing.T) {
		fp := bambutest.New(t)
		p, err := bambu.Pair(t.Context(), fp.IP, "", bambu.PairOptions{MQTTPort: fp.MQTTPort})
		if err != nil || p != (bambu.Pairing{SerialNumber: bambutest.Serial, CertSHA256: fp.CertSHA256, SPKISHA256: fp.SPKISHA256}) {
			t.Fatalf("Pair = %+v, %v", p, err)
		}
		if _, err := bambu.Pair(t.Context(), fp.IP, "01P00A000000002", bambu.PairOptions{MQTTPort: fp.MQTTPort}); !errors.Is(err, driver.ErrSerialMismatch) {
			t.Errorf("pairing another printer: %v", err)
		}
		if n := fp.Received(); n != 0 {
			t.Errorf("pairing sent %d bytes", n)
		}
		for name, pinned := range map[string]func(*bambu.Config){
			"certificate": func(c *bambu.Config) { c.PinnedCertSHA256 = p.CertSHA256 },
			"public key":  func(c *bambu.Config) { c.PinnedCertSHA256, c.PinnedSPKISHA256 = "", p.SPKISHA256 },
			"both": func(c *bambu.Config) {
				c.PinnedCertSHA256, c.PinnedSPKISHA256 = strings.ToUpper(p.CertSHA256), p.SPKISHA256
			},
		} {
			cfg := config(fp)
			pinned(&cfg)
			r := start(t, cfg)
			gen := r.await(t, available)
			wantReply(t, name, r.put(t, gen, fileName), accepted, 0, "")
		}
		b := fp.Files()[fileName+".3mf"]
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Fatal(err)
		}
		f, err := z.Open("Metadata/plate_1.gcode")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(f); string(got) != gcode {
			t.Errorf("the G-code is %q", got)
		}
		if !fp.DataResumed() {
			t.Error("the data connection did not resume the TLS session")
		}
		cfg := config(fp)
		cfg.AccessCode = "wrong"
		if err := bambu.Probe(t.Context(), cfg); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("a wrong access code: %v", err)
		}
	})

	t.Run("forged certificate with the same name", func(t *testing.T) {
		real := bambutest.New(t)
		forged := bambutest.New(t)
		for name, pinned := range map[string]func(*bambu.Config){
			"certificate": func(*bambu.Config) {},
			"public key":  func(c *bambu.Config) { c.PinnedCertSHA256, c.PinnedSPKISHA256 = "", real.SPKISHA256 },
			"one of two":  func(c *bambu.Config) { c.PinnedCertSHA256, c.PinnedSPKISHA256 = forged.CertSHA256, real.SPKISHA256 },
		} {
			cfg := config(forged)
			cfg.PinnedCertSHA256 = real.CertSHA256
			pinned(&cfg)
			if err := bambu.Probe(t.Context(), cfg); !errors.Is(err, bambu.ErrCertMismatch) {
				t.Errorf("%s: Probe = %v", name, err)
			}
			r := start(t, cfg)
			eventually(t, "two refusals", func() bool { return r.failures(bambu.ErrCertMismatch) >= 2 })
			u := r.Link()
			if u.GetLink().GetPhase() != down || u.GetLink().GetReason() != "serial_mismatch" || u.GetControlAvailability() == available {
				t.Errorf("%s: %v", name, u)
			}
			for verb, f := range r.verbs(t) {
				if err := f(r.Link().GetLocalLinkGen()); !errors.Is(err, driver.ErrNotSent) {
					t.Errorf("%s, %s: %v", name, verb, err)
				}
			}
		}
		if n := forged.Received(); n != 0 {
			t.Errorf("the forger got %d bytes", n)
		}
	})

	t.Run("forged FTPS", func(t *testing.T) {
		// The same address, where somebody else has the FTPS port.
		real, forged := bambutest.New(t), bambutest.New(t)
		cfg := config(real)
		cfg.FTPSPort = forged.FTPSPort
		r := start(t, cfg)
		gen := r.await(t, available)
		wantReply(t, "upload", r.put(t, gen, fileName), unsentOut, disconnected, "serial_mismatch")
		if n := forged.Received(); n != 0 {
			t.Errorf("the forger got %d bytes", n)
		}
		if g := r.Link().GetLocalLinkGen(); g <= gen {
			t.Errorf("the generation is %d after %d: the address is still trusted", g, gen)
		}
		untouched(t, real)
	})

	t.Run("forged FTPS data", func(t *testing.T) {
		fp := bambutest.New(t)
		cert := bambutest.Certificate(t, bambutest.Serial)
		fp.Fail(bambutest.Faults{DataCert: &cert})
		r := start(t, config(fp))
		gen := r.await(t, available)
		// The printer was told to make the file by then, so this is not NOT_SENT.
		wantReply(t, "upload", r.put(t, gen, fileName), unknown, 0, "outcome_unknown")
		untouched(t, fp)
	})

	t.Run("announced at another address", func(t *testing.T) {
		gone := bambutest.New(t) // the address known before, where nobody answers
		forged := bambutest.NewAt(t, "127.0.0.2", 0, 0, bambutest.Certificate(t, bambutest.Serial))
		cfg := config(gone)
		cfg.Host, cfg.MQTTPort, cfg.FTPSPort = "127.0.0.3", forged.MQTTPort, forged.FTPSPort
		cfg.Discovery.Address, cfg.DiscoveryTimeout = freeUDP(t), 300*time.Millisecond
		announce(t, "127.0.0.2", cfg.Discovery.Address, bambutest.Serial)
		r := start(t, cfg)
		eventually(t, "two refusals", func() bool { return r.failures(bambu.ErrCertMismatch) >= 2 })
		if n := forged.Received(); n != 0 || r.Host() != "127.0.0.3" {
			t.Errorf("the forger got %d bytes, and the host is %s", n, r.Host())
		}
	})

	t.Run("moved", func(t *testing.T) {
		cert := bambutest.Certificate(t, bambutest.Serial)
		fp := bambutest.NewAt(t, "127.0.0.2", 0, 0, cert)
		cfg := config(fp)
		cfg.Host = "127.0.0.3"
		cfg.Discovery.Address, cfg.DiscoveryTimeout = freeUDP(t), 300*time.Millisecond
		announce(t, "127.0.0.2", cfg.Discovery.Address, bambutest.Serial)
		r := start(t, cfg)
		gen := r.await(t, available)
		if r.Host() != "127.0.0.2" {
			t.Errorf("the host is %s", r.Host())
		}
		wantReply(t, "upload", r.put(t, gen, fileName), accepted, 0, "")
	})

	t.Run("data at another address", func(t *testing.T) {
		fp := bambutest.New(t)
		var dials atomic.Int32
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.2:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				dials.Add(1)
				_ = c.Close()
			}
		}()
		fp.Fail(bambutest.Faults{PassiveIP: "127.0.0.2", PassivePort: ln.Addr().(*net.TCPAddr).Port})
		r := start(t, config(fp))
		gen := r.await(t, available)
		wantReply(t, "upload", r.put(t, gen, fileName), unsentOut, 0, "not_sent")
		if dials.Load() != 0 {
			t.Error("the other address was connected to")
		}
		untouched(t, fp)
	})

	t.Run("data without encryption", func(t *testing.T) {
		fp := bambutest.New(t)
		r := start(t, config(fp))
		gen := r.await(t, available)
		fp.Fail(bambutest.Faults{RefuseProtection: true})
		wantReply(t, "PROT P refused", r.put(t, gen, fileName), unsentOut, 0, "not_sent")
		fp.Fail(bambutest.Faults{PlainData: true})
		wantReply(t, "plain data", r.put(t, gen, fileName), unknown, 0, "outcome_unknown")
		untouched(t, fp)
	})

	t.Run("names", func(t *testing.T) {
		fp := bambutest.New(t)
		r := start(t, config(fp))
		gen := r.await(t, available)
		signIns := fp.SignIns()
		for _, name := range []string{
			"", ".", "..", "../a.gcode", "a/b.gcode", `a\b.gcode`, "/a.gcode", "a\r\nDELE b.gcode", "a\x00.gcode", "..gcode", "a..gcode", ".gcode", ".gcode.3mf", "a.3mf", "a.txt", "a",
		} {
			wantReply(t, fmt.Sprintf("upload %q", name), r.put(t, gen, name), unsentOut, 0, "invalid_command")
			c := startCommand()
			c.Filename = name
			wantReply(t, fmt.Sprintf("start %q", name), wait(t)(r.Start(gen, c)), unsentOut, 0, "invalid_command")
		}
		if fp.SignIns() != signIns {
			t.Error("the access code was sent for a bad name")
		}
		wantReply(t, "no 3MF", r.put(t, gen, "a.gcode.3mf"), unsentOut, 0, "invalid_command")
		untouched(t, fp)
	})

	t.Run("no proxy", func(t *testing.T) {
		for _, v := range []string{"ALL_PROXY", "HTTPS_PROXY", "all_proxy"} {
			t.Setenv(v, "socks5://127.0.0.1:1")
		}
		fp := bambutest.New(t)
		r := start(t, config(fp))
		wantReply(t, "upload", r.put(t, r.await(t, available), fileName), accepted, 0, "")
	})

	t.Run("paired again", func(t *testing.T) {
		old := bambutest.New(t)
		// The printer was reset: it has another certificate.
		reset := bambutest.New(t)
		cfg := config(reset)
		cfg.PinnedCertSHA256 = old.CertSHA256
		r := start(t, cfg)
		eventually(t, "refusals", func() bool { return r.failures(bambu.ErrCertMismatch) >= 3 })
		if reset.Received() != 0 || r.Link().GetLink().GetPhase() == up {
			t.Fatal("another certificate was trusted without being asked")
		}
		p, err := bambu.Pair(t.Context(), reset.IP, bambutest.Serial, bambu.PairOptions{MQTTPort: reset.MQTTPort})
		if err != nil {
			t.Fatal(err)
		}
		// Looking at it is not trusting it.
		n := r.failures(bambu.ErrCertMismatch)
		eventually(t, "another refusal", func() bool { return r.failures(bambu.ErrCertMismatch) > n })
		if reset.Received() != 0 {
			t.Fatal("Pair alone replaced the pin")
		}
		if err := r.Repair(t.Context(), reset.IP, p, "wrong"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("Repair with a wrong access code: %v", err)
		}
		n = r.failures(bambu.ErrCertMismatch)
		eventually(t, "the old pin", func() bool { return r.failures(bambu.ErrCertMismatch) > n })
		other := p
		other.SerialNumber = "01P00A000000002"
		if err := r.Repair(t.Context(), reset.IP, other, ""); !errors.Is(err, driver.ErrSerialMismatch) {
			t.Errorf("Repair for another printer: %v", err)
		}
		if err := r.Repair(t.Context(), reset.IP, p, ""); err != nil {
			t.Fatal(err)
		}
		wantReply(t, "upload", r.put(t, r.await(t, available), fileName), accepted, 0, "")
	})
}

func TestVerbs(t *testing.T) {
	fp := bambutest.New(t)
	r := start(t, config(fp))
	gen := r.await(t, available)

	// Read-only on this machine wins, whatever the printer accepts.
	r.allow.Store(false)
	for name, verb := range r.verbs(t) {
		wantReply(t, name, verb(gen), unsentOut, readOnly, "read_only")
	}
	if u := r.Link(); u.GetControlAvailability() != watchOnly || u.GetLink().GetPhase() != up {
		t.Errorf("read-only: %v", u)
	}
	r.allow.Store(true)
	for name, verb := range r.verbs(t) {
		wantReply(t, name, verb(gen+1), unsentOut, mismatch, "generation_mismatch")
		wantReply(t, name, verb(gen-1), unsentOut, mismatch, "generation_mismatch")
	}
	untouched(t, fp)

	w := wait(t)
	wantReply(t, "set_auto_refill", w(r.SetAutoRefill(gen, true)), unsentOut, 0, "invalid_command")
	force := startCommand()
	force.Options.BedLevelForce = true
	wantReply(t, "force", w(r.Start(gen, force)), unsentOut, 0, "invalid_command")
	untouched(t, fp)

	wantReply(t, "upload", r.put(t, gen, fileName), accepted, 0, "")
	wantReply(t, "start", w(r.Start(gen, startCommand())), accepted, 0, "")
	condition := func(c replicatorv1.BridgeDriverCondition) func() bool {
		return func() bool { return r.last().GetObservation().GetCondition() == c }
	}
	eventually(t, "the print", condition(replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING))
	if o := r.last().GetObservation(); o.GetAttemptId() != attemptID {
		t.Errorf("the attempt is %q", o.GetAttemptId())
	}
	if p := r.last().GetTelemetry().GetProgress(); p.GetPercent() != 3 || p.GetRemainingSeconds() != 420 || p.GetTotalLayers() != 20 || p.ElapsedSeconds != nil {
		t.Errorf("the progress is %v", p)
	}
	wantReply(t, "pause", w(r.Pause(gen)), accepted, 0, "")
	eventually(t, "the pause", func() bool {
		return r.last().GetObservation().GetPauseCause() == replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_REQUESTED
	})
	wantReply(t, "resume", w(r.Resume(gen)), accepted, 0, "")
	eventually(t, "the print again", condition(replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING))
	fp.Set(map[string]any{"gcode_state": "PAUSE", "stg_cur": 6}) // the filament has run out
	eventually(t, "the interruption", condition(replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_INTERRUPTED))
	wantReply(t, "emergency stop", w(r.EmergencyStop(gen)), accepted, 0, "")
	eventually(t, "the end", condition(replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_STOPPED))

	var names []string
	for _, c := range fp.Commands() {
		names = append(names, c.Name)
	}
	if want := []string{"project_file", "pause", "resume", "stop"}; !slices.Equal(names, want) {
		t.Errorf("the printer was sent %v, want %v", names, want)
	}
	body := fp.Commands()[0].Body
	if body["url"] != "ftp:///"+fileName+".3mf" || body["param"] != "Metadata/plate_1.gcode" || body["bed_levelling"] != true || body["timelapse"] != false ||
		body["use_ams"] != true || fmt.Sprint(body["ams_mapping"]) != "[-1 6]" {
		t.Errorf("the start is %v", body)
	}

	fp.Fail(bambutest.Faults{Refuse: 1234})
	wantReply(t, "refused", w(r.Cancel(gen)), refused, 0, "printer_error_1234")
	fp.Fail(bambutest.Faults{Silent: true})
	p, err := r.Cancel(gen)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	wantReply(t, "no answer", p.Wait(ctx), unknown, 0, "outcome_unknown")
	fp.Drop()
	wantReply(t, "connection lost", p.Wait(t.Context()), unknown, 0, "outcome_unknown")
	eventually(t, "a new connection", func() bool { return r.Link().GetLocalLinkGen() > gen+1 })
	wantReply(t, "the old connection", w(r.Cancel(gen)), unsentOut, mismatch, "generation_mismatch")
}

func TestControlAvailability(t *testing.T) {
	fp := bambutest.New(t)
	fp.Set(map[string]any{"fun": bambutest.DeveloperModeOff})
	r := start(t, config(fp))
	gen := r.await(t, devOff)
	for name, verb := range r.verbs(t) {
		wantReply(t, name, verb(gen), unsentOut, 0, "developer_mode_off")
	}
	if u := r.Link(); u.GetLink().GetPhase() != up || u.GetLink().GetReason() != "" {
		t.Errorf("the link is %v", u)
	}
	untouched(t, fp)
	fp.Set(map[string]any{"fun": bambutest.DeveloperModeOn})
	if g := r.await(t, available); g != gen {
		t.Errorf("the generation went from %d to %d", gen, g)
	}
	// The printer can refuse a command, whatever it said before.
	fp.Fail(bambutest.Faults{Refuse: 84033543})
	wantReply(t, "not verified", wait(t)(r.Cancel(gen)), refused, 0, "developer_mode_off")
	r.await(t, devOff)
	fp.Set(map[string]any{"bed_temper": 30.0})
	eventually(t, "the temperature", func() bool { return r.last().GetTelemetry().GetBedTemp().GetCurrentC() == 30 })
	r.await(t, devOff)

	silent := bambutest.New(t)
	silent.Set(map[string]any{"fun": nil})
	s := start(t, config(silent))
	wantReply(t, "a printer that does not say", wait(t)(s.Pause(s.await(t, noControl))), unsentOut, 0, "control_unavailable")
	untouched(t, silent)
}

func TestDiscover(t *testing.T) {
	address := freeUDP(t)
	announce(t, "127.0.0.2", address, bambutest.Serial)
	announce(t, "127.0.0.3", address, "a/b")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	found, err := bambu.Discover(ctx, bambu.DiscoverOptions{Address: address})
	// The address is where the message came from, not the one in it.
	want := []bambu.DiscoveredPrinter{{Host: "127.0.0.2", Name: "Workshop", Model: "C12", SerialNumber: bambutest.Serial}}
	if err != nil || !slices.Equal(found, want) {
		t.Errorf("Discover = %v, %v", found, err)
	}
}

func TestNewNeedsPairing(t *testing.T) {
	good := bambu.Config{Host: "127.0.0.1", PinnedSerial: bambutest.Serial, PinnedCertSHA256: strings.Repeat("a", 64)}
	if _, err := bambu.New(good); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*bambu.Config){
		"no serial":      func(c *bambu.Config) { c.PinnedSerial = "" },
		"wildcard":       func(c *bambu.Config) { c.PinnedSerial = "+" },
		"no pin":         func(c *bambu.Config) { c.PinnedCertSHA256 = "" },
		"bad pin":        func(c *bambu.Config) { c.PinnedCertSHA256 = "abc" },
		"two-line code":  func(c *bambu.Config) { c.AccessCode = "a\r\nDELE x" },
		"bad public key": func(c *bambu.Config) { c.PinnedSPKISHA256 = "abc" },
	} {
		cfg := good
		change(&cfg)
		if _, err := bambu.New(cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Of Replicator the package takes only the domain's types, and a Driver can do no
// more to a printer than the bridge's verbs.
func TestPackageImportBoundaries(t *testing.T) {
	const module = "github.com/Work-Fort/Replicator/"
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"pkg/driver/bambu", "pkg/driver", "internal/domain"}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, module+"pkg/driver/bambu") {
		t.Fatalf("go list does not list the package: %q", out)
	}
	for _, dep := range deps {
		if p, ok := strings.CutPrefix(dep, module); ok && !slices.Contains(allowed, p) || dep == "database/sql" {
			t.Errorf("imports %s", dep)
		}
	}
	var methods []string
	for m := range reflect.TypeFor[*bambu.Driver]().Methods() {
		methods = append(methods, m.Name)
	}
	want := []string{"Cancel", "EmergencyStop", "Host", "Link", "Pause", "Repair", "Resume", "Run", "SetAutoRefill", "Start", "Upload"}
	if !slices.Equal(methods, want) {
		t.Errorf("a Driver has the methods %v, want %v", methods, want)
	}
}
