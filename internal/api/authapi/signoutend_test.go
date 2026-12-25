package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/statelog"
)

// signOutEnder is what a case's sign-outs write through, apart from the node's
// own writer: it answers each session as the case says and keeps what it ran.
type signOutEnder struct {
	mu      sync.Mutex
	answer  func(ctx context.Context, lineage string) (statelog.Result, error)
	closed  []string
	revoked []string
	as      []string
}

func (e *signOutEnder) CloseSession(ctx context.Context, lineage, _, _, _ string) (statelog.Result, error) {
	e.mu.Lock()
	e.closed = append(e.closed, lineage)
	e.mu.Unlock()
	return e.answer(ctx, lineage)
}

func (e *signOutEnder) Revoke(ctx context.Context, person, _, _ string) (statelog.Result, error) {
	e.mu.Lock()
	e.revoked = append(e.revoked, person)
	e.mu.Unlock()
	return e.answer(ctx, "")
}

func (e *signOutEnder) asPerson(p iam.Principal) authapi.Ender {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.as = append(e.as, p.ID.String())
	return e
}

// signOutRig is [newSignInRig] whose sign-outs write through ender and whose
// rows hold every session live.
func signOutRig(t *testing.T, ender *signOutEnder) *signInRig {
	t.Helper()
	var r *signInRig
	r = newSignInRigWith(t, func(o *authapi.Options) {
		o.Ends, o.EndsFor = ender, ender.asPerson
		o.Sessions = rowsFunc(func() session.Identity {
			return session.Identity{Applied: ^uint64(0) >> 1, Generation: 2,
				Session: session.LineageRow{Found: true, Epoch: 3},
				Person: session.PersonRow{Found: true, Epoch: 3, Stage: r.estate.person.Stage,
					Login: r.estate.person.Login}}
		})
	})
	return r
}

// heldCookie is a live session's cookie under name, and its lineage.
func (r *signInRig) heldCookie(t *testing.T, name string) (*http.Cookie, string) {
	t.Helper()
	signer, err := session.New(session.Options{
		Material: runtoken.Material{ActiveID: "k1",
			Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}}},
		Clock: fleettime.New(func() time.Time { return clock }, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	lineage := uuid.Must(uuid.NewV7())
	millis := clock.Add(-time.Hour).UnixMilli()
	for i := range 6 {
		lineage[i] = byte(millis >> (8 * (5 - i)))
	}
	value, err := signer.Mint(session.Mint{Lineage: lineage, Person: r.estate.person.ID,
		StartPosition: 1, Epoch: 3, Generation: 2, SignedInAt: fleettime.StoredStarted(clock),
		AbsoluteExpiresAt: fleettime.StoredDeadline(clock.Add(time.Hour))})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: name, Value: value}, lineage.String()
}

// logout posts a sign-out holding cookies and answers what it said of the
// session, having checked that the browser was signed out whatever that is.
func (r *signInRig) logout(ctx context.Context, t *testing.T, cookies ...*http.Cookie) authapi.SessionEnd {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/logout", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	mux := http.NewServeMux()
	r.svc.Routes(mux)
	mux.ServeHTTP(rec, req)
	var said struct{ Status, Session string }
	if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil || rec.Code != http.StatusOK ||
		said.Status != "signed out" {
		t.Fatalf("the sign-out answered %d %s, want 200 and signed out", rec.Code, rec.Body)
	}
	if !slices.ContainsFunc(rec.Result().Cookies(), func(c *http.Cookie) bool {
		return c.Name == session.CookieBaseName && c.MaxAge < 0
	}) {
		t.Error("the browser still holds its cookie")
	}
	return authapi.SessionEnd(said.Session)
}

