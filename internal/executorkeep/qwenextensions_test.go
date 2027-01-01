package executorkeep

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

// qwenDeclaredWritten is a directory's `.qwen/extensions.json` as Qwen Code 0.35.1 writes one (measured): one from a
// repository, and one of npm's that is switched off and was given what it asked for.
const qwenDeclaredWritten = `{
  "version": 1,
  "extensions": {
    "acme": {
      "source": {
        "type": "git",
        "source": "https://example.com/acme",
        "gitCommit": "a1dd98a5db6a3cd80945629136dc95cba720b539"
      },
      "versionKey": "git:https://example.com/acme:a1dd98a5db6a3cd80945629136dc95cba720b539",
      "enabled": true
    },
    "maps.v2": {
      "source": {
        "type": "npm",
        "source": "maps",
        "releaseTag": "1.0.0"
      },
      "versionKey": "npm:https://registry.npmjs.org:maps@1.0.0",
      "enabled": false,
      "settings": {
        "MAPS_REGION": "eu"
      }
    }
  }
}
`

// The two files Qwen Code keeps beside a person's extensions, as it lays them out, but for the newline at their
// ends: which are on where, and what else the person says of them.
const (
	qwenSwitchesWritten = `{
  "acme": {
    "overrides": [
      "!/home/agent/*",
      "/home/agent/workspace/"
    ]
  },
  "maps.v2": {
    "overrides": []
  }
}
`
	qwenPreferencesWritten = `{
  "favorites": [
    "acme"
  ],
  "scopes": {
    "acme": "project",
    "maps.v2": "user"
  },
  "disabledMcpServers": {
    "acme": [
      "srv"
    ]
  }
}
`
)

// namesOf is what content, a file of f's, splits into, each entry by its name to a person.
func namesOf(t *testing.T, f Format, content string) (names []string, entries []Entry) {
	t.Helper()
	entries, err := split(f, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		names = append(names, EntryName(f, e.Key))
	}
	return names, entries
}

// EACH THING A PERSON SAYS OF ONE OF QWEN CODE'S EXTENSIONS IS AN ENTRY of the file it is said in, which joins back
// byte for byte, and by itself it is a file that says it alone: for a declared one, one Qwen Code reads, its version
// there. An extension's rules are one entry in their order, by which they say what they do. A name with a dot is a
// digest at the top of a file, where it would read as a member of another.
//
// Mutations, each red: keep the declarations as one entry; leave the version out of an entry's text; an entry each
// of an extension's rules, or of its servers.
func TestWhatIsSaidOfAQwenExtensionIsOneEntry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		format  Format
		written string
		want    []string
		version bool
	}{
		"declared": {QwenWorkExtensions, qwenDeclaredWritten, []string{"extensions.acme", "extensions.maps.v2"}, true},
		"switches": {QwenExtensionState, qwenSwitchesWritten,
			[]string{"acme.overrides", "~" + FileDigest("maps.v2")[:settingsDigestLen] + ".overrides"}, false},
		"preferences": {QwenExtensionState, qwenPreferencesWritten,
			[]string{"favorites", "scopes.acme", "scopes.maps.v2", "disabledMcpServers.acme"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			names, entries := namesOf(t, tc.format, tc.written)
			if !slices.Equal(names, tc.want) {
				t.Fatalf("the file splits into %q, want %q", names, tc.want)
			}
			if joined := tc.format.Join(entries); joined != tc.written {
				t.Errorf("the entries join back as\n%s", joined)
			}
			for _, e := range entries {
				if _, alone := namesOf(t, tc.format, e.Text); !slices.Equal(alone, []Entry{e}) {
					t.Errorf("%s by itself splits into %q, want itself", e.Key, alone)
				}
				file, err := settingsObject(e.Text)
				if err != nil {
					t.Fatalf("%s is no file by itself: %v", e.Key, err)
				}
				if version := file.member("version"); (version != nil && version.text == "1") != tc.version {
					t.Errorf("%s by itself says %s", e.Key, e.Text)
				}
			}
		})
	}
}

