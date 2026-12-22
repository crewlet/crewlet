package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	awsint "github.com/crewlet/crewlet/internal/aws"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// vendorIssuer is an issuer of the variable name for every agent seat, which
// answers with token once takes has passed, or with its request's end.
type vendorIssuer struct {
	name, token string
	takes       time.Duration
	asked       func()
}

func (v *vendorIssuer) kind() integration.Kind           { return integration.Kind(strings.ToLower(v.name)) }
func (v *vendorIssuer) variable(*Company, string) string { return v.name }
func (v *vendorIssuer) refusal(err error) (string, bool) { return err.Error(), true }
func (v *vendorIssuer) words() issuedWords               { return issuedWords{retried: "it is asked again"} }
func (v *vendorIssuer) issuing(*Company, *org.Role, *config.Resolver) issueFunc {
	return func(ctx context.Context, _ time.Duration) (issuedToken, error) {
		if v.asked != nil {
			v.asked()
		}
		select {
		case <-time.After(v.takes): //fixedwait:simulated a vendor's answer, on the case's bubble clock; at once in every other
			return issuedToken{Token: v.token, ExpiresAt: time.Now().Add(time.Hour)}, nil
		case <-ctx.Done():
			return issuedToken{}, fmt.Errorf("%s did not answer: %w", v.name, ctx.Err())
		}
	}
}

