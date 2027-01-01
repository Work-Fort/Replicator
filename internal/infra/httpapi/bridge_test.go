package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/service"
)

type frameVector struct {
	ID        string
	Body      json.RawMessage
	BinaryHex string `json:"binary_hex"`
}

// TestBridgeVectors runs the shared vectors of the frames through the codec: every
// frame of a bridge is understood, and every frame to it can be made here, with the
// same bytes.
func TestBridgeVectors(t *testing.T) {
	var v struct {
		ClientFrames []frameVector `json:"client_frames"`
		ServerFrames []frameVector `json:"server_frames"`
	}
	linktest.Load(t, "replicator_bridge_v1.json", &v)
	if len(v.ClientFrames) == 0 || len(v.ServerFrames) == 0 {
		t.Fatal("no vectors")
	}
	same := func(t *testing.T, c frameVector, m, binary proto.Message) {
		t.Helper()
		raw, err := hex.DecodeString(c.BinaryHex)
		if err != nil {
			t.Fatal(err)
		}
		if err := proto.Unmarshal(raw, binary); err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(m, binary) {
			t.Errorf("%v, want %v", m, binary)
		}
	}
	for _, c := range v.ClientFrames {
		t.Run(c.ID, func(t *testing.T) {
			f, err := decodeBridgeFrame(c.Body)
			if err != nil {
				t.Fatal(err)
			}
			same(t, c, f, &replicatorv1.BridgeClientFrame{})
			switch p := f.GetPayload().(type) {
			case *replicatorv1.BridgeClientFrame_Hello:
				var h service.BridgeHello
				if h, err = helloFromProto(p.Hello); h.ID != p.Hello.GetPrinterId() || h.AllowControl != p.Hello.GetAllowControl() || h.LocalLinkGen != p.Hello.GetLocalLinkGen() {
					t.Errorf("%+v", h)
				}
			case *replicatorv1.BridgeClientFrame_LinkUpdate:
				var u service.BridgeLinkUpdate
				if u, err = linkUpdateFromProto(p.LinkUpdate); string(u.Reason) != p.LinkUpdate.GetLink().GetReason() || u.LocalLinkGen != p.LinkUpdate.GetLocalLinkGen() {
					t.Errorf("%+v", u)
				}
			case *replicatorv1.BridgeClientFrame_Telemetry:
				var r domain.BridgeReport
				r, err = reportFromProto(p.Telemetry)
				in, o := p.Telemetry.GetTelemetry(), p.Telemetry.GetObservation()
				if statesToProto[r.Telemetry.State] != in.GetState() || (r.Telemetry.Progress != nil) != (in.GetProgress() != nil) || (r.Telemetry.Bed != nil) != (in.GetBedTemp() != nil) ||
					r.Observation.AttemptID != o.GetAttemptId() || r.Observation.PrinterJobUUID != o.GetPrinterJobUuid() || r.Observation.Fault != o.GetFault() ||
					len(r.Observation.ExceptionCodes) != len(o.GetExceptionCodes()) || in.GetProgress().GetJobName() != nameOf(r) {
					t.Errorf("%+v", r)
				}
			case *replicatorv1.BridgeClientFrame_CommandReply:
				var r domain.BridgeReply
				if r, err = replyFromProto(p.CommandReply); r.CommandID != p.CommandReply.GetCommandId() || r.Outcome == "" {
					t.Errorf("%+v", r)
				}
				wantAccepted := p.CommandReply.GetOutcome() == replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED
				wantNotSent := p.CommandReply.GetOutcome() == replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT
				if (r.Outcome == domain.BridgeAccepted) != wantAccepted || (r.Outcome == domain.BridgeNotSent) != wantNotSent {
					t.Errorf("the outcome is %s", r.Outcome)
				}
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	for _, c := range v.ServerFrames {
		t.Run(c.ID, func(t *testing.T) {
			f := &replicatorv1.BridgeServerFrame{}
			if err := protojson.Unmarshal(c.Body, f); err != nil {
				t.Fatal(err)
			}
			if cmd := f.GetCommand(); cmd != nil {
				f = commandToProto(commandOf(t, cmd))
			}
			same(t, c, f, &replicatorv1.BridgeServerFrame{})
			b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := errors.Join(json.Unmarshal(b, &got), json.Unmarshal(c.Body, &want)); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the frame is %s, want %s", b, c.Body)
			}
		})
	}
}

func nameOf(r domain.BridgeReport) string {
	if r.Telemetry.Progress == nil {
		return ""
	}
	return r.Telemetry.Progress.JobName
}

// commandOf is the daemon's command that c says.
func commandOf(t *testing.T, c *replicatorv1.BridgeCommand) *domain.BridgeCommand {
	t.Helper()
	out := &domain.BridgeCommand{ID: c.GetCommandId(), SessionID: c.GetWsSessionId(), LocalLinkGen: c.GetLocalLinkGen(), ConnectionGeneration: c.GetConnectionGeneration()}
	switch v := c.GetVerb().(type) {
	case *replicatorv1.BridgeCommand_Upload:
		out.Verb, out.File = domain.BridgeUpload, &domain.BridgeFile{
			AttemptID: v.Upload.GetAttemptId(), Filename: v.Upload.GetFilename(), SHA256: v.Upload.GetPrintableSha256(), SizeBytes: v.Upload.GetSizeBytes(), URL: v.Upload.GetDownloadUrl(),
		}
	case *replicatorv1.BridgeCommand_SetAutoRefill:
		out.Verb, out.Enabled = domain.BridgeSetAutoRefill, v.SetAutoRefill.GetEnabled()
	case *replicatorv1.BridgeCommand_Start:
		o := v.Start.GetOptions()
		opts := domain.PrintOptions{BedType: o.GetBedType(), BedLeveling: o.GetBedLeveling(), BedLevelForce: o.GetBedLevelForce(), Timelapse: o.GetTimelapse()}
		if o != nil {
			opts.AutoRefill = o.AutoRefill
		}
		for _, m := range o.GetSlotMap() {
			opts.SlotMap = append(opts.SlotMap, domain.SlotMapping{Tool: m.GetTool(), UnitID: m.GetUnitId(), SlotID: m.GetSlotId()})
		}
		out.Verb, out.Start = domain.BridgeStart, &domain.StartCommand{AttemptID: v.Start.GetAttemptId(), Filename: v.Start.GetFilename(), Options: opts}
	case *replicatorv1.BridgeCommand_Pause:
		out.Verb = domain.BridgePause
	case *replicatorv1.BridgeCommand_Resume:
		out.Verb = domain.BridgeResume
	case *replicatorv1.BridgeCommand_Cancel:
		out.Verb = domain.BridgeCancel
	case *replicatorv1.BridgeCommand_EmergencyStop:
		out.Verb = domain.BridgeEmergencyStop
	default:
		t.Fatalf("the daemon has no verb for %v", c)
	}
	return out
}

// Why a connection ends is said as a code, never with the text of an error.
func TestBridgeCloseCodes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   int
		reason string
	}{
		{errBadFrame, 1008, "bad_frame"},
		{domain.Invalidf("prt_x at 192.0.2.7"), 1008, "bad_frame"},
		{service.ErrBridgeProtocol, 1008, "bad_frame"},
		{domain.ErrAccessDenied, 1008, "access_denied"},
		{ended(websocket.ErrReadLimit), 1009, "too_large"},
		{service.ErrBridgeReplaced, 4409, "replaced"},
		{service.ErrBridgeShutdown, 1001, "shutdown"},
		{ended(&websocket.CloseError{Code: 1000, Text: "192.0.2.7"}), 1000, ""},
		{errors.New("the database at 192.0.2.7"), 1013, "try_again_later"},
	} {
		if code, reason := closeOf(tc.err); code != tc.code || reason != tc.reason {
			t.Errorf("%v: %d %q, want %d %q", tc.err, code, reason, tc.code, tc.reason)
		}
	}
}
