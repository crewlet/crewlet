package executorkeep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// claudeSettingsWritten is a settings.json as Claude Code 2.1.358 lays one out, its own output
// copied here for the shapes it holds: an object, a list and a string past ASCII or with what a
// page's script would escape, a number past what JavaScript counts exactly.
const claudeSettingsWritten = `{
  "env": {
    "B": "1",
    "A.b": "1000"
  },
  "permissions": {
    "allow": [
      "Bash(npm test *)",
      "Read(~/notes/**)"
    ],
    "deny": [
      "Bash(rm *)"
    ],
    "defaultMode": "acceptEdits"
  },
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "~/.claude/hooks/guard.sh"
          },
          {
            "type": "command",
            "command": "echo \"é` + "\u2028" + ` </a>&\"",
            "timeout": 1.5
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "true"
          }
        ]
      }
    ]
  },
  "enabledPlugins": {
    "z@m": true,
    "a@m": false
  },
  "pluginConfigs": {
    "z@m": {
      "options": {
        "level": 3
      }
    }
  },
  "extraKnownMarketplaces": {
    "m": {
      "source": {
        "source": "github",
        "repo": "example/plugins"
      }
    }
  },
  "autoMode": {
    "allow": []
  },
  "nope": [],
  "big": 12345678901234567000
}
`

// settingsKeys is the keys content splits into, a digest left out.
func settingsKeys(t *testing.T, content string) (keys []string, entries []Entry) {
	t.Helper()
	entries, err := split(ClaudeSettings, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		keys = append(keys, EntryName(ClaudeSettings, e.Key))
	}
	return keys, entries
}

// A SETTING IS ONE ENTRY OF THE FILE CLAUDE CODE WROTE, which joins back byte for byte: a variable, a
// permission rule, a hook, a plugin, a plugin's options and a marketplace each, and every other key
// whole. An entry's text is a settings file of its own, so it says where its setting stands.
//
// Mutations, each red: keep a list of rules whole; hand a hook without its group's matcher; escape a
// string as a page's script needs; sort the members; keep the newline in an entry's text.
func TestASettingOfClaudeCodesIsOneEntry(t *testing.T) {
	t.Parallel()
	keys, entries := settingsKeys(t, claudeSettingsWritten)
	want := []string{"env.B", "env.A.b", "permissions.allow", "permissions.allow", "permissions.deny",
		"permissions.defaultMode", "hooks.PreToolUse", "hooks.PreToolUse", "hooks.Stop", "enabledPlugins.z:m",
		"enabledPlugins.a:m", "pluginConfigs.z:m", "extraKnownMarketplaces.m", "autoMode", "nope", "big"}
	if !slices.Equal(keys, want) {
		t.Errorf("the file splits into\n%q\nwant\n%q", keys, want)
	}
	if got := ClaudeSettings.Join(entries); got != claudeSettingsWritten {
		t.Errorf("the file joins back as\n%s\nwant\n%s", got, claudeSettingsWritten)
	}
	for i, text := range map[int]string{0: "{\n  \"env\": {\n    \"B\": \"1\"\n  }\n}",
		3: "{\n  \"permissions\": {\n    \"allow\": [\n      \"Read(~/notes/**)\"\n    ]\n  }\n}",
		6: "{\n  \"hooks\": {\n    \"PreToolUse\": [\n      {\n        \"matcher\": \"Bash\",\n        \"hooks\": [\n" +
			"          {\n            \"type\": \"command\",\n            \"command\": \"~/.claude/hooks/guard.sh\"\n" +
			"          }\n        ]\n      }\n    ]\n  }\n}"} {
		if i < len(entries) && entries[i].Text != text {
			t.Errorf("entry %s reads\n%s\nwant\n%s", entries[i].Key, entries[i].Text, text)
		}
	}
	for _, e := range entries {
		if _, alone := settingsKeys(t, e.Text); !slices.Equal(alone, []Entry{e}) {
			t.Errorf("the text of %s is no settings file that holds it alone: it splits into %q", e.Key, alone)
		}
	}
}

