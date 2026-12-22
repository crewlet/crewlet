package executor

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// linkedStore is one directory a registered runner carries as the seat's
// memory, with two files the seat holds in it.
type linkedStore struct {
	runner *Runner
	row    memoryStore
	scope  memoryScope
	files  [2]string // stored paths

	// stands is a scope no clear empties, a shared one in the workspace: a
	// link there outlives every launch.
	stands bool
}

// storesBox is a box in which every store has its directory: Qwen Code names
// its projects' one by the release the box's own prints ([qwenProjectKey]).
func storesBox(t *testing.T) sandbox.Sandbox {
	t.Helper()
	_, box, _ := memoryBox(t)
	setQwenRelease(t, PathsFor(box), qwenRelease())
	return box
}

// linkedStores is every directory scope of every on row of the harness memory
// table, so a harness added later is covered with no edit here. A scope none
// of the shapes below fits fails the test: give it one.
func linkedStores(t *testing.T) map[string]linkedStore {
	t.Helper()
	box := storesBox(t)
	paths := PathsFor(box)
	out := map[string]linkedStore{}
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		if !on {
			continue
		}
		for _, sc := range row.Scopes {
			if sc.File {
				continue // one path, never a directory: TestAFileScopeIsOneFileAtEverySite
			}
			s := linkedStore{runner: New(h), row: row, scope: sc}
			s.stands = sc.Shared && !slices.ContainsFunc(sharedListScopes(paths, row),
				func(l memoryListScope) bool { return l.stored == sc.stored() })
			for _, names := range [][2]string{{"deploy/SKILL.md", "deploy/notes.md"}, {"first.md", "second.md"}} {
				a, b := path.Join(sc.stored(), names[0]), path.Join(sc.stored(), names[1])
				_, inA := row.scopeOf(paths, a)
				_, inB := row.scopeOf(paths, b)
				if s.files[0] == "" && inA && inB && (sc.Kind == executorkeep.FileSkill) == strings.HasPrefix(names[0], "deploy/") {
					s.files = [2]string{a, b}
				}
			}
			if s.files[0] == "" {
				t.Fatalf("%s's scope %s takes none of the files this test stores: add a shape it carries", h.Name(), sc.stored())
			}
			out[h.Name()+" "+sc.stored()] = s
		}
	}
	return out
}

// memory is the seat's stored set: the store's two files.
func (s linkedStore) memory() *sandbox.HarnessMemory {
	first := "the first note\n"
	if s.scope.Kind == executorkeep.FileSkill {
		first = hermesSkill("deploy")
	}
	return memoryOfFiles(sandbox.HarnessMemoryFile{Path: s.files[0], Content: first},
		sandbox.HarnessMemoryFile{Path: s.files[1], Content: "the second note\n"})
}

// dir is the store's directory on the host, where box's last launch placed it.
func (s linkedStore) dir(t *testing.T, box sandbox.Sandbox) string {
	t.Helper()
	paths := PathsFor(box)
	rel, ok := s.scope.inBox(readLaunchRecord(t, box).Places)
	if !ok {
		t.Fatalf("the launch placed %s nowhere", s.scope.stored())
	}
	return path.Join(s.row.Root(paths), rel)
}

// under is a stored file's path below the store's directory.
func (s linkedStore) under(file string) string {
	return strings.TrimPrefix(file, s.scope.stored()+"/")
}

// The places a case's link leads.
const (
	leadsHome    = "a directory in the home"
	leadsBeyond  = "a directory beyond the home"
	leadsNowhere = "nothing"
	leadsClosed  = "a directory the box cannot enter"
)

var linkLeads = []string{leadsHome, leadsBeyond, leadsNowhere, leadsClosed}

// leadTarget is where a case's link leads, outside every memory directory.
func leadTarget(t *testing.T, box sandbox.Sandbox, lead string) string {
	t.Helper()
	if lead == leadsBeyond {
		return filepath.Join(t.TempDir(), "mem")
	}
	return filepath.Join(PathsFor(box).Home, "dotfiles", "mem")
}

// closeDir takes dir's modes away until open is called or the test ends.
func closeDir(t *testing.T, dir string) (open func()) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	open = func() { _ = os.Chmod(dir, 0o700) }
	t.Cleanup(open)
	return open
}

// moveBehindLink moves dir to target and leaves a link to it in its place.
func moveBehindLink(t *testing.T, dir, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, target); err != nil {
		t.Fatal(err)
	}
	link(t, target, dir)
}

