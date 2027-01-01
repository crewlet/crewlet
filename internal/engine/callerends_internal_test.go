package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// endingWriter is an identity writer answering every end alike, this node's own
// or a data node's, and counting them.
type endingWriter struct {
	author iamdomain.Author
	answer iamdomain.Ended
	err    error
	ran    []iamdomain.Author
}

func (w *endingWriter) end(by iamdomain.Author) (iamdomain.Ended, error) {
	w.ran = append(w.ran, by)
	return w.answer, w.err
}

func (w *endingWriter) Author() iamdomain.Author { return w.author }

func (w *endingWriter) CloseSession(context.Context, string, string, string, string) (statelog.Result, error) {
	ended, err := w.end(w.author)
	return ended.Result, err
}

func (w *endingWriter) Revoke(context.Context, string, string, string) (statelog.Result, error) {
	ended, err := w.end(w.author)
	return ended.Result, err
}

func (w *endingWriter) EndSession(_ context.Context, by iamdomain.Author, _, _, _, _ string) (iamdomain.Ended, error) {
	return w.end(by)
}

func (w *endingWriter) EndSessions(_ context.Context, by iamdomain.Author, _, _, _ string) (iamdomain.Ended, error) {
	return w.end(by)
}

func endOutcome(outcome statelog.Outcome) iamdomain.Ended {
	return iamdomain.Ended{Epoch: 3, Result: statelog.Result{Outcome: outcome, OpID: "op-1", Position: endAt}}
}

// endAt is where the end these cases make stands, past every row they begin with.
var endAt = statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Seq: 60}

func unavailableFor(reason statelog.Reason) error { return &statelog.Unavailable{Reason: reason} }

// A SIGN-OUT ON A COPY OUT OF SERVICE HAS THREE ANSWERS: ended, not ended, and
// not known, where an ask was never answered or either refusal may have a record
// behind it. One node's refusal settles nothing about the other's record, and
// this node's own success settles the end whatever became of the ask.
//
// Mutations: read a lost answer as a refusal, or ask of either refusal alone
// whether it leaves a doubt, and an unknown row says "not ended"; try no own
// end, and a stalled copy ends nothing.
func TestAnEndOnACopyOutOfServiceSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	const none statelog.Outcome = ""
	gated := func(dropped bool) error {
		return &statelog.Unavailable{Reason: statelog.ReasonEvicted, Position: endAt, Dropped: dropped}
	}
	served := func(o statelog.Outcome) func(context.Context) (iamdomain.Ended, error) {
		return func(context.Context) (iamdomain.Ended, error) { return endOutcome(o), nil }
	}
	refused := func(err error) func(context.Context) (iamdomain.Ended, error) {
		return func(context.Context) (iamdomain.Ended, error) { return iamdomain.Ended{}, err }
	}
	for name, tc := range map[string]struct {
		peers, own func(context.Context) (iamdomain.Ended, error)
		want       statelog.Outcome
		err        error
		ownRan     bool
	}{
		"a data node ended it":       {peers: served(statelog.OutcomeApplied), want: statelog.OutcomeApplied},
		"a data node says it's over": {peers: refused(iamdomain.ErrSessionEnded), err: iamdomain.ErrSessionEnded},
		"no node, this one can": {peers: refused(&estate.ErrUnserved{}), own: served(statelog.OutcomePending),
			want: statelog.OutcomePending, ownRan: true},
		"no node, nor this one": {peers: refused(&estate.ErrUnserved{}), own: refused(unavailableFor(statelog.ReasonDeferred)),
			err: statelog.ErrUnavailable, ownRan: true},
		"an answer lost, this one can": {peers: refused(estate.ErrOutcomeUnknown), own: served(statelog.OutcomePending),
			want: statelog.OutcomePending, ownRan: true},
		"an answer lost, not this one": {peers: refused(estate.ErrOutcomeUnknown),
			own: refused(unavailableFor(statelog.ReasonEvicted)), want: statelog.OutcomeUnknown, ownRan: true},
		"an answer lost and a node that refused, not this one": {
			peers: refused(fmt.Errorf("%w: %w", estate.ErrOutcomeUnknown, unavailableFor(statelog.ReasonBehind))),
			own:   refused(unavailableFor(statelog.ReasonEvicted)), want: statelog.OutcomeUnknown, ownRan: true},
		"an answer unknown, not this one": {peers: served(statelog.OutcomeUnknown),
			own: refused(unavailableFor(statelog.ReasonEvicted)), want: statelog.OutcomeUnknown, ownRan: true},
		"no node, this one's in doubt": {peers: refused(&estate.ErrUnserved{}), own: refused(gated(false)),
			want: statelog.OutcomeUnknown, ownRan: true},
		"a data node's in doubt, not this one": {peers: refused(gated(false)),
			own: refused(unavailableFor(statelog.ReasonBehind)), want: statelog.OutcomeUnknown, ownRan: true},
		"a data node's dropped, nor this one": {peers: refused(gated(true)),
			own: refused(unavailableFor(statelog.ReasonBehind)), err: statelog.ErrUnavailable, ownRan: true},
		"no node, this one's lost": {peers: refused(&estate.ErrUnserved{}), own: served(statelog.OutcomeUnknown),
			want: statelog.OutcomeUnknown, ownRan: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ran := false
			got, err := endThrough(t.Context(), "op-1", tc.peers, func(ctx context.Context) (iamdomain.Ended, error) {
				ran = true
				return tc.own(ctx)
			})
			if got.Result.Outcome != tc.want || !errors.Is(err, tc.err) || tc.err == nil && err != nil {
				t.Errorf("the end = %q, %v, want %q, %v", got.Result.Outcome, err, tc.want, tc.err)
			}
			if tc.want != none && got.Result.OpID != "op-1" {
				t.Errorf("the end names operation %q, want op-1", got.Result.OpID)
			}
			if ran != tc.ownRan {
				t.Errorf("this node tried it itself = %v, want %v", ran, tc.ownRan)
			}
		})
	}
}

