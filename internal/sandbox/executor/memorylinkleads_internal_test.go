package executor

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// linkLead is where a case's link at a scope leads, and what a take makes of it.
type linkLead struct {
	name string

	// at plants what stands there and answers the directory the link names.
	at  func(t *testing.T, home string) string
	why executorkeep.LeftOutReason // "" for a take through the link
}

// linkLeadCases is every kind of place a link at a scope of Claude Code's leads.
func linkLeadCases() []linkLead {
	const head, ref = ".git/HEAD", "ref: refs/heads/main\n"
	under := func(rel string, plant ...string) func(*testing.T, string) string {
		return func(t *testing.T, home string) string {
			for _, p := range plant {
				put(t, home, p, ref)
			}
			return filepath.Join(home, rel)
		}
	}
	beyond := func(rel string, plant ...string) func(*testing.T, string) string {
		return func(t *testing.T, _ string) string { return under(rel, plant...)(t, t.TempDir()) }
	}
	checkout, own := executorkeep.LeftInCheckout, executorkeep.LeftHoldsHarnessFiles
	return []linkLead{
		{name: "a checkout", at: under("src/repo", "src/repo/"+head), why: checkout},
		{name: "a directory of a dotfiles checkout", at: under("dotfiles/mem", "dotfiles/"+head), why: checkout},
		{name: "a directory of a worktree", at: under("src/tree/docs", "src/tree/.git"), why: checkout},
		{name: "a checkout's own .git", at: under("src/repo/.git", "src/repo/"+head), why: checkout},
		{name: "a checkout beyond the home", at: beyond("repo/docs", "repo/"+head), why: checkout},
		{name: "a directory holding a checkout", at: under("src", "src/a/repo/"+head), why: checkout},
		{name: "a checkout in the workspace", why: checkout,
			at: under(sandbox.WorkspaceSubdir+"/repo/docs", sandbox.WorkspaceSubdir+"/repo/"+head)},
		{name: "the home", at: under(""), why: own},
		{name: "a directory holding the home", why: own,
			at: func(_ *testing.T, home string) string { return filepath.Dir(home) }},
		{name: "another harness's own", at: under(".codex"), why: own},
		{name: "a directory of a harness's own", at: under(".codex/notes"), why: own},
		{name: "a directory holding a harness's own", at: under(".config", ".config/muse/auth.json"), why: own},
		{name: "a harness's login", at: under(".config/gcloud/x"), why: own},
		{name: "the executor's own", at: under(workDirName + "/notes"), why: own},
		{name: "a harness's own behind a link of its own", why: own,
			at: func(t *testing.T, home string) string {
				if err := os.MkdirAll(filepath.Join(home, "private/codex"), 0o755); err != nil {
					t.Fatal(err)
				}
				link(t, "private/codex", filepath.Join(home, ".codex"))
				return filepath.Join(home, "private/codex/notes")
			}},
		{name: "another home's", at: beyond("person/.claude/notes"), why: own},
		{name: "a directory holding another home's", at: beyond("person", "person/.claude/settings.json"), why: own},

		{name: "a directory of the home", at: under("dot\nfiles/mem")},
		{name: "a directory of the home, each one above the scope a link too",
			at: func(t *testing.T, home string) string {
				linkClaudeAway(t, home, true)
				return filepath.Join(home, "plain", "mem")
			}},
		{name: "a directory beyond the home", at: beyond("mem")},
		{name: "a directory of a home that is a checkout", at: under("notes/mem", head)},
		{name: "a directory of the workspace", at: under(sandbox.WorkspaceSubdir + "/notes")},
		{name: "a directory named like a checkout's", at: under("notes.git/mem", "notes.git/mem/a.git/x")},
	}
}

// linkClaudeAway makes `~/.claude` a link into a dotfiles checkout, as a person
// keeps it, and with projects also the directory of that name in it a link to a
// plain one of the home.
func linkClaudeAway(t *testing.T, home string, projects bool) {
	t.Helper()
	put(t, home, "dotfiles/.git/HEAD", "ref: refs/heads/main\n")
	move := func(from, to, target string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(home, to)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(home, from), filepath.Join(home, to)); err != nil {
			t.Fatal(err)
		}
		link(t, target, filepath.Join(home, from))
	}
	move(".claude", "dotfiles/claude", "dotfiles/claude")
	if projects {
		move("dotfiles/claude/projects", "plain/projects", "../../plain/projects")
	}
}

