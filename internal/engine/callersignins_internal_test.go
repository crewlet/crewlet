package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// knowing is a directory whose every sign-in finds person, with rows current
// through seq.
func knowing(person string, seq uint64) tokenDirectory {
	dir := rowsAt(seq, tokenDirectory{})
	at := dir.through.At
	dir.signIn = func(context.Context, string) (iamdomain.SignIn, error) {
		return iamdomain.SignIn{Person: iamdomain.Sighting{ID: person}, At: at,
			PasswordKeys: []string{"k1"}}, nil
	}
	return dir
}

// A PASSWORD IS CHECKED ON A DATA NODE'S ROWS WHILE THIS NODE'S COPY IS OUT, and
// on this node's own while it is in service, when no other is asked. NEVER ON THIS
// NODE'S OWN WHILE IT IS OUT. With no node's rows good enough (behind this node's, a minute behind the log, none
// answering, or a copy here that can't say how far it had got), nobody is looked
// up, and the refusal is about this server.
//
// Mutations: ask whether or not the copy is out; fall back to the own rows; take
// an answer however far behind; ask with a position unknown; pass on what a file that
// can't be read answers as it is, which reads as a wrong password; or refuse an error about
// one row so too, which tells that the login is real.
func TestACopyOutOfServiceLooksASignInUpThroughAPeer(t *testing.T) {
	t.Parallel()
	late := knowing("there", 50)
	found := late.signIn
	late.signIn = func(ctx context.Context, login string) (iamdomain.SignIn, error) {
		answer, err := found(ctx, login)
		answer.Lag = statelog.StallGrace + time.Second
		return answer, err
	}
	unplaced := knowing("here", 40)
	unplaced.through = iamdomain.Through{}
	failing := func(why error) tokenDirectory {
		dir := knowing("here", 40)
		dir.signIn = func(context.Context, string) (iamdomain.SignIn, error) {
			return iamdomain.SignIn{}, fmt.Errorf("look up: %w", why)
		}
		return dir
	}
	for name, tc := range map[string]struct {
		in    bool
		own   tokenDirectory
		peer  estate.IdentityReader
		want  string
		fails bool
		// passes is an error about one row, handed on as it is.
		passes error
	}{
		"in service":                {in: true, own: knowing("here", 40), peer: knowing("there", 50), want: "here"},
		"in service, no place read": {in: true, own: failing(statelog.ErrStoreUnreadable), fails: true},
		"in service, file closed":   {in: true, own: failing(store.ErrNoEstate), fails: true},
		"in service, file replaced": {in: true, own: failing(statelog.ErrFileReplaced), fails: true},
		"in service, one row":       {in: true, own: failing(iamdomain.ErrRowUnreadable), passes: iamdomain.ErrRowUnreadable},
		"out of service":            {own: knowing("here", 40), peer: knowing("there", 50), want: "there"},
		"no node answers":           {own: knowing("here", 40), fails: true},
		"a node behind this one":    {own: knowing("here", 40), peer: knowing("there", 39), fails: true},
		"a node behind the log":     {own: knowing("here", 40), peer: late, fails: true},
		"this copy's place unknown": {own: unplaced, peer: knowing("there", 50), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.set(tc.peer)
				e := statelessWithDirectory(t, served)
				rows := callerRows{own: &ownRows{tokenDirectory: tc.own}, over: &e.endedThrough}
				if !tc.in {
					rows.peers = e.router
				}
				got, err := e.signInThrough(t.Context(), rows, "jane.doe", "")
				if errors.Is(err, ErrNoSignInRows) != tc.fails || !tc.fails && !errors.Is(err, tc.passes) {
					t.Fatalf("the look-up failed with %v, want this server's own refusal = %v", err, tc.fails)
				}
				if got.Person.ID != tc.want || got.Elsewhere != (!tc.in && !tc.fails) {
					t.Errorf("found %q, elsewhere = %v, want %q", got.Person.ID, got.Elsewhere, tc.want)
				}
			})
		})
	}
}

