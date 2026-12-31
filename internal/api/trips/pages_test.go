package trips_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
)

const (
	base = "https://crewlet.example.com"
	row  = base + "/dashboard#/company/integrations/robots?tab=agents&seat=dev"

	// code is what the app hands somebody who comes back, good for a while and nobody's to read.
	code = "s3cret-code"
)

var create = trips.Trip{Connection: "robots", Agent: "dev", Name: "create"}

// person is a principal signed in to the dashboard.
func person(login string) iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: login, Kind: iam.KindPerson, Via: iam.SessionName(uuid.NewString())}
}

// claims are a fleet's, of which those whose key begins with down can't be reached, and what
// becomes of those that begin with lost is never heard of: such a claim is made all the same.
type claims struct {
	*coordmemory.Fleet
	down, lost string
}

func (c *claims) ClaimSpend(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if c.down != "" && strings.HasPrefix(key, c.down) {
		return false, coord.ErrUnavailable
	}
	first, err := c.Fleet.ClaimSpend(ctx, key, ttl)
	return first, errors.Join(err, c.unheard(key))
}

func (c *claims) SpendClaimed(ctx context.Context, key string) (bool, error) {
	if c.down != "" && strings.HasPrefix(key, c.down) {
		return false, coord.ErrUnavailable
	}
	stands, err := c.Fleet.SpendClaimed(ctx, key)
	return stands, errors.Join(err, c.unheard(key))
}

func (c *claims) unheard(key string) error {
	if c.lost != "" && strings.HasPrefix(key, c.lost) {
		return coord.ErrUnavailable
	}
	return nil
}

// stage is the two pages on one node, for an app that a case fills in.
type stage struct {
	t      *testing.T
	now    time.Time
	cipher secrets.Cipher
	claims *claims
	pages  *trips.Pages

	// says is what the guard answers for an action that it does not just allow, and gone what
	// there is in place of a trip.
	says map[authz.Action]authz.Decision
	gone error

	// over are the sessions that don't stand, by name: ended, or with why nobody can tell.
	over map[string]error

	// out and back are the program's answers.
	out  func(state string) (trips.Way, error)
	back func(ctx context.Context) (string, error)

	mu    sync.Mutex
	asked []trips.Trip
	came  []url.Values
	by    []iam.Actor
	begun []string // the session each set out in
}

func ring(t *testing.T) secrets.Cipher {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": key}})
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func newStage(t *testing.T) *stage {
	t.Helper()
	s := &stage{
		t: t, now: time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC), cipher: ring(t),
		claims: &claims{Fleet: coordmemory.NewFleet()}, says: map[authz.Action]authz.Decision{}, over: map[string]error{},
		out: func(state string) (trips.Way, error) {
			return trips.Way{URL: "https://acme.example.com/new?state=" + state}, nil
		},
		back: func(context.Context) (string, error) { return "", nil },
	}
	s.pages = s.node(s.cipher, s.claims)
	return s
}

// node is the pages of another node, on the clock of this one.
func (s *stage) node(cipher secrets.Cipher, claims trips.Claims) *trips.Pages {
	s.t.Helper()
	return s.nodeOn(fleettime.New(func() time.Time { return s.now }, nil), cipher, claims)
}

