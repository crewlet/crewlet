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
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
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
			s.stands = sc.Shared && !slices.ContainsFunc(sharedListScopes(paths, row, nil),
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

// closeDir takes away the modes of dir, a directory or a file, until open is
// called or the test ends.
func closeDir(t *testing.T, dir string) (open func()) {
	t.Helper()
	fi, err := os.Stat(dir)
	if err == nil {
		err = os.Chmod(dir, 0o000)
	}
	if err != nil {
		t.Fatal(err)
	}
	open = func() { _ = os.Chmod(dir, fi.Mode()) }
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

				take, err := s.runner.TakeMemory(t.Context(), box, []string{secret}, nil, true)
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
				if take, err = s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil || len(take.Changes) != 0 ||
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
					take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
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
				take, err := r.TakeMemory(t.Context(), box, []string{secret}, nil, true)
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
			take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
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

// boxShellsAndTools is every shell a box may run scripts under with this
// machine's tools, and busybox's with its own first on PATH, as an Alpine box
// has them.
func boxShellsAndTools(t *testing.T) []shellHere {
	t.Helper()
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
	return append(shells, shellHere{name: "busybox-tools",
		argv: []string{"env", "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"), busybox, "sh"}})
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
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			r, plain, _ := memoryBox(t)
			box := underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}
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

			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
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

// WHAT HIDES OR DISPLACES A MEMORY DIRECTORY DELETES NOTHING IN IT, over every
// store: a take names the scope unlisted and changes nothing, but where a
// directory above it is plainly gone, which took the memory with it. The next
// launch restores the seat's files, and the setup's in a shared scope, or leaves
// the scope out, as its take then does; a new box has every file back.
//
// Mutations, each red: end a scope hidden from above; end every scope of a root
// so hidden; end one a file stands for; restore into a hidden scope; take a
// scope its launch left out; clear a file in a scope's place unlisted; put a
// setup's file back into a hidden scope.
func TestATakeDeletesNothingWhatStandsInItsDirectorysWayHides(t *testing.T) {
	t.Parallel()
	const gone, aFile, fileItself = "gone above", "a file above", "a file in its place"
	for name, s := range linkedStores(t) {
		for _, lead := range []string{leadsNowhere, leadsClosed, gone, aFile, fileItself} {
			t.Run(name+"/"+lead, func(t *testing.T) {
				t.Parallel()
				box, mem := storesBox(t), s.memory()
				setups, setup := s.scope.Shared && !s.stands, "setup.md"
				if s.scope.Kind == executorkeep.FileSkill {
					setup = "setup/SKILL.md"
				}
				if setups {
					put(t, path.Join(s.row.Root(PathsFor(box)), s.scope.Dir), setup, "the setup's\n") // no launch has placed it
				}
				first := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
				dir := s.dir(t, box)
				at, open := path.Dir(dir), func() {}
				if lead == fileItself {
					at = dir
				}
				if lead == leadsClosed {
					open = closeDir(t, at)
				} else if err := os.RemoveAll(at); err != nil {
					t.Fatal(err)
				}
				switch lead {
				case leadsNowhere:
					link(t, leadTarget(t, box, lead), at)
				case aFile, fileItself:
					put(t, path.Dir(at), path.Base(at), "not a directory\n")
				}
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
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

				launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{From: first})
				restored := s.holds(dir, mem)
				hidden := executorkeep.LeftSetupUnknown
				if lead == leadsNowhere {
					hidden = executorkeep.LeftPlaceUnusable // the launch leaves it alone
					if moved, goes := s.movedDir(t, box); goes {
						restored = s.holds(moved, mem)
					}
				}
				if lead == fileItself && restored == s.stands {
					t.Errorf("the next launch restored the seat's files: %v, want it wherever a clear empties the scope", restored)
				}
				if setups && restored != (readBoxFile(dir, setup) == "the setup's\n") {
					t.Errorf("the next launch restored the seat's files: %v, and not so the setup's", restored)
				}
				if !restored {
					open()
					if fi, err := os.Lstat(at); err == nil && !fi.IsDir() {
						if err := os.Remove(at); err != nil {
							t.Fatal(err)
						}
					}
					put(t, dir, s.under(s.files[1]), "what this run made there\n")
				}
				if take, err = s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil {
					t.Fatal(err)
				}
				why = leftByPath(take)[s.scope.stored()]
				if len(take.Changes) != 0 || (why == "") != restored || (setups && !restored && why != hidden) {
					t.Errorf("the take after the next launch changes %v and names the scope %q, the launch having restored it: %v",
						keysOf(changesByPath(take)), why, restored)
				}

				other := storesBox(t)
				launchMemory(t, s.runner, other, mem, sandbox.MemorySetup{Made: true})
				if !s.holds(s.dir(t, other), mem) {
					t.Error("a launch in a new box did not restore the seat's files")
				}
			})
		}
	}
}