// knownToTheIssuer is a directory whose issuer's account "jane's" is person's, on rows
// current through seq, and any other nobody's where the log ends there.
func knownToTheIssuer(person string, seq uint64) tokenDirectory {
	dir := rowsAt(seq, tokenDirectory{})
	dir.byIssuer = func(_ context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
		found := iamdomain.IssuerSignIn{Through: dir.through}
		switch {
		case blind == "jane's":
			found.Person.ID = person
		case end > seq:
			return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", statelog.ErrUnavailable, iamdomain.ErrNotCurrent)
		}
		return found, nil
	}
	return dir
}

// endsAt is an identity log whose last sequence is seq.
func endsAt(seq uint64) func(context.Context) (uint64, error) {
	return func(context.Context) (uint64, error) { return seq, nil }
}

// catchingUp is an own copy whose rows go from short to whole once applied is closed.
type catchingUp struct {
	ownRows
	whole   tokenDirectory
	applied <-chan struct{}
}

func (c *catchingUp) rows() tokenDirectory {
	select {
	case <-c.applied:
		return c.whole
	default:
		return c.tokenDirectory
	}
}

func (c *catchingUp) Through() iamdomain.Through { return c.rows().through }

func (c *catchingUp) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	return c.rows().SignInByIssuer(ctx, blind, end)
}

func (c *catchingUp) AwaitApplied(ctx context.Context, position uint64) error {
	c.awaited = append(c.awaited, position)
	select {
	case <-c.applied:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NOBODY IS SAID ONCE THIS NODE'S ROWS HOLD THE LOG'S END, which a node in service
// is a few records short of as a matter of course: whoever comes back from the
// issuer in that moment is nobody's then, to a sign-in, to an invitation (which asks
// the same) and to a second half begun on earlier rows. A node that needs longer
// than a request waits says it can't tell, and somebody its rows hold is found at
// once, however far behind they are, but in a second half begun on later rows, which
// is answered on none that don't hold those.
//
// Mutations: say what the first look found; wait before it; go on once the wait for
// the first half's rows has failed.
func TestAnAccountIsNobodysOnceTheRowsHoldTheLogsEnd(t *testing.T) {
	t.Parallel()
	const short = 250 * time.Millisecond
	for name, tc := range map[string]struct {
		blind   string
		from    iamdomain.Through
		catches time.Duration
		person  string
		took    time.Duration
		fails   bool
	}{
		"nobody's": {blind: "nobody's", catches: short, took: short},
		"nobody's, in a second half": {blind: "nobody's", from: rowsAt(41, tokenDirectory{}).through,
			catches: short, took: short},
		"nobody's, longer than a request waits": {blind: "nobody's", catches: requestReadBudget + short,
			took: requestReadBudget, fails: true},
		"somebody's, in a second half the rows never reach": {blind: "jane's", from: rowsAt(45, tokenDirectory{}).through,
			catches: requestReadBudget + short, took: requestReadBudget, fails: true},
		"somebody's":             {blind: "jane's", catches: short, person: "here"},
		"somebody's, far behind": {blind: "jane's", catches: time.Hour, person: "here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				applying, stop := context.WithTimeout(t.Context(), tc.catches)
				defer stop()
				own := &catchingUp{ownRows: ownRows{tokenDirectory: knownToTheIssuer("here", 41)},
					whole: knownToTheIssuer("here", 45), applied: applying.Done()}
				begun := time.Now()
				got, err := (&Engine{}).issuerSignInThrough(t.Context(), callerRows{own: own}, tc.blind, endsAt(45), tc.from)
				if errors.Is(err, ErrNoSignInRows) != tc.fails || !tc.fails && err != nil {
					t.Fatalf("the look-up failed with %v, want this server's own refusal = %v", err, tc.fails)
				}
				if took := time.Since(begun); got.Person.ID != tc.person || took != tc.took {
					t.Errorf("found %q after %s, want %q after %s", got.Person.ID, took, tc.person, tc.took)
				}
			})
		})
	}
}

