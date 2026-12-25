package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/provenance"
)

// memoryApplies records each capture handed it, and answers left, or that
// none was taken where unapplied, each change named so. Where the job's final
// take landed, every other one reads as it, leaving landed out.
type memoryApplies struct {
	mu        sync.Mutex
	got       []MemoryCapture
	left      func(MemoryCapture) executorkeep.LeftOuts
	waits     bool // what left answers is of a take that waits
	unapplied bool
	landed    *executorkeep.LeftOuts
	unminted  error // fails every MintedAt

	saves    []MemoryCapture
	standing MemorySaved
	refused  error
	saved    map[string]*executorkeep.FileBase
	unread   error
}

func (m *memoryApplies) MintedAt(_ context.Context, _, _ string, started time.Time) (time.Time, error) {
	return started, m.unminted
}

// applied is every capture handed it so far.
func (m *memoryApplies) applied() []MemoryCapture {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.got)
}

// OpID names c by all that names a take, as the log's does.
func (m *memoryApplies) OpID(c MemoryCapture) string {
	return fmt.Sprintf("op/%s/%s/%s/%s/%s/%d", c.Handle, c.Harness, c.Provenance.Turn, c.Launch, c.State,
		c.MintedAt.UnixMilli())
}

func (m *memoryApplies) ApplyMemory(_ context.Context, c MemoryCapture) (executorkeep.LeftOuts,
	executorkeep.TakeState, bool) {

	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, c)
	switch {
	case m.landed != nil && c.State != executorkeep.TakeFinal:
		return *m.landed, executorkeep.TakeFinal, false
	case m.unapplied:
		left := c.LeftOut
		for _, f := range c.Changes {
			left.Add(f.Path, executorkeep.LeftUnapplied)
		}
		return left, "", false
	case m.left == nil:
		return c.LeftOut, c.State, false
	}
	return m.left(c), c.State, m.waits
}

// SaveMemory keeps c as a save and answers what standing says, or refused.
func (m *memoryApplies) SaveMemory(_ context.Context, c MemoryCapture) (MemorySaved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves = append(m.saves, c)
	return m.standing, m.refused
}

// SavedMemory is saved, or unread.
func (m *memoryApplies) SavedMemory(context.Context, string, string, string) (map[string]*executorkeep.FileBase,
	error) {
	return m.saved, m.unread
}

// takeOf has c make one read's take of run's memory that finds take in the
// box, its job over.
func takeOf(t *testing.T, c *Coordinator, run PendingRun, take MemoryTake) {
	t.Helper()
	runner := &FakeRunner{Memory: func(context.Context, Sandbox, MemoryRoom) MemoryTake { return take }}
	due, err := c.dueMemory(t.Context(), run, nil, runner, errors.New("no box here"))
	if err != nil || due == nil {
		t.Fatalf("a take of the run's memory is due as %+v, %v, want one", due, err)
	}
	due.untaken = nil // the box answers take
	c.takeMemory(t.Context(), due, nil, true)
}

// memoryRun is a launched run whose box recorded its memory restore under
// launch, its turn woken by senders.
func memoryRun(t *testing.T, store *CoordStore, launch string, senders []provenance.Author) PendingRun {
	t.Helper()
	if _, err := store.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe"}, Fence{}); err != nil {
		t.Fatal(err)
	}
	if err := store.AttachSandbox(t.Context(), "t1", BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
		MemoryLaunch: launch, MemoryAuthors: senders}, Fence{}); err != nil {
		t.Fatal(err)
	}
	run, _, err := store.Get(t.Context(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// memoryChange is a change of path a take hands back.
func memoryChange(path, content string) executorkeep.FileChange {
	return executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Captured: &content}
}

// A TAKE IS APPLIED WITH WHAT ITS TURN READ, AND NEVER AGAINST A RECORD ITS
// LAUNCH DID NOT WRITE. The apply carries the turn and every author its ledger
// holds: the senders that woke it, added at attach, and a fenced read's
// authors added after the claim, which the take's own copy of the row does not
// hold. A take whose box answers another record's digest changes nothing: it
// is handed on naming every file unbased, so the log keeps the naming, and
// the run records it.
//
// Mutations, each red: apply off the claimed copy (the late author is lost);
// apply a take whose digest differs, or hand on the stores it was kept with, which
// that record names; drop the senders at attach.
func TestATakeIsAppliedWithWhatItsTurnReadAndNeverAgainstAnotherLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	person := provenance.Author{Kind: iam.ActorHuman, Seat: "founder"}
	run := memoryRun(t, store, "launch-digest", []provenance.Author{person})
	stranger := provenance.Author{Kind: iam.ActorHuman}
	if _, err := store.AddMemoryAuthors(ctx, "t1", []provenance.Author{stranger}); err != nil {
		t.Fatal(err)
	}
	writes := &memoryApplies{}
	c := &Coordinator{pending: store, memory: writes, life: ctx, recordBudget: time.Second}
	takeOf(t, c, run, MemoryTake{Harness: "claude-code", Launch: "rewritten",
		Together: []executorkeep.Together{{Path: "s.sqlite", Digest: "no digest", With: []string{"b.md"}}},
		Changes:  []executorkeep.FileChange{memoryChange("b.md", "b")}})
	if len(writes.got) != 1 || len(writes.got[0].Changes) != 0 || writes.got[0].Together != nil || writes.got[0].State != executorkeep.TakeUnbased {
		t.Fatalf("a take whose box's launch record was rewritten was handed on as %+v, want its naming "+
			"alone", writes.got)
	}
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut.LeftOuts(); l == nil || len(l.Files) != 1 || l.Files[0] != (executorkeep.LeftOut{Path: "b.md",
		Why: executorkeep.LeftUnbased}) {
		t.Errorf("the run records %+v left out, want b.md unbased", l)
	}

	given := map[string]string{"skills/deploy/SKILL.md": executorkeep.FileDigest("page")}
	takeOf(t, c, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest", Beside: given,
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	if len(writes.got) != 2 || writes.got[1].State != executorkeep.TakeFinal ||
		!maps.Equal(writes.got[1].Beside, given) {
		t.Fatalf("the take was handed on as %+v, want it applied once, naming %v beside its change",
			writes.got[1:], given)
	}
	prov := writes.got[1].Provenance
	if prov.Turn != "t1" || !prov.Outside || len(prov.Authors) != 2 || writes.got[1].Handle != "swe" {
		t.Errorf("the take was applied as %+v by %s, want turn t1, the sender and the late outside author",
			prov, writes.got[1].Handle)
	}
}

// A TAKE'S HARNESS IS ASKED ONLY WHERE THE BOX'S RECORD IS THE LAUNCH'S OWN and
// the job is over. Where it refuses, no change of the store nor of what is kept with
// it is, each named, for the store's own reason where the take has one; every other
// file is kept, and what it says is logged. Where nothing answers it is asked up to
// three times, and the last silence is final too, named as unanswered.
//
// Mutations, each red: ask of another launch's record, or of a job that runs; apply
// what it refused; leave the rest out too; let a refused store's reason hold no
// removal; drop its words; take the first silence for a refusal, or any for the
// harness's word; ask once, or twice; leave the take to a next read.
func TestATakesHarnessIsAskedOnlyByItsOwnLaunchsRecord(t *testing.T) {
	every := func(why executorkeep.LeftOutReason) map[string]executorkeep.LeftOutReason {
		return map[string]executorkeep.LeftOutReason{"a.md": why, "of/b.md": why, "s.sqlite": why}
	}
	for name, c := range map[string]struct {
		launch  string
		over    bool
		refuses error
		silent  int                   // how many asks nothing answers
		left    executorkeep.LeftOuts // what the take itself left out
		asked   int
		state   executorkeep.TakeState
		says    string
		kept    []string
		named   map[string]executorkeep.LeftOutReason
	}{
		"kept": {launch: "launch-digest", over: true, asked: 1, state: executorkeep.TakeFinal, says: "one thread went",
			kept: []string{"a.md", "of/b.md", "s.sqlite"}},
		"refused": {launch: "launch-digest", over: true, refuses: errors.New("it dropped them"), asked: 1, state: executorkeep.TakeFinal, says: "it dropped them",
			kept: []string{"a.md"}, named: map[string]executorkeep.LeftOutReason{"s.sqlite": executorkeep.LeftUntaken, "of/b.md": executorkeep.LeftUntaken}},
		"refused, its store too": {launch: "launch-digest", over: true, refuses: errors.New("it was not kept"), asked: 1,
			left:  executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "s.sqlite", Why: executorkeep.LeftStoreRefused}}},
			state: executorkeep.TakeFinal, says: "it was not kept", kept: []string{"a.md"}, named: map[string]executorkeep.LeftOutReason{
				"s.sqlite": executorkeep.LeftStoreRefused, "of/b.md": executorkeep.LeftUntaken}},
		"answered at the third ask": {launch: "launch-digest", over: true, silent: 2, asked: 3, state: executorkeep.TakeFinal,
			says: "one thread went", kept: []string{"a.md", "of/b.md", "s.sqlite"}},
		"never answered": {launch: "launch-digest", over: true, silent: 9, asked: 3, state: executorkeep.TakeFinal,
			says: "the box did not answer", kept: []string{"a.md"}, named: map[string]executorkeep.LeftOutReason{
				"s.sqlite": executorkeep.LeftUnanswered, "of/b.md": executorkeep.LeftUnanswered}},
		"another's record": {launch: "rewritten", over: true, state: executorkeep.TakeUnbased, named: every(executorkeep.LeftUnbased)},
		"a running job":    {launch: "launch-digest", state: executorkeep.TakeStillRunning, named: every(executorkeep.LeftStillRunning)},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			store, writes, asked := NewCoordStore(memory.NewFleet(), fleetOf(time.Now)), &memoryApplies{}, 0
			run := memoryRun(t, store, "launch-digest", nil)
			c2 := &Coordinator{pending: store, memory: writes, life: t.Context(), recordBudget: time.Second,
				sessionRetry: time.Millisecond}
			runner := &FakeRunner{Memory: func(context.Context, Sandbox, MemoryRoom) MemoryTake {
				changes := []executorkeep.FileChange{memoryChange("a.md", "a"), memoryChange("of/b.md", "b")}
				if c.left.Empty() {
					changes = append(changes, executorkeep.FileChange{Path: "s.sqlite", Kind: executorkeep.FileMemory,
						Format: executorkeep.WholeFile.Name(), Binary: true, Digest: executorkeep.FileDigest("s"), Size: 1})
				}
				return MemoryTake{Harness: "claude-code", Launch: c.launch, Changes: changes, LeftOut: c.left,
					Together: []executorkeep.Together{{Path: "s.sqlite", Digest: executorkeep.FileDigest("s"), With: []string{"of"}}},
					Check: func(context.Context) (string, error) {
						if asked++; asked <= c.silent {
							return "", fmt.Errorf("%w: the box did not answer", ErrMemoryUnanswered)
						}
						return "one thread went", c.refuses
					}}
			}}
			due, err := c2.dueMemory(t.Context(), run, nil, runner, errors.New("no box here"))
			if err != nil || due == nil {
				t.Fatalf("a take of the run's memory is due as %+v, %v, want one", due, err)
			}
			due.untaken = nil // the box answers the take
			c2.takeMemory(t.Context(), due, nil, c.over)
			got := writes.applied()
			if asked != c.asked || len(got) != 1 || got[0].State != c.state {
				t.Fatalf("the harness was asked %d times and the take handed on as %+v; want %d and %s", asked, got, c.asked, c.state)
			}
			var kept []string
			for _, f := range got[0].Changes {
				kept = append(kept, f.Path)
			}
			named := map[string]executorkeep.LeftOutReason{}
			for _, f := range got[0].LeftOut.Files {
				named[f.Path] = f.Why
			}
			if !slices.Equal(kept, c.kept) || !maps.Equal(named, c.named) {
				t.Errorf("the take kept %q and named %v, want %q and %v", kept, named, c.kept, c.named)
			}
			if again, err := c2.dueMemory(t.Context(), run, nil, runner, errors.New("no box here")); err != nil || (again == nil) != (c.state == executorkeep.TakeFinal) {
				t.Errorf("the read made again has a take due: %v (%v), want one only where this was not final", again != nil, err)
			}
			if said := logs.String(); c.says != "" && !strings.Contains(said, c.says) || c.asked == 0 && strings.Contains(said, "one thread went") {
				t.Errorf("the take's log says %q, want %q", said, c.says)
			}
		})
	}
}

