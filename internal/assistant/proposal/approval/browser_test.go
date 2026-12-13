package approval_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval/approvaltest"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// browserScope is the desktop scope a test's browser calls are made in.
const browserScope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f"

// browserCall records a browser read the turn approved itself, as the turn
// records one.
func browserCall(t *testing.T, f *approvaltest.Fleet, owner iam.Principal) uuid.UUID {
	t.Helper()
	p := f.Propose(t, owner, func(d *proposal.Draft) {
		d.Tool, d.Act, d.Scope = "browser_read", "", wire.ScopeBrowser
		d.Preview.SourceRevision, d.PageRevision = "", browserScope
		d.Preview.Request = exec.Request{Method: wire.BrowserMethod,
			Path: wire.BrowserActionPath + string(wire.BrowserRead), Body: []byte(`{"outline":true}`)}
	})
	p.State, p.DecidedAt = wire.ProposalApproved, f.Now()
	f.Store.Put(p)
	return p.ID
}

// report sends one tab's report on action.
func report(ctx context.Context, t *testing.T, f *approvaltest.Fleet, action uuid.UUID,
	r wire.ActionReport) (wire.ActionAnswer, error) {

	t.Helper()
	return f.Node(t).Report(ctx, approval.Report{Action: action, Key: uuid.NewString(), Report: r})
}

// A BROWSER CALL IS CLAIMED ONCE ACROSS TABS, INSIDE ITS CLAIM WINDOW, AND ITS
// REPORT CARRIES THE BROWSER'S ANSWER TO THE TURN (ADR-0186). A tab that
// cannot run it may not settle it early, a report must carry the browser's
// answer, and a page action's report may carry none. Mutation: drop the
// arbitration and two tabs claim; take a report without its answer and the
// turn resumes on nothing.
func TestABrowserCallIsClaimedOnceAndItsReportResumesTheTurn(t *testing.T) {
	t.Parallel()
	f := approvaltest.NewFleet()
	ada := approvaltest.Person(approvaltest.Noon.Add(time.Hour))
	ctx := approvaltest.As(t.Context(), ada)
	id := browserCall(t, f, ada)
	if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionUnanswered}); !errors.Is(err, approval.ErrNotDue) {
		t.Fatalf("an early unanswered report answered %v, want not due", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = report(ctx, t, f, id, wire.ActionReport{State: wire.ActionApplying,
				Revision: browserScope})
		})
	}
	wg.Wait()
	claimed := 0
	for _, err := range errs {
		switch {
		case err == nil:
			claimed++
		case !errors.Is(err, approval.ErrActionClaimed):
			t.Errorf("a losing claim answered %v", err)
		}
	}
	if claimed != 1 {
		t.Fatalf("%d tabs claimed the browser call, want one", claimed)
	}
	if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionApplied}); !errors.Is(err, approval.ErrInvalidReport) {
		t.Errorf("a report without the browser's answer answered %v, want refused", err)
	}
	snapshot := uuid.New()
	answer := &wire.BrowserReport{URL: "https://appstoreconnect.apple.com/access/integrations/api",
		Title: "Integrations", SnapshotID: &snapshot, Outline: `button "Generate API Key" [ref=4]`}
	if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionApplied, Browser: answer}); err != nil {
		t.Fatal(err)
	}
	r := f.Turns.Resumed()
	if len(r) != 1 || r[0].State != wire.ProposalApplied || !r[0].ClientReported || r[0].Browser == nil ||
		r[0].Browser.Outline != answer.Outline {
		t.Fatalf("the browser's report resumed %+v, want the turn handed the page", r)
	}

	page := f.Propose(t, ada, func(d *proposal.Draft) {
		d.Tool, d.Act, d.Scope = "propose_page_change", "", wire.ScopePage
		d.Preview.SourceRevision, d.PageRevision = "", "r1"
		d.Preview.Request = exec.Request{Method: proposal.PageMethod,
			Path: proposal.PageActionPath + "work.filters", Body: []byte(`{}`)}
	})
	if _, err := report(ctx, t, f, page.ID, wire.ActionReport{State: wire.ActionApplied, Revision: "r1",
		Browser: answer}); !errors.Is(err, approval.ErrInvalidReport) {
		t.Errorf("a page action's report carrying a browser answer answered %v, want refused", err)
	}
}

// A BROWSER CALL NO TAB CLAIMED IN ITS WINDOW FAILS CLEANLY: past the window a
// claim is refused and settles it failed, as a tab's unanswered report does,
// and either resumes the turn with the failure its model reads; whichever
// comes first decides. Mutation: let a late claim through and the browser
// acts after the turn was told nothing happened.
func TestAnUnclaimedBrowserCallFailsCleanlyOnceItsWindowCloses(t *testing.T) {
	t.Parallel()
	for _, first := range []wire.ActionState{wire.ActionApplying, wire.ActionUnanswered} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			f := approvaltest.NewFleet()
			ada := approvaltest.Person(approvaltest.Noon.Add(time.Hour))
			ctx := approvaltest.As(t.Context(), ada)
			id := browserCall(t, f, ada)
			f.Set(approvaltest.Noon.Add(proposal.BrowserClaimWindow + time.Microsecond))
			_, err := report(ctx, t, f, id, wire.ActionReport{State: first, Revision: browserScope})
			var decided *approval.Decided
			switch {
			case first == wire.ActionApplying && (!errors.As(err, &decided) || decided.State != wire.ProposalFailed):
				t.Fatalf("a late claim answered %v, want refused as failed", err)
			case first == wire.ActionUnanswered && err != nil:
				t.Fatalf("an unanswered report past the window answered %v", err)
			}
			if f.Store.State(id) != wire.ProposalFailed {
				t.Fatalf("the unclaimed call is %s, want failed", f.Store.State(id))
			}
			r := f.Turns.Resumed()
			if len(r) != 1 || r[0].Failure == nil || r[0].Failure.Refusal.Code != approval.CodeUnanswered {
				t.Fatalf("the unclaimed call resumed %+v, want the turn told no browser answered", r)
			}
			if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionUnanswered}); !errors.Is(err, approval.ErrActionClaimed) {
				t.Errorf("a second tab's unanswered report answered %v, want claimed", err)
			}
			if len(f.Turns.Resumed()) != 1 {
				t.Error("the turn was resumed twice")
			}
		})
	}
}

// A STOP TAKES BACK A BROWSER CALL NO TAB HAS CLAIMED, so the tab that would
// have run it finds it decided. Mutation: decline only proposed proposals and
// the call stays claimable after the person stopped.
func TestAStopTakesBackAnUnclaimedBrowserCall(t *testing.T) {
	t.Parallel()
	f := approvaltest.NewFleet()
	ada := approvaltest.Person(approvaltest.Noon.Add(time.Hour))
	ctx := approvaltest.As(t.Context(), ada)
	id := browserCall(t, f, ada)
	p, err := f.Store.Proposal(ctx, ada.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Node(t).DeclineTurn(ctx, approval.Stop{Owner: ada.ID, Conversation: p.Conversation,
		Turn: p.Turn, By: iam.ActorFor(ada), Key: uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
	if f.Store.State(id) != wire.ProposalDeclined {
		t.Fatalf("a stopped turn's browser call is %s, want declined", f.Store.State(id))
	}
	if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionApplying,
		Revision: browserScope}); !errors.Is(err, approval.ErrActionClaimed) {
		t.Errorf("a claim after the Stop answered %v, want it not the tab's to run", err)
	}
}
