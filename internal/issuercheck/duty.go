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

	// askAfter is the longest after a good answer that a sign-in is asked about again:
	// ten ticks inside [coord.IssuerCheckEvery], so a try or two that fails still
	// leaves the next good answer within the hour. Sooner where the token says that it
	// lives for less than twice that ([nextAfter]).
	askAfter = coord.IssuerCheckEvery - 10*Tick

	// askApart is the soonest: an issuer whose tokens live for less than twice this
	// may let one die between two asks, which is logged.
	askApart = 5 * Tick

	// asksAtOnce is how many sign-ins are asked about at once. FOUR: at a fifth of a
	// second each, a thousand sign-ins take a minute, and the issuer meets no more
	// than a few browsers' load.
	asksAtOnce = 4

	// refusedRest is how long a sign-in rests whose ask was refused. A client the
	// issuer no longer takes is refused for everybody, which at every tick would be
	// a request a minute for each person signed in.
	refusedRest = 10 * time.Minute

	// handsOnAfter is how long a holder goes without a good answer, or with a token it
	// can't open, before it gives its lease back, since another node may reach the
	// issuer, or hold the key: past a node's first minutes, whose network may not be up,
	// and a hiccup of the issuer's. stayOff is how long it then leaves the lease alone,
	// three times what a peer needs to claim it.
	handsOnAfter = 10 * Tick
	stayOff      = 3 * Tick

	// asksOfOne is how many times a silent issuer is asked about the same sign-in
	// before the next one's turn: its answers may be what is lost, and each lost one
	// can cost a spent token. And how many silences about one sign-in alone it takes to
	// end it, or an issuer that answers every other ask would sign people out.
	asksOfOne = 10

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
	// WhyNothingToAskWith is a sign-in with no refresh token this issuer takes, past
	// the same time.
	WhyNothingToAskWith Why = "nothing_to_ask_with"
)

// Issuer is the relying party ([oidc.RelyingParty]).
type Issuer interface {
	Issuer() string
	ClientID() string
	Renew(ctx context.Context, held oidc.RefreshToken, subject string) (oidc.Refresh, error)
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

	// Claim claims or renews the duty's lease where this node is fit to hold it, and
	// gives it back where it isn't, or doesn't want it.
	Claim func(ctx context.Context, wanted bool) (bool, error)

	// Fleet is the fleet's time, which ages an answer.
	Fleet fleettime.Clock

	// Now is nil for time.Now.
	Now func() time.Time
}

// Duty asks the issuer about every sign-in, on the node that holds its lease. One
// caller's: [Duty.Serve]. [Duty.Standing] is anybody's.
type Duty struct {
	o Options

	// client is whose tokens this node asks with ([clientAt]).
	client string

	// claimed is when the claim was last won, zero while it is somebody else's.
	claimed time.Time

	// tried is what this holder knows of each sign-in it asked about.
	tried map[uuid.UUID]try

	// alone is whether the next ask is about one sign-in, and the rest wait for what
	// comes of it: a holder's first, and one after an answer that didn't come or that
	// the store didn't take.
	alone bool

	// probe is the sign-in a silent issuer is asked about, and probed how many times.
	probe  uuid.UUID
	probed int

	// doubt is the sign-in whose silence may be its own: the next ask is about somebody
	// else ([Duty.witness]). once is whether that one brought no answer either, and checked
	// whether one more didn't, so the trouble is the issuer's until a good answer comes.
	doubt         uuid.UUID
	once, checked bool

	// unkept are the answers the store hasn't taken yet: one batch's at most, since
	// nobody is asked meanwhile. LOSING THE LEASE KEEPS THEM, each being the only token
	// its sign-in has, until the store takes them or shows another node's in their place.
	unkept []coord.IssuerCheck

	// since is when this holding's stretch without a good answer began, zero for none,
	// shut since when it has held a token it can't open, and off until when it leaves the
	// lease to another node.
	since, shut, off time.Time

	// run is when this NODE's run without a good answer began, zero for none, and
	// handed whether another node could have had the lease in it. LOSING THE LEASE KEEPS
	// THEM, or where no node reaches the issuer nothing would ever end; a good answer by
	// any node ends the run ([latest]).
	run    fleettime.Proved
	handed bool

	// told is whether the log has said that the issuer's tokens live too short.
	told bool

	// written is when a finished pass was last written down, zero for never.
	written time.Time

	// orphans is when each record no live session names was first seen so.
	orphans map[uuid.UUID]time.Time

	mu       sync.Mutex
	standing Standing
}

