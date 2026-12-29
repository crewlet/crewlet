package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeRemovals is a node that takes the removal of node-b, and one had back, and says how far each removal is, with the ENGINE'S OWN
// shapes: what it says of one is an [engine.NodeRemovalView], and a refusal is api.RenderRemovalRefusal's.
type fakeRemovals struct {
	server *httptest.Server
	refuse error
	says   engine.NodeRemovalSaid
	stands []removalStands // each GET /fleet's answer in turn, the last one kept

	mu    sync.Mutex
	asked []string // each request, as it was posted
}

// removalStands is one answer of GET /fleet: the removals there are, or what a node says that can't tell.
type removalStands struct {
	removals []engine.NodeRemovalView
	refuses  httpjson.Code
}

func (f *fakeRemovals) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost {
		f.asked = append(f.asked, r.URL.RequestURI())
		if f.refuse != nil {
			api.RenderRemovalRefusal("node-b", f.refuse).Write(w)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		if strings.HasPrefix(r.URL.Path, "/fleet/readmit/") {
			_ = json.NewEncoder(w).Encode(f.says.Removal)
			return
		}
		_ = json.NewEncoder(w).Encode(f.says)
		return
	}
	now := f.stands[0]
	if len(f.stands) > 1 {
		f.stands = f.stands[1:]
	}
	if now.refuses != "" {
		httpjson.Fail(w, http.StatusServiceUnavailable, now.refuses)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"nodes": []any{}, "removals": slices.Clip(append([]engine.NodeRemovalView{}, now.removals...))})
}

// removing is what is said of node-b's removal at a step, with the copies that others are still to be given and what it waits for.
func removing(step coord.RemovalStep, copies int, waits string) engine.NodeRemovalView {
	return engine.NodeRemovalView{Node: "node-b", Step: step, By: "ada", ByKind: iam.ActorHuman, Copies: copies, Waits: waits,
		At: time.Date(2026, 4, 1, 11, 59, 0, 0, time.Local)}
}

func newFakeRemovals(t *testing.T, stands ...removalStands) *fakeRemovals {
	t.Helper()
	f := &fakeRemovals{stands: stands, says: engine.NodeRemovalSaid{Removal: removing(coord.RemovalMoves, 3, ""), Runs: true, Bytes: 12 << 20,
		Warnings: []string{"Only node-a and node-c are left."}}}
	f.server = httptest.NewServer(asEngine(f))
	t.Cleanup(f.server.Close)
	return f
}

// A REMOVAL IS LOOKED AT BEFORE IT IS MADE: until the node is named twice the engine is only asked what it comes to, that is said, and the
// command fails, since the node is still there. Named twice it is removed, and what was asked beside that goes along.
//
// Mutation: drop dry_run where nothing is confirmed, or end well then; take another node's name for this one's; drop -now or a loss, or
// take one for the other; say of one that is down that it finishes its work.
func TestARemovalIsLookedAtBeforeItIsMade(t *testing.T) {
	t.Parallel()
	node := newFakeRemovals(t)
	conf := bootstrapForURL(t, node.server.URL)
	out, _, err := cli(t, "fleet", "remove", "node-b", conf)
	if err == nil || !strings.Contains(err.Error(), "run this again with -confirm node-b") {
		t.Errorf("a removal that nobody confirmed = %v, want how to confirm it", err)
	}
	const comes = "Before node-b goes, other nodes are given 3 copies of streams that it keeps, 12 MiB in all.\n" +
		"It finishes its work, goes down, and stays down until somebody has it back.\n" +
		"Warning: Only node-a and node-c are left.\n"
	if out != comes {
		t.Errorf("it comes to\n%s\nwant\n%s", out, comes)
	}
	down := newFakeRemovals(t)
	down.says = engine.NodeRemovalSaid{Removal: removing(coord.RemovalMoves, 0, ""), Warnings: []string{}}
	if out, _, err := cli(t, "fleet", "remove", "node-b", bootstrapForURL(t, down.server.URL)); err == nil ||
		out != "node-b is down already, and stays down until somebody has it back.\n" {
		t.Errorf("one that is down comes to %q (%v)", out, err)
	}
	want := []string{"/fleet/remove/node-b?confirm=node-b&dry_run=true"}
	for flags, asks := range map[string]string{"-now": "now=true", "-without-roles": "without_roles=true", "-without-copies": "without_copies=true"} {
		out, _, err = cli(t, "fleet", "remove", "node-b", conf, "-confirm", "node-b", flags)
		if err != nil || !strings.HasPrefix(out, "node-b is being removed: 3 copies go to other nodes first.\n") {
			t.Errorf("a removal with %s = %v, printed %q", flags, err, out)
		}
		want = append(want, "/fleet/remove/node-b?confirm=node-b&"+asks)
	}
	if !slices.Equal(node.asked, want) {
		t.Errorf("it asked\n%q\nwant\n%q", node.asked, want)
	}
	for _, args := range [][]string{{"remove", "node-b", "-confirm", "node-c"}, {"remove", "-confirm", "node-b"}, {"readmit"}} {
		if _, _, err := cli(t, append(append([]string{"fleet"}, args...), "-config", conf)...); err == nil || len(node.asked) != len(want) {
			t.Errorf("fleet %v = %v, and asked %q", args, err, node.asked[len(want):])
		}
	}
}

