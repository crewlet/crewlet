package webhooks_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/module"
)

// The scheme-by-scheme checks. They go through the ROUTES rather than through
// the verify functions directly, because the property under test is "this
// delivery is accepted / refused", and a unit test of the HMAC would pass
// happily while the handler read the wrong header.

func TestTheSignaturesShape(t *testing.T) {
	t.Parallel()
	stamp := "t=" + strconv.FormatInt(pinned.Unix(), 10) + ","
	digest := strings.TrimPrefix(signed(commentBody)["X-Tracker-Signature"], stamp+"v1=")
	cases := []struct {
		name      string
		signature string
		want      int
	}{
		{"the real thing", stamp + "v1=" + digest, http.StatusOK},
		// Hex is case-insensitive as an encoding, and the digest is
		// decoded before it is compared — so a provider that spelled it
		// in uppercase is arithmetically correct and must be accepted. A
		// string comparison would refuse it.
		{"uppercase hex", stamp + "v1=" + strings.ToUpper(digest), http.StatusOK},
		{"no part's name", stamp + digest, http.StatusUnauthorized},
		{"the wrong part", stamp + "v0=" + digest, http.StatusUnauthorized},
		{"not hex at all", stamp + "v1=" + strings.Repeat("z", 64), http.StatusUnauthorized},
		{"truncated", stamp + "v1=" + digest[:32], http.StatusUnauthorized},
		{"empty", "", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t)
			res := e.post(t, "/webhooks/tracker", commentBody, map[string]string{
				"X-Tracker-Signature": tc.signature,
			})
			if res.Code != tc.want {
				t.Errorf("got %d, want %d", res.Code, tc.want)
			}
		})
	}
}

func TestASignatureOverADifferentBodyIsRefused(t *testing.T) {
	t.Parallel()
	// The one mistake a shape check cannot catch: a signature that is
	// perfectly well formed, made with the right key, over something else.
	e := newEdge(t)
	res := e.post(t, "/webhooks/tracker", []byte(`{"action":"closed"}`), signed([]byte(`{"action":"opened"}`)))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", res.Code)
	}
}

func TestAHeaderTheClientMadeUpCannotBecomeA500(t *testing.T) {
	t.Parallel()
	// Header values arrive as arbitrary bytes. A verifier that assumed a
	// shape would turn an unauthenticated request into a crash rather than
	// a 401 — which is a denial of service anyone can reach.
	e := newEdge(t)
	stamp := "t=" + strconv.FormatInt(pinned.Unix(), 10) + ","
	for _, signature := range []string{
		"\xff\xfe", strings.Repeat("A", 10000), "v1=", "t=,v1=", "%%%", ",,,", stamp + "v1=",
		stamp + "v1=" + strings.Repeat("0", 63), stamp + "v1=" + strings.Repeat("0", 65),
	} {
		res := e.post(t, "/webhooks/tracker", []byte(`{}`), map[string]string{"X-Tracker-Signature": signature})
		if res.Code != http.StatusUnauthorized {
			t.Errorf("signature %q got %d, want 401", signature, res.Code)
		}
	}
}

func TestASignedTimestampBoundsTheReplay(t *testing.T) {
	t.Parallel()
	// Without the window a captured delivery replays forever, correctly
	// signed. A FUTURE stamp is as suspect as an old one: it is what a
	// replay looks like against a node whose clock ran slow.
	body := []byte(trackerComment)
	cases := []struct {
		name string
		at   time.Time
		want int
	}{
		{"now", pinned, http.StatusOK},
		{"four minutes old", pinned.Add(-4 * time.Minute), http.StatusOK},
		{"six minutes old", pinned.Add(-6 * time.Minute), http.StatusUnauthorized},
		{"six minutes in the future", pinned.Add(6 * time.Minute), http.StatusUnauthorized},
		{"a day old", pinned.Add(-24 * time.Hour), http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t, oneTracker(t).option)
			res := e.post(t, "/webhooks/tracker", body, trackerDelivery(body, tc.at, "d-1"))
			if res.Code != tc.want {
				t.Errorf("got %d, want %d", res.Code, tc.want)
			}
		})
	}
}

func TestATimestampThatIsNotANumberIsRefused(t *testing.T) {
	t.Parallel()
	e := newEdge(t, oneTracker(t).option)
	body := []byte(trackerComment)
	headers := trackerDelivery(body, pinned, "d-1")
	// Re-signed with the bad stamp, so the only thing wrong is the stamp.
	headers["X-Tracker-Signature"] = "t=not-a-number,v1=" + hexMAC(trackerSecret, append([]byte("not-a-number."), body...))

	if got := e.post(t, "/webhooks/tracker", body, headers).Code; got != http.StatusUnauthorized {
		t.Errorf("got %d, want 401 — an unparseable stamp bounds nothing", got)
	}
}

// EACH CONNECTION HAS ITS OWN SECRET, or anyone holding one app's could forge
// another's deliveries.
func TestOneConnectionsSecretOpensNoOther(t *testing.T) {
	t.Parallel()
	first, second := oneTracker(t), oneTracker(t)
	e := newEdge(t, func(o *webhooks.Options) {
		first.option(o)
		o.Modules.Definition = func(name string) (*module.Definition, bool) {
			return first.made["tracker"], name == "tracker" || name == "tracker_2"
		}
		o.Modules.Place = func(_ context.Context, connection, agent, place string) (string, bool, error) {
			if connection == "tracker_2" {
				return "another-connections-own-secret", true, nil
			}
			return second.places[agent+"/"+place], true, nil
		}
	})
	if got := e.post(t, "/webhooks/tracker", commentBody, signed(commentBody)).Code; got != http.StatusOK {
		t.Errorf("its own connection's delivery got %d", got)
	}
	if got := e.post(t, "/webhooks/tracker_2", commentBody, signed(commentBody)).Code; got != http.StatusUnauthorized {
		t.Errorf("a delivery signed with the first connection's secret got %d at the second, want 401", got)
	}
}
