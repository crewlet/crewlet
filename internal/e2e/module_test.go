package e2e

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/secrets"
)

// noApps completes no GitHub App and knows no Atlassian site: the edge asks
// for both, and no delivery here reaches either.
type noApps struct{ webhooks.AppCompleter }

func (noApps) Resolve(context.Context, string) (string, error) { return "", nil }

// theTracker is the made-up tracker at an address the company gives, where an
// agent signs in with its token itself.
func theTracker(t *testing.T) string {
	t.Helper()
	file, err := os.ReadFile("../module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.NewReplacer(
		`"{company.workspace}.tracker.example.com"`, `"{company.site}"`,
		"    workspace:\n", "    site: {kind: url, label: Site}\n    workspace:\n",
		"Bearer {agent.session}", "Bearer {agent.token}",
	).Replace(string(file))
	// Quoted: YAML reads a brace a value begins with as keys.
	return regexp.MustCompile(`https://\{company\.workspace\}\.tracker\.example\.com(/api/\S*)`).
		ReplaceAllString(doc, `"{company.site}$1"`)
}

// TestAModulesFileWakesAnAgent is the inbound half of a module end to end: the
// made-up tracker installed and connected in the company's document, the token
// pasted for an agent, which the engine signs in with to learn who that is
// there, a delivery signed as the vendor signs one and sent over HTTP, and the
// agent it names, woken once and told what the file says. Nothing on the way
// knows the app, and nothing arrives once the connection is gone.
func TestAModulesFileWakesAnAgent(t *testing.T) {
	t.Parallel()
	const connection = "tracker"
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/team" && r.Header.Get("X-Api-Key") == "example-key":
			_, _ = w.Write([]byte(`{"ok": true, "team": {"name": "Acme"}}`))
		case r.URL.Path == "/api/me" && r.Header.Get("Authorization") == "Bearer example-token":
			_, _ = w.Write([]byte(`{"ok": true, "user": {"id": "u-9", "login": "ada"}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(vendor.Close)

	n := startNode(t, nodeSpec{
		packages: moduletest.Packages{moduletest.Digest: theTracker(t)},
		company: func(doc string) string {
			doc = strings.Replace(doc, ceoSeat, ceoSeat+"    integrations: {tracker: {enabled: true}}\n", 1)
			return strings.Replace(doc, "roles:\n", `modules:
  tracker: {source: ghcr.io/acme/crewlet-tracker, version: 1.4.0, digest: "`+moduletest.Digest+`"}
integrations:
  tracker: {settings: {site: "`+vendor.URL+`", workspace: acme, api_key: example-key, triage: ceo}}
roles:
`, 1)
		},
	})
	// WHAT THE VENDOR SIGNS WITH the engine makes itself, once it looks after
	// the connection.
	var secret string
	waitFor(t, "the engine to make the signing secret", func() bool {
		var made bool
		secret, made = n.engine.LookupSecret(module.Ref{Installed: connection}.Space(connection).SecretName("signing_secret", ""))
		return made
	})
	// WHO THE AGENT IS THERE it learns by signing in with what its form sealed.
	by := iam.Actor{Name: "test", Kind: iam.ActorOperator}
	forms := n.engine.SetupSecrets(fleetsecrets.New(n.engine.Backends().Fleet, n.engine.Cipher()))
	if err := forms.Set(t.Context(), module.Ref{Installed: connection}.Space(connection).SecretName("token", "ceo"), "example-token",
		secrets.Author{Name: by.Name, Kind: string(by.Kind)}, secrets.SourceSetup, time.Now()); err != nil {
		t.Fatal(err)
	}
	agents := n.engine.SeatAccessAPI(func(context.Context) (*config.Company, string, error) {
		return n.engine.Company().Config, "", nil
	}, func() bool { return false })
	if err := agents.Sync(t.Context(), setupapi.AccessSync{
		Kind: connection, Handles: []string{"ceo"}, AfterSave: true, By: by,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the agent to be known by the account it signs in to", func() bool {
		party, _ := n.engine.Registry().ByExternalID(connection, "u-9")
		return party.Handle == "ceo"
	})
	edge, err := webhooks.New(webhooks.Options{
		Secrets:   func() webhooks.Secrets { return webhooks.Secrets{} },
		Publisher: n.engine.Backends().Queue, Claims: n.engine.Backends().Fleet,
		Configured: func() bool { return true }, SettingsAt: n.engine.SettingsAt, AppFlow: noApps{}, CloudIDs: noApps{},
		Modules: n.engine.WebhookModules(),
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	edge.Routes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	send := func(id, body, key string) int {
		t.Helper()
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(stamp + "." + body))
		to, err := url.JoinPath(server.URL, "webhooks", connection)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, to, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Tracker-Signature", "t="+stamp+",v1="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-Tracker-Delivery", id)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	box := watchInbox(t, n, "ceo")
	const comment = `{"type":"comment","action":"created","project":{"key":"WEB"},
		"issue":{"id":41,"number":7,"title":"Fix the login"},
		"comment":{"body":"@ada can you look at this?","user":{"id":"u-1","login":"sam"}}}`
	if got := send("d-0", comment, "somebody else's secret"); got != http.StatusUnauthorized {
		t.Errorf("a delivery signed with another secret is answered %d", got)
	}
	for range 2 { // The vendor sends it again: it is one delivery.
		if got := send("d-1", comment, secret); got != http.StatusOK {
			t.Fatalf("a good delivery is answered %d", got)
		}
	}
	woken := box.settled(t, 1)[0]
	for _, want := range []string{
		"Somebody commented.", "You were named.", "Fix the login", "can you look at this?",
		"Answer with the `comment` tool of tracker, with issue = \"41\".",
	} {
		if !strings.Contains(woken.Body, want) {
			t.Errorf("the agent is not told %q:\n%s", want, woken.Body)
		}
	}
	if !woken.Addressed || woken.NotificationSource != connection {
		t.Errorf("the wake is from %q, waited for: %v", woken.NotificationSource, woken.Addressed)
	}
	if got := woken.Metadata[notify.ConversationField]; got != "tracker:WEB#7" {
		t.Errorf("the conversation is %q", got)
	}

	// NOBODY OWNS THIS ONE, so it is for whom the connection's settings name.
	if got := send("d-2", `{"type":"issue","action":"opened","project":{"key":"WEB"},"actor":{"id":"u-1"},
		"issue":{"id":42,"number":8,"title":"Add a logout","state":"open"}}`, secret); got != http.StatusOK {
		t.Fatalf("a new issue is answered %d", got)
	}
	if body := box.settled(t, 2)[1].Body; !strings.Contains(body, "Nobody owns it") {
		t.Errorf("the agent who gets what nobody owns is told:\n%s", body)
	}
	if got := n.engine.VerifiableSources(); !slices.Contains(got, connection) {
		t.Errorf("the node can check deliveries of %q, and has just checked this one's", got)
	}

	gone := *n.engine.Company().Config
	gone.Integrations.Connections = nil
	if _, _, err := n.engine.Apply(t.Context(), &gone, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := send("d-3", comment, secret); got != http.StatusNotFound {
		t.Errorf("a delivery for a connection that is gone is answered %d", got)
	}
	if got := n.engine.RoutedSources(); slices.Contains(got, connection) {
		t.Errorf("the node still routes %q", got)
	}
	onlyWakes(t, n, "ceo", 2)
}

// codingPackages are the packages a node of the coding company has: the made-up
// desk, whose tool in a box reads a token and a file, and whose agents' git signs in.
var codingPackages = moduletest.Packages{moduletest.Digest: strings.Replace(moduletest.Desk, "\nauth:\n", `
  box:
    env: {DESK_TOKEN: "{agent.token}", DESK_CONFIG: "{box.folder}/config.json"}
    files:
      config.json: '{{"token": "{agent.token}"}}'
    git: {host: git.desk.example.com, user: oauth2, password: "{agent.token}"}
auth:
`, 1)}

// A RUN'S BOX HOLDS WHAT ITS AGENT'S MODULE NAMES, from the company's document to
// the harness's own environment: the variable and the file with this agent's
// token, the file where its variable says and closed to everybody else, git signed in
// to its host with that token and committing there as the agent, and nothing of a second
// agent's. Gone with the box. Mutation: fill either with the other agent's, write the
// file beside where the variable says, or leave git's hosts out of what a launch is given.
func TestARunsBoxHoldsWhatItsAgentsModuleNames(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	release, argv := filepath.Join(stateDir, "release"), filepath.Join(stateDir, "argv.txt")
	model := newScriptedModel(t)
	doc := sandboxCompany(t, model, stateDir)
	for was, is := range map[string]string{
		"roles:\n": moduletest.Installed + `integrations:
  desk: {settings: {url: "https://desk.example.com", key: example-key}}
roles:
  - {name: Ops, handle: ops, llm: [scripted, coder], integrations: {desk: {enabled: true}}}
`,
		"    handle: swe\n": "    handle: swe\n    integrations: {desk: {enabled: true}}\n",
	} {
		if strings.Count(doc, was) != 1 {
			t.Fatalf("the coding company says %q %d times", was, strings.Count(doc, was))
		}
		doc = strings.Replace(doc, was, is, 1)
	}
	n := &codingNode{stateDir: stateDir, argvPath: argv, node: bootCompany(t, doc, model, map[string]string{
		standintest.ModeEnv: standintest.ModeHeld, standintest.ReleaseEnv: release, standintest.ArgvEnv: argv,
		module.Ref{Installed: "desk"}.Space("desk").SecretName("token", "swe"): "swe-desk-token",
		module.Ref{Installed: "desk"}.Space("desk").SecretName("token", "ops"): "ops-desk-token",
	})}
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	n.wake(t, "swe", "the api test is flaking, please fix it")
	waitFor(t, "the harness to start", func() bool { _, err := os.Stat(argv); return err == nil }, n.diagnose)

	env := map[string]string{}
	for _, line := range n.invocation(t).Env {
		name, value, _ := strings.Cut(line, "=")
		env[name] = value
		if strings.Contains(value, "ops-desk-token") {
			t.Errorf("%s holds the other agent's token", name)
		}
	}
	if env["DESK_TOKEN"] != "swe-desk-token" {
		t.Errorf("DESK_TOKEN is %q, want the agent's own", env["DESK_TOKEN"])
	}
	// A direct box's home is a directory of this host's.
	file := env["DESK_CONFIG"]
	if want := filepath.Join(env["HOME"], ".crewlet/apps/desk/config.json"); file != want {
		t.Fatalf("DESK_CONFIG is %q, want %q", file, want)
	}
	content, err := os.ReadFile(file)
	if err != nil || string(content) != `{"token": "swe-desk-token"}` {
		t.Errorf("the file holds %q, %v", content, err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, %v; want it its user's alone", info, err)
	}

	git := gittest.NewClient(t).Env("GIT_CONFIG_PARAMETERS=" + env["GIT_CONFIG_PARAMETERS"])
	answer, said, err := git.Try(t, "", strings.NewReader("url=https://git.desk.example.com/org/app.git\n\n"), "credential", "fill")
	if err != nil || !strings.Contains(answer, "username=oauth2\npassword=swe-desk-token\n") {
		t.Errorf("the harness's git signs in with\n%s(%v, %s)", answer, err, said)
	}
	work := git.Init(t)
	git.Run(t, work, "remote", "add", "origin", "git@git.desk.example.com:org/app.git")
	if got := git.Run(t, work, "config", "user.email"); !strings.HasPrefix(got, "swe@") {
		t.Errorf("the agent's commits there are by %q, want it by its handle", got)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to settle", func() bool { return len(n.activeRuns(t)) == 0 }, n.diagnose)
	waitFor(t, "its box to be reclaimed", func() bool { return len(n.liveBoxes(t)) == 0 })
}
