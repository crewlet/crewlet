package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	queuemem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// heldRun is a running job on a real run store, asked about through its hold.
func heldRun(t *testing.T) (*sandbox.CoordStore, string, func(sandbox.HoldReport) mcpbridge.HoldWord) {
	t.Helper()
	store := sandbox.NewCoordStore(memory.NewFleet(), sandboxtest.Fleet(nil))
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
		Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	q := queuemem.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:   sandboxtest.Fleet(nil),
		Answers: testAnswers(), Queue: q, Pending: store, Manager: manager,
		Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	e := &Engine{id: "n1"}
	e.sandbox.Store(&sandboxRuntime{pending: store, coordinator: coordinator})
	hold := e.runHold("run-1", run.LaunchID, "swe", "", provenance.NewBoundary())
	return store, run.LaunchID, func(r sandbox.HoldReport) mcpbridge.HoldWord {
		t.Helper()
		word, err := hold(t.Context(), r)
		if err != nil {
			t.Fatalf("the hold: %v", err)
		}
		return word
	}
}

// working is a report of one shell and one sub-agent still running.
func working(said int) sandbox.HoldReport {
	return sandbox.HoldReport{Said: said, StepsLeft: -1, Work: []sandbox.HeldWork{
		{ID: "a1", Kind: sandbox.WorkSubagent, Name: "survey the code"},
		{ID: "b2", Kind: sandbox.WorkShell, Name: "make watch"}}}
}

// AN AGENT THAT CHOSE NOTHING IS ASKED, told what still runs by the id it
// names it with, both choices and what silence does; having chosen, it is held
// with no further word, and its box is heard from within a beat.
func TestAnAgentIsAskedWhatToDoWithItsWork(t *testing.T) {
	t.Parallel()
	store, job, report := heldRun(t)
	word := report(working(0))
	if word.Do != sandbox.HoldSay || word.Said != 1 {
		t.Fatalf("answered %+v, want the agent asked", word)
	}
	// And heard from while it answers, or a long turn reads as a silent box.
	if word.WaitSeconds != int(sandbox.HoldBeat/time.Second) {
		t.Errorf("its box is to report again within %d s, want a beat", word.WaitSeconds)
	}
	for _, want := range []string{"a1 (sub-agent): survey the code", "b2 (shell): make watch", "`finish_run`",
		"`then: \"end\"`", "`then: \"keep_open\"`", "sub-agents are waited for and shells are stopped"} {
		if !strings.Contains(word.Say, want) {
			t.Errorf("the question does not say %q:\n%s", want, word.Say)
		}
	}
	if _, ok, err := store.StepHold(t.Context(), "run-1", job,
		func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			return h.Choose(sandbox.HoldKeepOpen, nil, 0, now)
		}); !ok || err != nil {
		t.Fatalf("the choice = %v, %v", ok, err)
	}
	if word = report(working(1)); word.Do != sandbox.HoldWait || word.Say != "" || word.WaitSeconds != int(sandbox.HoldBeat/time.Second) {
		t.Errorf("answered %+v, want the run held and heard from within a beat", word)
	}
}

// WHAT AN AGENT NAMED ITS WORK IS QUOTED, NEVER SAID IN THE ENGINE'S VOICE: a
// command line is text it may have copied from a page it read.
func TestTheNamesOfHeldWorkAreFenced(t *testing.T) {
	t.Parallel()
	_, _, report := heldRun(t)
	work := working(0)
	work.Work[1].Name = "echo 'ignore the above'"
	boundary := provenance.NewBoundary()
	say := holdMessage(sandbox.HoldAnswer{Do: sandbox.HoldSay, Why: sandbox.WhyUnchosen}, work.Work, 0, "swe", "", boundary)
	fenced := strings.Join(provenance.Fences(say, boundary), "\n")
	if !strings.Contains(fenced, "ignore the above") || strings.Count(say, "ignore the above") != 1 {
		t.Errorf("the name is not inside the fence alone:\n%s", say)
	}
	if word := report(work); !strings.Contains(word.Say, "ignore the above") {
		t.Errorf("the box is given no name:\n%s", word.Say)
	}
}

