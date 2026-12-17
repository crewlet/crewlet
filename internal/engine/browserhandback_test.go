package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PERSON HANDS A BROWSER BACK THROUGH ONE NODE WHILE ANOTHER HOLDS THE SEAT:
// B holds a browser seat's job, A nothing, on one broker and coordination
// store, each armed as New arms a node. A serves jane's take, renewal and
// hand-back with a note over its store, asker and reader: the box's poll states
// the take; B's job carries the hand-back out, its own write ending the tenure
// handed_back, so A answers the note delivered and audits both gestures; the
// box's next poll is handed that end's words, the note fenced as hers, and no
// hold; and her read on A right after, as executor_browser answers it, and her
// stream from A both show the browser free and offered to her (may_control).
//
// Mutations, each red: heldControls finds no job; B serves no hand-back; A asks
// on its own subject, or ends the lease before asking; A's reader left untold.
func TestAPersonHandsABrowserBackThroughOneNodeWhileAnotherHoldsTheSeat(t *testing.T) {
	t.Parallel()
	fleet := engine.NewHandBack(t)
	run, launch := fleet.Run, uuid.MustParse(fleet.Run.LaunchID)
	audit := &gestured{}
	// THE ROUTES AS NODE A SERVES THEM, over its store, its asker and the
	// reader executor_browser asks. The run's anchor, the chart and A's drain,
	// which never begins, are stood in for, each held by browserapi's own
	// cases; the stream's options serve nothing, her stream taken from A's
	// followers instead.
	clock := fleettime.New(nil, nil)
	chart := leads{run.AgentHandle}
	svc, err := browserapi.New(browserapi.Options{Watches: unwatched{},
		Decide: func(context.Context, string) (sandbox.PendingRun, bool, error) {
			return sandbox.PendingRun{}, false, nil
		},
		Recheck: func(context.Context, string) authz.Decision { return authz.Decision{} },
		Holds:   unwatched{}, Credentials: auth.New(nil, clock), Chart: chart, Clock: clock,
		CrossSite: auth.NewCSRF(nil), Audit: audit, Controls: anchored{fleet.Leases}, Runs: fleet.Runs,
		Views: fleet.A.BrowserReader(), Inputs: fleet.A.BrowserInputs(),
		Company: func() *org.Organization { return nil }, Drain: undrained{}})
	if err != nil {
		t.Fatal(err)
	}
	routes := http.NewServeMux()
	if err := svc.Routes(routes); err != nil {
		t.Fatal(err)
	}
	jane := iam.Principal{ID: uuid.New(), Login: "jane", Kind: iam.KindPerson, Seat: "jane",
		Stage: iam.StageActive, Via: iam.SessionName(uuid.NewString())}
	gesture := func(method, path string, body map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), jane), method,
			"/executors/"+run.TurnID+"/browser/control"+path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		var answer map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		return w.Code, answer
	}
	// HER READ ON A, as the app registers executor_browser: the surface's
	// offer on A's reader, so may_control is told from her take's admission.
	questions := queries.NewRegistry()
	queries.Register(questions, queries.Sources{FleetTime: clock, Sandbox: fleet.Runs, Chart: chart,
		ExecutorBrowser: svc.Offering(fleet.A.BrowserReader())})
	read := func(when string) *screen.Status {
		t.Helper()
		answer, err := questions.Answer(iam.WithPrincipal(t.Context(), jane), "executor_browser",
			map[string]any{"turn_id": run.TurnID, "launch_id": run.LaunchID})
		raw, _ := json.Marshal(answer)
		var st screen.Status
		if err != nil || json.Unmarshal(raw, &st) != nil || st.Outcome != screen.OutcomeReady {
			t.Fatalf("jane's read on node A %s was answered %s (%v), want ready", when, raw, err)
		}
		return &st
	}

	take := uuid.New()
	status, taken := gesture(http.MethodPut, "", map[string]any{"launch_id": launch, "take": take})
	epoch, _ := taken["epoch"].(float64)
	if status != http.StatusAccepted || epoch < 1 {
		t.Fatalf("node A answered the take %d %v, want 202 naming its epoch", status, taken)
	}
	told := fleet.Held(t, int64(epoch))
	if told.Hold == nil || told.Hold.Epoch != int64(epoch) {
		t.Fatalf("the box's poll states the hold %+v, want the take at epoch %v", told.Hold, epoch)
	}
	// HER TENURE ON A, once B's hub states it: on her stream from A's
	// followers, told her take is admitted as browserapi's stream decides it,
	// and on her read, whose ask A's next reads share unless a gesture ends it.
	watched, err := fleet.A.BrowserFollowers().Admit(screen.WatchSpec{Run: run, Found: true, LaunchID: launch,
		Session: uuid.New(), Person: jane.ID, Name: "jane", TakeAdmitted: true})
	if err != nil {
		t.Fatal(err)
	}
	her, err := fleet.A.BrowserFollowers().Watch(t.Context(), watched)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(her.Close)
	fleet.Shown(t, "jane's tenure", her, func(v *screen.StreamView) bool { return hersAt(v.Control, int64(epoch)) })
	if st := read("once B's hub states her take"); !hersAt(st.Control, int64(epoch)) {
		t.Fatalf("jane's read on node A once B's hub states her take shows %+v, want her tenure at epoch %v",
			st.Control, epoch)
	}
	if status, renewed := gesture(http.MethodPut, "", map[string]any{"launch_id": launch, "take": take,
		"epoch": epoch}); status != http.StatusOK {
		t.Fatalf("node A answered the renewal %d %v, want 200", status, renewed)
	}

	const note = "Approved the invoice.\nThe export is in Downloads."
	if status, handed := gesture(http.MethodPost, "/hand-back", map[string]any{"launch_id": launch, "take": take,
		"epoch": epoch, "result": browser.HandBackDone, "note": note}); status != http.StatusOK ||
		handed["note"] != string(browserapi.NoteDelivered) {
		t.Fatalf("node A answered the hand-back %d %v, want 200 delivered", status, handed)
	}
	if st := read("right after her hand-back's 200"); !freeFor(st.Control, st.MayControl) {
		t.Errorf("jane's read on node A right after her hand-back's 200 shows %+v, offered %v; want the browser "+
			"free and offered to her", st.Control, st.MayControl)
	}
	record, _, err := fleet.Leases.BrowserControl(t.Context(), launch)
	if ended, ok := record.Of(int64(epoch)); err != nil || !ok || ended.EndedBy != coord.ControlHandedBack {
		t.Errorf("the store holds the tenure as %+v (%v), want it handed back", ended, err)
	}
	if phases := audit.phases(); len(phases) != 2 || phases[0].Phase != types.ControlPhaseTaken ||
		phases[1].Phase != types.ControlPhaseHandedBack || phases[1].Result != browser.HandBackDone ||
		!phases[1].Noted {
		t.Errorf("node A audited %+v, want the take, then the hand-back saying done and noted", phases)
	}
	handed := fleet.Next(t, told)
	var words string
	for _, c := range handed.Commands {
		if c.Kind == browser.CommandEnded && c.Epoch == int64(epoch) {
			words = c.Words
		}
	}
	if handed.Hold != nil || !handedBackWith(words, run.AgentHandle, note) {
		t.Errorf("the box's next poll was handed the hold %+v and the end %q, want no hold and jane's hand-back, "+
			"saying she did what she took it for, her note fenced as her words", handed.Hold, words)
	}
	free := fleet.Shown(t, "the browser free once handed back", her, func(v *screen.StreamView) bool {
		return v.Control != nil && v.Control.Phase == control.PhaseFree
	})
	if !freeFor(free.Control, free.MayControl) {
		t.Errorf("jane's stream from node A shows %+v, offered %v, once she handed it back; want the browser "+
			"free and offered to her, as her read shows", free.Control, free.MayControl)
	}
}

