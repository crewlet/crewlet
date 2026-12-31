package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHICH NOTES WAIT TO BE REWRITTEN IS QWEN CODE'S OWN WORD: over a table of
// notes, a launch takes one for waiting exactly where the release's own
// validator finds its metadata missing or wrong and does not find its front
// matter malformed, which its rewriting passes over.
//
// Mutations, each red: take malformed front matter for missing; read a note's
// scalars by yaml.v3's types; drop the comment after a plain scalar; compare
// keywords without folding them; refuse a long scenario as a long keyword is.
func TestTheNotesQwenCodeStillRewritesAreItsOwnWord(t *testing.T) {
	t.Parallel()
	for _, release := range []string{qwenRelease(), qwenOptionalNewest} {
		raw, err := os.ReadFile(filepath.Join("testdata", "qwen", release, "memory", "notes.json"))
		if err != nil {
			t.Fatal(err)
		}
		var measured struct {
			Notes []struct {
				Name, Content string
				Valid         bool
				Wrong         []string `json:"missing_or_invalid"`
			}
		}
		if err = json.Unmarshal(raw, &measured); err != nil || len(measured.Notes) < 40 {
			t.Fatalf("%s's notes.json holds %d notes (%v)", release, len(measured.Notes), err)
		}
		for _, n := range measured.Notes {
			want := !n.Valid && !slices.Contains(n.Wrong, "frontmatter-malformed")
			if got := qwenRewrites(n.Content); got != want {
				t.Errorf("%s, %s: a launch says it waits to be rewritten %v, and the release's validator %v (%v)",
					release, n.Name, got, want, n.Wrong)
			}
		}
	}
}

// A LAUNCH HANDS EARLIER SESSIONS BY THE STATE AND THE NOTES ITS RUN'S DREAM
// WILL READ. With local memory on that is the state in the workspace, whichever
// day the project's own says; and with structured recall on none is handed while
// one of the notes its dream covers waits to be rewritten: the project's and the
// ones local memory left, or with local memory on those alone. An index, a note kept
// from rewriting, the person's notes, team memory's and the recall off hold nothing back;
// one is read as the box holds it. How many wait is said first: one stays unrewritten.
//
// Mutations, each red: read the project's state with local memory on; ask the notes
// whatever the recall is; leave local memory's notes out, or the project's in with it on;
// count an index, a pinned note or the person's; take any value for "1"; say when the dream
// last ran before the notes; read a note as it is kept.
func TestAQwenLaunchReadsTheStateAndNotesItsDreamWill(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	const (
		bare    = "---\nname: a\ndescription: b\ntype: project\n---\n\nc\n"
		named   = "---\nname: a\ndescription: b\ntype: project\nkeywords: [a, ${BOX_HOME}/b]\n---\n\nc\n"
		whole   = "---\nname: a\ndescription: b\ntype: project\ncategory: task_summary\nkeywords: [a, b]\nusage_scenarios: [c]\n---\n\nc\n"
		today   = `{"lastDreamAt":"2026-12-22T07:00:00.000Z"}`
		earlier = `{"lastDreamAt":"2026-12-20T07:00:00.000Z"}`
		recall  = "QWEN_CODE_MEMORY_STRUCTURED_RECALL"
		local   = "QWEN_CODE_MEMORY_LOCAL"
		waits   = "still to rewrite 1 of"
		ran     = "last ran at"
	)
	project, left := qwenProjectNotes+"/project/n.md", qwenLocalNotes+"/project/n.md"
	for name, tc := range map[string]struct {
		files map[string]string
		env   map[string]string
		none  string // in why none is handed, "" where some are
	}{
		"the project's dream today":                       {map[string]string{qwenProjectMeta: today, qwenLocalMeta: earlier}, nil, ran},
		"local memory's dream today, it off":              {map[string]string{qwenProjectMeta: earlier, qwenLocalMeta: today}, nil, ""},
		"local memory's dream today, it on":               {map[string]string{qwenProjectMeta: earlier, qwenLocalMeta: today}, map[string]string{local: "1"}, ran},
		"the project's dream today, local memory on":      {map[string]string{qwenProjectMeta: today, qwenLocalMeta: earlier}, map[string]string{local: "1"}, ""},
		"a bare note, the recall off":                     {map[string]string{project: bare}, nil, ""},
		"a bare note, the recall at 0":                    {map[string]string{project: bare}, map[string]string{recall: "0"}, ""},
		"a bare note, the recall at true":                 {map[string]string{project: bare}, map[string]string{recall: "true"}, ""},
		"a bare note, the recall on":                      {map[string]string{project: bare}, map[string]string{recall: "1"}, waits},
		"one that names its box's home":                   {map[string]string{project: named}, map[string]string{recall: "1"}, waits},
		"two bare notes, the dream today":                 {map[string]string{project: bare, left: bare, qwenProjectMeta: today}, map[string]string{recall: "1"}, "still to rewrite 2 of"},
		"a whole note, the recall on":                     {map[string]string{project: whole}, map[string]string{recall: "1"}, ""},
		"no note, the recall on":                          {nil, map[string]string{recall: "1"}, ""},
		"a bare note of local memory's, it off":           {map[string]string{project: whole, left: bare}, map[string]string{recall: "1"}, waits},
		"a bare note of local memory's, it on":            {map[string]string{left: bare}, map[string]string{recall: "1", local: "1"}, waits},
		"a bare note of the project's, local memory on":   {map[string]string{project: bare, left: whole}, map[string]string{recall: "1", local: "1"}, ""},
		"an index, pinned and archived notes and no note": {map[string]string{qwenProjectNotes + "/MEMORY.md": "x", qwenProjectNotes + "/pinned/n.md": bare, qwenProjectNotes + "/archive/n.md": bare, qwenProjectNotes + "/n.txt": "x"}, map[string]string{recall: "1"}, ""},
		"bare notes of the person's and the team's":       {map[string]string{qwenMemoryDir + "/memories/user/n.md": bare, qwenTeamNotes + "/project/n.md": bare}, map[string]string{recall: "1"}, ""},
	} {
		memory := &sandbox.HarnessMemory{}
		for at, content := range tc.files {
			memory.Files = append(memory.Files, sandbox.HarnessMemoryFile{Path: at, Content: content})
		}
		search := QwenCode{}.sessionSearch(memory, tc.env, "", now)
		if (search.None == "") != (tc.none == "") || !strings.Contains(search.None, tc.none) {
			t.Errorf("%s: the launch says %q of handing none, want %q", name, search.None, tc.none)
		}
	}
}

