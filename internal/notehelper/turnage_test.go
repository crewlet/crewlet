package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// ages is each piece of work's age in a try, absent where the try says none.
func (e engineTry) ages() map[string]time.Duration {
	aged := map[string]time.Duration{}
	for _, w := range e.sent {
		if w.TurnAge != nil {
			aged[w.ID] = time.Duration(*w.TurnAge) * time.Millisecond
		}
	}
	return aged
}

// turnRig is a harness's run at rest twice: fire is its Stop hook, and grows is a
// second piece of work begun between the two.
type turnRig struct {
	f             flags
	fire          func(ctx context.Context, ask stopAsk) string
	grows         func()
	first, second string
}

func turnRigs(t *testing.T) map[string]func(t *testing.T) turnRig {
	t.Helper()
	cut := func(t *testing.T, name string, from, to int) string {
		return strings.Join(strings.SplitAfter(readFixture(t, name), "\n")[from:to], "")
	}
	return map[string]func(t *testing.T) turnRig{
		"claude": func(t *testing.T) turnRig {
			b := newClaudeBox(t)
			works := []string{"sub"}
			return turnRig{f: b.f, first: claudeSub, second: claudeShell, fire: func(ctx context.Context, ask stopAsk) string {
				b.works(works...)
				b.rests()
				return b.fire(ctx, ask, claudeStopInputOf(works...))
			}, grows: func() { b.blocks(); works = append(works, "shell") }}
		},
		"grok": func(t *testing.T) turnRig {
			b := newGrokBox(t)
			shell := `,{"id":"` + grokShellID + `","type":"shell","status":"running","description":"long sleep"}`
			stop := strings.Replace(b.stop, shell, "", 1)
			return turnRig{f: b.f, first: grokSub, second: grokShellID, fire: func(ctx context.Context, ask stopAsk) string {
				return b.fire(ctx, ask, stop)
			}, grows: func() { stop = b.stop }}
		},
		"muse": func(t *testing.T) turnRig {
			dir, session := t.TempDir(), "muse/1.4.25/hold-session.jsonl"
			f, main := hookFlags(t, dir), filepath.Join(dir, "session.jsonl")
			f.pointer = filepath.Join(dir, "count-record")
			write(t, f.config, "{}")
			write(t, f.pointer, main+"\n0\n")
			write(t, main, cut(t, session, 0, 6))
			write(t, filepath.Join(dir, "subagent", "01a287a5-6d6d-7c10-a994-a2c41d0d9802", "session.jsonl"),
				readFixture(t, "muse/1.4.25/hold-child.jsonl"))
			return turnRig{f: f, first: "01a287a5-6d43-70c3-b677-3b57b2ba19a8", second: "01a287a5-6e7b-7960-a73d-51a1976857cc",
				fire: func(ctx context.Context, ask stopAsk) string {
					var out bytes.Buffer
					museHook(ctx, f, strings.NewReader(`{"hook_event_name":"Stop"}`), &out, io.Discard,
						func(string) string { return "s" }, ask)
					return out.String()
				}, grows: func() { write(t, main, cut(t, session, 0, 8)) }}
		},
		"agy": func(t *testing.T) turnRig {
			dir, record := t.TempDir(), "agy/1.5.30/hold-transcript.jsonl"
			f, transcript := hookFlags(t, dir), filepath.Join(dir, "transcript.jsonl")
			write(t, f.config, "{}")
			write(t, transcript, cut(t, record, 0, 3))
			stop := strings.Replace(readFixture(t, "agy/1.5.30/hold-stop.json"), "@TRANSCRIPT@", transcript, 1)
			task := "d44c3fee-e20f-4880-95a7-df51d2f7a3e6/task-"
			return turnRig{f: f, first: task + "2", second: task + "4", fire: func(ctx context.Context, ask stopAsk) string {
				var out bytes.Buffer
				agyHook(ctx, f, strings.NewReader(stop), &out, io.Discard, hookEnv, ask)
				return out.String()
			}, grows: func() { write(t, transcript, cut(t, record, 0, 8)) }}
		},
	}
}

// WORK IS DATED BY THE TURN THAT STARTED IT, which opened as the last rest was left:
// what the run's first turn started goes undated, there being no choice before it, and
// stays so in every later rest; what the next one started has that turn's age, the same
// opening in each report of the rest.
//
// Mutations: the turns not kept as the hook leaves; old work taken for the new turn's;
// the age frozen at the rest's first look.
func TestARestsWorkIsDatedByTheTurnThatStartedIt(t *testing.T) {
	t.Parallel()
	for name, rig := range turnRigs(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := rig(t)
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"say","say":"Still at it?","said":1,"wait_seconds":600}`)}}
				if out := r.fire(t.Context(), (&stopRig{}).ask(e)); !strings.Contains(out, "Still at it?") {
					t.Fatalf("the first rest answered %q, want the engine's note", out)
				}
				if tries := e.all(); len(tries) != 1 || len(tries[0].sent) != 1 || tries[0].sent[0].ID != r.first ||
					len(tries[0].ages()) != 0 {
					t.Fatalf("the first rest reported %+v, want %s alone, undated", tries, r.first)
				}
				opened := time.Now()
				time.Sleep(20 * time.Second)
				r.grows()
				e = &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":30}`), told(claudeOver)}}
				ctx, over := context.WithTimeout(t.Context(), 5*time.Minute)
				defer over()
				r.fire(ctx, (&stopRig{}).ask(e))
				tries := e.all()
				if len(tries) < 2 {
					t.Fatalf("the second rest reported %d times, want its first report and the one due", len(tries))
				}
				for i, try := range tries {
					want := map[string]time.Duration{r.second: try.at.Sub(opened)}
					if got := try.ages(); !maps.Equal(got, want) {
						t.Errorf("report %d of the second rest dates %v, want %v and nothing of %s", i, got, want, r.first)
					}
				}
			})
		})
	}
}