// A LOG WHOSE END CAN'T BE READ PROVES NOBODY, on this node's rows or a data node's:
// nobody is looked up, and the refusal is about this server. Mutation: go on with
// an end of 0, which any rows hold.
func TestNobodyIsProvedWithoutTheLogsEnd(t *testing.T) {
	t.Parallel()
	unread := func(context.Context) (uint64, error) { return 0, errors.New("the log doesn't answer") }
	for name, out := range map[string]bool{"in service": false, "out of service": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.set(knownToTheIssuer("there", 50))
				e := statelessWithDirectory(t, served)
				rows := callerRows{own: &ownRows{tokenDirectory: knownToTheIssuer("here", 40)}, over: &e.endedThrough}
				if out {
					rows.peers = e.router
				}
				got, err := e.issuerSignInThrough(t.Context(), rows, "nobody's", unread, iamdomain.Through{})
				if !errors.Is(err, ErrNoSignInRows) || got.Person.ID != "" {
					t.Errorf("the look-up = %+v, %v; want %v", got, err, ErrNoSignInRows)
				}
			})
		})
	}
}

// reaching is an own copy whose rows hold what was waited for, unless a snapshot has taken their
// place since.
type reaching struct {
	*ownRows
	replaced bool
}

func (r reaching) AwaitApplied(ctx context.Context, position uint64) error {
	if !r.replaced {
		r.through.At = statelog.Unpack(r.through.At.Stream, int64(position))
	}
	return r.ownRows.AwaitApplied(ctx, position)
}

func (r reaching) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	found, err := r.ownRows.SignInByIssuer(ctx, blind, end)
	found.Through = r.through
	return found, err
}

