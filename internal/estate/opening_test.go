package estate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

// signInCredentials is what jane holds beside her password: an authenticator
// app, recovery codes, and three a sign-in never reads.
var signInCredentials = []iamdomain.Credential{
	{ID: "c-app", Method: iamdomain.MethodTOTP, Verifier: "enc:v1:k2:c2VhbGVkLXNlZWQ=",
		Extra: map[string]json.RawMessage{"last_step": json.RawMessage("7")}},
	{ID: "c-codes", Method: iamdomain.MethodRecovery,
		Extra: map[string]json.RawMessage{"verifiers": json.RawMessage(`["hash-of-a-code"]`)}},
	{ID: "c-token", Method: iamdomain.MethodToken, Verifier: "hash-of-a-machine-token"},
	{ID: "c-link", Method: iamdomain.MethodReset, Verifier: "hash-of-a-reset-link"},
	{ID: "c-old", Method: iamdomain.MethodPassword, Verifier: "hash-of-an-old-password",
		RevokedAt: time.Unix(5, 0).UTC()},
}

// opener is a data node's identity writer as a sign-in's writes reach it,
// answering every one alike and recording each it ran.
type opener struct {
	mu     sync.Mutex
	opened []openSessionArgs
	spent  []spendFactorArgs
	answer statelog.Result
	err    error
}

func (o *opener) OpenSessionBy(_ context.Context, by iamdomain.Author, in iamdomain.SessionStart) (
	iamdomain.SessionOpened, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.opened = append(o.opened, openSessionArgs{By: by, Start: in})
	return iamdomain.SessionOpened{Result: o.answer, Epoch: 4, Generation: 2, IssuerLink: "issuer:jane"}, o.err
}

func (o *opener) SpendSecondFactorBy(_ context.Context, by iamdomain.Author, in iamdomain.FactorSpend) (
	iamdomain.FactorSpent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.spent = append(o.spent, spendFactorArgs{By: by, Spend: in})
	return iamdomain.FactorSpent{Result: o.answer, Remaining: 6}, o.err
}

func (o *opener) ran() (opened []openSessionArgs, spent []spendFactorArgs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append(opened, o.opened...), append(spent, o.spent...)
}

var (
	openedAt = statelog.Result{Outcome: statelog.OutcomeApplied, OpID: "op-1",
		Position: statelog.Position{Stream: identityStream, Seq: 70}}
	janeHerself = iamdomain.Author{Name: "jane.doe", Kind: iam.KindPerson,
		OperatorID: iam.SessionName(sessionLineage)}
	aSignIn = iamdomain.SessionStart{Lineage: sessionLineage, Person: "p-1", OpID: "op-1",
		AbsoluteExpiresAt: fleettime.StoredDeadline(time.Unix(9000, 0).UTC()),
		ProvedAt:          fleettime.New(func() time.Time { return time.Unix(1000, 0).UTC() }, nil).Proved(),
		Proof:             iamdomain.SessionProof{Password: "c-1", Factor: "c-app"},
		After:             statelog.Position{Stream: identityStream, Seq: 66},
		EnrolmentOnly:     true, UserAgent: "a browser", Remote: "203.0.113.9", NoWait: true}
	aCode = iamdomain.FactorSpend{PersonID: "p-1", Credential: "c-app", Step: 41, OpID: "op-2",
		Reason: "spent a totp second factor", After: statelog.Position{Stream: identityStream, Seq: 66}}
)

