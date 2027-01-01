package executorkeep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// qwenSettingsWritten is a settings.json as Qwen Code 0.35.1 lays one out, but for the newline at its end, holding
// what its own commands wrote there (`mcp add`, `hooks disable`) and every kind of setting it has.
const qwenSettingsWritten = `{
  "$version": 4,
  "ui": {
    "theme": "Default",
    "hideTips": true
  },
  "mcpServers": {
    "srv": {
      "command": "true",
      "args": [
        "a"
      ]
    },
    "web": {
      "httpUrl": "https://example.com/mcp",
      "headers": {
        "X-A": "b"
      }
    }
  },
  "mcp": {
    "allowed": [
      "srv",
      "web"
    ],
    "excluded": [
      "old"
    ]
  },
  "permissions": {
    "allow": [
      "Bash(npm test *)",
      "Read(~/notes/**)"
    ],
    "autoMode": {
      "hints": {
        "allow": [
          "tests"
        ]
      }
    }
  },
  "hooks": {
    "PostToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "name": "mine",
            "command": "~/.qwen/hooks/format.sh"
          },
          {
            "type": "command",
            "command": "true",
            "timeout": 1.5
          }
        ]
      }
    ],
    "disabled": [
      "v1:PostToolUse:Bash:93a7a10d8916832d"
    ]
  },
  "env": {
    "A.b": "1"
  },
  "model": {
    "generationConfig": {
      "samplingParams": {
        "temperature": 0.2
      }
    }
  },
  "fastModel": "small",
  "nope": []
}
`

// qwenKeys is the settings content splits into, each as a person knows it.
func qwenKeys(t *testing.T, content string) (keys []string, entries []Entry) {
	t.Helper()
	entries, err := split(QwenSettings, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		keys = append(keys, EntryName(QwenSettings, e.Key))
	}
	return keys, entries
}

// A SETTING IS ONE ENTRY OF THE FILE QWEN CODE WROTE, which joins back byte for byte: a member of each of
// its objects, an item of a list it unites over its files, a hook, and every other key whole, the file's own
// `$version` among them. A list it doesn't unite says what it leaves out, so it is one setting.
//
// Mutations, each red: keep an object whole, or a united list; an item each of `mcp.allowed`; hand a hook
// without its group's matcher; key `$version` by its digest.
func TestASettingOfQwenCodesIsOneEntry(t *testing.T) {
	t.Parallel()
	keys, entries := qwenKeys(t, qwenSettingsWritten)
	want := []string{"$version", "ui.theme", "ui.hideTips", "mcpServers.srv", "mcpServers.web", "mcp.allowed", "mcp.excluded",
		"permissions.allow", "permissions.allow", "permissions.autoMode", "hooks.PostToolUse", "hooks.PostToolUse",
		"hooks.disabled", "env.A.b", "model.generationConfig", "fastModel", "nope"}
	if !slices.Equal(keys, want) {
		t.Fatalf("the settings split into %q, want %q", keys, want)
	}
	if joined := QwenSettings.Join(entries); joined != qwenSettingsWritten {
		t.Errorf("the settings join back as\n%s", joined)
	}
	if hook := entries[slices.Index(keys, "hooks.PostToolUse")+1]; !strings.Contains(hook.Text, `"matcher": "Bash"`) ||
		strings.Contains(hook.Text, "format.sh") {
		t.Errorf("the second hook's entry says %s, want it alone with its group's matcher", hook.Text)
	}
	for _, e := range entries {
		if _, alone := qwenKeys(t, e.Text); !slices.Equal(alone, []Entry{e}) {
			t.Errorf("%s by itself splits into %q, want itself", e.Key, alone)
		}
	}
}

// EVERY OBJECT AND EVERY UNITED LIST OF QWEN CODE'S IS PARTED, and what says otherwise of itself is not.
//
// Mutation: drop a name of qwenUnited, or add one that isn't.
func TestQwensUnitedListsAreAnEntryAnItem(t *testing.T) {
	t.Parallel()
	for list, united := range map[string]bool{"permissions.allow": true, "permissions.ask": true, "permissions.deny": true,
		"tools.exclude": true, "tools.disabled": true, "tools.visible": true, "skills.disabled": true,
		"skills.defaultDisabled": true, "skills.disabledLevels": true, "skills.enabled": true, "skills.directories": true,
		"slashCommands.disabled": true, "context.includeDirectories": true, "mcp.excluded": true,
		"advanced.excludedEnvVars": true, "hooks.disabled": true, "mcp.allowed": false, "tools.core": false,
		"context.fileName": false, "ui.allowedApprovalModes": false, "security.allowedHttpHookUrls": false} {
		object, member, _ := strings.Cut(list, ".")
		want := []string{list, list}
		if !united {
			want = want[:1]
		}
		if keys, _ := qwenKeys(t, `{"`+object+`": {"`+member+`": ["one", "two"]}}`); !slices.Equal(keys, want) {
			t.Errorf("%s of two items splits into %q, want %q", list, keys, want)
		}
		if !HoldsQwenSettings(object) {
			t.Errorf("%s is no object of Qwen Code's", object)
		}
	}
	if HoldsQwenSettings("fastModel") || HoldsQwenSettings("$version") {
		t.Error("a word, or the file's version, holds settings")
	}
}

