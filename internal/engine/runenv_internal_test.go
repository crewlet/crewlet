package engine

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// An executor run's own environment is held to a tool server's rule
// (package doc, "Tool server credentials"): every reference resolves, or the
// run starts without it and a line says why, unless its key is declared
// optional and is left out silently.

// runEnvDoc is a company whose engineer runs code in the fake sandbox, with
// a code-host token nothing has sealed and a test database it may go without.
const runEnvDoc = `
name: Acme
providers:
  sandbox:
    fake: true
    setup:
      - name: npm
        files:
          .npmrc: "${NPMRC_BODY}"
        env:
          NPM_TOKEN: "${NPM_TOKEN}"
        optional_keys: [.npmrc, NPM_TOKEN]
  llm:
    zulu:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "sk-ant-fake-run-env-key"}
roles:
  - name: Engineer
    handle: swe
    llm: zulu
    sandbox:
      env:
        CODE_HOST_TOKEN: "${CODE_HOST_TOKEN_SWE}"
        DATABASE_URL: "${SWE_TEST_DATABASE}"
      optional_keys: [DATABASE_URL]
`

// launchExecutor launches turnID's executor on seat through the real launcher,
// as the runner would hand it the turn's ask.
func launchExecutor(t *testing.T, e *Engine, c *Company, seat *org.Role, turnID string) error {
	t.Helper()
	l := launcherOn(e, c, seat, turnID)
	_, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil))
	return err
}

// AN EXECUTOR'S RUN CARRIES WHAT ITS ENVIRONMENT RESOLVES, leaves out what it
// declared it may go without, and carries a value it lacked once it is sealed.
//
// Optional keys are left out WHOLE, never written empty: an empty DATABASE_URL
// is a run pointed at no database, an absent one a run that knows it has none.
func TestAnExecutorRunCarriesWhatItsEnvironmentResolves(t *testing.T) {
	t.Parallel()
	c := specCompany(t, runEnvDoc)
	e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	seat := c.Org.AgentSeatByHandle("swe")
	roomForRuns(seat, 2)

	if err := launchExecutor(t, e, c, seat, "t1"); err != nil {
		t.Fatalf("an executor was refused for a code-host token nothing has sealed yet: %v", err)
	}
	if value, present := jobs.Started()[0].Env["CODE_HOST_TOKEN"]; present {
		t.Errorf("the unset CODE_HOST_TOKEN reached the run as %q, want it absent", value)
	}

	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CODE_HOST_TOKEN_SWE": "fake-swe"})
	e.secretsMu.Unlock()
	if err := launchExecutor(t, e, c, seat, "t2"); err != nil {
		t.Fatalf("LaunchExecutor once the token was sealed: %v", err)
	}
	started := jobs.Started()
	if len(started) != 2 {
		t.Fatalf("%d jobs started, want the two launches", len(started))
	}
	env := started[1].Env
	if env["CODE_HOST_TOKEN"] != "fake-swe" {
		t.Errorf("the run's CODE_HOST_TOKEN is %q, want the sealed token", env["CODE_HOST_TOKEN"])
	}
	for _, key := range []string{"DATABASE_URL", "NPM_TOKEN"} {
		if value, present := env[key]; present {
			t.Errorf("the optional %s reached the run as %q, want it left out", key, value)
		}
	}
}

