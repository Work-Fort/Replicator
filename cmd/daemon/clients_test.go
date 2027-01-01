package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
)

// One token of auth.clients reads the status, stores a file and queues it, in
// the daemon as it is run. It is not a person, and other printers do not exist
// for it.
func TestUnifiedClientStatusUploadAndEnqueue(t *testing.T) {
	const cad, old = "cad-0123456789-0123456789-0123456789", "reader-0123456789-0123456789-0123456"
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.PrinterID, cfg.FakePrinters = "prt_real", []string{"prt_a"}
		cfg.Artifacts = config.ArtifactSettings{Dir: t.TempDir()}
		cfg.StatusReaders = []config.StatusReader{{Name: "cad", Token: config.NewSecret(old), Printers: []string{"prt_real"}}}
		cfg.Clients = []config.Client{{
			Name: "cad", Token: config.NewSecret(cad), Printers: []string{"prt_a"},
			Permissions: append([]string{domain.PermStatusRead, domain.PermArtifactsCreate, domain.PermArtifactsRead}, domain.QueuePermissions...),
		}}
	})
	send := func(token, method, path, contentType, body string, out proto.Message) (int, string) {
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
		return resp.StatusCode, string(b)
	}
	want := func(code int, method, path string, body any, out proto.Message) string {
		t.Helper()
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		got, text := send(cad, method, path, "application/json", string(b), out)
		if got != code {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, got, code, text)
		}
		return text
	}
	upload := func(printer string) (int, string) {
		t.Helper()
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		_ = w.WriteField("kind", "ARTIFACT_KIND_GCODE")
		if printer != "" {
			_ = w.WriteField("printer_id", printer)
		}
		f, _ := w.CreateFormFile("file", "part.gcode")
		_, _ = io.WriteString(f, "G28\n")
		_ = w.Close()
		return send(cad, http.MethodPost, "/v1/artifacts", w.FormDataContentType(), b.String(), nil)
	}

	printers := &replicatorv1.ListPrintersResponse{}
	want(200, http.MethodGet, "/v1/printers", nil, printers)
	if p := printers.GetPrinters(); len(p) != 1 || p[0].GetPrinterId() != "prt_a" {
		t.Errorf("printers %v", p)
	}
	want(200, http.MethodGet, "/v1/printers/prt_a/status", nil, nil)
	if code, text := upload("prt_a"); code != 201 {
		t.Fatalf("upload: %d: %s", code, text)
	}
	files := &replicatorv1.ListArtifactsResponse{}
	want(200, http.MethodGet, "/v1/artifacts", nil, files)
	if len(files.GetArtifacts()) != 1 {
		t.Fatalf("artifacts %v", files)
	}
	job := map[string]any{
		"printable_artifact_id": files.GetArtifacts()[0].GetArtifactId(),
		"options":               map[string]any{"bed_type": "Smooth Plate", "slot_map": []any{map[string]any{"tool": 0, "unit_id": 0, "slot_id": 0}}},
	}
	made := &replicatorv1.PrintJobResponse{}
	want(201, http.MethodPost, "/v1/printers/prt_a/jobs", job, made)
	id := made.GetJob().GetJobId()
	if by := made.GetJob().GetCreatedBy(); by != "static-client:cad" {
		t.Errorf("the job was made by %q", by)
	}
	want(200, http.MethodGet, "/v1/jobs/"+id, nil, nil)

	// It has every permission of the queue, and is still no person.
	for call, body := range map[string]any{
		"confirmation-challenge": nil,
		"confirm-start": map[string]any{
			"confirmation_token": "cft_guess", "bed_clear_confirmed": true, "expected_queue_version": "1", "expected_connection_generation": "1",
			"expected_printable_sha256": files.GetArtifacts()[0].GetSha256(), "expected_options_hash": made.GetJob().GetOptionsHash(),
		},
		"resume":             map[string]any{"expected_pause_generation": "1", "expected_connection_generation": "1"},
		"reconcile-dispatch": map[string]any{"printer_id": "prt_a", "outcome": notRunning},
	} {
		want(403, http.MethodPost, "/v1/jobs/"+id+"/"+call, body, nil)
	}

	// A printer it was not given is answered like one that does not exist.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/printers/%/status", nil},
		{http.MethodGet, "/v1/printers/%/jobs", nil},
		{http.MethodPost, "/v1/printers/%/jobs", job},
		{http.MethodPost, "/v1/printers/%/emergency-stop", nil},
	} {
		var answers []string
		for _, printer := range []string{"prt_real", "prt_none"} {
			text := want(404, tc.method, strings.Replace(tc.path, "%", printer, 1), tc.body, nil)
			answers = append(answers, strings.ReplaceAll(text, printer, "%"))
		}
		if answers[0] != answers[1] {
			t.Errorf("%s %s tells a printer that exists: %q", tc.method, tc.path, answers)
		}
	}
	for _, printer := range []string{"prt_real", "prt_none"} {
		if code, text := upload(printer); code != 404 {
			t.Errorf("upload for %s: %d: %s", printer, code, text)
		}
	}
	// Without "unassigned" it does not see the files of no printer, also its own.
	if code, text := upload(""); code != 201 {
		t.Errorf("upload for no printer: %d: %s", code, text)
	}
	want(200, http.MethodGet, "/v1/artifacts", nil, files)
	if len(files.GetArtifacts()) != 1 || files.GetArtifacts()[0].GetPrinterId() != "prt_a" {
		t.Errorf("artifacts %v", files)
	}
	// The rest of the API stays the operator's.
	want(403, http.MethodGet, "/v1/status", nil, nil)
	want(403, http.MethodGet, "/v1/files", nil, nil)

	// The status reader of the same name keeps its own printers.
	if code, _ := send(old, http.MethodGet, "/v1/printers/prt_real/status", "", "", nil); code != 200 {
		t.Errorf("the status reader: %d", code)
	}
	if code, _ := send(old, http.MethodGet, "/v1/printers/prt_a/status", "", "", nil); code != 404 {
		t.Errorf("the status reader at another printer: %d", code)
	}
	if slices.ContainsFunc([]string{cad, old}, func(s string) bool { return strings.Contains(d.log.String(), s) }) {
		t.Error("the log has a token")
	}
}
