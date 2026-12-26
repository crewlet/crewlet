package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// answeredElsewhere is this node's directory while its own copy is out of
// service: a sign-in is looked up on another node's rows, and a read of its own
// fails the case.
type answeredElsewhere struct {
	*estate
	t   *testing.T
	err error
}

// lookedUpAt is where the rows another node answered on stood.
var lookedUpAt = statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 66}

func (d answeredElsewhere) PersonByLogin(context.Context, string) (iamdomain.Sighting, error) {
	d.t.Error("a copy out of service was read for who is signing in")
	return iamdomain.Sighting{}, errors.New("out of service")
}

func (d answeredElsewhere) SignIn(ctx context.Context, login, blind string) (iamdomain.SignIn, error) {
	if d.err != nil {
		return iamdomain.SignIn{}, d.err
	}
	found, err := d.estate.SignIn(ctx, login, blind)
	found.At, found.Elsewhere = lookedUpAt, true
	return found, err
}

// writtenElsewhere is another node's writer as a sign-in's writes reach it.
type writtenElsewhere struct {
	estate *estate
	mu     sync.Mutex
	as     []string
	spends []iamdomain.FactorSpend
	starts []iamdomain.SessionStart
	due    []time.Time
}

func (w *writtenElsewhere) asPerson(p iam.Principal) authapi.Opener {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.as = append(w.as, p.Login)
	return w
}

// note records when a write's context ends, zero for one that doesn't.
func (w *writtenElsewhere) note(ctx context.Context) {
	due, _ := ctx.Deadline()
	w.due = append(w.due, due)
}

func (w *writtenElsewhere) OpenSession(ctx context.Context, in iamdomain.SessionStart) (iamdomain.SessionOpened, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note(ctx)
	w.starts = append(w.starts, in)
	return iamdomain.SessionOpened{Epoch: 5, Generation: 1,
		Result: applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 71})}, nil
}

func (w *writtenElsewhere) SpendSecondFactor(ctx context.Context, in iamdomain.FactorSpend) (iamdomain.FactorSpent, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note(ctx)
	w.spends = append(w.spends, in)
	return iamdomain.FactorSpent{Result: applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 70})}, nil
}

// A SIGN-IN LOOKED UP ON ANOTHER NODE'S ROWS IS WRITTEN THROUGH ANOTHER NODE: the
// code's use, the session, and the end of the one it replaces, each by the person,
// judged on rows no older than the look-up's and inside one bound. This node's own
// writer is asked for nothing, a password at an older cost is left as it is, and
// the cookie carries what that node answered. A step-up goes the same way.
//
// Mutations: write any of the three here; drop After from the spend or the start;
// rewrite the password all the same; bound nothing.
func TestASignInLookedUpElsewhereIsWrittenThere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		does func(t *testing.T, replace func(*authapi.Options)) (*signInRig, *httptest.ResponseRecorder, bool)
	}{
		{"a sign-in", func(t *testing.T, replace func(*authapi.Options)) (*signInRig, *httptest.ResponseRecorder, bool) {
			r := newSignInRigWith(t, replace)
			storeVerifierAt(t, r.estate, cheaper)
			return r, r.signIn(t, "jane.doe", password, appCode(t, clock)), false
		}},
		{"a step-up", func(t *testing.T, replace func(*authapi.Options)) (*signInRig, *httptest.ResponseRecorder, bool) {
			r := newStepUpRigWith(t, session.RowValid, replace, false)
			storeVerifierAt(t, r.estate, cheaper)
			return r.signInRig, r.stepUp(t), true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				there := &writtenElsewhere{}
				ends := &signOutEnder{answer: func(context.Context, string) (statelog.Result, error) {
					return applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 69}), nil
				}}
				r, rec, replaces := tc.does(t, func(o *authapi.Options) {
					o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
					o.Elsewhere = there.asPerson
					o.Ends, o.EndsFor = ends, ends.asPerson
				})
				if rec.Code != http.StatusOK {
					t.Fatalf("answered %d %s", rec.Code, rec.Body)
				}
				r.svc.Stop(t.Context())
				if len(r.estate.starts)+len(r.estate.credentialOps)+r.estate.closeCalls != 0 {
					t.Errorf("this node's own writer opened %d, rewrote %d and closed %d, want nothing asked of it",
						len(r.estate.starts), len(r.estate.credentialOps), r.estate.closeCalls)
				}
				if len(there.spends) != 1 || len(there.starts) != 1 {
					t.Fatalf("the other node spent %d codes and opened %d sessions, want one each",
						len(there.spends), len(there.starts))
				}
				if there.spends[0].After != lookedUpAt || there.starts[0].After != lookedUpAt {
					t.Errorf("judged on rows from %v and %v, want both no older than %v",
						there.spends[0].After, there.starts[0].After, lookedUpAt)
				}
				if want := (iamdomain.SessionProof{Password: "pw", Factor: "app"}); there.starts[0].Proof != want {
					t.Errorf("the session states %+v, want %+v", there.starts[0].Proof, want)
				}
				if !reflect.DeepEqual(there.as, []string{"jane.doe", "jane.doe"}) {
					t.Errorf("written as %v, want the person twice", there.as)
				}
				if closed := len(ends.closed) == 1; closed != replaces {
					t.Errorf("closed %v, want the replaced session = %v", ends.closed, replaces)
				}
				// THE BUBBLE'S CLOCK HASN'T MOVED, so each bound is the whole one, exactly.
				for _, due := range there.due {
					if want := time.Now().Add(15 * time.Second); !due.Equal(want) {
						t.Errorf("a write ends at %s, want %s, fifteen seconds from the look-up", due, want)
					}
				}
			})
		})
	}
}

