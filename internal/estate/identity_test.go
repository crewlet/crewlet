package estate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// identityStream is the identity estate's log, as a floor names it.
var identityStream = floorStreams[identityDomain]

// directory is a data node's identity directory: one person holding one seat,
// one seat a removed person left, one machine token, and a lag and a deferral
// to vouch with.
type directory struct {
	err   error
	vouch iamdomain.Vouch

	// token is the row held under [machineID], or nil for [liveToken]'s.
	token *credential.TokenRow

	// through is where the directory's rows are, and zero where a case asks
	// nothing of it.
	through iamdomain.Through

	// account is a service account's row, beside jane's, where a case holds one.
	account iamdomain.Sighting

	// signIns, where set, counts the look-ups of a sign-in, and signInAt is what
	// each says its rows are current through.
	signIns  *atomic.Int64
	signInAt statelog.Position

	// tokenReads, where set, counts the machine-token rows read.
	tokenReads *atomic.Int64
}

// verifier is the secret-shaped value the row holds, which no answer may carry.
const verifier = "enc:v1:k1:c2VhbGVkLWRpZ2VzdA=="

func (d directory) PersonByLoginVouched(_ context.Context, login string) (iamdomain.Sighting,
	iamdomain.Vouch, error) {
	if d.err != nil {
		return iamdomain.Sighting{}, iamdomain.Vouch{}, d.err
	}
	switch {
	case d.account.Login != "" && login == d.account.Login:
		return d.account, d.vouch, nil
	case login != "jane.doe":
		return iamdomain.Sighting{}, d.vouch, nil
	}
	return iamdomain.Sighting{
		ID: "p-1", Kind: iam.KindPerson, Stage: iam.StageActive, Login: "jane.doe", Seat: "jane",
		Credentials: []iamdomain.Credential{{ID: "c-1", Method: iamdomain.MethodPassword,
			Verifier: verifier}},
		Grants: []iam.Grant{iam.GrantAdmin},
	}, d.vouch, nil
}

// SignIn is jane's row as it is stored, somebody whose row doesn't open under
// "broken.row", and nobody under any other login, with the company's keys and the
// rows' own position whichever it is.
func (d directory) SignIn(ctx context.Context, login, _ string) (iamdomain.SignIn, error) {
	if d.signIns != nil {
		d.signIns.Add(1)
	}
	found := iamdomain.SignIn{PasswordKeys: []string{"k1", "k2"}, At: d.signInAt, Lag: d.vouch.Lag}
	if d.err != nil {
		return iamdomain.SignIn{}, d.err
	}
	if login == "broken.row" {
		return found, fmt.Errorf("open person p-9: %w", iamdomain.ErrRowUnreadable)
	}
	var err error
	if found.Person, _, err = d.PersonByLoginVouched(ctx, login); found.Person.ID != "" {
		found.Person.Credentials = append(found.Person.Credentials, signInCredentials...)
		found.Person.IssuerLink = "blind-of-the-issuers-account"
	}
	return found, err
}

// SignInByIssuer is jane's row under the blind of her account, and nobody under any
// other, which rows that end short of end can't say.
func (d directory) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	out := iamdomain.IssuerSignIn{Through: d.through, Vouch: d.vouch}
	switch {
	case d.err != nil:
		return iamdomain.IssuerSignIn{}, d.err
	case blind != "blind-of-the-issuers-account" && d.through.At.Seq < end:
		return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w: these rows end short", statelog.ErrUnavailable, iamdomain.ErrNotCurrent)
	case blind != "blind-of-the-issuers-account":
		return out, nil
	}
	found, err := d.SignIn(ctx, "jane.doe", "")
	out.Person, out.Admin, out.Counters = found.Person, true, iamdomain.Counters{Epoch: 4, Generation: 2}
	return out, err
}

// seats is a data node's people rows whose seats are held as from says.
type seats struct {
	*peopleRows
	from directory
}

func seatsOf(from directory) seats {
	return seats{peopleRows: &peopleRows{through: peopleAt(50)}, from: from}
}

func (s seats) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return s.from.SeatHolders(ctx)
}

// countedSeats is [seats] counting how often who holds them was read.
type countedSeats struct {
	seats
	read atomic.Int64
}

func (s *countedSeats) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	s.read.Add(1)
	return s.seats.SeatHoldersHeld(ctx)
}

func (d directory) SeatHolders(context.Context) ([]iamdomain.SeatHolder, error) {
	if d.err != nil {
		return nil, d.err
	}
	return []iamdomain.SeatHolder{
		{Seat: "jane", Person: "p-1", Stage: iam.StageSuspended},
		{Seat: "sam", Person: "p-2", Removed: true},
	}, nil
}

