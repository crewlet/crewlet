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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
)

// noApps completes no GitHub App and knows no Atlassian site: the edge asks
// for both, and no delivery here reaches either.
type noApps struct{ webhooks.AppCompleter }

func (noApps) Resolve(context.Context, string) (string, error) { return "", nil }

// TestAModulesFileWakesAnAgent is the inbound half of a module end to end: the
// made-up tracker installed and connected in the company's document, a delivery
// signed as its vendor signs one and sent over HTTP, a running engine, and the
// agent it names, woken once and told what the file says. Nothing on the way
// knows the app, and nothing arrives once the connection is gone.
func TestAModulesFileWakesAnAgent(t *testing.T) {
	t.Parallel()
	const connection = "tracker"
	file, err := os.ReadFile("../module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}

	n := startNode(t, nodeSpec{
		packages: moduletest.Packages{moduletest.Digest: string(file)},
		company: func(doc string) string {
			return strings.Replace(doc, "roles:\n", `modules:
  tracker: {source: ghcr.io/acme/crewlet-tracker, version: 1.4.0, digest: "`+moduletest.Digest+`"}
integrations:
  tracker: {settings: {workspace: acme, api_key: example-key, triage: ceo}}
roles:
`, 1)
		},
	})
	if err := n.engine.Registry().RegisterAccount(connection, "ceo", []string{"u-9"}, "ada"); err != nil {
		t.Fatal(err)
	}
	// WHAT THE VENDOR SIGNS WITH the engine makes itself, once it looks after
	// the connection.
	var secret string
	waitFor(t, "the engine to make the signing secret", func() bool {
		var made bool
		secret, made = n.engine.LookupSecret(module.SpaceOf(connection, connection).SecretName("signing_secret", ""))
		return made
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
