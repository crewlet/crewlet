package browserapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// controls is a memory store's control class, counting reads, renewals, ends
// and the reports made of an anchor that names no seat, failing each call as a
// case has it fail, running what a case has happen at a call, and each run's
// sealed anchor by turn: a run no case anchored opens unverified, as a record
// whose seal does not verify. Its clock stands still, so no tenure lapses
// during a case however slowly a loaded machine runs it.
type controls struct {
	*coordmemory.Backend
	reads    atomic.Int64
	renewals atomic.Int64
	ends     atomic.Int64
	reports  atomic.Int64

	mu      sync.Mutex
	anchors map[string]builtin.RunSeat
	fail    map[string]failure
	at      map[hook]func()
}

// hook is a point in a call a case names: before the store is asked, or,
// where after is set, once it answered, before its answer goes back.
type hook struct {
	name  string
	after bool
}

// failure is how the store fails a call a case names ("take", "answer",
// "withdraw", "renew", "end" or "read"): lost applies it and answers an error,
// an answer lost on its way back, and down answers one having applied nothing.
// Both are unknown.
type failure int

const (
	answered failure = iota
	lost
	down
)

var errStore = errors.New("the coordination store did not answer")

func newControls() *controls {
	at := time.Now()
	return &controls{Backend: &coordmemory.Backend{Clock: func() time.Time { return at }},
		anchors: map[string]builtin.RunSeat{}, fail: map[string]failure{}, at: map[hook]func(){}}
}

// failing has the store fail name as f from now on.
func (c *controls) failing(name string, f failure) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail[name] = f
}

// meanwhile has do happen once, on the asker's goroutine, at the next call of
// name: before the store is asked, or, where after is set, once it answered,
// before its answer goes back, a call failing down, which applies nothing,
// included. The call fails as name failed when it was asked.
func (c *controls) meanwhile(name string, after bool, do func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at[hook{name, after}] = do
}

// pause holds the next call of name at the point [controls.meanwhile] names
// until the case lets it go: reached closes once it is held there.
func (c *controls) pause(name string, after bool) (reached <-chan struct{}, letGo func()) {
	held, gone := make(chan struct{}), make(chan struct{})
	c.meanwhile(name, after, func() {
		close(held)
		<-gone
	})
	return held, sync.OnceFunc(func() { close(gone) })
}

// call is do as the store answers it under name's failure, each hook a case
// set on it run at its point, whatever the failure applied.
func call[T, U any](c *controls, name string, do func() (T, U, error)) (T, U, error) {
	c.mu.Lock()
	f, before, after := c.fail[name], c.at[hook{name, false}], c.at[hook{name, true}]
	delete(c.at, hook{name, false})
	delete(c.at, hook{name, true})
	c.mu.Unlock()
	if before != nil {
		before()
	}
	var got T
	var also U
	var err error
	if f != down {
		got, also, err = do()
	}
	if after != nil {
		after()
	}
	if f != answered {
		var t T
		var u U
		return t, u, errStore
	}
	return got, also, err
}

func (c *controls) TakeBrowserControl(ctx context.Context, t coord.BrowserControlTake,
	ttl time.Duration) (coord.BrowserControl, coord.BrowserControlTaken, error) {

	return call(c, "take", func() (coord.BrowserControl, coord.BrowserControlTaken, error) {
		return c.Backend.TakeBrowserControl(ctx, t, ttl)
	})
}

func (c *controls) AnswerBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, ttl time.Duration) (coord.BrowserControl, bool, error) {

	return call(c, "answer", func() (coord.BrowserControl, bool, error) {
		return c.Backend.AnswerBrowserControl(ctx, launch, owner, epoch, ttl)
	})
}

func (c *controls) WithdrawBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64) (coord.BrowserControl, bool, error) {

	c.ends.Add(1)
	return call(c, "withdraw", func() (coord.BrowserControl, bool, error) {
		return c.Backend.WithdrawBrowserControl(ctx, launch, owner, epoch)
	})
}

func (c *controls) RenewBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, ttl time.Duration) (coord.BrowserControl, bool, error) {

	c.renewals.Add(1)
	return call(c, "renew", func() (coord.BrowserControl, bool, error) {
		return c.Backend.RenewBrowserControl(ctx, launch, owner, epoch, ttl)
	})
}

func (c *controls) EndBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, by coord.BrowserControlEnd) (coord.BrowserControl, bool, error) {

	c.ends.Add(1)
	return call(c, "end", func() (coord.BrowserControl, bool, error) {
		return c.Backend.EndBrowserControl(ctx, launch, owner, epoch, by)
	})
}

func (c *controls) BrowserControl(ctx context.Context, launch uuid.UUID) (coord.BrowserControl, bool, error) {
	c.reads.Add(1)
	return call(c, "read", func() (coord.BrowserControl, bool, error) { return c.Backend.BrowserControl(ctx, launch) })
}

func (c *controls) RunSeat(run sandbox.PendingRun) (builtin.RunSeat, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seat, ok := c.anchors[run.TurnID]
	if !ok {
		seat = builtin.RunSeat{Unverified: steer.ErrSeatUnverified}
	}
	if seat.Unverified == nil {
		return seat, func() {}
	}
	return seat, func() { c.reports.Add(1) }
}

// views answers each launch's view as a case set it, else a ready browser
// whose box checked in and plays a hold, free; each told, as screen.Reader
// tells it, may_control where the question admits the asker's take and the
// view is one a take can hold; and keeps each change to a launch's control it
// was told of, with the control the store then held and how many gesture
// records had been published.
type views struct {
	store *controls
	audit *audit

	mu   sync.Mutex
	by   map[uuid.UUID]screen.Status
	told []told
}

// told is a change the views were told of: its launch, the launch's control
// as the store held it, and the gesture records published, when they were
// told.
type told struct {
	launch    uuid.UUID
	held      coord.BrowserControl
	published int
}

func (v *views) Forget(launch uuid.UUID) {
	held, _, _ := v.store.Backend.BrowserControl(context.Background(), launch)
	published := v.audit.published()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.told = append(v.told, told{launch: launch, held: held, published: published})
}

