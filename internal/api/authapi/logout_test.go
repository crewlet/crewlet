package authapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/statelog"
)

// closingWriter records every session close it is asked for.
type closingWriter struct {
	stubWriter
	mu     sync.Mutex
	closed [][2]string
}

func (w *closingWriter) CloseSession(_ context.Context, lineage, person, _,
	_ string) (statelog.Result, error) {

	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = append(w.closed, [2]string{lineage, person})
	return applied(statelog.Position{}), nil
}

// A SIGN-OUT ENDS THE BEARER UNDER EITHER NAME.
//
// The guard authenticates only the name this deployment issues — the bare name
// is one a sibling host can plant on https — but a deployment that corrected
// `api.external_url` from http to https has every browser that signed in
// before still HOLDING the bare one, behind a session that is live in the rows
// until its deadline. A sign-out that reached only the issued name left that
// session open and its cookie in the jar; this one closes it and clears both.
//
// AND THE CLOSE NAMES THE SESSION'S PERSON, off the same verified bearer as
// the lineage, which is the bucket the record has to be filed under.
func TestASignOutEndsTheBearerUnderEitherName(t *testing.T) {
	t.Parallel()
	b := bootstrapFor(t) // https, so the name this deployment issues is __Host-
	signer, err := session.New(session.Options{
		Material: runtoken.Material{
			ActiveID: "k1",
			Keys:     []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}},
		},
		Clock: fleettime.New(func() time.Time { return clock }, nil),
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	lineage, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint a lineage: %v", err)
	}
	millis := clock.UnixMilli()
	for i := range 6 {
		lineage[i] = byte(millis >> (8 * (5 - i)))
	}
	const person = "018f3a9c-0000-7000-8000-0000000000a1"
	bearer, err := signer.Mint(session.Mint{
		Lineage: lineage, Person: person, StartPosition: 1,
		SignedInAt: fleettime.StoredStarted(clock), AbsoluteExpiresAt: fleettime.StoredDeadline(clock.Add(time.Hour)),
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	writer := &closingWriter{}
	mux := http.NewServeMux()
	buildWith(t, b, func(o *authapi.Options) { o.Writer = writer }).Routes(mux)
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: bearer})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %s)", rec.Code, rec.Body.String())
	}

	if len(writer.closed) != 1 || writer.closed[0] != [2]string{lineage.String(), person} {
		t.Errorf("closed %v, want exactly [%s %s]: the bare-named cookie the "+
			"guard accepts was never ended", writer.closed, lineage, person)
	}
	cleared := map[string]bool{}
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			cleared[c.Name] = true
		}
	}
	for _, name := range []string{session.HostCookieName, session.CookieBaseName} {
		if !cleared[name] {
			t.Errorf("the sign-out did not clear %q, so a browser holding it "+
				"is still signed in", name)
		}
	}
}

