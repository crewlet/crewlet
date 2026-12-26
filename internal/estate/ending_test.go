package estate

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ender is a data node's identity writer, answering every end alike and
// recording each it ran.
type ender struct {
	mu     sync.Mutex
	ran    []endSessionArgs
	answer iamdomain.Ended
	err    error
}

func (e *ender) EndSession(_ context.Context, by iamdomain.Author, lineage, person, reason,
	opID string) (iamdomain.Ended, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ran = append(e.ran, endSessionArgs{By: by, Lineage: lineage, Person: person, Reason: reason, OpID: opID})
	return e.answer, e.err
}

func (e *ender) EndSessions(ctx context.Context, by iamdomain.Author, person, reason,
	opID string) (iamdomain.Ended, error) {
	return e.EndSession(ctx, by, "", person, reason, opID)
}

func (e *ender) calls() []endSessionArgs {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]endSessionArgs(nil), e.ran...)
}

var (
	endedAt = iamdomain.Ended{Epoch: 4, Result: statelog.Result{Outcome: statelog.OutcomeApplied,
		OpID: "op-1", Position: statelog.Position{Stream: identityStream, Seq: 70}}}
	signedOut = endSessionArgs{By: iamdomain.Author{Name: "platform-lead", Kind: iam.KindPerson,
		OperatorID: iam.SessionName(sessionLineage)}, Lineage: sessionLineage, Person: sessionPerson,
		Reason: "signed out", OpID: "op-1"}
)

// endThrough asks r for signedOut.
func endThrough(ctx context.Context, r *Router) (iamdomain.Ended, error) {
	return r.Ends().Session(ctx, signedOut.By, signedOut.Lineage, signedOut.Person,
		signedOut.Reason, signedOut.OpID)
}

// AN END CROSSES WHOLE AND ONLY AS ASKED: whom it names as its author, whose
// session it is and the operation it is made under reach the node that runs it,
// and its answer raises the asking node's floor, so the next caller is checked
// on rows that hold it. An end naming nobody is asked of nobody.
//
// Mutations: drop By from endSessionArgs; drop Observe from Ends; drop
// refusedBeforeAsking.
func TestAnEndCrossesWithWhoMadeIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		run := &ender{answer: endedAt}
		f.nodes["data-a"].set(func(n *fakeNode) { n.ends = run })
		got, err := endThrough(t.Context(), f.client)
		if err != nil || got != endedAt {
			t.Fatalf("the end = %+v, %v, want %+v", got, err, endedAt)
		}
		if ran := run.calls(); len(ran) != 1 || ran[0] != signedOut {
			t.Errorf("the data node ran %+v, want %+v", ran, signedOut)
		}
		floors := f.client.floorsFor(opIdentitySession.spec)
		if len(floors) != 1 || floors[0] != endedAt.Result.Position {
			t.Errorf("the next caller is checked at %v, want %v", floors, endedAt.Result.Position)
		}
		if got, err := f.client.Ends().Sessions(t.Context(), signedOut.By, signedOut.Person,
			signedOut.Reason, signedOut.OpID); err != nil || got.Epoch != endedAt.Epoch {
			t.Errorf("everything ended = %+v, %v, want epoch %d", got, err, endedAt.Epoch)
		}
		before := len(run.calls())
		if _, err := f.client.Ends().Session(t.Context(), iamdomain.Author{}, sessionLineage, sessionPerson,
			"signed out", "op-2"); err == nil || len(run.calls()) != before {
			t.Errorf("an end naming nobody = %v and ran %d times, want it refused here", err, len(run.calls())-before)
		}
	})
}

// A DATA NODE TAKES TWENTY-TWO WRITES ON THE IDENTITY LOG AND NO OTHER: a sign-in's
// two, a sign-out's two, the people pages' thirteen (seven that take somebody's access
// away, five that give it, one that changes a login or a seat), and five of one's own
// account, each judged there again ([PeopleChanger]).
// Whoever holds the fleet's bus alone can ask for none: a request is signed under
// the keyring every record of the log is signed under too, so who can ask could
// write the record itself. No other log's write waits as these do.
//
// Mutation: define another write on identityDomain, or drop byTheWayIn from one
// of them.
func TestTheIdentityLogTakesOnlyTheseWritesFromAnotherNode(t *testing.T) {
	t.Parallel()
	var got, wayIn []string
	for name, spec := range registry {
		if spec.domain == identityDomain && spec.class != opRead {
			got = append(got, name)
		}
		if spec.origin == originWayIn {
			wayIn = append(wayIn, name)
		}
	}
	slices.Sort(got)
	slices.Sort(wayIn)
	want := []string{"identity.cancel_invitation", "identity.change_own_password", "identity.create_person",
		"identity.end_session", "identity.end_sessions", "identity.enrol_authenticator", "identity.invite",
		"identity.issue_password_link", "identity.link_issuer", "identity.mint_own_token", "identity.open_session", "identity.reactivate",
		"identity.remove", "identity.remove_issuer_link", "identity.replace_recovery_codes",
		"identity.reset_second_factor",
		"identity.revoke_credential", "identity.set_grants", "identity.set_identity",
		"identity.sign_out_everyone",
		"identity.sign_out_person", "identity.spend_factor", "identity.suspend"}
	if !slices.Equal(got, want) || !slices.Equal(wayIn, want) {
		t.Errorf("the identity log's routed writes are %v and the way in's %v, want %v for both", got, wayIn, want)
	}
}

