// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The live CAD designs: how agents and people change them. Every request needs the
// caller's own signed token, which Sharkfin decides by. What the viewers' browsers
// load is elsewhere (package cadpage), on listeners that have none of this.

// CADPath is the path of the live designs, and CADMCPPath that of the same for
// agents over the Model Context Protocol.
const (
	CADPath    = "/v1/cad-designs"
	CADMCPPath = "/v1/cad/mcp"
)

const (
	maxCADBody = 64 << 10
	// cadTimeout bounds a request. A step takes up to 90 s.
	cadTimeout = 110 * time.Second
)

// CAD runs the live designs. It decides who may do what.
type CAD interface {
	Start(ctx context.Context, c domain.Credential, channel, title string) (*service.CADView, error)
	Get(ctx context.Context, c domain.Caller, id string) (*service.CADView, error)
	Claim(ctx context.Context, c domain.Credential, id string) (*service.CADView, error)
	Step(ctx context.Context, c domain.Credential, id string, st service.CADStep) (*service.CADStepResult, error)
	Takeover(ctx context.Context, c domain.Credential, id string) (*service.CADTakeover, error)
	Save(ctx context.Context, c domain.Credential, id string, generation int64) (*domain.CADCheckpoint, error)
	Release(ctx context.Context, c domain.Caller, id string, generation int64) error
	End(ctx context.Context, c domain.Credential, id string) error
}

// CADDesign is a live design as the API shows it.
type CADDesign struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	ChannelID    string `json:"channel_id"`
	LiveDesignID string `json:"live_design_id"`
	Live         bool   `json:"live"`
	// Writer is who may change it: "agent", "human" after a takeover, or "" for
	// nobody. Generation grows whenever that changes.
	Writer     string `json:"writer"`
	Generation int64  `json:"generation"`
	// Step is the number of the last step that was done. The next is one more.
	Step int64 `json:"step"`
	// Viewers is how many browser pages show it. Without one no step can be done.
	Viewers int `json:"viewers"`
	// Editing: the page of the person who took over is connected.
	Editing bool `json:"editing"`
}

func cadDesign(v *service.CADView) CADDesign {
	d := v.Design
	return CADDesign{
		ID: d.ID, Title: d.Title, ChannelID: d.ChannelID, LiveDesignID: d.LiveDesignID, Live: d.Live,
		Writer: string(d.Writer.Type), Generation: d.Writer.Generation, Step: d.Step, Viewers: v.Viewers, Editing: v.Editing,
	}
}

// The bodies of the requests and the answers.
type (
	// CADStart starts a design.
	CADStart struct {
		Channel string `json:"channel"`
		Title   string `json:"title"`
	}
	// CADStep is one step. Args are those of the operation.
	CADStep struct {
		Generation int64           `json:"generation"`
		Step       int64           `json:"step"`
		Op         string          `json:"op"`
		Args       json.RawMessage `json:"args"`
	}
	// CADStepResult is its answer. Result comes from a viewer's browser: it helps to
	// plan the next step, and proves nothing.
	CADStepResult struct {
		Step     int64           `json:"step"`
		Repeated bool            `json:"repeated"`
		Result   json.RawMessage `json:"result"`
	}
	// CADTakeover is the answer to a takeover.
	CADTakeover struct {
		Generation int64  `json:"generation"`
		PageToken  string `json:"page_token"`
	}
	// CADGeneration names the takeover that a person's request belongs to.
	CADGeneration struct {
		Generation int64 `json:"generation"`
	}
	// CADCheckpoint is what was saved.
	CADCheckpoint struct {
		ID   string `json:"id"`
		Step int64  `json:"step"`
	}
)

// isCADPath reports whether p is of the live designs, which decide themselves who
// may do what.
func isCADPath(p string) bool {
	return (p == CADPath || p == CADMCPPath || strings.HasPrefix(p, CADPath+"/")) && path.Clean(p) == p
}

func readCAD(w http.ResponseWriter, r *http.Request, into any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCADBody))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return domain.ErrTooLarge
		}
		return domain.BadRequestf("the body is not the JSON object of this route")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return domain.BadRequestf("the body has more than one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func registerCADRoutes(mux *http.ServeMux, cad CAD, version string) {
	handle := func(pattern string, f func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			ctx, cancel := context.WithTimeout(r.Context(), cadTimeout)
			defer cancel()
			// A writer that cannot change its deadlines keeps the server's.
			rc, until := http.NewResponseController(w), time.Now().Add(cadTimeout+10*time.Second)
			_, _ = rc.SetReadDeadline(until), rc.SetWriteDeadline(until)
			if err := f(w, r.WithContext(ctx), credentialOf(r.Context()), r.PathValue("id")); err != nil {
				writeQueueProblem(w, err)
			}
		})
	}
	design := func(w http.ResponseWriter, code int, v *service.CADView, err error) error {
		if err == nil {
			writeJSON(w, code, cadDesign(v))
		}
		return err
	}
	handle("POST "+CADPath, func(w http.ResponseWriter, r *http.Request, c domain.Credential, _ string) error {
		var in CADStart
		if err := readCAD(w, r, &in); err != nil {
			return err
		}
		v, err := cad.Start(r.Context(), c, in.Channel, in.Title)
		return design(w, http.StatusCreated, v, err)
	})
	handle("GET "+CADPath+"/{id}", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Get(r.Context(), c.Caller, id)
		return design(w, http.StatusOK, v, err)
	})
	handle("GET "+CADPath+"/{id}/document", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Get(r.Context(), c.Caller, id)
		if err == nil {
			writeJSON(w, http.StatusOK, v.Design.State.Document)
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/claim", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Claim(r.Context(), c, id)
		return design(w, http.StatusOK, v, err)
	})
	handle("POST "+CADPath+"/{id}/steps", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		var in CADStep
		if err := readCAD(w, r, &in); err != nil {
			return err
		}
		out, err := cadStep(r.Context(), cad, c, id, in)
		if err == nil {
			writeJSON(w, http.StatusOK, out)
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/takeover", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		t, err := cad.Takeover(r.Context(), c, id)
		if err == nil {
			writeJSON(w, http.StatusOK, CADTakeover{t.Generation, t.PageToken})
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/save", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		var in CADGeneration
		if err := readCAD(w, r, &in); err != nil {
			return err
		}
		cp, err := cad.Save(r.Context(), c, id, in.Generation)
		if err == nil {
			writeJSON(w, http.StatusOK, CADCheckpoint{cp.ID, cp.Step})
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/release", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		var in CADGeneration
		if err := readCAD(w, r, &in); err != nil {
			return err
		}
		if err := cad.Release(r.Context(), c.Caller, id, in.Generation); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	handle("POST "+CADPath+"/{id}/end", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		if err := cad.End(r.Context(), c, id); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	handle("POST "+CADMCPPath, func(w http.ResponseWriter, r *http.Request, c domain.Credential, _ string) error {
		return serveCADMCP(w, r, cad, c, version)
	})
}

func cadStep(ctx context.Context, cad CAD, c domain.Credential, id string, in CADStep) (*CADStepResult, error) {
	command, err := domain.ParseCADCommand(in.Op, in.Args)
	if err != nil {
		return nil, err
	}
	out, err := cad.Step(ctx, c, id, service.CADStep{Generation: in.Generation, Number: in.Step, Command: command})
	if err != nil {
		return nil, err
	}
	return &CADStepResult{Step: out.Number, Repeated: out.Repeated, Result: out.Result}, nil
}
