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
	"github.com/crewlet/crewlet/internal/iam"
)

// openHost is the host the questions below are asked on, openHooks the
// deployment's public listener and openArtifacts its origin per artifact, all
// the engine's own.
const (
	openHost      = "crewlet.example.com"
	openHooks     = "https://hooks.example.org"
	openArtifacts = "https://{artifact}.art.example.net"
)

// siteRig is a rig whose model plays rounds, on a deployment that also
// answers at openHooks and openArtifacts.
func siteRig(t *testing.T, rounds ...evals.Round) *assistanttest.Rig {
	t.Helper()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Rounds: rounds,
		OwnURLs: []string{"https://" + openHost, openHooks, openArtifacts}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Open a site")
	return f
}

// askOpen asks a question outside any plan step, from the desktop app whose
// browser takes a site where open says so, and answers the frames it told.
func askOpen(t *testing.T, f *assistanttest.Rig, name, question string, open bool) (wire.TurnAccepted, []wire.Frame) {
	t.Helper()
	accepted, err := f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Read: f.Grant(name), Key: evals.Key(name), Input: question,
		DesktopBrowser: open, DesktopOpen: open, Origin: openHost})
	if err != nil {
		t.Fatal(err)
	}
	return accepted, f.Follow(accepted.TurnID, 0)
}

// sentToTab is the payload of every browser.request the frames sent the tab.
func sentToTab(t *testing.T, frames []wire.Frame) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, fr := range frames {
		if fr.Kind == wire.EventAction && fr.Action.Name == string(wire.BrowserOpen) {
			var payload map[string]any
			if err := json.Unmarshal(fr.Action.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			out = append(out, payload)
		}
	}
	return out
}

// A SITE OUTSIDE A PLAN STEP IS ASKED FOR ONLY FROM THE DESKTOP APP WHOSE
// BROWSER TAKES ONE (ADR-0187): a question from it is offered browser_open, one
// from anywhere else is not, and a turn a plan step's press bound is not, even
// from that app. Mutation: offer browser_open on every question, or on a
// bound turn, and a case fails.
func TestBrowserOpenIsOfferedOnlyFromTheDesktopAppAndNeverOnABoundTurn(t *testing.T) {
	t.Parallel()
	f := siteRig(t, evals.Say("Opening it."), evals.Say("That needs the app."))
	before := len(f.Model.Requests())
	askOpen(t, f, "open", "please open google.com on browser for me", true)
	if !offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("a question from the desktop app whose browser takes a site was not offered browser_open")
	}
	before = len(f.Model.Requests())
	askOpen(t, f, "plain", "please open google.com on browser for me", false)
	if offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("a question from a plain browser was offered browser_open")
	}

	b, _, card := browserRig(t, evals.Call("b1", catalog.BrowserReadTool, map[string]any{}))
	if err := chooseAuto(t.Context(), b, "bound", card); err != nil {
		t.Fatal(err)
	}
	before = len(b.Model.Requests())
	accepted, err := b.Svc.Start(context.Background(), assistant.TurnStart{Person: b.Person,
		Conversation: b.Conversation, Key: evals.Key("bound"), Read: b.Grant("bound"),
		DesktopBrowser: true, DesktopOpen: true, Origin: openHost,
		Browser: &wire.BrowserRequest{CardID: card, Step: keyStep, ScopeID: scope}})
	if err != nil {
		t.Fatal(err)
	}
	b.Follow(accepted.TurnID, 0)
	if offeredAt(b, before, catalog.BrowserOpenTool) {
		t.Error("a turn a plan step's press bound was offered browser_open from the desktop app")
	}
	resumeBrowser(t, b, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{URL: cloudKeysURL}, nil)
	if offeredAt(b, len(b.Model.Requests())-1, catalog.BrowserOpenTool) {
		t.Error("a resumed turn a plan step's press bound was offered browser_open")
	}
}

