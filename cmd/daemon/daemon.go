// Package daemon implements the daemon subcommand: the long-running
// process, run as a systemd user service. It is the composition root: it
// builds the adapters (the printer connection, the store), hands their ports
// to the services and the HTTP handlers, and runs the server.
//
// It also owns the database (SQLite by default, PostgreSQL by DSN): the
// per-slot filament tallies, the lifetime counter and the maintenance log
// survive a restart there.
//
// The daemon owns the single connection to the printer, and is status-only
// unless actuation.enable is set: it reads the printer's status, files, Canvas,
// history and timelapse videos, and never commands the printer or writes to it.
// What it serves and runs is handed the printer as a domain.PrinterReader, which
// has no method that would. With actuation.enable the print queue, and nothing
// else, also gets a driver that can.
//
// A printer on a user's own network is reached only over the bridge that the user
// connects to the daemon (httpapi.BridgePath), which has no access to it otherwise.
// Without actuation.enable those printers are status-only, too.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // the days of the statistics are those of the viewer, also on a host without time zones

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactdb"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs"
	"github.com/Work-Fort/Replicator/internal/infra/artifacts3"
	"github.com/Work-Fort/Replicator/internal/infra/bambuprinter"
	"github.com/Work-Fort/Replicator/internal/infra/db"
	"github.com/Work-Fort/Replicator/internal/infra/elegooslicer"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/localfs"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/sealbox"
	"github.com/Work-Fort/Replicator/internal/infra/sharkfin"
	"github.com/Work-Fort/Replicator/internal/service"
	"github.com/Work-Fort/Replicator/pkg/driver/bambu"
	"github.com/Work-Fort/Replicator/web"
)

// NewCmd creates the daemon subcommand.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Start the daemon: the printer connection and the REST API",
		Long: "Starts the long-running service. It holds the one connection to the printer and serves the REST API over\n" +
			"HTTP. It is status-only: it reads from the printer and never controls it, unless actuation.enable is set. Then\n" +
			"the print queue does, and starts only what a person confirmed. Clients (replicator wait, status) reach it\n" +
			"at its bind address.\n\n" +
			"Every flag is a default: the config file and the environment override it.",
		Args: exit.NoArgs,
		RunE: run,
	}
	cmd.Flags().String("bind", config.DefaultBind, "bind address; loopback by default, an address of a private network for clients on other machines (the API has no authentication)")
	cmd.Flags().Int("port", config.DefaultPort, "listen port")
	cmd.Flags().String("host", "", "printer address, host or host:port (default: the only CC2 in ElegooSlicer's printer list)")
	cmd.Flags().String("printer-list", "", "path of ElegooSlicer's printer_list.json (default: ElegooSlicer's own)")
	cmd.Flags().String("log-level", "info", "debug, info, warn or error")
	cmd.Flags().Int("shutdown-timeout", 60, "shutdown timeout in seconds")
	cmd.Flags().String("db", "", "database: the path of a SQLite file, or a postgres:// DSN (default: replicator.db in the state directory)")
	return cmd
}

func run(cmd *cobra.Command, _ []string) error {
	// Resolve flags: koanf (file/env) takes precedence.
	flags := cmd.Flags()
	logLevel, _ := flags.GetString("log-level")

	// Initialise structured JSON logging.
	log, err := config.NewLogger(os.Stdout, config.FormatJSON, logLevel)
	if err != nil {
		return err
	}
	slog.SetDefault(log)

	// Get version from the root command.
	version := "dev"
	if root := cmd.Root(); root != nil {
		version = root.Version
	}

	spools, err := config.Spools()
	if err != nil {
		return err
	}
	lifetime, err := config.Lifetime()
	if err != nil {
		return err
	}
	statusMaxAge, err := config.StatusMaxAge()
	if err != nil {
		return err
	}
	artifacts, err := config.Artifacts()
	if err != nil {
		return err
	}
	actuation, err := config.Actuation()
	if err != nil {
		return err
	}
	oidc, err := config.OIDC()
	if err != nil {
		return err
	}
	sealingKey, err := config.SealingKey()
	if err != nil {
		return err
	}
	cad, err := config.CAD()
	if err != nil {
		return err
	}
	notify, err := config.Sharkfin()
	if err != nil {
		return err
	}
	notifiers, err := openNotifiers(notify, log)
	if err != nil {
		return err
	}
	dsn := config.String(flags, "db")
	if dsn == "" {
		dsn = config.DefaultDSN()
	}
	if !db.IsPostgres(dsn) && strings.Contains(dsn, config.StatePath()) {
		if err := config.InitStateDir(); err != nil {
			return err
		}
	}
	// With its state in PostgreSQL and its files there or in a bucket the daemon keeps
	// nothing on this host, so the editor is not downloaded to it either.
	editorDir := filepath.Join(config.StatePath(), "cad")
	if db.IsPostgres(dsn) && (artifacts.S3.Enabled() || artifacts.DB) {
		editorDir = ""
	}

	// Graceful shutdown on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return RunServer(ctx, ServerConfig{
		Bind:            config.String(flags, "bind"),
		Port:            config.Int(flags, "port"),
		ShutdownTimeout: time.Duration(config.Int(flags, "shutdown-timeout")) * time.Second,
		Version:         version,
		Host:            config.String(flags, "host"),
		PrinterHTTPPort: config.K.Int(config.KeyHTTPPort),
		AccessCode:      config.AccessCode(),
		SealingKey:      sealingKey,
		PrinterList:     config.String(flags, "printer-list"),
		PrinterID:       config.PrinterID(),
		StatePrinterID:  config.StatePrinterID,
		PrinterName:     config.PrinterName(),
		PrinterSerial:   config.PrinterSerial(),
		PrinterDriver:   config.PrinterKind(),
		PrinterCert:     config.PrinterCertSHA256(),
		FakePrinters:    config.FakePrinters(),
		StatusMaxAge:    statusMaxAge,
		OperatorToken:   config.OperatorToken(),
		StatusReaders:   config.StatusReaders(),
		DSN:             dsn,
		Spools:          spools,
		Lifetime:        lifetime,
		Artifacts:       artifacts,
		QueueClients:    config.QueueClients(),
		Clients:         config.Clients(),
		Actuation:       actuation,
		SpoolDir:        filepath.Join(config.StatePath(), "spool"),
		OIDC:            oidc,
		CAD:             cad,
		CADEditorDir:    editorDir,

		Notifier:            notifiers.events,
		MilestoneNotifier:   notifiers.milestones,
		MaintenanceNotifier: notifiers.maintenance,

		UI:     web.Files(),
		Logger: log,
	})
}

