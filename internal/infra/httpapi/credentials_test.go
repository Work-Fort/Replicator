package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/service"
)

type credentialVector struct {
	ID   string
	Body json.RawMessage
}

// stubProber takes every access code, or fails.
type stubProber struct {
	got domain.PrinterCredential
	err error
}

func (p *stubProber) ProbeCredential(_ context.Context, c domain.PrinterCredential) (string, error) {
	p.got = c
	return "serial", p.err
}

// stubSecrets is a store and a sealer that keep nothing.
type stubSecrets struct{ saves int }

func (*stubSecrets) GetPrinterCredential(context.Context, string) (domain.SealedCredential, error) {
	return domain.SealedCredential{}, domain.ErrNotFound
}

func (s *stubSecrets) SavePrinterCredential(context.Context, domain.SealedCredential, domain.AuditEvent) error {
	s.saves++
	return nil
}

func (*stubSecrets) Seal(id string, _ domain.PrinterCredential) (domain.SealedCredential, error) {
	return domain.SealedCredential{PrinterID: id}, nil
}

func (*stubSecrets) Open(domain.SealedCredential) (domain.PrinterCredential, error) {
	return domain.PrinterCredential{}, domain.ErrNotFound
}

type anybody struct{ service.AccessControl }

func (*anybody) MayReadStatus(context.Context, domain.Caller, string) bool       { return true }
func (*anybody) MayConfigurePrinter(context.Context, domain.Caller, string) bool { return true }

// The shared vectors of the contract: which requests are taken, and what the
// answers and the modes look like.
func TestCredentialVectors(t *testing.T) {
	var v struct {
		Summaries, Requests, Responses []credentialVector
		Invalid                        []credentialVector `json:"invalid_requests"`
	}
	linktest.Load(t, "replicator_credentials_v1.json", &v)
	if len(v.Summaries) == 0 || len(v.Requests) == 0 || len(v.Responses) == 0 || len(v.Invalid) == 0 {
		t.Fatal("there are no vectors")
	}
	const id = "prt_0c6a4f0e-6d0f-4f0a-9d53-2b7c1e8a9f10"
	feed := service.NewStatusFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp})
	reg := service.NewPrinterRegistry(&anybody{}, 0)
	if err := reg.Add(domain.PrinterInfo{ID: id, DisplayName: "Workshop left", Driver: domain.DriverElegooCC2, Management: domain.ManagementDirect}, feed); err != nil {
		t.Fatal(err)
	}
	secrets, prober := &stubSecrets{}, &stubProber{}
	svc := service.NewCredentialService(service.CredentialConfig{Store: secrets, Sealer: secrets, Auth: &anybody{}, Printers: reg})
	svc.AddDirect(id, service.DirectPrinter{Prober: prober, KnownSerial: func() string { return "" }, Reload: func() {}})
	mux := http.NewServeMux()
	registerCredentialRoutes(mux, svc)
	registerPrinterRoutes(mux, reg)
	send := func(method, path string, body []byte) (int, []byte) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(string(body))))
		return w.Code, w.Body.Bytes()
	}
	path := "/v1/printers/" + id + "/credentials"

	for _, c := range v.Invalid {
		code, b := send(http.MethodPost, path, c.Body)
		if code != 400 || secrets.saves != 0 || strings.Contains(string(b), "example") || strings.Contains(string(b), "192.0.2") {
			t.Errorf("%s: HTTP %d %s, %d saved", c.ID, code, b, secrets.saves)
		}
	}
	for _, c := range v.Requests {
		want := &replicatorv1.UpdatePrinterCredentialsRequest{}
		if err := protojson.Unmarshal(c.Body, want); err != nil {
			t.Fatal(err)
		}
		if want.GetForce() {
			prober.err = domain.ErrPrinterUnreachable
		}
		code, b := send(http.MethodPost, path, c.Body)
		out := &replicatorv1.UpdatePrinterCredentialsResponse{}
		if err := protojson.Unmarshal(b, out); code != 200 || err != nil {
			t.Fatalf("%s: HTTP %d %s", c.ID, code, b)
		}
		if prober.got.AccessCode != want.GetAccessCode() || out.GetForced() != want.GetForce() || out.GetVerified() == out.GetForced() || out.GetPrinterId() != id {
			t.Errorf("%s: %v", c.ID, out)
		}
	}
	// Every refusal has its code.
	for code, want := range map[*domain.CredentialRefusal]int{
		domain.ErrCredentialRejected: 422, domain.ErrPrinterMismatch: 409, domain.ErrManagedByBridge: 409,
		domain.ErrPrinterUnreachable: 503, domain.ErrNoSealingKey: 503,
	} {
		prober.err = code
		got, b := send(http.MethodPost, path, []byte(`{"access_code":"example-code"}`))
		p := &commonv1.Problem{}
		if err := protojson.Unmarshal(b, p); err != nil || got != want || p.GetCode() != code.Code || !strings.HasSuffix(p.GetType(), ":"+code.Code) {
			t.Errorf("%s: HTTP %d %s", code.Code, got, b)
		}
	}

	_, b := send(http.MethodGet, "/v1/printers", nil)
	list, want := &replicatorv1.ListPrintersResponse{}, &replicatorv1.PrinterSummary{}
	if err := protojson.Unmarshal(b, list); err != nil {
		t.Fatal(err)
	}
	if err := protojson.Unmarshal(v.Summaries[0].Body, want); err != nil {
		t.Fatal(err)
	}
	got := list.GetPrinters()[0]
	got.Link, want.Link = nil, nil
	if !proto.Equal(got, want) {
		t.Errorf("the summary is %v, want %v", got, want)
	}
}