// A QWEN RUN'S HELPER IS HANDED THE NOTES ITS RECALL REWRITES, the project's and
// the user's apart, as Qwen Code rewrites so many of each a turn: the notes a
// dream waits for and the person's own, and none a rewrite passes over.
//
// A keyword is one or none by its length, the box's own home in it.
//
// Mutations, each red: leave out the user's; put them with the project's; hand
// the notes with the recall off, or of a memory not read; read a note as in any box.
func TestAQwenRunIsHandedTheNotesItsRecallRewrites(t *testing.T) {
	t.Parallel()
	const bare = "A note.\n"
	const named = "---\nname: a\ndescription: b\ntype: project\ncategory: task_summary\nkeywords: [a, ${BOX_HOME}/b]\n" +
		"usage_scenarios: [c]\n---\n\nc\n"
	far := "/srv/" + strings.Repeat("h", qwenFieldMax)
	user, project := qwenUserNotes+"/user/n.md", qwenProjectNotes+"/project/n.md"
	memory := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: user, Content: bare}, {Path: project, Content: bare},
		{Path: qwenUserNotes + "/MEMORY.md", Content: bare}, {Path: qwenTeamNotes + "/project/n.md", Content: bare}}}
	on := map[string]string{"QWEN_CODE_MEMORY_STRUCTURED_RECALL": "1"}
	homes := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: project, Content: named}}}
	for name, tc := range map[string]struct {
		memory *sandbox.HarnessMemory
		env    map[string]string
		home   string
		want   qwenWaiting
	}{
		"the recall on":                {memory, on, "", qwenWaiting{Project: []string{project}, User: []string{user}}},
		"the recall off":               {memory, nil, "", qwenWaiting{}},
		"no memory read":               {nil, on, "", qwenWaiting{}},
		"a keyword below a short home": {homes, on, sandbox.DefaultHome, qwenWaiting{}},
		"the same below a long one":    {homes, on, far, qwenWaiting{Project: []string{project}}},
	} {
		req := sandbox.RunRequest{Memory: tc.memory, Env: tc.env}
		if got := qwenHelperConfigOf(req, Paths{Home: tc.home}).Rewriting; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the helper is handed %+v, want %+v", name, got, tc.want)
		}
	}
}
