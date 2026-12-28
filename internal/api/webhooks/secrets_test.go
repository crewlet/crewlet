package webhooks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// ONE served config, where this file used to need two.
//
// EVERY FIELD IS REACHABLE FROM A CONFIG NOW, which is what these fixtures
// are: whole companies, parsed, with the secret each route verifies against
// read back out.
//
// A field wired to the wrong secret is invisible until a real delivery from a
// real third-party app refuses to verify, with its settings page showing a
// healthy hook. That is what the mapping is held to here.

// servedYAML is a whole company on the third-party apps this build serves.
const servedYAML = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    primary:
      model: claude-sonnet-5
integrations:
  jira:
    url: https://jira.example.com
    token: t
    webhook_secret: jr
  confluence:
    url: https://wiki.example.com
    token: t
    webhook_secret: cf
  forge_app_id: forge-app
roles:
  - name: CEO
    handle: ceo
    llm: primary
    integrations:
      slack:
        enabled: true
        bot_token: xoxb-1
        signing_secret: ceo-signing
  - name: CTO
    handle: cto
    llm: primary
`

// jiraOnlyYAML names one integration and leaves the others out, which is
// what a company on a tracker and no wiki yet actually looks like.
const jiraOnlyYAML = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    primary:
      model: claude-sonnet-5
integrations:
  jira:
    url: https://jira.example.com
    token: t
    webhook_secret: jr
roles:
  - name: CEO
    handle: ceo
    llm: primary
`

// referencedSecretsYAML is the shape a real company has: every credential a
// ${VAR}, never a literal.
const referencedSecretsYAML = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    primary:
      model: claude-sonnet-5
integrations:
  jira:
    url: https://jira.example.com
    token: t
    webhook_secret: ${JR}
  confluence:
    url: https://wiki.example.com
    token: t
    webhook_secret: ${CF}
  forge_app_id: ${FORGE}
roles:
  - name: CEO
    handle: ceo
    llm: primary
