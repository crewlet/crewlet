package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// turningIssuer issues the variable VENDOR as now says: a token, or an error a wait
// clears (passes) or none does, or nothing to a seat that is off.
type turningIssuer struct {
	vendorIssuer
	err    error
	passes bool
	off    bool
	gone   bool
}

func (v *turningIssuer) variable(*Company, string) string {
	if v.gone {
		return ""
	}
	return v.name
}
func (v *turningIssuer) refusal(err error) (string, bool) { return err.Error(), v.passes }
func (v *turningIssuer) issuing(c *Company, seat *org.Role, env *config.Resolver) issueFunc {
	if v.off {
		return nil
	}
	if v.err != nil {
		return func(context.Context, time.Duration) (issuedToken, error) { return issuedToken{}, v.err }
	}
	return v.vendorIssuer.issuing(c, seat, env)
}

const renewedSandbox = `
      env: {VENDOR_TOKEN: "${VENDOR}", VENDOR_HEADER: "Bearer ${VENDOR}", TOOL_TOKEN: "${TOOL_SECRET}", MODE: strict}
      setup:
        - {name: login, files: {".vendor/token": "${VENDOR}"}, commands: ["true"]}
      mcp: {servers: [tracker, vendor]}
`

// WHAT A BOX IS GIVEN IS READ AGAIN FOR ITS ISSUED CREDENTIALS ALONE, and no answer
// and a no are two answers: a renewed one takes the old one's place everywhere, one
// nobody answered for keeps the value read before, and one that is refused, that the
// seat is no longer issued or that its company no longer names goes nowhere. All
// else is as first read, though the store holds another value by now, or a value
// held under the name as at the first read.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: keep the old
// value on a refusal, or for a seat that is off, or a name withdrawn; drop it on no
// answer; read a sealed secret again; renew the environment, the file or the server
// alone; leave a server as first read; say nothing.
func TestABoxsIssuedCredentialsAreReadAgain(t *testing.T) {
	refused := errors.New("the vendor said no")
	for name, tc := range map[string]struct {
		then func(t *testing.T, e *Engine, v *turningIssuer)
		want string
		says string
	}{
		"renewed":         {func(_ *testing.T, _ *Engine, v *turningIssuer) { v.token = "second-token" }, "second-token", ""},
		"no answer":       {func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err, v.passes = refused, true }, "first-token", "sandbox_credential_not_renewed"},
		"refused":         {func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err = refused }, "", "sandbox_credential_gone_as_box_started"},
		"the seat is off": {func(_ *testing.T, _ *Engine, v *turningIssuer) { v.off = true }, "", "sandbox_credential_gone_as_box_started"},
		"the integration is off": {func(_ *testing.T, _ *Engine, v *turningIssuer) { v.gone = true }, "",
			"sandbox_credential_gone_as_box_started"},
		"the company names it no longer": {func(t *testing.T, e *Engine, _ *turningIssuer) {
			now, _, _ := valuesCompany(t, `
      env: {TOOL_TOKEN: "${TOOL_SECRET}"}
      mcp: {servers: [tracker]}
`)
			e.epoch.current.Store(now)
		}, "", "sandbox_credential_gone_as_box_started"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureEngineLogs(t)
			vendor := &turningIssuer{vendorIssuer: vendorIssuer{name: "VENDOR", token: "first-token"}}
			environ := config.MapSource{"TOOL_SECRET": "tool-value", "TRACKER_TOKEN": "tracker-value"}
			c, seat, agent := valuesCompany(t, renewedSandbox)
			e := &Engine{issuers: []seatIssuer{vendor}, environ: environ}
			e.epoch.current.Store(c)
			first := givenNow(t, e, c, seat, agent)
			if first.Renew == nil || first.Env["VENDOR_TOKEN"] != "first-token" || fmt.Sprint(first.Issued) != "[first-token]" {
				t.Fatalf("the premise: a box is given an issued credential it can read again, not %+v", first)
			}
			environ["TOOL_SECRET"] = "changed-since"
			tc.then(t, e, vendor)

			got := first.Renew(t.Context())
			header := ""
			if tc.want != "" {
				header = "Bearer " + tc.want
			}
			if len(got.Setup) != len(first.Setup) || got.Env["VENDOR_TOKEN"] != tc.want || got.Env["VENDOR_HEADER"] != header ||
				got.Setup[len(got.Setup)-1].Files[".vendor/token"] != tc.want {
				t.Errorf("the box is given %v and the setup %+v, want the credential as %q", got.Env, got.Setup, tc.want)
			}
			if tc.want != "first-token" && strings.Contains(fmt.Sprintf("%+v", got), "first-token") {
				t.Errorf("the box is given the credential it no longer has: %+v", got)
			}
			if got.Env["TOOL_TOKEN"] != "tool-value" || got.Env["MODE"] != "strict" ||
				got.MCPServers["tracker"].Headers["Authorization"] != "Bearer tracker-value" {
				t.Errorf("the box is given %v and the servers %v, want all else as first read", got.Env, got.MCPServers)
			}
			if server, had := got.MCPServers["vendor"]; had != (tc.want != "") || server.Headers["Authorization"] != header {
				t.Errorf("the box's server of the credential is %+v, want it handed %q, or withheld for none", server, header)
			}
			if said := logs.records("sandbox_mcp_server_withheld", "builder"); (len(said) > 0) != (tc.want == "") {
				t.Errorf("the server is said to be withheld as %v, with the credential %q", said, tc.want)
			}
			for _, line := range []string{"sandbox_credential_not_renewed", "sandbox_credential_gone_as_box_started"} {
				if said := logs.records(line, "builder"); (len(said) > 0) != (line == tc.says) {
					t.Errorf("%s is said as %v, want it said: %v", line, said, line == tc.says)
				}
			}
			if again := first.Renew(t.Context()); again.Env["VENDOR_TOKEN"] != tc.want {
				t.Errorf("read once more the credential is %q, want %q", again.Env["VENDOR_TOKEN"], tc.want)
			}
		})
	}
}

