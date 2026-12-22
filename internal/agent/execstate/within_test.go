package execstate_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/plainjson"
)

// budget is a parked state's share of its run's row, as the engine passes it.
const budget = 2 << 20

// worst is a parked state whose own context carries what no park condenses at
// its worst: how its conversation's earlier turns ended (Frozen.Endings) at the
// bound its renderer holds the block to as the state encodes it
// (prompts.EndingsMaxBytes), in the byte that escapes the most — six bytes a
// `<` — which every park of a conversation's turn carries whole.
func worst() execstate.State {
	state := parked()
	room := prompts.EndingsMaxBytes - len(`""`)
	state.Context.Endings = strings.Repeat("<", room/6) + strings.Repeat("a", room%6)
	return state
}

// endingsKept reports whether got carries want's endings byte for byte, and
// that they weigh what their bound allows: a park never condenses the block a
// resumed turn's every brief tells, however far it condenses the rounds.
func endingsKept(t *testing.T, got, want execstate.State) {
	t.Helper()
	encoded, err := json.Marshal(got.Context.Endings)
	if err != nil {
		t.Fatal(err)
	}
	if got.Context.Endings != want.Context.Endings || len(encoded) != prompts.EndingsMaxBytes {
		t.Errorf("the state came back with %d bytes of endings as it encodes them, want the %d it parked with, "+
			"whole", len(encoded), prompts.EndingsMaxBytes)
	}
}

// rounds is a turn's closed rounds at their heaviest a row keeps them: n
// rounds of two hundred calls, each call's arguments a body the row kept
// whole beside the identifiers that say where it went, every other call a
// failure with its error, every call with its identity — and no successful
// call with its output, which the turn closes a round without
// (internal/agent/turn).
func rounds(n int) []ledger.Iteration {
	out := make([]ledger.Iteration, n)
	for i := range out {
		calls := make([]ledger.Call, 200)
		for j := range calls {
			calls[j] = ledger.Call{Name: "post_message",
				Args:   map[string]any{"channel": fmt.Sprintf("C%03d", j), "text": strings.Repeat("<p>", 2600)},
				Failed: j%2 == 1, Digest: fmt.Sprintf("%064x", i*1000+j)}
			if calls[j].Failed {
				calls[j].Result = strings.Repeat("no ", 1300)
			}
		}
		out[i] = ledger.Iteration{Iteration: i + 1, Intent: fmt.Sprintf("round %d", i+1), Calls: calls,
			Text:   strings.Repeat("the draft. ", 3000),
			Elided: []ledger.Elided{{Name: "read_file", Digest: "ab", Calls: 40}}}
	}
	return out
}

// A STATE PAST ITS SHARE GIVES UP ITS CLOSED ROUNDS' PAYLOADS, AND NOTHING ELSE.
// Three closed rounds of two hundred heavy calls weigh several times a state's
// share; condensed, the state fits, and every call keeps its name, identity and
// outcome, every round its intent and the calls its record dropped, and the
// turn its task and endings, while an argument body and a failed call's error
// are left out with the marker that says so beside the identifiers that stay.
//
// Mutation: condense a call's identity or its round's tally away, and a later
// call log under-counts; skip the arguments' tier, and calls are folded away
// for want of it; cut the endings to make room, and a resumed turn is told its
// conversation's earlier turns short.
func TestAStatePastItsShareGivesUpItsClosedRoundsPayloads(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = rounds(3)
	raw, _ := execstate.Encode(state)
	if len(raw) <= budget {
		t.Fatalf("the case's state weighs %d, within its share: it needs one past it", len(raw))
	}
	blob, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil {
		t.Fatalf("EncodeWithin: %v", err)
	}
	if len(blob) > budget || !condensed.Any() {
		t.Fatalf("condensed to %d bytes (%+v), want within %d", len(blob), condensed, budget)
	}
	got, ok, err := execstate.Decode(blob)
	if err != nil || !ok {
		t.Fatalf("the condensed state does not read back: %v", err)
	}
	if got.Task != state.Task || len(got.Iterations) != 3 {
		t.Fatalf("the condensed state lost the turn's own context: task %q, %d rounds", got.Task, len(got.Iterations))
	}
	endingsKept(t, got, state)
	for i, round := range got.Iterations {
		want := state.Iterations[i]
		if round.Intent != want.Intent || len(round.Calls) != len(want.Calls) || len(round.Elided) != 1 ||
			round.Elided[0] != want.Elided[0] {
			t.Fatalf("round %d lost its account: %+v", i+1, round.Elided)
		}
		for j, call := range round.Calls {
			w := want.Calls[j]
			if call.Name != w.Name || call.Digest != w.Digest || call.Failed != w.Failed {
				t.Fatalf("round %d call %d lost what it was: %+v", i+1, j, call)
			}
			if call.Failed && !strings.Contains(call.Result, "not kept on the turn's record") {
				t.Errorf("round %d call %d keeps its error %d bytes long, want its opening and the marker", i+1, j,
					len(call.Result))
			}
			text, _ := call.Args["text"].(string)
			if call.Args["channel"] != w.Args["channel"] || !strings.Contains(text, "not kept on the turn's record") {
				t.Fatalf("round %d call %d keeps arguments %v, want its channel beside a left-out body",
					i+1, j, call.Args)
			}
		}
	}
	// THE CALLER'S STATE IS UNTOUCHED: the park condenses a copy.
	if call := state.Iterations[0].Calls[1]; len(call.Result) != 3900 || call.Args["text"] == nil {
		t.Error("condensing changed the state it was handed")
	}
}