// toldSince is what the views were told after the first n changes.
func (v *views) toldSince(n int) []told {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.told[min(n, len(v.told)):])
}

func (v *views) View(_ context.Context, q screen.ViewQuery) (screen.Status, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	st, ok := v.by[q.LaunchID]
	if !ok {
		st = screen.Status{V: screen.StatusVersion, TurnID: q.TurnID, LaunchID: q.LaunchID,
			Outcome: screen.OutcomeReady, Checkin: &screen.Checkin{Connected: true}, ControlServed: true,
			Control: &screen.StatusControl{Phase: control.PhaseFree}}
	}
	st.MayControl = q.TakeAdmitted && st.Takable()
	return st, nil
}

// run records a running job on a run of its own, whose sealed anchor and
// plain handle both name the seat handle, and answers the run and its job.
func (s *surface) run(handle string) (turn, launch uuid.UUID) {
	turn, launch = uuid.New(), uuid.New()
	agent := uuid.NewString()
	s.runs.set(sandbox.PendingRun{TurnID: turn.String(), LaunchID: launch.String(), AgentHandle: handle,
		AgentID: agent, Status: sandbox.StatusRunning})
	s.controls.mu.Lock()
	s.controls.anchors[turn.String()] = builtin.RunSeat{Agent: agent, Handle: handle}
	s.controls.mu.Unlock()
	return turn, launch
}

// gesture sends method to the run's control as `as`, with body as JSON
// where one is given, query added: a person by their session cookie through
// the guard, naming them as reader; anybody else as the guard would hand them
// over. It answers the status and the body.
func (s *surface) gesture(t *testing.T, as iam.Principal, method string, turn uuid.UUID, query string,
	body any) (int, map[string]any) {

	t.Helper()
	status, _, answer := s.answer(t, as, method, turn, query, body)
	return status, answer
}

// answer is a gesture's whole answer: its status, its header and its body.
func (s *surface) answer(t *testing.T, as iam.Principal, method string, turn uuid.UUID, query string,
	body any) (int, http.Header, map[string]any) {

	t.Helper()
	return s.answerAt(t, as, method, turn.String(), "control"+query, body)
}

// sent is a body sent as it is, declared as contentType.
type sent struct {
	contentType string
	body        []byte
}

// answerAt is [surface.answer] on the run the path spells turn, at the
// browser's route tail names, body sent as JSON unless it is [sent].
func (s *surface) answerAt(t *testing.T, as iam.Principal, method, turn, tail string,
	body any) (int, http.Header, map[string]any) {

	t.Helper()
	return s.answerIn(t.Context(), t, as, method, turn, tail, body)
}

// answerIn is [surface.answerAt] sent under ctx, which a case can end while
// the route still serves it.
func (s *surface) answerIn(ctx context.Context, t *testing.T, as iam.Principal, method, turn, tail string,
	body any) (int, http.Header, map[string]any) {

	t.Helper()
	status, header, answer, err := s.send(ctx, as, method, turn, tail, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, header, answer
}

// send is [surface.answerIn] failing nothing, so any goroutine may send it:
// an error where the answer's body is no JSON object.
func (s *surface) send(ctx context.Context, as iam.Principal, method, turn, tail string,
	body any) (int, http.Header, map[string]any, error) {

	raw, contentType := []byte(nil), "application/json"
	if b, ok := body.(sent); ok {
		raw, contentType = b.body, b.contentType
	} else if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequestWithContext(ctx, method, "/executors/"+turn+"/browser/"+tail,
		bytes.NewReader(raw))
	r.Header.Set("Content-Type", contentType)
	var h http.Handler = s.mux
	if cookie, person := s.sessions.cookies[as.ID]; person && as.Via == "" {
		r.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: cookie})
		r.Header.Set("X-Crewlet-Reader", as.ID.String())
		h = s.guard.Middleware(s.mux)
	} else {
		r = r.WithContext(iam.WithPrincipal(ctx, as))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var answer map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			return 0, nil, nil, fmt.Errorf("%s answered %d with no JSON object: %q", method, rec.Code, rec.Body)
		}
	}
	return rec.Code, rec.Header(), answer, nil
}

// take is a take of launch on turn under take, as `as`.
func (s *surface) take(t *testing.T, as iam.Principal, turn, launch, take uuid.UUID) (int, map[string]any) {
	t.Helper()
	return s.gesture(t, as, http.MethodPut, turn, "", map[string]any{"launch_id": launch, "take": take})
}

// renew is a renewal of the tenure at epoch.
func (s *surface) renew(t *testing.T, as iam.Principal, turn, launch, take uuid.UUID,
	epoch int64) (int, map[string]any) {

	t.Helper()
	return s.gesture(t, as, http.MethodPut, turn, "",
		map[string]any{"launch_id": launch, "take": take, "epoch": epoch})
}

// release lets the tenure at epoch go.
func (s *surface) release(t *testing.T, as iam.Principal, turn, launch, take uuid.UUID, epoch int64) int {
	t.Helper()
	status, _ := s.gesture(t, as, http.MethodDelete, turn, "?launch_id="+launch.String()+"&epoch="+
		strconv.FormatInt(epoch, 10)+"&take="+take.String(), nil)
	return status
}

// tenure is launch's control as the store holds it, whatever a case has the
// store's answers do.
func (s *surface) tenure(t *testing.T, launch uuid.UUID) (coord.BrowserControl, bool) {
	t.Helper()
	c, found, err := s.controls.Backend.BrowserControl(t.Context(), launch)
	if err != nil {
		t.Fatal(err)
	}
	return c, found
}

// gestured is every gesture's record as the event log keeps it: one row by
// its id and its instant, so a record published again is the row it was.
func (a *audit) gestured() []*types.ExecutorBrowserControlled {
	a.mu.Lock()
	defer a.mu.Unlock()
	var rows []*types.ExecutorBrowserControlled
	kept := map[string]bool{}
	for _, ev := range a.gestures {
		if row := ev.ID.String() + ev.Timestamp.Format(time.RFC3339Nano); !kept[row] {
			kept[row] = true
			rows = append(rows, ev.Data.(*types.ExecutorBrowserControlled))
		}
	}
	return rows
}

