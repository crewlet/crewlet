package executordomain_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// again applies ht under call and fails the test unless it is answered as an
// apply that had landed already.
func again(t *testing.T, w *executordomain.Writer, call executordomain.Call,
	ht executordomain.HarnessTurn) executordomain.HarnessResult {

	t.Helper()
	res, err := w.ApplyHarnessTurn(t.Context(), call, ht)
	if err != nil || res.Outcome != statelog.OutcomeApplied || !res.Collapsed {
		t.Fatalf("the apply asked again answered (%+v, %v); want it collapsed", res, err)
	}
	return res
}

// AN APPLY ASKED AGAIN WRITES NOTHING OVER WHAT A PERSON DID SINCE, whether or
// not its first copy changed a file: its operation is held either way, and it
// answers what that copy left out, not what a second plan would.
//
// Mutations, each red: publish nothing for an apply that changes no file; mint
// the second apply's operation afresh.
func TestAnApplyAskedAgainLandsOnce(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]bool{"the first copy wrote the file": false,
		"the first copy found the file as the turn left it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			ht, call := turnOf(newTurnID(), memory("memory/a.md", nil, some("A"))), engineCall()
			if stored { // and leaves nothing out, so its first copy has nothing at all to record
				applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("A"))))
			} else {
				ht.LeftOut.Add("memory/z.bin", executorkeep.LeftNotText)
			}
			if _, err := w.ApplyHarnessTurn(t.Context(), call, ht); err != nil {
				t.Fatal(err)
			}
			if _, err := w.RemoveHarnessFile(t.Context(), engineCall(), "ana", "claude-code", "memory/a.md", nil); err != nil {
				t.Fatal(err)
			}
			res := again(t, w, call, ht)
			if f, ok := fileIn(harnessSet(t, n), "memory/a.md"); ok {
				t.Errorf("the apply asked again brought back the file a person deleted: %+v", f)
			}
			if !slices.Equal(res.LeftOut.Files, ht.LeftOut.Files) {
				t.Errorf("it answers %+v left out, want the first copy's %+v", res.LeftOut.Files, ht.LeftOut.Files)
			}
			if takes := leftOuts(t, n); !stored && len(takes) != 1 {
				t.Errorf("told twice, the set names it %d times, want once", len(takes))
			}
		})
	}
}

// lostTo is a node's set where turn ht's change of memory/a.md loses to
// another turn's, and its change of a long index lands beside another's line:
// ht, and what an apply of it leaves out.
func lostTo(t *testing.T, seeded, w *executordomain.Writer, seedApplied func()) (executordomain.HarnessTurn,
	[]executorkeep.LeftOut) {

	t.Helper()
	idx := "- memory/a.md " + strings.Repeat("a", executordomain.HarnessInlineMaxBytes) + "\n"
	applyTurn(t, seeded, turnOf(newTurnID(), index(nil, some(idx)), memory("memory/a.md", nil, some("A"))))
	seedApplied()
	applyTurn(t, w, turnOf(newTurnID(), index(some(idx), some(idx+"- memory/x.md about x\n")),
		memory("memory/a.md", some("A"), some("A, another turn's"))))
	const mine = "A, this turn's own"
	return turnOf(newTurnID(), index(some(idx), some(idx+"- memory/y.md about y\n")),
			memory("memory/a.md", some("A"), some(mine))),
		[]executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftChangedMeanwhile, Size: int64(len(mine))}}
}

// AN APPLY WHOSE FIRST COPY LANDED BETWEEN ITS SNAPSHOT AND ITS PUBLISH ANSWERS
// THAT COPY'S LEFT-OUTS. Node b plans the second copy on a set where neither
// the turn's rival nor its first copy has landed, so its own plan loses
// nothing; the first copy, on node a, lost memory/a.md.
//
// Mutations, each red: answer the second copy's plan; read what the set holds
// before the publish.
func TestAnApplyLandedSinceItsSnapshotAnswersTheFirstCopysLeftOuts(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	onA, onB := harnessWriter(t, a, objects), harnessWriter(t, b, objects)
	ht, want := lostTo(t, onA, onA, b.drain)
	call := engineCall()
	first, err := onA.ApplyHarnessTurn(t.Context(), call, ht)
	if err != nil || !slices.Equal(first.LeftOut.Files, want) {
		t.Fatalf("the first copy answered (%+v, %v); want %+v left out", first, err, want)
	}
	if f, _ := fileIn(harnessSet(t, b), "memory/a.md"); f.Content != "A" {
		t.Fatalf("node b already holds %q, so the second copy would not be planned behind the first", f.Content)
	}
	if res := again(t, onB, call, ht); !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the second copy answers %+v left out, want the first's %+v", res.LeftOut.Files, want)
	}
}