// holds reports whether dir on the host holds the store's two files of mem.
func (s linkedStore) holds(dir string, mem *sandbox.HarnessMemory) bool {
	return readBoxFile(dir, s.under(s.files[0])) == mem.Files[0].Content &&
		readBoxFile(dir, s.under(s.files[1])) == mem.Files[1].Content
}

// belowStore is what a store holds for a link below it: sub, the directory
// closest under the scope, with a file at its top and one deeper; and beside it
// a file a run changes and one it deletes. Each a path below the scope.
type belowStore struct{ sub, deeper, top, deep, beside, old string }

var (
	belowSkills = belowStore{sub: "deploy", deeper: "deploy/refs", top: "deploy/SKILL.md", deep: "deploy/refs/notes.md",
		beside: "other/SKILL.md", old: "old/SKILL.md"}
	belowNotes = belowStore{sub: "topic", deeper: "topic/deeper", top: "topic/a.md", deep: "topic/deeper/b.md",
		beside: "c.md", old: "old/d.md"}
)

// below is the store's shape for links below it and the seat's set in it,
// false for a store that carries no directory below its own.
func (s linkedStore) below(paths Paths) (belowStore, *sandbox.HarnessMemory, bool) {
	b := belowNotes
	if s.scope.Kind == executorkeep.FileSkill {
		b = belowSkills
	}
	mem := &sandbox.HarnessMemory{}
	for _, f := range []string{b.top, b.deep, b.beside, b.old} {
		p := s.scope.stored() + "/" + f
		if _, in := s.row.scopeOf(paths, p); !in {
			return belowStore{}, nil, false
		}
		content := "the seat's " + f + "\n"
		if path.Base(f) == executorkeep.SkillFile {
			content = hermesSkill(path.Dir(f))
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: content})
	}
	return b, mem, true
}

// A LINK BELOW A MEMORY DIRECTORY DELETES NOTHING BEHIND IT AND IS NEVER
// ENTERED, over every store that carries directories: a take keeps what the seat
// holds behind it, a skill whole where any part of it is, and takes the rest but
// its removals, their text maybe behind the link. They land again the next turn,
// the link replaced or, in a scope no clear empties, still standing.
//
// Mutations, each red: judge what is behind a link as deleted; keep every file
// of the scope; take the rest of a skill half of which is; let a clear keep a
// link as a file the harness seeded; name what is behind one unlisted, or a
// link that hides nothing the launch restored.
func TestALinkBelowAMemoryDirectoryDeletesNothingBehindIt(t *testing.T) {
	t.Parallel()
	skills, notes := 0, 0
	for name, s := range linkedStores(t) {
		b, mem, ok := s.below(PathsFor(storesBox(t)))
		if !ok {
			continue
		}
		skill := s.scope.Kind == executorkeep.FileSkill
		if skill {
			skills++
		} else {
			notes++
		}
		for _, at := range []string{b.sub, b.deeper, b.beside} {
			for _, lead := range linkLeads {
				t.Run(name+"/"+at+"/"+lead, func(t *testing.T) {
					t.Parallel()
					box := storesBox(t)
					first := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
					dir, target := s.dir(t, box), leadTarget(t, box, lead)
					for _, f := range []string{b.top, b.beside} {
						put(t, dir, f, readBoxFile(dir, f)+"changed by the run\n")
					}
					if err := os.RemoveAll(filepath.Join(dir, path.Dir(b.old))); err != nil {
						t.Fatal(err)
					}
					moveBehindLink(t, filepath.Join(dir, at), target)
					behind := treeOf(t, target)
					open := func() {}
					switch lead {
					case leadsNowhere:
						if err := os.RemoveAll(target); err != nil {
							t.Fatal(err)
						}
					case leadsClosed:
						open = closeDir(t, target)
					}

					take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
					if err != nil {
						t.Fatal(err)
					}
					scope := s.scope.stored() + "/"
					want, left := map[string]bool{scope + b.old: true}, map[string]executorkeep.LeftOutReason{}
					switch {
					case at == b.beside && skill:
						want[scope+b.top], left[scope+path.Dir(at)] = false, executorkeep.LeftUntaken
					case at == b.beside:
						want[scope+b.top], left[scope+at] = false, executorkeep.LeftBadPath
					case skill:
						want[scope+b.beside], left[scope+b.sub] = false, executorkeep.LeftUntaken
					default:
						want[scope+b.beside], left[scope+at] = false, executorkeep.LeftUntaken
						if at == b.deeper {
							want[scope+b.top] = false
						}
					}
					got := map[string]bool{}
					for p, c := range changesByPath(take) {
						got[p] = c.Removed()
					}
					if !maps.Equal(got, want) || !maps.Equal(leftByPath(take), left) {
						t.Errorf("the take changes %v (true for removed) and leaves out %v, want %v and %v", got,
							leftByPath(take), want, left)
					}
					if !take.LeftOut.HoldRemovals() {
						t.Error("the turn's removals land, though what it removed may lie behind the link alone")
					}

					launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{From: first})
					open()
					if lead != leadsNowhere {
						if now := treeOf(t, target); !maps.Equal(now, behind) {
							t.Errorf("behind the link the next launch left %q, want %q", now, behind)
						}
					}
					fi, err := os.Lstat(filepath.Join(dir, at))
					if linked := err == nil && fi.Mode()&os.ModeSymlink != 0; linked != s.stands {
						t.Errorf("after the next launch a link stands there: %v (%v), want %v", linked, err, s.stands)
					}
					for _, f := range mem.Files {
						if got := readBoxFile(dir, s.under(f.Path)); !s.stands && got != f.Content {
							t.Errorf("the next launch left %s reading %q, want the seat's", f.Path, got)
						}
					}
					if take, err = s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil || len(take.Changes) != 0 {
						t.Errorf("a take after the next launch changes %v (%v), want nothing", keysOf(changesByPath(take)), err)
					}
					if err := os.RemoveAll(filepath.Join(dir, path.Dir(b.old))); err != nil {
						t.Fatal(err)
					}
					if take, err = s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil {
						t.Fatal(err)
					}
					if c, ok := changesByPath(take)[scope+b.old]; !ok || !c.Removed() || len(take.Changes) != 1 ||
						take.LeftOut.HoldRemovals() {
						t.Errorf("what the next turn removes is taken as %v and held: %v, want its removal alone, to land",
							keysOf(changesByPath(take)), take.LeftOut.HoldRemovals())
					}
				})
			}
		}
	}
	if skills == 0 || notes == 0 {
		t.Errorf("%d skill stores and %d note stores carry a directory, want some of each", skills, notes)
	}
}

