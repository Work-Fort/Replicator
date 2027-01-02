// Package config holds the XDG paths and loads the configuration with
// koanf: the YAML config file, then the secrets file, then the environment.
// Later sources win. A command-line flag supplies a value only when none of
// them sets its key (see String, Int).
//
// Nothing about a printer is built in: no printer
// address, no access code. Each comes from the config file, the
// environment or ElegooSlicer's own files.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/pflag"
)

const serviceName = "replicator"

// Keys of the configuration. A key is its YAML path; its environment
// variable is REPLICATOR_ plus the key in capitals with "_" for "." (REPLICATOR_HOST,
// REPLICATOR_ACCESS_CODE, REPLICATOR_LOG_LEVEL), and its flag, where a command has one,
// is the key with "-" for "." (--log-level). A "_" in a key stays one
// (REPLICATOR_SHARKFIN_SCOPE_URL is sharkfin.scope_url; see underscoreKeys).
const (
	// KeyHost is the printer address: a host name or IP, optionally with
	// the port of its MQTT broker ("printer.example:1883"). Empty: the only
	// Centauri Carbon 2 in ElegooSlicer's printer list.
	KeyHost = "host"
	// KeyHTTPPort is the port of the printer's HTTP service (uploads, the
	// serial number). Unset: the standard one, 80.
	KeyHTTPPort = "http.port"
	// KeyAccessCode is the printer's access code, a secret. Empty: the one
	// in ElegooSlicer's printer list.
	KeyAccessCode = "access.code"
	// KeySealingKey is the key that access codes changed through the API are
	// encrypted with in the database: 32 random bytes in base64 or hex. A secret.
	// Empty: none can be changed.
	KeySealingKey = "credentials.sealing_key"
	// KeyPrinterList is the path of ElegooSlicer's printer_list.json.
	KeyPrinterList = "printer.list"
	// KeySlicer is the ElegooSlicer executable.
	KeySlicer = "slicer"
	// KeyLogLevel is debug, info, warn or error.
	KeyLogLevel = "log.level"
	// KeyBind and KeyPort are where the daemon listens.
	KeyBind = "bind"
	KeyPort = "port"
	// KeyShutdownTimeout bounds the daemon's graceful shutdown, in seconds.
	KeyShutdownTimeout = "shutdown.timeout"
	// KeyURL is the base URL of the daemon, for the commands that talk to
	// it (wait, status, ...).
	KeyURL = "url"
	// KeySecretsFile overrides SecretsPath.
	KeySecretsFile = "secrets.file"
	// KeyDB is the DSN of the daemon's database: the path of a SQLite file,
	// or a PostgreSQL connection string ("postgres://..."). Empty: a SQLite
	// file in the state directory (DefaultDSN). A PostgreSQL DSN may hold a
	// password, so a file that sets one must be its owner's only.
	KeyDB = "db"
	// KeySpoolCapacityDefault is the capacity, in grams, of a spool nobody
	// said anything else about; KeySpoolCapacity + ".<N>" is that of the
	// spools in slot N (1-based).
	KeySpoolCapacityDefault = "spool.capacity.default"
	KeySpoolCapacity        = "spool.capacity"
	// KeyJamFallbackEnable asks for the jam fallback. The status-only daemon
	// never runs it: set, it is ignored with a warning in the log.
	KeyJamFallbackEnable = "jam.fallback.enable"
	// KeyJamFallbackMargin is how close to its capacity a spool's tally must
	// be for the fallback, in percent of the capacity.
	KeyJamFallbackMargin = "jam.fallback.margin"
	// KeyJamFallbackExceptions lists the exception codes whose pause sets
	// the fallback off, separated by commas.
	KeyJamFallbackExceptions = "jam.fallback.exceptions"
	// KeyLifetimeMilestoneStep is the hours between the lifetime counter's
	// milestones (a notification each time the total passes a multiple of
	// it); 0 turns them off.
	KeyLifetimeMilestoneStep = "lifetime.milestone.step"
	// KeyPrinterID and KeyPrinterName are the ID (prt_...) and the name
	// clients see the printer under. The daemon
	// keeps the ID in its database from the first start on; without one it
	// takes that of StatePrinterID, or makes one.
	KeyPrinterID   = "printer.id"
	KeyPrinterName = "printer.name"
	// KeyPrinterSerial is the printer's serial number, which its MQTT topics
	// need. Empty: the one in ElegooSlicer's printer list, else the daemon
	// asks the printer's HTTP service for it.
	KeyPrinterSerial = "printer.serial"
	// KeyPrinterDriver is the kind of the printer (default "elegoo_cc2"), and
	// KeyPrinterCert the SHA-256 of the certificate that a bambu_lan printer was
	// paired with.
	KeyPrinterDriver = "printer.driver"
	KeyPrinterCert   = "printer.cert.sha256"
	// KeyStatusMaxAge is how old a status may be, in seconds, and still count
	// as fresh.
	KeyStatusMaxAge = "status.max.age"
	// KeyFakePrinters lists the IDs of simulated printers to serve beside the
	// real one, for tests.
	KeyFakePrinters = "fake.printers"
	// KeyOperatorToken is the token of the operator, who may use the whole
	// API. KeyStatusReaders + ".<name>.token" and ".printers" are the token of
	// a caller that may only read the status of the printers listed. Once
	// one of them is set, every request needs a token. Secrets.
	KeyOperatorToken = "operator.token"
	KeyStatusReaders = "status.readers"
	// KeyArtifactClients + ".<name>.token", ".permissions" and ".printers"
	// are the token of a caller that may only use the stored files, what it may
	// do, and with the files of which printers ("unassigned": those of none).
	// Its tokens count as the ones above. Secrets.
	KeyArtifactClients = "artifact.clients"
	// KeyQueueClients + ".<name>.token", ".permissions" and ".printers" are the
	// token of a caller that may only use the print queues, what it may do, and
	// at which printers. No token does what only a person may do. Its tokens
	// count as the ones above. Secrets.
	KeyQueueClients = "queue.clients"
	// KeyClients + ".<name>.token", ".permissions" and ".printers" are the token
	// of a caller that may use any of the status, the stored files and the print
	// queues: what it may do, and at which printers ("unassigned": the files of
	// none). No token does what only a person may do. Its tokens count as the
	// ones above. Secrets.
	KeyClients = "auth.clients"
	// KeyActuationEnable lets the print queue move the live printer: upload and
	// start what a person confirmed, pause, resume, cancel and stop. Unset or
	// false: the daemon only reads from it.
	KeyActuationEnable = "actuation.enable"
	// KeyOIDCIssuer is the issuer whose signed tokens (JWTs) are accepted: the
	// exact "iss". It is what lets people in. Empty: none are.
	KeyOIDCIssuer = "auth.oidc.issuer"
	// KeyOIDCJWKSURL is where the issuer's keys are. Empty: its discovery
	// document says.
	KeyOIDCJWKSURL = "auth.oidc.jwks_url"
	// KeyOIDCAudience is the "aud" a token must have. Empty: any.
	KeyOIDCAudience = "auth.oidc.audience"
	// KeyOIDCGrants is a list of what the callers of the issuer may do, each with
	// "subject", "printers" and "permissions". In the environment it is JSON.
	KeyOIDCGrants = "auth.oidc.grants"
	// KeyArtifactBackend is where the stored files are: BackendFS, BackendS3 or
	// BackendDB. Empty: in the bucket if there is one, else in the directory.
	KeyArtifactBackend = "artifact.backend"
	// KeyArtifactDir is the directory of the stored files. Empty: "artifacts"
	// in the state directory. It is used with BackendFS only.
	KeyArtifactDir = "artifact.dir"
	// KeyArtifactURL is the address clients reach the daemon's listener at,
	// for the download links. Empty: the host of the request.
	KeyArtifactURL = "artifact.url"
	// KeyArtifactLinkTTL is how long a download link works, in seconds.
	KeyArtifactLinkTTL = "artifact.link.ttl"
	// KeyArtifactMaxSize is the largest file that is stored, in MiB; 0: any. Empty:
	// DefaultArtifactMaxMiB, or DefaultArtifactDBMaxMiB with BackendDB.
	KeyArtifactMaxSize = "artifact.max.size"
	// The limits of the bulky files, each 0 for none: how many days one is
	// kept, and how many MiB all of the kind may take up.
	KeyTimelapseMaxAge  = "artifact.timelapse.max.age"
	KeyTimelapseMaxSize = "artifact.timelapse.max.size"
	KeySnapshotMaxAge   = "artifact.snapshot.max.age"
	KeySnapshotMaxSize  = "artifact.snapshot.max.size"
	// KeyArtifactS3Bucket is the bucket of an S3-compatible storage that the stored
	// files are kept in. The storage is at
	// KeyArtifactS3Endpoint, and in the download links at KeyArtifactS3PublicEndpoint
	// (empty: the same). KeyArtifactS3Prefix is what the objects' names begin with, and
	// with KeyArtifactS3PathStyle the bucket is in the path of an address and not in
	// its host name.
	KeyArtifactS3Bucket         = "artifact.s3.bucket"
	KeyArtifactS3Endpoint       = "artifact.s3.endpoint"
	KeyArtifactS3PublicEndpoint = "artifact.s3.public_endpoint"
	KeyArtifactS3Region         = "artifact.s3.region"
	KeyArtifactS3Prefix         = "artifact.s3.prefix"
	KeyArtifactS3PathStyle      = "artifact.s3.path_style"
	// KeyArtifactS3AccessKeyID and KeyArtifactS3SecretAccessKey are the keys of the
	// storage. Secrets.
	KeyArtifactS3AccessKeyID     = "artifact.s3.access_key_id"
	KeyArtifactS3SecretAccessKey = "artifact.s3.secret_access_key"
	// KeySharkfinURL is the base URL of the Sharkfin server the notifications
	// go to, and KeySharkfinChannel the channel. Neither set: none are sent.
	KeySharkfinURL     = "sharkfin.url"
	KeySharkfinChannel = "sharkfin.channel"
	// KeySharkfinToken is the token sent to Sharkfin. A secret.
	KeySharkfinToken = "sharkfin.token"
	// KeySharkfinCACert, KeySharkfinClientCert and KeySharkfinClientKey are the
	// paths of PEM files: an authority to trust beside the system's, and the
	// certificate the daemon identifies itself with.
	KeySharkfinCACert     = "sharkfin.ca_cert"
	KeySharkfinClientCert = "sharkfin.client_cert"
	KeySharkfinClientKey  = "sharkfin.client_key"
	// KeySharkfinScopeURL is the address of the web UI, the link at the end of
	// a notification. Empty: no link.
	KeySharkfinScopeURL = "sharkfin.scope_url"
	// KeyLifetimeMilestoneChannel and KeyMaintenanceChannel are the channels
	// of the milestones and the maintenance reminders. Empty:
	// KeySharkfinChannel.
	KeyLifetimeMilestoneChannel = "lifetime.milestone.channel"
	KeyMaintenanceChannel       = "maintenance.channel"
	// KeyCADPylonURL is the base URL of Pylon, which shows the live CAD designs.
	// Empty: there are none. KeyCADPylonSource is the endpoint source that Pylon has
	// for the client certificate, and KeyCADPylonProject the previews' project.
	KeyCADPylonURL     = "cad.pylon.url"
	KeyCADPylonSource  = "cad.pylon.source"
	KeyCADPylonProject = "cad.pylon.project"
	// KeyCADSharkfinURL is the base URL of Sharkfin. Empty: KeySharkfinURL.
	KeyCADSharkfinURL = "cad.sharkfin.url"
	// KeyCADSharkfinMTLSURL is the base URL of Sharkfin's listener for client
	// certificates, where the daemon asks its own questions. Empty: that of
	// KeyCADSharkfinURL.
	KeyCADSharkfinMTLSURL = "cad.sharkfin.mtls_url"
	// KeyCADMTLSBind is the address and port of the listener for agents with a client
	// certificate. Empty: there is none. Its own certificate is KeyCADMTLSCert with
	// KeyCADMTLSKey, and the agents' are of KeyCADMTLSCACert (empty: KeyCADCACert) and
	// name the agent before KeyCADMTLSAgentSuffix.
	KeyCADMTLSBind        = "cad.mtls.bind"
	KeyCADMTLSCACert      = "cad.mtls.ca_cert"
	KeyCADMTLSCert        = "cad.mtls.cert"
	KeyCADMTLSKey         = "cad.mtls.key"
	KeyCADMTLSAgentSuffix = "cad.mtls.agent_suffix"
	// KeyCADPreviewBind and KeyCADPreviewPorts are where the designs' listeners are
	// bound, and KeyCADPreviewHost is where Pylon reaches them.
	KeyCADPreviewBind  = "cad.preview.bind"
	KeyCADPreviewHost  = "cad.preview.host"
	KeyCADPreviewPorts = "cad.preview.ports"
	// KeyCADBundle is the path of the editor's release archive. Empty: it is
	// downloaded to the state directory, unless the daemon keeps nothing on this host
	// (PostgreSQL, and BackendS3 or BackendDB): then there is no editor.
	KeyCADBundle = "cad.bundle"
	// The PEM files for Pylon and Sharkfin. Empty: those of sharkfin.*.
	KeyCADCACert     = "cad.ca_cert"
	KeyCADClientCert = "cad.client_cert"
	KeyCADClientKey  = "cad.client_key"
	// KeyToken is the token the client commands send. A secret.
	KeyToken = "token"
)