// A SIGN-IN'S ROWS CROSS AS THEY ARE STORED AND NARROWED to what it is decided
// on: a sealed password and seed, the recovery codes' hashes, the keys the
// company's passwords are under, the issuer's account linked, for its notices, and
// where the rows stand. No grant, no machine
// token's or link's hash, and nothing revoked.
//
// Mutations: answer the directory's row whole; leave the linked account out.
func TestASignInsRowsCrossNarrowed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		at := statelog.Position{Stream: identityStream, Seq: 66}
		f.nodes["data-a"].set(func(n *fakeNode) {
			n.directory = directory{signInAt: at, vouch: iamdomain.Vouch{Lag: 3 * time.Second}}
		})
		got, err := f.client.Callers(iamdomain.Through{}).SignIn(t.Context(), "jane.doe", "")
		if err != nil {
			t.Fatal(err)
		}
		want := iamdomain.SignIn{PasswordKeys: []string{"k1", "k2"}, At: at, Lag: 3 * time.Second,
			Person: iamdomain.Sighting{ID: "p-1", Kind: iam.KindPerson, Stage: iam.StageActive,
				Login: "jane.doe", Seat: "jane", IssuerLink: "blind-of-the-issuers-account", Credentials: []iamdomain.Credential{
					{ID: "c-1", Method: iamdomain.MethodPassword, Verifier: verifier},
					signInCredentials[0], signInCredentials[1]}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the look-up answered\n%+v, want\n%+v", got, want)
		}
		wire, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"hash-of-a-machine-token", "hash-of-a-reset-link",
			"hash-of-an-old-password", string(iam.GrantAdmin)} {
			if strings.Contains(string(wire), secret) {
				t.Errorf("the answer carries %q, which a sign-in never reads", secret)
			}
		}
	})
}

// NOBODY ON THE WIRE LOOKS LIKE ANYBODY ELSE'S ABSENCE: a login nobody holds and
// one whose row doesn't open are both answered by the first node asked, as nobody,
// with the company's keys. An error for either would send the asker to a second
// node, or be answered apart from every other login.
//
// Mutation: hand the unreadable row's error back.
func TestANameThatLeadsToNobodyIsOneAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		login string
	}{
		"nobody's":         {login: "nobody.here"},
		"a row unreadable": {login: "broken.row"},
		"nothing is typed": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				var asks atomic.Int64
				for _, n := range f.nodes {
					n.set(func(n *fakeNode) { n.directory = directory{signIns: &asks} })
				}
				got, err := f.client.Callers(iamdomain.Through{}).SignIn(t.Context(), tc.login, "")
				if err != nil || got.Person.ID != "" || len(got.PasswordKeys) != 2 {
					t.Errorf("the look-up answered %+v, %v, want nobody and the company's two keys", got, err)
				}
				if asks.Load() != 1 {
					t.Errorf("%d nodes were asked, want one", asks.Load())
				}
			})
		})
	}
}

// THE ISSUER'S ACCOUNT IS LOOKED UP AS A LOGIN IS, and its rows cross narrower: no
// password, as none is checked, and of the grants whether Admin is one.
//
// Mutation: answer the directory's row whole.
func TestAnIssuersSignInCrossesNarrowed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		at := iamdomain.Through{KeyedTo: time.Unix(1000, 0).UTC(), At: statelog.Position{Stream: identityStream, Seq: 66}}
		vouch := iamdomain.Vouch{Lag: 3 * time.Second}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{through: at, vouch: vouch} })
		got, err := f.client.Callers(iamdomain.Through{}).SignInByIssuer(t.Context(), "blind-of-the-issuers-account", 90)
		if err != nil {
			t.Fatal(err)
		}
		want := iamdomain.IssuerSignIn{Admin: true, Counters: iamdomain.Counters{Epoch: 4, Generation: 2},
			Through: at, Vouch: vouch, Person: iamdomain.Sighting{ID: "p-1", Kind: iam.KindPerson,
				Stage: iam.StageActive, Login: "jane.doe", Seat: "jane", IssuerLink: "blind-of-the-issuers-account",
				Credentials: []iamdomain.Credential{signInCredentials[0], signInCredentials[1]}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the look-up answered\n%+v, want\n%+v", got, want)
		}
	})
}

