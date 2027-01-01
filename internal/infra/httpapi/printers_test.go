package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
	"github.com/Work-Fort/Replicator/internal/service"
)

const (
	readerToken   = "reader-token-0123456789-0123456789"
	operatorToken = "operator-token-0123456789-01234567"
)

// newPrinterAPI serves prt_a (printing) and prt_b (never reached), with a
// reader of prt_a and an operator.
func newPrinterAPI(t *testing.T) *httptest.Server {
	t.Helper()
	access, err := service.NewAccessControl(operatorToken, []service.StatusReader{{Name: "dashboard", Token: readerToken, Printers: []string{"prt_a"}}})
	if err != nil {
		t.Fatal(err)
	}
	reg := service.NewPrinterRegistry(access, time.Hour)
	a, b := service.NewStatusFeed(), service.NewStatusFeed()
	a.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "192.0.2.10", ClientID: "1_PC_1"})
	a.Observe(fakeprinter.Printing("bracket.gcode", 42))
	b.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: &domain.Error{Kind: domain.ErrUnauthorized, Msg: "192.0.2.11 with code Ab3dEf"}})
	for id, feed := range map[string]*service.StatusFeed{"prt_a": a, "prt_b": b} {
		if err := reg.Add(domain.PrinterInfo{ID: id, DisplayName: "Printer " + id, Driver: domain.DriverFake}, feed); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, Config{Version: "v-test", Feed: a, Printers: reg})
	mux.HandleFunc("GET /ui/health", HandleManifest("v-test", okHealth{}, UI{}))
	srv := httptest.NewServer(WithAccess(access, mux))
	t.Cleanup(srv.Close)
	return srv
}

// ask sends a request with a token and returns the answer and its body.
func ask(t *testing.T, srv *httptest.Server, method, path, token string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "192.0.2.") || strings.Contains(string(b), "Ab3dEf") {
		t.Errorf("%s %s holds an address or the access code: %s", method, path, b)
	}
	return resp, string(b)
}

// decode reads a body strictly: a field that is not of the contract fails.
func decode[M proto.Message](t *testing.T, body string, m M) M {
	t.Helper()
	if err := protojson.Unmarshal([]byte(body), m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

func TestPrinterStatusContract(t *testing.T) {
	srv := newPrinterAPI(t)
	resp, body := ask(t, srv, http.MethodGet, "/v1/printers/prt_a/status", operatorToken)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("HTTP %d %v", resp.StatusCode, resp.Header)
	}
	st := decode(t, body, &replicatorv1.PrinterStatusResponse{}).GetStatus()
	if st.GetPrinterId() != "prt_a" || st.GetDisplayName() != "Printer prt_a" || st.GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE ||
		st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_UP || st.GetLink().GetReason() != "" ||
		st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH ||
		st.GetObservedAt().AsTime().Before(st.GetLink().GetSince().AsTime()) ||
		st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_PRINTING || st.GetSubStatus() != 2075 ||
		st.GetBedTemp().GetCurrentC() != 59.8 || st.GetChamberTemp() != nil || st.GetProgress().GetRemainingSeconds() != 900 {
		t.Errorf("status %v", st)
	}
	var raw struct{ Status map[string]any }
	if err := json.Unmarshal([]byte(body), &raw); err != nil || raw.Status["printer_id"] != "prt_a" {
		t.Errorf("want snake_case: %v %s", err, body)
	}

	_, body = ask(t, srv, http.MethodGet, "/v1/printers/prt_b/status", operatorToken)
	st = decode(t, body, &replicatorv1.PrinterStatusResponse{}).GetStatus()
	if st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_DOWN || st.GetLink().GetReason() != "unauthorized" ||
		st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_UNAVAILABLE ||
		st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE || st.ObservedAt != nil || st.SubStatus != nil {
		t.Errorf("status %v", st)
	}
}

func TestPrinterScope(t *testing.T) {
	srv := newPrinterAPI(t)
	list := func(query, token string) *replicatorv1.ListPrintersResponse {
		t.Helper()
		resp, body := ask(t, srv, http.MethodGet, "/v1/printers"+query, token)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("HTTP %d %v %s", resp.StatusCode, resp.Header, body)
		}
		return decode(t, body, &replicatorv1.ListPrintersResponse{})
	}
	for _, q := range []string{"", "?page_size=0", "?page_size=1", "?page_size=200"} {
		if l := list(q, readerToken); len(l.GetPrinters()) != 1 || l.GetPrinters()[0].GetPrinterId() != "prt_a" || l.GetNextPageToken() != "" {
			t.Errorf("reader, %q: %v", q, l)
		}
	}
	first := list("?page_size=1", operatorToken)
	if second := list("?page_size=1&page_token="+first.GetNextPageToken(), operatorToken); first.GetNextPageToken() == "" ||
		len(second.GetPrinters()) != 1 || second.GetPrinters()[0].GetPrinterId() != "prt_b" || second.GetNextPageToken() != "" {
		t.Errorf("operator: %v, then %v", first, second)
	}
	for _, q := range []string{"?page_size=-1", "?page_size=201", "?page_size=x", "?page_size=99999999999", "?page_token=x", "?page_token=" + first.GetNextPageToken()} {
		if resp, body := ask(t, srv, http.MethodGet, "/v1/printers"+q, readerToken); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d %s, want 400", q, resp.StatusCode, body)
		}
	}

	if resp, _ := ask(t, srv, http.MethodGet, "/v1/printers/prt_a/status", readerToken); resp.StatusCode != http.StatusOK {
		t.Errorf("the granted printer: HTTP %d", resp.StatusCode)
	}
	// One that exists and one that does not: the same answer to the byte.
	r1, b1 := ask(t, srv, http.MethodGet, "/v1/printers/prt_b/status", readerToken)
	r2, b2 := ask(t, srv, http.MethodGet, "/v1/printers/prt_nonexistent/status", readerToken)
	r1.Header.Del("Date")
	r2.Header.Del("Date")
	h1, _ := json.Marshal(r1.Header)
	h2, _ := json.Marshal(r2.Header)
	if r1.StatusCode != http.StatusNotFound || r2.StatusCode != http.StatusNotFound || b1 != b2 || string(h1) != string(h2) {
		t.Errorf("not granted: HTTP %d %s %s\nunknown: HTTP %d %s %s", r1.StatusCode, h1, b1, r2.StatusCode, h2, b2)
	}
}