// PEERS SILENT TO THE END LEAVE THIS NODE'S OWN ATTEMPT ITS TIME, and the whole
// end keeps to the one deadline it was given.
//
// Mutation: ask the peers on the caller's own context, and the attempt here
// begins with nothing left.
func TestSilentPeersLeaveTheOwnEndItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, whole := range []time.Duration{ownEndBudget + estate.WayInAttempt, ownEndBudget + 2*peerEndBudget} {
			ctx, cancel := context.WithTimeout(t.Context(), whole)
			begun, left := time.Now(), time.Duration(0)
			_, err := endThrough(ctx, "op-1",
				func(ctx context.Context) (iamdomain.Ended, error) {
					<-ctx.Done()
					return iamdomain.Ended{}, estate.ErrOutcomeUnknown
				},
				func(ctx context.Context) (iamdomain.Ended, error) {
					due, _ := ctx.Deadline()
					left = time.Until(due)
					<-ctx.Done()
					return iamdomain.Ended{}, ctx.Err()
				})
			cancel()
			if err != nil || left != ownEndBudget {
				t.Errorf("of %s, this node's own attempt had %s (%v), want %s", whole, left, err, ownEndBudget)
			}
			if took := time.Since(begun); took > whole || took > peerEndBudget+ownEndBudget {
				t.Errorf("an end given %s took %s", whole, took)
			}
		}
	})
}

