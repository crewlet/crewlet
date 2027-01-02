package executorkeep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// openCodeSettingsWritten is an opencode.json laid out as OpenCode's `plugin add` leaves one (2.3.2 and 2.7.0;
// its `mcp add` ends without the newline), holding every kind of setting it has, in today's names and in an
// older release's.
const openCodeSettingsWritten = `{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "timeout": {
      "startup": 60000
    },
    "servers": {
      "srv": {
        "type": "local",
        "command": [
          "npx",
          "-y",
          "x"
        ]
      },
      "web": {
        "type": "remote",
        "url": "https://example.com/mcp",
        "headers": {
          "X-A": "{env:A}"
        }
      }
    },
    "older": {
      "type": "local",
      "command": [
        "true"
      ]
    }
  },
  "plugins": [
    "greeter-plugin",
    {
      "package": "./plugin/mine.ts",
      "options": {
        "b": 1,
        "a": 2
      }
    }
  ],
  "permissions": [
    {
      "action": "*",
      "resource": "*",
      "effect": "ask"
    },
    {
      "action": "shell",
      "resource": "git *",
      "effect": "allow"
    }
  ],
  "permission": {
    "bash": {
      "*": "ask",
      "git *": "allow"
    },
    "edit": "deny"
  },
  "agents": {
    "review": {
      "description": "Reviews.",
      "mode": "subagent"
    }
  },
  "agent": {
    "build": {
      "tools": {
        "webfetch": false
      }
    }
  },
  "skills": {
    "paths": [
      "~/more"
    ]
  },
  "experimental": {
    "todo": true,
    "policies": [
      {
        "action": "mcp.use",
        "resource": "old",
        "effect": "deny"
      }
    ]
  },
  "enabled_providers": [
    "openai",
    "anthropic"
  ],
  "compaction": {
    "buffer": "20%"
  },
  "formatter": false
}
`

// openCodeKeys is the settings content splits into, each as a person knows it.
func openCodeKeys(t *testing.T, content string) (keys []string, entries []Entry) {
	t.Helper()
	entries, err := split(OpenCodeSettings, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		keys = append(keys, EntryName(OpenCodeSettings, e.Key))
	}
	return keys, entries
}

// A SETTING IS ONE ENTRY OF THE FILE OPENCODE WROTE, which joins back byte for byte: a member of each of its
// objects, a server, an item of a list that says something by itself, and every other key whole. A list that
// says what it leaves out is one setting.
//
// Mutations, each red: keep an object whole, the servers, or a list; an item each of `enabled_providers`; key
// `$schema` by its digest.
func TestASettingOfOpenCodesIsOneEntry(t *testing.T) {
	t.Parallel()
	keys, entries := openCodeKeys(t, openCodeSettingsWritten)
	want := []string{"$schema", "mcp.timeout", "mcp.servers.srv", "mcp.servers.web", "mcp.older", "plugins", "plugins",
		"permissions", "permissions", "permission.bash", "permission.edit", "agents.review", "agent.build", "skills.paths",
		"experimental.todo", "experimental.policies", "enabled_providers", "compaction.buffer", "formatter"}
	if !slices.Equal(keys, want) {
		t.Fatalf("the settings split into %q, want %q", keys, want)
	}
	if joined := OpenCodeSettings.Join(entries); joined != openCodeSettingsWritten {
		t.Errorf("the settings join back as\n%s", joined)
	}
	if server := entries[slices.Index(keys, "mcp.servers.web")]; !strings.Contains(server.Text, `"url"`) ||
		strings.Contains(server.Text, "srv") {
		t.Errorf("a server's entry says %s, want it alone", server.Text)
	}
	for _, e := range entries {
		if _, alone := openCodeKeys(t, e.Text); !slices.Equal(alone, []Entry{e}) {
			t.Errorf("%s by itself splits into %q, want itself", e.Key, alone)
		}
	}
}

