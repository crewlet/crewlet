package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// keptRecord is a kept box's record as a test writes it.
func keptRecord(box, turn string, at time.Time) sandbox.KeptBox {
	return sandbox.KeptBox{Box: box, Seat: "seat-1", Handle: "swe", Turn: turn, Harness: "claude-code",
		Placement: sandbox.Container, ImageID: "sha256:img", SetupKey: "key-1", Bytes: 1 << 30,
		KeptAt: at, BoxSince: coord.StoredOn[coord.InRuns](at.Add(-time.Hour)), Removed: []string{".config/tool/token"},
		RemovedMore: 2}
}

// A KEPT BOX OUTLIVES A NODE THAT DISCARDS ITS STORE: a node holding no data
// deletes its database at every start, on a volume of its own here, and the
// boxes it kept are still kept by the engine that starts next, whose manager is
// built from the company alone. Its sweep's question is answered yes, and the
// next turn takes the box in place.
//
// Mutation: build the manager's record anywhere but under the company's
// state_dir, and it goes red.
func TestAKeptBoxOutlivesANodeThatDiscardsItsStore(t *testing.T) {
	t.Parallel()
	boxes, database := t.TempDir(), filepath.Join(t.TempDir(), "volume")
	company := parseCompany(t, fmt.Sprintf(`
name: Acme
providers:
  sandbox:
    local: {state_dir: %q}
    default_run_in: direct
  llm:
    main: {model: sonnet}
roles:
  - name: SWE
    llm: main
`, boxes))
	// boot is the node's start: its store opened as scratch, and its sandbox
	// built from the company.
	boot := func() (*store.DB, *sandbox.Manager, *sandbox.Local) {
		db := storetest.OpenNode(t, filepath.Join(database, "node.db"), store.Options{Scratch: true})
		t.Cleanup(func() { _ = db.Close() })
		manager, err := buildSandbox(company, config.EnvOnly(), nil, newFakeCell(nil), nil, boxOwners{fleet: "node-1"}, nil, time.Time{})
		if err != nil || manager == nil {
			t.Fatalf("buildSandbox = %v, %v", manager, err)
		}
		provider, err := manager.Provider(sandbox.Direct)
		if err != nil {
			t.Fatalf("Provider: %v", err)
		}
		return db, manager, provider.(*sandbox.Local)
	}

	db, manager, cell := boot()
	box, _, err := cell.CreateProvisioned(t.Context(), sandbox.Spec{TurnID: "turn-1"}, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	facts, err := cell.KeepBox(t.Context(), box.ID(), nil, nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	record := keptRecord(box.ID(), "turn-1", time.Now().UTC())
	record.Placement, record.ImageID, record.SetupKey = sandbox.Direct, "", facts.SetupKey
	if err := manager.KeptBoxes().Keep(t.Context(), record); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := os.RemoveAll(database); err != nil {
		t.Fatal(err)
	}

	_, manager, cell = boot()
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet: sandboxtest.Fleet(nil), Pushes: noPushes{}, Answers: testAnswers(), Audience: noAudience{},
		Queue: &publishRecorder{}, Pending: sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet),
		Manager: manager, Resume: &resumer{engine: &Engine{}},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	listed, err := manager.HostBoxes(t.Context())
	if err != nil || len(listed) != 1 || listed[0].SandboxID != box.ID() {
		t.Fatalf("the restarted node lists %+v, %v; want the kept box", listed, err)
	}
	if kept, err := coordinator.KeepsBox(t.Context(), manager, listed[0], sandbox.PendingRun{}); err != nil || !kept {
		t.Fatalf("the restarted node's sweep is told the box is kept: %v, %v; want it kept", kept, err)
	}
	if lost, err := manager.KeptBoxes().Take(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "turn-1"}, "turn-2", ""); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	if _, outcome, err := cell.TakeBox(t.Context(), record, sandbox.Spec{TurnID: "turn-2"}); err != nil ||
		outcome != executorkeep.BoxInPlace {
		t.Errorf("TakeBox = %q, %v; want the box in place", outcome, err)
	}
	if entries, err := os.ReadDir(filepath.Join(boxes, "kept")); err != nil || len(entries) == 0 {
		t.Errorf("nothing is recorded under the company's state_dir: %v, %v", entries, err)
	}
}

