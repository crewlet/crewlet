package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// turningIssuer issues the variable VENDOR as now says: a token, one that ran out
// a while ago (over), or an error, a clear no where no says so, or nothing to a seat that is off.
// Every error of its is told as a person's to fix, which decides nothing here.
type turningIssuer struct {
	vendorIssuer
	err  error
	no   bool
	over time.Duration
	off  bool
	gone bool
}

func (v *turningIssuer) variable(*Company, string) string {
	if v.gone {
		return ""
	}
	return v.name
}
func (v *turningIssuer) withdrawn(error) bool { return v.no }
func (v *turningIssuer) issuing(c *Company, seat *org.Role, env *config.Resolver) issueFunc {
	if v.off {
		return nil
	}
	if v.err != nil {
		return func(context.Context, time.Duration) (issuedToken, error) { return issuedToken{}, v.err }
	}
	issue := v.vendorIssuer.issuing(c, seat, env)
	return func(ctx context.Context, life time.Duration) (issuedToken, error) {
		token, err := issue(ctx, life)
		if v.over > 0 {
			token.ExpiresAt = time.Now().Add(-v.over)
		}
		return token, err
	}
}

const renewedSandbox = `
      env: {VENDOR_TOKEN: "${VENDOR}", VENDOR_HEADER: "Bearer ${VENDOR}", TOOL_TOKEN: "${TOOL_SECRET}", MODE: strict}
      setup:
        - {name: login, files: {".vendor/token": "${VENDOR}"}, commands: ["true"]}
      mcp: {servers: [tracker, vendor]}
`

// WHAT A BOX IS GIVEN IS READ AGAIN FOR ITS ISSUED CREDENTIALS ALONE, and no answer
// and a no are two: a renewed one takes the old one's place everywhere; one nobody
// answered for stays while it is good, with room for a clock ahead; one refused, or
// that the seat or its company no longer has, goes nowhere. All else is as first
// read, whatever the store holds by now. A refusal on no list is said once.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: keep the old
// value on a no; drop it on no answer; keep one that has run out, or drop it the
// moment it has; read a sealed secret again; renew the environment, the file or the
// server alone; leave a server as first read; say nothing, or a refusal twice; name
// the company's own value as issued, or none.
func TestABoxsIssuedCredentialsAreReadAgain(t *testing.T) {
	refused := errors.New("the vendor said no")
	for name, tc := range map[string]struct {
		then func(t *testing.T, e *Engine, v *turningIssuer)
		want string
		says string
		over time.Duration
	}{
		"renewed": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.token = "second-token" }, want: "second-token"},
		"no answer": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err = refused }, want: "first-token",
			says: "sandbox_credential_not_renewed"},
		"refused": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err, v.no = refused, true },
			says: "sandbox_credential_gone_as_box_started"},
		"no answer, and run out by this clock alone": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err = refused },
			want: "first-token", says: "sandbox_credential_not_renewed", over: expiryRoom - time.Minute},
		"no answer, and run out": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.err = refused },
			says: "sandbox_credential_gone_as_box_started", over: expiryRoom + time.Second},
		"refused, and the company holds its own": {then: func(_ *testing.T, e *Engine, v *turningIssuer) {
			v.err, v.no = refused, true
			e.environ.(config.MapSource)["VENDOR"] = "a-persons-own"
		}, want: "a-persons-own"},
		"cut off by its own bound": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) {
			v.err, v.no = fmt.Errorf("the vendor said no: %w", context.DeadlineExceeded), true
		}, want: "first-token", says: "sandbox_credential_not_renewed"},
		"the seat is off": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.off = true }, says: "sandbox_credential_gone_as_box_started"},
		"the integration is off": {then: func(_ *testing.T, _ *Engine, v *turningIssuer) { v.gone = true },
			says: "sandbox_credential_gone_as_box_started"},
		"the company names it no longer": {then: func(t *testing.T, e *Engine, _ *turningIssuer) {
			now, _, _ := valuesCompany(t, `
      env: {TOOL_TOKEN: "${TOOL_SECRET}"}
      mcp: {servers: [tracker]}
`)
			e.epoch.current.Store(now)
		}, says: "sandbox_credential_gone_as_box_started"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureEngineLogs(t)
			vendor := &turningIssuer{vendorIssuer: vendorIssuer{name: "VENDOR", token: "first-token"},
				over: tc.over}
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
			// ONLY WHAT THE INTEGRATION ISSUED IS NAMED SO.
			var minted []string
			if tc.want != "" && tc.want != "a-persons-own" {
				minted = []string{tc.want}
			}
			if !slices.Equal(first.Minted, []string{"first-token"}) || !slices.Equal(got.Minted, minted) {
				t.Errorf("named as issued: %q, then %q; want the first token, then %q", first.Minted, got.Minted, minted)
			}
			// EMPTIED ON A NO ALONE.
			keeps := map[string]bool{".vendor/token": tc.want != "" || name == "no answer, and run out"}
			if !first.IssuedFiles[".vendor/token"] || !maps.Equal(got.IssuedFiles, keeps) {
				t.Errorf("the credential's files may keep it as %v, then %v; want it kept, then %v",
					first.IssuedFiles, got.IssuedFiles, keeps)
			}
			unlisted := 0
			if strings.HasPrefix(name, "no answer") {
				unlisted = 1
			}
			said := logs.records("sandbox_credential_refusal_unlisted", "builder")
			if len(said) != unlisted || unlisted == 1 && !strings.Contains(fmt.Sprint(said[0]), refused.Error()) {
				t.Errorf("a refusal on no list is said as %v over two reads, want %d line with its answer", said, unlisted)
			}
			if strings.Contains(fmt.Sprint(said), "first-token") {
				t.Errorf("the line carries the credential: %v", said)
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
		err: errors.New("not yet")}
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

// GIT READS A CONFIGURATION WITH NO HOLE where one of its counted entries holds a
// credential the seat does not have, at the launch's first read and at a later one: that
// entry goes, the others stay, and Gitlet's own join them behind.
//
// Mutation: leave out the entry's value alone.
func TestACountedGitEntryWithoutItsCredentialLeavesNoHole(t *testing.T) {
	t.Parallel()
	const block = `
      env:
        GIT_CONFIG_COUNT: "3"
        GIT_CONFIG_KEY_0: core.abbrev
        GIT_CONFIG_VALUE_0: "12"
        GIT_CONFIG_KEY_1: http.extraHeader
        GIT_CONFIG_VALUE_1: "Authorization: Bearer ${VENDOR}"
        GIT_CONFIG_KEY_2: core.editor
        GIT_CONFIG_VALUE_2: "true"
`
	check := func(when string, env map[string]string, entries ...string) {
		t.Helper()
		var got []string
		n, _ := strconv.Atoi(env[sandbox.GitConfigCountVar])
		for i := range n {
			got = append(got, env[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)]+"="+env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)])
		}
		if !slices.Equal(got, entries) {
			t.Errorf("%s: git is handed %q, want %q", when, got, entries)
		}
		with, err := sandbox.BoxGit{Base: "https://git.example.com/box/git", User: "run", Token: "made-up"}.Env(env)
		if err != nil || with["GIT_CONFIG_KEY_"+strconv.Itoa(n)] == "" {
			t.Errorf("%s: on a node with Gitlet the run is given %v (%v), want its entries behind", when, with, err)
		}
	}
	vendor := &turningIssuer{vendorIssuer: vendorIssuer{name: "VENDOR", token: "first-token"}}
	c, seat, agent := valuesCompany(t, block)
	e := &Engine{issuers: []seatIssuer{vendor}, environ: config.MapSource{}}
	e.epoch.current.Store(c)
	first := givenNow(t, e, c, seat, agent)
	check("with it", first.Env, "core.abbrev=12", "http.extraHeader=Authorization: Bearer first-token", "core.editor=true")
	vendor.err, vendor.no = errors.New("the vendor said no"), true
	check("read again without it", first.Renew(t.Context()).Env, "core.abbrev=12", "core.editor=true")
	check("launched without it", givenNow(t, e, c, seat, agent).Env, "core.abbrev=12", "core.editor=true")
}

