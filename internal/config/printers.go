package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PrinterID is the configured ID of the printer, "" if there is none.
func PrinterID() string { return K.String(KeyPrinterID) }

// StatePrinterID is the ID an earlier version kept in the state directory, ""
// if there is no such file, or none can be there because the directory is closed to
// the daemon. The daemon takes it over into its database once; the file is only read.
func StatePrinterID() (string, error) {
	path := filepath.Join(StatePath(), "printer-id")
	// A file that is there and cannot be read is a failure: it may hold the ID.
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the printer ID (or set printer.id): %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// NewPrinterID returns a new random printer ID.
func NewPrinterID() string { return "prt_" + uuid.NewString() }

// PrinterName is the printer's configured display name.
func PrinterName() string { return K.String(KeyPrinterName) }

// PrinterSerial is the printer's configured serial number. It is a Secret
// only so that it cannot reach a log: a file that sets it may be readable by
// others.
func PrinterSerial() Secret { return NewSecret(strings.TrimSpace(K.String(KeyPrinterSerial))) }

// FakePrinters are the IDs of the simulated printers.
func FakePrinters() []string { return stringList(KeyFakePrinters) }

// StatusMaxAge is how old a status may be and still be fresh; 0: the default.
func StatusMaxAge() (time.Duration, error) {
	if !K.Exists(KeyStatusMaxAge) {
		return 0, nil
	}
	s, err := strconv.Atoi(strings.TrimSpace(K.String(KeyStatusMaxAge)))
	if err != nil || s < 1 {
		return 0, fmt.Errorf("%s: %q is not a whole number of seconds above 0", KeyStatusMaxAge, K.String(KeyStatusMaxAge))
	}
	return time.Duration(s) * time.Second, nil
}

// StatusReader is a caller that may read the status of some printers.
type StatusReader struct {
	Name     string
	Token    Secret
	Printers []string
}

// StatusReaders are the configured status readers, by name.
func StatusReaders() []StatusReader {
	var out []StatusReader
	for _, name := range K.MapKeys(KeyStatusReaders) {
		key := KeyStatusReaders + "." + name
		out = append(out, StatusReader{Name: name, Token: NewSecret(K.String(key + ".token")), Printers: stringList(key + ".printers")})
	}
	return out
}

// OperatorToken is the operator's token, if configured.
func OperatorToken() Secret { return NewSecret(K.String(KeyOperatorToken)) }

// ClientToken is the token the client commands send, if configured.
func ClientToken() Secret { return NewSecret(K.String(KeyToken)) }

// stringList reads a YAML list, or a comma-separated string as from the
// environment.
func stringList(key string) []string {
	list := K.Strings(key)
	if len(list) == 0 {
		list = strings.Split(K.String(key), ",")
	}
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// PrinterKind is the configured kind of the printer, as the name of its driver.
func PrinterKind() string { return strings.TrimSpace(K.String(KeyPrinterDriver)) }

// PrinterCertSHA256 is the SHA-256 of the certificate that the printer was paired
// with. It is no secret.
func PrinterCertSHA256() string { return strings.TrimSpace(K.String(KeyPrinterCert)) }