// AN ISSUER'S ACCOUNT IS LOOKED UP WHERE A LOGIN IS: on this node's own rows while its
// copy is in service, on a data node's while it is out, NEVER ON ITS OWN WHILE IT IS
// OUT, and on none at all where neither is good enough, which says nothing about whose
// account it is. A SECOND HALF IS HELD TO THE ROWS THE FIRST WAS ANSWERED ON, on
// either: rows behind them are waited for here and passed over there, and those of
// another history of the log, or of a snapshot put in place since the wait, answer nothing.
//
// Mutations: fall back to the own rows; drop from on the way to either; answer from
// rows however far behind; answer nobody without the log's end; wait for a sequence
// without its generation.
func TestACopyOutOfServiceLooksAnIssuersAccountUpThroughAPeer(t *testing.T) {
	t.Parallel()
	at := func(seq uint64) iamdomain.Through { return rowsAt(seq, tokenDirectory{}).through }
	recreated, reanchored := at(45), at(3)
	recreated.KeyedTo = identityLogMade.Add(time.Hour)
	reanchored.At.Generation = 1
	second, later := knownToTheIssuer("here", 40), at(45)
	second.through.At.Generation, later.At.Generation = 1, 1
	late := knownToTheIssuer("there", 50)
	answer := late.byIssuer
	late.byIssuer = func(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
		found, err := answer(ctx, blind, end)
		found.Vouch.Lag = statelog.StallGrace + time.Second
		return found, err
	}
	unplaced := knownToTheIssuer("here", 40)
	unplaced.through = iamdomain.Through{}
	for name, tc := range map[string]struct {
		in      bool
		own     tokenDirectory
		peer    estate.IdentityReader
		blind   string
		from    iamdomain.Through
		want    string
		fails   bool
		awaited []uint64

		replaced bool
	}{
		"in service":     {in: true, own: knownToTheIssuer("here", 40), peer: knownToTheIssuer("there", 50), want: "here"},
		"out of service": {own: knownToTheIssuer("here", 40), peer: knownToTheIssuer("there", 50), want: "there"},
		"nobody's, on a peer that holds the log": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 50), blind: "nobody's"},
		"nobody's, on a peer short of the log": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 44), blind: "nobody's", fails: true},
		"no node answers":           {own: knownToTheIssuer("here", 40), fails: true},
		"a node behind this one":    {own: knownToTheIssuer("here", 40), peer: knownToTheIssuer("there", 39), fails: true},
		"a node behind the log":     {own: knownToTheIssuer("here", 40), peer: late, fails: true},
		"this copy's place unknown": {own: unplaced, peer: knownToTheIssuer("there", 50), fails: true},

		"a second half, a peer that holds the first's": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 45), from: at(45), want: "there"},
		"a second half, a peer behind the first's": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 44), from: at(45), fails: true},
		"a second half begun on a later generation": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 50), from: reanchored, fails: true},
		"a second half begun on another log": {own: knownToTheIssuer("here", 40),
			peer: knownToTheIssuer("there", 50), from: recreated, fails: true},
		"a second half here, past the first's": {in: true, own: knownToTheIssuer("here", 45), from: at(45), want: "here"},
		"a second half here, behind it": {in: true, own: knownToTheIssuer("here", 40), from: at(45), want: "here",
			awaited: []uint64{45}},
		"a second half here, behind it, the log's second generation": {in: true, own: second, from: later, want: "here",
			awaited: []uint64{uint64(later.At.Packed())}},
		"a second half here, on a snapshot put in place since": {in: true, own: knownToTheIssuer("here", 40),
			from: at(45), fails: true, awaited: []uint64{45}, replaced: true},
		"a second half here, begun on another log": {in: true, own: knownToTheIssuer("here", 40), from: recreated, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.set(tc.peer)
				e := statelessWithDirectory(t, served)
				own := &ownRows{tokenDirectory: tc.own}
				rows := callerRows{own: reaching{ownRows: own, replaced: tc.replaced}, over: &e.endedThrough}
				if !tc.in {
					rows.peers = e.router
				}
				if tc.blind == "" {
					tc.blind = "jane's"
				}
				got, err := e.issuerSignInThrough(t.Context(), rows, tc.blind, endsAt(45), tc.from)
				if errors.Is(err, ErrNoSignInRows) != tc.fails || !tc.fails && err != nil {
					t.Fatalf("the look-up failed with %v, want this server's own refusal = %v", err, tc.fails)
				}
				if got.Person.ID != tc.want || got.Elsewhere != (!tc.in && !tc.fails) {
					t.Errorf("found %q, elsewhere = %v, want %q", got.Person.ID, got.Elsewhere, tc.want)
				}
				if !reflect.DeepEqual(own.awaited, tc.awaited) {
					t.Errorf("waited here for %v, want %v", own.awaited, tc.awaited)
				}
			})
		})
	}
}

// asksTapped is a queue keeping the bytes of every request asked over it.
type asksTapped struct {
	estate.Asker
	mu   sync.Mutex
	sent [][]byte
}

func (a *asksTapped) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	a.mu.Lock()
	a.sent = append(a.sent, bytes.Clone(request))
	a.mu.Unlock()
	return a.Asker.Ask(ctx, subject, request, want)
}

