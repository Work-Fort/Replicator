package printer

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

const (
	fakeSN   = printertest.SerialNumber
	fakeCode = printertest.AccessCode
)

func newFakePrinter(t *testing.T) *printertest.Printer { return printertest.New(t) }

func fakeOptions(fp *printertest.Printer) Options {
	return Options{
		Host:              "127.0.0.1",
		MQTTPort:          fp.Port,
		AccessCode:        fakeCode,
		SerialNumber:      fakeSN,
		ReconnectInterval: 50 * time.Millisecond,
	}
}

func dialFake(t *testing.T, fp *printertest.Printer, mod func(*Options)) *Client {
	t.Helper()
	o := fakeOptions(fp)
	if mod != nil {
		mod(&o)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, o)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// jsonEqual compares two JSON documents semantically.
func jsonEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("bad JSON %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("bad expected JSON %s: %v", want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", gb, wb)
	}
}