// linkTo leaves the scope's directory at dir a link to target, which holds the
// scope's files as the run left them, the second one changed.
func (s linkedStore) linkTo(t *testing.T, dir, target string) (edited string) {
	t.Helper()
	edited = "the second note, changed\n"
	put(t, target, s.under(s.files[0]), s.memory().Files[0].Content)
	put(t, target, s.under(s.files[1]), edited)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	link(t, target, dir)
	return edited
}

// A LINK AT A SCOPE IS TAKEN THROUGH WHEREVER IT LEADS BUT INTO A CHECKOUT OR A
// HARNESS'S OWN FILES, the home itself among them, on its physical path, under
// every shell and every find a box may have: there the scope is named for it,
// nothing is taken or called removed, and the next launch restores the seat's
// files in the link's place, touching nothing it led to.
//
// Mutations, each red: look for `.git` at the place alone, as a directory, or
// at the home; search nothing below it; let the home, one holding it, an own
// directory, one in it or one holding it pass; resolve no own directory; match
// none by name.
func TestALinkIntoACheckoutOrAHarnessesOwnIsNotTaken(t *testing.T) {
	t.Parallel()
	s := linkedStores(t)[ClaudeCodeName+" "+claudeAutoMemoryStored]
	shells := boxShellsAndTools(t)
	for _, tc := range linkLeadCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			box, mem := storesBox(t), s.memory()
			first := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
			paths, dir := PathsFor(box), s.dir(t, box)
			target := tc.at(t, paths.Home)
			edited := s.linkTo(t, dir, target)
			want := map[string]executorkeep.LeftOutReason{}
			if tc.why != "" {
				want[s.scope.stored()] = tc.why
			}
			for _, sh := range shells {
				var left executorkeep.LeftOuts
				passed := map[string]bool{}
				err := s.row.passLinkedAway(t.Context(), underShellBox{homeBox: asHomeBox(box), argv: sh.argv}, paths,
					readLaunchRecord(t, box).Places, passed, &left)
				if got := leftByPath(sandbox.MemoryTake{LeftOut: left}); err != nil || !maps.Equal(got, want) ||
					passed[s.scope.stored()] != (tc.why != "") {
					t.Errorf("under %s the link is left out as %v (%v), want %v", sh.name, got, err, want)
				}
			}
			take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			changes := changesByPath(take)
			if fi, err := os.Lstat(paths.ClaudeConfigDir()); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				want[claudeFolder] = executorkeep.LeftPlaceUnusable // the folder's own link, wherever the memory's leads
			}
			if !maps.Equal(leftByPath(take), want) {
				t.Errorf("the take leaves out %v, want %v", leftByPath(take), want)
			}
			if c, ok := changes[s.files[1]]; tc.why == "" && (!ok || c.Captured == nil || *c.Captured != edited) ||
				tc.why != "" && len(changes) != 0 {
				t.Errorf("the take changes %v", keysOf(changes))
			}
			launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{From: first})
			if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() ||
				readBoxFile(dir, s.under(s.files[1])) != mem.Files[1].Content {
				t.Errorf("the next launch did not restore the seat's files in the link's place (%v)", err)
			}
			if got := readBoxFile(target, s.under(s.files[1])); got != edited {
				t.Errorf("behind the link the run's file reads %q after the next launch", got)
			}
		})
	}
}

