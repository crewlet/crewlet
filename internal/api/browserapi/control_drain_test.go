package browserapi_test

import (
	"cmp"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// A DRAINING NODE TAKES NO NEW HOLD AND SERVES ONE TAKEN BEFORE (the package
// doc's "The drain"). Before the drain, a take reads nothing of the store's but
// what its own writes answer. Once the drain begins, a take the store holds
// nothing of is answered the drain's own refusal on the one read that tells
// so: no run's record read, nothing written to the store, nothing recorded or
// told. A hold taken before the drain is renewed, acted in, handed back and
// let go as it would be with no drain, the drain refusing none of them.
//
// Mutations, each red: drop the take's question to the drain; read the
// store's record before asking it; ask it after the take's admission; ask it
// of every request on the route.
func TestADrainingNodeTakesNoNewHoldAndServesOneTakenBefore(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	other, otherLaunch := s.run("swe")
	otherTake := uuid.New()
	status, body := s.take(t, ana, other, otherLaunch, otherTake)
	if status != http.StatusAccepted {
		t.Fatalf("the take before the drain answered %d %v", status, body)
	}
	if n := s.controls.reads.Load(); n != 0 {
		t.Errorf("two takes before the drain read the store's record %d times, want none", n)
	}
	otherEpoch := int64(body["epoch"].(float64))
	s.drain.begun.Store(true)

	fresh, freshLaunch := s.run("swe")
	runs, stored, told := s.runs.reads.Load(), s.controls.reads.Load(), len(s.views.toldSince(0))
	writes, gestured := s.controls.renewals.Load()+s.controls.ends.Load(), len(s.audit.gestured())
	status, header, body := s.answer(t, ana, http.MethodPut, fresh, "",
		map[string]any{"launch_id": freshLaunch, "take": uuid.New()})
	if status != http.StatusServiceUnavailable || body["error"] != "draining" || header.Get("Retry-After") != "30" ||
		s.drain.refused.Load() != 1 {
		t.Fatalf("a take during the drain answered %d %v (Retry-After %q), refused by the drain %d times; "+
			"want the drain's own refusal, once", status, body, header.Get("Retry-After"), s.drain.refused.Load())
	}
	_, found := s.tenure(t, freshLaunch)
	if read := s.controls.reads.Load() - stored; found || read != 1 || s.runs.reads.Load() != runs ||
		s.controls.renewals.Load()+s.controls.ends.Load() != writes || len(s.audit.gestured()) != gestured ||
		len(s.views.toldSince(told)) != 0 {
		t.Errorf("a take the drain refused read the store's record %d times and %d run records, left the store "+
			"holding a hold %v, recorded %d gestures and told %d changes; want one read of the store's and "+
			"nothing else", read, s.runs.reads.Load()-runs, found, len(s.audit.gestured())-gestured,
			len(s.views.toldSince(told)))
	}

	if status, body := s.renew(t, ana, turn, launch, take, epoch); status != http.StatusOK {
		t.Errorf("a renewal during the drain answered %d %v, want 200", status, body)
	}
	if status, _, body := s.act(t, ana, turn, launch, take, epoch, 1, typed("approve")); status != http.StatusOK ||
		body["result"] != "applied" {
		t.Errorf("a batch during the drain answered %d %v, want it applied", status, body)
	}
	if status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone,
		"Approved."); status != http.StatusOK || body["note"] != string(browserapi.NoteDelivered) {
		t.Errorf("a hand-back during the drain answered %d %v, want its note delivered", status, body)
	}
	if status := s.release(t, ana, other, otherLaunch, otherTake, otherEpoch); status != http.StatusNoContent {
		t.Errorf("a release during the drain answered %d, want 204", status)
	}
	for _, c := range []struct {
		name   string
		launch uuid.UUID
		epoch  int64
		want   coord.BrowserControlEnd
	}{
		{"the hold handed back", launch, epoch, coord.ControlHandedBack},
		{"the hold let go", otherLaunch, otherEpoch, coord.ControlReleased},
	} {
		held, _ := s.tenure(t, c.launch)
		if tenure, ok := held.Of(c.epoch); !ok || tenure.EndedBy != c.want {
			t.Errorf("%s: the store holds %+v, want it ended %s", c.name, tenure, c.want)
		}
	}
	if n := s.drain.refused.Load(); n != 1 {
		t.Errorf("the drain refused %d requests, want the take alone", n)
	}
}

