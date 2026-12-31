package auth_test

import (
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

// A PUSH IS TOLD AS IT LANDS WHETHER WHOEVER SENT IT IS STILL LET IN, and why not in a sentence
// that git prints. Whatever else asks is told nothing: its body does that.
//
// Mutations: a seat that is gone is none; what nobody can tell has ended.
func TestAPushIsToldWhetherItsPusherIsStillLetIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		path      string
		meanwhile func(s *signedIn)
		says      string
		unsure    bool
	}{
		{"nothing has changed", "/git/api.git/git-receive-pack", func(*signedIn) {}, "", false},
		{"signed out", "/git/api.git/git-receive-pack", func(s *signedIn) { s.dir.identity.Session.Ended = true },
			"has ended meanwhile", false},
		{"their seat is gone", "/git/api.git/git-receive-pack", func(s *signedIn) { s.chart.seats = map[string]session.Seat{} },
			sessionSeat, false},
		{"nobody can tell", "/git/api.git/git-receive-pack", func(s *signedIn) { s.dir.err = errors.New("the rows can't be read") },
			"", true},
		{"no push", "/config", func(s *signedIn) { s.dir.identity.Session.Ended = true }, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSignedIn(t)
			var said string
			err := errors.New("nobody was let in")
			r := httptest.NewRequest(http.MethodPost, tc.path, nil)
			r.Header.Set("Origin", "http://127.0.0.1:8000")
			s.withCookie(r)
			s.guard().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				tc.meanwhile(s)
				said, err = auth.StillLetIn(r.Context())
			})).ServeHTTP(httptest.NewRecorder(), r)
			if !strings.Contains(said, tc.says) || (said == "") != (tc.says == "") || (err != nil) != tc.unsure {
				t.Errorf("a push is told %q (%v), want %q, unsure %v", said, err, tc.says, tc.unsure)
			}
		})
	}
}