// A BOX THAT HANGS COSTS THE RUN ITS DATABASE AND NOT ITS NOTES: all asks together
// have half of what the take has left, so however late they start, the rest is applied
// in time, and what the box was asked of is named as unanswered.
//
// Mutations, each red: ask in the take's whole time; take the end of the asks' time for
// the take's own.
func TestABoxThatHangsCostsTheRunItsDatabaseAlone(t *testing.T) {
	for name, c := range map[string]struct {
		spent, hangs time.Duration // before the first ask, and at most in each
		asked        int
	}{
		"until its own limit":             {hangs: ControlTimeout, asked: 2},
		"until its own limit, asked late": {spent: 150 * time.Second, hangs: ControlTimeout, asked: 1},
		"for as long as it is waited for": {hangs: memoryTakeWait, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				store, writes, asked := NewCoordStore(memory.NewFleet(), fleetOf(time.Now)), &memoryApplies{}, 0
				run := memoryRun(t, store, "launch-digest", nil)
				co := &Coordinator{pending: store, memory: writes, life: t.Context(), recordBudget: time.Second,
					sessionRetry: sessionRetryBase}
				hang := func(ctx context.Context, d time.Duration) {
					held, cancel := context.WithTimeout(ctx, d)
					defer cancel()
					<-held.Done()
				}
				runner := &FakeRunner{Memory: func(ctx context.Context, _ Sandbox, _ MemoryRoom) MemoryTake {
					hang(ctx, c.spent)
					return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
						Changes:  []executorkeep.FileChange{memoryChange("a.md", "a"), memoryChange("of/b.md", "b")},
						Together: []executorkeep.Together{{Path: "s.sqlite", Digest: executorkeep.FileDigest("s"), With: []string{"of"}}},
						Check: func(ctx context.Context) (string, error) {
							asked++
							hang(ctx, c.hangs)
							return "", fmt.Errorf("%w: the box did not answer", ErrMemoryUnanswered)
						}}
				}}
				due, err := co.dueMemory(t.Context(), run, nil, runner, errors.New("no box here"))
				if err != nil || due == nil {
					t.Fatalf("a take of the run's memory is due as %+v, %v, want one", due, err)
				}
				due.untaken = nil // the box answers the take
				co.takeMemory(t.Context(), due, nil, true)
				got := writes.applied()
				if asked != c.asked || len(got) != 1 || len(got[0].Changes) != 1 || got[0].Changes[0].Path != "a.md" ||
					!slices.Contains(got[0].LeftOut.Files, executorkeep.LeftOut{Path: "of/b.md", Why: executorkeep.LeftUnanswered}) {
					t.Errorf("the harness was asked %d times and the take handed on as %+v; want %d, a.md kept and of/b.md unanswered",
						asked, got, c.asked)
				}
			})
		})
	}
}

// AN APPLY NO DATA NODE TOOK IS NAMED ON THE RUN, NEVER DROPPED SILENTLY:
// what the engine answers left out (each file an older node refused,
// LeftUnapplied) is what the run's record says, and a later take of the same
// launch that leaves nothing out clears it.
//
// Mutation: record nothing when the apply answers left-outs, or keep the old
// record beside an empty take.
func TestAnApplyNoDataNodeTookIsNamedOnTheRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	run := memoryRun(t, store, "launch-digest", nil)
	writes := &memoryApplies{unapplied: true}
	c := &Coordinator{pending: store, memory: writes, life: ctx, recordBudget: time.Second}
	takeOf(t, c, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut.LeftOuts(); l == nil || len(l.Files) != 1 || l.Files[0].Why != executorkeep.LeftUnapplied {
		t.Fatalf("the run records %+v left out, want a.md unapplied", l)
	}
	takeOf(t, c, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest"})
	if got, _, err = store.Get(ctx, "t1"); err != nil || got.MemoryLeftOut != nil {
		t.Errorf("a take that left nothing out keeps %+v on the run (%v)", got.MemoryLeftOut, err)
	}
}

// A TURN'S MEMORY LEDGER IS WRITTEN ONLY WHEN IT CHANGES: a read of an author
// it already names, or already counted past the named, or of nobody, leaves
// the row unwritten, so a turn reading one page a hundred times costs the
// coordination store one write.
//
// Mutation: have AddMemoryAuthors report a write whatever Add answered, or
// count every read past the named, and this goes red.
func TestAnAuthorTheLedgerHoldsIsNeverWrittenAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	person := provenance.Author{Kind: iam.ActorHuman, Seat: "founder"}
	memoryRun(t, store, "launch-digest", []provenance.Author{person})
	for _, step := range []struct {
		authors []provenance.Author
		write   bool
	}{
		{[]provenance.Author{person}, false},
		{nil, false},
		{[]provenance.Author{{Kind: iam.ActorAgent, Seat: "swe"}}, true},
		{[]provenance.Author{{Kind: iam.ActorAgent, Seat: "swe"}, person}, false},
		{[]provenance.Author{{}}, true},
		{[]provenance.Author{{}}, false},
		{agents("a", 5), true},
		{agents("past", 1), true},
		{agents("past", 1), false},
		{append(agents("a", 5), agents("past", 1)...), false},
	} {
		wrote, err := store.AddMemoryAuthors(ctx, "t1", step.authors)
		if err != nil {
			t.Fatal(err)
		}
		if wrote != step.write {
			t.Errorf("adding %v wrote the row: %v, want %v", step.authors, wrote, step.write)
		}
	}
	run, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got := run.MemoryAuthors; len(got.Authors) != executorkeep.TurnAuthorsMax || !got.Outside ||
		got.MoreAuthors != 1 {
		t.Errorf("the ledger holds %+v, want eight named, an outside party among them, and one more", got)
	}
}

// restoredAt shapes a run whose launch restored its harness memory under the
// box record digest ([LaunchRecord.MemoryLaunch]).
func restoredAt(digest string) func(*PendingRun) {
	return func(run *PendingRun) { run.Launch.MemoryLaunch = digest }
}

// agents is n agent seats named prefix and a number.
func agents(prefix string, n int) []provenance.Author {
	out := make([]provenance.Author, n)
	for i := range out {
		out[i] = provenance.Author{Kind: iam.ActorAgent, Seat: fmt.Sprintf("%s%d", prefix, i)}
	}
	return out
}