// A LINK THE LAUNCH FOUND BELOW A SCOPE NO CLEAR EMPTIES KEEPS WHAT IT HIDES
// OUT OF THE RUN: nothing is restored through it, and where the run then puts a
// directory of its own in its place, the files there are no change to the
// seat's, which stand. A box writes through a relative link that stays in its
// home, and fails the write, and so the launch, at any other.
//
// Mutations, each red: restore through a link; take what lies where one stood.
func TestALinkTheLaunchFoundBelowAScopeTakesNothingInItsPlace(t *testing.T) {
	t.Parallel()
	stood := 0
	for name, s := range linkedStores(t) {
		b, mem, ok := s.below(PathsFor(storesBox(t)))
		if !ok || !s.stands {
			continue
		}
		stood++
		for _, kind := range []string{"an absolute link", "a relative link"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				dir := path.Join(s.row.Root(PathsFor(box)), s.scope.Dir)
				target := leadTarget(t, box, leadsHome)
				put(t, target, theOwnFile, theOwnText)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				to := target
				if kind == "a relative link" {
					rel, err := filepath.Rel(dir, target)
					if err != nil {
						t.Fatal(err)
					}
					to = rel
				}
				link(t, to, filepath.Join(dir, b.sub))
				before := treeOf(t, target)
				launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
				if got := treeOf(t, target); !maps.Equal(got, before) {
					t.Errorf("the launch wrote through the link: %v", keysOf(got))
				}
				if err := os.Remove(filepath.Join(dir, b.sub)); err != nil {
					t.Fatal(err)
				}
				put(t, dir, b.top, hermesSkill("deploy")+"the run's own\n")
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]executorkeep.LeftOutReason{s.scope.stored() + "/" + b.top: executorkeep.LeftDelivered}
				if len(take.Changes) != 0 || !maps.Equal(leftByPath(take), want) {
					t.Errorf("the take changes %v and leaves out %v, want none and %v", keysOf(changesByPath(take)),
						leftByPath(take), want)
				}
			})
		}
	}
	if stood == 0 {
		t.Error("no store outlives a clear, so nothing above was checked")
	}
}