// try is what this node knows of its asks about one sign-in: when the last one was, and
// whether it rests now. silent is an answer that didn't come, after which an over may be
// all that the issuer says of the token it spent.
type try struct {
	at     time.Time
	rests  bool
	silent bool

	// bad is what the asks since the last good answer came to, times how many in a row
	// came to it, and first when that began. away is whether another node could have had
	// the lease since, and version the record's, whose token this node can't open.
	bad     word
	times   int
	first   fleettime.Proved
	away    bool
	version uint64

	// after is when the first refusal since a good answer about somebody else came.
	after fleettime.Proved

	// own is a silence about this one alone ([Duty.settle]), and given whether the
	// sign-in had its chance ([Duty.bad]).
	own, given bool
}

var (
	// errSealed is a refresh token this node's keyring does not open.
	errSealed = errors.New("issuercheck: this node can't open the refresh token")

	// errUnkept is an answer the store didn't take.
	errUnkept = errors.New("issuercheck: the issuer's answer isn't kept yet")
)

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
	d := &Duty{o: o, client: clientAt(o.Issuer.Issuer(), o.Issuer.ClientID()), tried: map[uuid.UUID]try{}}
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

var (
	// errLost is a claim that is somebody else's now, or may be.
	errLost = errors.New("the lease on asking the issuer again is no longer this node's")

	// errUnheard is a claim the store didn't answer, so who holds the lease isn't known.
	errUnheard = errors.New("claim the lease on asking the issuer again")
)

// Step is one tick: claim the lease and, while it is held, one pass.
func (d *Duty) Step(ctx context.Context) error {
	// WITHOUT THE LEASE TOO, since the holder asks with a spent token until then. The
	// version it is written at keeps it from replacing what another node wrote.
	taken := d.keepLeft(ctx)
	if d.o.Now().Before(d.off) {
		_, err := d.renew(ctx, false)
		return err
	}
	held, err := d.renew(ctx, true)
	if !held {
		if err == nil {
			d.left()
		}
		d.lost(err)
		return err
	}
	if taken && (d.long(d.since) || d.long(d.shut)) {
		// BEFORE THE ASKS, whose silence takes time: a holder that let go after them would
		// do so later in the minute than it ticks, and pass over whoever ticks in between,
		// the same node each time. NOT WITH AN ANSWER AT HAND, whose token is spent.
		return errors.Join(err, d.handOn(ctx))
	}
	if passed := d.pass(ctx, taken); passed != nil {
		if errors.Is(passed, errLost) {
			d.lost(passed)
		}
		err = errors.Join(err, passed)
	}
	return err
}

// left takes in that another node may have the lease now: it could reach the issuer, or
// open what this one can't.
func (d *Duty) left() {
	d.handed = d.handed || !d.run.IsZero()
	for id, t := range d.tried {
		t.away = true
		d.tried[id] = t
	}
}

// lost gives up this holding, by what became of the claim. WHERE NOBODY ANSWERED IT WHAT
// WAS FOUND STANDS, or a store that takes no write would clear the alarm that says so. An
// answer not kept yet is said whoever holds the lease, since its token is only here.
func (d *Duty) lost(why error) {
	found := Standing{}
	if errors.Is(why, errUnheard) {
		found = d.Standing()
	}
	d.forget()
	found.Unkept = len(d.unkept)
	d.publish(found)
}

// forget drops what holds for one holding of the lease. What was refused stays known, and
// is asked about again at once. THE NEXT HOLDING BEGINS WITH SOMEBODY ELSE THAN THE PROBE,
// which may be the only one the issuer is silent about.
func (d *Duty) forget() {
	for id, t := range d.tried {
		t.rests = false
		if id != d.probe {
			t.at = time.Time{}
		}
		d.tried[id] = t
	}
	d.orphans = map[uuid.UUID]time.Time{}
	d.alone, d.told, d.probe, d.probed, d.doubt = true, false, uuid.Nil, 0, uuid.Nil
	d.since, d.shut, d.written = time.Time{}, time.Time{}, time.Time{}
	d.publish(Standing{})
}

