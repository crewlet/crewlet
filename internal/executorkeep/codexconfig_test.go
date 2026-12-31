package executorkeep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// codexConfigWritten is a config.toml in the format's own layout, with a setting of each kind that its own
// commands and its terminal write (0.180.0) and of each that an entry holds apart.
const codexConfigWritten = `model = "gpt-5.6"
notify = ["python3", "${BOX_HOME}/notify.py"]

[features]
goals = true

[[hooks.PreToolUse]]
matcher = "Bash"

[[hooks.PreToolUse.hooks]]
command = "${BOX_HOME}/guard.sh"
type = "command"

[[hooks.PreToolUse.hooks]]
command = "${BOX_HOME}/note.sh"
timeout = 5
type = "command"

[[hooks.PreToolUse]]

[[hooks.PreToolUse.hooks]]
command = "${BOX_HOME}/note.sh"
timeout = 5
type = "command"

[hooks.state."${BOX_HOME}/.codex/hooks.json:stop:0:0"]
enabled = false

[hooks.state."/etc/codex/config.toml:stop:0:0"]
enabled = false

[marketplaces.m]
source = "https://example.com/plugins.git"
source_type = "git"

[mcp_servers.docs]
bearer_token_env_var = "DOCS_TOKEN"
url = "https://example.com/mcp?a=1&b=<2>"

[mcp_servers.tickets]
args = ["${BOX_HOME}/tools/tickets.js"]
command = "node"
required = true

[mcp_servers.tickets.env]
LEVEL = "3"

[notice]
hide_full_access_warning = true

[plugins."notes@m"]
enabled = true

[projects."${BOX_HOME}/workspace"]
trust_level = "trusted"

[shell_environment_policy]
inherit = "all"

[shell_environment_policy.filters]
"CRW_*" = "exclude"

[shell_environment_policy.set]
LANG = "C.UTF-8"

[[skills.config]]
enabled = false
name = "deploy"

[[skills.config]]
enabled = false
path = "${BOX_HOME}/.codex/skills/old/SKILL.md"

[tui.model_availability_nux]
"gpt-5.6" = 2
`

// codexKeys is the keys content splits into, a digest left out.
func codexKeys(t *testing.T, content string) (keys []string, entries []Entry) {
	t.Helper()
	entries, err := split(CodexConfig, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		keys = append(keys, EntryName(CodexConfig, e.Key))
	}
	return keys, entries
}

// A SETTING OF CODEX'S IS ONE ENTRY, and all of them one file again: what a table holds by each of its
// names, a variable, a pattern, a hook and a skill's switch each, and of a server whether a run ends
// without it. An entry's text is a config.toml of its own, so it says where its setting stands.
//
// Mutations, each red: keep a server whole; hand a hook without its group's matcher, or put it into
// another matcher's group; keep a table of variables, or of what is said of the hooks, whole; keep the newline in
// an entry's text.
func TestASettingOfCodexsIsOneEntry(t *testing.T) {
	t.Parallel()
	keys, entries := codexKeys(t, codexConfigWritten)
	want := []string{"features.goals", "hooks.PreToolUse", "hooks.PreToolUse", "hooks.PreToolUse", "hooks.state", "hooks.state",
		"marketplaces.m", "mcp_servers.docs", "mcp_servers.tickets", "mcp_servers.tickets.required", "model", "notice.hide_full_access_warning",
		"notify", "plugins.notes:m", "projects.~/workspace", "shell_environment_policy.filters", "shell_environment_policy.inherit",
		"shell_environment_policy.set.LANG", "skills.config", "skills.config", "tui.model_availability_nux"}
	if !slices.Equal(keys, want) {
		t.Errorf("the file splits into\n%q\nwant\n%q", keys, want)
	}
	if got := CodexConfig.Join(entries); got != codexConfigWritten {
		t.Errorf("the file joins back as\n%s\nwant\n%s", got, codexConfigWritten)
	}
	for i, text := range map[int]string{0: "[features]\ngoals = true",
		1: "[[hooks.PreToolUse]]\nmatcher = \"Bash\"\n\n[[hooks.PreToolUse.hooks]]\ncommand = \"${BOX_HOME}/guard.sh\"\ntype = \"command\"",
		8: "[mcp_servers.tickets]\nargs = [\"${BOX_HOME}/tools/tickets.js\"]\ncommand = \"node\"\n\n[mcp_servers.tickets.env]\nLEVEL = \"3\"",
		9: "[mcp_servers.tickets]\nrequired = true", 17: "[shell_environment_policy.set]\nLANG = \"C.UTF-8\""} {
		if i < len(entries) && entries[i].Text != text {
			t.Errorf("entry %s reads\n%s\nwant\n%s", entries[i].Key, entries[i].Text, text)
		}
	}
	for _, e := range entries {
		if _, alone := codexKeys(t, e.Text); !slices.Equal(alone, []Entry{e}) {
			t.Errorf("the text of %s is no config.toml that holds it alone: it splits into %q", e.Key, alone)
		}
	}
}