// A STOP TAKES ITS JOB'S MEMORY ONCE THE HARNESS IS GONE, AND NAMES IT LEFT
// OUT WHERE IT IS NOT. A stop whose end (its ask, then its kill) ended the job
// applies what the run changed; one whose job outlived even its kill hands on
// every changed file named still_running and changes none, so the log keeps
// the naming and no merge trusts a file a harness may be mid-way through, and
// is handed no room, so it rebuilds no store.
//
// Mutations: hand a running job's take a room; take a stopped job's memory as final whether or not its end took,
// or take none from a job still running, and a case goes red.
func TestAStopTakesItsMemoryOnceTheHarnessIsGone(t *testing.T) {
	for name, killEnds := range map[string]bool{"a kill that ends it": true, "a kill that does not": false} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				rig.coordinator.endWait = 50 * time.Millisecond
				writes := &memoryApplies{}
				rig.coordinator.memory = writes
				var roomed []bool
				rig.runner.Memory = func(_ context.Context, _ Sandbox, room MemoryRoom) MemoryTake {
					roomed = append(roomed, room != nil)
					return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
						Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}}
				}
				launched := rig.launchWith("t1", restoredAt("launch-digest"))
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				rig.coordinator.countRun("swe", StatusRunning)
				box := rig.provider.Box(launched.SandboxID)
				rig.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) { return EndAsked, nil }
				box.KillJobFunc = func(context.Context, string) error {
					if killEnds {
						rig.runner.EndJobIn(box)
					}
					return nil
				}
				if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
					t.Fatalf("StopSeat: %v", err)
				}
				rig.fireRetries()
				rig.awaitKeeps()
				rig.fireRetries()

				got := writes.applied()
				if len(got) != 1 {
					t.Fatalf("the stop handed on %d takes of the job's memory, want one", len(got))
				}
				if !slices.Equal(roomed, []bool{killEnds}) {
					t.Errorf("the takes were handed a room to rebuild stores in %v, want %v: a job that still runs "+
						"has none kept", roomed, []bool{killEnds})
				}
				want := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.md",
					Why: executorkeep.LeftStillRunning}}}
				switch {
				case killEnds != (got[0].State == executorkeep.TakeFinal):
					t.Errorf("the job's memory was handed on as %q", got[0].State)
				case killEnds && (len(got[0].Changes) != 1 || !got[0].LeftOut.Empty()):
					t.Errorf("the ended job's memory was handed on as %+v, want a.md applied", got[0])
				case !killEnds && (len(got[0].Changes) != 0 || !slices.Equal(got[0].LeftOut.Files, want.Files)):
					t.Errorf("the running job's memory was handed on as %+v, want a.md named still running",
						got[0])
				}
			})
		})
	}
}

// A LOSS READ ON THE BOX'S HOST CARRIES WHAT ITS TAKE SAW OF THE WEB: the node
// ending a lost run reads its box where the box lives, whichever node launched
// it, and the web flag its take read off the box's stream is the apply's,
// beside the ledger the row kept.
//
// Mutation: apply a take with the row's flag alone, and this goes red.
func TestALossCarriesTheWebItsTakeSaw(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		writes := &memoryApplies{}
		rig.coordinator.memory = writes
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
			return MemoryTake{Harness: "claude-code", Launch: "launch-digest", Web: true,
				Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}}
		}
		rig.launchingAs("t1", rigLease, restoredAt("launch-digest"))
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		if err := rig.recoverSeat(t.Context(), "node-b:1", 9); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		rig.fireRetries()
		rig.awaitKeeps()
		rig.fireRetries()
		got := writes.applied()
		if len(got) != 1 || !got[0].Provenance.Web || got[0].Provenance.Turn != "t1" ||
			len(got[0].Changes) != 1 {
			t.Fatalf("the loss handed on %+v, want one take of turn t1 applying a.md and saying it read "+
				"the web", got)
		}
	})
}

// leftOnRow is every file run's row names left out of its memory.
func leftOnRow(run PendingRun) []executorkeep.LeftOut {
	if l := run.MemoryLeftOut.LeftOuts(); l != nil {
		return l.Files
	}
	return nil
}

// untakenPlace is what a [FakeRunner]'s memory names where no read took it.
func untakenPlace() []executorkeep.LeftOut {
	return []executorkeep.LeftOut{{Path: FakeMemoryPlace, Why: executorkeep.LeftUntaken}}
}

// memoryBeforeSession is a runner that notes the order its box's memory and
// session are taken in, hold answering the memory's take.
type memoryBeforeSession struct {
	*FakeRunner
	hold func(ctx context.Context) error

	order   *[]string
	session func(ctx context.Context) // told the session's take's context as it begins
	ended   func(bool)                // told whether the job ended by itself, where set
}

func (r memoryBeforeSession) TakeMemory(ctx context.Context, box Sandbox, scrub []string,
	room MemoryRoom, ended bool) (MemoryTake, error) {
	*r.order = append(*r.order, "memory")
	if r.ended != nil {
		r.ended(ended)
	}
	if err := r.hold(ctx); err != nil {
		return MemoryTake{}, err
	}
	return r.FakeRunner.TakeMemory(ctx, box, scrub, room, ended)
}

func (r memoryBeforeSession) TakeSession(ctx context.Context, box Sandbox, take SessionTake) (TakenSession, error) {
	*r.order = append(*r.order, "session")
	r.session(ctx)
	return r.FakeRunner.TakeSession(ctx, box, take)
}

// A COLLECTION TAKES ITS JOB'S MEMORY BEFORE ITS SESSION, AND NEVER AT ITS
// COST. A take of the memory that fails, or that hangs until its own time is
// out, is given up, its directory named on the run: the session is taken after
// it, whole, and kept. Where the read's own time is short the memory's ends
// early, one write of the row before the session's take, which still has all
// of its time.
//
// Mutations, each red: take the memory after the session, give the memory no
// deadline of its own, never end it early for the session, end the read on its
// failure, write the row under the take's spent context, or hold back nothing
// for that write.
func TestACollectionTakesItsMemoryBeforeItsSessionAndNeverAtItsCost(t *testing.T) {
	t.Parallel()
	hangs := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, c := range map[string]struct {
		hold  func(context.Context) error
		spare time.Duration // the read's time past what the session and its records take, 0 for no deadline
		taken bool
		spent time.Duration // what the memory's take lasts
	}{
		"a take that answers": {hold: func(context.Context) error { return nil }, taken: true},
		"a take that fails":   {hold: func(context.Context) error { return errors.New("the box refused it") }},
		"a take that hangs":   {hold: hangs, spent: memoryTakeWait},
		"a take in a read cut near": {hold: hangs, spare: time.Minute,
			spent: time.Minute - sessionRecordBudget},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				writes := &memoryApplies{}
				rig.coordinator.memory = writes
				rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
					return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
						Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}}
				}
				var order []string
				var room, spent time.Duration
				manager, err := NewManager(ManagerOptions{
					Providers: map[Placement]Provider{Direct: rig.provider},
					Runners: map[string]Runner{"claude-code": memoryBeforeSession{FakeRunner: rig.runner,
						order: &order, session: func(ctx context.Context) {
							if d, ok := ctx.Deadline(); ok {
								room = time.Until(d)
							}
						}, hold: func(ctx context.Context) error {
							start := time.Now()
							defer func() { spent = time.Since(start) }()
							return c.hold(ctx)
						}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				rig.launchWith("t1", restoredAt("launch-digest"))
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				rig.coordinator.SetManager(manager)
				rig.coordinator.recordBudget = sessionRecordBudget
				read := t.Context()
				if c.spare > 0 {
					co := rig.coordinator
					var cancel context.CancelFunc
					read, cancel = context.WithTimeout(read, c.spare+RowReadBudget(co.pending, co.recordBudget)+
						MediaReadersRoom+SessionTakeBudget+co.reserveRoom()+co.takeRecordsRoom()+co.pauseRoom())
					defer cancel()
				}
				result, _, err := rig.coordinator.readBox(read, rig.get("t1"), BoxReadCollect)
				if err != nil {
					t.Fatalf("readBox: %v", err)
				}
				rig.awaitKeeps()
				if !slices.Equal(order, []string{"memory", "session"}) {
					t.Errorf("the read took %v, want the memory, then the session", order)
				}
				if row := rig.get("t1"); row.Capture == nil || row.Capture.State != CaptureLanded {
					t.Errorf("the session came to %+v (%+v), want it kept", row.Capture, result.Kept)
				}
				finals := slices.DeleteFunc(writes.applied(), func(c MemoryCapture) bool {
					return c.State != executorkeep.TakeFinal
				})
				if row := rig.get("t1"); (len(finals) == 1) != c.taken || row.Launch.MemoryTaken != c.taken {
					t.Errorf("the memory was applied %d times and the row says taken %v, want %v", len(finals),
						row.Launch.MemoryTaken, c.taken)
				}
				if got, want := leftOnRow(rig.get("t1")), untakenPlace(); !c.taken && !slices.Equal(got, want) {
					t.Errorf("the run names %v left out, want %v", got, want)
				}
				if spent != c.spent {
					t.Errorf("the memory's take was given %v, want %v", spent, c.spent)
				}
				if whole := boundOf(false).limits().take; room < whole { // this rig's nodes read the text bound
					t.Errorf("the session's take began with %v left, want its whole %v", room, whole)
				}
			})
		})
	}
}

