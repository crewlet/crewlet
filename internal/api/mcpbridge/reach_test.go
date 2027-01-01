package mcpbridge_test

import (
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// fleetsOwn is the fleet's own address here, which leads wherever a case's client does.
const fleetsOwn = "https://crewlet.example.com"

// fleetsNode is a node's bridge that knows the fleet's own address alone, of the fleet that signs with key.
func fleetsNode(t *testing.T, key string) *mcpbridge.Bridge {
	t.Helper()
	return bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", key),
		FleetURL: fleetsOwn})
}

// servedBy is b's routes, as its node's listener serves them.
func servedBy(b *mcpbridge.Bridge) http.Handler {
	mux := http.NewServeMux()
	mountAll(mux, b)
	return mux
}

// dialled is a client whose every request fct answers, with no server behind it.
type dialled func(*http.Request) (*http.Response, error)

func (fct dialled) RoundTrip(r *http.Request) (*http.Response, error) { return fct(r) }

// A BOX IS SENT TO THE FLEET'S OWN ADDRESS ONCE THIS FLEET'S BRIDGE HAS ANSWERED THERE: until then nothing is
// known to hear its calls, and why is kept for whoever refuses its run. What has answered stays the address and
// is asked no more.
//
// Mutations, each red: send a box there unasked, or after an ask that failed; ask again once it has answered;
// name the URL that failed, whose token admits an ask.
func TestABoxIsSentToTheFleetsOwnAddressOnceItHasAnswered(t *testing.T) {
	t.Parallel()
	node := fleetsNode(t, "fleet-key")
	if node.Reaches(false) != "" || node.Reaches(true) != "" || node.Fleet() != "" ||
		!errors.Is(node.Unanswered(), mcpbridge.ErrNotAsked) {
		t.Errorf("before any ask a box dials %q, and the address is unanswered for %v, want none and not asked",
			node.Reaches(false), node.Unanswered())
	}

	refused := errors.New("connection refused")
	err := node.TryFleet(t.Context(), &http.Client{Transport: dialled(
		func(*http.Request) (*http.Response, error) { return nil, refused })})
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "nothing answers at "+fleetsOwn) ||
		strings.Contains(err.Error(), mcpbridge.PathPrefix) {
		t.Errorf("asking where nobody answers = %v, want that said of the address, and its token not", err)
	}
	if node.Reaches(false) != "" || node.Fleet() != "" || !errors.Is(node.Unanswered(), refused) {
		t.Errorf("after it a box dials %q, and the address is unanswered for %v, want none and why",
			node.Reaches(false), node.Unanswered())
	}

	var asked atomic.Int64
	peer := servedBy(fleetsNode(t, "fleet-key"))
	heard := httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		peer.ServeHTTP(w, r)
	}))
	for range 2 {
		if err := node.TryFleet(t.Context(), heard); err != nil {
			t.Fatalf("asking where a member of this fleet answers = %v", err)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the address was asked %d times, want no more once it has answered", n)
	}
	if node.Reaches(false) != fleetsOwn || node.Reaches(true) != fleetsOwn || node.Fleet() != fleetsOwn ||
		node.Unanswered() != nil {
		t.Errorf("once it has answered a box dials %q, and the address is unanswered for %v, want %s and nothing",
			node.Reaches(false), node.Unanswered(), fleetsOwn)
	}
}

// ONLY THIS FLEET'S BRIDGE IS BELIEVED THERE: the address may be one machine's alone, and on another lead to
// somebody else, whom every box would hand its run's token.
//
// Mutations, each red: take any 200; take an empty proof; follow a redirect, which a harness's POST may not
// survive; derive the proof without the fleet's keys.
func TestOnlyThisFleetsBridgeIsBelievedAtItsAddress(t *testing.T) {
	t.Parallel()
	says := func(status int, body func(token string) string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, mcpbridge.PathPrefix), "/reach")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body(token))
		})
	}
	always := func(body string) func(string) string { return func(string) string { return body } }
	moved := http.NewServeMux()
	moved.HandleFunc(mcpbridge.ReachPattern, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere/"+r.PathValue("token"), http.StatusTemporaryRedirect)
	})
	moved.Handle("/elsewhere/{token}", fleetsNode(t, "fleet-key").ReachHandler())
	for name, tc := range map[string]struct {
		answers http.Handler
		wants   string
	}{
		"another company's engine":            {servedBy(fleetsNode(t, "another-key")), "(status 401) isn't this fleet's"},
		"a page that answers everything":      {says(200, always("<html>welcome</html>")), "(status 200) isn't this fleet's"},
		"an answer with no proof":             {says(200, always("{}")), "(status 200) isn't this fleet's"},
		"an answer with an empty proof":       {says(200, always(`{"proof":""}`)), "(status 200) isn't this fleet's"},
		"one that gives the token back":       {says(200, func(token string) string { return `{"proof":"` + hex.EncodeToString([]byte(token)) + `"}` }), "isn't this fleet's"},
		"a proxy whose engine is away":        {says(502, always("")), "(status 502) isn't this fleet's"},
		"a redirect, if only to this fleet's": {moved, "redirects"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := fleetsNode(t, "fleet-key")
			err := node.TryFleet(t.Context(), httpxtest.InProcess(t, tc.answers))
			if err == nil || !strings.Contains(err.Error(), fleetsOwn) || !strings.Contains(err.Error(), tc.wants) {
				t.Errorf("asked, it was believed or refused for %v, want %q", err, tc.wants)
			}
			if at := node.Reaches(false); at != "" {
				t.Errorf("a box is sent to %s, where somebody else answers", at)
			}
		})
	}
}

