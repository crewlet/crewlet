package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// archiveRing is the archive-ask cases' fleet keyring.
var archiveRing = recordseal.OneKey("k1", "the archive ask cases' fleet key material")

// archiveKeeper is node-a's answerer as process owner runs it, counting the
// asks it hands its coordinator (none here, so each is refused as a node
// running no sandbox runtime).
func archiveKeeper(t *testing.T, owner string, handed *atomic.Int32) *archiveAsks {
	t.Helper()
	a, err := newArchiveAsks(archiveRing, "node-a", owner, func() askedSealer {
		handed.Add(1)
		return nil
	}, func(context.Context, string) (string, error) { return "node-b:1", nil }, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// archiveAskOf is node-b's ask of process node for t2's box, sealed.
func archiveAskOf(t *testing.T, a *archiveAsks, node string, edit func(*sandbox.BoxArchiveRequest)) (
	string, []byte) {

	t.Helper()
	req := sandbox.BoxArchiveRequest{Version: sandbox.BoxArchiveWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(7 * time.Minute), WaitMS: (7 * time.Minute).Milliseconds(), Node: node,
		From: "node-b:1", Handle: "swe", BaseTurn: "t2", Turn: "t3", ConversationKey: "chat:D1"}
	if edit != nil {
		edit(&req)
	}
	sealed, err := a.wire.SealRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	return req.ID, sealed
}

// archiveAnswered is a's reply to sealed, opened as the asker of id opens it.
func archiveAnswered(t *testing.T, a *archiveAsks, id string, sealed []byte) sandbox.BoxArchiveReply {
	t.Helper()
	raw, err := a.answer(t.Context(), sealed)
	if err != nil {
		t.Fatalf("the ask was not answered: %v", err)
	}
	reply, why, err := a.wire.OpenReply(raw, id)
	if err != nil || why != "" {
		t.Fatalf("the reply was not believed: %v %s", err, why)
	}
	return reply
}

// AN ARCHIVE ASK REPLAYED AFTER THE NODE RESTARTS SEALS NOTHING: the ask names
// the keeper's boot, so the process after a restart answers `restarted`,
// naming itself for one re-ask, and hands its coordinator nothing; the boot
// it names takes it once, and a copy replayed there is refused as taken.
//
// Mutation: admit an ask for any boot of the node, and this goes red.
func TestAnArchiveAskReplayedAfterTheNodeRestartsSealsNothing(t *testing.T) {
	t.Parallel()
	var before, after atomic.Int32
	first, restarted := archiveKeeper(t, "node-a:1", &before), archiveKeeper(t, "node-a:2", &after)
	id, sealed := archiveAskOf(t, first, "node-a:1", nil)

	if reply := archiveAnswered(t, restarted, id, sealed); reply.Code != sandbox.BoxArchiveRestarted ||
		reply.Boot != "node-a:2" || reply.Node != "node-a:2" {
		t.Errorf("the restarted keeper answered %+v, want restarted naming node-a:2", reply)
	}
	if after.Load() != 0 {
		t.Error("the restarted keeper handed an ask for its earlier boot to its coordinator")
	}
	if reply := archiveAnswered(t, first, id, sealed); reply.Code != sandbox.BoxArchiveRefused ||
		!strings.Contains(reply.Detail, "no sandbox runtime") {
		t.Errorf("the boot asked answered %+v, want the ask carried to its coordinator", reply)
	}
	if reply := archiveAnswered(t, first, id, sealed); reply.Code != sandbox.BoxArchiveRefused || before.Load() != 1 {
		t.Errorf("a copy replayed at the boot asked was answered %+v after %d hand-offs, want refused "+
			"after one", reply, before.Load())
	}
}

// AN ASK THIS BUILD CANNOT READ WHOLE IS REFUSED, AND ANSWERED: another wire
// version, a member this build does not declare, or no wait, each told to
// finish the upgrade at once rather than left to wait out its wait, and none
// handed to the coordinator.
//
// Mutation: hand such an ask on, or leave it unanswered, and this goes red.
func TestAnArchiveAskThisBuildCannotReadIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*sandbox.BoxArchiveRequest){
		"another version": func(r *sandbox.BoxArchiveRequest) { r.Version = sandbox.BoxArchiveWireVersion + 1 },
		"no wait":         func(r *sandbox.BoxArchiveRequest) { r.WaitMS = 0 },
		"no conversation": func(r *sandbox.BoxArchiveRequest) { r.ConversationKey = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var handed atomic.Int32
			keeper := archiveKeeper(t, "node-a:1", &handed)
			id, sealed := archiveAskOf(t, keeper, "node-a:1", edit)
			if reply := archiveAnswered(t, keeper, id, sealed); reply.Code != sandbox.BoxArchiveRefused ||
				!strings.Contains(reply.Detail, "finish the upgrade") || handed.Load() != 0 {
				t.Errorf("answered %+v after %d hand-offs, want refused at once", reply, handed.Load())
			}
		})
	}
	t.Run("an undeclared member", func(t *testing.T) {
		t.Parallel()
		var req sandbox.BoxArchiveRequest
		if err := req.UnmarshalJSON([]byte(`{"v":1,"id":"x","later":true}`)); err != nil {
			t.Fatal(err)
		}
		if why := req.Check(); !strings.Contains(why, "/later") {
			t.Errorf("an ask carrying a member this build does not declare was checked %q", why)
		}
	})
}