// A RUN WAITING FOR A CREDENTIAL A PASS IS MINTING SAYS WHAT IT WAITS FOR, and
// is logged at info, as a seat's child waiting for one is — a warning only for
// a value nothing will ever supply.
func TestARunWaitingForAMintedCredentialSaysWhatItWaitsFor(t *testing.T) {
	logs := captureEngineLogs(t)
	c := specCompany(t, provisioningDoc(true))
	seat := c.Org.AgentSeatByHandle("swe")
	e := &Engine{}

	run := launchEnvironment(t.Context(), e, c, seat, &org.RoleSandbox{
		Env: map[string]string{"JIRA_API_TOKEN": "${ATLASSIAN_TOKEN_SWE}"}}, nil, nil)
	if run.gap == nil || !run.gap.waiting() {
		t.Fatalf("gap = %+v: want a run waiting for the atlassian integration", run.gap)
	}
	if said := "waiting for the atlassian integration to mint ${ATLASSIAN_TOKEN_SWE}"; !strings.Contains(run.gap.reason(), said) {
		t.Errorf("the gap %q does not say %q", run.gap.reason(), said)
	}
	run.logGap(t.Context(), seat.Handle(), "the run starts without them")
	if lines := logs.records("sandbox_env_unresolved", "swe"); len(lines) != 1 ||
		lines[0]["level"] != "INFO" {
		t.Errorf("sandbox_env_unresolved = %v: want one line at INFO", lines)
	}

	nobody := launchEnvironment(t.Context(), e, c, seat, &org.RoleSandbox{
		Env: map[string]string{"OTHER_TOKEN": "${SWE_NOBODY_SETS}"}}, nil, nil)
	nobody.logGap(t.Context(), seat.Handle(), "the run starts without them")
	if lines := logs.records("sandbox_env_unresolved", "swe"); len(lines) != 2 ||
		lines[1]["level"] != "WARN" ||
		!strings.Contains(lines[1]["detail"].(string), "${SWE_NOBODY_SETS} is not set") {
		t.Errorf("sandbox_env_unresolved = %v: want a second line, a warning naming the "+
			"variable", lines)
	}

	// THE PASS THAT MINTS IT WAITING ON A PERSON is no wait at all: the gap
	// says what the integration needs.
	blocked := &Engine{backends: &Backends{Fleet: coordmem.NewFleet()}}
	store, err := blocked.IntegrationStore()
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := store.RecordPass(t.Context(), statedAs(integration.KindAtlassian,
		integration.Finding{Kind: integration.FindingCredentialMissing,
			Detail: "the Atlassian organization's API key did not resolve"})); err != nil {
		t.Fatalf("save: %v", err)
	}
	stopped := launchEnvironment(t.Context(), blocked, c, seat, &org.RoleSandbox{
		Env: map[string]string{"JIRA_API_TOKEN": "${ATLASSIAN_TOKEN_SWE}"}}, nil, nil)
	if stopped.gap == nil || stopped.gap.waiting() {
		t.Fatalf("gap = %+v: want a run the blocked atlassian pass will not mint for", stopped.gap)
	}
	reason := stopped.gap.reason()
	for _, said := range []string{"the atlassian integration will not mint", "until a person acts",
		"API key"} {
		if !strings.Contains(reason, said) {
			t.Errorf("the gap %q does not say %q", reason, said)
		}
	}

	// DECLARED OPTIONAL, IT IS STILL WAITED FOR: the declaration is for a
	// value nothing will supply, and started without its tracker identity
	// the run would spend its box reading nothing.
	declared := launchEnvironment(t.Context(), e, c, seat, &org.RoleSandbox{
		Env:          map[string]string{"JIRA_API_TOKEN": "${ATLASSIAN_TOKEN_SWE}"},
		OptionalKeys: []string{"JIRA_API_TOKEN"}}, nil, nil)
	if declared.gap == nil || !declared.gap.waiting() {
		t.Errorf("gap = %+v: a key a pass mints, declared optional, must still wait for it",
			declared.gap)
	}
}

