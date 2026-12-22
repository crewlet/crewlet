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
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// memoryApplies records each capture handed it, and answers left.
type memoryApplies struct {
	mu   sync.Mutex
	got  []MemoryCapture
	left func(MemoryCapture) executorkeep.LeftOuts
}

// applied is every capture handed it so far.
func (m *memoryApplies) applied() []MemoryCapture {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.got)
}

func (m *memoryApplies) ApplyMemory(_ context.Context, c MemoryCapture) (executorkeep.LeftOuts, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, c)
	if m.left == nil {
		return c.LeftOut, nil
	}
	return m.left(c), nil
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
// apply a take whose digest differs; drop the senders at attach.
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
	c := &Coordinator{pending: store, memory: writes}
	given := map[string]string{"skills/deploy/SKILL.md": executorkeep.FileDigest("page")}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest", Beside: given,
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	if len(writes.got) != 1 || !maps.Equal(writes.got[0].Beside, given) {
		t.Fatalf("the take was applied as %+v, want once, naming %v beside its change", writes.got, given)
	}
	prov := writes.got[0].Provenance
	if prov.Turn != "t1" || !prov.Outside || len(prov.Authors) != 2 || writes.got[0].Handle != "swe" {
		t.Errorf("the take was applied as %+v by %s, want turn t1, the sender and the late outside author",
			prov, writes.got[0].Handle)
	}

	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "rewritten",
		Changes: []executorkeep.FileChange{memoryChange("b.md", "b")}})
	if len(writes.got) != 2 || len(writes.got[1].Changes) != 0 {
		t.Fatalf("a take whose box's launch record was rewritten was handed on as %+v, want its naming "+
			"alone", writes.got[1:])
	}
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut.LeftOuts(); l == nil || len(l.Files) != 1 || l.Files[0] != (executorkeep.LeftOut{Path: "b.md",
		Why: executorkeep.LeftUnbased}) {
		t.Errorf("the run records %+v left out, want b.md unbased", l)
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
	writes := &memoryApplies{left: func(c MemoryCapture) executorkeep.LeftOuts {
		var left executorkeep.LeftOuts
		for _, f := range c.Changes {
			left.Add(f.Path, executorkeep.LeftUnapplied)
		}
		return left
	}}
	c := &Coordinator{pending: store, memory: writes}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut.LeftOuts(); l == nil || len(l.Files) != 1 || l.Files[0].Why != executorkeep.LeftUnapplied {
		t.Fatalf("the run records %+v left out, want a.md unapplied", l)
	}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest"})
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

// memoryBeforeSession is a runner that notes the order its box's memory and
// session are taken in, hold answering the memory's take.
type memoryBeforeSession struct {
	*FakeRunner
	hold func(ctx context.Context) error

	order   *[]string
	session func(ctx context.Context) // told the session's take's context as it begins
}

func (r memoryBeforeSession) TakeMemory(ctx context.Context, box Sandbox, scrub []string,
	room MemoryRoom) (MemoryTake, error) {
	*r.order = append(*r.order, "memory")
	if err := r.hold(ctx); err != nil {
		return MemoryTake{}, err
	}
	return r.FakeRunner.TakeMemory(ctx, box, scrub, room)
}

func (r memoryBeforeSession) TakeSession(ctx context.Context, box Sandbox, take SessionTake) (TakenSession, error) {
	*r.order = append(*r.order, "session")
	r.session(ctx)
	return r.FakeRunner.TakeSession(ctx, box, take)
}

// A COLLECTION TAKES ITS JOB'S MEMORY BEFORE ITS SESSION, AND NEVER AT ITS
// COST. A take of the memory that fails, or that hangs until its own time is
// out, is given up: the session is taken after it, whole, and kept. Where the
// read's own time is short the memory's ends early, so the session's take
// still has all of its.
//
// Mutations, each red: take the memory after the session, give the memory no
// deadline of its own, never end it early for the session, or end the read on
// its failure.
func TestACollectionTakesItsMemoryBeforeItsSessionAndNeverAtItsCost(t *testing.T) {
	t.Parallel()
	hangs := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, c := range map[string]struct {
		hold    func(context.Context) error
		spare   time.Duration // the read's time past what the session and its records take, 0 for no deadline
		applied int
		spent   time.Duration // the most the memory's take may last
	}{
		"a take that answers":       {hold: func(context.Context) error { return nil }, applied: 1},
		"a take that fails":         {hold: func(context.Context) error { return errors.New("the box refused it") }},
		"a take that hangs":         {hold: hangs, spent: memoryTakeWait + time.Second},
		"a take in a read cut near": {hold: hangs, spare: time.Minute, spent: time.Minute},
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
				if got := len(writes.applied()); got != c.applied {
					t.Errorf("the memory was applied %d times, want %d", got, c.applied)
				}
				if spent > c.spent {
					t.Errorf("the memory's take was given %v, want at most %v", spent, c.spent)
				}
				if whole := boundOf(false).limits().take; room < whole { // this rig's nodes read the text bound
					t.Errorf("the session's take began with %v left, want its whole %v", room, whole)
				}
			})
		})
	}
}

// THE BOX READ'S BUDGET HOLDS THE MEMORY'S TAKE: a runner that carries its
// harness's memory takes it at every read that is its job's last, so its asker
// waits for the take, its read of the run's row and its one change of it, at
// the host's share. The docs' figures are held: six minutes, and 1,920 s.
//
// Mutation: drop the memory's term from the budget, or one of its parts.
func TestTheBoxReadBudgetHoldsTheMemorysTake(t *testing.T) {
	t.Parallel()
	run := PendingRun{Harness: "claude-code"}
	for _, read := range []BoxRead{BoxReadCollect, BoxReadStop, BoxReadLoss} {
		more := BoxReadBudget(run, read, ThreadTraits{Memory: true}) - BoxReadBudget(run, read, ThreadTraits{})
		if got := more.Round(time.Second); got != 1920*time.Second {
			t.Errorf("a %s of a run whose memory is carried waits %v more, and the docs say 1,920 s", read, got)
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

func (m memoryApplied) ApplyMemory(ctx context.Context, c MemoryCapture) (executorkeep.LeftOuts, error) {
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
	run.MemoryLeftOut = NewRunLeftOut(left)
	const replaced = `{"files":[{"path":"b.md","why":"unbased"}],"more":0}`
	if got := section(run); got != replaced {
		t.Errorf("a new take left %s, want %s", got, replaced)
	}
	var again RunLeftOut
	if err := json.Unmarshal([]byte(replaced), &again); err != nil || again.wire != nil {
		t.Errorf("a section of this build's own keys keeps %s (%v), want nothing", again.wire, err)
	}
}