// A TREE PAST THE SEARCH'S BOUND IS SAID, NEVER TAKEN AS ONE HOLDING NO
// CHECKOUT, under every shell and every find a box may have; one of as many
// names as the bound, its own among them, is searched whole. The bound is the
// test's, so that no tree of [memoryLinkedMaxNames] is planted.
//
// Mutations, each red: end the search at no bound; say nothing of one ended.
func TestALinkToATreePastTheSearchsBoundIsSaid(t *testing.T) {
	t.Parallel()
	const most = 8
	_, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	for names, want := range map[int]string{most: "", most + 1: "Uscope\x00"} {
		tree, at := filepath.Join(home, "tree", strconv.Itoa(names)), filepath.Join(home, "at"+strconv.Itoa(names))
		for i := range names - 1 {
			if err := os.MkdirAll(filepath.Join(tree, strconv.Itoa(i)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link(t, tree, at)
		for _, sh := range boxShellsAndTools(t) {
			res, err := underShellBox{homeBox: asHomeBox(box), argv: sh.argv}.Exec(t.Context(), linkLeadsCommand(home, nil, most)+
				"leads scope "+shellword.Quote(at), sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || res.Stdout != want {
				t.Errorf("%s: a tree of %d names, %d searched, answers %q (exit %d, %v), want %q", sh.name, names, most,
					res.Stdout, res.ExitCode, err, want)
			}
		}
	}
}

// A LINK INTO A HOME IS JUDGED BY WHERE IT LEADS IN THAT HOME: one below a
// directory named as a harness's own is a home like any other, and a link to a
// plain directory of it is taken through, under every shell and every find a
// box may have.
//
// Mutation, red: match the names of a harness's own on the whole path.
func TestALinkInAHomeBelowADirectoryOfAHarnesssNameIsTakenThrough(t *testing.T) {
	t.Parallel()
	s := linkedStores(t)[ClaudeCodeName+" "+claudeAutoMemoryStored]
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: filepath.Join(t.TempDir(), ".codex")})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
	paths := PathsFor(box)
	if !strings.Contains(paths.Home, "/.codex/") {
		t.Fatalf("the premise: the box's home %s lies below no .codex", paths.Home)
	}
	edited := s.linkTo(t, s.dir(t, box), filepath.Join(paths.Home, "notes", "mem"))
	for _, sh := range boxShellsAndTools(t) {
		var left executorkeep.LeftOuts
		err := s.row.passLinkedAway(t.Context(), underShellBox{homeBox: asHomeBox(box), argv: sh.argv}, paths,
			readLaunchRecord(t, box).Places, map[string]bool{}, &left)
		if err != nil || !left.Empty() {
			t.Errorf("under %s the link is left out as %v (%v), want it taken through", sh.name, left, err)
		}
	}
	take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := changesByPath(take)[s.files[1]]; !ok || c.Captured == nil || *c.Captured != edited || !take.LeftOut.Empty() {
		t.Errorf("the take changes %v and leaves out %v, want the note changed behind the link",
			keysOf(changesByPath(take)), leftByPath(take))
	}
}

// A LINK TO THE HOME, OR TO WHAT HOLDS IT, IS REFUSED WHEREVER THE HOME'S OWN
// DIRECTORIES LIE: with every one of a harness's and the executor's a link to
// somewhere else, none of them tells that the link leads around them.
//
// Mutations, each red: let the home pass; let what holds it pass.
func TestALinkAroundAHomeWhoseOwnDirectoriesLieElsewhereIsRefused(t *testing.T) {
	t.Parallel()
	box := storesBox(t)
	home, elsewhere, at := filepath.Join(t.TempDir(), "home"), t.TempDir(), t.TempDir()
	own := harnessOwnDirs(PathsFor(box))
	for i, dir := range own {
		target := filepath.Join(elsewhere, strconv.Itoa(i))
		for _, made := range []string{target, filepath.Join(home, path.Dir(dir))} {
			if err := os.MkdirAll(made, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link(t, target, filepath.Join(home, dir))
	}
	for name, target := range map[string]string{"home": home, "above": filepath.Dir(home)} {
		link(t, target, filepath.Join(at, name))
		for _, sh := range boxShellsAndTools(t) {
			res, err := underShellBox{homeBox: asHomeBox(box), argv: sh.argv}.Exec(t.Context(),
				linkLeadsCommand(home, own, memoryLinkedMaxNames)+"leads scope "+shellword.Quote(filepath.Join(at, name)),
				sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || res.Stdout != "Hscope\x00" {
				t.Errorf("%s: a link to the home's %s answers %q (exit %d, %v), want it refused", sh.name, name, res.Stdout,
					res.ExitCode, err)
			}
		}
	}
}

// A LINK ABOVE A SCOPE IS THE WAY TO IT, NEVER JUDGED: a person's `~/.claude`
// kept in a dotfiles checkout, its projects a link of their own or not, keeps
// the seat's memory over two launches, each take reading through the links and
// each launch writing through them, the links standing, and names the folder alone.
//
// Mutation, red: judge a scope whose directory is reached through a link above.
func TestALinkAboveAScopeIntoACheckoutKeepsItsMemory(t *testing.T) {
	t.Parallel()
	for _, projects := range []bool{false, true} {
		t.Run("projects a link too "+strconv.FormatBool(projects), func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			home := PathsFor(box).Home
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
			launchClaudeMemory(t, r, box, mem)
			linkClaudeAway(t, home, projects)
			for _, note := range []string{"first.md", "second.md"} {
				put(t, dir, note, note+"\n")
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if got := takenPaths(take); err != nil || !slices.Equal(got, []string{cm + note}) ||
					!maps.Equal(leftByPath(take), map[string]executorkeep.LeftOutReason{claudeFolder: executorkeep.LeftPlaceUnusable}) {
					t.Fatalf("the take carried %v and left out %v (%v), want %s, and the folder that is a link", got, take.LeftOut, err, note)
				}
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + note, Content: note + "\n"})
				launchClaudeMemory(t, r, box, mem)
				for _, f := range mem.Files {
					if got := readBoxFile(dir, path.Base(f.Path)); got != f.Content {
						t.Errorf("the next launch left %s reading %q, want %q", f.Path, got, f.Content)
					}
				}
			}
			if fi, err := os.Lstat(filepath.Join(home, ".claude")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the person's link is gone (%v)", err)
			}
		})
	}
}

// EVERY SCOPE'S LINK IS JUDGED, a shared one and a keyed one too: over every
// store but a harness's own folder, a link into a checkout takes nothing and
// calls nothing removed, and so does one to where another scope of its row
// lies, which would be taken twice.
//
// Mutations, each red: judge private scopes alone; pass over the row's other
// scopes.
func TestEveryScopesLinkIsHeldToWhereItLeads(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		for _, tc := range []struct {
			name string
			why  executorkeep.LeftOutReason
		}{{"a checkout", executorkeep.LeftInCheckout}, {"another scope", executorkeep.LeftHoldsHarnessFiles}} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				paths, dir := PathsFor(box), s.dir(t, box)
				target := filepath.Join(paths.Home, "dotfiles", "mem")
				put(t, paths.Home, "dotfiles/.git/HEAD", "ref: refs/heads/main\n")
				if tc.why == executorkeep.LeftHoldsHarnessFiles {
					for _, o := range s.row.Scopes {
						if d, ok := o.inBox(readLaunchRecord(t, box).Places); ok && !o.File && o.Dir != s.scope.Dir {
							target = path.Join(s.row.Root(paths), d)
						}
					}
				}
				s.linkTo(t, dir, target)
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				if got := leftByPath(take)[s.scope.stored()]; got != tc.why {
					t.Errorf("the take names the scope %q, want %q", got, tc.why)
				}
				for p := range changesByPath(take) {
					if s.scope.holds(p) {
						t.Errorf("the take changes %s through the link", p)
					}
				}
			})
		}
	}
}

