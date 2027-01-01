package httpapi

import (
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/internal/service"
)

const (
	oidcAudience   = "scope-web"
	oidcOperator   = "operator-0123456789-0123456789-0123"
	oidcQueueToken = "planner-0123456789-0123456789-01234"
	oidcClient     = "unified-0123456789-0123456789-01234"
)

// oidcAccess is the daemon's own access control, with an issuer, an operator
// and a queue client and a unified client that have every permission.
func oidcAccess(t *testing.T, iss *oidctest.Issuer, grants ...service.OIDCGrant) *service.AccessControl {
	t.Helper()
	access, err := service.NewAccessControl(oidcOperator, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := access.AddQueueClients(service.QueueClient{Name: "planner", Token: oidcQueueToken, Permissions: domain.QueuePermissions, Printers: []string{qPrinter}}); err != nil {
		t.Fatal(err)
	}
	if err := access.AddClients(service.Client{Name: "cad", Token: oidcClient, Permissions: append([]string{domain.PermStatusRead, domain.PermArtifactsRead}, domain.QueuePermissions...), Printers: []string{qPrinter}}); err != nil {
		t.Fatal(err)
	}
	v, err := oidcauth.New(oidcauth.Config{Issuer: iss.URL, Audience: oidcAudience})
	if err != nil {
		t.Fatal(err)
	}
	if err := access.AddOIDC(v, grants...); err != nil {
		t.Fatal(err)
	}
	return access
}

// signedIn has a rig use that access control, and the token for the person.
func signedIn(auth queueAuth, token string) func(*queueRig) {
	return func(r *queueRig) { r.auth, r.me = auth, token }
}

var everyPerson = service.OIDCGrant{Subject: service.Everything, Printers: []string{service.Everything}, Permissions: domain.QueuePermissions}

// A person who is signed in, with a token of Passport or an ID token of Scope,
// can do all that only a person may, and is in the audit log as who they are.
func TestOIDCHumanCompletesBedClearConfirmationAndResume(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	access := oidcAccess(t, iss, everyPerson)
	for name, claims := range map[string]oidctest.Claims{
		"Passport JWT":   {"sub": "usr_kim", "aud": oidcAudience, "type": "user"},
		"Scope id_token": {"sub": "usr_lee", "aud": oidcAudience, "azp": oidcAudience, "nonce": "n-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			me := signedIn(access, iss.Sign("rsa", claims))
			audited := func(r *queueRig, actions ...string) {
				t.Helper()
				r.settle()
				log := r.auditText()
				for _, action := range actions {
					if want := "|" + action + "|" + iss.URL + "|" + claims["sub"].(string) + "|human|"; !strings.Contains(log, want) {
						t.Errorf("no %q in the audit log:\n%s", want, log)
					}
				}
			}

			// running confirms that the bed is clear, over HTTP.
			r := running(t, me)
			r.want(r.control(r.me, "pause", nil), 200, "")
			r.observe(report(t, "paused", "", qUUID, "bracket.gcode"))
			r.wantStatus(qJob, stPaused)
			r.want(r.control(r.me, "resume", resumeBody(r.get(qJob).Pause)), 200, "")
			if n := r.machine.Count("resume"); n != 1 {
				t.Errorf("%d resumes sent", n)
			}
			audited(r, "confirmation_challenge", "confirm_start", "pause", "resume")

			r = ready(t, me)
			r.start(qJob, 1)
			r.machine.Reply(domain.StartReply{Lost: true})
			r.within("the fence", func() bool { return r.get(qJob).Status.String() == stUnknown })
			r.observe(reports["idle"])
			r.want(r.control(r.me, "reconcile-dispatch", flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"}), 200, "")
			audited(r, "reconcile_dispatch")
		})
	}
}

// Nobody but a person who is signed in gets to what only a person may do,
// whatever they are granted and whatever the request says.
func TestNonHumanTokensDeniedOnHumanOnlyQueueRoutes(t *testing.T) {
	t.Parallel()
	iss, other := oidctest.New(t), oidctest.New(t)
	grants := []service.OIDCGrant{everyPerson}
	for _, sub := range []string{"usr_kim", "agent-7", "svc-1", "key-1", "app-1", "client-bot"} {
		grants = append(grants, service.OIDCGrant{Subject: sub, Printers: []string{qPrinter}, Permissions: []string{service.Everything}})
	}
	access := oidcAccess(t, iss, grants...)
	open, err := service.NewAccessControl("", nil)
	if err != nil {
		t.Fatal(err)
	}
	person := oidctest.Claims{"sub": "usr_kim", "aud": oidcAudience, "type": "user"}
	with := func(more oidctest.Claims) oidctest.Claims {
		out := maps.Clone(person)
		maps.Copy(out, more)
		return out
	}
	good := iss.Sign("rsa", person)
	head, _, _ := strings.Cut(good, ".")
	_, forged, _ := strings.Cut(iss.Sign("rsa", with(oidctest.Claims{"sub": "x"})), ".")
	past := time.Now().Add(-time.Hour).Unix()

	for _, tc := range []struct {
		name, token string
		auth        queueAuth
		status      int
		mayQueue    bool // it may still use the rest of the queue
	}{
		{"operator.token", oidcOperator, access, 403, true},
		{"queue.clients", oidcQueueToken, access, 403, true},
		{"auth.clients", oidcClient, access, 403, true},
		{"loopback without tokens", "", open, 403, true},
		{"agent", iss.Sign("rsa", with(oidctest.Claims{"sub": "agent-7", "type": "agent"})), access, 403, true},
		{"service", iss.Sign("rsa", with(oidctest.Claims{"sub": "svc-1", "type": "service"})), access, 403, true},
		{"api_key", iss.Sign("rsa", with(oidctest.Claims{"sub": "key-1", "type": "api_key"})), access, 403, true},
		{"client credentials", iss.Sign("rsa", with(oidctest.Claims{"sub": "app-1", "type": nil, "azp": "app-1"})), access, 403, true},
		{"client-bot", iss.Sign("rsa", with(oidctest.Claims{"sub": "client-bot", "type": nil})), access, 403, true},
		{"delegated", iss.Sign("rsa", with(oidctest.Claims{"act": oidctest.Claims{"sub": "agent-7"}})), access, 403, true},
		{"agent without a grant", iss.Sign("rsa", with(oidctest.Claims{"sub": "agent-8", "type": "agent"})), access, 404, false},
		{"no token", "", access, 401, false},
		{"wrong issuer", other.Sign("rsa", person), access, 401, false},
		{"wrong audience", iss.Sign("rsa", with(oidctest.Claims{"aud": "other"})), access, 401, false},
		{"expired", iss.Sign("rsa", with(oidctest.Claims{"exp": past})), access, 401, false},
		{"invalid signature", head + "." + forged[:len(forged)-8] + "AAAAAAAA", access, 401, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The rig's person sets up what a person could do now.
			r := ready(t)
			confirm := confirmBody(r.challenge(qJob))
			q := service.NewQueueService(service.QueueConfig{
				Store: r.store, Auth: tc.auth, Artifacts: r.files, Records: r.files, Objects: r.files,
				NewJobID: func() string { return "pjob_x" }, NewAttemptID: func() string { return "attempt_x" }, Now: r.clock,
			})
			if err := q.Register(t.Context(), domain.PrinterInfo{ID: qPrinter, DisplayName: "Test", Driver: domain.DriverFake}, r.machine); err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			Register(mux, Config{Version: "v-test", Feed: service.NewStatusFeed(), Queue: q})
			h := WithMiddleware(WithAccess(tc.auth, mux))
			r.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				for _, k := range []string{
					"X-WorkFort-User", "X-WorkFort-Subject", "X-WorkFort-Actor-Type", "X-WorkFort-Human-Session",
					"X-Forwarded-User", "X-Actor-Type", "X-Auth-Request-User", "Remote-User",
				} {
					req.Header.Set(k, "usr_kim")
				}
				req.Header.Set("X-Forwarded-Access-Token", good)
				req.Header.Set("Cookie", "access_token="+good)
				h.ServeHTTP(w, req)
			})
			for path, body := range map[string]any{
				"confirmation-challenge": nil, "confirm-start": confirm,
				"resume":             flat{"expected_pause_generation": "1", "expected_connection_generation": "42"},
				"reconcile-dispatch": flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"},
			} {
				if a := r.call(tc.token, http.MethodPost, "/v1/jobs/"+qJob+"/"+path+"?access_token="+good, body); a.status != tc.status {
					t.Errorf("%s: %d, want %d: %s", path, a.status, tc.status, a.body)
				}
			}
			if sent := r.machine.Sent(); len(sent) != 0 {
				t.Errorf("commands %v", sent)
			}
			for line := range strings.SplitSeq(r.auditText(), "\n") {
				if strings.Contains(line, iss.URL) && strings.Contains(line, "|human|") {
					t.Errorf("in the audit log as a person: %s", line)
				}
			}
			read, add := tc.status, tc.status
			if tc.mayQueue {
				read, add = 200, 201
			}
			if a := r.call(tc.token, http.MethodGet, "/v1/jobs/"+qJob, nil); a.status != read {
				t.Errorf("queue:read: %d, want %d", a.status, read)
			}
			enqueue := flat{"printable_artifact_id": qGCode, "options": flat{"bed_type": "Smooth Plate"}}
			if a := r.call(tc.token, http.MethodPost, "/v1/printers/"+qPrinter+"/jobs", enqueue); a.status != add {
				t.Errorf("queue:enqueue: %d, want %d: %s", a.status, add, a.body)
			}
		})
	}
	t.Run("the person themselves", func(t *testing.T) {
		t.Parallel()
		r := ready(t, signedIn(access, good))
		r.challenge(qJob)
	})
}
