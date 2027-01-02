// SPDX-License-Identifier: Apache-2.0

// Package s3test is an S3-compatible storage for tests, in memory. It checks every
// signature with code of its own, and is as strict as the real ones about parts.
package s3test

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the storage has, and who may use it.
const (
	Bucket    = "fort-files"
	Region    = "auto"
	KeyID     = "test-key-id"
	SecretKey = "test-secret-key"
)

const minPart = 5 << 20

// Object is a stored object.
type Object struct {
	Body     []byte
	Modified time.Time
}

// Server is the storage. Its bucket is in the path.
type Server struct {
	URL string

	t        testing.TB
	mu       sync.Mutex
	objects  map[string]Object
	uploads  map[string]map[int][]byte
	next     int
	requests []string
	fail     func(r *http.Request) (status int, code string)
}

// New starts a storage with an empty bucket.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, objects: map[string]Object{}, uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Put stores an object that was last changed at a time.
func (s *Server) Put(key string, body []byte, modified time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = Object{body, modified}
}

// Keys are the names of the objects, sorted.
func (s *Server) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.objects))
}

// Get is the content of an object, nil if there is none.
func (s *Server) Get(key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objects[key].Body
}

// Uploads is how many uploads in parts are neither completed nor aborted.
func (s *Server) Uploads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