// WHAT KEEPS A SERVER FROM A BOX IS SAID ONCE A LAUNCH, though the box's servers are
// read three times; one only its credential kept out is asked for again, and given to
// the box once that came.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: ask for every
// server at each read; ask only for those the box has.
func TestWhatKeepsAServerFromABoxIsSaidOnce(t *testing.T) {
	logs := captureEngineLogs(t)
	vendor := &turningIssuer{vendorIssuer: vendorIssuer{name: "VENDOR", token: "late-token"},
		err: errors.New("the vendor said no"), no: true}
	c, seat, agent := valuesCompany(t, renewedSandbox)
	for i := range c.Config.MCPServers {
		if c.Config.MCPServers[i].Name == "tracker" {
			c.Config.MCPServers[i].Enabled = org.Off()
		}
	}
	e := &Engine{issuers: []seatIssuer{vendor}, environ: config.MapSource{"TOOL_SECRET": "tool-value"}}
	e.epoch.current.Store(c)
	first := givenNow(t, e, c, seat, agent)
	if len(first.MCPServers) != 0 || !maps.Equal(first.IssuedFiles, map[string]bool{".vendor/token": false}) {
		t.Fatalf("the premise: the box is given no server and has no credential, not %+v", first)
	}
	first.Renew(t.Context())
	vendor.err, vendor.no = nil, false
	last := first.Renew(t.Context())
	if _, has := last.MCPServers["vendor"]; !has || len(last.MCPServers) != 1 || !last.IssuedFiles[".vendor/token"] {
		t.Errorf("the box's servers are %v and its credential's files %v, want the one whose credential came, and it kept",
			last.MCPServers, last.IssuedFiles)
	}
	for _, line := range []string{"sandbox_mcp_server_off", "sandbox_mcp_server_withheld"} {
		if said := logs.records(line, "builder"); len(said) != 1 {
			t.Errorf("%s is said %d times over three reads, want once: %v", line, len(said), said)
		}
	}
}
