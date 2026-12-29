package assistant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// invitePage is a vendor page whose one control sends an invitation.
var invitePage = &wire.BrowserReport{URL: cloudKeysURL, Title: "Users",
	Outline: "- main\n  - button \"Send invite\" [ref=7]\n  - button \"Remove\" [ref=8]"}

// click is browser_act's call pressing the control ref on the latest page.
func click(id string, ref int) evals.Round {
	return evals.Call(id, catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
		"action": "click", "ref": ref})
}

// AN ACT AFTER A FAILED ACT WAITS FOR A READ: the browser answered `failed`
// to "Send invite", which may or may not have been taken, so the run's next
// act is refused before anything is sent and the model is told to read the
// page first; once a read has answered, an act runs again. Mutation: leave
// the run free to act after a failed act, and this fails.
func TestAnActAfterAFailedActWaitsForARead(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}), click("a1", 7), click("a2", 7),
		evals.Call("r2", catalog.BrowserReadTool, map[string]any{}), click("a3", 8),
		end("e1", wire.PlanRunDone, "The old key is revoked."), evals.Say("Revoked."))
	run, err := inBrowser(f, "run", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(run.TurnID, 0)
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, run.TurnID, wire.ProposalFailed, &wire.BrowserReport{Code: wire.BrowserFailed}, nil)
	if answer, _ := lastToolAnswer(f, "a1"); !strings.Contains(answer.Content, "may or may not have been taken") {
		t.Errorf("a failed act was told %q, want that it may have been taken", answer.Content)
	}
	answer, _ := lastToolAnswer(f, "a2")
	if !answer.Failed || !strings.Contains(answer.Content, "read the page with browser_read first") {
		t.Fatalf("an act right after a failed act answered %+v, want refused until a read", answer)
	}
	acts := func() int {
		n := 0
		for _, p := range f.Store.Proposals() {
			if p.Turn == run.TurnID && p.Tool == catalog.BrowserActTool {
				n++
			}
		}
		return n
	}
	if n := acts(); n != 1 {
		t.Errorf("the run sent %d acts before it read the page again, want only the failed one", n)
	}
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	if n := acts(); n != 2 {
		t.Errorf("the run sent %d acts, want the act after the read sent too", n)
	}
}

// AN ACT AFTER A CANCELLED ACT WAITS FOR A READ, across runs: the step's
// first run pressed "Send invite" and the browser stopped it before it
// answered, which ends the run. The retry is told the last run's acts as
// Crewlet recorded them, the press marked as possibly taken with its control
// named only inside the page's fence, and its first act is refused until it
// has read the page; it reads, finds the invitation sent, and ends already.
// Mutation: start the retry free to act, or tell it nothing of the last
// run's acts, and this fails.
func TestAnActAfterACancelledActWaitsForARead(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}), click("a0", 7),
		evals.Say("The browser stopped before the invite was confirmed."),
		click("a1", 7), evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunAlready, "The invitation is already sent."), evals.Say("Already sent."))
	first, err := inBrowser(f, "first", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, first.TurnID, wire.ProposalFailed, &wire.BrowserReport{Code: wire.BrowserCancelled}, nil)

	asked := len(f.Model.Requests())
	retry, err := inBrowser(f, "retry", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(retry.TurnID, 0)
	told := requestsText(f.Model.Requests()[asked])
	if !strings.Contains(told, "1 sent and never confirmed, so it may have been taken") ||
		!strings.Contains(told, "Never repeat on a guess") {
		t.Errorf("the retry was not told the last run's unconfirmed act:\n%s", told)
	}
	lead, fenced, found := strings.Cut(told, "Crewlet recorded the last run's acts")
	if !found || strings.Contains(lead, "Send invite") || !strings.Contains(fenced, "trust=external") ||
		!strings.Contains(fenced, "“Send invite”") {
		t.Errorf("the last run's act was not told with its control fenced as the page's:\n%s", told)
	}
	answer, _ := lastToolAnswer(f, "a1")
	if !answer.Failed || !strings.Contains(answer.Content, "read the page with browser_read first") {
		t.Fatalf("the retry's act before any read answered %+v, want refused until a read", answer)
	}
	resumeBrowser(t, f, retry.TurnID, wire.ProposalApplied, &wire.BrowserReport{URL: cloudKeysURL,
		Title: "Users", Outline: "- main\n  - row \"Invitation sent\""}, nil)
	resumeBrowser(t, f, retry.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	if s := stepOf(planNow(t, f, card, "r1"), "revoke-old"); s.Run == nil || s.Run.Outcome != wire.PlanRunAlready {
		t.Errorf("the retry left the step with %+v, want already so", s.Run)
	}
	if slices.ContainsFunc(f.Store.Proposals(), func(p assistantdomain.Proposal) bool {
		return p.Turn == retry.TurnID && p.Tool == catalog.BrowserActTool
	}) {
		t.Error("the retry sent an act to the browser before it read the page")
	}
}

// A RETRY IS TOLD WHICH OF THE LAST RUN'S ACTS WERE TAKEN, from each act's own
// record: one the browser applied, and one the person refused in the app,
// which was never taken and leaves the retry free to act once it has read.
// Mutation: record a refused act's row without the browser's code, and this
// fails.
func TestARetryIsToldWhichOfTheLastRunsActsWereTaken(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}), click("a0", 8), click("a1", 7),
		end("e0", wire.PlanRunNotDone, "The person said no to sending the invite."), evals.Say("Stopped."),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunNotDone, "Nothing to do yet."), evals.Say("Not yet."))
	first, err := inBrowser(f, "first", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, first.TurnID, wire.ProposalFailed, &wire.BrowserReport{Code: wire.BrowserDenied}, nil)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)

	asked := len(f.Model.Requests())
	runStep(t, f, card, "retry", "revoke-old", invitePage, &wire.BrowserReport{})
	told := requestsText(f.Model.Requests()[asked])
	switch {
	case !strings.Contains(told, "oldest first: 1 taken; 2 not taken."):
		t.Errorf("the retry was not told which acts were taken:\n%s", told)
	case strings.Contains(told, "may have been taken"):
		t.Errorf("the retry was told an act the person refused may have been taken:\n%s", told)
	}
}