// WHAT CAN'T BE A LOGIN NEVER LEAVES THIS NODE, and is answered to the last field
// as a login nobody holds, whether a node answers or none does: a password typed
// into the wrong field is in no request's bytes, and the keys the company's
// passwords are under come back all the same. The CONTROLS are a login of each
// shape, asked about as typed.
//
// Mutations: ask with whatever was typed; don't ask at all.
func TestWhatCannotBeALoginIsNotSentToAPeer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		peer := knowing("there", 50)
		found := peer.signIn
		peer.signIn = func(ctx context.Context, login string) (iamdomain.SignIn, error) {
			answer, err := found(ctx, login)
			if login != "jane.doe" && login != "ci:release" {
				answer.Person = iamdomain.Sighting{}
			}
			return answer, err
		}
		served.set(peer)
		tap := &asksTapped{}
		e := statelessWithDirectoryOver(t, served, func(q estate.Asker) estate.Asker {
			tap.Asker = q
			return tap
		})
		rows := callerRows{own: &ownRows{tokenDirectory: knowing("here", 40)}, over: &e.endedThrough, peers: e.router}
		nobody, err := e.signInThrough(t.Context(), rows, "nobody.here", "")
		if err != nil || nobody.Person.ID != "" || len(nobody.PasswordKeys) != 1 {
			t.Fatalf("a login nobody holds = %+v, %v", nobody, err)
		}
		typedIn := map[string]bool{"jane.doe": true, "ci:release": true,
			"a-perfectly-fine-passphrase": false, "Jane.Doe": false, "correct horse battery": false}
		for typed, login := range typedIn {
			tap.sent = nil
			got, err := e.signInThrough(t.Context(), rows, typed, "")
			if err != nil || (got.Person.ID != "") != login || !login && !reflect.DeepEqual(got, nobody) {
				t.Errorf("%q = %+v (%v), want one held = %v, and else %+v", typed, got, err, login, nobody)
			}
			if len(tap.sent) != 1 || bytes.Contains(tap.sent[0], []byte(typed)) != login {
				t.Errorf("%q crossed = %v in %d requests, want %v in one", typed, !login, len(tap.sent), login)
			}
		}
		served.set(nil)
		_, none := e.signInThrough(t.Context(), rows, "nobody.here", "")
		for typed := range typedIn {
			if _, err := e.signInThrough(t.Context(), rows, typed, ""); !errors.Is(none, ErrNoSignInRows) || !errors.Is(err, ErrNoSignInRows) {
				t.Errorf("with no node to ask, %q = %v and a login nobody holds = %v, want %v for both", typed, err, none, ErrNoSignInRows)
			}
		}
	})
}

// AN ENGINE WITH NO DIRECTORY YET LOOKS NOBODY UP, as a node no other answers:
// never "nobody by that name", which would be counted as a failed try. Mutation:
// answer the bare fault.
func TestAnEngineWithNoDirectorySignsNobodyIn(t *testing.T) {
	t.Parallel()
	if _, err := (&Engine{}).SignIn(t.Context(), "jane.doe", ""); !errors.Is(err, ErrNoSignInRows) {
		t.Errorf("the look-up = %v, want %v", err, ErrNoSignInRows)
	}
	if _, err := (&Engine{}).SignInByIssuer(t.Context(), "blind", iamdomain.Through{}); !errors.Is(err, ErrNoSignInRows) {
		t.Errorf("the look-up by the issuer's account = %v, want %v", err, ErrNoSignInRows)
	}
}

