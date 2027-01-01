package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// measuredQwenKeys is testdata/qwen/<release>/key/measured.txt: each
// realpath a run of that Qwen Code release started in, with its project scope
// pinned to the working directory, and the projects/ directory it made,
// "none" where it made none.
func measuredQwenKeys(t *testing.T, release string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", release, "key", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, '\t')
		if i < 0 {
			t.Fatalf("%s's measured.txt line %q holds no tab", release, line)
		}
		out[line[:i]] = line[i+1:]
	}
	if len(out) < 4 {
		t.Fatalf("%s's measured.txt holds %d keys; the fixture reads nothing", release, len(out))
	}
	return out
}

// qwenKeyReleases are the releases whose keys were measured, oldest first.
func qwenKeyReleases(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "qwen", "*", "key", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		out = append(out, filepath.Base(filepath.Dir(filepath.Dir(f))))
	}
	slices.SortFunc(out, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case releaseAtLeast(a, b):
			return 1
		}
		return -1
	})
	for _, want := range []string{qwenRelease(), qwenKeyLastSanitized, qwenKeyHashedFrom, qwenKeyNewestRead} {
		if !slices.Contains(out, want) {
			t.Fatalf("no key was measured on %s: the releases measured are %v", want, out)
		}
	}
	return out
}

// qwenKeyLastSanitized is the stable release before [qwenKeyHashedFrom],
// measured.
const qwenKeyLastSanitized = "0.29.3"

// qwenMemoryCase is one case of testdata/qwen/0.28.4/memory/measured.txt: the
// system tier it ran under, managed memory on or off, what else the box held,
// whether the main request named team memory, and the main request's tools.
type qwenMemoryCase struct {
	tier, memory, held, team string
	tools                    []string
}

// qwenRootCase is one root line of testdata/qwen/0.28.4/memory/measured.txt:
// managed memory, what else the box or the harness's environment held, the
// project memory directory the main request's prompt named, and whether it read
// the seat's restored notes.
type qwenRootCase struct {
	memory, held, project, seat string
}

// qwenMemoryFixture is testdata/qwen/0.28.4/memory/measured.txt: each system
// tier its cases ran under, by its memory block with managed memory on, each
// case, and each root case.
type qwenMemoryFixture struct {
	tiers map[string]string
	cases []qwenMemoryCase
	roots []qwenRootCase
}

// measuredQwenMemory reads testdata/qwen/0.28.4/memory/measured.txt.
func measuredQwenMemory(t *testing.T) qwenMemoryFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "memory", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := qwenMemoryFixture{tiers: map[string]string{}}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "tier" && len(f) == 3:
			m.tiers[f[1]] = f[2]
		case f[0] == "case" && len(f) == 6:
			m.cases = append(m.cases, qwenMemoryCase{tier: f[1], memory: f[2], held: f[3], team: f[4],
				tools: strings.Fields(f[5])})
		case f[0] == "root" && len(f) == 6:
			m.roots = append(m.roots, qwenRootCase{memory: f[2], held: f[3], project: f[4], seat: f[5]})
		case f[0] == "tier" || f[0] == "case" || f[0] == "root":
			t.Fatalf("measured.txt line %q has %d fields", line, len(f))
		}
	}
	if len(m.tiers) < 2 || len(m.cases) < 11 || len(m.roots) < 4 {
		t.Fatalf("measured.txt holds %d tiers, %d cases and %d root cases; the fixture reads nothing", len(m.tiers),
			len(m.cases), len(m.roots))
	}
	return m
}

// THE RUN LEAVES STRUCTURED RECALL AND TEAM MEMORY TO THE PERSON'S OWN SETTINGS:
// it writes the measured "before" tier's switch alone at the system tier, under
// which a home's settings turning both on brought the row's memory tools and
// named team memory, and a home's saying nothing brought neither; the row pins
// no switch of either, nor a memory variable, and declares the tools offered.
//
// Mutations, each red: state enableStructuredRecall or enableTeamMemory in
// qwenSettings; drop a tool of Qwen Code's row; unset one of the variables.
func TestAQwenRunsOwnSettingsLeaveItsOptionalMemoryToThePerson(t *testing.T) {
	t.Parallel()
	m := measuredQwenMemory(t)
	var before map[string]any
	if err := json.Unmarshal([]byte(m.tiers["before"]), &before); err != nil {
		t.Fatalf("the tier before the pins does not decode: %v", err)
	}
	got, _ := qwenSettings(sandbox.RunRequest{}, Paths{Home: "/home/crewlet"}, false, true)["memory"].(map[string]any)
	if len(got) != 1 || got["enableManagedAutoMemory"] != before["enableManagedAutoMemory"] {
		t.Errorf("the run's settings say %v of memory, want managed memory on alone, as the tier measured has it", got)
	}
	row := harnessMemory[QwenCodeName]
	brought, quiet := false, false
	for _, c := range m.cases {
		if c.tier != "before" || c.memory != "on" {
			continue
		}
		offered := slices.DeleteFunc(slices.Clone(c.tools), func(tool string) bool { return !strings.Contains(tool, "memory") })
		switch c.held {
		case "<home>/.qwen/settings.json memory.enableStructuredRecall and enableTeamMemory true":
			brought = true
			if !slices.Equal(offered, row.Tools) || c.team != "team" {
				t.Errorf("with both on in the home's settings Qwen Code offered %v and named team memory %q; the row "+
					"declares %v", offered, c.team, row.Tools)
			}
		case "-":
			quiet = true
			if len(offered) != 0 || c.team != "-" {
				t.Errorf("with nothing on Qwen Code offered %v and named team memory %q", offered, c.team)
			}
		}
	}
	if !brought || !quiet {
		t.Fatal("measured.txt has no case with both on in the home's settings, or none with nothing on")
	}
	for _, p := range row.Pins {
		if strings.Contains(p.Setting, "_MEMORY_") || strings.Contains(p.Setting, "Recall") || strings.Contains(p.Setting, "Team") {
			t.Errorf("the row pins %s, a person's to set", p.Setting)
		}
	}
	for _, name := range (QwenCode{}).Output(Paths{}).Unset {
		if strings.Contains(name, "_MEMORY_") {
			t.Errorf("the wrapper unsets %s, a seat's to set", name)
		}
	}
}

// qwenPlacesCase is one case of testdata/qwen/<release>/memory/places.json: a
// run of the real release with some of its optional memory on, what it left
// under the box home and how many requests of each kind it sent.
type qwenPlacesCase struct {
	Case       string
	Held       string
	Repository bool `json:"workspace_repository"`
	Files      []string
	Named      []string `json:"notes_named"`
	Requests   map[string]int
}

// measuredQwenPlaces is each release's places.json.
func measuredQwenPlaces(t *testing.T) map[string][]qwenPlacesCase {
	t.Helper()
	out := map[string][]qwenPlacesCase{}
	for _, release := range []string{qwenRelease(), qwenOptionalNewest} {
		raw, err := os.ReadFile(filepath.Join("testdata", "qwen", release, "memory", "places.json"))
		if err != nil {
			t.Fatal(err)
		}
		var measured struct{ Cases []qwenPlacesCase }
		if err = json.Unmarshal(raw, &measured); err != nil || len(measured.Cases) < 9 {
			t.Fatalf("%s's places.json holds %d cases (%v)", release, len(measured.Cases), err)
		}
		out[release] = measured.Cases
	}
	return out
}

// qwenOptionalNewest is the newest release Qwen Code's optional memory was
// measured on.
const qwenOptionalNewest = "0.31.0"