// A TAKE IS TOLD WHETHER ITS JOB'S HARNESS ENDED BY ITSELF: only a clean exit
// nobody asked for says so. One that was killed, one whose script recorded no
// end, one asked to end whatever its exit, and a job lost with its engine did not.
//
// Mutations, each red: leave any one of the three out; tell a loss's read, or a
// collection's, nothing.
func TestAMemorysTakeIsToldWhetherItsJobEndedByItself(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		result Result
		lost   bool
		want   bool
	}{
		"a clean exit":       {result: Result{ScriptFinished: true}, want: true},
		"killed":             {result: Result{ScriptFinished: true, HarnessCutOff: true}},
		"no end recorded":    {result: Result{}},
		"asked to end":       {result: Result{ScriptFinished: true, JobEnd: JobEndAsked}},
		"lost with its host": {result: Result{ScriptFinished: true}, lost: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				rig.coordinator.memory = &memoryApplies{}
				rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
					return MemoryTake{Harness: "claude-code", Launch: "launch-digest"}
				}
				var order []string
				var told []bool
				manager, err := NewManager(ManagerOptions{
					Providers: map[Placement]Provider{Direct: rig.provider},
					Runners: map[string]Runner{"claude-code": memoryBeforeSession{FakeRunner: rig.runner,
						order: &order, session: func(context.Context) {},
						hold: func(context.Context) error { return nil }, ended: func(e bool) { told = append(told, e) }}},
				})
				if err != nil {
					t.Fatal(err)
				}
				rig.launchWith("t1", restoredAt("launch-digest"))
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				rig.coordinator.SetManager(manager)
				if c.lost {
					run := rig.get("t1")
					rig.runner.Lose(c.result)
					if marked, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID, JobLoss{
						Cause: LossEngineRestarted, Node: run.LaunchNode, At: rig.now}); err != nil || !marked {
						t.Fatalf("MarkLost = %v, %v", marked, err)
					}
					if _, _, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{Reason: string(LossEngineRestarted),
						License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true}); err != nil {
						t.Fatalf("DecideEnding: %v", err)
					}
					if err := rig.coordinator.keepLostSession(t.Context(), rig.get("t1"), true); err != nil {
						t.Fatalf("keepLostSession: %v", err)
					}
					rig.awaitKeeps()
				} else {
					rig.runner.Finish(c.result)
					if _, _, err = rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
						t.Fatalf("readBox: %v", err)
					}
					rig.awaitKeeps()
				}
				if !slices.Equal(told, []bool{c.want}) {
					t.Errorf("the memory's take was told %v, want one take told %v", told, c.want)
				}
			})
		})
	}
}

// THE BOX READ'S BUDGET HOLDS THE MEMORY'S TAKE: a runner that carries its
// harness's memory takes it at every read that is its job's last, so its asker
// waits for the take, what it asks of the stores before it (the run's row, what
// the box was handed, where its apply is minted, a new instant recorded there)
// and its one change of the row, at the host's share. The docs' figures are
// held: six minutes, and 3,680 s.
//
// Mutation: drop the memory's term from the budget, or one of its parts.
func TestTheBoxReadBudgetHoldsTheMemorysTake(t *testing.T) {
	t.Parallel()
	run := PendingRun{Harness: "claude-code"}
	for _, read := range []BoxRead{BoxReadCollect, BoxReadStop, BoxReadLoss} {
		more := BoxReadBudget(run, read, ThreadTraits{Memory: true}) - BoxReadBudget(run, read, ThreadTraits{})
		if got := more.Round(time.Second); got != 3680*time.Second {
			t.Errorf("a %s of a run whose memory is carried waits %v more, and the docs say 3,680 s", read, got)
		}
	}
	if memoryTakeWait != 6*time.Minute {
		t.Errorf("a take of the memory is given %v, and the docs say six minutes", memoryTakeWait)
	}
}

// A MEMORY TAKE'S ROOM IS HELD UNTIL ITS STORES ARE APPLIED, AND GIVEN BACK
// BEFORE THE SESSION'S TAKE ASKS FOR IT: one directory of the take's own, whose
// store the apply reads byte for byte and which is gone after, and one take's
// room, so a node whose room holds one take still keeps the session.
//
// Mutations, each red: give the room back before the apply, or never; make a
// directory at each asking; drop the stores from what is applied.
func TestAMemoryTakesRoomIsHeldUntilItsStoresAreApplied(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		co := rig.coordinator
		content := []byte(strings.Repeat("a store's page\x00", 4<<10))
		var dir string
		var asked error
		held, read := int64(-1), []byte(nil)
		writes := &memoryApplies{}
		co.memory = memoryApplied{MemoryWrites: writes, before: func(c MemoryCapture) {
			held = co.spoolRoom.heldBytes()
			if store := c.Stores["a.sqlite"]; store != nil {
				if body, err := store.Open(t.Context()); err == nil {
					read, _ = io.ReadAll(body)
					_ = body.Close()
				}
			}
		}}
		rig.runner.Memory = func(ctx context.Context, _ Sandbox, room MemoryRoom) MemoryTake {
			at, err := room(ctx)
			if dir, asked = at.Dir, err; err != nil {
				return MemoryTake{}
			}
			if again, _ := room(ctx); again.Dir != at.Dir {
				asked = errors.New("a second asking was answered another room")
			}
			file := filepath.Join(at.Dir, "kept")
			if err = os.WriteFile(file, content, 0o600); err != nil {
				asked = err
			}
			change := executorkeep.FileChange{Path: "a.sqlite", Kind: executorkeep.FileMemory, Binary: true,
				Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest(string(content)),
				Size: int64(len(content))}
			return MemoryTake{Harness: "claude-code", Launch: "launch-digest", Changes: []executorkeep.FileChange{change},
				Stores: map[string]*HarnessStore{"a.sqlite": {Size: change.Size, Digest: change.Digest,
					Open: func(context.Context) (io.ReadCloser, error) { return os.Open(file) }}}}
		}
		rig.launchWith("t1", restoredAt("launch-digest"))
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		if _, _, err := co.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil || asked != nil {
			t.Fatalf("readBox: %v; the take's room: %v", err, asked)
		}
		rig.awaitKeeps()
		if held != takeRoomBytes || !bytes.Equal(read, content) {
			t.Errorf("the apply ran with %d bytes of room held and read %d bytes of the store, want %d and its %d",
				held, len(read), takeRoomBytes, len(content))
		}
		if _, err := os.Stat(dir); dir == "" || !os.IsNotExist(err) {
			t.Errorf("the take's directory %q outlived it (stat: %v)", dir, err)
		}
		if left := co.spoolRoom.heldBytes(); left != 0 {
			t.Errorf("%d bytes of the room are still held once the read is over", left)
		}
		if row := rig.get("t1"); row.Capture == nil || row.Capture.State != CaptureLanded {
			t.Errorf("the session came to %+v, want it kept", row.Capture)
		}
	})
}

// memoryApplied is writes, telling before of each apply.
type memoryApplied struct {
	MemoryWrites
	before func(MemoryCapture)
}

func (m memoryApplied) ApplyMemory(ctx context.Context, c MemoryCapture) (executorkeep.LeftOuts,
	executorkeep.TakeState, bool) {

	m.before(c)
	return m.MemoryWrites.ApplyMemory(ctx, c)
}

// WHAT A LATER BUILD NESTS IN A RUN'S LEFT-OUT FILES SURVIVES THIS BUILD'S
// REWRITE OF THE ROW, on a file and beside them, as a key at the row's top
// does; a new take replaces the section whole, so none of it outlives the
// files it was said of. A section holding nothing new keeps no copy of itself.
//
// Mutations, each red: decode the section into its struct alone; keep a copy
// of every section.
func TestARewriteKeepsWhatALaterBuildNestsInTheLeftOutFiles(t *testing.T) {
	t.Parallel()
	const later = `{"files":[{"path":"a.sqlite","why":"store_refused","size":7,"sealed":"later"}],"more":0,"since":"later"}`
	var run PendingRun
	if err := json.Unmarshal([]byte(`{"turn_id":"t1","memory_left_out":`+later+`}`), &run); err != nil {
		t.Fatal(err)
	}
	if l := run.MemoryLeftOut.LeftOuts(); l == nil || len(l.Files) != 1 || l.Files[0].Size != 7 {
		t.Fatalf("the section reads as %+v, want its one file", l)
	}
	section := func(run PendingRun) string {
		t.Helper()
		raw, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		var row struct {
			Left json.RawMessage `json:"memory_left_out"`
		}
		if err = json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		return string(row.Left)
	}
	run.Status = StatusRunning
	if got := section(run); got != later {
		t.Errorf("a rewrite of the row left %s, want %s", got, later)
	}
	left := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftUnbased}}}
	run.MemoryLeftOut = NewRunLeftOut("op-1", left)
	const replaced = `{"op_id":"op-1","files":[{"path":"b.md","why":"unbased"}],"more":0}`
	if got := section(run); got != replaced {
		t.Errorf("a new take left %s, want %s", got, replaced)
	}
	var again RunLeftOut
	if err := json.Unmarshal([]byte(replaced), &again); err != nil || again.wire != nil {
		t.Errorf("a section of this build's own keys keeps %s (%v), want nothing", again.wire, err)
	}
}

// memoryRig is a keeping rig whose t1 restored its harness's memory and ran,
// its box answering takes, or failing the read's take, through *memoryBox.
//
//fixedwait:bubble
func memoryRig(t *testing.T) (*coordRig, *memoryApplies, *memoryBox) {
	t.Helper()
	rig, _, _ := keepingRig(t)
	writes, box := &memoryApplies{}, &memoryBox{take: MemoryTake{Harness: "claude-code", Launch: "launch-digest",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}}}
	rig.coordinator.memory = writes
	rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return box.take }
	manager, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: rig.provider},
		Runners: map[string]Runner{"claude-code": memoryBeforeSession{FakeRunner: rig.runner, order: &box.order,
			session: func(context.Context) {}, hold: func(context.Context) error {
				if box.during != nil {
					box.during()
				}
				return box.err
			}}}})
	if err != nil {
		t.Fatal(err)
	}
	rig.launchWith("t1", restoredAt("launch-digest"))
	rig.coordinator.SetManager(manager)
	return rig, writes, box
}

