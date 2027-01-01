package printer

// Live, read-only tests against a real printer. They are skipped unless
// REPLICATOR_LIVE=1. The printer is REPLICATOR_HOST, or the only Centauri Carbon 2 in
// ElegooSlicer's printer list; the access code is REPLICATOR_ACCESS_CODE or read
// from that list, and never printed. They skip if no printer is configured.
// REPLICATOR_LIVE_DUMP=1 also logs raw JSON responses (access code redacted).
//
// Only read methods are called here: attributes, status, Canvas status, file
// list, disk info, history, live video URL + one camera frame, discovery.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/elegooslicer"
	"github.com/Work-Fort/Replicator/internal/service"
)

// liveOptions resolves the live printer the way the commands do, or skips.
func liveOptions(t *testing.T) Options {
	t.Helper()
	list := elegooslicer.NewPrinterList(os.Getenv("REPLICATOR_PRINTER_LIST"))
	ep, err := service.ResolvePrinter(context.Background(), list, service.PrinterSettings{
		Address: os.Getenv("REPLICATOR_HOST"), AccessCode: os.Getenv("REPLICATOR_ACCESS_CODE"), SerialNumber: os.Getenv("REPLICATOR_PRINTER_SERIAL"),
	})
	if err != nil {
		t.Skipf("no live printer configured: %v", err)
	}
	return OptionsFor(ep)
}