// boxesLeftOf answers the box a node keeps of one turn, kept, and the sealed
// box the log names of it, sealed, counting the sealed reads.
type boxesLeftOf struct {
	kept       *sandbox.KeptBox
	keptErr    error
	sealed     *executorkeep.BoxArchiveRow
	sealedErr  error
	sealedRead int
	// over is why the launch is over as it asks another node, nil while it is not.
	over error
}

func (b *boxesLeftOf) WhileAsking(ctx context.Context, ask func(context.Context, *sandbox.HeldWait)) error {
	ask(ctx, nil)
	return b.over
}

func (b *boxesLeftOf) KeptBoxOf(_ context.Context, turn, _ string) (sandbox.KeptBox, bool, error) {
	if b.keptErr != nil || b.kept == nil || b.kept.Turn != turn {
		return sandbox.KeptBox{}, false, b.keptErr
	}
	return *b.kept, true, nil
}

func (b *boxesLeftOf) SealedBoxOf(_ context.Context, handle, turn string) (executorkeep.BoxArchiveRow, bool,
	error) {

	b.sealedRead++
	if b.sealedErr != nil || b.sealed == nil || b.sealed.Handle != handle || b.sealed.Turn != turn {
		return executorkeep.BoxArchiveRow{}, false, b.sealedErr
	}
	return *b.sealed, true, nil
}

// A NEXT TURN'S LEAD IS WRITTEN FOR THE BOX ITS LAST TURN LEFT, WHEREVER IT IS:
// kept on this node and waiting, or taken by this turn's own cut launch, the
// in-place lead and no read of the log; kept here but taken by another or gone,
// neither; kept nowhere here, the sealed box the log
// names for the seat's turn, read once; and a read of the log that fails,
// neither, the launch handed that, which ends it. A read of the kept boxes that fails
// costs no sealed box its lead, and with none is said lost, to a launch handed
// the home its cluster did not answer for.
//
// Mutation: read the sealed box under another seat, beside a kept one, or keep
// it on a failed read, return on a failed read of the kept boxes, or hand the
// unread home beside a sealed box or not at all, and this goes red.
func TestANextTurnsLeadIsWrittenForTheBoxItsLastTurnLeft(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	waiting, taken := keptRecord("box-1", "turn-1", at), keptRecord("box-1", "turn-1", at)
	taken.TakenBy = "turn-0"
	own := taken
	own.TakenBy = "turn-2"
	sealed := &executorkeep.BoxArchiveRow{Handle: "swe", Turn: "turn-1", LeftOut: []string{"repo/.env"}}
	for name, tc := range map[string]struct {
		left        boxesLeftOf
		kept, seals bool
		lost        bool
		reads       int
	}{
		"kept here":        {left: boxesLeftOf{kept: &waiting, sealed: sealed}, kept: true},
		"kept here, taken": {left: boxesLeftOf{kept: &taken, sealed: sealed}, lost: true},
		"kept here, taken by this turn's own cut launch": {left: boxesLeftOf{kept: &own, sealed: sealed}, kept: true},
		"sealed":             {left: boxesLeftOf{sealed: sealed}, seals: true, reads: 1},
		"kept nowhere":       {left: boxesLeftOf{}, reads: 1},
		"a read that failed": {left: boxesLeftOf{sealed: sealed, sealedErr: errors.New("no quorum")}, lost: true, reads: 1},
		"kept boxes unread, sealed": {left: boxesLeftOf{keptErr: errors.New("no API server"), sealed: sealed},
			seals: true, reads: 1},
		"kept boxes unread, none sealed": {left: boxesLeftOf{keptErr: errors.New("no API server")}, lost: true, reads: 1},
		"a home its cluster did not answer for": {left: boxesLeftOf{keptErr: &sandbox.HomeUnread{Waited: true}},
			lost: true, reads: 1},
		"a home its cluster did not answer for, sealed": {left: boxesLeftOf{keptErr: &sandbox.HomeUnread{Waited: true},
			sealed: sealed}, seals: true, reads: 1},
		"neither read": {left: boxesLeftOf{keptErr: errors.New("no API server"),
			sealedErr: errors.New("no quorum")}, lost: true, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := tc.left
			basis := runner.SessionBasis{Base: &runner.BaseBasis{Turn: "turn-1"}}
			got := keptBoxBasis(t.Context(), &left, movingNothing{}, boxAsker{handle: "swe", turn: "turn-2"}, basis)
			if (got.Base.Box != nil) != tc.kept || (got.Base.Sealed != nil) != tc.seals || left.sealedRead != tc.reads {
				t.Errorf("the basis holds a kept box %v and a sealed one %v after %d reads, want %v, %v, %d",
					got.Base.Box != nil, got.Base.Sealed != nil, left.sealedRead, tc.kept, tc.seals, tc.reads)
			}
			if got.Base.BoxLost != tc.lost {
				t.Errorf("the basis says its box was taken or is gone %v, want %v", got.Base.BoxLost, tc.lost)
			}
			var unread *sandbox.HomeUnread
			want := tc.lost && errors.As(left.keptErr, &unread) || left.sealedErr != nil
			if handed := got.Base.HomeUnread; (handed != nil) != want || want && handed.Sealed != (left.sealedErr != nil) {
				t.Errorf("the basis hands the launch an unread home %+v, want %v", handed, want)
			}
			if basis.Base.Box != nil || basis.Base.Sealed != nil {
				t.Error("the caller's basis was written through")
			}
		})
	}
}

