package asks_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
)

// tracker is the made-up module that uses every part of the format, with each
// pair of edits made to its file.
func tracker(t *testing.T, edits ...string) asks.Asks {
	t.Helper()
	file, err := os.ReadFile("../testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(file)
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the file has no %q", edits[i])
		}
		text = strings.ReplaceAll(text, edits[i], edits[i+1])
	}
	d, err := module.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return asks.Of(d)
}

func TestEverythingAModuleAsksForIsNamed(t *testing.T) {
	t.Parallel()
	want := asks.Asks{
		Hosts: []string{"<Workspace>.tracker.example.com", "mcp.tracker.example.com",
			// EUROPE'S AND AMERICA'S, and no MCP host for America, which
			// the definition gives none.
			"files-eu.example.com", "files.example.com", "mcp-eu.example.com"},
		Secrets: []asks.Secret{{Label: "API key"}, {Label: "Personal token", Agents: true}},
		Box:     []string{"TRACKER_TOKEN", "TRACKER_CONFIG", "config.json"},
		Told: []string{"Somebody commented", "Answer the comment if it asks you something.", "You were named",
			"The issue is labelled with you", "An issue was opened or changed", "You were assigned", "Nobody owns it",
			"A build you started failed", "Find out why it failed and fix it.", "The workspace's settings changed"},
		Tools: []asks.Tool{{Name: "comment", About: "Comment on an issue.", Writes: true},
			{Name: "find_issues", About: "Search issues by their words."},
			{Name: "attach", About: "Attach a text file to an issue.", Writes: true}},
		Servers: []string{"tracker", "regional"},
	}
	if got := tracker(t); !reflect.DeepEqual(got, want.Beyond(asks.Asks{})) {
		t.Errorf("asks for\n %+v\nwant\n %+v", got, want)
	}
}

// AN UPDATE IS AGREED TO FOR WHAT IT ADDS: one that asks for nothing more goes
// through, and one that rewrites what an agent is told doesn't.
func TestAnUpdateAsksOnlyForWhatIsNew(t *testing.T) {
	t.Parallel()
	before := tracker(t)
	if more := tracker(t, "version: 1.4.0", "version: 1.5.0").Beyond(before); !more.None() {
		t.Errorf("a new version of the same thing asks for %+v", more)
	}
	for name, tc := range map[string]struct {
		edits []string
		want  asks.Asks
	}{
		"a host":     {[]string{"files-eu", "files-de"}, asks.Asks{Hosts: []string{"files-de.example.com"}}},
		"a secret":   {[]string{"label: API key", "label: Admin key"}, asks.Asks{Secrets: []asks.Secret{{Label: "Admin key"}}}},
		"a variable": {[]string{"TRACKER_TOKEN:", "TRACKER_KEY:"}, asks.Asks{Box: []string{"TRACKER_KEY"}}},
		"a sentence": {[]string{"You were named", "You were asked"}, asks.Asks{Told: []string{"You were asked"}}},
		"a write": {[]string{"    writes: false\n", ""},
			asks.Asks{Tools: []asks.Tool{{Name: "find_issues", About: "Search issues by their words.", Writes: true}}}},
		"a server": {[]string{"    regional: {url", "    local: {url"}, asks.Asks{Servers: []string{"local"}}},
	} {
		if got := tracker(t, tc.edits...).Beyond(before); !reflect.DeepEqual(got, tc.want.Beyond(asks.Asks{})) {
			t.Errorf("an update with %s new asks for %+v, want %+v", name, got, tc.want)
		}
	}
}
