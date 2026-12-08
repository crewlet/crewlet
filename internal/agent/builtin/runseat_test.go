package builtin_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/org"
)

// A RUN'S SEAT IS NAMED BY ITS AGENT ID, through the running org, for every
// reader ([builtin.RunSeat.Owner]): the handle beside the id is a label, so one
// naming another seat moves no authority onto it. Under an id the org does not
// hold it is named by its label, else its id: a seat retired since, which
// nobody leads, or one launched before the company was renamed, which kept
// every handle, so its label names the same seat. A seat with no id, an
// unverified one among them, is named by nothing: no authority is decided on it.
//
// Mutation: name a seat by its label before its id, name a retired seat by its
// id while it has a label, name a seat with no id, or read a nil org, and its
// row fails.
func TestARunsSeatIsNamedByItsAgentIDThroughTheRunningOrg(t *testing.T) {
	t.Parallel()
	company, cto := organization(t), ctoSeat(t).String()
	retired, ok := org.DeriveAgentID(company.Name, "agent-gone")
	if !ok || company.AgentSeatByID(retired) != nil {
		t.Fatalf("the fixture holds a seat agent-gone, or derives it no id")
	}
	renamed, ok := org.DeriveAgentID("Old "+company.Name, "agent-cto")
	if !ok || company.AgentSeatByID(renamed) != nil {
		t.Fatalf("the fixture holds the CTO under the old company name's id, or derives it none")
	}
	for name, tc := range map[string]struct {
		seat    builtin.RunSeat
		company *org.Organization
		owner   string
		named   bool
	}{
		"a seat the org holds": {builtin.RunSeat{Agent: cto, Handle: "agent-cto"}, company,
			"agent-cto", true},
		"a seat the org holds, labelled as another": {builtin.RunSeat{Agent: cto,
			Handle: "agent-ceo"}, company, "agent-cto", true},
		"a seat the org no longer holds": {builtin.RunSeat{Agent: retired.String(),
			Handle: "agent-gone"}, company, "agent-gone", true},
		"a seat the org no longer holds, unlabelled": {builtin.RunSeat{Agent: retired.String()},
			company, retired.String(), true},
		"a seat launched before the company was renamed": {builtin.RunSeat{Agent: renamed.String(),
			Handle: "agent-cto"}, company, "agent-cto", true},
		"no org to name it in": {builtin.RunSeat{Agent: cto, Handle: "agent-cto"}, nil,
			"agent-cto", true},
		"no agent id": {builtin.RunSeat{Handle: "agent-cto"}, company, "", false},
		"an agent id that is no UUID": {builtin.RunSeat{Agent: "agent-cto", Handle: "agent-cto"},
			company, "", false},
		"the nil UUID": {builtin.RunSeat{Agent: uuid.Nil.String(), Handle: "agent-cto"}, company,
			"", false},
		"an anchor that does not verify": {builtin.RunSeat{Unverified: steer.ErrSeatUnverified},
			company, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owner, named := tc.seat.Owner(tc.company)
			if owner != tc.owner || named != tc.named {
				t.Errorf("%+v is named %q, %v; want %q, %v", tc.seat, owner, named, tc.owner, tc.named)
			}
		})
	}
}
