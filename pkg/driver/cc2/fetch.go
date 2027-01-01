package cc2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The codes of a download that gave no file.
const (
	codeDownload  = "download_failed"
	codeDigest    = "sha256_mismatch"
	codeUntrusted = "untrusted_storage"
)

const (
	fetchRedirects   = 3
	fetchDialTimeout = 15 * time.Second
	fetchIdleTimeout = 30 * time.Second
)

// FetchOptions are the user's own settings of a download.
type FetchOptions struct {
	// TrustedStorage are the storages that may be at an address that is not
	// public, each as the host and port of its links ("storage.example:443").
	// Only the user fills it in, on this machine: nothing that Replicator or the
	// Fort sends may get into it.
	TrustedStorage []string
	// Dir is where the file is kept (default: the system's temporary directory).
	Dir string
}

// File is a downloaded file whose size and digest are those of its command. It is
// for the attempt and the filename of that command only. Close removes it.
type File struct {
	*os.File
	AttemptID, Filename, SHA256 string
	Size                        int64
}

// Close closes the file and removes it.
func (f *File) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}

var (
	errUntrusted = errors.New("the storage is at an address that is not public, and the user has not trusted it")
	errDownload  = errors.New("the download failed")
	digestForm   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Fetch downloads the file of an upload command from the storage and checks it,
// before anything is written to the printer. It connects to public addresses only,
// whatever the name in the link leads to and after each redirect, except for
// FetchOptions.TrustedStorage. It sends no credential and no cookie, and uses no
// proxy. Every error is a *NotSentError, and none has the link, which is a secret.
func Fetch(ctx context.Context, cmd *replicatorv1.BridgeUploadCommand, opts FetchOptions) (*File, error) {
	if !domain.CheckAttemptID(cmd.GetAttemptId()) || cmd.GetFilename() != domain.AttemptFilename(cmd.GetAttemptId()) {
		return nil, invalid("the file is not the one of the attempt")
	}
	if !digestForm.MatchString(cmd.GetPrintableSha256()) || cmd.GetSizeBytes() <= 0 {
		return nil, invalid("the file has no digest or no size")
	}
	u, err := url.Parse(cmd.GetDownloadUrl())
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil {
		return nil, invalid("the link is not valid") // err would quote it
	}
	f, err := os.CreateTemp(opts.Dir, "replicator-bridge-*.gcode")
	if err != nil {
		return nil, downloadFailed()
	}
	out := &File{File: f, AttemptID: cmd.GetAttemptId(), Filename: cmd.GetFilename(), SHA256: cmd.GetPrintableSha256(), Size: cmd.GetSizeBytes()}
	if err := out.fill(ctx, u.String(), opts.TrustedStorage); err != nil {
		_ = out.Close()
		return nil, err
	}
	return out, nil
}

func downloadFailed() *NotSentError {
	return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DOWNLOAD_FAILED, codeDownload, errDownload)
}

func (f *File) fill(ctx context.Context, link string, trusted []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	client := storageClient(trusted)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return downloadFailed()
	}
	// What is hashed is what is stored, so nothing may unpack it on the way.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if errors.Is(err, errUntrusted) {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNTRUSTED_STORAGE, codeUntrusted, errUntrusted)
	}
	if err != nil {
		return downloadFailed() // err has the link
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
		return downloadFailed()
	}
	// A storage that stops sending does not hold this up for ever.
	idle := time.AfterFunc(fetchIdleTimeout, cancel)
	defer idle.Stop()
	body := readerFunc(func(p []byte) (int, error) {
		n, err := resp.Body.Read(p)
		idle.Reset(fetchIdleTimeout)
		return n, err
	})
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f.File, digest), io.LimitReader(body, f.Size+1))
	if err != nil || n < f.Size {
		return downloadFailed()
	}
	if n != f.Size || hex.EncodeToString(digest.Sum(nil)) != f.SHA256 {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_SHA256_MISMATCH, codeDigest, errors.New("the file is not the one that was confirmed"))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return downloadFailed()
	}
	return nil
}

type readerFunc func(p []byte) (int, error)

func (r readerFunc) Read(p []byte) (int, error) { return r(p) }

// storageClient is an HTTP client that only connects to where a file may come from.
func storageClient(trusted []string) *http.Client {
	strict := &net.Dialer{Timeout: fetchDialTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		// The address that is connected to, after the name was looked up.
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !publicAddr(ap.Addr()) {
			return errUntrusted
		}
		return nil
	}}
	open := &net.Dialer{Timeout: fetchDialTimeout}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil, // also not the one of the environment
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if slices.ContainsFunc(trusted, func(t string) bool { return strings.EqualFold(t, address) }) {
					return open.DialContext(ctx, network, address)
				}
				return strict.DialContext(ctx, network, address)
			},
			DisableKeepAlives: true, DisableCompression: true, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: fetchDialTimeout, ResponseHeaderTimeout: fetchIdleTimeout,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			req.Header.Del("Referer") // the link before is a secret
			if len(via) > fetchRedirects || req.URL.User != nil || via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return errDownload
			}
			return nil
		},
	}
}

// notPublic are the ranges that netip has no method for: shared, documentation,
// benchmark and reserved ones, and those that carry an IPv4 address inside.
var notPublic = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
	"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16",
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// globalIPv6 is all of IPv6 that is given out for the internet.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

// publicAddr reports whether a is an address on the internet.
func publicAddr(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Is6() && !globalIPv6.Contains(a) {
		return false
	}
	return !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}
