package assistant_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// ask asks a question outside any plan step, from the desktop app whose
// browser takes a site where open says so, and answers the frames it told.
func askOpen(t *testing.T, f interface {
	Follow(uuid.UUID, uint64) []wire.Frame
}, start func(assistant.TurnStart) (wire.TurnAccepted, error), name, question string, open bool) (wire.TurnAccepted, []wire.Frame) {
	t.Helper()
	accepted, err := start(assistant.TurnStart{Key: evals.Key(name), Input: question,
		DesktopBrowser: open, DesktopOpen: open, Origin: "crewlet.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return accepted, f.Follow(accepted.TurnID, 0)
}

// A SITE OUTSIDE A PLAN STEP IS ASKED FOR ONLY FROM THE DESKTOP APP WHOSE
// BROWSER TAKES ONE (ADR-0187): a question from it is offered browser_open, one
// from anywhere else is not, and a turn a plan step's press bound is not.
// Mutation: offer browser_open on every question, or on a bound turn, and a
// case fails.
func TestBrowserOpenIsOfferedOnlyFromTheDesktopAppAndNeverOnABoundTurn(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Say("Opening it."), evals.Say("That needs the app."),
		evals.Call("b1", catalog.BrowserReadTool, map[string]any{}))
	start := func(ts assistant.TurnStart) (wire.TurnAccepted, error) {
		ts.Person, ts.Conversation, ts.Read = f.Person, f.Conversation, f.Grant(ts.Key)
		return f.Svc.Start(context.Background(), ts)
	}
	before := len(f.Model.Requests())
	askOpen(t, f, start, "open", "please open google.com on browser for me", true)
	if !offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("a question from the desktop app whose browser takes a site was not offered browser_open")
	}
	before = len(f.Model.Requests())
	askOpen(t, f, start, "plain", "please open google.com on browser for me", false)
	if offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("a question from a plain browser was offered browser_open")
	}
	before = len(f.Model.Requests())
	browse(t, f, card, "bound")
	if offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("a turn a plan step's press bound was offered browser_open")
	}
}

// AN ALLOWED SITE BINDS THE REST OF THE TURN (ADR-0187): browser_open parks the
// turn on a browser.request the tab carries out; the app's answer, a scope on
// one site, is the scope the resumed segment's browser calls work in, and the
// model is told the person allowed it. A refusal binds nothing. The engine's
// own host is never opened, and the answer ends the turn with no step to
// record. Mutation: bind the scope before the person allowed it, keep
// offering nothing after, or hold the answer to a step's end, and this fails.
func TestAnAllowedSiteBindsTheRestOfTheTurn(t *testing.T) {
	t.Parallel()
	f, _, _ := browserRig(t,
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search for what you asked."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Call("o2", catalog.BrowserOpenTool, map[string]any{"url": "https://crewlet.example.com/",
			"why": "To open Crewlet."}),
		evals.Say("Done."))
	start := func(ts assistant.TurnStart) (wire.TurnAccepted, error) {
		ts.Person, ts.Conversation, ts.Read = f.Person, f.Conversation, f.Grant(ts.Key)
		return f.Svc.Start(context.Background(), ts)
	}
	accepted, frames := askOpen(t, f, start, "open", "please open google.com on browser for me", true)
	at := slices.IndexFunc(frames, func(fr wire.Frame) bool { return fr.Kind == wire.EventAction })
	if at < 0 || frames[at].Action.Name != string(wire.BrowserOpen) {
		t.Fatalf("browser_open sent the tab no browser.request: %+v", frames)
	}
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("browser_open's turn ended %+v, want parked on the person's answer", done)
	}
	scope := uuid.New()
	after := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &scope, Site: "google.com", URL: "https://google.com/"}, nil)
	answer, _ := lastToolAnswer(f, "o1")
	if !strings.Contains(answer.Content, "allowed you to use google.com") {
		t.Errorf("the model was told %q, want the site allowed", answer.Content)
	}
	// THE NEXT CALL IS MADE IN THE ALLOWED SCOPE, which the tab runs it in.
	if !slices.ContainsFunc(after, func(fr wire.Frame) bool {
		return fr.Kind == wire.EventAction && fr.Action.Name == string(wire.BrowserRead) &&
			fr.Action.SourceRevision == scope.String()
	}) {
		t.Errorf("the read after an allowed site went to the tab outside its scope %s", scope)
	}
	last := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{
		URL: "https://google.com/", Title: "Google"}, nil)
	if own, _ := lastToolAnswer(f, "o2"); !own.Failed || !strings.Contains(own.Content, "Crewlet's own address") {
		t.Errorf("browser_open of the engine's own host was answered %q, want refused", own.Content)
	}
	// A SITE HAS NO STEP TO RECORD: the answer ends the turn, and with it the
	// scope, and the model is never told a step is left open.
	if done := evals.Last(last, wire.EventDone); done == nil || done.Done.State != wire.TurnCompleted {
		t.Errorf("the turn on an allowed site ended %+v, want completed by its answer", done)
	}
	if strings.Contains(f.Model.Prompts(), "is still open, and answering now ends it") {
		t.Error("an answer on an allowed site was told a browser step is still open")
	}
}
