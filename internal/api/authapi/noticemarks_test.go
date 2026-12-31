package authapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// sinceNotice is long enough after a notice that whatever begins then surely began
// after it, whichever node stamped either: twice the error of each stamp.
const sinceNotice = 2*fleettime.WindowClockErr + time.Second

// marks is the fleet's marks as a case watches them: what runs before the nth read
// or a write, and which of them fail.
type marks struct {
	*memory.Fleet

	mu    sync.Mutex
	reads int

	// beforeRead runs ahead of read n, counted from one, and unread reports
	// whether read n fails.
	beforeRead func(n int)
	unread     func(n int) bool

	// beforeMark runs ahead of a write, and unmarked fails it.
	beforeMark func()
	unmarked   bool
}

func (m *marks) NoticeMark(ctx context.Context, key string) (fleettime.Happened, bool, error) {
	m.mu.Lock()
	m.reads++
	n := m.reads
	m.mu.Unlock()
	if m.beforeRead != nil {
		m.beforeRead(n)
	}
	if m.unread != nil && m.unread(n) {
		return fleettime.Happened{}, false, errors.New("the notices bucket is unreachable")
	}
	return m.Fleet.NoticeMark(ctx, key)
}

func (m *marks) MarkNotice(ctx context.Context, key string, at fleettime.Happened) error {
	if m.beforeMark != nil {
		m.beforeMark()
	}
	m.mu.Lock()
	unmarked := m.unmarked
	m.mu.Unlock()
	if unmarked {
		return errors.New("the notices bucket is unreachable")
	}
	return m.Fleet.MarkNotice(ctx, key, at)
}

func (m *marks) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

// marked is an issuer rig with its marks watched, dana's account linked.
func marked(t *testing.T, replace func(*authapi.Options)) (*issuerRig, *marks) {
	t.Helper()
	m := &marks{}
	r := newIssuerRig(t, func(o *authapi.Options) {
		m.Fleet = o.Marks.(*memory.Fleet)
		o.Marks = m
		if replace != nil {
			replace(o)
		}
	})
	return r, m
}

// held reports whether a response left the browser holding a session.
func held(rec *httptest.ResponseRecorder) bool {
	c := cookieOf(rec, session.HostCookieName)
	return c != nil && c.Value != ""
}

// stillOpen is every session the estate opened and nothing ended.
func (r *issuerRig) stillOpen() []string {
	closed := r.closedLineages()
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	var out []string
	for _, start := range r.estate.starts[r.estate.endedStarts:] {
		if !slices.Contains(closed, start.Lineage) {
			out = append(out, start.Lineage)
		}
	}
	return out
}

// away is a sign-in begun and answered by the issuer, its browser not back yet.
type away struct {
	query  url.Values
	flight string
	sid    string
}

func (r *issuerRig) goAway(t *testing.T, p oidctest.Person) away {
	t.Helper()
	where, flight := r.start(t, auth.PathAuthOIDCStart, "", "")
	back, err := r.issuer.Authorize(where, p)
	if err != nil || r.issuer.LastSessionID() == "" {
		t.Fatalf("authorize under the issuer's session %q: %v", r.issuer.LastSessionID(), err)
	}
	return away{query: url.Values{"code": {back.Code}, "state": {back.State}}, flight: flight,
		sid: r.issuer.LastSessionID()}
}

func (r *issuerRig) comeBack(t *testing.T, a away) *httptest.ResponseRecorder {
	t.Helper()
	return r.returned(t, a.query, a.flight, "")
}

// notices are the issuer's three, each about dana, as a case delivers it for the
// issuer's session sid.
var notices = []struct {
	name string
	send func(t *testing.T, r *issuerRig, sid string)
}{
	{"a logout of the session", func(t *testing.T, r *issuerRig, sid string) {
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sid, nil), http.StatusOK)
	}},
	{"a logout of the account", func(t *testing.T, r *issuerRig, _ string) {
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil), http.StatusOK)
	}},
	{"a disable of the account", func(t *testing.T, r *issuerRig, _ string) {
		r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
	}},
}

// deliver sends a notice that is to be answered want.
func (r *issuerRig) deliver(t *testing.T, path, token string, want int) {
	t.Helper()
	if rec := r.push(t, issuerSource, path, token); rec.Code != want {
		t.Errorf("the notice answered %d (%s), want %d", rec.Code, rec.Body, want)
	}
}

// AN ISSUER'S NOTICE ENDS A SIGN-IN STILL UNDER WAY, wherever it has got to when the
// notice comes: at the issuer, between its answer and the session's record, and
// between the record and the browser's cookie. The browser is left with none and
// every session that was recorded is closed. Mutations: leave out the read after the
// record, or both before it; mark after the log's end is read, or after the
// epoch moved.
func TestANoticeEndsASignInStillUnderWay(t *testing.T) {
	t.Parallel()
	for _, notice := range notices {
		for _, at := range []struct {
			name string
			// arrange delivers send at its moment, and the sign-in then returns.
			arrange func(r *issuerRig, m *marks, send func())
			// answered is whether the return itself refuses it, before the record.
			answered bool
		}{
			{"while the browser is at the issuer", func(_ *issuerRig, _ *marks, send func()) { send() }, true},
			{"as the session is recorded", func(r *issuerRig, _ *marks, send func()) {
				r.estate.recording = sync.OnceFunc(send)
			}, false},
			{"once the session is recorded", func(r *issuerRig, m *marks, send func()) {
				once := sync.OnceFunc(send)
				m.beforeRead = func(int) {
					if r.startCount() > 0 {
						once()
					}
				}
			}, false},
		} {
			t.Run(notice.name+", "+at.name, func(t *testing.T) {
				t.Parallel()
				r, m := marked(t, nil)
				r.link(t, dana)
				a := r.goAway(t, dana)
				at.arrange(r, m, func() { notice.send(t, r, a.sid) })
				rec := r.comeBack(t, a)
				if _, outcome := landedOn(t, rec); outcome != string(httpjson.CodeSignInRefused) || held(rec) {
					t.Errorf("landed naming %q, a session held: %v; want %s and none", outcome, held(rec),
						httpjson.CodeSignInRefused)
				}
				if open := r.stillOpen(); len(open) != 0 {
					t.Errorf("left %v open", open)
				}
				if recorded := r.startCount() > 0; recorded == at.answered {
					t.Errorf("a session was recorded: %v, want %v", recorded, !at.answered)
				}
			})
		}
	}
}