// A SIGN-OUT MADE THROUGH A DATA NODE HOLDS HERE AT ONCE: it names the person
// who made it, the session's open connections are let go before it returns, and
// this node's own rows, which may never take the record, stop serving the
// session when every other node has gone silent. A copy back in service and
// still behind the end goes on refusing it, and answers from its rows alone
// once they reach the end.
//
// Mutations: drop identityMoved, and the connection stays; drop the correction
// from callerRows.session, and the session is served again; correct a copy out
// of service alone, and the copy that is back serves it; keep what the rows
// reached, and it is refused on rows that hold the end.
func TestAnEndMadeThroughADataNodeHoldsHereAtOnce(t *testing.T) {
	t.Parallel()
	who := iamdomain.Author{Name: "platform-lead", Kind: iam.KindPerson,
		OperatorID: iam.SessionName(callerLineage)}
	for name, end := range map[string]func(context.Context, SessionEnds) (statelog.Result, error){
		"this session": func(ctx context.Context, s SessionEnds) (statelog.Result, error) {
			return s.CloseSession(ctx, callerLineage, callerPerson, "signed out", "op-1")
		},
		"every session": func(ctx context.Context, s SessionEnds) (statelog.Result, error) {
			return s.Revoke(ctx, callerPerson, "op-1", "signed out everywhere")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newOpenRig(t)
				live := answering(liveCaller(40))
				live.standing = iamdomain.HeldSession{Owner: callerPerson}
				rig.own = live
				rig.served.set(answering(liveCaller(50)))
				if rig.decide(t.Context()); rig.closed != "" {
					t.Fatalf("the connection is let go (%s) before anything ended it", rig.closed)
				}
				peer := &endingWriter{answer: endOutcome(statelog.OutcomeApplied)}
				rig.served.endBy(peer)
				own := &endingWriter{author: who, err: unavailableFor(statelog.ReasonBehind)}
				ends := SessionEnds{engine: rig.engine, own: own, out: func(context.Context) bool { return rig.out }}

				// THE PEER'S READS ARE GONE from here: the end alone says it.
				rig.served.set(nil)
				rig.engine.openRounds.next()
				if result, err := end(t.Context(), ends); err != nil || result.Outcome != statelog.OutcomeApplied {
					t.Fatalf("the end = %+v, %v, want it applied", result, err)
				}
				if len(peer.ran) != 1 || peer.ran[0] != who || len(own.ran) != 0 {
					t.Errorf("the data node ran %+v and this one %+v, want one by %+v there", peer.ran, own.ran, who)
				}
				if rig.closed == "" {
					t.Error("the connection outlived the sign-out that ended its session")
				}
				rows := rig.rows()
				rows.round = nil
				if got := rowOfBearer(t, rows); got == session.RowValid {
					t.Error("this node's own rows serve the session again once no other node answers")
				}
				if held, err := rows.standing(t.Context(), callerLineage, 0); err != nil || !held.Superseded {
					t.Errorf("the session reads %+v, %v by its name, want it over", held, err)
				}
				for _, back := range []struct {
					through uint64
					served  bool
				}{{endAt.Seq - 1, false}, {endAt.Seq, true}} {
					rig.out, rig.own = false, answering(liveCaller(back.through))
					if got := rowOfBearer(t, rig.rows()); (got == session.RowValid) != back.served {
						t.Errorf("a copy back in service with its rows through %d, the end at %d, puts the session on row %v; want them alone to answer = %v",
							back.through, endAt.Seq, got, back.served)
					}
				}
			})
		})
	}
}

// rowOfBearer is the row [openBearer] is on over rows.
func rowOfBearer(t *testing.T, rows callerRows) session.Row {
	t.Helper()
	identity, err := rows.session(t.Context(), callerLineage, callerPerson)
	return session.Standing(openBearer, identity, err).Row
}

// A SOUND COPY MAKES ITS OWN ENDS and asks nobody, and an end that did not land
// is remembered nowhere. Mutation: route whatever the copy's standing, and the
// first asks the data node.
func TestASoundCopyMakesItsOwnEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, out := range []bool{false, true} {
			rig := newOpenRig(t)
			peer := &endingWriter{err: unavailableFor(statelog.ReasonBehind)}
			rig.served.endBy(peer)
			own := &endingWriter{author: iamdomain.Author{Name: "sarah-chen", Kind: iam.KindPerson},
				answer: endOutcome(statelog.OutcomeApplied)}
			if out {
				own.answer, own.err = iamdomain.Ended{}, unavailableFor(statelog.ReasonBehind)
			}
			ends := SessionEnds{engine: rig.engine, own: own, out: func(context.Context) bool { return out }}
			_, err := ends.CloseSession(t.Context(), callerLineage, callerPerson, "signed out", "op-1")
			if (err != nil) != out || len(own.ran) != 1 || (len(peer.ran) > 0) != out {
				t.Errorf("out %v: the end = %v, run %d times here and %d there", out, err, len(own.ran), len(peer.ran))
			}
			if closed, _ := rig.engine.endedThrough.held.of(callerLineage, callerPerson); closed {
				t.Errorf("out %v: the node remembers a session it did not end through another as ended", out)
			}
		}
	})
}