// good ends the run without a good answer, and this holding's stretch of it.
func (d *Duty) good() {
	d.since = time.Time{}
	d.over()
}

// over ends the run alone.
func (d *Duty) over() {
	d.run, d.handed, d.once, d.checked = fleettime.Proved{}, false, false, false
}

// long is whether what this holding has had since then lasts long enough to hand on.
func (d *Duty) long(since time.Time) bool {
	return !since.IsZero() && d.o.Now().Sub(since) >= handsOnAfter
}

// handOn gives the lease back for [stayOff]. WHAT WAS FOUND STANDS MEANWHILE, or a lone
// node's alarm would clear while nothing is better.
func (d *Duty) handOn(ctx context.Context) error {
	// NO WARNING, since one person refused for good moves it every few minutes. Each ask
	// without an answer has one ([Duty.ask]).
	log.DebugContext(ctx, "issuer_check_handed_on", "unanswered", d.long(d.since), "unopened", d.long(d.shut))
	found := d.Standing()
	found.Unkept = len(d.unkept)
	d.left()
	d.forget()
	d.publish(found)
	d.off = d.o.Now().Add(stayOff)
	_, err := d.renew(ctx, false)
	return err
}

// renew claims the lease, or claims it again, and reports whether one more batch
// fits in it: a claim nobody answered leaves it this node's for the rest of its TTL.
// Not wanted, it gives the lease back.
func (d *Duty) renew(ctx context.Context, wanted bool) (bool, error) {
	at := d.o.Now()
	held, err := d.o.Claim(ctx, wanted)
	if err != nil {
		return wanted && at.Sub(d.claimed) < LeaseTTL-askFor-writeFor-endFor,
			fmt.Errorf("%w: %w", errUnheard, err)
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

	// barred is a record this node asks nobody with: another client's, or one whose
	// last token couldn't be kept.
	barred bool
}

// mute is whether there is nothing to ask the issuer with.
func (s *signIn) mute() bool { return !s.filed || s.barred }

// answered is when the issuer last said the sign-in stands.
func (s *signIn) answered() fleettime.Proved {
	if s.filed && s.record.Answered.After(s.since) {
		return s.record.Answered
	}
	return s.since
}

// pass asks about every sign-in that is due, then ends those whose time is over. Where
// the store hasn't taken every answer at hand, nobody is asked.
func (d *Duty) pass(ctx context.Context, taken bool) error {
	began := d.o.Fleet.Proved()
	all, whole, err := d.load(ctx)
	if err != nil {
		return err
	}
	d.tellShort(ctx, all)
	if !d.run.IsZero() && latest(all).After(d.run) {
		// ANOTHER NODE'S, so nobody has ended for this one's trouble. Its own stretch
		// without an answer goes on: it is the one to hand on.
		d.over()
	}
	refusal := ""
	if taken {
		// ELSE NOBODY IS ASKED: each answer is a spent token, whose successor only this
		// process would hold.
		if refusal, err = d.ask(ctx, all); err != nil {
			return err
		}
	}
	var failed error
	left := d.o.Grace() + coord.IssuerCheckEvery
	standing, shut := Standing{Held: true, Refusal: refusal}, false
	undecided, answers := !whole, latest(all).Fresh(d.o.Fleet, coord.IssuerCheckEvery)
	for _, s := range all {
		if s.sessions == nil {
			continue
		}
		standing.count(s, d)
		bad := d.tried[s.id].bad
		shut = shut || bad == wordSealed
		if s.answered().Fresh(d.o.Fleet, left) {
			continue
		}
		if !d.given(s) {
			// NOT FOR A TROUBLE OF ITS OWN, or one person's would raise the alarm, and
			// cost each other sign-in the issuer hasn't confirmed a `503` ([Watch]).
			undecided = undecided || bad == wordNone || !answers
			continue
		}
		// ASKED OF THE LEADER, since a list may come from a replica that has not heard of
		// a record yet, or of another node's answer. One that can't be read ends nobody.
		switch now, found, err := d.o.Records.IssuerCheck(ctx, s.id); {
		case err != nil:
			failed = errors.Join(failed, fmt.Errorf("read what sign-in %s is asked with: %w", s.id, err))
			continue
		case found != s.filed || now.Version != s.record.Version:
			undecided = true
			continue
		}
		why := WhySilent
		if s.mute() {
			why = WhyNothingToAskWith
		}
		failed = errors.Join(failed, d.end(ctx, s, why))
	}
	if !shut {
		d.shut = time.Time{}
	} else if d.shut.IsZero() {
		d.shut = d.o.Now()
	}
	standing.Unkept = len(d.unkept)
	d.publish(standing)
	if failed != nil || undecided || standing.SignIns == 0 {
		return failed
	}
	return d.finished(ctx, began)
}

// finished writes down that a pass begun at began went through every sign-in: what every
// node goes by ([Watch]).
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

// latest is the last good answer any node had to an ask, about anybody. A RECORD AS THE
// SIGN-IN FILED IT IS NONE: its instant is the sign-in's own, which says nothing of what a
// node hears that asks, and new ones would keep a holder that hears nothing for ever.
func latest(all []*signIn) fleettime.Proved {
	var last fleettime.Proved
	for _, s := range all {
		if s.filed && s.record.Answered.After(s.since) && s.record.Answered.After(last) {
			last = s.record.Answered
		}
	}
	return last
}

// given is whether a sign-in past its time had its chance. ONE BAD ANSWER ENDS NOBODY,
// or after a long stop, with everybody past their time, the first would sign out the
// company. It takes one of these:
//   - there is nothing to ask with;
//   - no node has had a good answer since this one's run without began, [handsOnAfter]
//     ago at least, though another could have had the lease, and this holding has asked
//     again;
//   - it alone gets none ([Duty.bad]).
func (d *Duty) given(s *signIn) bool {
	return s.mute() || d.tried[s.id].given ||
		d.handed && !d.since.IsZero() && !d.run.Fresh(d.o.Fleet, handsOnAfter)
}

// bad takes in an ask about s that came to no good answer, last being the last good one
// about anybody BEFORE it: one after it doesn't count, since the issuer has then only just
// recovered. s had its chance [handsOnAfter] after
//   - the first refusal that followed a good answer, with another one since: the refusals
//     before may belong to a stop the issuer is only coming back from;
//   - the first of [asksOfOne] silences about it alone, which it is ALONE only while a good
//     answer has come since that first one: with everybody else signed out nobody else
//     shows it, and the silence is the issuer's again;
//   - the first time its token didn't open here, where it is still the same one and another
//     node could have had the lease.
func (d *Duty) bad(s *signIn, said word, last fleettime.Proved) try {
	t := d.tried[s.id]
	if t.bad != said || said == wordSealed && t.version != s.record.Version {
		t.bad, t.times, t.first = said, 0, d.o.Fleet.Proved()
		t.away, t.version, t.own, t.given = false, s.record.Version, false, false
		t.after = fleettime.Proved{}
	}
	t.times++
	chance, from := last.After(t.first), t.first
	t.own = t.own && chance
	switch said {
	case wordSealed:
		chance = t.away
	case wordSilent:
		chance = t.own && t.times >= asksOfOne
	case wordRefused:
		if chance && t.after.IsZero() {
			t.after = d.o.Fleet.Proved()
		}
		chance, from = chance && last.After(t.after), t.after
	}
	t.given = t.given || chance && !from.Fresh(d.o.Fleet, handsOnAfter)
	return t
}

// witness is whom to ask about before a third ask about the one in doubt: of those with
// no bad answer the one with the latest good one, whose token is the surest. WHOM THE
// ISSUER HAS ANSWERED ABOUT SINCE THEY SIGNED IN COMES FIRST, however long ago: a sign-in
// says nothing of whether it answers about that person, and one it is silent about too
// would pass for its silence about all. Where it has about nobody, the newest sign-in is
// asked about. Nil where nobody is in doubt, or there is nobody else.
func (d *Duty) witness(all []*signIn) *signIn {
	var best *signIn
	surer := func(s, than *signIn) bool {
		if heard := s.record.Answered.After(s.since); heard != than.record.Answered.After(than.since) {
			return heard
		}
		return !s.record.Answered.Shown().Before(than.record.Answered.Shown())
	}
	for _, s := range all {
		if d.doubt == uuid.Nil || s.id == d.doubt || s.sessions == nil || s.mute() || d.tried[s.id].bad != wordNone {
			continue
		}
		if best == nil || surer(s, best) {
			best = s
		}
	}
	return best
}

// settle takes in what the witness brought. AN ANSWER, and the silence is the doubted
// one's own: it is asked about after everybody else from here on, where asking about it
// alone would let the others' tokens die. NONE, and one more is asked, since the first may
// be somebody the issuer is silent about too. None again, and it is the issuer's, or this
// node's way to it: the doubted one is asked about again and no other token is risked.
// Whoever stood last for a silence of their own is asked about in turn again.
func (d *Duty) settle(heard map[word]bool) {
	switch {
	case heard[wordGood] || heard[wordOver] || heard[wordLost]:
		t := d.tried[d.doubt]
		t.own = true
		d.tried[d.doubt] = t
	case heard[wordSilent] || heard[wordRefused] || heard[wordSealed]:
		d.once, d.checked = true, d.once
		for id, t := range d.tried {
			t.own = false
			d.tried[id] = t
		}
	}
	d.doubt = uuid.Nil
}

// load reads the live sessions and the records, by sign-in, and removes the records
// nothing names. ONE SESSION THIS BUILD CAN'T READ is left out, the others gone on
// with, and no record is removed by a list that lacks it. It reports whether the rows
// it read hold every session there was.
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
	read := true
	by := map[uuid.UUID]*signIn{}
	for _, s := range sessions {
		id, err := uuid.Parse(s.Check.ID)
		if err != nil {
			if s.Check.ID != "" { // else the rows' reader has said so
				log.WarnContext(ctx, "issuer_check_session_unread", "session", s.Lineage, "error", err.Error())
			}
			read = false
			continue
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
			for _, c := range d.unkept {
				if c.ID == r.ID && c.Version == r.Version {
					r = c // the issuer has answered, whatever the store took
				}
			}
			s.record, s.filed = r, true
			if t := d.tried[r.ID]; t.bad != wordNone && r.Answered.After(t.first) {
				d.tried[r.ID] = try{at: t.at} // another node had a good answer about it
			}
			// ONE THAT DOESN'T OPEN HERE is asked about, and refused there.
			had, err := unseal(d.o.Cipher, r)
			s.barred = err == nil && !d.mayAsk(had)
			continue
		}
		orphans = append(orphans, r)
	}
	for id := range d.tried {
		if by[id] == nil {
			delete(d.tried, id)
		}
	}
	return all, whole, d.sweep(ctx, orphans, whole && read)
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

// mayAsk is whether what a record holds is this node's to ask with.
func (d *Duty) mayAsk(had held) bool { return had.token != "" && had.client == d.client }

// nextAfter is how long after a good answer a sign-in is asked about again: at half of
// the time the issuer says its token lives, within [askApart] and [askAfter].
func nextAfter(c coord.IssuerCheck) time.Duration {
	if c.LastsSeconds <= 0 {
		return askAfter
	}
	return min(askAfter, max(askApart, time.Duration(c.LastsSeconds)*time.Second/2))
}

// tellShort says once a holding that the issuer's tokens live for less than twice
// [askApart], so one may die before it is asked with. BY THE LONGEST LIFE of any, since
// one sign-in's shrinks as it nears the issuer's longest session.
func (d *Duty) tellShort(ctx context.Context, all []*signIn) {
	var lives time.Duration
	for _, s := range all {
		lives = max(lives, time.Duration(s.record.LastsSeconds)*time.Second)
	}
	if d.told || lives <= 0 || lives >= 2*askApart {
		return
	}
	d.told = true
	log.WarnContext(ctx, "issuer_check_tokens_short", "lives", lives.String(),
		"detail", "the issuer says its refresh tokens live for "+lives.String()+" unused at most, and it is asked every "+
			askApart.String()+" at most, so sessions may end early. Unless they near the longest session it allows, "+
			"let its sessions idle for longer there")
}

// due is the sign-ins to ask about now, the longest untried first and then the
// longest unanswered: a refused one never stands before another. Before them all
// stands the one a silent issuer is being asked about ([asksOfOne]), and after them those
// it is silent about alone, ONE BATCH OF THEM: each may take [askFor], every minute.
func (d *Duty) due(all []*signIn) []*signIn {
	var out, own []*signIn
	now := d.o.Now()
	for _, s := range all {
		last := d.tried[s.id]
		if s.mute() || s.record.Answered.Fresh(d.o.Fleet, nextAfter(s.record)) ||
			last.rests && now.Sub(last.at) < refusedRest {
			continue
		}
		if last.own {
			own = append(own, s)
			continue
		}
		out = append(out, s)
	}
	again := func(s *signIn) int {
		if s.id == d.probe && d.probed < asksOfOne {
			return 0
		}
		return 1
	}
	order := func(a, b *signIn) int {
		return cmp.Or(cmp.Compare(again(a), again(b)), d.tried[a.id].at.Compare(d.tried[b.id].at),
			a.record.Answered.Shown().Compare(b.record.Answered.Shown()))
	}
	slices.SortStableFunc(out, order)
	slices.SortStableFunc(own, order)
	return append(out, own[:min(asksAtOnce, len(own))]...)
}

// word is what one ask came to.
type word int

const (
	// wordNone is no answer that says anything: there was nothing to ask, or this node
	// couldn't, or can't judge what came back yet.
	wordNone word = iota
	// wordGood is the issuer's answer that the sign-in stands, and wordOver that it is
	// over.
	wordGood
	wordOver
	// wordSilent is an issuer that didn't answer.
	wordSilent
	// wordRefused is one that answered about something else.
	wordRefused
	// wordSealed is a token this node can't open: its own trouble, which says nothing of
	// the person.
	wordSealed
	// wordLost is an answer the store didn't take.
	wordLost
)

// ask asks about each that is due in batches, until one brings no answer that is kept. It
// answers the last refusal it met, empty for none.
func (d *Duty) ask(ctx context.Context, all []*signIn) (string, error) {
	refusal, due, witness := "", d.due(all), d.witness(all)
	if witness != nil {
		due = slices.Insert(slices.DeleteFunc(due, func(s *signIn) bool { return s == witness }), 0, witness)
	}
	for len(due) > 0 {
		if ctx.Err() != nil {
			return refusal, ctx.Err()
		}
		if d.o.Now().Sub(d.claimed) >= Tick {
			if held, err := d.renew(ctx, true); !held {
				return refusal, errors.Join(errLost, err)
			}
		}
		n := min(asksAtOnce, len(due))
		if d.alone || witness != nil {
			n = 1
		}
		batch, last := due[:n], latest(all)
		due = due[n:]
		became := make([]error, n)
		var asks sync.WaitGroup
		for i, s := range batch {
			asks.Go(func() { became[i] = d.askOne(ctx, s) })
		}
		asks.Wait()
		if ctx.Err() != nil {
			// A STOPPING NODE CUTS ITS ASKS SHORT, which is no silence of the issuer's.
			return refusal, ctx.Err()
		}
		heard, spent := map[word]bool{}, false
		var gone error
		for i, s := range batch {
			said, issuers := wordOf(became[i])
			refusal = cmp.Or(issuers, refusal)
			t := d.tried[s.id]
			switch {
			case errors.Is(became[i], errLost):
				gone = became[i] // once the batch's answers at hand are taken in
				t = try{}
			case said == wordOver && t.silent:
				spent, said = true, wordNone
			case said == wordSilent:
				t = d.bad(s, said, last)
				t.silent = true // which stands until a good answer
				if t.own {
					said = wordNone // which says nothing of the issuer
				}
				if t.own || heard[said] || s == witness {
					break
				}
				if s.id != d.probe {
					d.probe, d.probed = s.id, 0
				}
				d.probed++
			case said == wordRefused || said == wordSealed:
				t = d.bad(s, said, last)
			case said == wordLost:
				d.unkept = append(d.unkept, s.record)
				t = try{}
			case said != wordNone:
				t = try{}
			}
			t.at, t.rests = d.o.Now(), said == wordRefused || said == wordSealed
			if t.bad == wordSilent && t.times > 1 && !t.own && !d.checked {
				d.doubt = s.id
			}
			heard[said], d.tried[s.id] = true, t
			if became[i] != nil && !errors.Is(became[i], oidc.ErrEnded) && !errors.Is(became[i], errNothingAsked) {
				log.WarnContext(ctx, "issuer_check_unanswered", "sign_in", s.id, "error", became[i].Error())
			}
		}
		if gone != nil {
			return refusal, gone
		}
		d.count(heard, spent)
		if witness != nil {
			due = slices.DeleteFunc(due, func(s *signIn) bool { return s.id == d.doubt })
			d.settle(heard)
			witness = nil
		}
		if d.alone && (heard[wordLost] || !heard[wordGood]) {
			return refusal, nil // else the next one alone shows whose the silence is
		}
	}
	return refusal, nil
}

// wordOf is what became of one ask, and the issuer's own word for a refusal.
func wordOf(err error) (word, string) {
	var refusal *oidc.Refusal
	switch {
	case err == nil:
		return wordGood, ""
	case errors.Is(err, oidc.ErrEnded):
		return wordOver, ""
	case errors.Is(err, errUnkept):
		return wordLost, ""
	case errors.As(err, &refusal):
		return wordRefused, cmp.Or(refusal.IssuerError, string(refusal.Reason))
	case errors.Is(err, errSealed):
		return wordSealed, ""
	case errors.Is(err, oidc.ErrUnreachable):
		return wordSilent, ""
	}
	return wordNone, ""
}

// count takes in what one batch heard: whether the next ask is about one alone, and
// since when no answer was good. ONE THE STORE DIDN'T TAKE WAS THE ISSUER'S ALL THE SAME,
// so it ends the run too: that this company's store takes no writes signs nobody out.
// spent is an over that may only be about a lost answer's token: it says nothing of the
// run, nor that the next answer will come.
func (d *Duty) count(heard map[word]bool, spent bool) {
	d.alone = heard[wordSilent] || heard[wordLost] || spent && !heard[wordGood]
	if !heard[wordSilent] {
		d.probe, d.probed = uuid.Nil, 0
	}
	switch {
	case heard[wordGood] || heard[wordOver] || heard[wordLost]:
		d.good()
	case heard[wordSilent] || heard[wordRefused] || heard[wordSealed]:
		if d.since.IsZero() {
			d.since = d.o.Now()
		}
		if d.run.IsZero() {
			d.run = d.o.Fleet.Proved()
		}
	}
}

// errNothingAsked is a sign-in that turned out to have nothing to ask with.
var errNothingAsked = errors.New("issuercheck: there is nothing to ask the issuer with")

// askOne asks about one sign-in and takes in the answer: a new token and instant
// kept, or its sessions ended. An error is no good answer ([wordOf]).
func (d *Duty) askOne(ctx context.Context, s *signIn) error {
	// FROM THE LEADER, at the version the answer is written at.
	record, found, err := d.o.Records.IssuerCheck(ctx, s.id)
	switch {
	case err != nil:
		return fmt.Errorf("read what to ask with: %w", err)
	case !found:
		s.filed = false
		return errNothingAsked
	}
	s.record = record
	had, err := unseal(d.o.Cipher, record)
	if err != nil {
		return fmt.Errorf("%w: %w", errSealed, err)
	}
	if !d.mayAsk(had) {
		s.barred = true
		return errNothingAsked
	}
	asked := d.o.Fleet.Proved()
	asking, cancel := lingering(ctx)
	next, answer := d.o.Issuer.Renew(asking, had.token, had.subject)
	cancel()
	if errors.Is(answer, oidc.ErrEnded) {
		if failed := d.end(ctx, s, WhyOver); failed != nil {
			log.WarnContext(ctx, "issuer_check_not_ended", "sign_in", s.id, "error", failed.Error())
		}
		return answer
	}
	if answer == nil {
		record.Answered = asked
	} else if next.Token == had.token {
		return answer
	}
	had.token = next.Token
	if next.Lasts > 0 {
		record.LastsSeconds = int64(next.Lasts / time.Second)
	}
	if record.Sealed, err = seal(d.o.Cipher, s.id, had); err != nil {
		return err
	}
	s.record = record
	kept, err := d.keep(ctx, record)
	if err != nil {
		return err
	}
	s.record, s.barred = kept, had.token == ""
	return answer
}

// lingering is ctx for an ask, outliving it by [stopsWithin].
func lingering(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithTimeout(context.WithoutCancel(ctx), askFor)
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(stopsWithin, cancel) })
	return out, func() { stop(); cancel() }
}