// EVERY ENGINE ANSWERS THE ASK, WHATEVER IT RUNS: one with no company yet, and one whose
// company has no sandbox, refuse it rather than leave it to nobody, which an asker takes for a
// node that stopped or is cut off and waits on ([movedOf]).
//
// Mutation: serve the ask only where a sandbox runtime runs, and this goes red.
func TestAnEngineWithoutASandboxStillAnswersTheArchiveAsk(t *testing.T) {
	t.Parallel()
	people, parseErr := config.ParseCompany([]byte("name: Acme\nroles:\n  - name: Dana Founder\n    handle: dana\n    kind: human\n"))
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	for name, company := range map[string]*config.Company{"no company": nil, "a company with no sandbox": people} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
			SeedStore(t, &b)
			e, err := New(t.Context(), Options{Bootstrap: &b, Company: company})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
			if e.sandboxCoordinator() != nil {
				t.Fatal("the premise: this engine runs a sandbox runtime")
			}
			ask := askedFor
			ask.keptOn = e.id
			reply, answer := e.askKeeper(t.Context(), e.incarnation, ask, boxArchiveWait)
			if answer != answerRefused || !strings.Contains(reply.Detail, "no sandbox runtime") {
				t.Errorf("the ask was answered %s: %+v, want it refused by the engine asked", answer, reply)
			}
		})
	}
}

// AN ARCHIVE ASK IS CARRIED OUT ONLY FOR THE SEAT'S HOLDER: its licence is a
// three-valued read of the seat's lease, read anew each time. Held by the
// process the ask comes from, it holds; held by another process (another boot
// of the asker's node included) or by none, it fails; a lease that cannot be
// read fails too, never read as held.
//
// Mutation: accept any holder, compare the holder by node alone, or read an
// unreadable lease as held, and this goes red.
func TestAnArchiveAskIsCarriedOutOnlyForTheSeatsHolder(t *testing.T) {
	t.Parallel()
	req := sandbox.BoxArchiveRequest{From: "node-b:1", Handle: "swe"}
	for _, tc := range []struct {
		name   string
		holder string
		err    error
		held   bool
	}{
		{name: "held by the asker", holder: "node-b:1", held: true},
		{name: "held by another boot of the asker's node", holder: "node-b:2"},
		{name: "held by another node", holder: "node-c:1"},
		{name: "held by none", holder: ""},
		{name: "unreadable", err: errors.New("the coordination store did not answer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &archiveAsks{holder: func(_ context.Context, handle string) (string, error) {
				if handle != "swe" {
					t.Errorf("the lease of %q was read, want the ask's seat", handle)
				}
				return tc.holder, tc.err
			}}
			if err := a.heldBy(req)(t.Context()); (err == nil) != tc.held {
				t.Errorf("licence %v, want held %v", err, tc.held)
			}
		})
	}
}

// sealingAsked is a keeper whose seal of every ask is still running when the
// drain comes: it answers withdrawn once its context ends, as
// [sandbox.Coordinator.SealAsked] does, and not before.
type sealingAsked struct{ asked chan struct{} }

func (s sealingAsked) SealAsked(ctx context.Context, ask sandbox.ArchiveAsk) sandbox.BoxArchiveReply {
	s.asked <- struct{}{}
	<-ctx.Done()
	return sandbox.BoxArchiveReply{Request: ask.Request.ID, Code: sandbox.BoxArchiveWithdrawn}
}

// A DRAIN ANSWERS A WAITING ARCHIVE ASK WITHDRAWN AT ONCE: the withdrawal of
// the serve ends the context the ask is carried out under before it waits for
// the answer, so an ask waiting on a seal is told `withdrawn` as the drain
// begins, and the teardown is not held to the end of the ask's wait.
//
// Mutation: carry the ask out under a context the withdrawal does not end, and
// this goes red (the bubble finds the drain blocked for good).
func TestADrainAnswersAWaitingArchiveAskWithdrawnAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		q := memory.New()
		if err := q.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = q.Stop(context.WithoutCancel(ctx)) }()
		keeper := sealingAsked{asked: make(chan struct{}, 1)}
		asks, err := newArchiveAsks(archiveRing, "node-a", "node-a:1", func() askedSealer { return keeper },
			func(context.Context, string) (string, error) { return "node-b:1", nil }, signedasktest.Uncounted)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{id: "node-a", backends: &Backends{Queue: q}, archiveAsks: asks}
		if err := e.armArchiveAsks(ctx); err != nil {
			t.Fatal(err)
		}
		id, sealed := archiveAskOf(t, asks, "node-a:1", nil)
		replied := make(chan [][]byte, 1)
		go func() {
			replies, _ := q.Ask(ctx, boxArchiveSubject("node-a"), sealed, 1)
			replied <- replies
		}()
		<-keeper.asked

		began := time.Now()
		e.stopArchiveAsks(ctx)
		if held := time.Since(began); held != 0 {
			t.Errorf("the drain was held %v by an ask waiting on a seal, want none", held)
		}
		replies := <-replied
		if len(replies) != 1 {
			t.Fatalf("the waiting ask was answered %d times, want once", len(replies))
		}
		reply, why, err := asks.wire.OpenReply(replies[0], id)
		if err != nil || why != "" {
			t.Fatalf("the reply was not believed: %v %s", err, why)
		}
		if reply.Code != sandbox.BoxArchiveWithdrawn {
			t.Errorf("a drain answered the waiting ask %+v, want withdrawn", reply)
		}
	})
}