// theOwnFile is a person's own file in the directory a link leads to.
const theOwnFile, theOwnText = "a-persons-own.txt", "a person's own\n"

// A MEMORY DIRECTORY THE RUN MADE A LINK IS READ THROUGH IT, AND ONE THAT
// CANNOT BE READ LOSES NOTHING: over every store of the harness memory table, a
// take reads the files behind the scope's own link, or changes nothing and
// names it unlisted. The next launch replaces the link and restores the seat's
// files, touching nothing it led to; one no clear lists is left out.
//
// Mutations, each red: list with no -H; end a scope whose link leads nowhere,
// or whose directory will not open; report no unlisted scope; let the clear's
// listing enter the link, or miss a dangling one; restore into a link.
func TestATakeReadsAMemoryDirectoryTheRunMadeALink(t *testing.T) {
	t.Parallel()
	const secret = "sk-test-handed-to-the-job-0123456789"
	for name, s := range linkedStores(t) {
		for _, lead := range linkLeads {
			t.Run(name+"/"+lead, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				mem := s.memory()
				first := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
				dir, target := s.dir(t, box), leadTarget(t, box, lead)
				moveBehindLink(t, dir, target)
				put(t, target, theOwnFile, theOwnText)
				edited := "the second note\nand a token " + secret + "\n"
				put(t, target, s.under(s.files[1]), edited)
				open := func() {}
				switch lead {
				case leadsNowhere:
					if err := os.RemoveAll(target); err != nil {
						t.Fatal(err)
					}
				case leadsClosed:
					open = closeDir(t, target)
				}

				take, err := s.runner.TakeMemory(t.Context(), box, []string{secret})
				if err != nil {
					t.Fatal(err)
				}
				changes := changesByPath(take)
				for p, c := range changes {
					if c.Removed() {
						t.Errorf("the take hands back %s as removed: the seat loses it", p)
					}
				}
				why := leftByPath(take)[s.scope.stored()]
				if lead == leadsNowhere || lead == leadsClosed {
					if len(changes) != 0 || why != executorkeep.LeftUnlisted {
						t.Errorf("the take changes %v and names the scope %q, want none and %q", keysOf(changes), why,
							executorkeep.LeftUnlisted)
					}
				} else {
					c, ok := changes[s.files[1]]
					switch {
					case why != "":
						t.Errorf("the take names the scope %q, want it read through its link", why)
					case !ok || c.Captured == nil || c.Base == nil:
						t.Errorf("the take hands back %v, want the run's change of %s with its base", keysOf(changes), s.files[1])
					case strings.Contains(*c.Captured, secret) || !strings.Contains(*c.Captured, "and a token"):
						t.Errorf("the change behind the link was captured as %q, want it scrubbed", *c.Captured)
					}
					if _, ok := changes[s.files[0]]; ok {
						t.Errorf("the take hands back %s, which the run did not change", s.files[0])
					}
				}

				launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{From: first})
				open()
				fi, err := os.Lstat(dir)
				if err != nil || fi.IsDir() == s.stands {
					t.Fatalf("the memory directory after the next launch is %v (%v), want one of its own: %v", fi, err, !s.stands)
				}
				for i, f := range s.files {
					if got := readBoxFile(dir, s.under(f)); !s.stands && got != mem.Files[i].Content {
						t.Errorf("the next launch left %s reading %q, want the seat's", f, got)
					}
				}
				if lead != leadsNowhere {
					for rel, want := range map[string]string{theOwnFile: theOwnText, s.under(s.files[1]): edited} {
						if got := readBoxFile(target, rel); got != want {
							t.Errorf("behind the link, %s reads %q after the next launch, want %q", rel, got, want)
						}
					}
				}
				left := map[string]executorkeep.LeftOutReason{}
				if s.stands {
					left[s.scope.stored()] = executorkeep.LeftPlaceUnusable
				}
				if take, err = s.runner.TakeMemory(t.Context(), box, nil); err != nil || len(take.Changes) != 0 ||
					!maps.Equal(leftByPath(take), left) {
					t.Errorf("a take after the next launch hands back %v and leaves out %v (%v), want nothing and %v",
						keysOf(changesByPath(take)), take.LeftOut.Files, err, left)
				}
			})
		}
	}
}