// A NOTICE AFTER THE SIGN-IN IS THROUGH finds its session as it always did, and
// refuses nothing.
func TestANoticeAfterTheSignInFindsItsSession(t *testing.T) {
	t.Parallel()
	for _, notice := range notices {
		t.Run(notice.name, func(t *testing.T) {
			t.Parallel()
			r, _ := marked(t, nil)
			r.link(t, dana)
			a := r.goAway(t, dana)
			if rec := r.comeBack(t, a); !held(rec) {
				t.Fatalf("the sign-in landed on %q with no session", rec.Header().Get("Location"))
			}
			notice.send(t, r, a.sid)
			if len(r.stillOpen()) != 0 && len(r.revoked()) == 0 {
				t.Errorf("left %v open and moved no epoch", r.stillOpen())
			}
		})
	}
}

// A SIGN-IN BEGUN SINCE THE NOTICE LIVES, one begun by it does not, and a second
// notice ends the one begun between the two: a mark orders sign-ins, it does not
// lock an account out. Mutation: keep the first mark, or refuse whoever a mark
// stands for.
func TestASignInBegunSinceTheNoticeLives(t *testing.T) {
	t.Parallel()
	for _, notice := range notices[1:] {
		t.Run(notice.name, func(t *testing.T) {
			t.Parallel()
			r, _ := marked(t, nil)
			r.link(t, dana)
			notice.send(t, r, "")
			r.advance(sinceNotice)
			since, between := r.goAway(t, dana), r.goAway(t, dana)
			if rec := r.comeBack(t, since); !held(rec) {
				t.Fatalf("a sign-in begun since landed on %q with no session", rec.Header().Get("Location"))
			}
			r.advance(sinceNotice)
			notice.send(t, r, "")
			if rec := r.comeBack(t, between); held(rec) {
				t.Error("a sign-in begun between two notices opened a session")
			}
		})
	}
}

// A LOGOUT THAT NAMES A SESSION ENDS THAT SESSION'S SIGN-IN ALONE, though it names
// the account beside it: the person's sign-in in another browser goes on. Mutation:
// mark the account too.
func TestALogoutOfOneSessionSparesAnothersSignIn(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, nil)
	r.link(t, dana)
	one, other := r.goAway(t, dana), r.goAway(t, dana)
	r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, one.sid, nil), http.StatusOK)
	if rec := r.comeBack(t, one); held(rec) {
		t.Error("the sign-in under the session that was signed out opened one here")
	}
	if rec := r.comeBack(t, other); !held(rec) {
		t.Errorf("the other browser's sign-in landed on %q with no session", rec.Header().Get("Location"))
	}
}

// AN ACCOUNT NOBODY HERE HOLDS YET IS MARKED TOO: an invitation being redeemed as it
// is disabled joins nobody. Mutations: mark once the person is found; leave out the
// read at the return.
func TestADisableEndsARedemptionUnderWay(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, invited)
	where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+
		invitationID+`","secret":"`+invitationSecret+`","login":"dana.lee","name":"Dana Lee"}}`, "")
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
	rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
	if _, outcome := landedOn(t, rec); outcome != string(httpjson.CodeSignInRefused) || held(rec) {
		t.Errorf("landed naming %q, a session held: %v; want %s and none", outcome, held(rec),
			httpjson.CodeSignInRefused)
	}
	if len(r.estate.redemptions) != 0 {
		t.Errorf("redeemed %+v, want the invitation left as it was", r.estate.redemptions)
	}
}

// A SIGN-IN HELD FOR ITS CODE IS OVER BEFORE THE CODE IS SPENT, and began when the
// person set out for the issuer, never when the code was asked: a notice between the
// two ends it. Mutations: stamp the factor flight afresh; read the marks after the
// code.
func TestANoticeEndsASignInHeldForItsCode(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, r *issuerRig, flight string) {
		t.Helper()
		rec := r.presentFactor(t, flight, appCode(t, r.clock()))
		if rec.Code != http.StatusUnauthorized || codeOf(t, rec) != string(httpjson.CodeSignInRefused) {
			t.Errorf("the code answered %d %s, want 401 %s", rec.Code, rec.Body, httpjson.CodeSignInRefused)
		}
		if len(r.estate.credentialOps) != 0 || r.startCount() != 0 {
			t.Errorf("used the code up %d times and recorded %d sessions, want neither",
				len(r.estate.credentialOps), r.startCount())
		}
	}
	for _, notice := range notices {
		t.Run(notice.name, func(t *testing.T) {
			t.Parallel()
			r := factorRig(t, config.IssuerFactorEveryone, false)
			a := r.goAway(t, dana)
			flight := factorFlightOf(r.comeBack(t, a))
			notice.send(t, r, a.sid)
			refused(t, r, flight)
		})
	}
	t.Run("a disable between the start and the question", func(t *testing.T) {
		t.Parallel()
		r := factorRig(t, config.IssuerFactorEveryone, false)
		a := r.goAway(t, dana)
		disabled := r.disableFor(t, dana, nil)
		r.advance(oidc.Skew + sinceNotice)
		flight := factorFlightOf(r.comeBack(t, a))
		r.advance(time.Minute)
		r.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusAccepted)
		refused(t, r, flight)
	})
}