// Requester is the one seat's entry of [directory.SeatHolders] with the
// holder's grants — jane's, as [directory.PersonByLoginVouched] holds them, and
// none for a removal — and nobody for a seat it does not list.
func (d directory) Requester(ctx context.Context, seat string) (iamdomain.Requester, bool, error) {
	holders, err := d.SeatHolders(ctx)
	if err != nil {
		return iamdomain.Requester{}, false, err
	}
	for _, h := range holders {
		if h.Seat != seat {
			continue
		}
		out := iamdomain.Requester{SeatHolder: h, Vouch: d.vouch}
		if !h.Removed {
			out.Grants = []iam.Grant{iam.GrantAdmin}
		}
		return out, true, nil
	}
	return iamdomain.Requester{Vouch: d.vouch}, false, nil
}

// MachineToken is the row held under id: [machineID]'s token, or the absent
// row — this node's applied position and vouch, and nothing found — for any
// other id, as the directory answers one.
func (d directory) MachineToken(_ context.Context, id string) (credential.TokenRow, error) {
	if d.tokenReads != nil {
		d.tokenReads.Add(1)
	}
	if d.err != nil {
		return credential.TokenRow{}, d.err
	}
	if id != machineID {
		return credential.TokenRow{Applied: tokenApplied, Lag: d.vouch.Lag,
			Deferred: d.vouch.Deferred}, nil
	}
	if d.token != nil {
		return *d.token, nil
	}
	return liveToken(), nil
}

// Resolve is the facts of the one session the directory holds, [liveSession],
// and a session and person nobody holds for any other, vouched for alike.
func (d directory) Resolve(_ context.Context, lineage, person string) (session.Identity, error) {
	if d.err != nil {
		return session.Identity{}, d.err
	}
	out := session.Identity{Applied: tokenApplied, Generation: 1}
	if lineage == sessionLineage && person == sessionPerson {
		out = liveSession()
	}
	out.Lag, out.Deferred = d.vouch.Lag, d.vouch.Deferred
	return out, nil
}

func (d directory) Through() iamdomain.Through { return d.through }

// SessionStanding is who holds [sessionLineage], and nobody for any other.
func (d directory) SessionStanding(_ context.Context, lineage string, _ uint64) (iamdomain.HeldSession, error) {
	if d.err != nil || lineage != sessionLineage {
		return iamdomain.HeldSession{}, d.err
	}
	return liveHeld(d.vouch), nil
}

// liveHeld is every fact of a session held by its name, each set.
func liveHeld(vouch iamdomain.Vouch) iamdomain.HeldSession {
	return iamdomain.HeldSession{Owner: sessionPerson, EndedAt: tokenNow, Superseded: true,
		ExpiresAt: fleettime.StoredDeadline(tokenNow.Add(time.Hour)), Vouch: vouch}
}

// A SESSION HELD BY ITS NAME CROSSES WITH EVERYTHING THAT ENDS IT, and one
// nobody holds is an answer. Mutation: leave Superseded off the answer and a
// session the company's invalidation ended is opened by its view ticket.
func TestANamedSessionsStandingCrossesWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		vouch := iamdomain.Vouch{Lag: 3 * time.Second, Deferred: true}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })
		callers := f.client.Callers(iamdomain.Through{})
		got, err := callers.SessionStanding(t.Context(), sessionLineage, tokenApplied)
		if want := liveHeld(vouch); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("a held session = (%+v, %v), want %+v", got, err, want)
		}
		if got, err := callers.SessionStanding(t.Context(), "018f3a9c-0000-7000-8000-00000000dead",
			tokenApplied); err != nil || got.Owner != "" {
			t.Errorf("a session nobody holds = (%+v, %v), want nobody's", got, err)
		}
	})
}

