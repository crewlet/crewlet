package webhooks_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// THE ENGINE'S OWN SHARED TOKEN DOES NOT REACH THE EVENT STORE.
//
// Confluence Cloud has no signature to send, so its route
// authenticates on a token carried in a header and compared for EQUALITY:
// every accepted delivery therefore arrives carrying the secret itself, not a
// value derived from it. Copied into the published delivery, it is written to
// the broker, kept in the dead-letter stream for the retention window, and
// rendered on the dashboard beside the payload. It is a
// plaintext hook token, in this engine's own header.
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