func (s *stage) nodeOn(clock fleettime.Clock, cipher secrets.Cipher, claims trips.Claims) *trips.Pages {
	s.t.Helper()
	pages, err := trips.New(trips.Options{
		Leg: s.leg, Cipher: cipher, Claims: claims, FleetTime: clock, Base: base,
		Guard: func(_ *http.Request, p authz.Policy) authz.Decision {
			if d, says := s.says[p.Action]; says {
				return d
			}
			return authz.Decision{Allowed: true}
		},
		Stands: func(_ context.Context, name string) (bool, error) {
			why, over := s.over[name]
			return !over, why
		},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return pages
}

func (s *stage) leg(_ context.Context, t trips.Trip) (trips.Leg, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, t)
	return trips.Leg{
		App: "Acme Robots", Agent: "Dev (@dev)", Button: "Create the robot at Acme",
		SetOut: func(_ context.Context, state string) (trips.Way, error) { return s.out(state) },
		CameBack: func(ctx context.Context, query url.Values, by iam.Actor, session string) (string, error) {
			s.mu.Lock()
			s.came, s.by, s.begun = append(s.came, query), append(s.by, by), append(s.begun, session)
			s.mu.Unlock()
			return s.back(ctx)
		},
	}, s.gone
}

// begins is the state somebody leaves with.
func (s *stage) begins(pages *trips.Pages, who iam.Principal, t trips.Trip) string {
	s.t.Helper()
	address, err := pages.Start(s.t.Context(), t, who)
	if err != nil {
		s.t.Fatal(err)
	}
	state, ok := strings.CutPrefix(address, base+"/trips/"+t.Connection+"/go?state=")
	if !ok || state == "" || state != url.QueryEscape(state) {
		s.t.Fatalf("a trip begins at %s", address)
	}
	return state
}

// sealedAs is what state holds, sealed anew for aad, each of the words changed (old, new, …).
func (s *stage) sealedAs(aad, state string, words ...string) string {
	s.t.Helper()
	sealed, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil {
		s.t.Fatal(err)
	}
	body, err := s.cipher.Decrypt(string(sealed), "trips/state")
	if err != nil {
		s.t.Fatal(err)
	}
	other, err := s.cipher.Encrypt(strings.NewReplacer(words...).Replace(body), aad)
	if err != nil {
		s.t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString([]byte(other))
}

// as is a request's context once the guard has resolved who sends it.
func as(who iam.Principal) context.Context {
	return iam.WithPrincipal(context.Background(), who)
}

// opens is what a browser is answered at path, which holds the state and what the app added.
func (s *stage) opens(ctx context.Context, path, state string, also ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path+"?state="+state+strings.Join(also, ""), nil).WithContext(ctx)
	return s.answers(r)
}

func (s *stage) answers(r *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+auth.TripStart("{connection}"), s.pages.Go)
	mux.HandleFunc("GET "+auth.TripLanding("{connection}"), s.pages.Land)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

// lands is what somebody gets who comes back to the robots' landing with state and a code.
func (s *stage) lands(who iam.Principal, state string) *httptest.ResponseRecorder {
	return s.opens(as(who), "/trips/robots", state, "&code="+code)
}

// landed fails unless what somebody came back with has reached the program so many times.
func (s *stage) landed(times int, why string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.came) != times {
		s.t.Errorf("%s: the program was handed %d landings, want %d", why, len(s.came), times)
	}
}

// page fails unless rec is a page of ours with that status, that says each of says and holds
// neither the state nor the code.
func (s *stage) page(rec *httptest.ResponseRecorder, status int, state string, says ...string) {
	s.t.Helper()
	header, body := rec.Header(), html.UnescapeString(rec.Body.String())
	if rec.Code != status || header.Get("Content-Type") != "text/html; charset=utf-8" || header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(header.Get("Content-Security-Policy"), "form-action 'none'") {
		s.t.Errorf("got %d %v, want a page of ours with a %d", rec.Code, header, status)
	}
	for _, want := range says {
		if !strings.Contains(body, want) {
			s.t.Errorf("the page does not say %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, code) || state != "" && strings.Contains(body, state) {
		s.t.Errorf("the page shows what came in its address:\n%s", body)
	}
}

// A PERSON GOES TO THE APP AND COMES BACK, ONCE. Opening the page that sends them there uses
// nothing up, so whoever turned back can leave again; landing does, whatever node it is on.
func TestAPersonGoesThereAndComesBackOnce(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	state := s.begins(s.pages, ada, create)
	for range 2 {
		rec := s.opens(as(ada), "/trips/robots/go", state)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://acme.example.com/new?state="+state ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("setting out answers %d %v", rec.Code, rec.Header())
		}
	}
	s.pages = s.node(s.cipher, s.claims)
	rec := s.lands(ada, state)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != row || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("landing answers %d %v, want the agent's row", rec.Code, rec.Header())
	}
	s.landed(1, "the first time")
	if s.came[0].Get("code") != code || s.by[0].Name != "ada.admin" || s.asked[len(s.asked)-1] != create {
		t.Errorf("the program is handed %v by %+v for %+v", s.came[0], s.by[0], s.asked)
	}
	s.page(s.lands(ada, state), http.StatusBadRequest, state, "Begin again in Crewlet")
	s.landed(1, "the second time")
}