// EVERY PLACE THAT HOLDS SETTINGS IS PARTED WHERE OPENCODE READS IT SO, and only there: a list in an object's
// place, or an object in a list's, is one entry.
//
// Mutation: drop a name of openCodeListed or openCodeObjects, or add one that isn't.
func TestOpenCodesObjectsAndListsAreAnEntryAPart(t *testing.T) {
	t.Parallel()
	in := func(place, value string) string {
		for _, name := range slices.Backward(strings.Split(place, ".")) {
			value = `{"` + name + `": ` + value + `}`
		}
		return value
	}
	for list, listed := range map[string]bool{"plugins": true, "plugin": true, "instructions": true, "skills": true,
		"skills.paths": true, "skills.urls": true, "policies": true, "experimental.policies": true, "permissions": true,
		"disabled_providers": true, "watcher.ignore": true, "enabled_providers": false, "agents.x": false,
		"mcp.servers.x": false, "agents": false} {
		want := []string{list, list}
		if !listed {
			want = want[:1]
		}
		if keys, _ := openCodeKeys(t, in(list, `["one", "two"]`)); !slices.Equal(keys, want) {
			t.Errorf("%s of two items splits into %q, want %q", list, keys, want)
		}
	}
	for object, held := range map[string]bool{"agent": true, "agents": true, "mode": true, "command": true, "commands": true,
		"compaction": true, "enterprise": true, "experimental": true, "identities": true, "mcp": true, "mcp.servers": true,
		"media": true, "attachment": true, "provider": true, "providers": true, "reference": true, "references": true,
		"tool_output": true, "tools": true, "watcher": true, "worktree": true, "permission": false, "skills": false,
		"formatter": false, "lsp": false, "warming": false, "websearch": false, "plugins": false, "model": false,
		"mcp.timeout": false} {
		if got := HoldsOpenCodeSettings(object); got != held {
			t.Errorf("%s is an object and nothing else to OpenCode: %t, want %t", object, got, held)
		}
		parted := held || !strings.Contains(object, ".") // the file's own are parted whatever they are called
		want := []string{object + ".one", object + ".two"}
		if !parted {
			want = []string{object}
		}
		if keys, _ := openCodeKeys(t, in(object, `{"one": 1, "two": 2}`)); !slices.Equal(keys, want) {
			t.Errorf("%s of two members splits into %q, want %q", object, keys, want)
		}
	}
}

// OPENCODE READS PAST A COMMENT AND A COMMA AFTER THE LAST, SO ITS SETTINGS ARE READ PAST BOTH, and what looks
// like one in a text is that text. A file it reads nothing from is not split: two commas, one with nothing
// before it, a list, a comment that never ends.
//
// Mutations, each red: leave the last comma; take one out of a text, one with nothing before it, or one after
// the file.
func TestOpenCodesSettingsAreReadPastTheirComments(t *testing.T) {
	t.Parallel()
	const commented = "\uFEFF// a note\r\n{ // of mine {\n\t\"username\": \"a, // ]\", /* here\n */ " +
		"\"plugins\": [\"one,]\", \"two\" , /* last */\r\n],\n" +
		"  \"mcp\": {\"servers\": {\"a\": {\"command\": [\"x\",],\t},},}, // last ,}\n}// end"
	_, got := openCodeKeys(t, commented)
	_, want := openCodeKeys(t, `{"username": "a, // ]", "plugins": ["one,]", "two"], "mcp": {"servers": {"a": {"command": ["x"]}}}}`)
	if !slices.Equal(got, want) {
		t.Errorf("settings with comments split into\n%q\nwant\n%q", got, want)
	}
	for _, text := range []string{`"a, // ]"`, `"one,]"`} {
		if !slices.ContainsFunc(got, func(e Entry) bool { return strings.Contains(e.Text, text) }) {
			t.Errorf("the text %s is not what it was in any of\n%q", text, got)
		}
	}
	for name, content := range map[string]string{
		"two commas after the last": `{"plugins": ["x",,]}`,
		"a comma in an empty list":  `{"plugins": [,]}`,
		"one in an empty object":    `{,}`,
		"one for a value":           `{"model": ,}`,
		"one before the first":      `{, "model": "x"}`,
		"one after the file":        `{"model": "x"},`,
		"one alone":                 `,}`,
		"a list":                    `["x"]`,
		"nothing":                   "",
		"a comment that never ends": `{"model": "x",} /* mine`,
		"a text that never ends":    `{"a": "x,}`,
	} {
		if entries, err := split(OpenCodeSettings, &content); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit", name, entries, err)
		}
	}
}