// A MACHINE TOKEN AND A SESSION OPENED LATER ARE HELD TO THE EPOCH everything
// was ended at: the token of a person signed out everywhere stops, and a session
// opened under the new epoch is served. Mutation: mark a person rather than
// their epoch, and the new session is refused.
func TestWhatWasEndedEverywhereIsHeldToItsEpoch(t *testing.T) {
	t.Parallel()
	var ended endedThrough
	ended.revoke(callerPerson, 3, endAt)
	for epoch, want := range map[uint64]bool{2: false, 3: true} {
		facts := liveCaller(50)
		facts.Session.Epoch, facts.Person.Epoch = epoch, epoch
		ended.held.session(callerLineage, callerPerson, &facts)
		bearer := openBearer
		bearer.Epoch, bearer.Lineage = epoch, uuid.MustParse(callerLineage)
		if got := session.Standing(bearer, facts, nil).Row == session.RowValid; got != want {
			t.Errorf("a session opened at epoch %d is served = %v, want %v", epoch, got, want)
		}
	}
	row := routedToken()
	ended.revoke(row.Owner.ID, 3, endAt)
	ended.held.token(routedTokenID, &row)
	if row.Owner.Epoch != 3 || row.Epoch != 2 {
		t.Errorf("the token's owner is at epoch %d and it at %d, want 3 and 2", row.Owner.Epoch, row.Epoch)
	}
}

// EVERYBODY'S END IS HELD UNTIL THE ROWS HAVE THE FURTHEST RECORD OF IT: the first
// ask made again states the later generation at its own, earlier position. Mutation:
// keep the last one told, and rows between the two let everybody back in.
func TestEverybodysEndIsHeldToTheFurthestRecord(t *testing.T) {
	t.Parallel()
	later := endAt
	later.Seq++
	var ended endedThrough
	ended.everybody(2, later)
	ended.everybody(2, endAt)
	if got := ended.held.everybody; got.epoch != 2 || got.at != later {
		t.Errorf("held to generation %d until %v, want 2 until %v", got.epoch, got.at, later)
	}
}

// countedFile is a replicated file by how often it was opened.
type countedFile struct{ openings uint64 }

func (f *countedFile) Opening() uint64 { return f.openings }

// replacedUnder is own rows whose file is replaced, by one that ends at 40, as they are read the
// first times times.
type replacedUnder struct {
	*ownRows
	file  *countedFile
	times int
}

func (o replacedUnder) Resolve(ctx context.Context, lineage, person string) (session.Identity, error) {
	if int(o.file.openings) < o.times {
		o.file.openings++
		o.through = rowsAt(40, tokenDirectory{}).through
	}
	return o.ownRows.Resolve(ctx, lineage, person)
}

// WHAT A LOG'S ROWS HELD BACK IS DROPPED BY THE PLACE OF THE FILE IT IS IN: rows through 60 hold an
// ending at 50, and those of a snapshot put in place as they are read, through 40, don't. It is held
// against them, and dropped once a read was of one file that has it.
//
// Mutations: drop as the place is read; ask nothing again over the new file; never drop.
func TestAnEndingIsDroppedByThePlaceOfItsOwnFile(t *testing.T) {
	t.Parallel()
	at := rowsAt(50, tokenDirectory{}).through.At
	for name, tc := range map[string]struct {
		times       int
		ended, held bool
		err         error
	}{
		"one file that has it":               {},
		"a snapshot without it put in place": {times: 1, ended: true, held: true},
		"and another after it":               {times: 2, held: true, err: statelog.ErrFileReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ended endedThrough
			ended.close(callerLineage, at)
			file := &countedFile{}
			own := replacedUnder{file: file, times: tc.times, ownRows: &ownRows{tokenDirectory: rowsAt(60, tokenDirectory{
				session: func(string, string) session.Identity { return liveCaller(40) }})}}
			got, err := callerRows{own: own, over: &ended, file: file}.session(t.Context(), callerLineage, callerPerson)
			if !errors.Is(err, tc.err) || got.Session.Ended != tc.ended {
				t.Errorf("the session is ended = %v (%v), want %v (%v)", got.Session.Ended, err, tc.ended, tc.err)
			}
			if _, held := ended.held.sessions[callerLineage]; held != tc.held {
				t.Errorf("its ending is held = %v, want %v", held, tc.held)
			}
		})
	}
}