// EVERY PLACE QWEN CODE KEEPS A SEAT'S MEMORY IN IS CARRIED, OR IS NEVER THE
// SEAT'S: each file a real run left, with team memory, local memory or all of it
// on, lies in a scope of the row or in what the row never carries, its indexes
// and its dream's state each under the format it is merged by. Only the
// extractor's cursor beside local memory's state is neither, and it names one
// session's place.
//
// And with local memory on, and only then, the project's notes are the ones
// there.
//
// Mutations, each red: drop team memory's scope, local memory's or either file
// of its dream's state; drop the format of an index or of a state.
func TestEveryPlaceAQwenRunKeepsMemoryInIsCarried(t *testing.T) {
	t.Parallel()
	row := harnessMemory[QwenCodeName]
	seen := map[string]bool{}
	for release, cases := range measuredQwenPlaces(t) {
		for _, c := range cases {
			for _, file := range c.Files {
				stored := strings.ReplaceAll(file, "<key>", memoryKeyToken)
				seen[stored] = true
				if path.Base(stored) == "extract-cursor.json" {
					continue
				}
				if !slices.ContainsFunc(row.Scopes, func(s memoryScope) bool {
					return stored == s.stored() || !s.File && within(stored, s.stored())
				}) && !row.neverCarried(stored) {
					t.Errorf("%s, %s: the run left %s, which no scope of the row holds", release, c.Case, file)
				}
				format := row.Formats[stored]
				switch name := path.Base(stored); {
				case name == "MEMORY.md" && format != executorkeep.QwenMemoryIndex.Name():
					t.Errorf("the row merges %s as %q, want an index", stored, format)
				case strings.HasSuffix(name, "meta.json") && format != executorkeep.QwenMemoryMeta.Name():
					t.Errorf("the row merges %s as %q, want a dream's state", stored, format)
				}
			}
		}
	}
	for _, c := range measuredQwenMemory(t).roots {
		at := strings.NewReplacer("<base>", qwenMemoryDir, "<key>", memoryKeyToken, "<ws>", sandbox.WorkspaceSubdir).Replace(c.project)
		want := qwenProjectNotes
		switch {
		case c.memory == "off":
			want = "-"
		case strings.Contains(c.held, "QWEN_CODE_MEMORY_LOCAL"):
			want = qwenLocalNotes
		}
		if at != want || (c.seat == "read") != (want == qwenProjectNotes) {
			t.Errorf("with %s Qwen Code kept the project's notes in %s, the seat's restored ones %s; the row says %s",
				c.held, at, c.seat, want)
		}
	}
	for _, want := range []string{qwenTeamNotes + "/MEMORY.md", qwenLocalNotes + "/MEMORY.md", qwenLocalMeta, qwenLocalBaseline} {
		if !seen[want] {
			t.Errorf("no measured run left %s: the fixture proves nothing of it", want)
		}
	}
}

// QWEN CODE'S OPTIONAL MEMORY FOLLOWS THE SEAT WHERE THE WORKSPACE IS NO
// REPOSITORY, AND STAYS WITH THE REPOSITORY WHERE IT IS ONE: a launch restores
// team memory's notes, local memory's and its dream's state where Qwen Code
// reads them, and a take hands back what the run changed of each; in a workspace
// that is a checkout itself the launch neither empties nor restores any, and the
// take leaves each out as the repository's, the seat's own skills beside them
// carried all the same. A repository inside the workspace changes nothing.
//
// Mutations, each red: drop WorkspaceRepo from one of the four scopes; judge a
// checkout inside the workspace; give the skills' scope WorkspaceRepo; take the
// dream's manifest of local memory.
func TestAQwenSeatsOptionalMemoryIsItsOwnOnlyOutsideARepository(t *testing.T) {
	t.Parallel()
	for name, repository := range map[string]bool{"no repository": false, "the workspace a repository": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, box, _ := memoryBox(t)
			r, paths := NewQwenCode(), PathsFor(box)
			setQwenRelease(t, paths, qwenKeyNewestRead)
			team, local := qwenTeamNotes+"/project/t.md", qwenLocalNotes+"/project/l.md"
			mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: team, Content: "team\n"},
				{Path: local, Content: "local\n"}, {Path: qwenLocalMeta, Content: "{\n  \"version\": 1\n}\n"},
				{Path: qwenLocalBaseline, Content: `{"version":1}`}}}
			theirs := map[string]string{qwenTeamNotes + "/project/theirs.md": "theirs\n",
				qwenLocalNotes + "/project/theirs.md": "theirs\n", qwenLocalMeta: "{\n  \"theirs\": 1\n}\n",
				qwenLocalBaseline: `{"theirs":1}`}
			put(t, paths.Home, sandbox.WorkspaceSubdir+"/app/.git/HEAD", "ref: refs/heads/main\n")
			if repository {
				put(t, paths.Home, sandbox.WorkspaceSubdir+"/.git/HEAD", "ref: refs/heads/main\n")
				for at, content := range theirs {
					put(t, paths.Home, at, content)
				}
			}
			req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
			setup, err := r.clearMemory(ctx, box, paths, req, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
				t.Fatalf("restoreMemory: %v", err)
			}
			want := map[string]string{}
			for _, f := range mem.Files {
				want[f.Path] = f.Content
			}
			if repository {
				want = theirs
				for _, at := range []string{team, local} {
					if _, err := os.Stat(filepath.Join(paths.Home, at)); err == nil {
						t.Errorf("the launch restored %s into the repository", at)
					}
				}
			}
			for at, content := range want {
				if got, err := os.ReadFile(filepath.Join(paths.Home, at)); err != nil || string(got) != content {
					t.Errorf("%s is %q (%v) as the run starts, want %q", at, got, err, content)
				}
			}

			changed := []string{team, local, qwenLocalMeta, qwenLocalBaseline}
			for _, at := range changed {
				put(t, paths.Home, at, "{\n  \"version\": 2\n}\n")
			}
			put(t, paths.Home, qwenLocalNotes+"/.dream-operations.json", `{"version":1,"delete":[]}`)
			put(t, paths.Home, sandbox.WorkspaceSubdir+"/.qwen/extract-cursor.json", `{"sessionId":"s","offset":9}`)
			skill := qwenWorkSkills + "/auto-skill-steps/SKILL.md"
			put(t, paths.Home, skill, "---\nname: auto-skill-steps\ndescription: Steps.\n---\nDo it.\n")
			take, err := r.TakeMemory(ctx, box, nil, nil, true)
			if err != nil {
				t.Fatalf("TakeMemory: %v", err)
			}
			got, left := changesByPath(take), leftByPath(take)
			wantTaken := []string{skill}
			if !repository {
				wantTaken = append(wantTaken, changed...)
			}
			slices.Sort(wantTaken)
			if !slices.Equal(keysOf(got), wantTaken) {
				t.Errorf("the take hands back %v, want %v", keysOf(got), wantTaken)
			}
			for _, scope := range []string{qwenTeamNotes, qwenLocalNotes, qwenLocalMeta, qwenLocalBaseline} {
				if why, out := left[scope]; out != repository || repository && why != executorkeep.LeftInCheckout {
					t.Errorf("%s is left out %v (%q), want %v, as in a checkout", scope, out, why, repository)
				}
			}
		})
	}
}

// A REPOSITORY'S NOTES STAY ITS OWN WHEN THE RUN REMOVES ITS `.git`: a launch in
// a workspace that is a checkout, its `.git` a link that leads nowhere in the box
// included, records it, so once the run has taken the `.git` away the take still
// hands back none of the notes there, and no later launch in the box empties or
// restores over them: whichever launch found the checkout, one that did not read
// the seat's memory included, and whatever ran between, another such or another
// harness.
//
// Mutations, each red: leave a launch's record of its scopes in a checkout
// empty; take what the record names; clear what an earlier launch found; keep
// what was found in the launch's record alone; look only where the memory was
// read; judge a `.git` by `[ -e ]` alone.
func TestARepositorysNotesStayItsOwnOnceItsGitIsGone(t *testing.T) {
	t.Parallel()
	const read, unread, another = "a launch", "one that read no memory", "another harness's"
	for name, tc := range map[string]struct {
		dangling bool
		launches []string // the `.git` goes in the first's run
	}{
		"a directory":              {launches: []string{read, read}},
		"a link leading nowhere":   {dangling: true, launches: []string{read, read}},
		"the memory unread since":  {launches: []string{read, unread, read, read}},
		"the memory unread before": {launches: []string{unread, read}},
		"another harness since":    {launches: []string{read, another, read}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, box, _ := memoryBox(t)
			r, paths, dangling := NewQwenCode(), PathsFor(box), tc.dangling
			setQwenRelease(t, paths, qwenKeyNewestRead)
			theirs := map[string]string{qwenTeamNotes + "/project/theirs.md": "theirs\n",
				qwenLocalNotes + "/project/theirs.md": "theirs\n", qwenLocalMeta: "{\n  \"theirs\": 1\n}\n",
				qwenLocalBaseline: `{"theirs":1}`}
			for at, content := range theirs {
				put(t, paths.Home, at, content)
			}
			git := filepath.Join(paths.Home, sandbox.WorkspaceSubdir, ".git")
			if dangling {
				if err := os.Symlink("/nowhere/app.git", git); err != nil {
					t.Fatal(err)
				}
			} else {
				put(t, paths.Home, sandbox.WorkspaceSubdir+"/.git/HEAD", "ref: refs/heads/main\n")
			}
			req := sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{Made: true}, Memory: &sandbox.HarnessMemory{
				Files: []sandbox.HarnessMemoryFile{{Path: qwenTeamNotes + "/project/seat.md", Content: "seat\n"}}}}
			for i, kind := range tc.launches {
				launch, req := fmt.Sprintf("launch %d, %s,", i+1, kind), req
				if kind == another {
					// Its launch cleared this one's record and left its own.
					if _, err := writeMemoryLaunch(ctx, box, paths, nil, memoryLaunch{Harness: ClaudeCodeName}); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if kind == unread {
					req.Memory = nil
				}
				setup, err := r.clearMemory(ctx, box, paths, req, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
					t.Fatalf("restoreMemory: %v", err)
				}
				for at, content := range theirs {
					if got, err := os.ReadFile(filepath.Join(paths.Home, at)); err != nil || string(got) != content {
						t.Errorf("%s left the repository's %s as %q (%v), want it untouched", launch, at, got, err)
					}
				}
				if _, err = os.Stat(filepath.Join(paths.Home, qwenTeamNotes, "project/seat.md")); err == nil {
					t.Errorf("%s restored the seat's note among the repository's", launch)
				}
				if err = os.RemoveAll(git); err != nil {
					t.Fatal(err)
				}
				take, err := r.TakeMemory(ctx, box, nil, nil, true)
				if err != nil {
					t.Fatalf("TakeMemory: %v", err)
				}
				if got := keysOf(changesByPath(take)); len(got) != 0 {
					t.Errorf("after %s the take hands back %v, the repository's", launch, got)
				}
				if kind == unread {
					continue // its take has no record to name a scope by
				}
				left := leftByPath(take)
				for _, scope := range []string{qwenTeamNotes, qwenLocalNotes, qwenLocalMeta, qwenLocalBaseline} {
					if left[scope] != executorkeep.LeftInCheckout {
						t.Errorf("after %s %s is left out as %q, want %q", launch, scope, left[scope], executorkeep.LeftInCheckout)
					}
				}
			}
		})
	}
}