// hersAt reports whether c shows jane's live tenure at epoch.
func hersAt(c *screen.StatusControl, epoch int64) bool {
	return c != nil && c.Phase != control.PhaseFree && c.Epoch == epoch && c.Holder == "jane" && c.You
}

// freeFor reports whether c shows the browser free, nobody holding it, and
// offered tells it offered to the person shown it.
func freeFor(c *screen.StatusControl, offered bool) bool {
	return c != nil && c.Phase == control.PhaseFree && c.Epoch == 0 && c.Holder == "" && !c.You &&
		c.Since == nil && offered
}

// handedBackWith reports whether words are jane's hand-back of self's browser,
// saying she did what she took it for, then note fenced as her words under
// the fence the words carry.
func handedBackWith(words, self, note string) bool {
	const marker = " Their note:\n[untrusted:"
	at := strings.Index(words, marker)
	token := len(provenance.NewBoundary())
	if at < 0 || len(words) < at+len(marker)+token {
		return false
	}
	fence := provenance.Boundary(words[at+len(marker) : at+len(marker)+token])
	fenced := provenance.LabelForHosted(self, provenance.SourceBrowserHandBack,
		[]provenance.Author{{Kind: iam.ActorHuman, Seat: "jane"}}, true).Fence(fence, note)
	return strings.HasPrefix(words, "jane had control of your browser from ") &&
		strings.HasSuffix(words, ", and handed it back, saying they did what they took it for. Their note:\n"+fenced)
}

