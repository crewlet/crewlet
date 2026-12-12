package assistantapi_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval/approvaltest"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A BROWSER CLAIM ON AN UNREAD ASSISTANT LOG IS A RETRYABLE 503 NAMING THAT
// LOG, never `action_not_due` or a closed window: nothing was judged or
// recorded, and the tab sends the same claim again (ADR-0210). Mutation: map
// approval.ErrLogUnread to anything else and the answer is a fault or a
// verdict the tab acts on.
func TestABrowserClaimOnAnUnreadLogIsARetryableUnavailable(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	ada := approvaltest.Person(approvaltest.Noon.Add(time.Hour))
	p := s.fleet.Propose(t, ada, func(d *proposal.Draft) {
		d.Tool, d.Act, d.Scope = "browser_read", "", wire.ScopeBrowser
		d.Preview.SourceRevision, d.PageRevision = "", "scope-1"
		d.Preview.Request = exec.Request{Method: wire.BrowserMethod,
			Path: wire.BrowserActionPath + string(wire.BrowserRead), Body: []byte(`{"outline":true}`)}
	})
	p.State, p.DecidedAt = wire.ProposalApproved, s.fleet.Now()
	s.fleet.Store.Put(p)
	s.fleet.LogUnread(errors.New("the stream leader is being elected"))
	claim := wire.ActionReport{ProtocolVersion: wire.ProtocolVersion, State: wire.ActionApplying,
		Revision: "scope-1"}
	status, body := s.send(t, ada, http.MethodPut, "/assistant/actions/"+p.ID.String(), claim, nil)
	if status != http.StatusServiceUnavailable || body["error"] != "unavailable" {
		t.Fatalf("a claim on an unread log answered %d %v, want 503 unavailable", status, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "assistant log") {
		t.Errorf("the refusal's detail %q does not name the assistant log", detail)
	}
	if got := s.fleet.Store.State(p.ID); got != wire.ProposalApproved {
		t.Errorf("the refused claim moved the call to %s", got)
	}
}