// errUnopened is an object store's refusal to open a file.
var errUnopened = errors.New("the object did not open")

// unopened is a store whose files do not open.
type unopened struct{ executordomain.HarnessObjects }

func (unopened) OpenHarnessFile(context.Context, executordomain.HarnessFile) (string, error) {
	return "", errUnopened
}

// AN APPLY THAT CANNOT BE PLANNED AGAIN IS STILL ANSWERED AS LANDED WHERE IT
// HAD: its index is merged onto a stored copy whose object no longer opens. One
// that never landed answers the plan's own error, and publishes nothing.
//
// Mutations, each red: answer the plan's error without asking the ledger;
// answer every failed plan as landed; yield only where a plan is made.
func TestAnApplyItCannotPlanAgainIsAnsweredFromTheLedger(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w, blind := harnessWriter(t, n, objects), harnessWriter(t, n, unopened{objects})
	ht, want := lostTo(t, w, w, func() {})

	call := engineCall()
	if res, err := blind.ApplyHarnessTurn(t.Context(), call, ht); !errors.Is(err, errUnopened) {
		t.Fatalf("an apply that never landed answered (%+v, %v); want the plan's own error", res, err)
	}
	first, err := w.ApplyHarnessTurn(t.Context(), call, ht)
	if err != nil || first.Collapsed || !slices.Equal(first.LeftOut.Files, want) {
		t.Fatalf("the first copy answered (%+v, %v); want it landed with %+v left out", first, err, want)
	}
	if res := again(t, blind, call, ht); !slices.Equal(res.LeftOut.Files, want) || res.Position != first.Position {
		t.Errorf("the second copy answers %+v left out at %v, want the first's %+v at %v", res.LeftOut.Files,
			res.Position, want, first.Position)
	}

	yields := ht
	yields.Unless = call.OpID
	if res, err := blind.ApplyHarnessTurn(t.Context(), engineCall(), yields); err != nil || !res.Yielded ||
		!slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("an apply that yields to the landed one answered (%+v, %v), want it yielding with %+v left out", res,
			err, want)
	}
}

// AN APPLY YIELDS TO THE OPERATION IT NAMES ONCE THAT HAS LANDED, whichever was
// asked first: it publishes nothing, so the set's word on the turn stays the
// landed one's, and answers it, still after a later turn's clean apply. Until
// then it lands as any other. One that yields to an operation that left nothing
// out answers nothing.
//
// Mutations, each red: publish without asking the ledger; ask it only in the
// decision, which a held copy never reaches; answer the set's newest row, or
// the apply's own names where the set keeps none.
func TestAnApplyYieldsToTheOperationItNamesOnceThatLanded(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	turn := newTurnID()
	call, finalCall := takesOf(turn)
	untaken := turnOf(turn)
	untaken.LeftOut.Add("memory", executorkeep.LeftUntaken)
	untaken.Unless = finalCall.OpID
	final := turnOf(turn, memory("memory/a.md", nil, some("A")))
	final.LeftOut.Add("memory/z.bin", executorkeep.LeftNotText)

	first, err := w.ApplyHarnessTurn(t.Context(), call, untaken)
	if err != nil || first.Yielded || !slices.Equal(first.LeftOut.Files, untaken.LeftOut.Files) {
		t.Fatalf("before the other landed it answered (%+v, %v), want it applied", first, err)
	}
	if _, err = w.ApplyHarnessTurn(t.Context(), finalCall, final); err != nil {
		t.Fatal(err)
	}
	yields := func(asked executordomain.Call, want []executorkeep.LeftOut) {
		t.Helper()
		res, err := w.ApplyHarnessTurn(t.Context(), asked, untaken)
		if err != nil || !res.Yielded || !slices.Equal(res.LeftOut.Files, want) {
			t.Errorf("once the other landed it answered (%+v, %v), want it yielding with %v left out", res, err, want)
		}
	}
	yields(call, final.LeftOut.Files)         // its own copy landed too
	yields(engineCall(), final.LeftOut.Files) // it never landed
	if left := oneLeftOut(t, n); !slices.Equal(left.Files, final.LeftOut.Files) {
		t.Errorf("the set names %+v left out, want the landed take's %+v", left, final.LeftOut.Files)
	}
	clean, later := engineCall(), turnOf(newTurnID(), memory("memory/b.md", nil, some("B")))
	if _, err = w.ApplyHarnessTurn(t.Context(), clean, later); err != nil {
		t.Fatal(err)
	}
	yields(engineCall(), final.LeftOut.Files)
	untaken.Unless = clean.OpID
	yields(engineCall(), nil)
}