// DefaultLifetimeMilestoneStep is the hours between milestones when none is
// configured.
const DefaultLifetimeMilestoneStep = 50

// Defaults of the spool tracking.
const (
	// DefaultJamFallbackMargin is in percent of a spool's capacity. The
	// tally is an estimate (the slicer's weight for the file times the
	// printer's whole-percent progress, on a spool whose net weight is
	// nominal), good to about 5 % of a spool over its life; twice that keeps
	// a spool that really is at its end inside the margin, while an
	// extrusion failure in the first nine tenths of a spool is left alone.
	DefaultJamFallbackMargin = 10.0
	// DefaultJamFallbackException is "Toolhead extrusion failed", what the
	// printer raises when the end of a spool will not feed.
	DefaultJamFallbackException = 1263
	// MaxSlots is how many slots a Canvas has.
	MaxSlots = 4
)

// Defaults of the daemon's listener. Loopback: anything wider is opt-in.
const (
	DefaultBind = "127.0.0.1"
	DefaultPort = 3266
)

// secretKeys are the keys that hold a secret. A file that sets one must not
// be readable by anyone but its owner.
var secretKeys = []string{KeyAccessCode, KeySealingKey, KeyOperatorToken, KeyStatusReaders, KeyArtifactClients, KeyArtifactS3AccessKeyID, KeyArtifactS3SecretAccessKey, KeyQueueClients, KeyClients, KeySharkfinToken, KeyToken}

