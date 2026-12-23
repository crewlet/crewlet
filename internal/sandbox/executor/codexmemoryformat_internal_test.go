package executor

import (
	"strings"
	"testing"
)

// THE FORMAT IS WHAT CODEX SETTLES OF EVERY LAYER, a repository's, the machine's
// and the organization's among them, the last where the guard's own home does not
// see it, ranked under the person's; and a layer nobody could read, or a value
// this build does not know, is no answer, so the first format is not used, whatever
// directory stands in the home.
//
// Mutations, each red: read the home's layer alone; rank the organization over the
// home; or take an answer nobody could read for a home that chose nothing.
func TestTheMemorysFormatIsSettledOfEveryLayer(t *testing.T) {
	t.Parallel()
	answer := func(settled, layers string) codexConfigRead {
		return codexConfigAnswer(`{"id":2,"result":{"config":{"memories":` + settled + `},"layers":[` + layers + `]}}`)
	}
	const user, project = `{"name":{"type":"user"},"config":{}}`,
		`{"name":{"type":"project"},"config":{"memories":{"version":"v1"}}}`
	organization := func(memories string) codexConfigRead {
		return answer("null", `{"name":{"type":"enterpriseManaged"},"config":{"memories":`+memories+`}},`+user)
	}
	for name, tc := range map[string]struct {
		read         codexConfigRead
		fresh, holds bool
		untold       string
	}{
		"nobody says":      {read: answer("null", user), holds: true},
		"a repository's":   {read: answer(`{"version":"v1"}`, project+","+user), fresh: true, holds: true},
		"another setting":  {read: answer(`{"max_unused_days":3}`, user), holds: true},
		"the organization": {read: answer("null", user).withOrganization(organization(`{"version":"v1"}`)), fresh: true, holds: true},
		"the organization's opt-out beside the home's": {read: answer(`{"max_unused_days":3}`,
			`{"name":{"type":"user"},"config":{"memories":{"max_unused_days":3}}}`).
			withOrganization(organization(`{"dual_write":false}`)), fresh: true, holds: true},
		"the home's over the organization's": {read: answer(`{"version":"v2"}`,
			`{"name":{"type":"user"},"config":{"memories":{"version":"v2"}}}`).
			withOrganization(organization(`{"version":"v1"}`))},
		"no answer":         {read: codexConfigRead{}, untold: "every layer"},
		"an unknown value":  {read: answer(`{"version":"v9"}`, user), untold: "does not know"},
		"a value of a kind": {read: answer(`{"dual_write":"no"}`, user), untold: "does not know"},
	} {
		choice := tc.read.memoryChoice()
		for holds, want := range map[bool]bool{false: tc.fresh, true: tc.holds} {
			got := choice.first(holds)
			if got.Used != want || (got.Untold == "") != (tc.untold == "") || !strings.Contains(got.Untold, tc.untold) {
				t.Errorf("%s, the directory standing %v: %+v, want used %v, untold %q", name, holds, got, want, tc.untold)
			}
		}
	}
}
