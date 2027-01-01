package printer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func httpPort(t *testing.T, s *httptest.Server) int {
	t.Helper()
	_, p, err := net.SplitHostPort(strings.TrimPrefix(s.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

// httpOnlyClient builds a Client for the HTTP endpoints without MQTT.
func httpOnlyClient(t *testing.T, s *httptest.Server) *Client {
	o := Options{Host: "127.0.0.1", HTTPPort: httpPort(t, s), AccessCode: fakeCode}
	o.setDefaults()
	return &Client{opts: o, log: o.Logger}
}

type chunk struct {
	header http.Header
	body   []byte
}

func TestUpload(t *testing.T) {
	var mu sync.Mutex
	var chunks []chunk
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/upload" {
			http.Error(w, "bad", 404)
			return
		}
		b, _ := io.ReadAll(r.Body)
		h := r.Header.Clone()
		h.Set("X-Content-Length", strconv.FormatInt(r.ContentLength, 10))
		mu.Lock()
		chunks = append(chunks, chunk{h, b})
		mu.Unlock()
		_, _ = io.WriteString(w, `{"error_code":0}`)
	}))
	defer srv.Close()
	c := httpOnlyClient(t, srv)

	data := []byte("G28\nG1 X10 Y10\nM104 S200\n") // 25 bytes
	sum := md5.Sum(data)
	var progress []int64
	err := c.Upload(context.Background(), bytes.NewReader(data), "part.gcode", &domain.UploadOptions{
		ChunkSize: 10,
		Progress:  func(sent, total int64) bool { progress = append(progress, sent); return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 3 {
		t.Fatalf("%d chunks, want 3", len(chunks))
	}
	var got []byte
	ranges := []string{"bytes 0-9/25", "bytes 10-19/25", "bytes 20-24/25"}
	for i, ch := range chunks {
		h := ch.header
		for k, want := range map[string]string{
			"Content-Type":     "application/octet-stream",
			"Content-Range":    ranges[i],
			"X-File-Name":      "part.gcode",
			"X-File-Md5":       hex.EncodeToString(sum[:]),
			"X-Token":          fakeCode,
			"User-Agent":       "ElegooLink/1.0.6",
			"Accept":           "application/json",
			"X-Content-Length": strconv.Itoa(len(ch.body)),
		} {
			if h.Get(k) != want {
				t.Errorf("chunk %d %s = %q, want %q", i, k, h.Get(k), want)
			}
		}
		got = append(got, ch.body...)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("reassembled %q", got)
	}
	if fmt.Sprint(progress) != "[10 20 25]" {
		t.Errorf("progress %v", progress)
	}
}

func TestUploadFileAndCancel(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		_, _ = io.WriteString(w, `{"error_code":0}`)
	}))
	defer srv.Close()
	c := httpOnlyClient(t, srv)
	p := filepath.Join(t.TempDir(), "x.gcode")
	if err := os.WriteFile(p, bytes.Repeat([]byte("a"), 30), 0o644); err != nil {
		t.Fatal(err)
	}
	err := c.UploadFile(context.Background(), p, "", &domain.UploadOptions{ChunkSize: 10, Progress: func(int64, int64) bool { return false }})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("err = %v after %d chunks", err, n)
	}
	empty := filepath.Join(t.TempDir(), "e.gcode")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.UploadFile(context.Background(), empty, "", nil); err == nil {
		t.Error("empty upload should fail")
	}
}

func TestUploadErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		check  func(error) bool
	}{
		{200, `{"error_code":1000}`, func(err error) bool { return errors.Is(err, domain.ErrUnauthorized) }},
		{401, ``, func(err error) bool { return errors.Is(err, domain.ErrUnauthorized) }},
		{200, `{"error_code":9004}`, func(err error) bool { return IsCode(err, CodeMD5CheckFailed) }},
		{429, ``, func(err error) bool { var he *HTTPError; return errors.As(err, &he) && he.StatusCode == 429 }},
		{200, `{}`, func(err error) bool { return err != nil }},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		c := httpOnlyClient(t, srv)
		err := c.Upload(context.Background(), bytes.NewReader([]byte("x")), "a.gcode", nil)
		if !tc.check(err) {
			t.Errorf("status %d body %s: err = %v", tc.status, tc.body, err)
		}
		srv.Close()
	}
}

