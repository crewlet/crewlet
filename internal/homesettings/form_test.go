package homesettings

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const bridge = "http://10.0.0.7:4100/mcp/crewlet_rt1.abcdefgh.c2VhdA.0.c2lnbmF0dXJl"

// each run's own of a harness, as a run nobody recorded wrote it, and the person's own beside it.
var formedLeft = map[string]struct{ left, want, dropped string }{
	"codex": {
		"model = \"mine\" # pinned\ndeveloper_instructions = \"Mine.\\n\\n" + opening + "\\nAnswer the founder.\\n" + closing + "\"\n" +
			"[mcp_servers.crewlet]\nurl = \"" + bridge + "\"\n[mcp_servers.tracker]\nurl = \"" + bridge + "/server/tracker\"\n" +
			"[mcp_servers.tool]\ncommand = \"/bin/sh\"\nargs = [\"/srv/box 9/.crewlet/mcp-servers/mcp-tool\"]\n[mcp_servers.docs]\ncommand = \"docs\"\n",
		"model = \"mine\" # pinned\ndeveloper_instructions = \"Mine.\"\n[mcp_servers.docs]\ncommand = \"docs\"\n",
		"developer_instructions mcp_servers.crewlet mcp_servers.tool mcp_servers.tracker",
	},
	"grok": {
		"model = \"mine\"\n[paths]\nextra_rule_dirs = [\"/mine\", \"/srv/box-9/.crewlet/grok-rules\"]\n[hooks]\nStop = [{ command = \"'/srv/box-9/.crewlet/grok-notehelper' -adapter x\" }]\n" +
			"[mcp_servers.crewlet-0a1b2c]\nurl = \"" + bridge + "\"\n",
		"model = \"mine\"\n[paths]\nextra_rule_dirs = [\"/mine\"]\n",
		"hooks.Stop mcp_servers.crewlet-0a1b2c paths.extra_rule_dirs",
	},
	"kimi-code": {
		`{"mcpServers": {"docs": {"command": "docs"}, "crewlet": {"url": "` + bridge + `"}, ` +
			`"far off": {"command": "/srv/box-9/.crewlet/kimi-notehelper", "args": ["-adapter", "mcp-http", "-config", "/srv/box-9/.crewlet/mcp-servers/mcp-far%20off"]}}}`,
		`{"mcpServers": {"docs": {"command": "docs"}}}`, "mcpServers.crewlet mcpServers.far off",
	},
	"muse-code": {
		`{"run": {"system_prompt_append": "\u003ccrewlet-seat-instructions\u003e\nAnswer.\n\u003c/crewlet-seat-instructions\u003e"}, "theme": "dark", "mcpServers": {"crewlet-0a1b2c": {"url": "` + bridge + `"}}}`,
		`{"theme": "dark"}`, "mcpServers.crewlet-0a1b2c run.system_prompt_append",
	},
}

// WHAT HAS THE FORM OF A RUN'S GOES whoever recorded it, whole and named, and nothing beside it does.
//
// Mutations, each red: know a server by its name; leave one started from a run's file, the instructions, or the entries of a list.
func TestWhatHasTheFormOfARunsGoesWithNoRecordOfIt(t *testing.T) {
	for harness, c := range formedLeft {
		got, err := known(harness).Leave(text(c.left), Text{}, nil)
		slices.Sort(got.Dropped)
		if err != nil || !same(must(t, known(harness).Form, shown(got.Text)), must(t, known(harness).Form, c.want)) || strings.Join(got.Dropped, " ") != c.dropped {
			t.Errorf("%s: it left\n%s\nnaming %q, %v, want\n%s\nnaming %s", harness, shown(got.Text), got.Dropped, err, c.want, c.dropped)
		}
		if strings.Contains(c.left, "# pinned") && !strings.Contains(shown(got.Text), "# pinned") {
			t.Errorf("%s: the person's comment is gone:\n%s", harness, shown(got.Text))
		}
	}
}