// A MINT GITHUB DID NOT ANSWER IS A WAIT, AND ONE IT REFUSED IS A PERSON'S, in
// the sentence both the run's gap and a held-back tool server say. A mint that
// met a GitHub-side failure, its rate limit or no answer is asked again on the
// restart schedule; one GitHub refused (a suspended installation, a revoked
// key) is refused at every ask until somebody fixes the app, so the gap says
// that rather than a wait that ends nothing. Beside a variable nobody set, the
// gap tells both.
//
// Mutation: read every unissued mint as passing and the refused rows go red;
// read every one as refused and the waiting rows do; read a 403 by its status
// alone and the rate limit's row does.
func TestAMintGitHubDidNotAnswerIsAWaitAndOneItRefusedIsAPersons(t *testing.T) {
	t.Parallel()
	closed := "http://" + httpxtest.Refusing(t)
	const (
		askedAgain = "GitHub is asked for it again on the restart schedule"
		fixTheApp  = "until somebody fixes the agent's GitHub App"
	)
	for name, c := range map[string]struct {
		// status is what the token endpoint answers, with its rate limit's
		// header where limited is set, and url where GitHub is when it is
		// not the fixture: one nothing listens on.
		status  int
		limited bool
		url     string
		also    map[string]string
		says    []string
	}{
		"a 503":                        {status: http.StatusServiceUnavailable, says: []string{askedAgain}},
		"a 429":                        {status: http.StatusTooManyRequests, says: []string{askedAgain}},
		"a 403 at GitHub's rate limit": {status: http.StatusForbidden, limited: true, says: []string{askedAgain}},
		"GitHub not reached":           {url: closed, says: []string{askedAgain}},
		"a suspended installation":     {status: http.StatusForbidden, says: []string{fixTheApp}},
		"a revoked key":                {status: http.StatusUnauthorized, says: []string{fixTheApp}},
		"a 503 beside a variable nobody set": {status: http.StatusServiceUnavailable,
			also: map[string]string{"OTHER_TOKEN": "${BUILDER_NOBODY_SETS}"},
			says: []string{"${BUILDER_NOBODY_SETS} is not set", askedAgain}},
	} {
		gh := newAppGitHub(t)
		gh.status, gh.limited = c.status, c.limited
		at := gh.url
		if c.url != "" {
			at = c.url
		}
		co := appCompany(t, at, true)
		builder := co.Org.AgentSeatByHandle("builder")
		env := map[string]string{"GITHUB_TOKEN": "${GITHUB_APP_TOKEN_BUILDER}"}
		maps.Copy(env, c.also)
		run := launchEnvironment(t.Context(), appEngine(t, co), co, builder,
			&org.RoleSandbox{Env: env}, nil, nil)
		if run.gap == nil {
			t.Errorf("%s: the run was given a token GitHub did not issue", name)
			continue
		}
		said := run.gap.reason()
		if !strings.Contains(said, "${GITHUB_APP_TOKEN_BUILDER} could not be issued") {
			t.Errorf("%s: the gap says %q, want the mint's failure", name, said)
		}
		for _, want := range c.says {
			if !strings.Contains(said, want) {
				t.Errorf("%s: the gap says %q, want %q", name, said, want)
			}
		}
	}
}

// OPTIONAL KEYS WRITTEN IN THE DOCUMENT REACH THE RUN, on a provider-wide step
// and on a seat's own: each crosses conversions (config to org chart, chart or
// config to box steps), and one that dropped the field would make every
// declared key a gap. A seat step's gap names the seat's step as where to
// declare it, not a provider-wide one.
func TestOptionalKeysWrittenInTheDocumentReachTheRun(t *testing.T) {
	t.Parallel()
	c := specCompany(t, `
name: Acme
providers:
  sandbox:
    fake: true
    setup:
      - name: npm
        files:
          .npmrc: "${NPMRC_BODY}"
        env:
          NPM_TOKEN: "${NPM_TOKEN}"
        optional_keys: [.npmrc, NPM_TOKEN]
  llm:
    zulu:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "sk-ant-fake-run-env-key"}
roles:
  - name: Engineer
    handle: swe
    llm: zulu
    sandbox:
      setup:
        - name: certs
          files:
            ca.pem: "${CA_PEM}"
          env:
            PIP_INDEX_URL: "${PIP_INDEX}"
          optional_keys: [ca.pem, PIP_INDEX_URL]
`)
	e := &Engine{}
	seat := c.Org.AgentSeatByHandle("swe")
	defaults := setupSteps(c.Config.Providers.Sandbox.Setup)
	run := launchEnvironment(t.Context(), e, c, seat, seat.Sandbox, defaults, nil)
	if run.gap != nil {
		t.Fatalf("a run whose every unresolved value the document declares optional has a "+
			"gap: %s", run.gap.reason())
	}

	undeclared := *seat.Sandbox
	undeclared.Setup = []org.SandboxSetupStep{seat.Sandbox.Setup[0]}
	undeclared.Setup[0].OptionalKeys = []string{"PIP_INDEX_URL"}
	run = launchEnvironment(t.Context(), e, c, seat, &undeclared, defaults, nil)
	if want := `ca.pem under the optional_keys of role.sandbox.setup step "certs"`; run.gap == nil ||
		!strings.Contains(run.gap.reason(), want) {
		t.Errorf("gap = %v: want it to say %q", run.gap, want)
	}
}