// A STATE WITHIN ITS SHARE IS ENCODED AS IT IS, byte for byte what Encode
// writes, and says it gave up nothing.
//
// Mutation: condense the closed rounds whatever the size, and a state that
// fits loses what its rounds carried.
func TestAStateWithinItsShareIsEncodedAsItIs(t *testing.T) {
	t.Parallel()
	state := worst()
	want, err := execstate.Encode(state)
	if err != nil {
		t.Fatal(err)
	}
	got, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil || condensed.Any() || !bytes.Equal(got, want) {
		t.Errorf("EncodeWithin = %d bytes (%+v, %v), want Encode's %d", len(got), condensed, err, len(want))
	}
}

// A STATE WHOSE OWN CONTEXT IS PAST ITS SHARE IS REFUSED, never condensed into a
// different turn: a task of three MiB is what the turn was asked, which no
// resume can do without and no row can carry — beside endings at their bound,
// which no park condenses either.
//
// Mutation: cut the task to fit, and a resumed turn re-enters with an ask
// nobody made.
func TestAStateWhoseOwnContextIsPastItsShareIsRefused(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Task = strings.Repeat("a", 3<<20)
	_, _, err := execstate.EncodeWithin(state, budget)
	tooLarge, ok := errors.AsType[*execstate.TooLargeError](err)
	if !errors.Is(err, execstate.ErrTooLarge) || !ok || tooLarge.Context <= tooLarge.Budget ||
		!strings.Contains(err.Error(), "own context") {
		t.Errorf("EncodeWithin = %v, want ErrTooLarge naming the turn's own context and its weight", err)
	}
}

// postRounds is n closed rounds of two hundred calls each already as small as
// a call gets — a channel, an identity, a failure's one-word error — so nothing
// but folding the calls themselves makes the rounds any smaller.
func postRounds(n int) []ledger.Iteration {
	out := make([]ledger.Iteration, n)
	for i := range out {
		calls := make([]ledger.Call, 200)
		for j := range calls {
			calls[j] = ledger.Call{Name: "post_message", Args: map[string]any{"channel": fmt.Sprintf("C%03d", j)},
				Digest: fmt.Sprintf("%064x", i*1000+j)}
			if j%2 == 1 {
				calls[j].Failed, calls[j].Result = true, "no"
			}
		}
		out[i] = ledger.Iteration{Iteration: i + 1, Intent: fmt.Sprintf("round %d", i+1), Calls: calls}
	}
	return out
}