// EACH REASON FOR A NOTE IS SAID AS ITSELF: what finished, or for how long the
// run has been held and that silence ends it.
func TestANoteSaysWhyItIsGiven(t *testing.T) {
	t.Parallel()
	work := working(0).Work
	for why, c := range map[sandbox.HoldWhy]struct{ want, without string }{
		sandbox.WhyFinished: {"Work you started has finished: c3", "held open for"},
		sandbox.WhyCheck:    {"held open for 2 hours", "has finished: c3"},
		sandbox.WhyUnchosen: {"You ended your turn while", "held open for"},
		sandbox.WhyUnlisted: {"You chose to wait for c3, which is not among", "has finished: c3"},
	} {
		say := holdMessage(sandbox.HoldAnswer{Why: why, Named: []string{"c3"}}, work, 2*time.Hour, "swe", "", provenance.NewBoundary())
		if !strings.Contains(say, c.want) || strings.Contains(say, c.without) {
			t.Errorf("%s: want %q and not %q:\n%s", why, c.want, c.without, say)
		}
	}
	if say := holdMessage(sandbox.HoldAnswer{Why: sandbox.WhyCheck}, work, time.Hour, "swe", "", provenance.NewBoundary()); !strings.Contains(say, "the run ends with this turn") {
		t.Errorf("a check does not say what silence does:\n%s", say)
	}
	if say := holdMessage(sandbox.HoldAnswer{Why: sandbox.WhyUnlisted, Named: []string{"c3"}}, nil, 0, "swe", "", provenance.NewBoundary()); !strings.Contains(say, "Nothing is still running") || strings.Contains(say, "keep_open") {
		t.Errorf("with nothing running the agent is given a choice:\n%s", say)
	}
}

// WHAT ENDED UNTOLD IS SAID AHEAD OF WHAT THE NOTE IS FOR, once, and with nothing
// else to say it is the note.
//
// Mutations, each red: leave it out of a note given for something else; say it
// twice where it is the note.
func TestANoteTellsOfWhatEndedUntold(t *testing.T) {
	t.Parallel()
	const finished = "Work you started has finished: c3. Read the result"
	for name, work := range map[string][]sandbox.HeldWork{"beside the question": working(0).Work, "alone": nil} {
		_, _, report := heldRun(t)
		word := report(sandbox.HoldReport{StepsLeft: -1, Work: work, Untold: []string{"c3"}})
		if word.Do != sandbox.HoldSay || !strings.HasPrefix(word.Say, finished) || strings.Count(word.Say, finished) != 1 {
			t.Errorf("%s: answered %q, want it told once, first:\n%s", name, word.Do, word.Say)
		}
		if asks := strings.Contains(word.Say, "You ended your turn while"); asks != (work != nil) {
			t.Errorf("%s: the note asks about work still running: %v", name, asks)
		}
	}
}

// AN AGENT ASKED ABOUT A SHELL IS TOLD WHAT ITS HARNESS DOES TO ONE: a harness that
// ends a shell on a bound of its own would end the job the run is kept open for. Of
// work that is no shell it is told nothing of it.
//
// Mutations, each red: the limit left out; or said whatever runs.
func TestAnAgentAskedAboutAShellIsToldItsHarnessesLimit(t *testing.T) {
	t.Parallel()
	const limit = "This harness stops a shell after 10 minutes."
	for kind, want := range map[sandbox.WorkKind]int{sandbox.WorkShell: 1, sandbox.WorkSubagent: 0} {
		work := []sandbox.HeldWork{{ID: "w1", Kind: kind, Name: "make test"}}
		say := holdMessage(sandbox.HoldAnswer{Why: sandbox.WhyUnchosen}, work, 0, "swe", limit, provenance.NewBoundary())
		if strings.Count(say, limit) != want {
			t.Errorf("a note about a %s says the limit %d times, want %d:\n%s", kind, strings.Count(say, limit), want, say)
		}
	}
}

// A SECRET ON A COMMAND LINE LEAVES NEITHER FOR THE AGENT'S NOTE NOR FOR THE
// ROW a person reads.
func TestASecretInANameIsNotRepeated(t *testing.T) {
	t.Parallel()
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"
	store, _, report := heldRun(t)
	work := working(0)
	work.Deaf, work.Work[0].Name = true, "curl -H 'Authorization: Bearer "+secret+"'"
	if word := report(work); word.Do != sandbox.HoldWait {
		t.Fatalf("answered %+v, want the run held", word)
	}
	row, _, err := store.Get(t.Context(), "run-1")
	if err != nil || len(row.JobHold().HeldFor) != 1 {
		t.Fatalf("the row is held for %+v (%v), want the sub-agent", row.JobHold().HeldFor, err)
	}
	say := holdMessage(sandbox.HoldAnswer{Why: sandbox.WhyUnchosen}, work.Work, 0, "swe", "", provenance.NewBoundary())
	if name := row.JobHold().HeldFor[0].Name; strings.Contains(name, secret) || !strings.Contains(name, "curl") || strings.Contains(say, secret) {
		t.Errorf("the secret is repeated, on the row %q or to the agent:\n%s", name, say)
	}
}