// WHAT PASSES CHANGED IN A BOX NOBODY READ IS NAMED UNTAKEN on the run's row, as a
// stop's and a loss's is: their collection is the job's last read (ADR-2865).
//
// Mutation: collect lost passes without naming it, and the row says nothing was
// left out.
func TestPassesLostWithTheirBoxNameTheMemoryUntaken(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		ctx := t.Context()
		rig, writes, _ := memoryRig(t)
		run := rig.get("t1")
		if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID, []HarnessPass{PassMemory},
			time.Hour); err != nil || !won {
			t.Fatalf("MarkFinishing = %v, %v", won, err)
		}
		if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassLost, "its box is gone"); err != nil || !won {
			t.Fatalf("EndPasses = %v, %v", won, err)
		}
		if _, err := rig.coordinator.collectPasses(ctx, rig.get("t1"), rigLease, passesAt{}); err != nil {
			t.Fatalf("collectPasses: %v", err)
		}
		if got := writes.applied(); len(got) != 1 || got[0].State != executorkeep.TakeUntaken {
			t.Errorf("the memory handed over is %+v, want one take, untaken", got)
		}
		if got := leftOnRow(rig.get("t1")); !slices.Equal(got, untakenPlace()) {
			t.Errorf("the run says %+v was left out, want %+v", got, untakenPlace())
		}
	})
}

// THE MEMORY OF A JOB WHOSE PASSES RUN ON PAST ITS ANSWER IS TAKEN ONCE, AS THEY
// END: the answer's read leaves it, so what a pass writes after is what is kept.
//
// Mutation: take it at the answer's read too, or in its place.
func TestThePassesReadAloneTakesTheMemory(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		ctx := t.Context()
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		if _, won, err := rig.pending.MarkFinishing(ctx, "t1", rig.get("t1").LaunchID, []HarnessPass{PassMemory},
			time.Hour); err != nil || !won {
			t.Fatalf("MarkFinishing = %v, %v", won, err)
		}
		if _, _, err := rig.coordinator.readBox(ctx, rig.get("t1"), BoxReadAnswer); err != nil {
			t.Fatalf("the answer's read: %v", err)
		}
		if got := writes.applied(); len(got) != 0 || rig.get("t1").Launch.MemoryTaken {
			t.Fatalf("the answer's read handed over %+v, want nothing while the passes write", got)
		}
		after := memoryChange("a.md", "as the pass left it")
		box.take.Changes = []executorkeep.FileChange{after}
		if _, _, err := rig.coordinator.readBox(ctx, rig.get("t1"), BoxReadPasses); err != nil {
			t.Fatalf("the passes' read: %v", err)
		}
		got := writes.applied()
		if len(got) != 1 || got[0].State != executorkeep.TakeFinal || len(got[0].Changes) != 1 ||
			got[0].Changes[0].Digest != after.Digest {
			t.Errorf("the memory handed over is %+v, want one final take of what the pass left", got)
		}
		if !rig.get("t1").Launch.MemoryTaken {
			t.Error("the run does not say its memory was taken")
		}
	})
}

// memoryBox is what a [memoryRig]'s box answers each take of its memory: err,
// or take, once during has run. order is each take made of it.
type memoryBox struct {
	take   MemoryTake
	err    error
	during func()
	order  []string
}

// EVERY READ THAT IS A JOB'S LAST LEAVES THE RUN'S ROW SAYING WHAT CAME OF ITS
// HARNESS'S MEMORY: nil where none was due or nothing was left out, a file by
// name where one was read, and the memory's own directory where nothing was.
// Only a read of a job that is over and on the log, or with nothing to put
// there, marks the job's memory taken. What is named is under the operation of
// the take that named it, applied or not, so its word can be settled later.
//
// Mutations, each red: return before the row's write at any arm; mark a take
// whose apply no node took, or one whose box's record is not the launch's;
// record a take under no operation, or under the final take's whatever it was.
func TestAReadLeavesTheRunSayingWhatCameOfItsMemory(t *testing.T) {
	t.Parallel()
	const unscrubbed = "unscrubbed"
	for name, c := range map[string]struct {
		arrange func(rig *coordRig, writes *memoryApplies, box *memoryBox)
		left    []executorkeep.LeftOut
		states  []executorkeep.TakeState
		taken   bool
	}{
		"a harness that carries none": {arrange: func(rig *coordRig, _ *memoryApplies, _ *memoryBox) {
			rig.runner.Memory = nil
		}},
		unscrubbed: {left: untakenPlace(), states: []executorkeep.TakeState{executorkeep.TakeUntaken}},
		"a take that failed": {arrange: func(_ *coordRig, _ *memoryApplies, box *memoryBox) {
			box.err = errors.New("the box refused it")
		}, left: untakenPlace(), states: []executorkeep.TakeState{executorkeep.TakeUntaken}},
		"a launch that restored nothing": {arrange: func(_ *coordRig, _ *memoryApplies, box *memoryBox) {
			box.take = MemoryTake{}
		}, left: untakenPlace(), states: []executorkeep.TakeState{executorkeep.TakeUntaken}},
		"another launch's record": {arrange: func(_ *coordRig, _ *memoryApplies, box *memoryBox) {
			box.take.Launch = "rewritten"
		}, left: []executorkeep.LeftOut{{Path: "a.md", Why: executorkeep.LeftUnbased}},
			states: []executorkeep.TakeState{executorkeep.TakeUnbased}},
		"nothing to apply": {arrange: func(_ *coordRig, _ *memoryApplies, box *memoryBox) {
			box.take.Changes = nil
		}, taken: true},
		"an apply no node took": {arrange: func(_ *coordRig, writes *memoryApplies, _ *memoryBox) {
			writes.unapplied = true
		}, left: []executorkeep.LeftOut{{Path: "a.md", Why: executorkeep.LeftUnapplied}},
			states: []executorkeep.TakeState{executorkeep.TakeFinal}},
		"an apply that left one out": {arrange: func(_ *coordRig, writes *memoryApplies, _ *memoryBox) {
			writes.left = func(MemoryCapture) executorkeep.LeftOuts {
				return executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftTooLarge}}}
			}
		}, left: []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftTooLarge}},
			states: []executorkeep.TakeState{executorkeep.TakeFinal}, taken: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, box := memoryRig(t)
				if name != unscrubbed {
					rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				}
				if c.arrange != nil {
					c.arrange(rig, writes, box)
				}
				if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
					t.Fatalf("readBox: %v", err)
				}
				rig.awaitKeeps()
				row := rig.get("t1")
				if got := leftOnRow(row); !slices.Equal(got, c.left) || row.Launch.MemoryTaken != c.taken {
					t.Errorf("the run names %v left out and says taken %v, want %v and %v", got,
						row.Launch.MemoryTaken, c.left, c.taken)
				}
				var states []executorkeep.TakeState
				for _, got := range writes.applied() {
					states = append(states, got.State)
					if got.Launch != row.LaunchID || !got.MintedAt.Equal(row.Launch.StartedAt) {
						t.Errorf("a take was handed on for launch %s at %s, want the job's %s at %s", got.Launch,
							got.MintedAt, row.LaunchID, row.Launch.StartedAt)
					}
				}
				if !slices.Equal(states, c.states) {
					t.Errorf("the takes handed on were %v, want %v", states, c.states)
				}
				named := ""
				if len(c.left) != 0 {
					named = writes.OpID(writes.applied()[len(states)-1])
				}
				if got := row.MemoryLeftOut.OpID(); got != named {
					t.Errorf("the row names its left-outs under %q, want %q", got, named)
				}
			})
		})
	}
}

// A STORE THAT DOES NOT ANSWER WHAT A TAKE NEEDS HANDS THE READ BACK BEFORE
// ANYTHING IS TAKEN, the memory and the session alike, so the read made again
// finds the job as it was; the row says nothing of it.
//
// Mutation: go on to the takes where the row, what the box was handed or the
// apply's instant could not be read.
func TestAStoreSilentToATakeHandsTheReadBackFirst(t *testing.T) {
	t.Parallel()
	for name, silence := range map[string]func(rig *coordRig, writes *memoryApplies){
		"the run's row": func(rig *coordRig, _ *memoryApplies) {
			rig.coordinator.pending = &refusingStore{inner: rig.coordinator.pending, refuse: []string{"Get"}}
		},
		"what the box was handed": func(rig *coordRig, _ *memoryApplies) {
			rig.coordinator.pending = &refusingStore{inner: rig.coordinator.pending, refuse: []string{"Handed"}}
		},
		"where the apply is minted": func(_ *coordRig, writes *memoryApplies) {
			writes.unminted = errors.New("the rebases could not be read")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, box := memoryRig(t)
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				run := rig.get("t1")
				silence(rig, writes)
				_, _, err := rig.coordinator.readBox(t.Context(), run, BoxReadCollect)
				rig.awaitKeeps()
				if !errors.Is(err, ErrStoreSilent) || errors.As(err, new(*boxAnsweredError)) == false {
					t.Errorf("the read answered %v, want the store's silence after its box answered", err)
				}
				if len(box.order) != 0 || len(writes.applied()) != 0 {
					t.Errorf("the read took %v and handed %d takes on, want nothing", box.order, len(writes.applied()))
				}
				if row := rig.get("t1"); row.MemoryLeftOut != nil || row.Launch.MemoryTaken {
					t.Errorf("the run says %+v left out, taken %v, want nothing", row.MemoryLeftOut.LeftOuts(),
						row.Launch.MemoryTaken)
				}
			})
		})
	}
}

