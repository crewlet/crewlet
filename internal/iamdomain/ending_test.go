package iamdomain_test

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// stoppedNode is a second node on the rig's log, node-b, whose own copy holds
// what the log held when it stopped applying.
type stoppedNode struct {
	writer *iamdomain.Writer
	// rebuilt says the log it finds is not the one its rows came from.
	rebuilt atomic.Bool
	// apply brings its rows to the log's end, for a case whose node goes on.
	apply func() error
}

// identity is node-b's reading of the stream.
type identity struct {
	*rigWaiter
	node *stoppedNode
}

func (identity) StandsAt() (statelog.BadRecord, bool) { return statelog.BadRecord{}, false }

func (i identity) StreamIdentity() error {
	if i.node.rebuilt.Load() {
		return statelog.ErrStreamRecreated
	}
	return nil
}

// stopped builds node-b over a store of its own, applies the log as it stands,
// and hands that store to prepare.
func (r *writeRig) stopped(prepare func(*sql.Tx) error) *stoppedNode {
	r.t.Helper()
	const name = "node-b"
	db := openNodeEstate(r.t, "node-b's store")
	waiter := &rigWaiter{at: statelog.Position{Stream: iamdomain.Domain{}.Stream().Name}}
	applier, consumed := iamdomain.NewApplier(name, nil), uint64(0)
	apply := func() (err error) {
		consumed, err = applyLog(r.t, r.log, r.verifier, db, applier, consumed, brokerAt, waiter.reach)
		return err
	}
	if err := apply(); err != nil {
		r.t.Fatalf("apply the log on %s: %v", name, err)
	}
	if err := db.Tx(r.t.Context(), prepare); err != nil {
		r.t.Fatalf("prepare %s's rows: %v", name, err)
	}
	spec := iamdomain.Domain{}.Stream()
	rows, err := iamdomain.NewRows(db.Reader(), spec)
	if err != nil {
		r.t.Fatal(err)
	}
	fence := iamdomain.NewFence(db.Reader(), name)
	fence.Floor = func(context.Context, uint32) (uint64, error) { return 0, nil }
	fence.Ends = func(ctx context.Context) (statelog.LogEnds, error) {
		first, last, err := r.log.Bounds(ctx)
		return statelog.LogEnds{First: first, Last: last}, err
	}
	fence.Committed = waiter.Committed
	reserve, err := statelog.NewReserve(spec, func(ctx context.Context) (statelog.Usage, error) {
		stats, err := r.log.Stats(ctx)
		return statelog.Usage{Bytes: stats.Bytes, MaxBytes: stats.MaxBytes}, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	node := &stoppedNode{apply: apply}
	publisher, err := statelog.NewPublisher(statelog.Deps{
		Domain: iamdomain.Domain{}, Spec: spec, Log: r.log, Rows: rows,
		Fence: fence, Signer: testSigner(r.t),
		Standings: r.log, Peers: statelogtest.NoPeers,
		Records: statelog.VerifiedLog{Log: r.log, Verifier: r.verifier},
		Gates:   iamdomain.NewGates(db.Reader()),
		Waiter:  waiter, Voids: waiter, Identity: identity{waiter, node}, Admission: reserve,
		NodeID: name, Generation: func() uint32 { return 0 },
		// NOTHING HERE EVER APPLIES AGAIN, so a longer wait for it only waits.
		ResolveBudget: 10 * time.Millisecond,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	node.writer, err = iamdomain.NewWriter(iamdomain.WriterDeps{
		Publisher: publisher, DB: db.Reader(), Seats: r.seats, Events: r.events,
		Actor: name, ActorKind: iamdomain.NodeKind, Grants: []iam.Grant{iam.GrantAdmin},
		Now: func() time.Time { return brokerAt }, Fleet: fleetAt(brokerAt),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return node
}

// retainUnread files a record about person that this node could not decode.
func retainUnread(ctx context.Context, tx *sql.Tx, person string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_log_deferred
		(position, subject, subject_kind, subject_id, payload, stored_at)
		VALUES (1, 'crewlet.iam.person.x', 'person', ?, x'00', 0)`, person); err != nil {
		return err
	}
	for _, path := range iamdomain.PeopleScope(person).Resolve(iamdomain.PersonSubject(person)).Paths {
		if _, err := tx.ExecContext(ctx, `INSERT INTO iam_log_deferred_scope
			(position, path) VALUES (1, ?)`, path); err != nil {
			return err
		}
	}
	return nil
}

// A SESSION A NODE'S OWN COPY CAN'T END IS ENDED BY A DATA NODE'S, in each of
// the four states such a copy is in: the session was opened after it stopped,
// it holds a record it can't read about the person, the node was evicted, or
// the log was built again. Each refuses the close for its own reason, having
// published nothing, and the same end under the same operation id then lands
// through the other node, naming whom the first named.
//
// Mutation: give EndSession's record its own writer's author, and the trail
// names node-a.
func TestASessionAStoppedCopyCannotEndIsEndedByADataNode(t *testing.T) {
	t.Parallel()
	author := iamdomain.Author{Name: "sarah-chen", Kind: iam.KindPerson,
		OperatorID: "session:s1"}
	for name, tc := range map[string]struct {
		// opened opens the session after the copy stopped.
		opened, evicted, rebuilt bool
		prepare                  func(ctx context.Context, tx *sql.Tx, person string) error
		want                     statelog.Reason
	}{
		"opened after it stopped": {opened: true, want: statelog.ReasonBehind},
		"a record it can't read": {want: statelog.ReasonDeferred,
			prepare: retainUnread},
		"evicted":             {evicted: true, want: statelog.ReasonEvicted},
		"the log built again": {rebuilt: true, want: statelog.ReasonWrongStream},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := enrolForSessions(t, rig)
			open := func() string { return rig.openSession(person, time.Now().UTC().Add(time.Hour)) }
			var lineage string
			if !tc.opened {
				lineage = open()
			}
			if tc.evicted {
				if err := rig.during(func() error {
					_, err := rig.writer.EvictNode(t.Context(), statelog.NewOpID(time.Now(), "evict"), "node-b")
					return err
				}); err != nil {
					t.Fatalf("evict node-b: %v", err)
				}
			}
			rig.drain()
			out := rig.stopped(func(tx *sql.Tx) error {
				if tc.prepare == nil {
					return nil
				}
				return tc.prepare(t.Context(), tx, person)
			})
			out.rebuilt.Store(tc.rebuilt)
			if tc.opened {
				lineage = open()
			}
			before, err := rig.end(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			opID := statelog.NewOpID(time.Now(), "logout")
			var refused *statelog.Unavailable
			if _, err := out.writer.CloseSession(t.Context(), lineage, person, "signed out", opID); !errors.As(err, &refused) || refused.Reason != tc.want {
				t.Fatalf("the stopped copy's own close = %v, want it refused as %s", err, tc.want)
			}
			if after, err := rig.end(t.Context()); err != nil || after != before {
				t.Fatalf("that refusal left the log at %d (%v), want %d: it published something", after, err, before)
			}
			var ended iamdomain.Ended
			if err := rig.during(func() (err error) {
				ended, err = rig.node.EndSession(t.Context(), author, lineage, person, "signed out", opID)
				return err
			}); err != nil || ended.Result.Outcome != statelog.OutcomeApplied {
				t.Fatalf("the data node's end = %+v, %v, want it applied", ended, err)
			}
			got := rig.column(`SELECT CASE WHEN ended_at > 0 THEN 'ended' ELSE 'live' END
				FROM iam_sessions WHERE lineage = ?`, lineage)
			if len(got) != 1 || got[0] != "ended" {
				t.Errorf("the session reads %v, want it ended", got)
			}
			if by := rig.column(`SELECT actor || '|' || operator_id FROM iam_history
				WHERE person_id = ? AND reason = 'signed out'`, person); len(by) != 1 || by[0] != "sarah-chen|session:s1" {
				t.Errorf("the trail names %v, want the person who signed out", by)
			}
		})
	}
}

// AN END MADE FOR ANOTHER NODE RESTS ON THESE ROWS: a session they hold as
// somebody else's is refused, and one they don't hold is left to a node that
// does, with nothing published either way.
//
// Mutation: pass nil for the missing row in EndSession and the second lands.
func TestAnEndMadeForAnotherNodeIsHeldToTheseRows(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	lineage := rig.openSession(person, time.Now().UTC().Add(time.Hour))
	before, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	by := iamdomain.Author{Name: "node-b", Kind: iamdomain.NodeKind}
	end := func(lineage, person string) error {
		_, err := rig.node.EndSession(t.Context(), by, lineage, person, "signed out",
			statelog.NewOpID(time.Now(), "logout"))
		return err
	}
	if err := end(lineage, "018f3a9c-0000-7000-8000-0000000000ff"); !errors.Is(err, iamdomain.ErrRefused) ||
		!iamdomain.EndRefused(err) {
		t.Errorf("ending somebody else's session = %v, want it refused for good", err)
	}
	var refused *statelog.Unavailable
	if err := end("018f3a9c-0000-7000-8000-00000000b0ff", person); !errors.As(err, &refused) ||
		refused.Reason != statelog.ReasonBehind || iamdomain.EndRefused(err) {
		t.Errorf("ending a session these rows don't hold = %v, want another node asked", err)
	}
	if after, err := rig.end(t.Context()); err != nil || after != before {
		t.Errorf("the refusals left the log at %d (%v), want %d", after, err, before)
	}
}

// AN END OF EVERY SESSION SAYS THE EPOCH IT MOVED THE PERSON TO, which a node
// whose rows will not take the record holds their sessions to.
//
// Mutation: answer the epoch the decision read, and it is the one before.
func TestEndingEverySessionSaysTheEpochItMovedTo(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	var before uint64
	for end := range 2 {
		var ended iamdomain.Ended
		if err := rig.during(func() (err error) {
			ended, err = rig.node.EndSessions(t.Context(), iamdomain.Author{Name: "sarah-chen", Kind: iam.KindPerson},
				person, "signed out everywhere", statelog.NewOpID(time.Now(), "logout-all"))
			return err
		}); err != nil {
			t.Fatalf("end %d: %v", end, err)
		}
		rig.drain()
		seen, err := rig.reader(t).Resolve(t.Context(), "", person)
		if err != nil {
			t.Fatalf("read the person after end %d: %v", end, err)
		}
		if ended.Epoch <= before || ended.Epoch != seen.Person.Epoch {
			t.Errorf("end %d says epoch %d after %d, want the later one these rows hold, %d",
				end, ended.Epoch, before, seen.Person.Epoch)
		}
		before = ended.Epoch
	}
}