// A RETRY TOLD ITS EARLIER ACTS STILL READS THE PAGE BEFORE IT ENDS ALREADY:
// the last run's rows name the page's controls, but a run that read no page
// of its own is recorded not done, whatever it says. Mutation: count the
// earlier acts' rows as the retry's read of the page, and this fails.
func TestARetryToldItsEarlierActsIsNotDoneWithoutAReadOfItsOwn(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}), click("a0", 7),
		evals.Say("The browser stopped before the invite was confirmed."),
		end("e1", wire.PlanRunAlready, "The invitation is already sent."), evals.Say("Already sent."))
	first, err := inBrowser(f, "first", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, invitePage, nil)
	resumeBrowser(t, f, first.TurnID, wire.ProposalFailed, &wire.BrowserReport{Code: wire.BrowserCancelled}, nil)
	retry, err := inBrowser(f, "retry", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(retry.TurnID, 0)
	resumeBrowser(t, f, retry.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	if s := stepOf(planNow(t, f, card, "r1"), "revoke-old"); s.Run == nil || s.Run.Outcome != wire.PlanRunNotDone {
		t.Errorf("a retry that read no page ended the step with %+v, want not done", s.Run)
	}
}

// AN ACT REFUSED BEFORE IT WAS SENT IS NEVER TOLD AS POSSIBLY TAKEN: the
// last run's act the engine refused as written never reached the browser, so
// the retry is told it was not taken and starts free to act once it has read.
// Mutation: read a row the engine refused before sending as unconfirmed, and
// this fails.
func TestARetryIsNotToldAnActRefusedBeforeSendingMayHaveBeenTaken(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}),
		evals.Call("a0", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
			"action": "teleport", "ref": 7}),
		end("e0", wire.PlanRunNotDone, "The control could not be pressed."), evals.Say("Stopped."),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunNotDone, "Nothing to do yet."), evals.Say("Not yet."))
	first, err := inBrowser(f, "first", card, "revoke-old")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, invitePage, nil)
	if answer, _ := lastToolAnswer(f, "a0"); !answer.Failed ||
		!strings.Contains(answer.Content, "the arguments are refused") {
		t.Fatalf("the act as written answered %+v, want refused before it was sent", answer)
	}
	resumeBrowser(t, f, first.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)

	asked := len(f.Model.Requests())
	runStep(t, f, card, "retry", "revoke-old", invitePage, &wire.BrowserReport{})
	told := requestsText(f.Model.Requests()[asked])
	switch {
	case !strings.Contains(told, "oldest first: 1 not taken."):
		t.Errorf("the retry was not told the refused act was not taken:\n%s", told)
	case strings.Contains(told, "may have been taken"):
		t.Errorf("the retry was told an act refused before sending may have been taken:\n%s", told)
	}
}
