package config_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// limitsBase is a company with a team inside a team, one beside them, and an
// agent in each, which every case puts its limits into.
const limitsBase = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu: {model: claude-sonnet-5}
%s
units:
  - name: Engineering
    id: engineering
    roles:
      - {name: Dana Reyes, handle: dana, kind: human}
      - {name: Engineer, handle: engineer, llm: zulu%s}
    children:
      - name: Tooling
        id: tooling
%s        roles:
          - {name: Toolsmith, handle: toolsmith, llm: zulu}
  - name: Support
    id: support
%s    roles:
      - {name: Helper, handle: helper, llm: zulu}
`

// limited is the base with a top-level block, a field of the engineer's, and a
// line of Tooling's and of Support's.
func limited(t *testing.T, block, engineer, tooling, support string) *config.Company {
	t.Helper()
	line := func(text, pad string) string {
		if text == "" {
			return ""
		}
		return pad + text + "\n"
	}
	return parse(t, fmt.Sprintf(limitsBase, block, engineer, line(tooling, "        "), line(support, "    ")))
}

// refusalsIn is every problem of a document except that no build holds a team's
// limit yet, as `path: kind`.
func refusalsIn(c *config.Company) []string {
	var out []string
	for _, p := range config.Problems(c.Validate()) {
		if !strings.Contains(p.Message, "isn't held by this version") {
			out = append(out, p.Path+": "+p.Kind)
		}
	}
	return out
}

// A TEAM'S LIMIT HAS ONE PLACE, and a document that gives it two, or none a
// reader could name, is refused at the key to change.
//
// Mutation: drop any one rule of validateTeamLimits, or validateTeamCeilings.
func TestATeamsLimitHasOnePlace(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		block, tooling, support string
		want                    []string
	}{
		"nothing": {},
		"a default, an exception and a team inside": {
			block: "limits:\n  teams: {token_budget: {week: 2000000}}\n" +
				"  own_teams: {token_budget: {week: 1000000}}\n" +
				"  differ:\n    engineering: {token_budget: {week: 90000000}}\n    support: {token_budget: none}",
			tooling: "token_budget: {week: 5000000}"},
		"an amount for each person": {block: "limits: {teams: {token_budget_per_person: {day: 200000}}}"},
		"a team that differs in nothing": {
			block: "limits: {teams: {token_budget: {week: 2000000}}, differ: {support: {}}}"},
		"both amounts": {
			block: "limits: {teams: {token_budget: {week: 2000000}, token_budget_per_person: {day: 200000}}}",
			want:  []string{"limits.teams: conflict"}},
		"a key on a team at the top": {support: "token_budget: {week: 2000000}",
			want: []string{"units[1].token_budget: conflict"}},
		"a team inside another named as different": {
			block: "limits: {differ: {tooling: {token_budget: {week: 2000000}}}}",
			want:  []string{"limits.differ.tooling: conflict"}},
		"an exception with no window": {block: "limits: {differ: {support: {token_budget: {}}}}",
			want: []string{"limits.differ.support.token_budget: missing"}},
		"zero as a default": {block: "limits: {teams: {token_budget: {week: 0}}}",
			want: []string{"limits.teams.token_budget.week: out_of_range"}},
		"zero for each person": {block: "limits: {teams: {token_budget_per_person: {week: 0}}}",
			want: []string{"limits.teams.token_budget_per_person.week: out_of_range"}},
		"zero for people's own teams": {block: "limits: {own_teams: {token_budget: {week: 0}}}",
			want: []string{"limits.own_teams.token_budget.week: out_of_range"}},
		"zero for one team": {block: "limits: {differ: {support: {token_budget: {week: 0}}}}",
			want: []string{"limits.differ.support.token_budget.week: out_of_range"}},
		"zero on a team inside": {tooling: "token_budget: {day: 0}",
			want: []string{"units[0].children[0].token_budget.day: out_of_range"}},
		"less than a launch needs, for each": {
			block: "limits: {teams: {token_budget: {day: 100}}, own_teams: {token_budget: {day: 100}}, " +
				"differ: {support: {token_budget: {day: 100}}}}",
			tooling: "token_budget: {day: 100}",
			want: []string{"limits.teams.token_budget.day: conflict", "limits.own_teams.token_budget.day: conflict",
				"limits.differ.support.token_budget.day: conflict", "units[0].children[0].token_budget.day: conflict"}},
		"less than a launch needs, for each person": {
			block: "limits: {teams: {token_budget_per_person: {day: 100}}}",
			want:  []string{"limits.teams.token_budget_per_person.day: conflict"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := refusalsIn(limited(t, c.block, "", c.tooling, c.support)); !slices.Equal(got, c.want) {
				t.Errorf("faults = %q, want %q", got, c.want)
			}
		})
	}
}

// A LIMIT NOTHING HOLDS IS REFUSED, wherever it is written: a team whose limit
// was taken and stops nothing is worse than one that has none. The word that
// lifts a default holds nothing back, and is no limit.
//
// Mutation: leave one place out of teamCeilings, and its limit is stored.
func TestATeamsLimitIsRefusedWhileNothingHoldsIt(t *testing.T) {
	t.Parallel()
	c := limited(t, "limits:\n  teams: {token_budget_per_person: {week: 2000000}}\n"+
		"  own_teams: {token_budget: {week: 2000000}}\n  differ:\n"+
		"    engineering: {token_budget: {week: 90000000}}\n    support: {token_budget: none}",
		"", "token_budget: {week: 5000000}", "")
	var got []string
	for _, p := range config.Problems(c.ValidateAdmission()) {
		got = append(got, p.Path)
	}
	want := []string{"limits.teams.token_budget_per_person", "limits.own_teams.token_budget",
		"limits.differ.engineering.token_budget", "units[0].children[0].token_budget"}
	if !slices.Equal(got, want) {
		t.Errorf("refused at %q, want %q", got, want)
	}
	// A KEY IN THE WRONG PLACE IS TOLD TO MOVE, and not also to go.
	misplaced := config.Problems(limited(t, "", "", "", "token_budget: {week: 2000000}").ValidateAdmission())
	if len(misplaced) != 1 || !strings.Contains(misplaced[0].Message, "limits.differ.support.token_budget") {
		t.Errorf("a key on a team at the top is answered %v, want the place it belongs alone", misplaced)
	}
	if err := limited(t, "limits: {differ: {support: {token_budget: none}}}", "", "", "").Validate(); err != nil {
		t.Errorf("lifting a default that is not there: %v", err)
	}
}

// WHAT A TEAM THAT DIFFERS MAY WRITE is a budget or the one word, in both
// encodings, and both write back what they read: a stored document is read
// again by every node.
//
// Mutation: read an unknown word as the one that lifts the limit, or encode the
// word as an empty budget.
func TestATeamsOwnBudgetIsItsWindowsOrTheWordNone(t *testing.T) {
	t.Parallel()
	week := 7_000_000
	for name, c := range map[string]struct {
		written string
		want    *config.TeamTokenBudget
		refused string
	}{
		"the word":       {written: "none", want: &config.TeamTokenBudget{None: true}},
		"a window":       {written: "{week: 7000000}", want: &config.TeamTokenBudget{Week: &week}},
		"nothing":        {written: "", want: nil},
		"another word":   {written: "unlimited", refused: "write `token_budget: none`"},
		"a number":       {written: "7000000", refused: "ceiling per calendar window"},
		"another window": {written: "{year: 7000000}", refused: "year"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := config.ParseCompanyDocument([]byte("name: Acme\nlimits:\n  differ:\n    support:\n      token_budget: " +
				c.written + "\n"))
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("read %q: %v, want a refusal saying %q", c.written, err, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if read := got.Limits.Differ["support"].TokenBudget; !reflect.DeepEqual(read, c.want) {
				t.Fatalf("read %+v, want %+v", read, c.want)
			}
			stored, err := json.Marshal(got.Limits)
			if err != nil {
				t.Fatal(err)
			}
			var again config.Limits
			if err := json.Unmarshal(stored, &again); err != nil || !reflect.DeepEqual(again, got.Limits) {
				t.Errorf("stored as %s, read again as %+v (%v), want %+v", stored, again, err, got.Limits)
			}
			text, err := yaml.Marshal(got.Limits)
			if err != nil {
				t.Fatal(err)
			}
			var exported config.Limits
			if err := yaml.Unmarshal(text, &exported); err != nil || !reflect.DeepEqual(exported, got.Limits) {
				t.Errorf("exported as %s, read again as %+v (%v), want %+v", text, exported, err, got.Limits)
			}
		})
	}
	var limits config.Limits
	if err := json.Unmarshal([]byte(`{"differ":{"support":{"token_budget":"unlimited"}}}`), &limits); err == nil ||
		!strings.Contains(err.Error(), "write `token_budget: none`") {
		t.Errorf("another word in JSON: %v, want it refused with the word to write", err)
	}
}

// THE ENGINE READS WHAT THE DOCUMENT SAYS: the default, the exception in its
// place, and a team inside another with its own.
func TestADocumentsTeamLimitsReachTheOrganization(t *testing.T) {
	t.Parallel()
	o, err := limited(t, "limits:\n  teams: {token_budget_per_person: {week: 2000000}}\n  differ:\n"+
		"    support: {token_budget: none}", "", "token_budget: {day: 600000}", "").Organization()
	if err != nil {
		t.Fatal(err)
	}
	three := func(*org.Unit) int { return 3 }
	tooling := o.LimitsOn("tooling", three)
	if len(tooling) != 2 || !maps.Equal(tooling[0].Tokens, org.TokenCeilings{period.Week: 6_000_000}) ||
		!maps.Equal(tooling[1].Tokens, org.TokenCeilings{period.Day: 600_000}) {
		t.Errorf("Tooling is held to %+v, want three people's weeks above and its own day", tooling)
	}
	if support := o.LimitsOn("support", three); len(support) != 1 || len(support[0].Tokens) != 0 {
		t.Errorf("Support, whose default is lifted, is held to %+v", support)
	}
}

// AN EMPTIED LIST OF EXCEPTIONS STORES NO BLOCK: clearing the last one leaves
// the document as it was before the first.
//
// Mutation: have Limits.IsZero ask whether differ is nil.
func TestLimitsThatSayNothingAreNotStored(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(limited(t, "limits: {differ: {}}", "", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if block, has := stored["limits"]; has || len(stored) == 0 {
		t.Errorf("stored limits %s, want no such key", block)
	}
}

// A LIMIT TWO TEAMS ABOVE LEAVE IDLE is warned of once, by the outermost.
//
// Mutation: drop told from idleUnderTeams.
func TestALimitTwoTeamsLeaveIdleIsWarnedOfOnce(t *testing.T) {
	t.Parallel()
	c := limited(t, "limits: {teams: {token_budget: {week: 5000000}}}", "",
		"token_budget: {week: 4000000}\n        children:\n"+
			"          - {name: Linters, id: linters, token_budget: {week: 6000000}}", "")
	var got []string
	for _, w := range c.AdvisoryWarnings() {
		if strings.Contains(w.Path, "token_budget") {
			got = append(got, w.Path)
			if !strings.Contains(w.Message, `team "engineering"`) {
				t.Errorf("the warning names %q, want the outermost team", w.Message)
			}
		}
	}
	if want := []string{"units[0].children[0].children[0].token_budget.week"}; !slices.Equal(got, want) {
		t.Errorf("warned at %q, want %q", got, want)
	}
}

// A LIMIT THAT CAN NEVER STOP ANYTHING, and one for a team that is not there,
// is said to whoever writes it, each at its own key.
//
// Mutation: judge an agent by its own team instead of the one at the top, which
// does not count all the agent's own budget does; or judge an amount for each
// person as a team's.
func TestATeamLimitThatHoldsNobodyBackIsWarnedOf(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		block, engineer, tooling string
		want                     []string
	}{
		"limits that each hold": {
			block:   "token_budget: {week: 9000000}\nlimits: {teams: {token_budget: {week: 5000000}}}",
			tooling: "token_budget: {week: 3000000}", engineer: ", token_budget: {week: 2000000}"},
		"a team that is not there": {
			block: "limits: {differ: {old-team: {token_budget: {week: 5000000}}}}",
			want:  []string{"limits.differ.old-team"}},
		"a team above the company": {
			block: "token_budget: {week: 4000000}\nlimits: {teams: {token_budget: {week: 5000000}}}",
			want:  []string{"limits.teams.token_budget.week"}},
		"a team above the one it is in": {
			block:   "limits: {teams: {token_budget: {week: 5000000}}}",
			tooling: "token_budget: {week: 6000000}",
			want:    []string{"units[0].children[0].token_budget.week"}},
		"an agent above its team": {
			block:    "limits: {differ: {engineering: {token_budget: {week: 5000000}}}}",
			engineer: ", token_budget: {day: 6000000}",
			want:     []string{"units[0].roles[1].token_budget.day"}},
		"above what one person is worth": {
			block:   "limits: {teams: {token_budget_per_person: {week: 1000000}}}",
			tooling: "token_budget: {week: 6000000}", engineer: ", token_budget: {week: 6000000}"},
		"a day that is never reached": {
			block: "limits: {teams: {token_budget: {day: 6000000, week: 5000000}}}",
			want:  []string{"limits.teams.token_budget.day"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, w := range limited(t, c.block, c.engineer, c.tooling, "").AdvisoryWarnings() {
				if strings.Contains(w.Path, "token_budget") || strings.HasPrefix(w.Path, "limits") {
					got = append(got, w.Path)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("warned at %q, want %q", got, c.want)
			}
		})
	}
}

// A CHANGED LIMIT REACHES THE TEAM ABOVE, so its own lead cannot raise it. An
// agent's own stays with its team, and a field that limits nothing reaches no
// further than the team itself.
//
// Mutation: drop limiting, and Platform's lead raises Platform.
func TestAChangedTeamLimitReachesTheTeamAbove(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	const line = "        purpose: keep the lights on\n"
	limit := "before/engineering/limit/token_budget"
	set := edit(t, line, line+"        token_budget: {week: 5000000}\n")
	for name, c := range map[string]struct {
		before, after *config.Company
	}{
		"set":     {base, set},
		"cleared": {set, base},
		"raised":  {set, edit(t, line, line+"        token_budget: {week: 6000000}\n")},
	} {
		got := touches(only(t, config.DiffOrg(c.before, c.after)))
		if !slices.Contains(got, limit) || !slices.Contains(got, strings.Replace(limit, "before", "after", 1)) {
			t.Errorf("%s: a changed limit reached %q, want the team above on both sides", name, got)
		}
	}
	for name, after := range map[string]*config.Company{
		"a purpose": edit(t, line, "        purpose: ship\n"),
		"an agent's own": edit(t, "            handle: sre\n",
			"            handle: sre\n            token_budget: {week: 5000000}\n"),
	} {
		for _, touch := range touches(only(t, config.DiffOrg(base, after))) {
			if strings.Contains(touch, "/limit/") || strings.Contains(touch, "/engineering/") {
				t.Errorf("%s reached %q, which is the team above", name, touch)
			}
		}
	}
}

// EVERY CEILING OF A TEAM'S IS ONE THE COMPANY'S PLAN MAY WITHHOLD: added or
// changed it is taken up, kept, removed or lifted it is not, and a team that
// moves keeps its own.
//
// Mutation: match a team by its place in the document instead of its key.
func TestATeamsCeilingIsTakenUpLikeAnAgents(t *testing.T) {
	t.Parallel()
	teams := func(week int) string {
		return fmt.Sprintf("limits: {teams: {token_budget: {week: %d}}}", week)
	}
	prior := limited(t, teams(5_000_000), "", "token_budget: {week: 3000000}", "")
	for name, c := range map[string]struct {
		next *config.Company
		want string
	}{
		"kept":    {prior, ""},
		"removed": {limited(t, "", "", "", ""), ""},
		"lifted for one team": {limited(t, "limits: {teams: {token_budget: {week: 5000000}}, "+
			"differ: {support: {token_budget: none}}}", "", "token_budget: {week: 3000000}", ""), ""},
		"a changed default": {limited(t, teams(6_000_000), "", "token_budget: {week: 3000000}", ""),
			"limits.teams.token_budget"},
		"one for each person": {limited(t, "limits: {teams: {token_budget_per_person: {week: 5000000}}}", "", "", ""),
			"limits.teams.token_budget_per_person"},
		"one for people's own teams": {limited(t, "limits: {own_teams: {token_budget: {week: 5000000}}}", "", "", ""),
			"limits.own_teams.token_budget"},
		"one for a team that differs": {limited(t, "limits: {differ: {support: {token_budget: {week: 5000000}}}}",
			"", "", ""), "limits.differ.support.token_budget"},
		"a changed team inside": {limited(t, teams(5_000_000), "", "token_budget: {week: 4000000}", ""),
			"units[0].children[0].token_budget"},
	} {
		path, taken := config.SubCeilingTakenUp(c.next, prior)
		if taken != (c.want != "") || path.String() != c.want {
			t.Errorf("%s: taken up at %q (%t), want %q", name, path, taken, c.want)
		}
	}
	differs := limited(t, "limits: {differ: {engineering: {token_budget: {week: 5000000}}}}", "", "", "")
	if path, taken := config.SubCeilingTakenUp(differs, differs); taken {
		t.Errorf("a team that differs as it did took up %q", path)
	}
	moved := parse(t, strings.Replace(fmt.Sprintf(limitsBase, teams(5_000_000), "",
		"        token_budget: {week: 3000000}\n", ""), "  - name: Engineering\n",
		"  - {name: Ahead, id: ahead}\n  - name: Engineering\n", 1))
	if path, taken := config.SubCeilingTakenUp(moved, prior); taken {
		t.Errorf("a team added ahead of the others took up %q", path)
	}
}
