package printer

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// GenerateTimelapse sends 1051 with the history entry's url, as Elegoo's web
// UI does, and returns the url the printer answers with; 1019 and 1020 are
// the domain's sentinels.
func TestGenerateTimelapse(t *testing.T) {
	const frames = "picture/part.gcode20260101120000"
	fp := newFakePrinter(t)
	var code atomic.Int64
	fp.SetResponder(func(m int, _ json.RawMessage) map[string]any {
		if Method(m) != MethodGenerateTimeLapseVideo {
			return nil
		}
		if n := code.Load(); n != 0 {
			return map[string]any{"error_code": n}
		}
		return map[string]any{"url": "video/part.mp4"}
	})
	c := dialFake(t, fp, nil)
	ctx := context.Background()

	u, err := c.GenerateTimelapse(ctx, frames)
	if err != nil || u != "video/part.mp4" {
		t.Fatalf("GenerateTimelapse = %q, %v", u, err)
	}
	r, _ := fp.LastRequest(1051)
	jsonEqual(t, r.Params, `{"url":"`+frames+`"}`)

	for c2, want := range map[int64]error{1019: domain.ErrTimelapseFailed, 1020: domain.ErrTimelapseNotFound} {
		code.Store(c2)
		_, err := c.GenerateTimelapse(ctx, frames)
		if !errors.Is(err, want) || !errors.Is(err, domain.ErrRejected) {
			t.Errorf("error_code %d: %v, want %v", c2, err, want)
		}
	}
	if _, err := c.GenerateTimelapse(ctx, ""); err == nil {
		t.Error("an empty url was sent")
	}
	if MethodGenerateTimeLapseVideo.String() != "GetTimeLapseVideoList" {
		t.Errorf("1051 is named %q, want Elegoo's name", MethodGenerateTimeLapseVideo)
	}
}