// A STATE WHOSE CLOSED ROUNDS' CALLS OUTGROW ITS SHARE FOLDS THEM INTO THEIR
// TALLIES. Many rounds of two hundred calls pass a state's share once every
// payload is gone: so each round's calls are folded into its tally of unlisted
// calls, by identity while that fits (a resumed call log still seeds each
// exactly) and by tool past that, every call and failure counted, rather than
// the park refused. An outcome nobody knows is counted apart from failures
// (ledger.Elided.Unfinished): counted as failures alone, a call still in flight
// at collection would tell the next round it did nothing.
//
// Mutation: refuse the state once tallies are folded, drop a call or failure
// rather than tally it, or fold an unknown outcome as a failure alone, and a
// long turn cannot park, a log under-counts, or a round reads as doing nothing.
func TestAStateWhoseClosedRoundsCallsOutgrowItsShareFoldsThemIntoTheirTallies(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rounds int
		exact  bool
	}{
		"by identity, where that fits": {rounds: 80, exact: true},
		"by tool, past that":           {rounds: 100},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := worst()
			state.Iterations = postRounds(tc.rounds)
			for i := range state.Iterations {
				calls := state.Iterations[i].Calls
				calls[199].Digest = calls[197].Digest
				for _, j := range []int{0, 199} {
					calls[j].Args, calls[j].Result, calls[j].Failed, calls[j].Unfinished = nil,
						"its outcome is unknown", true, true
				}
			}
			if raw, _ := execstate.Encode(state); len(raw) <= budget {
				t.Fatalf("the case's state weighs %d, within its share: it needs one past it", len(raw))
			}
			blob, condensed, err := execstate.EncodeWithin(state, budget)
			if err != nil || len(blob) > budget || condensed.Calls != tc.rounds {
				t.Fatalf("EncodeWithin = %d bytes, %+v, %v; want it within %d, every round's calls folded",
					len(blob), condensed, err, budget)
			}
			got, _, err := execstate.Decode(blob)
			if err != nil {
				t.Fatal(err)
			}
			endingsKept(t, got, state)
			for _, round := range got.Iterations {
				calls, failed, unfinished, entries := 0, 0, 0, 0
				for _, e := range round.Elided {
					if e.Name != "post_message" || (e.Digest != "") != tc.exact {
						t.Fatalf("round %d keeps %+v, want every call under its tool, its digest kept %v",
							round.Iteration, e, tc.exact)
					}
					calls, failed, unfinished = calls+e.Calls, failed+e.Failed, unfinished+e.Unfinished
					entries++
				}
				if len(round.Calls) != 0 || calls != 200 || failed != 101 || unfinished != 2 {
					t.Errorf("round %d lists %d calls and tallies %d (%d failed, %d of unknown outcome), want "+
						"all 200 (101, 2) tallied", round.Iteration, len(round.Calls), calls, failed, unfinished)
				}
				if want := map[bool]int{true: 199, false: 1}[tc.exact]; entries != want {
					t.Errorf("round %d tallies its calls in %d entries, want %d", round.Iteration, entries, want)
				}
			}
			// THE CALLER'S STATE IS UNTOUCHED: the park condenses a copy.
			if len(state.Iterations[0].Calls) != 200 || len(state.Iterations[0].Elided) != 0 {
				t.Error("condensing changed the state it was handed")
			}
		})
	}
}

// A STATE WHOSE CLOSED ROUNDS' REVIEWS OUTGROW ITS SHARE CUTS THEM TO THEIR
// OPENING. A reviewer's prose is a round's last word, and a turn of many rounds
// sent back with long corrections carries more of it than the state has room
// for once every call is tallied: each piece keeps its opening, said to be cut,
// rather than the park being refused.
//
// Mutation: refuse the state once its calls are folded, and a turn sent back
// often with long corrections can no longer park.
func TestAStateWhoseClosedRoundsReviewsOutgrowItsShareCutsThemToTheirOpening(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = nil
	for i := range 100 {
		state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1,
			CompletedWork: strings.Repeat("landed. ", 4000), ReviewNotes: strings.Repeat("fix it. ", 4000)})
	}
	blob, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil || len(blob) > budget || condensed.Reviews != 100 {
		t.Fatalf("EncodeWithin = %d bytes, %+v, %v; want it within %d, every round's review cut",
			len(blob), condensed, err, budget)
	}
	got, _, err := execstate.Decode(blob)
	if err != nil {
		t.Fatal(err)
	}
	endingsKept(t, got, state)
	for _, round := range got.Iterations {
		if !strings.HasPrefix(round.ReviewNotes, "fix it. ") || !strings.Contains(round.ReviewNotes, "not kept") ||
			!strings.HasPrefix(round.CompletedWork, "landed. ") || len(round.ReviewNotes) > 5<<10 {
			t.Fatalf("round %d keeps a review of %d bytes, want its opening with the cut said",
				round.Iteration, len(round.ReviewNotes))
		}
	}
}

// A STATE WHOSE CLOSED ROUNDS' INTENTS OUTGROW ITS SHARE CUTS THEM TO THEIR
// OPENING. A round's intent is its submission's summary, tens of KiB at the
// most, and a turn's rounds have no ceiling: three hundred rounds of long
// summaries are past the share with nothing else in them to give up. Each
// intent keeps its opening, said to be cut — what the round was about, which
// the prior-work ledger prints as its "Set out to:" — rather than the park
// being refused for a turn whose own context fits.
//
// Mutation: refuse the state with its intents whole, and a turn of many rounds
// with long summaries can no longer park; cut the turn's endings instead, and
// a resumed turn is told its conversation's earlier turns short.
func TestAStateWhoseClosedRoundsIntentsOutgrowItsShareCutsThemToTheirOpening(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = nil
	for i := range 300 {
		state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1,
			Intent: strings.Repeat("set out to do it all. ", 400)})
	}
	if raw, _ := execstate.Encode(state); len(raw) <= budget {
		t.Fatalf("the case's state weighs %d, within its share: it needs one past it", len(raw))
	}
	blob, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil || len(blob) > budget || condensed.Intents != 300 {
		t.Fatalf("EncodeWithin = %d bytes, %+v, %v; want it within %d, every round's intent cut",
			len(blob), condensed, err, budget)
	}
	got, _, err := execstate.Decode(blob)
	if err != nil {
		t.Fatal(err)
	}
	endingsKept(t, got, state)
	for _, round := range got.Iterations {
		if !strings.HasPrefix(round.Intent, "set out to do it all. ") ||
			!strings.Contains(round.Intent, "not kept") || len(round.Intent) > 5<<10 {
			t.Fatalf("round %d keeps an intent of %d bytes, want its opening with the cut said",
				round.Iteration, len(round.Intent))
		}
	}
}

