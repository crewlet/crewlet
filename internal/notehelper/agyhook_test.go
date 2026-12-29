package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// agySub is a sub-agent's conversation in these tests.
const agySub = "0f7944d2-205c-4be2-b6c8-5c72efd249fe"

// agyNestedSub is one that agySub starts.
const agyNestedSub = "ec4471fe-8804-4261-8291-10f11670c944"

// agyAsks is the PreInvocation of the conversation id before its request number made, from
// 0, whose reply is written at step from or past it.
func agyAsks(t *testing.T, id string, made, from int) string {
	t.Helper()
	raw, err := json.Marshal(agyHookInput{Event: "PreInvocation", Conversation: id, Root: agyMain, Invocation: made, From: from})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// agyRefusedWith is the words the answer out refuses a request with, "" for one that
// refuses none.
func agyRefusedWith(t *testing.T, out string) string {
	t.Helper()
	if out == "" {
		return ""
	}
	var answer struct {
		Steps []struct {
			Error struct {
				Message string `json:"userMessage"`
			} `json:"errorMessage"`
		} `json:"injectSteps"`
		Termination string `json:"terminationBehavior"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil || len(answer.Steps) != 1 || answer.Termination != "terminate" {
		t.Fatalf("the hook answered %q (%v), want one error step and the termination a turn ends on", out, err)
	}
	return answer.Steps[0].Error.Message
}

// ONE CAP HOLDS EVERY AGENT OF A RUN: a request past it is held, then refused, whichever
// makes it, by the requests they made together, since each conversation counts its own from
// 0, and so does a turn agy opens itself (measured on 1.5.30 and 1.6.4); or by agy's count
// where that is larger. The main agent's ends the run, which the firing says for its script;
// A SUB-AGENT'S ENDS NOTHING while the main agent may be writing its answer in the last
// one, and leaves the sub-agent at work. A request sent is counted; one stopped is not.
//
// Mutations, each red: stop past the cap rather than at it; count the main agent's alone; go
// by agy's count alone, or by the run's; refuse at once; say nothing for the script, or say
// it for a sub-agent's; count a request stopped; leave the one before it as asked; take a
// sub-agent refused for one at rest.
func TestOneCapHoldsEveryAgentOfARun(t *testing.T) {
	t.Parallel()
	main, sub := agyTurn{}, agyTurn{Refused: true} // what one stopped is kept as
	for _, tc := range []struct {
		name             string
		id               string
		made, sent, held int      // agy's count, the run's, its cap
		stop             *agyTurn // nil for a request sent
	}{
		{"the first of three", agyMain, 0, 0, 3, nil},
		{"the last of three", agyMain, 2, 2, 3, nil},
		{"past it", agyMain, 3, 3, 3, &main},
		{"past it, the run's record lost", agyMain, 3, 0, 3, &main},
		{"the last, in a turn agy opened", agyMain, 0, 2, 3, nil},
		{"past it, in a turn agy opened", agyMain, 0, 3, 3, &main},
		{"a sub-agent's last", agySub, 0, 2, 3, nil},
		{"a sub-agent's, past it", agySub, 0, 3, 3, &sub},
		{"no cap", agyMain, 9, 9, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newAgyBox(t)
				b.capped(t, tc.held, tc.sent)
				b.said(t, tc.id, agyTurn{Asking: true, From: 1}, 0)
				start := time.Now()
				out := b.fire(t.Context(), hookAsk, agyAsks(t, tc.id, tc.made, 5))
				took := time.Since(start)
				words, sent, turn := "", tc.sent+1, agyTurn{Asking: true, Made: tc.made, From: 5}
				var stop agyStop
				if tc.stop != nil {
					words, sent, turn = agyCapWords, tc.sent, *tc.stop
				}
				if tc.stop == &main {
					stop = agyStop{Why: agyStopCap, Main: agyMain}
				}
				if got := agyRefusedWith(t, out); got != words {
					t.Errorf("the request was answered %q, want it refused with %q", out, words)
				}
				if (tc.stop != nil) != (took == agyHolds) {
					t.Errorf("the hook took %v, want a request stopped held %v and any other sent at once", took, agyHolds)
				}
				if got, err := b.state.made(); err != nil || got != sent {
					t.Errorf("%d requests are counted (%v), want %d", got, err, sent)
				}
				if got := b.state.ended(); got != stop {
					t.Errorf("the run's script is told %+v, want %+v", got, stop)
				}
				if got, _, err := b.state.said(tc.id); err != nil || got != turn {
					t.Errorf("the conversation is kept as %+v (%v), want %+v", got, err, turn)
				}
			})
		})
	}
}

// A SUB-AGENT THE CAP REFUSED ENDS ITS RUN ONCE THE MAIN AGENT RESTS, the engine asked:
// nothing else would where that was its first request, which agy makes again for ever and
// tells the main agent nothing of (measured on 1.5.30 and 1.6.4). That run is over, and not
// at its cap: the main agent's answer is the run's.
//
// Mutations, each red: end it as it is refused; never; at the cap; look once, as it is
// refused.
func TestASubAgentPastTheCapEndsTheRunOnceTheMainAgentRests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newAgyBox(t)
		b.capped(t, 3, 3)
		refused := make(chan string)
		go func() { refused <- b.fire(t.Context(), hookAsk, agyAsks(t, agySub, 0, 0)) }()
		synctest.Wait()
		if stop := b.state.ended(); stop != (agyStop{}) {
			t.Fatalf("the run is ended while its main agent writes: %+v", stop)
		}
		b.rested(t, nil)
		out := <-refused
		if words := agyRefusedWith(t, out); words != agyCapWords {
			t.Errorf("the sub-agent's request was answered %q, want it refused with %q", out, agyCapWords)
		}
		if got, want := b.state.ended(), (agyStop{Why: agyStopOver, Main: agyMain}); got != want {
			t.Errorf("the run is ended by %+v, want %+v", got, want)
		}
	})
}

// A REQUEST IS COUNTED ONCE HOWEVER OFTEN IT FIRES, as each of a sub-agent's does twice in
// a branched workspace, once by the run directory's hooks and once by its copy's (measured
// on 1.5.30 and 1.6.4): the second firing neither counts it again nor refuses the last one
// a cap allows. The next one is another, be it its turn's next or the first of a new turn.
//
// Mutations, each red: count each firing; tell a request by its turn's number alone, or by
// its step alone; look for the cap before the request that fired already.
func TestARequestThatFiresTwiceIsCountedOnce(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	const limit = 4
	first, next := agyTurn{Asking: true, From: 5}, agyTurn{Asking: true, Made: 1, From: 5}
	for i, turn := range []agyTurn{first, next, {Asking: true, From: 9}, {Asking: true, From: 12}} {
		for range 2 {
			if sent, err := b.state.asks(limit, agySub, turn); err != nil || !sent {
				t.Fatalf("firing for request %d was answered %v (%v), want it sent", i+1, sent, err)
			}
			if made, err := b.state.made(); err != nil || made != i+1 {
				t.Fatalf("%d requests are counted (%v), want %d", made, err, i+1)
			}
		}
	}
	if sent, err := b.state.asks(limit, agySub, agyTurn{Asking: true, Made: 2, From: 15}); err != nil || sent {
		t.Errorf("a request past the cap was sent: %v (%v)", sent, err)
	}
}

// REQUESTS THAT GO OUT SIDE BY SIDE ARE HELD TO THE CAP TOGETHER, as a main agent's and its
// sub-agents' do: exactly as many as the cap allows are sent, whoever comes first.
//
// Mutation: count and record with no lock.
func TestAgentsThatAskAtOnceShareTheCap(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	const rounds, asking, left = 300, 4, 2
	for round := range rounds {
		limit := (round + 1) * left
		var sent atomic.Int64
		var each sync.WaitGroup
		begin := make(chan struct{})
		for i := range asking {
			each.Go(func() {
				<-begin
				ok, err := b.state.asks(limit, fmt.Sprintf("%08x-0000-4000-8000-000000000000", i), agyTurn{Asking: true, From: round})
				if err != nil {
					t.Error(err)
				}
				if ok {
					sent.Add(1)
				}
			})
		}
		close(begin)
		each.Wait()
		if made, err := b.state.made(); sent.Load() != left || err != nil || made != limit {
			t.Fatalf("of %d asking at once with %d left, %d requests were sent, and %d are counted (%v), want the cap's %d",
				asking, left, sent.Load(), made, err, limit)
		}
	}
}

// A RUN THAT IS OVER ASKS A MODEL NOTHING MORE, no agent of it: once the engine ended it,
// once its script took the main agent's rest, or once another agent met the cap. A main
// agent that asks again before any of these takes its rest back; a sub-agent leaves it.
//
// Mutations, each red: look for no end of the engine's; for none in a sub-agent's firing;
// for no rest taken; go on where another agent met the cap; say another end over the first;
// leave the rest there as the main agent goes on; have a sub-agent take it.
func TestARunThatIsOverAsksForNothingMore(t *testing.T) {
	t.Parallel()
	ended := func(t *testing.T, b agyBox) { write(t, b.f.ended, "-\nchosen\n") }
	rests := func(t *testing.T, b agyBox) { write(t, b.state.rest(), "{}") }
	capped := func(t *testing.T, b agyBox) {
		if err := b.state.ends(agyStop{Why: agyStopCap, Main: agyMain}); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		id    string
		box   func(t *testing.T, b agyBox)
		words string
		rests bool
	}{
		"its main agent, once the engine ended it": {id: agyMain, box: ended, words: overWords},
		"a sub-agent, once the engine ended it":    {id: agySub, box: ended, words: overWords},
		"its main agent, its rest taken": {id: agyMain, words: overWords, box: func(t *testing.T, b agyBox) {
			write(t, b.state.ending(), "{}")
		}},
		"a sub-agent, another past the cap": {id: agySub, box: capped, words: agyCapWords},
		"its main agent, another past the cap before the engine ended it": {id: agyMain, words: agyCapWords,
			box: func(t *testing.T, b agyBox) { capped(t, b); ended(t, b) }},
		"its main agent goes on from its rest":    {id: agyMain, box: rests},
		"a sub-agent goes on beside a rest":       {id: agySub, box: rests, rests: true},
		"its main agent, that never rested, asks": {id: agyMain, box: func(*testing.T, agyBox) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newAgyBox(t)
				tc.box(t, b)
				if got := agyRefusedWith(t, b.fire(t.Context(), hookAsk, agyAsks(t, tc.id, 1, 5))); got != tc.words {
					t.Errorf("the request was refused with %q, want %q", got, tc.words)
				}
				if got := b.state.ended().Why != ""; got != (tc.words != "") {
					t.Errorf("the run's script is told of an end: %v, want %v", got, tc.words != "")
				}
				if made, err := b.state.made(); err != nil || (made == 0) != (tc.words != "") {
					t.Errorf("%d requests are counted (%v), want one sent alone", made, err)
				}
				if _, err := os.Lstat(b.state.rest()); (err == nil) != tc.rests {
					t.Errorf("the main agent's rest is there: %v, want %v", err == nil, tc.rests)
				}
			})
		})
	}
}

// ONLY A REST THE MAIN AGENT STAYS IN IS KEPT, for the run's script to end the run by, with
// what it left: not where it goes on, with the engine's note or as agy tells it something,
// not a sub-agent's, and not in a run that is over, where nobody is asked either.
//
// Mutations, each red: keep a rest the agent goes on from; keep a sub-agent's; keep none;
// keep it with nothing it left; ask the engine of a run it ended, of one at its cap, or of
// one its script has ended.
func TestOnlyARestTheMainAgentStaysInIsKept(t *testing.T) {
	t.Parallel()
	left := []agyShell{{ID: agyCommandNo("2"), Command: "while :; do date +%s >> $HOME/beat; sleep 1; done"},
		{ID: agyCommandNo("3"), Command: "sleep 2; echo SHORT"},
		{ID: agyCommandNo("4"), Command: `trap '' TERM; echo "quoted"; while :; do date +%s >> $HOME/beat; sleep 1; done`}}
	for name, tc := range map[string]struct {
		box   func(t *testing.T, b *agyBox)
		word  string // the engine's, "" for one never asked
		stays bool
	}{
		"nothing to say": {word: `{"do":"none"}`, stays: true},
		"a note":         {word: `{"do":"say","say":"Go on.","said":1}`},
		"a message agy tells it itself": {word: `{"do":"hold","wait_seconds":300}`, box: func(t *testing.T, b *agyBox) {
			b.kept.waits(t, "m1", b.message(t, "finished", agyCommandNo("3")))
		}},
		"a sub-agent's": {box: func(_ *testing.T, b *agyBox) {
			b.stop = strings.Replace(b.stop, `"conversationId":"`+agyMain, `"conversationId":"`+agySub, 1)
		}},
		"a run the engine ended": {box: func(t *testing.T, b *agyBox) { write(t, b.f.ended, "-\nchosen\n") }},
		"a run at its cap": {box: func(t *testing.T, b *agyBox) {
			if err := b.state.ends(agyStop{Why: agyStopCap, Main: agyMain}); err != nil {
				t.Fatal(err)
			}
		}},
		"a run its script ended": {box: func(t *testing.T, b *agyBox) { write(t, b.state.ending(), "{}") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, e := newAgyBox(t), &bubbleEngine{}
				if tc.word != "" {
					e.answers = []engineAnswer{told(tc.word)}
				}
				if tc.box != nil {
					tc.box(t, &b)
				}
				b.fire(t.Context(), (&stopRig{}).ask(e), b.stop)
				if asked := len(e.all()) > 0; asked && tc.word == "" {
					t.Error("the engine was asked of a rest that is none of its")
				}
				var rest agyRest
				if stays := readAgyFile(b.state.rest(), &rest); stays != tc.stays {
					t.Fatalf("the rest is kept: %v, want %v", stays, tc.stays)
				}
				if want := (agyRest{Conversation: agyMain, Transcript: b.kept.transcript(), Ended: agySaidAll,
					Left: agyLeft{Shells: left}}); tc.stays && !reflect.DeepEqual(rest, want) {
					t.Errorf("the rest kept is %+v, want %+v", rest, want)
				}
			})
		})
	}
}

// NOTES ARE THE MAIN AGENT'S, taken before each of its requests but a turn's first, whose
// words the turn opened with: never before a sub-agent's, which would be handed what
// somebody told the run.
//
// Mutations: take before a sub-agent's request; before a turn's first.
func TestOnlyTheMainAgentTakesTheRunsNotes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id    string
		made  int
		takes int
	}{
		"its next request":    {id: agyMain, made: 1, takes: 1},
		"a turn's first":      {id: agyMain},
		"a sub-agent's next":  {id: agySub, made: 1},
		"a sub-agent's first": {id: agySub},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, notes := newAgyBox(t), newBubbleNotes()
				write(t, b.f.config, heldTake)
				notes.waiting, notes.at = "Use the release branch.", boundaryBatch
				out := b.fire(t.Context(), notes.on((&stopRig{}).ask(&bubbleEngine{})), agyAsks(t, tc.id, tc.made, 5))
				if notes.takes != tc.takes || (out != "") != (tc.takes > 0) {
					t.Errorf("%d takes answered %q, want %d", notes.takes, out, tc.takes)
				}
			})
		})
	}
}

// AN AGENT THAT HAS ANSWERED IS REFUSED A REQUEST IT HAS NO STEPS TO ACT ON: Antigravity CLI
// hands it the end of what it left in the turn under way, or in one it opens itself, and with
// fewer than two steps left the run would end at its cap, the answer lost. An agent with no
// answer goes on, and so does one handed a person's word, a note while a step is left or the
// reason its Stop hook went on with. AT ONCE WHERE ITS REST IS NEWS, for its Stop hook to ask
// the engine; the run of one that had rested is over, since agy opens that turn for ever.
//
// Mutations, each red: refuse with two steps left, or only at the cap; take a call, its
// result or a reply that broke off for an answer, or a note or a failed turn for agy's own
// word; record the refusal as a request, or the note's not; hand over no note; take an
// earlier run's answer for this one's; end the run of an agent whose rest is news, or hold
// it; go on for ever where it is none.
func TestAnAgyAgentThatAnsweredIsRefusedARequestItsCapLeavesNoStepsFor(t *testing.T) {
	t.Parallel()
	const (
		answered, told, calls = 7, 8, 5 // the recorded transcript's lines
		note                  = `{"injectSteps":[{"systemMessage":{"systemMessage":"NOTE"}}]}`
	)
	said := func(words string) string {
		return `{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"The following is a ` +
			`<SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n` + words + `\n</SYSTEM_MESSAGE>"}` + "\n"
	}
	reply := func(status, more string) string {
		return `{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"` + status + `","content":"words"` + more + `}` + "\n"
	}
	refusedBefore := `{"step_index":8,"source":"SYSTEM_SDK","type":"ERROR_MESSAGE","status":"DONE","error":"` + overWords + `"}` + "\n"
	for name, tc := range map[string]struct {
		steps     int    // the recorded transcript's lines
		more      string // and what follows them
		cap, made int
		waits     bool   // a person's note
		rested    bool   // before it asked
		earlier   bool   // the lines are an earlier run's
		words     string // it is refused with, "" for a request sent
	}{
		"answered, none left":             {steps: answered, cap: 3, made: 3, words: overWords},
		"told of an end, none left":       {steps: told, cap: 3, made: 3, words: overWords},
		"told of an end, one left":        {steps: told, cap: 4, made: 3, words: overWords},
		"told of an end, two left":        {steps: told, cap: 5, made: 3},
		"told of an end, no cap":          {steps: told, made: 3},
		"told once it rested, one left":   {steps: told, cap: 4, made: 3, rested: true, words: overWords},
		"told once it rested, two left":   {steps: told, cap: 5, made: 3, rested: true},
		"not answered, none left":         {steps: calls, cap: 3, made: 3, words: agyCapWords},
		"not answered, one left":          {steps: calls, cap: 4, made: 3},
		"refused before":                  {steps: told, more: refusedBefore, cap: 4, made: 3, words: overWords},
		"summarised since":                {steps: answered, more: `{"step_index":7,"source":"MODEL","type":"CHECKPOINT","status":"DONE"}` + "\n", cap: 4, made: 3, words: overWords},
		"a note waits, one left":          {steps: told, cap: 4, made: 3, waits: true},
		"a note waits, none left":         {steps: told, cap: 3, made: 3, waits: true, words: overWords},
		"a note at its finish":            {steps: answered, more: said(agyStopFrame + "NOTE"), cap: 4, made: 3},
		"a note, then an end":             {steps: answered, more: said(agyStopFrame+"NOTE") + said("[Message] an end"), cap: 4, made: 3},
		"an end whose words quote a note": {steps: answered, more: said("[Message] " + agyStopFrame + "NOTE"), cap: 4, made: 3, words: overWords},
		"words beside a call":             {steps: answered, more: reply("DONE", `,"tool_calls":[{"name":"run_command"}]`), cap: 4, made: 3},
		"a reply that broke off":          {steps: answered, more: reply("ERROR", ""), cap: 4, made: 3},
		"a turn that failed since":        {steps: answered, more: `{"step_index":7,"source":"SYSTEM_SDK","type":"ERROR_MESSAGE","status":"DONE","error":"no answer"}` + "\n", cap: 4, made: 3},
		"a resumed run's first request":   {steps: answered, cap: 1, earlier: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newAgyBox(t)
				b.steps(t, tc.steps)
				recorded, err := os.ReadFile(b.kept.transcript())
				if err != nil {
					t.Fatal(err)
				}
				write(t, b.kept.transcript(), string(recorded)+tc.more)
				if tc.earlier {
					b.launches(t)
				}
				b.capped(t, tc.cap, tc.made)
				if tc.waits {
					write(t, b.f.config, `{"endpoint":"http://127.0.0.1:1"}`)
				}
				if tc.rested {
					b.rested(t, nil)
				}
				ask := stopAsk{take: func(_ context.Context, _ takeConfig, boundary string) (string, string, error) {
					if boundary != boundaryBatch || tc.words != "" {
						t.Errorf("a note was taken at %q for a request refused with %q", boundary, tc.words)
					}
					return note, "t1", nil
				}}
				input := strings.Replace(agyAsks(t, agyMain, 0, 5), `"transcriptPath":""`, `"transcriptPath":"`+b.kept.transcript()+`"`, 1)
				start := time.Now()
				out := b.fire(t.Context(), ask, input)
				took := time.Since(start)
				made := tc.made
				if tc.words == "" {
					made++
				}
				if tc.waits && tc.words == "" {
					if out != note {
						t.Errorf("the firing answered %q, want the note", out)
					}
				} else if got := agyRefusedWith(t, out); got != tc.words {
					t.Errorf("the request was refused with %q, want %q", got, tc.words)
				}
				if got, err := b.state.made(); err != nil || got != made {
					t.Errorf("%d requests are counted (%v), want %d", got, err, made)
				}
				var stop agyStop
				switch {
				case tc.words == agyCapWords:
					stop = agyStop{Why: agyStopCap, Main: agyMain}
				case tc.words != "" && tc.rested:
					stop = agyStop{Why: agyStopOver, Main: agyMain}
				}
				if got := b.state.ended(); got != stop || (took == agyHolds) != (stop != agyStop{}) {
					t.Errorf("held %v, the run's script is told %+v, want %+v and a run that is ended held", took, got, stop)
				}
			})
		})
	}
}

