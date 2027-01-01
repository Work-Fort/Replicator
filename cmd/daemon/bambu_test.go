package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/bambuprinter"
	"github.com/Work-Fort/Replicator/internal/infra/bambuprinter/bambutest"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/pkg/driver"
	"github.com/Work-Fort/Replicator/pkg/driver/bambu"
)

const (
	controlAvailable = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE
	controlWatchOnly = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY
	developerModeOff = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_DEVELOPER_MODE_OFF
)

func bambuConfig(fp *bambutest.Printer) bambu.Config {
	return bambu.Config{
		Host: fp.IP, PinnedSerial: bambutest.Serial, PinnedCertSHA256: fp.CertSHA256, AccessCode: bambutest.AccessCode,
		MQTTPort: fp.MQTTPort, FTPSPort: fp.FTPSPort, DiscoveryTimeout: -1,
		ReconnectInterval: 20 * time.Millisecond, StatusRefresh: 500 * time.Millisecond,
	}
}

// bambuRig is a Bambu printer behind Replicator, with the ID id.
type bambuRig struct {
	*cc2Rig
	fp *bambutest.Printer
	id string
	// stale sends a pause for the connection before this one, and returns its error.
	stale func() error
}

// throughFort puts a proxy before the daemon, as where Scope connects to a Fort that
// runs elsewhere. Without it the daemon is embedded: it is reached directly.
func (r *cc2Rig) throughFort() {
	to, err := url.Parse(r.url)
	if err != nil {
		r.t.Fatal(err)
	}
	fort := httptest.NewServer(httputil.NewSingleHostReverseProxy(to))
	r.t.Cleanup(fort.Close)
	r.url = fort.URL
}

// startBambuDirect has the daemon connect to the printer itself.
func startBambuDirect(t *testing.T, fp *bambutest.Printer, connected, allow bool) *bambuRig {
	t.Helper()
	r := startCC2At(t, oidctest.New(t), func(cfg *ServerConfig) {
		cfg.PrinterDriver, cfg.Host, cfg.PrinterCert = "bambu_lan", fp.IP, fp.CertSHA256
		cfg.PrinterSerial, cfg.AccessCode = config.NewSecret(bambutest.Serial), config.NewSecret(bambutest.AccessCode)
		cfg.Actuation, cfg.SpoolDir = allow, t.TempDir()
		cfg.BambuOptions = func(c *bambu.Config) { c.MQTTPort, c.FTPSPort, c.DiscoveryTimeout = fp.MQTTPort, fp.FTPSPort, -1 }
	})
	if connected {
		r.throughFort()
	}
	return &bambuRig{cc2Rig: r, fp: fp, id: "prt_real", stale: func() error { return staleDirect(t, fp) }}
}

// staleDirect gives the daemon's adapter a command for a connection that is over.
func staleDirect(t *testing.T, fp *bambutest.Printer) error {
	t.Helper()
	known := make(chan struct{}, 1)
	p := bambuprinter.New(func(context.Context) (bambu.Config, error) {
		c := bambuConfig(fp)
		c.AllowControl = func() bool { return true }
		return c, nil
	}, func(c domain.ControlAvailability) {
		if c == domain.ControlAvailable {
			select {
			case known <- struct{}{}:
			default:
			}
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Stream(ctx, domain.StreamHandler{}) }()
	defer func() { cancel(); <-done }()
	select {
	case <-known:
	case <-time.After(testTimeout):
		t.Fatal("no connection")
	}
	p.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 8})
	if _, err := p.SendStart(7, domain.StartCommand{}); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("a stale start: %v", err)
	}
	return p.SendPause(7)
}

// startBambuBridge has Scope connect to the printer, with the driver that it uses.
func startBambuBridge(t *testing.T, fp *bambutest.Printer, connected, allow bool) *bambuRig {
	t.Helper()
	r := startBridged(t, nil)
	hosts := []string{strings.TrimPrefix(r.url, "http://")}
	if connected {
		r.throughFort()
		hosts = append(hosts, strings.TrimPrefix(r.url, "http://"))
	}
	cfg := bambuConfig(fp)
	cfg.AllowControl = func() bool { return allow }
	d, err := bambu.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b := r.bridge(r.person, &replicatorv1.BridgeHello{
		PrinterId: bridged, DisplayName: "Workshop", Driver: replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN, AllowControl: allow, LocalLinkGen: d.Link().GetLocalLinkGen(),
	})
	if b.welcome == nil {
		t.Fatalf("no welcome\n%s", r.log)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx, bambu.Handler{
			OnLink: func(u *replicatorv1.BridgeLinkUpdate, _ error) {
				b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_LinkUpdate{LinkUpdate: u}})
			},
			OnTelemetry: func(m *replicatorv1.BridgeTelemetry) {
				b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_Telemetry{Telemetry: m}})
			},
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	opts := driver.FetchOptions{Dir: t.TempDir(), TrustedStorage: hosts}
	go func() {
		for c := range b.commands {
			go func() {
				b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_CommandReply{
					CommandReply: driver.Reply(c.GetCommandId(), execute(ctx, d, c, opts)),
				}})
			}()
		}
	}()
	return &bambuRig{cc2Rig: r, fp: fp, id: bridged, stale: func() error {
		_, err := d.Pause(d.Link().GetLocalLinkGen() - 1)
		return err
	}}
}