// A LINK MADE BEFORE THE LAUNCH COSTS NEITHER THE SEAT NOR THE PERSON A FILE:
// a launch replaces a private scope's link with a directory of its own and
// takes from there; a shared scope's link stands and the scope is neither
// restored nor taken, at the box's next launch too: its setup is unknown, or,
// where no clear lists it, its place unusable. What the link led to is never
// touched, nor taken for the seat's, and nothing stored is called removed.
//
// Mutations, each red: list a setup's dangling link as an empty scope; restore
// into a scope still a link.
func TestALinkMadeBeforeTheLaunchCostsNoFile(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		for _, lead := range linkLeads {
			t.Run(name+"/"+lead, func(t *testing.T) {
				t.Parallel()
				// WHERE THE LAUNCH PLACES THE SCOPE is learned from a launch in the
				// same box, emptied after it, a placed scope's directory being
				// named after the box's own path.
				box := storesBox(t)
				launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
				dir, target := s.dir(t, box), leadTarget(t, box, lead)
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(PathsFor(box).memoryLaunchRecord()); err != nil {
					t.Fatal(err)
				}
				link(t, target, dir)
				open := func() {}
				if lead != leadsNowhere {
					put(t, target, theOwnFile, theOwnText)
					put(t, target, s.under(s.files[0]), "a person's of the same name\n")
				}
				if lead == leadsClosed {
					open = closeDir(t, target)
				}
				mem, src := s.memory(), sandbox.MemorySetup{Made: true}
				for i := range 2 {
					src = sandbox.MemorySetup{From: launchMemory(t, s.runner, box, mem, src)}
					fi, err := os.Lstat(dir)
					if err != nil {
						t.Fatal(err)
					}
					if linked := fi.Mode()&os.ModeSymlink != 0; linked != s.scope.Shared {
						t.Errorf("after launch %d the directory is %v, want a link still only for a shared scope", i, fi.Mode())
					}
					take, err := s.runner.TakeMemory(t.Context(), box, nil)
					if err != nil {
						t.Fatal(err)
					}
					why := leftByPath(take)[s.scope.stored()]
					var want executorkeep.LeftOutReason
					if s.scope.Shared {
						want = executorkeep.LeftSetupUnknown
					}
					if s.stands {
						want = executorkeep.LeftPlaceUnusable
					}
					if why != want || len(take.Changes) != 0 {
						t.Errorf("take %d changes %v and names the scope %q, want none and %q", i,
							keysOf(changesByPath(take)), why, want)
					}
				}
				open()
				if lead == leadsNowhere {
					return
				}
				for rel, want := range map[string]string{theOwnFile: theOwnText,
					s.under(s.files[0]): "a person's of the same name\n"} {
					if got := readBoxFile(target, rel); got != want {
						t.Errorf("behind the link, %s reads %q after two launches, want %q", rel, got, want)
					}
				}
			})
		}
	}
}

// WHAT LIES BEHIND A SCOPE'S LINK IS TAKEN AS WHAT LIES IN A DIRECTORY IS: a
// take of the same files answers the same through the link as without it, a
// file past the bound, a link below the scope and a removal named alike, and a
// tree past what a listing reads leaves the scope unlisted, no file removed.
//
// Mutations, each red: list the scope with no -H; follow every link (-L).
func TestTheBoundsHoldBehindAMemoryDirectorysLink(t *testing.T) {
	t.Parallel()
	const secret = "sk-test-handed-to-the-job-0123456789"
	for _, large := range []bool{false, true} {
		t.Run("a tree past the listing "+strconv.FormatBool(large), func(t *testing.T) {
			t.Parallel()
			answers := map[bool]sandbox.MemoryTake{}
			for _, linked := range []bool{false, true} {
				r, box, dir := memoryBox(t)
				launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
					sandbox.HarnessMemoryFile{Path: cm + "gone.md", Content: "gone\n"}))
				put(t, dir, "a.md", "a, token "+secret+"\n")
				put(t, dir, "huge.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
				if err := os.Remove(filepath.Join(dir, "gone.md")); err != nil {
					t.Fatal(err)
				}
				elsewhere := t.TempDir()
				put(t, elsewhere, "beyond.md", "BEHIND-A-LINK-BELOW\n")
				link(t, elsewhere, filepath.Join(dir, "below"))
				if large {
					fillMemory(t, filepath.Join(dir, "refs"), memoryListingMaxBytes>>20)
				}
				if linked {
					moveBehindLink(t, dir, filepath.Join(PathsFor(box).Home, "dotfiles", "mem"))
				}
				take, err := r.TakeMemory(t.Context(), box, []string{secret})
				if err != nil {
					t.Fatal(err)
				}
				take.Launch = "" // the box's own
				answers[linked] = take
			}
			got, left := changesByPath(answers[true]), leftByPath(answers[true])
			if large {
				if c, ok := got[cm+"gone.md"]; ok || left[claudeAutoMemoryStored] != executorkeep.LeftUnlisted {
					t.Errorf("past the listing's bound the take hands back %+v and names the scope %q", c, left[claudeAutoMemoryStored])
				}
				return // which files a cut listing reached is the walk's own order
			}
			if !reflect.DeepEqual(answers[true], answers[false]) {
				t.Errorf("the take through the link differs from the directory's:\n%+v\n%+v", answers[true], answers[false])
			}
			switch {
			case left[cm+"huge.md"] != executorkeep.LeftTooLarge, left[cm+"below"] != executorkeep.LeftBadPath, len(left) != 2:
				t.Errorf("behind the link the take leaves out %v, want the file past the bound and the link below", left)
			case len(got) != 2 || !got[cm+"gone.md"].Removed() || got[cm+"a.md"].Captured == nil ||
				strings.Contains(*got[cm+"a.md"].Captured, secret):
				t.Errorf("behind the link the take hands back %v", keysOf(got))
			}
		})
	}
}