// A STATE IS GOOD FOR THE PERSON, THE CONNECTION AND THE TIME IT WAS MADE FOR, and only as this
// fleet handed it out, whoever has the key that it is sealed under. All else gets one answer,
// which doesn't tell which of them it was, reaches no program and uses nothing up: the state is
// still good for whoever it is.
//
// Mutations: know the ones handed out by their ID; the ones used.
func TestAnyOtherStateBeginsAgain(t *testing.T) {
	t.Parallel()
	ada, bob := person("ada.admin"), person("bob.admin")
	elsewhere := ada
	elsewhere.Via = iam.SessionName(uuid.NewString())
	for name, brings := range map[string]func(s *stage, state string) *httptest.ResponseRecorder{
		"one made in a session that has ended": func(s *stage, _ string) *httptest.ResponseRecorder {
			state := s.begins(s.pages, elsewhere, create)
			s.over[elsewhere.Via] = nil
			return s.lands(ada, state)
		},
		"an empty one":    func(s *stage, _ string) *httptest.ResponseRecorder { return s.lands(ada, "") },
		"words":           func(s *stage, _ string) *httptest.ResponseRecorder { return s.lands(ada, "a+b") },
		"noise":           func(s *stage, _ string) *httptest.ResponseRecorder { return s.lands(ada, "YWJj") },
		"part of it":      func(s *stage, state string) *httptest.ResponseRecorder { return s.lands(ada, state[:len(state)-4]) },
		"somebody else's": func(s *stage, state string) *httptest.ResponseRecorder { return s.lands(bob, state) },
		"another connection's": func(s *stage, state string) *httptest.ResponseRecorder {
			return s.opens(as(ada), "/trips/desk", state, "&code="+code)
		},
		"another fleet's": func(s *stage, _ string) *httptest.ResponseRecorder {
			return s.lands(ada, s.begins(s.node(ring(t), s.claims), ada, create))
		},
		"one of before": func(s *stage, _ string) *httptest.ResponseRecorder {
			old := s.begins(s.pages, ada, create)
			s.now = s.now.Add(10 * time.Minute)
			rec := s.lands(ada, old)
			s.now = s.now.Add(-10 * time.Minute)
			return rec
		},
		"one that nobody handed out": func(s *stage, _ string) *httptest.ResponseRecorder {
			return s.lands(ada, s.begins(s.node(s.cipher, coordmemory.NewFleet()), ada, create))
		},
		"something else that the keyring sealed": func(s *stage, state string) *httptest.ResponseRecorder {
			return s.lands(ada, s.sealedAs("github-app-state", state))
		},
		"one sealed again with another session in it": func(s *stage, state string) *httptest.ResponseRecorder {
			return s.lands(ada, s.sealedAs("trips/state", state, ada.Via, elsewhere.Via))
		},
	} {
		s := newStage(t)
		state := s.begins(s.pages, ada, create)
		rec := brings(s, state)
		s.page(rec, http.StatusBadRequest, state, "Begin again in Crewlet", "only for whoever pressed the button", "delete it there")
		s.landed(0, name)
		if want := s.lands(ada, ""); rec.Body.String() != want.Body.String() {
			t.Errorf("%s gets an answer of its own:\n%s", name, rec.Body)
		}
		s.now = s.now.Add(10*time.Minute - time.Second)
		if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: whose it is lands on %d after that", name, rec.Code)
		}
	}
}

// ONE OF THOSE WHO BRING A STATE AT ONCE GETS IN, and nobody with one that was never handed out.
// Looking up first whether it was, and only then using it up, would let the second of two in.
func TestOfTwoAtOnceOneGetsIn(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	atOnce := func(state string) (in int) {
		var wg sync.WaitGroup
		codes := make([]int, 24)
		for i := range codes {
			wg.Go(func() { codes[i] = s.lands(ada, state).Code })
		}
		wg.Wait()
		for _, got := range codes {
			if got == http.StatusSeeOther {
				in++
			}
		}
		return in
	}
	if in := atOnce(s.begins(s.pages, ada, create)); in != 1 {
		t.Errorf("%d got in with one state", in)
	}
	if in := atOnce(s.begins(s.node(s.cipher, coordmemory.NewFleet()), ada, create)); in != 0 {
		t.Errorf("%d got in with a state nobody handed out", in)
	}
}