// legacyEnv maps the environment variables that do not carry the REPLICATOR_ prefix
// to their keys. They keep working beside the prefixed ones (REPLICATOR_SLICER),
// which win. The SHARKFIN_* ones are those of the sharkfin command, which a
// host with client certificates already sets.
var legacyEnv = map[string]string{
	"ELEGOO_SLICER":        KeySlicer,
	"SHARKFIN_CA_CERT":     KeySharkfinCACert,
	"SHARKFIN_CLIENT_CERT": KeySharkfinClientCert,
	"SHARKFIN_CLIENT_KEY":  KeySharkfinClientKey,
}

// underscoreKeys are the keys with a "_" of their own, which the name of an
// environment variable does not tell from a ".".
var underscoreKeys = []string{KeySharkfinCACert, KeySharkfinClientCert, KeySharkfinClientKey, KeySharkfinScopeURL, KeyOIDCJWKSURL, KeySealingKey, KeyCADCACert, KeyCADClientCert, KeyCADClientKey,
	KeyCADSharkfinMTLSURL, KeyCADMTLSCACert, KeyCADMTLSAgentSuffix,
	KeyArtifactS3PublicEndpoint, KeyArtifactS3PathStyle, KeyArtifactS3AccessKeyID, KeyArtifactS3SecretAccessKey}

