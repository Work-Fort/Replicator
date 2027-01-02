// SPDX-License-Identifier: Apache-2.0

package artifacts3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// attempts is how often a request is sent that the storage did not take.
	attempts = 3
	// answerTimeout is how long the storage may take until it begins to answer.
	answerTimeout = 2 * time.Minute
	// maxAnswer bounds an answer that is no object.
	maxAnswer = 4 << 20
	// cleanupTimeout bounds what is done after a request has ended.
	cleanupTimeout = 30 * time.Second
)

// cleanup is a context for what has to be done also when the caller has gone.
func cleanup(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// failure is what the storage answers instead of doing what it was asked for. It has
// nothing of the request in it.
type failure struct {
	Status int
	Code   string
}

func (f *failure) Error() string {
	return fmt.Sprintf("the storage answered HTTP %d %s", f.Status, f.Code)
}

// answer is every XML document that the storage answers with, as far as it is used.
type answer struct {
	XMLName  xml.Name
	Code     string
	UploadID string `xml:"UploadId"`
	ETag     string
	// A page of a list.
	Contents []struct {
		Key          string
		LastModified time.Time
	}
	IsTruncated           bool
	NextContinuationToken string
}

// client sends signed requests for the objects of one bucket.
type client struct {
	http   *http.Client
	base   url.URL // of the bucket, without a "/" at the end of its path
	signer signer
	now    func() time.Time
	// pause is how long it waits before it sends a request again, more each time.
	pause time.Duration
}

func newClient(base url.URL, s signer, now func() time.Time) *client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true // an object is read as it is stored
	t.ResponseHeaderTimeout = answerTimeout
	return &client{
		base: base, signer: s, now: now, pause: 200 * time.Millisecond,
		http: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// send sends a request, and again while the storage is busy or out of reach. All of
// them can be sent twice. What is not 200, 204 or 206 is a *failure. The caller closes
// the body.
func (c *client) send(ctx context.Context, method, key string, q url.Values, header map[string]string, body []byte) (*http.Response, error) {
	u := c.base
	u.Path += "/" + key
	u.RawQuery = encode(q)
	sum := sha256.Sum256(body)
	for try := 1; ; try++ {
		r, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for k, v := range header {
			r.Header.Set(k, v)
		}
		c.signer.header(r, hex.EncodeToString(sum[:]), c.now())
		resp, err := c.http.Do(r)
		if err == nil {
			switch resp.StatusCode {
			case http.StatusOK, http.StatusNoContent, http.StatusPartialContent:
				return resp, nil
			}
			f := &failure{Status: resp.StatusCode}
			var a answer
			if b, rerr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer)); rerr == nil && xml.Unmarshal(b, &a) == nil {
				f.Code = a.Code
			}
			_ = resp.Body.Close()
			if err = f; f.Status < 500 && f.Status != http.StatusTooManyRequests {
				return nil, err
			}
		}
		if try == attempts || ctx.Err() != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.pause << (try - 1)):
		}
	}
}

// call sends a request whose answer is an XML document or nothing. A storage that
// takes long can answer 200 first and fail then: that is a *failure, too.
func (c *client) call(ctx context.Context, method, key string, q url.Values, header map[string]string, body []byte) (*answer, http.Header, error) {
	resp, err := c.send(ctx, method, key, q, header, body)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, nil, err
	}
	out := &answer{}
	if b = bytes.TrimSpace(b); len(b) > 0 {
		if err := xml.Unmarshal(b, out); err != nil {
			return nil, nil, fmt.Errorf("an answer of the storage that is no XML: %w", err)
		}
	}
	if out.XMLName.Local == "Error" {
		return nil, nil, &failure{Status: resp.StatusCode, Code: out.Code}
	}
	return out, resp.Header, nil
}

func (c *client) put(ctx context.Context, key string, body []byte) error {
	_, _, err := c.call(ctx, http.MethodPut, key, nil, nil, body)
	return err
}

// remove removes an object. One that is not there is no error.
func (c *client) remove(ctx context.Context, key string) error {
	_, _, err := c.call(ctx, http.MethodDelete, key, nil, nil, nil)
	if missing(err) {
		return nil
	}
	return err
}

// missing reports whether err is that there is no such object. Without the bucket,
// nothing is known about the object.
func missing(err error) bool {
	var f *failure
	return errors.As(err, &f) && f.Code == "NoSuchKey"
}

// readRange fills p from an object's byte off on.
func (c *client) readRange(ctx context.Context, key string, p []byte, off int64) error {
	resp, err := c.send(ctx, http.MethodGet, key, nil, map[string]string{"Range": byteRange(off, int64(len(p)))}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		return errors.New("the storage does not answer with a part of an object")
	}
	_, err = io.ReadFull(resp.Body, p)
	return err
}

func byteRange(off, n int64) string {
	return "bytes=" + strconv.FormatInt(off, 10) + "-" + strconv.FormatInt(off+n-1, 10)
}

// multipart is an upload in parts. The object is there once it is completed.
type multipart struct {
	c     *client
	key   string
	id    string
	parts []part
}

type part struct {
	PartNumber int
	ETag       string
}

func (c *client) multipart(ctx context.Context, key string) (*multipart, error) {
	a, _, err := c.call(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, nil)
	if err != nil {
		return nil, err
	}
	if a.UploadID == "" {
		return nil, errors.New("the storage began an upload without an ID")
	}
	return &multipart{c: c, key: key, id: a.UploadID}, nil
}

// add adds the next part: body, or what the header says to copy.
func (m *multipart) add(ctx context.Context, body []byte, header map[string]string) error {
	n := len(m.parts) + 1
	a, h, err := m.c.call(ctx, http.MethodPut, m.key, url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {m.id}}, header, body)
	if err != nil {
		return err
	}
	tag := a.ETag // of a part that was copied
	if tag == "" {
		tag = h.Get("ETag")
	}
	m.parts = append(m.parts, part{n, tag})
	return nil
}

func (m *multipart) complete(ctx context.Context) error {
	b, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}{Part: m.parts})
	if err == nil {
		_, _, err = m.c.call(ctx, http.MethodPost, m.key, url.Values{"uploadId": {m.id}}, nil, b)
	}
	return err
}

// abort drops the parts, also when ctx is done.
func (m *multipart) abort(ctx context.Context) {
	ctx, cancel := cleanup(ctx)
	defer cancel()
	_, _, _ = m.c.call(ctx, http.MethodDelete, m.key, url.Values{"uploadId": {m.id}}, nil, nil)
}
