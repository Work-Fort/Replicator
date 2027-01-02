// SPDX-License-Identifier: Apache-2.0

package daemon_test

import (
	"cmp"
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/cmd/daemon"
	"github.com/Work-Fort/Replicator/internal/cli"
	"github.com/Work-Fort/Replicator/internal/infra/artifacts3/s3test"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

// TestCloudModeZeroHostDiskCommand is TestCloudModeZeroHostDisk for the command, which
// has its configuration from the environment: it starts and stores a file where nothing
// can be written.
func TestCloudModeZeroHostDiskCommand(t *testing.T) {
	t.Run("files in the bucket", func(t *testing.T) { testCloudZeroDiskCommand(t, false) })
	t.Run("files in the database", func(t *testing.T) { testCloudZeroDiskCommand(t, true) })
}

func testCloudZeroDiskCommand(t *testing.T, inDB bool) {
	dsn := cmp.Or(daemon.Databases(t)["postgres"], ":memory:")
	check := daemon.GuardDisk(t)
	files, iss := s3test.New(t), oidctest.New(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	_, port, _ := net.SplitHostPort(address)
	_ = ln.Close()
	s3 := daemon.CloudS3(files)
	env, objects := map[string]string{
		"ARTIFACT_S3_ENDPOINT": s3.Endpoint, "ARTIFACT_S3_BUCKET": s3.Bucket, "ARTIFACT_S3_REGION": s3.Region,
		"ARTIFACT_S3_ACCESS_KEY_ID": s3.AccessKeyID.Reveal(), "ARTIFACT_S3_SECRET_ACCESS_KEY": s3.SecretAccessKey.Reveal(),
	}, 1
	if inDB {
		env, objects = map[string]string{"ARTIFACT_BACKEND": "db"}, 0
	}
	maps.Copy(env, map[string]string{
		"DB": dsn, "PORT": port, "ACTUATION_ENABLE": "true", "AUTH_OIDC_ISSUER": iss.URL,
		"AUTH_OIDC_GRANTS": `[{"subject":"usr_kim","printers":["*","unassigned"],"permissions":["*"]}]`,
	})
	for k, v := range env {
		t.Setenv("REPLICATOR_"+k, v)
	}
	var stderr strings.Builder
	done := make(chan int, 1)
	go func() { done <- cli.Run([]string{"daemon"}, io.Discard, &stderr) }()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	send := func(method, path, contentType, body string) (int, string) {
		req, err := http.NewRequestWithContext(ctx, method, "http://"+address+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user"}))
		req.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for {
		if status, _ := send(http.MethodGet, "/ui/health", "", ""); status != 0 {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("exit %d: %s", code, stderr.String())
		case <-ctx.Done():
			t.Fatal("the daemon does not start")
		case <-time.After(20 * time.Millisecond):
		}
	}
	const form = "--b\r\nContent-Disposition: form-data; name=\"kind\"\r\n\r\nARTIFACT_KIND_GCODE\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"part.gcode\"\r\n\r\nG28\n\r\n--b--\r\n"
	if status, body := send(http.MethodPost, "/v1/artifacts", "multipart/form-data; boundary=b", form); status != http.StatusCreated || len(files.Keys()) != objects {
		t.Errorf("the upload: HTTP %d %s, the bucket has %q", status, body, files.Keys())
	}
	// The daemon serves, so it is this signal's only receiver.
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d: %s", code, stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("the daemon does not stop")
	}
	check()
}