// A LAUNCH THAT IS OVER AS IT ASKS FOR ITS BOX MAKES NO OTHER: it is handed that it is, and
// ends, the box left where it is for the message's next turn; a box sealed by then is taken.
//
// Mutation: read the ask cut short as the keeper's answer, and the turn starts in a new box.
func TestALaunchOverAsItAsksForItsBoxMakesNoOther(t *testing.T) {
	t.Parallel()
	named := &executorkeep.BoxArchiveRow{Handle: "swe", Turn: "turn-1"}
	named.Object.Key = objstore.KeyAt(time.Now())
	for name, sealed := range map[string]bool{"unanswered": false, "sealed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := boxesLeftOf{over: &sandbox.HomeUnread{Over: true, Err: errors.New("a person stopped it")}}
			mover := &movingTo{moved: movedBox{loss: executorkeep.BoxFailed}, left: &left}
			if sealed {
				mover.moved, mover.then = movedBox{object: named.Object.Key.String()}, named
			}
			basis := runner.SessionBasis{Base: &runner.BaseBasis{Turn: "turn-1", KeptOn: "node-a"}}
			got := keptBoxBasis(t.Context(), &left, mover, boxAsker{handle: "swe", turn: "turn-2"}, basis).Base
			if over := got.HomeUnread != nil && got.HomeUnread.Over; over == sealed || got.BoxLost == sealed ||
				(got.Sealed != nil) != sealed || got.Unmoved != "" {
				t.Errorf("the basis is %+v, want it over: %v", got, !sealed)
			}
		})
	}
}

// movingNothing is a node that asks no keeper: the box is kept here or
// nowhere.
type movingNothing struct{}

func (movingNothing) boxPastAge(time.Time) bool                  { return false }
func (movingNothing) moveKept(context.Context, keptAsk) movedBox { return movedBox{} }

// movingTo is a keeper's answer to the ask, with the row the log names once it
// has answered: then, written into left as the answer comes.
type movingTo struct {
	moved movedBox
	then  *executorkeep.BoxArchiveRow
	left  *boxesLeftOf
	asked []keptAsk
}

func (*movingTo) boxPastAge(time.Time) bool { return false }

func (m *movingTo) moveKept(_ context.Context, ask keptAsk) movedBox {
	m.asked = append(m.asked, ask)
	if m.then != nil {
		m.left.sealed = m.then
	}
	return m.moved
}

// A KEEPER THAT COULD NOT BE ASKED SAYS NOTHING OF ITS BOX: where its presence cannot be
// read, or the ask not sent, the launch's lead says so, and the launch ends, its message to
// wait, rather than start in a new box and leave that one to nobody.
//
// Mutation: read either as a box that failed, and this goes red.
func TestAKeeperThatCouldNotBeAskedSaysNothingOfItsBox(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer")
	e := &Engine{id: "node-b", incarnation: "node-b:1", backends: &Backends{Queue: startedQueue(t, queuememory.NewBroker()),
		Coord: deafLeases{err: silent}}, archiveAsks: &archiveAsks{}}
	moved := e.moveKept(t.Context(), askedFor)
	if !errors.Is(moved.unread, silent) || moved.loss != "" || moved.object != "" {
		t.Fatalf("a keeper whose presence is unread ended the ask %+v, want it unasked", moved)
	}
	if sent := movedOf(sandbox.BoxArchiveReply{Detail: "no route"}, answerUnsent); sent.unread == nil || sent.loss != "" {
		t.Errorf("an ask never sent ended %+v, want its keeper unasked", sent)
	}
	left := boxesLeftOf{}
	got := keptBoxBasis(t.Context(), &left, &movingTo{moved: moved, left: &left}, askedFor.asker,
		runner.SessionBasis{Base: &runner.BaseBasis{Turn: "t2", KeptOn: "node-a"}})
	if unread := got.Base.HomeUnread; unread == nil || !unread.Sealed || !errors.Is(unread, silent) ||
		got.Base.Unmoved != "" {
		t.Errorf("the launch's lead is %+v, want the box not told of", got.Base)
	}
}