// QWEN'S PROJECT KEY IS THE MEASURED ONE FOR EACH RELEASE, NONE IS GUESSED,
// AND A BOX TOO LONG TO KEY RUNS WITH MEMORY OFF: every directory a measured
// release made for a realpath that fits is the key computed from that release
// and that realpath; past 255 UTF-16 units there is no key and memory is off;
// the sanitized rule's bound and the hashed rule's cut at 120 units are each
// measured on both sides; every class the key covers has a measured example
// under each rule; and a path holding a character of no measured class has no
// key though its memory stays on.
//
// Mutations, each red: hyphen a four-byte character once; cut the hashed key
// at 119 or 121 units, or keep 15 hex digits; key past 255 units; turn memory
// off at 255; key a character no measurement covers.
func TestQwensProjectKeyIsTheMeasuredOne(t *testing.T) {
	t.Parallel()
	type seen struct{ atMax, pastNone, whole, cut bool }
	byRule := map[bool]*seen{false: {}, true: {}}
	classes := map[bool]map[string]bool{false: {}, true: {}}
	for _, release := range qwenKeyReleases(t) {
		hashed := releaseAtLeast(release, qwenKeyHashedFrom)
		s := byRule[hashed]
		for realpath, dir := range measuredQwenKeys(t, release) {
			got, ok := qwenProjectKey(memoryFacts{Realpath: realpath, Release: release})
			units := len(utf16.Encode([]rune(realpath)))
			switch {
			case !qwenMemoryFits(realpath):
				s.pastNone = s.pastNone || dir == "none"
				if ok {
					t.Errorf("on %s %q (%d units) has key %q, though its box runs with memory off", release,
						realpath, units, got)
				}
				if !hashed && dir != "none" {
					t.Errorf("%s made %q for %q (%d units): the bound is wrong", release, dir, realpath, units)
				}
			case !ok || got != dir:
				t.Errorf("on %s the key of %q is %q (%v), measured %q", release, realpath, got, ok, dir)
			default:
				s.atMax = s.atMax || units == qwenKeyMax
				s.whole = s.whole || units == qwenKeyPrefixMax
				s.cut = s.cut || units == qwenKeyPrefixMax+1
			}
			for _, r := range realpath {
				classes[hashed][qwenKeyClass(r)] = true
			}
		}
	}
	if s := byRule[false]; !s.atMax || !s.pastNone {
		t.Errorf("the sanitized releases measured a key of %d units: %v, and none past it: %v; the bound is a guess",
			qwenKeyMax, s.atMax, s.pastNone)
	}
	if s := byRule[true]; !s.whole || !s.cut || !s.atMax {
		t.Errorf("the hashed releases measured a path of %d units: %v, of %d: %v, and of %d: %v; the cut is a guess",
			qwenKeyPrefixMax, s.whole, qwenKeyPrefixMax+1, s.cut, qwenKeyMax, s.atMax)
	}
	for hashed, seen := range classes {
		for _, c := range qwenKeyClasses {
			if !seen[c] {
				t.Errorf("the key covers class %q, of which no release hashing %v measured an example", c, hashed)
			}
		}
	}
	for _, release := range []string{qwenRelease(), qwenKeyNewestRead} {
		for _, realpath := range []string{"/tmp/new\nline/workspace", "/tmp/bell\a/workspace", "/tmp/del\x7f",
			"/tmp/euro€/workspace", "/tmp/not-utf8-\xff", "relative/workspace"} {
			if got, ok := qwenProjectKey(memoryFacts{Realpath: realpath, Release: release}); ok {
				t.Errorf("on %s %q has key %q, though no measurement covers it", release, realpath, got)
			}
			if strings.HasPrefix(realpath, "/") && !qwenMemoryFits(realpath) {
				t.Errorf("%q runs with memory off, though its key fits", realpath)
			}
		}
	}
}

// QWEN'S KEY RULE TURNS AT THE RELEASE THAT FIRST HASHED IT, AND A NEWER ONE
// KEEPS THE NEWEST: the first stable release whose bundle holds the hashed key
// (read off every stable release from 0.28.4 to 0.30.9) keys each measured
// path by the hashed rule and the stable release before it by the sanitized
// one, each as measured; and a release past the newest read keys each path
// the newest measured one fits as that release keyed it.
//
// Mutations, each red: move qwenKeyHashedFrom to 0.29.3 or 0.29.5; key a
// release past the newest read by the sanitized rule, or leave it unkeyed.
func TestQwensKeyRuleTurnsAtTheReleaseThatFirstHashedIt(t *testing.T) {
	t.Parallel()
	for _, rule := range []struct {
		release string
		hashed  bool
	}{{qwenKeyLastSanitized, false}, {qwenKeyHashedFrom, true}} {
		release, hashed := rule.release, rule.hashed
		for realpath, dir := range measuredQwenKeys(t, release) {
			sanitized, _ := qwenSanitized(realpath)
			want := sanitized
			if hashed {
				want = qwenHashedKey(sanitized, realpath)
			}
			if dir != "none" && qwenMemoryFits(realpath) && dir != want {
				t.Errorf("%s made %q for %q, not the key its rule (hashed: %v) makes, %q", release, dir, realpath,
					hashed, want)
			}
			if got, ok := qwenProjectKey(memoryFacts{Realpath: realpath, Release: release}); ok && got != dir {
				t.Errorf("on %s the key of %q is %q, measured %q", release, realpath, got, dir)
			}
		}
	}
	for _, later := range []string{"0.30.10", "0.31.0", "1.0.0"} {
		for realpath, dir := range measuredQwenKeys(t, qwenKeyNewestRead) {
			if !qwenMemoryFits(realpath) {
				continue
			}
			if got, ok := qwenProjectKey(memoryFacts{Realpath: realpath, Release: later}); !ok || got != dir {
				t.Errorf("on %s, past the newest read, the key of %q is %q (%v); %s's is %q", later, realpath, got,
					ok, qwenKeyNewestRead, dir)
			}
		}
	}
}

// setQwenRelease makes the box's `qwen --version` print printed, as the
// release the launch reads ([memoryFacts.Release]).
func setQwenRelease(t *testing.T, paths Paths, printed string) {
	t.Helper()
	writeHostProgram(t, filepath.Join(paths.BinDir(), "qwen"), []byte("#!/bin/sh\nprintf '%s\\n' '"+printed+"'\n"), 0o700)
}

// qwenUnkeyedLaunch restores a seat's user and project notes into box and
// takes it straight after, and reports what the box's projects/ held, whether
// its user notes were restored, and what the take left out.
func qwenUnkeyedLaunch(t *testing.T, box sandbox.Sandbox, paths Paths) ([]os.DirEntry, bool,
	map[string]executorkeep.LeftOutReason, int) {
	t.Helper()
	ctx, r := t.Context(), NewQwenCode()
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: qwenProjects + "/" + memoryKeyToken + "/memory/MEMORY.md", Content: "- [a](project/a.md) — a\n"},
		{Path: qwenMemoryDir + "/memories/MEMORY.md", Content: "- [b](user/b.md) — b\n"}}}
	req := sandbox.RunRequest{Memory: mem}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	projects, _ := os.ReadDir(filepath.Join(paths.Home, qwenProjects))
	user, err := os.ReadFile(filepath.Join(paths.QwenMemoryDir(), "memories", "MEMORY.md"))
	take, takeErr := r.TakeMemory(ctx, box, nil, nil, true)
	if takeErr != nil {
		t.Fatal(takeErr)
	}
	return projects, err == nil && string(user) == "- [b](user/b.md) — b\n", leftByPath(take), len(take.Changes)
}