// WHOEVER IS LET BACK IN IS SERVED HERE, from their reactivation's record on: made
// through this server, whichever answer came first, or on any other, once the rows
// of a copy that is out and goes on applying hold it on the same log. A later
// suspension puts them out again, and what they held before it stays ended.
//
// Mutations: keep gone once it was set; let the answer told last stand; read a
// position without its log; forget the end once those rows hold it; ask those rows
// for a later sign-out's position too.
func TestWhoIsLetBackInIsServedHere(t *testing.T) {
	t.Parallel()
	on := func(seq uint64) iamdomain.Through { return rowsAt(seq, tokenDirectory{}).through }
	another := on(61)
	another.KeyedTo = another.KeyedTo.Add(time.Hour)
	gone := func(seq uint64) func(*endedThrough) {
		return func(e *endedThrough) { e.gone(callerPerson, 3, on(seq)) }
	}
	back := func(seq uint64) func(*endedThrough) { return func(e *endedThrough) { e.back(callerPerson, on(seq)) } }
	for name, tc := range map[string]struct {
		told []func(*endedThrough)
		// own is each reading of this node's own rows in turn, and served whether
		// they bind the person on it.
		own    []iamdomain.Through
		served []bool
		// epoch is the revocation epoch still held against what they had.
		epoch uint64
	}{
		"suspended": {told: []func(*endedThrough){gone(60)}, own: []iamdomain.Through{on(40)}, served: []bool{false}, epoch: 3},
		"let back in": {told: []func(*endedThrough){gone(60), back(61)}, own: []iamdomain.Through{on(40)},
			served: []bool{true}, epoch: 3},
		"let back in, told first": {told: []func(*endedThrough){back(61), gone(60)}, own: []iamdomain.Through{on(40)},
			served: []bool{true}, epoch: 3},
		"suspended again": {told: []func(*endedThrough){gone(60), back(61), gone(62)}, own: []iamdomain.Through{on(40)},
			served: []bool{false}, epoch: 3},
		"an older return told again": {told: []func(*endedThrough){gone(60), back(59)}, own: []iamdomain.Through{on(40)},
			served: []bool{false}, epoch: 3},
		"rows that go on applying": {told: []func(*endedThrough){gone(60)},
			own: []iamdomain.Through{on(59), on(60), on(59)}, served: []bool{false, true, false}, epoch: 3},
		"rows that go on applying, signed out since": {
			told: []func(*endedThrough){gone(60), func(e *endedThrough) { e.revoke(callerPerson, 4, on(62).At) }},
			own:  []iamdomain.Through{on(59), on(61), on(64)}, served: []bool{false, true, true}, epoch: 4},
		"rows of another log": {told: []func(*endedThrough){gone(60)}, own: []iamdomain.Through{another},
			served: []bool{false}, epoch: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ended endedThrough
			for _, tell := range tc.told {
				tell(&ended)
			}
			for i, at := range tc.own {
				over := ended.before(&ownRows{tokenDirectory: tokenDirectory{through: at}}, true)
				if bound, err := over.binding(iamdomain.Sighting{ID: callerPerson}); err != nil ||
					(bound.ID != "") != tc.served[i] {
					t.Errorf("on own rows through %v they are served as %+v, %v, want served = %v", at, bound, err, tc.served[i])
				}
			}
			if _, epoch := ended.held.of("", callerPerson); epoch != tc.epoch {
				t.Errorf("what they held is over up to epoch %d, want %d", epoch, tc.epoch)
			}
		})
	}
}

