package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/secrets"
)

// The rule a tool server is started by when a value it is started with does
// not resolve (package doc, "Tool server credentials"): a credential on its
// way told from one nobody will supply, a wait from one that never ends, what
// an optional key leaves out, and what starts the server once the credential
// is there.

// mixedDoc is a company whose seats' servers (binaries that do not exist) mix what an
// integration issues with what nothing supplies: the cloud's address is a variable
// nobody sets, and the CTO names one token under two keys. Its servers' own env
// passes through, declared optional as the guide does, a host setting no host here sets.
const mixedDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: cloud
    tools: {default: allow}
    shared: false
    command: "/nonexistent/definitely-not-a-cloud-server"
    env:
      NPM_CONFIG_REGISTRY: "${HOST_SETTING_NOBODY_SETS}"
      CLOUD_URL: "${CLOUD_SITE}"
    optional_keys: [NPM_CONFIG_REGISTRY]
  - name: notes
    tools: {default: allow}
    shared: true
    command: "/nonexistent/definitely-not-a-notes-server"
    env:
      NPM_CONFIG_REGISTRY: "${HOST_SETTING_NOBODY_SETS}"
    optional_keys: [NPM_CONFIG_REGISTRY]
  - name: tracker
    tools: {default: allow}
    shared: false
    command: "/nonexistent/definitely-not-a-tracker-server"
    access: {seats: [cto]}
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      cloud:
        CLOUD_TOKEN: "${FAKECLOUD_TOKEN_CEO}"
  - name: CTO
    handle: cto
    llm: zulu
    mcp_env:
      cloud:
        CLOUD_TOKEN: "${FAKECLOUD_TOKEN_CTO}"
      tracker:
        SEAT_TOKEN: "${CTO_TRACKER_TOKEN}"
        OTHER_TOKEN: "${CTO_TRACKER_TOKEN}"