// deafLeases is a lease store that answers no read.
type deafLeases struct {
	coord.Backend
	err error
}

func (d deafLeases) Get(context.Context, string) (*coord.Lease, error) { return nil, d.err }

func (d deafLeases) ListLive(context.Context, coord.Class) ([]coord.Lease, error) { return nil, d.err }

// A NEXT TURN RESTORES ONLY THE ROW ITS KEEPER NAMED: where the log names no
// sealed box of its last turn and another node keeps it, the launch asks that
// node, then reads the row again, after the answer, and writes the restored
// lead only where the row names the object the keeper answered with; any
// other row, or an answer naming no object, starts it in a new box, told why.
// All of it the same where this node's own read of the kept boxes failed.
//
// Mutation: restore whatever row the log names after the answer, ask nobody,
// or ask nobody once the kept boxes could not be read, and a case goes red.
func TestANextTurnRestoresOnlyTheRowItsKeeperNamed(t *testing.T) {
	t.Parallel()
	named := &executorkeep.BoxArchiveRow{Handle: "swe", Turn: "turn-1"}
	named.Object.Key = objstore.KeyAt(time.Now())
	other := *named
	other.Object.Key = objstore.KeyAt(time.Now())
	for name, tc := range map[string]struct {
		moved   movedBox
		then    *executorkeep.BoxArchiveRow
		seals   bool
		unmoved executorkeep.BoxLoss
		unread  error
	}{
		"sealed and named":      {moved: movedBox{object: named.Object.Key.String()}, then: named, seals: true},
		"sealed, another named": {moved: movedBox{object: named.Object.Key.String()}, then: &other, unmoved: executorkeep.BoxArchiveMissing},
		"sealed, nothing named": {moved: movedBox{object: named.Object.Key.String()}, unmoved: executorkeep.BoxArchiveMissing},
		"not sealed":            {moved: movedBox{loss: executorkeep.BoxKeeperRefused}, unmoved: executorkeep.BoxKeeperRefused},
		"kept boxes unread, sealed and named": {moved: movedBox{object: named.Object.Key.String()}, then: named,
			seals: true, unread: errors.New("no API server")},
		"kept boxes unread, not sealed": {moved: movedBox{loss: executorkeep.BoxKeeperRefused},
			unmoved: executorkeep.BoxKeeperRefused, unread: errors.New("no API server")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := boxesLeftOf{keptErr: tc.unread}
			mover := &movingTo{moved: tc.moved, then: tc.then, left: &left}
			basis := runner.SessionBasis{Base: &runner.BaseBasis{Turn: "turn-1", KeptOn: "node-a"}}
			got := keptBoxBasis(t.Context(), &left, mover, boxAsker{handle: "swe", turn: "turn-2",
				conversation: "chat:D1"}, basis)
			if want := (keptAsk{keptOn: "node-a", baseTurn: "turn-1", asker: boxAsker{handle: "swe",
				turn: "turn-2", conversation: "chat:D1"}}); len(mover.asked) != 1 || mover.asked[0] != want {
				t.Fatalf("the launch asked %+v, want once, %+v", mover.asked, want)
			}
			if (got.Base.Sealed != nil) != tc.seals || got.Base.Unmoved != tc.unmoved {
				t.Errorf("the basis restores %v, unmoved %q; want %v, %q", got.Base.Sealed != nil,
					got.Base.Unmoved, tc.seals, tc.unmoved)
			}
			if tc.seals && got.Base.Sealed.Object.Key != named.Object.Key {
				t.Errorf("the basis restores %v, want the object the keeper named", got.Base.Sealed.Object.Key)
			}
			if basis.Base.Sealed != nil || basis.Base.Unmoved != "" {
				t.Error("the caller's basis was written through")
			}
		})
	}
}