// NOTHING A SIGN-IN WRITES ELSEWHERE IS EVER WRITTEN HERE: on a node whose own
// writer would take each of them, with no other node to ask, the code stays unused,
// the session unopened and the one a step-up replaces open. The CONTROL is that own
// writer, which takes all three.
//
// Mutation: fall back to the own writer where no node takes one.
func TestASignInElsewhereNeverWritesHere(t *testing.T) {
	t.Parallel()
	node := bootDirectoryNode(t, nil)
	own := node.IAMWriter()
	person := uuid.Must(uuid.NewV7()).String()
	opID := func() string { return statelog.NewOpID(time.Now(), "case") }
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	_, err := own.Create(t.Context(), iamdomain.Creation{PersonID: person, Kind: iam.KindPerson,
		Stage: iam.StageActive, Name: "Dana", Email: "dana@example.com", Login: "dana.founder",
		Seat: founderSeat, LinkExpiresAt: node.FleetTime().DeadlineIn(time.Hour), OpID: opID(), Reason: "a case"})
	must("create the person", err)
	password, app := uuid.NewString(), uuid.NewString()
	seal := func(id string, method iamdomain.CredentialMethod, field iamdomain.Field) iamdomain.Credential {
		sealed, sealErr := node.PersonSealer().SealCredential(person, id, field, "stored")
		must("seal a credential", sealErr)
		return iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id, Method: method, Verifier: sealed}
	}
	_, err = own.SetCredentials(t.Context(), iamdomain.CredentialSet{PersonID: person, OpID: opID(), Reason: "a case",
		Apply: func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
			return append(held, seal(password, iamdomain.MethodPassword, iamdomain.FieldPassword),
				seal(app, iamdomain.MethodTOTP, iamdomain.FieldTOTP)), nil
		}})
	must("give them a password and an app", err)
	start := func() iamdomain.SessionStart {
		lineage := uuid.Must(uuid.NewV7()).String()
		return iamdomain.SessionStart{Lineage: lineage, Person: person, OpID: statelog.StepOpID(lineage, "session"),
			AbsoluteExpiresAt: node.FleetTime().DeadlineIn(time.Hour), ProvedAt: node.FleetTime().Proved(),
			Proof: iamdomain.SessionProof{Password: password, Factor: app}}
	}
	use := func(step int64) iamdomain.FactorSpend {
		return iamdomain.FactorSpend{PersonID: person, Credential: app, Step: step, OpID: opID(), Reason: "a case"}
	}
	replaced := start()
	_, err = own.OpenSession(t.Context(), replaced)
	must("the own writer opens a session", err)
	_, err = own.SpendSecondFactor(t.Context(), use(7))
	must("the own writer records a code", err)

	alone := statelessWithDirectoryOver(t, &directoryCopy{}, servedByNobody)
	alone.core.Store(node.core.Load())
	in := alone.SignInElsewhere(iamdomain.Author{Name: "dana.founder", Kind: iam.KindPerson,
		OperatorID: iam.SessionName(replaced.Lineage)})
	unopened := start()
	_, spent := in.SpendSecondFactor(t.Context(), use(8))
	_, closed := in.CloseSession(t.Context(), replaced.Lineage, person, "replaced", opID())
	_, opened := in.OpenSession(t.Context(), unopened)
	for what, err := range map[string]error{"the code": spent, "the end": closed, "the session": opened} {
		var unserved *estate.ErrUnserved
		if !errors.As(err, &unserved) {
			t.Errorf("%s no node could take = %v, want it unserved", what, err)
		}
	}
	// WHAT THE OWN WRITER STILL TAKES was not done, and once it has applied these two
	// its rows hold whatever was written before them.
	_, err = own.SpendSecondFactor(t.Context(), use(8))
	must("the own writer records the code nobody took", err)
	_, err = own.CloseSession(t.Context(), replaced.Lineage, person, "signed out", opID())
	must("the own writer ends the session nobody ended", err)
	sessions, err := node.IAM().Sessions(t.Context(), person)
	must("list the person's sessions", err)
	if len(sessions) != 1 || sessions[0].Lineage != replaced.Lineage {
		t.Errorf("the person has %+v, want %s alone and none under %s", sessions, replaced.Lineage, unopened.Lineage)
	}
}