func TestSystemInfoAndDialFetchesSerial(t *testing.T) {
	var gotHeader, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/system/info" {
			http.NotFound(w, r)
			return
		}
		gotHeader, gotQuery = r.Header.Get("X-Token"), r.URL.Query().Get("X-Token")
		_, _ = io.WriteString(w, `{"error_code":0,"system_info":{"sn":"`+fakeSN+`"}}`)
	}))
	defer srv.Close()

	fp := newFakePrinter(t)
	c := dialFake(t, fp, func(o *Options) {
		o.SerialNumber = ""
		o.HTTPPort = httpPort(t, srv)
	})
	if c.SerialNumber() != fakeSN {
		t.Errorf("sn = %q", c.SerialNumber())
	}
	if gotHeader != fakeCode || gotQuery != fakeCode {
		t.Errorf("X-Token header %q query %q", gotHeader, gotQuery)
	}
}

func TestSystemInfoUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer srv.Close()
	_, err := httpOnlyClient(t, srv).SystemInfo(context.Background())
	if !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}

func TestDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/download/udisk" || r.URL.Query().Get("file_name") != "/a b.gcode" || r.URL.Query().Get("X-Token") != fakeCode {
			http.Error(w, r.URL.String(), 404)
			return
		}
		_, _ = io.WriteString(w, "G28\n")
	}))
	defer srv.Close()
	var buf bytes.Buffer
	n, err := httpOnlyClient(t, srv).Download(context.Background(), domain.StorageUDisk, "/a b.gcode", &buf)
	if err != nil || n != 4 || buf.String() != "G28\n" {
		t.Fatalf("n=%d err=%v body=%q", n, err, buf.String())
	}
}

var fakeJPEG = append([]byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3}, 0xFF, 0xD9)

func TestSnapshotMJPEG(t *testing.T) {
	closed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=boundarydonotcross")
		for i := 0; ; i++ {
			_, _ = fmt.Fprintf(w, "--boundarydonotcross\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(fakeJPEG))
			_, _ = w.Write(fakeJPEG)
			_, _ = io.WriteString(w, "\r\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				close(closed)
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}))
	defer srv.Close()

	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		m := Method(mi)
		if m == MethodGetLivingVideoURL {
			return map[string]any{"url": srv.URL + "/?action=stream"}
		}
		return nil
	})
	c := dialFake(t, fp, nil)
	img, err := c.Snapshot(context.Background())
	if err != nil || !bytes.Equal(img, fakeJPEG) {
		t.Fatalf("img=%x err=%v", img, err)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("stream not closed after the first frame")
	}
}

func TestFirstJPEGFallbacks(t *testing.T) {
	if b, err := firstJPEG("image/jpeg", bytes.NewReader(fakeJPEG)); err != nil || !bytes.Equal(b, fakeJPEG) {
		t.Errorf("single jpeg: %x %v", b, err)
	}
	stream := append([]byte("junk\r\n"), fakeJPEG...)
	if b, err := firstJPEG("application/octet-stream", bytes.NewReader(stream)); err != nil || !bytes.Equal(b, fakeJPEG) {
		t.Errorf("scan: %x %v", b, err)
	}
	if _, err := firstJPEG("text/plain", strings.NewReader("nope")); err == nil {
		t.Error("expected error")
	}
}

func TestRedactErr(t *testing.T) {
	err := redactErr(errors.New(`Get "http://h/system/info?X-Token=Ab3dEf": refused`), fakeCode)
	if strings.Contains(err.Error(), fakeCode) {
		t.Errorf("not redacted: %v", err)
	}
}

func TestDiscover(t *testing.T) {
	pc, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 2048)
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		got <- append([]byte(nil), buf[:n]...)
		reply := `{"id":0,"result":{"host_name":"Centauri Carbon 2 Combo","machine_model":"Centauri Carbon 2","sn":"` + fakeSN + `","token_status":1,"lan_status":1}}`
		_, _ = pc.WriteTo([]byte(reply), from)
		_, _ = pc.WriteTo([]byte(reply), from) // duplicate is merged
		_, _ = pc.WriteTo([]byte(`not json`), from)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	found, err := Discover(ctx, DiscoverOptions{Port: pc.LocalAddr().(*net.UDPAddr).Port, Targets: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if msg := <-got; string(msg) != discoveryMessage {
		t.Errorf("probe = %q", msg)
	}
	if len(found) != 1 {
		t.Fatalf("found %d", len(found))
	}
	want := DiscoveredPrinter{Host: "127.0.0.1", Name: "Centauri Carbon 2 Combo", Model: "Centauri Carbon 2",
		SerialNumber: fakeSN, AccessCodeRequired: true, LANOnly: true}
	if found[0] != want {
		t.Errorf("found %+v", found[0])
	}
}
