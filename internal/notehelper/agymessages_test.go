package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// agyConversation is the recorded Stop's conversation, whose three background
// commands (testdata/agy/1.5.30/hold-transcript.jsonl) are its tasks 2, 3 and 4.
const agyConversation = "d44c3fee-e20f-4880-95a7-df51d2f7a3e6"

// agyTask is the id of the recorded conversation's command n.
func agyTask(n string) string { return agyConversation + "/task-" + n }

// agyBox is a Stop hook's box holding the recorded conversation as Antigravity CLI
// lays one out: its transcript in `logs/`, its messages beside that.
type agyBox struct {
	f          flags
	stop       string
	transcript string
	messages   string
}

func newAgyBox(t *testing.T) agyBox {
	t.Helper()
	kept := filepath.Join(t.TempDir(), "brain", agyConversation, ".system_generated")
	b := agyBox{f: hookFlags(t, t.TempDir()), transcript: filepath.Join(kept, "logs", "transcript.jsonl"),
		messages: filepath.Join(kept, "messages")}
	b.stop = strings.ReplaceAll(readFixture(t, "agy/1.5.30/hold-stop.json"), "@TRANSCRIPT@", b.transcript)
	write(t, b.f.config, "{}")
	b.steps(t, 7)
	return b
}

// steps has the transcript hold the recorded one's first n lines: 7 as its agent
// first rested, 8 once it was handed task 3's end.
func (b agyBox) steps(t *testing.T, n int) {
	t.Helper()
	write(t, b.transcript, strings.Join(strings.SplitAfter(readFixture(t, "agy/1.5.30/hold-transcript.jsonl"), "\n")[:n], ""))
}

// message is the recorded message kind (testdata/agy/1.5.30/message-*.json) of the
// command sender.
func (b agyBox) message(t *testing.T, kind, sender string) string {
	t.Helper()
	return strings.NewReplacer("@TASK@", sender, "@CONVERSATION@", agyConversation).
		Replace(readFixture(t, "agy/1.5.30/message-"+kind+".json"))
}

// waits has text wait for the agent as the message id.
func (b agyBox) waits(t *testing.T, id, text string) {
	t.Helper()
	write(t, filepath.Join(b.messages, id+".json"), text)
	write(t, filepath.Join(b.messages, "undelivered", id), "")
}

// handed has agy hand its agent the message id.
func (b agyBox) handed(t *testing.T, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(b.messages, "undelivered", id)); err != nil {
		t.Fatal(err)
	}
}

// fire runs one firing of b's Stop hook on ask, and is its stdout.
func (b agyBox) fire(ctx context.Context, ask stopAsk) string {
	var out bytes.Buffer
	agyHook(ctx, b.f, strings.NewReader(b.stop), &out, io.Discard, hookEnv, ask)
	return out.String()
}

// workIDs is each piece of work a report lists.
func workIDs(work []heldWork) (out []string) {
	for _, w := range work {
		out = append(out, w.ID)
	}
	return out
}

// capped has b's run held to cap requests with made of them sent.
func (b *agyBox) capped(t *testing.T, limit, made int) {
	t.Helper()
	b.f.stepCap, b.f.stream, b.f.fired = limit, filepath.Join(t.TempDir(), "stream"), filepath.Join(t.TempDir(), "fired")
	write(t, b.f.stream, "")
	write(t, b.f.fired, strings.Repeat("\n", made))
}

// A HELD RUN GOES ON AS ITS HARNESS HAS SOMETHING TO TELL ITS AGENT: Antigravity CLI
// hands a resting agent nothing, so the moment a command's end waits, or its notice
// that the command still runs, the hook lets go with an answer that changes nothing,
// says nothing of the engine's, and beats the turn agy opens. The engine is told of
// no change first, or it would take the work as over and end the run for good; it is
// told once the agent was, by a harness that tells its agent itself.
//
// Mutations, each red: read no message; ask with the look that never lets go; tell
// the engine that nothing tells the agent; let go in silence; start no beat; keep
// the turns by the look that lets go; let no capped run go that has two steps left.
func TestAHeldAntigravityRunGoesOnAsItHasSomethingToTellItsAgent(t *testing.T) {
	t.Parallel()
	all := []string{agyTask("2"), agyTask("3"), agyTask("4")}
	for name, tc := range map[string]struct {
		kind   string
		capped bool
	}{
		"finished":                      {kind: "finished"},
		"still running":                 {kind: "running"},
		"finished, with two steps left": {kind: "finished", capped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, rig := newAgyBox(t), &stopRig{}
				if tc.capped {
					b.capped(t, 5, 3)
				}
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":3600}`)}}
				done := make(chan string, 1)
				go func() { done <- b.fire(t.Context(), rig.ask(e)) }()
				time.Sleep(20 * time.Minute)
				b.waits(t, "m1", b.message(t, tc.kind, agyTask("3")))
				came := time.Now()
				if out := cameWithin(t, done); out != agyLets {
					t.Errorf("the hook answered %q, want %q", out, agyLets)
				}
				if took := time.Since(came); took > 10*time.Second {
					t.Errorf("the hook let go %v after the message came, want within a look", took)
				}
				for _, try := range e.all() {
					if !reflect.DeepEqual(workIDs(try.report.Work), all) || !try.report.Tells || len(try.report.Untold) != 0 {
						t.Errorf("the engine was told of %v, untold %v, by a harness that tells its agent itself: %v; want %v, "+
							"nothing untold, by one that does", workIDs(try.report.Work), try.report.Untold, try.report.Tells, all)
					}
				}
				if readSaid(b.f.say) != 0 || !reflect.DeepEqual(rig.beats, []int{0}) {
					t.Errorf("said %d, beats %v: want no note of the engine's kept, and the turn beaten once",
						readSaid(b.f.say), rig.beats)
				}
				if readHookTurns(b.f.say).Opened == 0 {
					t.Error("the turn agy opens is kept as one nothing says the opening of, so work it starts goes undated")
				}
				b.handed(t, "m1")
				left := all
				if tc.kind == "finished" {
					b.steps(t, 8)
					left = []string{agyTask("2"), agyTask("4")}
				}
				after := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				if out := b.fire(t.Context(), rig.ask(after)); out != "" {
					t.Errorf("told to end once the agent had the message, the hook answered %q, want nothing", out)
				}
				if tries := after.all(); len(tries) != 1 || !reflect.DeepEqual(workIDs(tries[0].report.Work), left) {
					t.Errorf("the next Stop reported %+v, want %v once", tries, left)
				}
			})
		})
	}
}