// AN ASK THAT FAILS TAKES NOTHING BACK FROM ONE THAT WAS ANSWERED BESIDE IT, as an apply's and the probe's may
// run: the address is known then, and the later word of a slower ask would refuse every launch until the next.
//
// Mutation: keep whichever ask ends last, and the address is lost.
func TestAFailedAskTakesNothingBackFromAnAnsweredOne(t *testing.T) {
	t.Parallel()
	node := fleetsNode(t, "fleet-key")
	underway, end := make(chan struct{}), make(chan struct{})
	slow := &http.Client{Transport: dialled(func(*http.Request) (*http.Response, error) {
		close(underway)
		<-end
		return nil, errors.New("timed out")
	})}
	failed := make(chan error, 1)
	go func() { failed <- node.TryFleet(t.Context(), slow) }()
	<-underway
	if err := node.TryFleet(t.Context(), httpxtest.InProcess(t, servedBy(fleetsNode(t, "fleet-key")))); err != nil {
		t.Fatalf("asking where a member of this fleet answers = %v", err)
	}
	close(end)
	if err := <-failed; err != nil {
		t.Errorf("the slower ask = %v, want it to know that the address has answered", err)
	}
	if at := node.Reaches(false); at != fleetsOwn {
		t.Errorf("a box dials %q after the slower ask failed, want %s", at, fleetsOwn)
	}
}

// WHAT THE VARIABLE NAMES GOES FIRST AND IS NEVER ASKED, since a box may know a name that its host doesn't, as
// its runtime's for the host.
//
// Mutations, each red: ask it; let the fleet's own address go before it once that has answered.
func TestWhatTheVariableNamesIsNeverAsked(t *testing.T) {
	t.Parallel()
	const named = "http://host.containers.internal:8000"
	answers := httpxtest.InProcess(t, servedBy(fleetsNode(t, "fleet-key"))).Transport
	client := &http.Client{Transport: dialled(func(r *http.Request) (*http.Response, error) {
		if at := r.URL.Scheme + "://" + r.URL.Host; at != fleetsOwn {
			t.Errorf("%s was asked, which the variable names", at)
		}
		return answers.RoundTrip(r)
	})}
	options := mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "fleet-key"), BaseURL: named}
	alone := bridgeFor(t, options)
	if err := alone.TryFleet(t.Context(), client); err != nil || alone.Unanswered() != nil || alone.Reaches(false) != named {
		t.Errorf("asking with no address of the fleet's = %v, unanswered for %v, and a box dials %q, want neither, and %s",
			err, alone.Unanswered(), alone.Reaches(false), named)
	}
	options.FleetURL = fleetsOwn
	both := bridgeFor(t, options)
	if err := both.TryFleet(t.Context(), client); err != nil {
		t.Fatalf("asking where a member of this fleet answers = %v", err)
	}
	if both.Reaches(false) != named || both.Fleet() != fleetsOwn {
		t.Errorf("a box dials %q, and the fleet's own is %q, want %s and %s", both.Reaches(false), both.Fleet(), named, fleetsOwn)
	}
}

// THE TOKEN OF AN ASK IS GOOD FOR AN ASK ALONE, AND FOR A MINUTE, and a run's asks nothing: whoever sees either
// on its way, as the log of a proxy, holds no more than it was made for.
//
// Mutations, each red: answer the ask for a run's token; give the ask's an hour.
func TestTheTokenOfAnAskIsGoodForAnAskAlone(t *testing.T) {
	t.Parallel()
	answer := func(routes http.Handler, method, path string) int {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader("{}")))
		return w.Code
	}
	runs := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "fleet-key"),
		BaseURL: fleetsOwn})
	routes := servedBy(runs)
	opened := runs.Open(t.Context(), newFixture(t).session)
	if opened == "" {
		t.Fatal("no endpoint was minted for the run")
	}
	if got := answer(routes, http.MethodGet, strings.TrimPrefix(opened, fleetsOwn)+"/reach"); got != http.StatusUnauthorized {
		t.Errorf("the ask's route answers a run's token %d, want 401", got)
	}

	synctest.Test(t, func(t *testing.T) {
		routes, seen := servedBy(fleetsNode(t, "fleet-key")), make(chan string, 1)
		if err := fleetsNode(t, "fleet-key").TryFleet(t.Context(), httpxtest.InProcess(t,
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen <- r.URL.Path
				routes.ServeHTTP(w, r)
			}))); err != nil {
			t.Fatalf("asking where a member of this fleet answers = %v", err)
		}
		ask := <-seen
		if got := answer(routes, http.MethodGet, ask); got != http.StatusOK {
			t.Errorf("the ask's own route answers its token %d, want 200", got)
		}
		if got := answer(routes, http.MethodPost, ask); got != http.StatusMethodNotAllowed {
			t.Errorf("a POST to it is answered %d, want 405", got)
		}
		for _, route := range []string{"", "/steer/read", "/skill", "/hold", "/memory", "/server/files"} {
			if got := answer(routes, http.MethodPost, strings.TrimSuffix(ask, "/reach")+route); got != http.StatusUnauthorized {
				t.Errorf("a run's route %q takes the token of an ask: %d, want 401", route, got)
			}
		}
		time.Sleep(time.Minute + time.Second)
		if got := answer(routes, http.MethodGet, ask); got != http.StatusUnauthorized {
			t.Errorf("a minute later the ask's route answers its token %d, want 401", got)
		}
	})
}
