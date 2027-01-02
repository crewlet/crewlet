package browserapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// resolved is p as the guard hands them to a route: a person by their session
// cookie, resolved through it, and anybody else as given, as every request
// here hands them over.
func (s *surface) resolved(t *testing.T, p iam.Principal) iam.Principal {
	t.Helper()
	cookie, person := s.sessions.cookies[p.ID]
	if !person || p.Via != "" {
		return p
	}
	var (
		got iam.Principal
		how iam.Resolution
	)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/executors/t1/browser", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: cookie})
	r.Header.Set("X-Crewlet-Reader", p.ID.String())
	s.guard.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, how = iam.From(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), r)
	if how != iam.Resolved || got.ID != p.ID {
		t.Fatalf("the guard resolved %s's cookie %s, as %+v", p.Login, how, got)
	}
	return got
}

// offered is `may_control` on the browser's state as p reads it, through the
// surface's wrapper of the question's reader, and whether p reads it at all.
func (s *surface) offered(t *testing.T, p iam.Principal, turn, launch uuid.UUID) (may, read bool) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: s.svc.Offering(s.views),
		Audience: sandboxtest.Audiences{}, Sandbox: s.runs, Chart: s.chart})
	answer, err := r.Answer(iam.WithPrincipal(t.Context(), s.resolved(t, p)), "executor_browser",
		map[string]any{"turn_id": turn.String(), "launch_id": launch.String()})
	if err != nil {
		return false, false
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	may, sent := wire["may_control"].(bool)
	if !sent {
		t.Fatalf("the state was answered %s, with no may_control", raw)
	}
	return may, true
}

// framesOf is the stream's address for launch of turn.
func framesOf(turn, launch uuid.UUID) string {
	return "/executors/" + turn.String() + "/browser/frames?launch_id=" + launch.String()
}