// A JOB'S MEMORY IS TAKEN ONCE: a read made again, whatever its box answers by
// then, takes nothing and says nothing over what the first read's apply said.
//
// Mutation: take a job whose row says taken, and the read that answers hands a
// second take on.
func TestAReadMadeAgainTakesNoMemoryTheFirstApplied(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		want := []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftTooLarge}}
		writes.left = func(MemoryCapture) executorkeep.LeftOuts { return executorkeep.LeftOuts{Files: want} }
		for _, failing := range []error{nil, errors.New("the box refused it"), nil} {
			box.err = failing
			if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
				t.Fatalf("readBox: %v", err)
			}
			rig.awaitKeeps()
			if got := leftOnRow(rig.get("t1")); !slices.Equal(got, want) {
				t.Errorf("after a read whose take failed as %v the run names %v, want %v", failing, got, want)
			}
		}
		if got := writes.applied(); len(got) != 1 {
			t.Errorf("three reads handed on %d takes, want the first's", len(got))
		}
	})
}

// EVERY READ OF ONE BOX HANDS ITS TAKE ON AS THE SAME ONE, so an apply whose row
// was never written is applied once: what the scrub left of a file differs
// between two reads, and what names the take does not. A read that could keep
// nothing is another take, which never spends the good one's.
//
// Mutations, each red: hand a take on under an instant or a launch of its
// read's own; hand a failed read's on as final.
func TestEveryReadOfABoxHandsOnTheSameTake(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		read := func() {
			t.Helper()
			if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
				t.Fatalf("readBox: %v", err)
			}
			rig.awaitKeeps()
			rig.now = rig.now.Add(time.Minute)
		}
		box.err = errors.New("the box refused it")
		read()
		box.err = nil
		store := rig.coordinator.pending
		rig.coordinator.pending = &refusingStore{inner: store, refuse: []string{"RecordMemoryTake"}}
		read()
		rig.coordinator.pending = store
		box.take.Changes = []executorkeep.FileChange{memoryChange("a.md", "scrubbed of more")}
		read()

		type identity struct {
			handle, harness, turn, launch string
			state                         executorkeep.TakeState
			at                            time.Time
		}
		var ids []identity
		for _, c := range writes.applied() {
			ids = append(ids, identity{c.Handle, c.Harness, c.Provenance.Turn, c.Launch, c.State, c.MintedAt})
		}
		if len(ids) != 3 || ids[0].state != executorkeep.TakeUntaken || ids[1].state != executorkeep.TakeFinal ||
			ids[1] != ids[2] {
			t.Fatalf("the reads handed on %+v, want one untaken, then the same final take twice", ids)
		}
		if started := rig.get("t1").Launch.StartedAt; !ids[1].at.Equal(started) {
			t.Errorf("the take was handed on under %s, want its job's start %s", ids[1].at, started)
		}
		if row := rig.get("t1"); row.MemoryLeftOut != nil || !row.Launch.MemoryTaken {
			t.Errorf("the run says %+v left out, taken %v, want it taken whole", row.MemoryLeftOut.LeftOuts(),
				row.Launch.MemoryTaken)
		}
	})
}

// A JOB'S FINAL TAKE REPLACES WHAT AN EARLIER READ OF IT SAID ON THE LOG, though
// it found nothing changed: it is applied naming nothing where the row held that
// read's word, and nothing goes on the log where the row held none or another
// job's.
//
// Mutations, each red: apply no take that found nothing changed; apply every
// one; tell the job's own earlier word by the row holding any.
func TestAFinalTakeOfNothingReplacesItsJobsEarlierWord(t *testing.T) {
	t.Parallel()
	const own, others = "an earlier read of the job", "another job's take"
	for name, want := range map[string][]executorkeep.TakeState{"nothing": nil,
		own: {executorkeep.TakeUntaken, executorkeep.TakeFinal}, others: nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, box := memoryRig(t)
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				read := func() {
					t.Helper()
					if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
						t.Fatalf("readBox: %v", err)
					}
					rig.awaitKeeps()
				}
				switch name {
				case own:
					box.err = errors.New("the box refused it")
					read()
					box.err = nil
				case others:
					var left executorkeep.LeftOuts
					left.Add("a.md", executorkeep.LeftUnapplied)
					if _, _, err := rig.pending.RecordMemoryTake(t.Context(), "t1", rig.get("t1").LaunchID,
						MemoryOutcome{LeftOut: left, OpID: "op-of-another-job"}); err != nil {
						t.Fatal(err)
					}
				}
				box.take.Changes = nil
				read()
				var states []executorkeep.TakeState
				for _, got := range writes.applied() {
					states = append(states, got.State)
				}
				if row := rig.get("t1"); !slices.Equal(states, want) || row.MemoryLeftOut != nil || !row.Launch.MemoryTaken {
					t.Errorf("the reads handed on %v and the row says %+v, taken %v; want %v, nothing left out and taken",
						states, row.MemoryLeftOut.LeftOuts(), row.Launch.MemoryTaken, want)
				}
			})
		})
	}
}

// A TAKE THAT WAITED SETTLES ITS OWN WORD ON ITS RUN'S ROW, AND NO OTHER TAKE'S:
// where the row still holds that take's operation its left-outs are replaced,
// or cleared where none are left, on a run whose ending is decided too; a later
// take's stand, and so does a row naming no operation. Saying what the row says
// already writes nothing, and naming no operation is refused.
//
// Mutations, each red: settle whatever the row holds; settle by the turn alone;
// leave an empty word on the row; answer a write where nothing changed.
func TestAWaitingTakeSettlesItsOwnWordAlone(t *testing.T) {
	t.Parallel()
	pending := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.md", Why: executorkeep.LeftPending}}}
	later := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.md", Why: executorkeep.LeftUnapplied}}}
	for name, c := range map[string]struct {
		held  string
		to    executorkeep.LeftOuts
		want  []executorkeep.LeftOut
		wrote bool
	}{
		"its own":                    {held: "op-1", to: later, want: later.Files, wrote: true},
		"its own, with nothing left": {held: "op-1", wrote: true},
		"its own, said already":      {held: "op-1", to: pending, want: pending.Files},
		"a later take's":             {held: "op-2", to: later, want: pending.Files},
		"one naming no operation":    {to: later, want: pending.Files},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
			run := memoryRun(t, store, "launch-digest", nil)
			if _, wrote, err := store.RecordMemoryTake(t.Context(), "t1", run.LaunchID, MemoryOutcome{LeftOut: pending,
				Taken: true, OpID: c.held}); err != nil || !wrote {
				t.Fatalf("the premise's take came to %v, %v", wrote, err)
			}
			if _, decided, err := store.DecideEnding(t.Context(), "t1", Decision{
				License: License{WhileIn: Active, Launch: EveryLaunch}, Reason: types.ExecutorFailureSeatRemoved,
				Detail: "the seat left the company"}); err != nil || !decided {
				t.Fatalf("the premise's ending came to %v, %v", decided, err)
			}
			wrote, err := store.SettleMemoryTake(t.Context(), "t1", "op-1",
				func(was executorkeep.LeftOuts) executorkeep.LeftOuts {
					if !slices.Equal(was.Files, pending.Files) {
						t.Errorf("it is handed %+v to settle, want what the take left out", was)
					}
					return c.to
				})
			if err != nil || wrote != c.wrote {
				t.Errorf("settling answered %v, %v, want %v", wrote, err, c.wrote)
			}
			row, _, err := store.Get(t.Context(), "t1")
			if err != nil {
				t.Fatal(err)
			}
			if got := leftOnRow(row); !slices.Equal(got, c.want) || !row.Launch.MemoryTaken {
				t.Errorf("the row names %v, taken %v, want %v and taken", got, row.Launch.MemoryTaken, c.want)
			}
			if len(c.want) == 0 && row.MemoryLeftOut != nil {
				t.Errorf("with nothing left out the row still holds a word of the take, %+v", row.MemoryLeftOut.LeftOuts())
			}
			if c.wrote && len(c.want) != 0 && row.MemoryLeftOut.OpID() != "op-1" {
				t.Errorf("the settled word is under %q, want the take's own operation", row.MemoryLeftOut.OpID())
			}
			if _, err = store.SettleMemoryTake(t.Context(), "t1", "", nil); err == nil {
				t.Error("settling a take of no operation was accepted")
			}
		})
	}
}

// A WORD THAT WAITS NEVER TAKES A TAKEN ROW BACK: one read of a box is told its
// take waits, another lands the same take and its entry is settled, and the
// first's word, written last, would say for good that something waits. A take of
// state files alone waits too, and names none of them pending.
//
// Mutations, each red: let the row take a waiting word over a taken one; tell
// waiting by the files named pending; refuse it on a row nothing took yet; refuse
// every word over a taken one.
func TestAWaitingWordNeverTakesATakenRowBack(t *testing.T) {
	t.Parallel()
	word := func(why executorkeep.LeftOutReason) executorkeep.LeftOuts {
		return executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.md", Why: why}}}
	}
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	run := memoryRun(t, store, "launch-digest", nil)
	for _, step := range []struct {
		name  string
		came  executorkeep.LeftOuts
		waits bool
		wrote bool
		want  []executorkeep.LeftOut
	}{
		{"a waiting word on a row nothing took", word(executorkeep.LeftPending), true, true, word(executorkeep.LeftPending).Files},
		{"the word of the take that landed", word(executorkeep.LeftDelivered), false, true, word(executorkeep.LeftDelivered).Files},
		{"a waiting word over that one", word(executorkeep.LeftPending), true, false, word(executorkeep.LeftDelivered).Files},
		{"a landed take that left nothing out", executorkeep.LeftOuts{}, false, true, nil},
		{"a waiting word over nothing left out", word(executorkeep.LeftPending), true, false, nil},
		{"one of state files alone", word(executorkeep.LeftStateFile), true, false, nil},
	} {
		_, wrote, err := store.RecordMemoryTake(t.Context(), "t1", run.LaunchID,
			MemoryOutcome{LeftOut: step.came, Taken: true, Waits: step.waits, OpID: "op-1"})
		if err != nil || wrote != step.wrote {
			t.Errorf("%s came to %v, %v, want %v", step.name, wrote, err, step.wrote)
		}
		row, _, err := store.Get(t.Context(), "t1")
		if err != nil {
			t.Fatal(err)
		}
		if got := leftOnRow(row); !slices.Equal(got, step.want) || !row.Launch.MemoryTaken {
			t.Errorf("after %s the row names %v, taken %v, want %v and taken", step.name, got,
				row.Launch.MemoryTaken, step.want)
		}
	}
}

