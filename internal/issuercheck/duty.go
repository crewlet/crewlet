package issuercheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/oidc"
)

var log = logging.Get("issuer_check")

const (
	// Tick is how often the holder looks for sign-ins to ask about: a silent issuer
	// is tried again a minute later.
	Tick = time.Minute

	// LeaseTTL is how long a holder's claim lasts unrenewed: three ticks, so a node
	// that stops is replaced in minutes, and one batch, begun on a claim at most a
	// tick old, ends within it ([askFor], [writeFor], [endFor]).
	LeaseTTL = 3 * Tick

	// askAfter is how long after a good answer a sign-in is asked about again: ten
	// ticks inside [coord.IssuerCheckEvery], so a try or two that fails still leaves
	// the next good answer within the hour.
	askAfter = coord.IssuerCheckEvery - 10*Tick

	// asksAtOnce is how many sign-ins are asked about at once. FOUR: at a fifth of a
	// second each, a thousand sign-ins take a minute, and the issuer meets no more
	// than a few browsers' load.
	asksAtOnce = 4

	// refusedRest is how long a sign-in rests whose ask was refused. A client the
	// issuer no longer takes is refused for everybody, which at every tick would be
	// a request a minute for each person signed in.
	refusedRest = 10 * time.Minute

	// askFor bounds one ask: the issuer's discovery document and its token endpoint,
	// each at internal/oidc's fifteen seconds.
	askFor = 30 * time.Second

	// writeFor bounds keeping what an ask answered, its tries included, and endFor
	// ending the sessions of one sign-in.
	writeFor = 10 * time.Second
	endFor   = 15 * time.Second

	// writeRetry is the wait between two tries to keep an answer.
	writeRetry = time.Second

	// stopsWithin is how long an ask under way may go on once the node is stopping,
	// so its answer isn't lost.
	stopsWithin = 3 * time.Second

	// passEvery is how often a finished pass is written down: a twelfth of the hour
	// it is judged against, for a write in five minutes at most.
	passEvery = 5 * Tick

	// orphanAfter is how long a record goes unnamed by any live session before it is
	// removed: past the longest sign-in under way, whose session comes last.
	orphanAfter = coord.SignInUnderWay
)

// Why is why a sign-in's sessions are ended.
type Why string

const (
	// WhyOver is the issuer's word that the sign-in is over there.
	WhyOver Why = "over"
	// WhySilent is no good answer for the hour and the grace.
	WhySilent Why = "silent"
	// WhyNothingToAskWith is a sign-in with no refresh token, past the same time.
	WhyNothingToAskWith Why = "nothing_to_ask_with"
)

// Issuer is the relying party ([oidc.RelyingParty]).
type Issuer interface {
	Renew(ctx context.Context, held oidc.RefreshToken, subject string) (oidc.RefreshToken, error)
}

// Options builds a [Duty]. All but Now are required.
type Options struct {
	Issuer  Issuer
	Records coord.IssuerChecks
	Cipher  Cipher

	// Sessions is every live session an issuer's sign-in opened, and whether the
	// list holds them all ([iamdomain.Reader.IssuerCheckedSessions]).
	Sessions func(ctx context.Context) ([]iamdomain.IssuerCheckedSession, bool, error)

	// End ends one session, nil for one that has ended already.
	End func(ctx context.Context, s iamdomain.IssuerCheckedSession, why Why) error

	// Grace is how long the company lets a session go on past the hour with no good
	// answer.
	Grace func() time.Duration

	// Claim claims or renews the duty's lease, where this node is fit to hold it.
	Claim func(ctx context.Context) (bool, error)

	// Fleet is the fleet's time, which ages an answer.
	Fleet fleettime.Clock

	// Now is nil for time.Now.
	Now func() time.Time
}

// Duty asks the issuer about every sign-in, on the node that holds its lease. One
// caller's: [Duty.Serve]. [Duty.Standing] is anybody's.
type Duty struct {
	o Options

	// claimed is when the claim was last won, zero while it is somebody else's.
	claimed time.Time

	// tried is what this holder knows of each sign-in it asked about.
	tried map[uuid.UUID]try

	// silent is whether the last ask was not answered, so the next pass begins with
	// one alone.
	silent bool

	// written is when a finished pass was last written down, zero for never.
	written time.Time

	// orphans is when each record no live session names was first seen so.
	orphans map[uuid.UUID]time.Time

	mu       sync.Mutex
	standing Standing
}

// try is the last ask about one sign-in: when, and whether it was refused, or can't be
// made because this node can't open the token.
type try struct {
	at      time.Time
	refused bool
}

