package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	awsint "github.com/crewlet/crewlet/internal/aws"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/tools"
)

// vendorIssuer is an issuer of the variable name for every agent seat, which
// answers with token once takes has passed, or with its request's end; busy, it
// answers nothing but 503, asked again every second as a vendor's client does.
type vendorIssuer struct {
	name, token string
	takes       time.Duration
	busy        bool
	asked       func()
}

func (v *vendorIssuer) kind() integration.Kind           { return integration.Kind(strings.ToLower(v.name)) }
func (v *vendorIssuer) variable(*Company, string) string { return v.name }

// refusal knows no error of its own, so it reads each as a person's to fix.
func (v *vendorIssuer) refusal(err error) (string, bool) { return err.Error(), false }
func (v *vendorIssuer) withdrawn(error) bool             { return false }
func (v *vendorIssuer) words() issuedWords {
	return issuedWords{retried: "it is asked again", refused: "somebody has to fix it"}
}
func (v *vendorIssuer) issuing(*Company, *org.Role, *config.Resolver) issueFunc {
	return func(ctx context.Context, _ time.Duration) (issuedToken, error) {
		if v.asked != nil {
			v.asked()
		}
		for v.busy {
			select {
			case <-time.After(time.Second): //fixedwait:simulated a client's wait before it asks a busy vendor again
			case <-ctx.Done():
				return issuedToken{}, ctx.Err()
			}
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
  - name: vendor
    transport: http
    url: "https://vendor.example.com/"
    headers: {Authorization: "Bearer ${VENDOR}"}
    tools: {default: allow}
roles:
  - name: Builder
    handle: builder
    llm: claude
    sandbox:
`+sandboxBlock)
	seat := c.Org.AgentSeatByHandle("builder")
	return c, seat, launchable(t, c, seat)
}

// launchable gives c a catalogue with a double for the direct cell, and answers
// the entry a launch of seat runs on.
func launchable(t *testing.T, c *Company, seat *org.Role) *harness.Provider {
	t.Helper()
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	c.catalogue = manager
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatalf("the executor chain: %v", err)
	}
	return member.Provider.(*harness.Provider)
}

// givenNow is what the box of a turn's first launch of seat on agent under c is
// given, with a surface of no tools.
func givenNow(t *testing.T, e *Engine, c *Company, seat *org.Role, agent *harness.Provider) sandbox.Given {
	t.Helper()
	given, err := e.launchGiven(t.Context(), c, seat, agent, nil, false)
	if err != nil {
		t.Fatalf("launchGiven: %v", err)
	}
	return given
}

const launchedSandbox = `
      env: {TOOL_TOKEN: "${TOOL_SECRET}", MODE: strict}
      mcp: {servers: [tracker]}
`

// A LAUNCH'S WHOLE READ HAS ONE DEADLINE, AND ITS CREDENTIALS SHARE IT. The
// launch holds its box's memory while they are issued, so six slow vendors are
// asked side by side and cost what the slowest does; one that does not answer
// in time is withheld with its reason, the others are handed over, and the
// launch goes on. NOT ANSWERED IN TIME IS NOBODY'S TO FIX, whether the vendor
// said nothing or 503 until then: it is told as asked again, though the issuer's
// own judgement of its client's error is a person's fix.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: issue
// them one after another; bound each issue rather than the read; no bound; take
// the issuer's word on an issue the deadline ended.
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
		issuers[4].(*vendorIssuer).busy = true
		issuers[5].(*vendorIssuer).takes = 10 * launchReadBound
		c, seat, agent := valuesCompany(t, env)
		e := &Engine{environ: config.MapSource{}, issuers: issuers}
		e.epoch.current.Store(c)

		began := time.Now()
		given := givenNow(t, e, c, seat, agent)
		if took := time.Since(began); took != launchReadBound {
			t.Errorf("the read took %v, want its one deadline, %v", took, launchReadBound)
		}
		for i := range 4 {
			name := fmt.Sprintf("VENDOR_%d", i)
			if given.Env[name] != "token-"+name || !slices.Contains(given.Secrets, "token-"+name) {
				t.Errorf("%s was handed as %q, want the token its vendor answered in time with", name, given.Env[name])
			}
		}
		for _, name := range []string{"VENDOR_4", "VENDOR_5"} {
			if _, handed := given.Env[name]; handed {
				t.Errorf("%s was handed over, whose vendor never issued it", name)
			}
		}
	})
	withheld := logs.records("sandbox_env_unresolved", "builder")
	if len(withheld) != 1 {
		t.Fatalf("the withheld credentials are told as %v, want one line", withheld)
	}
	said := fmt.Sprint(withheld[0])
	if strings.Count(said, "no answer came in time") != 2 || strings.Count(said, "it is asked again") != 2 ||
		!strings.Contains(said, "VENDOR_5 did not answer") || strings.Contains(said, "somebody has to fix it") {
		t.Errorf("the withheld credentials are told as %q, want both unanswered in time and asked again", said)
	}
}

// THE READ IS CUT NO SOONER THAN ANY ISSUER'S OWN CLIENT CUTS A REQUEST, or a
// credential its vendor was about to answer would be withheld.
func TestALaunchsReadOutlastsEveryIssuersRequest(t *testing.T) {
	t.Parallel()
	for vendor, bound := range map[string]time.Duration{
		"AWS": awsint.ClientTimeout, "Google": googleauth.ClientTimeout, "GitHub": github.ClientTimeout,
		"a module's vendor": call.Timeout,
	} {
		if launchReadBound < bound {
			t.Errorf("a launch's read is cut after %v, before %s's client gives up on one request (%v)",
				launchReadBound, vendor, bound)
		}
	}
}

// A FILE THAT LOST ONE OF ITS CREDENTIALS IS KEPT NO LONGER, though the other is good: the
// box empties it, or the job would read what its vendor took away.
//
// Mutation: go by the first of them.
func TestAFileOfTwoCredentialsIsKeptForBoth(t *testing.T) {
	t.Parallel()
	files := []issuedFile{
		{names: []string{"GOOD", "GONE"}, paths: []string{"both"}},
		{names: []string{"GOOD"}, paths: []string{"one", "another"}},
	}
	want := map[string]bool{"both": false, "one": true, "another": true}
	if got := issuedFilesNow(files, map[string]bool{"GONE": true, "GOOD": false}); !maps.Equal(got, want) {
		t.Errorf("the box keeps %v, want %v", got, want)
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

	given := givenNow(t, e, c, seat, agent)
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
	if given := givenNow(t, e, c, seat, agent); given.Env["TOOL_TOKEN"] != "tool-value" ||
		given.Env["VENDOR_TOKEN"] != "vendor-token" || len(given.MCPServers) != 1 || issued != 1 {
		t.Fatalf("the premise: a launch of the running company is given every credential, not %+v", given)
	}
	now, _, _ := valuesCompany(t, `
      env: {KEPT_TOKEN: "${KEPT_SECRET}"}
`)
	e.epoch.current.Store(now)

	given := givenNow(t, e, c, seat, agent)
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
	now := companyFor(t, `
name: Acme
providers:
  llm:
    claude: {model: claude-sonnet-5}
roles:
  - {name: Owner, handle: owner, kind: human}
`)
	e.epoch.current.Store(now)
	given := givenNow(t, e, c, seat, agent)
	if given.Env["TOOL_TOKEN"] != "" || len(given.MCPServers) != 0 {
		t.Errorf("a seat that left was given %v and %v", given.Env, given.MCPServers)
	}
}

// A LAUNCH ISSUES ITS SEAT'S CREDENTIALS ONLY ONCE THE JOB IS NAMED, by the launch's
// own reads ([sandbox.LaunchRequest.Given], [sandbox.Given.Renew]), never as its
// request is built: they would run out while it waits.
//
// Mutation: read what the box is given before [sandbox.Coordinator.Launch],
// and it goes red.
func TestALaunchIssuesItsSeatsCredentialsAfterItsJobIsNamed(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code", model: "claude-golden"})
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"VENDOR_TOKEN": "${VENDOR}"}}
	e := launchReadyEngine(t, c)
	asked, first := 0, false
	e.issuers = []seatIssuer{&vendorIssuer{name: "VENDOR", token: "vendor-token", asked: func() {
		if asked++; asked == 1 {
			_, found, err := e.sandbox.Load().pending.Get(t.Context(), "t1")
			first = found && err == nil
		}
	}}}
	l := launcherOn(e, c, seat, "t1")
	if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil)); err != nil {
		t.Fatalf("LaunchExecutor: %v", err)
	}
	if asked != 2 || !first {
		t.Errorf("the credential was issued %d times, its job on record at the first: %v; want it issued for the box "+
			"and again right before the job, each after it", asked, first)
	}
}

// readNames is a [config.Source] answering every name, and noting each.
type readNames struct {
	mu    sync.Mutex
	names map[string]bool
}

func (a *readNames) Lookup(name string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.names[name] = true
	return "value-of-" + name, true
}

// EVERY NAME A LAUNCH'S READ ASKS FOR WAS JUDGED FIRST: [launchNames] says which
// variables may have been withdrawn, by the rules the read resolves them by, and
// one it misses is handed over withdrawn or not. Over a seat with a value in
// each place a launch reads one from.
//
// Mutations, each red: leave any one place out of launchNames.
func TestEveryNameALaunchReadsIsJudgedFirst(t *testing.T) {
	t.Parallel()
	c, seat, agent := valuesCompany(t, `
      env: {TOOL_TOKEN: "${TOOL_SECRET}", TWO: "${ONE_A}:${ONE_B}"}
      setup:
        - name: files
          env: {STEP_ENV: "${STEP_SECRET}"}
          files: {".a": "${WHOLE_FILE}", ".b": "${PART_FILE} beside words"}
      mcp: {servers: [tracker]}
`)
	seat.Email = "${SEAT_EMAIL}"
	seat.MCPEnv = org.MCPEnv{"tracker": {"X-Own": "${OWN_HEADER}"}}
	source := &readNames{names: map[string]bool{}}
	e := &Engine{environ: source, issuers: []seatIssuer{}, boxSupply: func(*config.Company, string) []seataccess.BoxDefault {
		return []seataccess.BoxDefault{
			{Kind: fakeCloud, Env: "CLOUD_TOKEN", Value: seataccess.BoxRef("${CLOUD_CREDENTIAL}"), Credential: true},
			{Kind: fakeCloud, Env: "CLOUD_REGION", Value: seataccess.BoxRef("${CLOUD_SETTING}")},
			{Kind: fakeCloud, File: &seataccess.BoxFile{Path: ".cloud/token", Content: seataccess.BoxContent("${CLOUD_FILE}")}},
		}
	}}
	e.epoch.current.Store(c)
	givenNow(t, e, c, seat, agent)
	judged := launchNames(c, seat, seatSandbox(c, "builder"), c.catalogue.DefaultSetup(),
		e.boxDefaults(c.Config, "builder"), e.declaredNow(c, seat))
	for _, name := range []string{"TOOL_SECRET", "ONE_A", "ONE_B", "STEP_SECRET", "WHOLE_FILE", "SEAT_EMAIL",
		"TRACKER_TOKEN", "OWN_HEADER", "CLOUD_CREDENTIAL", "CLOUD_SETTING", "CLOUD_FILE"} {
		if !source.names[name] {
			t.Errorf("the premise: the launch reads %s, but it asked only for %v", name,
				slices.Sorted(maps.Keys(source.names)))
		}
	}
	for name := range source.names {
		if !judged[name] {
			t.Errorf("the launch read %s, which launchNames does not judge, so a withdrawn one is handed over", name)
		}
	}
}

// boundedFleet is the coordination twin, refusing a status read asked under a
// context that has ended, as a fleet's store does.
type boundedFleet struct{ innerFleet }

func (f boundedFleet) IntegrationStatus(ctx context.Context, kind string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return f.innerFleet.IntegrationStatus(ctx, kind)
}

// A VENDOR THAT NEVER ANSWERS COSTS NO OTHER CREDENTIAL ITS STORY: what an
// integration waits on a person for is still read, and said, once the deadline
// the tokens share has passed.
//
// Mutation: read what is told under the tokens' deadline, and it goes red.
func TestAnUnansweredVendorLeavesTheOthersTheirStory(t *testing.T) {
	logs := captureEngineLogs(t)
	c := specCompany(t, provisioningDoc(true))
	seat := c.Org.AgentSeatByHandle("swe")
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{
		"JIRA_API_TOKEN": "${ATLASSIAN_TOKEN_SWE}", "VENDOR_TOKEN": "${VENDOR}"}}
	agent := launchable(t, c, seat)
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{backends: &Backends{Fleet: boundedFleet{coordmem.NewFleet()}},
			issuers: []seatIssuer{&vendorIssuer{name: "VENDOR", takes: 10 * launchReadBound}}}
		e.epoch.current.Store(c)
		store, err := e.IntegrationStore()
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		if err := store.RecordPass(t.Context(), statedAs(integration.KindAtlassian, integration.Finding{
			Kind: integration.FindingCredentialMissing, Detail: "the Atlassian organization's API key did not resolve"})); err != nil {
			t.Fatalf("record the pass: %v", err)
		}
		givenNow(t, e, c, seat, agent)
	})
	lines := logs.records("sandbox_env_unresolved", "swe")
	if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]), "the atlassian integration will not mint") ||
		!strings.Contains(fmt.Sprint(lines[0]), "no answer came in time") {
		t.Errorf("the withheld credentials are told as %v, want the unanswered one and what atlassian needs of a person", lines)
	}
}

// A LAUNCH HANDS OVER HOW MANY TOOLS ITS BOX'S OWN SERVERS LIST, which its
// browser is weighed beside.
//
// Mutation: hand over none, and it goes red.
func TestWhatABoxIsGivenCountsItsOwnServersTools(t *testing.T) {
	t.Parallel()
	c, seat, agent := valuesCompany(t, launchedSandbox)
	e := &Engine{environ: config.MapSource{"TOOL_SECRET": "tool-value", "TRACKER_TOKEN": "tracker-value"}}
	e.epoch.current.Store(c)
	reg := tools.NewRegistry()
	for _, tool := range []struct {
		name   string
		origin string
	}{{"read_page", tools.OriginBuiltin}, {"list_tickets", tools.Origin("tracker")}, {"file_ticket", tools.Origin("tracker")}} {
		if err := reg.Register(waitedTool{name: tool.name}, tool.origin); err != nil {
			t.Fatalf("Register(%s): %v", tool.name, err)
		}
	}
	given, err := e.launchGiven(t.Context(), c, seat, agent, tools.NewSurface("execute", reg.Snapshot(), nil), false)
	if err != nil || len(given.MCPServers) != 1 || given.MCPTools != 2 {
		t.Errorf("the box is given %d servers listing %d tools (%v), want tracker's two", len(given.MCPServers),
			given.MCPTools, err)
	}
}