// A TAKE THAT WAITS SAYS SO TO THE ROW, whatever its files are named: one of state
// files alone, told late that it waits, leaves the word of the read that landed the
// same take.
//
// Mutation: hand the row the take without saying that it waits.
func TestAWaitingTakeOfStateFilesAloneComesLate(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		run := rig.get("t1")
		writes.waits, writes.left = true, func(MemoryCapture) executorkeep.LeftOuts {
			return executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.json", Why: executorkeep.LeftStateFile}}}
		}
		box.during = func() {
			if _, wrote, err := rig.pending.RecordMemoryTake(t.Context(), "t1", run.LaunchID,
				MemoryOutcome{Taken: true, OpID: "op-1"}); !wrote || err != nil {
				t.Errorf("the other read's word on the row came to %v, %v, want it written", wrote, err)
			}
		}
		if _, _, err := rig.coordinator.readBox(t.Context(), run, BoxReadCollect); err != nil {
			t.Fatalf("readBox: %v", err)
		}
		rig.awaitKeeps()
		if row := rig.get("t1"); len(writes.applied()) != 1 || row.MemoryLeftOut != nil || !row.Launch.MemoryTaken {
			t.Errorf("after %d applies the run names %v left out, taken %v, want one, nothing and taken",
				len(writes.applied()), leftOnRow(row), row.Launch.MemoryTaken)
		}
	})
}

// A READ THAT TOOK NOTHING LOSES TO ONE THAT DID, whichever's write lands last:
// the row refuses it, so nothing goes to the log, where it would stand over
// what the other read applied.
//
// Mutations, each red: let the row take an untaken read over a taken one; hand
// the untaken read on whatever the row answered.
func TestAnUntakenReadLosesToATakenOne(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		run := rig.get("t1")
		want := []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftTooLarge}}
		box.err = errors.New("the box refused it")
		box.during = func() {
			if _, wrote, err := rig.pending.RecordMemoryTake(t.Context(), "t1", run.LaunchID, MemoryOutcome{
				LeftOut: executorkeep.LeftOuts{Files: want}, Taken: true, OpID: "op-1"}); !wrote || err != nil {
				t.Errorf("the other read's word on the row came to %v, %v, want it written", wrote, err)
			}
		}
		if _, _, err := rig.coordinator.readBox(t.Context(), run, BoxReadCollect); err != nil {
			t.Fatalf("readBox: %v", err)
		}
		rig.awaitKeeps()
		if got := writes.applied(); len(got) != 0 {
			t.Errorf("the read that took nothing handed on %+v, want nothing", got)
		}
		if row := rig.get("t1"); !slices.Equal(leftOnRow(row), want) || !row.Launch.MemoryTaken {
			t.Errorf("the run names %v left out, taken %v, want the other read's %v", leftOnRow(row),
				row.Launch.MemoryTaken, want)
		}
	})
}

// memoryRowWrites counts each change of a row's word on its memory.
type memoryRowWrites struct {
	PendingStore
	changes int
}

func (s *memoryRowWrites) RecordMemoryTake(ctx context.Context, turnID, launch string,
	came MemoryOutcome) (string, bool, error) {
	replaced, wrote, err := s.PendingStore.RecordMemoryTake(ctx, turnID, launch, came)
	if wrote {
		s.changes++
	}
	return replaced, wrote, err
}

// A JOB'S LAST READ CHANGES ITS ROW ONCE FOR ITS MEMORY, left-outs or none: the
// box read's budget counts one change.
//
// Mutation: write the mark on its own, beside the left-outs.
func TestATakeOfTheMemoryChangesTheRowOnce(t *testing.T) {
	t.Parallel()
	for name, left := range map[string][]executorkeep.LeftOut{"left out": {{Path: "b.md",
		Why: executorkeep.LeftTooLarge}}, "none left out": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, _ := memoryRig(t)
				rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
				writes.left = func(MemoryCapture) executorkeep.LeftOuts { return executorkeep.LeftOuts{Files: left} }
				store := &memoryRowWrites{PendingStore: rig.coordinator.pending}
				rig.coordinator.pending = store
				if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
					t.Fatalf("readBox: %v", err)
				}
				rig.awaitKeeps()
				if row := rig.get("t1"); store.changes != 1 || !row.Launch.MemoryTaken || !slices.Equal(leftOnRow(row), left) {
					t.Errorf("%d changes left the run naming %v, taken %v, want one saying both", store.changes,
						leftOnRow(row), row.Launch.MemoryTaken)
				}
			})
		})
	}
}

// A LOST JOB'S BOX IS READ FOR ITS MEMORY WHATEVER THE COMPANY KEEPS OF
// SESSIONS: one that keeps none has it taken, and no session.
//
// Mutation: read a loss's box only where sessions are kept, or for its served
// notes.
func TestALossOfACompanyKeepingNoSessionIsReadForItsMemory(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		keep.policy.Keep = false
		writes := &memoryApplies{}
		rig.coordinator.memory = writes
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
			return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
				Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}}
		}
		rig.launchingAs("t1", rigLease, restoredAt("launch-digest"))
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		run := rig.get("t1")
		rig.coordinator.finish(t.Context(), run, ending{fence: fenceOf(run),
			note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
		rig.fireRetries()
		rig.awaitKeeps()
		rig.fireRetries()
		if got := writes.applied(); len(got) != 1 || got[0].State != executorkeep.TakeFinal || len(got[0].Changes) != 1 {
			t.Errorf("the loss handed on %+v, want a.md applied", got)
		}
		if takes := rig.runner.Takes(); len(takes) != 0 {
			t.Errorf("the loss took %d sessions for a company that keeps none", len(takes))
		}
	})
}

// A LAUNCH SEALS WHAT IT HANDED ITS BOX FOR ITS MEMORY'S SCRUB TOO, in a company
// that keeps no session: unsealed, no take of that memory could be scrubbed, so
// none would ever be kept.
//
// Mutation: seal only where sessions are kept.
func TestALaunchSealsForItsMemorysScrubWhereNoSessionIsKept(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		keep.policy.Keep = false
		rig.coordinator.memory = &memoryApplies{}
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, launchReq("t1")); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if rig.handedOf(t, "t1") == "" {
			t.Error("the launch sealed nothing for its memory's scrub")
		}
	})
}

// A LOST JOB'S BOX NOBODY READ HAS ITS MEMORY NAMED UNTAKEN, on this host or
// another's, before its ending reclaims it.
//
// Mutations, each red: end the loss of a box that could not be attached, or
// whose host did not read it, with nothing said of its memory; refuse the word
// of a run whose ending is decided, as every loss's and stop's read's is.
func TestALostBoxNobodyReadNamesItsMemoryUntaken(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(t *testing.T, rig *coordRig, run PendingRun){
		"a box that is gone": func(_ *testing.T, rig *coordRig, run PendingRun) {
			rig.provider.Vanish(run.SandboxID, true)
		},
		"a host that did not answer": func(t *testing.T, rig *coordRig, _ PendingRun) {
			rig.onNode(t, "node-b", &boxAsks{err: ErrBoxHostSilent}, &nudges{})
		},
		"a host nobody can ask": func(t *testing.T, rig *coordRig, _ PendingRun) {
			rig.onNode(t, "node-b", nil, &nudges{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				writes := &memoryApplies{}
				rig.coordinator.memory = writes
				rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
				rig.coordinator.node = "node-a"
				run := rig.launchedBy("t1", "node-a")
				lose(t, rig, run)
				rig.coordinator.finish(t.Context(), run, ending{fence: fenceOf(run),
					note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
				rig.fireRetries()
				rig.awaitKeeps()
				rig.now = rig.now.Add(DefaultHostGrace) // a silent host is asked again until then
				rig.fireRetries()
				got := writes.applied()
				if len(got) != 1 || got[0].State != executorkeep.TakeUntaken || len(got[0].Changes) != 0 ||
					!slices.Equal(got[0].LeftOut.Files, untakenPlace()) {
					t.Errorf("the loss handed on %+v, want its memory named untaken once", got)
				}
			})
		})
	}
}

// EVERY WAY A JOB ENDS WITH ITS BOX UNREAD NAMES ITS MEMORY UNTAKEN, ONCE: a
// stop's, a loss carried on whatever it was lost to, and a loss that ends its
// run with no box left to read.
//
// Mutations, each red on its own arms: end a stop saying nothing of a box it
// could not read; carry a loss on without a word; end a loss that left no box
// as one with nothing to say.
func TestEveryEndOfAnUnreadJobNamesItsMemoryUntaken(t *testing.T) {
	t.Parallel()
	markLost := func(t *testing.T, rig *coordRig, cause LossCause) {
		t.Helper()
		if marked, err := rig.pending.MarkLost(t.Context(), "t1", rig.get("t1").LaunchID,
			JobLoss{Cause: cause, At: rig.now}); err != nil || !marked {
			t.Fatalf("MarkLost = %v, %v", marked, err)
		}
	}
	carriedOn := func(cause LossCause) func(*testing.T, *coordRig) {
		return func(t *testing.T, rig *coordRig) {
			markLost(t, rig, cause)
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if got := rig.resumer.calls(); len(got) != 1 || got[0].Lost == nil {
				t.Fatalf("the lost job's turn was resumed as %+v, want once, carried on", got)
			}
		}
	}
	for name, end := range map[string]func(t *testing.T, rig *coordRig){
		"a stop": func(t *testing.T, rig *coordRig) {
			rig.coordinator.countRun("swe", StatusRunning)
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
				t.Fatalf("StopSeat: %v", err)
			}
		},
		"a stop given up on a silent host": func(t *testing.T, rig *coordRig) {
			rig.coordinator.countRun("swe", StatusRunning)
			rig.onNode(t, "node-b", &boxAsks{err: ErrBoxHostSilent}, &nudges{})
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
				t.Fatalf("StopSeat: %v", err)
			}
			if got := rig.coordinator.memory.(*memoryApplies).applied(); len(got) != 0 {
				t.Fatalf("a stop still waiting for its host handed on %+v, want nothing yet", got)
			}
			rig.now = rig.now.Add(DefaultHostGrace + 2*objstore.AssumedClockSkew)
		},
		"carried on, its box gone":             carriedOn(LossBoxGone),
		"carried on, its node gone":            carriedOn(LossLaunchNodeGone),
		"carried on, its node cut off":         carriedOn(LossLaunchNodeStoreSilent),
		"carried on, its box out of memory":    carriedOn(LossBoxOutOfMemory),
		"carried on, its read after a restart": carriedOn(LossEngineRestarted),
		"a loss that ends its run": func(t *testing.T, rig *coordRig) {
			markLost(t, rig, LossBoxGone)
			run := rig.get("t1")
			rig.coordinator.finish(t.Context(), run, ending{fence: fenceOf(run),
				note: &failureNote{reason: string(LossBoxGone), detail: "the box is gone from its host"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				writes := &memoryApplies{}
				rig.coordinator.memory = writes
				rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
				run := rig.launchWith("t1", restoredAt("launch-digest"))
				rig.provider.Vanish(run.SandboxID, true)
				end(t, rig)
				rig.fireRetries()
				rig.awaitKeeps()
				rig.fireRetries()
				got := writes.applied()
				if len(got) != 1 || got[0].State != executorkeep.TakeUntaken || got[0].Launch != run.LaunchID ||
					len(got[0].Changes) != 0 || !slices.Equal(got[0].LeftOut.Files, untakenPlace()) {
					t.Errorf("the job's end handed on %+v, want its memory named untaken once", got)
				}
			})
		})
	}
}