`

// configured is the company's entry for server.
func configured(t *testing.T, c *Company, server string) *config.MCPServer {
	t.Helper()
	for i := range c.Config.MCPServers {
		if c.Config.MCPServers[i].Name == server {
			return &c.Config.MCPServers[i]
		}
	}
	t.Fatalf("the company declares no server %q", server)
	return nil
}

// missingFor is what of the values one seat's child of a server is started
// with resolves to nothing where secrets are what is set, judged as a pass judges it
// before reading any integration.
func missingFor(t *testing.T, c *Company, handle, server string, secrets config.MapSource) *credentialMissing {
	t.Helper()
	seat := c.Org.AgentSeatByHandle(handle)
	env, mint := waitingFor(t, c, handle, secrets)
	_, missing := resolveServer(configured(t, c, server), handle,
		mcp.InstanceName(server, seat.Name), seat.MCPEnv[server], env, mint)
	return missing
}

// waitingFor is what the seat with handle resolves its values by where secrets are what
// is set, and its integration waits on a person's step.
func waitingFor(t *testing.T, c *Company, handle string, secrets config.MapSource) (*config.Resolver, *seatMint) {
	t.Helper()
	e := waitingOn()
	e.environ = secrets
	env, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle(handle), toolTokenLife)
	return env, &seatMint{kinds: e.mintedFor(c, handle), token: tokens}
}

// A BLOCK ONE OF WHOSE VARIABLES IS ISSUED AND ANOTHER NOBODY SETS IS A FAILURE,
// and its sentence promises no start: the integration issues the CEO's token but
// never the cloud's address, so a wait would never end, behind a screen saying
// nothing is wrong.
func TestABlockMixingAnIssuedAndAnUnsetVariableIsAFailureNotAWait(t *testing.T) {
	t.Parallel()
	c := specCompany(t, mixedDoc)
	missing := missingFor(t, c, "ceo", "cloud", config.MapSource{})
	if missing == nil {
		t.Fatal("nothing reported missing")
	}
	if missing.waiting() {
		t.Errorf("a block with ${CLOUD_SITE} unset reads as waiting: %s", missing.Error())
	}
	sentence := missing.Error()
	if strings.Contains(sentence, "starts once") {
		t.Errorf("a failure's sentence promises a start: %s", sentence)
	}
	for _, said := range []string{"${CLOUD_SITE} is not set", "no integration issues it",
		"waiting for the fakecloud integration to issue ${FAKECLOUD_TOKEN_CEO}"} {
		if !strings.Contains(sentence, said) {
			t.Errorf("the sentence %q does not say %q", sentence, said)
		}
	}
}

// A VARIABLE TWO KEYS POINT AT IS NAMED ONCE, because a sentence telling an
// operator to set it twice reads as two different things to set.
func TestOneVariableTwoKeysPointAtIsNamedOnce(t *testing.T) {
	t.Parallel()
	c := specCompany(t, mixedDoc)
	missing := missingFor(t, c, "cto", "tracker", config.MapSource{})
	if missing == nil {
		t.Fatal("nothing reported missing")
	}
	if n := strings.Count(missing.Error(), "${CTO_TRACKER_TOKEN}"); n != 1 {
		t.Errorf("the sentence names ${CTO_TRACKER_TOKEN} %d times: %s", n, missing.Error())
	}
}

// A VARIABLE SET TO NOTHING IS TOLD FROM ONE SET NOWHERE, because the remedies
// differ: "export it" sends an operator to do what they already did.
func TestAVariableSetToNothingIsToldFromOneSetNowhere(t *testing.T) {
	t.Parallel()
	c := specCompany(t, mixedDoc)
	empty := missingFor(t, c, "cto", "tracker",
		config.MapSource{"CTO_TRACKER_TOKEN": ""})
	unset := missingFor(t, c, "cto", "tracker", config.MapSource{})
	if empty == nil || unset == nil {
		t.Fatalf("missing = %v, %v: want both reported", empty, unset)
	}
	if got := empty.Error(); !strings.Contains(got, "is set to an empty value") ||
		strings.Contains(got, "is not set") {
		t.Errorf("a variable exported empty reads %q, want it called empty and not unset", got)
	}
	if got := unset.Error(); !strings.Contains(got, "is not set") ||
		strings.Contains(got, "empty value") {
		t.Errorf("a variable set nowhere reads %q, want it called unset and not empty", got)
	}
	if empty.waiting() || unset.waiting() {
		t.Error("a variable no integration issues reads as waiting")
	}
}

// A KEY DECLARED OPTIONAL WHOSE VALUE DOES NOT RESOLVE IS LEFT OUT, WHOLE, and
// holds nothing back, in a seat's child of a per-role template or a shared
// server: as Kubernetes does with an optional secret reference. Passed on empty
// instead, it warns (`empty_env_vars`) on every start, and a value built around
// a reference ("Bearer ${TOKEN}") arrives as half of itself, a credential that
// looks set.
func TestADeclaredOptionalKeyThatDoesNotResolveIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	c := specCompany(t, mixedDoc)
	env := config.NewResolver(config.MapSource{
		"FAKECLOUD_TOKEN_CEO": "ceo-token", "CLOUD_SITE": "https://acme.example.com",
	})
	specs, outcomes := seatSpecs(c, c.Org.AgentSeatByHandle("ceo"), env, nil)
	if len(specs) != 1 || len(outcomes) != 0 {
		t.Fatalf("per-role: %d spec(s), outcomes %+v: an optional host setting in the "+
			"template held the seat's child back", len(specs), outcomes)
	}
	if got, present := specs[0].Env["NPM_CONFIG_REGISTRY"]; present {
		t.Errorf("the optional host setting reached the child as %q, want it left out", got)
	}
	if specs[0].Env["CLOUD_TOKEN"] != "ceo-token" {
		t.Errorf("the seat's own credential did not reach the child: %v", specs[0].Env)
	}

	notes, missing := resolveServer(configured(t, c, "notes"), "", "notes", nil, env, nil)
	if missing != nil {
		t.Fatalf("shared: an optional host setting held the server back: %s", missing.Error())
	}
	if _, present := notes.values["NPM_CONFIG_REGISTRY"]; present {
		t.Errorf("shared: the optional host setting was passed on: %v", notes.values)
	}

	// WHOLE: one reference of two missing leaves no half of the value.
	server := &config.MCPServer{Name: "docs", Transport: config.TransportHTTP,
		URL: "https://docs.example.com/mcp", OptionalKeys: []string{"X-Trace"},
		Headers: map[string]string{"X-Trace": "${TRACE_PREFIX}-${TRACE_ID}"}}
	values, missing := resolveServer(server, "", "docs",
		nil, config.NewResolver(config.MapSource{"TRACE_PREFIX": "acme"}), nil)
	if missing != nil {
		t.Fatalf("an optional header held the server back: %s", missing.Error())
	}
	if got, present := values.values["X-Trace"]; present {
		t.Errorf("an optional header with one of its references unset was sent as %q", got)
	}
}

// A REFERENCE IN A SERVER'S OWN VALUES THAT IS NOT DECLARED OPTIONAL HOLDS THE
// SERVER BACK, as one in a seat's block does (the template's env, a shared
// server's key, an http server's url): passed on empty, the server fails to
// authenticate and its bridge retries it for a value nothing will supply. The
// sentence names the variable and both remedies, the declaration naming the KEY,
// except for the url, which has no key and is never optional.
func TestAReferenceAServerDoesNotDeclareOptionalHoldsItBack(t *testing.T) {
	t.Parallel()
	c := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    tools: {default: allow}
    command: "/nonexistent/definitely-not-a-search-server"
    env:
      SEARCH_KEY: "${SEARCH_KEY}"
  - name: tracker
    tools: {default: allow}
    shared: false
    command: "/nonexistent/definitely-not-a-tracker-server"
    env:
      TRACKER_SITE: "${TRACKER_SITE}"
  - name: docs
    tools: {default: allow}
    transport: http
    url: "https://${DOCS_HOST}/mcp"
    headers:
      X-Docs-Host: "${DOCS_HOST}"
  - name: wiki
    tools: {default: allow}
    transport: http
    url: "https://wiki.example.com/mcp"
    headers:
      Authorization: "Bearer ${WIKI_TOKEN}"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      tracker:
        SEAT_TOKEN: "${CEO_TRACKER_TOKEN}"
`)
	env := config.NewResolver(config.MapSource{"CEO_TRACKER_TOKEN": "tracker-ceo"})

	_, shared := resolveServer(configured(t, c, "search"), "", "search", nil, env, nil)
	if shared == nil {
		t.Fatal("a shared server whose key is unset was given values to start with")
	}
	for _, said := range []string{"${SEARCH_KEY} is not set", "crewlet secrets set",
		"list SEARCH_KEY under mcp_servers.search.optional_keys"} {
		if !strings.Contains(shared.Error(), said) {
			t.Errorf("the shared server's sentence %q does not say %q", shared.Error(), said)
		}
	}
	if shared.waiting() {
		t.Error("a shared server's unset key reads as waiting: no integration issues for nobody")
	}

	specs, outcomes := seatSpecs(c, c.Org.AgentSeatByHandle("ceo"), env, nil)
	var seat *credentialMissing
	if len(specs) != 0 || len(outcomes) != 1 || !errors.As(outcomes[0].err, &seat) {
		t.Fatalf("per-role: specs %+v, outcomes %+v: want the child held back for the "+
			"template's unset value, the seat's own block resolving", specs, outcomes)
	}
	if !strings.Contains(seat.Error(), "${TRACKER_SITE} is not set") {
		t.Errorf("the seat's child names %q, want the template's variable", seat.Error())
	}

	// A HEADER IS A KEY LIKE AN ENV VARIABLE: an http server's own
	// Authorization holds it back, and may be declared optional.
	_, header := resolveServer(configured(t, c, "wiki"), "", "wiki", nil, env, nil)
	if header == nil {
		t.Fatal("an http server whose own Authorization header does not resolve was given values")
	}
	for _, said := range []string{"${WIKI_TOKEN} is not set",
		"list Authorization under mcp_servers.wiki.optional_keys"} {
		if !strings.Contains(header.Error(), said) {
			t.Errorf("the http server's sentence %q does not say %q", header.Error(), said)
		}
	}

	// NOT OFFERED FOR A VARIABLE THE URL NEEDS, under the url or a header
	// beside it: declaring the header optional would leave the server held
	// back by its url, and the sentence would have sent somebody to do it.
	_, url := resolveServer(configured(t, c, "docs"), "", "docs", nil, env, nil)
	if url == nil || !strings.Contains(url.Error(), "${DOCS_HOST} is not set") {
		t.Fatalf("an http server whose url does not resolve: %v", url)
	}
	if strings.Contains(url.Error(), "optional_keys") {
		t.Errorf("a variable the url needs is offered as optional: %s", url.Error())
	}
}

