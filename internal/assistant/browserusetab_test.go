package assistant_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// askTab asks question from the desktop app that lets Ask Crewlet ask to work
// in the page in front, where tab says so, as the context c found the
// browser, and answers what it told.
func askTab(t *testing.T, f *assistanttest.Rig, name, question string, tab bool, c *wire.BrowserContext) (wire.TurnAccepted, []wire.Frame) {
	t.Helper()
	accepted, err := f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Read: f.Grant(name), Key: evals.Key(name), Input: question,
		DesktopBrowser: true, DesktopOpen: true, DesktopUseTab: tab, Origin: openHost,
		BrowserContext: c})
	if err != nil {
		t.Fatal(err)
	}
	return accepted, f.Follow(accepted.TurnID, 0)
}

// tabAsked is the payload of every browser.useTab the frames sent the tab.
func tabAsked(t *testing.T, frames []wire.Frame) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, fr := range frames {
		if fr.Kind == wire.EventAction && fr.Action.Name == string(wire.BrowserUseTab) {
			var payload map[string]any
			if err := json.Unmarshal(fr.Action.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			out = append(out, payload)
		}
	}
	return out
}

// frontTab is the browser context of a question asked with docs.example.com
// in front.
func frontTab() *wire.BrowserContext {
	return &wire.BrowserContext{Open: true, Site: "docs.example.com"}
}

// THE PAGE IN FRONT IS ASKED FOR ONLY FROM AN APP THAT TAKES IT (ADR-0187):
// browser_use_tab is offered on a question from the desktop app that says so,
// never from an older app or a plain browser, never on a turn a plan step's
// press bound, and the model is told to use it for a task in the page.
// Mutation: offer it on every question, or on a bound turn, and a case fails.
func TestBrowserUseTabIsOfferedOnlyFromAnAppThatTakesIt(t *testing.T) {
	t.Parallel()
	f := siteRig(t, evals.Say("Asking."), evals.Say("Older app."))
	before := len(f.Model.Requests())
	askTab(t, f, "tab", "fix it here", true, frontTab())
	if !offeredAt(f, before, catalog.BrowserUseTabTool) {
		t.Error("a question from an app that takes the page in front was not offered browser_use_tab")
	}
	if !strings.Contains(f.Model.Prompts(), "call "+catalog.BrowserUseTabTool) {
		t.Error("the model was not told to use the page in front for a task in it")
	}
	before = len(f.Model.Requests())
	askTab(t, f, "older", "fix it here", false, frontTab())
	if offeredAt(f, before, catalog.BrowserUseTabTool) {
		t.Error("a question from an app that does not take the page in front was offered browser_use_tab")
	}

	b, _, card := browserRig(t, evals.Call("b1", catalog.BrowserReadTool, map[string]any{}))
	if err := chooseAuto(t.Context(), b, "bound", card); err != nil {
		t.Fatal(err)
	}
	before = len(b.Model.Requests())
	accepted, err := b.Svc.Start(context.Background(), assistant.TurnStart{Person: b.Person,
		Conversation: b.Conversation, Key: evals.Key("bound"), Read: b.Grant("bound"),
		DesktopBrowser: true, DesktopUseTab: true, Origin: openHost,
		Browser: &wire.BrowserRequest{CardID: card, Step: keyStep, ScopeID: scope}})
	if err != nil {
		t.Fatal(err)
	}
	b.Follow(accepted.TurnID, 0)
	if offeredAt(b, before, catalog.BrowserUseTabTool) {
		t.Error("a turn a plan step's press bound was offered browser_use_tab")
	}
}