// A PERSON'S OWN THAT LOOKS LIKE IT STAYS, byte for byte.
//
// Mutations, each red: take a server named crewlet for a run's, or one that names anything else of the engine's or such a file elsewhere; count one line of the two alone; go from the first opening line on.
func TestAPersonsOwnThatLooksLikeARunsStays(t *testing.T) {
	for name, c := range map[string]struct{ harness, now, want string }{
		"a server of that name":              {"codex", "[mcp_servers.crewlet]\nurl = \"https://example.com/mcp/other\"\n", ""},
		"a server of the engine's directory": {"codex", "[mcp_servers.mine]\ncommand = \"/bin/sh\"\nargs = [\"/home/me/.crewlet/mine.sh\"]\n", ""},
		"one that looks at a run's file":     {"codex", "[mcp_servers.mine]\ncommand = \"mine\"\nargs = [\"--of=/srv/box-9/.crewlet/mcp-servers/mcp-tool\"]\n[mcp_servers.mine.env]\nOF = \"/srv/box-9/.crewlet/mcp-servers/mcp-tool\"\n", ""},
		"a folder of that name":              {"codex", "[mcp_servers.mine]\ncommand = \"/bin/sh\"\nargs = [\"/home/me/mcp-servers/mcp-mine\"]\n", ""},
		"the opening line alone":             {"codex", "developer_instructions = \"" + opening + "\\nMine, all of it.\"\n", ""},
		"the closing line alone":             {"codex", "developer_instructions = \"Mine.\\n" + closing + "\\nAnd this.\"\n", ""},
		"the lines the other way":            {"codex", "developer_instructions = \"" + closing + "\\nMine.\\n" + opening + "\"\n", ""},
		"the two within a line":              {"codex", "developer_instructions = \"Between " + opening + " and " + closing + ".\"\n", ""},
		"a directory of that name":           {"grok", "[paths]\nextra_rule_dirs = [\"/mine/crewlet/rules\", \"/mine/.crewlets\"]\n", ""},
		"an opening line before one":         {"codex", "developer_instructions = \"" + opening + "\\nMine.\\n\\n" + opening + "\\nAnswer.\\n" + closing + "\"\n", "developer_instructions = \"" + opening + "\\nMine.\"\n"},
		"text after the two":                 {"codex", "developer_instructions = \"" + opening + "\\nAnswer.\\n" + closing + "\\n\\nMine.\"\n", "developer_instructions = \"Mine.\"\n"},
	} {
		if c.want == "" {
			c.want = c.now
		}
		if got, err := known(c.harness).Leave(text(c.now), Text{}, nil); err != nil || shown(got.Text) != c.want {
			t.Errorf("%s: it left\n%s\n%v, want\n%s", name, shown(got.Text), err, c.want)
		}
	}
}

// A file that doesn't read as settings is nobody's to change, and one with a server neither the person's own
// nor a launch's own home has is said to hold it.
//
// Mutation, red: name nothing strange.
func TestWhatCanNotBeToldIsSaid(t *testing.T) {
	broken := "[mcp_servers.crewlet\nurl = \"" + bridge + "\"\n"
	if got, err := codex().Leave(text(broken), Text{}, nil); !errors.Is(err, ErrUnread) || shown(got.Text) != broken {
		t.Errorf("a file that doesn't read: %q, %v, want it as it stands and ErrUnread", shown(got.Text), err)
	}
	home := "[mcp_servers.docs]\ncommand = \"docs\"\n"
	now := home + "[mcp_servers.tracker]\ncommand = \"tracker\"\n[mcp_servers.tracker.env]\nKEY = \"k\"\n[shell_environment_policy]\nexclude = [\"KEY\"]\n"
	want := "mcp_servers.tracker shell_environment_policy.exclude"
	if got, err := codex().Leave(text(now), text(home), nil); err != nil || shown(got.Text) != now || strings.Join(got.Strange, " ") != want {
		t.Errorf("another run's server: strange are %q, %v, the text\n%s\nwant %s and the text as it stands", got.Strange, err, shown(got.Text), want)
	}
	if got, err := codex().Leave(text(now), text(home), []Launch{launched(now, now+"sandbox_mode = \"x\"\n")}); err != nil || len(got.Strange) != 0 {
		t.Errorf("one the launch's own home had: strange are %q, %v", got.Strange, err)
	}
}

// WHAT A LAUNCH WROTE GOES FROM A FILE LEFT BEHIND by its record, form or none, what somebody changed there staying.
//
// Mutation, red: go by the form alone.
func TestAFileLeftBehindIsHeldToTheLaunches(t *testing.T) {
	for _, harness := range []string{"codex", "grok", "kimi-code"} {
		home := launchHomes[harness]
		wrote := laidOver(harness, home, 1)
		now := strings.Replace(wrote, "light", "dark", 1)
		got, err := known(harness).Leave(text(now), text(home), []Launch{launched(home, wrote)})
		if err != nil || len(ofRuns(shown(got.Text))) != 0 || !strings.Contains(shown(got.Text), "dark") || len(got.Strange) != 0 {
			t.Errorf("%s: it left\n%s\nof a run's %q, strange %q, %v", harness, shown(got.Text), ofRuns(shown(got.Text)), got.Strange, err)
		}
	}
}

// A run's own by its form is no change of anybody's, whichever run's it is and with none recorded, and a file kept
// to look at holds none of it.
//
// Mutations, each red: hold a server to the launches alone; take the lines out of no text; blank what is recorded alone.
func TestNothingOfAnUnrecordedRunsIsAChange(t *testing.T) {
	for harness, c := range formedLeft {
		got, err := Back(one(c.want, c.want, c.left), known(harness))
		if err != nil || shown(got.Text) != c.want {
			t.Errorf("%s: it gives back\n%s\n%v, want\n%s", harness, shown(got.Text), err, c.want)
		}
		kept, sure := Kept(one(c.want, c.want, c.left+"\n[{"), known(harness))
		if !sure || strings.Contains(string(kept), "crewlet_rt1") || strings.Contains(string(kept), "Answer") {
			t.Errorf("%s: a file kept reads, sure %t\n%s", harness, sure, kept)
		}
	}
}