// A QWEN BOX TOO LONG TO KEY RUNS WITH MEMORY OFF AND NAMES ITS PROJECT NOTES
// UNKEYED, ON EVERY RELEASE: its workspace's realpath is past 255 UTF-16
// units, so its launch turns memory off ([qwenMemoryFits]), the seat's
// project notes are neither restored nor taken and the take names them
// `unkeyed`, while its user notes, which no key names, are restored as any
// box's, on the oldest release and the newest read alike.
//
// Mutation: key a path past 255 units under either rule, or keep memory on
// there, and the case goes red.
func TestAQwenBoxTooLongToKeyLeavesItsProjectNotesUnkeyed(t *testing.T) {
	t.Parallel()
	for _, release := range []string{qwenRelease(), qwenKeyNewestRead} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			setQwenRelease(t, paths, release)
			// Inside the home and named relative to it, as a direct box refuses a
			// workspace that escapes it.
			rel := filepath.Join(strings.Repeat("l", 120), strings.Repeat("m", 120))
			if err := os.MkdirAll(filepath.Join(paths.Home, rel), 0o755); err != nil {
				t.Fatal(err)
			}
			ws := filepath.Join(paths.Home, sandbox.WorkspaceSubdir)
			if err := os.RemoveAll(ws); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(rel, ws); err != nil {
				t.Fatal(err)
			}
			realpath, err := boxWorkspace(t.Context(), box, paths)
			if err != nil {
				t.Fatal(err)
			}
			if qwenMemoryFits(realpath) {
				t.Fatalf("the workspace %q is within %d units; the case proves nothing", realpath, qwenKeyMax)
			}
			projects, user, left, changes := qwenUnkeyedLaunch(t, box, paths)
			if len(projects) != 0 || !user || changes != 0 || left[qwenProjects+"/"+memoryKeyToken] != executorkeep.LeftUnkeyed {
				t.Errorf("projects/ holds %v, the user notes restored: %v, the take changes %d and leaves out %v: "+
					"want the user notes alone restored and the project notes named unkeyed", projects, user,
					changes, left)
			}
		})
	}
}

// A QWEN BOX WHOSE RELEASE NO RULE WAS MEASURED FOR LEAVES ITS PROJECT NOTES
// UNKEYED: a box whose `qwen --version` prints a pre-release of a release
// before the newest read, nothing this build reads, or a release older than
// the build runs keys no directory, so its launch restores none of the seat's
// project notes and the take, the run having written none, names them
// unkeyed, while its user notes, which no key names, are restored; the same
// box printing a measured release, or a pre-release of the newest read or a
// later one, keys them.
//
// Mutations, each red: key an unread release by the newest rule or the oldest;
// key a release older than the build runs; key a pre-release of 0.30.8, or
// none; drop the row's Reads.
func TestAQwenBoxWhoseReleaseNoRuleWasMeasuredForLeavesItsProjectNotesUnkeyed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		printed string
		keyed   bool
	}{
		{"0.30.9-nightly.20261220.15911151", true},
		{"0.31.0-preview.1", true},
		{"0.30.8-nightly.20261219.ae885622", false},
		{"0.29.4-preview.0", false},
		{"", false},
		{"qwen code", false},
		{"0.28.3", false},
		{qwenRelease(), true},
		{qwenKeyNewestRead, true},
	} {
		t.Run(tc.printed, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			setQwenRelease(t, paths, tc.printed)
			projects, user, left, changes := qwenUnkeyedLaunch(t, box, paths)
			unkeyed := left[qwenProjects+"/"+memoryKeyToken] == executorkeep.LeftUnkeyed
			if !user || changes != 0 || unkeyed == tc.keyed || (len(projects) == 1) != tc.keyed {
				t.Errorf("printing %q, projects/ holds %v, the user notes restored: %v, the take changes %d and "+
					"leaves out %v: want the project notes keyed: %v", tc.printed, projects, user, changes, left,
					tc.keyed)
			}
		})
	}
}

// A QWEN SEAT'S PROJECT NOTES FOLLOW IT ACROSS AN UPDATE OF ITS BOX'S QWEN:
// each launch restores the seat's notes under the key of the release the box
// runs then, the last launch's directory emptied, and the take after it hands
// back what the run wrote there under the token, so a seat whose last run was
// on 0.28.4 finds every note on 0.30.9's key, the one its earlier run wrote
// among them, and its 0.30.9 run's note is taken.
//
// Mutations, each red: key by the sanitized rule whatever the release, or by
// the hashed one; drop the row's Reads, so no launch reads the release.
func TestAQwenSeatsProjectNotesFollowItAcrossAnUpdate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to string }{
		{"0.28.4 to 0.30.9", qwenRelease(), qwenKeyNewestRead},
		{"across the boundary", qwenKeyLastSanitized, qwenKeyHashedFrom},
		{"no update", qwenKeyNewestRead, qwenKeyNewestRead},
		{"back to 0.28.4", qwenKeyNewestRead, qwenRelease()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, box, _ := memoryBox(t)
			r, paths := NewQwenCode(), PathsFor(box)
			stored := qwenProjects + "/" + memoryKeyToken + "/memory/"
			mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: stored + "MEMORY.md", Content: "- [deploys](deploys.md) — deploy day\n"},
				{Path: stored + "deploys.md", Content: "Fridays\n"}}}
			req := sandbox.RunRequest{Memory: mem}
			var keys []string
			for _, run := range []struct{ release, note string }{{tc.from, "first.md"}, {tc.to, "second.md"}} {
				setQwenRelease(t, paths, run.release)
				qwenLaunch(t, r, box, paths, req)
				realpath, err := filepath.EvalSymlinks(filepath.Join(paths.Home, sandbox.WorkspaceSubdir))
				if err != nil {
					t.Fatal(err)
				}
				key, ok := qwenProjectKey(memoryFacts{Realpath: realpath, Release: run.release})
				if !ok {
					t.Fatalf("the test box's workspace %q has no key on %s", realpath, run.release)
				}
				keys = append(keys, key)
				projects, _ := os.ReadDir(filepath.Join(paths.Home, qwenProjects))
				if len(projects) != 1 || projects[0].Name() != key {
					t.Errorf("on %s projects/ holds %v, want %s's key %s alone", run.release, projects,
						run.release, key)
				}
				for _, f := range mem.Files {
					at := filepath.Join(paths.Home, qwenProjects, key, "memory", path.Base(f.Path))
					if got, err := os.ReadFile(at); err != nil || string(got) != f.Content {
						t.Errorf("on %s %s reads %q (%v), want the seat's %q", run.release, at, got, err, f.Content)
					}
				}
				put(t, paths.Home, qwenProjects+"/"+key+"/memory/"+run.note, run.note+" on "+run.release+"\n")
				take, err := r.TakeMemory(ctx, box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				changes := changesByPath(take)
				c := changes[stored+run.note]
				if len(changes) != 1 || c.Captured == nil || !take.LeftOut.Empty() {
					t.Fatalf("on %s the take is %v, left out %v: want %s alone, under the token", run.release,
						keysOf(changes), take.LeftOut, run.note)
				}
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: stored + run.note, Content: *c.Captured})
			}
			if hashed := func(rel string) bool { return releaseAtLeast(rel, qwenKeyHashedFrom) }; hashed(tc.from) !=
				hashed(tc.to) && keys[0] == keys[1] {
				t.Fatalf("%s and %s key the box alike, %s; the case proves nothing", tc.from, tc.to, keys[0])
			}
		})
	}
}

// qwenLaunch launches as a run's launch does: where the box's last run kept
// its notes read and kept ([Runner.lastStated]), the scopes emptied and the
// seat's memory restored. The box's setup is known, as a real launch's is: a
// first launch lists it, and a later one carries the last one's record on.
func qwenLaunch(t *testing.T, r *Runner, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest) {
	t.Helper()
	ctx := t.Context()
	req.MemorySetup = sandbox.MemorySetup{Made: true}
	if raw, err := os.ReadFile(paths.memoryLaunchRecord()); err == nil {
		req.MemorySetup = sandbox.MemorySetup{From: memoryLaunchDigest(raw)}
	}
	stated, err := r.lastStated(ctx, box, paths)
	if err != nil {
		t.Fatal(err)
	}
	cleared, err := r.clearMemory(ctx, box, paths, req, stated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, cleared); err != nil {
		t.Fatal(err)
	}
}