// A RUN STARTED WITHOUT THE SEAT'S EMAIL SAYS SO. Identity facts never refuse
// a run, so an `email:` naming an unset variable is left out of
// CREWLET_AGENT_EMAIL; unsaid, a setup step's `git config user.email
// "$CREWLET_AGENT_EMAIL"` commits as nobody with no line saying why.
func TestARunStartedWithoutTheSeatsEmailSaysSo(t *testing.T) {
	logs := captureEngineLogs(t)
	c := specCompany(t, runEnvDoc)
	e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CODE_HOST_TOKEN_SWE": "fake-swe"})
	e.secretsMu.Unlock()
	seat := c.Org.AgentSeatByHandle("swe")
	seat.Email = "${SWE_EMAIL_NOBODY_SETS}"

	if err := launchExecutor(t, e, c, seat, "t1"); err != nil {
		t.Fatalf("a run whose only missing value is the seat's email was refused: %v", err)
	}
	started := jobs.Started()
	if len(started) != 1 {
		t.Fatalf("%d jobs started, want the one launch", len(started))
	}
	if value, present := started[0].Env["CREWLET_AGENT_EMAIL"]; present {
		t.Errorf("the unresolved email reached the run as %q, want it left out", value)
	}
	lines := logs.records("sandbox_env_unresolved", "swe")
	if len(lines) != 1 || lines[0]["level"] != "WARN" ||
		!strings.Contains(lines[0]["detail"].(string), "${SWE_EMAIL_NOBODY_SETS} is not set") ||
		!strings.Contains(lines[0]["detail"].(string), "role.email") {
		t.Errorf("sandbox_env_unresolved = %v: want one warning naming the seat's email "+
			"and its variable", lines)
	}
}

// A RUN'S OPTIONAL KEYS AND FILES ARE LEFT OUT WHOLE, BY THE DECLARATION OF
// THE LAYER WHOSE VALUE WON, and the engine's identity facts are never a gap.
//
// The seat's block overrides the step's NPM_TOKEN, so the step's declaration
// no longer covers it and its unset reference is the gap, naming the seat
// block as where to declare it. A file the step lists is not written; one it
// does not is the gap, named by its step and path.
func TestARunsOptionalValuesAreLeftOutByTheLayerThatWroteThem(t *testing.T) {
	t.Parallel()
	c := specCompany(t, runEnvDoc)
	e := &Engine{}
	seat := c.Org.AgentSeatByHandle("swe")
	seat.Email = "${SWE_EMAIL_NOBODY_SETS}"
	defaults := []sandbox.SetupStep{{
		Name: "npm", Env: map[string]string{"NPM_TOKEN": "${NPM_TOKEN}"},
		Files:        map[string]string{".npmrc": "${NPMRC_BODY}", "certs/ca.pem": "${CA_PEM}"},
		OptionalKeys: []string{"NPM_TOKEN", ".npmrc"},
	}}
	gate := &org.RoleSandbox{Env: map[string]string{"NPM_TOKEN": "${SWE_NPM_TOKEN}"}}

	run := launchEnvironment(t.Context(), e, c, seat, gate, defaults, nil)
	if run.gap == nil {
		t.Fatal("no gap: the seat's own unset NPM_TOKEN and the step's unset ca.pem")
	}
	reason := run.gap.reason()
	for _, said := range []string{"${SWE_NPM_TOKEN}", "${CA_PEM}",
		"list NPM_TOKEN under role.sandbox.optional_keys",
		`certs/ca.pem under the optional_keys of providers.sandbox.setup step "npm"`} {
		if !strings.Contains(reason, said) {
			t.Errorf("the gap %q does not say %q", reason, said)
		}
	}
	if strings.Contains(reason, "SWE_EMAIL") {
		t.Errorf("the engine's own identity fact is reported as the run's gap: %s", reason)
	}
	if _, written := run.setup[0].Files[".npmrc"]; written {
		t.Error("an optional file whose reference does not resolve was written")
	}
	if _, set := run.env["CREWLET_AGENT_EMAIL"]; set {
		t.Errorf("an identity fact that does not resolve reached the run: %v", run.env)
	}
	if run.env["CREWLET_AGENT_HANDLE"] != "swe" {
		t.Errorf("the run lost the identity fact that does resolve: %v", run.env)
	}
}