// longRounds is n closed rounds of a turn that ran long, each as small as its
// calls get and its prose still past every tier's opening — what it set out to
// do, produced and was told — so once the tiers have cut that prose, every round
// still weighs some kilobytes and enough of them are past any share. Each read
// a file and failed a post; round 3 also posted its reply; each round's
// artifact hashes as its own.
func longRounds(n int) []ledger.Iteration {
	out := make([]ledger.Iteration, n)
	for i := range out {
		round := i + 1
		calls := []ledger.Call{{Name: "read_file", Digest: fmt.Sprintf("r%d", round)},
			{Name: "post_message", Failed: true, Result: "no", Digest: fmt.Sprintf("p%d", round)}}
		if round == 3 {
			calls = append(calls, ledger.Call{Name: "post_reply", Digest: "the reply"})
		}
		out[i] = ledger.Iteration{Iteration: round, Calls: calls, ArtifactHash: fmt.Sprintf("h%d", round),
			Intent: strings.Repeat("set out to do it all. ", 400), Text: strings.Repeat("the draft. ", 2000),
			CompletedWork: strings.Repeat("landed. ", 1000), ReviewNotes: strings.Repeat("fix it. ", 1000)}
	}
	return out
}

// tallyOf is how many calls, failures and unknown outcomes a tally counts under
// name, and whether any entry of it names no tool or keeps a digest.
func tallyOf(tally []ledger.Elided, name string) (calls, failed, unfinished int, folded bool) {
	for _, e := range tally {
		folded = folded || e.Name == "" || e.Digest != ""
		if e.Name == name {
			calls, failed, unfinished = calls+e.Calls, failed+e.Failed, unfinished+e.Unfinished
		}
	}
	return calls, failed, unfinished, folded
}

// A STATE WHOSE CLOSED ROUNDS OUTGROW ITS SHARE DROPS WHOLE ROUNDS FROM THE
// MIDDLE. Four hundred rounds pass the share however far payloads are
// condensed. So the park keeps the first round and as many of the newest as
// fit, and folds those between into one span (ledger.Iteration.Through), as
// few as fit, keeping their calls by tool (so a dropped round's reply is still
// the turn's) and the last one's artifact hash, nothing of their prose. It is
// never refused for rounds it can drop.
//
// Mutation: refuse the state past its prose, fold the whole middle whatever
// fits, fold a tool's name away, or keep the first round's hash on the span,
// and a long turn cannot park, the newest rounds go, the reply is no delivery,
// or the stall guard compares against a round before the span.
func TestAStateWhoseClosedRoundsOutgrowItsShareDropsWholeRoundsFromTheMiddle(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = longRounds(400)
	got, condensed := condensedWithin(t, state)
	if condensed.Intents == 0 || condensed.Texts == 0 || condensed.Reviews == 0 || condensed.Calls == 0 {
		t.Errorf("the park condensed %+v, want every round's payloads cut before a round is dropped", condensed)
	}
	if len(got.Iterations) < 4 {
		t.Fatalf("the park kept %d entries, want the first round, a span and several of the newest",
			len(got.Iterations))
	}
	first, sp, newest := got.Iterations[0], got.Iterations[1], got.Iterations[2:]
	if first.Iteration != 1 || first.Through != 0 || !strings.HasPrefix(first.Intent, "set out to do it all.") {
		t.Errorf("the first entry is %d through %d (%q), want round 1 kept, its intent's opening with it",
			first.Iteration, first.Through, first.Intent)
	}
	if sp.Iteration != 2 || sp.Through != 400-len(newest) || condensed.Rounds != sp.Through-1 {
		t.Fatalf("the span stands for rounds %d to %d beside %d newest, and the park says it dropped %d: want "+
			"rounds 2 to the one before the newest, each counted once", sp.Iteration, sp.Through, len(newest),
			condensed.Rounds)
	}
	if sp.Intent != "" || sp.Text != "" || sp.CompletedWork != "" || sp.ReviewNotes != "" || len(sp.Calls) != 0 ||
		len(sp.Reads) != 0 {
		t.Errorf("the span keeps its rounds' prose or listed calls: %+v", sp)
	}
	if sp.ArtifactHash != fmt.Sprintf("h%d", sp.Through) {
		t.Errorf("the span carries artifact hash %q, want its last round's", sp.ArtifactHash)
	}
	dropped := sp.Through - 1
	reads, _, _, folded := tallyOf(sp.Elided, "read_file")
	posts, failedPosts, _, _ := tallyOf(sp.Elided, "post_message")
	if reads != dropped || posts != dropped || failedPosts != dropped || folded {
		t.Errorf("the span tallies %+v, want each of its %d rounds' read and failed post under its tool's name",
			sp.Elided, dropped)
	}
	if !slices.ContainsFunc(ledger.Called(sp.Elided), func(c ledger.Call) bool {
		return c.Name == "post_reply" && !c.Failed
	}) {
		t.Errorf("the span reads to a delivery check as %v, want the reply round 3 posted among them",
			ledger.Called(sp.Elided))
	}
	for i, round := range newest {
		if want := sp.Through + 1 + i; round.Iteration != want || round.Through != 0 {
			t.Fatalf("newest entry %d is round %d through %d, want round %d kept", i, round.Iteration,
				round.Through, want)
		}
	}
	// AS FEW AS FIT: a share with room for two more rounds folds fewer.
	roomier := encodedSpan(t, state, budget+16<<10)
	if roomier.Through >= sp.Through {
		t.Errorf("a share 16 KiB larger folds rounds 2 to %d, and this one 2 to %d: want fewer folded where "+
			"more fit", roomier.Through, sp.Through)
	}
}