// valuesCompany is a company whose agent `builder` has sandbox as its
// role.sandbox and may use the server tracker, and what a launch of it needs.
func valuesCompany(t *testing.T, sandboxBlock string) (*Company, *org.Role, *harness.Provider) {
	t.Helper()
	c := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    claude: {model: claude-sonnet-5}
mcp_servers:
  - name: tracker
    transport: http
    url: "https://mcp.example.com/"
    headers: {Authorization: "Bearer ${TRACKER_TOKEN}"}
    tools: {default: allow}
roles:
  - name: Builder
    handle: builder
    llm: claude
    sandbox:
`+sandboxBlock)
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	c.catalogue = manager
	seat := c.Org.AgentSeatByHandle("builder")
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatalf("the executor chain: %v", err)
	}
	return c, seat, member.Provider.(*harness.Provider)
}

const launchedSandbox = `
      env: {TOOL_TOKEN: "${TOOL_SECRET}", MODE: strict}
      mcp: {servers: [tracker]}
`

// A LAUNCH'S WHOLE READ HAS ONE DEADLINE, AND ITS CREDENTIALS SHARE IT. The
// launch holds its box's memory while they are issued, so six slow vendors are
// asked side by side and cost what the slowest does; one that does not answer
// in time is withheld with its reason, the others are handed over, and the
// launch goes on.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: issue
// them one after another; bound each issue rather than the read; no bound.
func TestALaunchsCredentialsShareOneDeadline(t *testing.T) {
	logs := captureEngineLogs(t)
	synctest.Test(t, func(t *testing.T) {
		env := "      env:\n"
		var issuers []seatIssuer
		for i := range 6 {
			name := fmt.Sprintf("VENDOR_%d", i)
			env += fmt.Sprintf("        %s: \"${%s}\"\n", name, name)
			issuers = append(issuers, &vendorIssuer{name: name, token: "token-" + name, takes: launchReadBound - time.Second})
		}
		issuers[5].(*vendorIssuer).takes = 10 * launchReadBound
		c, seat, agent := valuesCompany(t, env)
		e := &Engine{environ: config.MapSource{}, issuers: issuers}
		e.epoch.current.Store(c)

		began := time.Now()
		given := e.launchGiven(t.Context(), c, seat, agent, nil)
		if took := time.Since(began); took != launchReadBound {
			t.Errorf("the read took %v, want its one deadline, %v", took, launchReadBound)
		}
		for i := range 5 {
			name := fmt.Sprintf("VENDOR_%d", i)
			if given.Env[name] != "token-"+name || !slices.Contains(given.Secrets, "token-"+name) {
				t.Errorf("%s was handed as %q, want the token its vendor answered in time with", name, given.Env[name])
			}
		}
		if _, handed := given.Env["VENDOR_5"]; handed {
			t.Error("a vendor that never answered was handed over")
		}
	})
	withheld := logs.records("sandbox_env_unresolved", "builder")
	if len(withheld) != 1 || !strings.Contains(fmt.Sprint(withheld[0]), "VENDOR_5 did not answer") {
		t.Errorf("the withheld credential is told as %v, want one line with its vendor's reason", withheld)
	}
}

// THE READ IS CUT NO SOONER THAN ANY ISSUER'S OWN CLIENT CUTS A REQUEST, or a
// credential its vendor was about to answer would be withheld.
func TestALaunchsReadOutlastsEveryIssuersRequest(t *testing.T) {
	t.Parallel()
	for vendor, bound := range map[string]time.Duration{
		"AWS": awsint.ClientTimeout, "Google": googleauth.ClientTimeout, "GitHub": github.ClientTimeout,
	} {
		if launchReadBound < bound {
			t.Errorf("a launch's read is cut after %v, before %s's client gives up on one request (%v)",
				launchReadBound, vendor, bound)
		}
	}
}

// WHICH NAMES A BOX IS GIVEN IS ITS LAUNCH'S OWN COMPANY'S TO SAY, AND WHAT EACH
// HOLDS IS WHAT IT HOLDS NOW. A company applied while the launch waited adds no
// variable and no server its instructions do not name, and a secret changed
// meanwhile is handed as it is now. A credential neither reads is not issued.
//
// Mutations, each red: read the names off the running company; keep the values
// the launch would have read before its wait; issue every credential the seat
// may have.
func TestALaunchTakesItsNamesFromItsOwnCompanyAndTheirValuesFromNow(t *testing.T) {
	t.Parallel()
	c, seat, agent := valuesCompany(t, launchedSandbox)
	environ := config.MapSource{"TOOL_SECRET": "tool-before", "TRACKER_TOKEN": "tracker-before", "ADDED": "added"}
	issued := 0
	e := &Engine{environ: environ, issuers: []seatIssuer{
		&vendorIssuer{name: "UNREAD", token: "unread-token", asked: func() { issued++ }}}}
	now, _, _ := valuesCompany(t, `
      env: {TOOL_TOKEN: "${TOOL_SECRET}", MODE: loose, NEW_NAME: "${ADDED}"}
      mcp: {servers: [tracker]}
`)
	e.epoch.current.Store(now)
	environ["TOOL_SECRET"], environ["TRACKER_TOKEN"] = "tool-now", "tracker-now"

	given := e.launchGiven(t.Context(), c, seat, agent, nil)
	if _, added := given.Env["NEW_NAME"]; added || given.Env["MODE"] != "strict" || given.Env["TOOL_TOKEN"] != "tool-now" {
		t.Errorf("the box was given %v, want its own launch's names with their values as they are now", given.Env)
	}
	if got := given.MCPServers["tracker"].Headers["Authorization"]; got != "Bearer tracker-now" ||
		len(given.MCPServers) != 1 {
		t.Errorf("the box's servers are %+v, want tracker alone, with its token as it is now", given.MCPServers)
	}
	if issued != 0 {
		t.Errorf("a credential the launch does not read was issued %d times", issued)
	}
}

// A CREDENTIAL TAKEN FROM THE SEAT WHILE ITS LAUNCH WAITED IS WITHHELD, though
// the store still holds its value: one its settings stopped naming, one of a
// server taken from it, and one an integration no longer issues it. Each is
// said, and a setting that is no reference is still the launch's.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: judge
// the names by the launch's company alone; leave the store's value answering a
// withdrawn name; issue one to a seat its integration was taken from.
func TestACredentialWithdrawnWhileALaunchWaitedIsWithheld(t *testing.T) {
	logs := captureEngineLogs(t)
	issued := 0
	vendor := &vendorIssuer{name: "VENDOR", token: "vendor-token", asked: func() { issued++ }}
	c, seat, agent := valuesCompany(t, `
      env: {TOOL_TOKEN: "${TOOL_SECRET}", KEPT_TOKEN: "${KEPT_SECRET}", VENDOR_TOKEN: "${VENDOR}", MODE: strict}
      mcp: {servers: [tracker]}
`)
	e := &Engine{issuers: []seatIssuer{vendor}, environ: config.MapSource{
		"TOOL_SECRET": "tool-value", "KEPT_SECRET": "kept-value", "TRACKER_TOKEN": "tracker-value", "VENDOR": "stale-value"}}
	e.epoch.current.Store(c)
	if given := e.launchGiven(t.Context(), c, seat, agent, nil); given.Env["TOOL_TOKEN"] != "tool-value" ||
		given.Env["VENDOR_TOKEN"] != "vendor-token" || len(given.MCPServers) != 1 || issued != 1 {
		t.Fatalf("the premise: a launch of the running company is given every credential, not %+v", given)
	}
	now, _, _ := valuesCompany(t, `
      env: {KEPT_TOKEN: "${KEPT_SECRET}"}
`)
	e.epoch.current.Store(now)

	given := e.launchGiven(t.Context(), c, seat, agent, nil)
	if want := map[string]string{"KEPT_TOKEN": "kept-value", "MODE": "strict"}; !holdsPairs(given.Env, want) ||
		given.Env["TOOL_TOKEN"] != "" || given.Env["VENDOR_TOKEN"] != "" || len(given.MCPServers) != 0 || issued != 1 {
		t.Errorf("the box was given %v and the servers %v, over %d issues; want none of what was withdrawn",
			given.Env, given.MCPServers, issued)
	}
	for _, gone := range []string{"tool-value", "vendor-token", "tracker-value", "stale-value"} {
		if strings.Contains(fmt.Sprintf("%+v", given), gone) {
			t.Errorf("the box was handed the withdrawn %q: %+v", gone, given)
		}
	}
	const says = "taken out of this agent's configuration while the run waited to start"
	env := logs.records("sandbox_env_unresolved", "builder")
	server := logs.records("sandbox_mcp_server_withheld", "builder")
	if len(env) != 1 || !strings.Contains(fmt.Sprint(env[0]), says) || len(server) != 1 ||
		!strings.Contains(fmt.Sprint(server[0]), says) {
		t.Errorf("the withdrawal is told as %v and %v, want each to say why", env, server)
	}
}

// holdsPairs reports whether have holds every pair of want.
func holdsPairs(have, want map[string]string) bool {
	for name, value := range maps.All(want) {
		if have[name] != value {
			return false
		}
	}
	return true
}

// A SEAT THE COMPANY NO LONGER HAS IS GIVEN NO CREDENTIAL at a launch it began
// before it left.
func TestALaunchOfASeatThatLeftIsGivenNoCredential(t *testing.T) {
	t.Parallel()
	c, seat, agent := valuesCompany(t, launchedSandbox)
	e := &Engine{environ: config.MapSource{"TOOL_SECRET": "tool-value", "TRACKER_TOKEN": "tracker-value"}}
	now := companyFor(t, "name: Acme\nroles:\n  - {name: Owner, handle: owner, kind: human}\n")
	e.epoch.current.Store(now)
	given := e.launchGiven(t.Context(), c, seat, agent, nil)
	if given.Env["TOOL_TOKEN"] != "" || len(given.MCPServers) != 0 {
		t.Errorf("a seat that left was given %v and %v", given.Env, given.MCPServers)
	}
}

// A LAUNCH ISSUES ITS SEAT'S CREDENTIALS ONCE THE JOB IS NAMED, by the launch's
// own read ([sandbox.LaunchRequest.Given]), never as its request is built: they
// would run out while it waits.
//
// Mutation: read what the box is given before [sandbox.Coordinator.Launch],
// and it goes red.
func TestALaunchIssuesItsSeatsCredentialsAfterItsJobIsNamed(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code", model: "claude-golden"})
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"VENDOR_TOKEN": "${VENDOR}"}}
	e := launchReadyEngine(t, c)
	asked, named := 0, false
	e.issuers = []seatIssuer{&vendorIssuer{name: "VENDOR", token: "vendor-token", asked: func() {
		asked++
		_, found, err := e.sandbox.Load().pending.Get(t.Context(), "t1")
		named = found && err == nil
	}}}
	l := launcherOn(e, c, seat, "t1")
	if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil)); err != nil {
		t.Fatalf("LaunchExecutor: %v", err)
	}
	if asked != 1 || !named {
		t.Errorf("the credential was issued %d times, its job on record then %v; want once, after it", asked, named)
	}
}