// AN HTTP HEADER IS ONE HEADER WHICHEVER WAY IT IS SPELLED: merged by the key as
// written, a seat's `authorization` beside its template's `Authorization` sends
// the template's identity on some requests (whichever a map yields last), or on
// all of them when the seat's is optional and unset. The seat's key replaces
// the template's in any case, and `optional_keys` names a header in any case.
func TestAHeaderIsOneHeaderWhicheverWayItIsSpelled(t *testing.T) {
	t.Parallel()
	server := &config.MCPServer{Name: "code", Transport: config.TransportHTTP,
		URL:     "https://code.example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer ${SHARED_CODE_TOKEN}"}}
	block := map[string]string{"authorization": "Bearer ${CEO_CODE_TOKEN}"}

	both := config.NewResolver(config.MapSource{
		"SHARED_CODE_TOKEN": "the-template-identity", "CEO_CODE_TOKEN": "the-ceo-identity"})
	values, missing := resolveServer(server, "ceo", "code::CEO", block, both, nil)
	if missing != nil {
		t.Fatalf("held back: %s", missing.Error())
	}
	if len(values.values) != 1 || values.values["authorization"] != "Bearer the-ceo-identity" {
		t.Errorf("the seat's child is sent the headers %v: want the seat's Authorization "+
			"alone, as the seat spells it", values.values)
	}

	server.OptionalKeys = []string{"AUTHORIZATION"}
	template := config.NewResolver(config.MapSource{"SHARED_CODE_TOKEN": "the-template-identity"})
	values, missing = resolveServer(server, "ceo", "code::CEO", block, template, nil)
	if missing != nil {
		t.Fatalf("held back for a header declared optional in another case: %s", missing.Error())
	}
	if len(values.values) != 0 {
		t.Errorf("the seat's child is sent %v: its own Authorization did not resolve and "+
			"was declared optional, so none is sent, never the template's", values.values)
	}
}

// ONLY A SERVER'S OWN SETTING IS OFFERED AS OPTIONAL, never a key of a seat's block:
// that is the seat's identity, and without it the child acts as nobody.
func TestOnlyAServersOwnSettingIsOfferedAsOptional(t *testing.T) {
	t.Parallel()
	server := &config.MCPServer{Name: "cloud", Command: "cloud-mcp",
		Env: map[string]string{"CLOUD_URL": "${CLOUD_URL}"}}
	_, missing := resolveServer(server, "ceo", "cloud::CEO", map[string]string{"CLOUD_TOKEN": "${CEO_CLOUD_TOKEN}"},
		config.NewResolver(config.MapSource{}), nil)
	if missing == nil {
		t.Fatal("nothing held back")
	}
	for _, said := range []string{"${CEO_CLOUD_TOKEN} and ${CLOUD_URL} are not set", "seal them (crewlet secrets set)",
		"list CLOUD_URL under mcp_servers.cloud.optional_keys"} {
		if !strings.Contains(missing.Error(), said) {
			t.Errorf("%q does not say %q", missing.Error(), said)
		}
	}
	if strings.Contains(missing.Error(), "list CLOUD_TOKEN") {
		t.Errorf("the seat's own credential is offered as optional: %s", missing.Error())
	}
}

// A KEY AN INTEGRATION ISSUES THE SEAT IS WAITED FOR, WHATEVER ITS DECLARATION:
// `optional_keys` is for a value nothing will supply, and a token about to be
// issued, left out, starts the child acting as nobody until then. A value no
// integration issues under the same declared key is still left out.
func TestAKeyAnIntegrationIssuesIsWaitedForWhateverItsDeclaration(t *testing.T) {
	t.Parallel()
	c := specCompany(t, strings.Replace(issuedDoc, "    shared: false\n", "    shared: false\n    optional_keys: [CLOUD_TOKEN]\n", 1))
	seat := c.Org.AgentSeatByHandle("swe")
	env, mint := waitingFor(t, c, "swe", config.MapSource{})

	specs, held := seatSpecs(c, seat, env, mint)
	var missing *credentialMissing
	if len(specs) != 0 || len(held) != 1 || !errors.As(held[0].err, &missing) || !missing.waiting() {
		t.Fatalf("specs %+v, held %+v: want the child held back, waiting for the token "+
			"the integration issues, its key's declaration notwithstanding", specs, held)
	}

	specs, held = seatSpecs(c, seat, config.NewResolver(config.MapSource{}), nil)
	for _, h := range held {
		t.Errorf("held back by %v: a declared key nothing issues holds nothing back", h.err)
	}
	if len(specs) != 1 || len(held) != 0 {
		t.Fatalf("specs %+v, held %+v: a declared key nothing issues holds nothing back", specs, held)
	}
	if value, present := specs[0].Env["CLOUD_TOKEN"]; present {
		t.Errorf("the declared key reached the child as %q, want it left out", value)
	}
}

// A HELD-BACK SERVER'S SENTENCE REACHES THE SCREEN WHOLE through the status
// record's bound ([coord.MaxMCPErrorBytes]), which Settings › Tools & MCP reads:
// the remedy at its end, the key to declare optional, is what a smaller bound
// cuts. Asserted on the wire form, as a peer reads it.
func TestAHeldBackServersSentenceReachesTheScreenWhole(t *testing.T) {
	t.Parallel()
	guide := &config.MCPServer{Name: "tavily", Command: "npm",
		Args: []string{"exec", "--yes", "--", "tavily-mcp@0.2.22"},
		Env: map[string]string{
			"TAVILY_API_KEY":      "${TAVILY_API_KEY}",
			"NPM_CONFIG_REGISTRY": "${NPM_CONFIG_REGISTRY}",
		}}
	template := &config.MCPServer{Name: "cloud", Command: "cloud-mcp",
		Env: map[string]string{"CLOUD_URL": "${CLOUD_URL}"}}
	env, mint := waitingFor(t, specCompany(t, issuedDoc), "ceo", config.MapSource{})
	for _, tc := range []struct {
		name    string
		missing func() *credentialMissing
		says    string
	}{
		{"a host setting a shared server reads", func() *credentialMissing {
			_, m := resolveServer(guide, "", "tavily",
				nil, config.NewResolver(config.MapSource{"TAVILY_API_KEY": "tvly-example"}), nil)
			return m
		}, "list NPM_CONFIG_REGISTRY under mcp_servers.tavily.optional_keys"},
		{"a template's setting beside a seat's token being issued", func() *credentialMissing {
			_, m := resolveServer(template, "ceo", "cloud::CEO",
				map[string]string{"CLOUD_TOKEN": "${FAKECLOUD_TOKEN_CEO}"}, env, mint)
			return m
		}, "waiting for the fakecloud integration to issue ${FAKECLOUD_TOKEN_CEO}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := tc.missing()
			if m == nil || !strings.Contains(m.Error(), tc.says) {
				t.Fatalf("the sentence %v does not say %q", m, tc.says)
			}
			sent := recordedRows(t, coord.NodeStatusRecord{Node: "node-a", Epoch: 1,
				MCP: []coord.MCPServerStatus{{Server: m.server, Failed: 1, Error: m.Error()}}})
			if len(sent.MCP) != 1 {
				t.Fatalf("the status record did not read back: %+v", sent)
			}
			if got := sent.MCP[0].Error; got != m.Error() {
				t.Errorf("the status record carried %q of the %d-byte sentence %q", got, len(m.Error()), m.Error())
			}
		})
	}
}

