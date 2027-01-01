package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// ErrDownload: a signed download link gave no file, or not all of it. The
// link is a secret, so no error about one has any of it.
var ErrDownload = errors.New("the download failed")

// artifactPath is the path of one artifact.
func artifactPath(id string) (string, error) {
	// The dots would be another path; the others are escaped.
	if id == "" || id == "." || id == ".." {
		return "", domain.Invalidf("%q is not an artifact ID", id)
	}
	return "/v1/artifacts/" + url.PathEscape(id), nil
}

// pageQuery is the query of one page of a list.
func pageQuery(size int32, token string) url.Values {
	q := url.Values{}
	if size != 0 {
		q.Set("page_size", strconv.Itoa(int(size)))
	}
	if token != "" {
		q.Set("page_token", token)
	}
	return q
}

// ListArtifacts returns one page of the stored files, newest first.
func (c *Client) ListArtifacts(ctx context.Context, in *replicatorv1.ListArtifactsRequest) (*replicatorv1.ListArtifactsResponse, error) {
	out := &replicatorv1.ListArtifactsResponse{}
	if err := c.get(ctx, "/v1/artifacts", pageQuery(in.GetPageSize(), in.GetPageToken()), out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetArtifact returns the metadata of one stored file.
func (c *Client) GetArtifact(ctx context.Context, artifactID string) (*replicatorv1.ArtifactResponse, error) {
	path, err := artifactPath(artifactID)
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.ArtifactResponse{}
	if err := c.get(ctx, path, nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteArtifact deletes one stored file.
func (c *Client) DeleteArtifact(ctx context.Context, artifactID string) error {
	path, err := artifactPath(artifactID)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil, nil)
}

// sourceError is a failure to read the file that is uploaded. It tells that
// from a daemon that does not answer.
type sourceError struct{ err error }

func (e *sourceError) Error() string { return "reading the file: " + e.err.Error() }
func (e *sourceError) Unwrap() error { return e.err }

type sourceReader struct{ r io.Reader }

func (s sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &sourceError{err}
	}
	return n, err
}

// UploadArtifact stores what r has as a file of the kind, for the printer or,
// with printerID "", for none. It streams r and never holds all of it.
func (c *Client) UploadArtifact(ctx context.Context, kind replicatorv1.ArtifactKind, printerID, filename string, r io.Reader) (*replicatorv1.ArtifactResponse, error) {
	if _, ok := kindsFromProto[kind]; !ok {
		return nil, domain.Invalidf("an upload needs a kind")
	}
	if err := domain.CheckFilename(filename); err != nil {
		return nil, err
	}
	// The form around the file: all before its bytes, and all after them.
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	err := w.WriteField("kind", kind.String())
	if err == nil && printerID != "" {
		err = w.WriteField("printer_id", printerID)
	}
	if err == nil {
		_, err = w.CreateFormFile("file", filename)
	}
	head := form.Len()
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("daemon: encoding the upload: %w", err)
	}
	body := io.MultiReader(bytes.NewReader(form.Bytes()[:head]), sourceReader{r}, bytes.NewReader(form.Bytes()[head:]))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/artifacts", body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", w.FormDataContentType())
	// A caller that may not store files is told before the file is sent.
	req.Header.Set("Expect", "100-continue")
	resp, err := c.http.Do(req)
	if err != nil {
		var source *sourceError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &source):
			return nil, source
		}
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusCreated {
		return nil, apiError(resp.StatusCode, answer)
	}
	out := &replicatorv1.ArtifactResponse{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(answer, out); err != nil {
		return nil, fmt.Errorf("daemon: decoding the response of the upload: %w", err)
	}
	return out, nil
}