// THE END OF A REPLACED SESSION LEAVES THE TIME TO OPEN THE NEW ONE, however long
// the data nodes stay silent: an end never answered is unknown, not "not made".
// One a data node made holds here at once, as every end made elsewhere does.
//
// Mutations: ask on the caller's own time; ask with none left.
func TestTheEndOfAReplacedSessionLeavesTimeToOpenTheNewOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		served.set(knowing("there", 50))
		served.endBy(silentEnder{})
		e := statelessWithDirectory(t, served)
		in := e.SignInElsewhere(iamdomain.Author{Name: "jane.doe", Kind: iam.KindPerson,
			OperatorID: iam.SessionName(callerLineage)})
		for _, given := range []time.Duration{2 * estate.WayInAttempt, 5 * time.Second, time.Second} {
			ctx, cancel := context.WithTimeout(t.Context(), given)
			begun := time.Now()
			got, err := in.CloseSession(ctx, callerLineage, callerPerson, "replaced", "op-1")
			took := time.Since(begun)
			cancel()
			// WITH NO TIME BEYOND THE OPEN'S, nobody is asked and nothing can stand.
			asked := given > estate.WayInAttempt
			if asked && (err != nil || got.Outcome != statelog.OutcomeUnknown) || !asked && err == nil {
				t.Errorf("an end given %s that nobody answered = %+v, %v; want it unknown = %v", given, got, err, asked)
			}
			if left := given - took; left < min(estate.WayInAttempt, given) {
				t.Errorf("an end given %s left %s to open a session in, want %s", given, left, estate.WayInAttempt)
			}
		}
		served.endBy(&endingWriter{answer: endOutcome(statelog.OutcomeApplied)})
		if got, err := in.CloseSession(t.Context(), callerLineage, callerPerson, "replaced", "op-2"); err != nil || got.Position != endAt {
			t.Errorf("an end a data node made = %+v, %v", got, err)
		}
		if held := e.endedThrough.held.sessions; held[callerLineage] != endAt {
			t.Errorf("held here as ended: %v, want %s at %v", held, callerLineage, endAt)
		}
	})
}

// silentEnder is a data node's identity writer that never answers an end.
type silentEnder struct{}

func (silentEnder) EndSession(ctx context.Context, _ iamdomain.Author, _, _, _, _ string) (iamdomain.Ended, error) {
	<-ctx.Done()
	return iamdomain.Ended{}, ctx.Err()
}

func (silentEnder) EndSessions(ctx context.Context, _ iamdomain.Author, _, _, _ string) (iamdomain.Ended, error) {
	<-ctx.Done()
	return iamdomain.Ended{}, ctx.Err()
}

// STRANGERS TRYING TO SIGN IN LEAVE ROOM FOR THOSE SIGNED IN: past
// maxSignInLookups under way at once a look-up is refused at once, and a caller's
// session is checked all the same, however many tries hang.
//
// Mutation: take no slot, or wait for one.
func TestLookUpsForSignInsLeaveRoomForCallers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		held := make(chan struct{})
		var release sync.Once
		free := func() { release.Do(func() { close(held) }) }
		defer free()
		peer := answering(liveCaller(50))
		peer.signIn = func(ctx context.Context, _ string) (iamdomain.SignIn, error) {
			select {
			case <-held:
			case <-ctx.Done():
			}
			return iamdomain.SignIn{Person: iamdomain.Sighting{ID: "there"}}, ctx.Err()
		}
		served := &directoryCopy{}
		served.set(peer)
		e := statelessWithDirectory(t, served)
		rows := callerRows{own: &ownRows{tokenDirectory: knowing("here", 40)}, over: &e.endedThrough,
			peers: e.router}
		var tries sync.WaitGroup
		for range maxSignInLookups {
			tries.Go(func() {
				if got, err := e.signInThrough(t.Context(), rows, "jane.doe", ""); err != nil || got.Person.ID != "there" {
					t.Errorf("a try inside the bound = %q, %v", got.Person.ID, err)
				}
			})
		}
		synctest.Wait()
		begun := time.Now()
		if _, err := e.signInThrough(t.Context(), rows, "jane.doe", ""); !errors.Is(err, ErrNoSignInRows) {
			t.Errorf("one try past the bound = %v, want it refused", err)
		}
		if waited := time.Since(begun); waited != 0 {
			t.Errorf("one try past the bound waited %s, want none", waited)
		}
		if _, err := e.issuerSignInThrough(t.Context(), rows, "jane's", endsAt(40), iamdomain.Through{}); !errors.Is(err, ErrNoSignInRows) {
			t.Errorf("a try through the issuer past the bound = %v, want it refused too", err)
		}
		if row := callerRowOf(t, rows); row != "valid" {
			t.Errorf("a caller signed in is on row %q while the tries hang", row)
		}
		free()
		tries.Wait()
		if _, err := e.signInThrough(t.Context(), rows, "jane.doe", ""); err != nil {
			t.Errorf("once they are over a try = %v", err)
		}
	})
}