// A QWEN RUN'S NOTES ARE KEPT WHATEVER KEY IT USED: where its Qwen kept its
// project notes in a directory the launch did not predict (an unread release,
// an early pre-release, one updated under the run, an unmeasured rule), the
// take carries what the run added there under the token, names its version of a
// note the seat held (`held_by_seat`) and no directory the launch made, and the
// next launch restores and takes there. Of two, the one a measured rule names
// is the seat's; where neither or both are, none is ([qwenStatedProjects]).
//
// Mutations, each red: drop the row's Stated; restore a keyed scope at both places;
// refuse two one rule singles out, or take one of two rules both name; judge the stated
// place under the home; name the launch's own as another key; count the restore as the
// run's write, by its time or the home's path in it; pass over a linked place; count a stray.
func TestAQwenRunsNotesAreKeptWhateverKeyItUsed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, printed string
		dirs          func(sanitized, hashed string) []string
		// updated is what the box's Qwen prints once the run began, "" as before.
		updated string
		// ambiguous is a row of which nothing is taken: each directory named
		// other_key, and the scope unkeyed where the launch predicted none.
		ambiguous bool
		// held is a row whose run also wrote, there, a note the seat held.
		held bool
		// linked is a row whose run left that directory a link: refused as a place.
		linked bool
		// stray is a row whose second directory is a link no rule names.
		stray bool
	}{
		{name: "unreadable version", printed: "qwen code",
			dirs: func(_, h string) []string { return []string{h} }},
		{name: "pre-release below the boundary", printed: "0.29.4-preview.0",
			dirs: func(_, h string) []string { return []string{h} }},
		{name: "key changed under the run", printed: qwenRelease(), updated: qwenKeyNewestRead,
			dirs: func(_, h string) []string { return []string{h} }},
		{name: "a rule no release measured has", printed: qwenKeyUnread,
			dirs: func(string, string) []string { return []string{"-tmp-a-later-rule-0123"} }},
		{name: "that directory a link", printed: qwenKeyUnread, linked: true,
			dirs: func(string, string) []string { return []string{"-elsewhere"} }},
		{name: "the launch's place left alone", printed: qwenKeyUnread, held: true,
			dirs: func(string, string) []string { return []string{"-elsewhere"} }},
		{name: "two, one by a measured rule", printed: "qwen code",
			dirs: func(s, _ string) []string { return []string{s, "-elsewhere"} }},
		{name: "one, beside a stray link", printed: qwenKeyUnread, stray: true,
			dirs: func(string, string) []string { return []string{"-elsewhere", "-a-stray"} }},
		{name: "two, neither by a measured rule", printed: qwenKeyUnread, ambiguous: true,
			dirs: func(string, string) []string { return []string{"-elsewhere", "-yet-elsewhere"} }},
		{name: "two, each by a measured rule", printed: "qwen code", ambiguous: true,
			dirs: func(s, h string) []string { return []string{h, s} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, box, _ := memoryBox(t)
			r, paths := NewQwenCode(), PathsFor(box)
			setQwenRelease(t, paths, tc.printed)
			stored := qwenProjects + "/" + memoryKeyToken + "/memory/"
			mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: stored + "deploys.md", Content: "Fridays\n"},
				{Path: stored + "home.md", Content: "read ${BOX_HOME}/a.md\n"}}}
			req := sandbox.RunRequest{Memory: mem}
			qwenLaunch(t, r, box, paths, req)
			if tc.updated != "" {
				setQwenRelease(t, paths, tc.updated)
			}
			realpath, sanitized, hashed := qwenWorkspaceKeys(t, paths)
			dirs := tc.dirs(sanitized, hashed)
			for _, d := range dirs {
				put(t, paths.Home, qwenProjects+"/"+d+"/memory/first.md", "written in "+d+"\n")
			}
			if tc.held {
				put(t, paths.Home, qwenProjects+"/"+dirs[0]+"/memory/deploys.md", "Mondays\n")
			}
			target := filepath.Join(paths.Home, "dotfiles", "notes")
			if tc.linked {
				moveBehindLink(t, filepath.Join(paths.Home, qwenProjects, dirs[0]), target)
			}
			if tc.stray {
				moveBehindLink(t, filepath.Join(paths.Home, qwenProjects, dirs[1]), target)
			}
			take, err := r.TakeMemory(ctx, box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			changes, left := changesByPath(take), leftByPath(take)
			if tc.linked {
				want := map[string]executorkeep.LeftOutReason{qwenProjects + "/" + memoryKeyToken: executorkeep.LeftPlaceUnusable,
					qwenProjects + "/" + dirs[0]: executorkeep.LeftOtherKey}
				if len(changes) != 0 || !maps.Equal(left, want) {
					t.Errorf("the take changes %v and leaves out %v, want nothing taken through the link and %v",
						keysOf(changes), left, want)
				}
				qwenLaunch(t, r, box, paths, req)
				at := filepath.Join(paths.Home, readLaunchRecord(t, box).Places[qwenProjects])
				if fi, err := os.Lstat(at); err != nil || !fi.IsDir() || readBoxFile(at, "memory/deploys.md") != "Fridays\n" ||
					readBoxFile(target, "memory/first.md") == "" || readBoxFile(target, "memory/deploys.md") != "" {
					t.Errorf("the next launch did not restore the seat's note in a directory of its own at %s (%v)", at, err)
				}
				return
			}
			if tc.ambiguous {
				token := qwenProjects + "/" + memoryKeyToken
				want := map[string]executorkeep.LeftOutReason{token: executorkeep.LeftUnkeyed}
				if _, keyed := qwenProjectKey(memoryFacts{Realpath: realpath, Release: releaseOf(tc.printed),
					Prerelease: prereleaseOf(tc.printed)}); keyed {
					want[token] = executorkeep.LeftPlaceUnchecked
				}
				for _, d := range dirs {
					want[qwenProjects+"/"+d] = executorkeep.LeftOtherKey
				}
				if len(changes) != 0 || !maps.Equal(left, want) {
					t.Errorf("the take changes %v and leaves out %v: want nothing taken, %v left out", keysOf(changes),
						left, want)
				}
				for _, f := range take.LeftOut.Files {
					if (f.Size > 0) != (f.Why == executorkeep.LeftOtherKey) {
						t.Errorf("%s (%s) is sized %d: want another key's directory sized, and it alone", f.Path, f.Why, f.Size)
					}
				}
				return
			}
			c := changes[stored+"first.md"]
			if len(changes) != 1 || c.Captured == nil || *c.Captured != "written in "+dirs[0]+"\n" {
				t.Fatalf("the take changes %v: want first.md from %s alone", keysOf(changes), dirs[0])
			}
			if tc.held {
				if left[stored+"deploys.md"] != executorkeep.LeftHeldBySeat {
					t.Errorf("the run's version of the seat's note is named %q, want %q", left[stored+"deploys.md"],
						executorkeep.LeftHeldBySeat)
				}
				delete(left, stored+"deploys.md")
			}
			for p, why := range left {
				if p != qwenProjects+"/"+dirs[len(dirs)-1] || len(dirs) == 1 || why != executorkeep.LeftOtherKey {
					t.Errorf("the take leaves out %s (%s)", p, why)
				}
			}
			mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: stored + "first.md", Content: *c.Captured})
			qwenLaunch(t, r, box, paths, req)
			projects, _ := os.ReadDir(filepath.Join(paths.Home, qwenProjects))
			if len(projects) != 1 || projects[0].Name() != dirs[0] {
				t.Fatalf("the next launch restored into %v, want %s alone, where the run kept them", projects, dirs[0])
			}
			for _, f := range mem.Files {
				at := filepath.Join(paths.Home, qwenProjects, dirs[0], "memory", path.Base(f.Path))
				if got, err := os.ReadFile(at); err != nil || string(got) != inBox(paths, f.Content) {
					t.Errorf("%s reads %q (%v), want the seat's %q", at, got, err, f.Content)
				}
			}
			put(t, paths.Home, qwenProjects+"/"+dirs[0]+"/memory/second.md", "and then\n")
			if take, err = r.TakeMemory(ctx, box, nil, nil, true); err != nil {
				t.Fatal(err)
			}
			if changes = changesByPath(take); len(changes) != 1 || changes[stored+"second.md"].Captured == nil ||
				!take.LeftOut.Empty() {
				t.Errorf("the next take changes %v, leaves out %v: want second.md alone", keysOf(changes), take.LeftOut)
			}
		})
	}
}