// A MARK NOBODY CAN READ OPENS NOTHING. Before anything is recorded the person is
// told to try again and keeps what they have; once the session is recorded the read
// is asked again, for as long as a leader takes to be replaced, and only then is the
// session closed. Mutations: take an unread mark for none, at either read; give up on
// the first failure; leave the recorded session open.
func TestAnUnreadableMarkOpensNothing(t *testing.T) {
	t.Parallel()
	t.Run("at the return", func(t *testing.T) {
		t.Parallel()
		r, m := marked(t, nil)
		r.link(t, dana)
		m.unread = func(int) bool { return true }
		rec := r.signIn(t, dana)
		if _, outcome := landedOn(t, rec); outcome != "issuer_unavailable" || held(rec) || r.startCount() != 0 {
			t.Errorf("landed naming %q with %d sessions recorded, want issuer_unavailable and none",
				outcome, r.startCount())
		}
	})
	// The rest by password, as a person an account is linked to: its reads are of
	// the account's mark alone, one before the record and then the ones after it.
	linked := func(t *testing.T, m *marks) *signInRig {
		m.Fleet = memory.NewFleet()
		r := newSignInRigWith(t, func(o *authapi.Options) { o.Marks = m })
		passwordOnly(r.estate)
		r.estate.person.IssuerLink = "issuer:dana"
		return r
	}
	for _, tc := range []struct {
		name   string
		unread func(n int) bool
		code   int
		// opened and closed count the sessions recorded and closed.
		opened, closed int
	}{
		{"before the record", func(n int) bool { return n == 1 }, http.StatusServiceUnavailable, 0, 0},
		{"after the record, for a moment", func(n int) bool { return n > 1 && n < 10 }, http.StatusOK, 1, 0},
		{"after the record, for good", func(n int) bool { return n > 1 }, http.StatusServiceUnavailable, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := linked(t, &marks{unread: tc.unread})
				rec := r.signIn(t, "jane.doe", password, "")
				if rec.Code != tc.code || held(rec) != (tc.code == http.StatusOK) {
					t.Errorf("answered %d %s, a session held: %v; want %d", rec.Code, rec.Body, held(rec), tc.code)
				}
				if tc.code != http.StatusOK && rec.Header().Get("Retry-After") == "" {
					t.Error("the 503 names no wait")
				}
				if len(r.estate.starts) != tc.opened || len(r.estate.closes) != tc.closed {
					t.Errorf("recorded %d sessions and closed %d, want %d and %d", len(r.estate.starts),
						len(r.estate.closes), tc.opened, tc.closed)
				}
			})
		})
	}
}

// A SESSION OPENED ON ANOTHER NODE AND THEN REFUSED IS ENDED WHEREVER IT CAN BE, as
// a sign-out ends one: nobody holds it, so there is nothing to lose where only this
// node can. Its person's account crossed with their row, or no mark would be read.
//
// Mutation: end it through this node's own writer alone.
func TestASessionOpenedElsewhereAndRefusedIsEndedWhereItCanBe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		there := &writtenElsewhere{link: "issuer:dana"}
		ends := &signOutEnder{answer: func(context.Context, string) (statelog.Result, error) {
			return applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 69}), nil
		}}
		m := &marks{Fleet: memory.NewFleet(), unread: func(n int) bool { return n > 1 }}
		r := newSignInRigWith(t, func(o *authapi.Options) {
			o.Marks, o.Elsewhere = m, there.asPerson
			o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
			o.Ends, o.EndsFor = ends, ends.asPerson
		})
		passwordOnly(r.estate)
		r.estate.person.IssuerLink = "issuer:dana"
		if rec := r.signIn(t, "jane.doe", password, ""); rec.Code != http.StatusServiceUnavailable || held(rec) {
			t.Errorf("answered %d %s, a session held: %v; want 503 and none", rec.Code, rec.Body, held(rec))
		}
		if len(there.starts) != 1 || len(ends.closed) != 1 || ends.closed[0] != there.starts[0].Lineage || r.estate.closeCalls != 0 {
			t.Errorf("opened %+v elsewhere and ended %v, %d by this node's own writer; want the one opened ended, none here",
				there.starts, ends.closed, r.estate.closeCalls)
		}
	})
}

// WHOM NO NOTICE CAN NAME READS NO MARK: a person with no account at the issuer signs
// in and steps up while the marks can't be read. Mutation: read them for everybody.
func TestAPersonNoNoticeCanNameReadsNoMarks(t *testing.T) {
	t.Parallel()
	r, m := marked(t, nil)
	m.unread = func(int) bool { return true }
	rec := r.post(t, "/auth/login", `{"login":"jane.doe","password":"`+password+`","code":"`+
		appCode(t, clock)+`"}`, "")
	if rec.Code != http.StatusOK {
		t.Errorf("the sign-in answered %d %s, want 200", rec.Code, rec.Body)
	}
	r.estate.mu.Lock()
	r.estate.person.Credentials = slices.DeleteFunc(r.estate.person.Credentials,
		func(c iamdomain.Credential) bool { return c.Method.SecondFactor() })
	r.estate.mu.Unlock()
	rec = r.post(t, "/auth/step-up", `{"password":"`+password+`"}`,
		r.issuerSession(t, false, false, clock.Add(-2*time.Hour)))
	if rec.Code != http.StatusOK || m.readCount() != 0 {
		t.Errorf("the step-up answered %d %s after %d reads of the marks, want 200 and none",
			rec.Code, rec.Body, m.readCount())
	}
}

