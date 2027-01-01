package printer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// UploadChunkSize is the PUT chunk size: "max 1MB per chunk"
// (ElegooFdmCC2HttpTransfer::doUpload).
const UploadChunkSize = 1024 * 1024

// NewHTTPClient returns a client for requests to a printer, which carry the
// access code: it uses no proxy, whatever the environment says, and follows no
// redirect, so the code goes to the address it is meant for and no other. A
// redirect is returned as the response. dial opens the connections, nil: as
// usual.
func NewHTTPClient(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return &http.Client{
		Transport:     &http.Transport{Proxy: nil, DialContext: dial, IdleConnTimeout: 90 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *Client) baseURL() string {
	return "http://" + net.JoinHostPort(c.opts.Host, strconv.Itoa(c.opts.HTTPPort))
}

// SystemInfo is the "system_info" object of GET /system/info.
type SystemInfo struct {
	SerialNumber string          `json:"sn"`
	Raw          json.RawMessage `json:"-"`
}

var errNoSystemInfo = errors.New("replicator: system info: response has no system_info")

// SystemInfo calls GET /system/info with the access code as X-Token header
// and query parameter (ElegooCC2MqttProtocol::validateConnectionParams).
// elegoo-link uses it to learn the serial number before connecting.
func (c *Client) SystemInfo(ctx context.Context) (*SystemInfo, error) {
	q := url.Values{"X-Token": {c.opts.AccessCode}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+"/system/info?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Token", c.opts.AccessCode)
	resp, err := c.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("replicator: system info: %w", redactErr(err, c.opts.AccessCode))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Op: "system info", StatusCode: resp.StatusCode}
	}
	var body struct {
		ErrorCode  *int            `json:"error_code"`
		SystemInfo json.RawMessage `json:"system_info"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("replicator: system info: %w", err)
	}
	if body.ErrorCode != nil && *body.ErrorCode != 0 {
		return nil, &HTTPError{Op: "system info", StatusCode: resp.StatusCode, Code: ErrorCode(*body.ErrorCode)}
	}
	if len(body.SystemInfo) == 0 {
		return nil, errNoSystemInfo
	}
	var si SystemInfo
	if err := json.Unmarshal(body.SystemInfo, &si); err != nil {
		return nil, fmt.Errorf("replicator: system info: %w", err)
	}
	si.Raw = body.SystemInfo
	return &si, nil
}

// UploadFile uploads a local file to the printer's local storage under
// name (the base name of path if empty).
func (c *Client) UploadFile(ctx context.Context, path, name string, opts *domain.UploadOptions) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if name == "" {
		name = filepath.Base(path)
	}
	return c.Upload(ctx, f, name, opts)
}

// Upload uploads r to the printer's local storage as name, exactly as
// ElegooFdmCC2HttpTransfer::doUpload does: the whole file's MD5 is computed
// first, then the data is sent as sequential PUT /upload requests of at most
// 1 MiB with headers Content-Type, Content-Range ("bytes s-e/total"),
// X-File-Name, X-File-MD5 (lower-case hex) and X-Token. Each chunk must
// answer HTTP 200 with {"error_code":0}.
func (c *Client) Upload(ctx context.Context, r io.ReadSeeker, name string, opts *domain.UploadOptions) error {
	return c.uploadVia(ctx, c.opts.HTTPClient, r, name, opts)
}

func (c *Client) uploadVia(ctx context.Context, hc *http.Client, r io.ReadSeeker, name string, opts *domain.UploadOptions) error {
	if opts == nil {
		opts = &domain.UploadOptions{}
	}
	chunk := opts.ChunkSize
	if chunk <= 0 {
		chunk = UploadChunkSize
	}
	if name == "" {
		return errors.New("replicator: upload: file name is required")
	}

	h := md5.New()
	total, err := io.Copy(h, r)
	if err != nil {
		return fmt.Errorf("replicator: upload: hashing: %w", err)
	}
	if total == 0 {
		return errors.New("replicator: upload: file is empty")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("replicator: upload: %w", err)
	}

	buf := make([]byte, chunk)
	for off := int64(0); off < total; {
		n, err := io.ReadFull(r, buf[:min(int64(chunk), total-off)])
		if err != nil {
			return fmt.Errorf("replicator: upload: reading at %d: %w", off, err)
		}
		if err := c.putChunk(ctx, hc, buf[:n], off, total, name, sum); err != nil {
			return err
		}
		off += int64(n)
		if opts.Progress != nil && !opts.Progress(off, total) {
			return fmt.Errorf("replicator: upload: %w", context.Canceled)
		}
	}
	return nil
}

func (c *Client) putChunk(ctx context.Context, hc *http.Client, data []byte, off, total int64, name, sum string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.baseURL()+"/upload", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, off+int64(len(data))-1, total))
	req.Header.Set("X-File-Name", name)
	req.Header.Set("X-File-MD5", sum)
	req.Header.Set("X-Token", c.opts.AccessCode)

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("replicator: upload chunk at %d: %w", off, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{Op: "upload", StatusCode: resp.StatusCode}
	}
	var body struct {
		ErrorCode *int `json:"error_code"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return fmt.Errorf("replicator: upload: invalid response: %w", err)
	}
	if body.ErrorCode == nil {
		return errors.New("replicator: upload: response has no error_code")
	}
	if *body.ErrorCode != 0 {
		return &HTTPError{Op: "upload", StatusCode: resp.StatusCode, Code: ErrorCode(*body.ErrorCode)}
	}
	return nil
}