// AN EXECUTOR STARTS WITHOUT WHAT ITS ENVIRONMENT LACKS, AND SAYS SO: the
// executor is the turn, so refusing it would fail every message the seat could
// answer through its bridge, for a token a pass may mint in a minute.
func TestAnExecutorStartsWithoutWhatItsEnvironmentLacks(t *testing.T) {
	logs := captureEngineLogs(t)
	c, seat := executorCompany(t)
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"GITHUB_TOKEN": "${SWE_GITHUB_TOKEN}"}}
	seat.Email = "${SWE_EMAIL_NOBODY_SETS}"
	e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	if err := launchExecutor(t, e, c, seat, "t1"); err != nil {
		t.Fatalf("the executor was refused for its run environment: %v", err)
	}
	started := jobs.Started()
	if len(started) != 1 {
		t.Fatalf("%d jobs started, want the executor's", len(started))
	}
	if value, present := started[0].Env["GITHUB_TOKEN"]; present {
		t.Errorf("the unresolved GITHUB_TOKEN reached the run as %q, want it absent", value)
	}

	// SAID, since nothing refuses it: one line for what the run lacks and one
	// for the engine's own fact it starts without.
	var gap, facts int
	for _, line := range logs.records("sandbox_env_unresolved", seat.Handle()) {
		detail, _ := line["detail"].(string)
		switch {
		case line["level"] == "WARN" && strings.Contains(detail, "the run starts without them") &&
			strings.Contains(detail, "${SWE_GITHUB_TOKEN}"):
			gap++
		case line["level"] == "WARN" && strings.Contains(detail, "${SWE_EMAIL_NOBODY_SETS}"):
			facts++
		}
	}
	if gap != 1 || facts != 1 {
		t.Errorf("sandbox_env_unresolved = %v: want one warning for the run's gap and one "+
			"for the seat's email", logs.records("sandbox_env_unresolved", seat.Handle()))
	}
}

// A FILE WHOSE SECRET IS SET TO NOTHING IS NOT WRITTEN EMPTY: it is the run's
// gap, said as empty rather than unset, as an empty env value is.
// secrets.ReadContent answers an empty value as resolved (an empty body is a
// body), which would hand the registry an empty .npmrc and no credential.
func TestASetupFileWhoseSecretIsEmptyIsTheRunsGap(t *testing.T) {
	t.Parallel()
	c := specCompany(t, runEnvDoc)
	e := &Engine{}
	e.installSecrets(map[string]string{"CA_PEM": ""})
	seat := c.Org.AgentSeatByHandle("swe")
	steps := []sandbox.SetupStep{{
		Name: "certs", Files: map[string]string{"certs/ca.pem": "${CA_PEM}"},
	}}

	run := launchEnvironment(t.Context(), e, c, seat, nil, steps, nil)
	if run.gap == nil || !strings.Contains(run.gap.reason(), "${CA_PEM} is set to an empty value") {
		t.Fatalf("gap = %+v: want ${CA_PEM} named as set to an empty value", run.gap)
	}
	if _, written := run.setup[0].Files["certs/ca.pem"]; written {
		t.Error("a file whose secret is empty was written")
	}
	if len(run.files) != 1 || run.files[0] != "certs:certs/ca.pem" {
		t.Errorf("files = %v, want the step and path named", run.files)
	}
}

// githubRunDoc is a company whose SRE agent is on at GitHub.
const githubRunDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
integrations:
  github:
    enabled: true
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
roles:
  - name: SRE
    handle: sre
    llm: zulu
    integrations:
      github:
        enabled: true
        repos: [acme/backend]
        app_id: 101
        app_slug: acme-sre
        installation_id: 9001
        private_key: "${GITHUB_APP_KEY_SRE}"
        permissions:
          contents: write