// A SESSION PUT IN ANOTHER'S PLACE IS AS OLD AS THE ONE IT REPLACES: a notice since
// that one was opened ends the replacement, whichever gesture asks for it, up to the
// end of the hour a node behind goes on finishing a logout. One that can't tell is
// told to try again, its session left alone; a session no measure dated never tells, so
// that person is told to sign in again, whatever stands. Mutations: leave the account off any
// one gesture's person; judge the replacement by the gesture's own beginning; close
// the replaced session, or store the password or the factor, before the marks are read.
func TestANoticeEndsTheReplacementOfASessionItEnds(t *testing.T) {
	t.Parallel()
	for _, gesture := range []struct {
		name string
		// issuer is whether the session is one an issuer's sign-in opened.
		issuer, restricted bool
		path               string
		body               func(t *testing.T) string
	}{
		{"a step-up by password", false, false, "/auth/step-up", func(t *testing.T) string {
			return `{"password":"` + password + `","code":"` + appCode(t, clock) + `"}`
		}},
		{"a step-up by code", true, false, "/auth/step-up", func(t *testing.T) string {
			return `{"code":"` + appCode(t, clock) + `"}`
		}},
		{"a password change", false, false, "/auth/password", func(t *testing.T) string {
			return codedChange(password, newPassword, appCode(t, clock))
		}},
		{"an enrolment", false, true, "/auth/totp", enrolmentBody},
	} {
		// openAs is a rig whose browser holds a session opened just now, its sign-in
		// one no measure dated where undated; open is one that was dated.
		openAs := func(t *testing.T, undated bool) (*issuerRig, *marks, string) {
			r, m := marked(t, nil)
			r.link(t, dana)
			if gesture.restricted {
				passwordOnly(r.estate)
			}
			return r, m, r.sessionDated(t, gesture.issuer, gesture.restricted, undated, clock)
		}
		open := func(t *testing.T) (*issuerRig, *marks, string) { return openAs(t, false) }
		t.Run(gesture.name+", marked since", func(t *testing.T) {
			t.Parallel()
			r, m, cookie := open(t)
			// THE MARK ALONE, as a node still behind leaves the session: at the end
			// of the hour, on a store clock that ran ahead as far as one may.
			if err := m.Fleet.MarkNotice(t.Context(), "oidc-subject|"+r.blindOf(t, issuerClient, dana),
				happenedAt(clock.Add(time.Second))); err != nil {
				t.Fatal(err)
			}
			m.Fleet.JumpStoreClock(coord.NoticeFollowUp + 2*time.Hour)
			rec := r.post(t, gesture.path, gesture.body(t), cookie)
			if rec.Code != http.StatusUnauthorized || codeOf(t, rec) != string(httpjson.CodeSessionRevoked) || held(rec) {
				t.Errorf("answered %d %s, want 401 %s and no session", rec.Code, rec.Body, httpjson.CodeSessionRevoked)
			}
			if r.startCount() != 1 || len(r.closedLineages()) != 0 {
				t.Errorf("recorded %d sessions and closed %v, want neither: the notice closes the session",
					r.startCount()-1, r.closedLineages())
			}
		})
		t.Run(gesture.name+", marked before", func(t *testing.T) {
			t.Parallel()
			r, m, cookie := open(t)
			if err := m.Fleet.MarkNotice(t.Context(), "oidc-subject|"+r.blindOf(t, issuerClient, dana),
				happenedAt(clock.Add(-sinceNotice))); err != nil {
				t.Fatal(err)
			}
			if rec := r.post(t, gesture.path, gesture.body(t), cookie); rec.Code != http.StatusOK || !held(rec) {
				t.Errorf("answered %d %s, want the session replaced", rec.Code, rec.Body)
			}
		})
		t.Run(gesture.name+", unread", func(t *testing.T) {
			t.Parallel()
			r, m, cookie := open(t)
			m.unread = func(int) bool { return true }
			rec := r.post(t, gesture.path, gesture.body(t), cookie)
			if rec.Code != http.StatusServiceUnavailable || r.startCount() != 1 || len(r.closedLineages()) != 0 {
				t.Errorf("answered %d %s, recorded %d sessions and closed %v; want 503 and the session left alone",
					rec.Code, rec.Body, r.startCount()-1, r.closedLineages())
			}
			if len(r.estate.passwordSets) != 0 || gesture.restricted && len(r.estate.credentialOps) != 0 {
				t.Error("stored what the person is told to send again")
			}
		})
		t.Run(gesture.name+", undated", func(t *testing.T) {
			t.Parallel()
			r, m, cookie := openAs(t, true)
			// BEFORE THE SESSION, which would be replaced had a measure dated it.
			if err := m.Fleet.MarkNotice(t.Context(), "oidc-subject|"+r.blindOf(t, issuerClient, dana),
				happenedAt(clock.Add(-sinceNotice))); err != nil {
				t.Fatal(err)
			}
			rec := r.post(t, gesture.path, gesture.body(t), cookie)
			if rec.Code != http.StatusForbidden || codeOf(t, rec) != string(httpjson.CodeForbidden) ||
				!strings.Contains(rec.Body.String(), "Sign in again") || len(rec.Result().Cookies()) != 0 {
				t.Errorf("answered %d %s, want 403 telling them to sign in again and their cookie left", rec.Code, rec.Body)
			}
			if r.startCount() != 1 || len(r.closedLineages()) != 0 || len(r.estate.passwordSets) != 0 ||
				gesture.restricted && len(r.estate.credentialOps) != 0 {
				t.Errorf("recorded %d sessions, closed %v or stored what was sent; want the session left alone",
					r.startCount()-1, r.closedLineages())
			}
			if _, failed := r.audit.snapshot(); len(failed) != 0 {
				t.Errorf("counted %+v as failed, and nothing given was wrong", failed)
			}
		})
		t.Run(gesture.name+", undated and no notice", func(t *testing.T) {
			t.Parallel()
			r, _, cookie := openAs(t, true)
			rec := r.post(t, gesture.path, gesture.body(t), cookie)
			if rec.Code != http.StatusOK || !saysUndated(rec) {
				t.Errorf("answered %d %s, want the session replaced by one as undated", rec.Code, rec.Body)
			}
		})
	}
	t.Run("the issuer's session", func(t *testing.T) {
		t.Parallel()
		r, _ := marked(t, nil)
		r.link(t, dana)
		a := r.goAway(t, dana)
		cookie := cookieOf(r.comeBack(t, a), session.HostCookieName)
		r.estate.mu.Lock()
		r.estate.behind = true // the logout is taken, and finds nothing yet
		r.estate.mu.Unlock()
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, a.sid, nil), http.StatusOK)
		rec := r.post(t, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`, cookie.Value)
		if rec.Code != http.StatusUnauthorized || r.startCount() != 1 {
			t.Errorf("answered %d %s with %d sessions, want 401 and the one", rec.Code, rec.Body, r.startCount())
		}
		r.estate.mu.Lock()
		r.estate.behind = false
		r.estate.mu.Unlock()
		r.awaitFollowUps(t)
		if open := r.stillOpen(); len(open) != 0 {
			t.Errorf("left %v open once the node caught up", open)
		}
	})
}

// saysUndated reports whether a response left the browser a session that says no
// measure dated its sign-in.
func saysUndated(rec *httptest.ResponseRecorder) bool {
	c := cookieOf(rec, session.HostCookieName)
	return c != nil && strings.Contains(c.Value, ".undated.")
}

// happenedAt is an event stamped at t on a clock that is the fleet's.
func happenedAt(t time.Time) fleettime.Happened {
	at, _ := fleettime.New(func() time.Time { return t }, nil).Happened(context.Background())
	return at
}

// A NOTICE MARKS BEFORE IT LOOKS FOR WHAT TO END: a session recorded up to the mark
// is one its list holds, and a person linked up to it one it finds. Mutation: read the
// log's end first, or move the epoch first.
func TestANoticeMarksBeforeItLooksForSessions(t *testing.T) {
	t.Parallel()
	t.Run("a logout", func(t *testing.T) {
		t.Parallel()
		r, m := marked(t, nil)
		r.link(t, dana)
		m.beforeMark = func() { r.issuerSession(t, false, false, clock) }
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil), http.StatusOK)
		if open := r.stillOpen(); r.startCount() != 1 || len(open) != 0 {
			t.Errorf("left %v of %d open: recorded before the mark and missed", open, r.startCount())
		}
	})
	t.Run("a disable", func(t *testing.T) {
		t.Parallel()
		r, m := marked(t, nil)
		r.link(t, dana)
		m.beforeMark = func() {
			if got := r.revoked(); len(got) != 0 {
				t.Errorf("ended what %v hold before the mark", got)
			}
			r.issuerSession(t, false, false, clock) // the log's one record
		}
		r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
		if got := r.revoked(); len(got) != 1 {
			t.Errorf("revoked %v, want dana's alone", got)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if ends := r.estate.holderEnds; !slices.Equal(ends, []uint64{1}) {
			t.Errorf("asked who holds the account at the log's ends %v, want past the record from before the mark", ends)
		}
	})
}

// A NOTICE THAT CAN'T BE MARKED IS NOT TAKEN AS DONE: a logout, which the issuer sends
// once, is finished after its 200, mark and sessions both; a disable is a 503 with its
// claim given back, so the next delivery is taken. Mutation: go on without the mark.
func TestANoticeThatCannotBeMarkedIsFinishedLater(t *testing.T) {
	t.Parallel()
	mend := func(m *marks) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.unmarked = false
	}
	t.Run("a logout", func(t *testing.T) {
		t.Parallel()
		r, m := marked(t, nil)
		r.issuerSignIns(t, 1)
		a := r.goAway(t, dana)
		m.unmarked = true
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil), http.StatusOK)
		if open := r.stillOpen(); len(open) != 1 {
			t.Fatalf("%v are open with no mark written, want the one", open)
		}
		mend(m)
		r.awaitFollowUps(t)
		if open := r.stillOpen(); len(open) != 0 {
			t.Errorf("left %v open once the mark was written", open)
		}
		if rec := r.comeBack(t, a); held(rec) {
			t.Error("a sign-in under way opened a session after the mark was written")
		}
	})
	t.Run("a disable", func(t *testing.T) {
		t.Parallel()
		r, m := marked(t, nil)
		r.link(t, dana)
		m.unmarked = true
		token := r.disableFor(t, dana, nil)
		rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || len(r.revoked()) != 0 {
			t.Errorf("answered %d %s and revoked %v, want a 503 naming a wait and nothing moved", rec.Code,
				rec.Body, r.revoked())
		}
		mend(m)
		r.deliver(t, auth.PathAuthOIDCEvents, token, http.StatusAccepted)
	})
}

// A DISABLE IS MARKED AT ITS OWN INSTANT, NOT ITS DELIVERY'S: delivered again hours
// later, it spares the sign-in the person has under way since their account was
// enabled again. Mutation: mark it as it is delivered.
func TestALateDisableSparesASignInBegunSince(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, nil)
	r.link(t, dana)
	disabled := r.disableFor(t, dana, nil)
	r.advance(6 * time.Hour)
	a := r.goAway(t, dana)
	r.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusAccepted)
	if rec := r.comeBack(t, a); !held(rec) {
		t.Errorf("landed on %q with no session", rec.Header().Get("Location"))
	}
}

// A DISABLE COUNTS FROM THE LATEST ITS `iat` MAY MEAN HERE: a sign-in begun within the
// issuer's clock error and the fleet's own of it is not surely since. Mutations: leave
// out either.
func TestADisableCountsFromTheLatestItsIssuerMayMean(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, nil)
	r.link(t, dana)
	disabled := r.disableFor(t, dana, nil)
	r.advance(objstore.AssumedClockSkew + oidc.Skew)
	a := r.goAway(t, dana)
	r.advance(5 * time.Minute)
	r.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusAccepted)
	if rec := r.comeBack(t, a); held(rec) {
		t.Error("a sign-in begun within both clocks' error of the disable opened a session")
	}
}

// A DISABLE ENDS WHAT IS UNDER WAY ON A FLEET WHOSE OWN TIME IS AHEAD OF THE ISSUER'S,
// as a company of one data node has it: its `iat` is minutes before a sign-in that began
// first. Mutation: allow for the issuer's clock alone.
func TestADisableEndsASignInOnAFleetAheadOfTheIssuer(t *testing.T) {
	t.Parallel()
	ahead := func(t *testing.T) *issuerRig {
		t.Helper()
		var r *issuerRig
		issuer := oidctest.New(t, oidctest.WithClock(func() time.Time { return r.clock().Add(-5 * time.Minute) }))
		r = newIssuerRigFor(t, issuer, issuerClient, nil)
		r.link(t, dana)
		return r
	}
	t.Run("at the issuer", func(t *testing.T) {
		t.Parallel()
		r := ahead(t)
		a := r.goAway(t, dana)
		r.advance(30 * time.Second)
		r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
		r.advance(5 * time.Minute)
		if rec := r.comeBack(t, a); held(rec) || r.startCount() != 0 {
			t.Errorf("a sign-in begun before the disable recorded %d sessions", r.startCount())
		}
	})
	t.Run("by password and second factor", func(t *testing.T) {
		t.Parallel()
		r := ahead(t)
		r.estate.recording = sync.OnceFunc(func() {
			r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
		})
		rec := r.post(t, "/auth/login", `{"login":"jane.doe","password":"`+password+`","code":"`+appCode(t, clock)+`"}`, "")
		if rec.Code != http.StatusUnauthorized || held(rec) || len(r.revoked()) != 1 {
			t.Errorf("answered %d %s, a session held: %v, revoked %v; want 401, none and one", rec.Code, rec.Body,
				held(rec), r.revoked())
		}
		if open := r.stillOpen(); r.startCount() != 1 || len(open) != 0 {
			t.Errorf("recorded %d sessions and left %v open, want one, closed", r.startCount(), open)
		}
	})
}

// A SESSION THE ISSUER ENDED OPENS NOTHING, however long after its logout a sign-in
// under it begins: the issuer never brings one back. Mutation: judge a session's mark
// by when the sign-in began.
func TestASessionTheIssuerEndedOpensNothing(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, nil)
	r.link(t, dana)
	const next = "sid-1" // the first session the test issuer opens
	r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, next, nil), http.StatusOK)
	r.advance(sinceNotice)
	a := r.goAway(t, dana)
	if a.sid != next {
		t.Fatalf("the issuer opened %q, want the %q that was signed out", a.sid, next)
	}
	if rec := r.comeBack(t, a); held(rec) || r.startCount() != 0 {
		t.Errorf("a sign-in under an ended session of the issuer's recorded %d sessions", r.startCount())
	}
}

// NOBODY HOLDS THE ACCOUNT ONLY WHERE THE ROWS SAY SO AT THE LOG'S END: a node from
// before the person was linked finishes the logout once it has caught up, and gives a
// disable back to be sent again. Mutation: take either for nobody's on rows behind.
func TestANoticeIsFinishedOnRowsThatHoldTheLogsEnd(t *testing.T) {
	t.Parallel()
	for _, notice := range []struct {
		name        string
		path        string
		token       func(t *testing.T, r *issuerRig) string
		behind, now int
	}{
		{"a logout", auth.PathAuthOIDCLogout, func(t *testing.T, r *issuerRig) string {
			return r.logoutFor(t, dana, "", nil)
		}, http.StatusOK, 0},
		{"a disable", auth.PathAuthOIDCEvents, func(t *testing.T, r *issuerRig) string {
			return r.disableFor(t, dana, nil)
		}, http.StatusServiceUnavailable, http.StatusAccepted},
	} {
		t.Run(notice.name, func(t *testing.T) {
			t.Parallel()
			r, _ := marked(t, nil)
			r.link(t, dana)
			if rec := r.signIn(t, dana); !held(rec) {
				t.Fatalf("the sign-in landed on %q with no session", rec.Header().Get("Location"))
			}
			rows := func(behind bool) {
				r.estate.mu.Lock()
				defer r.estate.mu.Unlock()
				r.estate.behind, r.estate.linksUnseen = behind, behind
			}
			rows(true)
			token := notice.token(t, r)
			r.deliver(t, notice.path, token, notice.behind)
			if len(r.closedLineages()) != 0 || len(r.revoked()) != 0 {
				t.Errorf("closed %v and revoked %v on rows behind", r.closedLineages(), r.revoked())
			}
			rows(false)
			if notice.now != 0 {
				r.deliver(t, notice.path, token, notice.now)
			}
			r.awaitFollowUps(t)
			if open := r.stillOpen(); len(open) != 0 && len(r.revoked()) != 1 {
				t.Errorf("left %v open and revoked %v once the node caught up", open, r.revoked())
			}
		})
	}
}

// A DISABLE REACHES WHOEVER HOLDS THE ACCOUNT AT THE LOG'S END, whoever this node's rows
// name first: theirs ends at once, and the disable is given back until the rows vouch,
// then taken under an operation of the holder's own. Where they named the holder all
// along, or somebody removed since, the next delivery ends nothing more.
//
// Mutations: take it on rows that vouch for nobody; leave the person out of the operation.
func TestADisableReachesThePersonALinkMovedTo(t *testing.T) {
	t.Parallel()
	const other = "0197b1d2-0000-7000-8000-00000000beef"
	for name, c := range map[string]struct {
		holder  string // who holds the link at the log's end; empty is whom the rows name
		removed bool
		ended   int
		ops     int
	}{
		"it moved":                       {holder: other, ended: 2, ops: 2},
		"it moved from somebody removed": {holder: other, removed: true, ended: 1, ops: 2},
		"it is where the rows say it is": {ended: 1, ops: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := marked(t, nil)
			r.link(t, dana)
			token := r.disableFor(t, dana, nil)
			set := func(behind bool, holder string, collapsed bool, refuse error) {
				r.estate.mu.Lock()
				defer r.estate.mu.Unlock()
				r.estate.behind = behind
				r.estate.links = map[string]string{r.estate.person.IssuerLink: holder}
				r.estate.collapsed = map[string]bool{"Revoke": collapsed}
				r.estate.refuse = map[string]error{"Revoke": refuse}
			}
			first := r.estate.person.ID
			var gone error
			if c.removed {
				gone = &statelog.Unavailable{Reason: statelog.ReasonDeleted}
			}
			set(true, first, false, gone)
			r.deliver(t, auth.PathAuthOIDCEvents, token, http.StatusServiceUnavailable)
			want := []string{first}
			if got := r.revoked(); !slices.Equal(got, want) {
				t.Errorf("ended what %v hold on rows behind, want %v at once", got, want)
			}
			holder := first
			if c.holder != "" {
				holder = c.holder
			}
			set(false, holder, c.holder == "", nil)
			r.deliver(t, auth.PathAuthOIDCEvents, token, http.StatusAccepted)
			if got := r.revoked(); !slices.Equal(got, append(want, holder)) {
				t.Errorf("ended what %v hold, want the holder's %s too", got, holder)
			}
			r.estate.mu.Lock()
			ops := map[string]bool{}
			for _, op := range r.estate.revokeOps {
				ops[op] = true
			}
			r.estate.mu.Unlock()
			if ended := r.sessionsEnded(); len(ops) != c.ops || len(ended) != c.ended {
				t.Errorf("under %d operations and announced %+v, want %d and %d", len(ops), ended, c.ops, c.ended)
			}
		})
	}
}

// THE ACCOUNT A SESSION IS ENDED BY IS THE ONE LINKED WHEN IT WAS RECORDED: a person
// looked up before they were linked, and linked and disabled before their session is
// recorded, opens none. Mutation: read the marks for the account the look-up saw.
func TestANoticeEndsASignInWhoseAccountWasLinkedMeanwhile(t *testing.T) {
	t.Parallel()
	r, _ := marked(t, nil)
	passwordOnly(r.estate)
	r.estate.recording = sync.OnceFunc(func() {
		r.link(t, dana)
		r.deliver(t, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil), http.StatusAccepted)
	})
	rec := r.post(t, "/auth/login", `{"login":"jane.doe","password":"`+password+`"}`, "")
	if rec.Code != http.StatusUnauthorized || held(rec) {
		t.Errorf("answered %d %s, a session held: %v; want 401 and none", rec.Code, rec.Body, held(rec))
	}
	if open := r.stillOpen(); r.startCount() != 1 || len(open) != 0 {
		t.Errorf("recorded %d sessions and left %v open, want one, closed", r.startCount(), open)
	}
}

// A SESSION STAYS UNDER THE ISSUER'S THROUGH EVERY GESTURE THAT REPLACES IT, one after
// the other: the issuer's logout naming its session ends the last of them. Mutation:
// open the step-up's or the enrolment's replacement without it, or refuse it one on the
// node that opens it.
func TestAReplacedSessionStaysUnderTheIssuers(t *testing.T) {
	t.Parallel()
	t.Run("a password change, then a step-up by password", func(t *testing.T) {
		t.Parallel()
		r, _ := marked(t, nil)
		r.link(t, dana)
		a := r.goAway(t, dana)
		cookie := cookieOf(r.comeBack(t, a), session.HostCookieName)
		for _, gesture := range []struct{ path, body string }{
			{"/auth/password", codedChange(password, newPassword, appCode(t, clock))},
			{"/auth/step-up", `{"password":"` + newPassword + `","code":"` + appCode(t, clock.Add(time.Minute)) + `"}`},
		} {
			rec := r.post(t, gesture.path, gesture.body, cookie.Value)
			if rec.Code != http.StatusOK || !held(rec) {
				t.Fatalf("%s answered %d %s", gesture.path, rec.Code, rec.Body)
			}
			cookie = cookieOf(rec, session.HostCookieName)
			r.advance(time.Minute)
		}
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, a.sid, nil), http.StatusOK)
		if open := r.stillOpen(); r.startCount() != 3 || len(open) != 0 {
			t.Errorf("of %d sessions left %v open", r.startCount(), open)
		}
	})
	t.Run("a step-up by password through another node", func(t *testing.T) {
		t.Parallel()
		there, out := &writtenElsewhere{}, &atomic.Bool{}
		r, _ := marked(t, func(o *authapi.Options) {
			there.log = o.Directory.(*estate)
			o.Directory = goesOut{answeredElsewhere: answeredElsewhere{estate: there.log, t: t}, out: out}
			o.Elsewhere = there.asPerson
		})
		r.link(t, dana)
		a := r.goAway(t, dana)
		changed := r.post(t, "/auth/password", codedChange(password, newPassword, appCode(t, clock)),
			cookieOf(r.comeBack(t, a), session.HostCookieName).Value)
		if changed.Code != http.StatusOK || !held(changed) {
			t.Fatalf("the password change answered %d %s", changed.Code, changed.Body)
		}
		out.Store(true)
		r.advance(time.Minute)
		rec := r.post(t, "/auth/step-up", `{"password":"`+newPassword+`","code":"`+appCode(t, clock.Add(time.Minute))+`"}`,
			cookieOf(changed, session.HostCookieName).Value)
		if rec.Code != http.StatusOK || !held(rec) || len(there.starts) != 1 {
			t.Fatalf("the step-up answered %d %s and opened %d on the other node, want 200 and one",
				rec.Code, rec.Body, len(there.starts))
		}
		if open := r.stillOpen(); len(open) != 1 || open[0] != there.starts[0].Lineage {
			t.Fatalf("open are %v, want the step-up's alone", open)
		}
		r.deliver(t, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, a.sid, nil), http.StatusOK)
		if open := r.stillOpen(); len(open) != 0 {
			t.Errorf("the issuer's logout left %v open", open)
		}
	})
	t.Run("an enrolment", func(t *testing.T) {
		t.Parallel()
		r, _ := marked(t, nil)
		r.link(t, dana)
		passwordOnly(r.estate)
		rec := r.post(t, "/auth/totp", enrolmentBody(t), r.issuerSession(t, true, true, clock))
		if rec.Code != http.StatusOK || !held(rec) {
			t.Fatalf("the enrolment answered %d %s", rec.Code, rec.Body)
		}
		r.estate.mu.Lock()
		first, last := r.estate.starts[0], r.estate.starts[len(r.estate.starts)-1]
		r.estate.mu.Unlock()
		if last.Lineage == first.Lineage || last.IssuerSession != first.IssuerSession {
			t.Errorf("the replacement %s is under %q, want %q", last.Lineage, last.IssuerSession, first.IssuerSession)
		}
	})
}

// beside is another node of r's company: the same estate, marks and issuer, on a clock
// ahead of the fleet's, which it has measured or not.
func (r *issuerRig) beside(t *testing.T, fleet *memory.Fleet, ahead time.Duration, measured bool) *issuerRig {
	t.Helper()
	node := newIssuerRigFor(t, r.issuer, issuerClient, func(o *authapi.Options) {
		o.Marks, o.Claims = fleet, fleet
		o.Directory, o.Writer, o.Sessions = r.estate, r.estate, r.estate
		o.Signer = signerWith(t, fleettime.New(o.Now, func() (time.Duration, time.Duration, bool) {
			return ahead, time.Second, measured
		}).WithMeasured(func() <-chan struct{} { return nil }))
	})
	node.advance(ahead)
	return node
}

// A DISABLE IS MARKED ON THE FLEET'S TIME, WHATEVER THE CLOCK OF THE NODE IT COMES TO.
// Delivered three quarters of an hour after its `iat`, which our clocks may stand apart,
// it ends a sign-in begun on another node five minutes or a moment before; delivered
// again hours later it spares what the person began since. A node with no measure
// of the fleet's time takes no disable, so the issuer sends it again.
//
// Mutation: work the disable's age out on the node's own clock.
func TestADisableIsMarkedOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	for name, node := range map[string]struct {
		ahead    time.Duration
		measured bool
	}{
		"half an hour ahead":    {30 * time.Minute, true},
		"two minutes ahead":     {2 * time.Minute, true},
		"on the fleet's time":   {0, true},
		"half a minute behind":  {-30 * time.Second, true},
		"no measure of its own": {0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var fleet *memory.Fleet
			one := newIssuerRig(t, func(o *authapi.Options) { fleet = o.Marks.(*memory.Fleet) })
			one.link(t, dana)
			two := one.beside(t, fleet, node.ahead, node.measured)
			pass := func(d time.Duration) { one.advance(d); two.advance(d) }

			disabled := one.disableFor(t, dana, nil)
			pass(45 * time.Minute)
			long := one.goAway(t, dana)
			pass(5 * time.Minute)
			just := one.goAway(t, dana)
			pass(time.Second)
			if !node.measured {
				two.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusServiceUnavailable)
				if got := one.revoked(); len(got) != 0 {
					t.Errorf("revoked %v on a node that can't mark the disable", got)
				}
				return
			}
			two.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusAccepted)
			for begun, a := range map[string]away{"five minutes": long, "a moment": just} {
				if rec := one.comeBack(t, a); held(rec) {
					t.Errorf("a sign-in begun %s before the disable came opened a session", begun)
				}
			}
			pass(20 * time.Hour)
			since := one.goAway(t, dana)
			two.deliver(t, auth.PathAuthOIDCEvents, disabled, http.StatusAccepted)
			if rec := one.comeBack(t, since); !held(rec) {
				t.Errorf("a sign-in begun hours after the disable landed on %q with no session",
					rec.Header().Get("Location"))
			}
		})
	}
}

// A SIGN-IN ONE NODE CAN'T DATE IS TOLD TO TRY AGAIN WHERE A NOTICE STANDS, and goes
// through where none does: a node with no measure of the fleet's time can't say it
// began since. Nothing was wrong with what the person gave, so it counts against
// nobody. The session it opens says it was never dated, and one on a measure doesn't.
// Mutations: take this node's own clock for it; refuse it as a wrong password; leave
// the session silent about it.
func TestASignInWithNoMeasuredBeginningIsAskedAgainWhereANoticeStands(t *testing.T) {
	t.Parallel()
	for _, stands := range []bool{false, true} {
		fleet := memory.NewFleet()
		r := newSignInRigWith(t, func(o *authapi.Options) {
			o.Marks = fleet
			o.Signer = signerWith(t, fleettime.New(func() time.Time { return clock },
				func() (time.Duration, time.Duration, bool) { return 0, 0, false }).
				WithMeasured(func() <-chan struct{} { return nil }))
		})
		passwordOnly(r.estate)
		r.estate.person.IssuerLink = "issuer:dana"
		if stands {
			if err := fleet.MarkNotice(t.Context(), "oidc-subject|issuer:dana",
				happenedAt(clock.Add(-time.Hour))); err != nil {
				t.Fatal(err)
			}
		}
		want := http.StatusOK
		if stands {
			want = http.StatusServiceUnavailable
		}
		rec := r.signIn(t, "jane.doe", password, "")
		if rec.Code != want || stands && rec.Header().Get("Retry-After") == "" {
			t.Errorf("a notice standing %v: answered %d %s, want %d", stands, rec.Code, rec.Body, want)
		}
		if !stands && !saysUndated(rec) {
			t.Error("the session it opened says nothing of its undated sign-in")
		}
		if _, failed := r.audit.snapshot(); len(failed) != 0 {
			t.Errorf("a notice standing %v: counted %+v as failed", stands, failed)
		}
		if stands && len(r.estate.starts) != 0 {
			t.Errorf("recorded %d sessions, want none", len(r.estate.starts))
		}
	}
	measured := newSignInRigWith(t, func(o *authapi.Options) {
		o.Signer = signerWith(t, fleettime.New(func() time.Time { return clock },
			func() (time.Duration, time.Duration, bool) { return 0, fleettime.WindowClockErr, true }).
			WithMeasured(func() <-chan struct{} { return nil }))
	})
	passwordOnly(measured.estate)
	if rec := measured.signIn(t, "jane.doe", password, ""); !held(rec) || saysUndated(rec) {
		t.Errorf("on a measure: answered %d %s, want a session that says nothing", rec.Code, rec.Body)
	}
}

// A SURFACE WITH NOWHERE TO READ THE MARKS IS REFUSED, an issuer configured on this
// node or not: the notice may have come to a node that has one.
func TestASurfaceNeedsTheMarks(t *testing.T) {
	t.Parallel()
	_, err := tryBuild(t, bootstrapFor(t), func(o *authapi.Options) { o.Marks = nil })
	if err == nil || !strings.Contains(err.Error(), "Options.Marks") {
		t.Errorf("built with no marks: %v, want a refusal naming Options.Marks", err)
	}
}

// AN ISSUER WITH NO KEYS TO SEAL A SIGN-IN UNDER IS REFUSED AS THE NODE STARTS, by name,
// and not by a panic; a node with no issuer has no use for them.
func TestAnIssuerNeedsTheFleetsKeys(t *testing.T) {
	t.Parallel()
	without := func(issuer authapi.RelyingParty) func(*authapi.Options) {
		return func(o *authapi.Options) { o.Issuer, o.Keys = issuer, nil }
	}
	_, err := tryBuild(t, bootstrapFor(t), without(&oidc.RelyingParty{}))
	if err == nil || !strings.Contains(err.Error(), "Options.Keys") {
		t.Errorf("built with an issuer and no keys: %v, want a refusal naming Options.Keys", err)
	}
	if _, err := tryBuild(t, bootstrapFor(t), without(nil)); err != nil {
		t.Errorf("with neither: %v", err)
	}
}