`

func secretsFor(t *testing.T, yaml string) webhooks.Secrets {
	t.Helper()
	company, err := config.ParseCompany([]byte(yaml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	organization, err := company.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	return webhooks.SecretsOf(company, organization, literal)
}

func TestSecretsComeFromTheEpoch(t *testing.T) {
	t.Parallel()
	served := secretsFor(t, servedYAML)

	for _, tc := range []struct{ name, got, want string }{
		{"jira", served.Jira, "jr"},
		{"confluence", served.Confluence, "cf"},
		{"forge app id", served.ForgeAppID, "forge-app"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	// PER SEAT, keyed by handle: Slack gives each agent its own app, and
	// the handle is what the URL path carries.
	if served.Slack["ceo"] != "ceo-signing" {
		t.Errorf("ceo's signing secret = %q", served.Slack["ceo"])
	}
	if _, present := served.Slack["cto"]; present {
		t.Error("a seat with no Slack app got an entry, which would open a route " +
			"that answers 401 instead of saying nothing is configured")
	}
}

func TestAnIntegrationLeftOutIsNotHalfConfigured(t *testing.T) {
	t.Parallel()
	// An absent block is what turns an integration OFF, and the secret it
	// would have carried must come back empty — that is what routes the
	// endpoint to a 503 rather than to a check against "".
	got := secretsFor(t, jiraOnlyYAML)
	if got.Jira != "jr" {
		t.Fatalf("the one integration this config names lost its secret: %q", got.Jira)
	}
	if got.Confluence != "" || got.ForgeAppID != "" {
		t.Errorf("a config naming only Jira produced other integrations' "+
			"secrets: %+v", got)
	}
	if got.Slack != nil {
		t.Errorf("a company with no Slack apps produced a map: %v", got.Slack)
	}
}

func TestAHumanSeatGetsNoWebhookRoute(t *testing.T) {
	t.Parallel()
	// A human seat is addressable and never spawned, so nothing delivers
	// Events API traffic to one. Config refuses a seat's Slack app outright
	// now, human seat or agent seat, so this organization is built directly
	// — which is what an embedder does anyway, and this function's contract
	// is over an ORGANIZATION, so the rule is enforced where it is read.
	organization := &org.Organization{
		Name: "Acme",
		Roles: []*org.Role{
			{Name: "CEO", DeclaredHandle: "ceo",
				Slack: org.SlackIdentity{SigningSecret: "agent-secret"}},
			{Name: "Founder", Kind: org.KindHuman, DeclaredHandle: "founder",
				Slack: org.SlackIdentity{SigningSecret: "human-secret"}},
		},
	}
	got := webhooks.SecretsOf(nil, organization, literal)
	if got.Slack["ceo"] != "agent-secret" {
		t.Errorf("the agent seat lost its secret: %v", got.Slack)
	}
	if _, present := got.Slack["founder"]; present {
		t.Error("a human seat got a webhook route, so a delivery there would " +
			"be published addressed at a seat no node runs")
	}
}

func TestSecretsOfNothingIsEmptyRatherThanAPanic(t *testing.T) {
	t.Parallel()
	// Reached on a node mid-boot, and the answer must be "cannot verify"
	// rather than a crash on the request path.
	got := webhooks.SecretsOf(nil, nil, literal)
	if got.Jira != "" || got.Slack != nil || got.ForgeAppID != "" {
		t.Errorf("an empty epoch produced secrets: %+v", got)
	}
}

func TestARotatedSecretTakesEffectWithoutARestart(t *testing.T) {
	t.Parallel()
	// The secrets are read per request. A receiver that captured them at
	// startup would keep rejecting deliveries signed with a rotated secret
	// — a failure that looks exactly like an attack and clears only on
	// restart.
	e := newEdge(t)
	body := []byte(`{"action":"opened"}`)

	e.secrets.Jira = "jr-rotated"
	if got := e.post(t, "/webhooks/jira", body,
		jiraDelivery(body, "jira-secret")).Code; got != http.StatusUnauthorized {
		t.Errorf("the old secret still verifies: got %d", got)
	}
	if got := e.post(t, "/webhooks/jira", body,
		jiraDelivery(body, "jr-rotated")).Code; got != http.StatusOK {
		t.Errorf("the rotated secret does not verify: got %d", got)
	}
}

// VERIFIABLE IS A CLAIM ABOUT THE RESOLVED VALUE, not about the document.
//
// A secret lives in the config as a ${VAR}, and the gap between "written
// down" and "resolved to something a route can check a signature with" is
// invisible from every other surface: the config shows a secret, the third-party app's
// settings page shows a healthy hook, and every delivery is refused with
// nothing naming the variable.
func TestVerifiableNamesWhatCouldActuallyAcceptADelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   webhooks.Secrets
		want []string
	}{
		{"nothing configured", webhooks.Secrets{}, nil},
		{
			"the surfaces whose secret is any non-empty string",
			webhooks.Secrets{Jira: "jr", Confluence: "cf", ForgeAppID: "forge",
				ForgeSites: map[string]string{"jira": "c1"}},
			[]string{"confluence", "forge", "jira"},
		},
		{
			// Mutation: list forge on its app id alone and this goes red.
			// Every token is refused until it can be bound to a site.
			"a forge app id with no Cloud site to bind a token to",
			webhooks.Secrets{ForgeAppID: "forge"},
			nil,
		},
		{
			// Nothing configured is "nothing to say", never a refusal.
			"no surface configured",
			webhooks.Secrets{},
			nil,
		},
		{
			// SLACK IS PER SEAT AND STILL A ROUTE. One seat whose signing
			// secret resolved means a delivery addressed to that seat would
			// be accepted, which is the question this answers. Leaving it
			// out told every working Slack company its deliveries were
			// being refused.
			"one slack seat whose signing secret resolved",
			webhooks.Secrets{Slack: map[string]string{"ceo": "s", "cto": ""}},
			[]string{"slack"},
		},
		{
			// And a map of seats that all hold an unresolved reference
			// verifies nothing, exactly as an unresolved one does.
			"slack seats whose secrets did not resolve",
			webhooks.Secrets{Slack: map[string]string{"ceo": "", "cto": ""}},
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.in.Verifiable()
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("Verifiable() = %v, want %v", got, tc.want)
			}
		})
	}
}

// literal is the resolver for the fixtures whose secrets are already plain
// values: it hands back what it was given.
func literal(value string) string { return value }

// A ${VAR} REACHES THE VERIFIER AS ITS VALUE, never as the reference.
//
// Secrets are references in the config, resolved at construction. A consumer
// that did not resolve would verify against the literal string
// "${JIRA_WEBHOOK_SECRET}", refusing every delivery, and a config field the
// dashboard renders is no secret: a forged delivery would verify against a
// string an attacker could read.
func TestEveryVerifierGetsAResolvedSecret(t *testing.T) {
	t.Parallel()
	values := map[string]string{
		"${JR}": "jr-value", "${CF}": "cf-value", "${FORGE}": "forge-value",
		"${SLACK_CEO}": "slack-value",
	}
	resolve := func(v string) string {
		if got, ok := values[v]; ok {
			return got
		}
		return v
	}
	company, err := config.ParseCompany([]byte(referencedSecretsYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	organization, err := company.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}

	got := webhooks.SecretsOf(company, organization, resolve)
	for label, value := range map[string]string{
		"confluence": got.Confluence, "jira": got.Jira,
		"forge app id": got.ForgeAppID,
	} {
		if strings.Contains(value, "${") {
			t.Errorf("%s verifies against the reference %q, not its value", label, value)
		}
		if value == "" {
			t.Errorf("%s resolved to nothing", label)
		}
	}
}

// NO RESOLVER MEANS NO SECRETS, and a route with nothing to verify with
// refuses to serve. The safe direction: a node mid-boot answers 503 rather
// than accepting whatever arrives.
func TestWithoutAResolverNothingVerifies(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompany([]byte(referencedSecretsYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := webhooks.SecretsOf(company, nil, nil)
	if got.Jira != "" || got.ForgeAppID != "" ||
		got.Confluence != "" {
		t.Errorf("secrets appeared with nothing to resolve them: %+v", got)
	}
}
