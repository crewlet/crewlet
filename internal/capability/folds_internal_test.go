package capability

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// numbered is a name for each number from from to to, which sort as they count.
func numbered(from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf("n-%02d", i))
	}
	return out
}

// toldLines is what a seat is told between two snapshots.
func toldLines(was, is Snapshot) []string {
	var out []string
	for _, c := range Diff(was, is) {
		out = append(out, c.Line)
	}
	return out
}

// foldedLists is every list of a snapshot that folds and is compared, each built of the
// names it holds, with what a seat is told of one that came, one that went and the rest.
var foldedLists = map[string]struct {
	most             int
	of               func(names []string) Snapshot
	came, went, rest string
}{
	"scope": {MaxScope, func(names []string) Snapshot {
		return Snapshot{Integrations: []Integration{{Kind: "hub", Lane: "hub", On: true, Tool: "live", Scope: names}}}
	}, "hub: your Crewlet grant now lets you work in %s.", "hub: your Crewlet grant no longer lets you work in %s.",
		"hub: your Crewlet grant's scope changed, and some of that might be missing here; you now hold %d."},
	"tool servers": {MaxServers, func(names []string) Snapshot {
		var s Snapshot
		for _, name := range names {
			s.MCP = append(s.MCP, ToolServer{Server: name})
		}
		return s
	}, "New tool server: %s.", "Tool server removed: %s.",
		"Tool servers: they changed, and some of that might be missing here."},
	"policies": {MaxPolicies, func(names []string) Snapshot {
		var s Snapshot
		for _, name := range names {
			s.Policies = append(s.Policies, Policy{Digest: name, Text: name})
		}
		return s
	}, `Policy added: "%s"`, `Policy removed: "%s"`,
		"Policy: the company's policies changed, and some of that might be missing here; your system prompt holds them all."},
	"setup steps": {MaxSetup, func(names []string) Snapshot {
		var s Snapshot
		for _, name := range names {
			s.Setup = append(s.Setup, SetupStep{From: SetupFromSeat, Name: name})
		}
		return s
	}, "Box setup added: %s.", "Box setup removed: %s.",
		"Box setup: its steps changed, and some of that might be missing here."},
	"a server's tools": {MaxTools, func(names []string) Snapshot {
		return Snapshot{MCP: []ToolServer{{Server: "desk", Allow: names}}}
	}, "desk: 1 tool now runs without an approval (%s).", "desk: 1 tool is no longer offered to you (%s).",
		"desk: some of its tools changed level, and some of that might be missing here."},
}

// ONE MORE AT THE FRONT OF A FOLDED LIST PUSHES ONE BEHIND THE FOLD, which the seat still
// has, so it is not told as gone, nor as new once it is back. What did change past the
// fold is told too, whatever is told by name beside it.
//
// Mutation, for each list: compare what is shown and nothing else, and one that is held is
// told as gone; tell the rest only where nothing is told by name, and it is lost.
func TestWhatOnlyMovesPastAFoldIsNotToldAsGone(t *testing.T) {
	t.Parallel()
	for list, tc := range foldedLists {
		all := numbered(1, tc.most+4)
		first, last := numbered(0, 0)[0], numbered(tc.most, tc.most)[0]
		swapped := append(slices.Clone(all[:len(all)-1]), "n-99")
		came := func(name string) string { return fmt.Sprintf(tc.came, name) }
		went := func(name string) string { return fmt.Sprintf(tc.went, name) }
		rest := func(n int) string {
			if strings.Contains(tc.rest, "%d") {
				return fmt.Sprintf(tc.rest, n)
			}
			return tc.rest
		}
		for name, moved := range map[string]struct {
			was, is []string
			want    []string
		}{
			"the same":                        {all, all, nil},
			"one more at the front":           {all, append([]string{first}, all...), []string{came(first), rest(len(all) + 1)}},
			"one less at the front":           {append([]string{first}, all...), all, []string{went(first), rest(len(all))}},
			"another at the end":              {all, swapped, []string{rest(len(all))}},
			"one at the front and the end":    {all, append([]string{first}, swapped...), []string{came(first), rest(len(all) + 1)}},
			"more than are shown":             {all[:tc.most-1], all, []string{came(last), rest(len(all))}},
			"no more than are shown any more": {all, all[:tc.most-1], []string{went(last), rest(tc.most - 1)}},
		} {
			was, is := bound(tc.of(moved.was)), bound(tc.of(moved.is))
			if got := toldLines(was, is); !slices.Equal(got, moved.want) {
				t.Errorf("%s, %s, is told as\n%s\nwant\n%s", list, name, strings.Join(got, "\n"), strings.Join(moved.want, "\n"))
			}
			if changed := was.Digest() != is.Digest(); changed != (moved.want != nil) {
				t.Errorf("%s, %s: the digest moved: %v", list, name, changed)
			}
		}
	}
}