// WHAT IS KNOWN OF A STATE OUTLIVES IT on whatever node takes it longest: one is made where the
// fleet's time is measured late by the most that counts, used, and brought again where it is
// measured early by as much, on a coordination store whose clock is ahead since a failover.
func TestAUsedStateStaysUsed(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	s.claims.Clock = func() time.Time { return s.now }
	measuring := func(skew, wrong, within time.Duration) *trips.Pages {
		return s.nodeOn(fleettime.New(func() time.Time { return s.now.Add(skew) },
			func() (time.Duration, time.Duration, bool) { return skew - wrong, within, true }), s.cipher, s.claims)
	}
	s.pages = measuring(90*time.Second, fleettime.WindowClockErr, fleettime.WindowClockErr)
	used, unused := s.begins(s.pages, ada, create), s.begins(s.pages, ada, create)
	s.lands(ada, used)
	s.landed(1, "the first time")
	s.now = s.now.Add(10*time.Minute + 4*fleettime.WindowClockErr - time.Second)
	s.claims.JumpStoreClock(2 * objstore.AssumedClockSkew)
	s.pages = measuring(-4*time.Minute, -fleettime.WindowClockErr, fleettime.WindowClockErr)
	s.lands(ada, used)
	s.landed(1, "again, much later")
	s.lands(ada, unused)
	s.landed(2, "one of the same age that nobody used, which this node takes still")

	// A MEASURE THAT ERRS BY MORE COUNTS AS NONE, or a state would outlive what is known of it.
	s.pages = measuring(2*time.Minute, 0, fleettime.WindowClockErr+time.Second)
	state := s.begins(s.pages, ada, create)
	s.now = s.now.Add(10 * time.Minute)
	s.page(s.lands(ada, state), http.StatusBadRequest, state, "Begin again in Crewlet")
}

// THE PAGES NEED ALL THAT THEY JUDGE BY, and say so where they are put together.
func TestPagesWithoutWhatTheyJudgeByAreRefused(t *testing.T) {
	t.Parallel()
	whole := newStage(t).pages.Options
	for name, lacks := range map[string]func(o *trips.Options){
		"Leg":       func(o *trips.Options) { o.Leg = nil },
		"Cipher":    func(o *trips.Options) { o.Cipher = nil },
		"Claims":    func(o *trips.Options) { o.Claims = nil },
		"FleetTime": func(o *trips.Options) { o.FleetTime = fleettime.Clock{} },
		"Guard":     func(o *trips.Options) { o.Guard = nil },
		"Stands":    func(o *trips.Options) { o.Stands = nil },
	} {
		o := whole
		lacks(&o)
		if pages, err := trips.New(o); err == nil || pages != nil {
			t.Errorf("pages without %s are made", name)
		}
	}
}

// WHOEVER COMES BACK WITHOUT ANY STATE HAS DONE NOTHING WRONG, and may be anybody: signed in or
// not, for a connection or for none, they read the same. Nobody is asked anything, no state is
// used up, and the log has no warning of them. Nobody leaves without a state, though.
func TestAnArrivalWithoutAStateIsNoMistake(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	s, ada := newStage(t), person("ada.admin")
	state := s.begins(s.pages, ada, create)
	s.says[authz.ActionSetupConnect] = authz.Decision{Reason: authz.ReasonNoGrant}
	arrives := func(who context.Context, path string) *httptest.ResponseRecorder {
		return s.answers(httptest.NewRequest(http.MethodGet, path+"?installation_id=81&setup_action=install&code="+code, nil).WithContext(who))
	}
	const agents = base + "/dashboard#/company/integrations/robots?tab=agents"
	var first string
	for name, who := range map[string]context.Context{
		"somebody signed in":           as(ada),
		"nobody":                       iam.WithAnonymous(t.Context()),
		"whoever this node can't tell": iam.WithUnresolved(t.Context(), errors.New("the directory is away")),
	} {
		rec := arrives(who, "/trips/robots")
		s.page(rec, http.StatusOK, state, "You are back from the app", "nothing to take over", `press "Done, check again"`, `<a href="`+agents+`">`)
		if first = cmp.Or(first, rec.Body.String()); rec.Body.String() != first {
			t.Errorf("%s reads something else:\n%s", name, rec.Body)
		}
		if elsewhere := arrives(who, "/trips/nowhere").Body.String(); elsewhere != strings.ReplaceAll(first, "robots", "nowhere") {
			t.Errorf("%s is told that there is no such connection:\n%s", name, elsewhere)
		}
	}
	s.page(arrives(as(ada), "/trips/a%22%2Fb"), http.StatusOK, state, `/company/integrations/a%22%2Fb?tab=agents">`)
	if s.landed(0, "without a state"); len(s.asked) != 0 || logs.Len() != 0 {
		t.Errorf("the company is asked about %v, and the log has %s", s.asked, &logs)
	}
	s.page(arrives(as(ada), "/trips/robots/go"), http.StatusBadRequest, state, "Begin again in Crewlet")
	delete(s.says, authz.ActionSetupConnect)
	if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
		t.Errorf("whoever has one lands on %d after that", rec.Code)
	}
}