// ONE SETTING IS ONE ENTRY HOWEVER ITS FILE IS LAID OUT, so a file somebody wrote by hand and Claude
// Code wrote again has changed nothing: spaces, a byte order mark, a character's escape, a number's
// spelling, a variable that is no text, a key given twice (the last value holds), a rule and a hook
// said twice, two groups of one matcher, and what holds nothing.
//
// Mutations, each red: take the first value of a key given twice; print a number as it is spelled;
// leave a variable a number; keep an empty list as an entry.
func TestASettingIsOneEntryInAnyLayout(t *testing.T) {
	t.Parallel()
	_, want := settingsKeys(t, `{"env": {"A": "é", "N": "1000", "T": "true"}, "model": "opus", "cleanupPeriodDays": 100,
		"permissions": {"allow": ["Bash(ls)"]},
		"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "a"}, {"type": "command", "command": "b"}]}]}}`)
	_, got := settingsKeys(t, "\uFEFF"+`{"env":{"A":"1","A":"\u00e9","N":1e3,"T":true},"model":"haiku","cleanupPeriodDays":1.0e2,`+
		`"permissions":{"allow":["Bash(ls)","Bash(ls)"],"deny":[]},"hooks":{"Stop":[`+
		`{"hooks":[{"type":"command","command":"a"}]},{"hooks":[]},`+
		`{"hooks":[{"type":"command","command":"b"},{"type":"command","command":"a"}]}],"Setup":[]},"model":"opus"}`+"\r\n")
	if !slices.Equal(got, want) {
		t.Errorf("another layout splits into\n%q\nwant\n%q", got, want)
	}
}

// WHAT CLAUDE CODE WRITES AGAIN IN AN ORDER OF ITS OWN IS NOBODY'S CHANGE: it writes a hook's `type`
// before its `command`, whichever came first, so a turn whose harness did that alone leaves what is
// kept as it is, and one that lands late overtakes nothing.
//
// Mutations, each red: digest a hook with its members in the order they stand; compare an entry with its
// base's, or with the kept one's, as it is written.
func TestASettingWrittenInAnotherOrderHasNotChanged(t *testing.T) {
	t.Parallel()
	file := func(hook, market string) string {
		return `{"hooks": {"Stop": [{"hooks": [` + hook + `]}]}, "extraKnownMarketplaces": {"m": {"source": ` + market + `}}}`
	}
	given := file(`{"command": "a", "type": "command"}`, `{"repo": "example/plugins", "source": "github"}`)
	again := file(`{"type": "command", "command": "a"}`, `{"source": "github", "repo": "example/plugins"}`)
	was, entries := settingsKeys(t, given)
	now, _ := settingsKeys(t, again)
	if _, one := settingsKeys(t, again); !slices.Equal(was, now) || one[0].Key != entries[0].Key {
		t.Errorf("a file written again in another order splits into %q, was %q", one, entries)
	}
	kept := ClaudeSettings.Join(entries)
	base := BaseOf(ClaudeSettings, given)
	for name, since := range map[string]Since{"in order": nil, "late": func(string) bool { return true }} {
		m, err := MergeStanding(ClaudeSettings, &kept, &base, &again, nil, since)
		if err != nil || m.Changed || m.Overtaken {
			t.Errorf("%s: a turn that changed nothing leaves %+v, %v", name, m, err)
		}
	}
	// A KEPT ONE ANOTHER TURN WROTE IN THE OTHER ORDER is the same one too.
	m, err := Merge(ClaudeSettings, &again, nil, &given)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range m.Entries {
		if e.Wrote {
			t.Errorf("a turn is said to have written %s, which it only spelled in another order", e.Key)
		}
	}
}