// A SEAT'S VALUE THAT RESOLVES TO NOTHING NEVER HANDS THE KEY BACK TO THE
// TEMPLATE'S: the layers merge before anything resolves, so a seat that writes
// a key owns it, and declared optional and unset it is left out. Dropped before
// the merge, the template's value would stand in, and for an identity the
// seat's child would act as whoever the template names.
func TestASeatsValueThatResolvesToNothingDoesNotHandBackTheTemplates(t *testing.T) {
	t.Parallel()
	server := &config.MCPServer{Name: "code", Transport: config.TransportHTTP,
		URL: "https://code.example.com/mcp", OptionalKeys: []string{"Authorization"},
		Headers: map[string]string{"Authorization": "Bearer ${SHARED_CODE_TOKEN}"}}
	env := config.NewResolver(config.MapSource{"SHARED_CODE_TOKEN": "the-template-identity"})
	values, missing := resolveServer(server, "ceo", "code::CEO",
		map[string]string{"Authorization": "Bearer ${CEO_CODE_TOKEN}"}, env, nil)
	if missing != nil {
		t.Fatalf("held back: %s", missing.Error())
	}
	if got, present := values.values["Authorization"]; present {
		t.Errorf("the seat's child sends Authorization %q: its own value did not resolve, "+
			"and the template's stood in", got)
	}
}

// statedAs is the fleet's record of an integration after one pass that found
// findings, as the reconcile loop writes it.
func statedAs(kind integration.Kind, findings ...integration.Finding) integration.State {
	state, _ := integration.Observe(integration.State{Kind: kind}, kind, findings, nil,
		time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC))
	return state
}

// recordOver records state over whatever store holds for its integration.
func recordOver(t *testing.T, store *integration.CoordStore, state integration.State) {
	t.Helper()
	held, _, err := store.LoadIntegration(t.Context(), state.Kind)
	if err != nil {
		t.Fatalf("read the status to record over: %v", err)
	}
	state.Version = held.Version
	if err := store.RecordPass(t.Context(), state); err != nil {
		t.Fatalf("record a pass: %v", err)
	}
}

// WHETHER AN INTEGRATION WILL ISSUE A SEAT'S CREDENTIAL IS READ OFF ITS PASS'S OWN
// LAST CONCLUSION, by the vocabulary it reported in, so a child is not left waiting
// for ever, reported as nothing wrong, on a credential the integration's own
// card says waits on a person. Each case is a record a real pass writes.
func TestAMintIsStoppedOnlyWhereTheIntegrationsLastPassSaysAPersonMustAct(t *testing.T) {
	t.Parallel()
	const kind = fakeCloud
	disconnecting := statedAs(kind)
	disconnecting.Disconnecting = true
	for name, tc := range map[string]struct {
		state   integration.State
		stopped bool
		says    string
	}{
		"no pass has run, which is every first boot": {state: integration.State{Kind: kind}},
		"the pass found everything fine":             {state: statedAs(kind)},
		"its own credential does not resolve": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingCredentialMissing,
				Detail: "the cloud's organization key did not resolve"}),
			stopped: true, says: "organization key",
		},
		"an administrator has an app to approve": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingApprovalRequired,
				Subject: "ServiceSettings.EnableBotAccountCreation", Detail: "bot creation is off"}),
			stopped: true, says: "bot creation is off",
		},
		"this seat's account was switched off by somebody else": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingIdentityFailed,
				Subject: "ceo", Detail: "ceo's bot is deactivated"}),
			stopped: true, says: "ceo's bot is deactivated",
		},
		"another seat's account failed": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingIdentityFailed,
				Subject: "cto", Detail: "cto's account could not be made"}),
		},
		"this seat's own webhook is the engine's to try again": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingIngressPending,
				Subject: "ceo"}),
		},
		"a webhook cannot be registered, after the accounts were made": {
			state: statedAs(kind, integration.Finding{Kind: integration.FindingIngressBlocked,
				Detail: "no public base URL"}),
		},
		"a credential for something else is missing while the engine works on this seat": {
			state: statedAs(kind,
				integration.Finding{Kind: integration.FindingCredentialMissing,
					Subject: "integrations.fakecloud.webhook_secret", Detail: "no signing secret"},
				integration.Finding{Kind: integration.FindingIngressPending, Subject: "ceo"}),
		},
		"one finding about this seat is the engine's and another a person's": {
			state: statedAs(kind,
				integration.Finding{Kind: integration.FindingIngressPending, Subject: "ceo"},
				integration.Finding{Kind: integration.FindingIdentityFailed, Subject: "ceo",
					Detail: "the account was refused"}),
			stopped: true, says: "the account was refused",
		},
		"the integration is being disconnected": {
			state: disconnecting, stopped: true, says: "being disconnected",
		},
	} {
		why, stopped := mintStopped(tc.state, "ceo")
		if stopped != tc.stopped {
			t.Errorf("%s: stopped = %t (%q), want %t", name, stopped, why, tc.stopped)
			continue
		}
		if tc.stopped && !strings.Contains(why, tc.says) {
			t.Errorf("%s: the reason %q does not say %q", name, why, tc.says)
		}
	}
}

