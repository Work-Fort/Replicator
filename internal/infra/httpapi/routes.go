package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// StatusFeed is where the handlers read the printer's status and the state
// of the connection.
type StatusFeed interface {
	// Next returns the current reading once its Seq differs from after, or
	// after wait whatever it is then.
	Next(ctx context.Context, after uint64, wait time.Duration) service.StatusUpdate
}

// FileReader is the part of the printer's files the API reads.
type FileReader interface {
	domain.FileLister
	domain.FileDetailReader
}

// Config is what the REST API serves. Every port but Printers, Artifacts, Versions,
// Stats, Spools, JamFallback, Timelapses, Lifetime and Maintenance is required.
type Config struct {
	// Version is the daemon's build version.
	Version string
	// Printers is the status contract: every printer, for the callers that
	// may read it. Without it there are no /v1/printers routes.
	Printers PrinterReader
	// Artifacts are the stored files. Without it there are no /v1/artifacts
	// and /v1/storage/usage routes.
	Artifacts Artifacts
	// Queue is the print queues. Without it there are no /v1/jobs and
	// /v1/printers/{printer_id}/jobs routes, and no emergency stop.
	Queue PrintQueue
	// Bridge takes the connections of the bridges to users' printers. Without it
	// there is no BridgePath.
	Bridge Bridge
	// Credentials changes the printers' access codes. Without it there is no
	// /v1/printers/{printer_id}/credentials.
	Credentials Credentials
	// Stats is the statistics and the maintenance of each printer. Without it there
	// is no /v1/printers/{printer_id}/stats and .../maintenance/{task_id}/done.
	Stats PrinterStats
	// CAD runs the live CAD designs. Without it there are no CADPath and CADMCPPath.
	CAD CAD
	// PrinterID is the daemon's own printer, whose records Spools,
	// JamFallback, Lifetime and Maintenance are.
	PrinterID string
	// Feed is the status of the printer connection.
	Feed StatusFeed
	// Status fetches a full status from the printer.
	Status domain.StatusReader
	// Canvas reads the spools.
	Canvas domain.CanvasReader
	// Files reads the printer's files.
	Files FileReader
	// Notifier says whether print events are posted.
	Notifier bool
	// Versions reports the daemon's build and the printer's versions.
	// Without it there is no GET /v1/versions, as in a daemon of a build
	// before that route.
	Versions domain.DaemonVersionReader
	// Spools is the per-slot filament tracking and JamFallback the jam
	// fallback. Without them there are no /v1/spools routes.
	Spools      SpoolTracker
	JamFallback JamFallbackReporter
	// Timelapses is the timelapse export. Without it there is no
	// GET /v1/timelapses. (Its download streams, and is registered by the
	// daemon with HandleTimelapseVideo.)
	Timelapses Timelapses
	// Lifetime is the lifetime print time. Without it there are no
	// /v1/lifetime routes.
	Lifetime LifetimeCounter
	// Maintenance is the maintenance reminder. Without it there are no
	// /v1/maintenance routes.
	Maintenance MaintenanceReminder
}

// MaxLongPoll is the longest a status request is held open. It is below the
// server's write timeout, so a held request always gets its answer.
const MaxLongPoll = 10 * time.Second

// Register adds the REST API's routes to mux, with their OpenAPI description
// at /openapi.json and /docs.
//
// The API is status-only: it reads from the printer and never commands it or
// writes to it. The routes that change something change the daemon's own
// records only (the spool tallies, the lifetime counter, the maintenance
// log, the access code it signs in to the printer with) and the files it stores
// (the artifacts), which stay on its own disk. Every other request that is not a read is denied (handleUnrouted).
func Register(mux *http.ServeMux, cfg Config) {
	hc := huma.DefaultConfig("replicator", cfg.Version)
	hc.Info.Description = "The replicator daemon's REST API: the printer's status, its files and spools, and the daemon's own records of it. It is status-only: it does not control the printer, and a request that would is denied (403). The print queues (/v1/printers/{printer_id}/jobs, /v1/jobs) and the stored files are described in the contract workfort.replicator.v1."
	api := humago.New(mux, hc)
	registerInfoRoutes(api, cfg)
	if cfg.Versions != nil {
		registerVersionRoutes(api, cfg.Versions)
	}
	if cfg.Printers != nil {
		registerPrinterRoutes(mux, cfg.Printers)
	}
	if cfg.Artifacts != nil {
		registerArtifactRoutes(mux, cfg.Artifacts)
	}
	if cfg.Queue != nil {
		registerQueueRoutes(mux, cfg.Queue)
	}
	if cfg.Bridge != nil {
		mux.HandleFunc("GET "+BridgePath, handleBridge(cfg.Bridge))
	}
	if cfg.Credentials != nil {
		registerCredentialRoutes(mux, cfg.Credentials)
	}
	if cfg.Stats != nil {
		registerStatsRoutes(mux, cfg.Stats)
	}
	if cfg.CAD != nil {
		registerCADRoutes(mux, cfg.CAD, cfg.Version)
	}
	registerStatusRoutes(api, cfg.Feed, cfg.Status)
	registerFileRoutes(api, cfg.Files)
	registerCanvasRoutes(api, cfg.Canvas)
	if cfg.Spools != nil && cfg.JamFallback != nil {
		registerSpoolRoutes(api, cfg.PrinterID, cfg.Spools, cfg.JamFallback)
	}
	if cfg.Timelapses != nil {
		registerTimelapseRoutes(api, cfg.Timelapses)
	}
	if cfg.Lifetime != nil {
		registerLifetimeRoutes(api, cfg.PrinterID, cfg.Lifetime)
	}
	if cfg.Maintenance != nil {
		registerMaintenanceRoutes(api, cfg.PrinterID, cfg.Maintenance)
	}
	// Whatever no route above takes.
	mux.HandleFunc("/", handleUnrouted)
}

