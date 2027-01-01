package daemon

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

// The grants of auth.oidc decide what a caller of the issuer may do at every
// kind of route, in the daemon as it is run. "*" is every person and nobody else.
func TestOIDCGrantsScopeStatusArtifactsStorageAndQueue(t *testing.T) {
	iss := oidctest.New(t)
	all := []string{"*"}
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.PrinterID, cfg.FakePrinters = "prt_real", []string{"prt_a"}
		cfg.Artifacts = config.ArtifactSettings{Dir: t.TempDir()}
		// The subjects of these are not those of the issuer.
		cfg.StatusReaders = []config.StatusReader{{Name: "dashboard", Token: config.NewSecret("reader-0123456789-0123456789-0123456"), Printers: []string{"prt_real"}}}
		cfg.OIDC = config.OIDCSettings{Issuer: iss.URL, Grants: []config.OIDCGrant{
			{Subject: "*", Printers: []string{"prt_a"}, Permissions: []string{domain.PermStatusRead}},
			{Subject: "usr_owner", Printers: []string{"*", "unassigned"}, Permissions: all},
			{Subject: "usr_printers", Printers: all, Permissions: all},
			{Subject: "usr_loose", Printers: []string{"unassigned"}, Permissions: []string{domain.PermArtifactsRead}},
			{Subject: "agent-7", Printers: []string{"prt_real"}, Permissions: []string{domain.PermStatusRead, domain.PermArtifactsRead, domain.PermQueueRead}},
		}}
	})
	token := func(sub, kind string) string {
		if kind == "" {
			return iss.Sign("ed", oidctest.Claims{"sub": sub})
		}
		return iss.Sign("ed", oidctest.Claims{"sub": sub, "type": kind})
	}
	do := func(token, method, path, contentType, body string, out proto.Message) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, d.url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode < 300 && out != nil {
			if err := protojson.Unmarshal(b, out); err != nil {
				t.Fatalf("%s: %v in %s", path, err, b)
			}
		}
		return resp.StatusCode
	}
	upload := func(token, printer string) int {
		t.Helper()
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		_ = w.WriteField("kind", "ARTIFACT_KIND_GCODE")
		if printer != "" {
			_ = w.WriteField("printer_id", printer)
		}
		f, _ := w.CreateFormFile("file", "part"+printer+".gcode")
		_, _ = io.WriteString(f, "G28\n")
		_ = w.Close()
		return do(token, http.MethodPost, "/v1/artifacts", w.FormDataContentType(), b.String(), nil)
	}
	owner := token("usr_owner", "user")
	for _, printer := range []string{"", "prt_real", "prt_a"} {
		if code := upload(owner, printer); code != http.StatusCreated {
			t.Fatalf("upload for %q: %d\n%s", printer, code, d.log)
		}
	}
	if code := upload(token("usr_loose", "user"), ""); code != http.StatusForbidden {
		t.Errorf("an upload with the permission to read only: %d", code)
	}

	const none, real, sim = "", "prt_real", "prt_a"
	for _, tc := range []struct {
		name, token string
		status      []string // printers whose status it reads
		files       []string // printers whose files it reads, "" for none
		queues      []string
		totals      bool
	}{
		{"owner", owner, []string{sim, real}, []string{none, sim, real}, []string{sim, real}, true},
		{"all printers", token("usr_printers", ""), []string{sim, real}, []string{sim, real}, []string{sim, real}, true},
		{"files of no printer", token("usr_loose", "user"), []string{sim}, []string{none}, nil, false},
		{"any other person", token("usr_new", ""), []string{sim}, nil, nil, false},
		{"named agent", token("agent-7", "agent"), []string{real}, []string{real}, []string{real}, false},
		{"other agent", token("agent-8", "agent"), nil, nil, nil, false},
		{"service", token("svc-1", "service"), nil, nil, nil, false},
		{"client", token("client-bot", ""), nil, nil, nil, false},
		{"the subject of the operator", token("operator", "service"), nil, nil, nil, false},
		{"the subject of a status reader", token("reader:dashboard", "service"), nil, nil, nil, false},
		{"called *", token("*", "service"), nil, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			same := func(what string, got, want []string) {
				t.Helper()
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s: %q, want %q", what, got, want)
				}
			}
			var got []string
			printers := &replicatorv1.ListPrintersResponse{}
			if code := do(tc.token, http.MethodGet, "/v1/printers", "", "", printers); code != http.StatusOK {
				t.Errorf("printers: %d", code)
			}
			for _, p := range printers.GetPrinters() {
				got = append(got, p.GetPrinterId())
			}
			same("printers", got, tc.status)

			var status, queues []string
			for _, id := range []string{sim, real} {
				if do(tc.token, http.MethodGet, "/v1/printers/"+id+"/status", "", "", nil) == http.StatusOK {
					status = append(status, id)
				}
				if do(tc.token, http.MethodGet, "/v1/printers/"+id+"/jobs", "", "", nil) == http.StatusOK {
					queues = append(queues, id)
				}
			}
			same("status", status, tc.status)
			same("queues", queues, tc.queues)

			files := &replicatorv1.ListArtifactsResponse{}
			if code := do(tc.token, http.MethodGet, "/v1/artifacts", "", "", files); code != http.StatusOK && len(tc.files) > 0 {
				t.Errorf("artifacts: %d", code)
			}
			got = nil
			for _, a := range files.GetArtifacts() {
				got = append(got, a.GetPrinterId())
			}
			same("artifacts", got, tc.files)

			usage := &commonv1.StorageUsage{}
			if code := do(tc.token, http.MethodGet, "/v1/storage/usage", "", "", usage); code != http.StatusOK && len(tc.files) > 0 {
				t.Errorf("storage usage: %d", code)
			}
			if len(usage.GetBuckets()) != len(tc.files) || (usage.GetFortTotals() != nil) != tc.totals {
				t.Errorf("storage usage %v, want %d buckets and totals: %v", usage, len(tc.files), tc.totals)
			}
			// Nothing gives the rest of the API to anybody but the operator.
			if code := do(tc.token, http.MethodGet, "/v1/status", "", "", nil); code != http.StatusForbidden {
				t.Errorf("the old status: %d", code)
			}
		})
	}
	// With an issuer alone, a token is needed too.
	if code := do("", http.MethodGet, "/v1/printers", "", "", nil); code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", code)
	}
	if strings.Contains(d.log.String(), owner) || strings.Contains(d.log.String(), strings.Split(owner, ".")[2]) {
		t.Error("the log has a token")
	}
}
