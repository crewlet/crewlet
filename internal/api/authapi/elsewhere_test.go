package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	estatenode "github.com/crewlet/crewlet/internal/estate"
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

// lookedUpThrough is the same rows as a sign-in through the issuer is told of them.
var lookedUpThrough = iamdomain.Through{At: lookedUpAt, KeyedTo: time.Unix(1000, 0).UTC()}

func (d answeredElsewhere) SignInByIssuer(ctx context.Context, blind string, from iamdomain.Through) (
	iamdomain.IssuerSignIn, error) {

	if d.err != nil {
		return iamdomain.IssuerSignIn{}, d.err
	}
	found, err := d.estate.SignInByIssuer(ctx, blind, from)
	found.Through, found.Elsewhere = lookedUpThrough, true
	return found.Narrowed(), err
}

// goesOut is this node's directory, in service until out is set.
type goesOut struct {
	answeredElsewhere
	out *atomic.Bool
}

func (d goesOut) PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error) {
	if d.out.Load() {
		return d.answeredElsewhere.PersonByLogin(ctx, login)
	}
	return d.estate.PersonByLogin(ctx, login)
}

func (d goesOut) SignIn(ctx context.Context, login, blind string) (iamdomain.SignIn, error) {
	if d.out.Load() {
		return d.answeredElsewhere.SignIn(ctx, login, blind)
	}
	return d.estate.SignIn(ctx, login, blind)
}

func (d goesOut) SignInByIssuer(ctx context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error) {
	if d.out.Load() {
		return d.answeredElsewhere.SignInByIssuer(ctx, blind, from)
	}
	return d.estate.SignInByIssuer(ctx, blind, from)
}

// writtenElsewhere is another node's writer as a sign-in's writes reach it, refusing a
// session a real one would not open for another node ([estatenode.ProvedElsewhere]).
type writtenElsewhere struct {
	mu     sync.Mutex
	as     []string
	spends []iamdomain.FactorSpend
	starts []iamdomain.SessionStart
	closes []string
	due    []time.Time

	// link is the issuer's account a session's person is linked to there.
	link string

	// log, where set, is the company's one identity log: what is opened and closed
	// there is on this node's rows too.
	log *estate

	// closeErr and openErr are what a close and an open are refused with.
	closeErr, openErr error
	// unsure and openUnsure are a close and an open nobody can say landed.
	unsure, openUnsure bool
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
	if w.openErr != nil {
		return iamdomain.SessionOpened{}, w.openErr
	}
	if _, err := estatenode.ProvedElsewhere(in); err != nil {
		return iamdomain.SessionOpened{}, err
	}
	if w.openUnsure {
		return iamdomain.SessionOpened{Result: statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: in.OpID}}, nil
	}
	w.starts = append(w.starts, in)
	if w.log != nil {
		return w.log.OpenSession(ctx, in)
	}
	return iamdomain.SessionOpened{Epoch: 5, Generation: 1, IssuerLink: w.link,
		Result: applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 71})}, nil
}

func (w *writtenElsewhere) SpendSecondFactor(ctx context.Context, in iamdomain.FactorSpend) (iamdomain.FactorSpent, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note(ctx)
	w.spends = append(w.spends, in)
	return iamdomain.FactorSpent{Result: applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 70})}, nil
}

func (w *writtenElsewhere) CloseSession(ctx context.Context, lineage, person, reason, opID string) (statelog.Result, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note(ctx)
	if w.closeErr != nil {
		return statelog.Result{}, w.closeErr
	}
	if w.unsure {
		return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: opID}, nil
	}
	w.closes = append(w.closes, lineage)
	if w.log != nil {
		return w.log.CloseSession(ctx, lineage, person, reason, opID)
	}
	return applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 69}), nil
}

