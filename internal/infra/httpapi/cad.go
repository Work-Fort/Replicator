// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"path"
	"strings"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The live CAD designs: how agents and people change them. Every request needs the
// caller's own signed token, which Sharkfin decides by, or comes from an agent with a
// client certificate on a listener of its own (agentcert.go). What the viewers' browsers
// load is elsewhere (package cadpage), on listeners that have none of this.
//
// The bodies are those of workfort/replicator/v1/cad.proto.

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
	Bind(ctx context.Context, c domain.Credential, id, liveDesignID, channelID string) (*service.CADView, error)
	Get(ctx context.Context, c domain.Caller, id string) (*service.CADView, error)
	Claim(ctx context.Context, c domain.Credential, id string) (*service.CADView, error)
	Step(ctx context.Context, c domain.Credential, id string, st service.CADStep) (*service.CADStepResult, error)
	Takeover(ctx context.Context, c domain.Credential, id string) (*service.CADTakeover, error)
	Save(ctx context.Context, c domain.Credential, id string, generation int64) (*domain.CADCheckpoint, error)
	Release(ctx context.Context, c domain.Caller, id string, generation int64) error
	End(ctx context.Context, c domain.Credential, id string) error
}

func cadDesign(v *service.CADView) *replicatorv1.CADDesign {
	d := v.Design
	return &replicatorv1.CADDesign{
		Id: d.ID, Title: d.Title, ChannelId: d.ChannelID, LiveDesignId: d.LiveDesignID, Live: d.Live,
		// "agent", "human" after a takeover, or "" for nobody.
		Writer: string(d.Writer.Type), Generation: d.Writer.Generation, Step: d.Step,
		Viewers: int32(min(v.Viewers, math.MaxInt32)), Editing: v.Editing, PreviewRef: d.Preview.Ref,
	}
}

func cadStepResult(r *service.CADStepResult) *replicatorv1.CADStepResult {
	result := &structpb.Value{}
	if err := protojson.Unmarshal(r.Result, result); err != nil {
		result = structpb.NewNullValue() // also where there is none
	}
	return &replicatorv1.CADStepResult{Step: r.Number, Repeated: r.Repeated, Result: result}
}

// isCADPath reports whether p is of the live designs, which decide themselves who
// may do what.
func isCADPath(p string) bool {
	return (p == CADPath || p == CADMCPPath || strings.HasPrefix(p, CADPath+"/")) && path.Clean(p) == p
}

// readCAD reads a body into in. An unknown field is refused.
func readCAD(w http.ResponseWriter, r *http.Request, in proto.Message) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCADBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return domain.ErrTooLarge
		}
		return domain.BadRequestf("the body cannot be read")
	}
	if err := protojson.Unmarshal(body, in); err != nil {
		return domain.BadRequestf("the body is not a %s", in.ProtoReflect().Descriptor().Name())
	}
	return nil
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
			writeProto(w, code, cadDesign(v))
		}
		return err
	}
	handle("POST "+CADPath, func(w http.ResponseWriter, r *http.Request, c domain.Credential, _ string) error {
		in := &replicatorv1.StartCADDesignRequest{}
		if err := readCAD(w, r, in); err != nil {
			return err
		}
		v, err := cad.Start(r.Context(), c, in.GetChannel(), in.GetTitle())
		return design(w, http.StatusCreated, v, err)
	})
	handle("GET "+CADPath+"/{id}", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Get(r.Context(), c.Caller, id)
		return design(w, http.StatusOK, v, err)
	})
	handle("GET "+CADPath+"/{id}/document", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Get(r.Context(), c.Caller, id)
		if err == nil {
			doc := v.Design.State.Document
			writeProto(w, http.StatusOK, &replicatorv1.CADDocument{Name: doc.Name, Text: doc.Text})
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/bind", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		in := &replicatorv1.BindCADDesignRequest{}
		if err := readCAD(w, r, in); err != nil {
			return err
		}
		v, err := cad.Bind(r.Context(), c, id, in.GetLiveDesignId(), in.GetChannelId())
		return design(w, http.StatusOK, v, err)
	})
	handle("POST "+CADPath+"/{id}/claim", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		v, err := cad.Claim(r.Context(), c, id)
		return design(w, http.StatusOK, v, err)
	})
	handle("POST "+CADPath+"/{id}/steps", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		in := &replicatorv1.CADStepRequest{}
		if err := readCAD(w, r, in); err != nil {
			return err
		}
		if in.GetArgs() == nil {
			return domain.BadRequestf("args is missing")
		}
		args, err := protojson.Marshal(in.GetArgs())
		if err != nil {
			return err
		}
		out, err := cadStep(r.Context(), cad, c, id, in.GetGeneration(), in.GetStep(), in.GetOp(), args)
		if err == nil {
			writeProto(w, http.StatusOK, cadStepResult(out))
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/takeover", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		t, err := cad.Takeover(r.Context(), c, id)
		if err == nil {
			writeProto(w, http.StatusOK, &replicatorv1.CADTakeover{Generation: t.Generation, PageToken: t.PageToken})
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/save", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		in := &replicatorv1.CADGenerationRequest{}
		if err := readCAD(w, r, in); err != nil {
			return err
		}
		cp, err := cad.Save(r.Context(), c, id, in.GetGeneration())
		if err == nil {
			writeProto(w, http.StatusOK, &replicatorv1.CADCheckpoint{Id: cp.ID, Step: cp.Step})
		}
		return err
	})
	handle("POST "+CADPath+"/{id}/release", func(w http.ResponseWriter, r *http.Request, c domain.Credential, id string) error {
		in := &replicatorv1.CADGenerationRequest{}
		if err := readCAD(w, r, in); err != nil {
			return err
		}
		if err := cad.Release(r.Context(), c.Caller, id, in.GetGeneration()); err != nil {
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

// cadStep does one step. Arguments that do not fit the operation break the contract of
// the route, so they are a bad request.
func cadStep(ctx context.Context, cad CAD, c domain.Credential, id string, generation, number int64, op string, args json.RawMessage) (*service.CADStepResult, error) {
	command, err := domain.ParseCADCommand(op, args)
	if errors.Is(err, domain.ErrInvalidInput) {
		return nil, domain.BadRequestf("%s", domain.PublicMessage(err))
	}
	if err != nil {
		return nil, err
	}
	return cad.Step(ctx, c, id, service.CADStep{Generation: generation, Number: number, Command: command})
}