// encodedSpan is the span a park of state within budget keeps, as the second
// of its entries.
func encodedSpan(t *testing.T, state execstate.State, budget int) ledger.Iteration {
	t.Helper()
	blob, _, err := execstate.EncodeWithin(state, budget)
	if err != nil {
		t.Fatalf("EncodeWithin: %v", err)
	}
	got, _, err := execstate.Decode(blob)
	if err != nil || len(got.Iterations) < 2 || got.Iterations[1].Through == 0 {
		t.Fatalf("the park within %d keeps %d entries (%v), want a span second", budget, len(got.Iterations), err)
	}
	return got.Iterations[1]
}

// A DROPPED SPAN COUNTS EVERY CALL ITS ROUNDS MADE, A SPAN AN EARLIER PARK MADE
// AMONG THEM. A turn parks on every launch, so a span is carried into the next
// park and folded into a wider one: the new span starts at the old one's first
// round and counts every call the old one counted (failures and unknown
// outcomes apart) beside every call of the rounds folded with it, each under
// its tool's name; the park says it dropped only the
// rounds it kept whole, never the old span's again.
//
// Mutation: count the old span's rounds as dropped again, and the park
// over-states what it gave up; fold its tallies away, and a call log
// under-counts; end a span at its last entry's first round, and the
// rounds an earlier span stood for drop out of it.
func TestADroppedSpanCountsEveryCallItsRoundsMade(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = longRounds(400)
	earlier := ledger.Iteration{Iteration: 2, Through: 10, ArtifactHash: "h10",
		Elided: []ledger.Elided{{Name: "post_message", Calls: 20, Failed: 5, Unfinished: 1},
			{Name: "read_file", Calls: 7}}}
	// Round 3's reply is in the earlier span's own count now.
	earlier.Elided = append(earlier.Elided, ledger.Elided{Name: "post_reply", Calls: 1})
	state.Iterations = slices.Concat(state.Iterations[:1], []ledger.Iteration{earlier}, state.Iterations[10:])
	got, condensed := condensedWithin(t, state)
	sp := got.Iterations[1]
	if sp.Iteration != 2 || sp.Through <= 10 {
		t.Fatalf("the span stands for rounds %d to %d, want the earlier span's rounds and more", sp.Iteration,
			sp.Through)
	}
	more := sp.Through - 10
	if condensed.Rounds != more {
		t.Errorf("the park says it dropped %d rounds, want the %d it kept whole, the earlier span's not again",
			condensed.Rounds, more)
	}
	posts, failed, unfinished, folded := tallyOf(sp.Elided, "post_message")
	reads, _, _, _ := tallyOf(sp.Elided, "read_file")
	replies, _, _, _ := tallyOf(sp.Elided, "post_reply")
	if posts != 20+more || failed != 5+more || unfinished != 1 || reads != 7+more || replies != 1 || folded {
		t.Errorf("the span tallies %+v; want the earlier span's counts and each of the %d rounds folded "+
			"with it, under their tools' names", sp.Elided, more)
	}

	// AN EARLIER SPAN FOLDED LAST: a turn whose ask leaves room for no round
	// whole folds its first round and the span after it into one.
	last := worst()
	own, err := execstate.Encode(last)
	if err != nil {
		t.Fatal(err)
	}
	last.Task += strings.Repeat("a", budget-len(own)-4<<10)
	last.Iterations = append(longRounds(1), earlier)
	got, condensed = condensedWithin(t, last)
	if len(got.Iterations) != 1 || got.Iterations[0].Iteration != 1 || got.Iterations[0].Through != 10 ||
		condensed.Rounds != 1 {
		t.Fatalf("the park kept %+v and says it dropped %d rounds, want one span of rounds 1 to 10, round 1 "+
			"the one dropped", got.Iterations, condensed.Rounds)
	}
	if posts, _, _, _ := tallyOf(got.Iterations[0].Elided, "post_message"); posts != 21 {
		t.Errorf("the span counts %d posts, want round 1's and the earlier span's 20", posts)
	}
}