// envKey is the key of a REPLICATOR_* variable, given without the prefix.
func envKey(name string) string {
	key := strings.ReplaceAll(strings.ToLower(name), "_", ".")
	for _, k := range underscoreKeys {
		if key == strings.ReplaceAll(k, "_", ".") {
			return k
		}
	}
	return key
}

const envPrefix = "REPLICATOR_"

// K is the global koanf instance. It is loaded once during startup (in
// PersistentPreRunE) and read afterwards. It is not safe for concurrent
// Load calls, but concurrent Get calls after a single Load are safe.
var K = koanf.New(".")

// Load reads the configuration: the YAML config file, the secrets file and
// the environment, each overriding the one before. A missing file is not an
// error; a file that cannot be parsed is, and so is a file that holds a
// secret and is readable by others.
func Load() error {
	// Reset for testability: Load may be called again without keeping
	// state from the call before.
	K = koanf.New(".")

	if err := loadFile(ConfigPath(), false); err != nil {
		return err
	}
	if err := loadFile(SecretsPath(), true); err != nil {
		return err
	}

	// The unprefixed variables first, then REPLICATOR_*: strip the prefix,
	// lowercase, replace _ with . (envKey).
	if err := K.Load(env.Provider(".", env.Opt{TransformFunc: func(name, value string) (string, any) {
		return legacyEnv[name], value
	}}), nil); err != nil {
		return fmt.Errorf("load env config: %w", err)
	}
	if err := K.Load(env.Provider(".", env.Opt{Prefix: envPrefix, TransformFunc: func(name, value string) (string, any) {
		return envKey(strings.TrimPrefix(name, envPrefix)), value
	}}), nil); err != nil {
		return fmt.Errorf("load env config: %w", err)
	}
	return nil
}