// ServerConfig holds configuration for RunServer.
type ServerConfig struct {
	Bind            string
	Port            int
	ShutdownTimeout time.Duration
	Version         string

	// Host is the printer address (host or host:port). Empty: the only
	// Centauri Carbon 2 in ElegooSlicer's printer list.
	Host string
	// PrinterHTTPPort is the port of the printer's HTTP service (downloads).
	// 0: the standard one.
	PrinterHTTPPort int
	// AccessCode is the printer's access code. Empty: the one in
	// ElegooSlicer's printer list. It is never logged.
	AccessCode config.Secret
	// SealingKey is the 32 bytes that access codes changed through the API are
	// encrypted with. Empty: none can be changed, and one that was is not used.
	SealingKey config.Secret
	// PrinterList is the path of ElegooSlicer's printer_list.json. Empty:
	// ElegooSlicer's own location.
	PrinterList string

	// PrinterID and PrinterName are what clients see the printer under. The
	// database keeps the ID from the first start on, and the daemon does not
	// start with another one. Empty: the ID in the database, and no name.
	PrinterID, PrinterName string
	// StatePrinterID gives the ID an earlier version kept in a file, "" if
	// none. It is asked only while the database has no ID and PrinterID is
	// empty. Without it, or where it gives "", a new one is made; an ID that is
	// not valid stops the start.
	StatePrinterID func() (string, error)
	// PrinterSerial is the printer's serial number. Empty: the one in
	// ElegooSlicer's printer list, else the one the printer's HTTP service
	// reports. It is never logged.
	PrinterSerial config.Secret
	// PrinterDriver is the kind of the printer: "elegoo_cc2", also where it is empty,
	// or "bambu_lan". PrinterCert is the SHA-256 of the certificate that a bambu_lan
	// printer was paired with: nothing with another one gets the access code. Only
	// whoever changes the configuration can replace it. That kind needs PrinterSerial,
	// too, and uses no printer list.
	PrinterDriver, PrinterCert string
	// FakePrinters are the IDs of simulated printers to serve beside it.
	FakePrinters []string
	// StatusMaxAge is how old a status may be and still be fresh. 0:
	// service.DefaultStatusMaxAge.
	StatusMaxAge time.Duration
	// OperatorToken and StatusReaders are callers, as are the clients of
	// Artifacts, QueueClients, Clients and OIDC. Without any, every request is the
	// operator's.
	OperatorToken config.Secret
	StatusReaders []config.StatusReader

	// Notifier, if set, delivers the notifications. MilestoneNotifier and
	// MaintenanceNotifier, if set too, deliver those of the lifetime milestones
	// and of the maintenance reminder in its place.
	Notifier                               domain.Notifier
	MilestoneNotifier, MaintenanceNotifier domain.Notifier

	// DSN is the database: the path of a SQLite file, or a PostgreSQL DSN.
	// Empty: an in-memory SQLite database, which a restart loses (tests).
	DSN string
	// Spools configures the spool tracking and the jam fallback's report. The
	// jam fallback itself never runs, also where it is enabled here.
	Spools config.SpoolSettings
	// Lifetime configures the lifetime counter's milestones.
	Lifetime config.LifetimeSettings

	// Artifacts configures the stored files. Without a directory and a bucket, and
	// where they are not in the database, there are none, and no routes for them (tests).
	Artifacts config.ArtifactSettings

	// QueueClients are the callers that may use the print queues, which there
	// are only beside the stored files.
	QueueClients []config.QueueClient
	// Clients are the callers with one token for the status, the stored files
	// and the print queues.
	Clients []config.Client
	// Actuation lets the print queue move the live printer. Without it the
	// daemon only reads from it. A daemon that has no printer of its own, neither by
	// Host nor in a printer list, only moves those of its bridges.
	Actuation bool
	// SpoolDir keeps a file on its way to the daemon's own printer. Empty: the
	// system's temporary directory. Nothing else is kept there.
	SpoolDir string

	// OIDC is the issuer whose signed tokens are accepted, and what its callers
	// may do. Only a person with such a token can do what only a person may.
	OIDC config.OIDCSettings

	// CAD is the live CAD designs. They need OIDC: everybody who uses them is known
	// to Sharkfin, too. CADEditorDir keeps the editor where it is downloaded. Empty: it
	// is not, and there is only the one of CAD.Bundle.
	CAD          config.CADSettings
	CADEditorDir string

	// UI is the files of the web UI. Nil: the daemon serves none, and says so
	// in GET /ui/health.
	UI fs.FS

	// Logger defaults to discard.
	Logger *slog.Logger

	// The rest is for tests.

	// Listener, if set, is served instead of listening on Bind:Port.
	Listener net.Listener
	// ReadTimeout and WriteTimeout override the server's (15 s each).
	ReadTimeout, WriteTimeout time.Duration
	// PrinterOptions adjusts the dial options (ports, timeouts).
	PrinterOptions func(*printer.Options)
	BambuOptions   func(*bambu.Config)
	// Watch overrides the reconnect backoff.
	Watch service.WatchConfig
	// Notify overrides the notifier's retry timing.
	Notify service.NotifyConfig
	// CADSweep overrides how often the live CAD designs are compared with Chat.
	CADSweep time.Duration
	// CADBindWithin overrides how old a live CAD design gets that is not bound, and
	// CADAgents, if set, is served instead of listening on CAD.MTLS.Bind.
	CADBindWithin time.Duration
	CADAgents     net.Listener
	// LifetimeSync and LifetimeEndDelays override when the lifetime counter
	// reads the history.
	LifetimeSync      time.Duration
	LifetimeEndDelays []time.Duration
	// FilamentInterval overrides how often it is found out where the filament of the
	// prints went that have ended.
	FilamentInterval time.Duration
}