// QWEN CODE READS PAST A COMMENT, SO ITS SETTINGS ARE READ PAST ONE, and what looks like one in a text is
// that text. A file it reads nothing from is not split, so nobody keeps it as settings: a comma after the
// last, a list, a comment that never ends.
//
// Mutations, each red: read a comment's text; take one out of a text, or an escaped quote for a text's end;
// end the file at a comment that doesn't end.
func TestQwensSettingsAreReadPastTheirComments(t *testing.T) {
	t.Parallel()
	const commented = "\uFEFF// a note\r\n{ // of mine {\n\t\"ui\": {/* \"theme\": 1, */ \"theme\": \"a // b\"}, /* here\n */\n" +
		"  \"env\": {\"A\": \"/* \\\" */\", \"B\": \"\\\\\"/**/} // last \"\n}// end"
	_, got := qwenKeys(t, commented)
	_, want := qwenKeys(t, `{"ui": {"theme": "a // b"}, "env": {"A": "/* \" */", "B": "\\"}}`)
	if !slices.Equal(got, want) {
		t.Errorf("settings with comments split into\n%q\nwant\n%q", got, want)
	}
	for name, content := range map[string]string{"a comma after the last": `{"fastModel": "x",}`, "a list": `["x"]`, "nothing": "",
		"a comment alone": "// mine", "a comment that never ends": `{"fastModel": "x"} /* mine`, "a text that never ends": `{"a": "x`,
		"a text that ends in an escape": `{"a": "x\`, "a slash": `{"fastModel": "x"} /`, "text after it": `{} {}`} {
		if entries, err := split(QwenSettings, &content); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit", name, entries, err)
		}
	}
}

// NO TWO SETTINGS SHARE A KEY, AND EACH FITS ONE, whatever they are called: a name with a dot, one too long,
// another too long inside it, `$version` beside `~version`, an object of the file's own names.
//
// Mutations, each red: leave a dot in a name of the file's; let a long one take its member's room.
func TestNoTwoQwenSettingsShareAKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("long", 12)
	keys, entries := qwenKeys(t, `{"$version": 1, "~version": 2, "version": 3, "$v.x": 4, "$": 5, "ui.theme": 6, "ui": {"theme": 7, "": 8},
		"`+long+`": {"a": 9, "`+long+`": [10]}, "`+long+`1": {"a": 11}, "$own": {"a": 12, "`+long+long+`": 13}, "`+long+`2": 14,
		"tools": {"`+long+long+`": 15, "`+long+long+`1": 16, "exclude": [17, 18]}}`)
	if len(entries) != 18 {
		t.Errorf("18 settings split into %d: %q", len(entries), keys)
	}
	if !slices.Contains(keys, "$own.a") || !slices.Contains(keys, "$version") {
		t.Errorf("the file's own names read as %q", keys)
	}
	if _, again := qwenKeys(t, QwenSettings.Join(entries)); !slices.Equal(again, entries) {
		t.Errorf("the settings joined split into\n%q\nwant\n%q", again, entries)
	}
}

// TWO RUNS OF A SEAT EACH LAND THEIR SETTING: a server beside a server, a rule beside a rule, and a
// second member of an object only one of them wrote.
//
// Mutation: keep a file's objects whole, and the later run's takes the earlier one's place.
func TestTwoRunsQwenSettingsEachLand(t *testing.T) {
	t.Parallel()
	base := `{"$version": 4, "permissions": {"allow": ["kept"]}}`
	first := `{"$version": 4, "permissions": {"allow": ["kept", "first"]}, "mcpServers": {"a": {"command": "a"}}}`
	second := `{"$version": 4, "permissions": {"allow": ["second"]}, "mcpServers": {"b": {"command": "b"}}, "ui": {"theme": "x"}}`
	one, err := Merge(QwenSettings, &base, &base, &first)
	if err != nil || one.Content == nil {
		t.Fatalf("the first run's: %v", err)
	}
	both, err := Merge(QwenSettings, one.Content, &base, &second)
	if err != nil || both.Content == nil {
		t.Fatalf("the second run's: %v", err)
	}
	_, got := qwenKeys(t, *both.Content)
	_, want := qwenKeys(t, `{"$version": 4, "permissions": {"allow": ["second", "first"]},
		"mcpServers": {"a": {"command": "a"}, "b": {"command": "b"}}, "ui": {"theme": "x"}}`)
	order := func(a, b Entry) int { return strings.Compare(a.Key, b.Key) }
	slices.SortFunc(got, order)
	slices.SortFunc(want, order)
	if !slices.Equal(got, want) {
		t.Errorf("two runs' settings leave\n%s\nwant both runs', less what the second removed", *both.Content)
	}
}

// WHATEVER A BOX LEAVES THERE COMES BACK THE SAME ([comesBackTheSame]).
func FuzzAQwenSettingsFileComesBackTheSame(f *testing.F) {
	for _, seed := range []string{qwenSettingsWritten, "{\"\\u0000\": \"\\u007f\xff\"} // x", `{"a": 1, "a": {"b": 2}, "\u0061": {"b": 3, "b": {}}}`,
		`{"hooks": {"Stop": [{"hooks": 1}, 2, {"hooks": [3, 3], "a": 1}], "disabled": [1, 1, {"hooks": [2]}]}}`,
		`{"permissions": {"allow": [1e400, -0.0, null, [], {"b": 1, "a": 2}]}, "env": [], "$": {"$": "$"}}`,
		`{"mcp": {"excluded": [], "allowed": []}, "~version": {"~": 1}, "$version": "/*"}`,
		`{"tools": {"exclude": [{"hooks": [1]}, {"hooks": [2]}, {"hooks": [1]}]}}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) { comesBackTheSame(t, QwenSettings, content) })
}
