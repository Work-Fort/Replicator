package driver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
)

const fileName = "attempt_01234567-89ab-4def-8123-456789abcdef.gcode"

func TestPublicAddr(t *testing.T) {
	for a, want := range map[string]bool{
		"1.1.1.1": true, "8.8.4.4": true, "172.32.0.1": true, "100.128.0.1": true, "2606:4700:4700::1111": true, "::ffff:1.1.1.1": true,
		"127.0.0.1": false, "127.9.9.9": false, "0.0.0.0": false, "0.1.2.3": false, "10.1.2.3": false, "172.16.0.1": false, "172.31.255.255": false,
		"192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "192.0.0.1": false, "192.0.2.1": false, "198.18.0.1": false, "198.51.100.1": false,
		"203.0.113.1": false, "224.0.0.1": false, "240.0.0.1": false, "255.255.255.255": false, "192.88.99.1": false,
		"::": false, "::1": false, "::ffff:127.0.0.1": false, "::ffff:192.168.1.1": false, "::192.168.1.1": false, "fe80::1": false, "fe80::1%eth0": false,
		"fd00::1": false, "fec0::1": false, "ff02::1": false, "64:ff9b::c0a8:101": false, "64:ff9b:1::1": false, "2002:c0a8:101::1": false, "2001::1": false,
		"2001:db8::1": false, "3fff::1": false, "100::1": false, "5f00::1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("publicAddr(%s) = %v, want %v", a, got, want)
		}
	}
}

// What a storage can answer, or lead to, that gives no file. What is trusted here is
// one storage at 127.0.0.1, which the user's own setting allows.
func TestFetch(t *testing.T) {
	const body = "G28\n"
	digest := sha256.Sum256([]byte(body))
	// A device on the user's network that nothing may get to.
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the device was asked for %s", r.URL)
		_, _ = io.WriteString(w, body)
	}))
	defer device.Close()
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"Authorization", "Cookie", "Referer", "X-Token", "Proxy-Authorization"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%s: the request has %s", r.URL.Path, h)
			}
		}
		http.SetCookie(w, &http.Cookie{Name: "a", Value: "b"})
		switch r.URL.Path {
		case "/file":
			_, _ = io.WriteString(w, body)
		case "/short":
			_, _ = io.WriteString(w, body[:2])
		case "/long":
			_, _ = io.WriteString(w, strings.Repeat(body, 1<<20))
		case "/other":
			_, _ = io.WriteString(w, "G29\n")
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, body)
		case "/partial":
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, body)
		case "/moved":
			http.Redirect(w, r, "/file?secret=1", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/device":
			http.Redirect(w, r, device.URL+"/file", http.StatusFound)
		case "/metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
		case "/scheme":
			w.Header().Set("Location", "file:///etc/passwd")
			w.WriteHeader(http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer storage.Close()
	t.Setenv("HTTP_PROXY", device.URL)
	opts := FetchOptions{Dir: t.TempDir(), TrustedStorage: []string{strings.TrimPrefix(storage.URL, "http://")}}
	command := func(link string) *replicatorv1.BridgeUploadCommand {
		return &replicatorv1.BridgeUploadCommand{
			AttemptId: strings.TrimSuffix(fileName, ".gcode"), Filename: fileName, PrintableSha256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(body)), DownloadUrl: link,
		}
	}
	for path, want := range map[string]string{
		"/file?secret=1": "", "/moved?secret=1": "",
		"/short": CodeDownload, "/long": CodeDigest, "/other": CodeDigest, "/gzip": CodeDownload, "/partial": CodeDownload, "/none": CodeDownload,
		"/loop": CodeDownload, "/scheme": CodeDownload, "/device": CodeUntrusted, "/metadata": CodeUntrusted,
	} {
		f, err := Fetch(t.Context(), command(storage.URL+path), opts)
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v", path, err)
				continue
			}
			if b, _ := io.ReadAll(f); string(b) != body {
				t.Errorf("%s: %q", path, b)
			}
			if err := f.Close(); err != nil {
				t.Error(err)
			}
			continue
		}
		var ns *NotSentError
		if f != nil || !errors.As(err, &ns) || ns.code != want || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "169.254") {
			t.Errorf("%s: %v, want %s", path, err, want)
		}
	}
	for name, change := range map[string]func(*replicatorv1.BridgeUploadCommand){
		"path in the name": func(c *replicatorv1.BridgeUploadCommand) { c.Filename = "../" + c.Filename },
		"no attempt":       func(c *replicatorv1.BridgeUploadCommand) { c.AttemptId, c.Filename = "", ".gcode" },
		"no digest":        func(c *replicatorv1.BridgeUploadCommand) { c.PrintableSha256 = "" },
		"capital digest":   func(c *replicatorv1.BridgeUploadCommand) { c.PrintableSha256 = strings.Repeat("A", 64) },
		"no size":          func(c *replicatorv1.BridgeUploadCommand) { c.SizeBytes = 0 },
		"no link":          func(c *replicatorv1.BridgeUploadCommand) { c.DownloadUrl = "" },
		"file link":        func(c *replicatorv1.BridgeUploadCommand) { c.DownloadUrl = "file:///etc/passwd" },
		"password": func(c *replicatorv1.BridgeUploadCommand) {
			c.DownloadUrl = strings.Replace(storage.URL, "://", "://a:b@", 1) + "/file"
		},
	} {
		c := command(storage.URL + "/file")
		change(c)
		var ns *NotSentError
		if f, err := Fetch(t.Context(), c, opts); f != nil || !errors.As(err, &ns) || ns.code != CodeInvalidCommand {
			t.Errorf("%s: %v, want %s", name, err, CodeInvalidCommand)
		}
	}
	if left, _ := os.ReadDir(opts.Dir); len(left) != 0 {
		t.Errorf("files are left: %v", left)
	}
}
