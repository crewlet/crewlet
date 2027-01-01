package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SIGNING OUT ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE goes through the
// data node its callers are checked through ([callerRows]), or it would serve
// sessions it cannot end: its own copy can't close one opened since the copy
// stopped, nor any at all once the node is evicted or the log was built again.
// Where no data node ends it this node still tries, since a copy that merely
// stopped can close what it holds.

const (
	// ownEndBudget is what this node's own attempt at an end is left, and its
	// whole bound. THREE SECONDS: the append and its answer, with
	// [ownEndResolve] inside.
	ownEndBudget = 3 * time.Second

	// ownEndResolve is how long that attempt waits for this node's applier,
	// which on a copy out of service may never apply it. The end is durable
	// without.
	ownEndResolve = time.Second

	// peerEndBudget bounds the ask of the other data nodes: two whole
	// [estate.WayInAttempt], one lost on a node gone silent.
	peerEndBudget = 2 * estate.WayInAttempt
)

// ownEnds is this node's own identity writer, as an end is made through it.
type ownEnds interface {
	Author() iamdomain.Author
	CloseSession(ctx context.Context, lineage, person, reason, opID string) (statelog.Result, error)
	Revoke(ctx context.Context, person, opID, reason string) (statelog.Result, error)
	EndSessions(ctx context.Context, by iamdomain.Author, person, reason,
		opID string) (iamdomain.Ended, error)
}

// SessionEnds ends sessions for the way in (internal/api/authapi's sign-outs):
// through this node's own writer, or through another data node's while this
// node's identity copy is out of service.
type SessionEnds struct {
	engine *Engine
	own    ownEnds
	// out is whether that copy is out of service ([Engine.identityOut]).
	out func(context.Context) bool
}

// SessionEnds ends sessions as whom own writes as, whichever node makes the
// record.
func (e *Engine) SessionEnds(own *iamdomain.Writer) SessionEnds {
	return SessionEnds{engine: e, own: own, out: e.identityOut}
}

// CloseSession ends one session ([iamdomain.Writer.CloseSession]).
func (s SessionEnds) CloseSession(ctx context.Context, lineage, person, reason,
	opID string) (statelog.Result, error) {

	e := s.engine
	if !s.out(ctx) {
		return s.own.CloseSession(ctx, lineage, person, reason, opID)
	}
	ended, err := endThrough(ctx, opID,
		func(ctx context.Context) (iamdomain.Ended, error) {
			return e.router.Ends().Session(ctx, s.own.Author(), lineage, person, reason, opID)
		},
		func(ctx context.Context) (iamdomain.Ended, error) {
			result, err := s.own.CloseSession(ctx, lineage, person, reason, opID)
			return iamdomain.Ended{Result: result}, err
		})
	e.closedThrough(lineage, ended.Result, err)
	return ended.Result, err
}

// closedThrough holds here an end of one session that stands, whichever node made
// it, until this node's own rows have it, and closes what the session had open.
func (e *Engine) closedThrough(lineage string, ended statelog.Result, err error) {
	if err == nil && durable(ended) || errors.Is(err, iamdomain.ErrSessionEnded) {
		e.endedThrough.close(lineage, ended.Position)
		e.identityMoved(iamdomain.Moved{Sessions: []string{lineage}})
	}
}

// Revoke ends everything person holds ([iamdomain.Writer.Revoke]).
func (s SessionEnds) Revoke(ctx context.Context, person, opID, reason string) (
	statelog.Result, error) {

	e := s.engine
	if !s.out(ctx) {
		return s.own.Revoke(ctx, person, opID, reason)
	}
	ended, err := endThrough(ctx, opID,
		func(ctx context.Context) (iamdomain.Ended, error) {
			return e.router.Ends().Sessions(ctx, s.own.Author(), person, reason, opID)
		},
		func(ctx context.Context) (iamdomain.Ended, error) {
			return s.own.EndSessions(ctx, s.own.Author(), person, reason, opID)
		})
	if err == nil && durable(ended.Result) {
		e.revokedThrough(person, ended)
	}
	return ended.Result, err
}