// WHAT CLAUDE CODE READS NO SETTINGS FROM IS NOT SPLIT, so nobody keeps it as some: no JSON, a comment,
// text after it, no object, nothing at all; and one nested so deep that laying it out would take a
// thousand times its bytes.
//
// Mutation: let what follows the object by, or read an empty file as no settings, and a case goes red.
func TestWhatIsNoSettingsFileIsNotSplit(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"no JSON": `{"model": "opus",}`, "a comment": "// mine\n{}",
		"text after it": `{"model": "opus"} {}`, "cut short": `{"env": {"A": "1"}`, "a list": `["opus"]`,
		"a word": `"opus"`, "nothing": "", "only space": " \n",
		"nested deeper than any": `{"a": ` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}`} {
		if entries, err := split(ClaudeSettings, &content); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit", name, entries, err)
		}
	}
	if keys, _ := settingsKeys(t, "{}"); len(keys) != 0 || ClaudeSettings.Join(nil) != "{}\n" {
		t.Errorf("an empty file splits into %q and joins back as %q", keys, ClaudeSettings.Join(nil))
	}
}

// A MARKETPLACE IS ONE SETTING BY EITHER NAME of the key that holds it, the one Claude Code writes itself:
// so two runs that each used another name land theirs in one file, of which it reads only the first
// name's (measured, 2.1.358), and what it can't read of one is found by the place it names.
//
// Mutations, each red: keep the second name as it was written; read it beside the first in one file.
func TestAMarketplaceIsOneSettingByEitherName(t *testing.T) {
	t.Parallel()
	const second = `{"additionalMarketplaces": {"m": {"source": {"source": "nosuch"}}, "n": {}}}`
	keys, entries := settingsKeys(t, second)
	if want := []string{"extraKnownMarketplaces.m", "extraKnownMarketplaces.n"}; !slices.Equal(keys, want) {
		t.Errorf("%s splits into %q, want %q", second, keys, want)
	}
	first := `{"extraKnownMarketplaces": {"m": {"source": {"source": "nosuch"}}, "n": {}}}`
	if _, want := settingsKeys(t, first); !slices.Equal(entries, want) {
		t.Errorf("%s splits into\n%q\nwant what it does by the first name\n%q", second, entries, want)
	}
	if got := ClaudeSettingsAt(second, "extraKnownMarketplaces.m.source.source"); !slices.Equal(got, keys[:1]) {
		t.Errorf("the fault of the marketplace m is %q's", got)
	}
	if keys, _ = settingsKeys(t, `{"additionalMarketplaces": {"m": {}}, "extraKnownMarketplaces": {"n": {}}}`); !slices.Equal(keys,
		[]string{"extraKnownMarketplaces.n"}) {
		t.Errorf("a file of both names splits into %q, want the first name's alone", keys)
	}
}

// NO TWO SETTINGS SHARE A KEY, whatever their names, and each is one a record carries: a name a key does
// not take, or has no room for, is there by its digest.
//
// Mutations, each red: leave a dot in the name of a key kept whole; write a plugin's `@` as nothing; cut a
// long name short instead of digesting it, or leave a long list's no room for its items.
func TestNoTwoSettingsShareAKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("LONG_", 20)
	keys, entries := settingsKeys(t, `{"env.A": 1, "~": 2, "hooks": 3, "": 4, "a b": 5, "permissions.allow": 6,
		"env": {"A": "7", "a": "8", "A/B": "9", "": "10", "é": "11", "`+long+`1": "12", "`+long+`2": "13"},
		"permissions": {"allow": ["14"], "`+long+`": ["15", "16"], "allow/x": 17, "`+long[:48]+`": ["18"]},
		"enabledPlugins": {"p@m": 19, "p:m": 20, "pm": 21}}`)
	if len(entries) != 21 {
		t.Errorf("21 settings split into %d: %q", len(entries), keys)
	}
	if _, again := settingsKeys(t, ClaudeSettings.Join(entries)); !slices.Equal(again, entries) {
		t.Errorf("the settings joined split into\n%q\nwant\n%q", again, entries)
	}
}

// TWO RUNS OF A SEAT EACH LAND THEIR SETTING, a second hook of one event beside the first, and a person's
// delete takes one alone; the last one out takes the file.
//
// Mutation: join an event's hooks as one value, and the later run's takes the earlier one's place.
func TestTwoRunsSettingsEachLand(t *testing.T) {
	t.Parallel()
	hook := func(commands ...string) string {
		s := `{"model": "opus", "hooks": {"Stop": [{"hooks": [`
		for i, c := range commands {
			if i > 0 {
				s += ", "
			}
			s += `{"type": "command", "command": "` + c + `"}`
		}
		return s + `]}]}}`
	}
	base, first, second := hook("kept"), hook("kept", "first"), hook("second", "kept")
	one, err := Merge(ClaudeSettings, &base, &base, &first)
	if err != nil || one.Content == nil {
		t.Fatalf("the first run's: %v", err)
	}
	both, err := Merge(ClaudeSettings, one.Content, &base, &second)
	if err != nil || both.Content == nil {
		t.Fatalf("the second run's: %v", err)
	}
	keys, entries := settingsKeys(t, *both.Content)
	if want := []string{"model", "hooks.Stop", "hooks.Stop", "hooks.Stop"}; !slices.Equal(keys, want) ||
		strings.Count(*both.Content, `"hooks": [`) != 1 {
		t.Errorf("two runs that each added a hook leave\n%s\nof entries %q; want both in the one group", *both.Content, keys)
	}
	left := *both.Content
	for i, e := range entries {
		m, found, err := Without(ClaudeSettings, left, e.Key)
		if err != nil || !found {
			t.Fatalf("deleting %s: found %v, %v", e.Key, found, err)
		}
		if i == len(entries)-1 {
			if m.Content != nil {
				t.Errorf("a file whose last setting is deleted stays as %q", *m.Content)
			}
			break
		}
		if _, after := settingsKeys(t, *m.Content); !slices.Equal(after, entries[i+1:]) {
			t.Errorf("deleting %s leaves %q, want the others alone", e.Key, after)
		}
		left = *m.Content
	}
}

// WHATEVER A BOX LEAVES THERE COMES BACK THE SAME: what a file splits into has one valid key each, joins into
// a file of the same entries, and that one, being in the format's own layout, joins back as it is.
func FuzzASettingsFileComesBackTheSame(f *testing.F) {
	for _, seed := range []string{claudeSettingsWritten, "{\"\\u0000\": \"\\u007f\xff\"}", `{"a": 1, "a": 2, "\u0061": 3}`,
		`{"hooks": {"Stop": [{"hooks": 1}, 2, {"hooks": [3, 3], "a": 1}, {"a": 1, "hooks": [4]}]}}`,
		`{"permissions": {"allow": [1e400, -0.0, null, "\ud800", {"b": 1, "a": 2}]}, "env": []}`,
		`{"env": {"a": 1, "a": {}}, "hooks": {"": []}}`, `{"additionalMarketplaces": {"a": 1}, "pluginConfigs": {"p@a": {}}}`,
		`{"additionalMarketplaces": 1, "extraKnownMarketplaces": null}`, `{"$schema": "s", "$a.b": {"c": 1}, "~schema": 2}`,
		`{"permissions": {"deny": [{"hooks": [1]}, {"hooks": [2]}, {"hooks": [1]}]}}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) { comesBackTheSame(t, ClaudeSettings, content) })
}