// WHO AN ISSUER'S ACCOUNT IS LINKED TO IS ANSWERED BY A NODE THAT CAN SAY SO, and
// one that can't leaves it to the next: rows that end short of the log say nothing
// about an account they don't hold, a node far behind, or holding a change it can't
// read, says nothing about anybody, and one whose rows don't open says nothing about
// whose they are. With no other node there is no answer, never "nobody".
//
// Mutations: drop End on the way; drop cannotVouch from the operation; hand a failed
// read back as the answer.
func TestANodeThatCannotSayWhoAnIssuersAccountIsLeavesItToTheNext(t *testing.T) {
	t.Parallel()
	at := func(seq uint64) iamdomain.Through {
		return iamdomain.Through{KeyedTo: time.Unix(1000, 0).UTC(), At: statelog.Position{Stream: identityStream, Seq: seq}}
	}
	for name, tc := range map[string]struct {
		blind string
		first directory
		want  string
	}{
		"nobody's, on rows that end short": {"blind-of-nobody", directory{through: at(39)}, ""},
		"jane's, far behind": {"blind-of-the-issuers-account",
			directory{through: at(40), vouch: iamdomain.Vouch{Lag: statelog.StallGrace + time.Second}}, "p-1"},
		"jane's, a change unread": {"blind-of-the-issuers-account",
			directory{through: at(40), vouch: iamdomain.Vouch{Deferred: true}}, "p-1"},
		"jane's, a row that doesn't open": {"blind-of-the-issuers-account",
			directory{through: at(40), err: fmt.Errorf("open person p-1: %w", iamdomain.ErrRowUnreadable)}, "p-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				ask := func() (iamdomain.IssuerSignIn, error) {
					return f.client.Callers(iamdomain.Through{}).SignInByIssuer(t.Context(), tc.blind, 40)
				}
				for _, n := range f.nodes {
					n.set(func(n *fakeNode) { n.directory = tc.first })
				}
				if got, err := ask(); !unservedBy(err) {
					t.Errorf("no node that can say = %+v, %v; want no answer", got, err)
				}
				_, first := f.first(t, f.client)
				f.other(first).set(func(n *fakeNode) { n.directory = directory{through: at(40)} })
				if got, err := ask(); err != nil || got.Person.ID != tc.want {
					t.Errorf("the next node's answer = %+v, %v; want %q", got, err, tc.want)
				}
			})
		})
	}
}

// A NODE A FEW RECORDS BEHIND SAYS NOBODY ONCE IT HOLDS THEM, as it is a moment
// later; one that doesn't catch up inside the ask gives no answer, and somebody its
// rows hold is said at once. Mutation: say what the first look found.
func TestANodeAFewRecordsBehindCatchesUpBeforeItSaysNobody(t *testing.T) {
	t.Parallel()
	const short, long = 250 * time.Millisecond, time.Minute
	for name, tc := range map[string]struct {
		blind    string
		catches  time.Duration
		answered bool
		took     time.Duration
	}{
		"nobody's":             {"blind-of-nobody", short, true, short},
		"nobody's, far behind": {"blind-of-nobody", long, false, 0},
		"jane's":               {"blind-of-the-issuers-account", short, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a")
				node := applierAt(rowsAt(identityLog, 1, 40), 44)
				f.nodes["data-a"].set(func(n *fakeNode) { n.applier = node })
				held := time.AfterFunc(tc.catches, func() { node.move(rowsAt(identityLog, 1, 44)) })
				defer held.Stop()
				begun := time.Now()
				got, err := f.client.Callers(iamdomain.Through{}).SignInByIssuer(t.Context(), tc.blind, 44)
				took := time.Since(begun)
				if (err == nil) != tc.answered || !tc.answered && !unservedBy(err) {
					t.Fatalf("the look-up = %+v, %v, want it answered = %v", got, err, tc.answered)
				}
				if found := got.Person.ID != ""; tc.answered && (found != (tc.took == 0) || took != tc.took) {
					t.Errorf("found %q after %s, want an answer after %s", got.Person.ID, took, tc.took)
				}
			})
		})
	}
}

// ROWS OLDER THAN THE ASKER'S OWN SIGN NOBODY IN. Mutation: look up with the zero
// NotBefore.
func TestASignInIsNeverLookedUpOnRowsOlderThanTheAskers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		through := func(seq uint64) iamdomain.Through {
			return iamdomain.Through{KeyedTo: time.Unix(1000, 0).UTC(),
				At: statelog.Position{Stream: identityStream, Seq: seq}}
		}
		f.nodes["data-a"].set(func(n *fakeNode) { n.directory = directory{through: through(40)} })
		for own, served := range map[uint64]bool{40: true, 41: false} {
			got, err := f.client.Callers(through(own)).SignIn(t.Context(), "jane.doe", "")
			if answered := err == nil && got.Person.ID == "p-1"; answered != served {
				t.Errorf("rows through 40 answer an asker at %d = %v (%v), want %v", own, answered, err, served)
			}
		}
	})
}

