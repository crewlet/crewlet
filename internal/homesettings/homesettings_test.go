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
// Mutations, each red: blank whole texts alone; blank the home's own too; keep one whose token is
// written with an escape.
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
	for name, l := range map[string]string{"a token written with an escape": fmt.Sprintf(launched, "Bearer 0123456789\\u00e9"),
		"a launch that does not read": "a = = 1"} {
		if kept, ok := Kept(Texts{Home: text(home), Now: text(l + "= ="), Launched: text(l)}, codex()); ok {
			t.Errorf("%s: Kept = %s, want none", name, kept)
		}
	}
}

// A VALUE WITH A SIGN A FILE MAY ESCAPE is found as it reads where the file kept escapes none, so that file is kept
// without it; where one is escaped, or the value has a sign that must be, none is kept.
//
// Mutations, each red: take each such sign for escaped; look for no escape; leave out one way of writing it.
func TestAValueAFileMayEscapeIsStarredWhereItEscapesNone(t *testing.T) {
	const key, address = "made/up+key/0123456789", "https://docs.example.com/a?b=<c>&d=1"
	for harness, form := range map[string]struct{ home, server, typo string }{
		"codex":     {"mine = 1\n", "[%s.docs.env]\nKEY = \"%s\"\nAT = \"%s\"\n", "own = = 2\n"},
		"muse-code": {"{\"mine\": 1}", "{\"mine\": 1, \"%s\": {\"docs\": {\"env\": {\"KEY\": \"%s\", \"AT\": \"%s\"}}}}", ", \"own\": : 2}"},
	} {
		run := known(harness)
		launched := func(key string) string {
			wrote := fmt.Sprintf(form.server, run.Servers, key, address)
			if run.Form == TOML {
				wrote = form.home + wrote
			}
			return wrote
		}
		wrote := launched(key)
		kept, ok := Kept(Texts{Home: text(form.home), Launched: text(wrote), Now: text(wrote + form.typo)}, run)
		if got := string(kept); !ok || !strings.HasSuffix(got, form.typo) || !strings.Contains(got, "mine") || strings.Contains(got, "made/up") ||
			strings.Contains(got, "6789") || strings.Contains(got, "example.com") || strings.Contains(got, "d=1") {
			t.Errorf("%s, no escape: Kept = %v\n%s\nwant it without the server's values", harness, ok, got)
		}
		for name, now := range map[string]string{
			"a slash behind a backslash": strings.ReplaceAll(wrote, "made/up+key/", `made\/up+key\/`),
			"four digits":                strings.ReplaceAll(wrote, "made/up+key/", `made\u002fup+key\u002f`),
			"eight digits":               strings.ReplaceAll(wrote, "made/up+key/", `made\U0000002Fup+key\U0000002F`),
			"two digits":                 strings.ReplaceAll(wrote, "made/up+key/", `made\x2fup+key\x2f`),
			"another sign":               strings.ReplaceAll(wrote, "&d", `\u0026d`),
		} {
			if kept, ok := Kept(Texts{Home: text(form.home), Launched: text(wrote), Now: text(now + form.typo)}, run); ok {
				t.Errorf("%s, %s: Kept = %s, want none", harness, name, kept)
			}
		}
		for name, key := range map[string]string{"a quote": `made\"up-key-0123456789`, "a backslash": `made\\up-key-0123456789`} {
			odd := launched(key)
			if kept, ok := Kept(Texts{Home: text(form.home), Launched: text(odd), Now: text(odd + form.typo)}, run); ok {
				t.Errorf("%s, %s: Kept = %s, want none", harness, name, kept)
			}
		}
	}
}