// A SIGN-OUT ENDS A SESSION ONLY WHILE THE ROWS STILL HOLD IT.
//
// A cookie valid under its signature alone (past its deadline, revoked, already
// ended) must not publish a close or announce another `iam_session_ended`: that
// would be a row per request authored by a cookie the engine no longer accepts.
// A sign-out claims the session was live until now, and only this node's rows
// can say so.
//
// EVERY CASE CLEARS THE COOKIE AND ANSWERS 200, whatever the rows said: a
// person leaving a shared machine is signed out either way. A node too far
// behind to read the rows still records the close, and announces nothing it
// cannot say was live.
func TestASignOutEndsOnlyASessionStillLive(t *testing.T) {
	t.Parallel()
	live := func(r *signInRig) session.Identity {
		return session.Identity{
			Applied: ^uint64(0) >> 1, Generation: 2,
			Session: session.LineageRow{Found: true, Epoch: 3,
				ProvedAt: fleettime.New(func() time.Time { return clock.Add(-2 * time.Hour) }, nil).Proved()},
			Person: session.PersonRow{Found: true, Epoch: 3,
				Stage: iam.StageActive, Login: r.estate.person.Login},
		}
	}
	for _, tc := range []struct {
		name string
		// rows turns a live session's rows into the case's.
		rows func(*session.Identity)
		// mintedAgo is how long before the request the cookie was
		// minted, which is what puts it past its idle deadline.
		mintedAgo time.Duration
		closes    bool
		announces bool
	}{{
		name: "live", rows: func(*session.Identity) {},
		closes: true, announces: true,
	}, {
		name: "opened on a node ahead of this one",
		rows: func(id *session.Identity) {
			id.Applied, id.Session = 0, session.LineageRow{}
		},
		closes: true, announces: true,
	}, {
		name: "ended by a record",
		rows: func(id *session.Identity) { id.Session.Ended = true },
	}, {
		name: "revoked everywhere",
		rows: func(id *session.Identity) { id.Person.Epoch = 4 },
	}, {
		name: "past its idle deadline", rows: func(*session.Identity) {},
		mintedAgo: config.DefaultIdleTimeout + time.Minute,
	}, {
		name:   "on a node that cannot read its rows",
		rows:   func(id *session.Identity) { id.Lag = statelog.StallGrace + time.Second },
		closes: true,
	}, {
		name:   "that no node asks the issuer about",
		rows:   func(id *session.Identity) { id.Unasked = true },
		closes: true, announces: true,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			identity := &session.Identity{}
			r := newSignInRigWith(t, func(o *authapi.Options) {
				o.Sessions = rowsFunc(func() session.Identity { return *identity })
			})
			*identity = live(r)
			tc.rows(identity)

			minted := clock.Add(-tc.mintedAgo)
			signer, err := session.New(session.Options{
				Material: runtoken.Material{
					ActiveID: "k1",
					Keys:     []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}},
				},
				Clock: fleettime.New(func() time.Time { return minted }, nil),
			})
			if err != nil {
				t.Fatalf("session.New: %v", err)
			}
			lineage := uuid.Must(uuid.NewV7())
			millis := minted.Add(-time.Hour).UnixMilli()
			for i := range 6 {
				lineage[i] = byte(millis >> (8 * (5 - i)))
			}
			cookie, err := signer.Mint(session.Mint{
				Lineage: lineage, Person: r.estate.person.ID, StartPosition: 1,
				Epoch: 3, Generation: 2, SignedInAt: fleettime.StoredStarted(clock), AbsoluteExpiresAt: fleettime.StoredDeadline(clock.Add(72 * time.Hour)),
			})
			if err != nil {
				t.Fatalf("mint: %v", err)
			}

			req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
			req.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: cookie})
			rec := httptest.NewRecorder()
			mux := http.NewServeMux()
			r.svc.Routes(mux)
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d (body %s): a sign-out answers 200 whatever "+
					"the rows said", rec.Code, rec.Body)
			}
			cleared := false
			for _, c := range rec.Result().Cookies() {
				if c.Name == session.CookieBaseName && c.MaxAge < 0 {
					cleared = true
				}
			}
			if !cleared {
				t.Errorf("the cookie was not cleared, so the browser is still " +
					"holding it")
			}

			r.estate.mu.Lock()
			closes := slices.Clone(r.estate.closes)
			r.estate.mu.Unlock()
			if got := len(closes) == 1; got != tc.closes || len(closes) > 1 {
				t.Errorf("closed %+v, want a close %v", closes, tc.closes)
			}
			emitted, _ := r.audit.snapshot()
			var ended []types.IAMSessionEnded
			for _, e := range emitted {
				if p, ok := e.(types.IAMSessionEnded); ok {
					ended = append(ended, p)
				}
			}
			switch {
			case tc.announces && (len(ended) != 1 || ended[0].Reason != types.EndLogout ||
				ended[0].Lineage != lineage.String()):
				t.Errorf("announced %+v, want one logout ending of %s", ended, lineage)
			case !tc.announces && len(ended) != 0:
				t.Errorf("announced %+v for a session the rows did not hold "+
					"live: its ending was not this sign-out's to say", ended)
			}
		})
	}
}

// rowsFunc is a session directory answering whatever its function reads now.
type rowsFunc func() session.Identity

func (f rowsFunc) Resolve(context.Context, string, string) (session.Identity, error) {
	return f(), nil
}

// ENDING A NAMED SESSION THAT IS ALREADY OVER WRITES NOTHING.
//
// The owner check read only who holds the lineage, so a session a record had
// already ended — or one past its deadline — was closed again and announced
// again, naming the person who asked as the one who ended it: the trail then
// held two endings for one session, the second one false about its cause. One
// read live and ended before its close lands is refused by the estate as ended
// ([iamdomain.ErrSessionEnded]), and announced by nobody but what ended it.
func TestEndingANamedSessionAlreadyOverWritesNothing(t *testing.T) {
	t.Parallel()
	const lineage = "0192f00d-0000-7000-8000-0000000000bb"
	for _, c := range []struct {
		name             string
		over, endedSince bool
		closes, emitted  int
	}{
		{"live", false, false, 1, 1},
		{"over", true, false, 0, 0},
		{"ended since it was read live", false, true, 1, 0},
	} {
		r := newSignInRig(t)
		r.estate.owner, r.estate.over = r.estate.person.ID, c.over
		if c.endedSince {
			r.estate.closes = []closedSession{{lineage: lineage, person: r.estate.person.ID}}
		}
		rec := r.asPerson(http.MethodPost, "/auth/logout/"+lineage, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d (%s)", c.name, rec.Code, rec.Body)
		}
		r.estate.mu.Lock()
		closes := len(r.estate.closes)
		r.estate.mu.Unlock()
		if emitted, _ := r.audit.snapshot(); closes != c.closes || len(emitted) != c.emitted {
			t.Errorf("%s: closed %d times and announced %+v, want %d closes and %d announcements",
				c.name, closes, emitted, c.closes, c.emitted)
		}
	}
}