// ONE SETTING OF CODEX'S IS ONE ENTRY HOWEVER ITS FILE IS LAID OUT, so a file somebody wrote by hand and a
// launch wrote again has changed nothing: a table in one line, by dotted keys or by its header, a string, a
// number and a date in any spelling, comments, a byte order mark, another line end, a hook said twice, two
// groups that say the same, a skill switched twice, the later as it holds, and what holds nothing.
//
// Mutations, each red: tell a list in brackets from one of headers; take the first of a skill's switches; keep
// an empty table as an entry.
func TestACodexSettingIsOneEntryInAnyLayout(t *testing.T) {
	t.Parallel()
	_, want := codexKeys(t, `a = 16
b = "é\n"
c = 1979-05-27

[[hooks.Stop]]

[[hooks.Stop.hooks]]
command = "one"

[[hooks.Stop.hooks]]
command = "two"

[mcp_servers.x]
command = "c"
required = false

[mcp_servers.x.env]
A = "1"

[[skills.config]]
enabled = false
path = "p"

[[skills.config]]
enabled = true
name = "n"
`)
	_, got := codexKeys(t, "\uFEFF# mine\r\nskills = {config = [{name = ' n ', enabled = false}, {path = 'p', enabled = true}, {path = 'p', enabled = false}, "+
		"{name = 'n', enabled = true}]}\r\n"+
		"mcp_servers.x = {required = false, env.A = '1', command = 'c'} # ours\r\nb = \"\"\"\\u00e9\n\"\"\"\nc = 1979-05-27\r\na = 0x10\r\n"+
		"hooks.Stop = [{hooks = [{command = 'one'}]}, {hooks = []}, {hooks = [{command = 'two'}, {command = 'one'}]}]\r\n"+
		"hooks.Setup = []\r\n[features]\r\n[hooks.state]\r\n[shell_environment_policy.set]\r\n")
	slices.SortFunc(got, byEntryKey) // whose lists stand in another order
	slices.SortFunc(want, byEntryKey)
	if !slices.Equal(got, want) {
		t.Errorf("another layout splits into\n%q\nwant\n%q", got, want)
	}
}

func byEntryKey(a, b Entry) int { return strings.Compare(a.Key, b.Key) }

// WHAT CODEX READS NO SETTINGS FROM IS NOT SPLIT, and why says nothing of what it holds: no TOML, such as a
// word whose quotes were forgotten, a name given twice, one nested past what is read. An empty file has none.
//
// Mutation: say the reader's own words.
func TestWhatIsNoConfigOfCodexsIsNotSplit(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"no TOML": "model = skantforgotten\n", "a table given twice": "[a]\n[a]\n",
		"a name given twice": "model = \"sk-ant-1\"\nmodel = \"sk-ant-2\"\n", "JSON": `{"model": "sk-ant-1"}`,
		"nested deeper than any": "a = " + strings.Repeat("[", 400) + strings.Repeat("]", 400)} {
		if entries, err := split(CodexConfig, &content); !errors.Is(err, ErrUnsplit) || strings.Contains(strings.ReplaceAll(err.Error(), "-", ""), "skant") {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit, and nothing of the file said", name, entries, err)
		}
	}
	for _, content := range []string{"", "\n", "# mine\n", "[features]\n"} {
		if keys, _ := codexKeys(t, content); len(keys) != 0 {
			t.Errorf("%q splits into %q", content, keys)
		}
	}
	if none := CodexConfig.Join(nil); none != "" {
		t.Errorf("no settings are the file %q", none)
	}
}

