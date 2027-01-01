package bambu

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// The printer's ports.
const (
	DefaultMQTTPort = 8883
	DefaultFTPSPort = 990
)

// DefaultConnectTimeout bounds one connection, with its TLS handshake.
const DefaultConnectTimeout = 10 * time.Second

// ErrCertMismatch: what answers at the printer's address has another certificate
// than the paired printer. It was sent no credential and no file.
var ErrCertMismatch = fmt.Errorf("another certificate than that of the paired printer: %w", domain.ErrSerialMismatch)

var (
	fingerprintForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
	serialForm      = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`) // it becomes a part of MQTT topics
)

// Pairing is what a person trusts once: which printer, and the certificate it
// showed. None of it is a secret.
type Pairing struct {
	SerialNumber string
	// CertSHA256 and SPKISHA256 are the SHA-256 of the certificate and of its public
	// key, in lower-case hex.
	CertSHA256, SPKISHA256 string
}

// PairOptions tunes Pair. The zero value is the usual.
type PairOptions struct {
	// MQTTPort defaults to DefaultMQTTPort, and ConnectTimeout to
	// DefaultConnectTimeout.
	MQTTPort       int
	ConnectTimeout time.Duration
}

// Pair reads the certificate of the printer at host, and sends it no credential. It
// is for a person who pairs a printer, on purpose: what answers now is what gets the
// access code from then on. serialNumber is that of the printer they chose, or "" to
// take the one in the certificate. A certificate for another is ErrSerialMismatch.
func Pair(ctx context.Context, host, serialNumber string, o PairOptions) (Pairing, error) {
	if o.MQTTPort == 0 {
		o.MQTTPort = DefaultMQTTPort
	}
	var seen *x509.Certificate
	c, err := dialTLS(ctx, host, o.MQTTPort, o.ConnectTimeout, tlsConfig(serialNumber, func(cert *x509.Certificate) error {
		seen = cert
		return nil
	}))
	if err != nil {
		return Pairing{}, fmt.Errorf("%w: %w", driver.ErrEndpointUnverified, err)
	}
	_ = c.Close()
	name := seen.Subject.CommonName
	switch {
	case !serialForm.MatchString(name):
		return Pairing{}, fmt.Errorf("%w: its certificate names no serial number", driver.ErrEndpointUnverified)
	case serialNumber != "" && name != serialNumber:
		return Pairing{}, driver.ErrSerialMismatch
	}
	cert, spki := fingerprints(seen)
	return Pairing{SerialNumber: name, CertSHA256: cert, SPKISHA256: spki}, nil
}

func fingerprints(c *x509.Certificate) (cert, spki string) {
	a, b := sha256.Sum256(c.Raw), sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(a[:]), hex.EncodeToString(b[:])
}

// pin is the certificate that a connection has to show.
type pin struct{ serial, cert, spki string }

func newPin(serial, cert, spki string) (pin, error) {
	// As other programs write them: in capitals, with colons.
	tidy := func(s string) string { return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), ":", "")) }
	p := pin{serial, tidy(cert), tidy(spki)}
	switch {
	case !serialForm.MatchString(serial):
		return pin{}, errors.New("bambu: the pinned serial number is missing or is none")
	case p.cert == "" && p.spki == "":
		return pin{}, errors.New("bambu: the SHA-256 of the printer's certificate is required: pair the printer first")
	case p.cert != "" && !fingerprintForm.MatchString(p.cert), p.spki != "" && !fingerprintForm.MatchString(p.spki):
		return pin{}, errors.New("bambu: the pinned fingerprint is no SHA-256")
	}
	return p, nil
}

// check fails unless c is the pinned certificate. What is pinned has to match, all
// of it.
func (p pin) check(c *x509.Certificate) error {
	cert, spki := fingerprints(c)
	if p.cert == "" && p.spki == "" || p.cert != "" && p.cert != cert || p.spki != "" && p.spki != spki {
		return fmt.Errorf("%w (its SHA-256 is %s)", ErrCertMismatch, cert)
	}
	return nil
}

// tls is the configuration for one connection, or for several that may resume the
// session of the first.
func (p pin) tls() *tls.Config { return tlsConfig(p.serial, p.check) }

// tlsConfig has check decide on the peer's certificate, during the handshake: when it
// fails, nothing was sent but the handshake. It runs for a resumed session, too.
func tlsConfig(serial string, check func(*x509.Certificate) error) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serial, // printers want their serial number there
		// The names and the issuer prove nothing here (see the package comment).
		// VerifyConnection takes the place of both.
		InsecureSkipVerify: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 {
				return ErrCertMismatch
			}
			return check(s.PeerCertificates[0])
		},
	}
}

// dialTLS connects directly, whatever proxy the environment names.
func dialTLS(ctx context.Context, host string, port int, timeout time.Duration, cfg *tls.Config) (*tls.Conn, error) {
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	c := tls.Client(raw, cfg)
	if err := c.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return c, nil
}