// drainingHold is a hold on a run's browser taken before its node's drain:
// answered 202 where marked, else left live and unanswered, its take's store
// answer and read back lost; and then the drain begun. asked is its take as
// the store was asked it.
type drainingHold struct {
	s                  *surface
	turn, launch, take uuid.UUID
	epoch              int64
	asked              coord.BrowserControlTake
}

func newDrainingHold(t *testing.T, marked bool) *drainingHold {
	t.Helper()
	s := newSurface(t, &watches{})
	h := &drainingHold{s: s}
	if marked {
		h.turn, h.launch, h.take, _ = s.taken(t)
	} else {
		h.turn, h.launch = s.run("swe")
		h.take = uuid.New()
		s.controls.failing("take", lost)
		s.controls.failing("read", down)
		if r := s.ask(t.Context(), ana, h.turn, h.launch, h.take); r.status != http.StatusServiceUnavailable {
			t.Fatalf("the take whose answer and read back were lost answered %d %v, want 503", r.status, r.body)
		}
		s.controls.failing("take", answered)
		s.controls.failing("read", answered)
	}
	c, _ := s.tenure(t, h.launch)
	held, live := c.Held()
	if !live || held.Answered != marked {
		t.Fatalf("the take before the drain left %+v, want its hold live, answered %v", c.Current, marked)
	}
	h.epoch = held.Epoch
	h.asked = coord.BrowserControlTake{Launch: h.launch, Turn: h.turn, Seat: c.Seat, Owner: held.Owner,
		Holder: held.Holder}
	s.drain.begun.Store(true)
	return h
}

// withdraw has a failed ask of the take let its unanswered hold at epoch go,
// as the ask's cleanup does.
func (h *drainingHold) withdraw(t *testing.T, epoch int64) {
	t.Helper()
	if _, ended, err := h.s.controls.Backend.WithdrawBrowserControl(t.Context(), h.launch, h.asked.Owner,
		epoch); err != nil || !ended {
		t.Errorf("the withdrawal of the hold at epoch %d answered (%v, %v)", epoch, ended, err)
	}
}

// takenAgain has each of the draining node's next rounds renewals find the
// hold it renews let go by a failed ask of the take, and the browser taken
// again by another ask of it: at the last, through a node that is not
// draining, answered 202; at each before it, as the store holds a take whose
// ask has not yet marked it.
func (h *drainingHold) takenAgain(t *testing.T, rounds int) {
	t.Helper()
	peer := h.s.peer(t)
	var round func(left int)
	round = func(left int) {
		h.s.controls.meanwhile("renew", false, func() {
			now, _ := h.s.tenure(t, h.launch)
			held, _ := now.Held()
			h.withdraw(t, held.Epoch)
			if left == 1 {
				if r := peer.ask(t.Context(), ana, h.turn, h.launch, h.take); r.status != http.StatusAccepted {
					t.Errorf("the take asked again through another node answered %d %v, want 202", r.status,
						r.body)
				}
				return
			}
			if _, outcome, err := h.s.controls.Backend.TakeBrowserControl(t.Context(), h.asked,
				coord.BrowserControlTTL); err != nil || outcome != coord.ControlTaken {
				t.Errorf("the take asked again was answered %q (%v), want it taken afresh", outcome, err)
			}
			round(left - 1)
		})
	}
	round(rounds)
}

