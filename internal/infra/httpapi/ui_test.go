package httpapi

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"testing/fstest"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

func uiFiles() fstest.MapFS {
	return fstest.MapFS{
		"index.html":       {Data: []byte("<p>page</p>")},
		"remoteEntry.js":   {Data: []byte("entry")},
		"assets/a-1234.js": {Data: []byte("asset")},
	}
}

// newUIServer serves the UI in front of an API that wants a token.
func newUIServer(t *testing.T, files fs.FS, health domain.HealthChecker) *httptest.Server {
	t.Helper()
	access, err := service.NewAccessControl(operatorToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	ui := NewUI(files)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ui/health", HandleManifest("v-test", health, ui))
	mux.HandleFunc("/", handleUnrouted)
	srv := httptest.NewServer(ui.Serve(WithAccess(access, mux)))
	t.Cleanup(srv.Close)
	return srv
}

func TestUIFiles(t *testing.T) {
	const immutable = "public, max-age=31536000, immutable"
	with, without := newUIServer(t, uiFiles(), okHealth{}), newUIServer(t, nil, okHealth{})
	for _, tc := range []struct {
		srv          *httptest.Server
		method, path string
		status       int
		body, cache  string
	}{
		{with, http.MethodGet, "/ui/remoteEntry.js", http.StatusOK, "entry", "no-store"},
		{with, http.MethodGet, "/ui/assets/a-1234.js", http.StatusOK, "asset", immutable},
		{with, http.MethodHead, "/ui/assets/a-1234.js", http.StatusOK, "", immutable},
		{with, http.MethodGet, "/ui/", http.StatusOK, "<p>page</p>", "no-cache"},
		// What is missing is never kept, and no folder is listed.
		{with, http.MethodGet, "/ui/assets/b-5678.js", http.StatusNotFound, "", "no-store"},
		{with, http.MethodGet, "/ui/assets/", http.StatusNotFound, "", "no-store"},
		{with, http.MethodGet, "/ui/assets", http.StatusNotFound, "", "no-store"},
		{with, http.MethodGet, "/ui/%2e%2e/go.mod", http.StatusNotFound, "", "no-store"},
		// Everything else still needs a token, with or without a UI.
		{with, http.MethodPost, "/ui/remoteEntry.js", http.StatusUnauthorized, "", ""},
		{with, http.MethodGet, "/v1/printers", http.StatusUnauthorized, "", ""},
		{with, http.MethodGet, "/uix", http.StatusUnauthorized, "", ""},
		{without, http.MethodGet, "/ui/remoteEntry.js", http.StatusUnauthorized, "", ""},
	} {
		resp, body := ask(t, tc.srv, tc.method, tc.path, "")
		if resp.StatusCode != tc.status || (tc.body != "" && body != tc.body) || (tc.cache != "" && resp.Header.Get("Cache-Control") != tc.cache) {
			t.Errorf("%s %s: HTTP %d, Cache-Control %q, %q", tc.method, tc.path, resp.StatusCode, resp.Header.Get("Cache-Control"), body)
		}
	}
}

func TestUIManifest(t *testing.T) {
	changed := uiFiles()
	changed["assets/a-1234.js"] = &fstest.MapFile{Data: []byte("other")}
	sick := newHealthChecker(errors.New("no database"))
	hashes := map[string]string{}
	for _, tc := range []struct {
		name   string
		files  fs.FS
		health domain.HealthChecker
		status int
		hash   bool
	}{
		{"ui", uiFiles(), okHealth{}, http.StatusOK, true},
		{"changed", changed, okHealth{}, http.StatusOK, true},
		{"unhealthy", uiFiles(), sick, http.StatusServiceUnavailable, true},
		{"headless", nil, okHealth{}, statusHeadless, false},
		{"nothing built", fstest.MapFS{"index.html": {}}, okHealth{}, statusHeadless, false},
	} {
		resp, body := ask(t, newUIServer(t, tc.files, tc.health), http.MethodGet, "/ui/health", "")
		m := decode(t, body, &commonv1.ServiceManifest{})
		hashes[tc.name] = m.GetUiHash()
		if resp.StatusCode != tc.status || (m.UiHash != nil) != tc.hash || resp.Header.Get("Cache-Control") != "no-store" ||
			m.GetName() != "replicator" || m.GetRoute() != "/replicator" || len(m.GetEntityPrefixes()) != 0 {
			t.Errorf("%s: HTTP %d %s", tc.name, resp.StatusCode, body)
		}
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(hashes["ui"]) || hashes["ui"] == hashes["changed"] || hashes["ui"] != hashes["unhealthy"] {
		t.Errorf("hashes %v", hashes)
	}
}