// THE VIEW OFFERS CONTROL EXACTLY WHERE A TAKE IS ADMITTED (ADR-0191):
// `may_control`, on the state and a stream, is the take's own admission (the
// control verb, for a person signed in through their own session, on the seat
// the record's seal names) beside a browser a take can hold, so the state, a
// stream's start and a take agree over readers and records, and as published
// companies move the seat into and out of the reader's lead on an open stream,
// which is kept; a browser whose state refuses a take is offered nobody.
//
// Mutations, each red: decide it as the watch is; decide the verb on the
// record's plain handle; skip iam.SignedInPerson; drop the hold's Kept; have
// Offering hand the reader back unwrapped; have a take hold a ready browser
// telling no control.
func TestTheViewOffersControlExactlyWhereATakeIsAdmitted(t *testing.T) {
	t.Parallel()
	bound := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Login: iam.TokenLogin("ci"), Seat: "ana",
		Stage: iam.StageActive}
	exchanged := bound
	exchanged.Via = iam.SessionName(uuid.NewString())
	honest := func(s *surface) (uuid.UUID, uuid.UUID) { return s.run("swe") }
	forged := func(s *surface) (uuid.UUID, uuid.UUID) {
		turn, launch := s.run("ops")
		s.runs.mu.Lock()
		defer s.runs.mu.Unlock()
		run := s.runs.by[turn.String()]
		run.AgentHandle = "swe"
		s.runs.by[turn.String()] = run
		return turn, launch
	}
	unsealed := func(s *surface) (uuid.UUID, uuid.UUID) {
		turn, launch := s.run("swe")
		s.controls.mu.Lock()
		delete(s.controls.anchors, turn.String())
		s.controls.mu.Unlock()
		return turn, launch
	}
	unrecorded := func(*surface) (uuid.UUID, uuid.UUID) { return uuid.New(), uuid.New() }
	w := &watches{}
	s := newSurface(t, w)
	for _, c := range []struct {
		name   string
		as     iam.Principal
		record func(*surface) (uuid.UUID, uuid.UUID)
		want   bool
	}{
		{"the seat's lead", ana, honest, true},
		{"an administrator", root, honest, true},
		{"the plain handle's lead, on an anchor naming another seat", ana, forged, false},
		{"an administrator, on an anchor naming another seat", root, forged, true},
		{"the seat's lead, on an anchor that does not open", ana, unsealed, false},
		{"an administrator, on an anchor that does not open", root, unsealed, false},
		{"the seat's lead, on a run no record names", ana, unrecorded, false},
		{"the lead's machine token", token(ana), honest, false},
		{"a Tier A token bound to the lead", bound, honest, false},
		{"a session exchanged from that token", exchanged, honest, false},
	} {
		turn, launch := c.record(s)
		reported := s.controls.reports.Load()
		may, read := s.offered(t, c.as, turn, launch)
		resp := s.serve(t, request{as: c.as, target: framesOf(turn, launch)})
		if code := resp.code(); !read || code != http.StatusOK {
			t.Fatalf("%s: the state was read %v and the stream answered %d, want both", c.name, read, code)
		}
		resp.next(t)
		i := w.asked() - 1
		told := w.stream(i).admitted()
		resp.leave()
		// NEITHER READ SAYS WHY AN ANCHOR DOES NOT OPEN, which a gesture it
		// refuses alone reports. Mutation: report it as it is opened, and a
		// reader's every poll is a line in the log.
		if n := s.controls.reports.Load() - reported; n != 0 {
			t.Errorf("%s: reading the state and the stream reported the anchor %d times, want none", c.name, n)
		}
		status, body := s.take(t, c.as, turn, launch, uuid.New())
		if admitted := status == http.StatusAccepted; admitted != c.want {
			t.Fatalf("%s: a take answered %d %v, want admitted %v", c.name, status, body, c.want)
		}
		if may != c.want {
			t.Errorf("%s: the state offers control %v, where a take answers %d", c.name, may, status)
		}
		if start := w.spec(i).TakeAdmitted; start != c.want || len(told) == 0 || told[len(told)-1] != c.want {
			t.Errorf("%s: the stream started admitting a take %v and was told %v, where a take answers %d",
				c.name, start, told, status)
		}
	}

	t.Run("published companies move it on an open stream", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := &watches{}
			s := newSurface(t, w)
			turn, launch := forged(s)
			resp := s.serve(t, request{as: ana, target: framesOf(turn, launch)})
			if code := resp.code(); code != http.StatusOK {
				t.Fatalf("answered %d, want the stream", code)
			}
			resp.next(t)
			// THE OPENING'S OWN DECISION SETTLES FIRST, as ends_test's cases.
			synctest.Wait()
			for _, step := range []struct {
				name    string
				publish func()
				want    bool
			}{
				{"its start, ana leading swe alone", func() {}, false},
				{"a company in which ana leads ops too", func() { s.chart.leadToo("ana", "ops") }, true},
				{"a company in which ana leads swe alone again", func() { s.chart.lead("ana", "swe") }, false},
			} {
				step.publish()
				s.held.CompanyPublished()
				synctest.Wait()
				if told := w.stream(0).admitted(); len(told) == 0 || told[len(told)-1] != step.want {
					t.Errorf("after %s the stream was told %v, want %v last", step.name, told, step.want)
				}
				if may, _ := s.offered(t, ana, turn, launch); may != step.want {
					t.Errorf("after %s the state offers control %v, want %v", step.name, may, step.want)
				}
				// EACH TAKE IS LET GO, so the next is decided afresh rather
				// than answered by the tenure this one holds.
				want, take := http.StatusForbidden, uuid.New()
				if step.want {
					want = http.StatusAccepted
				}
				status, body := s.take(t, ana, turn, launch, take)
				if status != want {
					t.Errorf("after %s a take answered %d %v, want %d", step.name, status, body, want)
				}
				if epoch, _ := body["epoch"].(float64); status == http.StatusAccepted {
					s.release(t, ana, turn, launch, take, int64(epoch))
				}
			}
			// THE STREAM WAS KEPT throughout: what it holds now is written.
			w.stream(0).hand(screen.Record{View: &screen.StreamView{Tabs: []browser.Tab{}}})
			if rec, head := resp.next(t); rec.Kind != browserapi.KindView {
				t.Errorf("the stream wrote %v, want the view: an offer withdrawn ends nothing", head)
			}
			resp.leave()
		})
	})

	// WHAT THE BROWSER'S OWN STATE REFUSES A TAKE IS OFFERED NOBODY: the
	// seat's lead, whose take is admitted, is offered no browser the take then
	// finds unready, unable to hold the agent off or not yet able to say,
	// silent, or no longer running, the state's outcome and control saying
	// why; a browser somebody else holds is offered still, the store's to
	// answer at the take, as the state's control says who holds it.
	t.Run("what the browser's state refuses a take is offered nobody", func(t *testing.T) {
		t.Parallel()
		s := newSurface(t, &watches{})
		checkedIn := &screen.Checkin{Connected: true}
		for _, c := range []struct {
			name    string
			view    *screen.Status
			held    bool
			offered bool
			status  int
			code    string
		}{
			{"a box that plays no hold", &screen.Status{Outcome: screen.OutcomeReady, ControlServed: true,
				Checkin: checkedIn}, false, false, http.StatusConflict, "control_unavailable"},
			{"a holder serving no control", &screen.Status{Outcome: screen.OutcomeReady, Checkin: checkedIn},
				false, false, http.StatusConflict, "control_unavailable"},
			{"a box not yet checked in", &screen.Status{Outcome: screen.OutcomeReady, ControlServed: true},
				false, false, http.StatusServiceUnavailable, "unavailable"},
			{"a holder that did not answer", &screen.Status{Outcome: screen.OutcomeOwnerSilent, Node: "node-b"},
				false, false, http.StatusServiceUnavailable, "unavailable"},
			{"a box whose relay went silent, its hold told", &screen.Status{Outcome: screen.OutcomeHelperSilent,
				Checkin: checkedIn, ControlServed: true, Control: &screen.StatusControl{Phase: control.PhaseFree}},
				false, false, http.StatusConflict, "no_browser"},
			{"a box a park keeps", &screen.Status{Outcome: screen.OutcomeBoxPaused}, false, false,
				http.StatusConflict, "no_browser"},
			{"a run no longer running", &screen.Status{Outcome: screen.OutcomeNotRunning,
				RecordStatus: screen.StatusEnded}, false, false, http.StatusConflict, "not_running"},
			{"a browser somebody else holds", nil, true, true, http.StatusConflict, "browser_held"},
		} {
			turn, launch := s.run("swe")
			if c.view != nil {
				s.views.mu.Lock()
				s.views.by[launch] = *c.view
				s.views.mu.Unlock()
			}
			if c.held {
				if status, body := s.take(t, root, turn, launch, uuid.New()); status != http.StatusAccepted {
					t.Fatalf("%s: root's take answered %d %v, want 202", c.name, status, body)
				}
			}
			may, _ := s.offered(t, ana, turn, launch)
			status, body := s.take(t, ana, turn, launch, uuid.New())
			if may != c.offered || status != c.status || body["error"] != c.code {
				t.Errorf("%s: the state offers control %v and a take answered %d %v, want it offered %v and "+
					"%d %s", c.name, may, status, body, c.offered, c.status, c.code)
			}
		}
	})
}