// A SIGN-OUT SAYS WHAT BECAME OF THE SESSION, and never "ended" of one that may
// still run: ended, not ended, or not known. The browser is signed out in each.
//
// Mutations: answer "ended" whatever the close said, and seven cases are wrong;
// read any refusal as "not ended", and the ones a record may stand behind are.
func TestASignOutSaysWhatBecameOfTheSession(t *testing.T) {
	t.Parallel()
	at := statelog.Position{Stream: "crewlet.iam", Seq: 9}
	for name, tc := range map[string]struct {
		outcome statelog.Outcome
		err     error
		want    authapi.SessionEnd
	}{
		"applied":            {outcome: statelog.OutcomeApplied, want: authapi.SessionOver},
		"pending":            {outcome: statelog.OutcomePending, want: authapi.SessionOver},
		"already ended":      {err: iamdomain.ErrSessionEnded, want: authapi.SessionOver},
		"its person removed": {err: &statelog.Unavailable{Reason: statelog.ReasonDeleted}, want: authapi.SessionOver},
		"answer lost":        {outcome: statelog.OutcomeUnknown, want: authapi.SessionEndUnknown},
		"behind":             {err: &statelog.Unavailable{Reason: statelog.ReasonBehind, Position: at}, want: authapi.SessionNotEnded},
		"evicted":            {err: &statelog.Unavailable{Reason: statelog.ReasonEvicted}, want: authapi.SessionNotEnded},
		"dropped at a gate":  {err: &statelog.Unavailable{Reason: statelog.ReasonEvicted, Position: at}, want: authapi.SessionEndUnknown},
		"its record dropped": {err: &statelog.Unavailable{Reason: statelog.ReasonEvicted, Position: at, Dropped: true}, want: authapi.SessionNotEnded},
		"lost the race":      {err: statelog.ErrConflict, want: authapi.SessionNotEnded},
		"refused for good":   {err: iamdomain.ErrRefused, want: authapi.SessionNotEnded},
		"out of time":        {err: context.DeadlineExceeded, want: authapi.SessionEndUnknown},
		"a fault":            {err: errors.New("the broker went away"), want: authapi.SessionEndUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signOutRig(t, &signOutEnder{answer: func(context.Context, string) (statelog.Result, error) {
				return statelog.Result{Outcome: tc.outcome}, tc.err
			}})
			cookie, _ := r.heldCookie(t, session.CookieBaseName)
			if got := r.logout(t.Context(), t, cookie); got != tc.want || !got.Valid() {
				t.Errorf("the session is said to be %q, want %q", got, tc.want)
			}
		})
	}
	r := signOutRig(t, &signOutEnder{})
	if got := r.logout(t.Context(), t); got != authapi.SessionOver {
		t.Errorf("a browser holding no session is told %q, want %q", got, authapi.SessionOver)
	}
}

// TWO COOKIES ARE ONE ANSWER, the one the person has to act on, whichever is
// read first. Mutation: answer the last session's end alone.
func TestASignOutOfTwoSessionsSaysTheWorseEnd(t *testing.T) {
	t.Parallel()
	over := func() (statelog.Result, error) { return statelog.Result{Outcome: statelog.OutcomeApplied}, nil }
	lost := func() (statelog.Result, error) { return statelog.Result{Outcome: statelog.OutcomeUnknown}, nil }
	refused := func() (statelog.Result, error) {
		return statelog.Result{}, &statelog.Unavailable{Reason: statelog.ReasonDeferred}
	}
	type end = func() (statelog.Result, error)
	for _, tc := range []struct {
		one, two end
		want     authapi.SessionEnd
	}{
		{over, over, authapi.SessionOver}, {over, lost, authapi.SessionEndUnknown},
		{over, refused, authapi.SessionNotEnded}, {lost, refused, authapi.SessionNotEnded},
	} {
		for _, pair := range [][2]end{{tc.one, tc.two}, {tc.two, tc.one}} {
			ender := &signOutEnder{}
			r := signOutRig(t, ender)
			host, first := r.heldCookie(t, session.HostCookieName)
			bare, second := r.heldCookie(t, session.CookieBaseName)
			ender.answer = func(_ context.Context, lineage string) (statelog.Result, error) {
				if lineage == first {
					return pair[0]()
				}
				return pair[1]()
			}
			if got := r.logout(t.Context(), t, host, bare); got != tc.want {
				t.Errorf("two sessions are said to be %q, want %q", got, tc.want)
			}
			if len(ender.closed) != 2 || !slices.Contains(ender.closed, second) {
				t.Errorf("the sign-out closed %v, want both %s and %s", ender.closed, first, second)
			}
		}
	}
}

