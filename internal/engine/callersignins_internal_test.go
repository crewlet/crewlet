package engine

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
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
// an answer however far behind; ask with a position unknown.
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
	for name, tc := range map[string]struct {
		in    bool
		own   tokenDirectory
		peer  estate.IdentityReader
		want  string
		fails bool
	}{
		"in service":                {in: true, own: knowing("here", 40), peer: knowing("there", 50), want: "here"},
		"out of service":            {own: knowing("here", 40), peer: knowing("there", 50), want: "there"},
		"no node answers":           {own: knowing("here", 40), fails: true},
		"a node behind this one":    {own: knowing("here", 40), peer: knowing("there", 39), fails: true},
		"a node behind the log":     {own: knowing("here", 40), peer: late, fails: true},
		"this copy's place unknown": {own: unplaced, peer: knowing("there", 50), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			served := &directoryCopy{}
			served.set(tc.peer)
			e := statelessWithDirectory(t, served)
			rows := callerRows{own: &ownRows{tokenDirectory: tc.own}, over: &e.endedThrough}
			if !tc.in {
				rows.peers = e.router
			}
			got, err := e.signInThrough(t.Context(), rows, "jane.doe", "")
			if errors.Is(err, ErrNoSignInRows) != tc.fails || !tc.fails && err != nil {
				t.Fatalf("the look-up failed with %v, want this server's own refusal = %v", err, tc.fails)
			}
			if got.Person.ID != tc.want || got.Elsewhere != (!tc.in && !tc.fails) {
				t.Errorf("found %q, elsewhere = %v, want %q", got.Person.ID, got.Elsewhere, tc.want)
			}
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

// WHAT CAN'T BE A LOGIN NEVER LEAVES THIS NODE, and is answered as a login nobody
// holds: a password typed into the wrong field is in no request's bytes, and the
// keys the company's passwords are under come back all the same. The CONTROLS are
// a login of each shape, asked about as typed.
//
// Mutation: ask with whatever was typed.
func TestWhatCannotBeALoginIsNotSentToAPeer(t *testing.T) {
	t.Parallel()
	served := &directoryCopy{}
	peer := knowing("there", 50)
	found := peer.signIn
	peer.signIn = func(ctx context.Context, login string) (iamdomain.SignIn, error) {
		answer, err := found(ctx, login)
		if login == "" {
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
	for typed, login := range map[string]bool{"jane.doe": true, "ci:release": true,
		"a-perfectly-fine-passphrase": false, "Jane.Doe": false, "correct horse battery": false} {
		tap.sent = nil
		got, err := e.signInThrough(t.Context(), rows, typed, "")
		if err != nil || (got.Person.ID != "") != login || len(got.PasswordKeys) != 1 {
			t.Errorf("%q found %q under keys %v (%v)", typed, got.Person.ID, got.PasswordKeys, err)
		}
		if len(tap.sent) != 1 || bytes.Contains(tap.sent[0], []byte(typed)) != login {
			t.Errorf("%q crossed = %v in %d requests, want %v in one", typed, !login, len(tap.sent), login)
		}
	}
}

// AN ENGINE WITH NO DIRECTORY YET LOOKS NOBODY UP, as a node no other answers:
// never "nobody by that name", which would be counted as a failed try. Mutation:
// answer the bare fault.
func TestAnEngineWithNoDirectorySignsNobodyIn(t *testing.T) {
	t.Parallel()
	if _, err := (&Engine{}).SignIn(t.Context(), "jane.doe", ""); !errors.Is(err, ErrNoSignInRows) {
		t.Errorf("the look-up = %v, want %v", err, ErrNoSignInRows)
	}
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
}