// THE BOX STOPS WRITING A SCOPE AT ITS BOUND, under every shell: a scope past
// it leaves the listing no longer than its bound and is named unlisted, and one
// listed before or after it is taken whole. Of the scope past it the files read
// are taken where it is a directory, none where a link leads to it.
//
// Mutations, each red: drop the bound in the box; keep a linked scope's cut
// part.
func TestTheBoxStopsAMemoryScopesListingAtItsBound(t *testing.T) {
	t.Parallel()
	notes, agents := cm+"a.md", claudeUserAgentStored+"/r/MEMORY.md"
	for _, sh := range boxShellsAndTools(t) {
		for _, big := range []string{notes, agents} {
			for _, tree := range []string{"a directory", "a link"} {
				t.Run(sh.name+"/"+big+"/"+tree, func(t *testing.T) {
					t.Parallel()
					r, plain, _ := memoryBox(t)
					box := underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}
					paths := PathsFor(box)
					launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: notes, Content: "a\n"},
						sandbox.HarnessMemoryFile{Path: agents, Content: "r\n"}))
					dirs := map[string]string{notes: paths.claudeMemoryDir(), agents: filepath.Join(paths.Home, claudeUserAgentStored)}
					scopes := map[string]string{notes: claudeAutoMemoryStored, agents: claudeUserAgentStored}
					small := notes
					if big == notes {
						small = agents
					}
					put(t, dirs[small], strings.TrimPrefix(small, scopes[small]+"/"), "changed\n")
					fillMemory(t, filepath.Join(dirs[big], "refs"), memoryListingMaxBytes>>20+2)
					if tree == "a link" {
						moveBehindLink(t, dirs[big], filepath.Join(paths.Home, "dotfiles", "mem"))
					}
					take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
					if err != nil {
						t.Fatal(err)
					}
					fi, err := os.Stat(paths.memoryListing())
					if err != nil || fi.Size() > memoryListingMaxBytes+4096 {
						t.Errorf("the listing in the box is %d bytes (%v), want one scope's bound and a small one's", fi.Size(), err)
					}
					inBig := 0
					changes := changesByPath(take)
					for p, c := range changes {
						if c.Removed() {
							t.Errorf("the take hands back %s as removed", p)
						}
						if within(p, scopes[big]) {
							inBig++
						}
					}
					if (inBig > 0) != (tree == "a directory") {
						t.Errorf("the take hands back %d files of the scope past the bound", inBig)
					}
					// The agents' files come first, and two of them are all a set holds:
					// the note is past it, which a scope not listed whole never says.
					left, over := leftByPath(take), executorkeep.LeftOutReason("")
					if big == agents && tree == "a directory" {
						over = executorkeep.LeftOverSet
					}
					c, taken := changes[small]
					if taken != (over == "") || taken && (c.Captured == nil || *c.Captured != "changed\n") || left[small] != over {
						t.Errorf("the take hands back %v and names the other scope's change %q, want it named %q", keysOf(changes),
							left[small], over)
					}
					if left[scopes[big]] != executorkeep.LeftUnlisted || left[scopes[small]] != "" {
						t.Errorf("the take leaves out %v, want the scope past the bound alone unlisted", left)
					}
				})
			}
		}
	}
}

// A LISTING OF THE MOST FILES ENDS INSIDE ITS COMMAND'S TIME, read the slowest
// way each was measured to be, and has room for every scope of a row.
//
// Mutation, red: double either files' bound.
func TestTheMemoryListingsBoundsHoldEveryRow(t *testing.T) {
	t.Parallel()
	if d := memoryListingMaxFiles*860*time.Microsecond + memoryAloneMaxFiles*9*time.Millisecond; d >= sandbox.ControlTimeout {
		t.Errorf("a listing of the most files takes %s, past its command's %s", d, sandbox.ControlTimeout)
	}
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		if !on {
			continue
		}
		var left int
		for _, sc := range row.Scopes {
			left += memoryListBounds.left(sc.File)
		}
		if 2*left > memoryListingMaxFiles {
			t.Errorf("%s's %d scopes are left %d files of a listing's %d, more than half", h.Name(),
				len(row.Scopes), left, memoryListingMaxFiles)
		}
	}
}

// EACH SCOPE HAS ITS SHARE OF WHAT THE ENGINE READS of a listing: an equal one,
// and what the shorter ones leave of theirs, whichever stand first.
//
// Mutations, each red: give the first scope all there is; leave what a shorter
// one does not need unused.
func TestEachScopeHasItsShareOfAListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ lengths, want []int64 }{
		{[]int64{10, 20, 30}, []int64{10, 20, 30}},
		{[]int64{500, 20, 30}, []int64{50, 20, 30}},
		{[]int64{20, 30, 500}, []int64{20, 30, 50}},
		{[]int64{500, 0, 500, 30}, []int64{35, 0, 35, 30}},
		{[]int64{100}, []int64{100}},
		{nil, nil},
	} {
		parts := make([]listingPart, len(tc.lengths))
		for i, n := range tc.lengths {
			parts[i].length = n
		}
		shareListing(parts, 100)
		var got []int64
		for _, p := range parts {
			got = append(got, p.share)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("parts of %v have shares %v of 100, want %v", tc.lengths, got, tc.want)
		}
	}
}

