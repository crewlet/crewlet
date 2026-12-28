package webhooks_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// The handle in the path travels with the event, so what was received can say
// which agent's app it came by.
func TestGitHub_CarriesTheSeatItWasAddressedTo(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	body := []byte(`{"action":"created"}`)

	res := e.post(t, "/webhooks/github/agent-swe", body, githubDelivery(body, "gh-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body)
	}

	if e.published.count() != 1 {
		t.Fatalf("published %d events", e.published.count())
	}

	if got := seatOf(t, e.published.last()); got != "agent-swe" {
		t.Fatalf("handle = %q, want agent-swe", got)
	}
}

// A single app serving a whole organisation names no seat, and refusing it
// would drop the one delivery every tenant already gets.
func TestGitHub_AcceptsADeliveryNamingNoSeat(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	body := []byte(`{"action":"opened"}`)

	res := e.post(t, "/webhooks/github", body, githubDelivery(body, "gh-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body)
	}

	if got := seatOf(t, e.published.last()); got != "" {
		t.Fatalf("handle = %q, want empty", got)
	}
}

// The seat form verifies exactly as the bare one does. A path that carried a
// handle past the signature check would be a route anyone could post to.
func TestGitHub_SeatFormStillVerifies(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	body := []byte(`{"action":"created"}`)

	res := e.post(t, "/webhooks/github/agent-swe", body, githubDelivery(body, "wrong-secret"))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", res.Code)
	}

	if e.published.count() != 0 {
		t.Fatal("an unverified delivery was published")
	}
}

// AN AGENT'S APP IS VERIFIED AGAINST ITS OWN SECRET.
//
// GitHub generates a signing secret per app and returns it once, so a
// delivery from an agent's app is signed with that app's secret rather than
// the organization's. Checked against the organization's, every delivery from
// every agent was refused with a 503 while GitHub's own hook page showed the
// app healthy and the config showed a secret set.
func TestGitHub_AnAgentsAppVerifiesAgainstItsOwnSecret(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	e.secrets.GitHubSeat = map[string]string{"agent-swe": "seat-secret"}
	body := []byte(`{"action":"created"}`)

	res := e.post(t, "/webhooks/github/agent-swe", body, githubDelivery(body, "seat-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body)
	}
	if got := seatOf(t, e.published.last()); got != "agent-swe" {
		t.Fatalf("handle = %q, want agent-swe", got)
	}

	// AND NOT AGAINST THE ORGANIZATION'S. A seat holding its own app has
	// one credential its deliveries can carry; accepting the other would
	// mean a leak of the organization secret forges any agent.
	res = e.post(t, "/webhooks/github/agent-swe", body, githubDelivery(body, "gh-secret"))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", res.Code)
	}
}

// A SEAT WITH NO APP OF ITS OWN FALLS BACK TO THE ORGANIZATION'S.
//
// The same path serves a second deployment: one organization app whose
// deliveries are pointed at a seat. That app has only the organization's
// secret, and refusing it would break every company on that shape.
func TestGitHub_ASeatWithNoAppOfItsOwnUsesTheOrganizationSecret(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	e.secrets.GitHubSeat = map[string]string{"agent-swe": "seat-secret"}
	body := []byte(`{"action":"created"}`)

	res := e.post(t, "/webhooks/github/agent-pm", body, githubDelivery(body, "gh-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body)
	}
	if got := seatOf(t, e.published.last()); got != "agent-pm" {
		t.Fatalf("handle = %q, want agent-pm", got)
	}
}

// A COMPANY WITH ONLY PER-AGENT APPS STILL SERVES ITS ROUTE.
//
// One app per agent is the only way an agent acts as itself, so a company on
// that shape never configures an organization-wide app at all. Reading the
// organization's secret alone left it with nothing to verify with, and the
// route answered 503 to every delivery from every agent.
func TestGitHub_ServesACompanyThatHasOnlyPerAgentApps(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	e.secrets.GitHub = ""
	e.secrets.GitHubSeat = map[string]string{"agent-swe": "seat-secret"}
	body := []byte(`{"action":"created"}`)

	res := e.post(t, "/webhooks/github/agent-swe", body, githubDelivery(body, "seat-secret"))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body)
	}

	// AND REFUSES THE ONE IT CANNOT CHECK. A seat with no app of its own
	// and no organization secret to fall back to has nothing to verify
	// with, which is 503 and never an accepted delivery.
	res = e.post(t, "/webhooks/github/agent-pm", body, githubDelivery(body, "seat-secret"))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", res.Code)
	}
}