// A CREDENTIAL MISSING AS THE LAUNCH FIRST READ IT IS SAID THEN, AND TAKEN UP IF IT
// CAME MEANWHILE; and a launch that reads nothing issued reads nothing again.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: say no gap at
// the first read; leave out what the first read lacked; read again for a seat that is
// issued nothing.
func TestACredentialThatCameWhileItsBoxStartedIsHandedOver(t *testing.T) {
	logs := captureEngineLogs(t)
	vendor := &turningIssuer{vendorIssuer: vendorIssuer{name: "VENDOR", token: "late-token"},
		err: errors.New("not yet"), passes: true}
	c, seat, agent := valuesCompany(t, renewedSandbox)
	e := &Engine{issuers: []seatIssuer{vendor}, environ: config.MapSource{"TOOL_SECRET": "tool-value"}}
	e.epoch.current.Store(c)
	first := givenNow(t, e, c, seat, agent)
	if said := logs.records("sandbox_env_unresolved", "builder"); len(said) != 1 || !strings.Contains(fmt.Sprint(said[0]), "VENDOR") {
		t.Errorf("the missing credential is told as %v, want one line that names it", said)
	}
	vendor.err = nil
	if got := first.Renew(t.Context()); got.Env["VENDOR_HEADER"] != "Bearer late-token" {
		t.Errorf("the box is given %v, want the credential that came meanwhile", got.Env)
	}
	c, seat, agent = valuesCompany(t, launchedSandbox)
	e.epoch.current.Store(c)
	if given := givenNow(t, e, c, seat, agent); given.Renew != nil || given.Issued != nil {
		t.Error("a launch that names no issued credential reads its values again")
	}
}