// A DRAINING NODE ANSWERS A TAKE ASKED AGAIN AS ANY NODE DOES, AND BEGINS NO
// HOLD WITH IT (the package doc's "The drain"). While a hold of it lives, the
// drain's or a later one, it is 202 at that epoch, recorded, marked and
// renewed, never taken; once its answered hold has ended, 409 control_not_held
// past its admission. Racing that end it is over where answered, else a new
// take, refused for the drain, as it is on the store's record alone once its
// hold ended unanswered, or for another tab. Failures are as on any node.
//
// Mutations, each red: refuse every take while draining; keep a hold with the
// store's take; refuse a take whose answered hold has ended, or answer it
// unadmitted; renew another's hold, or none or one past the drain's read;
// admit a take on its own hold ended unanswered.
func TestADrainingNodeAnswersATakeAskedAgainAsAnyNodeDoes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		marked bool
		// before is what happens between the drain's beginning and the ask.
		before func(t *testing.T, h *drainingHold)
		// another has the ask name a take of its own, as another tab does.
		another bool
		status  int
		code    string
		endedBy coord.BrowserControlEnd
		// epoch is the hold a 202 answers, the store's newest: the drained
		// hold where zero.
		epoch int64
		// left is how the ask leaves the drained hold: live where empty.
		left coord.BrowserControlEnd
		// admissions is the run records read as it is asked: its admission's,
		// and those of the asks a case has another node answer meanwhile.
		admissions int64
		renewals   int64
		refused    int64
		told       int
		recorded   []string
	}{
		{name: "its answered hold, live", marked: true, status: http.StatusAccepted, admissions: 1, renewals: 1},
		{name: "its unanswered hold, live", status: http.StatusAccepted, admissions: 1, renewals: 1,
			recorded: []string{"taken@1"}},
		{name: "its unanswered hold, lapsed", before: func(t *testing.T, h *drainingHold) {
			h.s.controls.Advance(coord.BrowserControlTTL)
		}, status: http.StatusServiceUnavailable, code: "draining", left: coord.ControlLapsed, refused: 1},
		{name: "its unanswered hold, let go by a failed ask", before: func(t *testing.T, h *drainingHold) {
			h.withdraw(t, h.epoch)
		}, status: http.StatusServiceUnavailable, code: "draining", left: coord.ControlReleased, refused: 1},
		{name: "its answered hold, let go", marked: true, before: func(t *testing.T, h *drainingHold) {
			h.release(t, h.s)
		}, status: http.StatusConflict, code: "control_not_held", endedBy: coord.ControlReleased,
			left: coord.ControlReleased, admissions: 1},
		{name: "its answered hold, let go, another person holding the browser", marked: true,
			before: func(t *testing.T, h *drainingHold) {
				h.release(t, h.s)
				if status, body := h.s.peer(t).take(t, root, h.turn, h.launch, uuid.New()); status !=
					http.StatusAccepted {
					t.Fatalf("root's take through another node answered %d %v", status, body)
				}
			}, status: http.StatusConflict, code: "control_not_held", endedBy: coord.ControlReleased,
			left: coord.ControlReleased, admissions: 1},
		{name: "its answered hold, revoked, the person refused since", marked: true,
			before: func(t *testing.T, h *drainingHold) {
				h.s.chart.lead("ana", "ops")
				if status, body := h.s.renew(t, ana, h.turn, h.launch, h.take, h.epoch); status !=
					http.StatusForbidden {
					t.Fatalf("the refused renewal answered %d %v", status, body)
				}
			}, status: http.StatusForbidden, code: "unauthorized", left: coord.ControlRevoked, admissions: 1},
		{name: "its answered hold, let go as the take is kept", marked: true,
			before: func(t *testing.T, h *drainingHold) {
				peer := h.s.peer(t)
				h.s.controls.meanwhile("renew", false, func() { h.release(t, peer) })
			}, status: http.StatusConflict, code: "control_not_held", endedBy: coord.ControlReleased,
			left: coord.ControlReleased, admissions: 1, renewals: 1, recorded: []string{"released@1"}},
		{name: "its unanswered hold, lapsing as the take is kept", before: func(t *testing.T, h *drainingHold) {
			// It lapses at whichever write keeps it: the store's take would
			// find it lapsed too, and begin another.
			lapse := func() { h.s.controls.Advance(coord.BrowserControlTTL) }
			h.s.controls.meanwhile("renew", false, lapse)
			h.s.controls.meanwhile("take", false, lapse)
		}, status: http.StatusServiceUnavailable, code: "draining", left: coord.ControlLapsed, admissions: 1,
			renewals: 1, refused: 1},
		{name: "its unanswered hold, let go and taken again through another node as the take is kept",
			before: func(t *testing.T, h *drainingHold) { h.takenAgain(t, 1) },
			status: http.StatusAccepted, epoch: 2, left: coord.ControlReleased, admissions: 2, renewals: 2,
			recorded: []string{"taken@2"}},
		{name: "its unanswered hold, let go and taken again twice as the take is kept",
			before: func(t *testing.T, h *drainingHold) { h.takenAgain(t, 2) },
			status: http.StatusAccepted, epoch: 3, left: coord.ControlReleased, admissions: 2, renewals: 3,
			recorded: []string{"taken@3"}},
		{name: "its answered hold, the renewal's answer lost", marked: true,
			before: func(t *testing.T, h *drainingHold) { h.s.controls.failing("renew", lost) },
			status: http.StatusAccepted, admissions: 1, renewals: 1},
		{name: "its unanswered hold, the renewal's answer lost", before: func(t *testing.T, h *drainingHold) {
			h.s.controls.failing("renew", lost)
		}, status: http.StatusServiceUnavailable, code: "unavailable", left: coord.ControlReleased, admissions: 1,
			renewals: 1, told: 1, recorded: []string{"taken@1", "released@1"}},
		{name: "the store's record unread", marked: true, before: func(t *testing.T, h *drainingHold) {
			h.s.controls.failing("read", down)
		}, status: http.StatusServiceUnavailable, code: "unavailable"},
		{name: "another tab's take", marked: true, another: true, status: http.StatusServiceUnavailable,
			code: "draining", refused: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newDrainingHold(t, c.marked)
			if c.before != nil {
				c.before(t, h)
			}
			s, take, epoch := h.s, h.take, cmp.Or(c.epoch, h.epoch)
			if c.another {
				take = uuid.New()
			}
			was, _ := s.tenure(t, h.launch)
			runs, stored, renewals, told, rows := s.runs.reads.Load(), s.controls.reads.Load(),
				s.controls.renewals.Load(), len(s.views.toldSince(0)), s.rows(h.launch)
			r := s.ask(t.Context(), ana, h.turn, h.launch, take)
			if r.err != nil {
				t.Fatal(r.err)
			}
			switch {
			case r.status != c.status, c.code != "" && r.body["error"] != c.code,
				c.code == "" && epochOf(r) != epoch,
				c.code == "control_not_held" && r.body["ended_by"] != string(c.endedBy),
				c.code == "draining" && r.retry != "30":
				t.Errorf("the take asked again answered %d %v (Retry-After %q), want %d %q at epoch %d, ended_by %q",
					r.status, r.body, r.retry, c.status, c.code, epoch, c.endedBy)
			}
			now, _ := s.tenure(t, h.launch)
			drained, _ := now.Of(h.epoch)
			kept, _ := now.Of(epoch)
			newest := max(was.Current.Epoch, epoch)
			if now.Current == nil || now.Current.Epoch != newest || drained.EndedBy != c.left ||
				c.code == "" && (kept.Ended() || !kept.Answered) {
				t.Errorf("the take asked again left %+v, the drained hold %+v and the hold at epoch %d %+v; want "+
					"nothing taken past epoch %d, the drained hold ended %q, and a 202's hold live and answered",
					now.Current, drained, epoch, kept, newest, c.left)
			}
			if read := s.runs.reads.Load() - runs; read != c.admissions {
				t.Errorf("the take asked again read %d run records, want %d, its admission's and any other "+
					"node's ask's", read, c.admissions)
			}
			if read := s.controls.reads.Load() - stored; c.admissions == 0 && read != 1 {
				t.Errorf("the take answered before its admission read the store's record %d times, want once", read)
			}
			if n := s.controls.renewals.Load() - renewals; n != c.renewals {
				t.Errorf("the take asked again renewed %d times, want %d", n, c.renewals)
			}
			if n := s.drain.refused.Load(); n != c.refused {
				t.Errorf("the drain refused %d takes, want %d", n, c.refused)
			}
			if n := len(s.views.toldSince(told)); n != c.told {
				t.Errorf("the take asked again told the views %d changes, want %d", n, c.told)
			}
			if got, want := s.rows(h.launch), append(rows, c.recorded...); !slices.Equal(got, want) {
				t.Errorf("recorded %q, want %q", got, want)
			}
		})
	}
}