// qwenKeyUnread is a release past every one whose bundle was read: it keys by
// the newest rule, which nothing measured of it.
const qwenKeyUnread = "0.31.0"

// qwenWorkspaceKeys is the realpath of the box's workspace, and its key by each
// measured rule.
func qwenWorkspaceKeys(t *testing.T, paths Paths) (realpath, sanitized, hashed string) {
	t.Helper()
	realpath, err := filepath.EvalSymlinks(filepath.Join(paths.Home, sandbox.WorkspaceSubdir))
	if err != nil {
		t.Fatal(err)
	}
	sanitized, _ = qwenSanitized(realpath)
	return realpath, sanitized, qwenHashedKey(sanitized, realpath)
}

// ANOTHER DIRECTORY IS THE RUN'S ONLY WHERE ITS QWEN MAY HAVE KEYED OTHERWISE
// THAN THE LAUNCH, which wrote nothing at the launch's place: the launch's
// release unread or past those read, or another at the take, whose own rule, if
// read, names it. Else it is a Qwen started elsewhere, named `other_key`, never
// kept for the next launch. A launch on a release read places by its rule. The
// dream's state goes as the notes do, taken there and restored there: what the
// seat held stands. A file the row does not declare is never taken from there.
//
// Mutations, each red: drop the release comparison; adopt where the take reads
// none; adopt any name after an update to a release read; adopt at a launch;
// let what a run showed outrank a measured rule; record no release; take the
// run's version of a held file; carry markdown alone there, or every file.
func TestAQwenRunsOtherDirectoryIsItsOwnOnlyWhereItsKeyMayHaveChanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	token := qwenProjects + "/" + memoryKeyToken
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: token + "/memory/deploys.md", Content: "Fridays\n"},
		{Path: token + "/meta.json", Content: "{\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\"\n}\n"}}}}
	const elsewhere, unread = "-elsewhere", "qwen code"
	hashed := "" // the workspace's, had once a launch made it
	launch := func(printed string) memoryLaunch {
		setQwenRelease(t, paths, printed)
		qwenLaunch(t, r, box, paths, req)
		_, _, hashed = qwenWorkspaceKeys(t, paths)
		return readLaunchRecord(t, box)
	}
	for _, tc := range []struct {
		name, launch, take string
		// rekeyed is a run that wrote at the hashed key, not elsewhere; old a
		// launch record of a build that kept no release.
		rekeyed, old, adopted bool
	}{
		{name: "unread at the launch", launch: unread, take: unread, adopted: true},
		{name: "past those read at the launch", launch: qwenKeyUnread, take: qwenKeyUnread, adopted: true},
		{name: "a record with no release", launch: qwenKeyNewestRead, take: qwenKeyNewestRead, old: true, adopted: true},
		{name: "updated to one read", launch: qwenRelease(), take: qwenKeyNewestRead, rekeyed: true, adopted: true},
		{name: "updated past those read", launch: qwenKeyNewestRead, take: qwenKeyUnread, adopted: true},
		{name: "updated to a pre-release", launch: qwenKeyNewestRead, take: qwenKeyUnread + "-preview.0", adopted: true},
		{name: "updated to one read, another name", launch: qwenKeyHashedFrom, take: qwenKeyNewestRead},
		{name: "unread at the take", launch: qwenRelease(), take: unread, rekeyed: true},
		{name: "one release read", launch: qwenKeyNewestRead, take: qwenKeyNewestRead},
	} {
		// Each case launches where no run showed another place, the last's gone.
		for _, last := range []string{paths.memoryStated(QwenCodeName), filepath.Join(paths.Home, qwenProjects)} {
			if err := os.RemoveAll(last); err != nil {
				t.Fatal(err)
			}
		}
		rec := launch(tc.launch)
		if rec.Release != releaseOf(tc.launch) {
			t.Errorf("%s: the launch recorded the release %q, want %q", tc.name, rec.Release, releaseOf(tc.launch))
		}
		if rec.Release = ""; tc.old {
			if _, err := writeMemoryLaunch(ctx, box, paths, nil, rec); err != nil {
				t.Fatal(err)
			}
		}
		setQwenRelease(t, paths, tc.take)
		dir := elsewhere
		if tc.rekeyed {
			dir = hashed
		}
		put(t, paths.Home, qwenProjects+"/"+dir+"/memory/first.md", "first\n")
		put(t, paths.Home, qwenProjects+"/"+dir+"/meta.json", "{\n  \"lastDreamAt\": \"2026-12-21T09:00:00.000Z\",\n"+
			"  \"lastExtractionAt\": \"2026-12-21T09:00:00.000Z\"\n}\n")
		put(t, paths.Home, qwenProjects+"/"+dir+"/dream-baseline.json", "{}")
		put(t, paths.Home, qwenProjects+"/"+dir+"/undeclared.json", "{}")
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		changed, left := []string{}, map[string]executorkeep.LeftOutReason{qwenProjects + "/" + dir: executorkeep.LeftOtherKey}
		kept := ""
		if tc.adopted {
			changed = []string{token + "/dream-baseline.json", token + "/memory/first.md", token + "/meta.json"}
			left = map[string]executorkeep.LeftOutReason{token + "/undeclared.json": executorkeep.LeftNeverCarried}
			if rec.Places[qwenProjects] != "" { // else the launch restored nothing the run could change
				left[token+"/meta.json"] = executorkeep.LeftStateFile // held by the seat, and no note's text
			}
			kept = filepath.Join(paths.Home, qwenProjects, dir)
		}
		if got := takenPaths(take); !slices.Equal(got, changed) || !maps.Equal(leftByPath(take), left) {
			t.Errorf("%s: the take changes %v and leaves out %v, want %v and %v", tc.name, got, leftByPath(take), changed, left)
		}
		if got, _ := os.ReadFile(paths.memoryStated(QwenCodeName)); string(got) != kept {
			t.Errorf("%s: the box keeps %q for its next launch, want %q", tc.name, got, kept)
		}
	}
	if rec := launch(unread); len(rec.Places) != 0 {
		t.Errorf("a launch after an update since the take restored at %v, want nowhere", rec.Places)
	}
	put(t, paths.Home, qwenProjects+"/"+elsewhere+"/memory/first.md", "first\n")
	if rec := launch(unread); rec.Places[qwenProjects] != qwenProjects+"/"+elsewhere {
		t.Errorf("a launch whose release is unread restored at %v, want where the run showed", rec.Places)
	}
	for _, f := range req.Memory.Files {
		at := qwenProjects + "/" + elsewhere + strings.TrimPrefix(f.Path, token)
		if got := readBoxFile(paths.Home, at); got != f.Content {
			t.Errorf("where the run showed, %s reads %q, want the seat's %q", at, got, f.Content)
		}
	}
	if rec := launch(qwenKeyNewestRead); rec.Places[qwenProjects] != qwenProjects+"/"+hashed {
		t.Errorf("a launch on a release read restored at %v, want by its rule", rec.Places)
	}
}