// NO ANSWER ABOUT A CALLER COMES FROM ROWS OLDER THAN THE ASKER'S OWN: every
// such question passes over a data node whose rows are not known to hold what
// the asker's did, on another log included, and is answered by the next that
// does. With none left it is unserved, never answered. Mutation: drop the check
// from any one of the operations and that one is answered by the old rows.
func TestACallersFactsNeverComeFromRowsOlderThanTheAskers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		log := time.Unix(1000, 0).UTC()
		at := func(keyedTo time.Time, seq uint64) iamdomain.Through {
			return iamdomain.Through{KeyedTo: keyedTo,
				At: statelog.Position{Stream: identityStream, Generation: 1, Seq: seq}}
		}
		f := newFleet(t, "data-a", "data-b")
		old := directory{through: at(log, 39)}
		asks := map[string]func(Callers) error{
			"session": func(c Callers) error {
				_, err := c.Session(t.Context(), sessionLineage, sessionPerson)
				return err
			},
			"session standing": func(c Callers) error {
				_, err := c.SessionStanding(t.Context(), sessionLineage, tokenApplied)
				return err
			},
			"machine token": func(c Callers) error {
				_, err := c.MachineToken(t.Context(), presentedToken())
				return err
			},
			"binding": func(c Callers) error {
				_, _, err := c.BindingByLogin(t.Context(), "jane.doe")
				return err
			},
			"service account": func(c Callers) error {
				_, _, err := c.ServiceAccount(t.Context(), "ci:release")
				return err
			},
			"a seat's holder": func(c Callers) error {
				_, _, err := c.Requester(t.Context(), "jane")
				return err
			},
		}
		for _, step := range []struct {
			name   string
			b      directory
			served bool
		}{
			{"one node's rows cover the asker's", directory{through: at(log, 40)}, true},
			{"both are older", old, false},
			{"the other is on another log", directory{through: at(log.Add(time.Hour), 900)}, false},
		} {
			f.nodes["data-a"].set(func(n *fakeNode) { n.directory = old })
			f.nodes["data-b"].set(func(n *fakeNode) { n.directory = step.b })
			// AN ASKER OF ITS OWN, answered nothing yet: one is never answered from
			// rows older than its last answer's, and a step's are.
			asker := f.router(t, "agent-2", nil)
			for name, ask := range asks {
				err := ask(asker.Callers(at(log, 40)))
				var unserved *ErrUnserved
				if step.served && err != nil || !step.served && !errors.As(err, &unserved) {
					t.Errorf("%s, %s: %v, want served = %v", step.name, name, err, step.served)
				}
				// A NODE HOLDING NO ROWS OF ITS OWN asks for no position.
				if err := ask(asker.Callers(iamdomain.Through{})); err != nil {
					t.Errorf("%s, %s asked with no rows of its own: %v", step.name, name, err)
				}
			}
		}
	})
}

// A SILENT NODE COSTS A PERSON'S PAGE THREE SECONDS ONCE: the first request
// waits its [CallerAttempt] there and the next node answers it, and those after
// ask that node first. With every node silent a request has its answer, none,
// after one attempt on each. So does the reading of who holds each seat, which an
// apply waits for. Mutation: give these reads a whole read's attempt, and the first
// page waits fifteen seconds.
func TestASilentNodeCostsACallersCheckOneShortWait(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		r := f.router(t, "agent-2", nil)
		hang := make(chan struct{})
		t.Cleanup(func() { close(hang) })
		_, first := f.first(t, r)
		for _, n := range f.nodes {
			n.set(func(n *fakeNode) { n.directory = directory{} })
		}
		took := func() (time.Duration, error) {
			begun := time.Now()
			_, err := r.Callers(iamdomain.Through{}).Session(t.Context(), sessionLineage, sessionPerson)
			return time.Since(begun), err
		}
		first.set(func(n *fakeNode) { n.hang = hang })
		if waited, err := took(); err != nil || waited != CallerAttempt {
			t.Errorf("the request that met the silent node: %v after %v, want an answer after %v", err, waited, CallerAttempt)
		}
		if waited, err := took(); err != nil || waited != 0 {
			t.Errorf("the next request: %v after %v, want an answer at once", err, waited)
		}
		f.other(first).set(func(n *fakeNode) { n.hang = hang })
		var unserved *ErrUnserved
		if waited, err := took(); !errors.As(err, &unserved) || waited != 2*CallerAttempt {
			t.Errorf("with both silent: %v after %v, want no answer after %v", err, waited, 2*CallerAttempt)
		}
		begun := time.Now()
		_, err := r.AnyPeople(nil).SeatHolders(t.Context())
		if waited := time.Since(begun); !errors.As(err, &unserved) || waited != 2*CallerAttempt {
			t.Errorf("who holds each seat, with both silent: %v after %v, want no answer after %v", err, waited, 2*CallerAttempt)
		}
	})
}

// sessionLineage and sessionPerson name the one session the directory holds.
const (
	sessionLineage = "018f3a9c-0000-7000-8000-00000000b0b0"
	sessionPerson  = "018f3a9c-0000-7000-8000-0000000000aa"
)