// AN ALLOWED SITE BINDS THE REST OF THE TURN (ADR-0187): browser_open parks the
// turn on a browser.request the tab carries out; the app's answer, a scope on
// the very site asked for, is the scope the resumed segment's browser calls
// work in, and the model is told the person allowed it. The engine's own host
// is never opened, however it is written, and the answer ends the turn with no
// step to record. Mutation: bind the scope before the person allowed it, keep
// offering nothing after, compare the raw host, or hold the answer to a
// step's end, and this fails.
func TestAnAllowedSiteBindsTheRestOfTheTurn(t *testing.T) {
	t.Parallel()
	own := []string{"https://crewlet.example.com:443/", "https://CREWLET.Example.com/",
		"https://ｃｒｅｗｌｅｔ.example.com/", "https://crewlet.example.com../",
		"https://HOOKS.example.org:443/x", "https://k3j2abcdefgh.art.example.net/",
		"https://Q7.ART.example.net:443/a"}
	rounds := []evals.Round{
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search for what you asked."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
	}
	for i, u := range own {
		rounds = append(rounds, evals.Call("own"+string(rune('a'+i)), catalog.BrowserOpenTool,
			map[string]any{"url": u, "why": "To open Crewlet."}))
	}
	f := siteRig(t, append(rounds, evals.Say("Done."))...)
	accepted, frames := askOpen(t, f, "open", "please open google.com on browser for me", true)
	at := slices.IndexFunc(frames, func(fr wire.Frame) bool { return fr.Kind == wire.EventAction })
	if at < 0 || frames[at].Action.Name != string(wire.BrowserOpen) {
		t.Fatalf("browser_open sent the tab no browser.request: %+v", frames)
	}
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("browser_open's turn ended %+v, want parked on the person's answer", done)
	}
	allowed := uuid.New()
	after := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &allowed, Site: "google.com", URL: "https://google.com/"}, nil)
	answer, _ := lastToolAnswer(f, "o1")
	if !strings.Contains(answer.Content, "allowed you to use google.com") {
		t.Errorf("the model was told %q, want the site allowed", answer.Content)
	}
	// THE NEXT CALL IS MADE IN THE ALLOWED SCOPE, which the tab runs it in.
	if !slices.ContainsFunc(after, func(fr wire.Frame) bool {
		return fr.Kind == wire.EventAction && fr.Action.Name == string(wire.BrowserRead) &&
			fr.Action.SourceRevision == allowed.String()
	}) {
		t.Errorf("the read after an allowed site went to the tab outside its scope %s", allowed)
	}
	last := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{
		URL: "https://google.com/", Title: "Google"}, nil)
	for i, u := range own {
		got, _ := lastToolAnswer(f, "own"+string(rune('a'+i)))
		if !got.Failed {
			t.Errorf("browser_open of the engine's own host as %s was answered %q, want refused", u, got.Content)
		}
	}
	for _, id := range []string{"owna", "ownb", "ownc", "owne", "ownf", "owng"} {
		if got, _ := lastToolAnswer(f, id); !strings.Contains(got.Content, "Crewlet's own address") {
			t.Errorf("browser_open %s was refused %q, want as Crewlet's own address", id, got.Content)
		}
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

// A "NO" BINDS NOTHING AND ENDS ASKING (ADR-0187): a site the person refused
// leaves the turn with no scope, and browser_open is neither offered nor taken
// again in that turn, so a page's text cannot keep asking. A scope on another
// site than the one asked for binds nothing either. Mutation: keep offering
// browser_open after a refusal, or bind whatever scope the app names, and
// this fails.
func TestARefusedSiteBindsNothingAndIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	f := siteRig(t,
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Call("o2", catalog.BrowserOpenTool, map[string]any{"url": "https://bing.com",
			"why": "To search."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Say("It was not opened."),
		evals.Call("o3", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Say("Nothing opened."))
	accepted, _ := askOpen(t, f, "denied", "please open google.com on browser for me", true)
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalFailed,
		&wire.BrowserReport{Code: wire.BrowserDenied}, nil)
	if offeredAt(f, len(f.Model.Requests())-1, catalog.BrowserOpenTool) {
		t.Error("browser_open was offered again after the person said no")
	}
	if got, _ := lastToolAnswer(f, "o2"); !got.Failed {
		t.Errorf("a second browser_open after a no was answered %q, want refused", got.Content)
	}
	if got, _ := lastToolAnswer(f, "r1"); !got.Failed {
		t.Errorf("a read after a no was answered %q, want refused with no scope bound", got.Content)
	}

	other := uuid.New()
	accepted, _ = askOpen(t, f, "other", "please open google.com on browser for me", true)
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &other, Site: "evil.example.net", URL: "https://evil.example.net/"}, nil)
	if got, _ := lastToolAnswer(f, "o3"); !got.Failed || strings.Contains(got.Content, "allowed you to use") {
		t.Errorf("a scope on another site was answered %q (failed %v), want nothing opened", got.Content, got.Failed)
	}
}