// A READ THAT TOOK NOTHING SAYS WHAT THE FINAL TAKE ON THE LOG SAID, where the
// row never heard of that take: a node that stopped between its apply and the
// row's write, or a host slower than its asker. The row then marks the job
// taken and names what that take left out, never its directory untaken.
//
// Mutation: put the read's own word on the row whatever the log answers.
func TestAnUntakenReadLearnsOfAFinalTakeTheRowNeverHeardOf(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, box := memoryRig(t)
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		want := []executorkeep.LeftOut{{Path: "b.md", Why: executorkeep.LeftTooLarge}}
		box.err, writes.landed = errors.New("the box refused it"), &executorkeep.LeftOuts{Files: want}
		if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
			t.Fatalf("readBox: %v", err)
		}
		rig.awaitKeeps()
		if row := rig.get("t1"); !slices.Equal(leftOnRow(row), want) || !row.Launch.MemoryTaken {
			t.Errorf("the run names %v left out, taken %v, want the landed take's %v and true", leftOnRow(row),
				row.Launch.MemoryTaken, want)
		}
	})
}

// A LAUNCH LOST BEFORE ITS JOB STARTED SAYS NOTHING OF THE MEMORY: the box its
// row names is an earlier job's or never ran one, so nothing there was changed,
// and a word on it would stand over what that job's own take said. The company
// keeps sessions, so the loss reads the box all the same.
//
// Mutation: hold a job that never started as one with memory due.
func TestALaunchLostBeforeItsJobStartedSaysNothingOfItsMemory(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		writes := &memoryApplies{}
		rig.coordinator.memory = writes
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
		box, err := rig.provider.Create(t.Context(), Spec{TurnID: "t1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe", AgentID: sweID,
			Role: "SWE", Harness: "claude-code", TraceID: "tr-1", CreatedAt: rig.now}, rigLease); err != nil {
			t.Fatal(err)
		}
		if err = rig.pending.AttachSandbox(t.Context(), "t1", BoxRef{SandboxID: box.ID(), Harness: "claude-code",
			PauseTTLSec: DefaultPauseTTL.Seconds()}, rigLease); err != nil {
			t.Fatal(err)
		}
		run := rig.get("t1")
		ended := run
		ended.Ending = &RecordedEnding{Reason: "engine_restarted"}
		if run.Launch.Started || !rig.coordinator.capturesLoss(ended) {
			t.Fatalf("the row says started %v and its loss is read %v, want a launch whose box the loss reads",
				run.Launch.Started, rig.coordinator.capturesLoss(ended))
		}
		rig.coordinator.finish(t.Context(), run, ending{fence: fenceOf(run),
			note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
		rig.fireRetries()
		rig.awaitKeeps()
		rig.fireRetries()
		if got := writes.applied(); len(got) != 0 {
			t.Errorf("a job that never ran handed on %+v, want nothing", got)
		}
	})
}

// A JOB'S WEB USE IS KEPT FOR THE TURN'S LATER JOBS on the run's record: the
// seat's set holds nothing of a job that changed no file, so a later job's note
// would be stored as one of a turn that never read the web.
//
// Mutation: record what a take left out alone.
func TestAJobsWebUseIsKeptForTheTurnsLaterJobs(t *testing.T) {
	t.Parallel()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	writes := &memoryApplies{}
	c := &Coordinator{pending: store, memory: writes, life: t.Context(), recordBudget: time.Second}
	takeOf(t, c, memoryRun(t, store, "launch-1", nil), MemoryTake{Harness: "claude-code", Launch: "launch-1", Web: true})
	if len(writes.got) != 0 {
		t.Fatalf("a job that changed nothing handed on %+v, want nothing", writes.got)
	}
	takeOf(t, c, memoryRun(t, store, "launch-2", nil), MemoryTake{Harness: "claude-code", Launch: "launch-2",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	if len(writes.got) != 1 || !writes.got[0].Provenance.Web {
		t.Errorf("the later job's note was handed on as %+v, want one marked with the turn's web use", writes.got)
	}
}

// A LOSS OWES A MEMORY WHERE ITS JOB STARTED, ITS HARNESS HAS ONE AND NO READ
// TOOK IT, in a company that keeps no session: its box is read for it, or it is
// named where the box is gone, whatever the launch restored.
//
// Mutations, each red: ask for what the launch restored; ask nothing of the
// harness; ask nothing of the job's start, or of an earlier take.
func TestALossOwesTheMemoryOfAStartedJobNothingTook(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		keep.policy.Keep = false
		rig.coordinator.memory = &memoryApplies{}
		carries := func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
		run := rig.launch("t1")
		for name, tc := range map[string]struct {
			shape   func(*PendingRun)
			carries func(context.Context, Sandbox, MemoryRoom) MemoryTake
			owes    bool
		}{
			"its launch restored nothing": {func(r *PendingRun) { r.Launch.MemoryLaunch = "" }, carries, true},
			"its launch restored some":    {func(r *PendingRun) { r.Launch.MemoryLaunch = "launch-1" }, carries, true},
			"it never started":            {func(r *PendingRun) { r.Launch.Started = false }, carries, false},
			"a read took it":              {func(r *PendingRun) { r.Launch.MemoryTaken = true }, carries, false},
			"its harness carries none":    {func(*PendingRun) {}, nil, false},
		} {
			rig.runner.Memory = tc.carries
			lost := func(cause LossCause) PendingRun {
				r := run
				r.Ending, r.Lost = &RecordedEnding{Reason: string(cause)}, &JobLoss{Cause: cause}
				tc.shape(&r)
				return r
			}
			if got := rig.coordinator.capturesLoss(lost(LossEngineRestarted)); got != tc.owes {
				t.Errorf("%s: a loss that leaves its box reads it: %v, want %v", name, got, tc.owes)
			}
			if got := rig.coordinator.memoryGone(lost(LossBoxGone)); got != tc.owes {
				t.Errorf("%s: a loss whose box is gone names its memory: %v, want %v", name, got, tc.owes)
			}
		}
	})
}

// startUnrecorded is a store that answers no write of a job's start.
type startUnrecorded struct{ PendingStore }

func (s startUnrecorded) AttachSandbox(ctx context.Context, turnID string, box BoxRef, fence Fence) error {
	if box.CommandID != "" {
		return errRefusedCall
	}
	return s.PendingStore.AttachSandbox(ctx, turnID, box, fence)
}

// A JOB WHOSE START COULD NOT BE RECORDED IS SAID TO KEEP NOTHING: it ran until
// its launch was abandoned, and its row holds no start for a read to be due.
//
// Mutation: abandon the launch without a word of the memory.
func TestAnAbandonedJobIsSaidToKeepNothingOfItsMemory(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		rig.coordinator.memory = &memoryApplies{}
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake { return MemoryTake{} }
		rig.coordinator.pending = startUnrecorded{rig.pending}
		logs := captureLogs(t)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, launchReq("t1")); !errors.Is(err, errRefusedCall) {
			t.Fatalf("Launch = %v, want the refused record of its start", err)
		}
		if said := logs.String(); !strings.Contains(said, "harness_memory_not_kept") {
			t.Errorf("the abandoned job's memory went unsaid: %q", said)
		}
	})
}
