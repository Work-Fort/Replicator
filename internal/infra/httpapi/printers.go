package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The status contract workfort.replicator.v1: its messages are the generated
// ones, sent as snake_case ProtoJSON.

// PrinterReader is where the handlers read the printers from. It decides
// what a caller may see.
type PrinterReader interface {
	List(ctx context.Context, c domain.Caller, size int, token string) (service.PrinterPage, error)
	Status(ctx context.Context, c domain.Caller, id string) (domain.PrinterReading, error)
}

func registerPrinterRoutes(mux *http.ServeMux, printers PrinterReader) {
	mux.HandleFunc("GET /v1/printers", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		size, err := pageSizeOf(r)
		if err != nil {
			writeProblem(w, err)
			return
		}
		page, err := printers.List(r.Context(), callerOf(r.Context()), size, r.URL.Query().Get("page_token"))
		if err != nil {
			writeProblem(w, err)
			return
		}
		out := &replicatorv1.ListPrintersResponse{NextPageToken: page.NextToken}
		for _, p := range page.Printers {
			out.Printers = append(out.Printers, &replicatorv1.PrinterSummary{
				PrinterId: p.ID, DisplayName: p.DisplayName, Driver: driverToProto(p.Driver), Link: linkToProto(p.Link),
				ManagementMode: managementToProto(p.Management), PrintTimeTotalS: p.PrintTimeS,
			})
		}
		writeProto(w, http.StatusOK, out)
	})
	mux.HandleFunc("GET /v1/printers/{printer_id}/status", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, err := printers.Status(r.Context(), callerOf(r.Context()), r.PathValue("printer_id"))
		if err != nil {
			writeProblem(w, err)
			return
		}
		writeProto(w, http.StatusOK, &replicatorv1.PrinterStatusResponse{Status: readingToProto(p)})
	})
}

// statusHeadless tells Pylon that the service is up and ships no web UI.
const statusHeadless = 267

// HandleManifest serves GET /ui/health: what the service is, for Pylon and
// Scope, and which build of the UI it has. Whether a printer is connected is
// not its business. wsPaths are the WebSockets that it serves.
func HandleManifest(version string, checker domain.HealthChecker, ui UI, wsPaths ...string) http.HandlerFunc {
	healthy, hash := statusHeadless, (*string)(nil)
	if ui.hash != "" {
		healthy, hash = http.StatusOK, &ui.hash
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		code, status := healthy, "ok"
		if err := checker.Ping(r.Context()); err != nil {
			code, status = http.StatusServiceUnavailable, "unhealthy"
		}
		writeProto(w, code, &commonv1.ServiceManifest{
			Name: "replicator", Label: "3D Printers", Route: "/replicator", Display: "nav",
			Version: &version, Status: &status, UiHash: hash, WsPaths: wsPaths,
		})
	}
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "private, no-store") }