// A SHORT VALUE OF THE RUN'S IS FOUND BY ITS QUOTES OR BY ITS KEY, one of which a typo leaves, and so no more of it is kept than of a
// long one; what the person has under the same key, or with the same word in it, stays, and so does what stands behind it on one line.
//
// Mutations, each red: look by quotes alone; look by the key alone; end the value at a quote typed into it, or before a space in it; star what the home has under
// the key, or in a longer text; take a value of one letter for the run's at the end of another; look for one in a list; star a table
// by the key's name.
func TestAShortValueIsStarredByItsQuotesOrItsKey(t *testing.T) {
	type damage struct{ now, want string }
	for harness, form := range map[string]struct {
		home, launched, now string
		cases               map[string]damage
	}{
		"codex": {
			home:     "own = \"more info\"\n[%[1]s.mine.env]\nLOG_LEVEL = \"debug\"\n",
			launched: "own = \"more info\"\n[%[1]s.mine.env]\nLOG_LEVEL = \"debug\"\n[%[1]s.docs.env]\nLOG_LEVEL = \"info\"\n",
			now:      "own = \"more info\"\nk1 = = 1\n[%[1]s.mine.env]\nLOG_LEVEL = \"debug\"\n[%[1]s.docs.env]\n%[2]sk2 = 2\n",
			cases: map[string]damage{
				"as it was":            {"LOG_LEVEL = \"info\"\n", "LOG_LEVEL = \"****\"\n"},
				"no quote behind it":   {"LOG_LEVEL = \"info\n", "LOG_LEVEL = \"****\n"},
				"no quote before it":   {"LOG_LEVEL = info\"\n", "LOG_LEVEL = ****\"\n"},
				"no quotes":            {"LOG_LEVEL = info\n", "LOG_LEVEL = ****\n"},
				"a letter more":        {"LOG_LEVEL = \"inxfo\"\n", "LOG_LEVEL = \"*****\"\n"},
				"a letter less":        {"LOG_LEVEL = \"ino\"\n", "LOG_LEVEL = \"***\"\n"},
				"a quote typed in":     {"LOG_LEVEL = \"in\"fo\"\n", "LOG_LEVEL = \"**\"**\"\n"},
				"a quote for a letter": {"LOG_LEVEL = \"i\"fo\"\n", "LOG_LEVEL = \"*\"**\"\n"},
				"a line's end in it":   {"LOG_LEVEL = \"in\r\n  fo\"\n", "LOG_LEVEL = \"**\r\n  **\"\n"},
				"the key misspelt":     {"LOG_LEVXEL = \"info\"\n", "LOG_LEVXEL = \"****\"\n"},
				"no key, one quote":    {"LOG_info\"\n", "LOG_****\"\n"},
			}},
		"muse-code": {
			home:     "{\"own\": \"more info\", \"%[1]s\": {\"mine\": {\"env\": {\"LOG_LEVEL\": \"debug\"}}}}",
			launched: "{\"own\": \"more info\", \"%[1]s\": {\"mine\": {\"env\": {\"LOG_LEVEL\": \"debug\"}}, \"docs\": {\"env\": {\"LOG_LEVEL\": \"info\"}}}}",
			now:      "{\"own\": \"more info\", \"k1\": : 1, \"%[1]s\": {\"mine\": {\"env\": {\"LOG_LEVEL\": \"debug\"}}, \"docs\": {\"env\": {%[2]s}}}, \"k2\": 2}",
			cases: map[string]damage{
				"as it was":            {"\"LOG_LEVEL\": \"info\"", "\"LOG_LEVEL\": \"****\""},
				"no quote behind it":   {"\"LOG_LEVEL\": \"info", "\"LOG_LEVEL\": \"****"},
				"no quote before it":   {"\"LOG_LEVEL\": info\"", "\"LOG_LEVEL\": ****\""},
				"a letter more":        {"\"LOG_LEVEL\": \"inxfo\"", "\"LOG_LEVEL\": \"*****\""},
				"a letter less":        {"\"LOG_LEVEL\": \"ino\"", "\"LOG_LEVEL\": \"***\""},
				"a quote typed in":     {"\"LOG_LEVEL\": \"in\"fo\"", "\"LOG_LEVEL\": \"**\"**\""},
				"a line's end in it":   {"\"LOG_LEVEL\": \"in\nfo\"", "\"LOG_LEVEL\": \"**\n**\""},
				"the key misspelt":     {"\"LOG_LEVXEL\": \"info\"", "\"LOG_LEVXEL\": \"****\""},
				"no quote at the key":  {"\"LOG_LEVEL: \"inxfo\"", "\"LOG_LEVEL: \"*****\""},
				"a quote for a letter": {"\"LOG_LEVEL\": \"i\"fo\"", "\"LOG_LEVEL\": \"*\"**\""},
			}},
	} {
		run := known(harness)
		home, wrote := fmt.Sprintf(form.home, run.Servers), fmt.Sprintf(form.launched, run.Servers)
		kept := func(now string) (string, bool) {
			kept, ok := Kept(Texts{Home: text(home), Launched: text(wrote), Now: text(now)}, run)
			return string(kept), ok
		}
		for name, c := range form.cases {
			want := fmt.Sprintf(form.now, run.Servers, c.want)
			if name == "no quote behind it" && run.Form != TOML { // up to the next quote, for want of its own
				want = strings.Replace(want, c.want+"}}}, ", c.want+strings.Repeat("*", len("}}}, ")), 1)
			}
			if got, ok := kept(fmt.Sprintf(form.now, run.Servers, c.now)); !ok || got != want {
				t.Errorf("%s, %s: Kept = %v\n%s\nwant\n%s", harness, name, ok, got, want)
			}
		}
		// A SAVE CUT SHORT within the value.
		at := strings.LastIndex(wrote, "info")
		if got, ok := kept(wrote[:at+2]); !ok || got != wrote[:at]+"**" {
			t.Errorf("%s, cut short: Kept = %v\n%s\nwant\n%s", harness, ok, got, wrote[:at]+"**")
		}
	}
	const home = "own = 1\n"
	short := home + "[mcp_servers.docs.env]\nDEBUG = \"1\"\n"
	now := "own = 1\nk1 = = \"v1\"\n[mcp_servers.docs.env]\nDEBUG = \"1\"\n"
	if got, ok := Kept(Texts{Home: text(home), Launched: text(short), Now: text(now)}, codex()); !ok || string(got) != strings.Replace(now, `"1"`, `"*"`, 1) {
		t.Errorf("one letter: Kept = %v\n%s\nwant the server's alone starred", ok, got)
	}
	// A SPACE IN THE VALUE, and what doesn't belong there typed over the letter before it.
	for harness, form := range map[string]string{"codex": "[%s.docs.env]\nTOKEN = \"%s\"\nown = %s1\n", "muse-code": "{\"%s\": {\"docs\": {\"env\": {\"TOKEN\": \"%s\"}}}, \"own\": %s1}"} {
		run, home := known(harness), "{}"
		if run.Form == TOML {
			home = ""
		}
		for now, want := range map[string]string{`Beare" 0123`: `*****" ****`, "Beare\n 0123": "*****\n ****", `Bearer" 0123`: `******" ****`, `Bearer "0123`: `*******"****`} {
			got, ok := Kept(Texts{Home: text(home), Launched: text(fmt.Sprintf(form, run.Servers, "Bearer 0123", "")), Now: text(fmt.Sprintf(form, run.Servers, now, "= "))}, run)
			if want = fmt.Sprintf(form, run.Servers, want, "= "); !ok || string(got) != want {
				t.Errorf("%s, a space in it: Kept = %v\n%s\nwant\n%s", harness, ok, got, want)
			}
		}
	}
	const line = "{\"own\": 1, \"%s\": {\"docs\": {\"env\": {\"LOG_LEVEL\": \"%s\"}}}%s}"
	run, tables := known("muse-code"), ", \"LOG_LEVEL\": {k1: 1, k2: 2}, \"LOG_LEVEL\": [1, 2], \"k3\": : 3"
	if got, ok := Kept(Texts{Home: text("{\"own\": 1}"), Launched: text(fmt.Sprintf(line, run.Servers, "info", "")), Now: text(fmt.Sprintf(line, run.Servers, "info", tables))}, run); !ok ||
		string(got) != fmt.Sprintf(line, run.Servers, "****", tables) {
		t.Errorf("a table by the key's name: Kept = %v\n%s\nwant all but the server's value", ok, got)
	}
	list := home + "[mcp_servers.docs]\nenabled_tools = [\"info\"]\n"
	if got, ok := Kept(Texts{Home: text(home), Launched: text(list), Now: text(list + "k1 = = 1\n")}, codex()); ok {
		t.Errorf("one in a list: Kept = %s, want none", got)
	}
}