// WHOEVER IS NOT SIGNED IN HERE IS TOLD SO, AND NOTHING IS USED UP: they sign in and reload the
// page. A token acts for somebody without being their browser, and a browser that the guard has
// something against goes no further than it would anywhere else.
func TestWhoeverIsNotSignedInCanStillGoOn(t *testing.T) {
	t.Parallel()
	ada := person("ada.admin")
	token := ada
	token.Via = iam.MachineTokenName(uuid.NewString())
	refused := func() context.Context {
		r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(as(ada))
		return auth.WithRefusal(r, &auth.Refusal{Status: http.StatusForbidden, Code: httpjson.CodeSeatUnavailable, Detail: "your seat is gone"}).Context()
	}
	for name, c := range map[string]struct {
		who    context.Context
		status int
		says   []string
	}{
		"nobody":  {iam.WithAnonymous(t.Context()), http.StatusUnauthorized, []string{"Sign in to Crewlet first", "Then reload this page", base + "/dashboard"}},
		"a token": {as(token), http.StatusUnauthorized, []string{"Sign in to Crewlet first"}},
		"whoever this node can't tell": {iam.WithUnresolved(t.Context(), errors.New("the directory is away")),
			http.StatusServiceUnavailable, []string{"can't go on right now", "Reload this page"}},
		"a session the guard refuses": {refused(), http.StatusForbidden, []string{"<p>Your seat is gone.</p>", "Then reload this page"}},
	} {
		s := newStage(t)
		state := s.begins(s.pages, ada, create)
		for _, path := range []string{"/trips/robots/go", "/trips/robots"} {
			rec := s.opens(c.who, path, state, "&code="+code)
			s.page(rec, c.status, state, c.says...)
			if (rec.Header().Get("Retry-After") != "") != (c.status == http.StatusServiceUnavailable) {
				t.Errorf("%s: Retry-After is %q", name, rec.Header().Get("Retry-After"))
			}
		}
		if s.landed(0, name); len(s.asked) != 0 {
			t.Errorf("%s: the company is asked about %v", name, s.asked)
		}
		if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: signed in, they land on %d", name, rec.Code)
		}
	}
}

// WHAT THE BUTTON ASKED OF THEM IS ASKED AGAIN, of both the verbs it asks: whoever lost either
// meanwhile goes no further. How long ago they proved who they are is not: they had just done so
// for the button.
func TestWhatTheButtonAskedIsAskedAgain(t *testing.T) {
	t.Parallel()
	ada := person("ada.admin")
	for _, verb := range []authz.Action{authz.ActionSetupConnect, authz.ActionSecretWrite} {
		for name, c := range map[string]struct {
			says   authz.Decision
			status int
		}{
			"they may not":         {authz.Decision{Reason: authz.ReasonNoGrant}, http.StatusForbidden},
			"this node can't tell": {authz.Decision{Err: errors.New("the chart is away")}, http.StatusServiceUnavailable},
			"their proof is old":   {authz.Decision{Reason: authz.ReasonStepUp}, http.StatusSeeOther},
		} {
			s := newStage(t)
			state := s.begins(s.pages, ada, create)
			s.says[verb] = c.says
			for _, path := range []string{"/trips/robots/go", "/trips/robots"} {
				if rec := s.opens(as(ada), path, state, "&code="+code); rec.Code != c.status {
					t.Errorf("%s, %s: %s answers %d, want %d", verb, name, path, rec.Code, c.status)
				}
			}
			if c.status == http.StatusSeeOther {
				continue
			}
			s.landed(0, string(verb)+", "+name)
			delete(s.says, verb)
			if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
				t.Errorf("%s, %s: allowed again, they land on %d", verb, name, rec.Code)
			}
		}
	}
}