// AN OFFER IS DECIDED ON THE RECORD ITS READ WAS DECIDED ON: may_control
// reads no run record of its own, so the browser's state reads the run's
// record once, for its own decision, and a stream once as it starts, however
// often its hold decides the offer again.
//
// Mutation: read the record again to decide the offer, and the state reads it
// twice, a stream once more at each decision of its hold.
func TestAnOfferIsDecidedOnTheRecordItsReadWasDecidedOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &watches{}
		s := newSurface(t, w)
		turn, launch := s.run("swe")
		before := s.runs.reads.Load()
		if may, _ := s.offered(t, ana, turn, launch); !may {
			t.Fatal("the seat's lead is not offered its browser")
		}
		if n := s.runs.reads.Load() - before; n != 1 {
			t.Errorf("a read of the browser's state read the run's record %d times, want once", n)
		}
		before = s.runs.reads.Load()
		resp := s.serve(t, request{as: ana, target: framesOf(turn, launch)})
		if code := resp.code(); code != http.StatusOK {
			t.Fatalf("answered %d, want the stream", code)
		}
		resp.next(t)
		synctest.Wait()
		s.held.CompanyPublished()
		synctest.Wait()
		if told := w.stream(0).admitted(); len(told) < 2 {
			t.Fatalf("the stream was told %v, want its start and the company's decision", told)
		}
		if n := s.runs.reads.Load() - before; n != 1 {
			t.Errorf("a stream whose hold decided its offer again read the run's record %d times, want once", n)
		}
		resp.leave()
	})
}

// A NODE SERVING NO TAKE OFFERS NONE ON A STREAM: where its store offers no
// control class, the seat's lead and an administrator each watch its browser
// offered nothing, at the stream's start and at a published company, and the
// stream is kept.
//
// Mutation: decide the offer on such a node too, and the stream's start asks
// a control the node does not have.
func TestANodeServingNoTakeOffersNoneOnAStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &watches{}
		s := newSurfaceServingNoTake(t, w, readyRun())
		for i, as := range []iam.Principal{ana, root} {
			resp := s.serve(t, request{as: as, target: frames})
			if code := resp.code(); code != http.StatusOK {
				t.Fatalf("%s's stream answered %d, want the stream", as.Login, code)
			}
			resp.next(t)
			synctest.Wait()
			s.held.CompanyPublished()
			synctest.Wait()
			if start, told := w.spec(i).TakeAdmitted, w.stream(i).admitted(); start || len(told) < 2 ||
				slices.Contains(told, true) {

				t.Errorf("%s's stream started admitting a take %v and was told %v, want none admitted at its "+
					"start and the company's decision", as.Login, start, told)
			}
			w.stream(i).hand(screen.Record{View: &screen.StreamView{Tabs: []browser.Tab{}}})
			if rec, head := resp.next(t); rec.Kind != browserapi.KindView {
				t.Errorf("%s's stream wrote %v, want the view", as.Login, head)
			}
			resp.leave()
		}
	})
}