// A STATED PLACE THE RUN MADE A LINK IS THE LAUNCH'S AGAIN AT THE NEXT ONE:
// where the box's last launch restored the seat's memory at the place its
// harness said it keeps it, the run's link there is replaced by a directory of
// its own and logged, what it led to untouched, wherever that is. A link no
// launch of the box's restored to is a person's, and stands.
//
// NOT PARALLEL: it reads the process's log, which parallel cases write to.
//
// Mutations, each red: refuse the link; replace one the last launch did not
// make; judge the place by where the link leads; log nothing.
func TestAStatedPlaceTheRunMadeALinkIsRestoredAgain(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			r, plain, _ := memoryBox(t)
			box := underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}
			home := PathsFor(box).Home
			notes, target := filepath.Join(home, "notes"), filepath.Join(home, "dotfiles", "mem")
			saidAt(t, box, "~/notes/")
			launchClaudeMemory(t, r, box, mem)
			moveBehindLink(t, notes, target)
			put(t, home, "dotfiles/mem/.git/HEAD", "ref: refs/heads/main\n")
			put(t, target, "a.md", "a, changed\n")
			saidAt(t, box, "~/notes/")
			logs.Reset()
			launchClaudeMemory(t, r, box, mem)
			if fi, err := os.Lstat(notes); err != nil || !fi.IsDir() || readBoxFile(notes, "a.md") != "a\n" {
				t.Errorf("the next launch did not restore the seat's note in a directory of its own (%v)", err)
			}
			if refused := readLaunchRecord(t, box).AlsoRefused; len(refused) != 0 {
				t.Errorf("the next launch refused the place: %v", refused)
			}
			if readBoxFile(target, "a.md") != "a, changed\n" {
				t.Error("the next launch touched what the link led to")
			}
			var led []string
			for line := range strings.Lines(logs.String()) {
				var l struct{ Link, Target string }
				if err := json.Unmarshal([]byte(line), &l); err != nil {
					t.Fatal(err)
				}
				if l.Link != "" {
					led = append(led, l.Link+" -> "+l.Target)
				}
			}
			if len(led) != 1 || led[0] != notes+" -> "+target {
				t.Errorf("the launch logged the links %q, want the one it replaced", led)
			}
			put(t, notes, "n.md", "new\n")
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if got := takenPaths(take); err != nil || len(got) != 1 || got[0] != cm+"n.md" {
				t.Errorf("the take after it carried %v (%v), want the run's new note", got, err)
			}
		})
	}
}