// A STATE IS REFUSED ONLY FOR ITS OWN CONTEXT. A turn whose own context leaves
// the share too little room for even its first and newest rounds still parks:
// every closed round is folded into one span, the census of the tools it
// called, whether it ran one round, two, or more. Only an own context past the
// share is refused (TestAStateWhoseOwnContextIsPastItsShareIsRefused).
//
// Mutation: refuse past the middle's fold, and a turn with a long ask cannot
// park once it has closed a round.
func TestAStateIsRefusedOnlyForItsOwnContext(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d rounds", n), func(t *testing.T) {
			t.Parallel()
			state := worst()
			own, err := execstate.Encode(state)
			if err != nil {
				t.Fatal(err)
			}
			state.Task += strings.Repeat("a", budget-len(own)-4<<10)
			state.Iterations = longRounds(n)
			got, condensed := condensedWithin(t, state)
			if len(got.Iterations) != 1 || got.Iterations[0].Iteration != 1 || got.Iterations[0].Through != n ||
				condensed.Rounds != n {
				t.Fatalf("the park kept %+v and says it dropped %d rounds, want one span of all %d", got.Iterations,
					condensed.Rounds, n)
			}
			if got.Task != state.Task {
				t.Error("the park cut the turn's ask to make room")
			}
			if reads, _, _, _ := tallyOf(got.Iterations[0].Elided, "read_file"); reads != n {
				t.Errorf("the span counts %d reads, want each of the %d rounds'", reads, n)
			}
		})
	}
}

// A STATE WHOSE CLOSED ROUNDS' TALLIES OUTGROW ITS SHARE FOLDS THEM BY TOOL. A
// round's tally — the calls its record dropped — is bounded on its run's row,
// a turn's rounds are not, and a turn of many long rounds carries more identities
// than the state has room for, past everything else it can give up. Folded by tool, each keeps every call and
// every failure under its tool's name — which a delivery check reads, and a
// resumed call log counts as calls whose arguments are not known, an
// over-count — rather than the park being refused.
//
// Mutation: refuse the state past its payloads, and a turn of many long rounds
// can no longer park at all; fold a tally into one count with no tool, and a
// reply among its calls is no longer a delivery; drop when its last was written
// ([ledger.Elided.Written]), and one no longer answers its round's message.
func TestAStateWhoseClosedRoundsTalliesOutgrowItsShareFoldsThemByTool(t *testing.T) {
	t.Parallel()
	state := worst()
	began := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	tally := func(round int) []ledger.Elided {
		out := make([]ledger.Elided, 0, 1000)
		for k := range 1000 {
			out = append(out, ledger.Elided{Name: fmt.Sprintf("tool_%d", k%5), Digest: fmt.Sprintf("%064x", round*1000+k),
				Calls: 2, Failed: k % 2,
				Written: began.Add(time.Duration(k) * time.Second), WrittenClock: "node-a:boot-1"})
		}
		return out
	}
	state.Iterations = nil
	for i := range 40 {
		state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1, Elided: tally(i)})
	}
	raw, _ := execstate.Encode(state)
	if len(raw) <= budget {
		t.Fatalf("the case's state weighs %d, within its share: it needs one past it", len(raw))
	}
	blob, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil || len(blob) > budget || condensed.Identities != 40 {
		t.Fatalf("EncodeWithin = %d bytes, %+v, %v; want it within %d, every round's tallies folded",
			len(blob), condensed, err, budget)
	}
	got, _, err := execstate.Decode(blob)
	if err != nil {
		t.Fatal(err)
	}
	endingsKept(t, got, state)
	for _, it := range got.Iterations {
		calls, failed := 0, 0
		for _, e := range it.Elided {
			if e.Name == "" || e.Digest != "" {
				t.Fatalf("round %d keeps %+v, want each tool's calls under its name, no digest", it.Iteration, e)
			}
			var k int
			if _, err := fmt.Sscanf(e.Name, "tool_%d", &k); err != nil {
				t.Fatal(err)
			}
			if want := began.Add(time.Duration(995+k) * time.Second); !e.Written.Equal(want) || e.WrittenClock != "node-a:boot-1" {
				t.Errorf("round %d has %s's last call written at %s, want %s", it.Iteration, e.Name, e.Written, want)
			}
			calls += e.Calls
			failed += e.Failed
		}
		if calls != 2000 || failed != 500 || len(it.Elided) != 5 {
			t.Errorf("round %d keeps %d calls (%d failed) in %d entries, want 2000 (500) in 5", it.Iteration,
				calls, failed, len(it.Elided))
		}
	}
}