`

// AN INTEGRATION'S BOX DEFAULTS SIT BELOW EVERY LAYER A PERSON WRITES, and
// apart from the run's own: a setup step, the seat's own env and the agent's
// identity each keep a name, the rest are returned for the launch to lay
// beneath the entry's env, and one whose reference does not resolve is left
// out and said, never holding the run.
func TestBoxDefaultsSitBelowEveryLayerAPersonWrites(t *testing.T) {
	t.Parallel()
	c := specCompany(t, githubRunDoc)
	seat := c.Org.AgentSeatByHandle("sre")
	e := &Engine{}
	defaults := []seataccess.BoxDefault{
		{Kind: integration.KindGitHub, Env: "CLI_ORG", Value: seataccess.BoxRef("org-1")},
		{Kind: integration.KindGitHub, Env: "CLI_PROJECT", Value: seataccess.BoxRef("project-1")},
		{Kind: integration.KindGitHub, Env: "CLI_ZONE", Value: seataccess.BoxRef("fr-par-1")},
		{Kind: integration.KindGitHub, Env: "CREWLET_AGENT_HANDLE", Value: seataccess.BoxRef("impostor")},
		{Kind: integration.KindGitHub, Env: "CLI_UNSET", Value: seataccess.BoxRef("${NOBODY_SETS_THIS}")},
	}
	step := []sandbox.SetupStep{{Name: "tools", Env: map[string]string{"CLI_PROJECT": "from-step"}}}
	run := launchEnvironment(t.Context(), e, c, seat,
		&org.RoleSandbox{Env: map[string]string{"CLI_ZONE": "nl-ams-1"}}, step, defaults)
	for key, want := range map[string]string{
		"CLI_PROJECT": "from-step", "CLI_ZONE": "nl-ams-1", "CREWLET_AGENT_HANDLE": "sre",
	} {
		if got := run.env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if !maps.Equal(run.defaults, map[string]string{"CLI_ORG": "org-1"}) {
		t.Errorf("defaults = %v, want only the one no layer above sets", run.defaults)
	}
	if _, present := run.env["CLI_ORG"]; present {
		t.Error("a default was merged into the run's own env")
	}
	if run.gap != nil {
		t.Errorf("an unresolved default held the run: %+v", run.gap)
	}
	if !slices.Contains(run.facted, "integrations.github") {
		t.Errorf("the unresolved default is not said: facted = %v", run.facted)
	}
	if slices.Contains(run.secrets, "org-1") {
		t.Error("a non-secret default was scrubbed as a secret")
	}
}

// THE LAUNCH SETS EVERY NAME AS THE ONE DECLARED MERGE WINS IT.
//
// [Engine.runEnvironment] resolves [declaredEnv], and a judgment of what a run
// gets reads the same view ([Engine.vendorMemory]), so the two cannot hold the
// merge order apart: a name in every layer goes to the seat's env, a step's
// TMPDIR comes through, a credential takes its name from every layer, and the
// launch sets exactly the view's names that resolve, at their resolved values
// ([resolvedValues]): a reference to nothing is in neither.
func TestTheLaunchSetsEveryNameAsTheDeclaredMergeWinsIt(t *testing.T) {
	t.Parallel()
	seat := &org.Role{Name: "SWE", Email: "swe@example.com"}
	defaults := []sandbox.SetupStep{{Name: "wide", Env: map[string]string{"ALL": "wide", "STEPS": "wide",
		"TMPDIR": "/scratch", "TAKEN": "wide", "CREWLET_AGENT_EMAIL": "step@example.com"}}}
	settings := &org.RoleSandbox{Env: map[string]string{"ALL": "seat", "OWN": "seat", "TAKEN": "seat",
		"REF": "${REF_VALUE}", "GONE": "${GONE_VALUE}"},
		Setup: []org.SandboxSetupStep{{Name: "mine", Env: map[string]string{"ALL": "mine", "STEPS": "mine"}}}}
	boxDefaults := []seataccess.BoxDefault{{Kind: integration.KindGitHub, Env: "TAKEN", Value: seataccess.BoxRef("fake-token"), Credential: true}}

	view := declaredEnv(seat, settings, defaults, boxDefaults)
	won := map[string]string{}
	for key, l := range view {
		won[key] = l.path
	}
	want := map[string]string{"CREWLET_AGENT_HANDLE": "role.handle", "CREWLET_AGENT_EMAIL": "wide.env.CREWLET_AGENT_EMAIL",
		"ALL": "role.sandbox.env.ALL", "STEPS": "mine.env.STEPS", "TMPDIR": "wide.env.TMPDIR", "OWN": "role.sandbox.env.OWN",
		"REF": "role.sandbox.env.REF", "GONE": "role.sandbox.env.GONE"}
	if !maps.Equal(won, want) {
		t.Errorf("the declared merge gives each name to %v, want %v", won, want)
	}

	e := &Engine{environ: config.MapSource{"REF_VALUE": "resolved"}}
	run := launchEnvironment(t.Context(), e, nil, seat, settings, defaults, boxDefaults)
	if got, absent := resolvedValues(e.resolver(), view); !maps.Equal(run.env, got) || !maps.Equal(run.absent, absent) {
		t.Errorf("the launch sets %v, the declared merge %v: want the same names at the same values", run.env, got)
	}
	if _, gone := run.env["GONE"]; gone || run.env["REF"] != "resolved" {
		t.Errorf("the launch sets REF=%q and GONE: %v, want REF resolved and GONE left out", run.env["REF"], gone)
	}
	if run.credentials["TAKEN"] != "fake-token" {
		t.Errorf("credentials = %v, want the integration's TAKEN", run.credentials)
	}
}

// boxFill is a [seataccess.BoxValue] that fills as it says.
type boxFill struct{ seataccess.BoxFill }

func (boxFill) String() string                                        { return "" }
func (boxFill) Secret() bool                                          { return true }
func (f boxFill) Fill(func(string) (string, bool)) seataccess.BoxFill { return f.BoxFill }

// WHAT AN APP PUTS IN THE BOX OF AN AGENT ONCE IT HAS IT ALL: a value naming the
// box's home waits for the box, one that carries a credential lies over every
// layer all the same and is scrubbed, and an app that has nothing to give yet is
// told and holds nothing up. Mutation: lay the home's credential with the settings,
// and the entry's line wins; make what is left a gap, and the run is said to lack it.
func TestAnAppsValuesAreLaidAsAnIntegrationsAre(t *testing.T) {
	t.Setenv(config.HarnessHomeEnv, t.TempDir())
	c := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    claude: {model: claude-sonnet-5, auth: {mode: api-key, api_key: sk-ant-company}, env: {DESK_ARGS: the entry's}}
roles:
  - {name: Engineer, handle: eng, llm: claude}
`)
	seat := seatNamed(t, c, "Engineer")
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--key k1 --config ", "/.crewlet/apps/desk/a.json"}
	run := launchEnvironment(t.Context(), &Engine{}, c, seat,
		&org.RoleSandbox{Env: map[string]string{"DESK_ARGS": "a person's"}}, nil, []seataccess.BoxDefault{
			{Kind: "desk", Env: "DESK_ARGS", Credential: true, Value: boxFill{seataccess.BoxFill{Text: args, Secrets: []string{"k1"}}}},
			{Kind: "desk", Env: "DESK_NONE", Value: boxFill{}},
			{Kind: "desk", Env: "ANTHROPIC_API_KEY", Credential: true, Value: boxFill{seataccess.BoxFill{Text: args, Secrets: []string{"k1"}}}},
			{Kind: "shop", Env: "SHOP_TOKEN", Credential: true, Value: boxFill{seataccess.BoxFill{Left: "Fill in its Token"}}},
			{Kind: "shop", File: &seataccess.BoxFile{Path: "shop.json", Content: boxFill{seataccess.BoxFill{Left: "Fill in its Token"}}}},
		})
	if run.gap != nil || run.facts != nil || !maps.Equal(run.left, map[integration.Kind]string{"shop": "Fill in its Token"}) {
		t.Errorf("gap %+v, facts %+v, left %v: want the shop told, and no gap", run.gap, run.facts, run.left)
	}
	if len(run.setup) > 0 || len(run.credentials) > 0 || len(run.defaults) > 0 {
		t.Errorf("an app with nothing to give gave %v, %v and %v", run.setup, run.credentials, run.defaults)
	}
	if !slices.Contains(run.secrets, "k1") {
		t.Error("the credential beside the path is not scrubbed")
	}
	made := newExecutorEnv(member.Provider.(*harness.Provider), run)
	if !slices.Equal(made.homePaths["DESK_ARGS"], args) {
		t.Errorf("DESK_ARGS waits for the box as %q, want %q", made.homePaths["DESK_ARGS"], args)
	}
	if over, set := made.env["DESK_ARGS"]; set {
		t.Errorf("DESK_ARGS is laid over as %q", over)
	}
	if _, set := made.homePaths["ANTHROPIC_API_KEY"]; set || !slices.Equal(made.withheld, []string{"ANTHROPIC_API_KEY"}) {
		t.Errorf("an app's credential under the model's own name: withheld %v, want it told and never set", made.withheld)
	}
}