// EVERY LOSS THAT THE ENGINE KNOWS HAS A FLAG that says what it is.
//
// Mutation: leave one out.
func TestEveryLossOfARemovalHasItsWords(t *testing.T) {
	t.Parallel()
	for _, loss := range coord.RemovalLosses {
		if lossUsage[loss] == "" || strings.Contains(lossFlag(loss), "_") {
			t.Errorf("-%s says %q", lossFlag(loss), lossUsage[loss])
		}
	}
	if len(lossUsage) != len(coord.RemovalLosses) {
		t.Errorf("there are words for %d losses, and %d that the engine knows", len(lossUsage), len(coord.RemovalLosses))
	}
}

// ONE THAT IS UNDER WAY SAYS HOW FAR IT IS, and how to see what it would lose where something gets it past what it waits for. With nothing to
// add there is nothing left to confirm.
//
// Mutation: say that a node which is removed is about to be; ask to confirm a removal that is under way; name no loss, or the other one.
func TestARemovalUnderWaySaysHowFarItIs(t *testing.T) {
	t.Parallel()
	node := newFakeRemovals(t)
	conf := bootstrapForURL(t, node.server.URL)
	node.says = engine.NodeRemovalSaid{Again: true, Removal: removing(coord.RemovalStops, 0, "ceo still works there"), Warnings: []string{}}
	const says = "node-b is being removed: it finishes its work and goes down (waiting: ceo still works there). That was under way already.\n"
	if out, _, err := cli(t, "fleet", "remove", "node-b", conf); err != nil || out != says {
		t.Errorf("a look at one under way = %v, printed %q", err, out)
	}
	for _, more := range []string{"-now", "-without-copies"} {
		if _, _, err := cli(t, "fleet", "remove", "node-b", conf, more); err == nil || !strings.Contains(err.Error(), "-confirm node-b") {
			t.Errorf("one with %s that nobody confirmed = %v, want how to confirm that", more, err)
		}
	}
	node.says.Removal = removing(coord.RemovalMoves, 0, "node-b is down")
	node.says.Removal.Unless = coord.LosesCopies
	const stuck = "node-b is being removed (waiting: node-b is down). That was under way already. To see what going without that would lose, " +
		"run `crewlet fleet remove node-b -without-copies`.\n"
	if out, _, err := cli(t, "fleet", "remove", "node-b", conf); err != nil || out != stuck {
		t.Errorf("a look at one that waits for something it could go without = %v, printed %q", err, out)
	}
	node.says.Removal = removing(coord.RemovalOut, 0, "")
	if out, _, err := cli(t, "fleet", "remove", "node-b", conf, "-confirm", "node-b", "-wait"); err != nil || out != "node-b is removed already.\n" {
		t.Errorf("one that is removed = %v, printed %q", err, out)
	}
	out, _, err := cli(t, "fleet", "readmit", "node-b", conf)
	if err != nil || node.asked[len(node.asked)-1] != "/fleet/readmit/node-b?confirm=node-b" {
		t.Errorf("one had back = %v, printed %q, and asked %q", err, out, node.asked)
	}
}