// ONLY A PERSON SIGNED IN THROUGH THEIR OWN BROWSER TAKES A BROWSER. The
// router refuses a machine token and a Tier A token acting as itself
// `token_refused`, an agent seat as a seat, and the assistant, under an
// approved request's grant too, in the person's own words (ADR-0052); the
// handler refuses a Tier A token bound to a person and a session exchanged
// from one `403 forbidden`, saying why, a hand-back as a take. A person's own
// session takes it, and the store holds that take alone.
//
// Mutation: skip iam.SignedInPerson, and the bound token and its session take
// the browser, and their hand-back is asked of the store.
func TestOnlyAPersonSignedInThroughTheirOwnBrowserTakesABrowser(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	bound := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Login: iam.TokenLogin("ci"), Seat: "ana",
		Stage: iam.StageActive}
	exchanged := bound
	exchanged.Via = iam.SessionName(uuid.NewString())
	approved := ana
	approved.Via, approved.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeExec
	for _, c := range []struct {
		name   string
		as     iam.Principal
		reason authz.Reason
		detail string
	}{
		{"a machine token", token(ana), authz.ReasonTokenRefused, ""},
		{"a Tier A token acting as itself", iam.Principal{ID: uuid.New(), Kind: iam.KindMachine,
			Login: iam.TokenLogin("ci"), Stage: iam.StageActive}, authz.ReasonTokenRefused, ""},
		{"an agent seat", agent, authz.ReasonSeatRefused, ""},
		{"the assistant under an approved request's grant", approved, authz.ReasonAssistRefused,
			authz.AssistNeverSentence(authz.ActionBrowserControl)},
		{"a Tier A token bound to a person", bound, "", "the request acts through no browser session"},
		{"a session exchanged from a Tier A token", exchanged, "", "the session was exchanged from a Tier A token"},
	} {
		status, body := s.take(t, c.as, turn, launch, uuid.New())
		detail, _ := body["detail"].(string)
		switch {
		case status != http.StatusForbidden:
			t.Errorf("%s: answered %d %v, want 403", c.name, status, body)
		case c.reason != "" && body["reason"] != string(c.reason):
			t.Errorf("%s: refused %v, want the reason %s", c.name, body, c.reason)
		case c.reason == "" && (body["error"] != "forbidden" || !strings.Contains(detail, c.detail)):
			t.Errorf("%s: refused %v, want forbidden saying %q", c.name, body, c.detail)
		case c.reason == authz.ReasonAssistRefused && detail != c.detail:
			t.Errorf("%s: refused %v, want the person's sentence %q", c.name, body, c.detail)
		}
	}
	if _, found := s.tenure(t, launch); found {
		t.Fatal("a refused caller's take reached the store")
	}
	for _, as := range []iam.Principal{bound, exchanged} {
		if status, _, body := s.handBack(t, as, turn, launch, uuid.New(), 1, browser.HandBackDone,
			""); status != http.StatusForbidden || body["error"] != "forbidden" {
			t.Errorf("a hand-back through %s answered %d %v, want 403 forbidden", as.Via, status, body)
		}
	}
	take := uuid.New()
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted {
		t.Fatalf("ana's own session answered %d %v, want 202", status, body)
	}
	c, _ := s.tenure(t, launch)
	if held, live := c.Held(); !live || held.Owner.Person != ana.ID || held.Owner.Take != take ||
		!strings.HasPrefix(held.Owner.Credential, "session:") || held.Holder.Seat != "ana" || len(c.Earlier) != 0 {
		t.Errorf("the store holds %+v, want ana's take alone, in her session, held as ana", c)
	}
}

// CONTROL IS DECIDED ON THE RUN'S SEALED ANCHOR. A record whose plain handle
// names a seat its anchor does not moves no decision: the anchor's seat's lead
// takes it, the plain handle's is refused; and an anchor that does not open
// decides nothing, 503 with no Retry-After, since no wait opens it, the store
// untouched, and is reported once, by the take; one sealed under a key the
// node does not hold names the fix.
//
// Mutations: decide on the record's AgentHandle, and ana takes ops's browser;
// name the holder's wait on an unopened anchor, and a caller polls forever;
// report nothing for a take refused on the anchor, and nobody hears why.
func TestControlIsDecidedOnTheRunsSealedAnchor(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("ops")
	run, _, _ := s.runs.Get(t.Context(), turn.String())
	run.AgentHandle = "swe"
	s.runs.set(run)
	if status, body := s.take(t, ana, turn, launch, uuid.New()); status != http.StatusForbidden {
		t.Errorf("ana, who leads the plain handle's seat, answered %d %v, want 403", status, body)
	}
	if status, body := s.take(t, bo, turn, launch, uuid.New()); status != http.StatusAccepted {
		t.Errorf("bo, who leads the anchor's seat, answered %d %v, want 202", status, body)
	}
	for _, c := range []struct {
		name   string
		anchor *builtin.RunSeat
		says   string
	}{
		{"an anchor that does not verify", nil, "names no seat its seal vouches for"},
		{"an anchor sealed under a key the node does not hold",
			&builtin.RunSeat{Unverified: steer.ErrSeatKeyUnknown}, "give the fleet's nodes the same keys"},
	} {
		unsealed, other := s.run("swe")
		s.controls.mu.Lock()
		delete(s.controls.anchors, unsealed.String())
		if c.anchor != nil {
			s.controls.anchors[unsealed.String()] = *c.anchor
		}
		s.controls.mu.Unlock()
		reported := s.controls.reports.Load()
		status, header, body := s.answer(t, ana, http.MethodPut, unsealed, "",
			map[string]any{"launch_id": other, "take": uuid.New()})
		if n := s.controls.reports.Load() - reported; n != 1 {
			t.Errorf("%s was reported %d times by the take it refused, want once", c.name, n)
		}
		if detail, _ := body["detail"].(string); status != http.StatusServiceUnavailable ||
			body["error"] != "unavailable" || !strings.Contains(detail, c.says) {
			t.Errorf("%s answered %d %v, want 503 unavailable saying %q", c.name, status, body, c.says)
		}
		if after := header.Get("Retry-After"); after != "" {
			t.Errorf("%s carries Retry-After %q, want none: no wait opens it", c.name, after)
		}
		if _, found := s.tenure(t, other); found {
			t.Errorf("a take on %s reached the store", c.name)
		}
	}
}

