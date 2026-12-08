package assistant

import (
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A RUN'S ROWS SAY WHAT EACH CALL DID, in the person's words: the control the
// newest page names for the ref it cites, the files it downloaded, or why it
// failed. Mutation: name a control by its ref, or drop the downloaded file's
// name, and a case fails.
func TestABrowserRunsRowsSayWhatEachCallDid(t *testing.T) {
	t.Parallel()
	names := outlineNames("- heading \"Team Keys\"\n  - button \"Generate API Key\" [ref=4]\n" +
		"  - textbox \"Name\" value=\"\" [ref=7]\n  - link [ref=9]")
	if names["4"] != "Generate API Key" || names["7"] != "Name" || names["9"] != "link" {
		t.Fatalf("the outline's names are %v", names)
	}
	for _, tc := range []struct {
		tool       string
		args       map[string]any
		doing, did string
	}{
		{catalog.BrowserReadTool, nil, "Reading the page", "Read the page"},
		{catalog.BrowserActTool, map[string]any{"action": "click", "ref": 4},
			"Clicking “Generate API Key”", "Clicked “Generate API Key”"},
		{catalog.BrowserActTool, map[string]any{"action": "type", "ref": 7, "text": "crewlet-sre"},
			"Typing into “Name”", "Typed into “Name”"},
		{catalog.BrowserActTool, map[string]any{"action": "click", "ref": 99},
			"Clicking a control", "Clicked a control"},
		{catalog.BrowserActTool, map[string]any{"action": "press", "key": "Enter"},
			"Pressing Enter", "Pressed Enter"},
	} {
		doing, did := browserWords(tc.tool, catalog.Args(tc.args), names)
		if doing != tc.doing || did != tc.did {
			t.Errorf("%s %v says %q then %q, want %q then %q", tc.tool, tc.args, doing, did,
				tc.doing, tc.did)
		}
	}
	applied := approval.Resumption{State: wire.ProposalApplied,
		Browser: &wire.BrowserReport{Ready: []string{"AuthKey_ABC123XYZ9.p8"}}}
	if got := browserSaid("Clicked “Download”", applied); got != "Downloaded AuthKey_ABC123XYZ9.p8" {
		t.Errorf("a call that downloaded a file says %q", got)
	}
	plain := approval.Resumption{State: wire.ProposalApplied, Browser: &wire.BrowserReport{}}
	if got := browserSaid("Clicked “Generate API Key”", plain); got != "Clicked “Generate API Key”" {
		t.Errorf("a call that did its step says %q", got)
	}
	refused := approval.Resumption{State: wire.ProposalFailed,
		Browser: &wire.BrowserReport{Code: wire.BrowserDenied}}
	if got := browserSaid("Clicked “Generate API Key”", refused); got != "Failed: you said no in the browser" {
		t.Errorf("a call the person refused says %q", got)
	}
}
