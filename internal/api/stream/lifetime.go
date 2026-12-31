package stream

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A HELD CONNECTION IS AUTHENTICATED AS IT OPENS AND ENDED BY WHAT ENDS ITS
// CREDENTIAL, at no other time: a socket, or a request held open past its
// answer ([Service.Hold]), stays open for hours, so only the events below
// decide it again, never a periodic re-check, but for one case named below.
//
// A MOVE THAT NAMES ITS CREDENTIAL ([Service.CredentialsMoved]) is a committed
// identity batch that ended its session (by lineage), moved its person's row
// (by id: grants, stage, revocation epoch, seat binding, removal, a machine
// token revoked) or the directory row a Tier A token is bound through (by
// login, `token:<id>`). Only the named connections are decided again, each on
// its own goroutine, by [auth.Guard.ResolveOpen]. Every node serving the API
// applies the identity log, so each decides its own; no move crosses nodes.

// A MOVE THAT NAMES NOBODY (the fleet session generation, an unreadable
// retained identity record, an adopted estate, or this node ceasing to vouch
// for its identity rows: internal/engine's identityvouch.go) ends EVERY held
// connection undecided WITHOUT READING: the reconnect decides (401 signs in,
// 503 says not yet). A read per connection would queue one identity read per
// open tab on the store's one reserved identity connection, ahead of every
// request's authentication.

// WHILE THIS NODE'S IDENTITY COPY IS OUT OF SERVICE its applier may never hear
// what ends a credential, which a peer's rows vouched for, so a RECHECK decides
// every connection again on a clock (internal/engine's openchecks.go), each
// credential read once for all of its connections. One comes too once this node
// goes by other keys of the fleet's, since a cookie ends with the key it was
// signed under.

// A PUBLISHED COMPANY ([Service.CompanyPublished]) is decided IN MEMORY by
// the guard's seat rule ([auth.Guard.SeatRefusal]): a seat it no longer holds
// as a human seat ends the connection refused with the guard's own refusal,
// the one a request presenting the credential meets; an unseen seat, one this
// node cannot say, or a socket's changed AUDIENCE ([Service.AudienceFor]),
// undecided; and what each holds is decided again ([watching.recheck]).

// A credential's own end ([auth.Lifetime]: a session's absolute deadline, a
// machine token's expiry) writes no record, so a timer per connection, waiting
// on the guard's clock at the fleet's earliest (ADR-0203), decides it by the
// guard. Each is also decided ONCE as it is registered: its opening preceded
// the listening, so a record committed between would be heard by nobody.
//
// A guard decision resolved as the same principal keeps the connection and
// decides again what it holds. As SOMEBODY ELSE, or UNKNOWN, it ends it
// undecided and the reconnect builds everything for whoever it is now: kept
// open, a socket answered the new principal while the dashboard named the
// old one. A seat refusal or a second-factor-only session ends it refused;
// ANONYMOUS, signed out. [Ending] says which, as a socket's close code.

// A session's IDLE deadline is moved by a REST re-issue a held connection
// never gets, so a guard decision sets it aside (an open live view is
// activity); the absolute deadline still ends it. No permission closes a
// socket 4403 (ADR-0033: it carries the overview); a moved principal is
// [CloseUndecided]. A held request's own verb is its holder's to decide.
//
// A node BEHIND its identity log serves held connections on their last
// decision inside [statelog.StallGrace]; crossing it is a move naming nobody.
// During a rolling upgrade such a move fires per batch an older node retains,
// so tabs reconnect once per batch: the price of never reading. A seat is
// found by its immutable handle (ADR-0013); one not yet held (a hire inside
// the publish's coalescing window) is kept by the next publish that holds it.

// CloseUndecided ends a socket whose credential this node will not vouch for
// now: a move that names nobody, a credential the guard could not decide, or a
// seat the published company has never been seen to hold. It is the
// standard's 1013, "try again later", rather than an application code, because
// what it asks of a client is what any close outside the 4000 range asks:
// reconnect on a backoff. The handshake that follows says why, over plain HTTP
// where the status is visible.
const CloseUndecided = websocket.StatusTryAgainLater