// release is the person letting the hold go through node on.
func (h *drainingHold) release(t *testing.T, on *surface) {
	t.Helper()
	if status := on.release(t, ana, h.turn, h.launch, h.take, h.epoch); status != http.StatusNoContent {
		t.Errorf("the release answered %d", status)
	}
}

// A CONTROL IS BUILT WITH EVERYTHING A TAKE IS SERVED WITH, OR NOT AT ALL: a
// surface offered one without the run records, the holder's view, the seat's
// holder, the company or the node's drain is refused as it is built, rather
// than failing the first gesture that asks the one it lacks.
//
// Mutation: drop the node's drain from the build's question, and a surface
// that would take a hold on a draining node is built.
func TestAControlIsBuiltOnlyWithEverythingATakeIsServedWith(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	for lacking, drop := range map[string]func(*browserapi.Options){
		"the run records":   func(o *browserapi.Options) { o.Runs = nil },
		"the holder's view": func(o *browserapi.Options) { o.Views = nil },
		"the seat's holder": func(o *browserapi.Options) { o.Inputs = nil },
		"the company":       func(o *browserapi.Options) { o.Company = nil },
		"the node's drain":  func(o *browserapi.Options) { o.Drain = nil },
	} {
		o := s.options(true, nil)
		drop(&o)
		if _, err := browserapi.New(o); err == nil {
			t.Errorf("a control without %s was built", lacking)
		}
	}
	if _, err := browserapi.New(s.options(true, nil)); err != nil {
		t.Errorf("a control with everything was refused: %v", err)
	}
}