// THE PAGE IN FRONT, ALLOWED, BINDS THE REST OF THE TURN (ADR-0187):
// browser_use_tab names no address, parks the turn on the app's question, and
// the app's scope on the page's site is where the next call works; the model
// is told the tab is the person's. Mutation: send an address, bind before the
// answer, or send the next read outside the scope, and this fails.
func TestAnAllowedPageInFrontBindsTheRestOfTheTurn(t *testing.T) {
	t.Parallel()
	f := siteRig(t,
		evals.Call("u1", catalog.BrowserUseTabTool, map[string]any{"why": "To fix the form you have open."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Say("Done."))
	accepted, frames := askTab(t, f, "allowed", "fix it here", true, frontTab())
	asked := tabAsked(t, frames)
	if len(asked) != 1 || asked[0]["reason"] != "To fix the form you have open." ||
		asked[0]["url"] != nil || asked[0]["untrusted"] != nil {
		t.Fatalf("browser_use_tab sent the tab %+v, want one trusted question with no address", asked)
	}
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("browser_use_tab's turn ended %+v, want parked on the person's answer", done)
	}
	allowed, tab := uuid.New(), uuid.New()
	after := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &allowed, Site: "Docs.Example.com", TabID: &tab}, nil)
	if answer, _ := lastToolAnswer(f, "u1"); !strings.Contains(answer.Content,
		"work in the page they have open on Docs.Example.com, in that very tab, which is theirs") {
		t.Errorf("the model was told %q, want the person's page allowed", answer.Content)
	}
	if !slices.ContainsFunc(after, func(fr wire.Frame) bool {
		return fr.Kind == wire.EventAction && fr.Action.Name == string(wire.BrowserRead) &&
			fr.Action.SourceRevision == allowed.String()
	}) {
		t.Errorf("the read after the page in front was allowed went outside its scope %s", allowed)
	}
}

// THE PAGE IN FRONT IS NEVER A SITE THE ENGINE DOES NOT USE (ADR-0187): an
// answer whose scope is on a local, numeric or own host binds nothing, and a
// "no" ends asking for the turn. Mutation: bind whatever scope the app names,
// or keep offering after a no, and a case fails.
func TestAPageInFrontTheEngineNeverUsesBindsNothing(t *testing.T) {
	t.Parallel()
	for _, site := range []string{"localhost", "10.0.0.7", "intranet", "CREWLET.example.com"} {
		t.Run(site, func(t *testing.T) {
			t.Parallel()
			f := siteRig(t,
				evals.Call("u1", catalog.BrowserUseTabTool, map[string]any{"why": "To look."}),
				evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
				evals.Say("Nothing open."))
			accepted, _ := askTab(t, f, "own", "check this page", true, &wire.BrowserContext{Open: true})
			scope := uuid.New()
			resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
				&wire.BrowserReport{ScopeID: &scope, Site: site}, nil)
			if answer, _ := lastToolAnswer(f, "u1"); !strings.Contains(answer.Content, "work in no page") {
				t.Errorf("a scope on %s was told %q, want no page bound", site, answer.Content)
			}
			if read, _ := lastToolAnswer(f, "r1"); !read.Failed {
				t.Errorf("a read after a scope on %s ran: %q", site, read.Content)
			}
		})
	}

	f := siteRig(t,
		evals.Call("u1", catalog.BrowserUseTabTool, map[string]any{"why": "To look."}),
		evals.Call("u2", catalog.BrowserUseTabTool, map[string]any{"why": "Again."}),
		evals.Say("Not allowed."))
	accepted, _ := askTab(t, f, "no", "check this page", true, frontTab())
	before := len(f.Model.Requests())
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalFailed,
		&wire.BrowserReport{Code: wire.BrowserDenied}, nil)
	if offeredAt(f, before, catalog.BrowserUseTabTool) || offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("the turn was offered a site again after the person said no")
	}
	if again, _ := lastToolAnswer(f, "u2"); !again.Failed {
		t.Errorf("the page in front was asked for again after a no: %q", again.Content)
	}
}

// THE PAGE IN FRONT ASKED FOR AFTER A PAGE'S TEXT IS MARKED UNTRUSTED
// (ADR-0187): with the person's browser chip on, the turn read the page from
// its first round, so the app asks even for a site they always allow.
// Mutation: mark the request only after a read the model made, and this fails.
func TestAPageInFrontAskedAfterAPagesTextIsMarkedUntrusted(t *testing.T) {
	t.Parallel()
	f := siteRig(t,
		evals.Call("u1", catalog.BrowserUseTabTool, map[string]any{"why": "To fix the form."}),
		evals.Say("Asking."))
	c := frontTab()
	c.Page = &wire.BrowserPage{URL: "https://docs.example.com/form", Title: "Form"}
	_, frames := askTab(t, f, "chip", "fix it here", true, c)
	if asked := tabAsked(t, frames); len(asked) != 1 || asked[0]["untrusted"] != true {
		t.Errorf("the page in front was asked for as %+v after the chip's page, want untrusted", asked)
	}
}
