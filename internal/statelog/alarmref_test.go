package statelog_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE REFERENCE IS THE ALARM TABLE: each kind has one row, every column of it
// filled, and no other row stands beside them. An operator paged for an alarm
// looks it up there, and a row that names one and explains nothing is worse than
// none, because it looks like documentation.
//
// Mutation: skip a rule, or drop a kind's meaning, and this goes red.
func TestTheAlarmReferenceIsGenerated(t *testing.T) {
	t.Parallel()
	rows := map[string]int{}
	for line := range strings.SplitSeq(statelog.AlarmReference(), "\n") {
		name, row := strings.CutPrefix(line, "| `")
		if !row {
			continue
		}
		name, _, _ = strings.Cut(name, "`")
		rows[name]++
		cells := strings.Split(strings.Trim(line, "|"), " | ")
		if len(cells) != 4 {
			t.Errorf("%s's row has %d columns, want 4: %s", name, len(cells), line)
		}
		for _, cell := range cells {
			if strings.TrimSpace(cell) == "" {
				t.Errorf("%s's row has an empty column: %s", name, line)
			}
		}
	}
	kinds := statelog.Kinds()
	for _, kind := range kinds {
		if rows[string(kind)] != 1 {
			t.Errorf("%s has %d rows in the reference, want 1", kind, rows[string(kind)])
		}
	}
	if len(rows) != len(kinds) {
		t.Errorf("the reference has rows for %d alarms and the table holds %d", len(rows), len(kinds))
	}
}

// THE GROUPS ARE THE TABLE'S OWN: every kind about a log, a model, an MCP server, another
// node or a node without `data`, every one that halts work, every one that leaves nothing to
// find out, and every one the errors beside it are put down to is named below the table,
// in the sentence that says what it is about.
//
// Mutation: drop a group's note from the reference, and this goes red.
func TestTheAlarmReferenceNamesEveryGroupsKinds(t *testing.T) {
	t.Parallel()
	_, below, _ := strings.Cut(statelog.AlarmReference(), "\n### ")
	paragraphs := strings.Split(below, "\n\n")
	halting := slices.DeleteFunc(statelog.Kinds(), func(k statelog.Kind) bool { return !statelog.Halts(k) })
	known := slices.DeleteFunc(statelog.Kinds(), func(k statelog.Kind) bool { return !statelog.Known(k) })
	for group, kinds := range map[string][]statelog.Kind{
		"a log": statelog.PerLogKinds(), "a model": statelog.KindsAbout(statelog.AboutModel),
		"an MCP server": statelog.KindsAbout(statelog.AboutToolServer), "a node without data": statelog.LocalKinds(),
		"another node":           statelog.KindsAbout(statelog.AboutNode),
		"work that stands still": halting, "what their own words say it all of": known,
		"the machine or what the nodes share": statelog.EnvironmentKinds(),
	} {
		listed := false
		for _, p := range paragraphs {
			all := strings.HasPrefix(p, "`") && strings.Count(p, "`") == 2*len(kinds)
			for _, kind := range kinds {
				all = all && strings.Contains(p, "`"+string(kind)+"`")
			}
			listed = listed || all
		}
		if len(kinds) == 0 || !listed {
			t.Errorf("no paragraph below the table lists exactly the %d alarms about %s: %v",
				len(kinds), group, kinds)
		}
	}
}

// THE COMMITTED PROSE STATES THE CONSTANTS. The page around the generated part is
// written by hand and names cadences the engine decides, so each figure is held
// to its constant in the sentence that states it: a retune that leaves the page
// describing a loop that no longer runs at it goes red here.
//
// Mutation: change any of these constants, or a figure on the page, and this
// goes red naming the sentence.
func TestTheCommittedAlarmProseStatesTheConstants(t *testing.T) {
	t.Parallel()
	const path = "docs/reference/alarms.md"
	body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Join(strings.Fields(string(body)), " ")
	for _, says := range []string{
		"on its own position heartbeat, every " + statelog.Spoken(statelog.AlarmInterval) + ",",
		"the measurements it takes every " + statelog.Spoken(statelog.TrimInterval) + " (",
		"an alarm whose threshold is " + statelog.Spoken(statelog.StallGrace) + " is raised",
		"on a loop of its own every " + statelog.Spoken(statelog.AlarmInterval) + ",",
		"raised again within " + statelog.Spoken(statelog.RelapseWindow) + " of clearing",
		"has stood for " + statelog.Spoken(statelog.SettledAfter) + ",",
		"and for " + statelog.Spoken(statelog.ExplainsFor) + " after it clears",
		"is notified once and pointed at `" + toolname.FleetHealth + "` for",
	} {
		if n := strings.Count(page, says); n != 1 {
			t.Errorf("%s says %q %d times, want once: the page states a figure or a name the "+
				"engine decides, so change the sentence with the constant", path, says, n)
		}
	}
}
