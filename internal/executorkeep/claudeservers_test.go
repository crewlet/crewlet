package executorkeep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// claudeServersWritten is the servers of a state file as Claude Code 2.1.358 lays one out, its own output
// for the shapes they have: `claude mcp add` of a program and of an address, for the user and, as is its
// default, for the directory it ran in, and `add-json`, which adds no type.
const claudeServersWritten = `{
  "mcpServers": {
    "tickets": {
      "type": "stdio",
      "command": "node",
      "args": [
        "${BOX_HOME}/tools/tickets.js",
        "--url",
        "https://example.com/?a=1&b=<2>"
      ],
      "env": {
        "TOKEN": "${TICKETS_TOKEN}"
      }
    },
    "docs": {
      "type": "http",
      "url": "https://example.com/mcp",
      "headers": {
        "Authorization": "Bearer ${DOCS_TOKEN}"
      }
    }
  },
  "projects": {
    "${BOX_HOME}/workspace": {
      "mcpServers": {
        "tickets": {
          "command": "tickets"
        }
      }
    },
    "${BOX_HOME}/workspace/web": {
      "mcpServers": {
        "a b.c/é": {
          "command": "é"
        }
      }
    }
  }
}
`

// serverKeys is the keys content splits into.
func serverKeys(t *testing.T, content string) (keys []string, entries []Entry) {
	t.Helper()
	entries, err := split(ClaudeServers, &content)
	if err != nil {
		t.Fatalf("%s\ndoes not split: %v", content, err)
	}
	for _, e := range entries {
		keys = append(keys, e.Key)
	}
	return keys, entries
}

// A SERVER IS ONE ENTRY OF THE FILE CLAUDE CODE WROTE, which joins back byte for byte: the user's and each
// directory's, one of a name both have too, by a key that says which it is. An entry's text is such a file
// of its own, so it says where its server stands.
//
// Mutations, each red: keep a directory whole; key a directory's server by its name alone; leave the
// directory out of an entry's text; keep the newline there.
func TestAServerOfClaudeCodesIsOneEntry(t *testing.T) {
	t.Parallel()
	keys, entries := serverKeys(t, claudeServersWritten)
	want := []string{"mcpServers.tickets", "mcpServers.docs", "projects.~/workspace:tickets",
		"projects.~/workspace/web:~" + FileDigest("a b.c/é")[:settingsDigestLen]}
	if !slices.Equal(keys, want) {
		t.Errorf("the file splits into\n%q\nwant\n%q", keys, want)
	}
	if got := ClaudeServers.Join(entries); got != claudeServersWritten {
		t.Errorf("the file joins back as\n%s\nwant\n%s", got, claudeServersWritten)
	}
	const text = "{\n  \"projects\": {\n    \"${BOX_HOME}/workspace\": {\n      \"mcpServers\": {\n        \"tickets\": {\n" +
		"          \"command\": \"tickets\"\n        }\n      }\n    }\n  }\n}"
	if entries[2].Text != text {
		t.Errorf("entry %s reads\n%s\nwant\n%s", entries[2].Key, entries[2].Text, text)
	}
	for _, e := range entries {
		if _, alone := serverKeys(t, e.Text); !slices.Equal(alone, []Entry{e}) {
			t.Errorf("the text of %s is no file that holds it alone: it splits into %q", e.Key, alone)
		}
	}
}

// ONE SERVER IS ONE ENTRY HOWEVER ITS FILE IS LAID OUT, and one written again with its parts in another
// order is nobody's change: spaces, a byte order mark, a name given twice (the last one's holds), a list of
// none.
//
// Mutations, each red: compare a server as it is written; keep a list of none as an entry.
func TestAServerIsOneEntryInAnyLayout(t *testing.T) {
	t.Parallel()
	_, want := serverKeys(t, `{"mcpServers": {"a": {"command": "é", "args": ["x"]}}}`)
	_, got := serverKeys(t, "\uFEFF"+`{"mcpServers":{"a":{"command":"old"},"a":{"command":"\u00e9","args":["x"]}},`+
		`"projects":{"/x":{"mcpServers":{}}}}`+"\n\n")
	if !slices.Equal(got, want) {
		t.Errorf("another layout splits into\n%q\nwant\n%q", got, want)
	}
	given, again := `{"mcpServers": {"a": {"command": "c", "args": []}}}`, `{"mcpServers": {"a": {"args": [], "command": "c"}}}`
	m, err := Merge(ClaudeServers, &given, &given, &again)
	if err != nil || len(m.Entries) != 1 {
		t.Fatalf("a turn that changed nothing leaves %+v, %v", m, err)
	}
	if m.Entries[0].Wrote {
		t.Errorf("a turn is said to have written %s, which it only spelled in another order", m.Entries[0].Key)
	}
}

// WHAT IS NO FILE OF SERVERS IS NOT SPLIT: nobody would load one from it.
//
// Mutation: read an empty file as one that holds none, and it goes red.
func TestWhatIsNoFileOfServersIsNotSplit(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"nothing": "", "no JSON": `{"mcpServers": {},}`, "a list": "[]", "a word": `"a"`,
		"text after it": `{} {}`} {
		if entries, err := split(ClaudeServers, &content); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%s splits into %q, %v; want ErrUnsplit", name, entries, err)
		}
	}
	if keys, _ := serverKeys(t, "{}"); len(keys) != 0 || ClaudeServers.Join(nil) != "{}\n" {
		t.Errorf("a file of none splits into %q and joins back as %q", keys, ClaudeServers.Join(nil))
	}
}