// openingWriter is a data node's identity writer as a sign-in's writes reach it.
type openingWriter struct {
	by     []iamdomain.Author
	answer statelog.Result
	err    error
}

func (w *openingWriter) OpenSessionBy(_ context.Context, by iamdomain.Author, _ iamdomain.SessionStart) (
	iamdomain.SessionOpened, error) {
	w.by = append(w.by, by)
	return iamdomain.SessionOpened{Result: w.answer, Epoch: 3}, w.err
}

func (w *openingWriter) SpendSecondFactorBy(_ context.Context, by iamdomain.Author, _ iamdomain.FactorSpend) (
	iamdomain.FactorSpent, error) {
	w.by = append(w.by, by)
	return iamdomain.FactorSpent{Result: w.answer, Remaining: 4}, w.err
}

// A SIGN-IN'S WRITES ARE THE DATA NODE'S, by the person who signed in, and what it
// refuses is refused here in its own words; where no node takes one nothing is
// written, and this node doesn't try itself.
//
// Mutations: answer a refusal as "no node"; answer a lost answer as a failure.
func TestASignInElsewhereWritesThroughADataNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		jane := iamdomain.Author{Name: "jane.doe", Kind: iam.KindPerson, OperatorID: iam.SessionName(callerLineage)}
		served := &directoryCopy{}
		served.set(knowing("there", 50))
		e := statelessWithDirectory(t, served)
		in := e.SignInElsewhere(jane)
		open := func() (iamdomain.SessionOpened, error) {
			return in.OpenSession(t.Context(), iamdomain.SessionStart{Lineage: callerLineage,
				Person: callerPerson, OpID: "op-1", Proof: iamdomain.SessionProof{Password: "pw"}})
		}
		spend := func() (iamdomain.FactorSpent, error) {
			return in.SpendSecondFactor(t.Context(), iamdomain.FactorSpend{PersonID: callerPerson,
				Credential: "app", Step: 3, OpID: "op-2"})
		}
		var unserved *estate.ErrUnserved
		if _, err := open(); !errors.As(err, &unserved) {
			t.Errorf("a session no node could open = %v, want it unserved", err)
		}
		there := &openingWriter{answer: statelog.Result{Outcome: statelog.OutcomeApplied, OpID: "op-1", Position: endAt}}
		served.openBy(there)
		if got, err := spend(); err != nil || got.Remaining != 4 || got.Result != there.answer {
			t.Errorf("the spend = %+v, %v", got, err)
		}
		if got, err := open(); err != nil || got.Epoch != 3 || got.Result != there.answer {
			t.Errorf("the session = %+v, %v", got, err)
		}
		if len(there.by) != 2 || there.by[0] != jane || there.by[1] != jane {
			t.Errorf("the data node wrote as %+v, want jane twice", there.by)
		}
		there.err = iamdomain.ErrProofOver
		if _, err := open(); !errors.Is(err, iamdomain.ErrProofOver) {
			t.Errorf("a session whose proof is over = %v", err)
		}
		there.err = iamdomain.ErrFactorSpent
		if _, err := spend(); !errors.Is(err, iamdomain.ErrFactorSpent) {
			t.Errorf("a code used already = %v", err)
		}
		// ONE THAT WAS SENT AND NEVER ANSWERED may stand: neither made nor refused.
		there.err = estate.ErrOutcomeUnknown
		if got, err := open(); err != nil || got.Result != (statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: "op-1"}) {
			t.Errorf("a session nobody answered for = %+v, %v, want it unknown", got.Result, err)
		}
		if got, err := spend(); err != nil || got.Result != (statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: "op-2"}) {
			t.Errorf("a code nobody answered for = %+v, %v, want it unknown", got.Result, err)
		}
	})
}