// noEnder is a sign-out's writer in a case that ends nothing through one: it may
// end a session here, where a step-up's end is the other node's or nobody's.
func noEnder(t *testing.T) *signOutEnder {
	return &signOutEnder{answer: func(context.Context, string) (statelog.Result, error) {
		t.Error("the replaced session's end was asked of what may end it on this node")
		return statelog.Result{}, errors.New("not asked for")
	}}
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
				ends := noEnder(t)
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
				want := []string{"jane.doe", "jane.doe"}
				if replaces {
					want = append(want, "jane.doe")
				}
				if !reflect.DeepEqual(there.as, want) {
					t.Errorf("written as %v, want the person for each of %d writes", there.as, len(want))
				}
				if closed := len(there.closes) == 1; closed != replaces {
					t.Errorf("closed %v, want the replaced session = %v", there.closes, replaces)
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

// A STEP-UP NO OTHER NODE CAN FINISH IS THIS SERVER'S TROUBLE: a 503, no new cookie,
// nothing written here and no try counted. Refused at the end of the session it
// replaces, or that end being one nobody can confirm, it opens none; refused at the
// open, or by nobody who can confirm it, that session is over: its cookie is
// taken back, and the person is told to sign in again, never to try again.
//
// Mutations: end the replaced session through what may end it on this node; open
// beside an end nobody can confirm; answer the open as any other write; leave the
// browser the cookie of a session that is over.
func TestAStepUpNoOtherNodeFinishesOpensNothing(t *testing.T) {
	t.Parallel()
	none := errors.New("no data node took it")
	for name, there := range map[string]*writtenElsewhere{
		"no node ends the old session":             {closeErr: none},
		"nobody can say the old session ended":     {unsure: true},
		"a node ends it, and none opens a new one": {openErr: none},
		"nobody can say the new one opened":        {openUnsure: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ends := noEnder(t)
			r := newStepUpRigWith(t, session.RowValid, func(o *authapi.Options) {
				o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
				o.Elsewhere = there.asPerson
				o.Ends, o.EndsFor = ends, ends.asPerson
			}, false)
			rec := r.stepUp(t)
			over := there.openErr != nil || there.openUnsure
			left := rec.Result().Cookies()
			taken := len(left) != 0 && !slices.ContainsFunc(left, func(c *http.Cookie) bool { return c.MaxAge >= 0 })
			if rec.Code != http.StatusServiceUnavailable || taken != over || !over && len(left) != 0 {
				t.Errorf("answered %d %s with cookies %v, the old session over: %t", rec.Code, rec.Body, left, over)
			}
			if len(there.starts) != 0 || len(there.closes) != 0 != over {
				t.Errorf("elsewhere it opened %v and closed %v", there.starts, there.closes)
			}
			var said struct{ Detail string }
			if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil ||
				strings.Contains(said.Detail, "Sign in again") != over || strings.Contains(said.Detail, "ry again") == over {
				t.Errorf("said %s (%v) with the old session over: %t", rec.Body, err, over)
			}
			if len(r.estate.starts)+r.estate.closeCalls != 0 {
				t.Errorf("this node opened %d and closed %d, want neither", len(r.estate.starts), r.estate.closeCalls)
			}
			if _, failures := r.audit.snapshot(); len(failures) != 0 {
				t.Errorf("counted %+v for a right password", failures)
			}
		})
	}
}

// A SESSION AN ISSUER'S SIGN-IN OPENED IS CONFIRMED THROUGH ANOTHER NODE BY THE CODE
// ALONE: the code's use, the old session's end and the new one, which is still the
// issuer's and says what it continues: the counters the old one was opened at.
//
// Mutations: let another node open it on the factor alone, or on the counters looked
// up; open it here; drop After.
func TestAnIssuersSessionIsConfirmedElsewhere(t *testing.T) {
	t.Parallel()
	there := &writtenElsewhere{}
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
		o.Elsewhere = there.asPerson
	})
	cookie := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
	replaced := r.estate.starts[len(r.estate.starts)-1]
	before := r.here()
	rec := r.post(t, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d %s", rec.Code, rec.Body)
	}
	if len(there.spends) != 1 || len(there.starts) != 1 || !reflect.DeepEqual(there.closes, []string{replaced.Lineage}) {
		t.Fatalf("elsewhere it spent %d, closed %v and opened %d, want one each", len(there.spends), there.closes, len(there.starts))
	}
	if now := r.here(); now != before {
		t.Errorf("this node's own writer was asked for %d writes, want none", now-before)
	}
	opened := there.starts[0]
	if want := (iamdomain.SessionProof{Continues: &iamdomain.Counters{}, Factor: "app"}); !reflect.DeepEqual(opened.Proof, want) {
		t.Errorf("the session states %+v, want %+v", opened.Proof, want)
	}
	if opened.After != lookedUpAt || opened.IssuerSession != replaced.IssuerSession {
		t.Errorf("opened on rows from %v under %q, want %v and %q", opened.After, opened.IssuerSession, lookedUpAt,
			replaced.IssuerSession)
	}
	if !bearerOf(t, r, rec).Issuer {
		t.Error("the new session is not marked as the issuer's")
	}
}