// keepLeft writes the answers the store didn't take when they came, and reports whether
// it has them all now.
func (d *Duty) keepLeft(ctx context.Context) bool {
	for len(d.unkept) > 0 {
		switch _, err := d.keep(ctx, d.unkept[0]); {
		case errors.Is(err, errUnkept):
			log.WarnContext(ctx, "issuer_check_answers_unkept", "sign_ins", len(d.unkept), "error", err.Error())
			return false
		case err != nil:
			log.InfoContext(ctx, "issuer_check_answer_superseded", "sign_in", d.unkept[0].ID, "error", err.Error())
		}
		d.unkept = d.unkept[1:]
	}
	return true
}

// keep writes what an ask answered at the version it asked with, trying again while
// the store can't be reached: an answer not kept is a spent token kept.
func (d *Duty) keep(ctx context.Context, record coord.IssuerCheck) (coord.IssuerCheck, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeFor)
	defer cancel()
	for {
		kept, won, err := d.o.Records.UpdateIssuerCheck(ctx, record)
		switch {
		case err == nil && won:
			return kept, nil
		case err == nil:
			// SOMEBODY ELSE HAS WRITTEN IT, or a try of this one's landed unheard.
			var found bool
			if kept, found, err = d.o.Records.IssuerCheck(ctx, record.ID); err == nil {
				if found && kept.Sealed == record.Sealed {
					return kept, nil
				}
				return record, fmt.Errorf("another node has written sign-in %s's answer: %w", record.ID, errLost)
			}
		}
		select {
		case <-ctx.Done():
			return record, fmt.Errorf("%w: sign-in %s: %w", errUnkept, record.ID, err)
		case <-time.After(writeRetry):
		}
	}
}