// A REFUSAL SAYS WHAT SPEAKS AGAINST IT AND WHAT TO DO, in the node's words, and an answer that never came says that it isn't known.
//
// Mutation: take the refusal for an answer that never came, or that for a refusal.
func TestARefusedRemovalSaysWhatToDo(t *testing.T) {
	t.Parallel()
	node := newFakeRemovals(t)
	conf := bootstrapForURL(t, node.server.URL)
	node.refuse = &engine.RemovalRefused{Node: "node-b", Whys: []string{"No other node keeps the company's data."}}
	_, stderr, err := cli(t, "fleet", "remove", "node-b", conf, "-confirm", "node-b")
	if refused, _ := errors.AsType[*nodeRefusal](err); refused == nil || refused.Code != string(httpjson.CodeNodeNeeded) ||
		!strings.Contains(err.Error(), "No other node keeps the company's data.") || strings.Contains(stderr, "unknown") {
		t.Errorf("a removal that is refused = %v\n%s", err, stderr)
	}
	if strings.Contains(err.Error(), "run this again with") {
		t.Errorf("one that nothing gets past = %v", err)
	}
	node.refuse = &engine.RemovalRefused{Node: "node-b", Whys: []string{"No other node has the role."}, Unless: coord.LosesRoles}
	if _, _, err := cli(t, "fleet", "remove", "node-b", conf); err == nil || !strings.HasSuffix(err.Error(), "run this again with -without-roles") {
		t.Errorf("one that goes without that = %v, want the flag that says so", err)
	}
	node.server.CloseClientConnections()
	node.server.Close()
	for _, args := range [][]string{{"remove", "node-b", conf, "-confirm", "node-b"}, {"readmit", "node-b", conf}} {
		if _, stderr, err := cli(t, append([]string{"fleet"}, args...)...); err == nil || !strings.Contains(stderr, "unknown") {
			t.Errorf("fleet %v, which nobody answered = %v, and says %q", args, err, stderr)
		}
	}
}

// -wait FOLLOWS A REMOVAL UNTIL THE NODE IS OUT, AND ONE HAD BACK UNTIL IT COUNTS AGAIN, saying each thing once and past a node that
// doesn't answer for a moment. It ends where somebody undid it meanwhile, and where the node that is asked goes down itself.
//
// Mutation: end at the first silence; take a removal that is off the record for one that is done; read on where the node asked is down.
func TestWaitingFollowsARemoval(t *testing.T) {
	t.Parallel()
	is := func(step coord.RemovalStep, copies int, waits string) removalStands {
		return removalStands{removals: []engine.NodeRemovalView{{Node: "node-a", Step: coord.RemovalOut}, removing(step, copies, waits)}}
	}
	moves, stops, leaves, out, returns := coord.RemovalMoves, coord.RemovalStops, coord.RemovalLeaves, coord.RemovalOut, coord.RemovalReturns
	away, gone, down := removalStands{refuses: httpjson.CodeUnavailable}, removalStands{}, removalStands{refuses: httpjson.CodeEngineStopped}
	for name, tc := range map[string]struct {
		back   bool
		stands []removalStands
		says   []string
		fails  string
	}{
		"a removal": {stands: []removalStands{is(moves, 3, ""), is(moves, 1, ""), is(moves, 1, "tasks can't be read"), is(stops, 0, ""), away, away,
			is(leaves, 0, ""), is(out, 0, "")}, says: []string{"node-b is being removed: 1 copy goes to other nodes first.",
			"node-b is being removed: 1 copy goes to other nodes first (waiting: tasks can't be read).",
			"node-b is being removed: it finishes its work and goes down.", "BASE has no word of node-b now. It is asked again until it does.",
			"node-b is being removed: the others are told to count it no more.", "node-b is removed."}},
		"one that comes back": {back: true, stands: []removalStands{is(returns, 0, ""), gone}, says: []string{
			"node-b may start again, and counts again once it has caught up with the others.", "node-b counts again."}},
		"one that somebody has had back":        {stands: []removalStands{is(returns, 0, "")}, fails: "somebody has had node-b back"},
		"one that somebody has had back and in": {stands: []removalStands{gone}, fails: "somebody has had node-b back"},
		"one that comes back and is removed":    {back: true, stands: []removalStands{is(moves, 2, "")}, fails: "somebody has removed node-b once more"},
		"one that goes with the node that is asked": {stands: []removalStands{is(stops, 0, ""), down},
			says: []string{"node-b is being removed: it finishes its work and goes down."}, fails: "BASE says that it is down now"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := newFakeRemovals(t, tc.stands...)
			client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{"-api", node.server.URL}, "test", t.Output(), nil)
			if err != nil {
				t.Fatal(err)
			}
			// One that would ask on for good is cut short, and fails the case.
			ctx, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
			defer cancel()
			var out strings.Builder
			err = followRemoval(ctx, client, nodeRemovalView{Node: "node-b", Step: moves, Copies: 3}, tc.back, time.Millisecond, &out)
			said := strings.ReplaceAll(out.String(), node.server.URL, "BASE")
			var fails string
			if err != nil {
				fails = strings.ReplaceAll(err.Error(), node.server.URL, "BASE")
			}
			if (fails != "") != (tc.fails != "") || !strings.Contains(fails, tc.fails) {
				t.Errorf("it ended with %q, want %q", fails, tc.fails)
			}
			// What a node says that can't tell stands under it.
			var lines []string
			for line := range strings.Lines(said) {
				if !strings.HasPrefix(line, "  ") {
					lines = append(lines, strings.TrimSuffix(line, "\n"))
				}
			}
			if !slices.Equal(lines, tc.says) {
				t.Errorf("it said\n%q\nwant\n%q", lines, tc.says)
			}
		})
	}
}