// takesOf is one job's two takes of turn, as the engine mints them: the read of
// a job still running, and the one after its last request, both at its launch's
// instant.
func takesOf(turn string) (untaken, final executordomain.Call) {
	at := time.Now()
	of := func(state executorkeep.TakeState) executordomain.Call {
		c := engineCall()
		c.OpID = executordomain.HarnessApplyOpID(at, "ana", "claude-code", turn, "launch-1", state)
		return c
	}
	return of(executorkeep.TakeUntaken), of(executorkeep.TakeFinal)
}

// A JOB HAS ONE WORD ON A SET, ITS LAST TAKE'S: what a read of the job still
// running named goes once its final take lands, though that left nothing out,
// while another job of the same turn keeps its own.
//
// Mutations, each red: keep a job's earlier row; drop it only where the final
// take leaves something out; drop a row by its turn alone.
func TestAJobsLastTakeIsItsOneWordOnTheSet(t *testing.T) {
	t.Parallel()
	for name, left := range map[string]string{"the final take leaves nothing out": "",
		"it leaves a file out": "memory/z.bin"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			earlier := turnOf(turn)
			earlier.LeftOut.Add("memory/job-1.bin", executorkeep.LeftNotText)
			first := engineCall()
			first.OpID = executordomain.HarnessApplyOpID(time.Now().Add(-time.Hour), "ana", "claude-code", turn,
				"launch-0", executorkeep.TakeFinal)
			untakenCall, finalCall := takesOf(turn)
			untaken, final := turnOf(turn), turnOf(turn)
			untaken.LeftOut.Add("memory", executorkeep.LeftUntaken)
			want := [][]executorkeep.LeftOut{earlier.LeftOut.Files}
			if left != "" {
				final.LeftOut.Add(left, executorkeep.LeftNotText)
				want = slices.Insert(want, 0, final.LeftOut.Files)
			}
			for _, take := range []struct {
				call executordomain.Call
				turn executordomain.HarnessTurn
			}{{first, earlier}, {untakenCall, untaken}, {finalCall, final}} {
				if _, err := w.ApplyHarnessTurn(t.Context(), take.call, take.turn); err != nil {
					t.Fatal(err)
				}
			}
			var got [][]executorkeep.LeftOut
			for _, take := range leftOuts(t, n) {
				got = append(got, take.Files)
			}
			if !slices.EqualFunc(got, want, slices.Equal) {
				t.Errorf("the set names %+v; want %+v", got, want)
			}
		})
	}
}