// WITH NO ROWS TO SIGN ANYBODY IN ON, EVERY LOGIN IS ANSWERED ALIKE: the right
// password, a wrong one, a login nobody holds and an address, one status, one body
// and one set of headers, saying it is this server. Nothing was checked, so
// nothing is counted, and nobody waits longer for it afterwards.
//
// Mutations: refuse it as a wrong password; count it.
func TestWithNoRowsEverySignInIsAnsweredAlike(t *testing.T) {
	t.Parallel()
	var dir answeredElsewhere
	r := newSignInRigWith(t, func(o *authapi.Options) {
		dir = answeredElsewhere{estate: o.Directory.(*estate), t: t, err: fmt.Errorf("no node: %w", authapi.ErrNoRows)}
		o.Directory = &dir
		o.Elsewhere = (&writtenElsewhere{}).asPerson
	})
	passwordOnly(r.estate)
	var first *httptest.ResponseRecorder
	for _, try := range []struct{ login, password string }{
		{"jane.doe", password}, {"jane.doe", "not-the-passphrase"}, {"nobody.here", password},
		{"jane@example.com", password}, {"jane.doe", password}, {"jane.doe", password},
	} {
		rec := r.signIn(t, try.login, try.password, "")
		if first == nil {
			first = rec
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != first.Body.String() ||
			!reflect.DeepEqual(rec.Header(), first.Header()) {
			t.Errorf("%s answered %d %s %v, want 503 as every login: %s %v", try.login, rec.Code,
				rec.Body, rec.Header(), first.Body, first.Header())
		}
	}
	var said struct{ Error, Detail string }
	if err := json.Unmarshal(first.Body.Bytes(), &said); err != nil || said.Error != string(httpjson.CodeUnavailable) ||
		!strings.Contains(said.Detail, "This server can't sign anyone in right now") || first.Header().Get("Retry-After") == "" {
		t.Errorf("the answer says %+v (Retry-After %q), want that it is this server and when to come back",
			said, first.Header().Get("Retry-After"))
	}
	if _, failures := r.audit.snapshot(); len(failures) != 0 {
		t.Errorf("counted %+v for this server's own trouble", failures)
	}
	dir.err = nil
	if rec := r.signIn(t, "jane.doe", password, ""); rec.Code != http.StatusOK {
		t.Errorf("once a node answers the right password is answered %d %s", rec.Code, rec.Body)
	}
}

// A SIGN-IN NO ROWS ANSWER SPENDS THE DERIVATION every other one spends, and gives
// up its place when its request goes away. Mutation: answer before the decoy.
func TestASignInWithNoRowsWaitsForTheVerifyCap(t *testing.T) {
	t.Parallel()
	hasher := credential.NewHasher(cheap, 1)
	mux := http.NewServeMux()
	buildWith(t, bootstrapFor(t), func(o *authapi.Options) {
		o.Hasher = hasher
		o.Directory = answeredElsewhere{t: t, err: authapi.ErrNoRows}
	}).Routes(mux)
	release, err := credential.HoldSlot(t.Context(), hasher)
	if err != nil {
		t.Fatal(err)
	}
	try := postFrom(t.Context(), mux, "/auth/login", "198.51.100.7",
		map[string]string{"login": "jane.doe", "password": password}, nil)
	if try.answered(200 * time.Millisecond) {
		t.Errorf("answered %d %s with the verify cap held: it spent no derivation", try.rec.Code, try.rec.Body)
	}
	release()
	if !try.answered(30*time.Second) || try.rec.Code != http.StatusServiceUnavailable {
		t.Errorf("with the cap free it answered %d %s, want 503", try.rec.Code, try.rec.Body)
	}
}