// A SIGN-IN'S WRITES CROSS WHOLE: whom they name, what was proved, where the rows
// it was proved on stood, and the operation; and their answers raise the asker's
// floor, so the next request is checked on rows that hold the session.
//
// Mutations: drop By, Proof or After on the way; drop Observe from either.
func TestASignInsWritesCrossWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		run := &opener{answer: openedAt}
		f.nodes["data-a"].set(func(n *fakeNode) { n.opens = run })
		spent, err := f.client.Opens().SecondFactor(t.Context(), janeHerself, aCode)
		if err != nil || spent != (iamdomain.FactorSpent{Result: openedAt, Remaining: 6}) {
			t.Fatalf("the spend = %+v, %v", spent, err)
		}
		if floors := f.client.floorsFor(opIdentitySession.spec); len(floors) != 1 || floors[0] != openedAt.Position {
			t.Errorf("after the spend the floor is %v, want %v", floors, openedAt.Position)
		}
		run.answer.Position.Seq++
		opened, err := f.client.Opens().Session(t.Context(), janeHerself, aSignIn)
		if err != nil || opened != (iamdomain.SessionOpened{Result: run.answer, Epoch: 4, Generation: 2, IssuerLink: "issuer:jane"}) {
			t.Fatalf("the session = %+v, %v", opened, err)
		}
		if floors := f.client.floorsFor(opIdentitySession.spec); len(floors) != 1 || floors[0] != run.answer.Position {
			t.Errorf("after the open the floor is %v, want %v", floors, run.answer.Position)
		}
		gotOpened, gotSpent := run.ran()
		if len(gotOpened) != 1 || gotOpened[0].By != janeHerself || !reflect.DeepEqual(gotOpened[0].Start, aSignIn) {
			t.Errorf("the data node opened %+v, want %+v by %+v", gotOpened, aSignIn, janeHerself)
		}
		if len(gotSpent) != 1 || gotSpent[0] != (spendFactorArgs{By: janeHerself, Spend: aCode}) {
			t.Errorf("the data node spent %+v, want %+v by %+v", gotSpent, aCode, janeHerself)
		}
	})
}