func liveClient(t *testing.T, opts func(*Options)) (*Client, *domain.SlicerPrinter) {
	t.Helper()
	if os.Getenv("REPLICATOR_LIVE") != "1" {
		t.Skip("set REPLICATOR_LIVE=1 to run live read-only tests against the printer")
	}
	o := liveOptions(t)
	if opts != nil {
		opts(&o)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, &domain.SlicerPrinter{Host: o.Host, AccessCode: o.AccessCode, SerialNumber: o.SerialNumber}
}

func dump(t *testing.T, sp *domain.SlicerPrinter, name string, raw []byte) {
	if os.Getenv("REPLICATOR_LIVE_DUMP") != "1" {
		return
	}
	s := strings.ReplaceAll(string(raw), sp.AccessCode, "REDACTED")
	if len(s) > 6000 {
		s = s[:6000] + "...(truncated)"
	}
	t.Logf("%s: %s", name, s)
}

// dumpCall dumps a read-only method's result as the printer sends it. The
// domain types keep only the modelled fields, so the dump asks again.
func dumpCall(ctx context.Context, t *testing.T, c *Client, sp *domain.SlicerPrinter, name string, m Method, params any, limit int) {
	t.Helper()
	if os.Getenv("REPLICATOR_LIVE_DUMP") != "1" {
		return
	}
	var raw json.RawMessage
	if err := c.Call(ctx, m, params, &raw); err != nil {
		t.Logf("%s: dump failed: %v", name, err)
		return
	}
	dump(t, sp, name, raw[:min(len(raw), limit)])
}

func TestLiveReadOnly(t *testing.T) {
	var pushes atomic.Int32
	c, sp := liveClient(t, func(o *Options) {
		o.OnStatus = func(*domain.Status) { pushes.Add(1) }
	})
	ctx := context.Background()
	t.Logf("connected: client_id=%s sn=%s", c.ClientID(), c.SerialNumber())

	a, err := c.Attributes(ctx)
	if err != nil {
		t.Fatalf("Attributes: %v", err)
	}
	dumpCall(ctx, t, c, sp, "attributes", MethodGetSystemInfo, nil, 6000)
	t.Logf("attributes: model=%q host=%q fw=%q", a.MachineModel, a.Hostname, a.SoftwareVersion.OTAVersion)

	st, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	reported, _ := json.Marshal(st.Reported)
	dump(t, sp, "status", reported)
	ms := st.MachineStatus
	t.Logf("status: %s/%d (%s) progress=%d%% file=%q layer=%d/%d nozzle=%.1f/%.0f bed=%.1f/%.0f speed=%s",
		ms.Status, ms.SubStatus, domain.SubStateName(ms.Status, ms.SubStatus), ms.Progress,
		st.PrintStatus.Filename, st.PrintStatus.CurrentLayer, st.PrintStatus.TotalLayer,
		st.Extruder.Temperature, st.Extruder.Target, st.HeaterBed.Temperature, st.HeaterBed.Target,
		st.GCodeMove.SpeedMode)

	cv, err := c.CanvasStatus(ctx)
	if err != nil {
		t.Fatalf("CanvasStatus: %v", err)
	}
	for _, cn := range cv.CanvasList {
		for _, tr := range cn.TrayList {
			t.Logf("canvas %d Spool %d: %s %s %s status=%d", cn.CanvasID, tr.SpoolNumber(), tr.FilamentType, tr.FilamentName, tr.FilamentColor, tr.Status)
		}
	}
	t.Logf("canvas: active_tray_id=%d auto_refill=%v", cv.ActiveTrayID, cv.AutoRefill)

	fl, err := c.ListFiles(ctx, domain.FileListParams{Storage: domain.StorageLocal, Limit: 20})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	dumpCall(ctx, t, c, sp, "files", MethodGetFileList,
		map[string]any{"storage_media": domain.StorageLocal, "offset": 0, "limit": 20}, 6000)
	t.Logf("files: %d shown of %d", len(fl.Files), fl.Total)

	di, err := c.DiskInfo(ctx)
	if err != nil {
		t.Fatalf("DiskInfo: %v", err)
	}
	dumpCall(ctx, t, c, sp, "disk", MethodGetCapacity, nil, 6000)
	t.Logf("disk: internal used %d of %d bytes", di.Internal.UsedBytes, di.Internal.TotalBytes)
	if di.Internal.TotalBytes == 0 {
		t.Error("disk info has no internal capacity")
	}

	h, err := c.History(ctx)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(h.Tasks) > 0 {
		dumpCall(ctx, t, c, sp, "history[0..]", MethodGetHistoryTask, nil, 1500)
	}
	t.Logf("history: %d tasks", len(h.Tasks))

	u, err := c.LiveVideoURL(ctx)
	if err != nil {
		t.Fatalf("LiveVideoURL: %v", err)
	}
	t.Logf("video url: %s", strings.ReplaceAll(u, sp.AccessCode, "REDACTED"))
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	jpg, err := c.SnapshotFromURL(sctx, u)
	cancel()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	t.Logf("snapshot: %d bytes JPEG", len(jpg))
	if out := os.Getenv("REPLICATOR_SNAPSHOT_OUT"); out != "" {
		_ = os.WriteFile(out, jpg, 0o644)
	}

	// Stay connected past one heartbeat interval to see PONG and pushes.
	before := currentConn(c).lastPong.Load()
	time.Sleep(DefaultHeartbeatInterval + 3*time.Second)
	cn := currentConn(c)
	if cn == nil {
		t.Fatal("connection dropped during heartbeat wait")
	}
	if after := cn.lastPong.Load(); after == before {
		t.Errorf("no PONG received after a PING")
	} else {
		t.Logf("heartbeat: PONG received")
	}
	t.Logf("status callbacks (1002 + 6000 pushes) in session: %d", pushes.Load())
	if ls := c.LatestStatus(context.Background()); ls != nil {
		t.Logf("latest merged status: progress=%d%% layer=%d", ls.MachineStatus.Progress, ls.PrintStatus.CurrentLayer)
	}
}

func TestLiveDiscovery(t *testing.T) {
	if os.Getenv("REPLICATOR_LIVE") != "1" {
		t.Skip("set REPLICATOR_LIVE=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	// Probe the broadcast addresses and the printer itself: a host
	// firewall (ufw here) drops replies to a broadcast probe because they
	// don't match its conntrack entry, while unicast replies get through.
	host := liveOptions(t).Host
	bc, err := broadcastAddrs()
	if err != nil {
		t.Fatal(err)
	}
	opts := DiscoverOptions{Targets: append(bc, host)}
	found, err := Discover(ctx, opts)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	for _, p := range found {
		t.Logf("discovered: %+v", p)
	}
	if len(found) == 0 {
		t.Error("no printers discovered")
	}
}

func currentConn(c *Client) *conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn
}