// revokedThrough holds here an end of everything person holds, as
// [Engine.closedThrough] holds one session's.
func (e *Engine) revokedThrough(person string, ended iamdomain.Ended) {
	e.endedThrough.revoke(person, ended.Epoch, ended.Result.Position)
	moved := iamdomain.Moved{People: []string{person}}
	if strings.HasPrefix(person, iam.TokenLoginPrefix) {
		// A TIER A TOKEN'S SESSIONS are held under its login.
		moved.Logins = []string{person}
	}
	e.identityMoved(moved)
}

// durable reports a write whose record is on the log.
func durable(r statelog.Result) bool {
	return r.Outcome == statelog.OutcomeApplied || r.Outcome == statelog.OutcomePending
}

// endMayStand reports a failed ask of the other data nodes that may have an end's
// record behind it: an answer lost, a node gone silent, or a refusal in doubt.
func endMayStand(err error) bool {
	var unserved *estate.ErrUnserved
	if errors.As(err, &unserved) {
		return unserved.Silent() || errors.Is(err, estate.ErrOutcomeUnknown)
	}
	return errors.Is(err, estate.ErrOutcomeUnknown) || iamdomain.EndInDoubt(err)
}

// endThrough is one end asked of the other data nodes, then made here where
// none made it, under one operation id: a second ask of an end that landed finds
// it landed.
//
// AN END EITHER ATTEMPT LEAVES IN DOUBT IS UNKNOWN ([iamdomain.EndInDoubt]),
// whatever the other was refused with: one refusal says nothing of the other's
// record.
//
// ONE BOUND FOR ALL OF IT, the caller's deadline, of which this node's own
// attempt keeps [ownEndBudget] however long the others stay silent.
func endThrough(ctx context.Context, opID string,
	peers, own func(context.Context) (iamdomain.Ended, error)) (iamdomain.Ended, error) {

	budget := peerEndBudget
	if due, bounded := ctx.Deadline(); bounded {
		budget = min(budget, time.Until(due)-ownEndBudget)
	}
	asking, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ended, err := peers(asking)
	if err == nil && durable(ended.Result) || iamdomain.EndRefused(err) {
		return ended, err
	}
	lost := err == nil || endMayStand(err)

	making, cancelOwn := context.WithTimeout(
		statelog.WithResolveBudget(ctx, ownEndResolve), ownEndBudget)
	defer cancelOwn()
	mine, ownErr := own(making)
	switch {
	case ownErr == nil && durable(mine.Result), errors.Is(ownErr, iamdomain.ErrSessionEnded):
		return mine, ownErr
	case ownErr == nil, lost, iamdomain.EndInDoubt(ownErr):
		log.WarnContext(ctx, "identity_end_unknown", "op_id", opID, "asked", err, "own", ownErr)
		return iamdomain.Ended{Result: statelog.Result{Outcome: statelog.OutcomeUnknown,
			OpID: opID}}, nil
	}
	return iamdomain.Ended{}, fmt.Errorf("engine: this node's identity copy is out of "+
		"service (%w), and no data node made the change: %w", ownErr, err)
}

// endedThrough is what was ended here while this node's own copy was out of
// service, each until the rows that answer hold it ([endedThrough.forget]). A
// copy out of service may never take the record, and one back IN service may
// still be behind it, as a copy within the grace is. Who was let back in through
// another node is held beside it, for an older end told of later.
type endedThrough struct {
	mu   sync.Mutex
	held endedView
}

// endedView is what [endedThrough] holds, as one read of the rows is corrected
// by it. Never written once it is handed out.
type endedView struct {
	// sessions is where each closed session's end stands on the identity log,
	// zero for one that had already ended when it was asked for: nothing says
	// where that end is, so it is kept, and stays true.
	sessions map[string]statelog.Position
	people   map[string]endedEpoch

	// edits is each change made to a person's permissions, in the order of their
	// records ([endedView.granted]).
	edits map[string][]grantsMade

	// seats is where each person's last change of login or seat stands
	// ([endedView.seated]).
	seats map[string]iamdomain.Through

	// credentials is where each revoked credential's end stands.
	credentials map[string]statelog.Position

	// everybody is the session generation the company was moved to, as an epoch
	// is a person's.
	everybody endedEpoch
}