// CreateDownloadLink asks for a signed link to one stored file. The URL in the
// answer is a secret.
func (c *Client) CreateDownloadLink(ctx context.Context, in *replicatorv1.CreateDownloadLinkRequest) (*replicatorv1.DownloadLinkResponse, error) {
	path, err := artifactPath(in.GetArtifactId())
	if err != nil {
		return nil, err
	}
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("daemon: encoding the request for a download link: %w", err)
	}
	out := &replicatorv1.DownloadLinkResponse{}
	err = c.do(ctx, http.MethodPost, path+"/download-link", nil, json.RawMessage(body), out)
	if err != nil || out.GetUrl() == "" {
		var ae *APIError
		if errors.As(err, &ae) || errors.Is(err, ErrUnreachable) || ctx.Err() != nil {
			return nil, err
		}
		// What cannot be decoded may have the link, and so may the error.
		return nil, errors.New("daemon: the answer to the request for a download link is not valid")
	}
	return out, nil
}

// linkClient follows signed links. It has nothing of the daemon's client: no
// token and no cookies. It follows no redirect, since the next server would
// be sent the link as the Referer.
var linkClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// DownloadArtifact writes the file that a signed link gives to w. It fails with
// ErrDownload, or with the error of w. No error has any of the link.
func (c *Client) DownloadArtifact(ctx context.Context, linkURL string, w io.Writer) error {
	u, err := url.Parse(linkURL)
	// User information would be sent as an Authorization header.
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
		return fmt.Errorf("%w: the link is not a plain http or https URL", ErrDownload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, linkURL, nil)
	if err != nil {
		return fmt.Errorf("%w: the link is not a plain http or https URL", ErrDownload)
	}
	// The bytes as they are stored: the transport would unpack them otherwise.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := linkClient.Do(req)
	if err != nil {
		return linkError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: the storage answered HTTP %d", ErrDownload, resp.StatusCode)
	}
	_, err = io.Copy(w, linkReader{ctx, resp.Body})
	return err
}

// linkReader takes the link out of the errors of reading a download.
type linkReader struct {
	ctx context.Context
	r   io.Reader
}

func (l linkReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = linkError(l.ctx, err)
	}
	return n, err
}

// linkError is err of a request for a signed link without the link. Only the
// system's reason for a failed connection is kept: other errors can quote the
// URL or the answer.
func linkError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.As(err, &dns):
		return fmt.Errorf("%w: the storage's address was not found", ErrDownload)
	case errors.As(err, &op) && op.Op == "dial":
		return fmt.Errorf("%w: the storage is not reachable: %w", ErrDownload, op.Err)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%w: it was cut off", ErrDownload)
	}
	return fmt.Errorf("%w: the connection to the storage broke", ErrDownload)
}

// StorageUsage returns how much the daemon stores, and one page of its
// buckets. A count that is absent is unknown, never 0.
func (c *Client) StorageUsage(ctx context.Context, in *commonv1.GetStorageUsageRequest) (*commonv1.StorageUsage, error) {
	q := pageQuery(in.GetPageSize(), in.GetPageToken())
	if in.GetBucketKind() != "" {
		q.Set("bucket_kind", in.GetBucketKind())
	}
	out := &commonv1.StorageUsage{}
	if err := c.get(ctx, "/v1/storage/usage", q, out); err != nil {
		return nil, err
	}
	if !validUsage(out) {
		return nil, errors.New("daemon: the storage usage breaks its contract")
	}
	return out, nil
}

// validUsage reports whether u keeps the "Required" and "Never" rules of
// storage_usage.proto. An answer that does not counts as none.
func validUsage(u *commonv1.StorageUsage) bool {
	t := u.GetFortTotals()
	ok := u.GetService() != "" && u.GetAsOf().IsValid() &&
		(u.GetIncomplete() || u.GetIncompleteReason() == commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_UNSPECIFIED) &&
		(t == nil || !u.GetFortTotalsWithheld()) &&
		u.GetVisibleLiveBytes() >= 0 && t.GetPendingGcBytes() >= 0 && t.GetLockedBackupBytes() >= 0
	part := func(live, reclaimable *int64) bool {
		return (live == nil || *live >= 0) && (reclaimable == nil || *reclaimable >= 0 && (live == nil || *reclaimable <= *live))
	}
	if t != nil {
		ok = ok && part(t.LiveBytes, t.EstimatedReclaimableBytes)
	}
	for _, b := range u.GetBuckets() {
		ok = ok && b.GetKind() != "" && b.GetId() != "" && part(b.LiveBytes, b.EstimatedReclaimableBytes)
	}
	return ok
}