// EVERY RENEWAL AND HAND-BACK DECIDES THE VERB AGAIN, AND A REFUSAL REVOKES. A
// renewal and a hand-back are decided on the run's seat as a take is, so a
// person whose lead the company took away is refused at their next one: 403,
// and their tenure ended `revoked`, which a renewal after it is told; a
// refused hand-back asks the seat's holder nothing, so their note reaches
// nobody.
//
// Mutation: keep the decision with the seat, and the renewal holds the
// browser and the hand-back hands it back.
func TestEveryRenewalAndHandBackDecidesTheVerbAgainAndARefusalRevokes(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	take := uuid.New()
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted {
		t.Fatalf("the take answered %d %v", status, body)
	}
	if status, body := s.renew(t, ana, turn, launch, take, 1); status != http.StatusOK || body["epoch"] != 1.0 {
		t.Fatalf("the renewal answered %d %v, want 200 at epoch 1", status, body)
	}
	s.chart.lead("ana", "ops")
	if status, body := s.renew(t, ana, turn, launch, take, 1); status != http.StatusForbidden {
		t.Fatalf("a renewal by a person who no longer leads the seat answered %d %v, want 403", status, body)
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.EndedBy != coord.ControlRevoked {
		t.Errorf("the refused renewal left %+v, want the tenure revoked", c.Current)
	}
	s.chart.lead("ana", "swe")
	status, body := s.renew(t, ana, turn, launch, take, 1)
	if status != http.StatusConflict || body["error"] != "control_not_held" || body["ended_by"] != "revoked" {
		t.Errorf("a renewal of the revoked tenure answered %d %v, want control_not_held, revoked", status, body)
	}
	turn, launch, take, epoch := s.taken(t)
	s.chart.lead("ana", "ops")
	if status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone,
		"Done."); status != http.StatusForbidden || len(s.holder.questions()) != 0 {
		t.Errorf("a hand-back by a person who no longer leads the seat answered %d %v and asked the holder %d "+
			"times, want 403 and nobody asked", status, body, len(s.holder.questions()))
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.EndedBy != coord.ControlRevoked {
		t.Errorf("the refused hand-back left %+v, want the tenure revoked", c.Current)
	}
}

// A RENEWAL THROUGH ANOTHER TURN'S PATH RENEWS NOTHING. A person holding one
// run's browser who may no longer control it would otherwise keep it by
// renewing through the path of a run they may: the renewal is the caller's
// own live tenure of the path's run, or it is 409 and the store is not asked.
//
// Mutation: leave the lease's turn unchecked, and the renewal holds it.
func TestARenewalThroughAnotherTurnsPathRenewsNothing(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	held, launch := s.run("ops")
	theirs, _ := s.run("swe")
	take := uuid.New()
	if status, body := s.take(t, root, held, launch, take); status != http.StatusAccepted {
		t.Fatalf("the take answered %d %v", status, body)
	}
	before := s.controls.renewals.Load()
	status, body := s.renew(t, root, theirs, launch, take, 1)
	if status != http.StatusConflict || body["error"] != "control_not_held" {
		t.Errorf("a renewal through another run's path answered %d %v, want 409 control_not_held", status, body)
	}
	if s.controls.renewals.Load() != before {
		t.Error("a renewal through another run's path reached the store")
	}
}

// A TAKE OF A BROWSER THAT CANNOT BE HELD IS REFUSED NAMING WHY. Only a `ready`
// browser whose box plays a hold is taken: one whose holder serves no control,
// checked in or not, or whose box plays no hold, is 409 control_unavailable
// naming which; one whose helper has not checked in (none, or the relay's own
// alone), or whose holder did not answer, 503 at the holder's pace, which a
// wait clears; every other outcome is refused as a watch is. None reaches the
// store or the audit.
//
// Mutations, each red: take on any outcome; name no wait on the 503s; ask the
// check-in before the holder; read the relay's own check-in as the helper's.
func TestATakeOfABrowserThatCannotBeHeldIsRefusedNamingWhy(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	helper, relay := &screen.Checkin{Connected: true}, &screen.Checkin{Supervisor: browser.SupervisorAbsent}
	ready := func(served bool, checkin *screen.Checkin) screen.Status {
		return screen.Status{Outcome: screen.OutcomeReady, ControlServed: served, Checkin: checkin}
	}
	pace := strconv.Itoa(httpjson.RetrySeconds(coord.HolderRetryCeiling))
	for _, c := range []struct {
		name   string
		view   screen.Status
		status int
		code   string
		field  string
		value  any
		retry  string
	}{
		{"a holder that serves no control", ready(false, helper), http.StatusConflict, "control_unavailable",
			"why", "holder", ""},
		{"a holder that serves no control, its box not yet checked in", ready(false, nil), http.StatusConflict,
			"control_unavailable", "why", "holder", ""},
		{"a box that plays no hold", ready(true, helper), http.StatusConflict, "control_unavailable", "why",
			"box", ""},
		{"a box not yet checked in", ready(true, nil), http.StatusServiceUnavailable, "unavailable", "", nil,
			pace},
		{"a box whose relay alone checked in", ready(true, relay), http.StatusServiceUnavailable, "unavailable",
			"", nil, pace},
		{"a holder that did not answer", screen.Status{Outcome: screen.OutcomeOwnerSilent},
			http.StatusServiceUnavailable, "unavailable", "", nil, pace},
		{"a run no longer running", screen.Status{Outcome: screen.OutcomeNotRunning,
			RecordStatus: screen.StatusEnded}, http.StatusConflict, "not_running", "status", screen.StatusEnded,
			""},
	} {
		turn, launch := s.run("swe")
		s.views.mu.Lock()
		s.views.by[launch] = c.view
		s.views.mu.Unlock()
		status, header, body := s.answer(t, ana, http.MethodPut, turn, "",
			map[string]any{"launch_id": launch, "take": uuid.New()})
		if status != c.status || body["error"] != c.code || c.field != "" && body[c.field] != c.value {
			t.Errorf("%s: answered %d %v, want %d %s with %s %v", c.name, status, body, c.status, c.code,
				c.field, c.value)
		}
		if after := header.Get("Retry-After"); after != c.retry {
			t.Errorf("%s: carries Retry-After %q, want %q", c.name, after, c.retry)
		}
		if _, found := s.tenure(t, launch); found {
			t.Errorf("%s: the take reached the store", c.name)
		}
	}
	for _, outcome := range []screen.ViewOutcome{screen.OutcomeLaunching, screen.OutcomeNoBrowser,
		screen.OutcomeWithheld, screen.OutcomeLiveViewUnavailable, screen.OutcomeBoxPaused,
		screen.OutcomeHelperSilent} {
		turn, launch := s.run("swe")
		s.views.mu.Lock()
		s.views.by[launch] = screen.Status{Outcome: outcome}
		s.views.mu.Unlock()
		status, body := s.take(t, ana, turn, launch, uuid.New())
		if status != http.StatusConflict || body["error"] != "no_browser" || body["outcome"] != string(outcome) {
			t.Errorf("%s: answered %d %v, want 409 no_browser naming it", outcome, status, body)
		}
		if _, found := s.tenure(t, launch); found {
			t.Errorf("%s: the take reached the store", outcome)
		}
	}
	if gestures := s.audit.gestured(); len(gestures) != 0 {
		t.Errorf("refused takes were audited: %+v", gestures)
	}
}

// A SECOND TAB'S TAKE IS BROWSER_HELD, AND A RETRY IS THE SAME TAKE. The same
// take again keeps its tenure, 202 at the same epoch; another tab of the same
// session, minting its own take, is told it holds the browser already
// (`you`); anybody else is told who does.
//
// Mutation: leave the take out of the owner, and the second tab's take keeps
// the first's tenure.
func TestASecondTabsTakeIsBrowserHeldAndARetryIsTheSameTake(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	first := uuid.New()
	for range 2 {
		status, body := s.take(t, ana, turn, launch, first)
		if status != http.StatusAccepted || body["epoch"] != 1.0 || body["phase"] != "taking" ||
			body["ttl_ms"] != 30000.0 || body["renew_every_ms"] != 10000.0 || body["arm_limit_ms"] != 90000.0 ||
			body["idle_limit_ms"] != 300000.0 || body["idle_warn_ms"] != 240000.0 {
			t.Fatalf("the take answered %d %v, want 202 at epoch 1 with its figures", status, body)
		}
	}
	status, body := s.take(t, ana, turn, launch, uuid.New())
	if status != http.StatusConflict || body["error"] != "browser_held" || body["holder"] != "ana" ||
		body["you"] != true {
		t.Errorf("a second tab's take answered %d %v, want browser_held by ana, you", status, body)
	}
	status, body = s.take(t, root, turn, launch, uuid.New())
	if status != http.StatusConflict || body["holder"] != "ana" || body["you"] != false || body["since"] == nil {
		t.Errorf("another person's take answered %d %v, want browser_held by ana since her take", status, body)
	}
}

// A RELEASE ENDS ONLY THE CALLER'S OWN TAKE. A DELETE names the tenure by its
// epoch and its take, and ends it only for its owner: anybody else's, another
// tab's take or another epoch is answered 204 and ends nothing, and the
// owner's own ends it `released`.
//
// Mutation: end by the epoch alone, and an administrator's DELETE ends ana's
// control.
func TestAReleaseEndsOnlyTheCallersOwnTake(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	take := uuid.New()
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted {
		t.Fatalf("the take answered %d %v", status, body)
	}
	for _, c := range []struct {
		name  string
		as    iam.Principal
		take  uuid.UUID
		epoch int64
	}{
		{"an administrator naming ana's take", root, take, 1},
		{"another tab of ana's", ana, uuid.New(), 1},
		{"another epoch of ana's take", ana, take, 2},
	} {
		if status := s.release(t, c.as, turn, launch, c.take, c.epoch); status != http.StatusNoContent {
			t.Errorf("%s: answered %d, want 204", c.name, status)
		}
		if tenure, _ := s.tenure(t, launch); tenure.Current == nil || tenure.Current.Ended() {
			t.Fatalf("%s ended ana's control: %+v", c.name, tenure.Current)
		}
	}
	if status := s.release(t, ana, turn, launch, take, 1); status != http.StatusNoContent {
		t.Fatalf("ana's release answered %d, want 204", status)
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.EndedBy != coord.ControlReleased {
		t.Errorf("ana's release left %+v, want her tenure released", c.Current)
	}
}

// EVERY CONTROL GESTURE IS AUDITED ONCE, AND NEVER WITH ITS WORDS. A take that
// began a tenure is `taken`, a retry the same row; a release `released`, asked
// again the same row, naming the tenure's run whatever path it came by; a
// renewal refused `revoked`; a hand-back `handed_back`, by the hand-back alone
// (a renewal reading its end first records nothing), asked again the same
// row, saying what the person said they did and that they left a note, never
// the note. Each names the person, the anchor's seat, the run as
// `run_turn_id`, its job and the tenure.
//
// Mutations, each red: mint each record's id afresh; record a release that
// ended nothing; name the release's path's run; put the note in the record;
// record `handed_back` from any gesture that reads it.
func TestEveryControlGestureIsAuditedOnceAndNeverWithItsWords(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	other, _ := s.run("swe")
	take, again, last := uuid.New(), uuid.New(), uuid.New()
	const note = "The invoice is approved; the password is in the vault."
	s.take(t, ana, turn, launch, take)
	s.take(t, ana, turn, launch, take)
	s.renew(t, ana, turn, launch, take, 1)
	s.release(t, ana, turn, launch, uuid.New(), 1)
	s.release(t, ana, other, launch, take, 1)
	s.release(t, ana, turn, launch, take, 1)
	s.take(t, ana, turn, launch, again)
	s.chart.lead("ana", "ops")
	s.renew(t, ana, turn, launch, again, 2)
	s.chart.lead("ana", "swe")
	s.take(t, ana, turn, launch, last)
	// HER OTHER TAB'S RENEWAL reads the hand-back's end before its own answer
	// comes back.
	s.holder.answering(func(ctx context.Context, h *holder, in control.Input) control.InputHeard {
		heard := carriesOut(ctx, h, in)
		s.renew(t, ana, turn, launch, last, 3) //nolint:contextcheck // her other tab's request, never this hand-back's
		return heard
	})
	s.handBack(t, ana, turn, launch, last, 3, browser.HandBackDone, note)
	s.handBack(t, ana, turn, launch, last, 3, browser.HandBackDone, note)
	run, _, _ := s.runs.Get(t.Context(), turn.String())
	want := []struct {
		phase types.ControlPhase
		epoch int64
	}{{types.ControlPhaseTaken, 1}, {types.ControlPhaseReleased, 1}, {types.ControlPhaseTaken, 2},
		{types.ControlPhaseRevoked, 2}, {types.ControlPhaseTaken, 3}, {types.ControlPhaseHandedBack, 3}}
	got := s.audit.gestured()
	if len(got) != len(want) {
		t.Fatalf("the gestures were audited as %d records, want %d: %+v", len(got), len(want), got)
	}
	for i, g := range got {
		handed := g.Phase == types.ControlPhaseHandedBack
		if g.Phase != want[i].phase || g.Epoch != want[i].epoch || g.ActorName != "ana" || g.ActorKind == "" ||
			!strings.HasPrefix(g.OperatorID, "session:") || g.Agent != run.AgentID || g.AgentHandle != "swe" ||
			g.RunTurnID != turn.String() || g.LaunchID != launch.String() ||
			handed != (g.Result == browser.HandBackDone && g.Noted) {
			t.Errorf("record %d is %+v, want %s at epoch %d by ana of swe's run", i, g, want[i].phase,
				want[i].epoch)
		}
		if encoded, _ := json.Marshal(g); bytes.Contains(encoded, []byte("vault")) ||
			strings.Contains(g.SummaryFor(g.ActorName), "vault") {
			t.Errorf("record %d carries the note's words: %s", i, encoded)
		}
	}
}

// A TAKE THAT CANNOT BE RECORDED IS LET GO AT ONCE. Its record is published
// before it is answered, so a take whose record the audit refuses, no ask of
// it answered, ends at once, `released`, and is 503 naming when to ask again:
// nobody is answered a hold the audit does not keep.
//
// Mutations, each red: answer 202 whatever the publish did; name no wait.
func TestATakeThatCannotBeRecordedIsLetGoAtOnce(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	s.audit.mu.Lock()
	s.audit.refuse = errors.New("the event store is unreachable")
	s.audit.mu.Unlock()
	status, header, body := s.answer(t, ana, http.MethodPut, turn, "",
		map[string]any{"launch_id": launch, "take": uuid.New()})
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" {
		t.Errorf("a take whose record was refused answered %d %v %v, want 503 naming a wait", status, header, body)
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.EndedBy != coord.ControlReleased {
		t.Errorf("a take whose record was refused left %+v, want it released", c.Current)
	}
}

// THE SEAT CACHE KEEPS THE ANCHOR, NEVER THE DECISION. A renewal reads no
// record while its run's anchor is kept, the 1,024 most recent turns'; the
// 1,025th take sends the oldest out, and its next renewal reads its record
// once, or, the record gone with its run, is 409 not_running, the tenure left
// to end with its job. Whatever is kept, the verb is decided again.
//
// Mutations: read the record at every renewal, or keep every turn, and the
// reads differ; revoke where the record is gone.
func TestTheSeatCacheKeepsTheAnchorNeverTheDecision(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	take := uuid.New()
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted {
		t.Fatalf("the take answered %d %v", status, body)
	}
	reads := s.runs.reads.Load()
	if status, _ := s.renew(t, ana, turn, launch, take, 1); status != http.StatusOK ||
		s.runs.reads.Load() != reads {
		t.Fatalf("a renewal of a kept run answered %d and read %d records, want 200 and none", status,
			s.runs.reads.Load()-reads)
	}
	gone, job := s.run("swe")
	_, body := s.take(t, ana, gone, job, take)
	for range 1024 {
		other, job := s.run("swe")
		if status, body := s.take(t, ana, other, job, uuid.New()); status != http.StatusAccepted {
			t.Fatalf("a take answered %d %v", status, body)
		}
	}
	reads = s.runs.reads.Load()
	if status, _ := s.renew(t, ana, turn, launch, take, 1); status != http.StatusOK ||
		s.runs.reads.Load() != reads+1 {
		t.Errorf("a renewal of the turn 1,024 others sent out answered %d and read %d records, want 200 and one",
			status, s.runs.reads.Load()-reads)
	}
	s.runs.mu.Lock()
	delete(s.runs.by, gone.String())
	s.runs.mu.Unlock()
	status, body := s.renew(t, ana, gone, job, take, int64(body["epoch"].(float64)))
	if c, _ := s.tenure(t, job); status != http.StatusConflict || body["error"] != "not_running" ||
		c.Current == nil || c.Current.Ended() {
		t.Errorf("a renewal whose run's record is gone answered %d %v and left %+v, want 409 not_running and "+
			"the tenure live", status, body, c.Current)
	}
	s.chart.lead("ana", "ops")
	if status, _ := s.renew(t, ana, turn, launch, take, 1); status != http.StatusForbidden {
		t.Errorf("a renewal on a kept anchor by a person who no longer leads the seat answered %d, want 403",
			status)
	}
}

// A GESTURE ASKED AGAIN AFTER ITS ANSWER WAS LOST IS RECORDED ONCE. Every
// error of the store is unknown: a take whose answer was lost, its hold read
// back unmarked, is recorded and let go, and one that cannot be read back is
// recorded when it is asked again and kept; a release whose answer was lost
// is 503 and recorded wherever its end is next read, a renewal's answer, a
// batch's or the release asked again; a revocation whose answer was lost is
// read back and recorded. Each record is one row however often it is
// published.
//
// Mutations, each red: leave a lost take as it is; record only a take that
// began a tenure; record a release only as its own answer says; leave a lost
// revocation unread; record nothing a renewal or a batch finds ended.
func TestAGestureAskedAgainAfterItsAnswerWasLostIsRecordedOnce(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	want := func(name string, launch uuid.UUID, rows ...string) {
		t.Helper()
		var got []string
		for _, g := range s.audit.gestured() {
			if g.LaunchID == launch.String() {
				got = append(got, string(g.Phase))
			}
		}
		if !slices.Equal(got, rows) {
			t.Errorf("%s: recorded %q, want %q", name, got, rows)
		}
	}
	lostTake := func(turn, launch, take uuid.UUID) (int, http.Header, int64) {
		t.Helper()
		s.controls.failing("take", lost)
		defer s.controls.failing("take", answered)
		status, header, _ := s.answer(t, ana, http.MethodPut, turn, "",
			map[string]any{"launch_id": launch, "take": take})
		c, _ := s.tenure(t, launch)
		return status, header, c.Current.Epoch
	}
	turn, launch := s.run("swe")
	take := uuid.New()
	status, header, epoch := lostTake(turn, launch, take)
	if c, _ := s.tenure(t, launch); status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" ||
		c.Current.EndedBy != coord.ControlReleased {
		t.Errorf("a take whose answer was lost answered %d and left %+v, want 503 and it released", status, c.Current)
	}
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted ||
		body["epoch"] == float64(epoch) {
		t.Errorf("the take asked again answered %d %v, want 202 afresh", status, body)
	}
	want("a take whose answer was lost", launch, "taken", "released", "taken")

	turn, launch = s.run("swe")
	s.controls.failing("read", down)
	_, _, epoch = lostTake(turn, launch, take)
	s.controls.failing("read", answered)
	if status, body := s.take(t, ana, turn, launch, take); status != http.StatusAccepted ||
		body["epoch"] != float64(epoch) {
		t.Errorf("a take kept after its answer was lost answered %d %v, want 202 at epoch %d", status, body, epoch)
	}
	s.controls.failing("end", lost)
	if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusServiceUnavailable {
		t.Errorf("a release whose answer was lost answered %d, want 503", status)
	}
	s.controls.failing("end", answered)
	if status, body := s.renew(t, ana, turn, launch, take, epoch); status != http.StatusConflict ||
		body["ended_by"] != "released" {
		t.Errorf("a renewal after the release's lost answer answered %d %v, want 409 ended released", status, body)
	}
	want("a release whose answer was lost, read by a renewal", launch, "taken", "released")
	for range 2 {
		if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusNoContent {
			t.Errorf("the release asked again answered %d, want 204", status)
		}
	}
	want("a take and a release whose answers were lost", launch, "taken", "released")

	turn, launch = s.run("swe")
	_, held := s.take(t, ana, turn, launch, take)
	epoch = int64(held["epoch"].(float64))
	s.controls.failing("end", lost)
	if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusServiceUnavailable {
		t.Errorf("a release whose answer was lost answered %d, want 503", status)
	}
	s.controls.failing("end", answered)
	if status, _, body := s.act(t, ana, turn, launch, take, epoch, 1, typed("hello")); status !=
		http.StatusConflict || body["ended_by"] != "released" {
		t.Errorf("a batch after the release's lost answer answered %d %v, want 409 ended released", status, body)
	}
	want("a release whose answer was lost, read by a batch", launch, "taken", "released")

	turn, launch = s.run("swe")
	_, body := s.take(t, ana, turn, launch, take)
	s.chart.lead("ana", "ops")
	s.controls.failing("end", lost)
	if status, _ := s.renew(t, ana, turn, launch, take, int64(body["epoch"].(float64))); status !=
		http.StatusForbidden {
		t.Errorf("a refused renewal whose end's answer was lost answered %d, want 403", status)
	}
	want("a revocation whose answer was lost", launch, "taken", "revoked")
}

// A STORE THAT DOES NOT ANSWER IS 503, AND A GESTURE IT DID NOT TAKE CHANGES
// NOTHING. A take, a renewal or a release the store applied nothing of, a run
// record that cannot be read, is 503 naming when to ask again; the tenure is
// as it was, and nothing is recorded. A DELETE asked again once the store
// answers lets go.
//
// Mutations, each red: answer a failed renewal 200, or a failed release 204.
func TestAStoreThatDoesNotAnswerIs503AndChangesNothing(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	take := uuid.New()
	var epoch int64
	refused := func(name, call string, gesture func() int) {
		t.Helper()
		s.controls.failing(call, down)
		defer s.controls.failing(call, answered)
		if status := gesture(); status != http.StatusServiceUnavailable {
			t.Errorf("%s answered %d, want 503", name, status)
		}
	}
	renew := func() int { status, _ := s.renew(t, ana, turn, launch, take, epoch); return status }
	refused("a take the store did not answer", "take", func() int {
		status, _ := s.take(t, ana, turn, launch, take)
		return status
	})
	if _, found := s.tenure(t, launch); found {
		t.Fatal("a take the store applied nothing of holds the browser")
	}
	_, body := s.take(t, ana, turn, launch, take)
	epoch = int64(body["epoch"].(float64))
	refused("a renewal the store did not read", "read", renew)
	refused("a renewal the store did not renew", "renew", renew)
	refused("a release the store did not end", "end", func() int { return s.release(t, ana, turn, launch, take, epoch) })
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.Ended() {
		t.Errorf("gestures the store did not answer left %+v, want ana's tenure live", c.Current)
	}
	if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusNoContent {
		t.Errorf("the release asked again answered %d, want 204", status)
	}
	s.runs.mu.Lock()
	s.runs.unread = errors.New("the fleet's store is unreachable")
	s.runs.mu.Unlock()
	if status, _ := s.take(t, ana, turn, launch, uuid.New()); status != http.StatusServiceUnavailable {
		t.Errorf("a take whose run's record cannot be read answered %d, want 503", status)
	}
	if got := len(s.audit.gestured()); got != 2 {
		t.Errorf("recorded %d gestures, want the take and its release alone", got)
	}
}

// AN UNDECIDED VERB IS 503, AND REVOKES NOTHING. A decision whose company
// cannot be read is unknown, neither held nor refused: a take is 503 with no
// tenure, and a renewal 503 with the tenure live and no `revoked`.
//
// Mutations, each red: admit an unknown take; revoke on an unknown renewal.
func TestAnUndecidedVerbIs503AndRevokesNothing(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	other, job := s.run("swe")
	take := uuid.New()
	s.take(t, ana, turn, launch, take)
	s.chart.mu.Lock()
	s.chart.unread = errors.New("the company cannot be read")
	s.chart.mu.Unlock()
	if status, _ := s.take(t, ana, other, job, uuid.New()); status != http.StatusServiceUnavailable {
		t.Errorf("an undecided take answered %d, want 503", status)
	}
	if status, _ := s.renew(t, ana, turn, launch, take, 1); status != http.StatusServiceUnavailable {
		t.Errorf("an undecided renewal answered %d, want 503", status)
	}
	if _, found := s.tenure(t, job); found {
		t.Error("an undecided take holds the browser")
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.Ended() || len(s.audit.gestured()) != 1 {
		t.Errorf("an undecided renewal left %+v and %d records, want the tenure live and its take alone",
			c.Current, len(s.audit.gestured()))
	}
}

// A GESTURE THE ROUTE CANNOT READ IS REFUSED BEFORE ANYTHING IS ASKED: a body
// not declared JSON, past its bound, of another shape, naming no job or take
// or a negative epoch; a path's run that is no UUID in its canonical
// spelling; a release naming its tenure other than by its three parameters,
// each once; a hand-back naming no tenure or a result this build does not
// know; and a caller who leads nobody. None reads a run's record or reaches
// the store or the seat's holder.
//
// Mutations, each red: drop any one check.
func TestAGestureTheRouteCannotReadIsRefusedBeforeAnythingIsAsked(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	id, take := turn.String(), uuid.NewString()
	ok := `{"launch_id":"` + launch.String() + `","take":"` + take + `"}`
	handBack := `{"launch_id":"` + launch.String() + `","take":"` + take + `","epoch":1,"result":"done"}`
	release := "?launch_id=" + launch.String() + "&epoch=1&take=" + take
	for _, c := range []struct {
		name, method, turn, query string
		body                      any
		status                    int
		code                      string
	}{
		{"a body not declared JSON", http.MethodPut, id, "", sent{"text/plain", []byte(ok)},
			http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"a body past its bound", http.MethodPut, id, "", sent{"application/json",
			[]byte(ok[:len(ok)-1] + `,"pad":"` + strings.Repeat("x", 1<<10) + `"}`)},
			http.StatusRequestEntityTooLarge, "body_too_large"},
		{"a body of another key", http.MethodPut, id, "", sent{"application/json",
			[]byte(ok[:len(ok)-1] + `,"seat":"swe"}`)}, http.StatusBadRequest, "invalid_body"},
		{"a body naming no take", http.MethodPut, id, "", map[string]any{"launch_id": launch},
			http.StatusBadRequest, "invalid_body"},
		{"a body naming no job", http.MethodPut, id, "", map[string]any{"take": take},
			http.StatusBadRequest, "invalid_body"},
		{"a negative epoch", http.MethodPut, id, "", map[string]any{"launch_id": launch, "take": take,
			"epoch": -1}, http.StatusBadRequest, "invalid_body"},
		{"a run spelled in capitals", http.MethodPut, strings.ToUpper(id), "", sent{"application/json",
			[]byte(ok)}, http.StatusBadRequest, "bad_params"},
		{"a release missing its take", http.MethodDelete, id, "?launch_id=" + launch.String() + "&epoch=1", nil,
			http.StatusBadRequest, "bad_params"},
		{"a release naming its epoch twice", http.MethodDelete, id, release + "&epoch=1", nil,
			http.StatusBadRequest, "bad_params"},
		{"a release naming more", http.MethodDelete, id, release + "&seat=swe", nil, http.StatusBadRequest,
			"bad_params"},
		{"a release at epoch 0", http.MethodDelete, id, strings.Replace(release, "epoch=1", "epoch=0", 1), nil,
			http.StatusBadRequest, "bad_params"},
		{"a hand-back not declared JSON", http.MethodPost, id, "/hand-back", sent{"text/plain",
			[]byte(handBack)}, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"a hand-back past its bound", http.MethodPost, id, "/hand-back", sent{"application/json",
			[]byte(handBack[:len(handBack)-1] + `,"pad":"` + strings.Repeat("x", browserapi.MaxHandBackBodyBytes) +
				`"}`)},
			http.StatusRequestEntityTooLarge, "body_too_large"},
		{"a hand-back of another key", http.MethodPost, id, "/hand-back", sent{"application/json",
			[]byte(handBack[:len(handBack)-1] + `,"outcome":"done"}`)}, http.StatusBadRequest, "invalid_body"},
		{"a hand-back naming no epoch", http.MethodPost, id, "/hand-back", map[string]any{"launch_id": launch,
			"take": take, "result": "done"}, http.StatusBadRequest, "invalid_body"},
		{"a hand-back naming no take", http.MethodPost, id, "/hand-back", map[string]any{"launch_id": launch,
			"epoch": 1, "result": "done"}, http.StatusBadRequest, "invalid_body"},
		{"a hand-back saying neither done nor couldnt", http.MethodPost, id, "/hand-back",
			map[string]any{"launch_id": launch, "take": take, "epoch": 1, "result": "half"}, http.StatusBadRequest,
			"invalid_body"},
	} {
		reads := s.runs.reads.Load()
		status, _, body := s.answerAt(t, ana, c.method, c.turn, "control"+c.query, c.body)
		if status != c.status || body["error"] != c.code || s.runs.reads.Load() != reads {
			t.Errorf("%s: answered %d %v, read %d records; want %d %s, none read", c.name, status, body,
				s.runs.reads.Load()-reads, c.status, c.code)
		}
	}
	s.chart.lead("ana", "")
	reads := s.runs.reads.Load()
	if status, _ := s.take(t, ana, turn, launch, uuid.New()); status != http.StatusForbidden ||
		s.runs.reads.Load() != reads {
		t.Errorf("a take by a person who leads nobody answered %d and read %d records, want 403 and none",
			status, s.runs.reads.Load()-reads)
	}
	if _, found := s.tenure(t, launch); found || len(s.audit.gestured()) != 0 || len(s.holder.questions()) != 0 {
		t.Error("a gesture the route could not read reached the store, the audit or the seat's holder")
	}
}