// liveSession is every fact a session bearer is checked against, each set, so a
// field the wire drops shows.
func liveSession() session.Identity {
	return session.Identity{
		Applied: tokenApplied, Lag: time.Second, Generation: 1,
		Session: session.LineageRow{Found: true, Ended: true, Epoch: 3,
			ProvedAt:      fleettime.New(func() time.Time { return tokenNow }, nil).Proved(),
			EnrolmentOnly: true, IssuerSession: "blind",
			IssuerCheck: session.IssuerCheck{ID: "check",
				Since: fleettime.New(func() time.Time { return tokenNow }, nil).Proved()}},
		Person: session.PersonRow{Found: true, Epoch: 3, Stage: iam.StageActive,
			Login: "sarah.chen", Grants: []iam.Grant{iam.GrantWorklet}, Seat: "platform-lead"},
	}
}

// A SESSION'S FACTS CROSS WHOLE: every fact the session table reads, the vouch
// of the node that answered among them, arrives as that node holds it, and a
// session nobody holds is an answer with its position rather than an error. A
// directory that cannot be read is UNKNOWN and keeps its error, since an empty
// answer would sign its holder out. The bearer is the caller's and never sent.
//
// Mutation: answer the zero facts for a directory that cannot be read, and the
// last case sees no error.
func TestASessionsFactsCrossWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		vouch := iamdomain.Vouch{Lag: 3 * time.Second, Deferred: true}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })
		want := liveSession()
		want.Lag, want.Deferred = vouch.Lag, vouch.Deferred
		got, err := f.client.Callers(iamdomain.Through{}).Session(t.Context(), sessionLineage, sessionPerson)
		if err != nil || !got.Session.ProvedAt.Shown().Equal(want.Session.ProvedAt.Shown()) {
			t.Fatalf("a session's facts = (%+v, %v), want %+v", got, err, want)
		}
		got.Session.ProvedAt = want.Session.ProvedAt
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("a session's facts = %+v, want %+v", got, want)
		}

		nobody, err := f.client.Callers(iamdomain.Through{}).Session(t.Context(), "018f3a9c-0000-7000-8000-00000000dead", sessionPerson)
		if err != nil || nobody.Session.Found || nobody.Applied != tokenApplied {
			t.Fatalf("a session nobody holds = (%+v, %v), want it absent at position %d",
				nobody, err, tokenApplied)
		}

		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{err: store.ErrNoEstate} })
		if got, err := f.client.Callers(iamdomain.Through{}).Session(t.Context(), sessionLineage, sessionPerson); !errors.Is(err, store.ErrNoEstate) {
			t.Fatalf("an unreadable directory's session = (%+v, %v), want its error", got, err)
		}
	})
}

// machineID is the one machine token the directory holds, minted at
// [tokenMinted] with the secret [machineSecret]; tokenApplied is how far the
// serving node has applied the identity log, past the mint.
const (
	machineID     = "018f3a9c-0000-7000-8000-0000000000f1"
	tokenMinted   = 40
	tokenApplied  = 50
	machineSecret = "5d2c0f3a9b8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a392817061f2e"
)

// tokenNow is the instant a case checks a token at.
var tokenNow = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

// presentedToken is the machine token as its holder presents it.
func presentedToken() credential.Token {
	return credential.Token{ID: machineID, Position: tokenMinted, Secret: machineSecret}
}

// liveToken is the row a good token is checked against: found, a token, the
// verifier its secret implies, live for a day, and its owner active.
func liveToken() credential.TokenRow {
	return credential.TokenRow{
		Applied: tokenApplied, Found: true, IsToken: true,
		Verifier:  credential.TokenVerifier(machineID, machineSecret),
		ExpiresAt: fleettime.StoredDeadline(tokenNow.Add(24 * time.Hour)),
		Grants:    []iam.Grant{iam.GrantWorklet},
		Epoch:     2,
		Owner: credential.TokenOwner{
			Found: true, ID: "018f3a9c-0000-7000-8000-00000000a11c", Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: "sarah.chen", Grants: []iam.Grant{iam.GrantWorklet},
			Epoch: 2,
		},
	}
}