// THE ENGINE READS NO MORE THAN ITS BOUND OF A WHOLE LISTING, whatever its
// scopes hold together, and one scope past its share costs no other: the rest
// are read whole, that one alone has no end, with its first files where it is a
// directory and none where a link leads to it; and scopes each near the bound
// are read as long as they fit it together.
//
// Mutation, red: read each scope up to the bound.
func TestTheEngineReadsItsBoundOfAWholeListing(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	dirs := []string{"a", "b", "c", "d"}
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home }}
	var scopes []memoryListScope
	for _, dir := range dirs {
		row.Scopes = append(row.Scopes, memoryScope{Dir: dir, Kind: executorkeep.FileMemory})
		scopes = append(scopes, memoryListScope{dir: dir, stored: dir, enter: true, above: true})
	}
	for _, tc := range []struct {
		what     string
		holds    []int // the MiB files of each scope
		linked   int   // the scope at a link, or -1
		read     []int
		unlisted []string
	}{
		{"one past its share", []int{1, 7, 1, 1}, -1, []int{1, 4, 1, 1}, []string{"b"}},
		{"one past its share behind a link", []int{1, 7, 1, 1}, 1, []int{1, 0, 1, 1}, []string{"b"}},
		{"the first past its share", []int{7, 1, 1, 1}, -1, []int{4, 1, 1, 1}, []string{"a"}},
		{"two near the bound", []int{7, 7, 0, 0}, -1, []int{3, 3, 0, 0}, []string{"a", "b"}},
		{"one that fits beside small ones", []int{6, 1, 0, 0}, -1, []int{6, 1, 0, 0}, nil},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			for i, n := range tc.holds {
				put(t, filepath.Join(paths.Home, dirs[i]), "a-note.md", "n\n")
				fillMemory(t, filepath.Join(paths.Home, dirs[i]), n)
			}
			if tc.linked >= 0 {
				moveBehindLink(t, filepath.Join(paths.Home, dirs[tc.linked]), filepath.Join(paths.Home, "theirs"))
			}
			read, err := listScopes(t.Context(), box, paths, row, nil, scopes, memoryListEach(memoryListBounds), memoryListBounds)
			if err != nil {
				t.Fatal(err)
			}
			got, all := make([]int, len(dirs)), 0
			for p, content := range read.files {
				all += len(content)
				if len(content) == mib {
					got[slices.Index(dirs, path.Dir(p))]++
				}
			}
			if !slices.Equal(got, tc.read) || !slices.Equal(read.unlisted, tc.unlisted) || all > memoryListingMaxBytes {
				t.Errorf("the engine read %v MiB files (%d bytes), unlisted %v, want %v, %v", got, all, read.unlisted,
					tc.read, tc.unlisted)
			}
		})
	}
}

// A LISTING READS NO MORE FILES THAN ITS BOUND, its scopes together, under every
// shell and busybox's own tools: a scope past its room has no end, its first
// files read where it is a directory and none where a link leads to it, and what
// is left for the scopes after it is theirs however many it holds.
//
// Mutations, each red: drop the count; leave later scopes nothing; read a linked
// scope past its room.
func TestAListingReadsNoMoreFilesThanItsBound(t *testing.T) {
	t.Parallel()
	bounds := memoryBounds{files: 120, alone: 120, later: 30}
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "a", Kind: executorkeep.FileMemory}, {Dir: "b", Kind: executorkeep.FileMemory}}}
	for _, sh := range boxShellsAndTools(t) {
		for _, tc := range []struct {
			what         string
			a, b         int  // the files each holds
			linked       bool // a is a link to them
			readA, readB int
			unlisted     []string
		}{
			{what: "as many as there is room for", a: 90, b: 30, readA: 90, readB: 30},
			{what: "a scope past its room", a: 91, b: 30, readA: 90, readB: 30, unlisted: []string{"a"}},
			{what: "a link past its room", a: 91, b: 30, linked: true, readB: 30, unlisted: []string{"a"}},
			{what: "a link within it", a: 90, b: 30, linked: true, readA: 90, readB: 30},
			{what: "the last scope past its room", a: 10, b: 111, readA: 10, readB: 110, unlisted: []string{"b"}},
			{what: "both", a: 200, b: 200, readA: 90, readB: 30, unlisted: []string{"a", "b"}},
		} {
			t.Run(sh.name+"/"+tc.what, func(t *testing.T) {
				t.Parallel()
				_, plain, _ := memoryBox(t)
				paths := PathsFor(plain)
				for dir, n := range map[string]int{"a": tc.a, "b": tc.b} {
					for i := range n {
						put(t, filepath.Join(paths.Home, dir), "n"+strconv.Itoa(i)+".md", "n\n")
					}
				}
				if tc.linked {
					moveBehindLink(t, filepath.Join(paths.Home, "a"), filepath.Join(paths.Home, "theirs", "a"))
				}
				scopes := []memoryListScope{{dir: "a", stored: "a", enter: true, above: true},
					{dir: "b", stored: "b", enter: true, above: true}}
				read, err := listScopes(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, paths, row, nil, scopes,
					memoryListEach(bounds), bounds)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]int{}
				for p := range read.files {
					got[path.Dir(p)]++
				}
				if got["a"] != tc.readA || got["b"] != tc.readB || !slices.Equal(read.unlisted, tc.unlisted) {
					t.Errorf("the listing read %d and %d files, unlisted %v, want %d and %d, %v", got["a"], got["b"],
						read.unlisted, tc.readA, tc.readB, tc.unlisted)
				}
			})
		}
	}
}