// errSealed is a refresh token this node's keyring does not open.
var errSealed = errors.New("issuercheck: this node can't open the refresh token")

// New builds the duty.
func New(o Options) (*Duty, error) {
	if o.Issuer == nil || o.Records == nil || o.Cipher == nil || o.Sessions == nil || o.End == nil ||
		o.Grace == nil || o.Claim == nil || o.Fleet.IsZero() {
		return nil, errors.New("issuercheck: asking the issuer again needs the issuer, the records, the keyring, " +
			"the sessions, what ends one, the grace, the lease and the fleet's time")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	d := &Duty{o: o}
	d.forget()
	return d, nil
}

// Serve runs the duty until ctx ends.
func (d *Duty) Serve(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		if err := d.Step(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "issuer_check_step_failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// errLost is a claim that is somebody else's now, or may be.
var errLost = errors.New("the lease on asking the issuer again is no longer this node's")

// Step is one tick: claim the lease and, while it is held, one pass.
func (d *Duty) Step(ctx context.Context) error {
	held, err := d.renew(ctx)
	if !held {
		d.forget()
		return err
	}
	if passed := d.pass(ctx); passed != nil {
		if errors.Is(passed, errLost) {
			d.forget()
		}
		err = errors.Join(err, passed)
	}
	return err
}

// forget drops what this holder knows, which another holder makes old.
func (d *Duty) forget() {
	d.tried, d.orphans, d.silent = map[uuid.UUID]try{}, map[uuid.UUID]time.Time{}, false
	d.written = time.Time{}
	d.publish(Standing{})
}

// renew claims the lease, or claims it again, and reports whether one more batch
// fits in it: a claim nobody answered leaves it this node's for the rest of its TTL.
func (d *Duty) renew(ctx context.Context) (bool, error) {
	at := d.o.Now()
	held, err := d.o.Claim(ctx)
	if err != nil {
		return at.Sub(d.claimed) < LeaseTTL-askFor-writeFor-endFor,
			fmt.Errorf("claim the lease on asking the issuer again: %w", err)
	}
	d.claimed = time.Time{}
	if held {
		d.claimed = at
	}
	return held, nil
}

// signIn is one sign-in with a live session: its sessions, and its record where
// there is one.
type signIn struct {
	id       uuid.UUID
	since    fleettime.Proved
	sessions []iamdomain.IssuerCheckedSession
	record   coord.IssuerCheck
	filed    bool
}

// answered is when the issuer last said the sign-in stands.
func (s *signIn) answered() fleettime.Proved {
	if s.filed && s.record.Answered.After(s.since) {
		return s.record.Answered
	}
	return s.since
}

// pass asks about every sign-in that is due, then ends those whose time is over.
func (d *Duty) pass(ctx context.Context) error {
	began := d.o.Fleet.Proved()
	all, whole, err := d.load(ctx)
	if err != nil {
		return err
	}
	refusal, err := d.ask(ctx, d.due(all))
	if err != nil {
		return err
	}
	var failed error
	left := d.o.Grace() + coord.IssuerCheckEvery
	standing := Standing{Held: true, Refusal: refusal}
	undecided := !whole
	for _, s := range all {
		if s.sessions == nil {
			continue
		}
		standing.count(s, d)
		if s.answered().Fresh(d.o.Fleet, left) {
			continue
		}
		if !d.given(s) {
			undecided = true
			continue
		}
		if !s.filed {
			// ASKED OF THE LEADER, since a list may come from a replica that has not
			// heard of a record yet.
			switch _, found, err := d.o.Records.IssuerCheck(ctx, s.id); {
			case err != nil:
				failed = errors.Join(failed, fmt.Errorf("read what sign-in %s is asked with: %w", s.id, err))
				continue
			case found:
				undecided = true
				continue
			}
		}
		why := WhySilent
		if !s.filed {
			why = WhyNothingToAskWith
		}
		failed = errors.Join(failed, d.end(ctx, s, why))
	}
	d.publish(standing)
	if failed != nil || undecided || standing.SignIns == 0 {
		return failed
	}
	return d.finished(ctx, began)
}

// finished writes down that a pass begun at began left no session past its time open,
// by a list that holds them all: what every node goes by ([Watch]).
func (d *Duty) finished(ctx context.Context, began fleettime.Proved) error {
	now := d.o.Now()
	if !d.written.IsZero() && now.Sub(d.written) < passEvery {
		return nil
	}
	if err := d.o.Records.PutIssuerPass(ctx, coord.IssuerPass{Finished: began}); err != nil {
		return fmt.Errorf("write down that the sign-ins were gone through: %w", err)
	}
	d.written = now
	return nil
}

// given is whether a sign-in past its time had its chance: nothing to ask with, an
// issuer that is silent, or an ask of its own this holder saw refused.
func (d *Duty) given(s *signIn) bool { return !s.filed || d.silent || d.tried[s.id].refused }

// load reads the live sessions and the records, by sign-in, and whether these are
// all, and removes the records nothing names.
func (d *Duty) load(ctx context.Context) ([]*signIn, bool, error) {
	// THE RECORDS FIRST: a sign-in writes its record before its session, so one read
	// second would show a session whose record was not there yet.
	records, err := d.o.Records.ListIssuerChecks(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("read what the issuer is asked with: %w", err)
	}
	sessions, whole, err := d.o.Sessions(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("read the sessions the issuer is asked about: %w", err)
	}
	var all []*signIn
	by := map[uuid.UUID]*signIn{}
	for _, s := range sessions {
		id, err := uuid.Parse(s.Check.ID)
		if err != nil {
			return nil, false, fmt.Errorf("session %s names no sign-in this build reads: %w", s.Lineage, err)
		}
		if by[id] == nil {
			by[id] = &signIn{id: id, since: s.Check.Since}
			all = append(all, by[id])
		}
		by[id].sessions = append(by[id].sessions, s)
	}
	var orphans []coord.IssuerCheck
	for _, r := range records {
		if s := by[r.ID]; s != nil {
			s.record, s.filed = r, true
			continue
		}
		orphans = append(orphans, r)
	}
	for id := range d.tried {
		if by[id] == nil {
			delete(d.tried, id)
		}
	}
	return all, whole, d.sweep(ctx, orphans, whole)
}

// sweep removes each record no live session has named for [orphanAfter], which only a
// whole list of the sessions says.
func (d *Duty) sweep(ctx context.Context, orphans []coord.IssuerCheck, whole bool) error {
	seen, now := map[uuid.UUID]time.Time{}, d.o.Now()
	for _, r := range orphans {
		first, known := d.orphans[r.ID]
		if !known || !whole {
			first = now
		}
		if now.Sub(first) >= orphanAfter {
			if _, err := d.o.Records.DeleteIssuerCheck(ctx, r.ID, r.Version); err != nil {
				return fmt.Errorf("remove what the issuer was asked about an ended session with: %w", err)
			}
			continue
		}
		seen[r.ID] = first
	}
	d.orphans = seen
	return nil
}

// due is the sign-ins to ask about now, the longest untried first and then the
// longest unanswered: a refused one never stands before another.
func (d *Duty) due(all []*signIn) []*signIn {
	var out []*signIn
	now := d.o.Now()
	for _, s := range all {
		last := d.tried[s.id]
		if !s.filed || s.record.Answered.Fresh(d.o.Fleet, askAfter) ||
			last.refused && now.Sub(last.at) < refusedRest {
			continue
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(a, b *signIn) int {
		return cmp.Or(d.tried[a.id].at.Compare(d.tried[b.id].at),
			a.record.Answered.Shown().Compare(b.record.Answered.Shown()))
	})
	return out
}

// ask asks about each in batches, until one is not answered. It answers the last
// refusal it met, empty for none.
func (d *Duty) ask(ctx context.Context, due []*signIn) (string, error) {
	refusal := ""
	for len(due) > 0 {
		if ctx.Err() != nil {
			return refusal, ctx.Err()
		}
		if d.o.Now().Sub(d.claimed) >= Tick {
			if held, err := d.renew(ctx); !held {
				return refusal, errors.Join(errLost, err)
			}
		}
		n := min(asksAtOnce, len(due))
		if d.silent {
			n = 1
		}
		batch := due[:n]
		due = due[n:]
		became := make([]error, n)
		var all sync.WaitGroup
		for i, s := range batch {
			all.Go(func() { became[i] = d.askOne(ctx, s) })
		}
		all.Wait()
		if ctx.Err() != nil {
			// A STOPPING NODE CUTS ITS ASKS SHORT, which is no silence of the issuer's.
			return refusal, ctx.Err()
		}
		d.silent = false
		for i, s := range batch {
			err := became[i]
			var refused *oidc.Refusal
			t := try{at: d.o.Now()}
			switch {
			case errors.Is(err, errLost):
				return refusal, err
			case errors.As(err, &refused):
				t.refused, refusal = true, cmp.Or(refused.IssuerError, string(refused.Reason))
			case errors.Is(err, errSealed):
				t.refused = true
			case errors.Is(err, oidc.ErrUnreachable):
				d.silent = true
			}
			d.tried[s.id] = t
			if err != nil {
				log.WarnContext(ctx, "issuer_check_unanswered", "sign_in", s.id, "error", err.Error())
			}
		}
		if d.silent {
			return refusal, nil
		}
	}
	return refusal, nil
}

// askOne asks about one sign-in and takes in the answer: a new token and instant
// kept, or its sessions ended. An error is no good answer.
func (d *Duty) askOne(ctx context.Context, s *signIn) error {
	// FROM THE LEADER, at the version the answer is written at.
	record, found, err := d.o.Records.IssuerCheck(ctx, s.id)
	switch {
	case err != nil:
		return fmt.Errorf("read what to ask with: %w", err)
	case !found:
		s.filed = false
		return nil
	}
	s.record = record
	had, err := unseal(d.o.Cipher, record)
	if err != nil {
		return fmt.Errorf("%w: %w", errSealed, err)
	}
	asked := d.o.Fleet.Proved()
	asking, cancel := lingering(ctx)
	next, answer := d.o.Issuer.Renew(asking, had.token, had.subject)
	cancel()
	if errors.Is(answer, oidc.ErrEnded) {
		return d.end(ctx, s, WhyOver)
	}
	if answer == nil {
		record.Answered = asked
	} else if next == had.token {
		return answer
	}
	if err := d.keep(ctx, s, record, held{subject: had.subject, token: next}); err != nil {
		return err
	}
	return answer
}

// lingering is ctx for an ask, outliving it by [stopsWithin].
func lingering(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithTimeout(context.WithoutCancel(ctx), askFor)
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(stopsWithin, cancel) })
	return out, func() { stop(); cancel() }
}

// keep writes what an ask answered at the version it asked with, trying again while
// the store can't be reached: an answer not kept is a spent token kept.
func (d *Duty) keep(ctx context.Context, s *signIn, record coord.IssuerCheck, next held) error {
	sealed, err := seal(d.o.Cipher, s.id, next)
	if err != nil {
		return err
	}
	record.Sealed = sealed
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeFor)
	defer cancel()
	for {
		kept, won, err := d.o.Records.UpdateIssuerCheck(ctx, record)
		switch {
		case err == nil && won:
			s.record = kept
			return nil
		case err == nil:
			// SOMEBODY ELSE HAS WRITTEN IT, or a try of this one's landed unheard.
			held, found, rerr := d.o.Records.IssuerCheck(ctx, s.id)
			if rerr == nil && found && held.Sealed == sealed {
				s.record = held
				return nil
			}
			return fmt.Errorf("another node has written sign-in %s's answer: %w", s.id, errLost)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("keep sign-in %s's answer: %w", s.id, err)
		case <-time.After(writeRetry):
		}
	}
}

// end ends a sign-in's sessions, then removes its record: while one stands, the
// record is what asks about it again.
func (d *Duty) end(ctx context.Context, s *signIn, why Why) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endFor)
	defer cancel()
	for _, one := range s.sessions {
		if err := d.o.End(ctx, one, why); err != nil {
			return fmt.Errorf("end session %s: %w", one.Lineage, err)
		}
	}
	log.InfoContext(ctx, "issuer_check_ended", "sign_in", s.id, "why", string(why), "sessions", len(s.sessions))
	s.sessions = nil
	if !s.filed {
		return nil
	}
	if _, err := d.o.Records.DeleteIssuerCheck(ctx, s.id, s.record.Version); err != nil {
		// THE SWEEP REMOVES IT, no session naming it now.
		log.WarnContext(ctx, "issuer_check_record_left", "sign_in", s.id, "error", err.Error())
	}
	return nil
}

// Standing is what the holder knows of the issuer, for `/health` and its alarm; the
// zero value is a node that doesn't hold the duty.
type Standing struct {
	// Held is whether this node holds the duty.
	Held bool
	// SignIns is how many sign-ins have a live session, Unanswered how many of them
	// have had no good answer for [coord.IssuerCheckEvery], and Unasked how many have
	// nothing to be asked with.
	SignIns, Unanswered, Unasked int
	// Refusal is the last refusal of the last pass: the issuer's code, or what its
	// answer failed on. Empty for none.
	Refusal string
}

// count adds one sign-in.
func (t *Standing) count(s *signIn, d *Duty) {
	t.SignIns++
	switch {
	case !s.filed:
		t.Unasked++
		if !s.since.Fresh(d.o.Fleet, coord.IssuerCheckEvery) {
			t.Unanswered++
		}
	case !s.answered().Fresh(d.o.Fleet, coord.IssuerCheckEvery):
		t.Unanswered++
	}
}

func (d *Duty) publish(s Standing) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.standing = s
}

// Standing is what the last pass found.
func (d *Duty) Standing() Standing {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.standing
}