// EndingKind is why a held connection was let go: one of a socket's three
// close classes, each asking its client for one thing.
type EndingKind string

const (
	// EndUndecided is a credential this node will not vouch for now: decide
	// it again from the start. A socket closes [CloseUndecided].
	EndUndecided EndingKind = "undecided"

	// EndRefused is a credential resolved and refused, its seat gone, or a
	// held request's own verb refused. A socket closes [CloseUnauthorized].
	EndRefused EndingKind = "refused"

	// EndSignedOut is a credential that resolves to nobody now. A socket
	// closes [CloseUnauthenticated].
	EndSignedOut EndingKind = "signed_out"
)

// Valid reports whether k is a kind this build knows.
func (k EndingKind) Valid() bool {
	switch k {
	case EndUndecided, EndRefused, EndSignedOut:
		return true
	}
	return false
}

// Ending is why a held connection was let go. The zero Ending is a connection
// nothing has let go of.
type Ending struct {
	// Kind is the class of the ending.
	Kind EndingKind

	// status, code and detail are the refusal a request presenting the
	// credential now would be answered with ([Ending.Envelope]).
	status int
	code   httpjson.Code
	detail httpjson.Detail

	// say is the sentence a socket closes with ([closeFor]).
	say string
}

// Envelope is the refusal a request presenting the credential now would be
// answered with, its HTTP status beside its code and detail, so a connection
// ended by it reads as that refusal does: a refusal's own, the guard's for a
// seat the published company no longer holds among them; 401 `invalid_token`
// for a credential that resolves to nobody; and none (0) for an undecided
// ending, which is no refusal but "decide again".
func (e Ending) Envelope() (int, httpjson.Code, httpjson.Detail) {
	return e.status, e.code, maps.Clone(e.detail)
}

// undecided is an ending a socket closes with say.
func undecided(say string) Ending { return Ending{Kind: EndUndecided, say: say} }

// refused is a refusal's ending, answered with status, code and detail: a
// socket closes with its code.
func refused(status int, code httpjson.Code, detail httpjson.Detail) Ending {
	return Ending{Kind: EndRefused, status: status, code: code, detail: detail, say: string(code)}
}

// signedOut is the ending of a credential that resolves to nobody now,
// answered as a request presenting it would be: 401 `invalid_token`.
func signedOut() Ending {
	return Ending{Kind: EndSignedOut, status: http.StatusUnauthorized, code: httpjson.CodeInvalidToken,
		say: "Your session ended. Sign in again."}
}

// closeFor is the close a socket ends with for e: its kind's code, and the
// sentence the decision that ended it said.
func closeFor(e Ending) (websocket.StatusCode, string) {
	switch e.Kind {
	case EndRefused:
		return CloseUnauthorized, e.say
	case EndSignedOut:
		return CloseUnauthenticated, e.say
	}
	return CloseUndecided, e.say
}

// Moved is what the identity estate moved that a held connection's credential
// may depend on — the stream's own reading of the identity applier's
// post-commit value, which internal/api translates.
//
// IT NAMES WHOSE, NEVER WHAT: a connection it names is decided again from the
// rows, which the batch has already committed.
type Moved struct {
	// People are the persons whose row moved, by id.
	People []string

	// Logins are the logins those people held, and every login a claim
	// gave or took: what a Tier A token's binding is named by.
	Logins []string

	// Sessions are the session lineages a record ended.
	Sessions []string

	// Everyone is a move no list can name, which ends every held
	// connection undecided without reading anything.
	Everyone bool

	// Recheck decides every held connection again, as if it were named.
	Recheck bool
}

// opened is what a held connection's credential is, as the identity estate
// names it — what [Moved] is matched against.
type opened struct {
	// lineage is the session a cookie was issued for, empty for a bearer.
	lineage string

	// person is the principal's id: a session's person, a machine token's
	// owner. A Tier A token's derived id, which no move names.
	person string

	// login is the principal's login. For a Tier A token it is
	// `token:<id>`, the login of the directory row its seat binding is
	// read from — whose id the connection never learns, so this is the
	// one name a move can reach it by.
	login string
}

