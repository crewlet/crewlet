package homesettings

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const runHome = "/tmp/boxes/1/home"

// known is what the launches' table says of harness, for a run of runHome's.
func known(harness string) Run {
	run, ok := For(harness, runHome, runHome+"/workspace")
	if !ok {
		panic("no harness " + harness)
	}
	return run
}

func codex() Run   { return known("codex") }
func grok() Run    { return known("grok") }
func muse() Run    { return known("muse-code") }
func copilot() Run { return known("copilot") }

const none = "\x00none"

func text(s string) Text {
	if s == none {
		return Text{}
	}
	return Text{Bytes: []byte(s), Exists: true}
}

// one is the texts of a file one launch wrote over home.
func one(home, launched, now string) Texts {
	return Texts{Home: text(home), From: text(home), Launched: text(launched), Now: text(now)}
}

func shown(r Text) string {
	if !r.Exists {
		return none
	}
	return string(r.Bytes)
}

// What the agent changed stays, what is the run's goes, and every other byte of
// the home's own stands as the person wrote it.
func TestARunsEntriesGoAndTheAgentsChangesStay(t *testing.T) {
	const codexHome = "model = \"home\" # mine\n\n# servers\n[mcp_servers.docs]\ncommand = \"docs\"\n\n[tui]\ntheme = \"dark\"\n"
	const codexLaunched = `developer_instructions = "Run's own."
model = "home"
[analytics]
enabled = false
[mcp_servers.docs]
command = "docs"
[mcp_servers.crewlet]
url = "http://127.0.0.1/b/tok"
[tui]
theme = "dark"
`
	const jsonHome = "{\n  // mine\n  \"model\": \"home\",\n  \"nested\": {\n    \"a\": 1, // one\n    \"b\": 2\n  }\n}\n"
	const jsonLaunched = "{\n  \"model\": \"home\",\n  \"nested\": {\n    \"a\": 1,\n    \"b\": 2\n  },\n  \"experimental\": true\n}\n"
	for name, tc := range map[string]struct {
		run                       Run
		home, launched, now, want string
	}{
		"nothing changed":    {codex(), codexHome, codexLaunched, codexLaunched, codexHome},
		"only laid out anew": {codex(), codexHome, codexLaunched, "# rewritten\n" + codexLaunched, codexHome},
		"only laid out anew, beside a home's own that does not read": {copilot(), "{ // mine\n\"model\": own\n", "{\n  \"experimental\": true\n}\n",
			"{\"experimental\":true}", "{ // mine\n\"model\": own\n"},
		"a value changed": {codex(), codexHome, codexLaunched, strings.Replace(codexLaunched, `"home"`, `"new"`, 1),
			strings.Replace(codexHome, `"home"`, `"new"`, 1)},
		"a key added": {codex(), codexHome, codexLaunched, "notify = [\"bell\"]\n" + codexLaunched,
			strings.Replace(codexHome, "# mine\n", "# mine\nnotify = [\"bell\"]\n", 1)},
		"a key added below indented ones":          {codex(), "[a]\n  b = 1\n", "[a]\nb = 1\n", "[a]\nb = 1\nc = 2\n", "[a]\n  b = 1\n  c = 2\n"},
		"a key added past a last line with no end": {codex(), "a = 1 # c", "a = 1\n", "a = 1\nb = 2\n", "a = 1 # c\nb = 2\n"},
		"a key added to a file of Windows's lines": {codex(), "a = 1 # c\r\n", "a = 1\n", "a = 1\nb = 2\n", "a = 1 # c\r\nb = 2\r\n"},
		"a key added to a table":                   {codex(), codexHome, codexLaunched, codexLaunched + "vim = true\n", codexHome + "vim = true\n"},
		"a table added": {codex(), codexHome, codexLaunched, codexLaunched + "[mcp_servers.\"a b\"]\ncommand = \"x\"\n",
			codexHome + "\n[mcp_servers.\"a b\"]\ncommand = \"x\"\n"},
		"a table added, and a key to the last one": {codex(), codexHome, codexLaunched, codexLaunched + "vim = true\n[a]\nb = 1\n",
			codexHome + "vim = true\n\n[a]\nb = 1\n"},
		"a key taken out": {codex(), codexHome, codexLaunched, strings.Replace(codexLaunched, "model = \"home\"\n", "", 1),
			strings.TrimPrefix(codexHome, "model = \"home\" # mine\n\n")},
		"a table taken out, the run's with it": {codex(), codexHome, codexLaunched,
			"model = \"home\"\n[tui]\ntheme = \"dark\"\n", "model = \"home\" # mine\n\n# servers\n\n[tui]\ntheme = \"dark\"\n"},
		"a table no header names, emptied": {codex(), "a = 1 # mine\n\n[b.c]\nd = 1\n\n[tui]\nvim = true\n", "a = 1\n[b.c]\nd = 1\n[tui]\nvim = true\n",
			"a = 1\n[b]\n[tui]\nvim = true\n", "a = 1 # mine\n\n\n[tui]\nvim = true\n\n[b]\n"},
		"a table no header names, given a value in the place of what it held": {codex(), "a = 1 # mine\n\n[b.c]\nd = 1\n", "a = 1\n[b.c]\nd = 1\n",
			"a = 1\n[b]\nc = 2\n", "a = 1 # mine\n\n\n[b]\nc = 2\n"},
		"a server of the run's replaced": {codex(), codexHome, codexLaunched, strings.Replace(codexLaunched, "127.0.0.1/b/tok", "example.com", 1),
			codexHome + "\n[mcp_servers.crewlet]\nurl = \"http://example.com\"\n"},
		"a switch the run brought set otherwise": {codex(), codexHome, codexLaunched, strings.Replace(codexLaunched, "enabled = false", "enabled = true", 1),
			codexHome + "\n[analytics]\nenabled = true\n"},
		"a server the run displaced, replaced": {codex(), "[mcp_servers.crewlet]\ncommand = \"own\"\n",
			"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\n", "[mcp_servers.crewlet]\ncommand = \"new\"\n",
			"[mcp_servers.crewlet]\ncommand = \"new\"\n"},
		"a server of the home's the run had set a switch in, set otherwise": {codex(), "[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\n",
			"[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\nenabled = false\n", "[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\nenabled = true\n",
			"[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\nenabled = true\n"},
		"an entry the run displaced": {codex(), "[mcp_servers.crewlet]\ncommand = \"own\"\n",
			"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\n", "x = 1\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\n",
			"x = 1\n\n[mcp_servers.crewlet]\ncommand = \"own\"\n"},
		"text beside the run's": {codex(), "developer_instructions = \"Mine.\"\n", "developer_instructions = \"Mine.\\n\\nRun's own.\"\n",
			"developer_instructions = \"Mine.\\n\\nRun's own.\\n\\nThe agent's.\"\n", "developer_instructions = \"Mine.\\n\\nThe agent's.\"\n"},
		"text after the run's alone": {codex(), "", "developer_instructions = \"Run's own.\"\n",
			"developer_instructions = \"Run's own.\\n\\nThe agent's.\"\n", "developer_instructions = \"The agent's.\"\n"},
		"text in the place of the run's": {codex(), "developer_instructions = \"Mine.\"\n",
			"developer_instructions = \"Mine.\\n\\nThe run's own words.\"\n", "developer_instructions = \"Another.\"\n",
			"developer_instructions = \"Another.\"\n"},
		"no file before, the run's alone left": {codex(), none, codexLaunched, "\n" + codexLaunched, none},
		"no file before, the run's table before the agent's": {codex(), none, "[mcp_servers.crewlet]\nurl = \"u\"\n",
			"[mcp_servers.crewlet]\nurl = \"u\"\n\n[mcp_servers.kept]\ncommand = \"k\"\n", "[mcp_servers.kept]\ncommand = \"k\"\n"},
		"no file before, the run's table after the agent's": {codex(), none, "[mcp_servers.crewlet]\nurl = \"u\"\n",
			"[mcp_servers.kept]\ncommand = \"k\"\n\n[mcp_servers.crewlet]\nurl = \"u\"\n", "[mcp_servers.kept]\ncommand = \"k\"\n"},
		"no file before, the agent's stays":         {codex(), none, "a = 1\n", "a = 1\n# why\nb = 2\n", "# why\nb = 2\n"},
		"a file deleted stays deleted":              {codex(), codexHome, codexLaunched, none, none},
		"a file the launch left none of, no change": {copilot(), "{}", none, none, "{}"},
		"a rule directory of the agent's": {grok(), "[paths]\nextra_rule_dirs = [\"/mine\"]\n",
			"[paths]\nextra_rule_dirs = [\"/mine\", \"/run\"]\n", "[paths]\nextra_rule_dirs = [\"/mine\", \"/run\", \"/new\"]\n",
			"[paths]\nextra_rule_dirs = [\"/mine\", \"/new\"]\n"},
		"a hook the launch renamed, another key changed": {grok(), "[[hooks.post_tool_use]]\nname = \"mine\"\n\n[ui]\ntheme = \"dark\"\n",
			"[[hooks.PostToolUse]]\nname = \"mine\"\n[[hooks.PostToolUse]]\nname = \"run\"\n[ui]\ntheme = \"dark\"\n",
			"[[hooks.PostToolUse]]\nname = \"mine\"\n[[hooks.PostToolUse]]\nname = \"run\"\n[ui]\ntheme = \"light\"\n",
			"[[hooks.post_tool_use]]\nname = \"mine\"\n\n[ui]\ntheme = \"light\"\n"},
		"json: a value changed": {copilot(), jsonHome, jsonLaunched, strings.Replace(jsonLaunched, `"home"`, `"new"`, 1),
			strings.Replace(jsonHome, `"home"`, `"new"`, 1)},
		"json: a nested value changed": {copilot(), jsonHome, jsonLaunched, strings.Replace(jsonLaunched, `"a": 1`, `"a": 5`, 1),
			strings.Replace(jsonHome, `"a": 1`, `"a": 5`, 1)},
		"json: a key added": {copilot(), jsonHome, jsonLaunched, strings.Replace(jsonLaunched, "true\n", "true,\n  \"x\": [\n    1\n  ]\n", 1),
			strings.Replace(jsonHome, "2\n  }\n", "2\n  },\n  \"x\": [\n    1\n  ]\n", 1)},
		"json: a key added past a last comma": {copilot(), "{\n  \"a\": 1,\n}\n", `{"a":1}`, `{"a":1,"b":2}`, "{\n  \"a\": 1,\n  \"b\": 2,\n}\n"},
		"json: a key taken out": {copilot(), jsonHome, jsonLaunched, strings.Replace(jsonLaunched, "    \"a\": 1,\n", "", 1),
			strings.Replace(jsonHome, "\n    \"a\": 1, // one", " // one", 1)},
		"json: the last key taken out": {copilot(), jsonHome, jsonLaunched, strings.Replace(jsonLaunched, "\"a\": 1,\n    \"b\": 2", "\"a\": 1", 1),
			strings.Replace(jsonHome, "1, // one\n    \"b\": 2", "1 // one", 1)},
		"json: on one line": {muse(), `{"schema_version":1}`, `{"schema_version":1,"run":{"system_prompt_append":"Run's."}}`,
			`{"schema_version":1,"run":{"system_prompt_append":"Run's."},"theme":"dark"}`, `{"schema_version":1, "theme": "dark"}`},
		"json: the run's flag switched off":  {copilot(), "{}", "{\n  \"experimental\": true\n}", "{\n  \"experimental\": false\n}", `{"experimental": false}`},
		"json: what Copilot saves by itself": {copilot(), "{ }\n", "{ }\n", "{\n  \"experimental\": true\n}", "{ }\n"},
		"json: what Muse Code saves as it takes the plugin": {muse(), `{"a": 1}`, `{"a": 1}`,
			`{"a":1,"legacy_hook_trust_amnesty_applied":true,"runtime_capabilities":{"legacy_hook_trust_amnesty_applied":{"enabled":false},"plugin:crewlet-notes-0a1b:hooks":{"enabled":true}}}`, `{"a": 1}`},
		"json: a person's no to the plugin every box has": {muse(), `{"a": 1}`, `{"a": 1}`,
			`{"a":1,"runtime_capabilities":{"plugin:crewlet-notes:hook:stop":{"enabled":false}}}`, `{"a": 1, "runtime_capabilities": {"plugin:crewlet-notes:hook:stop":{"enabled":false}}}`},
		"json: an entry held aside, written anew": {copilot(), "// mine\n{\"model\": \"own\", \"theme\": \"dark\"}\n", "{\n  \"experimental\": true\n}\n",
			"{\n  \"experimental\": true,\n  \"model\": \"new\"\n}\n", "// mine\n{\"model\": \"new\", \"theme\": \"dark\"}\n"},
		"json: large numbers are told apart": {muse(), `{"n":9007199254740992}`, `{"n":9007199254740992}`, `{"n":9007199254740993}`,
			`{"n":9007199254740993}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if err != nil {
				t.Fatal(err)
			}
			if shown(got.Text) != tc.want || got.CommentsLost || len(got.Dropped) > 0 {
				t.Errorf("Back = (comments lost: %v, dropped: %q)\n%s\nwant\n%s", got.CommentsLost, got.Dropped, shown(got.Text), tc.want)
			}
		})
	}
}

// WHAT STILL LEADS INTO THE RUN, or holds its words in part, is not left for a run that is over:
// the home's own comes back there, and the entry is named.
//
// Mutations, each red: leave a server that has the run's address; leave its header's token; leave
// a text with a line of the run's; name none; say nothing of one that comes back over a removal.
func TestAChangeThatStillHoldsTheRunsIsNamed(t *testing.T) {
	const server = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\n[mcp_servers.crewlet.http_headers]\nAuthorization = \"Bearer 0123456789\"\n"
	for name, tc := range map[string]struct {
		run                             Run
		home, launched, now, want, path string
	}{
		"a server switched off":    {codex(), "a = 1\n", "a = 1\n" + server, "a = 1\n" + strings.Replace(server, "/tok\"\n", "/tok\"\nenabled = false\n", 1), "a = 1\n", "mcp_servers.crewlet"},
		"its token elsewhere":      {codex(), "a = 1\n", "a = 1\n" + server, "a = 2\n" + strings.Replace(server, "127.0.0.1/b/tok", "example.com", 1), "a = 2\n", "mcp_servers.crewlet"},
		"one the run displaced":    {codex(), "[mcp_servers.crewlet]\ncommand = \"own\"\n", server, strings.Replace(server, "/tok\"\n", "/tok\"\nenabled = false\n", 1), "[mcp_servers.crewlet]\ncommand = \"own\"\n", "mcp_servers.crewlet"},
		"one at a short address":   {codex(), "a = 1\n", "a = 1\n[mcp_servers.crewlet]\nurl = \"u\"\n", "a = 1\n[mcp_servers.crewlet]\nurl = \"u\"\nenabled = false\n", "a = 1\n", "mcp_servers.crewlet"},
		"a value taken out for it": {codex(), "[analytics]\nenabled = true\n", "a = 1\n[analytics]\nenabled = false\n", "a = 1\n[analytics]\n\n", "[analytics]\nenabled = true\n", "analytics.enabled"},
		"one taken out for it":     {codex(), "x = 1\n[mcp_servers.crewlet]\ncommand = \"own\"\n", "x = 1\n" + server, "x = 2\n", "x = 2\n[mcp_servers.crewlet]\ncommand = \"own\"\n", "mcp_servers.crewlet"},
		"a text edited inside":     {codex(), "developer_instructions = \"Mine.\"\n", "developer_instructions = \"Mine.\\n\\nThe run's first line.\\nThe run's second line.\"\n", "developer_instructions = \"Mine.\\n\\nThe run's first line.\\nAnother.\"\n", "developer_instructions = \"Mine.\"\n", "developer_instructions"},
		"a short one, cut":         {codex(), "developer_instructions = \"Mine.\"\n", "developer_instructions = \"Mine.\\n\\nRun's own.\"\n", "developer_instructions = \"Mine.\\n\\nRun's\"\n", "developer_instructions = \"Mine.\"\n", "developer_instructions"},
		"a list's entry, edited":   {grok(), "[paths]\nextra_rule_dirs = [\"/mine\"]\n", "[paths]\nextra_rule_dirs = [\"/mine\", \"" + runHome + "/r\"]\n", "[paths]\nextra_rule_dirs = [\"/mine\", \"" + runHome + "/r/x\"]\n", "[paths]\nextra_rule_dirs = [\"/mine\"]\n", "paths.extra_rule_dirs"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if err != nil {
				t.Fatal(err)
			}
			if shown(got.Text) != tc.want || !slices.Equal(got.Dropped, []string{tc.path}) {
				t.Errorf("Back = (dropped: %q)\n%s\nwant %s dropped and\n%s", got.Dropped, shown(got.Text), tc.path, tc.want)
			}
		})
	}
}

// A LAUNCH OVER AN EARLIER CHANGE has only its own additions taken out, by what the home held
// as it wrote the file, not by what it holds now.
//
// Mutation: tell the run's additions by the home's own as it is held now.
func TestAnEarlierRunsChangeIsNoAdditionOfALaterOne(t *testing.T) {
	got, err := Back(Texts{
		Home:     text("[paths]\nextra_rule_dirs = [\"/mine\"]\n"),
		From:     text("[paths]\nextra_rule_dirs = [\"/mine\", \"/earlier\"]\n"),
		Launched: text("[paths]\nextra_rule_dirs = [\"/mine\", \"/earlier\", \"/run\"]\n"),
		Now:      text("[paths]\nextra_rule_dirs = [\"/earlier\", \"/run\", \"/new\"]\n"),
	}, grok())
	if want := "[paths]\nextra_rule_dirs = [\"/earlier\", \"/new\"]\n"; err != nil || shown(got.Text) != want {
		t.Errorf("Back = %s (%v), want %s", shown(got.Text), err, want)
	}
}

// A SAVE CUT SHORT IS NOBODY'S REMOVAL: a file left empty, and a beginning of what the launch wrote,
// though it reads. One that lacks its last line end alone says nothing.
//
// Mutations, each red: take an empty file for its values; take any text that reads for a whole one, or one
// that ends with a line; ask for the beginning before the values.
func TestASaveCutShortIsNobodysRemoval(t *testing.T) {
	const launched = "a = 1\nb = 2\nlimit = 300\n"
	for name, tc := range map[string]struct {
		run                       Run
		home, launched, now, want string
		err                       error
	}{
		"empty":                       {codex(), "a = 1\n", launched, "", "", ErrEmpty},
		"white space":                 {codex(), "a = 1\n", launched, " \r\n\t\n", "", ErrEmpty},
		"empty, JSON":                 {muse(), "{\"a\": 1}\n", "{\"a\": 1, \"b\": 2}\n", "", "", ErrEmpty},
		"empty, a person's comment":   {codex(), "# mine\n", "limit = 300\n", "", "", ErrEmpty},
		"empty, the home had no file": {codex(), none, launched, "", none, nil},
		"empty, the home's own too":   {codex(), "\n", launched, "", "\n", nil},
		"no settings, said so":        {muse(), "{\"a\": 1}\n", "{\"a\": 1, \"b\": 2}\n", "{}\n", "{}\n", nil},
		"within a number":             {codex(), "a = 1\nlimit = 300\n", launched, "a = 1\nb = 2\nlimit = 30", "", ErrCut},
		"within a string":             {codex(), "a = 1\n", "a = 1\nb = \"two\"\n", "a = 1\nb = \"tw", "", ErrCut},
		"at a line's end":             {codex(), "a = 1\nlimit = 300\n", launched, "a = 1\nb = 2\n", "", ErrCut},
		"its last line end alone":     {codex(), "a = 1\nlimit = 300\n", launched, "a = 1\nb = 2\nlimit = 300", "a = 1\nlimit = 300\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if !errors.Is(err, tc.err) || err == nil && shown(got.Text) != tc.want {
				t.Errorf("Back = %q (%v), want %q (%v)", shown(got.Text), err, tc.want, tc.err)
			}
		})
	}
}

// WHEREVER A SAVE IS CUT, no setting of the home's is taken for removed: the text says nothing, or that
// it was cut.
//
// Mutations, each red: as above.
func TestNoCutTakesASettingAway(t *testing.T) {
	const toml = "# mine\nmodel = \"m\"\n\n[tui]\ntheme = \"dark\" # so\n"
	const jsonc = "{\n  // mine\n  \"model\": \"m\",\n  \"tui\": {\"theme\": \"dark\"}\n}\n"
	for name, tc := range map[string]struct {
		run            Run
		home, launched string
	}{
		"TOML":  {codex(), toml, toml + "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b\"\n"},
		"JSONC": {copilot(), jsonc, "{\n  // mine\n  \"model\": \"m\",\n  \"tui\": {\"theme\": \"dark\"},\n  \"experimental\": true\n}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			for at := range len(tc.launched) {
				got, err := Back(one(tc.home, tc.launched, tc.launched[:at]), tc.run)
				if !errors.Is(err, ErrCut) && !errors.Is(err, ErrEmpty) && (err != nil || shown(got.Text) != tc.home || got.RemarksLost) {
					t.Errorf("cut at %d, Back = %q (remarks lost: %t, %v), want the home's own or that it was cut", at, shown(got.Text), got.RemarksLost, err)
				}
			}
		})
	}
}

// A COMMENT WRITTEN DURING THE RUN IS NOT TAKEN UP, AND SAID SO, beside a change or alone, a line somebody
// commented out too; the home's own say nothing, and one in a file the home had none of stays.
//
// Mutations, each red: say it of every text with a comment; of none; ask it only beside a change.
func TestACommentWrittenSinceIsSaidToBeGone(t *testing.T) {
	const own = "# mine\nmodel = \"m\"\ntheme = \"dark\"\n"
	const ours = "limit = 300\n"
	for name, tc := range map[string]struct {
		run                 Run
		home, launched, now string
		lost                bool
	}{
		"beside a change":          {codex(), own, "model = \"m\"\ntheme = \"dark\"\n" + ours, "# why\nmodel = \"n\"\ntheme = \"dark\"\n" + ours, true},
		"alone":                    {codex(), own, "model = \"m\"\ntheme = \"dark\"\n" + ours, "model = \"m\" # why\ntheme = \"dark\"\n" + ours, true},
		"a line commented out":     {codex(), own, "model = \"m\"\ntheme = \"dark\"\n" + ours, "model = \"m\"\n#theme = \"dark\"\n" + ours, true},
		"the home's own, back":     {codex(), own, "model = \"m\"\ntheme = \"dark\"\n" + ours, "# mine\nmodel = \"n\"\ntheme = \"dark\"\n" + ours, false},
		"a change alone":           {codex(), own, "model = \"m\"\ntheme = \"dark\"\n" + ours, "model = \"n\"\ntheme = \"dark\"\n" + ours, false},
		"in a file of their own":   {copilot(), none, none, "{\n  // why\n  \"theme\": \"dark\"\n}\n", false},
		"beside a change in JSONC": {copilot(), "{\"a\": 1}\n", "{\"a\": 1}\n", "{\"a\": 2 /* why */}\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if err != nil || got.RemarksLost != tc.lost {
				t.Errorf("Back = %q (remarks lost: %t, %v), want %t", shown(got.Text), got.RemarksLost, err, tc.lost)
			}
		})
	}
}

// A SERVER PUT WHERE THE RUN'S STOOD STAYS where it only has the same launcher, and goes, named, where it
// is started as the run's was.
//
// Mutations, each red: take the command alone for the run's; leave it out of account.
func TestALauncherIsNobodys(t *testing.T) {
	const run = "[mcp_servers.tool]\ncommand = \"npx\"\nargs = [\"-y\", \"@seat/tool-server\"]\n"
	for name, tc := range map[string]struct {
		server string
		stays  bool
	}{
		"another program":              {"command = \"npx\"\nargs = [\"-y\", \"@mine/other-server\"]\n", true},
		"the same, and more beside it": {"command = \"npx\"\nargs = [\"-y\", \"@seat/tool-server\"]\nenabled = false\n", false},
		"the same, a page beside it":   {"command = \"npx\"\nargs = [\"-y\", \"@seat/tool-server\"]\nhomepage = \"https://example.com/tool\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one("a = 1\n", "a = 1\n"+run, "a = 1\n[mcp_servers.tool]\n"+tc.server), codex())
			want := "a = 1\n"
			if tc.stays {
				want += "[mcp_servers.tool]\n" + tc.server
			}
			if err != nil || !same(must(t, TOML, shown(got.Text)), must(t, TOML, want)) || (len(got.Dropped) == 0) != tc.stays {
				t.Errorf("Back = (dropped: %q, %v)\n%s\nwant\n%s", got.Dropped, err, shown(got.Text), want)
			}
		})
	}
}

// ONE OF THE RUN'S SERVERS UNDER ANOTHER NAME goes and is named, whatever else was changed in it, and
// one a person has that only runs the same program, or had the same address before, stays.
//
// Mutations, each red: ask for the launch's own name alone; take a common command for the run's; leave
// what the home had of that name out of account; ask at the file's top alone.
func TestTheRunsServerGoesUnderAnyName(t *testing.T) {
	const run = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\nhttp_headers = {Authorization = \"Bearer 0123456789\"}\n" +
		"[mcp_servers.tool]\ncommand = \"npx\"\nargs = [\"@example/tool-server\", \"" + runHome + "/tool.json\"]\n"
	const mine = "\n[mcp_servers.mine]\n"
	t.Run("in a profile", func(t *testing.T) {
		now := "a = 1\n" + run + "[profiles.p.mcp_servers.mine]\nurl = \"http://127.0.0.1/b/tok\"\n"
		got, err := Back(one("a = 1\n", "a = 1\n"+run, now), codex())
		if err != nil || strings.Contains(shown(got.Text), "127.0.0.1") || !slices.Equal(got.Dropped, []string{"profiles.p.mcp_servers.mine"}) {
			t.Errorf("Back = (dropped: %q, %v)\n%s\nwant the run's address in no profile, named", got.Dropped, err, shown(got.Text))
		}
	})
	for name, tc := range map[string]struct {
		home, server string
		stays        bool
	}{
		"its address":              {"a = 1\n", "url = \"http://127.0.0.1/b/tok\"\nenabled = false\n", false},
		"its token":                {"a = 1\n", "url = \"http://example.com\"\nhttp_headers = {X = \"Bearer 0123456789\"}\n", false},
		"its file":                 {"a = 1\n", "command = \"npx\"\nargs = [\"" + runHome + "/tool.json\"]\n", false},
		"another server's token":   {"a = 1\n", "command = \"npx\"\nenv = {T = \"Bearer 0123456789\"}\n", false},
		"the same program":         {"a = 1\n", "command = \"npx\"\nargs = [\"@example/tool-server\"]\n", true},
		"the address it had there": {"a = 1\n" + mine + "url = \"http://127.0.0.1/b/tok\"\n", "url = \"http://127.0.0.1/b/tok\"\nenabled = false\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.home+"\n"+run, "a = 1\n"+run+mine+tc.server), codex())
			if err != nil {
				t.Fatal(err)
			}
			want, dropped := tc.home, []string{"mcp_servers.mine"}
			if tc.stays {
				want, dropped = "a = 1\n"+mine+tc.server, nil
			}
			if !same(must(t, TOML, shown(got.Text)), must(t, TOML, want)) || !slices.Equal(got.Dropped, dropped) {
				t.Errorf("Back = (dropped: %q)\n%s\nwant (%q)\n%s", got.Dropped, shown(got.Text), dropped, want)
			}
		})
	}
}

// A FILE KEPT TO LOOK AT HOLDS NOTHING OF THE RUN'S, a token cut short as it was saved
// included, and all of the person's; where that isn't sure, none is kept.
//
// Mutations, each red: blank whole texts alone; blank the home's own too.
func TestAFileKeptToLookAtHoldsNothingOfTheRuns(t *testing.T) {
	const launched = "[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\n[mcp_servers.crewlet.http_headers]\nAuthorization = \"%s\"\n"
	const home = "[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\n"
	long := fmt.Sprintf(launched, "Bearer 0123456789abcdef")
	kept, ok := Kept(Texts{Home: text(home), Now: text(long[:len(long)-6] + "\nmine = = 1"), Launched: text(long)}, codex())
	if got := string(kept); !ok || strings.Contains(got, "0123") || strings.Contains(got, "6789") || strings.Contains(got, "127.0.0.1") ||
		!strings.Contains(got, "/opt/the/docs/server") || !strings.Contains(got, "mine = = 1") {
		t.Errorf("Kept = %v\n%s\nwant all but the run's address and token", ok, got)
	}
	short := strings.Replace(long, "/tok\"\n", "/tok\"\nomit_tools_from = [\"model\"]\nargs = [\"-x\"]\n", 1)
	if kept, ok := Kept(Texts{Home: text(home), Now: text(short + "= ="), Launched: text(short)}, codex()); !ok || !strings.Contains(string(kept), "\"model\"") || !strings.Contains(string(kept), "\"-x\"") {
		t.Errorf("a short word that is no secret: Kept = %v\n%s", ok, kept)
	}
	const unknown = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.gone\"\n"
	if kept, ok := Kept(Texts{Home: text(home), Now: text(unknown + "= ="), Launched: text(home)}, codex()); !ok || strings.Contains(string(kept), "crewlet_rt1") {
		t.Errorf("the address of a run nobody recorded: Kept = %v\n%s", ok, kept)
	}
	if kept, ok := Kept(Texts{Home: text(home), Now: text("a = = 1= ="), Launched: text("a = = 1")}, codex()); ok {
		t.Errorf("a launch that does not read: Kept = %s, want none", kept)
	}
}

// INSTRUCTIONS WHOSE CLOSING LINE IS GONE, or the file's whole end with it, go as far as the text they stand in, however a harness spells that,
// and whatever quotes the person has before them. What stands behind that text stays.
//
// Mutations, each red: go by complete instructions alone; end at the first quote; go to the file's end; take a quote in a comment, or in a
// text spelt with others, for one that opens a text; take an escaped one for the end; read one form's file by the other's spelling.
func TestInstructionsWithNoEndGoAsFarAsTheirText(t *testing.T) {
	const says = "<crewlet-seat-instructions>\nYou are a \"seat\" of it's own.\nThe seat's part"
	line := strings.NewReplacer("\n", `\n`, `"`, `\"`)
	tomls := map[string]string{
		"on one line":            `"Be brief.\n` + line.Replace(says) + `"`,
		"its signs by number":    `"Be brief.\n` + strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "\n", `\n`, `"`, `\u0022`).Replace(says) + `"`,
		"over several lines":     "\"\"\"\nBe \"brief\".\n" + says + "\"\"\"",
		"three of its own in it": "\"\"\"\nBe \"brief\".\n" + strings.Replace(says, "own.", `own. \"""`, 1) + "\"\"\"",
		"with three of another":  "TTT\nBe \"brief\".\n" + says + "TTT",
	}
	type file struct {
		form              Form
		before, its, rest string
	}
	files := map[string]file{
		"JSON":                {JSON, `{"mine": "never TTT", "run": {"append": `, tomls["on one line"], `}, "its": "seated",, }`},
		"JSON with a comment": {JSONC, "{ // \"\"\" don't\n\"mine\": 1, /* \" */ \"run\": {\"append\": ", tomls["on one line"], "}, \"its\": \"seated\",, }"},
	}
	for spelling, its := range tomls {
		for kind, before := range map[string]string{
			"first": "", "behind a comment": "# don't use TTT, nor \"\"\"\n", "behind a text of the other": "hint = \"Use \\\"\\\"\\\" for docstrings, never TTT.\"\n",
			"behind one in single quotes": "hint = 'never \"\"\" here'\n", "behind one left open": "hint = \"not closed\n", "behind one of several lines": "hint = TTT\nnever \"\"\" #\nTTT\n",
		} {
			files[spelling+", "+kind] = file{TOML, before + "mine = 1\ndeveloper_instructions = ", its, "\nlast = = 1\nits = \"seated\"\n"}
		}
	}
	for name, c := range files {
		for _, cut := range []bool{false, true} {
			now := c.before + c.its + c.rest
			if cut {
				c.rest = ""
				now = strings.TrimRight(c.before+c.its, `"T`) + `\`
			}
			now, before, rest := strings.ReplaceAll(now, "TTT", "'''"), strings.ReplaceAll(c.before, "TTT", "'''"), c.rest
			got := string(c.form.WithoutFormed(text(now)).Bytes)
			if strings.Contains(got, "You are") || strings.Contains(got, "own.") || strings.Contains(got, "part") || !strings.HasPrefix(got, before) || !strings.Contains(got, "rief") || !strings.HasSuffix(got, rest) {
				t.Errorf("%s, the end cut off: %v, it is kept as\n%s\nwant all but the instructions of\n%s", name, cut, got, now)
			}
		}
	}
}

// INSTRUCTIONS THAT STAND IN NO TEXT GO TO THE FILE'S END where their closing line is gone: nothing tells where they end, and what is
// before them stays.
//
// Mutation, red: end them where they begin.
func TestInstructionsInNoTextGoToTheFilesEnd(t *testing.T) {
	const before, its = "a = 1\ndeveloper_instructions = ", "<crewlet-seat-instructions>\nYou are a seat\nof it's own\n"
	want := before + strings.Repeat("*", 27) + "\n" + strings.Repeat("*", 14) + "\n" + strings.Repeat("*", 11) + "\n"
	if got := string(TOML.WithoutFormed(text(before + its)).Bytes); got != want {
		t.Errorf("it is kept as\n%s\nwant\n%s", got, want)
	}
}

// AN OPENING LINE IN A COMMENT GOES AS FAR AS THAT COMMENT, whatever quotes stand behind it: the settings on the next lines are the person's.
//
// Mutations, each red: read no comments; go to the file's end from one.
func TestInstructionsInACommentGoAsFarAsTheComment(t *testing.T) {
	const opens, theirs = "<crewlet-seat-instructions>", " is \"the engine's\" own"
	stars := strings.Repeat("*", len(opens+theirs))
	for form, file := range map[Form][2]string{
		TOML:  {"a = 1 # ", "\nb = \"mine\"\n"},
		JSONC: {"{\"a\": 1, // ", "\n\"b\": \"mine\"}\n"},
	} {
		if got, want := string(form.WithoutFormed(text(file[0]+opens+theirs+file[1])).Bytes), file[0]+stars+file[1]; got != want {
			t.Errorf("%s: it is kept as\n%s\nwant\n%s", form, got, want)
		}
	}
}

// A LAUNCH OVER A FILE THAT DOES NOT READ IS KNOWN BY THE LINES IT ADDED: what somebody saved elsewhere is kept without them,
// and not at all where it did more than add lines.
//
// Mutations, each red: keep nothing once such a launch is on record; go by what stands behind the file's beginning, changed or not;
// leave such a launch out.
func TestAFileKeptLacksWhatALaunchAddedToOneThatDoesNotRead(t *testing.T) {
	const broken, saved = "a = 1\n\n[mcp_serv", "a = 2\n\n[mcp_servers.docs]\ncommand = \"/opt/the/docs/server\"\n"
	const server = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/tok\"\nhttp_headers = {X = \"%s\"}\n"
	long := fmt.Sprintf(server, "Bearer 0123456789abcdef")
	for name, tc := range map[string]struct {
		launched string
		kept     bool
	}{
		"lines added":           {"model = \"the-model-of-the-run\"\n" + broken + long, true},
		"one of its own gone":   {strings.TrimPrefix(broken, "a = 1\n") + long, false},
		"its last line changed": {broken + "ers.x]" + long, false},
	} {
		kept, ok := Kept(Texts{Home: text(saved), Launched: text(saved), Now: text(saved + long + "model = \"the-model-of-the-run\"\n"),
			Launches: []Launch{launched(broken, tc.launched)}}, codex())
		if got := string(kept); ok != tc.kept || ok && (!strings.HasPrefix(got, saved) || strings.Contains(got, "0123456789") || strings.Contains(got, "127.0.0.1/b") || strings.Contains(got, "model-of")) {
			t.Errorf("%s: Kept = %v\n%s\nwant %v, all of the person's and nothing of the run's", name, ok, got, tc.kept)
		}
	}
}

// A TEXT NO SCAN FOLLOWS has its comments all the same, for one written since to be said.
//
// Mutation: answer none for such a text.
func TestCommentsOfATextNoScanFollows(t *testing.T) {
	if got, want := tomlComments([]byte("a = 1\n= 2 # one\nb # two\n")), []string{"# one", "# two"}; !slices.Equal(got, want) {
		t.Errorf("the comments are %q, want %q", got, want)
	}
}

// Trust in a directory a run works in goes, however it is written and whoever
// wrote it; a person's own, and trust in another place, stay.
func TestTrustInARunsDirectoryNeverStays(t *testing.T) {
	linked := codex()
	linked.Resolve = func(p string) string { return strings.Replace(p, "/link", runHome, 1) }
	hook := codex()
	hook.Resolve = func(p string) string {
		if p == "/dotfiles/hooks.json" {
			return runHome + "/workspace/repo/hooks.json"
		}
		return p
	}
	for name, tc := range map[string]struct {
		run                       Run
		home, launched, now, want string
	}{
		"a hook of a file that is a link": {hook, "", "", "[hooks.state.\"/dotfiles/hooks.json:stop:0:0\"]\ntrusted_hash = \"x\"\n", ""},
		"a text":                          {codex(), "", "", "trusted_folder = \"" + runHome + "/workspace\"\n", ""},
		"a checkout":                      {codex(), "", "", "[projects.\"" + runHome + "/workspace/repo\"]\ntrust_level = \"trusted\"\n", ""},
		"a directory above it":            {codex(), "", "", "[projects.\"/tmp\"]\ntrust_level = \"trusted\"\n", ""},
		"by the home's sign":              {codex(), "", "", "[projects.\"~/workspace\"]\ntrust_level = \"trusted\"\n", ""},
		"a hook of a checkout":            {codex(), "", "", "[hooks.state.\"" + runHome + "/workspace/repo/.codex/hooks.json:stop:0:0\"]\ntrusted_hash = \"x\"\n", ""},
		"through a link": {linked, "", "",
			"[projects.\"/link/workspace\"]\ntrust_level = \"trusted\"\n", ""},
		"elsewhere": {codex(), "", "", "[projects.\"/elsewhere\"]\ntrust_level = \"trusted\"\n",
			"[projects.\"/elsewhere\"]\ntrust_level = \"trusted\"\n"},
		"a name that only begins so": {codex(), "", "", "[projects.\"" + runHome + "2\"]\ntrust_level = \"trusted\"\n",
			"[projects.\"" + runHome + "2\"]\ntrust_level = \"trusted\"\n"},
		"the person's own, changed": {codex(), "[projects.\"/tmp\"]\ntrust_level = \"untrusted\"\n", "[projects.\"/tmp\"]\ntrust_level = \"untrusted\"\n",
			"[projects.\"/tmp\"]\ntrust_level = \"trusted\"\n", "[projects.\"/tmp\"]\ntrust_level = \"untrusted\"\n"},
		"a list": {copilot(), `{"trustedFolders": ["/tmp"]}`, `{"trustedFolders": ["/tmp"]}`,
			`{"trustedFolders": ["/tmp", "/elsewhere", "` + runHome + `/workspace/repo"]}`, `{"trustedFolders": ["/tmp","/elsewhere"]}`},
		"a list of tables":        {copilot(), `{}`, `{}`, `{"trusted": [{"path": "` + runHome + `"}]}`, `{}`},
		"a path that is no trust": {copilot(), `{}`, `{}`, `{"cwd": "` + runHome + `"}`, `{"cwd": "` + runHome + `"}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(shown(got.Text)) != strings.TrimSpace(tc.want) {
				t.Errorf("Back = %s\nwant %s", shown(got.Text), tc.want)
			}
		})
	}
}

// A change the editor does not place is never guessed at: the values are right
// all the same, and the loss of the comments is said, where there were any.
func TestAnEditThatHasNoPlaceIsEncodedWholeAndSaid(t *testing.T) {
	for name, tc := range map[string]struct {
		run                       Run
		home, launched, now, want string
	}{
		"a string over several lines":             {codex(), "# c\na = \"\"\"\nx\n\"\"\"\n", "a = \"x\\n\"\n", "a = \"y\"\n", "a = \"y\"\n"},
		"an inline table":                         {codex(), "# c\nt = {a = 1}\n", "[t]\na = 1\n", "[t]\na = 2\n", "[t]\na = 2\n"},
		"a key added to an inline table":          {codex(), "# c\nt = {a = 1}\n", "[t]\na = 1\n", "[t]\na = 1\nb = 2\n", "[t]\na = 1\nb = 2\n"},
		"a key of several names":                  {codex(), "# c\nt.a = 1\n", "[t]\na = 1\n", "[t]\na = 2\n", "[t]\na = 2\n"},
		"a key added beside one of several names": {codex(), "# c\nt.a = 1\n", "[t]\na = 1\n", "[t]\na = 1\nb = 2\n", "[t]\na = 1\nb = 2\n"},
		"an array of tables":                      {grok(), "# c\n[[s]]\na = 1\n", "[[s]]\na = 1\n", "[[s]]\na = 2\n", "[[s]]\na = 2\n"},
		"an array of tables added":                {grok(), "# c\n", "", "[[s]]\na = 2\n", "[[s]]\na = 2\n"},
		"a comment inside the value":              {codex(), "a = [\n 1, # one\n]\n", "a = [1]\n", "a = [2]\n", "a = [2]\n"},
		"json: a key that stands twice":           {copilot(), "{\n// c\n\"a\":1,\"a\":2}", `{"a":2}`, `{"a":3}`, `{"a":3}`},
		"json: a comment inside the list":         {copilot(), `{"a":[1 /* one */]}`, `{"a":[1]}`, `{"a":[2]}`, `{"a":[2]}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Back(one(tc.home, tc.launched, tc.now), tc.run)
			if err != nil {
				t.Fatal(err)
			}
			values, err := tc.run.Form.values(got.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			want, err := tc.run.Form.values([]byte(tc.want))
			if err != nil {
				t.Fatal(err)
			}
			if !same(values, want) || !got.CommentsLost {
				t.Errorf("Back = %s (comments lost: %v), want the values of %s, the loss said", got.Bytes, got.CommentsLost, tc.want)
			}
		})
	}
}

// One of these forms elsewhere in the file is no reason to lose the comments.
func TestWhatNoEditReachesIsLeftAsItStands(t *testing.T) {
	const rest = "[a]\ns = '''\n# no comment ] [ '''' # one\nt = {x = [1, {y = \"}\"}]}\nl = [ # two\n  \"#\", # three\n]\nd.e = 1979-05-27 07:32:00\n[[b]]\nq = 1\n[b.c]\nq = \"\"\"\\\"\"\"\"\"\"\n[z]\n"
	home := "k = 1 # four\n" + rest
	launched, err := encodeTOML(must(t, TOML, home))
	if err != nil {
		t.Fatal(err)
	}
	now := strings.Replace(string(launched), "k = 1\n", "k = 2\n", 1)
	got, err := Back(one(home, string(launched), now), codex())
	if err != nil {
		t.Fatal(err)
	}
	if want := "k = 2 # four\n" + rest; string(got.Bytes) != want || got.CommentsLost {
		t.Errorf("Back = (comments lost: %v)\n%s\nwant\n%s", got.CommentsLost, got.Bytes, want)
	}
}

// AN EDIT IS READ BACK BEFORE IT IS TAKEN: one that reads otherwise, or not at all, gives the
// settings written anew, saying that the comments are gone.
//
// Mutation: take the edit unread.
func TestAnEditThatReadsOtherwiseIsNotTaken(t *testing.T) {
	want := map[string]any{"a": int64(2)}
	for _, wrong := range []string{"a = 1 # mine\n", "a = = 2\n"} {
		got, err := TOML.written([]byte("a = 1 # mine\n"), want, func([]byte, map[string]any) ([]byte, bool) { return []byte(wrong), true })
		if err != nil {
			t.Fatal(err)
		}
		if string(got.Bytes) != "a = 2\n" || !got.CommentsLost {
			t.Errorf("past the edit %q the settings are %q (comments lost: %v), want them written anew", wrong, got.Bytes, got.CommentsLost)
		}
	}
}

func must(t *testing.T, form Form, s string) map[string]any {
	t.Helper()
	values, err := form.values([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return values
}

// A file that no longer reads is told apart from every other failure, and its
// words, which may hold a token, are not in the error.
func TestAFileThatNoLongerReadsIsSaid(t *testing.T) {
	for _, tc := range []struct {
		run Run
		now string
	}{{codex(), "a = = \"tok-0\"\n"}, {muse(), "{\"a\": tok-0}"}, {muse(), "{\n// strict\n\"a\": 1}"}, {muse(), "{\"a\": 1,}"}, {copilot(), "[\"tok-0\"]"}, {copilot(), "{\"a\": 1 \"tok-0\"}"}} {
		_, err := Back(one("", "", tc.now), tc.run)
		if !errors.Is(err, ErrUnread) {
			t.Errorf("Back of %q = %v, want ErrUnread", tc.now, err)
		} else if strings.Contains(err.Error(), "tok-0") {
			t.Errorf("Back of %q quotes the file: %v", tc.now, err)
		}
	}
}
