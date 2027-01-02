// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"archive/zip"
	"bytes"
	"io"
	"io/fs"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifacts3/s3test"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

// guardDisk has every place that the daemon could write to unasked be an empty
// directory where nothing can be written: the home, configuration, state and temporary
// directories and the working directory. The function it returns fails the test if
// anything was made there, also if it is gone again, and also where the tests run as
// root, whom the mode does not stop.
func guardDisk(t *testing.T) (check func()) {
	t.Helper()
	root := t.TempDir() // before TMPDIR is set: later ones are made beside it
	long := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	dirs := []string{root}
	for name, env := range map[string]string{"home": "HOME", "config": "XDG_CONFIG_HOME", "state": "XDG_STATE_HOME", "tmp": "TMPDIR", "work": ""} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if dirs = append(dirs, dir); env != "" {
			t.Setenv(env, dir)
		}
	}
	t.Chdir(filepath.Join(root, "work"))
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) }) // so that it can be removed
	for _, dir := range slices.Backward(dirs) {
		if err := os.Chtimes(dir, long, long); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() == 0 {
			continue
		}
		if f, err := os.CreateTemp(dir, "probe-*"); err == nil {
			_ = f.Close()
			t.Fatalf("%s can be written to", dir)
		}
	}
	return func() {
		t.Helper()
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !slices.Contains(dirs, path) {
				t.Errorf("the daemon made %s", path)
				return nil
			}
			fi, err := d.Info()
			if err == nil && !fi.ModTime().Equal(long) {
				t.Errorf("the daemon made or removed something in %s", path)
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
}

// cloudS3 is the configuration of a bucket.
func cloudS3(s *s3test.Server) config.S3Settings {
	return config.S3Settings{
		Endpoint: s.URL, Bucket: s3test.Bucket, Region: s3test.Region, Prefix: "replicator", PathStyle: true,
		AccessKeyID: config.NewSecret(s3test.KeyID), SecretAccessKey: config.NewSecret(s3test.SecretKey),
	}
}

// upload stores a file.
func (r *cc2Rig) upload(kind, filename string, body []byte) *replicatorv1.Artifact {
	r.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("kind", kind)
	f, _ := w.CreateFormFile("file", filename)
	_, _ = f.Write(body)
	_ = w.Close()
	out := &replicatorv1.ArtifactResponse{}
	r.want(r.send(http.MethodPost, "/v1/artifacts", w.FormDataContentType(), b.String(), out), 201)
	return out.GetArtifact()
}

// large3MF is a 3MF file of more than one part, so that its directory is not among what
// an upload keeps in memory.
func large3MF(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	noise := rand.NewChaCha8([32]byte{1})
	for name, size := range map[string]int64{"[Content_Types].xml": 100, "3D/3dmodel.model": 9 << 20} {
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err == nil {
			_, err = io.CopyN(f, noise, size)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestCloudModeZeroHostDisk: with its state in PostgreSQL and its files in a bucket, or in
// the database too, the daemon writes nothing to its host, whatever it is asked for. Without a PostgreSQL
// server the database is one in memory.
func TestCloudModeZeroHostDisk(t *testing.T) {
	for files, inDB := range map[string]bool{"bucket": false, "database": true} {
		dsns := map[string]string{"memory": ""}
		if dsn := databases(t)["postgres"]; dsn != "" {
			dsns["postgres"] = dsn
		}
		for name, dsn := range dsns {
			t.Run(name+"/files in the "+files, func(t *testing.T) { testCloudZeroDisk(t, dsn, inDB) })
		}
	}
}

func testCloudZeroDisk(t *testing.T, dsn string, inDB bool) {
	check := guardDisk(t)
	files := s3test.New(t)
	f := newCADFort(t, false, func(cfg *ServerConfig) {
		// As the command has it, without a printer of its own.
		cfg.Host, cfg.PrinterList, cfg.PrinterOptions, cfg.AccessCode = "", "", nil, config.Secret{}
		cfg.DSN, cfg.StatePrinterID = dsn, config.StatePrinterID
		if cfg.Artifacts = (config.ArtifactSettings{S3: cloudS3(files)}); inDB {
			cfg.Artifacts = config.ArtifactSettings{DB: true}
		}
		cfg.Actuation, cfg.SpoolDir, cfg.CADEditorDir = true, filepath.Join(config.StatePath(), "spool"), ""
		cfg.StatusMaxAge, cfg.FilamentInterval = 4*time.Second, 50*time.Millisecond
		cfg.OIDC.Grants = []config.OIDCGrant{{Subject: "usr_kim", Printers: []string{"*", "unassigned"}, Permissions: []string{"*"}}}
	})
	r := &cc2Rig{testDaemon: f.daemon, iss: f.iss, person: f.iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user"})}

	get := func(link string) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	_, manifest, _ := get(r.url + "/ui/health")
	if !strings.Contains(manifest, `"ok"`) || !strings.Contains(manifest, httpapi.BridgePath) {
		t.Errorf("the manifest is %s", manifest)
	}
	_, _, _ = get(r.url + "/v1/health") // which is about the daemon's own printer, too

	// The stored files.
	model := large3MF(t)
	a := r.upload("ARTIFACT_KIND_MODEL_3MF", "bracket.3mf", model)
	if a.GetContentType() != "model/3mf" {
		t.Errorf("the model is %s", a.GetContentType())
	}
	if !inDB && !slices.ContainsFunc(files.Requests(), func(s string) bool { return strings.HasPrefix(s, "GET replicator/staging/") }) {
		t.Error("the model was not looked at in the bucket")
	}
	link := &replicatorv1.DownloadLinkResponse{}
	r.want(r.do(http.MethodPost, "/v1/artifacts/"+a.GetArtifactId()+"/download-link", nil, link), 200)
	status, body, header := get(link.GetUrl())
	base := files.URL
	if inDB {
		base = r.url + httpapi.ObjectsPath
	}
	if !strings.HasPrefix(link.GetUrl(), base) || status != 200 || body != string(model) || header.Get("Content-Disposition") != "attachment; filename=bracket.3mf" {
		t.Errorf("the link gives HTTP %d, %d bytes, %v", status, len(body), header)
	}
	usage := &commonv1.StorageUsage{}
	r.want(r.do(http.MethodGet, "/v1/storage/usage", nil, usage), 200)
	r.want(r.do(http.MethodDelete, "/v1/artifacts/"+a.GetArtifactId(), nil, nil), 204)
	if keys := files.Keys(); len(keys) != 0 {
		t.Errorf("after the file was deleted there is %q", keys)
	}

	// A print over a bridge, and where its filament went.
	code := "M83\n;LAYER_CHANGE\n;TYPE:Outer wall\nG1 X1 E30\n;TYPE:Support\nG1 X1 E5\n; filament used [mm] = 35\n; filament used [g] = 35\n"
	a = r.upload("ARTIFACT_KIND_GCODE", "bracket.gcode", []byte(code))
	if a.GetContentType() != "text/x.gcode" {
		t.Errorf("the G-code is %s", a.GetContentType())
	}
	b := r.bridge(r.person, hello(true))
	b.idle(2)
	job := &replicatorv1.PrintJobResponse{}
	r.want(r.do(http.MethodPost, "/v1/printers/"+bridged+"/jobs", map[string]any{
		"printable_artifact_id": a.GetArtifactId(),
		"options":               map[string]any{"bed_type": "Smooth Plate", "slot_map": []any{map[string]any{"tool": 0, "unit_id": 0, "slot_id": 2}}},
	}, job), 201)
	id := job.GetJob().GetJobId()
	r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
	up := b.next()
	status, body, header = get(up.GetUpload().GetDownloadUrl())
	if status != 200 || body != code || !strings.Contains(header.Get("Content-Disposition"), up.GetUpload().GetFilename()) {
		t.Errorf("the bridge's link gives HTTP %d %q, %v", status, body, header)
	}
	b.reply(up, accepted, "")
	start := b.next()
	b.reply(start, accepted, "")
	r.awaitJob(id, "PRINTING")
	attempt := start.GetStart().GetAttemptId()
	b.observe(replicatorv1.PrinterState_PRINTER_STATE_PRINTING, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING, AttemptId: attempt})
	b.observe(replicatorv1.PrinterState_PRINTER_STATE_IDLE, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_COMPLETED, AttemptId: attempt})
	r.awaitJob(id, "COMPLETED")
	r.within("the filament of the print", func() bool {
		out := &replicatorv1.PrinterStatsResponse{}
		r.want(r.do(http.MethodGet, "/v1/printers/"+bridged+"/stats", nil, out), 200)
		return out.GetFilamentEfficiency() != nil
	})

	// A live design. Without cad.bundle there is no editor, and none is downloaded.
	f.allow("cad", nil, []string{"agent-7"})
	w := &cadWorker{cadCaller: f.agent("agent-7")}
	w.start("cad", "Bracket")
	address, ok := f.address(w.design.GetLiveDesignId())
	if !ok {
		t.Fatal("Pylon has no address")
	}
	if status, _, header := get("http://" + address + "/build.json"); status != http.StatusServiceUnavailable || header.Get("Retry-After") != "" {
		t.Errorf("the editor that there is not: HTTP %d, %v", status, header)
	}
	page, status := openCADPage(t, address, address)
	if page == nil {
		t.Fatalf("the page was refused: HTTP %d", status)
	}
	served := make(chan []string, 1)
	go func() { ops, _ := page.serve(); served <- ops }()
	r.within("the page", func() bool {
		d := &replicatorv1.CADDesign{}
		_, _ = w.do(http.MethodGet, w.path(""), nil, d)
		return d.GetViewers() > 0
	})
	w.step("view", map[string]any{"view": "top"})
	if status, problem := w.do(http.MethodPost, w.path("/end"), struct{}{}, nil); status >= 300 {
		t.Errorf("the end: HTTP %d %s", status, problem)
	}
	if ops := <-served; !slices.Contains(ops, "view") {
		t.Errorf("the page was given %q", ops)
	}

	if err := f.daemon.stop(); err != nil {
		t.Error(err)
	}
	if inDB {
		if n := len(files.Requests()); n != 0 {
			t.Errorf("the bucket got %d requests", n)
		}
	} else if keys := files.Keys(); len(keys) != 1 || keys[0] != "replicator/"+domain.ArtifactGCode.Area()+"/"+a.GetVersion() || files.Uploads() != 0 {
		t.Errorf("the bucket has %q, and %d uploads", keys, files.Uploads())
	}
	check()
}