// A SCOPE THAT IS ONE FILE IS LEFT ONE FILE'S ROOM, and has it: the directory
// before it takes the rest, and one that holds more leaves the file its own.
//
// Mutations, each red: leave a file scope a directory's room; leave it none.
func TestAListingLeavesAFileScopeOneFilesRoom(t *testing.T) {
	t.Parallel()
	bounds := memoryBounds{files: 40, alone: 40, later: 30}
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "a", Kind: executorkeep.FileMemory},
			{Dir: "b.json", Kind: executorkeep.FileMemory, File: true}}}
	for holds, unlisted := range map[int][]string{39: nil, 40: {"a"}} {
		_, plain, _ := memoryBox(t)
		paths := PathsFor(plain)
		for i := range holds {
			put(t, filepath.Join(paths.Home, "a"), "n"+strconv.Itoa(i)+".md", "n\n")
		}
		put(t, paths.Home, "b.json", "{}\n")
		read, err := listScopes(t.Context(), plain, paths, row, nil, []memoryListScope{
			{dir: "a", stored: "a", enter: true, above: true},
			{dir: "b.json", stored: "b.json", file: true, enter: true, above: true}}, memoryListEach(bounds), bounds)
		if err != nil {
			t.Fatal(err)
		}
		if _, has := read.files["b.json"]; !has || len(read.files) != 40 || !slices.Equal(read.unlisted, unlisted) {
			t.Errorf("a directory of %d files before a file: %d read, the file among them %v, unlisted %v, want 40, true, %v",
				holds, len(read.files), has, read.unlisted, unlisted)
		}
	}
}

// A LISTING READS ONLY SO MANY FILES ONE AT A TIME, under every shell and
// busybox's own tools: where a run still writes to its files, each past that is
// named unread, so none is lost and the scope still ends whole.
//
// Mutation, red: read any number of them alone.
func TestAListingReadsOnlySoManyFilesAlone(t *testing.T) {
	t.Parallel()
	const files = 4 * memoryChunkFiles
	bounds := memoryBounds{files: files, alone: memoryChunkFiles + 1}
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "a", Kind: executorkeep.FileMemory}}}
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			_, plain, _ := memoryBox(t)
			paths := PathsFor(plain)
			for i := range files {
				put(t, filepath.Join(paths.Home, "a"), "n"+strconv.Itoa(i)+".md", "n\n")
			}
			each := withWc(t, sh, memoryListEach(bounds), "sized \"$@\"\nfor a; do case $a in a/*) printf m >> \"$a\"; break ;; esac; done\n")
			read, err := listScopes(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, paths, row, nil,
				[]memoryListScope{{dir: "a", stored: "a"}}, each, bounds)
			if err != nil || len(read.unlisted) != 0 {
				t.Fatalf("the listing: %v, unlisted %v", err, read.unlisted)
			}
			if len(read.files) != bounds.alone || len(read.unread) != files-bounds.alone {
				t.Errorf("the listing read %d files and left %d unread, want %d and %d", len(read.files), len(read.unread),
					bounds.alone, files-bounds.alone)
			}
		})
	}
}

// A LISTING ENDS AS A WHOLE ONE ONLY WHERE IT HOLDS EVERY FILE, however many
// there are, under every shell and busybox's own tools. The stack's limit sets
// how long a command may be, so at its least a few thousand files are past it.
//
// Mutation, red: hand the script its files with find's own -exec.
func TestAListingHoldsEveryFileOfALargeDirectory(t *testing.T) {
	t.Parallel()
	const files = 6000
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	for i := range files {
		put(t, filepath.Join(paths.Home, "notes"), "a-note-the-seat-keeps-"+strconv.Itoa(i)+".md", "")
	}
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "notes", Kind: executorkeep.FileMemory}}}
	for _, sh := range boxShellsAndTools(t) {
		argv := append([]string{"sh", "-c", `ulimit -s 512; exec "$@"`, "_"}, sh.argv...)
		read, err := listMemory(t.Context(), underShellBox{homeBox: asHomeBox(box), argv: argv}, paths, row, nil, nil)
		if err != nil || len(read.files) != files && len(read.unlisted) == 0 {
			t.Errorf("%s: the listing ended whole with %d files of %d (%v)", sh.name, len(read.files), files, err)
		}
		if len(read.files) != files {
			t.Errorf("%s: the listing holds %d files, want %d", sh.name, len(read.files), files)
		}
	}
}

// NAMES THAT DO NOT ALL ARRIVE END NO SCOPE AS A WHOLE ONE, under every shell
// and busybox's own tools: a program between find and the files that fails, as a
// full disk makes it, leaves fewer names than there are files, which reads as a
// smaller directory.
//
// Mutations, each red: read no status of the first tr, of head, or of the
// second tr.
func TestAListingWhoseNamesDoNotAllArriveIsNotWhole(t *testing.T) {
	t.Parallel()
	const files = 5
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "notes", Kind: executorkeep.FileMemory}}}
	for _, sh := range boxShellsAndTools(t) {
		// Shell functions: a busybox built to prefer its own tools runs them
		// whatever PATH says. Of the two that swap, the first tr alone reads a
		// pipe; the one with -d sizes a part, and its failure ends the listing.
		for name, tc := range map[string]struct {
			stand string
			whole bool
		}{
			"every program works": {stand: ":", whole: true},
			"no name is written":  {stand: `head() { case $1 in -n) cat > /dev/null; return 1 ;; esac; command head "$@"; }`},
			"some names are written": {
				stand: `head() { case $1 in -n) command head -n 2; cat > /dev/null; return 1 ;; esac; command head "$@"; }`},
			"the names are cut before they are counted": {
				stand: `tr() { [ -p /dev/stdin ] && [ "$1" != -d ] || { command tr "$@"; return; }; command tr "$@" | command head -n 2; return 1; }`},
			"the names are cut as they are read": {
				stand: `tr() { [ ! -p /dev/stdin ] || { command tr "$@"; return; }; command head -n 2 | command tr "$@"; return 1; }`},
		} {
			t.Run(sh.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				_, plain, _ := memoryBox(t)
				paths := PathsFor(plain)
				for i := range files {
					put(t, filepath.Join(paths.Home, "notes"), "n"+strconv.Itoa(i)+".md", "n\n")
				}
				argv := append(slices.Clone(sh.argv), "-c", tc.stand+`; eval "$2"`, "sh")
				read, err := listMemory(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: argv}, paths, row, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if whole := len(read.unlisted) == 0; whole != tc.whole || (whole && len(read.files) != files) {
					t.Errorf("the listing holds %d files of %d and ended whole: %v, want %v", len(read.files), files, whole, tc.whole)
				}
			})
		}
	}
}