// ENDING SOMEBODY ELSE'S NAMED SESSION IS THE AUTHORITY TABLE'S TO DECIDE.
//
// `POST /auth/logout/{lineage}` and `DELETE /iam/people/{id}/sessions` are one
// gesture, so the route may not check on its own: the operating permission may
// sit on a machine token, and a leaked token could end any session. Ending
// somebody else's takes an administrator, a recent proof and a person present;
// each refusal is the table's own (no admin: the permission; machine token: the
// person not present; stale proof: the proof). The controls are an admin a
// minute after proving and the person themselves on a stale proof.
// Mutation: decide on admin alone and the token and stale-proof cases end it.
func TestEndingSomebodyElsesNamedSessionIsTheTablesToDecide(t *testing.T) {
	t.Parallel()
	const lineage = "0192f00d-0000-7000-8000-0000000000bb"
	colleague := "0192f00d-0000-7000-8000-0000000000c0"
	token := iam.MachineTokenName(uuid.Must(uuid.NewV7()).String())
	at := fleettime.New(func() time.Time { return clock }, nil)
	fresh, stale := at.LapseIn(time.Hour), at.LapseIn(-time.Minute)
	for _, tc := range []struct {
		name   string
		grants []iam.Grant
		reauth fleettime.Lapse
		via    string
		own    bool
		want   int
		reason authz.Reason
		ending types.SessionEndReason
	}{
		{"every app and not admin",
			slices.Clone(iam.Apps), fresh, "", false,
			http.StatusForbidden, authz.ReasonNoGrant, ""},
		{"a machine token carrying every app",
			slices.Clone(iam.Apps), fresh, token, false,
			http.StatusForbidden, authz.ReasonNoGrant, ""},
		{"a machine token carrying admin",
			[]iam.Grant{iam.GrantAdmin}, fresh, token, false,
			http.StatusForbidden, authz.ReasonTokenRefused, ""},
		{"admin on a stale proof",
			[]iam.Grant{iam.GrantAdmin}, stale, "", false,
			http.StatusForbidden, authz.ReasonStepUp, ""},
		{"admin, freshly proved",
			[]iam.Grant{iam.GrantAdmin}, fresh, "", false,
			http.StatusOK, "", types.EndRevoked},
		{"their own, on a stale proof", nil, stale, "", true,
			http.StatusOK, "", types.EndLogout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSignInRig(t)
			caller := iam.Principal{
				ID:    uuid.MustParse("0192f00d-0000-7000-8000-00000000000d"),
				Login: "ana.admin", Kind: iam.KindPerson, Stage: iam.StageActive,
				Grants: tc.grants, ReauthAt: tc.reauth, Via: tc.via,
			}
			r.estate.owner = colleague
			if tc.own {
				r.estate.owner = caller.ID.String()
			}
			req := httptest.NewRequest(http.MethodPost, "/auth/logout/"+lineage, nil)
			req = req.WithContext(iam.WithPrincipal(req.Context(), caller))
			rec := httptest.NewRecorder()
			mux := http.NewServeMux()
			r.svc.Routes(mux)
			mux.ServeHTTP(rec, req)
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.want {
				t.Fatalf("answered %d %v, want %d", rec.Code, body, tc.want)
			}
			r.estate.mu.Lock()
			closes := slices.Clone(r.estate.closes)
			r.estate.mu.Unlock()
			emitted, _ := r.audit.snapshot()
			if tc.want != http.StatusOK {
				if body[authz.DetailReason] != string(tc.reason) {
					t.Errorf("refused with %v, want the table's %s", body, tc.reason)
				}
				if len(closes) != 0 || len(emitted) != 0 {
					t.Errorf("a refused sign-out closed %v and announced %v",
						closes, emitted)
				}
				return
			}
			if len(closes) != 1 || closes[0].lineage != lineage ||
				closes[0].person != r.estate.owner {
				t.Errorf("closed %+v, want the one session under its owner", closes)
			}
			if len(emitted) != 1 {
				t.Fatalf("announced %+v, want one ending", emitted)
			}
			if ended, ok := emitted[0].(types.IAMSessionEnded); !ok ||
				ended.Reason != tc.ending {
				t.Errorf("announced %+v, want an ending for %s", emitted[0],
					tc.ending)
			}
		})
	}
}