// ONE EVENT IS TAKEN ONCE, HOWEVER MANY APPS GITHUB SENDS IT TO: each hook's copy has the
// event's one id, and the first wakes everybody the event names. A second would wake them again.
func TestGitHub_AnEventSentToSeveralAppsIsTakenOnce(t *testing.T) {
	t.Parallel()

	e := newEdge(t)
	e.secrets.GitHubSeat = map[string]string{"agent-swe": "swe-secret", "agent-pm": "pm-secret"}
	body := []byte(`{"action":"created"}`)
	for path, secret := range map[string]string{
		"/webhooks/github/agent-swe": "swe-secret", "/webhooks/github/agent-pm": "pm-secret", "/webhooks/github": "gh-secret",
	} {
		if res := e.post(t, path, body, githubDelivery(body, secret)); res.Code != http.StatusOK {
			t.Fatalf("the copy sent to %s is answered %d: %s", path, res.Code, res.Body)
		}
	}
	if got := len(e.published.wakes()); got != 1 {
		t.Fatalf("the event is taken %d times", got)
	}
}

// seatOf reads the handle off a published webhook event.
//
// Through the typed payload rather than the envelope's free-form bag: the
// handle is a field of RawWebhook, and reading it any other way would pass
// while the thing consumers actually receive stayed empty.
func seatOf(t *testing.T, ev *events.Event) string {
	t.Helper()

	if ev == nil {
		t.Fatal("nothing was published")
	}

	hook, ok := ev.Data.(*types.RawWebhook)
	if !ok {
		t.Fatalf("published payload is %T, want *types.RawWebhook", ev.Data)
	}

	return hook.Handle
}

// THE ENGINE'S OWN SHARED TOKEN DOES NOT REACH THE EVENT STORE.
//
// Confluence Cloud has no signature to send, so its route
// authenticates on a token carried in a header and compared for EQUALITY:
// every accepted delivery therefore arrives carrying the secret itself, not a
// value derived from it. Copied into the published delivery, it is written to
// the broker, kept in the dead-letter stream for the retention window, and
// rendered on the dashboard beside the payload. It is the same shape as the
// GitLab key the denylist was created for, in this engine's own header.
func TestTheSharedWebhookTokenIsRedactedBeforeADeliveryIsStored(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	e.secrets.ConfluenceToken = "EXAMPLESHAREDTOKEN00000000"

	if got := e.post(t, "/webhooks/confluence/page_updated", []byte(cloudPage),
		map[string]string{"X-Crewlet-Token": "EXAMPLESHAREDTOKEN00000000"}).Code; got != http.StatusOK {
		t.Fatalf("the delivery was refused with %d", got)
	}
	ev := e.published.last()
	if ev == nil {
		t.Fatal("nothing was published")
	}
	blob, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(blob), "EXAMPLESHAREDTOKEN00000000") {
		t.Error("the published delivery carries the shared token verbatim, so it " +
			"lands in the event store, in the dead-letter stream, and on every " +
			"dashboard socket")
	}
	// AND THE HEADER IS STILL THERE, marked. A delivery whose headers lost a
	// name entirely reads as one that never carried it, which is a different
	// fact from one whose value was withheld.
	if !strings.Contains(string(blob), "REDACTED") {
		t.Errorf("the header was dropped rather than redacted:\n%s", blob)
	}
}

// A TOKEN TOO WEAK TO BE THE AUTHENTICATION IS ONE THIS ROUTE DOES NOT HAVE:
// Confluence Cloud's rides in the query and is the whole check.
func TestConfluenceCloud_RefusesAShortSharedToken(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	e.secrets.ConfluenceToken = "letmein"

	res := e.post(t, "/webhooks/confluence/page_updated?token=letmein", []byte(cloudPage), nil)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503: %s", res.Code, res.Body)
	}
	if e.published.count() != 0 {
		t.Errorf("published %d events on a route that cannot authenticate",
			e.published.count())
	}
}