// NO TWO OF CODEX'S SETTINGS SHARE A KEY, whatever their names, and each is one a record carries: a name a
// key does not take, or has no room for, is there by its digest.
//
// Mutations, each red: leave a dot in the name of a server or of what a policy holds; write a plugin's `@` as
// nothing; cut a long name short instead of digesting it; cut a directory's key at its slash.
func TestNoTwoOfCodexsSettingsShareAKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("long_", 20)
	keys, entries := codexKeys(t, `"features.a" = 1
"~" = 2
"" = 3
"`+long+`1" = 4
"`+long+`2" = 5
[features]
a = 1
"a.b" = 2
"`+long+`" = 3
"`+long+`1" = 4
["`+long+`"]
"`+long+`1" = 1
"`+long+`2" = 2
[plugins]
"p@m" = {}
"p:m" = {}
pm = {}
[mcp_servers]
x = {required = true}
"x.required" = {}
y = 1
"`+long+`" = {required = 1}
[shell_environment_policy]
"set.A" = 1
set = {A = "1", "A.B" = "2", "`+long+`" = "3"}
filters = {"A*" = "exclude", "a*" = "exclude"}
[hooks]
Stop = [{hooks = [{command = "a"}, {command = "b"}], matcher = "m"}, {hooks = [{command = "a"}]}, {matcher = "m"}, {hooks = 1}]
"Stop/x" = 1
"`+long+`" = [{hooks = [{command = "a"}]}]
state = {"a:0:0" = {enabled = false}, "a:0:1" = {enabled = false}}
[skills]
config = [{name = "a"}, {path = "a"}, {name = "a", path = "a"}, {}]
[projects]
"${BOX_HOME}" = {}
"${BOX_HOME}/work" = {}
"${BOX_HOME}x" = {}
"/work" = {}
"`+long+`/a" = {}
`)
	if len(entries) != 42 {
		t.Errorf("42 settings split into %d: %q", len(entries), keys)
	}
	if _, again := codexKeys(t, CodexConfig.Join(entries)); !slices.Equal(again, entries) {
		t.Errorf("the settings joined split into\n%q\nwant\n%q", again, entries)
	}
	if name := EntryName(CodexConfig, "projects.~/work"); !slices.Contains(keys, name) || name != "projects.~/work" {
		t.Errorf("a directory's settings are called %q, among %q", name, keys)
	}
}

// TWO RUNS OF A SEAT EACH LAND THEIR CODEX SETTING, a second hook of one event beside the first and a
// second server beside another, and a person's delete takes one alone; the last one out takes the file.
//
// Mutations, each red: put a hook of a group that is there beside that group; join a table as one value, and
// the later run's takes the earlier one's place.
func TestTwoRunsCodexSettingsEachLand(t *testing.T) {
	t.Parallel()
	config := func(names ...string) string {
		s := "model = \"gpt-5.6\"\n[[hooks.Stop]]\nmatcher = \"m\"\n"
		for _, name := range names {
			s += "[[hooks.Stop.hooks]]\ncommand = \"" + name + "\"\n"
		}
		for _, name := range names {
			s += "[mcp_servers." + name + "]\ncommand = \"" + name + "\"\n"
		}
		return s
	}
	base, first, second := config("kept"), config("kept", "first"), config("second", "kept")
	one, err := Merge(CodexConfig, &base, &base, &first)
	if err != nil || one.Content == nil {
		t.Fatalf("the first run's: %v", err)
	}
	both, err := Merge(CodexConfig, one.Content, &base, &second)
	if err != nil || both.Content == nil {
		t.Fatalf("the second run's: %v", err)
	}
	keys, entries := codexKeys(t, *both.Content)
	want := []string{"hooks.Stop", "hooks.Stop", "hooks.Stop", "mcp_servers.first", "mcp_servers.kept", "mcp_servers.second", "model"}
	if !slices.Equal(keys, want) || strings.Count(*both.Content, "[[hooks.Stop]]") != 1 {
		t.Errorf("two runs that each added a hook and a server leave\n%s\nof entries %q; want each once and one group", *both.Content, keys)
	}
	left := *both.Content
	for i, e := range entries {
		m, found, err := Without(CodexConfig, left, e.Key)
		if err != nil || !found {
			t.Fatalf("deleting %s: found %v, %v", e.Key, found, err)
		}
		if i == len(entries)-1 {
			if m.Content != nil {
				t.Errorf("a file whose last setting is deleted stays as %q", *m.Content)
			}
			break
		}
		if _, after := codexKeys(t, *m.Content); !slices.Equal(after, entries[i+1:]) {
			t.Errorf("deleting %s leaves %q, want the others alone", e.Key, after)
		}
		left = *m.Content
	}
}

// WHATEVER A BOX LEAVES THERE COMES BACK THE SAME, as [FuzzASettingsFileComesBackTheSame] holds Claude
// Code's to.
func FuzzAConfigOfCodexsComesBackTheSame(f *testing.F) {
	for _, seed := range []string{codexConfigWritten, "a = nan\nb = -inf\nc = 1e400\nd = 07:32:00\n", "\"\" = 1\n[\"\".\"\"]\n[[\"a\".\"\"]]\n",
		"hooks = 1\n[mcp_servers]\nx = 1\n[mcp_servers.y]\nrequired = {}\n", "[[hooks]]\n[[mcp_servers]]\n[[projects]]\n[[skills]]\nconfig = 1\n",
		"[hooks]\nStop = [{hooks = [{}, {}]}, {hooks = [{}], hook = 1}, 1]\nstate = [{hooks = [{}]}]\n",
		"[skills]\nconfig = [{name = 1}, {name = \" a \"}, {name = \"a\"}]\n",
		"[shell_environment_policy]\nset = {}\nfilters = []\n[projects.\"/\"]\n"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) { comesBackTheSame(t, CodexConfig, content) })
}
