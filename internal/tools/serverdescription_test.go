package tools_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/tools"
)

// A SERVER'S DESCRIPTION IS STAMPED ON ITS OWN SERVER'S TOOLS ALONE: a seat's
// bridge hands it to the harness as that server's instructions, so a tool of a
// server nobody described, or a builtin, carries none.
//
// Mutation: stamp every MCP tool with any description, and github's tool
// carries the handbook's.
func TestAServerDescriptionIsStampedOnItsServersToolsAlone(t *testing.T) {
	t.Parallel()
	r := tools.NewRegistry()
	r.DescribeServers(map[string]string{"handbook": "Searches the engineering handbook"})
	mustRegister(t, r, tool("hb_search"), tools.Origin("handbook"))
	mustRegister(t, r, tool("gh_a"), tools.Origin("github"))
	mustRegister(t, r, tool("lookup"), tools.OriginBuiltin)

	for name, want := range map[string]string{
		"hb_search": "Searches the engineering handbook", "gh_a": "", "lookup": "",
	} {
		if entry, _ := r.Lookup(name); entry.ServerDescription != want {
			t.Errorf("%s carries the server description %q, want %q", name, entry.ServerDescription, want)
		}
	}
}

// THE DESCRIPTION GOES WHEREVER THE TOOL GOES: stamped on a tool filed before
// the registry was described and on one filed after, carried into a clone (a
// seat's registry is its epoch's, cloned) and through every cut of a snapshot
// (a worker's grant is rebuilt entry by entry). A table kept beside the
// entries is one each of those would have to remember to carry.
func TestAServerDescriptionGoesWhereverItsToolGoes(t *testing.T) {
	t.Parallel()
	r := tools.NewRegistry()
	mustRegister(t, r, tool("hb_before"), tools.Origin("handbook"))
	r.DescribeServers(map[string]string{"handbook": "Searches the handbook"})
	mustRegister(t, r, tool("hb_after"), tools.Origin("handbook"))

	seat := r.Clone()
	mustRegister(t, seat, tool("hb_seat"), tools.Origin("handbook"))
	for _, name := range []string{"hb_before", "hb_after", "hb_seat"} {
		entry, ok := seat.Lookup(name)
		if !ok || entry.ServerDescription != "Searches the handbook" {
			t.Errorf("%s carries %q, want its server's description", name, entry.ServerDescription)
		}
	}

	cut := seat.Snapshot().Without("hb_before")
	rebuilt := tools.Snapshot{}
	for _, entry := range cut.Entries() {
		var err error
		if rebuilt, err = rebuilt.With(entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"hb_after", "hb_seat"} {
		if entry, _ := rebuilt.Lookup(name); entry.ServerDescription != "Searches the handbook" {
			t.Errorf("a rebuilt snapshot's %s carries %q, want its server's description", name,
				entry.ServerDescription)
		}
	}

	// DESCRIBED AGAIN, as each apply's new registry is: what a revision
	// no longer says is said by nobody.
	r.DescribeServers(nil)
	if entry, _ := r.Lookup("hb_before"); entry.ServerDescription != "" {
		t.Errorf("a description the revision dropped is still carried: %q", entry.ServerDescription)
	}
}