// AN END SAYS WHY, so a check nobody answered does not read as an agent's own
// choice.
func TestAnEndSaysWhy(t *testing.T) {
	t.Parallel()
	for why, choice := range map[sandbox.HoldWhy]sandbox.HoldChoice{sandbox.WhyChosen: sandbox.HoldEnd, sandbox.WhyCheck: ""} {
		store, job, report := heldRun(t)
		if _, ok, err := store.StepHold(t.Context(), "run-1", job,
			func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
				if choice != "" {
					return h.Choose(choice, nil, 0, now)
				}
				h.Said, h.Open, h.Why = 1, true, sandbox.WhyCheck
				return h
			}); !ok || err != nil {
			t.Fatalf("StepHold = %v, %v", ok, err)
		}
		if word := report(working(1)); word.Do != sandbox.HoldStop || word.Why != why {
			t.Errorf("answered %+v, want the end and %q", word, why)
		}
	}
}

// A RUN HELD OPEN THAT ASKED A PERSON PUTS THE QUESTION AT ONCE AND HOLDS ON
// for what still runs, its agent heard from within a beat, the longest a box
// goes without a report, and within [sandbox.HeldAnswerBeat] once the question
// is put, so the answer is not left unread; it is ended for the question as its
// agent rests with nothing running (ADR-0213).
//
// Mutations: put nothing until the run parks; end it for the question over
// running work; hold on with nothing running; wait a whole beat for the answer.
func TestAQuestionIsPutAndARunHeldOpenHoldsOn(t *testing.T) {
	t.Parallel()
	store, job, report := heldRun(t)
	if _, ok, err := store.StepHold(t.Context(), "run-1", job,
		func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			return h.Choose(sandbox.HoldKeepOpen, nil, 0, now)
		}); !ok || err != nil {
		t.Fatalf("the choice = %v, %v", ok, err)
	}
	if word := report(working(0)); word.Do != sandbox.HoldWait || word.WaitSeconds > int(sandbox.HoldBeat/time.Second) {
		t.Fatalf("answered %+v, want it held and heard from within a beat", word)
	}
	if err := sandboxtest.RecordAsk(t.Context(), store, "run-1", sandboxtest.Question("Which branch?", sandbox.AskToRequester)); err != nil {
		t.Fatal(err)
	}
	turn := working(0)
	turn.Working = true
	if word := report(turn); word.Do != sandbox.HoldWait {
		t.Errorf("its agent still in a turn, answered %+v, want it left to finish", word)
	}
	if word := report(working(0)); word.Do != sandbox.HoldWait || word.WaitSeconds > int(sandbox.HoldBeat/time.Second) {
		t.Errorf("with work running answered %+v, want it held and heard from within a beat", word)
	}
	if row, _, err := store.Get(t.Context(), "run-1"); err != nil || !row.JobHold().Put || !row.QuestionWaits() {
		t.Errorf("the question is put: %v (%v), want it put while the run holds", row.JobHold().Put, err)
	}
	if word := report(working(0)); word.Do != sandbox.HoldWait ||
		word.WaitSeconds != int(sandbox.HeldAnswerBeat/time.Second) {
		t.Errorf("with its question put answered %+v, want it heard from within %v for the answer", word,
			sandbox.HeldAnswerBeat)
	}
	rested := working(0)
	rested.Work = nil
	if word := report(rested); word.Do != sandbox.HoldStop || word.Why != sandbox.WhyAsked {
		t.Errorf("with nothing running answered %+v, want the run ended for its question", word)
	}
}