// NO TWO SHARE A KEY, whatever they are called and wherever they stand, and each key is one a record
// carries: a server and a directory of one name, a directory that begins with another's, one that is
// spelled as the box's home is shown, what is kept whole beside what is not.
//
// Mutations, each red: part a server from its directory with a dot; let a directory's name have a colon;
// show one beside the home as the home's; cut a long name short instead of digesting it.
func TestNoTwoServersShareAKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("long-", 20)
	keys, entries := serverKeys(t, `{"mcpServers": {"a": {"n": 1}, "a.b": {"n": 2}, "": {"n": 3}, "`+long+`1": {"n": 4}, "`+long+`2": {"n": 5}},
		"mcpServers.a": 6, "projects.x": 7, "other": 8,
		"projects": {"${BOX_HOME}": {"mcpServers": {"a": {"n": 9}}}, "~": {"mcpServers": {"a": {"n": 10}}},
			"${BOX_HOME}/a": {"mcpServers": {"b": {"n": 11}, "b.c": {"n": 12}}}, "${BOX_HOME}/a.b": {"mcpServers": {"c": {"n": 13}}},
			"${BOX_HOME}/a:b": {"mcpServers": {"c": {"n": 14}}}, "~/a": {"mcpServers": {"b": {"n": 15}}}, "/a": {"mcpServers": {"b": {"n": 16}}},
			"${BOX_HOME}a": {"mcpServers": {"b": {"n": 17}}}, "/`+long+`": {"mcpServers": {"`+long+`": {"n": 18}, "b": {"n": 19}}},
			"/b": {"mcpServers": {"c": {"n": 20}}, "more": 1}, "/c": 21, "/d": {}, "/e": {"mcpServers": []}, "": {"mcpServers": {"b": {"n": 24}}}}}`)
	if len(entries) != 24 {
		t.Errorf("24 of them split into %d: %q", len(entries), keys)
	}
	if _, again := serverKeys(t, ClaudeServers.Join(entries)); !slices.Equal(again, entries) {
		t.Errorf("joined they split into\n%q\nwant\n%q", again, entries)
	}
	for _, want := range []string{"projects.~:a", "projects.~/a:b", "projects.~/a:b.c", "projects.~/a.b:c", "projects./a:b", "projects./b"} {
		if !slices.Contains(keys, want) {
			t.Errorf("none is called %s: %q", want, keys)
		}
	}
	if slices.Contains(keys, "projects.~a:b") {
		t.Errorf("a directory beside the home is called as one of the home's: %q", keys)
	}
}

// TWO RUNS OF A SEAT EACH LAND THEIR SERVER, in one directory too, and a person's delete takes one alone;
// the last one out takes the file.
//
// Mutation: join a directory's servers as one value, and the later run's takes the earlier one's place.
func TestTwoRunsServersEachLand(t *testing.T) {
	t.Parallel()
	servers := func(names ...string) string {
		var held []string
		for _, n := range names {
			held = append(held, `"`+n+`": {"command": "`+n+`"}`)
		}
		all := `{"mcpServers": {` + strings.Join(held, ", ") + `}`
		return all + `, "projects": {"/x": ` + all + `}}}`
	}
	base, first, second := servers("kept"), servers("kept", "first"), servers("kept", "second")
	one, err := Merge(ClaudeServers, &base, &base, &first)
	if err != nil || one.Content == nil {
		t.Fatalf("the first run's: %v", err)
	}
	both, err := Merge(ClaudeServers, one.Content, &base, &second)
	if err != nil || both.Content == nil {
		t.Fatalf("the second run's: %v", err)
	}
	left := *both.Content
	keys, entries := serverKeys(t, left)
	slices.Sort(keys)
	if want := []string{"mcpServers.first", "mcpServers.kept", "mcpServers.second", "projects./x:first", "projects./x:kept",
		"projects./x:second"}; !slices.Equal(keys, want) {
		t.Errorf("two runs that each added one leave %q, want %q", keys, want)
	}
	for i, e := range entries {
		m, found, err := Without(ClaudeServers, left, e.Key)
		if err != nil || !found {
			t.Fatalf("deleting %s: found %v, %v", e.Key, found, err)
		}
		if i == len(entries)-1 {
			if m.Content != nil {
				t.Errorf("a file whose last server is deleted stays as %q", *m.Content)
			}
			break
		}
		if _, after := serverKeys(t, *m.Content); !slices.Equal(after, entries[i+1:]) {
			t.Errorf("deleting %s leaves %q, want the others alone", e.Key, after)
		}
		left = *m.Content
	}
}

// WHATEVER A BOX LEAVES THERE COMES BACK THE SAME ([comesBackTheSame]).
func FuzzAFileOfServersComesBackTheSame(f *testing.F) {
	for _, seed := range []string{claudeServersWritten, `{"mcpServers": {"a": 1, "a": {}}, "projects": {"": {"mcpServers": {"": null}}}}`,
		`{"projects": {"${BOX_HOME}/a": {"mcpServers": {"b": []}}, "~/a": {"mcpServers": {}, "x": 1}, "c": {}}, "mcpServers": []}`,
		`{"projects": 1, "projects.a:b": 2, "": {}, "mcpServers": {"\u0000": "\ud800"}}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) { comesBackTheSame(t, ClaudeServers, content) })
}