// A LAUNCH OVER A FILE THAT DOES NOT READ IS KNOWN BY THE LINES IT ADDED: what somebody saved elsewhere is kept without them,
// and not at all where it did more than add lines, or its token is written too oddly to be found.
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
		"a short token":         {"model = \"the-model-of-the-run\"\n" + broken + fmt.Sprintf(server, "0123"), true},
		"a short one escaped":   {broken + fmt.Sprintf(server, `0\\123`), false},
		"its last line changed": {broken + "ers.x]" + long, false},
	} {
		kept, ok := Kept(Texts{Home: text(saved), Launched: text(saved), Now: text(saved + long + "model = \"the-model-of-the-run\"\n"),
			Launches: []Launch{launched(broken, tc.launched)}}, codex())
		if got := string(kept); ok != tc.kept || ok && (!strings.HasPrefix(got, saved) || strings.Contains(got, "0123456789") || strings.Contains(got, "127.0.0.1/b") || strings.Contains(got, "model-of")) {
			t.Errorf("%s: Kept = %v\n%s\nwant %v, all of the person's and nothing of the run's", name, ok, got, tc.kept)
		}
	}
}

// A COMMENT GOES WHERE IT STANDS and nowhere else: one that another begins with takes nothing of that other's, which goes by itself, and a
// value it is found in stays. One inside a list goes as well.
//
// Mutations, each red: put stars where a comment's text is first found; count no line before one in a text the scan can't follow;
// look for a value of several lines whole alone, or for a line of one with its line's end.
func TestACommentIsStarredOutWhereItStands(t *testing.T) {
	const (
		key    = "made-up-key-0001"
		bridge = "http://127.0.0.1:4100/mcp/crewlet_rt1.gone"
	)
	for name, c := range map[string]struct {
		form             Form
		home, left, text string
		want             string
	}{
		"TOML": {TOML, "own = 1\n", "",
			"own = \"a#b\"\n#\n# [mcp_servers.tool.env]\n# TOOL = \"" + key + "\"\nlist = [ # " + key + "\n1]\n[mcp_servers.crewlet]\nurl = \"" + bridge + "\"\n",
			"own = \"a#b\"\n# S\n# S\n# S\nlist = [ # S\n1]\n[mcp_servers.crewlet]\nurl = \"S\"\n"},
		"JSON": {JSONC, "{}", "",
			"{\n//\n// \"TOOL\": \"" + key + "\"\n\"at\": \"https://example.com\", /**/\n\"mcp_servers\": {\"crewlet\": {\"url\": \"" + bridge + "\"}}}\n",
			"{\n/* S */\n/* S */\n\"at\": \"https://example.com\", /* S */\n\"mcp_servers\": {\"crewlet\": {\"url\": \"S\"}}}\n"},
		"one begins another": {TOML, "own = 1\n", "[mcp_servers.tool.env]\nTOOL = \"" + key + "\"\nPIN = \"" + key + "-and-more\"\n",
			"own = 1\n# " + key + "\n# " + key + "-and-more\n# mine\n", "own = 1\n# S\n# S\n# mine\n"},
		"a line of a value from Windows": {TOML, "own = 1\n", "[mcp_servers.tool.env]\nTOOL = \"-----BEGIN\\r\\n" + key + "\\r\\n-----END\"\n",
			"own = 1\r\n# " + key + "\r\n# mine\r\n", "own = 1\r\n# S\r\n# mine\r\n"},
		"a line of a value": {TOML, "own = 1\n", "[mcp_servers.tool.env]\nTOOL = \"-----BEGIN\\n" + key + "\\n-----END\"\n",
			"own = 1\n# TOOL = '''-----BEGIN\n# " + key + "\n# mine\n", "own = 1\n# TOOL = '''-----BEGIN\n# S\n# mine\n"},
	} {
		run := Run{Form: c.form, Servers: "mcp_servers"}
		u := Unplaced{Home: Text{Bytes: []byte(c.home), Exists: true}}
		if c.left != "" {
			u.Left = []Text{{Bytes: []byte(c.left), Exists: true}}
		}
		text := Text{Bytes: []byte(c.text), Exists: true}
		got, some, err := run.Starred(text, text, u)
		if want := strings.ReplaceAll(c.want, "S", starred); err != nil || !some || string(got.Bytes) != want {
			t.Errorf("%s: it answered %v (%v) and left\n%s\nwant\n%s", name, some, err, got.Bytes, want)
		}
	}
	const unscanned = "a = 1\n= 2 # one\nb # two\n"
	for i, want := range []string{"# one", "# two"} {
		if c := tomlComments([]byte(unscanned)); len(c) != 2 || c[i].text != want || !strings.HasPrefix(unscanned[c[i].at:], want) {
			t.Errorf("of a text no scan follows the comments are %v, want %q where it stands", c, want)
		}
	}
}