// withWc is the listing's script, each, with its every wc the script stand
// instead, in which `sized` is the wc sh's box has: a shell function, since a
// busybox built to prefer its own tools runs its wc whatever PATH says.
func withWc(t *testing.T, sh shellHere, each, stand string) string {
	t.Helper()
	sized := shellword.Quote(prereqtest.OnPath(t, "wc", "a listing sizes its files with it", "install coreutils"))
	if strings.HasPrefix(sh.name, "busybox") {
		sized = shellword.Quote(prereqtest.OnPath(t, "busybox", "Alpine's boxes run it", "install busybox, as ci.yml does")) + " wc"
	}
	at := filepath.Join(t.TempDir(), "stand-in")
	writeHostProgram(t, at, []byte("#!/bin/sh\nsized() { "+sized+" \"$@\"; }\n"+stand), 0o700)
	return "wc() { " + shellword.Quote(at) + " \"$@\"; }\n" + each
}

// A BOX WITH NO xargs LOSES NOTHING OF THE SEAT'S: its listing hands no file
// over, so a take names each scope unlisted and changes nothing, and a launch
// goes on, restoring nothing where it could not read what stands there.
//
// Mutation, red: end a scope whose files were not handed over.
func TestABoxWithNoXargsLosesNothingOfTheSeats(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, mem := storesBox(t), s.memory()
			first := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
			without := underShellBox{homeBox: asHomeBox(box), argv: []string{"sh", "-c", `xargs() { return 127; }; eval "$2"`, "sh"}}
			take, err := s.runner.TakeMemory(t.Context(), without, nil, nil, true)
			if why := leftByPath(take)[s.scope.stored()]; err != nil || len(take.Changes) != 0 || why != executorkeep.LeftUnlisted {
				t.Errorf("the take changes %v and names the scope %q (%v), want none and %q", keysOf(changesByPath(take)), why, err,
					executorkeep.LeftUnlisted)
			}
			if slices.ContainsFunc(s.row.Scopes, func(sc memoryScope) bool { return sc.Shared }) {
				return // its clear fails the launch, which shows it no owner
			}
			launchMemory(t, s.runner, without, mem, sandbox.MemorySetup{From: first})
			if take, err = s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil || len(take.Changes) != 0 {
				t.Errorf("the take after that box's launch changes %v (%v), want none", keysOf(changesByPath(take)), err)
			}
		})
	}
}

// A LISTING JUDGES EACH FILE BY WHAT STANDS THERE AS IT READS IT, under every
// shell and busybox's own tools: one that became a link since find met it is
// never followed, one that will not open and one with a newline in its name are
// unread at once, and one that goes before it is sized never takes the next
// one's size.
//
// Mutations, each red: take a file for what find met; send one that will not
// open, or a name with a newline, to wc; take wc's lines in turn whatever they
// name.
func TestAListingJudgesEachFileAsItReadsIt(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			tmp := filepath.Join(home, "tmp")
			put(t, home, "theirs.md", "theirs\n")
			put(t, home, "notes/a.md", "a\n")
			put(t, home, "notes/gone.md", "g\n")
			put(t, home, "notes/closed.md", "c\n")
			closeDir(t, filepath.Join(home, "notes", "closed.md"))
			put(t, home, "notes/huge.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
			put(t, home, "notes/a.md\nb", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
			link(t, "../theirs.md", filepath.Join(home, "notes", "link.md"))
			put(t, tmp, "alone", "") // as memoryFiles leaves it
			each := withWc(t, sh, memoryListEach(memoryListBounds), "case $* in *notes/gone.md*) rm -f notes/gone.md ;; esac\nsized \"$@\"\n")
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", each, "_", tmp,
				"notes/gone.md", "notes/huge.md", "notes/a.md", "notes/closed.md", "notes/a.md\nb", "notes/link.md")...)
			cmd.Dir = home
			out, err := cmd.Output()
			want := "Lnotes/closed.md\x00Lnotes/a.md\nb\x00Lnotes/link.md\x00" +
				"Lnotes/gone.md\x00Bnotes/huge.md\x00Fnotes/a.md\x002\x00a\n"
			if err != nil || string(out) != want {
				t.Errorf("the listing wrote %q (%v), want %q", out, err, want)
			}
		})
	}
}