// endedEpoch is the revocation epoch a person was moved to, and where.
type endedEpoch struct {
	epoch uint64
	at    statelog.Position

	// gone is a person removed or suspended, who may not act and whose row binds
	// nobody to a seat; stood is where that, or that they may act again, was
	// recorded, with its log where somebody said, zero where neither was.
	gone  bool
	stood iamdomain.Through
}

// grantsMade is one change to a person's permissions, and where.
type grantsMade struct {
	edit iamdomain.GrantsEdit
	at   iamdomain.Through
}

func (t *endedThrough) close(lineage string, at statelog.Position) {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := maps.Clone(t.held.sessions)
	if next == nil {
		next = map[string]statelog.Position{}
	}
	next[lineage] = at
	t.held.sessions = next
}

func (t *endedThrough) revoke(person string, epoch uint64, at statelog.Position) {
	t.move(person, endedEpoch{epoch: epoch, at: at})
}

// gone is [endedThrough.revoke] for a person who may not act from at on.
func (t *endedThrough) gone(person string, epoch uint64, at iamdomain.Through) {
	t.move(person, endedEpoch{epoch: epoch, at: at.At, gone: true, stood: at})
}

// back is a person who may act again from at on. What they held before stays
// ended.
func (t *endedThrough) back(person string, at iamdomain.Through) {
	t.move(person, endedEpoch{at: at.At, stood: at})
}

// move adds one record to what is held of person, each the furthest of its kind:
// a later sign-out lets nobody back in, a removal states no epoch, and of being
// gone and being back the later RECORD stands, whichever answer came last.
func (t *endedThrough) move(person string, to endedEpoch) {
	t.mu.Lock()
	defer t.mu.Unlock()
	held := t.held.people[person]
	to.epoch = max(to.epoch, held.epoch)
	if held.stood.At.Packed() > to.stood.At.Packed() {
		to.gone, to.stood = held.gone, held.stood
	}
	if held.at.Packed() > to.at.Packed() {
		to.at = held.at
	}
	next := maps.Clone(t.held.people)
	if next == nil {
		next = map[string]endedEpoch{}
	}
	next[person] = to
	t.held.people = next
}

// granted is a change to what person may do. One told of twice is held once.
func (t *endedThrough) granted(person string, edit iamdomain.GrantsEdit, at iamdomain.Through) {
	t.mu.Lock()
	defer t.mu.Unlock()
	made := slices.Clone(t.held.edits[person])
	i, told := slices.BinarySearchFunc(made, at.At.Packed(), func(m grantsMade, packed int64) int {
		return cmp.Compare(m.at.At.Packed(), packed)
	})
	if told {
		return
	}
	next := maps.Clone(t.held.edits)
	if next == nil {
		next = map[string][]grantsMade{}
	}
	next[person] = slices.Insert(made, i, grantsMade{edit: edit, at: at})
	t.held.edits = next
}

// moved is a change of person's login or seat, the furthest one held.
func (t *endedThrough) moved(person string, at iamdomain.Through) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.held.seats[person].At.Packed() >= at.At.Packed() {
		return
	}
	next := maps.Clone(t.held.seats)
	if next == nil {
		next = map[string]iamdomain.Through{}
	}
	next[person] = at
	t.held.seats = next
}

func (t *endedThrough) credential(id string, at statelog.Position) {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := maps.Clone(t.held.credentials)
	if next == nil {
		next = map[string]statelog.Position{}
	}
	next[id] = at
	t.held.credentials = next
}

// everybody is [endedThrough.revoke] for the whole company, the furthest of each
// kind too: an end asked for again states where the company stands at the first
// ask's position.
func (t *endedThrough) everybody(generation uint64, at statelog.Position) {
	t.mu.Lock()
	defer t.mu.Unlock()
	held := t.held.everybody
	if held.at.Packed() > at.Packed() {
		at = held.at
	}
	t.held.everybody = endedEpoch{epoch: max(generation, held.epoch), at: at}
}