// A TRIP ENDS WITH THE SESSION IT WAS BEGUN IN, whichever browser of theirs somebody is back in,
// at both pages; the one that follows it is begun where they landed. Where nobody can tell whether
// the session stands nobody goes on, and nothing is used up.
//
// Mutations: ask of the session they are back in; have what they bring kept while that one stands;
// go on where nobody can tell; begin the next one in the session of the last.
func TestATripEndsWithTheSessionItWasBegunIn(t *testing.T) {
	t.Parallel()
	ada := person("ada.admin")
	elsewhere := ada
	elsewhere.Via = iam.SessionName(uuid.NewString())
	for name, tc := range map[string]struct {
		why    error
		status int
	}{
		"it has ended":   {nil, http.StatusBadRequest},
		"nobody can say": {errors.New("the identity log is away"), http.StatusServiceUnavailable},
	} {
		s := newStage(t)
		state := s.begins(s.pages, elsewhere, create)
		s.over[elsewhere.Via] = tc.why
		for _, path := range []string{"/trips/robots/go", "/trips/robots"} {
			s.page(s.opens(as(ada), path, state, "&code="+code), tc.status, state)
		}
		s.landed(0, name)
		delete(s.over, elsewhere.Via)
		s.back = func(context.Context) (string, error) { return "approve", nil }
		next, on := strings.CutPrefix(s.lands(ada, state).Header().Get("Location"), base+"/trips/robots/go?state=")
		if s.landed(1, name+", and stands again"); !on {
			t.Fatalf("%s: standing again, they go on at %q", name, next)
		}
		if s.begun[0] != elsewhere.Via {
			t.Errorf("%s: what they bring is kept while %s stands, want %s, which they set out in", name, s.begun[0], elsewhere.Via)
		}
		s.over[elsewhere.Via] = nil
		if rec := s.opens(as(ada), "/trips/robots/go", next); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: once the first session is over the next trip answers %d", name, rec.Code)
		}
	}
}

// NOBODY GETS IN WHILE IT CAN'T BE TOLD whether a state was used or handed out, and nobody loses
// theirs to that either.
func TestARegistryThatIsAwayLetsNobodyIn(t *testing.T) {
	t.Parallel()
	ada := person("ada.admin")
	for _, down := range []string{"trip|used|", "trip|out|"} {
		s := newStage(t)
		state := s.begins(s.pages, ada, create)
		s.claims.down = down
		s.page(s.lands(ada, state), http.StatusServiceUnavailable, state, "Reload this page")
		s.landed(0, down)
		s.claims.down = ""
		if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: with the registry back they land on %d", down, rec.Code)
		}
	}
	s := newStage(t)
	s.claims.down = "trip|out|"
	if address, err := s.pages.Start(t.Context(), create, ada); !errors.Is(err, coord.ErrUnavailable) || address != "" {
		t.Errorf("a trip begins at %q, %v with the registry away", address, err)
	}
}

// NOR DOES A LOOK-UP WHOSE ANSWER IS LOST HAND A STATE OUT: one that somebody sealed under the
// fleet's own key is refused the next time too.
//
// Mutation: look it up by claiming it.
func TestALookUpHandsNoStateOut(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	forged := s.sealedAs("trips/state", s.begins(s.pages, ada, create), ada.Via, iam.SessionName(uuid.NewString()))
	s.claims.lost = "trip|out|"
	s.page(s.lands(ada, forged), http.StatusServiceUnavailable, forged, "Reload this page")
	s.claims.lost = ""
	s.page(s.lands(ada, forged), http.StatusBadRequest, forged, "Begin again in Crewlet")
	s.landed(0, "one that was never handed out")
}

// WHAT IS NOT THERE ANY MORE IS SAID BEFORE ANYTHING IS USED UP, with what to do about an app that
// was made meanwhile: put back, it can be gone on with.
func TestATripThatIsGoneIsSaidFirst(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	state := s.begins(s.pages, ada, create)
	s.gone = &seataccess.Refusal{Said: "The company has no agent dev any more", Remedy: "Hire them again"}
	for _, path := range []string{"/trips/robots/go", "/trips/robots"} {
		s.page(s.opens(as(ada), path, state, "&code="+code), http.StatusConflict, state,
			"The company has no agent dev any more.", "Hire them again.", "delete it there", row)
	}
	s.gone = errors.New("the company can't be read")
	s.page(s.lands(ada, state), http.StatusServiceUnavailable, state, "Reload this page")
	s.landed(0, "it is gone")
	s.gone = nil
	if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
		t.Errorf("put back, they land on %d", rec.Code)
	}
}