// A REPORT THAT A PERSON OWES HOLDS EVERY SEAT UP ONLY AT A STATION BEFORE THE
// PASS READS THE APP: from there on it reached the seats, so what it did not
// say of one is on its way. A phase that this build does not know is at no
// station, and stops nothing.
func TestAReportHoldsEverySeatUpOnlyBeforeThePassReadsTheApp(t *testing.T) {
	t.Parallel()
	before := []integration.Phase{integration.PhaseUnconfigured, integration.PhaseAwaitingAdmin}
	for _, phase := range append([]integration.Phase{"a_newer_builds_phase"}, integration.Phases...) {
		if phase == integration.PhaseDisconnecting {
			continue // a disconnect stops them all, whatever is reported
		}
		why, stopped := mintStopped(integration.State{Kind: fakeCloud, Report: integration.Report{
			Phase: phase, Actor: integration.ActorAdmin, Detail: "somebody must act"}}, "ceo")
		if want := slices.Contains(before, phase); stopped != want {
			t.Errorf("at %s the seat's server is stopped = %t (%q), want %t", phase, stopped, why, want)
		}
	}
}

// A MINT IS NEVER JUDGED FROM FINDINGS A RECORD CUT AWAY. A pass whose
// findings outgrow their record (400 agents each waiting on an administrator,
// and the engine's findings beside them) still holds up the last agent: the
// cut keeps every agent's own finding without its words. Where the record cut
// findings that may name this seat and has no judgement of its own to keep,
// the child is held on the integration, saying the cut, never waiting; a stop
// m judged stands. An advisory naming the seat holds nothing up.
//
// Mutation: drop agents' own findings in the cut, read "cannot say" as
// waiting, or let an advisory stop a mint, and a check below fails.
func TestAMintIsNeverJudgedFromFindingsARecordCutAway(t *testing.T) {
	t.Parallel()
	var findings []integration.Finding
	for i := range 400 {
		findings = append(findings,
			integration.Finding{Kind: integration.FindingApprovalRequired, Seat: true,
				Subject: fmt.Sprintf("agent-%03d", i), Detail: strings.Repeat("a", 400)},
			integration.Finding{Kind: integration.FindingIngressPending, Subject: fmt.Sprintf("agent-%03d", i),
				Detail: strings.Repeat("v", 400), Remedy: strings.Repeat("r", 400)})
	}
	state := statedAs(fakeCloud, findings...)
	if state.FindingsRecord.SeatOmitted == 0 {
		t.Fatalf("premise: the record cut nothing (%+v), so no cut is held", state.FindingsRecord)
	}
	if _, stopped := mintStopped(state, "agent-399"); !stopped {
		t.Error("the last agent, held up by an administrator, reads as minted for once the record was cut")
	}

	// A RECORD THAT CUT FINDINGS NAMING SOMETHING, its kept one about
	// another seat, its report past where a pass reaches seats.
	kept := []integration.Finding{{Kind: integration.FindingGrantShort, Subject: "cto"}}
	cut := integration.State{Kind: fakeCloud, Report: integration.Classify(kept), Findings: kept,
		FindingsRecord: integration.FindingsRecord{Bytes: 40, SHA256: "aa", Count: 1, PersonOwes: 2, Naming: 2,
			Omitted: 1, NamesOmitted: 1}}
	states := map[integration.Kind]integration.State{fakeCloud: cut}
	fresh := &credentialMissing{seat: "ceo", server: "tracker",
		minting: map[string]integration.Kind{"TRACKER_TOKEN": fakeCloud}}
	first := fresh.judged(states)
	again := first.judged(states)
	for name, got := range map[string]*credentialMissing{"the pass": first, "the beat after it": again} {
		if got.waiting() || !got.unsureAlone() || !strings.Contains(got.Error(), "cannot be read") ||
			!strings.Contains(got.Error(), "cut") {
			t.Errorf("%s judges a seat the cut may have named as %q (waiting %t), want it held, saying the cut",
				name, got.Error(), got.waiting())
		}
	}
	judged := &credentialMissing{seat: "ceo", server: "tracker", minting: fresh.minting,
		stopped: map[integration.Kind]string{fakeCloud: "until a person acts"}}
	if got := judged.judged(states); got.stopped[fakeCloud] == "" {
		t.Error("a stop judged before the cut was dropped for a seat the cut may have named")
	}

	advised := statedAs(fakeCloud,
		integration.Finding{Kind: integration.FindingGrantExcess, Subject: "ceo"},
		integration.Finding{Kind: integration.FindingIngressPending, Subject: "cto"})
	if why, stopped := mintStopped(advised, "ceo"); stopped {
		t.Errorf("an advisory about the seat stopped its mint: %q", why)
	}
}

// A CHILD WAITING FOR AN INTEGRATION THAT CANNOT ISSUE IS REPORTED FAILED, from the beat
// after the integration says so, and waiting again once it no longer does. The
// claim's pass runs before the integration's first and can only say waiting;
// only the status record sees the later report. Read once at the claim, every
// seat would show waiting for ever beside a card reporting the failure.
func TestAWaitingChildIsReportedFailedWhileItsIntegrationWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	e := waitingOn()
	e.mcp, e.backends = mcp.NewBridge(nil, mcp.Supervision{}), &Backends{Fleet: fleet}
	company := heldBackCompany(t)
	e.epoch.current.Store(company)
	ceo := heldSeatChildren(t, e, "ceo", func() bool { return true })
	e.convergeSeat(t.Context(), ceo, true)

	cloudRow := func() coord.MCPServerStatus {
		t.Helper()
		for _, row := range e.mcpStatus(t.Context()) {
			if row.Server == "cloud" {
				return row
			}
		}
		t.Fatal("no cloud row")
		return coord.MCPServerStatus{}
	}
	if row := cloudRow(); row.Waiting != 1 || row.Failed != 0 {
		t.Fatalf("before any pass, cloud row = %+v: want the CEO's child waiting", row)
	}

	store, err := e.IntegrationStore()
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	save := func(state integration.State) {
		t.Helper()
		recordOver(t, store, state)
	}
	save(statedAs(fakeCloud, integration.Finding{
		Kind:   integration.FindingCredentialMissing,
		Detail: "the cloud's organization key did not resolve",
	}))
	row := cloudRow()
	if row.Failed != 1 || row.Waiting != 0 {
		t.Fatalf("with the pass refused its own credential, cloud row = %+v: want "+
			"the CEO's child failed, its wait having no end", row)
	}
	for _, said := range []string{"the fakecloud integration will not issue", "until a person acts",
		"organization key"} {
		if !strings.Contains(row.Error, said) {
			t.Errorf("the failure %q does not say %q", row.Error, said)
		}
	}

	save(statedAs(fakeCloud, integration.Finding{
		Kind: integration.FindingIngressPending, Subject: "ceo",
	}))
	if row := cloudRow(); row.Waiting != 1 || row.Failed != 0 {
		t.Errorf("with the pass at work on the CEO, cloud row = %+v: want "+
			"waiting again", row)
	}
}