// loadFile merges one YAML file into K. A file that sets a secret key (and
// the secrets file whatever it holds) must be accessible to its owner only.
func loadFile(path string, secret bool) error {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	k := koanf.New(".")
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	if !secret {
		for _, key := range secretKeys {
			secret = secret || k.Exists(key)
		}
		// A PostgreSQL DSN carries the database's password.
		secret = secret || strings.HasPrefix(k.String(KeyDB), "postgres")
	}
	if secret && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("config file %s holds a secret but its mode is %#o: make it readable by its owner only (chmod 600)", path, fi.Mode().Perm())
	}
	return K.Merge(k)
}

// configHome is $XDG_CONFIG_HOME/replicator.
func configHome() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, serviceName)
}

// ConfigPath returns the path to the YAML config file:
// $XDG_CONFIG_HOME/replicator/config.yaml
func ConfigPath() string { return filepath.Join(configHome(), "config.yaml") }

// SecretsPath returns the path to the YAML file that holds the secrets (the
// access code): REPLICATOR_SECRETS_FILE, else secrets.file in the
// config file, else $XDG_CONFIG_HOME/replicator/secrets.yaml. The file must be
// readable by its owner only.
func SecretsPath() string {
	if p := os.Getenv(envPrefix + "SECRETS_FILE"); p != "" {
		return p
	}
	if p := K.String(KeySecretsFile); p != "" {
		return p
	}
	return filepath.Join(configHome(), "secrets.yaml")
}

// StatePath returns the XDG state directory for runtime data (the database,
// uploads on their way, logs):
// $XDG_STATE_HOME/replicator/
func StatePath() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, serviceName)
}

// DefaultDSN is where the daemon's database is when none is configured: a
// SQLite file in the state directory, $XDG_STATE_HOME/replicator/replicator.db.
func DefaultDSN() string { return filepath.Join(StatePath(), serviceName+".db") }

// RedactedDSN is a DSN for the log: a PostgreSQL one without its password.
func RedactedDSN(dsn string) string {
	if !strings.HasPrefix(dsn, "postgres") {
		return dsn
	}
	return RedactedURL(dsn)
}