// condensedWithin is state condensed within its share, as a park keeps it, and
// what the park says it gave up.
func condensedWithin(t *testing.T, state execstate.State) (execstate.State, execstate.Condensed) {
	t.Helper()
	if raw, _ := execstate.Encode(state); len(raw) <= budget {
		t.Fatalf("the case's state weighs %d, within its share: it needs one past it", len(raw))
	}
	blob, condensed, err := execstate.EncodeWithin(state, budget)
	if err != nil || len(blob) > budget {
		t.Fatalf("EncodeWithin = %d bytes, %+v, %v; want it within %d", len(blob), condensed, err, budget)
	}
	got, _, err := execstate.Decode(blob)
	if err != nil {
		t.Fatal(err)
	}
	endingsKept(t, got, state)
	return got, condensed
}

// saysParked fails unless got is parked's opening ended by the marker saying
// how much of how much is not kept on the turn's record — both figures of
// parked, the payload as its round was parked.
func saysParked(t *testing.T, what, got, parked string) {
	t.Helper()
	at := strings.LastIndex(got, "…\n(")
	if at < 0 || !strings.HasPrefix(parked, got[:at]) {
		t.Fatalf("%s keeps %q, want an opening of what its round was parked with, ended by its marker", what, got)
	}
	want := "…\n(" + kept.Size(len(parked)-at) + " of " + kept.Size(len(parked)) + " not kept on the turn's record)"
	if marker := got[at:]; marker != want {
		t.Fatalf("%s ends %q, want %q: the sizes of what its round was parked with", what, marker, want)
	}
}

// EVERY CUT A PARK MAKES SAYS WHAT ITS ROUND WAS PARKED WITH, AND IS COUNTED
// ONCE. A payload past one tier is cut again at the next, and each cut's marker
// says how much of how much is not kept: of the payload as its round was
// parked, never of what the tier before kept (an 8 KiB intent is never said to
// weigh the 4 its first cut kept). Arguments past every tier are the marker of
// the arguments as parked, their size and digest. What the park says it gave up
// counts each round and call once, however many tiers or folds touched it.
//
// Mutation: cut a tier from what the tier before kept, and the marker states
// the first cut's size or digest as the whole; add a tier's count to the one
// before, or count tallies once per fold, and the park over-states its cuts.
func TestEveryCutAParkMakesSaysWhatItsRoundWasParkedWith(t *testing.T) {
	t.Parallel()
	t.Run("a round's produced text, cut twice", func(t *testing.T) {
		t.Parallel()
		state := worst()
		state.Iterations = nil
		for i := range 200 {
			state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1,
				Text: strings.Repeat("the draft. ", 3000)})
		}
		got, condensed := condensedWithin(t, state)
		if condensed.Texts != 200 {
			t.Errorf("the park says it cut %d rounds' texts, want the 200 it cut, each once", condensed.Texts)
		}
		for i, round := range got.Iterations {
			saysParked(t, fmt.Sprintf("round %d's text", i+1), round.Text, state.Iterations[i].Text)
		}
	})
	t.Run("a round's intent, cut twice", func(t *testing.T) {
		t.Parallel()
		state := worst()
		state.Iterations = nil
		for i := range 600 {
			state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1,
				Intent: strings.Repeat("set out to do it all. ", 400)})
		}
		got, condensed := condensedWithin(t, state)
		if condensed.Intents != 600 {
			t.Errorf("the park says it cut %d rounds' intents, want the 600 it cut, each once", condensed.Intents)
		}
		for i, round := range got.Iterations {
			saysParked(t, fmt.Sprintf("round %d's intent", i+1), round.Intent, state.Iterations[i].Intent)
		}
	})
	t.Run("a round's review, cut twice", func(t *testing.T) {
		t.Parallel()
		state := worst()
		state.Iterations = nil
		for i := range 300 {
			state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1,
				CompletedWork: strings.Repeat("landed. ", 4000), ReviewNotes: strings.Repeat("fix it. ", 4000)})
		}
		got, condensed := condensedWithin(t, state)
		if condensed.Reviews != 300 {
			t.Errorf("the park says it cut %d rounds' reviews, want the 300 it cut, each once", condensed.Reviews)
		}
		for i, round := range got.Iterations {
			want := state.Iterations[i]
			saysParked(t, fmt.Sprintf("round %d's landed work", i+1), round.CompletedWork, want.CompletedWork)
			saysParked(t, fmt.Sprintf("round %d's correction", i+1), round.ReviewNotes, want.ReviewNotes)
		}
	})
	t.Run("a failed call's error and its arguments, cut twice", func(t *testing.T) {
		t.Parallel()
		state := worst()
		state.Iterations = nil
		for i := range 5 {
			calls := make([]ledger.Call, 200)
			for j := range calls {
				args := map[string]any{}
				for k := range 10 {
					args[fmt.Sprintf("k%d", k)] = strings.Repeat("x", 300)
				}
				calls[j] = ledger.Call{Name: "post_message", Args: args, Failed: true,
					Result: strings.Repeat("refused: ", 1100), Digest: fmt.Sprintf("%064x", i*1000+j)}
			}
			state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1, Calls: calls})
		}
		got, condensed := condensedWithin(t, state)
		if condensed.LeftOut != 1000 {
			t.Errorf("the park says it cut %d calls, want the 1000 it cut, each once", condensed.LeftOut)
		}
		for i, round := range got.Iterations {
			for j, call := range round.Calls {
				was := state.Iterations[i].Calls[j]
				saysParked(t, fmt.Sprintf("round %d call %d's error", i+1, j), call.Result, was.Result)
				raw, err := plainjson.Marshal(was.Args, "")
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]any{kept.NotKeptKey: kept.Record("the turn's record").LeftOut(raw)}
				if !reflect.DeepEqual(call.Args, want) {
					t.Fatalf("round %d call %d keeps arguments %v, want %v: the marker of the arguments it was "+
						"parked with", i+1, j, call.Args, want)
				}
			}
		}
	})
	t.Run("a round's tallies, folded twice", func(t *testing.T) {
		t.Parallel()
		state := worst()
		state.Iterations = postRounds(100)
		for i := range state.Iterations {
			for k := range 20 {
				state.Iterations[i].Elided = append(state.Iterations[i].Elided, ledger.Elided{Name: "read_file",
					Digest: fmt.Sprintf("%064x", 1_000_000+i*100+k), Calls: 1})
			}
		}
		_, condensed := condensedWithin(t, state)
		if condensed.Identities != 100 || condensed.Calls != 100 {
			t.Errorf("the park says it folded %d rounds' tallies and %d rounds' calls, want each of the 100 "+
				"rounds once", condensed.Identities, condensed.Calls)
		}
	})
}