// execute does what a bridge was asked for.
func execute(ctx context.Context, d *bambu.Driver, c *replicatorv1.BridgeCommand, opts driver.FetchOptions) error {
	gen := c.GetLocalLinkGen()
	var sent *bambu.Pending
	var err error
	switch v := c.GetVerb().(type) {
	case *replicatorv1.BridgeCommand_Upload:
		f, err := driver.Fetch(ctx, v.Upload, opts)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		return d.Upload(ctx, gen, f, f.Filename, f.Size)
	case *replicatorv1.BridgeCommand_Start:
		sent, err = d.Start(gen, v.Start)
	case *replicatorv1.BridgeCommand_Pause:
		sent, err = d.Pause(gen)
	case *replicatorv1.BridgeCommand_Resume:
		sent, err = d.Resume(gen)
	case *replicatorv1.BridgeCommand_Cancel:
		sent, err = d.Cancel(gen)
	case *replicatorv1.BridgeCommand_EmergencyStop:
		sent, err = d.EmergencyStop(gen)
	default:
		return driver.Invalid("unknown verb")
	}
	if err != nil {
		return err
	}
	return sent.Wait(ctx)
}

func (r *bambuRig) status() *replicatorv1.PrinterStatus {
	r.t.Helper()
	out := &replicatorv1.PrinterStatusResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers/"+r.id+"/status", nil, out), 200)
	return out.GetStatus()
}

// watchable waits for the control availability, with a printer that can be watched.
func (r *bambuRig) watchable(control replicatorv1.PrinterControlAvailability) {
	r.t.Helper()
	var st *replicatorv1.PrinterStatus
	r.within(control.String(), func() bool {
		st = r.status()
		return st.GetControlAvailability() == control && st.GetFreshness() == replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
	})
	if st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_UP || st.GetLink().GetReason() != "" ||
		st.GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN || st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_IDLE || st.GetBedTemp() == nil {
		r.t.Errorf("the status is %v", st)
	}
}

// uncontrolled checks that a person with every permission cannot move the printer.
func (r *bambuRig) uncontrolled(id string) {
	r.t.Helper()
	r.want(r.post(id, "confirmation-challenge", nil), 409)
	r.want(r.post(id, "pause", nil), 409)
	if code := r.stop(); code == 204 {
		r.t.Error("an emergency stop was accepted")
	}
	r.untouched()
}

func (r *bambuRig) stop() int {
	r.t.Helper()
	return r.do(http.MethodPost, "/v1/printers/"+r.id+"/emergency-stop", nil, nil)
}

func (r *bambuRig) untouched() {
	r.t.Helper()
	if c, f := r.fp.Commands(), r.fp.Files(); len(c) != 0 || len(f) != 0 {
		r.t.Errorf("the printer got the commands %v and %d files", c, len(f))
	}
}

// A printer that is not to be controlled, or does not accept it, can be watched like
// any other, and nothing is written to it. Once it accepts control again, a person who
// confirms that the bed is clear can print.
func TestBambuWatchAndControl(t *testing.T) {
	t.Parallel()
	paths := map[string]func(*testing.T, *bambutest.Printer, bool, bool) *bambuRig{"direct": startBambuDirect, "bridge": startBambuBridge}
	for fort, connected := range map[string]bool{"embedded": false, "connected": true} {
		for path, start := range paths {
			t.Run(fort+" "+path+" watch only", func(t *testing.T) {
				t.Parallel()
				fp := bambutest.New(t)
				r := start(t, fp, connected, false)
				r.watchable(controlWatchOnly)
				id := r.enqueueOn(r.id)
				r.uncontrolled(id)
				// That somebody wants it so is no problem of the printer.
				seen := fp.SignIns()
				fp.Set(map[string]any{"fun": bambutest.DeveloperModeOff, "bed_temper": 31.0})
				r.within("the temperature", func() bool { return r.status().GetBedTemp().GetCurrentC() == 31 })
				r.watchable(controlWatchOnly)
				r.uncontrolled(id)
				if fp.SignIns() != seen {
					t.Error("the connection did not stay")
				}
			})
			t.Run(fort+" "+path+" control", func(t *testing.T) {
				t.Parallel()
				fp := bambutest.New(t)
				fp.Set(map[string]any{"fun": bambutest.DeveloperModeOff})
				r := start(t, fp, connected, true)
				r.watchable(developerModeOff)
				id := r.enqueueOn(r.id)
				r.uncontrolled(id)

				// Somebody turned Developer Mode on, and the printer said so.
				fp.Set(map[string]any{"fun": bambutest.DeveloperModeOn})
				r.watchable(controlAvailable)

				// A confirmation does not outlive the connection that it was for.
				old := r.confirmBody(id)
				fp.Drop()
				r.within("another connection", func() bool {
					return r.confirmBody(id)["expected_connection_generation"] != old["expected_connection_generation"]
				})
				r.want(r.post(id, "confirm-start", old), 409)
				if err := r.stale(); !errors.Is(err, driver.ErrNotSent) && !errors.Is(err, domain.ErrNotSent) {
					t.Errorf("a command for the connection before: %v, want ErrNotSent", err)
				}
				body := r.confirmBody(id)
				body["bed_clear_confirmed"] = false
				r.want(r.post(id, "confirm-start", body), 400)
				r.untouched()

				r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
				r.awaitJob(id, "PRINTING")
				r.within("the print", func() bool { return r.status().GetState() == replicatorv1.PrinterState_PRINTER_STATE_PRINTING })
				r.wantPrint()
				r.counted()
				r.want(r.stop(), 204)
				var names []string
				for _, c := range fp.Commands() {
					names = append(names, c.Name)
				}
				if !slices.Equal(names, []string{"project_file", "stop"}) {
					t.Errorf("the printer was sent %v", names)
				}
			})
		}
	}
}

