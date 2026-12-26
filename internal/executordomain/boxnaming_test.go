package executordomain_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// namingRow is box as the node that asked for its name keeps it.
func namingRow(box executordomain.NewBoxArchive) executorkeep.BoxArchiveRow {
	return executorkeep.BoxArchiveRow{Handle: box.Handle, Turn: box.Turn, ConversationKey: box.ConversationKey,
		Object: box.Object}
}

// namingCall is the call a box is named under, whichever try it is.
func namingCall(box executordomain.NewBoxArchive) executordomain.Call {
	c := engineCall()
	c.OpID = executordomain.BoxArchiveOpID(box.Handle, box.Turn, executordomain.BoxArchiveName, box.Object.Key, "")
	return c
}

// current is a reader of this node whose linearizable reads go through the log: each puts a
// barrier on it and waits until this node has applied everything up to there.
func (n *writeNode) current() *executordomain.Reader {
	n.t.Helper()
	d := executordomain.Domain{}
	reserve, err := statelog.NewReserve(d.Stream(), func(ctx context.Context) (statelog.Usage, error) {
		stats, err := n.log.Stats(ctx)
		return statelog.Usage{Bytes: stats.Bytes, MaxBytes: stats.MaxBytes}, err
	})
	if err != nil {
		n.t.Fatalf("build the gate reserve: %v", err)
	}
	signer, err := recordseal.NewSigner(d.Name(), recordseal.OneKey("k1", "test-material"))
	if err != nil {
		n.t.Fatalf("NewSigner: %v", err)
	}
	index, err := statelog.NewReadIndex(d, d.Stream(), n.log, n.log.Members, signer, reserve,
		executordomain.EncodeBarrier, func() uint32 { return 0 }, nil)
	if err != nil {
		n.t.Fatalf("build the read index: %v", err)
	}
	authority, err := statelog.NewReader(statelog.ReaderDeps{Domain: d, Spec: d.Stream(),
		Mode: statelog.ModeNormal, DB: n.db, Index: index, Waiter: n.waiter,
		Health: func() (statelog.Health, error) {
			at := n.waiter.Reached()
			behind, first, floor := uint64(0), uint64(1), uint64(0)
			return statelog.Health{Position: at, AppliedThrough: at.Seq, Drained: true,
				Floor: statelog.Floor{State: statelog.FloorOK, ReadAt: time.Now()},
				Lag:   &behind, FirstSeq: &first, TrimFloor: &floor}, nil
		},
		Drain: func() float64 { return 2000 }})
	if err != nil {
		n.t.Fatalf("build the read authority: %v", err)
	}
	r, err := executordomain.NewReader(executordomain.ReaderOptions{DB: n.db.Reader(), Log: authority})
	if err != nil {
		n.t.Fatalf("build the reader: %v", err)
	}
	return r
}