// end ends a sign-in's sessions, and removes its record where the time ran out. THE
// ISSUER'S WORD LEAVES THE RECORD: a session put in the place of one of these since they
// were read is asked about by it at the next tick, and ends too. The sweep removes it.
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
	if !s.filed || why == WhyOver {
		return nil
	}
	d.unkept = slices.DeleteFunc(d.unkept, func(c coord.IssuerCheck) bool { return c.ID == s.id })
	if _, err := d.o.Records.DeleteIssuerCheck(ctx, s.id, s.record.Version); err != nil {
		// THE SWEEP REMOVES IT, no session naming it now.
		log.WarnContext(ctx, "issuer_check_record_left", "sign_in", s.id, "error", err.Error())
	}
	return nil
}

// Standing is what the holder knows of the issuer, for `/health` and its alarm; the
// zero value is a node that doesn't hold the duty. One that lost it keeps Unkept, and the
// rest too while nobody can say who has it.
type Standing struct {
	// Held is whether this node holds the duty, or did when it last heard.
	Held bool
	// SignIns is how many sign-ins have a live session, Unanswered how many of them
	// have had no good answer for [coord.IssuerCheckEvery], and Unasked how many have
	// nothing this issuer can be asked with.
	SignIns, Unanswered, Unasked int
	// Unkept is how many answers the store hasn't taken, for which nobody else is asked.
	Unkept int
	// Refusal is the last refusal of the last pass: the issuer's code, or what its
	// answer failed on. Empty for none.
	Refusal string
}

// count adds one sign-in.
func (t *Standing) count(s *signIn, d *Duty) {
	t.SignIns++
	if s.mute() {
		t.Unasked++
	}
	if !s.answered().Fresh(d.o.Fleet, coord.IssuerCheckEvery) {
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