// A NOTE TAKEN AT A REST OPENS A TURN, WHETHER THE ENGINE WAS ASKED OR NOT: the hook looks
// for a note beside its ask, so one that waits is handed over before the first report or
// after it, and what the agent then starts is that turn's.
//
// Mutations: the turns kept only by a hook that asked; only by one that did not.
func TestANoteTakenAtARestOpensATurn(t *testing.T) {
	t.Parallel()
	for name, asked := range map[string]bool{"nothing asked": false, "asked before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, notes := newClaudeBox(t), newBubbleNotes()
				write(t, b.f.config, heldTake)
				b.works("sub")
				b.rests()
				out := &onWrite{do: func() {}}
				if asked {
					time.AfterFunc(time.Minute, func() { notes.file("Use the release branch.") })
				} else {
					// NOTHING IS REPORTED OF A STREAM THAT CANNOT BE READ, and the note is
					// taken all the same: it is back by the time the hook leaves the rest.
					aside := b.f.stream + ".aside"
					move(t, b.f.stream, aside)
					out.do = func() { move(t, aside, b.f.stream) }
					notes.file("Use the release branch.")
				}
				e := &bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}}
				claudeHook(t.Context(), b.f, strings.NewReader(claudeStopInputOf("sub")), out, io.Discard,
					notes.on((&stopRig{}).ask(e)), claudeOthersWait)
				if !strings.Contains(out.out.String(), "Use the release branch.") || (len(e.all()) != 0) != asked {
					t.Fatalf("the hook answered %q and reported %d times, want the note, the engine asked: %v",
						out.out.String(), len(e.all()), asked)
				}
				opened := time.Now()
				time.Sleep(time.Minute)
				write(t, b.f.config, "{}")
				b.blocks()
				b.works("sub", "shell")
				b.rests()
				e = &bubbleEngine{answers: []engineAnswer{told(claudeOver)}}
				b.fire(t.Context(), (&stopRig{}).ask(e), claudeStopInputOf("sub", "shell"))
				tries := e.all()
				if len(tries) == 0 {
					t.Fatal("the next rest reported nothing")
				}
				if got, want := tries[0].ages(), (map[string]time.Duration{claudeShell: tries[0].at.Sub(opened)}); !maps.Equal(got, want) {
					t.Errorf("the next rest dates %v, want %v", got, want)
				}
			})
		})
	}
}

// onWrite is a hook's stdout that does do as the hook first answers.
type onWrite struct {
	do  func()
	out bytes.Buffer
}

func (w *onWrite) Write(p []byte) (int, error) {
	if w.out.Len() == 0 {
		w.do()
	}
	return w.out.Write(p)
}

// move renames the file at from.
func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Error(err)
	}
}

// A REST WHOSE WORK COULD NOT BE READ LEAVES THE NEXT TURN UNDATED: what ran beside it
// is not known, and would be taken for that turn's. What an earlier rest saw keeps its
// turn.
//
// Mutation: such a rest left as any other.
func TestARestThatReadNothingDatesNoWork(t *testing.T) {
	t.Parallel()
	at := time.UnixMilli(5_000)
	turns := hookTurns{Opened: 1_000}.left([]heldWork{{ID: "a"}}, true, at)
	if turns.of("a") != 1_000 || turns.of("b") != 5_000 {
		t.Fatalf("read, a is of %d and b of %d, want the turn that ended and the next", turns.of("a"), turns.of("b"))
	}
	turns = turns.left(nil, false, at.Add(time.Second))
	if turns.of("a") != 1_000 || turns.of("b") != 0 {
		t.Errorf("unread, a is of %d and b of %d, want its own turn and none", turns.of("a"), turns.of("b"))
	}
}

// A STOP HOOK ITS RUN OUTLIVED KEEPS NO TURN: the file would be the next job's.
//
// Mutation: kept whatever -asking names.
func TestAStopHookItsRunOutlivedKeepsNoTurn(t *testing.T) {
	t.Parallel()
	f := hookFlags(t, t.TempDir())
	f.asking, f.askingNonce = filepath.Join(filepath.Dir(f.say), "asking"), "n"
	write(t, f.asking, "another")
	none := func() hookLook { return func(context.Context) ([]heldWork, error) { return nil, nil } }
	stopAsk{}.leaves(t.Context(), f, none)
	if _, err := os.Stat(hookTurnsFile(f.say)); !os.IsNotExist(err) {
		t.Fatalf("outlived, the hook left its turns (%v)", err)
	}
	f.asking = ""
	stopAsk{}.leaves(t.Context(), f, none)
	if readHookTurns(f.say).Opened == 0 {
		t.Error("the run's own hook kept no turn")
	}
}

