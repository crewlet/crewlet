package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/opkey"
)

// insistPause is how long a case leaves a node that said "try again in a
// moment" before it does: a second is what the engine's own answers ask for at
// the least, and a case has [waitBudget] for it.
const insistPause = time.Second

// insist has ask make its request until the node answers it, for as long as
// [waitBudget], and leaves ask's last answer with the caller to judge. ask
// reports whether it was told to try again ([tryAgain]).
//
// FOR A STEP A CASE NEEDS DONE: a read of the coordination store that a busy
// runner answered late is a 503 the engine means to be asked again after, and
// says nothing of what the case is about. One request is ONE operation however
// often it is made: whoever calls this repeats its key. A case whose subject is
// the refusal asks once.
func insist(ctx context.Context, ask func() (again bool)) {
	ctx, cancel := context.WithTimeout(ctx, waitBudget)
	defer cancel()
	for ask() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(insistPause): //fixedwait:liveness
		}
	}
}

// tryAgain reports whether an answer is the one that asks to be asked again:
// 503 under [httpjson.CodeUnavailable]. A 503 of another code names a state that
// no second request ends.
func tryAgain(status int, body map[string]any) bool {
	return status == http.StatusServiceUnavailable &&
		body["error"] == string(httpjson.CodeUnavailable)
}

// newOpKey is an operation key of this suite's own, a UUIDv7 as the dashboard
// mints one: the key carries the instant its operation began, which is what a
// node judges a retry by.
func newOpKey() string { return uuid.Must(uuid.NewV7()).String() }

// busyNode stands in for a node that answers the first tries requests of each
// route "try again in a moment" and the next ones served, under status where it
// names one, keeping what it was asked.
type busyNode struct {
	tries  int
	refuse httpjson.Code
	served map[string]string
	status map[string]int

	mu    sync.Mutex
	asked map[string][]string // the keys each route was asked under, in order
}

func (b *busyNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	b.mu.Lock()
	b.asked[r.URL.Path] = append(b.asked[r.URL.Path], r.Header.Get(opkey.Header))
	busy := len(b.asked[r.URL.Path]) <= b.tries
	b.mu.Unlock()
	if busy {
		httpjson.Unavailable(w, b.refuse, 1)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if status := b.status[r.URL.Path]; status != 0 {
		w.WriteHeader(status)
	}
	_, _ = io.WriteString(w, b.served[r.URL.Path])
}

func (b *busyNode) keys(path string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.asked[path])
}

// startBusy is such a node as the cases address one: a server and no engine.
func startBusy(t *testing.T, b *busyNode) *node {
	t.Helper()
	b.asked = map[string][]string{}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	return &node{id: "busy", server: srv}
}

// TestAStepACaseNeedsIsAskedForUntilItIsAnswered: a node that says "try again
// in a moment" once to each step a case takes on its way, and serves the second
// request, fails no case, and has been asked for ONE operation: every write
// that carries a key carries the same one again.
//
// Mutation: ask once; or mint a key for each try.
func TestAStepACaseNeedsIsAskedForUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	const tool, invitation = "post_message", "an-invitation"
	who := jane
	stand := &busyNode{tries: 1, refuse: httpjson.CodeUnavailable, served: map[string]string{
		"/operator/act/" + tool:            `{"outcome":"applied","receipt":{"said":true}}`,
		"/iam/invitations":                 `{"url":"` + deploymentURL + `/dashboard#/invite/` + invitation + `.a-secret"}`,
		auth.AuthInvitePrefix + invitation: `{"status":"signed_in"}`,
		auth.PathAuthLogin:                 signInAnswer(who),
	}, status: map[string]int{"/iam/invitations": http.StatusCreated}}
	n := startBusy(t, stand)
	tab := newBrowser(t)

	if answer := tab.acted(n, tool, nil); string(answer.Receipt) != `{"said":true}` {
		t.Errorf("the act's receipt is %s, want the second answer's", answer.Receipt)
	}
	id, secret := invite(t, n, who)
	if id != invitation || secret != "a-secret" {
		t.Errorf("the invitation is %q with %q, want the second answer's", id, secret)
	}
	if err := redeem(n, tab, who, id, secret); err != nil {
		t.Error(err)
	}
	passwordSignIn(t, n, tab, who)

	for path := range stand.served {
		keys := stand.keys(path)
		if len(keys) != 2 || keys[0] != keys[1] {
			t.Errorf("%s was asked under the keys %q, want twice under one", path, keys)
		}
		// A REDEMPTION IS THE INVITATION'S OWN OPERATION and a sign-in none:
		// neither route reads a key.
		if keyed := !strings.HasPrefix(path, auth.PathAuthPrefix); keyed != (keys[0] != "") {
			t.Errorf("%s was asked under the key %q, want one: %t", path, keys[0], keyed)
		}
	}
}

