package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A HELD RUN GOES ON AS ITS HARNESS HAS SOMETHING TO TELL ITS AGENT: Antigravity CLI
// hands a resting agent nothing, so the moment a command's end waits, or its notice
// that the command still runs, or a sub-agent's words, the hook lets go with an answer
// that changes nothing, says nothing of the engine's, and beats the turn agy opens. The
// engine is told of no change first, or it would take the work as over and end the run
// for good; it is told once the agent was, by a harness that tells its agent itself.
//
// Mutations, each red: read no message; let go for none but its commands; ask with the
// look that never lets go; tell the engine that nothing tells the agent; let go in
// silence; start no beat; keep the turns by the look that lets go; let no capped run go
// that has two steps left.
func TestAHeldAntigravityRunGoesOnAsItHasSomethingToTellItsAgent(t *testing.T) {
	t.Parallel()
	all := []string{agyCommandNo("2"), agyCommandNo("3"), agyCommandNo("4")}
	for name, tc := range map[string]struct {
		kind, from string
		capped     bool
	}{
		"finished":                      {kind: "finished", from: agyCommandNo("3")},
		"still running":                 {kind: "running", from: agyCommandNo("3")},
		"finished, with two steps left": {kind: "finished", from: agyCommandNo("3"), capped: true},
		"a sub-agent's words":           {kind: "running", from: agySub},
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
				go func() { done <- b.fire(t.Context(), rig.ask(e), b.stop) }()
				time.Sleep(20 * time.Minute)
				b.kept.waits(t, "m1", b.message(t, tc.kind, tc.from))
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
				b.kept.handed(t, "m1")
				left := all
				if tc.kind == "finished" {
					b.steps(t, 8)
					left = []string{agyCommandNo("2"), agyCommandNo("4")}
				}
				after := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				if out := b.fire(t.Context(), rig.ask(after), b.stop); out != "" {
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
// nothing, and its note opens the turn. A command that still runs is listed as before. The
// steps are those left as the end comes: a sub-agent spends them while its main agent rests.
//
// Mutations, each red: list an ended command as one that runs; leave it out unsaid;
// let go whatever ended the turn; let go whatever steps are left; count them once, as the
// agent rested.
func TestAnEndNoTurnIsOpenedOnIsTheEnginesToSay(t *testing.T) {
	t.Parallel()
	all, rest := []string{agyCommandNo("2"), agyCommandNo("3"), agyCommandNo("4")}, []string{agyCommandNo("2"), agyCommandNo("4")}
	for name, tc := range map[string]struct {
		kind                  string
		failed, capped, spent bool
		work, untold          []string
	}{
		"a command a signal killed":            {kind: "canceled", work: rest, untold: []string{agyCommandNo("3")}},
		"an end after a turn that failed":      {kind: "finished", failed: true, work: rest, untold: []string{agyCommandNo("3")}},
		"an end with one step left":            {kind: "finished", capped: true, work: rest, untold: []string{agyCommandNo("3")}},
		"an end, a step spent meanwhile":       {kind: "finished", spent: true, work: rest, untold: []string{agyCommandNo("3")}},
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
				if tc.spent {
					b.capped(t, 5, 3)
				}
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":300}`),
					told(`{"do":"say","say":"Your command ended.","said":1,"wait_seconds":300}`)}}
				done := make(chan string, 1)
				go func() { done <- b.fire(t.Context(), rig.ask(e), b.stop) }()
				time.Sleep(time.Minute)
				if tc.spent {
					write(t, b.state.fired(), strings.Repeat("\n", 4))
				}
				b.kept.waits(t, "m1", b.message(t, tc.kind, agyCommandNo("3")))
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

// A RUN IS HELD FOR ITS COMMANDS AND ITS SUB-AGENTS ALONE, on each release's own record: not
// for a timer or a cron beside them, nor for a daemon. One whose end waits for the agent is
// listed as ended, the agent told nothing of it, a sub-agent as a command is.
//
// Mutations, each red: hold a run for a job, or a daemon; leave out a sub-agent that ended,
// or list it as one at work; leave out one at work.
func TestARunIsHeldForItsCommandsAndSubagentsAlone(t *testing.T) {
	t.Parallel()
	const command = "echo BEGUN; sleep 231"
	for name, tc := range map[string]struct {
		run  string
		box  func(t *testing.T, r agyRun, first string)
		want func(main string, subs []agyChild) []heldWork
	}{
		"a command, a timer and a cron": {run: "rest", want: func(main string, _ []agyChild) []heldWork {
			return []heldWork{{ID: main + "/task-2", Kind: "shell", Name: command}}
		}},
		"a command that ended": {run: "rest", box: func(t *testing.T, r agyRun, _ string) {
			r.kept.waits(t, "m1", r.message(t, "canceled", r.main+"/task-2"))
		}, want: func(main string, _ []agyChild) []heldWork {
			return []heldWork{{ID: main + "/task-2", Kind: "shell", Name: command, untold: true}}
		}},
		"a command and two sub-agents": {run: "restsubs", want: func(main string, subs []agyChild) []heldWork {
			return []heldWork{{ID: main + "/task-4", Kind: "shell", Name: command},
				{ID: subs[0].id, Kind: "subagent"}, {ID: subs[1].id, Kind: "subagent"}}
		}},
		"a sub-agent that ended": {run: "restsubs", box: func(t *testing.T, r agyRun, first string) {
			r.said(t, first, agyTurn{Idle: true}, time.Second)
			r.kept.waits(t, "m1", `{"sender":"system","priority":"`+agyOpensTurn+`","content":"Subagent `+first+` has gone idle."}`)
		}, want: func(main string, subs []agyChild) []heldWork {
			return []heldWork{{ID: main + "/task-4", Kind: "shell", Name: command},
				{ID: subs[0].id, Kind: "subagent", untold: true}, {ID: subs[1].id, Kind: "subagent"}}
		}},
		"a daemon": {run: "daemon", want: func(string, []agyChild) []heldWork { return []heldWork{} }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, tc.run, func(t *testing.T, r agyRun) {
				r.before(t)
				r.replays(t)
				subs, err := r.kept.children()
				if err != nil {
					t.Fatal(err)
				}
				if tc.box != nil {
					var first string
					if len(subs) > 0 {
						first = subs[0].id
					}
					tc.box(t, r, first)
				}
				stop := r.fires[len(r.fires)-1]
				stop.FullyIdle = false // a daemon alone is no reason agy itself waits
				work, err := newAgyWatch(stop, r.f).look(t.Context())
				want := tc.want(r.main, subs)
				for i, w := range want {
					if w.Kind == "subagent" {
						want[i].Name = r.role(t, w.ID)
					}
				}
				if err != nil || !reflect.DeepEqual(work, want) {
					t.Errorf("the run is held for %+v (%v), want %+v", work, err, want)
				}
			})
		})
	}
}

// ONLY A WAITING MESSAGE AGY OPENS A TURN ON LETS A HELD RUN GO: one the agent has been
// handed, one below the priority a turn is opened on, and one not whole yet leave the run
// held for all it left.
//
// Mutations, each red: read every message, waiting or not; let go at any priority; fail
// the look on one not whole yet.
func TestOnlyAWaitingMessageAgyOpensATurnOnLetsAHeldRunGo(t *testing.T) {
	t.Parallel()
	for name, put := range map[string]func(t *testing.T, b agyBox){
		"handed over": func(t *testing.T, b agyBox) {
			b.kept.waits(t, "m1", b.message(t, "finished", agyCommandNo("3")))
			b.kept.handed(t, "m1")
		},
		"a lower priority": func(t *testing.T, b agyBox) {
			b.kept.waits(t, "m1", strings.Replace(b.message(t, "running", agyCommandNo("3")), agyOpensTurn, "MESSAGE_PRIORITY_NORMAL", 1))
		},
		"half written": func(t *testing.T, b agyBox) {
			whole := b.message(t, "finished", agyCommandNo("3"))
			b.kept.waits(t, "m1", whole[:len(whole)/2])
		},
		"a mark alone": func(t *testing.T, b agyBox) {
			write(t, filepath.Join(b.kept.messages(), "undelivered", "m1"), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			put(t, b)
			work, err := b.watch(t).asked(t.Context())
			if got := reported(work, 0); err != nil || len(got.Work) != 3 || len(got.Untold) != 0 {
				t.Errorf("the look is %v, untold %v (%v), want all three commands still running", workIDs(got.Work), got.Untold, err)
			}
		})
	}
}