// THE AGE IS WHAT LEAVES THE BOX, reckoned as each report is sent: a repeat of the same
// report says more, and a box whose clock went back says just opened.
//
// Mutations: the instant sent; an age below zero.
func TestAReportSaysAnAgeAndNeverTheBoxsClock(t *testing.T) {
	t.Parallel()
	opened := time.UnixMilli(10_000)
	work := []heldWork{{ID: "a", Kind: "shell", Name: "make", TurnOpened: openedMS(opened.UnixMilli())}, {ID: "b", Kind: "shell"}}
	for after, want := range map[time.Duration]string{
		0:                       `[{"id":"a","kind":"shell","name":"make","turn_age_ms":0},{"id":"b","kind":"shell","name":""}]`,
		1500 * time.Millisecond: `[{"id":"a","kind":"shell","name":"make","turn_age_ms":1500},{"id":"b","kind":"shell","name":""}]`,
		-time.Second:            `[{"id":"a","kind":"shell","name":"make","turn_age_ms":0},{"id":"b","kind":"shell","name":""}]`,
	} {
		if got, err := json.Marshal(sentWork(work, opened.Add(after))); err != nil || string(got) != want {
			t.Errorf("%v on, the work goes out as %s (%v), want %s", after, got, err, want)
		}
	}
}

// A SHELL WHOSE END WAKES A SUB-AGENT IS SENT AS ONE, as a harness's script says it, and
// any other without a word of it.
//
// Mutations: drop it as the script's report is read, or as it is posted.
func TestAReportSaysWhichShellWakesASubAgent(t *testing.T) {
	t.Parallel()
	const work = `[{"id":"a","kind":"shell","name":"make","wakes":true},{"id":"b","kind":"shell","name":"top"}]`
	var said holdReport
	if err := json.Unmarshal([]byte(`{"work":`+work+`}`), &said); err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(sentWork(said.Work, time.UnixMilli(1))); err != nil || string(got) != work {
		t.Errorf("the work goes out as %s (%v), want %s", got, err, work)
	}
}

// AN OPENING THAT CANNOT BE READ LEAVES ITS OWN WORK UNDATED, and nothing else: the rest
// of the report is what the agent's question hangs on.
//
// Mutation: read the opening as a whole number.
func TestAnUnreadableOpeningLeavesItsWorkUndated(t *testing.T) {
	t.Parallel()
	var got holdReport
	if err := json.Unmarshal([]byte(`{"said":3,"work":[{"id":"a","kind":"shell","name":"make","turn_opened_ms":1700.75},
		{"id":"b","turn_opened_ms":"soon"},{"id":"c","turn_opened_ms":1e300},{"id":"d","turn_opened_ms":-5},{"id":"e","turn_opened_ms":null},
		{"id":"f","turn_opened_ms":{}},{"id":"g"},{"id":"h","turn_opened_ms":1800}]}`), &got); err != nil {
		t.Fatalf("the report is not read: %v", err)
	}
	ages := map[string]int64{}
	for _, w := range sentWork(got.Work, time.UnixMilli(2000)) {
		if w.TurnAge != nil {
			ages[w.ID] = *w.TurnAge
		}
	}
	if want := map[string]int64{"a": 300, "h": 200}; got.Said != 3 || len(got.Work) != 8 || !maps.Equal(ages, want) {
		t.Errorf("the report has %d pieces of work, dated %v, want 8 and %v", len(got.Work), ages, want)
	}
}

// DATING A LOOK'S WORK LEAVES THE LOOK'S OWN LIST AS IT WAS, so one that answers the same
// list twice, or while another reads it, says the same each time.
//
// Mutation: date the work in the list the look answered.
func TestDatingALooksWorkLeavesItsOwnListAlone(t *testing.T) {
	t.Parallel()
	own := []heldWork{{ID: "a", Kind: "shell"}, {ID: "b", Kind: "shell"}}
	look := func(context.Context) ([]heldWork, error) { return own, nil }
	got, err := hookTurns{Opened: 2000, Work: map[string]int64{"a": 1000}}.dated(look)(t.Context())
	if want := []heldWork{{ID: "a", Kind: "shell", TurnOpened: 1000}, {ID: "b", Kind: "shell", TurnOpened: 2000}}; err != nil ||
		!slices.Equal(got, want) {
		t.Errorf("the work is %+v (%v), want %+v", got, err, want)
	}
	if want := []heldWork{{ID: "a", Kind: "shell"}, {ID: "b", Kind: "shell"}}; !slices.Equal(own, want) {
		t.Errorf("the look's own list is %+v, want %+v as it was", own, want)
	}
}
