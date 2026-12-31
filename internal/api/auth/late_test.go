package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// readFunc is a body read by a function.
type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// WHAT SOMEBODY HOLDS BACK IS NOT DONE ONCE THEY ARE SIGNED OUT: a body that comes in late has
// its request decided again as it ends, by everything that decides a request. One sent in
// one go is decided once. ON AN ANSWER OF ITS OWN, each time: what open connections share
// may be from before they were signed out.
//
// Mutations: decide it once; act where nobody can tell; act for a seat that is gone; decide
// again whatever came in at once; share the open connections' answer.
func TestARequestWhoseBodyComesInLateIsDecidedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		heldBack  time.Duration
		meanwhile func(s *signedIn)
		want      int
		code      httpjson.Code
	}{
		{"sent in one go", 0, func(s *signedIn) { s.dir.err = errors.New("the rows are read again") }, http.StatusOK, ""},
		{"held back, and nothing has changed", 20 * time.Second, func(*signedIn) {}, http.StatusOK, ""},
		{"held back until they were signed out", 20 * time.Second,
			func(s *signedIn) { s.dir.identity.Session.Ended = true }, http.StatusUnauthorized, httpjson.CodeInvalidToken},
		{"held back until nobody can tell", 20 * time.Second,
			func(s *signedIn) { s.dir.err = errors.New("the rows can't be read") }, http.StatusServiceUnavailable,
			httpjson.CodeIdentityUnavailable},
		{"held back until their seat was gone", 20 * time.Second,
			func(s *signedIn) { s.chart.seats = map[string]session.Seat{} }, http.StatusForbidden, httpjson.CodeSeatUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newSignedIn(t)
				acted := false
				act := s.guard().Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, err := httpjson.ReadBody(w, r, 1<<10)
					if err != nil {
						httpjson.Refuse(w, err)
						return
					}
					if string(raw) != `{"name":"x"}` {
						t.Errorf("the body reads %q", raw)
					}
					acted = true
				}))
				sent := false
				r := httptest.NewRequest(http.MethodPost, "/config", readFunc(func(p []byte) (int, error) {
					if sent {
						return 0, io.EOF
					}
					sent = true
					time.Sleep(tc.heldBack)
					tc.meanwhile(s)
					return copy(p, `{"name":"x"}`), nil
				}))
				r.Header.Set("Origin", "http://127.0.0.1:8000")
				s.withCookie(r)
				rec := httptest.NewRecorder()
				act.ServeHTTP(rec, r)
				var said struct {
					Error httpjson.Code `json:"error"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &said)
				if rec.Code != tc.want || said.Error != tc.code || acted != (tc.want == http.StatusOK) {
					t.Errorf("answered %d %q, acted %v; want %d %q", rec.Code, said.Error, acted, tc.want, tc.code)
				}
				if slices.Contains(s.dir.shares, true) {
					t.Errorf("it was decided on what open connections share: %v", s.dir.shares)
				}
			})
		})
	}
}

// A BODY THAT IS REFUSED IS NEVER WHOLE, for whoever reads as many bytes as were declared and
// no more either, however often they ask.
//
// Mutations: hand over the last bytes with the refusal; refuse once.
func TestABodyThatIsRefusedLateIsNeverWhole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newSignedIn(t)
		r := httptest.NewRequest(http.MethodPost, "/config", iotest.DataErrReader(strings.NewReader("four")))
		r.Header.Set("Origin", "http://127.0.0.1:8000")
		s.withCookie(r)
		s.guard().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			time.Sleep(20 * time.Second)
			s.dir.identity.Session.Ended = true
			for range 2 {
				if n, err := io.ReadFull(r.Body, make([]byte, 4)); err == nil || errors.Is(err, io.EOF) {
					t.Errorf("signed out, they had %d bytes of 4 taken (%v)", n, err)
				}
			}
		})).ServeHTTP(httptest.NewRecorder(), r)
	})
}

// WHAT ASK CREWLET IS TO DO IS DECIDED ONCE, since its grant is good for that: a route that
// takes its time before it reads what was approved still does it.
//
// Mutation: decide it again as its body is read.
func TestWhatAskCrewletDoesIsDecidedOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newAssistRig(t)
		to := auth.NewDispatcher(rig.d)
		if err := to.Bind(rig.guard.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(20 * time.Second)
			if _, err := httpjson.ReadBody(w, r, 1<<10); err != nil {
				httpjson.Refuse(w, err)
			}
		}))); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		call := exec.Request{Method: http.MethodPost, Path: "/operator/act/update_work_item",
			Body: []byte(`{"args":{"key":"ENG-1"}}`), IdempotencyKey: "op-1"}
		resp, err := to.Do(t.Context(), rig.mustDerive(execRequest(call)), call)
		if err != nil || resp.Status != http.StatusOK {
			t.Errorf("what was approved is answered %d %s (%v), want it done", resp.Status, resp.Body, err)
		}
	})
}

// WHATEVER TOOK ITS TIME ASKS ONCE MORE BEFORE IT KEEPS WHAT A REQUEST BROUGHT, and answers
// with the refusal that the request would get now. For one of Ask Crewlet's the question is
// whom it asks for: its grant was used up as it was let in.
//
// Mutations: let everybody in; answer nothing; ask by the grant again; ask nothing for it; go
// by the grant's person whoever the session is now.
func TestARequestIsAskedAboutAgainBeforeWhatItBroughtIsKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		browser   func(s *signedIn)
		assistant func(s *standings)
		want      int
		code      httpjson.Code
	}{
		"nothing has changed": {func(*signedIn) {}, func(*standings) {}, http.StatusOK, ""},
		"signed out": {func(s *signedIn) { s.dir.identity.Session.Ended = true }, func(s *standings) { s.live = false },
			http.StatusUnauthorized, httpjson.CodeInvalidToken},
		"nobody can tell": {func(s *signedIn) { s.dir.err = errors.New("the rows can't be read") },
			func(s *standings) { s.err = errors.New("the rows can't be read") }, http.StatusServiceUnavailable, httpjson.CodeIdentityUnavailable},
		"their seat is gone": {func(s *signedIn) { s.chart.seats = map[string]session.Seat{} }, nil, http.StatusForbidden,
			httpjson.CodeSeatUnavailable},
		"another person's now": {nil, func(s *standings) { s.owner = "018f3a9c-0000-7000-8000-0000000000bb" },
			http.StatusUnauthorized, httpjson.CodeInvalidToken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAssistRig(t)
			kept := false
			rig.answerOf = func(w http.ResponseWriter, r *http.Request) {
				rig.st.mu.Lock()
				if _, assisted := auth.AssistOf(r.Context()); assisted {
					tc.assistant(rig.st)
				} else {
					tc.browser(rig.signedIn)
				}
				rig.st.mu.Unlock()
				kept = auth.StillIn(w, r)
			}
			check := func(who string, status int, body []byte) {
				t.Helper()
				if kept != (tc.want == http.StatusOK) || status != tc.want || !strings.Contains(string(body), string(tc.code)) {
					t.Errorf("%s: kept = %v and answered %d %s, want %d %s", who, kept, status, body, tc.want, tc.code)
				}
			}
			if tc.assistant != nil {
				call := exec.Request{Method: http.MethodPost, Path: "/operator/act/update_work_item",
					Body: []byte(`{"args":{"key":"ENG-1"}}`), IdempotencyKey: "op-1"}
				resp := rig.do(rig.mustDerive(execRequest(call)), call)
				check("Ask Crewlet", resp.Status, resp.Body)
			}
			if tc.browser != nil {
				r := httptest.NewRequest(http.MethodPost, "/config", nil)
				r.Header.Set("Origin", "http://127.0.0.1:8000")
				rig.withCookie(r)
				rec := httptest.NewRecorder()
				rig.handler.ServeHTTP(rec, r)
				check("a browser", rec.Code, rec.Body.Bytes())
			}
		})
	}
}

// WHAT ANSWERS IN WORDS OF ITS OWN, AS A PUSH DOES, IS TOLD WHETHER WHOEVER SENT IT IS STILL LET
// IN, and why not in a sentence that git prints. IT ASKS IN TIME OF ITS OWN: what goes on once
// its client has left is theirs all the same.
//
// Mutations: a seat that is gone is none; what nobody can tell has ended; ask in the request's time.
func TestAPushIsToldWhetherItsPusherIsStillLetIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(s *signedIn)
		says      string
		unsure    bool
	}{
		"nothing has changed": {func(*signedIn) {}, "", false},
		"signed out":          {func(s *signedIn) { s.dir.identity.Session.Ended = true }, "has ended meanwhile", false},
		"their seat is gone":  {func(s *signedIn) { s.chart.seats = map[string]session.Seat{} }, sessionSeat, false},
		"nobody can tell":     {func(s *signedIn) { s.dir.err = errors.New("the rows can't be read") }, "", true},
	} {
		for _, left := range []bool{false, true} {
			s, said, unsure, asked := newSignedIn(t), "", false, false
			sent, leave := context.WithCancel(t.Context())
			r := httptest.NewRequestWithContext(sent, http.MethodPost, "/git/api.git/git-receive-pack", nil)
			r.Header.Set("Origin", "http://127.0.0.1:8000")
			s.withCookie(r)
			s.guard().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				tc.meanwhile(s)
				if left {
					leave()
				}
				asked = true
				if ended := auth.StillLetIn(context.WithoutCancel(r.Context())); ended != nil {
					unsure = ended.Refusal == nil
					if !unsure {
						said = ended.Refusal.Detail
					}
				}
			})).ServeHTTP(httptest.NewRecorder(), r)
			leave()
			if !asked || !strings.Contains(said, tc.says) || (said == "") != (tc.says == "") || unsure != tc.unsure {
				t.Errorf("%s, its client gone %t: a push is told %q, unsure %t, want %q, unsure %t", name, left, said, unsure, tc.says, tc.unsure)
			}
		}
	}
}
