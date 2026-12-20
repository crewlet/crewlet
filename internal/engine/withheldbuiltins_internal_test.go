package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
)

// withheldCompany is a company of two agent seats: one whose role carries the
// health grant and the code tier every code write needs, and one whose role
// carries neither.
const withheldCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: SRE
    handle: sre
    llm: zulu
    health_tools: true
    code: {access: full_access}
  - name: Dev
    handle: dev
    llm: zulu
`

// AN AGENT IS COUNTED, AND ITS PROMPT NAMES, THE BUILTINS ITS TURN IS SHOWN.
// WithheldBuiltins, asked as the API asks it (a chart and a snapshot, not the
// epoch), leaves out exactly what the seat's executor is not handed, and so
// does what "Your access" names a tool from (offeredBuiltins), so a turn's
// surfaces, its prompt and Settings › MCP & tools' per-agent count cannot
// part. One seat carries the health grant and full_access and the other
// neither, so they are withheld different builtins.
//
// Mutation: move the code-tier layer into withheldFrom alone, or offer every
// builtin in offeredBuiltins, and dev is red; a layer added to
// WithheldBuiltins alone is red the other way.
func TestAnAgentIsCountedTheBuiltinsItsTurnIsShown(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, withheldCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	e := &Engine{}
	e.epoch.current.Store(c)
	requesters, chart := turnRequesters{engine: e}, orgchart.Of(c.Org)
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{
		Authorize:  builtin.Decide(chart, fleettime.New(nil, nil)),
		Requesters: requesters,
		Health: builtin.HealthDeps{Clock: fleettime.New(nil, nil), Leases: coordmem.New(), Self: "node-a", Requesters: requesters, Chart: chart,
			Status: idleGitletNodes{}, Code: builtin.CodeDeps{Clock: fleettime.New(nil, nil), Code: unreadCode{}, Requesters: requesters, Chart: chart}},
		Code: builtin.CodeDeps{Clock: fleettime.New(nil, nil), Code: unreadCode{}, Writer: unwrittenCode{}, Holder: unwrittenCode{},
			Requesters: requesters, Chart: chart},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	snapshot := reg.Snapshot()
	withheld := func(handle string) []string {
		return WithheldBuiltins(t.Context(), c.Org, c.Org.AgentSeatByHandle(handle), snapshot, fleettime.New(nil, nil))
	}
	if dev := withheld("dev"); !slices.Contains(dev, builtin.FleetHealthTool) ||
		!slices.Contains(dev, builtin.CodeCommitFilesTool) {
		t.Fatalf("the premise: dev is withheld %v, want fleet_health and code_commit_files among them", dev)
	}
	if sre := withheld("sre"); slices.Contains(sre, builtin.FleetHealthTool) ||
		slices.Contains(sre, builtin.CodeCommitFilesTool) {
		t.Fatalf("the premise: sre is withheld %v, want neither fleet_health nor code_commit_files", sre)
	}

	c.Tools = reg
	for _, handle := range []string{"sre", "dev"} {
		shown, held := shownTools(t, c, handle, reg), withheld(handle)
		named := c.offeredBuiltins(t.Context(), handle, fleettime.New(nil, nil))
		for _, entry := range snapshot.Entries() {
			name := entry.Name()
			if entry.Origin != tools.OriginBuiltin {
				continue
			}
			if offered := !slices.Contains(held, name); offered != slices.Contains(shown, name) {
				t.Errorf("%s: %s is counted offered %t, and its executor is shown it %t", handle, name, offered,
					slices.Contains(shown, name))
			}
			if slices.Contains(named, name) != slices.Contains(shown, name) {
				t.Errorf("%s: its prompt names a tool from %s %t, and its executor is shown it %t", handle, name,
					slices.Contains(named, name), slices.Contains(shown, name))
			}
		}
	}
}