// A QWEN RUN THAT WROTE AT THE LAUNCH'S PLACE KEPT ITS NOTES THERE, whatever a
// Qwen started elsewhere in the box left beside it, though its key may have
// changed: the launch's place is taken, the other directory named `other_key`,
// and the next launch restores at the launch's place. A write is a note added,
// changed or removed, in the launch record's own second too, or in a box that
// cannot time it; a status changed since, as a clock stepped back before the
// record leaves the restore's; the extractor's own state, its cursor too, which
// never travels; or a directory the box cannot list (`unlisted`).
//
// Mutations, each red: adopt a lone other directory whatever that place shows;
// judge it by time alone, or by content alone; count no file the row never
// carries, or none it cannot list; list a scope's files before what lies beside.
func TestAQwenRunThatWroteAtTheLaunchsPlaceKeepsItsNotesThere(t *testing.T) {
	t.Parallel()
	const note = "/memory/deploys.md"
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	setQwenRelease(t, paths, qwenKeyUnread)
	token := qwenProjects + "/" + memoryKeyToken
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: token + note, Content: "Fridays\n"}}}}
	stateless := noStat{homeBox: asHomeBox(box), prelude: withoutStat}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	add := func(own string) { put(t, own, "memory/x.md", "x\n") }
	qwenLaunch(t, r, box, paths, req)
	own := readLaunchRecord(t, box).Places[qwenProjects]
	at := filepath.Join(paths.Home, own)
	// Each case's run follows the launch the last one ends with.
	for _, tc := range []struct {
		name string
		// later is a run that wrote after the launch record's second, untimed a
		// box with no stat.
		later, untimed bool
		wrote          func(own string)
		// changed is the note the take changes, gone where the run removed it.
		changed string
		gone    bool
		// unlisted is a run that left there what a listing cannot walk.
		unlisted bool
	}{
		{name: "a note added", wrote: add, changed: "/memory/x.md"},
		{name: "a note added later", later: true, wrote: add, changed: "/memory/x.md"},
		{name: "a note added, untimed", untimed: true, wrote: add, changed: "/memory/x.md"},
		{name: "a note changed", wrote: func(own string) { put(t, own, note, "Mondays\n") }, changed: note},
		{name: "a note removed", changed: note, gone: true, wrote: func(own string) { must(os.Remove(own + note)) }},
		{name: "every note removed, its directory too", changed: note, gone: true,
			wrote: func(own string) { must(os.RemoveAll(own)) }},
		{name: "a clock stepped back before the record", later: true,
			wrote: func(own string) { must(os.Chmod(own+note, 0o600)) }},
		{name: "the extractor's state", wrote: func(own string) { put(t, own, "meta.json", "{}\n") }, changed: "/meta.json"},
		{name: "the extractor's cursor", wrote: func(own string) { put(t, own, "extract-cursor.json", "{}\n") }},
		{name: "a directory it locked", unlisted: true, wrote: func(own string) { lockedDir(t, own, "locked") }},
	} {
		if tc.later {
			pastSecond(t, t.TempDir(), fileCtime(t, paths.memoryLaunchRecord()))
		}
		tc.wrote(at)
		put(t, paths.Home, qwenProjects+"/-elsewhere/memory/y.md", "y\n")
		in := box
		if tc.untimed {
			in = stateless
		}
		take, err := r.TakeMemory(ctx, in, nil, nil, true)
		must(err)
		var want []string
		switch {
		case tc.gone:
			want = []string{"-" + token + tc.changed}
		case tc.changed != "":
			want = []string{token + tc.changed}
		}
		if got := takenPaths(take); !slices.Equal(got, want) {
			t.Errorf("%s: the take changes %v, want %v", tc.name, got, want)
		}
		left := map[string]executorkeep.LeftOutReason{qwenProjects + "/-elsewhere": executorkeep.LeftOtherKey}
		if tc.unlisted {
			left[token] = executorkeep.LeftUnlisted
			must(os.Chmod(filepath.Join(at, "locked"), 0o700))
		}
		if got := leftByPath(take); !maps.Equal(got, left) {
			t.Errorf("%s: the take leaves out %v, want %v", tc.name, got, left)
		}
		if listing, _ := os.ReadFile(paths.memoryListing()); !besideFirst(listing) {
			t.Errorf("%s: the listing begins %.40q, want what lies beside the scope first", tc.name, listing)
		}
		qwenLaunch(t, r, in, paths, req)
		if projects, _ := os.ReadDir(filepath.Join(paths.Home, qwenProjects)); len(projects) != 1 ||
			path.Join(qwenProjects, projects[0].Name()) != own {
			t.Fatalf("%s: the next launch restored into %v, want %s alone", tc.name, projects, own)
		}
	}
}

// NO DIRECTORY BESIDE A SEAT'S PROJECT NOTES GOES UNNAMED WHERE THE SCOPE ITSELF
// IS LEFT OUT: where the place a run kept them at is refused, a checkout in
// Qwen's own root; where the launch could not empty projects/; and where its
// record does not read, whose own place is named too, nothing telling it apart.
// A projects/ that could not be emptied says nothing of where the run kept its
// notes, so the next launch that can empty it restores by its rule. One the box
// cannot list names none, so the scope is `unlisted`, though its own place reads.
//
// Mutations, each red: name nothing beside a scope not looked in; read what an
// unemptied projects/ holds as the run's; call a scope listed whole where the
// listing beside it failed.
func TestEveryDirectoryBesideAQwenScopeLeftOutIsNamed(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	setQwenRelease(t, paths, qwenKeyUnread)
	token := qwenProjects + "/" + memoryKeyToken
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: token + "/memory/deploys.md", Content: "Fridays\n"}}}}
	takes := func(name string, want map[string]executorkeep.LeftOutReason) {
		t.Helper()
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		// A take names so many and counts the rest.
		left, more := leftByPath(take), max(0, len(want)-executorkeep.LeftOutNamedMax)
		named := maps.Clone(want)
		maps.DeleteFunc(named, func(p string, why executorkeep.LeftOutReason) bool { return left[p] != why })
		if len(take.Changes) != 0 || !maps.Equal(left, named) || len(left) != len(want)-more || take.LeftOut.More != more {
			t.Errorf("%s: the take changes %v and leaves out %v and %d more, want nothing and %v", name, takenPaths(take),
				left, take.LeftOut.More, want)
		}
	}
	qwenLaunch(t, r, box, paths, req)
	own := readLaunchRecord(t, box).Places[qwenProjects]
	put(t, paths.Home, qwenProjects+"/-checkout/.git/HEAD", "ref: refs/heads/main\n")
	put(t, paths.Home, qwenProjects+"/-checkout/memory/first.md", "first\n")
	takes("a checkout", map[string]executorkeep.LeftOutReason{token: executorkeep.LeftInCheckout,
		qwenProjects + "/-checkout": executorkeep.LeftOtherKey})
	if err := os.RemoveAll(paths.memoryStated(QwenCodeName)); err != nil {
		t.Fatal(err)
	}

	put(t, paths.Home, own+"/memory/x.md", "x\n")
	lockedDir(t, paths.Home, qwenProjects+"/-stale/locked")
	qwenLaunch(t, r, box, paths, req)
	if rec := readLaunchRecord(t, box); !slices.Equal(rec.Uncleared, []string{token}) {
		t.Fatalf("the launch named %v uncleared, want %s", rec.Uncleared, token)
	}
	takes("not emptied", map[string]executorkeep.LeftOutReason{token: executorkeep.LeftPlaceUnusable,
		qwenProjects + "/-stale": executorkeep.LeftOtherKey})
	if err := os.Chmod(filepath.Join(paths.Home, qwenProjects, "-stale", "locked"), 0o700); err != nil {
		t.Fatal(err)
	}
	qwenLaunch(t, r, box, paths, req)
	if at := readLaunchRecord(t, box).Places[qwenProjects]; at != own {
		t.Errorf("the next launch restored at %s, want %s", at, own)
	}

	put(t, paths.Home, qwenProjects+"/-elsewhere/memory/y.md", "y\n")
	projects := filepath.Join(paths.Home, qwenProjects)
	if err := os.Chmod(projects, 0o300); err != nil {
		t.Fatal(err)
	}
	takes("a projects/ that lists nothing", map[string]executorkeep.LeftOutReason{token: executorkeep.LeftUnlisted})
	if err := os.Chmod(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.memoryLaunchRecord(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	unread := map[string]executorkeep.LeftOutReason{token: executorkeep.LeftUnkeyed, own: executorkeep.LeftOtherKey,
		qwenProjects + "/-elsewhere": executorkeep.LeftOtherKey}
	for _, s := range qwenFolderScopes { // what a run shares with its box's setup
		unread[s.stored()] = executorkeep.LeftSetupUnknown
	}
	takes("a record that does not read", unread)
}

// A PRE-RELEASE NAMES THE RELEASE IT BUILDS TOWARD, a bare release or a word
// that is no release none, read as a release is read.
//
// Mutation: read a bare release as a pre-release, or the word after the
// hyphen, and a case goes red.
func TestAPreReleaseNamesTheReleaseItBuildsToward(t *testing.T) {
	t.Parallel()
	for printed, want := range map[string]string{"0.30.9-nightly.20261220.15911151": "0.30.9",
		"v0.31.0-preview.1": "0.31.0", "qwen 0.29.4-preview.0 (x)": "0.29.4", "0.30.9": "", "": "",
		"qwen code": "", "0.30-nightly.1": "", "0.30.9.1-rc.1": ""} {
		if got := prereleaseOf(printed); got != want {
			t.Errorf("%q names the pre-release of %q, want %q", printed, got, want)
		}
	}
}

// QWEN CODE'S SKILLS UNDER ITS WORKING DIRECTORY ARE THE SEAT'S, NEVER ONE OF
// THE RUN'S NAMESPACE (#2612): a skill the seat kept comes back where 0.28.4
// lists project skills, `workspace/.qwen/skills/`; one its skill review wrote
// there in the turn is taken as a skill; one whose name, frontmatter or
// directory, is the run's namespace's would hide the run's own skill of that
// name from any of its folders (measured, 0.28.4 and 0.35.1), and is left out as
// delivered; and the run's own skills, installed in its own directory, are never
// taken.
//
// Mutations, each red: drop the skills scope; drop the row's Reserved; take
// the namespace by directory name alone.
func TestQwensProjectSkillsAreTheSeatsNeverTheRunsNamespace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	kept := qwenWorkSkills + "/kept/SKILL.md"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: kept, Content: "---\nname: kept\ndescription: the seat's\n---\nKeep it.\n"}}}
	req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(paths.Home, kept)); err != nil || !strings.Contains(string(got), "Keep it.") {
		t.Fatalf("the seat's skill came back as %q (%v)", got, err)
	}
	reviewed := qwenWorkSkills + "/auto-skill-probe-steps/SKILL.md"
	put(t, paths.Home, reviewed, "---\nname: probe-steps\ndescription: how\nsource: auto-skill\n---\nGlob.\n")
	hides := []string{qwenWorkSkills + "/crewlet-probe/SKILL.md"}
	put(t, paths.Home, hides[0], "no frontmatter\n")
	for _, dir := range []string{qwenWorkSkills, sandbox.WorkspaceSubdir + "/.agents/skills", ".qwen/skills", ".agents/skills"} {
		put(t, paths.Home, dir+"/probe/SKILL.md", "---\nname: crewlet-probe\ndescription: d\n---\nx\n")
		hides = append(hides, dir+"/probe/SKILL.md")
	}
	put(t, paths.QwenSkills(), "crewlet-probe/SKILL.md", "---\nname: crewlet-probe\ndescription: the run's\n---\nx\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	if c, ok := changes[reviewed]; !ok || c.Kind != executorkeep.FileSkill || len(changes) != 1 {
		t.Errorf("the take changes %v, want the review's skill alone, as a skill", keysOf(changes))
	}
	left := leftByPath(take)
	for _, p := range hides {
		if left[p] != executorkeep.LeftDelivered {
			t.Errorf("%s, of the run's namespace, is left out as %q, want delivered (left: %v)", p, left[p], left)
		}
	}
}