// openedWith is what the opening request's resolution says the connection was
// opened with.
func openedWith(p iam.Principal) opened {
	o := opened{login: p.Login}
	if lineage, ok := strings.CutPrefix(p.Via, iam.SessionPrefix); ok {
		o.lineage = lineage
	}
	if p.ID != uuid.Nil {
		o.person = p.ID.String()
	}
	return o
}

// namedBy reports whether m names this credential.
func (o opened) namedBy(m Moved) bool {
	return o.lineage != "" && slices.Contains(m.Sessions, o.lineage) ||
		o.person != "" && slices.Contains(m.People, o.person) ||
		o.login != "" && slices.Contains(m.Logins, o.login)
}

// decideFunc decides a held connection's credential again: the guard's
// resolution of the request it was opened with, on ctx.
type decideFunc func(ctx context.Context) (*http.Request, *auth.Refusal)

// seatFunc is the guard's word, in memory, on p's credential acting as p's
// seat now ([auth.Guard.SeatRefusal]): nil, the refusal a request presenting
// it meets, or an error where this node cannot say.
type seatFunc func(ctx context.Context, p iam.Principal) (*auth.Refusal, error)

// credential is a held connection's credential as its opening decided it,
// and how to decide it again.
type credential struct {
	// who is the principal this connection's questions are asked as.
	who *asking

	// opened is what the identity estate names the credential by.
	opened opened

	// ends is when the credential ends on its own, zero for never, and clock
	// the fleet's time the guard judges it on ([auth.Lifetime]): another node
	// minted it, so the timer counting to it reads that clock too.
	ends  fleettime.Deadline
	clock fleettime.Clock

	// decide is the guard, over the request the connection was opened with.
	decide decideFunc

	// seat is the guard's seat rule a published company is decided by.
	seat seatFunc

	// applied is a TEST OBSERVATION POINT, with no production behaviour:
	// nil wherever the engine holds a connection, and never read for a
	// decision. When a test sets it, the lifetime loop calls it after each
	// decision has been acted on (the principal set, or the ending decided),
	// whether or not the connection is kept. A test waits on it because the
	// guard answering a decision is not the connection applying it, and a
	// question asked between the two is asked as the principal before.
	applied func()
}

// credentialOf is the credential a request the guard resolved to principal
// was opened with, and how to decide it again: built one way for a socket's
// handshake ([Admit]) and a held request ([Service.Hold]), so the two cannot
// come to be decided by different rules.
func credentialOf(guard *auth.Guard, r *http.Request, principal iam.Principal) credential {
	ends, clock, _ := auth.Lifetime(r.Context())
	return credential{
		who:    &asking{principal: principal},
		opened: openedWith(principal),
		ends:   ends,
		clock:  clock,
		decide: deciderFor(guard, r),
		seat:   guard.SeatRefusal,
	}
}

// timeLeft is how long a timer waits for c's own end: the least time left on
// its clock, read at the earliest ([fleettime.Deadline.Until]), so it never
// fires before the guard, judging at the same edge, would refuse it.
func (c credential) timeLeft() time.Duration { return c.ends.Until(c.clock) }

// deciderFor is the decision an open connection repeats: the guard's
// [auth.Guard.ResolveOpen] over the ORIGINAL request it was opened with.
func deciderFor(guard *auth.Guard, opening *http.Request) decideFunc {
	return func(ctx context.Context) (*http.Request, *auth.Refusal) {
		return guard.ResolveOpen(opening.Clone(ctx))
	}
}

// asking is the principal this connection's questions are asked as, moved by
// each decision.
//
// A LOCK RATHER THAN AN ATOMIC because it carries a whole principal and every
// query reads it while a decision writes it; a torn read would ask one
// question as half of two people.
type asking struct {
	mu        sync.Mutex
	principal iam.Principal
}

// set replaces the principal later questions are asked as.
func (a *asking) set(p iam.Principal) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.principal = p
}

// current is the principal later questions are asked as.
func (a *asking) current() iam.Principal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.principal
}

// context is ctx carrying the current principal.
func (a *asking) context(ctx context.Context) context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return iam.WithPrincipal(ctx, a.principal)
}