// IT WAITS FOR A LARGE COPY AS LONG AS THAT TAKES, and for a removal whose turn comes later, and gives up on one that waits for somebody
// where the fleet's alarm goes off.
//
// Mutation: give up on each, or on none.
func TestWaitingForARemovalGivesUpWithTheFleetsAlarm(t *testing.T) {
	t.Parallel()
	behind := removing(coord.RemovalMoves, 3, "")
	behind.Behind = "node-c"
	for waits, tc := range map[string]struct {
		stands engine.NodeRemovalView
		ends   bool
	}{"nobody": {stands: removing(coord.RemovalMoves, 3, "")}, "its turn": {stands: behind}, "somebody": {stands: removing(coord.RemovalMoves, 3, "node-c is down"),
		ends: true}} {
		synctest.Test(t, func(t *testing.T) {
			ends, stands := tc.ends, &fakeRemovals{stands: []removalStands{{removals: []engine.NodeRemovalView{tc.stands}}}}
			client := &nodeClient{base: "http://node-a", http: &http.Client{Transport: inProcess{asEngine(stands)}}}
			ctx, cancel := context.WithTimeout(t.Context(), 4*statelog.NodeRemovalGrace)
			defer cancel()
			began := time.Now()
			err := followRemoval(ctx, client, nodeRemovalView{Node: "node-b", Step: coord.RemovalMoves}, false, followEvery, t.Output())
			took := time.Since(began)
			if gaveUp := err != nil && strings.Contains(err.Error(), "come no further"); gaveUp != ends ||
				ends && (took < statelog.NodeRemovalGrace || took > statelog.NodeRemovalGrace+time.Minute) {
				t.Errorf("waiting for %q ended after %s with %v", waits, took, err)
			}
		})
	}
}

// THE REMOVALS THERE ARE, a sentence for each, and for a script what the node says word for word.
//
// Mutation: leave out what one waits for, or who asked for it.
func TestTheRemovalsAreListed(t *testing.T) {
	t.Parallel()
	node := newFakeRemovals(t, removalStands{})
	conf := bootstrapForURL(t, node.server.URL)
	if out, _, err := cli(t, "fleet", "removals", conf); err != nil || out != "No node was removed.\n" {
		t.Errorf("without one = %v, printed %q", err, out)
	}
	node.stands = []removalStands{{removals: []engine.NodeRemovalView{removing(coord.RemovalMoves, 2, "node-c is down")}}}
	out, _, err := cli(t, "fleet", "removals", conf)
	if want := "node-b is being removed: 2 copies go to other nodes first (waiting: node-c is down). ada asked for that on 2026-04-01 at " +
		"11:59.\n"; err != nil || out != want {
		t.Errorf("one = %v, printed\n%q\nwant\n%q", err, out, want)
	}
	var says []engine.NodeRemovalView
	if out, _, err = cli(t, "fleet", "removals", conf, "-json"); err != nil || json.Unmarshal([]byte(out), &says) != nil || len(says) != 1 ||
		says[0].Waits != "node-c is down" {
		t.Errorf("for a script = %v, printed %q", err, out)
	}
	behind := removing(coord.RemovalMoves, 0, "")
	behind.Behind = "node-c"
	node.stands = []removalStands{{removals: []engine.NodeRemovalView{behind}}}
	if out, _, err = cli(t, "fleet", "removals", conf); err != nil || !strings.HasPrefix(out, "node-b is being removed (the removal of node-c comes first). ") {
		t.Errorf("one whose turn comes later = %v, printed %q", err, out)
	}
}