// What a status reader is refused: every write, as control, and every other
// read.
func TestStatusReaderGetsNothingElse(t *testing.T) {
	srv := newPrinterAPI(t)
	for _, tc := range []struct {
		method, path, token string
		status              int
		kind                string
	}{
		{http.MethodPost, "/v1/print/start", readerToken, 403, "control_denied"},
		{http.MethodPost, "/v1/printers/prt_a/status", readerToken, 403, "control_denied"},
		{http.MethodDelete, "/v1/printers/prt_a", readerToken, 403, "control_denied"},
		{http.MethodPut, "/v1/lifetime", readerToken, 403, "control_denied"},
		{http.MethodPost, "/v1/printers/prt_a/status", operatorToken, 403, "control_denied"},
		{http.MethodPost, "/v1/print/stop", operatorToken, 403, "control_denied"},
		{http.MethodGet, "/v1/status", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/info", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/files", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/timelapses", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/printers/../status", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/printers/%2e%2e/status", readerToken, 403, "access_denied"},
		{http.MethodGet, "/v1/printers", "", 401, "unauthenticated"},
		{http.MethodGet, "/v1/printers/prt_a/status", "wrong", 401, "unauthenticated"},
		{http.MethodGet, "/v1/status", "", 401, "unauthenticated"},
	} {
		resp, body := ask(t, srv, tc.method, tc.path, tc.token)
		if resp.StatusCode != tc.status || !strings.Contains(body, `"urn:replicator:error:`+tc.kind+`"`) {
			t.Errorf("%s %s: HTTP %d %s, want %d %s", tc.method, tc.path, resp.StatusCode, body, tc.status, tc.kind)
		}
	}
}

type okHealth struct{ domain.HealthChecker }

func (okHealth) Ping(context.Context) error { return nil }

func TestManifest(t *testing.T) {
	resp, body := ask(t, newPrinterAPI(t), http.MethodGet, "/ui/health", "")
	m := decode(t, body, &commonv1.ServiceManifest{})
	if resp.StatusCode != statusHeadless || m.GetName() != "replicator" || m.GetLabel() != "3D Printers" || m.GetRoute() != "/replicator" ||
		m.GetVersion() != "v-test" || m.GetStatus() != "ok" || len(m.GetEntityPrefixes()) != 0 {
		t.Errorf("HTTP %d %v", resp.StatusCode, m)
	}
}

// The token goes to the daemon, and not where a redirect leads.
func TestClientToken(t *testing.T) {
	var elsewhere string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(other.Close)
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	if _, err := NewClient(srv.URL).WithToken(readerToken).Printers(t.Context(), &replicatorv1.ListPrintersRequest{}); err != nil {
		t.Fatal(err)
	}
	if got != "Bearer "+readerToken || elsewhere != "" {
		t.Errorf("the daemon got %q, the other server %q", got, elsewhere)
	}
}