// notifiers are the notifiers of a configuration, all nil without one.
type notifiers struct{ events, milestones, maintenance domain.Notifier }

// openNotifiers makes the Sharkfin notifier, and one more for each kind of
// notification with a channel of its own.
func openNotifiers(cfg config.SharkfinSettings, log *slog.Logger) (notifiers, error) {
	var out notifiers
	if !cfg.Enabled() {
		return out, nil
	}
	for _, c := range []struct {
		channel string
		into    *domain.Notifier
	}{
		{cfg.Channel, &out.events},
		{cfg.MilestoneChannel, &out.milestones},
		{cfg.MaintenanceChannel, &out.maintenance},
	} {
		if c.channel == "" {
			continue
		}
		n, err := sharkfin.New(sharkfin.Config{
			URL: cfg.URL, Channel: c.channel, Token: cfg.Token.Reveal(), ScopeURL: cfg.ScopeURL,
			CACert: cfg.CACert, ClientCert: cfg.ClientCert, ClientKey: cfg.ClientKey,
		})
		if err != nil {
			return notifiers{}, fmt.Errorf("the notifications (sharkfin.*): %w", err)
		}
		*c.into = n
	}
	if cfg.Token.Set() && cfg.Plaintext() {
		log.Warn("sharkfin.url is not https: the token crosses the network unencrypted")
	}
	return out, nil
}

// health is the daemon's health: every part must answer.
type health []domain.HealthChecker

func (h health) Ping(ctx context.Context) error {
	for _, c := range h {
		if err := c.Ping(ctx); err != nil {
			return err
		}
	}
	return nil
}

// readOnlyTimelapser is the printer for the timelapse export, without what
// has the printer build a video: that is a command, and is denied here.
type readOnlyTimelapser struct{ domain.PrinterReader }

func (readOnlyTimelapser) GenerateTimelapse(context.Context, string) (string, error) {
	return "", domain.ErrControlDenied
}

// driver is the kind of the daemon's own printer, 0 for a name that is none.
func (cfg *ServerConfig) driver() domain.PrinterDriver {
	switch cfg.PrinterDriver {
	case "", domain.DriverElegooCC2.String():
		return domain.DriverElegooCC2
	case domain.DriverBambuLAN.String():
		return domain.DriverBambuLAN
	}
	return 0
}

// bambuOptions is how to reach a bambu_lan printer, with an access code.
func (cfg *ServerConfig) bambuOptions(accessCode string, log *slog.Logger) bambu.Config {
	out := bambu.Config{
		Host: cfg.Host, PinnedSerial: cfg.PrinterSerial.Reveal(), PinnedCertSHA256: cfg.PrinterCert, AccessCode: accessCode,
		AllowControl: func() bool { return cfg.Actuation }, StatusRefresh: max(cmp.Or(cfg.StatusMaxAge, service.DefaultStatusMaxAge)/3, time.Second), Logger: log,
	}
	if cfg.BambuOptions != nil {
		cfg.BambuOptions(&out)
	}
	return out
}

// queueMover is what moves the daemon's own printer for its queue.
type queueMover interface {
	domain.QueueDriver
	SetLink(s domain.LinkState)
}

// resolvePrinter returns the ID of the daemon's own printer, which the
// database keeps (domain.PrinterIdentityStore). The IDs in cfg are checked
// first: what is stored here stays.
func resolvePrinter(ctx context.Context, store domain.PrinterIdentityStore, cfg ServerConfig, log *slog.Logger) (string, error) {
	taken := map[string]bool{}
	for _, id := range cfg.FakePrinters {
		if err := domain.CheckPrinterID(id); err != nil {
			return "", err
		}
		if taken[id] || id == cfg.PrinterID {
			return "", domain.Invalidf("printer ID %q is given twice", id)
		}
		taken[id] = true
	}
	p, err := store.ResolvePrimaryPrinter(ctx, domain.PrinterIdentityRequest{
		PrinterID: cfg.PrinterID, DisplayName: cfg.PrinterName, Driver: cfg.driver(),
		Candidate: func() (string, error) {
			if cfg.StatePrinterID == nil {
				return config.NewPrinterID(), nil
			}
			id, err := cfg.StatePrinterID()
			switch {
			case err != nil:
				return "", err
			case id == "":
				return config.NewPrinterID(), nil
			case taken[id]:
				return "", domain.Invalidf("printer ID %q is given twice", id)
			}
			if err := domain.CheckPrinterID(id); err != nil {
				return "", fmt.Errorf("the printer-id file an earlier version kept (correct it, or set printer.id): %w", err)
			}
			return id, nil
		},
	})
	if err != nil {
		return "", err
	}
	// The ID the database already had is known only now.
	if taken[p.ID] {
		return "", domain.Invalidf("printer ID %q is given twice: it is the daemon's own printer in the database", p.ID)
	}
	log.Info("printer identity", "printer_id", p.ID, "new", p.New, "adopted_records", p.Adopted)
	return p.ID, nil
}

// artifactStorage is where the files are. One that serves its links itself is an
// http.Handler, too.
type artifactStorage interface {
	domain.ArtifactStoragePort
	domain.ArtifactObjectReader
}

