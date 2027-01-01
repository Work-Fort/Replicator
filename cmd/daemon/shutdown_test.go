package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

func domainFileParams() domain.FileListParams {
	return domain.FileListParams{Storage: domain.StorageLocal, Limit: 100}
}

// TestShutdownReleasesLongPolls: a status request held open does not hold
// the shutdown up, and the printer connection is closed in the end.
func TestShutdownReleasesLongPolls(t *testing.T) {
	d := startDaemon(t, nil)
	u := d.awaitUp()

	held := make(chan struct{})
	go func() {
		// Answered or cut off: either way the request has ended.
		_, _ = d.client.Status(context.Background(), u.Seq, httpapi.MaxLongPoll)
		close(held)
	}()
	// The request is in flight once the daemon has logged nothing new and
	// the feed has not changed; shutting down is what answers it.
	start := time.Now()
	if err := d.stop(); err != nil {
		t.Fatalf("RunServer = %v", err)
	}
	select {
	case <-held:
	case <-time.After(testTimeout):
		t.Fatal("the held status request was never answered")
	}
	if took := time.Since(start); took >= httpapi.MaxLongPoll {
		t.Errorf("shutdown took %s: it waited for the long poll", took)
	}
	clientID := d.fp.Connects()[0].ClientID
	// The broker takes a moment to notice that the client hung up.
	for deadline := time.Now().Add(testTimeout); !d.fp.Gone(clientID); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the printer connection is still open after shutdown")
		}
	}
	if log := d.log.String(); !strings.Contains(log, "daemon stopped") {
		t.Errorf("no shutdown log line:\n%s", log)
	}
}