// A FINAL TAKE THAT LEFT A PLACE UNTAKEN IS FINAL ALL THE SAME: its other files
// land, what it removed is held, and the job's take that read nothing yields to
// it, whichever is asked first. The reason a file is left out for never says
// which take it is ([executorkeep.TakeState]).
//
// Mutations, each red: drop the files of a turn that names a place untaken; hold
// none of its removals.
func TestAFinalTakeThatLeftAPlaceUntakenKeepsItsOtherFiles(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]bool{"the final take first": false, "the final take last": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/old.md", nil, some("old"))))
			turn := newTurnID()
			untakenCall, finalCall := takesOf(turn)
			final := leaving(turnOf(turn, memory("memory/a.md", nil, some("A")), memory("memory/old.md", some("old"), nil)),
				"memory/behind", executorkeep.LeftUntaken)
			none := leaving(turnOf(turn), "memory", executorkeep.LeftUntaken)
			none.Unless = finalCall.OpID
			want := []executorkeep.LeftOut{{Path: "memory/behind", Why: executorkeep.LeftUntaken},
				{Path: "memory/old.md", Why: executorkeep.LeftRemovalHeld}}

			if last {
				if res, err := w.ApplyHarnessTurn(t.Context(), untakenCall, none); err != nil || res.Yielded {
					t.Fatalf("a take that read nothing answered (%+v, %v) before the final one, want it applied", res, err)
				}
			}
			res, err := w.ApplyHarnessTurn(t.Context(), finalCall, final)
			if err != nil || res.Yielded || !slices.Equal(byPath(res.LeftOut.Files), want) {
				t.Errorf("the final take answered (%+v, %v), want it applied with %v left out", res, err, want)
			}
			if res, err = w.ApplyHarnessTurn(t.Context(), untakenCall, none); err != nil || !res.Yielded ||
				!slices.Equal(byPath(res.LeftOut.Files), want) {
				t.Errorf("a later take that read nothing answered (%+v, %v), want it yielding with %v left out", res, err, want)
			}
			set := harnessSet(t, n)
			for p, text := range map[string]string{"memory/a.md": "A", "memory/old.md": "old"} {
				if f, ok := fileIn(set, p); !ok || f.Content != text {
					t.Errorf("the set holds %s as %+v, want it reading %q", p, f, text)
				}
			}
		})
	}
}

// THE OPERATION IT YIELDS TO IS LOOKED FOR WHERE THE APPLY IS DECIDED, so one
// that landed after the plan is seen. Node b plans while its rows hold nothing
// of the final take, which node a landed; the log refuses b's append, b catches
// up and decides again. The final take changed no file, so nothing else of the
// set tells the plan is stale.
//
// Mutation: ask the ledger before the publish, not in its decision.
func TestATakeThatLandedSinceThePlanIsYieldedToInTheDecision(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	turn, finalCall := newTurnID(), engineCall()
	final, untaken := turnOf(turn), turnOf(turn)
	final.LeftOut.Add("memory/z.bin", executorkeep.LeftNotText)
	untaken.LeftOut.Add("memory", executorkeep.LeftUntaken)
	untaken.Unless = finalCall.OpID
	if _, err := harnessWriter(t, a, objects).ApplyHarnessTurn(t.Context(), finalCall, final); err != nil {
		t.Fatal(err)
	}
	if takes := leftOuts(t, b); len(takes) != 0 {
		t.Fatalf("node b already holds %+v, so the untaken apply would not be planned behind the final one", takes)
	}
	res, err := harnessWriter(t, b, objects).ApplyHarnessTurn(t.Context(), engineCall(), untaken)
	if err != nil || !res.Yielded || !slices.Equal(res.LeftOut.Files, final.LeftOut.Files) {
		t.Errorf("it answered (%+v, %v), want it yielding with %+v left out", res, err, final.LeftOut.Files)
	}
	if left := oneLeftOut(t, b); !slices.Equal(left.Files, final.LeftOut.Files) {
		t.Errorf("the set names %+v left out, want the final take's %+v", left, final.LeftOut.Files)
	}
}

// WHAT A TURN READ IS NEVER UNSAID by a later apply of the same turn that knows
// less, a second job's that used no web tool or a read that took nothing: the
// notes the first one wrote stay marked.
//
// Mutation: write the apply's own marks as they came.
func TestWhatATurnReadIsNeverUnsaid(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	first := turnOf(newTurnID(), index(nil, some("- memory/a.md a\n")), memory("memory/a.md", nil, some("A")))
	first.Provenance.Web, first.Provenance.Outside = true, true
	applyTurn(t, w, first)
	later := turnOf(first.Provenance.Turn)
	later.LeftOut.Add("memory", executorkeep.LeftUntaken)
	applyTurn(t, w, later)
	f, ok := fileIn(harnessSet(t, n), "MEMORY.md")
	if !ok || len(f.Entries) != 1 {
		t.Fatalf("the set holds %+v, want the index and its one entry", f)
	}
	if p := f.Entries[0].Provenance; p == nil || !p.Web || !p.Outside {
		t.Errorf("the entry's turn reads as %+v, want the web and an outside author still said", p)
	}
}
