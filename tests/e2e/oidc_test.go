package e2e_test

import (
	"fmt"
	"net/http"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

// TestPersonSignsIn: with an issuer in the configuration, a person gets past
// the denial of what only a person may do, up to the printer that is not ready.
// An agent with the same grant does not.
func TestPersonSignsIn(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	sb := newSandbox(t).usePrinter(newPrinter(t, statusIdle)).set("REPLICATOR_PRINTER_ID", "prt_real")
	sb.writeSecrets("operator:\n  token: " + operatorToken + "\n")
	sb.writeConfig(fmt.Sprintf(`auth:
  oidc:
    issuer: %s
    audience: scope-web
    grants:
      - {subject: "*", printers: ["*", unassigned], permissions: ["*"]}
      - {subject: agent-7, printers: [prt_real], permissions: ["*"]}
`, iss.URL))
	d := startDaemon(t, sb)
	awaitPrinter(d)
	person := iss.Sign("rsa", oidctest.Claims{"sub": "usr_kim", "aud": "scope-web"})
	agent := iss.Sign("rsa", oidctest.Claims{"sub": "agent-7", "aud": "scope-web", "type": "agent"})

	const js = "application/json"
	file := d.upload(person, "GCODE", "", "part.gcode", "G28\n", http.StatusCreated)
	out := &replicatorv1.PrintJobResponse{}
	d.sendAs(person, http.MethodPost, "/v1/printers/prt_real/jobs", js,
		fmt.Sprintf(`{"printable_artifact_id":%q,"options":{"bed_type":"Smooth Plate"}}`, file.GetArtifactId()), http.StatusCreated, out)
	job := "/v1/jobs/" + out.GetJob().GetJobId()
	d.sendAs(person, http.MethodPost, job+"/confirmation-challenge", js, `{}`, http.StatusConflict, nil)
	d.sendAs(agent, http.MethodPost, job+"/confirmation-challenge", js, `{}`, http.StatusForbidden, nil)
	d.sendAs(operatorToken, http.MethodPost, job+"/confirmation-challenge", js, `{}`, http.StatusForbidden, nil)
	d.sendAs(agent, http.MethodGet, job, "", "", http.StatusOK, nil)
	d.sendAs(person, http.MethodGet, "/v1/status", "", "", http.StatusForbidden, nil)
}