// A LOGIN'S BINDING CROSSES, AND ITS CREDENTIALS DO NOT: a node holding no data
// resolves whose record a login names from the row a data node answers, with
// how far that node could vouch for it — and nothing of the row's verifiers or
// grants reaches the wire, because the asker decides nothing on either and a
// verifier on the broker is a value an observer would want.
func TestABindingCrossesWithoutItsCredentials(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		vouch := iamdomain.Vouch{Lag: 3 * time.Second, Deferred: true}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })

		binding, vouched, err := f.client.Callers(iamdomain.Through{}).BindingByLogin(t.Context(), "jane.doe")
		if err != nil {
			t.Fatalf("binding: %v", err)
		}
		want := Binding{ID: "p-1", Kind: iam.KindPerson, Stage: iam.StageActive,
			Login: "jane.doe", Seat: "jane"}
		if binding != want || vouched != vouch {
			t.Fatalf("binding = (%+v, %+v), want (%+v, %+v)", binding, vouched, want, vouch)
		}

		// THE WIRE ITSELF, not the decoded answer: what the serving node sent.
		srv := server{self: "data-a", incarnation: bootOf("data-a"), local: f.nodes["data-a"], env: fleetEnvelopes,
			now: time.Now, seen: fleetEnvelopes.guard()}
		req, sealed := signed(t, fleetEnvelopes, request{Op: opIdentityBinding.spec.name,
			To: bootOf("data-a"), Args: json.RawMessage(`{"Login":"jane.doe"}`)})
		rep, why, err := fleetEnvelopes.openReply(srv.answer(t.Context(), laneShared, sealed), req.ID)
		if err != nil || why != "" || rep.Err != nil || rep.Unserved != "" {
			t.Fatalf("the binding was answered (%+v, %q, %v)", rep, why, err)
		}
		for _, leaked := range []string{verifier, string(iam.GrantAdmin), "Credentials", "Grants"} {
			if strings.Contains(string(rep.Result), leaked) {
				t.Errorf("the binding's answer carries %q: %s", leaked, rep.Result)
			}
		}

		// A LOGIN NOBODY HOLDS is the zero binding and no error, as the
		// directory answers it.
		if nobody, _, err := f.client.Callers(iamdomain.Through{}).BindingByLogin(t.Context(), "nobody"); err != nil ||
			nobody != (Binding{}) {
			t.Fatalf("a login nobody holds = (%+v, %v), want the zero binding", nobody, err)
		}
	})
}

// WHO HOLDS EACH SEAT CROSSES WHOLE, a removal's tombstone included: the party
// registry is rebuilt from it whole, and a removed holder read as "nobody"
// would hand their seat — still pointed at their own accounts — back to the
// chart.
func TestSeatHoldersCrossWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.people = seatsOf(directory{}) })
		holders, err := f.client.AnyPeople(nil).SeatHolders(t.Context())
		if err != nil {
			t.Fatalf("seat holders: %v", err)
		}
		want, _ := directory{}.SeatHolders(t.Context())
		if !reflect.DeepEqual(holders, want) {
			t.Fatalf("seat holders = %+v, want %+v", holders, want)
		}
	})
}

// WHO HOLDS EACH SEAT COMES FROM NO ROWS THAT LACK A RECORD, the asking node's own
// or another's, and every other people read still comes from them, right after too.
// With no whole rows to ask there is no answer. Mutations: answer it from such rows;
// answer it from the asking node's own; take the node for one out of service.
func TestSeatHoldersComeFromNoRowsThatLackARecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		held := func(name string) *countedSeats {
			return &countedSeats{seats: seats{peopleRows: &peopleRows{name: name, through: peopleAt(50)}}}
		}
		own, a, b := held("data-self"), held("data-a"), held("data-b")
		self := &fakeNode{name: "data-self", units: chartOf("self"), people: own, peopleLack: true}
		f.nodes["data-a"].set(func(n *fakeNode) { n.people, n.peopleLack = a, true })
		f.nodes["data-b"].set(func(n *fakeNode) { n.people = b })
		r := f.router(t, "data-self", self)
		if holders, err := r.AnyPeople(nil).SeatHolders(t.Context()); err != nil || len(holders) == 0 {
			t.Errorf("with one node's rows whole: %+v, %v", holders, err)
		}
		if own.read.Load()+a.read.Load() != 0 || b.read.Load() != 1 {
			t.Errorf("read from the own rows %d times, from another node's that lack a record %d, from the whole ones %d",
				own.read.Load(), a.read.Load(), b.read.Load())
		}
		f.nodes["data-b"].set(func(n *fakeNode) { n.peopleLack = true })
		var refused *statelog.Refused
		if holders, err := r.AnyPeople(nil).SeatHolders(t.Context()); !errors.As(err, &refused) ||
			refused.Code != statelog.RefuseDeferred || holders != nil {
			t.Errorf("with nobody's rows whole: %+v, %v, want the refusal", holders, err)
		}
		// ANOTHER READ RIGHT AFTER IT: the node is passed over for nothing else.
		self.set(func(n *fakeNode) { n.outOfService = true })
		f.nodes["data-b"].set(func(n *fakeNode) { n.outOfService = true })
		page, err := r.AnyPeople(nil).People(t.Context(), iamdomain.PeopleQuery{Limit: 1})
		if err != nil || len(page.People) != 1 || page.People[0].Login != "data-a" {
			t.Errorf("another people read, asked of a node that refused who holds the seats: %+v, %v", page, err)
		}
	})
}