// signInAnswer is a node's answer to who's sign-in.
func signInAnswer(who person) string {
	return `{"status":"signed_in","login":"` + who.login + `","seat":"` + who.seat + `"}`
}

// TestASpentLinkIsTheSignInsToJudgeOnlyAfterATry: a redemption that landed and
// was answered "try again" finds its link spent the next time, and the person
// signs in all the same. A link spent at the first try was spent by somebody
// else, and ends the case.
//
// Mutation: end the case on every spent link; or on none.
func TestASpentLinkIsTheSignInsToJudgeOnlyAfterATry(t *testing.T) {
	t.Parallel()
	const invitation = "an-invitation"
	path := auth.AuthInvitePrefix + invitation
	spent := func(tries int) *node {
		return startBusy(t, &busyNode{tries: tries, refuse: httpjson.CodeUnavailable,
			served: map[string]string{path: `{"error":"invite_spent"}`, auth.PathAuthLogin: signInAnswer(jane)},
			status: map[string]int{path: http.StatusGone}})
	}
	tab := newBrowser(t)
	n := spent(1)
	if err := redeem(n, tab, jane, invitation, "a-secret"); err != nil {
		t.Errorf("spent after a try: %v, want it left to the sign-in", err)
	}
	passwordSignIn(t, n, tab, jane)
	if err := redeem(spent(0), tab, jane, invitation, "a-secret"); err == nil {
		t.Error("spent at the first try: no error, want the case ended")
	}
}

// TestARefusalIsTakenTheFirstTime: a 503 that names a state ends the asking, as
// every other answer does, and so does any answer to a case that asked for the
// refusal itself.
//
// Mutation: ask again after every 503, or from [browser.act].
func TestARefusalIsTakenTheFirstTime(t *testing.T) {
	t.Parallel()
	const tool = "post_message"
	for _, tc := range []struct {
		name string
		code httpjson.Code
		ask  func(tab *browser, n *node) int
	}{
		{"a node with no company, a token's write", httpjson.CodeNoActiveRevision,
			func(_ *browser, n *node) int {
				status, _ := tierA(t, n, http.MethodPost, "/iam/invitations", nil)
				return status
			}},
		{"a node with no company, a person's act", httpjson.CodeNoActiveRevision,
			func(tab *browser, n *node) int { return tab.insistedAct(n, tool, nil).Status }},
		{"a token's read, which its case polls", httpjson.CodeUnavailable,
			func(_ *browser, n *node) int {
				status, _ := tierA(t, n, http.MethodGet, "/iam/people", nil)
				return status
			}},
		{"an act whose refusal is looked at", httpjson.CodeUnavailable,
			func(tab *browser, n *node) int { return tab.act(n, tool, nil).Status }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand := &busyNode{tries: 1, refuse: tc.code}
			n := startBusy(t, stand)
			if status := tc.ask(newBrowser(t), n); status != http.StatusServiceUnavailable {
				t.Errorf("answered %d, want the first answer, 503", status)
			}
		})
	}
}

// TestANodeThatNeverAnswersEndsItsCaseInTime: asked for as long as
// [waitBudget] and no longer, and what fails the case then is the last answer,
// in its own words.
//
// Mutation: ask once, or past the budget.
func TestANodeThatNeverAnswersEndsItsCaseInTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began, asked := time.Now(), 0
		var last actCapture
		insist(t.Context(), func() bool {
			asked++
			raw, err := json.Marshal(map[string]any{"error": httpjson.CodeUnavailable, "try": asked})
			if err != nil {
				t.Fatal(err)
			}
			last = actCapture{Tool: "post_message", Status: http.StatusServiceUnavailable, Body: string(raw)}
			return last.busy()
		})
		if took := time.Since(began); took != waitBudget {
			t.Errorf("gave up after %s, want %s", took, waitBudget)
		}
		if asked < 2 {
			t.Errorf("asked %d time(s), want it asked again", asked)
		}
		_, err := readAnswer(last)
		if err == nil || !strings.Contains(err.Error(), last.Body) {
			t.Errorf("the case fails with %v, want the last answer: %s", err, last.Body)
		}
	})
}