// A FILE QWEN CODE LOADS NO EXTENSION BESIDE IS NO FILE OF DECLARATIONS, so nobody keeps one: of another version or
// none, with no object of them, or no object itself (measured, 0.35.1). One that declares nothing is one.
//
// Mutations, each red: read past the version, or past what stands in the declarations' place.
func TestNoFileQwenCodeCantReadDeclaresExtensions(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"another version": `{"version": 2, "extensions": {}}`, "a version in words": `{"version": "1", "extensions": {}}`,
		"no version": `{"extensions": {"a": {}}}`, "no declarations": `{"version": 1}`, "a list of them": `{"version": 1, "extensions": []}`,
		"none of them": `{"version": 1, "extensions": null}`, "a list": `[]`, "nothing": "", "a broken one": `{"version": 1, "ext`,
	} {
		if entries, err := split(QwenWorkExtensions, &content); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit", name, entries, err)
		}
	}
	if names, _ := namesOf(t, QwenWorkExtensions, `{"version": 1, "extensions": {}, "more": {"a": {}}}`); len(names) != 0 {
		t.Errorf("a file that declares nothing splits into %q", names)
	}
}

// TWO RUNS OF A SEAT EACH LAND THE EXTENSION THEY INSTALL: one declared beside another's, a switch beside another's,
// and what the second took back goes alone.
//
// Mutation: keep either file whole, and the later run's takes the earlier one's place.
func TestTwoRunsQwenExtensionsEachLand(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		format                    Format
		base, first, second, want string
	}{
		"declared": {QwenWorkExtensions, `{"version": 1, "extensions": {"kept": {"a": 1}, "gone": {"a": 1}}}`,
			`{"version": 1, "extensions": {"kept": {"a": 1}, "gone": {"a": 1}, "first": {"a": 1}}}`,
			`{"version": 1, "extensions": {"kept": {"a": 2}, "second": {"a": 1}}}`,
			`{"version": 1, "extensions": {"kept": {"a": 2}, "second": {"a": 1}, "first": {"a": 1}}}`},
		"switched": {QwenExtensionState, `{"kept": {"overrides": ["a"]}, "gone": {"overrides": ["a"]}}`,
			`{"kept": {"overrides": ["a"]}, "gone": {"overrides": ["a"]}, "first": {"overrides": ["a"]}}`,
			`{"kept": {"overrides": ["b", "a"]}, "second": {"overrides": ["a"]}}`,
			`{"kept": {"overrides": ["b", "a"]}, "second": {"overrides": ["a"]}, "first": {"overrides": ["a"]}}`},
	} {
		one, err := Merge(tc.format, &tc.base, &tc.base, &tc.first)
		if err != nil || one.Content == nil {
			t.Fatalf("%s: the first run's: %v", name, err)
		}
		both, err := Merge(tc.format, one.Content, &tc.base, &tc.second)
		if err != nil || both.Content == nil {
			t.Fatalf("%s: the second run's: %v", name, err)
		}
		_, got := namesOf(t, tc.format, *both.Content)
		_, want := namesOf(t, tc.format, tc.want)
		if !maps.Equal(byKey(got), byKey(want)) {
			t.Errorf("%s: two runs leave\n%s\nwant both runs', less what the second removed", name, *both.Content)
		}
	}
}

// WHATEVER A BOX LEAVES IN EITHER FILE COMES BACK THE SAME ([comesBackTheSame]).
func FuzzAQwenExtensionFileComesBackTheSame(f *testing.F) {
	for _, seed := range []string{qwenDeclaredWritten, qwenSwitchesWritten, qwenPreferencesWritten, `{}`, `{"version": 1, "extensions": {}}`,
		`{"version": 1, "version": 1, "extensions": {"a": 1, "a": {}, "A": []}, "extensions": {"b": null}}`,
		`{"version": 1, "extensions": {"": {}, ".": {"b": 1}, "~x": {}, "a.b": {"c": {"d": []}}, "\u0000": "\u007f"}}`,
		`{"a": {"overrides": []}, "a": {"overrides": ["x", "x"]}, "b": {}, "": {"": {}}, "a.overrides": 1}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		comesBackTheSame(t, QwenWorkExtensions, content)
		comesBackTheSame(t, QwenExtensionState, content)
	})
}