// SpoolSettings is the spool tracking's configuration.
type SpoolSettings struct {
	// DefaultCapacityG is the capacity of a spool in grams, where its slot
	// has none of its own.
	DefaultCapacityG float64
	// SlotCapacityG is the capacity per slot, by 0-based tray ID.
	SlotCapacityG map[int]float64
	// JamFallbackEnabled asks for the jam fallback (see KeyJamFallbackEnable).
	JamFallbackEnabled bool
	// JamFallbackMarginPct is in percent of the capacity.
	JamFallbackMarginPct float64
	// JamFallbackExceptions are the exception codes that set the fallback off.
	JamFallbackExceptions []int
}

// Spools reads the spool tracking's configuration, with its defaults. It
// fails on a value that makes no sense, naming the key.
func Spools() (SpoolSettings, error) {
	out := SpoolSettings{
		DefaultCapacityG: 1000, SlotCapacityG: map[int]float64{},
		JamFallbackMarginPct: DefaultJamFallbackMargin, JamFallbackExceptions: []int{DefaultJamFallbackException},
	}
	grams := func(key string, into *float64) error {
		if !K.Exists(key) {
			return nil
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(K.String(key)), 64)
		if err != nil || v <= 0 {
			return fmt.Errorf("%s: %q is not a weight in grams above 0", key, K.String(key))
		}
		*into = v
		return nil
	}
	if err := grams(KeySpoolCapacityDefault, &out.DefaultCapacityG); err != nil {
		return out, err
	}
	for n := 1; n <= MaxSlots; n++ {
		var g float64
		if err := grams(KeySpoolCapacity+"."+strconv.Itoa(n), &g); err != nil {
			return out, err
		}
		if g > 0 {
			out.SlotCapacityG[n-1] = g
		}
	}
	if K.Exists(KeyJamFallbackEnable) {
		v, err := strconv.ParseBool(strings.TrimSpace(K.String(KeyJamFallbackEnable)))
		if err != nil {
			return out, fmt.Errorf("%s: %q is not true or false", KeyJamFallbackEnable, K.String(KeyJamFallbackEnable))
		}
		out.JamFallbackEnabled = v
	}
	if K.Exists(KeyJamFallbackMargin) {
		v, err := strconv.ParseFloat(strings.TrimSpace(K.String(KeyJamFallbackMargin)), 64)
		if err != nil || v < 0 || v > 100 {
			return out, fmt.Errorf("%s: %q is not a percentage from 0 to 100", KeyJamFallbackMargin, K.String(KeyJamFallbackMargin))
		}
		out.JamFallbackMarginPct = v
	}
	if K.Exists(KeyJamFallbackExceptions) {
		// A YAML list of numbers, or "1263,1264" from the environment.
		out.JamFallbackExceptions = K.Ints(KeyJamFallbackExceptions)
		if len(out.JamFallbackExceptions) == 0 {
			for _, p := range strings.Split(K.String(KeyJamFallbackExceptions), ",") {
				if p = strings.TrimSpace(p); p == "" {
					continue
				}
				code, err := strconv.Atoi(p)
				if err != nil {
					return out, fmt.Errorf("%s: %q is not an exception code", KeyJamFallbackExceptions, p)
				}
				out.JamFallbackExceptions = append(out.JamFallbackExceptions, code)
			}
		}
		for _, code := range out.JamFallbackExceptions {
			if code <= 0 {
				return out, fmt.Errorf("%s: %d is not an exception code", KeyJamFallbackExceptions, code)
			}
		}
	}
	return out, nil
}

// LifetimeSettings is the lifetime counter's configuration.
type LifetimeSettings struct {
	// MilestoneStepH is the hours between milestones; 0: none.
	MilestoneStepH int
}

// Lifetime reads the lifetime counter's configuration, with its defaults.
// It fails on a value that makes no sense, naming the key.
func Lifetime() (LifetimeSettings, error) {
	out := LifetimeSettings{MilestoneStepH: DefaultLifetimeMilestoneStep}
	if K.Exists(KeyLifetimeMilestoneStep) {
		v, err := strconv.Atoi(strings.TrimSpace(K.String(KeyLifetimeMilestoneStep)))
		if err != nil || v < 0 {
			return out, fmt.Errorf("%s: %q is not a whole number of hours (0 turns the milestones off)", KeyLifetimeMilestoneStep, K.String(KeyLifetimeMilestoneStep))
		}
		out.MilestoneStepH = v
	}
	return out, nil
}