// A KEYED STORE IS READ THROUGH A LINK ABOVE IT AS THROUGH NONE: where the
// directory a harness names its keyed one in is the link, the seat's files are
// still taken and another working directory's is still named
// [executorkeep.LeftOtherKey], never passed over in silence.
//
// Mutation, red: list the directories beside the key with no -H.
func TestATakeNamesTheOtherKeysBehindALink(t *testing.T) {
	t.Parallel()
	keyed := 0
	for name, s := range linkedStores(t) {
		if s.scope.Key == nil {
			continue
		}
		keyed++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			parent := path.Dir(s.dir(t, box))
			put(t, parent, "another-key/note.md", "another's\n")
			moveBehindLink(t, parent, leadTarget(t, box, leadsHome))
			take, err := s.runner.TakeMemory(t.Context(), box, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]executorkeep.LeftOutReason{s.scope.Dir + "/another-key": executorkeep.LeftOtherKey}
			if left := leftByPath(take); len(take.Changes) != 0 || !maps.Equal(left, want) {
				t.Errorf("the take changes %v and leaves out %v, want none and %v", keysOf(changesByPath(take)), left, want)
			}
		})
	}
	if keyed == 0 {
		t.Error("no registered runner keeps a keyed store, so nothing above was checked")
	}
}