// THE LAST RULE THAT FITS DECIDES, so a rule said twice stands where it is said last, and the patterns of one
// tool in another order are another setting, as the tools one agent may use are. The members of any other object
// say the same in any order, and a file's two lists of one thing are each its own.
//
// Mutations, each red: keep the first of two; sort the patterns of a `permission`, or none of an entry's objects.
func TestTheOrderOfOpenCodesRulesIsWhatTheySay(t *testing.T) {
	t.Parallel()
	const allow, deny = `{"action": "shell", "resource": "git *", "effect": "allow"}`,
		`{"action": "shell", "resource": "git *", "effect": "deny"}`
	const denyAgain = `{"effect": "deny", "resource": "git *", "action": "shell"}`
	for name, c := range map[string]struct{ said, as string }{
		"rules": {`{"permissions": [` + deny + `, ` + allow + `, ` + denyAgain + `]}`,
			`{"permissions": [` + allow + `, ` + deny + `]}`},
		"plugins taken out and back":   {`{"plugins": ["-a", "a", "-a"]}`, `{"plugins": ["a", "-a"]}`},
		"three times":                  {`{"policies": [1, 2, 1, 3, 1]}`, `{"policies": [2, 3, 1]}`},
		"one in each of the two lists": {`{"plugin": ["-a"], "plugins": ["-a"]}`, `{"plugin": ["-a"], "plugins": ["-a"]}`},
	} {
		_, got := openCodeKeys(t, c.said)
		_, want := openCodeKeys(t, c.as)
		same := func(a, b Entry) bool { return a.Key == b.Key } // a digest of the item, whatever its members' order
		if !slices.EqualFunc(got, want, same) {
			t.Errorf("%s: %s is read as\n%swant as %s", name, c.said, OpenCodeSettings.Join(got), c.as)
		}
	}
	for name, c := range map[string]struct {
		was, now string
		changed  bool
	}{
		"a tool's patterns": {`{"permission": {"bash": {"*": "ask", "git *": "allow"}}}`,
			`{"permission": {"bash": {"git *": "allow", "*": "ask"}}}`, true},
		"an agent's rules": {`{"agent": {"a": {"permission": {"*": "deny", "bash": "allow"}}}}`,
			`{"agent": {"a": {"permission": {"bash": "allow", "*": "deny"}}}}`, true},
		"an agent's tools": {`{"mode": {"a": {"tools": {"*": false, "bash": true}}}}`,
			`{"mode": {"a": {"tools": {"bash": true, "*": false}}}}`, true},
		"the rest of an agent": {`{"agents": {"a": {"mode": "all", "steps": 5}}}`,
			`{"agents": {"a": {"steps": 5, "mode": "all"}}}`, false},
		"a server's variables": {`{"mcp": {"servers": {"a": {"environment": {"A": "1", "B": "2"}}}}}`,
			`{"mcp": {"servers": {"a": {"environment": {"B": "2", "A": "1"}}}}}`, false},
		"a plugin's options": {`{"plugins": [{"package": "a", "options": {"x": 1, "y": 2}}]}`,
			`{"plugins": [{"options": {"y": 2, "x": 1}, "package": "a"}]}`, false},
	} {
		_, entries := openCodeKeys(t, c.was)
		kept := OpenCodeSettings.Join(entries)
		if m, err := Merge(OpenCodeSettings, &kept, &c.was, &c.now); err != nil || m.Changed != c.changed {
			t.Errorf("%s in another order: changed %t, %v; want %t", name, m.Changed, err, c.changed)
		}
	}
}