// before is what own's next read is corrected by, taken BEFORE that read: every end but
// those the rows of a copy IN SERVICE are current through. It drops none
// ([endedThrough.forget]), and [corrected] holds it and the read to one file.
//
// THERE THE POSITIONS ALONE ORDER THE TWO, with neither one's log beside them
// ([iamdomain.Through.Covers]): rows of a log built again serve nothing before
// a reanchor, whose later generation orders after every end made before it. OUT
// OF SERVICE a position may be another log's, so only a record a copy that goes on
// applying holds on the same log is left out, and only of what another server may
// have given back since: that somebody is gone, their permissions, their login and
// their seat.
func (t *endedThrough) before(own ownCallerRows, out bool) endedView {
	if t == nil {
		return endedView{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.held.empty() {
		return t.held
	}
	reached := own.Through()
	if !out {
		return t.held.past(reached)
	}
	view := t.held
	view.people, view.edits = maps.Clone(view.people), editsPast(view.edits, reached.Covers)
	view.seats = maps.Clone(view.seats)
	maps.DeleteFunc(view.seats, func(_ string, at iamdomain.Through) bool { return reached.Covers(at) })
	for person, e := range view.people {
		e.gone = e.gone && !reached.Covers(e.stood)
		view.people[person] = e
	}
	return view
}

// forget drops every end that the rows of a copy in service hold, which are current through
// reached. For a place read of the same file as rows since answered from ([corrected]).
func (t *endedThrough) forget(reached iamdomain.Through) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.held.empty() {
		t.held = t.held.past(reached)
	}
}

// empty is whether v corrects nothing.
func (v endedView) empty() bool {
	return len(v.sessions) == 0 && len(v.people) == 0 && len(v.edits) == 0 &&
		len(v.credentials) == 0 && len(v.seats) == 0 && v.everybody == (endedEpoch{})
}

// past is v without the ends that rows current through reached hold.
func (v endedView) past(reached iamdomain.Through) endedView {
	holds := func(at statelog.Position) bool {
		return reached.Known() && !at.IsZero() && reached.At.Packed() >= at.Packed()
	}
	ended := func(_ string, at statelog.Position) bool { return holds(at) }
	next := endedView{sessions: maps.Clone(v.sessions), people: maps.Clone(v.people),
		edits: editsPast(v.edits, func(at iamdomain.Through) bool { return holds(at.At) }),
		seats: maps.Clone(v.seats), credentials: maps.Clone(v.credentials), everybody: v.everybody}
	maps.DeleteFunc(next.seats, func(_ string, at iamdomain.Through) bool { return holds(at.At) })
	maps.DeleteFunc(next.sessions, ended)
	maps.DeleteFunc(next.credentials, ended)
	maps.DeleteFunc(next.people, func(_ string, e endedEpoch) bool { return holds(e.at) })
	if holds(next.everybody.at) {
		next.everybody = endedEpoch{}
	}
	return next
}

// editsPast is edits without those held says some rows hold.
func editsPast(edits map[string][]grantsMade, held func(iamdomain.Through) bool) map[string][]grantsMade {
	past := maps.Clone(edits)
	for person, made := range past {
		left := slices.DeleteFunc(slices.Clone(made), func(m grantsMade) bool { return held(m.at) })
		if past[person] = left; len(left) == 0 {
			delete(past, person)
		}
	}
	return past
}

// granted is what is left of the permissions a row holds person to have, after the
// changes made since. NEVER MORE THAN THE ROW HOLDS: what was given through another
// node, only rows that hold it may show.
func (v endedView) granted(person string, held []iam.Grant) []iam.Grant {
	made := v.edits[person]
	if len(made) == 0 {
		return held
	}
	left := held
	for _, m := range made {
		left, _ = m.edit.On(left)
	}
	had := iam.Expand(held)
	return slices.DeleteFunc(slices.Clone(left), func(g iam.Grant) bool { return !slices.Contains(had, g) })
}

// of is whether lineage was closed, and the epoch person was moved to.
func (v endedView) of(lineage, person string) (closed bool, epoch uint64) {
	_, closed = v.sessions[lineage]
	return closed, v.people[person].epoch
}

// errMovedSince is a person whose login or seat these rows may have wrong.
var errMovedSince = errors.New("their login or seat was changed through another data node, " +
	"and this node's rows don't hold the change yet")

// seated is whether these rows may say which login and seat are person's.
//
// UNKNOWN UNTIL THEY HOLD THE CHANGE, rather than the new seat from memory: only
// rows say who holds a seat now, and the change made here may not be the last.
// Somebody gone has none, whatever the rows say.
func (v endedView) seated(person string) error {
	if _, moved := v.seats[person]; moved && !v.people[person].gone {
		return errMovedSince
	}
	return nil
}

// session corrects one session's facts from this node's own rows.
func (v endedView) session(lineage, person string, facts *session.Identity) error {
	if err := v.seated(person); err != nil {
		return err
	}
	closed, epoch := v.of(lineage, person)
	if closed {
		// FOUND, whatever these rows hold: an absence there proves nothing.
		facts.Session.Found, facts.Session.Ended = true, true
	}
	facts.Person.Epoch = max(facts.Person.Epoch, epoch)
	facts.Person.Grants = v.granted(person, facts.Person.Grants)
	facts.Generation = max(facts.Generation, v.everybody.epoch)
	if v.people[person].gone {
		facts.Person.Stage = iam.StageSuspended
	}
	return nil
}

// token corrects one machine token's, whose name is id.
func (v endedView) token(id string, row *credential.TokenRow) error {
	if err := v.seated(row.Owner.ID); err != nil {
		return err
	}
	_, epoch := v.of("", row.Owner.ID)
	row.Owner.Epoch = max(row.Owner.Epoch, epoch)
	row.Owner.Grants = v.granted(row.Owner.ID, row.Owner.Grants)
	row.FleetGeneration = max(row.FleetGeneration, v.everybody.epoch)
	if v.people[row.Owner.ID].gone {
		row.Owner.Stage = iam.StageSuspended
	}
	if _, revoked := v.credentials[id]; revoked && row.RevokedAt.IsZero() {
		row.RevokedAt = revokedAlready
	}
	return nil
}

// binding is the row a login names, or none where whoever holds it is gone.
func (v endedView) binding(row iamdomain.Sighting) (iamdomain.Sighting, error) {
	if v.people[row.ID].gone {
		return iamdomain.Sighting{}, nil
	}
	if err := v.seated(row.ID); err != nil {
		return iamdomain.Sighting{}, err
	}
	row.Grants = v.granted(row.ID, row.Grants)
	return row, nil
}

// requester corrects who holds a seat: somebody gone may not act, and holds
// nothing a turn could use.
func (v endedView) requester(held *iamdomain.Requester) error {
	if err := v.seated(held.Person); err != nil {
		return err
	}
	held.Grants = v.granted(held.Person, held.Grants)
	if v.people[held.Person].gone {
		held.Stage, held.Grants = iam.StageSuspended, nil
	}
	return nil
}

// standing corrects a named session's, whose own epoch the answer does not
// carry and own is asked for.
func (v endedView) standing(ctx context.Context, own ownCallerRows, lineage string,
	held *iamdomain.HeldSession) error {

	closed, epoch := v.of(lineage, held.Owner)
	if (epoch > 0 || v.everybody.epoch > 0) && !closed {
		facts, err := own.Resolve(ctx, lineage, held.Owner)
		if err != nil {
			return err
		}
		// ROWS SHORT OF THE COMPANY'S NEW GENERATION hold no session opened since.
		closed = facts.Session.Epoch < epoch || facts.Generation < v.everybody.epoch
	}
	held.Superseded = held.Superseded || closed || v.people[held.Owner].gone
	return nil
}