// listener is one held connection as the service's registry holds it: what it
// was opened with, and the signals that reach it. Each holds at most one
// pending signal, so a burst collapses into the one decision that follows it.
type listener struct {
	opened opened

	// wake asks for a decision by the guard: a move named this credential.
	wake chan struct{}

	// drop ends the connection undecided: a move named nobody.
	drop chan struct{}

	// published asks for the in-memory decision against a company just
	// published.
	published chan struct{}
}

// newListener builds a listener with one decision by the guard already
// pending — the one that covers the window between its opening and its
// registration (see the file head).
func newListener(o opened) *listener {
	l := &listener{opened: o, wake: make(chan struct{}, 1),
		drop: make(chan struct{}, 1), published: make(chan struct{}, 1)}
	signal(l.wake)
	return l
}

// signal leaves one pending signal on c, never blocking: its callers are the
// identity apply loop and the publish path.
func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// listeners is the service's registry of held connections.
type listeners struct {
	mu   sync.Mutex
	open map[*listener]struct{}
}

// add registers l and answers its removal.
func (ls *listeners) add(l *listener) func() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.open == nil {
		ls.open = map[*listener]struct{}{}
	}
	ls.open[l] = struct{}{}
	return func() {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		delete(ls.open, l)
	}
}

// each calls fn for every held connection, under the registry's lock: fn only
// signals.
func (ls *listeners) each(fn func(*listener)) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for l := range ls.open {
		fn(l)
	}
}

// CredentialsMoved acts on every held connection an identity move reaches: a
// move naming nobody ends them all undecided, a recheck decides them all again,
// and any other decides again exactly the connections it names.
//
// NEVER BLOCKS: its caller is the identity applier's post-commit hook, on the
// apply loop's own goroutine with the next batch waiting behind it. Each
// connection acts on its own goroutine.
func (s *Service) CredentialsMoved(m Moved) {
	s.listeners.each(func(l *listener) {
		switch {
		case m.Everyone:
			signal(l.drop)
		case m.Recheck || l.opened.namedBy(m):
			signal(l.wake)
		}
	})
}

// keepDecided holds an open socket to its credential ([holdDecided]) until ctx
// ends or the credential ends it, and then closes it as its ending says
// ([closeFor]). rewatch decides the watched seat again, as whoever is asking
// now, after each decision that keeps the principal and each published company
// that keeps its seat; a socket's watch never closes it.
func keepDecided(ctx context.Context, conn *websocket.Conn, l *listener,
	cred credential,
	audienceMoved func(context.Context, iam.Principal) bool,
	rewatch func(context.Context)) {

	var kept func(context.Context) (Ending, bool)
	if rewatch != nil {
		kept = func(ctx context.Context) (Ending, bool) {
			rewatch(ctx)
			return Ending{}, true
		}
	}
	if e := holdDecided(ctx, l, cred, audienceMoved, kept); e.Kind.Valid() {
		_ = conn.Close(closeFor(e))
	}
}

