package github_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/github"
)

// NOTHING A SEAT MAY HOLD IS DENIED. The two lists are written separately and
// would drift silently: the denied list is what an installation is checked
// against, so an offered permission on it would be reported as excess on every
// pass while being exactly what the engine requested.
func TestNothingASeatMayHoldIsDenied(t *testing.T) {
	t.Parallel()
	for _, perm := range github.SeatPermissions {
		if slices.Contains(github.Denied, perm.Key) {
			t.Errorf("%s is offered to a seat and denied to every app", perm.Key)
		}
	}
}

// AN INSTALLATION IS NOT THE MANIFEST. A person can widen one after the fact,
// and a manifest can be edited before it is submitted, so what the app HOLDS
// is read back and compared rather than assumed.
func TestExcessAndShortfallReadTheInstallationRatherThanTheManifest(t *testing.T) {
	t.Parallel()
	held := map[string]string{
		"metadata":       "read",
		"contents":       "read",
		"issues":         "read",
		"administration": "write",
		"secrets":        "read",
	}
	excess := github.Excess(held)
	if !slices.Equal(excess, []string{"administration", "secrets"}) {
		t.Errorf("Excess = %v, want administration and secrets", excess)
	}
	// A review seat on that installation cannot write what it was set up
	// to write, and GitHub would only say so by refusing its every token.
	short := reviews().Short(held)
	if !slices.Contains(short, "pull_requests") || !slices.Contains(short, "issues") {
		t.Errorf("Short = %v, want the writes review needs", short)
	}
	if slices.Contains(short, "contents") {
		t.Error("review wants contents=read and the installation has it")
	}
	if got := reads().Short(map[string]string{
		"metadata": "read", "contents": "read", "issues": "read",
		"pull_requests": "read", "checks": "read", "actions": "read", "deployments": "read",
	}); len(got) != 0 {
		t.Errorf("a fully granted read-only installation reports a shortfall: %v", got)
	}
}

// A SEAT AT WORKFLOWS WHOSE INSTALLATION LACKS IT IS SHORT OF IT, which is
// how an app registered before the raise is told apart from one that is
// complete.
func TestAWorkflowsGrantTheInstallationDoesNotHoldIsShort(t *testing.T) {
	t.Parallel()
	held := writes().Token()
	want := writesWorkflows()
	if got := want.Short(held); !slices.Equal(got, []string{github.PermissionWorkflows}) {
		t.Errorf("Short = %v, want workflows alone", got)
	}
	held[github.PermissionWorkflows] = "write"
	if got := want.Short(held); len(got) != 0 {
		t.Errorf("an installation holding workflows reports a shortfall: %v", got)
	}
	// A READ GRANT IS NOT THE WRITE the seat asks for.
	held[github.PermissionWorkflows] = "read"
	if got := want.Short(held); !slices.Equal(got, []string{github.PermissionWorkflows}) {
		t.Errorf("Short over workflows=read = %v, want workflows", got)
	}
}