// ONE SEAT'S REQUESTER CROSSES AS ITS OWN QUESTION — the seat named on the
// wire and the three answers kept apart: a holder at their stage with their
// grants, a removal's tombstone holding none, and nobody. A turn composes the
// person it acts for from it, so it asks about that seat alone, and an
// unreadable directory is UNKNOWN rather than a seat nobody holds, which the
// turn would read as one the chart alone speaks for.
func TestARequesterCrossesAsOneSeatsAnswer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{} })
		for _, tc := range []struct {
			seat   string
			want   iamdomain.SeatHolder
			grants []iam.Grant
			held   bool
		}{
			{"jane", iamdomain.SeatHolder{Seat: "jane", Person: "p-1", Stage: iam.StageSuspended},
				[]iam.Grant{iam.GrantAdmin}, true},
			{"sam", iamdomain.SeatHolder{Seat: "sam", Person: "p-2", Removed: true}, nil, true},
			{"nobody", iamdomain.SeatHolder{}, nil, false},
		} {
			got, held, err := f.client.Callers(iamdomain.Through{}).Requester(t.Context(), tc.seat)
			if err != nil || held != tc.held || got.SeatHolder != tc.want || !slices.Equal(got.Grants, tc.grants) {
				t.Errorf("seat %s's requester = (%+v, %v, %v), want (%+v with %v, %v)", tc.seat,
					got, held, err, tc.want, tc.grants, tc.held)
			}
		}

		f.nodes["data-a"].set(func(n *fakeNode) {
			n.directory = directory{err: store.ErrNoEstate}
		})
		if got, held, err := f.client.Callers(iamdomain.Through{}).Requester(t.Context(), "jane"); !errors.Is(err,
			store.ErrNoEstate) || held || got.SeatHolder != (iamdomain.SeatHolder{}) || got.Grants != nil {
			t.Fatalf("an unreadable directory's requester = (%+v, %v, %v), want its error",
				got, held, err)
		}
	})
}

// A REQUESTER CARRIES THE GRANTS AND NOTHING ELSE OF THE PERSON: the wire's
// answer is the seat's holder — who, at what stage, or a removal — and the
// grants a turn's ceiling is decided on, and never a credential, a verifier or
// a sealed field, which the asking node has no use for and an observer of the
// broker would. Held as a property of the type that crosses, so a field added
// to it is a decision this test makes somebody take.
//
// Mutation: carry the person's credentials on iamdomain.Requester — the
// answer's fields are more than these.
func TestTheRequesterReadCarriesGrantsAndNothingElse(t *testing.T) {
	t.Parallel()
	var fields []string
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			if f.Type.Kind() == reflect.Struct && f.Type.PkgPath() == reflect.TypeFor[iamdomain.Requester]().PkgPath() {
				// The directory's own types cross whole: their fields are
				// what crosses.
				walk(f.Type)
				continue
			}
			fields = append(fields, f.Name)
		}
	}
	walk(reflect.TypeFor[heldRequester]())
	want := []string{"Seat", "Person", "Stage", "Removed", "Grants", "Lag", "Deferred", "Held"}
	if !slices.Equal(fields, want) {
		t.Errorf("identity.requester's answer crosses %v, want %v and nothing else", fields, want)
	}
}

// releaseBot is a service account's whole row: an administrator's grant and a
// credential among what it holds.
func releaseBot() iamdomain.Sighting {
	return iamdomain.Sighting{ID: "p-9", Kind: iam.KindMachine, Stage: iam.StageActive, Login: "ci:release",
		Credentials: []iamdomain.Credential{{ID: "c-9", Method: iamdomain.MethodToken, Verifier: verifier}},
		Grants:      []iam.Grant{iam.GrantAdmin}, IssuerLink: "blind-of-the-issuers-account"}
}