// A SESSION OPENS FOR ANOTHER NODE ON A PASSWORD, OR ON AN ISSUER'S WORD WITH WHERE
// THE PERSON'S COUNTERS STOOD, each with the second factor proved beside it or none,
// or on a factor beside the counters of the session it replaces, and on nothing else: no node that answers makes one, the next is not asked, and the
// refusal is the one for a proof stated wrong. The issuer's session it stands under is
// no proof, and refuses nothing.
//
// Mutation: drop ProvedElsewhere, or any arm of it; refuse one under an issuer's
// session.
func TestASessionOpensForAnotherNodeOnThreeProofsAlone(t *testing.T) {
	t.Parallel()
	at := &iamdomain.Counters{Epoch: 3, Generation: 2}
	for name, tc := range map[string]struct {
		proof iamdomain.SessionProof
		under string
		opens bool
	}{
		"a password":                    {proof: iamdomain.SessionProof{Password: "c-1"}, opens: true},
		"a password and a factor":       {proof: iamdomain.SessionProof{Password: "c-1", Factor: "c-app"}, opens: true},
		"a password, an issuer's under": {proof: iamdomain.SessionProof{Password: "c-1"}, under: "blind", opens: true},
		"an issuer's word":              {proof: iamdomain.SessionProof{Issuer: "blind", VouchedAt: at}, opens: true},
		"an issuer's word and a factor": {proof: iamdomain.SessionProof{Issuer: "blind", VouchedAt: at, Factor: "c-app"},
			under: "blind", opens: true},
		"a continued sign-in": {proof: iamdomain.SessionProof{Continues: at, Factor: "c-app"},
			under: "blind", opens: true},
		"nothing":                         {},
		"a factor alone":                  {proof: iamdomain.SessionProof{Factor: "c-app"}},
		"a config token":                  {proof: iamdomain.SessionProof{Token: true}},
		"an issuer, no counters":          {proof: iamdomain.SessionProof{Issuer: "blind"}},
		"counters, no issuer":             {proof: iamdomain.SessionProof{VouchedAt: at}},
		"a continued sign-in, no factor":  {proof: iamdomain.SessionProof{Continues: at}},
		"a continued sign-in and a token": {proof: iamdomain.SessionProof{Continues: at, Factor: "c-app", Token: true}},
		"a password and a token":          {proof: iamdomain.SessionProof{Password: "c-1", Token: true}},
		"a password, a continuation":      {proof: iamdomain.SessionProof{Password: "c-1", Continues: at}},
		"a password and an issuer":        {proof: iamdomain.SessionProof{Password: "c-1", Issuer: "blind", VouchedAt: at}},
		"a password and an issuer's name": {proof: iamdomain.SessionProof{Password: "c-1", Issuer: "blind"}},
		"a password and counters":         {proof: iamdomain.SessionProof{Password: "c-1", VouchedAt: at}},
		"an issuer and a token":           {proof: iamdomain.SessionProof{Issuer: "blind", VouchedAt: at, Token: true}},
		"an issuer, a continuation":       {proof: iamdomain.SessionProof{Issuer: "blind", VouchedAt: at, Continues: at}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				run := &opener{answer: openedAt}
				for _, n := range f.nodes {
					n.set(func(n *fakeNode) { n.opens = run })
				}
				in := aSignIn
				in.Proof, in.IssuerSession = tc.proof, tc.under
				_, err := f.client.Opens().Session(t.Context(), janeHerself, in)
				opened, _ := run.ran()
				if (len(opened) == 1) != tc.opens || errors.Is(err, iamdomain.ErrProofUnstated) == tc.opens ||
					tc.opens && err != nil {
					t.Errorf("%d opened, %v; want one opened = %v", len(opened), err, tc.opens)
				}
			})
		})
	}
}

// A PROOF AN OLDER BUILD DOESN'T KNOW IS THAT NODE'S REFUSAL ALONE: the next is asked,
// and where none takes the proof no node serves the sign-in, which is this server's
// moment and never its mistake. Beside a node that was sent it and said nothing the
// answer is unknown, since that one may have opened it.
//
// Mutations: take the refusal as every node's; hand it back as it came; call it
// refused beside a silent node.
func TestAProofAnOlderBuildDoesNotKnowIsAskedOfTheNextNode(t *testing.T) {
	t.Parallel()
	unknown := &opener{err: fmt.Errorf("open a session: %w", iamdomain.ErrProofUnstated)}
	at := &iamdomain.Counters{Epoch: 3}
	proofs := []iamdomain.SessionProof{{Issuer: "blind", VouchedAt: at}, {Continues: at, Factor: "c-app"}}
	for name, tc := range map[string]struct {
		next   *opener
		silent bool
		want   func(error) bool
	}{
		"the next knows it":     {next: &opener{answer: openedAt}, want: func(err error) bool { return err == nil }},
		"no node knows it":      {next: unknown, want: unservedBy},
		"the next says nothing": {next: unknown, silent: true, want: func(err error) bool { return errors.Is(err, ErrOutcomeUnknown) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, proof := range proofs {
				inBubble(t, func(t *testing.T) {
					f := newFleet(t, "data-a", "data-b")
					_, first := f.first(t, f.client)
					first.set(func(n *fakeNode) { n.opens = unknown })
					f.other(first).set(func(n *fakeNode) { n.opens, n.silent = tc.next, tc.silent })
					in := aSignIn
					in.Proof = proof
					ctx, cancel := context.WithTimeout(t.Context(), 2*WayInAttempt)
					defer cancel()
					_, err := f.client.Opens().Session(ctx, janeHerself, in)
					if !tc.want(err) || errors.Is(err, iamdomain.ErrProofUnstated) {
						t.Errorf("the session on %+v = %v", proof, err)
					}
				})
			}
		})
	}
}