// WHAT CAME OF A NAME IS THE LOG'S TO SAY, NEVER ITS ROW'S ALONE. A box whose name landed,
// and which was then released, leaves no row, as one never named does. Told apart by the
// operation, the first is never opened again on the node that sealed it; the second is
// asked for again. A ledger that may have lost the operation says neither.
//
// Mutations, each red: judge by the row alone; read a lost ledger row as never applied;
// ask for the operation under another act or object; take a turn without a session, or one
// naming another object, for a name that may still land.
func TestWhatCameOfABoxesNameIsReadOffItsOperation(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base := newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	want := func(when string, row executorkeep.BoxArchiveRow, want executorkeep.BoxNaming) {
		t.Helper()
		if got, err := n.current().BoxNaming(ctx, row); err != nil || got != want {
			t.Errorf("%s, its name reads (%q, %v), want %q", when, got, err, want)
		}
	}
	ledgerLostUpTo := func(at time.Time) {
		t.Helper()
		if err := n.db.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO statelog_ops_lost (ops_table, lost_before) VALUES (?, ?)
				ON CONFLICT (ops_table) DO UPDATE SET lost_before = excluded.lost_before`,
				executordomain.Domain{}.OpsTable(), store.EncodeTime(at))
			return err
		}); err != nil {
			t.Fatalf("move the ledger's mark: %v", err)
		}
	}
	minted := box.Object.Key.Minted()

	want("before it was asked", namingRow(box), executorkeep.BoxNamingOpen)
	ledgerLostUpTo(minted.Add(time.Second))
	want("with the ledger lost past it", namingRow(box), executorkeep.BoxNamingUnknown)
	ledgerLostUpTo(minted.Add(-time.Second))
	want("with the ledger lost up to it", namingRow(box), executorkeep.BoxNamingOpen)
	stray := namingRow(box)
	stray.Turn = newTurnID()
	want("for a turn that keeps no session", stray, executorkeep.BoxNamingMoot)
	stray = namingRow(box)
	stray.ConversationKey = "chat:b"
	want("for another conversation than its turn's", stray, executorkeep.BoxNamingMoot)

	if res, err := n.writer.NameBoxArchive(ctx, namingCall(box), box); err != nil ||
		res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("name the box: (%+v, %v)", res, err)
	}
	want("named", namingRow(box), executorkeep.BoxNamingNamed)
	other := namingRow(box)
	other.Object.Key = objstore.KeyAt(writerClock)
	want("for another object than its row's", other, executorkeep.BoxNamingMoot)

	ledgerLostUpTo(time.Unix(1, 0)) // so that it answers for the release, minted now
	if res, err := n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, "", box.Object.Key,
		executorkeep.BoxReleaseRestored); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("release the box: (%+v, %v)", res, err)
	}
	want("named, restored and released", namingRow(box), executorkeep.BoxNamingPassed)
	ledgerLostUpTo(minted.Add(time.Second))
	want("released, its ledger row still held past the mark", namingRow(box), executorkeep.BoxNamingPassed)
}

// A NAME ASKED TWICE LANDS ONCE, AND ITS SECOND ANSWER SAYS WHAT BECAME OF THE FIRST: the
// row stands, or the box was named and is gone since. A name sent and not answered is asked
// again for as long as it takes, so the second answer is one the asker acts on.
//
// Mutations, each red: answer a repeat whose row was released as a name that did not land;
// decide the repeat again.
func TestABoxesNameAskedAgainSaysWhatBecameOfIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base := newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	first, err := n.writer.NameBoxArchive(ctx, namingCall(box), box)
	if err != nil {
		t.Fatalf("name the box: %v", err)
	}
	again, err := n.writer.NameBoxArchive(ctx, namingCall(box), box)
	if err != nil || !again.Collapsed || again.Position != first.Position {
		t.Errorf("asked again it answers (%+v, %v), want the first one's place %v", again, err, first.Position)
	}
	if _, err = n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, "", box.Object.Key,
		executorkeep.BoxReleaseRestored); err != nil {
		t.Fatalf("release the box: %v", err)
	}
	again, err = n.writer.NameBoxArchive(ctx, namingCall(box), box)
	if !errors.Is(err, executordomain.ErrBoxArchivePassed) || !again.Collapsed {
		t.Errorf("asked again after its release it answers (%+v, %v), want ErrBoxArchivePassed", again, err)
	}
	if _, err := n.reader().BoxArchive(ctx, "ana", base,
		statelog.Freshness{Level: statelog.ReadStale}); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("the released box reads %v, want ErrNotFound: a repeat named it again", err)
	}
}

// A NODE THAT IS BEHIND CATCHES UP BEFORE IT SAYS A NAME NEVER LANDED. It was away while the
// box's name landed, another node restored the box and its row was released: its own rows
// then hold neither the name nor its operation, exactly as if nothing had ever landed, and
// the box opened again on that would hold work its conversation has left behind.
//
// Mutation, red: read what came of a name off this node's rows as they are.
func TestANodeThatWasAwayLearnsABoxesNameLanded(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	away, other := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	ctx := t.Context()
	base := newTurnID()
	away.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	away.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	other.drain()
	if _, err := other.writer.NameBoxArchive(ctx, namingCall(box), box); err != nil {
		t.Fatalf("name the box: %v", err)
	}
	if _, err := other.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, "", box.Object.Key,
		executorkeep.BoxReleaseRestored); err != nil {
		t.Fatalf("release the box: %v", err)
	}
	if at, end := away.waiter.Reached(), other.waiter.Reached(); at.Seq >= end.Seq {
		t.Fatalf("the node that was away stands at %v, want it behind %v", at, end)
	}
	if got, err := away.current().BoxNaming(ctx, namingRow(box)); err != nil || got != executorkeep.BoxNamingPassed {
		t.Errorf("back again, it reads the name as (%q, %v), want %q", got, err, executorkeep.BoxNamingPassed)
	}
}