// A PERMISSION TAKEN AWAY THROUGH ANOTHER NODE HOLDS ON THIS SERVER'S OWN ROWS TOO,
// for a session, a token, a login's row and a turn worked for whoever holds a seat,
// until rows on the same log hold the change. What the rows hold is corrected by
// each change in the order of their records, and never to more than they hold.
//
// Mutations: apply the changes in the order they were told; answer what they leave
// uncut; read a position without its log; leave out any one of the four.
func TestAPermissionTakenAwayElsewhereIsNotUsedHere(t *testing.T) {
	t.Parallel()
	const worklet, doclet, admin = iam.GrantWorklet, iam.GrantDoclet, iam.GrantAdmin
	on := func(seq uint64) iamdomain.Through { return rowsAt(seq, tokenDirectory{}).through }
	another := on(61)
	another.KeyedTo = another.KeyedTo.Add(time.Hour)
	takes := func(g ...iam.Grant) iamdomain.GrantsEdit { return iamdomain.GrantsEdit{Remove: g} }
	gives := func(g ...iam.Grant) iamdomain.GrantsEdit { return iamdomain.GrantsEdit{Add: g} }
	whole := func(g ...iam.Grant) iamdomain.GrantsEdit { return iamdomain.GrantsEdit{Set: &g} }
	type told struct {
		at   uint64
		edit iamdomain.GrantsEdit
	}
	for name, tc := range map[string]struct {
		held []iam.Grant
		told []told
		own  iamdomain.Through
		in   bool
		want []iam.Grant
	}{
		"nothing changed": {held: []iam.Grant{worklet}, own: on(40), want: []iam.Grant{worklet}},
		"taken away": {held: []iam.Grant{worklet, doclet}, told: []told{{60, takes(doclet)}}, own: on(40),
			want: []iam.Grant{worklet}},
		"taken and given back": {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}, {61, gives(doclet)}},
			own: on(40), want: []iam.Grant{doclet}},
		"given back, told first": {held: []iam.Grant{doclet}, told: []told{{61, gives(doclet)}, {60, takes(doclet)}},
			own: on(40), want: []iam.Grant{doclet}},
		"told twice": {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}, {61, gives(doclet)}, {60, takes(doclet)}},
			own: on(40), want: []iam.Grant{doclet}},
		"a whole list": {held: []iam.Grant{worklet}, told: []told{{60, whole(doclet)}}, own: on(40)},
		"given, never more than the rows hold": {held: []iam.Grant{worklet}, told: []told{{60, gives(admin)}}, own: on(40),
			want: []iam.Grant{worklet}},
		"an admin left with one app": {held: []iam.Grant{admin}, told: []told{{60, whole(worklet)}}, own: on(40),
			want: []iam.Grant{worklet}},
		"rows that hold it": {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}}, own: on(60),
			want: []iam.Grant{doclet}},
		"rows that hold the first of two": {held: []iam.Grant{worklet, doclet},
			told: []told{{60, takes(doclet)}, {62, takes(worklet)}}, own: on(61), want: []iam.Grant{doclet}},
		"rows of another log":        {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}}, own: another},
		"back in service, behind it": {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}}, own: on(59), in: true},
		"back in service, past it": {held: []iam.Grant{doclet}, told: []told{{60, takes(doclet)}}, own: on(60), in: true,
			want: []iam.Grant{doclet}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ended endedThrough
			for _, made := range tc.told {
				ended.granted(callerPerson, made.edit, on(made.at))
			}
			over := ended.before(&ownRows{tokenDirectory: tokenDirectory{through: tc.own}}, !tc.in)
			facts := liveCaller(40)
			facts.Person.Grants = tc.held
			row := routedToken()
			row.Owner.ID, row.Owner.Grants = callerPerson, tc.held
			holder := iamdomain.Requester{SeatHolder: iamdomain.SeatHolder{Person: callerPerson}, Grants: tc.held}
			bound, err := over.binding(iamdomain.Sighting{ID: callerPerson, Grants: tc.held})
			if err = errors.Join(err, over.session(callerLineage, callerPerson, &facts), over.token(routedTokenID, &row),
				over.requester(&holder)); err != nil {
				t.Fatal(err)
			}
			for where, got := range map[string][]iam.Grant{
				"a session": facts.Person.Grants, "a token's owner": row.Owner.Grants, "a seat's holder": holder.Grants,
				"a login's row": bound.Grants,
			} {
				if !slices.Equal(got, tc.want) {
					t.Errorf("%s may do %v, want %v", where, got, tc.want)
				}
			}
		})
	}
}

