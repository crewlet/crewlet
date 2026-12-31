package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
)

// sessionsOffCompany is [nativeCleanupCompany] with its executor sessions
// switched off.
const sessionsOffCompany = nativeCleanupCompany + `turn_engine:
  conversation_session:
    enabled: false
`

// THE SESSION TOOLS ARE OMITTED WHERE NO SESSION IS KEPT, through the running
// wiring: an epoch that keeps sessions, on a node with the estate router and
// an object store, offers every seat both tools; one whose company switched
// sessions off offers neither (older sessions included), nor does a node with
// no router or no store. The tools ask the switch of the revision the node
// runs at each call, so a launch that pinned the epoch is refused once the
// node applies one that turns it off.
//
// Mutation: register the tools whatever the switch, router or store says, or
// ask the switch of the offering epoch, and a check goes red.
func TestTheSessionToolsAreOmittedWhereNoSessionIsKept(t *testing.T) {
	t.Parallel()
	names := []string{builtin.ListSessionsTool, builtin.ReadSessionTool}
	keeping := newSandboxNode(t, parseCompany(t, nativeCleanupCompany))
	for _, name := range names {
		if _, ok := keeping.Company().Tools.Lookup(name); !ok {
			t.Errorf("an epoch keeping sessions, on a node with the router and a store, offers no %s", name)
		}
	}
	off := newSandboxNode(t, parseCompany(t, sessionsOffCompany))
	for _, name := range names {
		if _, ok := off.Company().Tools.Lookup(name); ok {
			t.Errorf("an epoch whose company keeps no session offers %s", name)
		}
	}
	for what, e := range map[string]*Engine{
		"no estate router":   {},
		"no object store":    {router: keeping.router, keys: keeping.keys},
		"none of the keys":   {router: keeping.router, objects: keeping.objects},
		"the switch flipped": {router: keeping.router, objects: keeping.objects, keys: keeping.keys},
	} {
		company := keeping.Company()
		if what == "the switch flipped" {
			company = off.Company()
		}
		if deps := e.sessionDeps(company); deps.Rows != nil || deps.Objects != nil {
			t.Errorf("a node with %s is handed the session tools' deps", what)
		}
	}
	whole := &Engine{router: keeping.router, objects: keeping.objects, keys: keeping.keys}
	whole.epoch.current.Store(keeping.Company())
	deps := whole.sessionDeps(keeping.Company())
	if deps.Rows == nil || deps.Objects == nil || deps.Keeps == nil || !deps.Keeps() {
		t.Fatal("a node with the router and a store, on an epoch keeping sessions, is handed no deps")
	}
	whole.epoch.current.Store(off.Company())
	if deps.Keeps() {
		t.Error("the tools an epoch keeping sessions offered still read once the node runs a revision " +
			"that keeps none")
	}
}