// comesBackTheSame holds f to that for content.
func comesBackTheSame(t *testing.T, f Format, content string) {
	t.Helper()
	entries, err := f.Split(content)
	if err != nil {
		return
	}
	if _, err = split(f, &content); err != nil {
		t.Fatalf("%q splits into keys no record carries: %v", content, err)
	}
	joined := f.Join(entries)
	again, err := f.Split(joined)
	if err != nil {
		t.Fatalf("%q joins into %q, which does not split: %v", content, joined, err)
	}
	if rejoined := f.Join(again); rejoined != joined {
		t.Errorf("%q joins into %q, and that into %q", content, joined, rejoined)
	}
	was, now := byKey(entries), byKey(again)
	for key, text := range was {
		if now[key] != text {
			t.Errorf("%q: entry %s was %q and is %q once joined", content, key, text, now[key])
		}
	}
	if len(was) != len(now) {
		t.Errorf("%q splits into %d entries, and into %d once joined", content, len(was), len(now))
	}
}

// WHAT CLAUDE CODE SAYS IT CAN'T READ IS THE SETTING THAT STANDS THERE, by the place it names (each as
// 2.1.358 names it): the one there or around it, and every hook of a group for what the group says of
// them. A PLACE ABOVE SEVERAL IS NOBODY'S: it passes over what it can't read there, and keeps the rest.
//
// Mutations, each red: take a place for the one that begins with it; a group's fault for its first
// hook's, or a hook's for its group's; the place of a list for all of it.
func TestAPlaceInTheSettingsIsTheSettingThatStandsThere(t *testing.T) {
	t.Parallel()
	const file = `{"model": 5, "modelOverrides": {}, "permissions": {"allow": ["Bash(ls)", 5], "defaultMode": 5},
		"env": {"A": "1", "AB": "2"}, "sandbox": {"network": {"allowedDomains": "x"}},
		"hooks": {"Stop": [{"hooks": [{"command": "one"}, {"command": "two"}]}, {"matcher": 5, "hooks": [{"command": "three"}, {"command": "four"}]}]}}`
	keys, entries := settingsKeys(t, file)
	for place, want := range map[string][]string{
		"model": {`"model": 5`}, "permissions.allow.1": {"5"}, "permissions.defaultMode": {`"defaultMode"`}, "env.A": {`"A"`},
		"modelOverrides": {"modelOverrides"}, "env.AB": {`"AB"`},
		"sandbox.network.allowedDomains": {"allowedDomains"}, "hooks.Stop.0.hooks.1": {"two"}, "hooks.Stop.0.hooks.0.type": {"one"},
		"hooks.Stop.1": {"three", "four"}, "hooks.Stop.1.matcher": {"three", "four"}, "hooks.Stop.1.hooks.0": {"three"},
		"hooks.Stop": nil, "hooks": nil, "permissions.allow": nil, "permissions": nil, "env": nil, "": nil, "theme": nil,
	} {
		var texts []string
		for _, key := range ClaudeSettingsAt(file, place) {
			texts = append(texts, entries[slices.IndexFunc(entries, func(e Entry) bool { return e.Key == key })].Text)
		}
		if len(texts) != len(want) || slices.ContainsFunc(want, func(w string) bool {
			return !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, w) })
		}) {
			t.Errorf("%q is the place of %q, want what says %q", place, texts, want)
		}
	}
	if len(ClaudeSettingsAt("[]", "model")) != 0 {
		t.Error("a file of no settings has one at a place")
	}
	if want := []string{"model", "modelOverrides", "permissions.allow", "permissions.allow", "permissions.defaultMode", "env.A", "env.AB",
		"sandbox", "hooks.Stop", "hooks.Stop", "hooks.Stop", "hooks.Stop"}; !slices.Equal(keys, want) {
		t.Errorf("the settings are named %q, want %q", keys, want)
	}
}