// A SERVICE ACCOUNT CROSSES WITH THE APPS IT USES AND NOTHING THEY COME FROM:
// which account, its stage, its seat and its apps, never that it holds admin,
// nor a verifier or a sealed field. A person's login names no account, so nobody
// learns a person's permissions by it, and one nobody holds is an answer.
//
// Mutations: carry the grants in place of the apps, and admin is on the wire;
// answer for a person's row, and jane's apps are.
func TestAServiceAccountCrossesWithItsAppsAndNothingElse(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		vouch := iamdomain.Vouch{Lag: 3 * time.Second}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{vouch: vouch, account: releaseBot()} })
		callers := f.client.Callers(iamdomain.Through{})

		got, vouched, err := callers.ServiceAccount(t.Context(), "ci:release")
		want := iamdomain.ServiceAccount{ID: "p-9", Stage: iam.StageActive, Login: "ci:release", Apps: iam.Apps}
		slices.Sort(got.Apps)
		want.Apps = slices.Sorted(slices.Values(want.Apps))
		if err != nil || !reflect.DeepEqual(got, want) || vouched != vouch {
			t.Errorf("the account = (%+v, %+v, %v), want (%+v, %+v)", got, vouched, err, want, vouch)
		}
		for _, login := range []string{"jane.doe", "nobody"} {
			if got, _, err := callers.ServiceAccount(t.Context(), login); err != nil ||
				!reflect.DeepEqual(got, iamdomain.ServiceAccount{}) {
				t.Errorf("%s = (%+v, %v), want no service account", login, got, err)
			}
		}

		// THE WIRE ITSELF, not the decoded answer.
		srv := server{self: "data-a", incarnation: bootOf("data-a"), local: f.nodes["data-a"], env: fleetEnvelopes,
			now: time.Now, seen: fleetEnvelopes.guard()}
		req, sealed := signed(t, fleetEnvelopes, request{Op: opServiceAccount.spec.name,
			To: bootOf("data-a"), Args: json.RawMessage(`{"Login":"ci:release"}`)})
		rep, why, err := fleetEnvelopes.openReply(srv.answer(t.Context(), laneShared, sealed), req.ID)
		if err != nil || why != "" || rep.Err != nil || rep.Unserved != "" {
			t.Fatalf("the account was answered (%+v, %q, %v)", rep, why, err)
		}
		if !strings.Contains(string(rep.Result), string(iam.GrantWorklet)) {
			t.Errorf("the answer carries no app, so what it must not carry proves nothing: %s", rep.Result)
		}
		for _, leaked := range []string{verifier, string(iam.GrantAdmin), "Credentials", "Grants", "blind-of"} {
			if strings.Contains(string(rep.Result), leaked) {
				t.Errorf("the answer carries %q: %s", leaked, rep.Result)
			}
		}
	})
}

// A NODE THAT CAN'T VOUCH FOR ITS ROWS SAYS NOTHING ABOUT A SERVICE ACCOUNT, held
// there or not, and the next one answers. With none left it is unserved: never an
// account using no app, nor one using apps taken from it since.
//
// Mutations: drop either half of the check, and the first node's word is taken.
func TestAServiceAccountIsAskedOfANodeThatCanVouch(t *testing.T) {
	t.Parallel()
	for name, vouch := range map[string]iamdomain.Vouch{
		"too far behind":      {Lag: statelog.StallGrace + time.Second},
		"a record unreadable": {Deferred: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				second := f.other(first)
				first.set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })
				sound := releaseBot()
				sound.Grants = []iam.Grant{iam.GrantDoclet}
				second.set(func(n *fakeNode) { n.directory = directory{account: sound} })
				callers := f.client.Callers(iamdomain.Through{})
				got, _, err := callers.ServiceAccount(t.Context(), "ci:release")
				if err != nil || !slices.Equal(got.Apps, sound.Grants) {
					t.Errorf("the account = (%+v, %v), want the second node's", got, err)
				}
				second.set(func(n *fakeNode) { n.directory = directory{vouch: vouch, account: sound} })
				got, _, err = callers.ServiceAccount(t.Context(), "ci:release")
				var unserved *ErrUnserved
				if !errors.As(err, &unserved) || got.ID != "" {
					t.Errorf("with no node to vouch = (%+v, %v), want it unserved", got, err)
				}
			})
		})
	}
}

// NOR ABOUT WHO HOLDS A SEAT, the person a turn is worked for: a node that can't
// vouch leaves it to the next, whether its rows name the holder or nobody, and
// with none left it is unserved, never a seat the chart alone speaks for.
//
// Mutation: drop the check in identity.requester, and the first node's word is
// taken for both.
func TestASeatsHolderIsAskedOfANodeThatCanVouch(t *testing.T) {
	t.Parallel()
	for name, vouch := range map[string]iamdomain.Vouch{
		"too far behind":      {Lag: statelog.StallGrace + time.Second},
		"a record unreadable": {Deferred: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				second := f.other(first)
				first.set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })
				sound := iamdomain.Vouch{Lag: time.Second}
				second.set(func(n *fakeNode) { n.directory = directory{vouch: sound} })
				callers := f.client.Callers(iamdomain.Through{})
				for seat, want := range map[string]bool{"jane": true, "nobody": false} {
					got, held, err := callers.Requester(t.Context(), seat)
					if err != nil || held != want || got.Vouch != sound {
						t.Errorf("seat %s = (%+v, %v, %v), want the second node's word, held = %v", seat, got,
							held, err, want)
					}
				}
				second.set(func(n *fakeNode) { n.directory = directory{vouch: vouch} })
				var unserved *ErrUnserved
				if got, held, err := callers.Requester(t.Context(), "nobody"); !errors.As(err, &unserved) || held {
					t.Errorf("with no node to vouch = (%+v, %v, %v), want it unserved", got, held, err)
				}
			})
		})
	}
}

