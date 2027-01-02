//go:build linux

package e2e_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The tokens of the artifact clients.
const (
	makerToken  = "e2e-maker-0123456789-0123456789-012"
	viewerToken = "e2e-viewer-0123456789-0123456789-01"
)

// sendAs sends a request as the holder of token and wants the status. out, if
// not nil, gets the answer.
func (d *daemon) sendAs(token, method, path, contentType, body string, want int, out proto.Message) string {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, d.url+path, strings.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	resp, err := httpClient.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		d.t.Fatalf("%s %s: HTTP %d %s, want %d", method, path, resp.StatusCode, b, want)
	}
	if out != nil {
		if err := protojson.Unmarshal(b, out); err != nil {
			d.t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
	return string(b)
}

// upload stores a file, which must be answered with want.
func (d *daemon) upload(token, kind, printer, name, content string, want int) *replicatorv1.Artifact {
	d.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("kind", "ARTIFACT_KIND_"+kind)
	if printer != "" {
		_ = w.WriteField("printer_id", printer)
	}
	f, err := w.CreateFormFile("file", name)
	if err != nil {
		d.t.Fatal(err)
	}
	_, _ = io.WriteString(f, content)
	_ = w.Close()
	if want != http.StatusCreated {
		d.sendAs(token, http.MethodPost, "/v1/artifacts", w.FormDataContentType(), b.String(), want, nil)
		return nil
	}
	var out replicatorv1.ArtifactResponse
	d.sendAs(token, http.MethodPost, "/v1/artifacts", w.FormDataContentType(), b.String(), want, &out)
	return out.GetArtifact()
}

func (d *daemon) link(token, id string) string {
	d.t.Helper()
	var l replicatorv1.DownloadLinkResponse
	d.sendAs(token, http.MethodPost, "/v1/artifacts/"+id+"/download-link", "application/json", "{}", http.StatusOK, &l)
	return strings.TrimPrefix(l.GetUrl(), d.url)
}

// TestArtifacts: a file goes in, is seen by who may see it, comes back over
// its link, survives a restart together with the link, and is gone when it is
// deleted. None of it reaches the printer, and no token or link the log.
func TestArtifacts(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"fs", "db"} {
		t.Run(backend, func(t *testing.T) { t.Parallel(); testArtifacts(t, backend) })
	}
}