// artifactRecords is the database, as the stored files need it.
type artifactRecords interface {
	domain.ArtifactStore
	domain.ArtifactBlobStore
}

// openStorage opens the bucket, the database or the directory of the configuration, or
// returns nil where it has none.
func openStorage(ctx context.Context, cfg config.ArtifactSettings, store artifactRecords, log *slog.Logger) (artifactStorage, error) {
	// The daemon starts without the storage, too.
	clean := func(s interface{ Clean(context.Context) error }) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.Clean(ctx); err != nil {
			log.Warn("removing the uploads an earlier run left failed", "error", err)
		}
	}
	switch {
	case cfg.S3.Enabled():
		s, err := artifacts3.New(artifacts3.Config{
			Endpoint: cfg.S3.Endpoint, PublicEndpoint: cfg.S3.PublicEndpoint, Bucket: cfg.S3.Bucket, Region: cfg.S3.Region, Prefix: cfg.S3.Prefix,
			PathStyle: cfg.S3.PathStyle, AccessKeyID: cfg.S3.AccessKeyID.Reveal(), SecretAccessKey: cfg.S3.SecretAccessKey.Reveal(),
		})
		if err != nil {
			return nil, err
		}
		clean(s)
		return s, nil
	case cfg.DB:
		s, err := artifactdb.Open(ctx, artifactdb.Config{Blobs: store, Records: store, Path: httpapi.ObjectsPath, BaseURL: cfg.URL})
		if err != nil {
			return nil, err
		}
		clean(s)
		return s, nil
	case cfg.Dir != "":
		s, err := artifactfs.Open(artifactfs.Config{Dir: cfg.Dir, Records: store, Path: httpapi.ObjectsPath, BaseURL: cfg.URL})
		if err != nil {
			return nil, err // a nil *artifactfs.Storage beside it would not be nil
		}
		return s, nil
	}
	return nil, nil
}

// openArtifacts opens the storage of the files and cleans up after an earlier
// run. Without one in the configuration all it returns is nil.
func openArtifacts(ctx context.Context, cfg config.ArtifactSettings, store artifactRecords, access *service.AccessControl, log *slog.Logger) (*service.ArtifactService, artifactStorage, error) {
	storage, err := openStorage(ctx, cfg, store, log)
	if storage == nil || err != nil {
		return nil, nil, err
	}
	artifacts := service.NewArtifactService(service.ArtifactConfig{
		Store: store, Storage: storage, Auth: access, NewID: config.NewArtifactID, Logger: log,
		MaxBytes: cfg.MaxBytes, Limits: cfg.Limits, LinkTTL: cfg.LinkTTL,
	})
	if err := artifacts.Recover(ctx); err != nil {
		log.Warn("cleaning up the stored files failed, to be tried again", "error", err)
	}
	return artifacts, storage, nil
}

// openCredentials opens the access codes that were changed through the API.
func openCredentials(cfg ServerConfig, store domain.CredentialStore, access *service.AccessControl, printers *service.PrinterRegistry, log *slog.Logger) (*service.CredentialService, error) {
	out := service.CredentialConfig{Store: store, Auth: access, Printers: printers, Logger: log}
	if cfg.SealingKey.Set() {
		box, err := sealbox.New([]byte(cfg.SealingKey.Reveal()))
		if err != nil {
			return nil, err
		}
		out.Sealer = box // a nil *sealbox.Box in it would not be nil
	}
	return service.NewCredentialService(out), nil
}

// openQueue opens the print queues of all printers, and makes them safe after
// an earlier run. driver moves the daemon's own printer; nil, as it is unless
// actuation.enable is set: nothing here can start, control or stop a print, so
// the printer is never ready, and an emergency stop is answered with 503. The
// simulated printers never get one. The printers that users bridged are added with
// them.
func openQueue(ctx context.Context, cfg ServerConfig, primary string, driver domain.QueueDriver, store domain.Store, access *service.AccessControl, printers *service.PrinterRegistry, artifacts *service.ArtifactService, objects artifactStorage, log *slog.Logger) (*service.QueueService, *service.BridgeService, error) {
	queue := service.NewQueueService(service.QueueConfig{
		Store: store, Auth: access, Artifacts: artifacts, Records: store, Objects: objects,
		NewJobID: config.NewJobID, NewAttemptID: config.NewAttemptID, MaxAge: cfg.StatusMaxAge, Logger: log,
	})
	err := queue.Register(ctx, domain.PrinterInfo{ID: primary, DisplayName: cfg.PrinterName, Driver: cfg.driver()}, driver)
	for _, id := range cfg.FakePrinters {
		err = errors.Join(err, queue.Register(ctx, domain.PrinterInfo{ID: id, DisplayName: "Simulated printer", Driver: domain.DriverFake}, nil))
	}
	bridges := service.NewBridgeService(service.BridgeConfig{
		Store: store, Auth: access, Links: objects, Printers: printers, Queue: queue,
		NewSessionID: config.NewBridgeSessionID, NewCommandID: config.NewCommandID,
		AllowControl: cfg.Actuation, LinkTTL: cfg.Artifacts.LinkTTL, Logger: log,
	})
	if err == nil {
		err = bridges.Restore(ctx)
	}
	if err == nil {
		err = queue.Recover(ctx)
	}
	return queue, bridges, err
}