// A TOOL'S NEW LEVEL IS TOLD WHEREVER THE LISTS SETTLE IT, whichever of a server's lists
// folds: a list within its cap is whole, and a tool shown at one level is at no other.
//
// Mutation: take a server with a folded list as unknown throughout, and an approval that a
// tool now needs is not told by name; take what is folded as absent, and one is made up.
func TestAToolsLevelIsToldWhereTheListsSettleIt(t *testing.T) {
	t.Parallel()
	const rest = "desk: some of its tools changed level, and some of that might be missing here."
	all := numbered(1, MaxTools+4)
	hidden := all[len(all)-1]
	for name, tc := range map[string]struct {
		was, is ToolServer
		want    []string
	}{
		"a short list beside a folded one": {ToolServer{Allow: all, Approve: []string{"b"}},
			ToolServer{Allow: all, Approve: []string{"b", "z"}},
			[]string{"desk: 1 tool now needs a person's approval before each call (z).", rest}},
		"a shown one is blocked": {ToolServer{Allow: all}, ToolServer{Allow: all[1:], Blocked: all[:1]},
			[]string{"desk: 1 tool is no longer offered to you (n-01).", rest}},
		"one behind the fold needs an approval": {ToolServer{Allow: all},
			ToolServer{Allow: all[:len(all)-1], Approve: []string{hidden}},
			[]string{"desk: 1 tool now needs a person's approval before each call (n-20).", rest}},
		"one slides into view": {ToolServer{Approve: all}, ToolServer{Approve: all[1:]},
			[]string{"desk: 1 tool is no longer offered to you (n-01).", rest}},
		"one of two folded lists for the other": {ToolServer{Allow: all, Approve: numbered(41, 60)},
			ToolServer{Allow: all[:len(all)-1], Approve: append([]string{hidden}, numbered(41, 60)...)},
			[]string{"desk: 1 tool now needs a person's approval before each call (n-20).", rest}},
		"one named twice, then once": {ToolServer{Allow: []string{"b"}, Approve: []string{"b"}},
			ToolServer{Allow: []string{"b"}}, []string{"desk: 1 tool now runs without an approval (b)."}},
	} {
		tc.was.Server, tc.is.Server = "desk", "desk"
		was, is := bound(Snapshot{MCP: []ToolServer{tc.was}}), bound(Snapshot{MCP: []ToolServer{tc.is}})
		if got := toldLines(was, is); !slices.Equal(got, tc.want) {
			t.Errorf("%s is told as\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

// A SETUP STEP THAT CHANGED IS THAT STEP STILL, at the last place shown too, where what
// stands behind the fold is told apart by its name.
//
// Mutation: compare a step by all it holds, and it is told as added or removed.
func TestAChangedStepAtTheFoldIsTheSameStep(t *testing.T) {
	t.Parallel()
	const rest = "Box setup: its steps changed, and some of that might be missing here."
	steps := func(changed int, brief string) Snapshot {
		var s Snapshot
		for i, name := range numbered(1, MaxSetup+4) {
			step := SetupStep{From: SetupFromCompany, Name: name, Brief: "sha256:5"}
			if i+1 == changed {
				step.Brief = brief
			}
			s.Setup = append(s.Setup, step)
		}
		return bound(s)
	}
	for at, want := range map[int][]string{
		MaxSetup:     {"Box setup changed: n-32.", rest},
		MaxSetup + 1: {rest},
	} {
		for _, brief := range []string{"sha256:1", "sha256:9"} {
			if got := toldLines(steps(at, "sha256:5"), steps(at, brief)); !slices.Equal(got, want) {
				t.Errorf("step %d of %d, changed to %s, is told as %q, want %q", at, MaxSetup+4, brief, got, want)
			}
		}
	}
}

// AN INTEGRATION JUST GRANTED SAYS HOW MUCH OF ITS SCOPE IT LEAVES OUT, as "Your access"
// does, so its first entries are not read as all of them.
//
// Mutation: name the shown entries alone.
func TestAGrantedIntegrationCountsItsFoldedScope(t *testing.T) {
	t.Parallel()
	hub := func(on bool) Snapshot {
		return Snapshot{Integrations: []Integration{{Kind: "hub", Lane: "hub", On: on, Tool: "live",
			Scope: numbered(1, MaxScope+4)}}}
	}
	for level, want := range map[int]string{
		0: "n-15, n-16, and 4 more.",
		1: "in n-01, n-02, n-03, n-04, and 16 more.",
		2: "hub: you now have your own account in 20 scope entries.",
	} {
		got := toldLines(bound(hub(false)).at(level), bound(hub(true)).at(level))
		if len(got) != 1 || !strings.HasSuffix(got[0], want) {
			t.Errorf("at level %d it is told as %q, want one line that ends %q", level, got, want)
		}
	}
}