// askedElsewhere is [answeredElsewhere] noting what each look-up is asked with.
type askedElsewhere struct {
	answeredElsewhere
	asked *[][2]string
}

func (d askedElsewhere) SignIn(ctx context.Context, login, blind string) (iamdomain.SignIn, error) {
	*d.asked = append(*d.asked, [2]string{login, blind})
	return d.answeredElsewhere.SignIn(ctx, login, blind)
}

// WHAT A PERSON TYPED STAYS ON THE NODE IT WAS TYPED ON, their login aside: neither
// the password nor the code is in anything a sign-in asks another node for, an
// address is asked about by its blind, and a recovery code by its stored digest.
// READ AS HANDED OVER, not off the wire: internal/engine reads a look-up's bytes.
//
// Mutation: ask with the address itself; spend the recovery code as typed.
func TestNoTypedSecretIsInWhatASignInAsks(t *testing.T) {
	t.Parallel()
	const address = "jane@example.com"
	there := &writtenElsewhere{}
	var asked [][2]string
	r := newSignInRigWith(t, func(o *authapi.Options) {
		o.Directory = askedElsewhere{asked: &asked,
			answeredElsewhere: answeredElsewhere{estate: o.Directory.(*estate), t: t}}
		o.Elsewhere = there.asPerson
	})
	app, recovery := appCode(t, clock), r.recovery[2]
	for _, code := range []string{app, recovery} {
		if rec := r.signIn(t, "jane.doe", password, code); rec.Code != http.StatusOK {
			t.Fatalf("a sign-in answered %d %s", rec.Code, rec.Body)
		}
	}
	r.signIn(t, address, password, app)
	if len(asked) != 3 || asked[2][0] != "" || asked[2][1] == "" || len(there.spends) != 2 || len(there.starts) != 2 {
		t.Fatalf("asked %v, spent %d and opened %d, want three look-ups, the last by a blind, and two sign-ins",
			asked, len(there.spends), len(there.starts))
	}
	sent, err := json.Marshal(map[string]any{"asked": asked, "spends": there.spends, "starts": there.starts})
	if err != nil {
		t.Fatal(err)
	}
	for what, typed := range map[string]string{"password": password, "app's code": app,
		"recovery code": recovery, "address": address} {
		if strings.Contains(string(sent), typed) {
			t.Errorf("the %s is in what was asked: %s", what, sent)
		}
	}
}

// WITH NO ROWS TO SIGN ANYBODY IN ON, EVERY LOGIN IS ANSWERED ALIKE: the right
// password, a wrong one, a login nobody holds, what can't be one and an address, one
// status, one body and one set of headers, saying it is this server. Nothing was checked, so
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
		{"a-perfectly-fine-passphrase", password}, {"correct horse battery", password},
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

// WHAT CAN'T BE A LOGIN IS REFUSED AS ONE NOBODY HOLDS where another node answers:
// one status, one body and one failed try each, whether or not this node holds
// every key a password is under. Mutation: answer it before the look-up.
func TestWhatCannotBeALoginIsRefusedAsOneNobodyHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keys   []string
		status int
	}{
		"every key held": {nil, http.StatusUnauthorized},
		"a key missing":  {[]string{lostKey}, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSignInRigWith(t, func(o *authapi.Options) {
				o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
				o.Elsewhere = (&writtenElsewhere{}).asPerson
			})
			r.estate.passwordKeys = tc.keys
			nobody := r.signIn(t, "nobody.here", password, "")
			for i, typed := range []string{"a-perfectly-fine-passphrase", "correct horse battery"} {
				rec := r.signIn(t, typed, password, "")
				if rec.Code != tc.status || rec.Code != nobody.Code || rec.Body.String() != nobody.Body.String() ||
					!reflect.DeepEqual(rec.Header(), nobody.Header()) {
					t.Errorf("%q answered %d %s %v, want %d as a login nobody holds: %s %v", typed, rec.Code,
						rec.Body, rec.Header(), tc.status, nobody.Body, nobody.Header())
				}
				if _, failures := r.audit.snapshot(); len(failures) != i+2 {
					t.Errorf("after %q %d tries are counted, want %d", typed, len(failures), i+2)
				}
			}
		})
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