func writeProto(w http.ResponseWriter, code int, m proto.Message) {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		slog.Error("encoding a response", "error", err)
		http.Error(w, domain.InternalMessage, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func driverToProto(d domain.PrinterDriver) replicatorv1.PrinterDriver {
	switch d {
	case domain.DriverElegooCC2:
		return replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2
	case domain.DriverFake:
		return replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE
	case domain.DriverBambuLAN:
		return replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN
	}
	return replicatorv1.PrinterDriver_PRINTER_DRIVER_UNSPECIFIED
}

// managementToProto never takes a mode that is not known for a direct one.
func managementToProto(m domain.ManagementMode) replicatorv1.PrinterManagementMode {
	switch m {
	case domain.ManagementDirect:
		return replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_DIRECT
	case domain.ManagementBridged:
		return replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_BRIDGED
	}
	return replicatorv1.PrinterManagementMode_PRINTER_MANAGEMENT_MODE_UNSPECIFIED
}

func linkToProto(l domain.PrinterLink) *replicatorv1.LinkState {
	out := &replicatorv1.LinkState{Reason: string(l.Reason), Since: timestamppb.New(l.Since)}
	switch l.Phase {
	case domain.LinkUp:
		out.Phase = replicatorv1.LinkPhase_LINK_PHASE_UP
	case domain.LinkDown:
		out.Phase = replicatorv1.LinkPhase_LINK_PHASE_DOWN
	default:
		out.Phase = replicatorv1.LinkPhase_LINK_PHASE_CONNECTING
	}
	return out
}

var statesToProto = map[domain.PrinterState]replicatorv1.PrinterState{
	domain.PrinterIdle:      replicatorv1.PrinterState_PRINTER_STATE_IDLE,
	domain.PrinterPreparing: replicatorv1.PrinterState_PRINTER_STATE_PREPARING,
	domain.PrinterPrinting:  replicatorv1.PrinterState_PRINTER_STATE_PRINTING,
	domain.PrinterPaused:    replicatorv1.PrinterState_PRINTER_STATE_PAUSED,
	domain.PrinterCompleted: replicatorv1.PrinterState_PRINTER_STATE_COMPLETED,
	domain.PrinterStopped:   replicatorv1.PrinterState_PRINTER_STATE_STOPPED,
	domain.PrinterError:     replicatorv1.PrinterState_PRINTER_STATE_ERROR,
	domain.PrinterOffline:   replicatorv1.PrinterState_PRINTER_STATE_OFFLINE,
}

var controlsToProto = map[domain.ControlAvailability]replicatorv1.PrinterControlAvailability{
	domain.ControlAvailable:        replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE,
	domain.ControlWatchOnly:        replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY,
	domain.ControlDeveloperModeOff: replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_DEVELOPER_MODE_OFF,
	domain.ControlUnavailable:      replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNAVAILABLE,
}

func readingToProto(p domain.PrinterReading) *replicatorv1.PrinterStatus {
	out := &replicatorv1.PrinterStatus{
		PrinterId: p.ID, DisplayName: p.DisplayName, Driver: driverToProto(p.Driver), Link: linkToProto(p.Link),
		State: statesToProto[p.State], SubStatus: p.SubStatus,
		BedTemp: temperatureToProto(p.Bed), NozzleTemp: temperatureToProto(p.Nozzle), ChamberTemp: temperatureToProto(p.Chamber),
		ExceptionCodes: p.ExceptionCodes, ManagementMode: managementToProto(p.Management), ControlAvailability: controlsToProto[p.Control],
	}
	switch p.Freshness {
	case domain.FreshnessFresh:
		out.Freshness = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
	case domain.FreshnessStale:
		out.Freshness = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_STALE
	default:
		out.Freshness = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_UNAVAILABLE
	}
	if !p.ObservedAt.IsZero() {
		out.ObservedAt = timestamppb.New(p.ObservedAt)
	}
	if pr := p.Progress; pr != nil {
		out.Progress = &replicatorv1.PrintProgress{
			JobName: pr.JobName, Percent: pr.Percent, CurrentLayer: pr.CurrentLayer, TotalLayers: pr.TotalLayer,
			ElapsedSeconds: pr.ElapsedS, RemainingSeconds: pr.RemainingS,
		}
	}
	return out
}

func temperatureToProto(t *domain.TemperatureReading) *replicatorv1.TemperatureReading {
	if t == nil {
		return nil
	}
	return &replicatorv1.TemperatureReading{CurrentC: t.CurrentC, TargetC: t.TargetC}
}

// Printers asks for a page of the printers whose status the client may read.
func (c *Client) Printers(ctx context.Context, in *replicatorv1.ListPrintersRequest) (*replicatorv1.ListPrintersResponse, error) {
	q := url.Values{}
	if in.GetPageSize() != 0 {
		q.Set("page_size", strconv.Itoa(int(in.GetPageSize())))
	}
	if in.GetPageToken() != "" {
		q.Set("page_token", in.GetPageToken())
	}
	out := &replicatorv1.ListPrintersResponse{}
	if err := c.get(ctx, "/v1/printers", q, out); err != nil {
		return nil, err
	}
	return out, nil
}

// PrinterStatus asks for the status of one printer.
func (c *Client) PrinterStatus(ctx context.Context, in *replicatorv1.GetPrinterStatusRequest) (*replicatorv1.PrinterStatusResponse, error) {
	out := &replicatorv1.PrinterStatusResponse{}
	if err := c.get(ctx, "/v1/printers/"+url.PathEscape(in.GetPrinterId())+"/status", nil, out); err != nil {
		return nil, err
	}
	return out, nil
}
