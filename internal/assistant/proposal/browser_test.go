package proposal_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A BROWSER CALL IS RECORDED ONLY AS A CALL OF THE BRIDGE, IN THE TURN'S
// SCOPE (ADR-0185): its request names one of the bridge calls under the
// browser path, its revision is the scope the tab hands the bridge, and no
// server write or page action can be dressed as one. Mutation: accept any
// path under the browser prefix, or a call with no scope, and this fails.
func TestABrowserCallIsRecordedOnlyAsABridgeCallInItsScope(t *testing.T) {
	t.Parallel()
	browser := func(path, scope string) proposal.Draft {
		d := draft()
		d.Tool, d.Act, d.Scope, d.PageRevision = "browser_read", "", wire.ScopeBrowser, scope
		d.Preview.Request = exec.Request{Method: proposal.BrowserMethod, Path: path, Body: []byte(`{}`)}
		return d
	}
	n, err := proposal.New(browser(proposal.BrowserActionPath+string(wire.BrowserRead), "scope-1"))
	if err != nil {
		t.Fatal(err)
	}
	if n.SourceRevision != "scope-1" || n.Scope != wire.ScopeBrowser {
		t.Errorf("the call was recorded %s in %q, want a browser call in its scope", n.Scope, n.SourceRevision)
	}
	action := proposal.BrowserAction(n.Proposal, n.Path, n.SourceRevision, n.Body)
	if action.Name != string(wire.BrowserRead) || action.SourceRevision != "scope-1" ||
		action.Confirm != wire.ConfirmRead {
		t.Errorf("the tab is handed %+v, want browser.read in scope-1", action)
	}
	for name, d := range map[string]proposal.Draft{
		"a call the bridge lacks": browser(proposal.BrowserActionPath+"browser.navigate", "scope-1"),
		"a call in no scope":      browser(proposal.BrowserActionPath+string(wire.BrowserRead), ""),
		"a page action's request": browser(proposal.PageActionPath+"work.filters", "scope-1"),
	} {
		if _, err := proposal.New(d); !errors.Is(err, proposal.ErrInvalid) {
			t.Errorf("%s was recorded as a browser call: %v", name, err)
		}
	}
	server := draft()
	server.Preview.Request = exec.Request{Method: proposal.BrowserMethod,
		Path: proposal.BrowserActionPath + string(wire.BrowserRead)}
	if _, err := proposal.New(server); !errors.Is(err, proposal.ErrInvalid) {
		t.Errorf("a server write dressed as a browser call was recorded: %v", err)
	}
}