// NOTHING OF A VALUE STAYS in a text that doesn't read, however it is written there, a line in the middle of one that looks like a name
// and its value included. The names stay, those after it too.
//
// Mutations, each red: count no threefold quote; count no quote left open; let nothing end what a quote left open; keep a number's line
// after one; take a quote in a comment for one left open.
func TestOfATextThatDoesNotReadTheNamesAloneStay(t *testing.T) {
	const s = starred
	for name, c := range map[string]struct{ text, want string }{
		"a line each":            {"a = 1\nb = \"x\" # y\r\n[t.u]\n  c = [1, \"x\"]\nd = {\n", "a = " + s + "\nb = " + s + "\r\n[t.u]\n  c = " + s + "\nd = " + s + "\n"},
		"cut short":              {"[t]\na = \"xy", "[t]\na = " + s},
		"three quotes":           {"a = \"\"\"\nQUJD=rest\nPIN=1234\nX=\"y\"\n[QUJD]\n\"\"\"\n[t]\nb = 1\n", "a = " + s + "\n" + strings.Repeat(s+"\n", 5) + "[t]\nb = " + s + "\n"},
		"a quote left open":      {"a = \"QUJD\nQUJD=rest\nPIN=1234\nQUJD\"\nb = \"x\"\nc = 1\n", "a = " + s + "\n" + strings.Repeat(s+"\n", 3) + "b = " + s + "\nc = " + s + "\n"},
		"an apostrophe":          {"# don't\na = 1\nb = \"don't\"\nc = true\n", s + "\na = " + s + "\nb = " + s + "\nc = " + s + "\n"},
		"JSON":                   {"{\n  \"a\": {\n    \"b\": \"x\\\"y\",\n    \"c\": 1,\n  },\n", "{\n  \"a\": " + s + "\n    \"b\": " + s + "\n    \"c\": " + s + "\n  },\n"},
		"a list on its own line": {"a = [\n[\"x-4711\"],\n]\n", "a = " + s + "\n" + s + "\n]\n"},
		"a value with no quotes": {"a = x-4711\nPIN: 47 11\n", s + "\n" + s + "\n"},
	} {
		if got := string(namesAlone([]byte(c.text))); got != c.want {
			t.Errorf("%s: it left\n%s\nwant\n%s", name, got, c.want)
		}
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