// InitStateDir creates the XDG state directory, the owner's only, if it does not exist.
// Only what keeps a file there calls it: a daemon whose state is all elsewhere runs
// where nothing can be written.
func InitStateDir() error {
	if err := os.MkdirAll(StatePath(), 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", StatePath(), err)
	}
	return nil
}

// flagKey is the key a flag stands for: "shutdown-timeout" is
// "shutdown.timeout".
func flagKey(name string) string { return strings.ReplaceAll(name, "-", ".") }

// String reads the key a flag stands for from koanf (file, environment) if
// it is set there, otherwise from the flag.
func String(flags *pflag.FlagSet, name string) string {
	if key := flagKey(name); K.Exists(key) {
		return K.String(key)
	}
	v, _ := flags.GetString(name)
	return v
}

// Int reads the key a flag stands for from koanf if it is set there,
// otherwise from the flag.
func Int(flags *pflag.FlagSet, name string) int {
	if key := flagKey(name); K.Exists(key) {
		return K.Int(key)
	}
	v, _ := flags.GetInt(name)
	return v
}

// Secret is a value that must not be shown: the access code.
// Printing, logging or marshaling it gives a placeholder; Reveal
// gives the value to the one place that sends it.
type Secret struct{ value string }

const redacted = "[redacted]"

// NewSecret wraps a secret value.
func NewSecret(v string) Secret { return Secret{value: v} }

// Reveal returns the secret itself.
func (s Secret) Reveal() string { return s.value }

// Set reports whether there is a value.
func (s Secret) Set() bool { return s.value != "" }

func (s Secret) String() string {
	if s.value == "" {
		return ""
	}
	return redacted
}

// GoString keeps %#v from printing the secret too.
func (s Secret) GoString() string { return "config.Secret{" + s.String() + "}" }

// LogValue keeps the secret out of slog.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText keeps the secret out of JSON and YAML.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// AccessCode is the printer's access code, if configured.
func AccessCode() Secret { return NewSecret(K.String(KeyAccessCode)) }

// RedactedURL is a URL without any user:password, for the log.
func RedactedURL(raw string) string {
	p, err := neturl.Parse(raw)
	if err != nil {
		return "(unparsable URL)"
	}
	p.User = nil
	return p.String()
}

// ClientURL is the base URL of the daemon for the commands that talk to it:
// the url key, else the --url flag, else the daemon's configured listener on
// this host (bind and port, with the defaults).
func ClientURL(flags *pflag.FlagSet) string {
	u := K.String(KeyURL)
	if u == "" && flags != nil && flags.Lookup("url") != nil {
		u, _ = flags.GetString("url")
	}
	if u == "" {
		bind, port := DefaultBind, DefaultPort
		if K.Exists(KeyBind) {
			bind = K.String(KeyBind)
		}
		if K.Exists(KeyPort) {
			port = K.Int(KeyPort)
		}
		// A daemon listening on every address is reached over loopback.
		if ip := net.ParseIP(bind); bind == "" || (ip != nil && ip.IsUnspecified()) {
			bind = DefaultBind
		}
		u = "http://" + net.JoinHostPort(bind, strconv.Itoa(port))
	}
	return strings.TrimRight(u, "/")
}

// Log formats.
const (
	FormatJSON = "json"
	FormatText = "text"
)

// NewLogger returns a logger on w at the configured level (log.level), or
// at def when none is configured. The daemon logs JSON; the commands that
// run in a terminal log text.
func NewLogger(w io.Writer, format, def string) (*slog.Logger, error) {
	name := K.String(KeyLogLevel)
	if name == "" {
		name = def
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return nil, fmt.Errorf("log level (log.level, REPLICATOR_LOG_LEVEL): %w", err)
	}
	opts := &slog.HandlerOptions{Level: level}
	if format == FormatJSON {
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	}
	return slog.New(slog.NewTextHandler(w, opts)), nil
}