// A STORED SKILL FILE THE LAUNCH FOUND A LINK ABOVE IS NAMED BESIDE ITS SKILL'S
// CHANGES, by the stored copy's digest: a link the box's setup left stays, nothing
// is restored behind it, and unnamed the apply would read the stored file as
// another run's and leave the skill's every later change out.
//
// Mutation: record no file behind a link as skipped.
func TestAQwenSkillFileBehindALinkIsNamedBesideItsSkill(t *testing.T) {
	t.Parallel()
	const page, ref = qwenWorkSkills + "/deploy/SKILL.md", qwenWorkSkills + "/deploy/scripts/ref.md"
	_, box, _ := memoryBox(t)
	r, home := NewQwenCode(), PathsFor(box).Home
	put(t, home, "plain/ref.md", "not the seat's\n")
	link(t, filepath.Join(home, "plain"), filepath.Join(home, path.Dir(ref)))
	skill := "---\nname: deploy\ndescription: d\n---\nDeploy.\n"
	launchMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: page, Content: skill}, {Path: ref, Content: "the seat's\n"}}}, sandbox.MemorySetup{Made: true})
	if raw, err := os.ReadFile(filepath.Join(home, "plain/ref.md")); err != nil || string(raw) != "not the seat's\n" {
		t.Fatalf("the launch left %q behind the link (%v)", raw, err)
	}
	put(t, home, page, skill+"learned more\n")
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if want := map[string]string{ref: executorkeep.FileDigest("the seat's\n")}; err != nil ||
		!slices.Equal(keysOf(changesByPath(take)), []string{page}) || !maps.Equal(take.Beside, want) {
		t.Errorf("the take changes %v beside %v (%v), want %s beside %v", keysOf(changesByPath(take)), take.Beside, err,
			page, want)
	}
}

// QWEN CODE'S DREAM STATE TRAVELS WITH THE SEAT, ITS LOCKS AND CURSOR NEVER:
// each project's meta.json (its capacity dream's batch too) and
// dream-baseline.json and the home's user-memory-meta.json, so a launch restores
// each where Qwen Code reads it and a take hands back the run's rewrite, against
// its base, unloaded; the extractor's cursor, the dream's manifest, a project's
// consolidation.lock and user-memory-consolidation.lock never leave the box.
//
// Mutations, each red: put meta.json back in the row's Never; drop
// dream-baseline.json's Unloaded, or the user-memory-meta.json scope; list a
// file scope as a directory; mkdir a file scope's path at the restore.
func TestQwensDreamStateTravelsWithTheSeatAndItsLocksNever(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	setQwenRelease(t, paths, qwenKeyNewestRead)
	stored := qwenProjects + "/" + memoryKeyToken + "/"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: stored + "meta.json", Content: "{\n  \"version\": 1,\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\"\n}\n"},
		{Path: stored + "dream-baseline.json", Content: `{"version":1,"topics":{},"sessions":{}}`},
		{Path: qwenUserMeta, Content: "{\n  \"dirtyMutations\": 2,\n  \"lastDreamAt\": \"2026-12-19T09:00:00.000Z\"\n}\n"},
		{Path: stored + "memory/MEMORY.md", Content: "- [a](project/a.md) — a\n"}}}
	req := sandbox.RunRequest{Memory: mem}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatalf("restoreMemory: %v", err)
	}
	_, _, key := qwenWorkspaceKeys(t, paths)
	project := filepath.Join(paths.Home, qwenProjects, key)
	for at, want := range map[string]string{filepath.Join(project, "meta.json"): mem.Files[0].Content,
		filepath.Join(project, "dream-baseline.json"): mem.Files[1].Content,
		filepath.Join(paths.Home, qwenUserMeta):       mem.Files[2].Content} {
		if got, err := os.ReadFile(at); err != nil || string(got) != want {
			t.Errorf("%s restored as %q (%v), want the seat's %q", at, got, err, want)
		}
	}

	dreamt := "{\n  \"version\": 1,\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\",\n  \"lastCapacityDream\": {\n" +
		"    \"fingerprint\": \"f\",\n    \"pending\": {\n      \"startedAt\": \"2026-12-21T09:00:00.000Z\",\n" +
		"      \"inputHashes\": [\n        \"h\"\n      ]\n    }\n  }\n}\n"
	baseline := `{"version":1,"topics":{"project/a.md":"d"},"sessions":{}}`
	userDreamt := "{\n  \"dirtyMutations\": 0,\n  \"lastDreamAt\": \"2026-12-21T09:00:00.000Z\"\n}\n"
	rel, err := filepath.Rel(paths.Home, project)
	if err != nil {
		t.Fatal(err)
	}
	put(t, paths.Home, rel+"/meta.json", dreamt)
	put(t, paths.Home, rel+"/dream-baseline.json", baseline)
	put(t, paths.Home, rel+"/memory/.dream-operations.json", `{"version":1,"delete":[]}`)
	put(t, paths.Home, qwenUserMeta, userDreamt)
	put(t, paths.Home, rel+"/extract-cursor.json", `{"sessionId":"s","offset":9}`)
	put(t, paths.Home, rel+"/consolidation.lock", "4242\n")
	put(t, paths.Home, qwenMemoryDir+"/user-memory-consolidation.lock", "4242\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	changes := changesByPath(take)
	meta, whole := executorkeep.QwenMemoryMeta.Name(), executorkeep.WholeFile.Name()
	for p, want := range map[string][2]string{stored + "meta.json": {dreamt, meta},
		stored + "dream-baseline.json": {baseline, whole}, qwenUserMeta: {userDreamt, meta}} {
		c, ok := changes[p]
		switch {
		case !ok || c.Captured == nil || *c.Captured != want[0]:
			t.Errorf("the take hands back %s as %+v, want the run's %q", p, c, want[0])
		case c.Base == nil || c.Base.Unsplit || !c.Unloaded || !c.StateFile || c.Format != want[1]:
			t.Errorf("%s comes back with base %v, unloaded %v, state %v, format %q: want its keyed base, unloaded, "+
				"state, %s", p, c.Base, c.Unloaded, c.StateFile, c.Format, want[1])
		}
	}
	if len(changes) != 3 {
		t.Errorf("the take changes %v, want the dreams' three state files alone", keysOf(changes))
	}
	for _, f := range take.LeftOut.Files {
		if strings.Contains(f.Path, "lock") || strings.Contains(f.Path, "cursor") || strings.Contains(f.Path, "operations") {
			t.Errorf("the take names %s (%s): a lock, the cursor or a dream's manifest is never the seat's", f.Path, f.Why)
		}
	}
}

// besideFirst reports whether a listing begins with what lies beside a keyed
// scope.
func besideFirst(listing []byte) bool {
	rec, err := newListingReader(bytes.NewReader(listing)).next()
	return err == nil && rec.kind == 'S'
}