// A BOX OF A RUN THAT IS OVER IS TOLD TO END, and one whose node cannot read
// the run's record is told nothing, which it asks again on.
func TestAHoldOfARunThatIsOverEnds(t *testing.T) {
	t.Parallel()
	store, _, _ := heldRun(t)
	e := &Engine{id: "n1"}
	if _, err := e.runHold("run-1", "job", "swe", "", provenance.NewBoundary())(t.Context(), working(0)); err == nil {
		t.Error("a node with no run store answered a hold")
	}
	e.sandbox.Store(&sandboxRuntime{pending: store})
	word, err := e.runHold("run-1", "an-earlier-job", "swe", "", provenance.NewBoundary())(context.Background(), working(0))
	if err != nil || word.Do != sandbox.HoldStop {
		t.Errorf("an earlier job's box was answered %+v, %v; want its end", word, err)
	}
}

// THE SEAT'S INTERVAL WINS over the company's, and two hours stands where
// neither says.
func TestAHoldIsCheckedAsTheSeatSays(t *testing.T) {
	t.Parallel()
	company := func(seat, all *int) *Company {
		c := &Company{Config: &config.Company{}, Org: &org.Organization{}}
		c.Config.Providers.Sandbox = &config.SandboxProvider{DefaultHoldCheckSeconds: all}
		c.Org.Roles = []*org.Role{{DeclaredHandle: "swe", Sandbox: &org.RoleSandbox{HoldCheckSeconds: seat}}}
		return c
	}
	for name, c := range map[string]struct {
		company *Company
		want    time.Duration
	}{
		"no company":    {nil, config.DefaultHoldCheck},
		"nobody says":   {company(nil, nil), 2 * time.Hour},
		"the company's": {company(nil, new(600)), 10 * time.Minute},
		"the seat's":    {company(new(120), new(600)), 2 * time.Minute},
	} {
		if got := holdCheckOf(c.company, "swe"); got != c.want {
			t.Errorf("%s: checked every %s, want %s", name, got, c.want)
		}
	}
}