// Download streams a file from the printer to w. storage is StorageLocal,
// StorageUDisk or StorageSDCard; path is the file name as listed.
//
// Endpoint from ElegooFdmCC2HttpTransfer::generateDownloadUrl:
// /download, /download/udisk or /download/sdcard with X-Token and file_name.
// elegoo-link appends "?file_name=" to a URL that already has "?X-Token=";
// we send a well-formed query with both parameters instead (unconfirmed).
func (c *Client) Download(ctx context.Context, storage domain.Storage, path string, w io.Writer) (int64, error) {
	ep := "/download"
	switch storage {
	case domain.StorageUDisk:
		ep = "/download/udisk"
	case domain.StorageSDCard:
		ep = "/download/sdcard"
	}
	q := url.Values{"X-Token": {c.opts.AccessCode}, "file_name": {path}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+ep+"?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := c.opts.HTTPClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("replicator: download: %w", redactErr(err, c.opts.AccessCode))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, &HTTPError{Op: "download", StatusCode: resp.StatusCode}
	}
	return io.Copy(w, resp.Body)
}

// Snapshot returns one JPEG frame from the printer camera.
//
// It asks the printer for the live stream URL (method 1042, as Elegoo's LAN
// web UI does) and reads the first frame of that MJPEG stream.
func (c *Client) Snapshot(ctx context.Context) ([]byte, error) {
	u, err := c.LiveVideoURL(ctx)
	if err != nil {
		return nil, err
	}
	return c.SnapshotFromURL(ctx, u)
}

// SnapshotFromURL reads the first JPEG frame from an MJPEG (or single JPEG)
// HTTP stream and closes the connection.
func (c *Client) SnapshotFromURL(ctx context.Context, streamURL string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // closes the stream as soon as we have a frame
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("replicator: camera: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Op: "camera", StatusCode: resp.StatusCode}
	}
	return firstJPEG(resp.Header.Get("Content-Type"), resp.Body)
}

const maxFrame = 16 << 20

func firstJPEG(contentType string, body io.Reader) ([]byte, error) {
	mt, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mt, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(body, strings.TrimPrefix(params["boundary"], "--"))
		for {
			p, err := mr.NextPart()
			if err != nil {
				return nil, fmt.Errorf("replicator: camera: reading MJPEG part: %w", err)
			}
			frame, err := io.ReadAll(io.LimitReader(p, maxFrame))
			if err != nil {
				return nil, fmt.Errorf("replicator: camera: %w", err)
			}
			if isJPEG(frame) {
				return frame, nil
			}
		}
	}
	if mt == "image/jpeg" {
		frame, err := io.ReadAll(io.LimitReader(body, maxFrame))
		if err != nil {
			return nil, fmt.Errorf("replicator: camera: %w", err)
		}
		if isJPEG(frame) {
			return frame, nil
		}
		return nil, errors.New("replicator: camera: response is not a JPEG")
	}
	return scanJPEG(bufio.NewReader(io.LimitReader(body, maxFrame)))
}

// scanJPEG finds the first SOI..EOI frame in a byte stream (fallback for
// streams without a usable multipart boundary).
func scanJPEG(r *bufio.Reader) ([]byte, error) {
	var frame []byte
	var prev byte
	in := false
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, errors.New("replicator: camera: stream ended before a complete JPEG frame")
		}
		if !in {
			if prev == 0xFF && b == 0xD8 {
				in = true
				frame = append(frame[:0], 0xFF, 0xD8)
			}
		} else {
			frame = append(frame, b)
			if prev == 0xFF && b == 0xD9 {
				return frame, nil
			}
		}
		prev = b
	}
}

func isJPEG(b []byte) bool {
	return len(b) > 4 && b[0] == 0xFF && b[1] == 0xD8
}

// redactErr removes the access code from errors that embed a URL.
func redactErr(err error, secret string) error {
	if secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "REDACTED"))
}