// holdDecided decides a held connection again on its signals and at its
// credential's own end (see the file head) until ctx ends, answering the zero
// Ending, or the credential ends the connection, answering why.
//
// audienceMoved, a socket's alone, is whether the principal's audience moved
// with it ([Service.AudienceFor]), nil asking nothing. kept runs, as whoever is
// asking now, after each decision that keeps the principal and each published
// company that keeps its seat, and a false from it ends the connection; nil
// keeps it. The timer reads the credential's own clock, the one the guard
// judges it on: a timer on a private wall-clock reading re-decided every
// socket once a second on a node handed a clock it did not read.
func holdDecided(ctx context.Context, l *listener, cred credential,
	audienceMoved func(context.Context, iam.Principal) bool,
	kept func(context.Context) (Ending, bool)) Ending {

	// ONE TIMER, ARMED AT THE OPENING'S READING: a credential's own end is
	// fixed when it is issued, so the instant to wake at is known from the
	// start.
	//
	// AND ARMED AGAIN WHEN THE GUARD STILL SERVES IT, because the timer runs
	// on the monotonic clock and the guard reads the fleet's time off the
	// WALL clock: a wall clock stepped back or an offset measured anew after
	// the arming (an NTP correction, a VM resumed) fires the timer while the
	// guard still sees the credential live, and a timer dropped there left
	// the connection with no deadline at all.
	// Re-armed for that clock's own distance, floored at [expiryRetry].
	var timer *time.Timer
	var expiry <-chan time.Time
	if !cred.ends.IsZero() {
		timer = time.NewTimer(cred.timeLeft())
		defer timer.Stop()
		expiry = timer.C
	}
	// WHETHER THE PUBLISHED COMPANY HAS BEEN SEEN TO HOLD the seat the
	// principal acts as — what tells a seat removed from one not yet in it.
	//
	// LEARNED ONCE, AT THE OPENING'S SEAT, and never again from a
	// decision: one that moves the seat ends the connection, and one that
	// keeps it learned whatever company was published as it ended — one
	// that had just dropped the seat left a socket believing it had never
	// been held, and the publish that followed closed it [CloseUndecided]
	// rather than `seat_unavailable`.
	seen := seated(ctx, cred)
	decide := func() (Ending, bool) {
		r, refusal := cred.decide(ctx)
		e, held := decideOnce(ctx, cred.who, r, refusal, kept)
		if cred.applied != nil {
			cred.applied()
		}
		return e, held
	}
	for {
		select {
		case <-ctx.Done():
			return Ending{}
		case <-l.drop:
			log.InfoContext(ctx, "stream_closed_undecided",
				"hint", "an identity move this node cannot name anybody by; "+
					"the tab reconnects and its handshake decides")
			return undecided("Sign-in changed. Reconnecting.")
		case <-l.published:
			if e, held := keepSeated(ctx, cred, &seen); !held {
				return e
			}
			if audienceMoved != nil && audienceMoved(ctx, cred.who.current()) {
				// WHOSE TRAIL THIS READER READS MOVED with the company:
				// the reconnect builds the audience it has now, its
				// snapshot included, rather than this socket pushing a
				// lead's new team's bodies into a tab built without them
				// — or the old team's into one that may no longer read
				// them.
				log.InfoContext(ctx, "stream_closed_audience_moved",
					"login", cred.who.current().Login)
				return undecided("Your access changed. Reconnecting.")
			}
			if e, held := keep(ctx, cred.who, kept); !held {
				return e
			}
		case <-l.wake:
			if e, held := decide(); !held {
				return e
			}
		case <-expiry:
			if e, held := decide(); !held {
				return e
			}
			timer.Reset(max(cred.timeLeft(), expiryRetry))
		}
	}
}

// expiryRetry is the shortest interval at which a held connection whose
// credential's own end has passed is decided again, while the guard still
// serves it.
//
// ONE SECOND, because it is what a disagreement between this node's clocks
// costs and nothing else: the decision is a keyed read of one person's rows,
// and the disagreement lasts as long as the wall clock's step — seconds after
// an NTP correction — so a second bounds both the read rate and how long past
// its deadline a connection can be served to the same small figure.
const expiryRetry = time.Second

// seated reports whether the guard's seat rule holds the seat the principal
// acts as now: what an opening learns its `seen` from.
func seated(ctx context.Context, cred credential) bool {
	p := cred.who.current()
	if p.Seat == "" {
		return false
	}
	refusal, err := cred.seat(ctx, p)
	return refusal == nil && err == nil
}