// A SEAL THAT REFRESHES THIS NODE'S SNAPSHOT STARTS A CHILD HELD BACK FOR IT,
// WITH NO APPLY: the re-activation a seal asks for is a write the node may not
// get (here, as on a worker-only node, it has no config surface), and a child
// held back arms no retry.
func TestASealThatRefreshesThisNodeStartsTheChildItHeldBackWithNoApply(t *testing.T) {
	t.Parallel()
	cipher, err := secrets.NewCipher(secrets.Keyring{
		ActiveID: "k1",
		Keys:     map[string][]byte{"k1": []byte("crewlet-test-sealing-key-32bytes")},
	})
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}),
		backends: &Backends{Fleet: coordmem.NewFleet()}, cipher: cipher}
	if e.configWriterOrNil() != nil {
		t.Fatal("precondition: this node must have no config surface, so no apply follows")
	}
	company := heldBackCompany(t)
	e.epoch.current.Store(company)
	cto := heldSeatChildren(t, e, "cto", func() bool { return true })
	e.convergeSeat(t.Context(), cto, true)
	var missing *credentialMissing
	if outcomes := seatOutcomes(e, "cto"); len(outcomes) != 1 || !errors.As(outcomes[0].err, &missing) {
		t.Fatalf("before the seal, outcomes = %+v: want the child held back", outcomes)
	}

	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatalf("sink: %v", err)
	}
	if err := sink.Record(t.Context(), "CTO_TRACKER_TOKEN", "tracker-cto"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := sink.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	pollUntil(t, 10*time.Second, "the held-back child's start to be attempted", func() bool {
		outcomes := seatOutcomes(e, "cto")
		return len(outcomes) == 1 && outcomes[0].err != nil && !errors.As(outcomes[0].err, &missing)
	})
}

// lookupGate answers nothing, and holds the FIRST lookup made through it until
// released: a pass reading it is then mid-decision, its snapshot read.
type lookupGate struct {
	once     sync.Once
	entered  chan struct{}
	released chan struct{}
}

func (g *lookupGate) Lookup(string) (string, bool) {
	g.once.Do(func() {
		close(g.entered)
		<-g.released
	})
	return "", false
}

// THE SEAL'S APPLY LANDING WHILE THE CLAIM'S PASS IS DECIDING IS
// FOLDED INTO THE CLAIM: the pass has read a snapshot without the credential,
// and a claim that dropped the apply's ask for a pass would leave the child held
// back, with no retry armed, until some later apply.
func TestASealDuringTheClaimsDecisionStartsTheChild(t *testing.T) {
	t.Parallel()
	gate := &lookupGate{entered: make(chan struct{}), released: make(chan struct{})}
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), environ: gate}
	company := heldBackCompany(t)
	e.epoch.current.Store(company)
	cto := heldSeatChildren(t, e, "cto", func() bool { return true })

	// THE CLAIM, as claimSeatChildren leaves it: the caller is the runner,
	// with a pass asked for.
	cto.mu.Lock()
	cto.running, cto.again = true, true
	cto.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); e.runSeatPasses(t.Context(), cto) }()

	<-gate.entered
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CTO_TRACKER_TOKEN": "tracker-cto"})
	e.secretsMu.Unlock()
	if cto.ask(true) {
		t.Fatal("the apply became the runner while the claim held it")
	}
	close(gate.released)
	<-done

	outcomes := seatOutcomes(e, "cto")
	var missing *credentialMissing
	if len(outcomes) != 1 || outcomes[0].err == nil || errors.As(outcomes[0].err, &missing) {
		t.Fatalf("outcomes after the claim = %+v: want the child's start attempted once the "+
			"apply that sealed its credential landed mid-pass", outcomes)
	}
}

// TWO SEATS WAITING ON ONE SERVER REPORT THE LOWER SEAT ID'S WAIT, whatever
// order their outcomes were filed in, so a beat that re-sends the same facts
// sends the same bytes.
func TestTheReportedWaitIsTheFirstBySeatID(t *testing.T) {
	t.Parallel()
	c := specCompany(t, mixedDoc)
	e := waitingOn()
	e.mcp = mcp.NewBridge(nil, mcp.Supervision{})
	e.epoch.current.Store(c)
	always := func() bool { return true }
	ceo := heldSeatChildren(t, e, "ceo", always)
	cto := heldSeatChildren(t, e, "cto", always)
	// Only what the integration issues left missing on cloud, for both.
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CLOUD_SITE": "https://acme.example.com"})
	e.secretsMu.Unlock()
	e.convergeSeat(t.Context(), ceo, true)
	e.convergeSeat(t.Context(), cto, true)
	ceoID, _ := c.Org.AgentIDFor(c.Org.AgentSeatByHandle("ceo"))
	ctoID, _ := c.Org.AgentIDFor(c.Org.AgentSeatByHandle("cto"))
	first, firstHandle := ceoID, "CEO"
	if ctoID.String() < ceoID.String() {
		first, firstHandle = ctoID, "CTO"
	}
	for _, row := range e.mcpStatus(t.Context()) {
		if row.Server != "cloud" {
			continue
		}
		if row.Waiting != 2 || row.WaitSeat != first ||
			!strings.Contains(row.Wait, "${FAKECLOUD_TOKEN_"+firstHandle+"}") {
			t.Errorf("cloud row = %+v: want 2 waiting, reported as the first seat id %s's", row, first)
		}
		return
	}
	t.Fatal("no cloud row")
}

// engineLogs is every line the process's logger writes while a test runs, as
// decoded JSON records.
type engineLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *engineLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// records is every line written so far whose message is msg, about seat.
// About the seat because the logger is the process's: a line another case's
// seat writes on a goroutine of its own lands here too.
func (l *engineLogs) records(msg, seat string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg && rec["seat"] == seat {
			out = append(out, rec)
		}
	}
	return out
}