// A NODE THAT CAN'T END IT LEAVES IT TO THE NEXT, for a reason about that node:
// its rows lack the session, it holds a record it can't read, it publishes
// nothing. A refusal every node would answer is the answer, and so is one with
// a record that may stand behind it.
//
// Mutation: hand every refusal back from wayInHere, and the first two stop at
// the node that refused.
func TestAnEndMovesOnFromANodeThatCannotMakeIt(t *testing.T) {
	t.Parallel()
	at := statelog.Position{Stream: identityStream, Seq: 9}
	for name, tc := range map[string]struct {
		first *ender
		moves bool
		want  func(error) bool
	}{
		"rows without the session": {moves: true,
			first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonBehind, Position: at}}},
		"a record it can't read": {moves: true,
			first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonDeferred, Position: at}}},
		"evicted":           {moves: true, first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonEvicted}}},
		"publishes nothing": {moves: true},
		"already ended": {first: &ender{err: iamdomain.ErrSessionEnded},
			want: func(err error) bool { return errors.Is(err, iamdomain.ErrSessionEnded) }},
		"its person removed": {first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonDeleted}},
			want: iamdomain.EndRefused},
		"dropped at a gate": {first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonEvicted, Position: at}},
			want: iamdomain.EndInDoubt},
		"its own record dropped": {first: &ender{err: &statelog.Unavailable{Reason: statelog.ReasonEvicted,
			Position: at, Dropped: true}},
			want: func(err error) bool { return errors.Is(err, statelog.ErrUnavailable) && !iamdomain.EndInDoubt(err) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				next := &ender{answer: endedAt}
				first.set(func(n *fakeNode) {
					if tc.first != nil {
						n.ends = tc.first
					}
				})
				f.other(first).set(func(n *fakeNode) { n.ends = next })
				got, err := endThrough(t.Context(), f.client)
				if moved := len(next.calls()) == 1; moved != tc.moves {
					t.Fatalf("the next node was asked = %v, want %v (answer %+v, %v)", moved, tc.moves, got, err)
				}
				if tc.moves && (err != nil || got != endedAt) {
					t.Errorf("the end = %+v, %v, want the next node's", got, err)
				}
				if !tc.moves && !tc.want(err) {
					t.Errorf("the end = %v, want the first node's own answer", err)
				}
			})
		})
	}
}

// A SILENT NODE COSTS A SIGN-OUT ONE SHORT WAIT, though its caller has a
// deadline of its own, and the next node is asked under the same operation. With
// every node silent the end is UNKNOWN, never "nobody ran it".
//
// Mutation: drop the attempt from byTheWayIn, and the first node takes the whole
// deadline.
func TestASilentNodeCostsASignOutOneShortWait(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		r := f.router(t, "agent-2", nil)
		hang := make(chan struct{})
		t.Cleanup(func() { close(hang) })
		_, first := f.first(t, r)
		next := &ender{answer: endedAt}
		first.set(func(n *fakeNode) { n.hang = hang })
		f.other(first).set(func(n *fakeNode) { n.ends = next })
		took := func() (time.Duration, error) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*WayInAttempt)
			defer cancel()
			begun := time.Now()
			_, err := endThrough(ctx, r)
			return time.Since(begun), err
		}
		if waited, err := took(); err != nil || waited != WayInAttempt {
			t.Errorf("past a silent node: %v after %v, want an end after %v", err, waited, WayInAttempt)
		}
		if ran := next.calls(); len(ran) != 1 || ran[0].OpID != signedOut.OpID {
			t.Errorf("the next node ran %+v, want the same operation once", ran)
		}
		f.other(first).set(func(n *fakeNode) { n.hang = hang })
		if waited, err := took(); !errors.Is(err, ErrOutcomeUnknown) || waited != 2*WayInAttempt {
			t.Errorf("with both silent: %v after %v, want unknown after %v", err, waited, 2*WayInAttempt)
		}
	})
}