// A SESSION THAT MAY HAVE BEEN OPENED STAYS UNKNOWN whatever the node asked after it
// refuses: a node that ran nothing says nothing of the one that can't vouch for what
// it did. Mutation: let the later refusal be the answer.
func TestALaterRefusalNeverReplacesAnUnknown(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		_, first := f.first(t, f.client)
		doubtful := statelog.Result{Outcome: statelog.OutcomeUnknown, Unvouched: true}
		older := &opener{err: fmt.Errorf("open a session: %w", iamdomain.ErrProofUnstated)}
		first.set(func(n *fakeNode) { n.opens = &opener{answer: doubtful} })
		f.other(first).set(func(n *fakeNode) { n.opens = older })
		got, err := f.client.Opens().Session(t.Context(), janeHerself, aSignIn)
		if ran, _ := older.ran(); err != nil || got.Result.Outcome != statelog.OutcomeUnknown || len(ran) != 1 {
			t.Errorf("the session = %+v, %v after the second node ran %d, want it unknown after both", got, err, len(ran))
		}
	})
}

// A PROOF NO NODE WOULD TAKE IS ASKED OF NONE, so the asker's own mistake is said at
// once, and not as an unknown beside a node that is silent. Mutation: drop the check
// from refusedBeforeAsking.
func TestAProofNoNodeWouldTakeIsAskedOfNone(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.silent = true })
		in, begun := aSignIn, time.Now()
		in.Proof = iamdomain.SessionProof{Factor: "c-app"}
		_, err := f.client.Opens().Session(t.Context(), janeHerself, in)
		if took := time.Since(begun); !errors.Is(err, iamdomain.ErrProofUnstated) || took != 0 {
			t.Errorf("the session = %v after %s, want its proof refused at once", err, took)
		}
	})
}

// THE NODE THAT CAN'T READ SOMEBODY'S ROW SAYS SO, though the next one answers for
// it. Not parallel: it installs the process's log. Mutation: say nothing there.
func TestANodeThatCannotReadARowLogsItWhereTheNextAnswers(t *testing.T) {
	logs := &lockedLog{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		_, first := f.first(t, f.client)
		through := iamdomain.Through{KeyedTo: time.Unix(1000, 0).UTC(),
			At: statelog.Position{Stream: identityStream, Seq: 40}}
		first.set(func(n *fakeNode) {
			n.directory = directory{through: through, err: fmt.Errorf("open a row: %w", iamdomain.ErrRowUnreadable)}
		})
		f.other(first).set(func(n *fakeNode) { n.directory = directory{through: through} })
		got, err := f.client.Callers(iamdomain.Through{}).SignInByIssuer(t.Context(), "blind-of-the-issuers-account", 40)
		if err != nil || got.Person.ID != "p-1" {
			t.Fatalf("the look-up = %+v, %v, want the next node's answer", got, err)
		}
		if said := strings.Count(logs.String(), "identity_sign_in_row_unreadable"); said != 1 {
			t.Errorf("the unreadable row was logged %d times, want once:\n%s", said, logs)
		}
	})
}

// THE NODE THAT RECORDS A SESSION FOR ANOTHER LOGS WHICH OF THE THREE PROOFS IT TOOK,
// since its record doesn't say. Not parallel: it installs the process's log.
// Mutation: log one word for all.
func TestTheRecordingNodeLogsHowASessionWasProved(t *testing.T) {
	logs := &lockedLog{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.opens = &opener{answer: openedAt} })
		for want, proof := range map[string]iamdomain.SessionProof{
			"password":  {Password: "c-1", Factor: "c-app"},
			"issuer":    {Issuer: "blind", VouchedAt: &iamdomain.Counters{Epoch: 3}},
			"continued": {Continues: &iamdomain.Counters{Epoch: 3}, Factor: "c-app"},
		} {
			in, before := aSignIn, len(logs.String())
			in.Proof = proof
			if _, err := f.client.Opens().Session(t.Context(), janeHerself, in); err != nil {
				t.Fatal(err)
			}
			line := logs.String()[before:]
			if !strings.Contains(line, "identity_session_opened_for_a_node") || !strings.Contains(line, "proved_by="+want+" ") {
				t.Errorf("a session proved by %s was logged as %q", want, line)
			}
		}
	})
}