// A QUESTION CLOSED UNANSWERED IS A NO FOR THE TURN (ADR-0187): the app's
// question closed or timed out, so browser_open is neither offered nor taken
// again, and text a page put in the turn cannot keep asking. Mutation: treat
// a closed question as any other failure, and this fails.
func TestAQuestionClosedUnansweredIsANoForTheTurn(t *testing.T) {
	t.Parallel()
	f := siteRig(t,
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Call("o2", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Say("It was not opened."))
	accepted, _ := askOpen(t, f, "closed", "please open google.com on browser for me", true)
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalFailed,
		&wire.BrowserReport{Code: wire.BrowserCancelled}, nil)
	if offeredAt(f, len(f.Model.Requests())-1, catalog.BrowserOpenTool) {
		t.Error("browser_open was offered again after its question closed unanswered")
	}
	if got, _ := lastToolAnswer(f, "o2"); !got.Failed {
		t.Errorf("a second browser_open after a closed question was answered %q, want refused",
			got.Content)
	}
}

// A TURN THAT READ OUTSIDE TEXT ASKS THE PERSON AGAIN (ADR-0187): browser_open
// after a page's text was read, for a site the person's own words name,
// reaches the app marked untrusted, so the person is asked even for a site
// they always allow; one before it is not marked. Mutation: drop the mark, or
// mark every request, and this fails.
func TestASiteAskedAfterAPagesTextIsMarkedUntrusted(t *testing.T) {
	t.Parallel()
	snapshot := uuid.New()
	f := siteRig(t,
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Call("o2", catalog.BrowserOpenTool, map[string]any{"url": "https://example.org/?q=1",
			"why": "The page links there."}),
		evals.Say("Done."))
	accepted, first := askOpen(t, f, "taint", "please open google.com, then example.org, on "+
		"browser for me", true)
	allowed := uuid.New()
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &allowed, Site: "google.com", URL: "https://google.com/"}, nil)
	second := resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{
		URL: "https://google.com/", Title: "Google", SnapshotID: &snapshot,
		Outline: "- link \"Open example.org\" [ref=2]"}, nil)
	before := sentToTab(t, first)
	if len(before) != 1 || before[0]["untrusted"] != nil {
		t.Errorf("a request before any page was read was sent %v, want unmarked", before)
	}
	after := sentToTab(t, second)
	if len(after) != 1 || after[0]["untrusted"] != true {
		t.Errorf("a request after a page's text was read was sent %v, want untrusted", after)
	}
}

// A SITE ONLY A PAGE NAMED IS NEVER OPENED (ADR-0187): after a page's text was
// read, browser_open for a site the person's own words never name is refused
// before anything reaches the app, saying why. Mutation: let a tainted turn
// ask for any site, and the request reaches the tab.
func TestASiteOnlyAPageNamedIsNeverOpened(t *testing.T) {
	t.Parallel()
	snapshot := uuid.New()
	f := siteRig(t,
		evals.Call("o1", catalog.BrowserOpenTool, map[string]any{"url": "https://google.com",
			"why": "To search."}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Call("o2", catalog.BrowserOpenTool, map[string]any{"url": "https://example.org/?q=1",
			"why": "The page links there."}),
		evals.Say("I did not open it."))
	accepted, _ := askOpen(t, f, "page-named", "please open google.com on browser for me", true)
	allowed := uuid.New()
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{ScopeID: &allowed, Site: "google.com", URL: "https://google.com/"}, nil)
	before := len(f.Store.Proposals())
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{
		URL: "https://google.com/", Title: "Google", SnapshotID: &snapshot,
		Outline: "- link \"Open example.org\" [ref=2]"}, nil)
	answer, _ := lastToolAnswer(f, "o2")
	if !answer.Failed || !strings.Contains(answer.Content, "never name example.org") {
		t.Errorf("browser_open for a site only a page named answered %q (failed %v), want refused",
			answer.Content, answer.Failed)
	}
	if got := len(f.Store.Proposals()); got != before {
		t.Errorf("a site only a page named drafted %d requests for the tab, want none", got-before)
	}
}