// A SEAT OR A LOGIN SOMEBODY LEFT THROUGH ANOTHER NODE IS SHOWN BY NONE OF THIS
// NODE'S OWN ROWS until they hold the change: who that person is is unknown to a
// session, a machine token, an API token bound to them, a service account and a turn
// worked for the seat, and everybody else is served. Somebody gone since is over, not
// unknown.
//
// Mutations: leave out any one reader; hold the change for ever; show what a copy
// back in service and behind it says; read a position without its log.
func TestASeatLeftElsewhereIsNotShownHere(t *testing.T) {
	t.Parallel()
	on := func(seq uint64) iamdomain.Through { return rowsAt(seq, tokenDirectory{}).through }
	another := on(61)
	another.KeyedTo = another.KeyedTo.Add(time.Hour)
	moved := func(person string, seqs ...uint64) func(*endedThrough) {
		return func(e *endedThrough) {
			for _, seq := range seqs {
				e.moved(person, on(seq))
			}
		}
	}
	for name, tc := range map[string]struct {
		told    func(*endedThrough)
		own     iamdomain.Through
		in      bool
		unknown bool
	}{
		"nobody moved":                {told: moved(callerPerson), own: on(40)},
		"moved since":                 {told: moved(callerPerson, 60), own: on(59), unknown: true},
		"moved twice, told backwards": {told: moved(callerPerson, 61, 60), own: on(60), unknown: true},
		"somebody else moved":         {told: moved(callerLineage, 60), own: on(40)},
		"rows that hold it":           {told: moved(callerPerson, 60), own: on(60)},
		"rows of another log":         {told: moved(callerPerson, 60), own: another, unknown: true},
		"back in service, behind it":  {told: moved(callerPerson, 60), own: on(59), in: true, unknown: true},
		"back in service, past it":    {told: moved(callerPerson, 60), own: on(60), in: true},
		"removed since": {told: func(e *endedThrough) { moved(callerPerson, 60)(e); e.gone(callerPerson, 0, on(61)) },
			own: on(40)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir := answering(liveCaller(tc.own.At.Seq))
				dir.through = tc.own
				dir.token = routedToken()
				dir.token.Owner.ID, dir.token.Owner.Found = callerPerson, true
				dir.bound = iamdomain.Sighting{ID: callerPerson, Kind: iam.KindMachine, Stage: iam.StageActive,
					Login: "token:ci", Seat: "jane"}
				dir.holder = &iamdomain.Requester{SeatHolder: iamdomain.SeatHolder{Person: callerPerson, Seat: "jane",
					Stage: iam.StageActive}}
				rows := callerRows{own: &ownRows{tokenDirectory: dir}, over: &endedThrough{}}
				router := statelessWithDirectory(t, &directoryCopy{}).router
				if !tc.in {
					rows.peers = router
				}
				tc.told(rows.over)
				_, sessionErr := rows.session(t.Context(), callerLineage, callerPerson)
				_, tokenErr := rows.machineToken(t.Context(), credential.Token{ID: routedTokenID})
				_, _, boundErr := rows.PersonByLoginVouched(t.Context(), "token:ci")
				_, _, accountErr := rows.serviceAccount(t.Context(), "token:ci")
				read := map[string]error{"a session": sessionErr, "a machine token": tokenErr, "an API token's binding": boundErr,
					"a service account": accountErr}
				if !tc.in {
					// IN SERVICE the router answers a seat, on rows that hold the change.
					_, _, read["a seat's holder"] = rows.requester(t.Context(), router, "jane")
				}
				for where, err := range read {
					if tc.unknown != errors.Is(err, errMovedSince) || !tc.unknown && err != nil {
						t.Errorf("%s = %v, want unknown = %v", where, err, tc.unknown)
					}
				}
			})
		})
	}
}
