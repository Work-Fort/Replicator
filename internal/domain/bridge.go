package domain

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// A bridged printer is one on a user's own network. Scope Desktop runs its
// driver there and connects out to Replicator (workfort.replicator.v1,
// bridge.proto), which never learns the printer's address, its serial number or
// a credential of it.

// PermPrinterBridge is to connect a printer of one's own through a bridge. It
// gives nothing else: not to read the printer's status, nor to use its queue.
const PermPrinterBridge = "printer:bridge"

// BridgeAuthorizer decides who may bridge a printer.
type BridgeAuthorizer interface {
	// MayBridge reports whether c may bridge the printer, or any at all where
	// printerID is "". It is only ever true for a caller with an issuer.
	MayBridge(ctx context.Context, c Caller, printerID string) bool
}

// BridgeOwner is who a bridged printer belongs to, for good.
type BridgeOwner struct{ Issuer, Subject string }

// BridgedPrinter is a printer that is reached through a bridge.
type BridgedPrinter struct {
	PrinterInfo
	Owner BridgeOwner
}

// ErrPrinterTaken: the printer's ID belongs to somebody else, or to a printer
// that is not bridged. The two are never told apart.
var ErrPrinterTaken = errors.New("printer belongs to somebody else")

// BridgeStore keeps the bridged printers and whose they are.
type BridgeStore interface {
	// ClaimBridgedPrinter makes the printer known as its owner's, or changes
	// its name if it already is. Of claims that overlap one wins. It fails with
	// ErrPrinterTaken, and with ErrInvalidInput for another driver than before.
	ClaimBridgedPrinter(ctx context.Context, p BridgedPrinter) error
	// ListBridgedPrinters returns all of them, by ID.
	ListBridgedPrinters(ctx context.Context) ([]BridgedPrinter, error)
}

// BridgeReport is a status that a bridge sent, already in the shared terms.
type BridgeReport struct {
	Telemetry   Telemetry
	Observation DriverObservation
}

// BridgeVerb is what a bridge can be asked to do. There are no others.
type BridgeVerb string

// The verbs.
const (
	BridgeUpload        BridgeVerb = "upload"
	BridgeSetAutoRefill BridgeVerb = "set_auto_refill"
	BridgeStart         BridgeVerb = "start"
	BridgePause         BridgeVerb = "pause"
	BridgeResume        BridgeVerb = "resume"
	BridgeCancel        BridgeVerb = "cancel"
	BridgeEmergencyStop BridgeVerb = "emergency_stop"
)

// BridgeCommand is one action on a printer, for one connection of the bridge and
// one of the bridge with the printer.
type BridgeCommand struct {
	ID, SessionID                      string
	LocalLinkGen, ConnectionGeneration uint64
	Verb                               BridgeVerb
	// File is set for BridgeUpload, Enabled is for BridgeSetAutoRefill, and
	// Start is set for BridgeStart.
	File    *BridgeFile
	Enabled bool
	Start   *StartCommand
}

// BridgeFile is the file of one attempt, which the bridge fetches from the
// storage itself. All of URL is a secret.
type BridgeFile struct {
	AttemptID, Filename, SHA256 string
	SizeBytes                   int64
	URL                         string
}

// BridgeOutcome is what became of a command.
type BridgeOutcome string

// The outcomes. Whatever else a bridge says is BridgeUnknown.
const (
	BridgeAccepted BridgeOutcome = "accepted"
	BridgeRefused  BridgeOutcome = "refused"
	// BridgeNotSent: it is certain that no write to the printer ever began.
	BridgeNotSent BridgeOutcome = "not_sent"
	BridgeUnknown BridgeOutcome = "unknown"
)

// BridgeReply is the answer to a command.
type BridgeReply struct {
	CommandID string
	Outcome   BridgeOutcome
	// Code is why, as a code (CheckCode). It is for the log and decides nothing.
	Code string
	// PrinterJobUUID is only in the answer to a start.
	PrinterJobUUID string
}

// ArtifactUploader is a QueueDriver whose printer side fetches a file from the
// storage by itself: its Upload is not used.
type ArtifactUploader interface {
	// UploadArtifact stores a on the printer as the file of the attempt, and
	// returns once that is done. conn is as in QueueDriver.
	UploadArtifact(ctx context.Context, conn uint64, attemptID string, a Artifact) error
}

// ConnectionObserver is a QueueDriver that is told the number the store has
// given to its connection link.
type ConnectionObserver interface {
	ConnectionStored(link, generation uint64)
}

// DownloadSigner makes signed links to stored files (ArtifactStoragePort).
type DownloadSigner interface {
	SignDownload(ctx context.Context, g DownloadGrant) (url string, expiresAt time.Time, err error)
}

var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// CheckCode reports whether s has the form of a code of the contract.
func CheckCode(s string) bool { return codePattern.MatchString(s) }

var (
	ipv4Pattern   = regexp.MustCompile(`[0-9]+(\.[0-9]+){3}`)
	ipv6Pattern   = regexp.MustCompile(`[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*`)
	macPattern    = regexp.MustCompile(`(^|[^0-9A-Fa-f])[0-9A-Fa-f]{2}([:-][0-9A-Fa-f]{2}){5}($|[^0-9A-Fa-f])`)
	serialPattern = regexp.MustCompile(`(^|[^0-9A-Za-z])[0-9A-Z]{12,}($|[^0-9A-Za-z])`)
)

// HasAddress reports whether s holds what reads as an IP or MAC address.
func HasAddress(s string) bool {
	for _, p := range []*regexp.Regexp{ipv4Pattern, ipv6Pattern} {
		for _, m := range p.FindAllString(s, -1) {
			if _, err := netip.ParseAddr(strings.TrimRight(m, ".")); err == nil {
				return true
			}
		}
	}
	return macPattern.MatchString(s)
}

// IdentifiesDevice reports whether s, a text for people, holds what reads as an
// address or a serial number: a run of 12 or more capitals and digits, with
// three digits at least. No pattern can know every serial number, so this is a
// second line: no field is for one in the first place.
func IdentifiesDevice(s string) bool {
	if HasAddress(s) {
		return true
	}
	for _, m := range serialPattern.FindAllString(s, -1) {
		digits := strings.Count(strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return '0'
			}
			return r
		}, m), "0")
		if digits >= 3 {
			return true
		}
	}
	return false
}