// AN AGY FIRING HANDS ONLY A CHECKOUT CLONED SINCE THE RUN STARTED, its
// AGENTS.md, GEMINI.md and always-on rules in that order, each framed as
// 1.5.30 frames a root's rule (measured): every checkout the run started
// with is a root it loads itself, recorded by the launch, and a clone loads
// nothing until the next start (measured).
//
// A SUB-AGENT'S FIRING LEAVES IT TO THE MAIN AGENT'S, as a checkout is handed once.
//
// Mutations, each red: hand a started checkout; frame a file otherwise; hand it to a
// sub-agent.
func TestAnAgyFiringHandsOnlyACloneItsInstructions(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"early/.git/": "", "early/AGENTS.md": "EARLY"})
	spec := checkoutSpec{Instructions: append(names([]string{"AGENTS.md"}, []string{"GEMINI.md"}),
		instructionSlot{Tree: &instructionTree{Tree: ".agents/rules", Suffix: ".md", Form: formAgy}})}
	r.launchWith(t, spec, false)
	config := filepath.Join(r.state, "nested.json")
	r.add(t, map[string]string{"late/.git/": "", "late/AGENTS.md": "LATE-AGENTS", "late/GEMINI.md": "LATE-GEMINI",
		"late/.agents/rules/a.md": "---\ntrigger: always_on\n---\nLATE-RULE\n",
		"late/.agents/rules/b.md": "---\ntrigger: model_decision\n---\nNOT-LOADED\n"})
	var out, errs bytes.Buffer
	for _, id := range []string{agySub, agyMain} {
		if out.Len() > 0 {
			t.Fatalf("a sub-agent's firing was handed %q", out.String())
		}
		if code := runAgyNested(context.Background(), flags{config: config},
			strings.NewReader(agyAsks(t, id, 2, 5)), &out, &errs, os.Getenv); code != exitDone {
			t.Fatalf("the firing exited %d: %s", code, errs.String())
		}
	}
	var answer struct {
		Steps []struct {
			System struct {
				Message string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil || len(answer.Steps) != 1 {
		t.Fatalf("the firing answered %q (%v)", out.String(), err)
	}
	late := filepath.Join(r.workdir(t), "late")
	frame := func(file, text string) string {
		return "<RULE[" + filepath.Join(late, file) + "]>\n" + text + "\n</RULE[" + filepath.Join(late, file) + "]>"
	}
	want := strings.Join([]string{"Instructions of " + late + ", cloned during this turn:",
		frame("AGENTS.md", "LATE-AGENTS"), frame("GEMINI.md", "LATE-GEMINI"), frame(".agents/rules/a.md", "LATE-RULE\n")},
		"\n\n")
	if got := answer.Steps[0].System.Message; got != want {
		t.Errorf("the firing handed\n%q\nwant\n%q", got, want)
	}
}

// AN AGY RULE LOADS AS 1.5.30 LOADS ONE (measured, each row a file of the
// rules walk): always_on alone, read as YAML, its body as written.
//
// Mutation: read the trigger case-blind, or by line.
func TestAnAgyRuleLoadsAsAntigravityLoadsOne(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"---\ntrigger: always_on\n---\nA\n":                                  "A\n",
		"---\ntrigger: \"always_on\"\n---\nG\n":                              "G\n",
		"---\ndescription: x\ntrigger: always_on\nglobs: \"*.go\"\n---\nL\n": "L\n",
		"---\ntrigger: always_on  \n---\nM\n":                                "M\n",
		"---\r\ntrigger: always_on\r\n---\r\nQ\r\n":                          "Q\r\n",
		"B\n":                                    "",
		"---\ntrigger: model_decision\n---\nH\n": "",
		"---\nTrigger: always_on\n---\nI\n":      "",
		"---\ntrigger:always_on\n---\nK\n":       "",
		"---\ntrigger: glob\n---\nR\n":           "",
	} {
		got, ok := agyRule([]byte(raw), nil)
		if ok != (want != "") || string(got) != want {
			t.Errorf("%q loads %q (%v), want %q", raw, got, ok, want)
		}
	}
}