// addOIDC has the signed tokens of the configured issuer accepted, if there is
// one. It does not ask the issuer for anything yet, so the daemon starts without
// it.
func addOIDC(access *service.AccessControl, cfg config.OIDCSettings, log *slog.Logger) error {
	if !cfg.Enabled() {
		return nil
	}
	verifier, err := oidcauth.New(oidcauth.Config{Issuer: cfg.Issuer, JWKSURL: cfg.JWKSURL, Audience: cfg.Audience, Logger: log})
	if err != nil {
		return err
	}
	grants := make([]service.OIDCGrant, 0, len(cfg.Grants))
	for _, g := range cfg.Grants {
		grants = append(grants, service.OIDCGrant{Subject: g.Subject, Printers: g.Printers, Permissions: g.Permissions})
	}
	if err := access.AddOIDC(verifier, grants...); err != nil {
		return err
	}
	if cfg.Audience == "" {
		log.Warn("auth.oidc.audience is not set: a token the issuer made for any other service is accepted too")
	}
	if verifier.Plaintext() {
		log.Warn("the keys of auth.oidc.issuer are fetched without TLS: whoever can change them on the way can sign in as anybody")
	}
	return nil
}

// RunServer starts the daemon with the given configuration and blocks until
// the context is cancelled or a fatal error occurs. Exported so tests can
// call it with a cancellable context.
func RunServer(ctx context.Context, cfg ServerConfig) error {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	readers := make([]service.StatusReader, 0, len(cfg.StatusReaders))
	for _, r := range cfg.StatusReaders {
		readers = append(readers, service.StatusReader{Name: r.Name, Token: r.Token.Reveal(), Printers: r.Printers})
	}
	clients := make([]service.ArtifactClient, 0, len(cfg.Artifacts.Clients))
	for _, c := range cfg.Artifacts.Clients {
		clients = append(clients, service.ArtifactClient{Name: c.Name, Token: c.Token.Reveal(), Permissions: c.Permissions, Printers: c.Printers})
	}
	access, err := service.NewAccessControl(cfg.OperatorToken.Reveal(), readers, clients...)
	if err != nil {
		return fmt.Errorf("the tokens (operator.token, status.readers, artifact.clients): %w", err)
	}
	for _, c := range cfg.QueueClients {
		if err := access.AddQueueClients(service.QueueClient{Name: c.Name, Token: c.Token.Reveal(), Permissions: c.Permissions, Printers: c.Printers}); err != nil {
			return fmt.Errorf("the tokens (queue.clients): %w", err)
		}
	}
	for _, c := range cfg.Clients {
		if err := access.AddClients(service.Client{Name: c.Name, Token: c.Token.Reveal(), Permissions: c.Permissions, Printers: c.Printers}); err != nil {
			return fmt.Errorf("the tokens (auth.clients): %w", err)
		}
	}
	if err := addOIDC(access, cfg.OIDC, log); err != nil {
		return fmt.Errorf("the sign-in (auth.oidc.*): %w", err)
	}
	maxAge := cfg.StatusMaxAge
	if maxAge == 0 {
		maxAge = service.DefaultStatusMaxAge
	}
	printers := service.NewPrinterRegistry(access, maxAge)
	switch cfg.driver() {
	case 0:
		return fmt.Errorf("printer.driver: %q is not a kind of printer", cfg.PrinterDriver)
	case domain.DriverBambuLAN:
		if _, err := bambu.New(cfg.bambuOptions("", log)); err != nil {
			return fmt.Errorf("the printer (printer.serial, printer.cert.sha256): %w", err)
		}
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("host name: %w", err)
	}

	// The store: SQLite or PostgreSQL by the DSN. It is closed last, after
	// everything that writes to it has stopped.
	store, err := db.Open(cfg.DSN)
	if err != nil {
		return fmt.Errorf("open the database (db, REPLICATOR_DB): %w", err)
	}
	defer func() { _ = store.Close() }()

	// Which printer the records belong to, before anything reads or writes
	// them.
	primary, err := resolvePrinter(ctx, store, cfg, log)
	if err != nil {
		return fmt.Errorf("the printers (printer.id, fake.printers): %w", err)
	}

	// The stored files. They have nothing to do with the printer: the service
	// gets no port to it.
	artifacts, objects, err := openArtifacts(ctx, cfg.Artifacts, store, access, log)
	if err != nil {
		return fmt.Errorf("the stored files (artifact.backend, artifact.dir, artifact.url, artifact.s3.*): %w", err)
	}
	// The live CAD designs have nothing to do with the printer either.
	var cad *liveCAD
	var agents *cadAgents
	if cfg.CAD.Enabled() {
		if !cfg.OIDC.Enabled() {
			return errors.New("the live CAD designs (cad.*) need auth.oidc.issuer: the people who use them are known by a signed token")
		}
		if cfg.CAD.MTLS.Enabled() {
			if agents, err = listenCADAgents(ctx, cfg.CAD.MTLS, cfg.CADAgents, log); err != nil {
				return fmt.Errorf("the live CAD designs: %w", err)
			}
			defer func() { _ = agents.ln.Close() }()
		}
		if cad, err = openCAD(ctx, cfg.CAD, cfg.CADEditorDir, cfg.CADSweep, cfg.CADBindWithin, store, log); err != nil {
			return fmt.Errorf("the live CAD designs (cad.*): %w", err)
		}
		cadCtx, cadCancel := context.WithCancel(context.WithoutCancel(ctx))
		var running sync.WaitGroup
		running.Go(func() { cad.service.Run(cadCtx) })
		running.Go(func() { cad.editor.run(cadCtx) })
		// Before the store is closed, and after the requests have been answered.
		defer func() {
			cad.pages.CloseAll()
			cadCancel()
			running.Wait()
			cad.editor.close()
		}()
	}
	// The printer list ElegooSlicer keeps, if this host has one: a fallback
	// for the printer's address, access code and serial number. The daemon
	// itself never runs the slicer.
	list := elegooslicer.NewPrinterList(cfg.PrinterList)

	// The printer: one connection, shared by everything the daemon serves.
	// Which printer is worked out before every dial, so a printer added in
	// the slicer or an access code changed there is picked up.
	credentials, err := openCredentials(cfg, store, access, printers, log)
	if err != nil {
		return fmt.Errorf("the key of the saved access codes (credentials.sealing_key): %w", err)
	}
	// endpoint is the configured printer with an access code. The serial number of
	// c counts where none is configured.
	endpoint := func(ctx context.Context, c domain.PrinterCredential) (printer.Options, error) {
		ep, err := service.ResolvePrinter(ctx, list, service.PrinterSettings{
			Address: cfg.Host, AccessCode: c.AccessCode, SerialNumber: cfg.PrinterSerial.Reveal(),
		})
		if err != nil {
			return printer.Options{}, err
		}
		if ep.SerialNumber == "" {
			ep.SerialNumber = c.SerialNumber
		}
		opts := printer.OptionsFor(ep)
		opts.Logger = log
		opts.ClientID = printer.DaemonClientID(hostname)
		opts.HTTPPort = cfg.PrinterHTTPPort
		if cfg.PrinterOptions != nil {
			cfg.PrinterOptions(&opts)
		}
		return opts, nil
	}
	link := printer.NewLink(func(ctx context.Context) (printer.Options, error) {
		saved, err := credentials.Saved(ctx, primary)
		if errors.Is(err, domain.ErrNotFound) {
			return endpoint(ctx, domain.PrinterCredential{AccessCode: cfg.AccessCode.Reveal()})
		}
		if err != nil {
			return printer.Options{}, err // never the configured one in its place
		}
		opts, err := endpoint(ctx, saved)
		if err != nil {
			return printer.Options{}, err
		}
		// It may never have been tried (force), and the address may lead to another
		// device by now: it goes to nobody but the printer it is for.
		if opts.SerialNumber == "" {
			return printer.Options{}, domain.ErrEndpointUnverified
		}
		return printer.VerifyEndpoint(ctx, opts)
	}, 0)
	reload := make(chan struct{}, 1)
	direct := service.DirectPrinter{
		Prober: printer.Prober{Options: endpoint}, KnownSerial: link.KnownSerial,
		Reload: func() {
			select {
			case reload <- struct{}{}:
			default: // one that is still to come reads the new access code, too
			}
		},
	}

	// The print queues. Only they can get to move the printer, and only where
	// the configuration says so.
	var jobs *service.QueueService
	var bridges *service.BridgeService
	var mover queueMover

	// The other kind of printer. Nothing is connected to link then.
	feed := service.NewStatusFeed()
	var bambuPrinter *bambuprinter.Printer
	if cfg.driver() == domain.DriverBambuLAN {
		bambuPrinter = bambuprinter.New(func(ctx context.Context) (bambu.Config, error) {
			saved, err := credentials.Saved(ctx, primary)
			if errors.Is(err, domain.ErrNotFound) {
				return cfg.bambuOptions(cfg.AccessCode.Reveal(), log), nil
			}
			if err != nil {
				return bambu.Config{}, err // never the configured one in its place
			}
			return cfg.bambuOptions(saved.AccessCode, log), nil
		}, func(c domain.ControlAvailability) {
			c = domain.EffectiveControl(mover != nil, c)
			feed.SetControl(c)
			if mover != nil {
				jobs.SetControl(primary, c == domain.ControlAvailable)
			}
		})
		direct.Prober = bambuprinter.Prober{Options: func(_ context.Context, c domain.PrinterCredential) (bambu.Config, error) {
			return cfg.bambuOptions(c.AccessCode, log), nil
		}}
		direct.KnownSerial = cfg.PrinterSerial.Reveal
	}
	credentials.AddDirect(primary, direct)
	if artifacts != nil {
		var driver domain.QueueDriver // a nil *printer.QueueDriver in it would not be nil
		// Without a printer of its own the daemon has nothing to move, and no file to keep
		// on its way there: a bridge fetches the files itself.
		own := cfg.Host != "" || cfg.PrinterList != "" || bambuPrinter != nil || list.Exists()
		if cfg.Actuation && !own {
			log.Info("actuation.enable is set, and the daemon has no printer of its own: only bridged printers can be moved. After one is configured, start the daemon again")
		}
		if cfg.Actuation && own {
			spool := localfs.Spool{Dir: cfg.SpoolDir}
			if err := spool.Clean(); err != nil {
				log.Warn("removing the uploads an earlier run left failed", "error", err)
			}
			if bambuPrinter != nil {
				mover = bambuPrinter
			} else {
				mover = printer.NewQueueDriver(link, spool, log)
			}
			driver = mover
			log.Warn("actuation.enable is set: the print queue can move the printer", "printer_id", primary)
		}
		if jobs, bridges, err = openQueue(ctx, cfg, primary, driver, store, access, printers, artifacts, objects, log); err != nil {
			return fmt.Errorf("the print queues: %w", err)
		}
	}
	// What a CC2 accepts does not depend on a setting of its own. Of the other kind it
	// is not known yet.
	control := domain.ControlAvailable
	if bambuPrinter != nil {
		control = domain.ControlUnknown
		if mover != nil {
			jobs.SetControl(primary, false)
		}
	}
	feed.SetControl(domain.EffectiveControl(mover != nil, control))

	// Everything but the queue, the health check and the status stream gets the printer
	// as a reader: none of it can command the printer.
	var p domain.PrinterReader = link
	var connection domain.HealthChecker = link
	if bambuPrinter != nil {
		p, connection = bambuPrinter, bambuPrinter
	}

	// The notifier, where there is one. It has its own lifetime: it is
	// closed during shutdown, after the status stream has stopped. A kind of
	// notification with a notifier of its own has its own queue too, so one
	// channel that cannot be posted to does not hold up the others.
	var observers []service.StatusObserver
	var queues []*service.NotifyService
	queue := func(n domain.Notifier) *service.NotifyService {
		ncfg := cfg.Notify
		ncfg.Notifier, ncfg.Logger = n, log
		q := service.NewNotifyService(ctx, ncfg)
		queues = append(queues, q)
		return q
	}
	closeNotifiers := func() {
		var wg sync.WaitGroup
		for _, q := range queues {
			wg.Go(q.Close)
		}
		wg.Wait()
	}
	// Without a notifier announce stays nil: the services then record that a
	// milestone or a reminder was not notified.
	var announce, announceMilestone, announceMaintenance func(domain.Notification)
	if cfg.Notifier != nil {
		events := queue(cfg.Notifier)
		observers = append(observers, events)
		announce, announceMilestone, announceMaintenance = events.Send, events.Send, events.Send
		if cfg.MilestoneNotifier != nil {
			announceMilestone = queue(cfg.MilestoneNotifier).Send
		}
		if cfg.MaintenanceNotifier != nil {
			announceMaintenance = queue(cfg.MaintenanceNotifier).Send
		}
	}

	// The spool tracking follows the status stream on a worker of its own,
	// with a context of its own: shutdown stops it before the printer
	// connection goes.
	spools := service.NewSpoolService(service.SpoolConfig{
		Store: store, PrinterID: primary, Canvas: p, Files: p, Announce: announce, Logger: log,
		DefaultCapacityG: cfg.Spools.DefaultCapacityG, SlotCapacityG: cfg.Spools.SlotCapacityG,
	})
	// The jam fallback only reports: it is no observer of the status stream
	// and holds no port to the printer, so it can never load filament or
	// resume a print.
	jamFallback := service.NewJamFallbackReport(store, primary, spools, cfg.Spools.JamFallbackMarginPct, cfg.Spools.JamFallbackExceptions)
	if cfg.Spools.JamFallbackEnabled {
		log.Warn("jam.fallback.enable is ignored: the daemon is status-only and does not control the printer")
	}
	if err := jamFallback.Recover(ctx); err != nil {
		log.Warn("closing the jam fallback an earlier run left open failed", "error", err)
	}
	// The lifetime print time: a baseline read off the printer's screen plus
	// the jobs of the history that ended after it.
	lifetime := service.NewLifetimeService(service.LifetimeConfig{
		Store: store, PrinterID: primary, History: p, Announce: announceMilestone, Logger: log,
		Coverage: store, MilestoneStepH: cfg.Lifetime.MilestoneStepH,
		SyncInterval: cfg.LifetimeSync, EndDelays: cfg.LifetimeEndDelays,
	})
	// The maintenance reminder follows the lifetime counter's live figure.
	maintenance := service.NewMaintenanceService(service.MaintenanceConfig{
		Store: store, PrinterID: primary, Lifetime: lifetime, Announce: announceMaintenance, Logger: log,
	})
	lifetime.Follow(maintenance.Check)
	observers = append(observers, spools, lifetime)
	// What each printer has done. It reads the records only, and the stored files for
	// where the filament of a print went.
	statsCfg := service.StatsConfig{
		Store: store, Lifetime: store, Credentials: store, Auth: access, Printers: printers, Records: store,
		Objects: objects, Profiler: elegooslicer.FilamentProfiler{}, Interval: cfg.FilamentInterval, Logger: log,
	}
	stats := service.NewStatsService(statsCfg)
	if bambuPrinter == nil {
		// These follow a CC2 only. Of the other kind the queue's prints are known.
		stats.AddDirect(primary, service.DirectStats{Lifetime: lifetime, Maintenance: maintenance, Spools: spools})
	}
	printers.CountPrintTime(stats.PrintTime)
	spoolCtx, spoolCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer spoolCancel()
	spoolsDone := make(chan struct{})
	go func() {
		defer close(spoolsDone)
		var wg sync.WaitGroup
		wg.Go(func() { lifetime.Run(spoolCtx) })
		if artifacts != nil {
			wg.Go(func() { artifacts.Run(spoolCtx) })
			wg.Go(func() { jobs.Run(spoolCtx) })
			wg.Go(func() { stats.Run(spoolCtx) })
		}
		spools.Run(spoolCtx)
		wg.Wait()
	}()

	// The observers read a CC2's status, history and Canvas.
	if bambuPrinter == nil {
		feed.AddObservers(observers...)
	}

	// The printers by ID. Each is followed through its read-only status port.
	// A quiet printer is read again well before its status gets too old.
	refresh := max(maxAge/3, time.Second)
	var status domain.PrinterStatusPort = printer.NewStatusAdapter(link, refresh)
	if bambuPrinter != nil {
		status = bambuPrinter
	}
	addErr := printers.Add(domain.PrinterInfo{ID: primary, DisplayName: cfg.PrinterName, Driver: status.Driver(), Management: domain.ManagementDirect}, feed)
	follow := []service.WatchConfig{cfg.Watch}
	follow[0].Stream, follow[0].Observer, follow[0].OnStatus, follow[0].OnLink, follow[0].Logger = status, feed, feed.ObserveFrom, feed.SetLink, log
	follow[0].Reload = reload
	if mover != nil {
		follow[0].OnStatus = func(gen uint64, st *domain.Status) {
			feed.ObserveFrom(gen, st)
			jobs.ObserveFrom(primary, gen, st)
		}
		follow[0].OnLink = func(s domain.LinkState) {
			feed.SetLink(s)
			mover.SetLink(s)
			jobs.SetLink(primary, s)
		}
	}
	for _, id := range cfg.FakePrinters {
		sim, simFeed := fakeprinter.Simulated{Interval: refresh}, service.NewStatusFeed()
		addErr = errors.Join(addErr, printers.Add(domain.PrinterInfo{ID: id, DisplayName: "Simulated printer", Driver: sim.Driver()}, simFeed))
		follow = append(follow, service.WatchConfig{Stream: sim, Observer: simFeed, OnStatus: simFeed.ObserveFrom, OnLink: simFeed.SetLink, Logger: log})
	}
	if addErr != nil {
		spoolCancel()
		<-spoolsDone
		return fmt.Errorf("the printers (printer.id, fake.printers): %w", addErr)
	}

	// Create a separate context for the status stream. Shutdown cancels it
	// after the HTTP connections drain, so a call in flight still has its
	// printer connection.
	watchCtx, watchCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer watchCancel()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		var wg sync.WaitGroup
		for _, w := range follow {
			wg.Go(func() { service.NewWatcher(w).Run(watchCtx) })
		}
		wg.Wait()
	}()

	timelapses := service.NewTimelapseService(service.TimelapseConfig{Printer: readOnlyTimelapser{p}, Logger: log})

	// Build the HTTP mux.
	mux := http.NewServeMux()
	healthCheck := httpapi.HandleHealth(health{connection, store})
	mux.HandleFunc("GET /v1/health", healthCheck)
	ui := httpapi.NewUI(cfg.UI)
	var wsPaths []string
	if bridges != nil && cfg.OIDC.Enabled() { // nobody else can use it
		wsPaths = []string{httpapi.BridgePath}
	}
	mux.HandleFunc("GET /ui/health", httpapi.HandleManifest(cfg.Version, store, ui, wsPaths...))
	api := httpapi.Config{
		Version: cfg.Version, Printers: printers, PrinterID: primary, Feed: feed, Status: p, Canvas: p, Files: p, Notifier: cfg.Notifier != nil,
		Spools: spools, JamFallback: jamFallback, Timelapses: timelapses, Lifetime: lifetime, Maintenance: maintenance,
		Credentials: credentials, Stats: stats,
		Versions: service.NewDaemonVersionService(service.DaemonVersionsConfig{
			Build: config.Build(cfg.Version), Link: feed, Printer: p,
		}),
	}
	if artifacts != nil {
		api.Artifacts, api.Queue, api.Bridge = artifacts, jobs, bridges
	}
	if cad != nil {
		api.CAD = cad.service
	}
	httpapi.Register(mux, api)
	// A timelapse download streams and can take minutes: no deadlines.
	mux.Handle("GET /v1/timelapses/{task_id}/video", httpapi.Unbounded(httpapi.HandleTimelapseVideo(timelapses)))

	// Apply middleware stack. Without tokens the API has no authentication: a
	// loopback listener only answers requests that were meant for loopback,
	// and a wider one is for a private network whose hosts are all trusted.
	handler := httpapi.WithAccess(access, mux)
	if files, ok := objects.(http.Handler); ok {
		handler = httpapi.WithObjects(files, handler)
	}
	// The UI's own files are open, and come before the check of the caller.
	handler = ui.Serve(handler)
	if httpapi.IsLoopbackBind(cfg.Bind) {
		handler = httpapi.WithLoopbackGuard(handler)
	} else if !access.TokensRequired() {
		log.Warn("listening beyond loopback: the API has no authentication, so every host that can reach this address can read the printer's status and change the daemon's records; keep it on a private network", "bind", cfg.Bind)
	}
	handler = httpapi.WithMiddleware(handler)

	ln := cfg.Listener
	if ln == nil {
		addr := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
		if ln, err = (&net.ListenConfig{}).Listen(ctx, "tcp", addr); err != nil {
			spoolCancel()
			<-spoolsDone
			watchCancel()
			<-watchDone
			closeNotifiers()
			return fmt.Errorf("listen on %s: %w", addr, err)
		}
	}
	readTimeout, writeTimeout := cfg.ReadTimeout, cfg.WriteTimeout
	if readTimeout == 0 {
		readTimeout = 15 * time.Second
	}
	if writeTimeout == 0 {
		writeTimeout = 15 * time.Second
	}
	srv := &http.Server{
		Handler:           handler,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		log.Info("server starting", "addr", ln.Addr().String(), "version", cfg.Version,
			"printer", cfg.Host, "notifier", cfg.Notifier != nil,
			"db", config.RedactedDSN(cfg.DSN), "lifetime_milestone_step_h", cfg.Lifetime.MilestoneStepH)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	if agents != nil {
		go func() {
			log.Info("serving the live CAD designs to agents with a client certificate", "addr", agents.ln.Addr().String())
			h := httpapi.CADAgentHandler(cad.service, cfg.Version, cfg.CAD.MTLS.AgentSuffix, healthCheck)
			if err := agents.serve(h, readTimeout, writeTimeout); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("the listener for agents: %w", err)
			}
		}()
	}

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutdown signal received")
	case err := <-errCh:
		serveErr = fmt.Errorf("server error: %w", err)
	}

	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout == 0 {
		shutdownTimeout = 60 * time.Second
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer shutdownCancel()

	// 1. Drain HTTP connections -- reject new requests, let in-flight
	//    handlers finish. The status long polls are released at once, and the
	//    bridges are told to come back later.
	feed.Close()
	if bridges != nil {
		bridges.Close()
	}
	if cad != nil {
		cad.pages.CloseAll() // a step that is running ends
	}
	if agents != nil {
		if err := agents.srv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown of the listener for agents", "error", err)
		}
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("http shutdown", "error", err)
	}

	// 2. Stop the spool tracking and the lifetime counter.
	spoolCancel()
	select {
	case <-spoolsDone:
	case <-shutdownCtx.Done():
		log.Warn("shutdown timeout waiting for the spool tracking")
	}

	// 3. Cancel the status stream -- the watcher stops and the printer
	//    connection is closed.
	watchCancel()
	select {
	case <-watchDone:
		log.Info("printer connection closed")
	case <-shutdownCtx.Done():
		log.Warn("shutdown timeout waiting for the printer connection")
	}

	// 4. Stop the notifier -- no status reaches it any more; it flushes
	//    what is queued, for up to 5 s. The store is closed after it, by
	//    the defer.
	if cfg.Notifier != nil {
		closeNotifiers()
		log.Info("notifier stopped")
	}
	log.Info("daemon stopped")
	return serveErr
}