// about is every line written so far whose message is msg and whose key
// holds value: [engineLogs.records] for a line about something other than a
// seat, such as a node.
func (l *engineLogs) about(msg, key, value string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg && rec[key] == value {
			out = append(out, rec)
		}
	}
	return out
}

// captureEngineLogs adds a JSON destination to the process's logger for the
// rest of the test. A PROCESS-WIDE CHANGE, so only a test that does not run in
// parallel may make it.
func captureEngineLogs(t *testing.T) *engineLogs {
	t.Helper()
	logs := &engineLogs{}
	debug := slog.LevelDebug
	logging.SetFile(logging.FileSink{Writer: logs, Format: logging.FormatJSON, Level: &debug})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })
	return logs
}

// WAITING IS WRITTEN AT INFO AND A CREDENTIAL NOTHING ISSUES AT ERROR, and each
// line names only what applies to it: the level is how an operator watching the
// log tells a first boot under provisioning from a failure.
func TestWaitingIsLoggedAtInfoAndAMissingCredentialAtError(t *testing.T) {
	logs := captureEngineLogs(t)
	e := waitingOn()
	e.mcp = mcp.NewBridge(nil, mcp.Supervision{})
	e.epoch.current.Store(heldBackCompany(t))
	for _, handle := range []string{"ceo", "cto"} {
		e.convergeSeat(t.Context(), heldSeatChildren(t, e, handle, func() bool { return true }), true)
	}
	waiting := logs.records("mcp_server_awaiting_credential", "ceo")
	if len(waiting) != 1 || waiting[0]["level"] != "INFO" {
		t.Errorf("mcp_server_awaiting_credential = %v: want one line for the CEO, at INFO", waiting)
	}
	missing := logs.records("mcp_server_credential_missing", "cto")
	if len(missing) != 1 || missing[0]["level"] != "ERROR" {
		t.Fatalf("mcp_server_credential_missing = %v: want one line for the CTO, at ERROR", missing)
	}
	if others := logs.records("mcp_server_credential_missing", "ceo"); len(others) != 0 {
		t.Errorf("the CEO's wait was also written as an error: %v", others)
	}
	if _, said := missing[0]["awaiting"]; said {
		t.Errorf("a line about a variable nothing issues names what it awaits: %v", missing[0])
	}
}

// A CHILD WHOSE CREDENTIAL STOPS RESOLVING IS STOPPED, AND SAYS SO: a sealed
// token deleted (by a disconnect or by hand) leaves a running child acting on
// its old value. The line names the credential, not the seat no longer
// declaring the server, which sends a reader to a config that still declares it.
func TestAChildWhoseCredentialStopsResolvingIsRetiredSayingSo(t *testing.T) {
	logs := captureEngineLogs(t)
	company, _ := helperCompany(t, false, nil)
	company.Org.AgentSeatByHandle("ceo").MCPEnv["tracker"]["SEAT_TOKEN"] = "${CEO_TRACKER_TOKEN}"
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{})}
	e.epoch.current.Store(company)
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CEO_TRACKER_TOKEN": "ceo-token"})
	e.secretsMu.Unlock()
	ceo := heldSeatChildren(t, e, "ceo", func() bool { return true })
	e.convergeSeat(t.Context(), ceo, true)
	if h := seatChild(ceo); !h.Serving {
		t.Fatalf("with its credential, the CEO's child is %+v: want it serving", h)
	}

	e.secretsMu.Lock()
	e.installSecrets(map[string]string{})
	e.secretsMu.Unlock()
	e.convergeSeat(t.Context(), ceo, true)
	if servers := ceo.bridge.Servers(); len(servers) != 0 {
		t.Errorf("the child whose credential went is still supervised: %v", servers)
	}
	retired := logs.records("mcp_server_retired", "ceo")
	if len(retired) != 1 {
		t.Fatalf("mcp_server_retired = %v: want one line", retired)
	}
	detail, _ := retired[0]["detail"].(string)
	if !strings.Contains(detail, "no longer resolves") || !strings.Contains(detail, "${CEO_TRACKER_TOKEN}") ||
		strings.Contains(detail, "no longer declares") {
		t.Errorf("the child was retired as %q: want the credential that went named, not "+
			"a server the seat still declares", detail)
	}
}

// A SERVER WITHHELD FROM A CODING BOX SAYS WHETHER AN INTEGRATION IS ISSUING ITS
// CREDENTIAL, by the rule a seat's own child is judged by: the run goes ahead
// without the server, so the line is all that says why, and a warning to store
// a token that is about to be issued sends the operator to do the integration's
// work. The run's own environment is judged alike
// (TestARunWaitingForAnIssuedCredentialSaysWhatItWaitsFor).
func TestABoxServerWithheldForAnIssuedCredentialIsSaidAtInfo(t *testing.T) {
	logs := captureEngineLogs(t)
	c := specCompany(t, issuedDoc)
	seat := c.Org.AgentSeatByHandle("swe")
	e := waitingOn()

	scoped := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"cloud"}}}
	_, held := e.boxServers(t.Context(), c, seat, scoped, e.launchValues(t.Context(), c, e.Company(), seat, scoped, nil, nil, declaredEnv(seat, scoped, nil, nil)))
	e.sayServersWithheld(t.Context(), seat, held)
	withheld := logs.records("sandbox_mcp_server_withheld", "swe")
	if len(withheld) != 1 || withheld[0]["level"] != "INFO" ||
		!strings.Contains(withheld[0]["detail"].(string), "a launch made once the agent's fake cloud account is made") {
		t.Errorf("sandbox_mcp_server_withheld = %v: want one line at INFO saying which launch "+
			"is given the server", withheld)
	}
}

// serverRecords is records for a line about a server rather than a seat — a
// shared server's, which carries no seat at all.
func (l *engineLogs) serverRecords(msg, server string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg && rec["server"] == server {
			out = append(out, rec)
		}
	}
	return out
}