// THE NEXT TRIP FOLLOWS AT ONCE, with a state of its own that is good for that one. Where none can
// be made they are at the agent's row, which has its button.
func TestTheNextTripFollowsAtOnce(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	s.back = func(context.Context) (string, error) { return "approve", nil }
	first := s.begins(s.pages, ada, create)
	next, ok := strings.CutPrefix(s.lands(ada, first).Header().Get("Location"), base+"/trips/robots/go?state=")
	if !ok || next == first {
		t.Fatalf("they go on at %q", next)
	}
	if rec := s.opens(as(ada), "/trips/robots/go", next); rec.Code != http.StatusSeeOther ||
		s.asked[len(s.asked)-1] != (trips.Trip{Connection: "robots", Agent: "dev", Name: "approve"}) {
		t.Errorf("the next one answers %d for %+v", rec.Code, s.asked[len(s.asked)-1])
	}
	last := s.begins(s.pages, ada, create)
	s.back = func(context.Context) (string, error) {
		s.claims.down = "trip|out|"
		return "approve", nil
	}
	if rec := s.lands(ada, last); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != row {
		t.Errorf("with no way on they get %d %q, want the agent's row", rec.Code, rec.Header().Get("Location"))
	}
}

// WHY NOTHING CAME OF IT IS SAID, in words that are somebody else's and only words here: what the
// app refuses with the address it gave, and what went wrong with where to begin again.
func TestWhyNothingCameOfItIsSaid(t *testing.T) {
	t.Parallel()
	ada := person("ada.admin")
	refused := &seataccess.Refusal{Said: `That is <b onclick="x">Bob's</b> robot`, Remedy: "Approve it as Dev", ActionURL: "https://acme.example.com/apps/1"}
	fault := errors.New("Acme Robots: the vault is away")
	for name, c := range map[string]struct {
		err    error
		status int
		says   []string
	}{
		"a refusal": {refused, http.StatusConflict, []string{`That is <b onclick="x">Bob's</b> robot.`, "Approve it as Dev.", `href="https://acme.example.com/apps/1"`, "Open Acme Robots"}},
		"a fault":   {fault, http.StatusInternalServerError, []string{"Acme Robots: the vault is away.", "Press the button on the agent's row again.", "delete it there", row}},
	} {
		s := newStage(t)
		state := s.begins(s.pages, ada, create)
		s.out = func(string) (trips.Way, error) { return trips.Way{}, c.err }
		s.back = func(context.Context) (string, error) { return "approve", c.err }
		there := s.opens(as(ada), "/trips/robots/go", state)
		s.page(there, c.status, state, append(c.says, "Crewlet can't send you to Acme Robots now")...)
		here := s.lands(ada, state)
		s.page(here, c.status, state, append(c.says, "Acme Robots is not set up for Dev (@dev)")...)
		if strings.Contains(there.Body.String()+here.Body.String(), "<b onclick") {
			t.Errorf("%s: words are taken as markup:\n%s", name, here.Body)
		}
	}
}

// WHAT HAS BEGUN ENDS WITHOUT THEM: the app hands a code out once, so somebody who closes the tab,
// or a proxy that waits no longer, must not stop it from being sealed. It has an end all the same.
func TestALandingOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	ctx, leaves := context.WithCancel(as(ada))
	s.back = func(ctx context.Context) (string, error) {
		leaves()
		_, ends := ctx.Deadline()
		if ctx.Err() != nil || !ends {
			t.Errorf("the program is asked under %v with an end %v", ctx.Err(), ends)
		}
		if who, how := iam.From(ctx); how != iam.Resolved || who.ID != ada.ID {
			t.Errorf("it is asked for %v, %v", who, how)
		}
		return "", nil
	}
	s.opens(ctx, "/trips/robots", s.begins(s.pages, ada, create), "&code="+code)
	s.landed(1, "they left")
}

// AN ADDRESS LONGER THAN ANY APP MAKES reaches no program and uses nothing up.
func TestALongAddressIsTurnedAway(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	state := s.begins(s.pages, ada, create)
	s.page(s.opens(as(ada), "/trips/robots", state, "&note="+strings.Repeat("a", 16<<10)), http.StatusBadRequest, state, "Begin again in Crewlet")
	s.landed(0, "too long")
	if rec := s.lands(ada, state); rec.Code != http.StatusSeeOther {
		t.Errorf("after that they land on %d", rec.Code)
	}
}