// A QUESTION THIS BUILD NO LONGER DECLARES IS LEFT UNSERVED, naming itself: a
// node one build behind asks identity.seat_holder, the seat's holder alone,
// which this build answers as identity.requester — and the asker moves on to a
// node that knows it, or reads no answer at all, never a seat nobody holds.
// The same holds the other way round: why the requester read is a new name,
// not a reshaped answer.
func TestARetiredIdentityQuestionIsLeftUnserved(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{} })
		args, err := json.Marshal(seatArgs{Seat: "jane"})
		if err != nil {
			t.Fatal(err)
		}
		rep := askSignedOn(t, f.start(t), Subject("data-a"),
			request{Op: "identity.seat_holder", Args: args, From: "agent-9"})
		if rep.Unserved != unservedNoBackend || !strings.Contains(rep.Detail, `"identity.seat_holder"`) {
			t.Errorf("identity.seat_holder answered %+v, want it unserved, naming the operation", rep)
		}
	})
}

// A DIRECTORY THAT CANNOT BE READ IS UNKNOWN, NEVER EMPTY: "nobody is bound to
// anything" is a real reading, and an asker that took an outage for it would
// hand every suspended person's seat back to the chart. The error keeps its
// identity across the wire; a node whose core runtime is not up runs nothing,
// and the estate is unserved rather than empty.
func TestAnUnreadableDirectoryIsUnknownAndNeverEmpty(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) {
			n.people = seatsOf(directory{err: store.ErrNoEstate})
		})
		holders, err := f.client.AnyPeople(nil).SeatHolders(t.Context())
		if !errors.Is(err, store.ErrNoEstate) || holders != nil {
			t.Fatalf("an unreadable directory = (%+v, %v), want its error", holders, err)
		}

		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = nil })
		_, _, err = f.client.Callers(iamdomain.Through{}).BindingByLogin(t.Context(), "jane.doe")
		var unserved *ErrUnserved
		if !errors.As(err, &unserved) || !strings.Contains(unserved.Detail, "no native backend") {
			t.Fatalf("a node with no directory = %v, want the estate unserved", err)
		}
	})
}

// A DIRECTORY READ WAITS FOR THE IDENTITY LOG, and for no other: a rebind this
// node has been told landed is not answered from before it, and a floor on the
// tracker's log — which no identity row is derived from — holds nothing.
func TestADirectoryReadIsFlooredOnTheIdentityLog(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		node := f.nodes["data-a"]
		node.set(func(n *fakeNode) { n.people = seatsOf(directory{}) })
		identity := statelog.Position{Stream: identityStream, Generation: 1, Seq: 12}
		f.client.Observe(identity)
		f.client.Observe(statelog.Position{Stream: trackerStream, Generation: 1, Seq: 40})

		if _, err := f.client.AnyPeople(nil).SeatHolders(t.Context()); err != nil {
			t.Fatalf("seat holders: %v", err)
		}
		node.mu.Lock()
		waited := slices.Clone(node.floors)
		node.mu.Unlock()
		if !slices.Equal(waited, []statelog.Position{identity}) {
			t.Fatalf("the directory read waited on %v, want only the identity log's %v",
				waited, identity)
		}

		// AND A NODE BEHIND IT SAYS SO rather than answer from before it — its
		// floor wait ends a reply's margin inside its asker's attempt
		// (statelog.WithReplyMargin), so it says so while the asker is still
		// listening.
		node.set(func(n *fakeNode) { n.behindOn = identityStream })
		_, _, err := f.client.Callers(iamdomain.Through{}).BindingByLogin(t.Context(), "jane.doe")
		var unserved *ErrUnserved
		if !errors.As(err, &unserved) || !strings.Contains(unserved.Detail, "has not applied") {
			t.Fatalf("a directory read behind the identity floor = %v, want it unserved as behind", err)
		}
	})
}