// counted checks that the print that runs is in the statistics, and that nothing is
// made up of what the daemon cannot know of such a printer.
func (r *bambuRig) counted() {
	r.t.Helper()
	out := &replicatorv1.PrinterStatsResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers/"+r.id+"/stats", nil, out), 200)
	if out.PrintsTotal == nil || out.GetPrintsTotal() != 1 || out.PrintTimeTotalS == nil || out.GetPrintsCountedSince() == nil || len(out.GetTopUsers().GetEntries()) != 1 {
		r.t.Errorf("the statistics are %v", out)
	}
	if out.FilamentTotalG != nil || out.GetFilamentEfficiency() != nil || len(out.GetSpools()) != 0 || len(out.GetMaintenance()) != 0 {
		r.t.Errorf("made up: %v", out)
	}
}

// wantPrint checks the one print that was started, and its file.
func (r *bambuRig) wantPrint() {
	r.t.Helper()
	files := r.fp.Files()
	if len(files) != 1 || len(r.fp.Commands()) != 1 {
		r.t.Fatalf("%d files and the commands %v", len(files), r.fp.Commands())
	}
	for name, b := range files {
		if r.fp.Commands()[0].Body["url"] != "ftp:///"+name {
			r.t.Errorf("the start is %v, and the file %s", r.fp.Commands()[0].Body, name)
		}
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			r.t.Fatal(err)
		}
		f, err := z.Open("Metadata/plate_1.gcode")
		if err != nil {
			r.t.Fatal(err)
		}
		if got, _ := io.ReadAll(f); string(got) != gcode {
			r.t.Errorf("the G-code is %q", got)
		}
	}
}

// A bridge from before there was a control availability says nothing of it. Its
// printer is only watched, whatever allow_control says.
func TestBridgeWithoutControlAvailability(t *testing.T) {
	t.Parallel()
	r := startBridged(t, nil)
	b := r.bridge(r.person, hello(true))
	b.linkWith(2, replicatorv1.LinkPhase_LINK_PHASE_UP, "", true, replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNSPECIFIED)
	b.observe(replicatorv1.PrinterState_PRINTER_STATE_IDLE, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE})
	r.within("a status", func() bool {
		return r.bridgedStatus().GetFreshness() == replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
	})
	if c := r.bridgedStatus().GetControlAvailability(); c != replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNSPECIFIED {
		t.Errorf("the control availability is %v", c)
	}
	r.want(r.post(r.enqueueOn(bridged), "confirmation-challenge", nil), 409)
	b.quiet()
}

// The daemon does not start with a printer that was not paired.
func TestBambuNeedsPairing(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*ServerConfig){
		"no certificate": func(c *ServerConfig) { c.PrinterCert = "" },
		"no serial":      func(c *ServerConfig) { c.PrinterSerial = config.NewSecret("") },
		"another kind":   func(c *ServerConfig) { c.PrinterDriver = "fake" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fp := bambutest.New(t)
			d := startDaemonWith(t, "", nil, func(cfg *ServerConfig) {
				cfg.PrinterDriver, cfg.Host, cfg.PrinterCert, cfg.PrinterSerial = "bambu_lan", fp.IP, fp.CertSHA256, config.NewSecret(bambutest.Serial)
				change(cfg)
			})
			select {
			case err := <-d.done:
				d.done <- err
				if err == nil || strings.Contains(err.Error(), bambutest.Serial) {
					t.Errorf("RunServer = %v", err)
				}
			case <-time.After(testTimeout):
				t.Fatal("the daemon started")
			}
		})
	}
}