// A FORM IS SENT FROM A PAGE OF OURS TO THE ONE ADDRESS IT IS FOR, by the browser of whoever is to
// make the app. Nothing in a field ends the form early, and the page runs its own script alone. An
// address that a page can't be held to gets none, and is not quoted.
func TestAFormGoesToOneAddress(t *testing.T) {
	t.Parallel()
	s, ada := newStage(t), person("ada.admin")
	state := s.begins(s.pages, ada, create)
	manifest := `{"name":"Dev's robot"}"></form><script>alert(1)</script>`
	address := "https://acme.example.com/apps/new?state="
	s.out = func(state string) (trips.Way, error) {
		return trips.Way{URL: address + state, Form: map[string]string{"manifest": manifest, "kind": "robot"}}, nil
	}
	rec := s.opens(as(ada), "/trips/robots/go", state)
	body, policy := rec.Body.String(), rec.Header().Get("Content-Security-Policy")
	_, scripts := pagepolicy.InlineBlocks(rec.Body.Bytes())
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || len(scripts) != 1 ||
		!strings.Contains(policy, "; script-src "+pagepolicy.Hash(scripts[0])+";") ||
		!strings.Contains(policy, "; form-action https://acme.example.com/apps/new;") {
		t.Fatalf("got %d under %q with %d scripts", rec.Code, policy, len(scripts))
	}
	if strings.Count(body, "</form>") != 1 || strings.Contains(body, "<script>alert") {
		t.Errorf("a field is taken as markup:\n%s", body)
	}
	for _, want := range []string{`action="` + address + state + `"`, `name="kind" value="robot"`, `value="` + manifest + `"`,
		"<button>Create the robot at Acme</button>", "On to Acme Robots"} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	address = "https://[2001:db8::1]/apps/new?state="
	rec = s.opens(as(ada), "/trips/robots/go", state)
	s.page(rec, http.StatusInternalServerError, state, "Crewlet can't send you to Acme Robots now")
	if strings.Contains(rec.Body.String(), "2001:db8") {
		t.Errorf("the page quotes the address:\n%s", rec.Body)
	}
}

// NOTHING THAT COMES OR GOES IN AN ADDRESS IS LOGGED: the state, the code and where a person is
// sent are as good as a password for a while. Who did what, for which agent and why it failed are.
func TestNoAddressIsLogged(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	s, ada := newStage(t), person("ada.admin")
	var states []string
	leaves := func() string {
		states = append(states, s.begins(s.pages, ada, create))
		return states[len(states)-1]
	}
	land := func(ctx context.Context, state string) {
		s.opens(ctx, "/trips/robots/go", state)
		s.opens(ctx, "/trips/robots", state, "&code="+code)
		s.opens(ctx, "/trips/robots", state, "&code="+code)
	}
	land(as(ada), leaves())
	land(iam.WithAnonymous(t.Context()), leaves())
	land(iam.WithUnresolved(t.Context(), nil), leaves())
	land(as(person("bob.admin")), leaves())
	s.back = func(context.Context) (string, error) { return "", errors.New("the vault is away") }
	land(as(ada), leaves())
	s.gone = errors.New("no company")
	land(as(ada), leaves())
	s.gone, s.says[authz.ActionSecretWrite] = nil, authz.Decision{Reason: authz.ReasonNoGrant}
	land(as(ada), leaves())
	said := logs.String()
	for _, never := range append(states, code, "acme.example.com") {
		if strings.Contains(said, never) {
			t.Errorf("the log has %q", cmp.Or(never[:min(len(never), 24)], "nothing"))
		}
	}
	seen := map[string]int{}
	for line := range strings.Lines(said) {
		for event, has := range map[string][]string{
			`"trip_landed"`: {`"by":"ada.admin"`, `"agent":"dev"`}, `"trip_failed"`: {`"by":"ada.admin"`, `"agent":"dev"`, `"error":`},
			`"trip_refused"`: {`"by":"`, `"why":`}, `"trip_undecided"`: {`"error":`},
		} {
			if !strings.Contains(line, event) {
				continue
			}
			seen[event]++
			for _, want := range has {
				if !strings.Contains(line, want) {
					t.Errorf("a line of the log lacks %s: %s", want, line)
				}
			}
		}
	}
	if len(seen) != 4 || !strings.Contains(said, "the vault is away") || !strings.Contains(said, `"by":"bob.admin"`) {
		t.Errorf("the log has %v, of four that are told, or not why it failed, or not who came with a state of somebody else's:\n%s", seen, said)
	}
}