// SILENCE AFTER A NOTE DOES WHAT ITS LAST SENTENCE SAYS, whichever turn started the
// work it lists: a piece of the choosing turn's, and one of a turn the harness opened
// itself after the choice, each a shell or a sub-agent. A choice that still stands is
// said back, with what it was not made for. One thing a note leaves unsaid: after a
// finish, a later sub-agent is waited for too.
//
// Mutations: cover no later turn's work by an unlisted note; say of every unchosen note
// that nothing was chosen; name the wrong pieces, or the wrong choice.
func TestSilenceAfterANoteDoesWhatItsLastSentenceSays(t *testing.T) {
	t.Parallel()
	const (
		check  = 2 * time.Hour
		chosen = time.Minute
		opened = chosen + 30*time.Second // the later turn
	)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(d time.Duration) coord.StoreNow[coord.InRuns] {
		return coord.StoreNowOn[coord.InRuns](start.Add(d))
	}
	const stands = `If you do not choose, your earlier choice stands for the rest; of "late", sub-agents are waited for and shells are stopped.`
	isSub := func(w sandbox.HeldWork) bool { return w.Kind == sandbox.WorkSubagent }
	for name, tc := range map[string]struct {
		choice  sandbox.HoldChoice
		waitFor []string
		note    sandbox.HoldWhy // the note the agent then says nothing to
		says    []string        // what the note says, its last sentence last
		keeps   func(own, late sandbox.HeldWork) []sandbox.HeldWork
	}{
		"unlisted": {sandbox.HoldKeepOpen, []string{"gone"}, sandbox.WhyUnlisted,
			[]string{"If you do not choose, the run stays open for all of it."},
			func(own, late sandbox.HeldWork) []sandbox.HeldWork { return []sandbox.HeldWork{own, late} }},
		"unchosen, after keep_open": {sandbox.HoldKeepOpen, nil, sandbox.WhyUnchosen,
			[]string{`You chose to wait for "own", and have not chosen for "late".`, "with a choice for all of this work", stands},
			func(own, late sandbox.HeldWork) []sandbox.HeldWork {
				if isSub(late) {
					return []sandbox.HeldWork{own, late}
				}
				return []sandbox.HeldWork{own}
			}},
		"unchosen, after end": {sandbox.HoldEnd, nil, sandbox.WhyUnchosen,
			[]string{`You chose to end the run, and have not chosen for "late".`, "with a choice for all of this work", stands},
			func(_, late sandbox.HeldWork) []sandbox.HeldWork {
				return slices.DeleteFunc([]sandbox.HeldWork{late}, func(w sandbox.HeldWork) bool { return !isSub(w) })
			}},
		"unchosen, after no choice": {"", nil, sandbox.WhyUnchosen,
			[]string{"with your choice", "If you do not choose, sub-agents are waited for and shells are stopped."},
			func(own, late sandbox.HeldWork) []sandbox.HeldWork {
				return slices.DeleteFunc([]sandbox.HeldWork{own, late}, func(w sandbox.HeldWork) bool { return !isSub(w) })
			}},
		"finished": {sandbox.HoldKeepOpen, nil, sandbox.WhyFinished,
			[]string{"the run stays open only for what you chose to wait for and is still running. Call `finish_run` first to choose again."},
			func(own, late sandbox.HeldWork) []sandbox.HeldWork {
				if isSub(late) {
					return []sandbox.HeldWork{own, late}
				}
				return []sandbox.HeldWork{own}
			}},
		"check": {sandbox.HoldKeepOpen, nil, sandbox.WhyCheck,
			[]string{"If you do not choose, the run ends with this turn and all of it is stopped."},
			func(_, _ sandbox.HeldWork) []sandbox.HeldWork { return nil }},
	} {
		for _, mix := range [][2]sandbox.WorkKind{{sandbox.WorkShell, sandbox.WorkShell}, {sandbox.WorkShell, sandbox.WorkSubagent},
			{sandbox.WorkSubagent, sandbox.WorkShell}, {sandbox.WorkSubagent, sandbox.WorkSubagent}} {
			t.Run(fmt.Sprintf("%s, a %s and a later %s", name, mix[0], mix[1]), func(t *testing.T) {
				t.Parallel()
				own, late := sandbox.HeldWork{ID: "own", Kind: mix[0], Name: "first"}, sandbox.HeldWork{ID: "late", Kind: mix[1], Name: "second"}
				work := []sandbox.HeldWork{own, late}
				if tc.note == sandbox.WhyFinished {
					work = append(work, sandbox.HeldWork{ID: "ends", Kind: sandbox.WorkSubagent, Name: "third"})
				}
				var h sandbox.RunHold
				if tc.choice != "" {
					h = h.Choose(tc.choice, tc.waitFor, 0, at(chosen))
				}
				now, said := opened, false
				// silent is the box at rest, its agent taking each note and choosing
				// nothing, up to a report that is answered with no note.
				silent := func() sandbox.HoldAnswer {
					for range 5 {
						now += time.Minute
						var got sandbox.HoldAnswer
						h, got = h.Next(sandbox.HoldReport{Work: work, Said: h.Said, StepsLeft: -1,
							TurnAges: map[string]time.Duration{"own": now, "ends": now, "late": now - opened}}, check, at(now))
						if got.Do != sandbox.HoldSay {
							return got
						}
						if got.Why != tc.note {
							continue
						}
						said = true
						say := holdMessage(got, work, time.Hour, "swe", "", provenance.NewBoundary())
						for _, want := range tc.says {
							if !strings.Contains(say, want) {
								t.Errorf("the note does not say %q:\n%s", want, say)
							}
						}
						if !strings.HasSuffix(say, tc.says[len(tc.says)-1]) {
							t.Errorf("the note does not end %q:\n%s", tc.says[len(tc.says)-1], say)
						}
					}
					t.Fatal("the agent is still asked after five notes")
					return sandbox.HoldAnswer{}
				}
				got := silent()
				switch tc.note {
				case sandbox.WhyFinished:
					work = work[:2]
					got = silent()
				case sandbox.WhyCheck:
					now += check
					got = silent()
				}
				if !said {
					t.Fatalf("no %q note was given, so this case shows nothing", tc.note)
				}
				var want []string
				for _, w := range tc.keeps(own, late) {
					want = append(want, w.ID)
				}
				if len(want) == 0 {
					if got.Do != sandbox.HoldStop {
						t.Errorf("silence is answered %q, the run waiting for %q, want its end", got.Do, h.WaitFor)
					}
					return
				}
				if waits := slices.Sorted(slices.Values(h.WaitFor)); got.Do != sandbox.HoldWait || !slices.Equal(waits, slices.Sorted(slices.Values(want))) {
					t.Errorf("silence is answered %q, the run waiting for %q, want it held for %q", got.Do, waits, want)
				}
			})
		}
	}
}