// A LISTING READS A CHUNK OF FILES AS IT WOULD EACH ALONE, under every shell
// and busybox's own tools: every name (blanks, a newline, one that looks like
// wc's total), every content (none, NULs, bytes that look like a record), the
// owner's executable bit, a file past the bound, one that will not open, a link
// and a pipe; and a file that grows, shrinks or goes while its chunk is read has
// a record that is true of it, and spoils none beside it.
//
// Mutations, each red: join a chunk whatever its length; join one by its length
// alone.
func TestAListingReadsAChunkOfFilesAsEachAlone(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		// What a run still at work does to a chunk of files between their sizing
		// and their reading, $1 and $2 two of them and sized the box's wc: what the
		// first of two gains the second loses, so the sum of their sizes stays.
		for change, does := range map[string]string{"still": "",
			"one gains what another loses": "printf more >> \"$1\"; n=$(sized -c < \"$2\"); head -c $((n-4)) \"$2\" > cut; cat cut > \"$2\"",
			"one grows":                    "printf more >> \"$1\"",
			"one goes":                     "rm -- \"$1\"",
		} {
			t.Run(sh.name+"/"+change, func(t *testing.T) {
				t.Parallel()
				_, plain, _ := memoryBox(t)
				paths := PathsFor(plain)
				dir := filepath.Join(paths.Home, "notes")
				row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
					Scopes: []memoryScope{{Dir: "notes", Kind: executorkeep.FileMemory}}}
				want, runs := map[string]string{}, map[string]bool{}
				for i := range 2*memoryChunkFiles + 5 {
					want["n"+strconv.Itoa(i)+".md"] = strings.Repeat("x", i) + "\n"
				}
				want["empty.md"], want["nul.md"] = "", "a\x00b\x00"
				want[" lead.md"], want["trail "], want["two  blanks.md"], want["7 total"] = "l\n", "t\n", "b\n", "s\n"
				want["record.md"] = "Enotes\x00Fnotes/forged.md\x001\x00x"
				want["run.sh"], runs["notes/run.sh"] = "#!/bin/sh\n", true
				for name, content := range want {
					put(t, dir, name, content)
				}
				if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o700); err != nil {
					t.Fatal(err)
				}
				// Names no stored path may hold, so they read as unread.
				put(t, dir, "new\nline.md", "n\n")
				put(t, dir, "huge.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
				put(t, dir, "closed.md", "c\n")
				closeDir(t, filepath.Join(dir, "closed.md"))
				link(t, "n1.md", filepath.Join(dir, "link.md"))
				if err := syscall.Mkfifo(filepath.Join(dir, "pipe.md"), 0o600); err != nil {
					t.Fatal(err)
				}
				each := memoryListEach(memoryListBounds)
				moved := filepath.Join(paths.Home, "moved")
				if does != "" {
					each = withWc(t, sh, each, "sized \"$@\"\nc=$?\n[ ! -e moved ] || exit $c\n"+
						"set -- $(for a; do case $a in notes/n??.md) echo \"$a\" ;; esac; done)\n"+
						"[ $# -gt 1 ] || exit $c\n: > moved\n"+does+"\nexit $c\n")
				}
				read, err := listScopes(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, paths, row, nil,
					[]memoryListScope{{dir: "notes", stored: "notes", above: true}}, each, memoryListBounds)
				if err != nil || len(read.unlisted) != 0 {
					t.Fatalf("the listing: %v, unlisted %v", err, read.unlisted)
				}
				if _, err := os.Stat(moved); (err == nil) != (does != "") {
					t.Fatalf("whether a file changed under the listing: %v, want %v", err == nil, does != "")
				}
				files, gone := map[string]string{}, map[string]bool{}
				for name := range want {
					now, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil {
						gone["notes/"+name] = true
						continue
					}
					files["notes/"+name] = string(now)
				}
				unread := []string{"notes/closed.md", "notes/link.md", "notes/new\nline.md", "notes/pipe.md"}
				if got := slices.DeleteFunc(slices.Sorted(slices.Values(read.unread)),
					func(p string) bool { return gone[p] }); !slices.Equal(got, unread) {
					t.Errorf("the listing left unread %q, want %q", got, unread)
				}
				for p := range files {
					if got, ok := read.files[p]; !ok || got != files[p] {
						t.Errorf("the listing read %q as %.60q (%v), want %.60q", p, got, ok, files[p])
					}
				}
				if len(read.files) != len(files) || !maps.Equal(read.executable, runs) ||
					!slices.Equal(read.tooLarge, []string{"notes/huge.md"}) {
					t.Errorf("the listing read %d files of %d, executable %v, too large %v", len(read.files), len(files),
						read.executable, read.tooLarge)
				}
			})
		}
	}
}