// AN END NO TURN IS OPENED ON IS THE ENGINE'S TO SAY: Antigravity CLI tells of a
// command a signal killed only in the next turn something else opens, opens none after
// one that failed, and a turn opened with one step left would end an answered run at
// its cap. So the engine is told at once that the command ended with its agent told
// nothing, and its note opens the turn. A command that still runs is listed as before.
//
// Mutations, each red: list an ended command as one that runs; leave it out unsaid;
// let go whatever ended the turn; let go whatever steps are left.
func TestAnEndNoTurnIsOpenedOnIsTheEnginesToSay(t *testing.T) {
	t.Parallel()
	all, rest := []string{agyTask("2"), agyTask("3"), agyTask("4")}, []string{agyTask("2"), agyTask("4")}
	for name, tc := range map[string]struct {
		kind           string
		failed, capped bool
		work, untold   []string
	}{
		"a command a signal killed":            {kind: "canceled", work: rest, untold: []string{agyTask("3")}},
		"an end after a turn that failed":      {kind: "finished", failed: true, work: rest, untold: []string{agyTask("3")}},
		"an end with one step left":            {kind: "finished", capped: true, work: rest, untold: []string{agyTask("3")}},
		"still running, after one that failed": {kind: "running", failed: true, work: all},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, rig := newAgyBox(t), &stopRig{}
				if tc.failed {
					b.stop = strings.Replace(b.stop, `"terminationReason":"`+agySaidAll+`"`, `"terminationReason":"ERROR"`, 1)
				}
				if tc.capped {
					b.capped(t, 5, 4)
				}
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":300}`),
					told(`{"do":"say","say":"Your command ended.","said":1,"wait_seconds":300}`)}}
				done := make(chan string, 1)
				go func() { done <- b.fire(t.Context(), rig.ask(e)) }()
				time.Sleep(time.Minute)
				b.waits(t, "m1", b.message(t, tc.kind, agyTask("3")))
				came := time.Now()
				if out, want := cameWithin(t, done), `{"decision":"continue","reason":"Your command ended."}`; out != want {
					t.Errorf("the hook answered %q, want the engine's note %q", out, want)
				}
				if took := time.Since(came); len(tc.untold) > 0 && took > 10*time.Second {
					t.Errorf("the engine's note came %v after the command ended, want within a look", took)
				}
				tries := e.all()
				if len(tries) != 2 {
					t.Fatalf("the engine was told %d times, want at rest and once more", len(tries))
				}
				if got := tries[1].report; !reflect.DeepEqual(workIDs(got.Work), tc.work) || !reflect.DeepEqual(got.Untold, tc.untold) {
					t.Errorf("the engine was told of %v and untold %v, want %v and %v", workIDs(got.Work), got.Untold, tc.work, tc.untold)
				}
			})
		})
	}
}

// ONLY A MESSAGE THAT WAITS, OF A COMMAND THIS RUN LEFT, LETS A HELD RUN GO: one the
// agent has been handed, one of an earlier job's command or of nobody the run knows,
// one below the priority agy opens a turn on, and one not whole yet leave the run
// held for all it left.
//
// Mutations, each red: read every message, waiting or not; let go for any sender;
// let go at any priority; fail the look on one not whole yet.
func TestOnlyAWaitingMessageOfARunsCommandLetsItGo(t *testing.T) {
	t.Parallel()
	for name, put := range map[string]func(t *testing.T, b agyBox){
		"handed over": func(t *testing.T, b agyBox) {
			b.waits(t, "m1", b.message(t, "finished", agyTask("3")))
			b.handed(t, "m1")
		},
		"an earlier job's command": func(t *testing.T, b agyBox) {
			b.waits(t, "m1", b.message(t, "finished", agyTask("9")))
		},
		"a lower priority": func(t *testing.T, b agyBox) {
			b.waits(t, "m1", strings.Replace(b.message(t, "running", agyTask("3")), agyOpensTurn, "MESSAGE_PRIORITY_NORMAL", 1))
		},
		"half written": func(t *testing.T, b agyBox) {
			whole := b.message(t, "finished", agyTask("3"))
			b.waits(t, "m1", whole[:len(whole)/2])
		},
		"a mark alone": func(t *testing.T, b agyBox) {
			write(t, filepath.Join(b.messages, "undelivered", "m1"), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			put(t, b)
			work, err := newAgyWatch(b.transcript, false, "").asked(t.Context())
			if got := reported(work, 0); err != nil || len(got.Work) != 3 || len(got.Untold) != 0 {
				t.Errorf("the look is %v, untold %v (%v), want all three commands still running", workIDs(got.Work), got.Untold, err)
			}
		})
	}
}