// A SIGN-IN'S WRITE NAMING NOBODY IS ASKED OF NOBODY. Mutation: drop
// refusedBeforeAsking from either.
func TestASignInsWriteNamesWhoMadeIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		run := &opener{answer: openedAt}
		f.nodes["data-a"].set(func(n *fakeNode) { n.opens = run })
		_, openErr := f.client.Opens().Session(t.Context(), iamdomain.Author{}, aSignIn)
		_, spendErr := f.client.Opens().SecondFactor(t.Context(), iamdomain.Author{}, aCode)
		opened, spent := run.ran()
		if openErr == nil || spendErr == nil || len(opened)+len(spent) != 0 {
			t.Errorf("writes naming nobody = %v and %v, and %d ran; want both refused here",
				openErr, spendErr, len(opened)+len(spent))
		}
	})
}

// A NODE THAT CAN'T TAKE A SIGN-IN'S WRITE LEAVES IT TO THE NEXT: its rows don't
// hold the person yet, or it holds a record it can't read, or publishes nothing.
// What was decided about the sign-in is every node's answer, and one that may have
// a record behind it is never made a second time elsewhere.
//
// Mutation: answer either write's error as it came.
func TestASignInsWriteMovesOnFromANodeThatCannotMakeIt(t *testing.T) {
	t.Parallel()
	at := statelog.Position{Stream: identityStream, Seq: 9}
	for name, tc := range map[string]struct {
		err   error
		none  bool
		moves bool
	}{
		"rows without the person": {err: &statelog.Unavailable{Reason: statelog.ReasonBehind}, moves: true},
		"a record it can't read":  {err: &statelog.Unavailable{Reason: statelog.ReasonDeferred}, moves: true},
		"evicted":                 {err: &statelog.Unavailable{Reason: statelog.ReasonEvicted}, moves: true},
		"publishes nothing":       {none: true, moves: true},
		"the proof is over":       {err: iamdomain.ErrProofOver},
		"the code was used":       {err: iamdomain.ErrFactorSpent},
		"a copy of its own":       {err: iamdomain.ErrCollapsed},
		"the person is removed":   {err: &statelog.Unavailable{Reason: statelog.ReasonDeleted}},
		"a record in doubt":       {err: &statelog.Unavailable{Reason: statelog.ReasonEvicted, Position: at}},
	} {
		for what, ask := range map[string]func(context.Context, *Router) error{
			"open": func(ctx context.Context, r *Router) error {
				_, err := r.Opens().Session(ctx, janeHerself, aSignIn)
				return err
			},
			"spend": func(ctx context.Context, r *Router) error {
				_, err := r.Opens().SecondFactor(ctx, janeHerself, aCode)
				return err
			},
		} {
			t.Run(what+", "+name, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					f := newFleet(t, "data-a", "data-b")
					_, first := f.first(t, f.client)
					next := &opener{answer: openedAt}
					first.set(func(n *fakeNode) {
						if !tc.none {
							n.opens = &opener{err: tc.err}
						}
					})
					f.other(first).set(func(n *fakeNode) { n.opens = next })
					err := ask(t.Context(), f.client)
					opened, spent := next.ran()
					if moved := len(opened)+len(spent) == 1; moved != tc.moves {
						t.Fatalf("the next node was asked = %v, want %v (%v)", moved, tc.moves, err)
					}
					if tc.moves && err != nil {
						t.Errorf("%v, want the next node's answer", err)
					}
					if !tc.moves && err == nil {
						t.Error("answered as made, want the first node's own refusal")
					}
				})
			})
		}
	}
}

// EVERY WRITE OF THE WAY IN HAS THE SAME SHORT WAIT, though the person's request
// has a deadline of its own. Mutation: drop the attempt from byTheWayIn.
func TestEveryWriteOfTheWayInWaitsAlike(t *testing.T) {
	t.Parallel()
	for name, spec := range registry {
		if spec.origin != originWayIn {
			continue
		}
		if spec.attempt == nil || spec.attempt(nil, Production()) != WayInAttempt {
			t.Errorf("%s waits something else than %s on one node", name, WayInAttempt)
		}
	}
}
