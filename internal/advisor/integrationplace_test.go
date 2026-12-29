package advisor_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
)

// A STEP WITH NO ADDRESS SAYS WHERE IT IS TAKEN: the Advisor draws no press for one, and a
// remedy is worded for the integration's own page. One with an address has its press.
func TestAStepWithNoAddressSaysWhereItIsTaken(t *testing.T) {
	t.Parallel()
	const page = " Its page is under Settings, Integrations, "
	for _, c := range []struct {
		kind              integration.Kind
		remedy, url, want string
	}{
		{"desk", "Create a new one and paste it here", "", "Create a new one and paste it here." + page + "desk."},
		{"desk", "Correct it.", "", "Correct it." + page + "desk."},
		{integration.KindSSH, "Correct it", "", "Correct it." + page + "SSH."},
		{"desk", "Approve it", "https://desk.example.com/admin", "Approve it"},
		{"desk", "", "", "Open desk's settings and follow its steps."},
	} {
		f := advisor.FromIntegrations(nil, []integration.State{reconciled(c.kind,
			integration.Finding{Kind: integration.FindingApprovalRequired, Remedy: c.remedy, ActionURL: c.url})})[0]
		if f.Fix.Sentence != c.want || f.Fix.URL != c.url {
			t.Errorf("%s with %q at %q says %q, want %q", c.kind, c.remedy, c.url, f.Fix.Sentence, c.want)
		}
	}
}