// A SHARED SERVER WHOSE KEY DOES NOT RESOLVE IS NOT STARTED, IS NOT RETRIED,
// AND STARTS ON THE APPLY AFTER THE KEY ARRIVES, and one whose key stops
// resolving is stopped, saying why. Handed over with the key empty, it fails to
// authenticate (or starts as nobody) and is retried for a value nothing will
// supply; nothing changes until the secret snapshot does, and every change to
// it is an apply, which reconciles the shared servers.
func TestASharedServerWhoseKeyDoesNotResolveIsNotStartedUntilItDoes(t *testing.T) {
	logs := captureEngineLogs(t)
	ctx := t.Context()
	e := &Engine{}
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	t.Cleanup(func() { _, _ = e.mcp.StopAll(context.Background()) })
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    tools: {default: allow}
    command: "/nonexistent/definitely-not-a-search-server"
    env:
      SEARCH_KEY: "${SHARED_SEARCH_KEY}"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	e.epoch.current.Store(company)

	e.startSharedServers(ctx, company)
	if held := e.mcp.Servers(); len(held) != 0 {
		t.Fatalf("the shared bridge holds %v: a server whose key is unset was handed to "+
			"the supervision that retries it", held)
	}
	// AS A PEER READS IT, off the status record, which bounds the sentence.
	rows := recordedRows(t, e.statusRecordRows(ctx)).MCP
	if len(rows) != 1 || rows[0].Server != "search" || rows[0].Failed != 1 ||
		rows[0].Waiting != 0 || rows[0].Started != 0 {
		t.Fatalf("status record = %+v: want the shared server failed, once", rows)
	}
	for _, said := range []string{"${SHARED_SEARCH_KEY} is not set",
		"list SEARCH_KEY under mcp_servers.search.optional_keys"} {
		if !strings.Contains(rows[0].Error, said) {
			t.Errorf("the status record's sentence %q does not say %q", rows[0].Error, said)
		}
	}
	if missing := logs.serverRecords("mcp_server_credential_missing", "search"); len(missing) != 1 ||
		missing[0]["level"] != "ERROR" {
		t.Errorf("mcp_server_credential_missing = %v: want one error line for the server", missing)
	}

	// THE APPLY AFTER THE SEAL starts it: its binary is absent, so the
	// start fails, and the bridge keeps it to retry — which is what proves
	// it was handed over at all.
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"SHARED_SEARCH_KEY": "search-secret"})
	e.secretsMu.Unlock()
	e.startSharedServers(ctx, company)
	if held := e.mcp.Servers(); len(held) != 1 || held[0] != "search" {
		t.Fatalf("after the key was sealed the shared bridge holds %v, want the server", held)
	}

	// A KEY THAT STOPS RESOLVING STOPS THE SERVER, saying why.
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{})
	e.secretsMu.Unlock()
	e.startSharedServers(ctx, company)
	if held := e.mcp.Servers(); len(held) != 0 {
		t.Errorf("after the key went the shared bridge still holds %v", held)
	}
	retired := logs.serverRecords("mcp_server_retired", "search")
	if len(retired) != 1 || retired[0]["level"] != "INFO" ||
		!strings.Contains(retired[0]["detail"].(string), "no longer resolves") {
		t.Errorf("mcp_server_retired = %v: want one line at INFO saying the key no longer "+
			"resolves, as a seat's child retired for its credential is", retired)
	}
}

// A BOX'S SERVER NOTHING WILL SUPPLY IS WITHHELD WITH A WARNING, ONCE, AND A
// NAME THE COMPANY DECLARES NO SERVER UNDER IS STILL SAID. The run goes ahead
// without either, so the line is all an operator gets, and at info it would
// read as a wait that ends by itself. A server named twice is withheld once; a
// name no server answers to is the renderer's to report (a scope is not checked
// against `mcp_servers` when written), so it stays in the scope, never dropped
// silently.
func TestABoxServerNothingWillSupplyIsAWarningAndAnUnknownOneIsSaid(t *testing.T) {
	logs := captureEngineLogs(t)
	c := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    tools: {default: allow}
    command: search-server
    env:
      SEARCH_KEY: "${SEARCH_KEY_NOBODY_SETS}"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	e, seat := &Engine{}, c.Org.AgentSeatByHandle("ceo")
	scoped := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"search", "search", "no-such-server"}}}
	_, held := e.boxServers(t.Context(), c, seat, scoped, e.launchValues(t.Context(), c, e.Company(), seat, scoped, nil, nil, declaredEnv(seat, scoped, nil, nil)))
	e.sayServersWithheld(t.Context(), seat, held)
	withheld := logs.records("sandbox_mcp_server_withheld", "ceo")
	if len(withheld) != 1 || withheld[0]["level"] != "WARN" ||
		!strings.Contains(withheld[0]["detail"].(string), "${SEARCH_KEY_NOBODY_SETS} is not set") {
		t.Errorf("sandbox_mcp_server_withheld = %v: want one warning naming the variable", withheld)
	}
	if unknown := logs.serverRecords("sandbox_mcp_server_unknown", "no-such-server"); len(unknown) != 1 {
		t.Errorf("sandbox_mcp_server_unknown = %v: want the name no server answers to said", unknown)
	}
}

// A BOX IS GIVEN A SERVER BY THE RULE THE SERVER'S OWN CHILD IS STARTED BY: a
// shared server whose key does not resolve is withheld from it, and a key
// declared optional is left out of what it is given.
func TestABoxIsGivenAServerByTheRuleItsOwnChildIsStartedBy(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    tools: {default: allow}
    command: "search-server"
    env:
      SEARCH_KEY: "${SEARCH_KEY}"
  - name: docs
    tools: {default: allow}
    command: "docs-server"
    env:
      DOCS_TOKEN: "${DOCS_TOKEN}"
      NPM_CONFIG_REGISTRY: "${NPM_CONFIG_REGISTRY}"
    optional_keys: [NPM_CONFIG_REGISTRY]
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	seat := company.Org.AgentSeatByHandle("ceo")
	env := config.NewResolver(config.MapSource{"DOCS_TOKEN": "docs-secret"})
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"search", "docs"}}}

	got, withheld := sandboxMCP(t.Context(), env, company, seat, gate, nil)
	if _, offered := got["search"]; offered {
		t.Error("the box was offered a server whose key does not resolve")
	}
	if len(withheld) != 1 || withheld[0].server != "search" ||
		!strings.Contains(withheld[0].reason(), "${SEARCH_KEY} is not set") {
		t.Errorf("withheld = %+v: want the search server, naming its key", withheld)
	}
	docs, offered := got["docs"]
	if !offered {
		t.Fatalf("the box was not offered docs, whose required key resolves: %v", got)
	}
	if _, present := docs.Env["NPM_CONFIG_REGISTRY"]; present || docs.Env["DOCS_TOKEN"] != "docs-secret" {
		t.Errorf("the box's docs server is given %v: want its token, and the optional "+
			"host setting left out", docs.Env)
	}
}