// handleUnrouted answers a request that no route takes. One that would
// change something is denied (403), whatever its path: the API commands
// nothing at the printer and writes nothing to it, so a print start, an
// upload or a Canvas setting ends here, and nothing reaches the printer. Any
// other request is a 404.
func handleUnrouted(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		http.NotFound(w, r)
	default:
		writeProblem(w, domain.ErrControlDenied)
	}
}

// InfoOutput is the response of GET /v1/info.
type InfoOutput struct {
	Body Info
}

func registerInfoRoutes(api huma.API, cfg Config) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/info",
		OperationID: "get-info",
		Summary:     "The daemon's version, its printer connection and its features",
	}, func(ctx context.Context, _ *struct{}) (*InfoOutput, error) {
		return &InfoOutput{Body: Info{
			Version:  cfg.Version,
			Printer:  linkOf(cfg.Feed.Next(ctx, 0, 0).Link),
			Features: Features{Notifier: cfg.Notifier},
		}}, nil
	})
}

// StatusInput is the query of GET /v1/status.
type StatusInput struct {
	After   uint64 `query:"after" doc:"hold the request until the reading's seq differs from this one (long poll); 0 answers at once"`
	Refresh bool   `query:"refresh" doc:"fetch a full status from the printer instead of the pushed, merged copy"`
	Wait    int    `query:"wait" minimum:"0" maximum:"10" default:"0" doc:"how long to hold the request, in seconds"`
}

// StatusOutput is the response of GET /v1/status.
type StatusOutput struct {
	Body StatusReading
}

func registerStatusRoutes(api huma.API, feed StatusFeed, status domain.StatusReader) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/status",
		OperationID: "get-status",
		Summary:     "The printer's status and the state of the daemon's connection to it",
		Description: "With after and wait it is a long poll: the request is held until the status or the link changes, or wait seconds pass.",
	}, func(ctx context.Context, in *StatusInput) (*StatusOutput, error) {
		if in.Refresh {
			st, err := status.Status(ctx)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			u := feed.Next(ctx, 0, 0)
			u.Status = st
			return &StatusOutput{Body: ReadingOf(u)}, nil
		}
		wait := min(time.Duration(in.Wait)*time.Second, MaxLongPoll)
		return &StatusOutput{Body: ReadingOf(feed.Next(ctx, in.After, wait))}, nil
	})
}

// FilesInput is the query of GET /v1/files.
type FilesInput struct {
	Storage string `query:"storage" enum:"local,usb" default:"local" doc:"internal storage or the USB disk"`
	Offset  int    `query:"offset" minimum:"0" default:"0"`
	Limit   int    `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

// FilesOutput is the response of GET /v1/files.
type FilesOutput struct {
	Body FileList
}

func registerFileRoutes(api huma.API, files FileReader) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/files",
		OperationID: "list-files",
		Summary:     "A page of the print files on the printer",
	}, func(ctx context.Context, in *FilesInput) (*FilesOutput, error) {
		p := domain.FileListParams{Storage: domain.StorageLocal, Offset: in.Offset, Limit: in.Limit}
		if in.Storage == "usb" {
			p.Storage, p.Dir = domain.StorageUDisk, "/"
		}
		list, err := files.ListFiles(ctx, p)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &FilesOutput{Body: fileListOf(list)}, nil
	})

	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/files/detail",
		OperationID: "get-file-detail",
		Summary:     "One print file's details, with the filaments it uses",
	}, func(ctx context.Context, in *FileDetailInput) (*FileDetailOutput, error) {
		storage := domain.StorageLocal
		if in.Storage == "usb" {
			storage = domain.StorageUDisk
		}
		fd, err := files.FileDetail(ctx, storage, in.Name, in.Dir)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &FileDetailOutput{Body: fileDetailOf(fd)}, nil
	})
}

// FileDetailInput is the query of GET /v1/files/detail.
type FileDetailInput struct {
	Name    string `query:"name" required:"true" doc:"file name, as listed"`
	Storage string `query:"storage" enum:"local,usb" default:"local"`
	Dir     string `query:"dir" doc:"directory of the file, on the USB disk"`
}

// FileDetailOutput is the response of GET /v1/files/detail.
type FileDetailOutput struct {
	Body FileDetail
}

// CanvasOutput is the response of GET /v1/canvas.
type CanvasOutput struct {
	Body CanvasInfo
}

func registerCanvasRoutes(api huma.API, canvas domain.CanvasReader) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/canvas",
		OperationID: "get-canvas",
		Summary:     "The Canvas: its spools, the active one and auto-refill",
	}, func(ctx context.Context, _ *struct{}) (*CanvasOutput, error) {
		cv, err := canvas.CanvasStatus(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &CanvasOutput{Body: canvasInfoOf(cv)}, nil
	})
}