func testArtifacts(t *testing.T, backend string) {
	fp := newPrinter(t, statusIdle)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_PRINTER_ID", "prt_real", "REPLICATOR_FAKE_PRINTERS", "prt_a",
		"REPLICATOR_LOG_LEVEL", "debug", "REPLICATOR_ARTIFACT_LINK_TTL", "600", "REPLICATOR_ARTIFACT_BACKEND", backend)
	sb.writeSecrets(fmt.Sprintf(`operator:
  token: %s
artifact:
  clients:
    maker:
      token: %s
      permissions: [replicator:artifacts:create, replicator:artifacts:read, replicator:artifacts:delete]
      printers: [prt_real, unassigned]
    viewer:
      token: %s
      permissions: [replicator:artifacts:read]
      printers: [prt_real]
`, operatorToken, makerToken, viewerToken))
	d := startDaemon(t, sb)
	const gcode = "; a part\nG28\nG1 X1\n"
	part := d.upload(makerToken, "GCODE", "prt_real", "part.gcode", gcode, http.StatusCreated)
	own := d.upload(makerToken, "MODEL_STEP", "", "part.step", "ISO-10303-21;\n", http.StatusCreated)
	if part.GetContentType() != "text/x.gcode" || part.GetPrinterId() != "prt_real" || own.PrinterId != nil || own.GetCreatedBy() != "client:maker" {
		t.Errorf("stored %v and %v", part, own)
	}
	d.upload(makerToken, "GCODE", "prt_other", "part.gcode", gcode, http.StatusNotFound)
	d.upload(operatorToken, "GCODE", "prt_other", "part.gcode", gcode, http.StatusNotFound)
	d.upload(viewerToken, "GCODE", "prt_real", "part.gcode", gcode, http.StatusForbidden)

	var list replicatorv1.ListArtifactsResponse
	d.sendAs(viewerToken, http.MethodGet, "/v1/artifacts", "", "", http.StatusOK, &list)
	if len(list.GetArtifacts()) != 1 || !proto.Equal(list.GetArtifacts()[0], part) {
		t.Errorf("the viewer's list: %v", &list)
	}
	d.sendAs(viewerToken, http.MethodGet, "/v1/artifacts/"+own.GetArtifactId(), "", "", http.StatusNotFound, nil)
	d.sendAs(viewerToken, http.MethodDelete, "/v1/artifacts/"+part.GetArtifactId(), "", "", http.StatusForbidden, nil)
	d.sendAs(viewerToken, http.MethodPost, "/v1/print/start", "application/json", `{"file":"part.gcode"}`, http.StatusForbidden, nil)

	link := d.link(viewerToken, part.GetArtifactId())
	fetch := func(want int) {
		t.Helper()
		r := d.get(link)
		if r.status != want || (want == http.StatusOK) != (r.body == gcode) {
			t.Errorf("the link: HTTP %d %q, want %d", r.status, r.body, want)
		}
		if want == http.StatusOK && (r.header.Get("Content-Type") != "text/x.gcode" || r.header.Get("Content-Disposition") != "attachment; filename=part.gcode" ||
			r.header.Get("Cache-Control") != "private, no-store" || r.header.Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("the link: headers %v", r.header)
		}
	}
	fetch(http.StatusOK)
	fetch(http.StatusOK)
	d.down()
	first := d
	d = d.up()
	fetch(http.StatusOK)

	usage := func(token string) *commonv1.StorageUsage {
		t.Helper()
		var u commonv1.StorageUsage
		d.sendAs(token, http.MethodGet, "/v1/storage/usage", "", "", http.StatusOK, &u)
		return &u
	}
	if u := usage(viewerToken); !u.GetFortTotalsWithheld() || u.FortTotals != nil || len(u.GetBuckets()) != 1 || u.GetVisibleLiveBytes() != int64(len(gcode)) || u.GetBuckets()[0].EstimatedReclaimableBytes != nil {
		t.Errorf("the viewer's usage: %v", u)
	}
	if u := usage(operatorToken); u.GetFortTotals().GetLiveBytes() != int64(len(gcode)+len("ISO-10303-21;\n")) || len(u.GetBuckets()) != 2 || u.GetFortTotals().LockedBackupBytes != nil {
		t.Errorf("the operator's usage: %v", u)
	}

	d.sendAs(makerToken, http.MethodDelete, "/v1/artifacts/"+part.GetArtifactId(), "", "", http.StatusNoContent, nil)
	fetch(http.StatusForbidden)
	dir := filepath.Join(sb.env["XDG_STATE_HOME"], "replicator", "artifacts")
	files, err := filepath.Glob(filepath.Join(dir, "gcode", "*"))
	if err != nil || len(files) != 0 {
		t.Errorf("files left: %v, %v", files, err)
	}
	if _, err := os.Stat(dir); (err == nil) != (backend == "fs") {
		t.Errorf("the directory of the files: %v", err)
	}
	d.stopClean()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	log := first.stdoutText() + first.stderrText() + d.stdoutText() + d.stderrText()
	for _, secret := range []string{operatorToken, makerToken, viewerToken, u.Query().Get("signature"), u.Path} {
		if strings.Contains(log, secret) {
			t.Errorf("a token or a link is in the log:\n%s", log)
		}
	}
	fp.wantOnlyReads()
}

// TestArtifactLimits: links end when they are to, and the timelapses are kept
// to their limit, in a directory of their own, while the models stay.
func TestArtifactLimits(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "files")
	sb := newSandbox(t).usePrinter(newPrinter(t, statusIdle)).set("REPLICATOR_ARTIFACT_LINK_TTL", "1", "REPLICATOR_ARTIFACT_DIR", dir,
		"REPLICATOR_ARTIFACT_TIMELAPSE_MAX_SIZE", "1")
	d := startDaemon(t, sb)
	model := d.upload("", "MODEL_STL", "", "a.stl", strings.Repeat("m", 700<<10), http.StatusCreated)
	link := d.link("", model.GetArtifactId())
	eventually(t, "the link to end", func() bool { return d.get(link).status == http.StatusForbidden })

	old := d.upload("", "TIMELAPSE", "", "1.mp4", strings.Repeat("a", 600<<10), http.StatusCreated)
	time.Sleep(time.Millisecond) // a later time of creation
	d.upload("", "TIMELAPSE", "", "2.mp4", strings.Repeat("b", 600<<10), http.StatusCreated)
	d.sendAs("", http.MethodGet, "/v1/artifacts/"+old.GetArtifactId(), "", "", http.StatusNotFound, nil)
	d.sendAs("", http.MethodGet, "/v1/artifacts/"+model.GetArtifactId(), "", "", http.StatusOK, nil)
	d.upload("", "TIMELAPSE", "", "3.mp4", strings.Repeat("c", 1100<<10), http.StatusRequestEntityTooLarge)
	for area, want := range map[string]int{"models": 1, "gcode": 0, "timelapses": 1, "snapshots": 0, "staging": 0} {
		if des, err := os.ReadDir(filepath.Join(dir, area)); err != nil || len(des) != want {
			t.Errorf("%s: %d files, %v; want %d", area, len(des), err, want)
		}
	}
	d.stopClean()
}