// EVERY SHELL AND EVERY find A BOX MAY HAVE READS A LINKED DIRECTORY ALIKE:
// under each shell with this machine's tools, and under busybox's with its own
// find and readlink first on PATH, as an Alpine box has them, a take enters the
// scope's link and leaves a dangling one unlisted, and the launch after it
// names where each led.
//
// NOT PARALLEL: it reads the process's log, which parallel cases write to.
//
// Mutations, each red: log no link; log one a shared scope keeps; name a
// placed scope's new place alone; run the clear's removal through the link.
func TestEveryBoxShellReadsALinkedMemoryDirectoryAlike(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	shells := boxShellsHere(t)
	busybox := prereqtest.OnPath(t, "busybox", "Alpine's boxes run their scripts under it", "install busybox, as ci.yml does")
	applets, err := exec.CommandContext(t.Context(), busybox, "--list").Output()
	if err != nil {
		t.Fatalf("listing busybox's applets: %v", err)
	}
	tools := t.TempDir()
	for applet := range strings.FieldsSeq(string(applets)) {
		link(t, busybox, filepath.Join(tools, applet))
	}
	shells = append(shells, shellHere{name: "busybox-tools",
		argv: []string{"env", "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"), busybox, "sh"}})
	for _, sh := range shells {
		t.Run(sh.name, func(t *testing.T) {
			r, plain, _ := memoryBox(t)
			box := underShellBox{Sandbox: plain, argv: sh.argv}
			paths := PathsFor(box)
			settings := func(dir string) {
				put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/`+dir+`"}`)
			}
			settings("notes")
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
				sandbox.HarnessMemoryFile{Path: claudeUserAgentStored + "/r/MEMORY.md", Content: "r\n"})
			launchClaudeMemory(t, r, box, mem)
			// The old place a link with a newline in where it leads, the new one a
			// link already, the agents' memory a dangling one.
			notes, moved := filepath.Join(paths.Home, "notes"), filepath.Join(paths.Home, "dot\nfiles", "mem")
			moveBehindLink(t, notes, moved)
			put(t, moved, "a.md", "a, changed\n")
			agents := filepath.Join(paths.Home, claudeUserAgentStored)
			if err := os.RemoveAll(agents); err != nil {
				t.Fatal(err)
			}
			link(t, "nowhere", agents)
			newer, theirs := filepath.Join(paths.Home, "newer"), filepath.Join(paths.Home, "theirs")
			put(t, theirs, theOwnFile, theOwnText)
			link(t, theirs, newer)

			take, err := r.TakeMemory(t.Context(), box, nil)
			if err != nil {
				t.Fatal(err)
			}
			changes, left := changesByPath(take), leftByPath(take)
			if c := changes[cm+"a.md"]; len(changes) != 1 || c.Captured == nil || *c.Captured != "a, changed\n" ||
				!maps.Equal(left, map[string]executorkeep.LeftOutReason{claudeUserAgentStored: executorkeep.LeftUnlisted}) {
				t.Errorf("the take hands back %v and leaves out %v", keysOf(changes), left)
			}

			logs.Reset()
			settings("newer")
			launchClaudeMemory(t, r, box, mem)
			led := map[string]string{}
			for line := range strings.Lines(logs.String()) {
				var l struct{ Msg, Event, Link, Target string }
				if err := json.Unmarshal([]byte(line), &l); err != nil {
					t.Fatal(err)
				}
				if l.Link != "" {
					if _, twice := led[l.Link]; twice {
						t.Errorf("%s was logged twice", l.Link)
					}
					led[l.Link] = l.Target
				}
			}
			if want := map[string]string{notes: moved, newer: theirs, agents: "nowhere"}; !maps.Equal(led, want) {
				t.Errorf("the launch logged the links %q, want %q", led, want)
			}
			if readBoxFile(theirs, theOwnFile) != theOwnText || readBoxFile(moved, "a.md") != "a, changed\n" {
				t.Error("the launch touched what a link led to")
			}
			if readBoxFile(newer, "a.md") != "a\n" || readBoxFile(agents, "r/MEMORY.md") != "r\n" {
				t.Error("the launch did not restore the seat's memory in the links' places")
			}
		})
	}
}

// WHAT HIDES A MEMORY DIRECTORY FROM ABOVE DELETES NOTHING IN IT: over every
// store, where the directory it lies in is made a link leading nowhere, or one
// the box cannot enter, a take changes nothing and names the scope unlisted,
// and the box's next launch goes on without it. A directory above that is
// plainly gone took the memory with it, and the take says so.
//
// Mutations, each red: end a scope hidden from above; end every scope of a root
// so hidden; restore into a hidden scope.
func TestATakeDeletesNothingItsDirectorysParentHides(t *testing.T) {
	t.Parallel()
	const gone = "gone"
	for name, s := range linkedStores(t) {
		for _, lead := range []string{leadsNowhere, leadsClosed, gone} {
			t.Run(name+"/"+lead, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				first := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				above := path.Dir(s.dir(t, box))
				if lead == leadsClosed {
					closeDir(t, above)
				} else if err := os.RemoveAll(above); err != nil {
					t.Fatal(err)
				}
				if lead == leadsNowhere {
					link(t, leadTarget(t, box, lead), above)
				}
				take, err := s.runner.TakeMemory(t.Context(), box, nil)
				if err != nil {
					t.Fatal(err)
				}
				why := leftByPath(take)[s.scope.stored()]
				if lead == gone {
					if len(take.Changes) != 2 || !take.Changes[0].Removed() || !take.Changes[1].Removed() || why != "" {
						t.Errorf("the take changes %v and names the scope %q, want both files removed",
							keysOf(changesByPath(take)), why)
					}
					return
				}
				if len(take.Changes) != 0 || why != executorkeep.LeftUnlisted {
					t.Errorf("the take changes %v and names the scope %q, want none and %q",
						keysOf(changesByPath(take)), why, executorkeep.LeftUnlisted)
				}
				launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: first})
				if take, err = s.runner.TakeMemory(t.Context(), box, nil); err != nil || len(take.Changes) != 0 {
					t.Errorf("the take after the next launch changes %v (%v), want nothing",
						keysOf(changesByPath(take)), err)
				}
			})
		}
	}
}