// A NAMED SESSION THIS NODE CANNOT PROVE NOBODY HOLDS IS NOT ENDED.
//
// The directory proves a lineage it holds no row for against the identity
// log's end; one whose rows are behind answers the unknown arm, and the route
// serves it as "ask again" — never `ended`, which would tell an administrator a
// stolen laptop's session is over while it runs, and never a close of a
// session it cannot name the owner of. The log says what couldn't be read, which
// the answer doesn't. Not parallel: it installs the process's log destination.
// Mutations: read an error from the directory as an absent row and this answers
// 200; answer it without a word and the log names nothing.
func TestANamedSessionThisNodeCannotProveAbsentIsNotEnded(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	r := newSignInRigWith(t, func(o *authapi.Options) {
		o.Directory = behindDirectory{o.Directory}
	})
	rec := r.asPerson(http.MethodPost,
		"/auth/logout/0192f00d-0000-7000-8000-0000000000bb", "")
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusServiceUnavailable ||
		body["error"] != "identity_unavailable" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("answered %d %v (Retry-After %q), want 503 identity_unavailable "+
			"saying when to ask again", rec.Code, body, rec.Header().Get("Retry-After"))
	}
	r.estate.mu.Lock()
	closes := len(r.estate.closes)
	r.estate.mu.Unlock()
	if emitted, _ := r.audit.snapshot(); closes != 0 || len(emitted) != 0 {
		t.Errorf("an unproved absence closed %d sessions and announced %v",
			closes, emitted)
	}
	if said := logs.String(); !strings.Contains(said, `"msg":"api_sign_out_one_unread"`) ||
		!strings.Contains(said, iamdomain.ErrNotCurrent.Error()) {
		t.Errorf("the log doesn't say what couldn't be read: %s", said)
	}
}

// behindDirectory is a directory whose rows are behind the identity log, so a
// lineage it holds no row for is one it cannot say nobody holds.
type behindDirectory struct{ authapi.Directory }

func (behindDirectory) SessionStanding(context.Context, string, fleettime.Clock) (
	string, bool, error) {

	return "", false, fmt.Errorf("%w: %w", statelog.ErrUnavailable,
		iamdomain.ErrNotCurrent)
}

// judgedAt is a directory that records the fleet time each session standing
// it is asked is judged on.
type judgedAt struct {
	authapi.Directory
	mu sync.Mutex
	on []fleettime.Clock
}

func (d *judgedAt) SessionStanding(ctx context.Context, lineage string, fleet fleettime.Clock) (string, bool, error) {
	d.mu.Lock()
	d.on = append(d.on, fleet)
	d.mu.Unlock()
	return d.Directory.SessionStanding(ctx, lineage, fleet)
}

// ENDING A NAMED SESSION JUDGES IT AT THE FLEET'S EARLIEST, as its cookie is:
// another node stamped its absolute expiry at the fleet's latest, so a node
// whose own clock runs 50 minutes ahead never reads a live session as already
// over (ADR-0203).
//
// Mutation: judge the standing on the node's own clock, or at the latest.
func TestEndingANamedSessionJudgesItOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	signer, err := session.New(session.Options{
		Material: runtoken.Material{ActiveID: "k1",
			Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}}},
		// THE FLEET'S EARLIEST IS clock: the signer reads a second on, known
		// within a second.
		Clock: fleettime.New(func() time.Time { return clock.Add(time.Second) },
			func() (time.Duration, time.Duration, bool) { return 0, time.Second, true }),
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	var dir *judgedAt
	r := newSignInRigWith(t, func(o *authapi.Options) {
		dir = &judgedAt{Directory: o.Directory}
		o.Directory, o.Signer = dir, signer
		o.Now = func() time.Time { return clock.Add(50 * time.Minute) }
	})
	r.estate.owner = r.estate.person.ID
	if rec := r.asPerson(http.MethodPost, "/auth/logout/0192f00d-0000-7000-8000-0000000000bb", ""); rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body)
	}
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if len(dir.on) != 1 {
		t.Fatalf("the standing was asked %d times, want once", len(dir.on))
	}
	if judged := dir.on[0]; fleettime.StoredDeadline(clock.Add(time.Nanosecond)).Passed(judged) ||
		!fleettime.StoredDeadline(clock).Passed(judged) {
		t.Errorf("the standing was not judged at the fleet's earliest, %s", clock)
	}
}