// A WINDOW CLOSED AS ITS PERSON SIGNS OUT ENDS THE SESSION ALL THE SAME, and a
// store that answers nothing holds a sign-out fifteen seconds: with the cookie
// dropped only by the answer, a longer wait leaves the page signed in.
//
// Mutations: run the ends on the request's own context, and the closed window
// ends nothing; drop the timeout, and the second never answers.
func TestASignOutOutlivesItsWindowAndNotItsBound(t *testing.T) {
	t.Parallel()
	ender := &signOutEnder{answer: func(ctx context.Context, _ string) (statelog.Result, error) {
		return statelog.Result{Outcome: statelog.OutcomeApplied}, ctx.Err()
	}}
	r := signOutRig(t, ender)
	cookie, _ := r.heldCookie(t, session.CookieBaseName)
	gone, closeWindow := context.WithCancel(t.Context())
	closeWindow()
	if got := r.logout(gone, t, cookie); got != authapi.SessionOver {
		t.Errorf("a closed window's session is said to be %q, want %q", got, authapi.SessionOver)
	}

	ender.answer = func(ctx context.Context, _ string) (statelog.Result, error) {
		<-ctx.Done()
		return statelog.Result{}, ctx.Err()
	}
	synctest.Test(t, func(t *testing.T) {
		begun := time.Now()
		got := r.logout(context.Background(), t, cookie)
		if took := time.Since(begun); got != authapi.SessionEndUnknown || took != 15*time.Second {
			t.Errorf("with nothing answering: %q after %s, want %q after 15s", got, took, authapi.SessionEndUnknown)
		}
	})
}

// EVERY SIGN-OUT ENDS SESSIONS WHERE THEY CAN BE ENDED, AND A STEP-UP OR A
// SIGN-IN ONLY HERE: a named session and everything one person holds go through
// [authapi.Ender] as that person, and the session a step-up or a sign-in
// replaces is closed through this node's own writer, since the one opened in
// its place can only be opened here: an end that landed elsewhere would leave
// its person with neither.
//
// Mutations: end a named session, or everything, through Behalf; close a
// step-up's or a sign-in's through EndsFor.
func TestOnlyASignOutEndsASessionThroughAnotherNode(t *testing.T) {
	t.Parallel()
	const named = "0192f00d-0000-7000-8000-0000000000bb"
	posted := func(path string) func(*testing.T, *stepUpRig) *httptest.ResponseRecorder {
		return func(_ *testing.T, r *stepUpRig) *httptest.ResponseRecorder {
			return r.asPerson(http.MethodPost, path, "")
		}
	}
	for name, tc := range map[string]struct {
		post                 func(*testing.T, *stepUpRig) *httptest.ResponseRecorder
		closed, revoked, own int
	}{
		"a named session": {post: posted("/auth/logout/" + named), closed: 1},
		"everything":      {post: posted("/auth/logout/all"), revoked: 1},
		"a step-up": {own: 1, post: func(t *testing.T, r *stepUpRig) *httptest.ResponseRecorder {
			return r.stepUp(t)
		}},
		"a sign-in over it": {own: 1, post: func(t *testing.T, r *stepUpRig) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(
				`{"login":"jane.doe","password":"`+password+`","code":"`+appCode(t, clock)+`"}`))
			req.RemoteAddr = "203.0.113.9:4711"
			req.AddCookie(&http.Cookie{Name: session.HostCookieName, Value: r.cookie})
			rec := httptest.NewRecorder()
			mux := http.NewServeMux()
			r.svc.Routes(mux)
			mux.ServeHTTP(rec, req)
			return rec
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ender := &signOutEnder{answer: func(context.Context, string) (statelog.Result, error) {
				return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
			}}
			r := newStepUpRigWith(t, session.RowValid, func(o *authapi.Options) {
				o.Ends, o.EndsFor = ender, ender.asPerson
			}, false)
			r.estate.owner = r.estate.person.ID
			if rec := tc.post(t, r); rec.Code != http.StatusOK {
				t.Fatalf("status %d (%s)", rec.Code, rec.Body)
			}
			if len(ender.closed) != tc.closed || len(ender.revoked) != tc.revoked {
				t.Errorf("another node could be asked to close %v and revoke %v, want %d and %d",
					ender.closed, ender.revoked, tc.closed, tc.revoked)
			}
			if own := len(r.estate.closes) + len(r.estate.revokes); own != tc.own {
				t.Errorf("this node's own writer ended %d, want %d", own, tc.own)
			}
			for _, as := range ender.as {
				if as != r.estate.person.ID {
					t.Errorf("the end is written as %s, want the person's own %s", as, r.estate.person.ID)
				}
			}
		})
	}
}