// A ROUND FOLDED INTO ITS TALLY KEEPS NO NAMES ONLY ITS LISTED CALLS ARE DRAWN
// WITH. Which of a round's tools are reads (ledger.Iteration.Reads) is read only
// beside the calls its record lists — to mark a line "(read)" and to cap how
// many reads are shown — so once the round's calls are folded into its tally,
// nothing reads it. Two hundred rounds that each called a hundred read tools
// carry kilobytes of those names a round beside each tool's count in the
// tally, which is past the share; dropped with the calls, the turn parks.
//
// Mutation: keep a folded round's names of its read tools, and the turn is
// refused at its park for names nothing reads.
func TestARoundFoldedIntoItsTallyKeepsNoNamesOnlyItsListedCallsAreDrawnWith(t *testing.T) {
	t.Parallel()
	state := worst()
	state.Iterations = nil
	reads := make([]string, 100)
	for k := range reads {
		reads[k] = fmt.Sprintf("read_%055d", k)
	}
	for i := range 200 {
		calls := make([]ledger.Call, 200)
		for j := range calls {
			calls[j] = ledger.Call{Name: reads[j%len(reads)], Digest: fmt.Sprintf("%064x", i*1000+j)}
		}
		state.Iterations = append(state.Iterations, ledger.Iteration{Iteration: i + 1, Calls: calls, Reads: reads})
	}
	got, condensed := condensedWithin(t, state)
	if condensed.Calls != 200 {
		t.Fatalf("the park folded %d rounds' calls, want all 200", condensed.Calls)
	}
	for _, round := range got.Iterations {
		calls := 0
		for _, e := range round.Elided {
			calls += e.Calls
		}
		if round.Reads != nil || round.Calls != nil || len(round.Elided) != len(reads) || calls != 200 {
			t.Fatalf("round %d keeps %d read names and %d calls listed, and tallies %d calls in %d entries; "+
				"want no names, none listed, and all 200 tallied by tool", round.Iteration, len(round.Reads),
				len(round.Calls), calls, len(round.Elided))
		}
	}
	// THE CALLER'S STATE IS UNTOUCHED: the park condenses a copy.
	if len(state.Iterations[0].Reads) != len(reads) || len(state.Iterations[0].Calls) != 200 {
		t.Error("condensing changed the state it was handed")
	}
}