// NO TWO SETTINGS SHARE A KEY, AND EACH FITS ONE, whatever they are called: a server of an older file whose name
// reads as one of `servers`, a name with a dot, one too long, and a file's own name that reads as a list in an
// object.
//
// Mutations, each red: leave a dot in the name of a server beside `servers`; let a long name take its member's room.
func TestNoTwoOpenCodeSettingsShareAKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("long", 12)
	keys, entries := openCodeKeys(t, `{"$schema": 1, "~schema": 2, "schema": 3,
		"mcp": {"servers": {"a": 4, "a.b": 5, "`+long+long+`": 6, "`+long+long+`1": 7},
			"servers.a": 8, "servers.a.b": 9, "servers-a": 10, "serversa": 11},
		"mcp.servers": {"a": 12}, "mcp.servers.a": 13, "skills.paths": ["14"], "skills": {"paths": ["15", "16"]},
		"`+long+`": ["17"], "`+long+`1": {"`+long+`": 18, "`+long+`1": 19}, "experimental": {"policies": [20]}}`)
	if len(entries) != 20 {
		t.Errorf("20 settings split into %d: %q", len(entries), keys)
	}
	if _, again := openCodeKeys(t, OpenCodeSettings.Join(entries)); !slices.Equal(again, entries) {
		t.Errorf("the settings joined split into\n%q\nwant\n%q", again, entries)
	}
}

// TWO RUNS OF A SEAT EACH LAND THEIR SETTING: a server beside a server, a plugin beside a plugin, and a rule
// after the one it was written after.
//
// Mutation: keep `mcp.servers` whole, and the later run's takes the earlier one's place.
func TestTwoRunsOpenCodeSettingsEachLand(t *testing.T) {
	t.Parallel()
	base := `{"policies": ["first", "last"], "plugins": ["kept"]}`
	first := `{"policies": ["first", "between", "last"], "plugins": ["kept", "one"], "mcp": {"servers": {"a": {"command": ["a"]}}}}`
	second := `{"policies": ["first", "last"], "plugins": ["two"], "mcp": {"servers": {"b": {"command": ["b"]}}, "timeout": 1}}`
	one, err := Merge(OpenCodeSettings, &base, &base, &first)
	if err != nil || one.Content == nil {
		t.Fatalf("the first run's: %v", err)
	}
	both, err := Merge(OpenCodeSettings, one.Content, &base, &second)
	if err != nil || both.Content == nil {
		t.Fatalf("the second run's: %v", err)
	}
	_, got := openCodeKeys(t, *both.Content)
	_, want := openCodeKeys(t, `{"policies": ["first", "between", "last"], "plugins": ["two", "one"],
		"mcp": {"servers": {"a": {"command": ["a"]}, "b": {"command": ["b"]}}, "timeout": 1}}`)
	rules := slices.DeleteFunc(slices.Clone(got), func(e Entry) bool { return !strings.HasPrefix(e.Key, "policies/") })
	if !slices.Equal(rules, want[:3]) {
		t.Errorf("two runs leave the rules %q, want %q", rules, want[:3])
	}
	order := func(a, b Entry) int { return strings.Compare(a.Key, b.Key) }
	slices.SortFunc(got, order)
	slices.SortFunc(want, order)
	if !slices.Equal(got, want) {
		t.Errorf("two runs' settings leave\n%s\nwant both runs', less what the second removed", *both.Content)
	}
}

// WHATEVER A BOX LEAVES THERE COMES BACK THE SAME ([comesBackTheSame]).
func FuzzAnOpenCodeSettingsFileComesBackTheSame(f *testing.F) {
	for _, seed := range []string{openCodeSettingsWritten, "{\"\\u0000\": \"\\u007f\xff\",} // x",
		`{"a": 1, "a": {"b": 2}, "\u0061": {"b": 3, "b": {}}}`,
		`{"mcp": {"servers": {"a": 1, "a": {}}, "servers.a": 2, "servers": {"": []}}, "mcp.servers": {"a": {"b": 1}}}`,
		`{"permissions": [1e400, -0.0, null, [], {"b": 1, "a": 2}, {"a": 2, "b": 1}], "permission": [], "$": {"$": "$"}}`,
		`{"skills": ["a", "b", "a"], "skills.paths": ["a", "a"], "~schema": {"~": 1}, "$schema": "/*"}`,
		`{"hooks": {"Stop": [{"hooks": [1, 2]}]}}`, `{"plugins": [[1,],],}`,
		`{"experimental": {"policies": {"a": 1}}, "tools": {"b": {"c": 1}, "a": 2}}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) { comesBackTheSame(t, OpenCodeSettings, content) })
}