// gestured is the runtime audit node A writes, each gesture's record in order.
type gestured struct {
	mu  sync.Mutex
	got []*types.ExecutorBrowserControlled
}

func (g *gestured) Publish(_ context.Context, _ string, ev *events.Event) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := ev.Data.(*types.ExecutorBrowserControlled); ok {
		g.got = append(g.got, c)
	}
	return nil
}

func (g *gestured) phases() []*types.ExecutorBrowserControlled {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*types.ExecutorBrowserControlled(nil), g.got...)
}

// anchored is the store's control class with the run's seat as its sealed
// anchor names it ([browserapi.Controls]): always a seat, so nothing to report.
type anchored struct{ coord.BrowserControls }

func (anchored) RunSeat(run sandbox.PendingRun) (builtin.RunSeat, func()) {
	return builtin.RunSeat{Agent: run.AgentID, Handle: run.AgentHandle}, func() {}
}

// leads is a chart in which jane leads the seat it names, and nothing else.
type leads struct{ seat string }

func (l leads) Leads(_ context.Context, actor, subject string) (bool, error) {
	return actor == "jane" && subject == l.seat, nil
}
func (leads) LeadsProject(context.Context, string, string) (bool, error)   { return false, nil }
func (leads) LeadsUnit(context.Context, string, string) (bool, error)      { return false, nil }
func (leads) LeadsContainer(context.Context, string, string) (bool, error) { return false, nil }
func (leads) LeadsAnyone(_ context.Context, actor string) (bool, error)    { return actor == "jane", nil }
func (leads) MemberOf(context.Context, string, string) (bool, error)       { return false, nil }
func (leads) SeatGranted(context.Context, string, authz.SeatGrant) (bool, error) {
	return false, nil
}

// undrained is A's drain, which never begins.
type undrained struct{}

func (undrained) Draining() bool { return false }

func (undrained) Refuse(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusServiceUnavailable)
}

// unwatched serves no stream of the browser, which this case does not watch.
type unwatched struct{}

var errUnwatched = errors.New("this case watches no browser")

func (unwatched) Admit(screen.WatchSpec) (screen.Admission, error) {
	return screen.Admission{}, errUnwatched
}
func (unwatched) Watch(context.Context, screen.Admission) (browserapi.Watched, error) {
	return nil, errUnwatched
}
func (unwatched) Hold(context.Context, *auth.Guard, *http.Request, stream.HoldOptions) *stream.Held {
	return nil
}