// Requests are the requests so far: the method, the name of the object and, after a
// "?", the parameters that say what is asked for.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Fail has f answer in the storage's place, where its status is not 0. A status of 200
// is an error that follows after the storage had begun to answer.
func (s *Server) Fail(f func(r *http.Request) (status int, code string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = f
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "%s<Error><Code>%s</Code><Message>no</Message></Error>", xml.Header, code)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the client went away
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	note := r.Method + " " + key
	for _, p := range []string{"uploads", "partNumber", "list-type"} {
		if q.Has(p) {
			note += "?" + p
		}
	}
	s.requests = append(s.requests, note)
	if s.fail != nil {
		if status, code := s.fail(r); status != 0 {
			refuse(w, status, code)
			return
		}
	}
	if why := check(r, body); why != "" {
		refuse(w, http.StatusForbidden, why)
		return
	}
	if bucket != Bucket {
		refuse(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	upload, known := s.uploads[q.Get("uploadId")]
	if q.Has("uploadId") && !known {
		refuse(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	switch {
	case r.Method == http.MethodGet && q.Get("list-type") == "2":
		s.list(w, q)
	case r.Method == http.MethodGet:
		s.get(w, r, key)
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.next++
		id := "upload-" + strconv.Itoa(s.next)
		s.uploads[id] = map[int][]byte{}
		_, _ = fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == http.MethodPost && known:
		s.complete(w, q.Get("uploadId"), key, body)
	case r.Method == http.MethodDelete && known:
		delete(s.uploads, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		source := r.Header.Get("X-Amz-Copy-Source")
		if source != "" {
			o, ok := s.objects[strings.TrimPrefix(source, "/"+Bucket+"/")]
			if !ok {
				refuse(w, http.StatusNotFound, "NoSuchKey")
				return
			}
			body = o.Body
			if rng := r.Header.Get("X-Amz-Copy-Source-Range"); rng != "" {
				var from, to int
				if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &from, &to); err != nil || from > to || to >= len(body) {
					refuse(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
					return
				}
				body = body[from : to+1]
			}
		}
		if known {
			n, _ := strconv.Atoi(q.Get("partNumber"))
			upload[n] = body
		} else {
			s.objects[key] = Object{body, time.Now()}
		}
		if source == "" {
			w.Header().Set("ETag", etag(body))
			return
		}
		_, _ = fmt.Fprintf(w, "%s<CopyResult><ETag>%s</ETag></CopyResult>", xml.Header, strings.ReplaceAll(etag(body), `"`, "&quot;"))
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func etag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key string) {
	o, ok := s.objects[key]
	if !ok {
		refuse(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "binary/octet-stream")
	for name, values := range r.URL.Query() {
		if name, ok := strings.CutPrefix(name, "response-"); ok {
			h.Set(name, values[0])
		}
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(o.Body))
}

// list answers with one object per page.
func (s *Server) list(w http.ResponseWriter, q url.Values) {
	type object struct {
		Key          string
		LastModified string
	}
	page := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Contents              []object
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
	}{}
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		if !strings.HasPrefix(key, q.Get("prefix")) || key <= q.Get("continuation-token") {
			continue
		}
		if len(page.Contents) == 1 {
			page.IsTruncated, page.NextContinuationToken = true, page.Contents[0].Key
			break
		}
		page.Contents = append(page.Contents, object{key, s.objects[key].Modified.UTC().Format(time.RFC3339)})
	}
	_ = xml.NewEncoder(w).Encode(page)
}

func (s *Server) complete(w http.ResponseWriter, id, key string, body []byte) {
	var in struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	if err := xml.Unmarshal(body, &in); err != nil || len(in.Part) == 0 {
		refuse(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	var all []byte
	for i, p := range in.Part {
		b, ok := s.uploads[id][p.PartNumber]
		last := i == len(in.Part)-1
		switch {
		case !ok || p.PartNumber != i+1 || p.ETag != etag(b):
			refuse(w, http.StatusBadRequest, "InvalidPart")
			return
		case !last && (len(b) < minPart || len(b) != len(s.uploads[id][1])), len(b) > len(s.uploads[id][1]):
			refuse(w, http.StatusBadRequest, "EntityTooSmall")
			return
		}
		all = append(all, b...)
	}
	s.objects[key] = Object{all, time.Now()}
	delete(s.uploads, id)
	_, _ = fmt.Fprintf(w, "<CompleteMultipartUploadResult><Key>%s</Key></CompleteMultipartUploadResult>", key)
}

// check returns the code of what is wrong with a request's signature, or "".
func check(r *http.Request, body []byte) string {
	q := r.URL.Query()
	var credential, signed, signature, at, sum string
	if auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 "); ok {
		for _, f := range strings.Split(auth, ", ") {
			switch k, v, _ := strings.Cut(f, "="); k {
			case "Credential":
				credential = v
			case "SignedHeaders":
				signed = v
			case "Signature":
				signature = v
			}
		}
		at, sum = r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256")
		if have := sha256.Sum256(body); sum != hex.EncodeToString(have[:]) {
			return "XAmzContentSHA256Mismatch"
		}
		for name := range r.Header {
			if name = strings.ToLower(name); strings.HasPrefix(name, "x-amz-") && !slices.Contains(strings.Split(signed, ";"), name) {
				return "AccessDenied"
			}
		}
	} else {
		credential, signed, signature = q.Get("X-Amz-Credential"), q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature")
		at, sum = q.Get("X-Amz-Date"), "UNSIGNED-PAYLOAD"
		q.Del("X-Amz-Signature")
	}
	made, err := time.Parse("20060102T150405Z", at)
	if err != nil {
		return "AccessDenied"
	}
	life := 15 * time.Minute
	if s := q.Get("X-Amz-Expires"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 604800 {
			return "AuthorizationQueryParametersError"
		}
		life = time.Duration(n) * time.Second
	}
	if age := time.Since(made); age >= life || age < -15*time.Minute {
		return "AccessDenied"
	}
	scope := made.Format("20060102") + "/" + Region + "/s3/aws4_request"
	if credential != KeyID+"/"+scope {
		return "InvalidAccessKeyId"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%s\n", r.Method, r.URL.EscapedPath())
	var params []string
	for k, values := range q {
		for _, v := range values {
			params = append(params, strings.ReplaceAll(url.QueryEscape(k)+"="+url.QueryEscape(v), "+", "%20"))
		}
	}
	slices.SortFunc(params, cmp.Compare[string])
	b.WriteString(strings.Join(params, "&") + "\n")
	for _, name := range strings.Split(signed, ";") {
		v := r.Header.Get(name)
		if name == "host" {
			v = r.Host
		}
		b.WriteString(name + ":" + v + "\n")
	}
	fmt.Fprintf(&b, "\n%s\n%s", signed, sum)
	request := sha256.Sum256([]byte(b.String()))
	key := []byte("AWS4" + SecretKey)
	for _, part := range append(strings.Split(scope, "/"), "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(request[:])) {
		m := hmac.New(sha256.New, key)
		_, _ = m.Write([]byte(part))
		key = m.Sum(nil)
	}
	if hex.EncodeToString(key) != signature {
		return "SignatureDoesNotMatch"
	}
	return ""
}