// keepSeated decides a held connection against a company just published, in
// memory, by the guard's seat rule, answering why it ends it or that it keeps
// it (true) — see the file head. seen is whether a published company has held
// the seat the principal acts as, learned here when it was not.
func keepSeated(ctx context.Context, cred credential, seen *bool) (Ending, bool) {
	p := cred.who.current()
	if p.Seat == "" {
		return Ending{}, true
	}
	refusal, err := cred.seat(ctx, p)
	switch {
	case err != nil:
		log.WarnContext(ctx, "stream_closed_seat_unknown", "seat", p.Seat, "error", err.Error(),
			"hint", "This node couldn't read the organisation it runs. The tab reconnects and "+
				"gets a 503 until it can.")
		return undecided("Can't check your seat right now. Reconnecting."), false
	case refusal == nil:
		*seen = true
		return Ending{}, true
	case *seen:
		// A SEAT THIS CONNECTION SAW THE COMPANY HOLD, removed or no longer
		// a human seat: the guard's own refusal, its sentence naming the seat.
		log.InfoContext(ctx, "stream_closed_seat_gone", "seat", p.Seat)
		return refused(refusal.Status, refusal.Code, refusal.Fields()), false
	}
	// A SEAT THIS CONNECTION HAS NOT YET SEEN THE PUBLISHED COMPANY HOLD:
	// the reconnect resolves the binding.
	log.InfoContext(ctx, "stream_closed_seat_moved", "seat", p.Seat)
	return undecided("Your seat changed. Reconnecting."), false
}

// decideOnce acts on one decision of a held connection's credential by the
// guard — its resolution r and its refusal — answering why it ends the
// connection, or that it keeps it (true) once kept has decided what it holds.
func decideOnce(ctx context.Context, who *asking, r *http.Request,
	refusal *auth.Refusal, kept func(context.Context) (Ending, bool)) (Ending, bool) {

	if ctx.Err() != nil {
		return Ending{}, false
	}
	// THE DECISION'S REQUEST CARRIES ITS RESOLUTION: [deciderFor] clones
	// the opening request onto a context and the guard resolves into it.
	// contextcheck follows a context through a returned request no further
	// than the call.
	//nolint:contextcheck // the resolution's own; see the paragraph above
	principal, how := iam.From(r.Context())
	switch {
	case refusal != nil && refusal.Applies(r):
		// RESOLVED AND STILL REFUSED — the person's seat is gone, or
		// their session may only enrol a second factor.
		log.InfoContext(ctx, "stream_closed_refused",
			"code", string(refusal.Code), "detail", refusal.Detail)
		return refused(refusal.Status, refusal.Code, refusal.Fields()), false
	case how == iam.Unknown:
		log.WarnContext(ctx, "stream_closed_undecided",
			"hint", "Couldn't read sign-in data for this socket. The tab "+
				"reconnects and gets a 503 until it can.")
		return undecided("Can't check your sign-in right now. Reconnecting."), false
	case how != iam.Resolved:
		log.InfoContext(ctx, "stream_closed_credential_ended")
		return signedOut(), false
	}
	if before := who.current(); !sameActor(before, principal) {
		// SOMEBODY ELSE NOW — see the file head. The reconnect's handshake
		// decides the new principal, builds the snapshot for its audience
		// and is asked "who am I" again.
		log.InfoContext(ctx, "stream_closed_principal_moved",
			"login", principal.Login, "was", before.Login,
			"seat", principal.Seat, "seat_was", before.Seat)
		return undecided("Your account changed. Reconnecting."), false
	}
	who.set(principal)
	// AND WHAT IT HOLDS, as whoever this decision resolved.
	return keep(ctx, who, kept)
}

// keep runs kept as whoever is asking now, answering why it ends the
// connection or that it keeps it (true); a nil kept keeps it.
func keep(ctx context.Context, who *asking,
	kept func(context.Context) (Ending, bool)) (Ending, bool) {

	if kept == nil {
		return Ending{}, true
	}
	return kept(who.context(ctx))
}

// sameActor reports whether two resolutions of one credential act as the same
// principal, as a tab knows it: the same login, seat and permissions. The
// rest — a step-up deadline, the credential's own name — moves under a held
// connection without changing who it is.
//
// THE PERMISSIONS AS CARRIED, which the guard composed under this node's admin
// posture ([iam.AdminPosture.Effective]): admin expanded into every app and
// served or clamped, so two resolutions carrying the same effective set are
// the same reader whatever their rows spelled.
func sameActor(a, b iam.Principal) bool {
	ga, gb := slices.Clone(a.Grants), slices.Clone(b.Grants)
	slices.Sort(ga)
	slices.Sort(gb)
	return a.Login == b.Login && a.Seat == b.Seat &&
		slices.Equal(slices.Compact(ga), slices.Compact(gb))
}
