package executor

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/shellword"
)

// sharedLink is two homes over one linked directory, in it a linked settings file, and the shell by
// which each home's run holds the file, has it hold what its launch wrote, and gives it back.
type sharedLink struct {
	*placedHome
	path, end          string
	hold, launch, back [3]string
	lines              [3]string // what each run's launch adds
	mine               string    // the person's own, with what they changed
}

const sharedLeads = "../elsewhere/tool.json"

var sharedHomes = []string{"one", "two", "three"}

// use has run i hold the file by the path live.
func (s *sharedLink) use(i int, live string) {
	home := s.root + "/" + sharedHomes[i]
	p := Paths{Home: home + "/box", Box: sharedHomes[i]}
	of := homeSettings{harness: "muse-code", live: live, held: home + "/.crewlet/held.json", helper: s.root + "/helper", home: home, box: p.Box, launched: p.LaunchedSettings()}
	s.hold[i], s.launch[i], s.back[i] = holdHomeShell(of.live, of.held, of.box, of.settle()), launchedStands(of, p)+"ownhome", of.putBack()
}

// newSharedLink has the homes link the directory the path is in, or, further, the path itself.
func newSharedLink(t *testing.T, argv []string, further bool) *sharedLink {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sharedLink{placedHome: &placedHome{t: t, argv: argv, root: root}, path: root + "/dotfiles/settings.json",
		end: root + "/elsewhere/tool.json", mine: "own\n", lines: [3]string{"run one\n", "run two\n", "run three\n"}}
	putAt(t, s.end, s.mine)
	linkTo(t, sharedLeads, s.path)
	writeHostProgram(t, root+"/helper", []byte(linesHelper), 0o700)
	for i, name := range sharedHomes {
		if further {
			linkTo(t, "../../dotfiles/settings.json", root+"/"+name+"/.tool/settings.json")
		} else {
			linkTo(t, "../dotfiles", root+"/"+name+"/.tool")
		}
		s.use(i, root+"/"+name+"/.tool/settings.json")
	}
	return s
}

// must runs cmd, which has to end well, and is what it said.
func (s *sharedLink) must(cmd string) string {
	s.t.Helper()
	code, said := s.runs(cmd)
	if code != 0 {
		s.t.Fatalf("it exited %d saying %q", code, said)
	}
	return said
}

// starts has run i hold the file and lay its line over what it holds then.
func (s *sharedLink) starts(i int) {
	s.t.Helper()
	s.must(s.hold[i])
	putAt(s.t, Paths{Home: s.root + "/" + sharedHomes[i] + "/box"}.LaunchedSettings(), readAt(s.root+"/"+sharedHomes[i]+"/.crewlet/held.json")+s.lines[i])
	s.must(s.launch[i])
}

// changes has the person add line to what stands at the path, saved over it.
func (s *sharedLink) changes(line string) {
	s.t.Helper()
	s.savedOver(s.path, line+readAt(s.path))
	s.mine = line + s.mine
}

// isOver fails the test unless the path is the link again, what the person changed in the link's file, no
// run's entry in it, and nothing left beside either but what a killed put-back had moved aside and named,
// which it counts.
func (s *sharedLink) isOver(when, said string) (named int) {
	s.t.Helper()
	if to, _ := os.Readlink(s.path); to != sharedLeads {
		s.t.Errorf("%s: the path leads to %q and reads %q, want the link to %q again; said %q", when, to, readAt(s.path), sharedLeads, said)
	}
	if got := readAt(s.end); linesOf(got) != linesOf(s.mine) {
		s.t.Errorf("%s: the link's file reads %q, want the lines of %q; said %q", when, got, s.mine, said)
	}
	for _, at := range []string{s.path, s.end} {
		beside, _ := filepath.Glob(at + ".*")
		for _, left := range beside {
			if left != at+heldAside || !strings.Contains(said, " is "+left+"\n") {
				s.t.Errorf("%s: still there: %q; said %q", when, left, said)
			}
			named++
		}
	}
	return named
}

// THE LAST RUN TO END MAKES A SHARED PATH THE LINK AGAIN, whichever saw it: two homes over one linked
// directory, in it a linked settings file that a save made a plain one before the second run held it.
// What was changed there, before the second start, beside both runs or after the first's end, is in the
// link's file beside what was changed in that one, neither run's entries are, and no record is left; a
// third run started in between and ended last changes nothing of that.
//
// Mutations, each red: leave no word of the link in the other run's hold; have that word hold the path to
// what the link's file reads by then; make the link and drop what was changed beside the second.
func TestTheLastRunToEndMakesASharedPathTheLinkAgain(t *testing.T) {
	t.Parallel()
	for _, first := range []int{0, 1} {
		for _, killed := range []bool{false, true} {
			for i := range 4 {
				third, further := i%2 != 0, i > 1
				name := []string{"the first", "the second"}[first] + " ends first" + map[bool]string{true: ", killed"}[killed] + map[bool]string{true: ", a third in between"}[third] + map[bool]string{true: ", a link further on"}[further]
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						s := newSharedLink(t, argv, further)
						s.starts(0)
						s.changes("before the second\n")
						s.starts(1)
						s.changes("beside both\n")
						putAt(t, s.end, "where it leads\n"+readAt(s.end))
						s.mine = "where it leads\n" + s.mine
						said := s.must(map[bool]string{true: "che=1 chl=1; "}[killed] + s.back[first])
						if third {
							s.starts(2)
						}
						if s.changes("after the first\n"); third {
							said += s.must(s.back[1-first])
							s.changes("beside the third\n")
							said += s.must(s.back[2])
						} else {
							said += s.must(s.back[1-first])
						}
						if s.isOver("at the end", said) != 0 {
							t.Errorf("something is left beside the path or its file; said %q", said)
						}
					})
				})
			}
		}
	}
}

// WHEREVER ONE OF THE TWO ENDS IS KILLED THE LINK COMES BACK, once both homes were looked at: what the
// first run leaves the other is there before its own hold goes, and each half alone does no harm.
//
// Mutations, each red: have what is left be read before it is whole; carry the copy and drop the hold in one go.
func TestASharedPathIsTheLinkAgainWhereverAnEndIsKilled(t *testing.T) {
	t.Parallel()
	for i, c := range []struct {
		name  string
		ended bool   // the first run's end is over
		kill  int    // whose end is killed
		then  [2]int // whose look comes next, and after it

		further bool // each home's path leads to the link
		deleted bool // as the end that is killed begins
	}{
		{"the first's, looked at first", false, 0, [2]int{0, 1}, false, false},
		{"the first's, looked at last", false, 0, [2]int{1, 0}, false, false},
		{"the last's", true, 1, [2]int{1, 1}, false, false},
		{"the first's, a link further on", false, 0, [2]int{0, 1}, true, false},
		{"the first's, a link further on that is gone", false, 0, [2]int{0, 1}, true, true},
		{"the last's, a link further on that is gone", true, 1, [2]int{1, 1}, true, true},
	} {
		for j, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
			if (i+j)%2 != 0 { // each shell at some of them: a tree and two ends for each program
				continue
			}
			t.Run(c.name+"/"+argv[0], func(t *testing.T) {
				t.Parallel()
				s := newSharedLink(t, argv, c.further)
				changes := s.changes
				if c.deleted { // a link until it goes, so what changed is in its file
					changes = func(line string) { putAt(t, s.end, line+readAt(s.end)); s.mine = line + s.mine }
				}
				s.starts(0)
				changes("before the second\n")
				s.starts(1)
				changes("beside both\n")
				if c.ended {
					s.must(s.back[0])
					changes("after the first\n")
				}
				if c.deleted {
					s.do(os.Remove(s.path))
				}
				seen, named := map[string]bool{}, 0
				for _, step := range s.steps(s.back[c.kill]) {
					s.do(os.RemoveAll(s.root))
					s.do(os.Rename(step.tree, s.root))
					if left := s.asLeft(); seen[left] {
						continue
					} else {
						seen[left] = true
					}
					for _, at := range []string{s.path, s.end} {
						s.do(os.RemoveAll(at + heldShared + ".lock"))
					}
					said := s.must("che=1 chl=1; " + s.back[c.then[0]])
					said += s.must("che=1 chl=1; " + s.back[c.then[1]])
					named += min(1, s.isOver("killed as it started "+step.program, said))
				}
				t.Logf("of %d states a kill leaves, %d end with a spare copy, named", len(seen), named)
				if len(seen) < 10 || named > len(seen)/4 {
					t.Errorf("%d states were looked at and %d left a spare copy, want ten at least and that of few", len(seen), named)
				}
			})
		}
	}
}

// AND WHERE ANOTHER HOST'S RUN, which holds the link's file, finds that end's entry there lapsed and gives the file back: it takes
// what was changed at the path along, as far as that was taken up. The clear has the run's own copy alone to go by then, and that is
// the file's by now, so what was changed there during the runs stays.
//
// Mutation, red: go on to the link's file with the copy the run made of the path.
func TestAnEndKilledAsItWentOnToTheLinksFileKeepsWhatThatHeld(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, false)
		s.starts(0)
		s.changes("before the second\n")
		s.starts(1)
		putAt(t, s.end, "where it leads\n"+readAt(s.end))
		s.mine = "where it leads\n" + s.mine
		s.must(s.back[0])
		s.use(2, s.end)
		s.starts(2)
		s.changes("after the first\n")
		seen, records := map[string]bool{}, s.root+"/two/.crewlet"
		for _, step := range s.steps(s.back[1]) {
			s.do(os.RemoveAll(s.root))
			s.do(os.Rename(step.tree, s.root))
			left, lapsed := s.asLeft(), 0
			entries, err := filepath.Glob(s.end + heldShared + ".d/*")
			s.do(err)
			for _, entry := range entries {
				if strings.Contains(readAt(entry), "\n"+records+"/") {
					long := time.Now().Add(-time.Hour)
					s.do(os.Chtimes(entry, long, long))
					lapsed++
				}
			}
			if seen[left] || lapsed == 0 {
				continue
			}
			seen[left] = true
			s.do(os.RemoveAll(s.path + heldShared + ".lock"))
			s.do(os.RemoveAll(s.end + heldShared + ".lock"))
			s.do(os.Rename(records, records+".elsewhere")) // which that host does not see
			said := step.said + s.must(s.back[2])
			s.do(os.Rename(records+".elsewhere", records))
			said += s.must("che=1 chl=1; "+s.back[1]) + s.must("che=1 chl=1; "+s.back[1])
			lines, aside := strings.Split(strings.TrimSpace(readAt(s.end)), "\n"), ""
			for text := range s.kept() {
				aside += text
			}
			for _, line := range strings.Split(strings.TrimSpace(s.mine), "\n") {
				if there := line == "own" || line == "where it leads"; !slices.Contains(lines, line) && (there || !strings.Contains(aside, line+"\n")) {
					t.Errorf("killed as it started %s: %q is lost, the link's file reading %q; said %q", step.program, line, lines, said)
				}
			}
			if to, _ := os.Readlink(s.path); to != sharedLeads || strings.Contains(strings.Join(lines, "\n"), "run ") {
				t.Errorf("killed as it started %s: the path leads to %q, the link's file reads %q; said %q", step.program, to, lines, said)
			}
		}
		if len(seen) < 5 {
			t.Errorf("%d states had the link's file held, want five at least", len(seen))
		}
	})
}

// A SAVE AT THE PATH WHILE ITS HOLD BECOMES ONE OF THE LINK COUNTS, at whichever program it comes, and what a run wrote is
// taken out of it, also one's at that path that has ended by now: an editor open since then saves its text. Once the next
// look is over what was changed is in the link's file, or kept beside it and named.
//
// Mutations, each red: let what the launches wrote at the path go as its hold does; take the save up without what stood
// there before it; read the path again once it was compared.
func TestASaveAtThePathAsItsHoldGoesToTheLinkStays(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, ours = "a = 1\nc = 1\n", "model = \"of %s\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%s123456789abcdef.c2VhdA\"\n"
	for i, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
		t.Run(argv[0], func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path, program := root+"/dotfiles/config.toml", t.TempDir()+"/helper"
			h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml", holds: path}
			putAt(t, h.target, own)
			linkTo(t, "../elsewhere/tool.toml", path)
			writeHostProgram(t, program, helper, 0o700)
			var backs []string
			starts := func(home, from string) {
				linkTo(t, "../dotfiles", root+"/"+home+"/.tool")
				s := h.settingsOf(home, root+"/holds/"+home+"/config.toml")
				s.harness, s.helper, s.live = "codex", program, root+"/"+home+"/.tool/config.toml"
				h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
				p := Paths{Home: root + "/" + home, Box: home}
				putAt(t, p.LaunchedSettings(), from+fmt.Sprintf(ours, home, home))
				h.runsWhole(launchedStands(s, p) + "ownhome")
				backs = append(backs, s.putBack())
			}
			starts("one", own)
			h.savedOver(path, strings.Replace(readAt(path), own, own+"z = 1\n", 1))
			starts("two", own+"z = 1\n")
			h.savedOver(path, strings.Replace(readAt(path), "z = 1\n", "z = 1\nw = 1\n", 1))
			starts("three", own+"z = 1\nw = 1\n")
			old := strings.Replace(readAt(path), "a = 1\n", "a = 10\n", 1) // what an editor open since then saves
			h.runsWhole(backs[0])
			h.runsWhole(backs[2])
			anew := h.startsAnew()
			programs := h.programs(backs[1])
			at := func(name, of string) int { // the last such program, by its number
				for n := len(programs); n > 0; n-- {
					if strings.HasPrefix(programs[n-1], name) && strings.Contains(programs[n-1], of) {
						return n
					}
				}
				t.Fatalf("no %s of %s among %q", name, of, programs)
				return 0
			}
			from, made := at("rmdir ", path+heldShared+".d")-40, at("ln ", path)
			for n := max(1, from) + i; n <= made; n += 4 { // each shell at every fourth
				anew()
				number, saved := strconv.Itoa(n), t.TempDir()+"/saved"
				code, said := h.runs(numberedPrograms(t, homePrograms, t.TempDir(), "[ $_sn = "+number+" ]", "if [ $n = "+number+" ]; then "+
					"printf '%s' "+shellword.Quote(old)+" > "+path+".mine && mv -f "+path+".mine "+path+"; : > "+saved+"; fi") + backs[1])
				if _, err := os.Stat(saved); err != nil {
					t.Fatalf("that end started fewer than %d programs", n)
				}
				// Saved just as the path is made the link, it is left to the next launch, which is said.
				if code != 0 && !strings.Contains(said, "is looked at again at the next launch") {
					t.Errorf("saved as it started %q: it exited %d saying %q", programs[n-1], code, said)
				}
				_, more := h.runs("che=1 chl=1; " + backs[1])
				said += more
				all, stands := readAt(h.target), readAt(h.target)+readAt(path)
				for text, kept := range h.kept() {
					if strings.Contains(said, kept) {
						all += text
					}
				}
				if !strings.Contains(all, "a = 10\n") || !strings.Contains(all, "z = 1\n") || !strings.Contains(all, "w = 1\n") || !strings.Contains(all, "c = 1\n") {
					t.Errorf("saved as it started %q: a change is lost, the link's file reading %q, kept %q; said %q", programs[n-1], readAt(h.target), h.kept(), said)
				}
				// ALL OF IT IS IN THE LINK'S FILE, so none is kept beside that. One saved as the path is made the link is, beside the path.
				if kept, err := filepath.Glob(h.target + heldAside + "*"); err != nil || len(kept) != 0 {
					t.Errorf("saved as it started %q: %q (%v) is kept beside the link's file, which reads %q; said %q", programs[n-1], kept, err, readAt(h.target), said)
				}
				if strings.Contains(stands, "model") || strings.Contains(stands, "crewlet_rt") {
					t.Errorf("saved as it started %q: a run's is left, the link's file reading %q, the path %q; said %q", programs[n-1], readAt(h.target), readAt(path), said)
				}
			}
		})
	}
}

// WHAT A RUN'S END TOOK UP AT A PATH IS IN ITS FILE, OR KEPT BESIDE IT AND NAMED, once the file its link led to is deleted, or moved over
// the path, and the path stays a file: also after a save there from a text older than that change. Nothing is kept where all of it stands.
//
// Mutation, red: have the hold go to the path without what was taken up.
func TestWhatWasTakenUpAtAPathOutlastsTheLinksFile(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, ours = "a = 1\nc = 1\n", "model = \"of %s\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%s123456789abcdef.c2VhdA\"\n"
	for name, c := range map[string]struct {
		moved, older bool
		kept         int
	}{
		"deleted":                       {},
		"deleted, an older text saved":  {older: true, kept: 1},
		"moved there":                   {moved: true, kept: 1},
		"moved there, then an older on": {moved: true, older: true, kept: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				path, program := root+"/dotfiles/config.toml", t.TempDir()+"/helper"
				h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
				putAt(t, h.target, own)
				linkTo(t, "../elsewhere/tool.toml", path)
				writeHostProgram(t, program, helper, 0o700)
				var backs, texts []string
				for _, home := range []string{"one", "two"} {
					linkTo(t, "../dotfiles", root+"/"+home+"/.tool")
					s := h.settingsOf(home, root+"/holds/"+home+"/config.toml")
					s.harness, s.helper, s.live = "codex", program, root+"/"+home+"/.tool/config.toml"
					h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
					p := Paths{Home: root + "/" + home, Box: home}
					putAt(t, p.LaunchedSettings(), own+fmt.Sprintf(ours, home, home))
					h.runsWhole(launchedStands(s, p) + "ownhome")
					backs, texts = append(backs, s.putBack()), append(texts, readAt(path))
				}
				h.savedOver(path, strings.Replace(texts[1], own, own+"z = 1\n", 1))
				h.runsWhole(backs[0])
				if c.moved {
					h.do(os.Rename(h.target, path))
				} else {
					h.do(os.Remove(h.target))
				}
				if c.older {
					h.savedOver(path, strings.Replace(texts[0], "a = 1\n", "a = 10\n", 1))
				}
				code, said := h.runs(backs[1])
				all, kept := readAt(path), h.kept()
				for text, at := range kept {
					if !strings.Contains(said, at) || strings.Contains(text, "model") || strings.Contains(text, "crewlet_rt") {
						t.Errorf("%s holds %q, want it named and nothing of a run's; said %q", at, text, said)
					}
					all += text
				}
				if code != 0 || !strings.Contains(all, "z = 1\n") || c.older && !strings.Contains(readAt(path), "a = 10\n") || strings.Contains(readAt(path), "model") || len(kept) != c.kept {
					t.Errorf("it exited %d, the path reading %q, kept %q, want %d; said %q", code, readAt(path), kept, c.kept, said)
				}
			})
		})
	}
}

// WHAT IS SAVED OVER A LINK BETWEEN A RUN'S HOLD AND ITS LAUNCH STAYS, whichever link on the way it was, and the path is the link again as the
// last run ends: also where another run has taken hold of it as a file by then, which that launch then leaves one.
//
// And where that link's file was cut short meanwhile, what it had is there too, and the short text beside it.
//
// Mutations, red: have a launch look at the home's own path alone; have it go by the hold of the file the link led to, whoever holds the path;
// go by the file a link leads to as it stands, however short; look for links on the way past a path that is held as a file itself;
// end at a path another run holds, whatever was taken up further on.
func TestASaveOverALinkBeforeALaunchStays(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const short = "a = 1\nc ="
	const own, ours = "a = 1\nc = 1\n", "model = \"of %s\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%s123456789abcdef.c2VhdA\"\n"
	for name, c := range map[string]struct {
		further bool // each home's own path is a link to the one that is saved over
		steps   string
	}{
		"a link on the way":                                 {true, "hold one, save, launch one, end one"},
		"a link on the way, before a second look":           {true, "hold one, launch one, save, launch one, end one"},
		"a link on the way, a second run at work":           {true, "hold one, launch one, hold two, save, launch two, end one, end two"},
		"a link on the way another run holds by now":        {true, "hold one, save, hold two, save, launch one, save the file, launch two, end one, end two"},
		"the home's own path":                               {false, "hold one, save, launch one, end one"},
		"the home's own path another run holds":             {false, "hold one, save, hold two, save, launch one, save the file, launch two, end one, end two"},
		"the same, the other one ending first":              {false, "hold one, save, hold two, save, launch one, save the file, launch two, end two, end one"},
		"the link's file cut short by then":                 {false, "hold one, launch one, save, hold two, launch two, end one, cut, end two"},
		"the same, of a link on the way":                    {true, "hold one, launch one, save, hold two, launch two, end one, cut, end two"},
		"a link further on than the path another run holds": {false, "hold one, save, hold two, launch two, save on, launch one, end one, end two"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				path, program := root+"/dotfiles/config.toml", t.TempDir()+"/helper"
				h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
				putAt(t, h.target, own)
				on, leads := root+"/way/tool.toml", "../elsewhere/tool.toml"
				if strings.Contains(c.steps, "save on") {
					linkTo(t, leads, on)
					leads = "../way/tool.toml"
				}
				linkTo(t, leads, path)
				writeHostProgram(t, program, helper, 0o700)
				var added, said []string
				for _, step := range strings.Split(c.steps, ", ") {
					does, of, _ := strings.Cut(step, " ")
					s, p := h.settingsOf(of, root+"/holds/"+of+"/config.toml"), Paths{Home: root + "/" + of, Box: of}
					s.harness, s.helper, s.live = "codex", program, root+"/"+of+"/.tool/config.toml"
					switch does {
					case "hold":
						if c.further {
							linkTo(t, "../../dotfiles/config.toml", s.live)
						} else {
							linkTo(t, "../dotfiles", filepath.Dir(s.live))
						}
						h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
					case "launch":
						putAt(t, p.LaunchedSettings(), own+fmt.Sprintf(ours, of, of))
						h.runsWhole(launchedStands(s, p) + "ownhome")
						if readAt(s.live) != readAt(p.LaunchedSettings()) {
							t.Errorf("launched, %s reads %q, want what the launch wrote", s.live, readAt(s.live))
						}
					case "save":
						at := map[string]string{"": path, "on": on, "the file": h.target}[of]
						added = append(added, fmt.Sprintf("k%d = 1\n", len(added)))
						h.savedOver(at, added[len(added)-1]+readAt(at))
					case "cut":
						putAt(t, h.target, short)
					case "end":
						_, says := h.runs(s.putBack())
						said = append(said, says)
					}
				}
				now := readAt(h.target)
				for _, line := range append(added, strings.SplitAfter(strings.TrimSpace(own), "\n")...) {
					if !strings.Contains(now, line) {
						t.Errorf("%q is lost, the file reading %q; said %q", line, now, said)
					}
				}
				if to, err := os.Readlink(path); err != nil || to != leads {
					t.Errorf("the path is %q (%v), want the link again; said %q", to, err, said)
				}
				if to, err := os.Readlink(on); strings.Contains(c.steps, "save on") && (err != nil || to != "../elsewhere/tool.toml") {
					t.Errorf("the link further on is %q (%v), want it again; said %q", to, err, said)
				}
				kept := map[string]string{}
				if strings.Contains(c.steps, "cut") {
					kept[short] = h.kept()[short]
				}
				if strings.Contains(now, "model") || strings.Contains(now, "crewlet") || !maps.Equal(h.kept(), kept) || !strings.Contains(strings.Join(said, ""), kept[short]) {
					t.Errorf("the file reads %q, kept %q, want nothing of a run's and %d texts kept and named; said %q", now, h.kept(), len(kept), said)
				}
			})
		})
	}
}

// WHEREVER SUCH A LAUNCH IS KILLED, the next clear has what was saved over a link on the way in the link's file, that path the link again,
// and nothing of the hold's left, also where somebody made the path the link again first. Each shell takes the kills at every fourth
// program so, and at the one after it.
//
// Mutations, red: make the link again before its change is on record; leave the copy a look reads that link's file into.
func TestASaveOverALinkOnTheWayOutlastsAKilledLaunch(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, added = "a = 1\nc = 1\n", "k = 1\n"
	for i, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
		t.Run(argv[0], func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path, program := root+"/dotfiles/config.toml", t.TempDir()+"/helper"
			h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
			putAt(t, h.target, own)
			linkTo(t, "../elsewhere/tool.toml", path)
			writeHostProgram(t, program, helper, 0o700)
			s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
			s.harness, s.helper, s.live = "codex", program, root+"/one/.tool/config.toml"
			linkTo(t, "../../dotfiles/config.toml", s.live)
			h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
			h.savedOver(path, added+own)
			putAt(t, p.LaunchedSettings(), own+"model = \"of one\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n")
			for n, step := range h.steps(launchedStands(s, p) + "ownhome") {
				undone := n%4 == (i+1)%4
				if n%4 != i && !undone {
					continue
				}
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.do(os.RemoveAll(h.target + heldShared + ".lock"))
				if undone {
					h.do(os.Remove(path))
					linkTo(t, "../elsewhere/tool.toml", path)
				}
				code, said := h.runs("che=1 chl=1; " + s.putBack())
				to, _ := os.Readlink(path)
				left, _ := filepath.Glob(s.held + "*")
				if now := readAt(h.target); code != 0 || !undone && !strings.Contains(now, added) || !strings.Contains(now, own) || strings.Contains(now, "crewlet") || to != "../elsewhere/tool.toml" || len(left) != 0 {
					t.Errorf("killed as it started %s, the clear exited %d, the file reading %q, the path %q, records left %q; said %q", step.program, code, now, to, left, step.said+said)
				}
			}
		})
	}
}

// WHEREVER AN END IS KILLED THE NEXT RUN STARTS, with files saved over the links on its way, one of them again after the kill in every other
// state that has the hold of the run's own path yet, what was saved then lost nowhere. And NO FILE BESIDE THE SETTINGS OR THE LINKS HOLDS WHAT THE FIRST
// RUN'S SERVERS WERE GIVEN once that run is over too: each file there is looked through, the box's own directory aside. Each shell takes the
// kills at every fourth program.
//
// Mutations, each red: know a file an end took up by its record alone; keep what nobody can place as it is.
func TestARunStartsAfterAnEndKilledAtItsLinks(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, key = "own = 1\nlast = 1\n", "made-up-key-0001"
	for i, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
		t.Run(argv[0], func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path, between, program := root+"/dotfiles/config.toml", root+"/between/config.toml", t.TempDir()+"/helper"
			h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
			putAt(t, h.target, own)
			linkTo(t, "../elsewhere/tool.toml", between)
			linkTo(t, "../between/config.toml", path)
			writeHostProgram(t, program, helper, 0o700)
			s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
			s.harness, s.helper, s.live = "codex", program, root+"/one/.tool/config.toml"
			linkTo(t, "../../dotfiles/config.toml", s.live)
			hold, launch := holdHomeShell(s.live, s.held, s.box, s.settle()), launchedStands(s, p)+"ownhome"
			putAt(t, p.LaunchedSettings(), own+"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n[mcp_servers.tool]\ncommand = \"tool\"\nenv = { KEY = \""+key+"\" }\n")
			h.runsWhole(hold)
			h.runsWhole(launch)
			for i, at := range []string{between, path, s.live} {
				h.savedOver(at, strings.Replace(readAt(p.LaunchedSettings()), "own = 1", "own = "+strconv.Itoa(2+i), 1))
			}
			for n, step := range h.steps(s.putBack()) {
				if n%4 != i {
					continue
				}
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				for _, at := range []string{path, between, s.live, h.target} {
					h.do(os.RemoveAll(at + heldShared + ".lock"))
					entries, _ := filepath.Glob(at + heldShared + ".d/*")
					for _, entry := range entries { // the killed run's, long since
						then := time.Now().Add(-time.Hour)
						h.do(os.Chtimes(entry, then, then))
					}
				}
				entries, _ := filepath.Glob(h.target + heldShared + ".d/*")
				since := n%8 == i && len(entries) != 0 && strings.HasPrefix(readAt(s.held+heldPlace), s.live+"\n")
				if since {
					h.savedOver(path, "since = 1\n"+readAt(path))
				}
				said, found := step.said, false
				for what, cmd := range []string{hold, launch, s.putBack(), "che=1 chl=1; " + s.putBack()} {
					code, tells := h.runs(cmd)
					if said += tells; code != 0 {
						t.Errorf("an end killed as it started %s: %s of the next run exited %d saying %q", step.program, []string{"the hold", "the launch", "the end", "the clear"}[what], code, tells)
					}
				}
				h.do(filepath.WalkDir(h.root, func(at string, d fs.DirEntry, err error) error {
					if err == nil && d.IsDir() && at == filepath.Dir(p.LaunchedSettings()) {
						return filepath.SkipDir
					}
					if err == nil && strings.Contains(at, heldShared) && !strings.Contains(at, heldShared+".lockn.") {
						t.Errorf("an end killed as it started %s: %s is still there; said %q", step.program, at, said)
					}
					got := readAt(at)
					found = found || strings.Contains(got, "since = 1")
					if err == nil && d.Type().IsRegular() && (strings.Contains(got, key) || strings.Contains(got, "crewlet_rt1.")) {
						t.Errorf("an end killed as it started %s: %s holds what a run was given: %q; said %q", step.program, at, got, said)
					}
					return err
				}))
				if since && !found {
					t.Errorf("an end killed as it started %s: what was saved at %s since is nowhere; said %q", step.program, path, said)
				}
			}
		})
	}
}

// AFTER AN END KILLED AS THE SHARED TEXT WAS GONE ALREADY the file is the person's again: what they add, change and take out there before the
// next hold, or between that and its launch, stands once that run is over, and nothing is said of it. So does what they save over a link on
// the way, which is made the link again. One cut short is no change: the file comes back whole, and that is said.
//
// Mutations, each red: lay no shared text again; lay it from the file as the launch finds it.
func TestWhatIsSavedAfterAKilledEndStands(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "own = 1\nmid = 1\nlast = 1\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		program := t.TempDir() + "/helper"
		h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
		putAt(t, h.target, own)
		writeHostProgram(t, program, helper, 0o700)
		s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
		s.harness, s.helper, s.live = "codex", program, root+"/one/.tool/config.toml"
		between := root + "/between/tool.toml"
		linkTo(t, "../elsewhere/tool.toml", between)
		linkTo(t, "../../between/tool.toml", s.live)
		hold, launch := holdHomeShell(s.live, s.held, s.box, s.settle()), launchedStands(s, p)+"ownhome"
		putAt(t, p.LaunchedSettings(), own+"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n")
		h.runsWhole(hold)
		h.runsWhole(launch)
		var killed string
		for _, step := range h.steps(s.putBack()) {
			at := func(path string) string { return step.tree + strings.TrimPrefix(path, h.root) }
			_, shared := os.Lstat(at(h.target + heldShared))
			_, copied := os.Lstat(at(s.held))
			if entries, _ := filepath.Glob(at(h.target + heldShared + ".d/*")); shared != nil && copied == nil && len(entries) != 0 {
				killed = step.tree
				break
			}
		}
		if killed == "" {
			t.Fatal("no end was killed with the shared text gone and the run's own copy there")
		}
		changed := strings.Replace(own, "own = 1", "own = 2", 1)
		for what, c := range map[string]struct{ at, saved, want string }{
			"added": {h.target, own + "since = 1\n", ""}, "changed": {h.target, changed, ""}, "taken out": {h.target, strings.Replace(own, "mid = 1\n", "", 1), ""}, "changed over a link": {between, changed, ""},
			"cut short": {h.target, "own = 1\nmi", own},
		} {
			for _, held := range []bool{false, true} {
				h.do(os.RemoveAll(h.root))
				h.do(exec.CommandContext(t.Context(), "cp", "-a", killed, h.root).Run())
				h.do(os.RemoveAll(h.target + heldShared + ".lock"))
				entries, _ := filepath.Glob(h.target + heldShared + ".d/*")
				for _, entry := range entries { // the killed run's, long since
					then := time.Now().Add(-time.Hour)
					h.do(os.Chtimes(entry, then, then))
				}
				if !held {
					h.savedOver(c.at, c.saved)
				}
				h.runsWhole(hold)
				if held {
					h.savedOver(c.at, c.saved)
				}
				code, said := h.runs(launch)
				ended, tells := h.runs(s.putBack())
				to, _ := os.Readlink(between)
				if now := readAt(h.target); code != 0 || ended != 0 || now != cmp.Or(c.want, c.saved) || to != "../elsewhere/tool.toml" || (said+tells != "") != (c.want != "") {
					t.Errorf("%s, the next run's hold there already: %v: the launch exited %d, the end %d, saying %q, the file then reading %q, want %q, the link on the way leading to %q", what, held, code, ended, said+tells, now, cmp.Or(c.want, c.saved), to)
				}
			}
		}
	})
}

// A LINK THAT WAS DELETED OR POINTED ELSEWHERE IS THERE AGAIN AS THE RUN WHOSE OWN PATH IT IS ENDS, or its clear, though another
// run has it further on its way: that one sees to a plain file there alone, so the end doesn't leave it to it, nor say so.
//
// Mutation, red: wait for every run that has the path on its way, whatever stands there.
func TestALinkGoneFromAnotherRunsWayIsMadeAgainByItsOwn(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(s *sharedLink){
		"deleted":         func(s *sharedLink) { s.do(os.Remove(s.path)) },
		"led elsewhere":   func(s *sharedLink) { s.do(os.Remove(s.path)); linkTo(s.t, "other.json", s.path) },
		"a directory now": func(s *sharedLink) { s.do(os.Remove(s.path)); s.do(os.Mkdir(s.path, 0o700)) },
	} {
		for _, order := range [][]int{{0, 1}, {1, 0}} {
			for _, killed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/its own ending as number %d, killed %t", name, order[0]+1, killed), func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						s := newSharedLink(t, argv, false)
						further := s.root + "/further/.tool/settings.json"
						linkTo(t, "../../dotfiles/settings.json", further)
						s.use(1, further)
						s.starts(0)
						s.starts(1)
						putAt(t, s.path[:len(s.path)-len("settings.json")]+"other.json", "other\n")
						does(s)
						said := ""
						for _, i := range order {
							words := s.must(map[bool]string{true: "che=1 chl=1; "}[killed] + s.back[i])
							if strings.Contains(words, "makes it the link") || strings.Contains(words, "is left so") {
								t.Errorf("run %d leaves it to another, or for good: %q", i+1, words)
							}
							said += words
						}
						// What stood there may be somebody's: it is set aside, named.
						if aside := s.path + heldAside; strings.Contains(said, "What stood there is "+aside+",") {
							s.do(os.RemoveAll(aside))
						}
						s.isOver("at the end", said)
						if to, _ := os.Readlink(further); to != "../../dotfiles/settings.json" {
							t.Errorf("the other home's path leads to %q; said %q", to, said)
						}
						if !strings.Contains(said, s.path) && !strings.Contains(said, sharedHomes[0]+"/.tool/settings.json") {
							t.Errorf("the link is there again unsaid: %q", said)
						}
					})
				})
			}
		}
	}
}

// A LINK FURTHER ON THE WAY THAT IS GONE AS A RUN ENDS IS MADE AGAIN, and that is said, whichever run ends first, whether it went while
// all were at work or once one had left the others a plain file there, and by a clear as by an end. Nothing is made where its directory
// went, or what it led to, and that is said. One that leads elsewhere by now, or is a directory, is somebody's own doing: it stays, named.
//
// Mutations, each red: make no such link; make it though its directory is gone; say nothing of one that leads elsewhere.
func TestALinkOnTheWayThatWasDeletedIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	const again, not = " was deleted during the run, and is the link to " + sharedLeads + " again\n", " was not made the link to " + sharedLeads + " again that it was: "
	for what, c := range map[string]struct {
		does  func(s *sharedLink)
		says  string
		stays string // what the link reads at the end, where it isn't as it was
	}{
		"deleted":                     {func(s *sharedLink) { s.do(os.Remove(s.path)) }, again, sharedLeads},
		"deleted, and what it led to": {func(s *sharedLink) { s.do(os.Remove(s.path)); s.do(os.Remove(s.end)) }, not + "%s/elsewhere/tool.json is gone\n", ""},
		"gone with its directory":     {func(s *sharedLink) { s.do(os.RemoveAll(filepath.Dir(s.path))) }, not + "its directory is gone\n", ""},
		"led elsewhere": {func(s *sharedLink) {
			s.do(os.Remove(s.path))
			putAt(s.t, s.root+"/dotfiles/other.json", "other\n")
			linkTo(s.t, "other.json", s.path)
		}, ", a link to " + sharedLeads + " as the run started, leads to %s/dotfiles/other.json by now, and is left so\n", "other.json"},
		"a directory now": {func(s *sharedLink) { s.do(os.Remove(s.path)); s.do(os.Mkdir(s.path, 0o700)) }, ", a link to " + sharedLeads + " as the run started, is no link any more, and is left so\n", ""},
	} {
		for _, order := range [][]int{{0}, {0, 1}, {1, 0}} {
			for _, between := range []bool{false, true}[:len(order)] {
				t.Run(fmt.Sprintf("%s/%d of the runs, the %s first, between the ends %t", what, len(order), sharedHomes[order[0]], between), func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						for _, killed := range []bool{false, true} {
							s := newSharedLink(t, argv, true)
							for i := range order {
								s.starts(i)
							}
							said := ""
							for n, i := range order {
								if between == (n == 1) {
									c.does(s)
								} else if between {
									s.changes("during both\n")
								}
								words := s.must(map[bool]string{true: "che=1 chl=1; "}[killed] + s.back[i])
								if between && n == 0 && !strings.Contains(words, ", and makes it the link as it ends if a plain file or nothing is there then\n") {
									t.Errorf("the first end says %q", words)
								}
								said += words
							}
							says, stays := strings.ReplaceAll(c.says, "%s", s.root), c.stays
							if _, err := os.Lstat(s.end); between && err == nil && what == "deleted, and what it led to" {
								says, stays = again, sharedLeads // that file is back for what the first end had taken up for it
							}
							if !strings.Contains(said, s.path+says) {
								t.Errorf("killed %t: it says %q, want %q", killed, said, says)
							}
							if to, _ := os.Readlink(s.path); to != stays {
								t.Errorf("killed %t: the link reads %q at the end, want %q; said %q", killed, to, stays, said)
							}
							if _, err := os.Lstat(s.end); err == nil && linesOf(readAt(s.end)) != linesOf(s.mine) {
								t.Errorf("killed %t: the link's file reads %q, want the lines of %q; said %q", killed, readAt(s.end), s.mine, said)
							}
							if what == "deleted" {
								s.isOver("at the end", said)
							}
							if words := s.must("che=1 chl=1; " + s.back[order[len(order)-1]]); words != "" {
								t.Errorf("killed %t: a clear after it says %q", killed, words)
							}
						}
					})
				})
			}
		}
	}
}

// SO IS ONE LEFT TO A RUN THAT HAS IT FURTHER ON ITS WAY by the run whose own path it is, which ends first: gone after that, the other's end
// makes it the link again.
func TestAPathLeftToAnotherRunAndDeletedIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, false)
		further := s.root + "/further/.tool/settings.json"
		linkTo(t, "../../dotfiles/settings.json", further)
		s.use(1, further)
		s.starts(0)
		s.starts(1)
		s.changes("during both\n")
		said := s.must(s.back[0])
		if !strings.Contains(said, ", and makes it the link as it ends if a plain file or nothing is there then\n") {
			t.Errorf("the first end says %q", said)
		}
		s.do(os.Remove(s.path))
		said += s.must(s.back[1])
		if s.isOver("at the end", said) != 0 || !strings.Contains(said, s.path+" was deleted during the run, and is the link to "+sharedLeads+" again\n") {
			t.Errorf("it says %q", said)
		}
		if again := s.must("che=1 chl=1; " + s.back[1]); again != "" {
			t.Errorf("a clear after it says %q", again)
		}
	})
}

// EVERY DELETED LINK ON THE WAY IS THE LINK AGAIN, two in a row too, and one before a link that a save made a file.
//
// Mutation, red: forget the links before the one the hold goes on to.
func TestEveryDeletedLinkOnTheWayIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(s *sharedLink, third string){
		"two in a row": func(s *sharedLink, third string) { s.do(os.Remove(s.path)); s.do(os.Remove(third)) },
		"one before a file": func(s *sharedLink, third string) {
			s.do(os.Remove(s.path))
			s.savedOver(third, "at the third\n"+readAt(third))
		},
		"one behind a file": func(s *sharedLink, third string) {
			s.savedOver(s.path, "at the third\n"+readAt(s.path))
			s.do(os.Remove(third))
		},
		"the later one alone": func(s *sharedLink, third string) { s.do(os.Remove(third)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				third := s.root + "/between/tool.json"
				s.do(os.Remove(s.path))
				linkTo(t, "../between/tool.json", s.path)
				linkTo(t, sharedLeads, third)
				s.starts(0)
				does(s, third)
				said := s.must(s.back[0])
				one, _ := os.Readlink(s.path)
				two, _ := os.Readlink(third)
				want := "own\n"
				if strings.Contains(name, "a file") {
					want = "at the third\nown\n"
				}
				if one != "../between/tool.json" || two != sharedLeads || linesOf(readAt(s.end)) != linesOf(want) {
					t.Errorf("the links read %q and %q, the file %q; said %q", one, two, readAt(s.end), said)
				}
			})
		})
	}
}

// WHERE SOMETHING ELSE ON THE WAY CHANGED TOO, a deleted link is made again if the file and what it led to are there, or it is
// said why not, by what is so: never that a link is gone that stands and leads nowhere.
//
// Mutations, each red: ask whether what it led to leads to a file; go by where the home's path or the file lies; go by the file
// alone; forget the links on the way as the hold becomes one of the path; ask nothing of the link's own directory, or of what
// it led to.
func TestADeletedLinkBesideAnotherChangeOnTheWay(t *testing.T) {
	t.Parallel()
	const again, not = " was deleted during the run, and is the link to ../between/tool.json again\n", " was not made the link to ../between/tool.json again that it was: "
	for name, c := range map[string]struct {
		does func(s *sharedLink, live, third string)
		said string
		made bool
	}{
		"the next leads nowhere": {func(s *sharedLink, _, third string) { s.do(os.Remove(third)); linkTo(s.t, "nowhere.json", third) }, again, true},
		"the home's directory moved, a link there": {func(s *sharedLink, live, _ string) {
			s.do(os.Rename(filepath.Dir(live), s.root+"/one/dot"))
			linkTo(s.t, "dot", filepath.Dir(live))
		}, again, true},
		"the file's directory moved, a link there": {func(s *sharedLink, _, _ string) {
			s.do(os.Rename(filepath.Dir(s.end), s.root+"/moved"))
			linkTo(s.t, "moved", filepath.Dir(s.end))
		}, not + "%s/elsewhere/tool.json lies elsewhere by now\n", false},
		"its own directory moved, a link there": {func(s *sharedLink, _, _ string) {
			s.do(os.Rename(filepath.Dir(s.path), s.root+"/moved"))
			linkTo(s.t, "moved", filepath.Dir(s.path))
		}, not + "its directory leads elsewhere by now, or cannot be looked into\n", false},
		"the next gone with its directory": {func(s *sharedLink, _, third string) { s.do(os.RemoveAll(filepath.Dir(third))) },
			not + "%s/between/tool.json is gone\n", false},
		"its own directory takes no new file": {func(s *sharedLink, _, _ string) {
			s.do(os.Remove(s.path))
			s.do(os.Chmod(filepath.Dir(s.path), 0o500)) //nolint:gosec // a directory that takes no new file
		}, strings.TrimSuffix(not, ": ") + "\n", false},
		"the file gone": {func(s *sharedLink, _, _ string) { s.do(os.Remove(s.end)) }, not + "%s/elsewhere/tool.json is gone\n", false},
		"the file gone, the home's path a file": {func(s *sharedLink, live, _ string) {
			s.savedOver(live, "mine\n"+readAt(live))
			s.do(os.Remove(s.end))
		}, not + "%s/elsewhere/tool.json is gone\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				live, third := s.root+"/one/.tool/settings.json", s.root+"/between/tool.json"
				s.do(os.Remove(s.path))
				linkTo(t, "../between/tool.json", s.path)
				linkTo(t, sharedLeads, third)
				s.starts(0)
				c.does(s, live, third)
				if err := os.Remove(s.path); !errors.Is(err, fs.ErrNotExist) {
					s.do(err)
				}
				said := s.must(s.back[0])
				if want := s.path + strings.ReplaceAll(c.said, "%s", s.root); strings.Count(said, want) != 1 || name != "the next gone with its directory" && strings.Contains(said, third+" is gone") {
					t.Errorf("it said %q, want %q once", said, want)
				}
				if to, err := os.Readlink(s.path); c.made != (to == "../between/tool.json") || !c.made && err == nil {
					t.Errorf("the link reads %q, want it made again: %t; said %q", to, c.made, said)
				}
			})
		})
	}
}

// SO IS ONE ON THE WAY TO A LINK THAT ANOTHER RUN HAD LEFT WORD OF, once the hold is of that link.
//
// Mutation, red: forget the links before it as the hold becomes one of the link.
func TestADeletedLinkBeforeOneLeftToTheRunIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, true)
		third := s.root + "/between/tool.json"
		s.do(os.Remove(s.path))
		linkTo(t, "../between/tool.json", s.path)
		linkTo(t, sharedLeads, third)
		s.starts(0)
		s.savedOver(third, "at the third\n"+readAt(third))
		s.starts(1)
		said := s.must(s.back[0])
		s.do(os.Remove(s.path))
		said += s.must(s.back[1])
		one, _ := os.Readlink(s.path)
		two, _ := os.Readlink(third)
		if one != "../between/tool.json" || two != sharedLeads || linesOf(readAt(s.end)) != linesOf("at the third\nown\n") {
			t.Errorf("the links read %q and %q, the file %q; said %q", one, two, readAt(s.end), said)
		}
	})
}

// A LINK THAT COULD NOT BE MADE AGAIN IS MADE AT THE NEXT LOOK, with all else that end had left to do: what it goes on to next
// waits for it, so the run's entry is there still.
//
// Mutations, each red: let the failure go at the hold's end, or between two of the links; go on to the next link, or to the one left
// to the run, past it.
func TestADeletedLinkThatCouldNotBeMadeIsMadeAtTheNextLook(t *testing.T) {
	t.Parallel()
	overThird := func(s *sharedLink, third string) { s.savedOver(third, "at the third\n"+readAt(third)) }
	for name, c := range map[string]struct {
		does  func(s *sharedLink, third string)
		third bool // it is the further one that can't be made
		left  bool // the change at the further one is left to a second run
		want  string
	}{
		"one":                         {func(*sharedLink, string) {}, false, false, "own\n"},
		"the further of two":          {func(s *sharedLink, third string) { s.do(os.Remove(third)) }, true, false, "own\n"},
		"before one saved over":       {overThird, false, false, "at the third\nown\n"},
		"before one left to this run": {overThird, false, true, "at the third\nown\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				third, armed, ends := s.root+"/between/tool.json", s.root+"/armed", 0
				s.do(os.Remove(s.path))
				linkTo(t, "../between/tool.json", s.path)
				linkTo(t, sharedLeads, third)
				s.starts(0)
				c.does(s, third)
				if c.left {
					s.starts(1)
					s.must(s.back[0])
					ends = 1
				}
				s.do(os.Remove(s.path))
				putAt(t, armed, "")
				fails := map[bool]string{false: s.path, true: third}[c.third]
				code, said := s.runs(`ln() { if [ -e ` + armed + ` ] && [ "$4" = ` + fails + ` ]; then command rm -f ` + armed + `; return 1; fi; command ln "$@"; }; ` + s.back[ends])
				if _, err := os.Stat(armed); err == nil || code == 0 {
					t.Fatalf("met: %t; the end exited %d, want it to fail; said %q", err != nil, code, said)
				}
				said += s.must(s.back[ends])
				one, _ := os.Readlink(s.path)
				two, _ := os.Readlink(third)
				if one != "../between/tool.json" || two != sharedLeads || linesOf(readAt(s.end)) != linesOf(c.want) {
					t.Errorf("the links read %q and %q, the file %q, want %q; said %q", one, two, readAt(s.end), c.want, said)
				}
			})
		})
	}
}

// HOWEVER THE FILE IS HELD THE DELETED LINK IS MADE AGAIN: by the home alone, its directory taking no new file, and beside
// another run that holds the link's own path as having none.
//
// Mutations, each red: see to the links only where the hold is shared; pass by a path another run holds, whatever as.
func TestADeletedLinkIsTheLinkAgainHoweverHeld(t *testing.T) {
	t.Parallel()
	for name, closed := range map[string]bool{"by the home alone": true, "beside a hold of no file": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				if dir := filepath.Dir(s.end); closed {
					s.do(os.Chmod(dir, 0o500))                     //nolint:gosec // a directory that takes no new file
					t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // for the test's own clearing
				}
				s.starts(0)
				s.do(os.Remove(s.path))
				if !closed {
					s.use(1, s.path)
					s.must(s.hold[1])
				}
				said := s.must(s.back[0])
				if !closed {
					said += s.must(s.back[1])
				}
				if to, _ := os.Readlink(s.path); to != sharedLeads || readAt(s.end) != "own\n" {
					t.Errorf("the link reads %q, the file %q; said %q", to, readAt(s.end), said)
				}
			})
		})
	}
}

// WHERE A LINK ON THE WAY LEADS TO A COPY MADE OF THE FILE DURING THE RUN, the run's end leaves both as they are and says where the link
// leads, and the next run's start holds that copy without the ended run's servers, which is what its end gives back. What the
// person has in it stays.
//
// Mutation, red: hold a file as it stands, whatever a run's form shows in it.
func TestACopyALinkLeadsToByNowIsClearedByTheNextRun(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "own = 1\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		program := t.TempDir() + "/helper"
		h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
		putAt(t, h.target, own)
		writeHostProgram(t, program, helper, 0o700)
		s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
		s.harness, s.helper, s.live = "codex", program, root+"/one/.tool/config.toml"
		between, copied := root+"/between/tool.toml", root+"/between/copy.toml"
		linkTo(t, "../elsewhere/tool.toml", between)
		linkTo(t, "../../between/tool.toml", s.live)
		hold, launch := holdHomeShell(s.live, s.held, s.box, s.settle()), launchedStands(s, p)+"ownhome"
		const server = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n"
		putAt(t, p.LaunchedSettings(), own+server)
		h.runsWhole(hold)
		h.runsWhole(launch)
		putAt(t, copied, "mine = 1\n"+readAt(h.target))
		h.do(os.Remove(between))
		linkTo(t, "copy.toml", between)
		code, said := h.runs(s.putBack())
		if to, _ := os.Readlink(between); code != 0 || to != "copy.toml" || readAt(h.target) != own ||
			!strings.Contains(said, between+", a link to ../elsewhere/tool.toml as the run started, leads to "+copied+" by now, and is left so\n") {
			t.Errorf("the end exited %d saying %q, the link reads %q, the file %q", code, said, to, readAt(h.target))
		}
		if !strings.Contains(readAt(copied), "crewlet_rt1.") {
			t.Fatalf("the copy reads %q, with no server of the run's to clear", readAt(copied))
		}
		h.runsWhole(hold)
		if got := readAt(copied + heldShared); strings.Contains(got, "crewlet") || !strings.Contains(got, "mine = 1\n") {
			t.Errorf("the next run holds the copy as %q, want the person's own alone", got)
		}
		h.runsWhole(launch)
		h.runsWhole(s.putBack())
		if got := readAt(copied); strings.Contains(got, "crewlet") || !strings.Contains(got, "mine = 1\n") || !strings.Contains(got, own) {
			t.Errorf("after the next run the copy reads %q, want the person's own alone", got)
		}
	})
}

// A DELETED LINK ON THE WAY THAT ANOTHER RUN HOLDS AS A FILE, as it was when that one started, is not made while it does, and that is said.
//
// Mutation, red: make it though somebody holds it.
func TestADeletedLinkOnTheWayIsNotMadeWhileAnotherRunHoldsIt(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, true)
		s.use(1, s.path)
		s.starts(0)
		s.changes("before the second\n")
		s.starts(1)
		s.do(os.Remove(s.path))
		said := s.must(s.back[0])
		if _, err := os.Lstat(s.path); !os.IsNotExist(err) || !strings.Contains(said, s.path+" was not made the link to "+sharedLeads+" again that it was: another run holds it as a file\n") {
			t.Errorf("at the path: %v, want nothing; said %q", err, said)
		}
		s.must(s.back[1])
	})
}

// WHERE A THIRD RUN HOLDS THE LINK'S FILE BY A LINK OF ITS OWN, what was changed at the path goes into
// the copy that run gives back, and the path is the link again before that.
func TestWhatASharedPathHeldGoesIntoTheCopyOfWhoeverHasTheFile(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, false)
		linkTo(t, "../elsewhere/tool.json", s.root+"/own/settings.json")
		s.starts(0)
		s.changes("before the second\n")
		s.starts(1)
		s.path = s.root + "/own/settings.json"
		s.use(2, s.path)
		s.starts(2)
		s.path = s.root + "/dotfiles/settings.json"
		said := s.must(s.back[0])
		s.changes("after the first\n")
		said += s.must(s.back[1])
		if to, _ := os.Readlink(s.path); to != sharedLeads {
			t.Errorf("the path leads to %q before the third run's end, want %q; said %q", to, sharedLeads, said)
		}
		if said += s.must(s.back[2]); s.isOver("at the end", said) != 0 {
			t.Errorf("something is left beside the path or its file; said %q", said)
		}
	})
}

// WHERE THE PATH CAN'T BE THE LINK AGAIN IT STAYS THE PERSON'S FILE, and that is said: whatever became of the
// link's file by the last run's end, that end succeeds, what the person changed is at the path, neither file has
// a run's entries, and no record is left. A read-only one waits, held, for the clear once it can be written.
//
// Mutation, red: make the link before what it leads to can take the change.
func TestASharedPathWhoseLinkCannotTakeItStaysAFile(t *testing.T) {
	t.Parallel()
	const stays, waits, deleted = "can no longer be written. It stays a file\n", "it changed under a run and is read-only.", "was deleted during the run, and is the link to "
	for name, c := range map[string]struct {
		does func(s *sharedLink)
		says string
	}{
		"the link's file deleted": {func(s *sharedLink) { s.do(os.Remove(s.end)) }, stays},
		"its directory deleted":   {func(s *sharedLink) { s.do(os.RemoveAll(filepath.Dir(s.end))) }, stays},
		"its directory closed":    {func(s *sharedLink) { s.do(os.Chmod(filepath.Dir(s.end), 0o500)) }, stays}, //nolint:gosec // the test's own directory
		"the link's file closed":  {func(s *sharedLink) { s.do(os.Chmod(s.end, 0o400)) }, waits},
		"the path deleted":        {func(s *sharedLink) { s.do(os.Remove(s.path)); s.mine = "own\n" }, deleted},
	} {
		for _, killed := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", killed"}[killed], func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					s := newSharedLink(t, argv, false)
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(s.end), 0o700) }) //nolint:gosec // the test's own directory
					s.starts(0)
					s.changes("before the second\n")
					s.starts(1)
					s.must(s.back[0])
					s.changes("after the first\n")
					c.does(s)
					said := s.must(map[bool]string{true: "che=1 chl=1; "}[killed] + s.back[1])
					if !strings.Contains(said, c.says) {
						t.Errorf("the end says %q, want %q in it", said, c.says)
					}
					if again := s.must("che=1 chl=1; " + s.back[1]); c.says != waits && again != "" {
						t.Errorf("a clear after it says %q", again)
					}
					if c.says == waits {
						if to, _ := os.Readlink(s.path); to != "" || linesOf(readAt(s.path)) != linesOf(s.mine) {
							t.Errorf("with the link's file closed the path leads to %q and reads %q, want the lines of %q", to, readAt(s.path), s.mine)
						}
						s.do(os.Chmod(s.end, 0o600))
						said += s.must("che=1 chl=1; " + s.back[1])
					}
					if c.says != stays {
						if s.isOver("at the end", said) != 0 {
							t.Errorf("something is left beside the path or its file; said %q", said)
						}
						return
					}
					s.do(os.MkdirAll(filepath.Dir(s.end), 0o700))
					s.do(os.Chmod(filepath.Dir(s.end), 0o700)) //nolint:gosec // the test's own directory
					if to, _ := os.Readlink(s.path); to != "" || linesOf(readAt(s.path)) != linesOf(s.mine) {
						t.Errorf("the path leads to %q and reads %q, want a file of the lines of %q; said %q", to, readAt(s.path), s.mine, said)
					}
					if got := readAt(s.end); strings.Contains(got, "run ") {
						t.Errorf("the link's file reads %q, with a run's entries", got)
					}
					for _, at := range []string{s.path, s.end, s.root + "/two/.crewlet/held.json"} {
						if beside, _ := filepath.Glob(at + ".*"); len(beside) != 0 {
							t.Errorf("still there: %q; said %q", beside, said)
						}
					}
				})
			})
		}
	}
}

// WHERE TWO HOMES' PATHS GO BY ONE LINK THAT A SAVE MADE A FILE, the last of their runs to end makes it the link again,
// whichever that is: the other's path reads as before until then. One that was a file before any run stays one. What was
// saved over a link one of them alone goes by is held to the other's launch too, whose entries were in the file.
//
// Mutations, each red: name the home's own path alone in a run's entry; take a file on the way for a link that was; have
// a launch record none of the links on the other runs' way.
func TestALinkTwoHomesGoByIsLeftToTheLastRun(t *testing.T) {
	t.Parallel()
	for _, first := range []int{0, 1} {
		t.Run([]string{"the first", "the second"}[first]+" ends first", func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				s.starts(0)
				s.starts(1)
				s.changes("beside both\n")
				stood := readAt(s.path)
				said := s.must(s.back[first])
				if to, _ := os.Readlink(s.path); to != "" || readAt(s.path) != stood {
					t.Errorf("with a run still there the path leads to %q and reads %q, want %q as it stood; said %q", to, readAt(s.path), stood, said)
				}
				said += s.must(s.back[1-first])
				if s.isOver("at the end", said) != 0 {
					t.Errorf("something is left beside the path or its file; said %q", said)
				}
			})
		})
	}
	for _, first := range []int{0, 1} {
		t.Run("the other by a way of its own, "+sharedHomes[first]+" ending first", func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				s := newSharedLink(t, argv, true)
				linkTo(t, "../../elsewhere/tool.json", s.root+"/two/.other/settings.json")
				s.use(1, s.root+"/two/.other/settings.json")
				s.starts(0)
				s.starts(1)
				s.changes("beside both\n")
				said := s.must(s.back[first])
				said += s.must(s.back[1-first])
				if s.isOver("at the end", said) != 0 {
					t.Errorf("something is left beside the path or its file; said %q", said)
				}
			})
		})
	}
	t.Run("a file before any run", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			s := newSharedLink(t, argv, true)
			s.savedOver(s.path, "a file of its own\n")
			s.starts(0)
			said := s.must(s.back[0])
			if to, _ := os.Readlink(s.path); to != "" || readAt(s.path) != "a file of its own\n" || readAt(s.end) != "own\n" {
				t.Errorf("the path leads to %q and reads %q, the other file %q; said %q", to, readAt(s.path), readAt(s.end), said)
			}
		})
	})
}

// EACH LINK ON THE WAY IS THE LINK AGAIN where saves made files of two of them, and the file has what was changed at both.
//
// Mutation, red: forget the later links as the hold goes by an earlier one.
func TestEveryLinkOnTheWayIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		s := newSharedLink(t, argv, true)
		third := s.root + "/between/tool.json"
		s.do(os.Remove(s.path))
		linkTo(t, "../between/tool.json", s.path)
		linkTo(t, sharedLeads, third)
		s.starts(0)
		at := readAt(s.end)
		s.savedOver(s.path, "at the second\n"+at)
		s.savedOver(third, "at the third\n"+at)
		said := s.must(s.back[0])
		one, _ := os.Readlink(s.path)
		two, _ := os.Readlink(third)
		if one != "../between/tool.json" || two != sharedLeads || linesOf(readAt(s.end)) != linesOf("at the second\nat the third\nown\n") {
			t.Errorf("the links read %q and %q, the file %q; said %q", one, two, readAt(s.end), said)
		}
		for _, link := range []string{s.path, third, s.end} {
			if beside, _ := filepath.Glob(link + ".crewlet*"); len(beside) != 0 {
				t.Errorf("still there: %q; said %q", beside, said)
			}
		}
	})
}

// OF SAVES AT SEVERAL LINKS OF ONE WAY THE LATER COUNTS, whichever link it was at, and where the files' times can't tell, the one
// nearer the home's path. The other is kept whole beside the file, and named. What a save further
// on added stays, though one nearer lacks it. For a run that ends or was killed, or two, in either order, and an end killed at any
// step. The note helper is the real one, and `stat` answers what the case says of a file's times.
//
// Mutations, each red: have the home's path looked at alone; go by the links' own order; forget what was taken up as the hold
// goes on to the next link.
func TestOfSavesOnOneWayTheLaterCounts(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, both = "a = 1\nc = 1\n", " and each changed: "
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%d123456789abcdef.c2VhdA\"\n"
	const stands = `stat() { case "$*" in "-c %Y %Z -- "*) [ -s "$4.times" ] && cat "$4.times";; "-f %m %c -- "*) return 1;; *) command stat "$@";; esac; }; `
	type save struct {
		at       int // the link, the home's path being the first
		was, now string
		times    string
	}
	for name, c := range map[string]struct {
		saves []save
		want  string
		said  string
		kept  string // the text that does not count
		kills bool
	}{
		"the further, then the nearer": {[]save{{1, "a = 1", "a = 10", "100 100"}, {0, "a = 10", "a = 20", "200 200"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", true},
		"the nearer, then the further": {[]save{{0, "a = 1", "a = 20", "100 100"}, {1, "a = 1", "a = 10", "200 200"}}, "a = 10\nc = 1\n", both, "a = 20\nc = 1\n", true},
		"the nearer, the further, and the nearer again": {[]save{{0, "a = 1", "a = 1\nx = 1", "100 100"}, {1, "c = 1", "c = 1\nb = 1", "200 200"}, {0, "x = 1", "x = 1\ny = 1", "300 300"}},
			"a = 1\nb = 1\nc = 1\nx = 1\ny = 1\n", "lacks what was changed there", "", true},
		"so with one entry":                   {[]save{{0, "a = 1", "a = 5", "100 100"}, {1, "a = 1", "a = 10", "200 200"}, {0, "a = 5", "a = 20", "300 300"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"in one second":                       {[]save{{1, "a = 1", "a = 10", "100 100"}, {0, "a = 10", "a = 20", "100 100"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", true},
		"by one that keeps a time":            {[]save{{1, "a = 1", "a = 10", "100 100"}, {0, "a = 10", "a = 20", "50 200"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"where no time is told":               {[]save{{1, "a = 1", "a = 10", ""}, {0, "a = 10", "a = 20", ""}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"out, then in again":                  {[]save{{1, "c = 1\n", "", "100 100"}, {0, "a = 1", "a = 1\nc = 7", "200 200"}}, "a = 1\nc = 7\n", both, "", false},
		"in, then out again":                  {[]save{{1, "c = 1", "c = 1\nb = 1", "100 100"}, {0, "b = 1\n", "z = 1\n", "200 200"}}, "a = 1\nb = 1\nc = 1\nz = 1\n", "lacks what was changed there", "", false},
		"the last link, then the home's own":  {[]save{{2, "a = 1", "a = 10", "100 100"}, {0, "a = 10", "a = 20", "200 200"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"the last link, then the one before":  {[]save{{2, "a = 1", "a = 10", "100 100"}, {1, "a = 10", "a = 20", "200 200"}}, "a = 20\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"all three, the home's own the last":  {[]save{{2, "a = 1", "a = 10", "100 100"}, {1, "a = 10", "a = 11", "200 200"}, {0, "a = 11", "a = 20", "300 300"}}, "a = 20\nc = 1\n", both, "a = 11\nc = 1\n", true},
		"all three, the home's own the first": {[]save{{0, "a = 1", "a = 20", "100 100"}, {1, "a = 1", "a = 11", "200 200"}, {2, "a = 1", "a = 10", "300 300"}}, "a = 10\nc = 1\n", both, "a = 11\nc = 1\n", false},
		"all three, the one between the last": {[]save{{0, "a = 1", "a = 20", "100 100"}, {2, "a = 1", "a = 10", "200 200"}, {1, "a = 10", "a = 11", "300 300"}}, "a = 11\nc = 1\n", both, "a = 10\nc = 1\n", false},
		"the same at both":                    {[]save{{1, "a = 1", "a = 5", "100 100"}, {0, "c = 1", "c = 1", "100 100"}}, "a = 5\nc = 1\n", "", "", false},
	} {
		links := 2
		for _, s := range c.saves {
			links = max(links, s.at+1)
		}
		for _, ends := range []string{"an end", "a clear", "two, its own first", "two, the other's first"} {
			t.Run(name+"/"+ends, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					h := &placedHome{t: t, argv: argv, root: root, own: own, live: root + "/one/config.toml", target: root + "/elsewhere/tool.toml"}
					way := []string{h.live, root + "/dotfiles/config.toml", root + "/between/config.toml"}[:links]
					putAt(t, h.target, own)
					for i, link := range way {
						linkTo(t, append(slices.Clone(way), h.target)[i+1], link)
					}
					program := t.TempDir() + "/helper"
					writeHostProgram(t, program, helper, 0o700)
					var backs []string
					for i, home := range []string{"one", "two"} {
						if i > 0 && !strings.HasPrefix(ends, "two") {
							break
						}
						s := h.settingsOf(home, root+"/holds/"+home+"/config.toml")
						s.harness, s.helper, s.live = "codex", program, root+"/"+home+"/config.toml"
						if i > 0 {
							linkTo(t, way[1], s.live)
						}
						h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
						p := Paths{Home: root + "/" + home, Box: home}
						putAt(t, p.LaunchedSettings(), own+fmt.Sprintf(table, i))
						h.runsWhole(launchedStands(s, p) + "ownhome")
						backs = append(backs, stands+s.putBack())
					}
					for _, s := range c.saves {
						read := readAt(way[s.at])
						if !strings.Contains(read, s.was) {
							t.Fatalf("%q reads %q, without %q", way[s.at], read, s.was)
						}
						h.savedOver(way[s.at], strings.Replace(read, s.was, s.now, 1))
						putAt(t, way[s.at]+".times", s.times)
					}
					judge := func(when string, code int, said string) {
						t.Helper()
						lines := strings.SplitAfter(readAt(h.target), "\n")
						slices.Sort(lines)
						if got := strings.Join(lines, ""); code != 0 || got != c.want {
							t.Errorf("%s: it exited %d, the file reading %q, want %q; said %q", when, code, got, c.want, said)
						}
						for i, link := range way {
							if to, _ := os.Readlink(link); to != append(slices.Clone(way), h.target)[i+1] {
								t.Errorf("%s: %q leads to %q and reads %q; said %q", when, link, to, readAt(link), said)
							}
						}
						there := c.kept == ""
						for text := range h.kept() {
							there = there || strings.HasPrefix(text, c.kept) && !strings.Contains(text, "crewlet_rt1")
						}
						if !there {
							t.Errorf("%s: kept %q, want %q; said %q", when, h.kept(), c.kept, said)
						}
					}
					if ends == "a clear" && c.kills && argv[0] == "dash" {
						seen := map[string]bool{}
						for _, step := range h.steps(backs[0]) {
							h.do(os.RemoveAll(root))
							h.do(os.Rename(step.tree, root))
							if left := h.asLeft(); seen[left] {
								continue
							} else {
								seen[left] = true
							}
							for _, link := range append(slices.Clone(way), h.target) {
								h.do(os.RemoveAll(link + heldShared + ".lock"))
							}
							code, said := h.runs("che=1 chl=1; " + backs[0])
							judge("killed as it started "+step.program, code, step.said+said)
						}
						return
					}
					said := ""
					if ends == "two, the other's first" {
						slices.Reverse(backs)
					}
					for _, back := range backs {
						if ends == "a clear" {
							back = "che=1 chl=1; " + back
						}
						code, words := h.runs(back)
						if said += words; code != 0 {
							t.Fatalf("it exited %d saying %q", code, said)
						}
						for line := range strings.Lines(words) {
							if strings.Count(words, line) > 1 {
								t.Errorf("one end said twice: %q", line)
							}
						}
					}
					judge("in the end", 0, said)
					if strings.Contains(said, "take that out there") || !strings.Contains(said, c.said) || c.said == "" && said != "" && !strings.Contains(said, " yet: another run still uses it, and makes it the link as it ends if a plain file or nothing is there then\n") {
						t.Errorf("it said %q, want %q", said, c.said)
					}
					if kept := h.kept(); c.kept == "" && len(kept) != 0 {
						t.Errorf("kept %q; said %q", kept, said)
					}
					for _, link := range append(slices.Clone(way), h.target) {
						for _, left := range []string{heldShared, ".new"} {
							if beside, _ := filepath.Glob(link + left + "*"); len(beside) != 0 {
								t.Errorf("still there: %q; said %q", beside, said)
							}
						}
					}
				})
			})
		}
	}
}

// WHAT WAS CHANGED IN THE LINK'S FILE COUNTS AS ANY OTHER TEXT where the last run makes a path the link again that another left it:
// saved later than what was saved at the path it is what the file has, and else what the path has is, the other text kept beside
// the file. What the path lacks of that file stays there, and is named. Changed there before the first run's end, whose write of the
// file moves its times, or after it, the runs ended or killed. The note helper is the real one, and `stat` answers what the case
// says of a file's times, of one a run's end wrote that it was written after all the others.
//
// Mutations, each red: hold the link's file to what it has as the last run comes to it; name nothing the path lacks; have the path's
// count whatever came last; go by the times that the first run's end left.
func TestAPathGivenOnTakesTheLaterOfItsFileAndItself(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, ten, twenty = "a = 1\nc = 1\n", "a = 10\nc = 1\n", "a = 20\nc = 1\n"
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%d123456789abcdef.c2VhdA\"\n"
	const file, lacks = " itself had counts", "That change was kept there: c\n"
	const stands = `stat() { case "$*" in "-c %Y %Z -- "*) if [ -s "$4.times" ] && cmp -s "$4" "$4.saved"; then cat "$4.times"; else echo 900 900; fi;; "-f %m %c -- "*) return 1;; *) command stat "$@";; esac; }; `
	for name, c := range map[string]struct {
		atPath, inFile   string
		pathAt, fileAt   string
		want, said, kept string
	}{
		"one entry, the path's later":     {ten, twenty, "200 200", "100 100", ten, "What was saved at ", twenty},
		"one entry, the file's later":     {ten, twenty, "100 100", "200 200", twenty, file, ten},
		"one entry in one second":         {ten, twenty, "100 100", "100 100", ten, "What was saved at ", twenty},
		"one entry, no time told":         {ten, twenty, "", "?", ten, "What was saved at ", twenty},
		"one added at both":               {own + "z = 1\n", own + "z = 9\n", "100 100", "200 200", own + "z = 9\n", file, own + "z = 1\n"},
		"changed, taken out there later":  {ten, "c = 1\n", "100 100", "200 200", "c = 1\n", file, ten},
		"changed, taken out there before": {ten, "c = 1\n", "200 200", "100 100", ten, "What was saved at ", ""},
		"two entries":                     {ten, "a = 1\nc = 20\n", "200 200", "100 100", "a = 10\nc = 20\n", lacks, ""},
		"the same at both":                {ten, ten, "200 200", "100 100", ten, "", ""},
		"nothing in the file":             {ten, own, "200 200", "100 100", ten, "", ""},
		"a comment in the file, an entry": {ten, "# mine\n" + own, "200 200", "100 100", "# mine\n" + ten, "", ""},
	} {
		for _, after := range []bool{false, true} {
			for _, killed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/after the first end %t, killed %t", name, after, killed), func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						root, err := filepath.EvalSymlinks(t.TempDir())
						if err != nil {
							t.Fatal(err)
						}
						path := root + "/dotfiles/config.toml"
						h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
						putAt(t, h.target, own)
						linkTo(t, "../elsewhere/tool.toml", path)
						program := t.TempDir() + "/helper"
						writeHostProgram(t, program, helper, 0o700)
						var backs []string
						starts := func(i int, home string) {
							linkTo(t, "../dotfiles", root+"/"+home+"/.tool")
							s := h.settingsOf(home, root+"/holds/"+home+"/config.toml")
							s.harness, s.helper, s.live = "codex", program, root+"/"+home+"/.tool/config.toml"
							h.runsWhole(stands + holdHomeShell(s.live, s.held, s.box, s.settle()))
							p := Paths{Home: root + "/" + home, Box: home}
							putAt(t, p.LaunchedSettings(), readAt(path)[:strings.Index(readAt(path)+"\n[", "\n[")]+fmt.Sprintf(table, i))
							h.runsWhole(stands + launchedStands(s, p) + "ownhome")
							backs = append(backs, stands+map[bool]string{true: "che=1 chl=1; "}[killed]+s.putBack())
						}
						timed := func(at, when string) {
							putAt(t, at+".times", when)
							putAt(t, at+".saved", readAt(at))
						}
						changes := func() {
							putAt(t, h.target, strings.Replace(readAt(h.target), own, c.inFile, 1))
							timed(h.target, c.fileAt)
						}
						starts(0, "one")
						h.savedOver(path, strings.Replace(readAt(path), own, c.atPath, 1))
						timed(path, c.pathAt)
						starts(1, "two")
						if !after {
							changes()
						}
						_, first := h.runs(backs[0])
						if after {
							changes()
						}
						want := c.want
						if !after { // a comment written there while a run holds it is said to be gone, by that run's end
							want = strings.TrimPrefix(want, "# mine\n")
						}
						code, said := h.runs(backs[1])
						if to, _ := os.Readlink(path); code != 0 || to != "../elsewhere/tool.toml" || linesOf(readAt(h.target)) != linesOf(want) {
							t.Errorf("it exited %d, the path leading to %q, the file reading %q, want %q; said %q, then %q", code, to, readAt(h.target), want, first, said)
						}
						if c.said == "" && strings.Contains(said, " count") || !strings.Contains(said, c.said) || strings.Contains(said, "crewlet_rt") {
							t.Errorf("the last end said %q, want %q in it; the first %q", said, c.said, first)
						}
						there := c.kept == ""
						for text := range h.kept() {
							there = strings.HasPrefix(text, c.kept) && c.kept != "" && !strings.Contains(text, "crewlet_rt1")
						}
						if !there {
							t.Errorf("kept %q, want %q; said %q, then %q", h.kept(), c.kept, first, said)
						}
					})
				})
			}
		}
	}
}

// A SLIP IN A FILE SAVED OVER THE LINK STOPS NO END, however often one was taken up before it was put right: the text put right counts
// against what stood there before them all, with what somebody changed and took out of what a launch had written. The file is said not to
// read, and nothing of a launch. A launch's own record that doesn't read is still waited for beside one, and named. The note helper is the real one.
//
// Mutations, each red: hold the text put right to the slip; to what the same slip was held to before; take a launch's record for a slip.
func TestASlipSavedOverALinkStopsNoEnd(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, ours = "a = 1\nb = 1\nc = 1\ne = 1\n", "a = 1\nb = 5\nc = 5\ne = 1\nmodel = \"m\"\n"
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%d123456789abcdef.c2VhdA\"\n"
	const changed = "a = 1\nb = 7\nmodel = \"m\"\n" // b another, c, which the launch had written, and e, which it had not, taken out
	const launchs = "a record of what a run's launch wrote there"
	for name, c := range map[string]struct {
		saves  []string // each saved, "@" for what the launches left there, and an end after it; one with "d = " doesn't read
		right  string   // saved before the last end, "@" too
		want   string
		broken bool // the last launch's record doesn't read by then
	}{
		"one, the first save there":   {[]string{"d = [\n@"}, "z = 1\n@", "z = 1\n" + own, false},
		"two, one after the other":    {[]string{"d = [\n@", "d = {\n@"}, "z = 1\n@", "z = 1\n" + own, false},
		"one twice, a save between":   {[]string{"d = [\n@", "y = 1\n@", "d = [\n@"}, "z = 1\n@", "z = 1\n" + own, false},
		"nothing changed besides":     {[]string{"d = [\n@"}, "@", own, false},
		"what a launch wrote changed": {[]string{"d = [\n@"}, changed + fmt.Sprintf(table, 1), "a = 1\nb = 7\nc = 1\n", false},
		"the same with no slip":       {nil, changed + fmt.Sprintf(table, 0), "a = 1\nb = 7\nc = 1\n", false},
		"a launch's record broken":    {[]string{"d = [\n@"}, "z = 1\n@", "z = 1\n" + own, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: argv, root: root, own: own, live: root + "/.tool/config.toml", target: root + "/dotfiles/config.toml", holds: root + "/dotfiles/config.toml"}
				putAt(t, h.target, own)
				linkTo(t, "../dotfiles/config.toml", h.live)
				program := t.TempDir() + "/helper"
				writeHostProgram(t, program, helper, 0o700)
				var backs []string
				for i := range len(c.saves) + 1 {
					box := fmt.Sprintf("box%d", i)
					s := h.settingsOf(box, root+"/holds/"+box+"/config.toml")
					s.harness, s.helper = "codex", program
					h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
					p := Paths{Home: root + "/" + box, Box: box}
					putAt(t, p.LaunchedSettings(), ours+fmt.Sprintf(table, i))
					h.runsWhole(launchedStands(s, p) + "ownhome")
					backs = append(backs, s.putBack())
				}
				launched := readAt(h.live)
				for i, save := range c.saves {
					h.savedOver(h.live, strings.Replace(save, "@", launched, 1))
					slip := strings.Contains(save, "d = ")
					if code, said := h.runs(backs[i]); code != 0 || strings.Contains(said, h.live+" no longer reads as settings") != slip || strings.Contains(said, launchs) {
						t.Fatalf("the end after save %d exited %d saying %q", i, code, said)
					}
				}
				h.savedOver(h.live, strings.Replace(c.right, "@", launched, 1))
				last := backs[len(backs)-1]
				if c.broken { // the launch's own, then the one the slip is held to, which the look before moved aside for the text put right
					records := h.writes()
					for _, find := range []string{records[len(records)-1], h.holds + heldShared + heldRan + "/over.0.*"} {
						found, err := filepath.Glob(find)
						h.do(err)
						if len(found) != 1 {
							t.Fatalf("the records at %s are %q, want one", find, found)
						}
						record := found[0] + "/launched"
						was, stood := readAt(record), readAt(h.target)
						putAt(t, record, "d = [\n")
						if code, said := h.runs(last); code == 0 || readAt(h.target) != stood || !strings.Contains(said, launchs) || !strings.Contains(said, found[0]) {
							t.Errorf("with %s broken it exited %d, the file reading %q, saying %q", record, code, readAt(h.target), said)
						}
						putAt(t, record, was)
					}
				}
				code, said := h.runs(last)
				if to, _ := os.Readlink(h.live); code != 0 || to != "../dotfiles/config.toml" || linesOf(readAt(h.target)) != linesOf(c.want) || strings.Contains(said, launchs) || strings.Contains(said, "given back") {
					t.Errorf("the last end exited %d, the path leading to %q, the file reading %q, want %q; said %q", code, to, readAt(h.target), c.want, said)
				}
				if again, more := h.runs(last); again != 0 || linesOf(readAt(h.target)) != linesOf(c.want) || strings.Contains(more, launchs) {
					t.Errorf("a clear after it exited %d, the file reading %q, saying %q", again, readAt(h.target), more)
				}
			})
		})
	}
}

// A SAVE MADE BEFORE A RUN LAUNCHED IS NO CHANGE OF WHAT CAME AFTER IT: with the path a link to a link, one saved over the first and one over
// the second, and another run's hold of that second by then, the launch finds both, and each counts for what it changed itself. A save made
// from what the second held by then counts by that. WHERE THE SECOND WAS SAVED LAST it counts in
// all it has otherwise than the link led to, and the first in the rest. What the first has otherwise there is named, once, and that text kept.
//
// Mutations, each red: say nothing there; have the first count there too; hold the first to the second.
func TestASaveBeforeALaunchCountsForItsOwnChange(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "a = 1\nc = 1\n"
	const launchs = "\n[features]\nlaunched = true\n" // of no form of a run's, and one entry however many launch
	const table = launchs + "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%s23456789abcdef0.c2VhdA\"\n"
	near, far := func(h *placedHome) string { return h.live }, func(h *placedHome) string { return h.root + "/dotfiles/config.toml" }
	target := func(h *placedHome) string { return h.target }
	const stands = `stat() { case "$*" in "-c %Y %Z -- "*) [ -s "$4.times" ] && cat "$4.times";; "-f %m %c -- "*) return 1;; *) command stat "$@";; esac; }; `
	type step struct {
		run     string // "hold one", "launch two", "end one"
		at      func(*placedHome) string
		was, is string // what a save changes in the text it reads there
		bare    bool   // and takes out what a launch wrote there
	}
	hold0, hold1, hold2 := step{run: "hold zero"}, step{run: "hold one"}, step{run: "hold two"}
	launch0, launch1, launch2 := step{run: "launch zero"}, step{run: "launch one"}, step{run: "launch two"}
	adds, sets := step{at: near, was: "c = 1\n", is: "c = 1\nb = 1\n"}, step{at: far, was: "a = 1", is: "a = 7"}
	again := step{at: far} // the same text saved once more
	for name, c := range map[string]struct {
		steps []step
		want  string
		since string // what the second was changed in after the first, which has it otherwise
	}{
		"both before the launch, another run between":             {[]step{hold1, adds, sets, hold2, launch1}, "a = 7\nb = 1\nc = 1\n", "a"},
		"the second saved first":                                  {[]step{hold1, sets, adds, hold2, launch1}, "a = 7\nb = 1\nc = 1\n", ""},
		"that run launched since":                                 {[]step{hold1, adds, sets, hold2, launch1, launch2}, "a = 7\nb = 1\nc = 1\n", "a"},
		"that run launched first":                                 {[]step{hold1, adds, sets, hold2, launch2, launch1}, "a = 7\nb = 1\nc = 1\n", "a"},
		"no other run":                                            {[]step{hold1, adds, sets, launch1}, "a = 7\nb = 1\nc = 1\n", ""},
		"launched before both":                                    {[]step{hold1, launch1, adds, sets, hold2, launch2}, "a = 7\nb = 1\nc = 1\n", ""},
		"launched between them":                                   {[]step{hold1, adds, launch1, sets, hold2, launch2}, "a = 7\nb = 1\nc = 1\n", ""},
		"back to what it was before a third's launch":             {[]step{hold1, {at: target, was: "c = 1", is: "c = 5"}, hold0, launch0, {at: near, was: "c = 5", is: "c = 1", bare: true}, sets, hold2, launch1}, "a = 7\nc = 1\n", "a"},
		"so with that launch's entries still in it":               {[]step{hold1, {at: target, was: "c = 1", is: "c = 5"}, hold0, launch0, {at: near, was: "c = 5", is: "c = 1"}, sets, hold2, launch1}, "a = 7\nc = 1\n", "a"},
		"never launched":                                          {[]step{hold1, adds, sets, hold2}, "a = 7\nb = 1\nc = 1\n", ""},
		"a third's launch in what they read":                      {[]step{hold0, launch0, hold1, adds, sets, hold2, launch1, launch2}, "a = 7\nb = 1\nc = 1\n", "a"},
		"the second takes one out":                                {[]step{hold1, {at: near, was: "a = 1\n", is: "a = 1\nb = 1\n"}, {at: far, was: "c = 1\n"}, hold2, launch1}, "a = 1\nb = 1\n", "c"},
		"the second changed again since":                          {[]step{hold1, adds, sets, hold2, {at: far, was: "c = 1", is: "c = 5"}, launch1}, "a = 7\nb = 1\nc = 5\n", "a"},
		"one read from the second takes out its own":              {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 1\nb = 1\n"}, hold2, {at: near, was: "b = 1\n", is: "d = 1\n"}, launch1}, "a = 1\nc = 1\nd = 1\n", ""},
		"so where it was read before that run's hold":             {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 1\nb = 1\n"}, {at: near, was: "b = 1\n", is: "d = 1\n"}, hold2, launch1}, "a = 1\nc = 1\nd = 1\n", ""},
		"and that run launched first":                             {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 1\nb = 1\n"}, {at: near, was: "b = 1\n", is: "d = 1\n"}, hold2, launch2, launch1}, "a = 1\nc = 1\nd = 1\n", ""},
		"set back there, the second saved again":                  {[]step{hold1, sets, {at: near, was: "a = 7", is: "a = 1"}, again, hold2, launch1}, "a = 7\nc = 1\n", "a"},
		"taken out there, the second saved again":                 {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 1\nb = 1\n"}, {at: near, was: "b = 1\n"}, again, hold2, launch1}, "a = 1\nb = 1\nc = 1\n", "b"},
		"another in its place, the second saved again":            {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 1\nb = 1\n"}, {at: near, was: "b = 1\n", is: "d = 1\n"}, again, hold2, launch1}, "a = 1\nb = 1\nc = 1\nd = 1\n", "b"},
		"with the second's own text, that saved again":            {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 7\nb = 1\n"}, {at: near, was: "b = 1\n"}, again, hold2, launch1}, "a = 7\nb = 1\nc = 1\n", "b"},
		"the same changed at both, more at the second":            {[]step{hold1, {at: near, was: "a = 1", is: "a = 7"}, {at: far, was: "a = 1\nc = 1", is: "a = 7\nc = 5"}, hold2, launch1}, "a = 7\nc = 5\n", "c"},
		"set back there, the second changed again":                {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 7\nb = 1\n"}, {at: near, was: "a = 7", is: "a = 1"}, {at: far, was: "c = 1", is: "c = 5"}, hold2, launch1}, "a = 7\nb = 1\nc = 5\n", "a, c"},
		"taken out there, the second changed again":               {[]step{hold1, {at: far, was: "a = 1\n", is: "a = 7\nb = 1\n"}, {at: near, was: "b = 1\n"}, {at: far, was: "c = 1", is: "c = 5"}, hold2, launch1}, "a = 7\nb = 1\nc = 5\n", "b, c"},
		"the same added at both, more at the second":              {[]step{hold1, adds, {at: far, was: "c = 1\n", is: "c = 1\nb = 1\nd = 1\n"}, hold2, launch1}, "a = 1\nb = 1\nc = 1\nd = 1\n", "d"},
		"one entry changed at both, each its way":                 {[]step{hold1, {at: near, was: "a = 1", is: "a = 5"}, sets, hold2, launch1}, "a = 7\nc = 1\n", "a"},
		"so, and once more at the second since":                   {[]step{hold1, {at: near, was: "a = 1", is: "a = 5"}, sets, hold2, {at: far, was: "a = 7", is: "a = 8"}, launch1}, "a = 8\nc = 1\n", "a"},
		"so, and at the second as at the first since":             {[]step{hold1, {at: near, was: "a = 1", is: "a = 5"}, sets, hold2, {at: far, was: "a = 7", is: "a = 5"}, launch1}, "a = 5\nc = 1\n", ""},
		"the second alone saved":                                  {[]step{hold1, sets, hold2, launch1}, "a = 7\nc = 1\n", ""},
		"set back there, a third's hold after the second changed": {[]step{hold1, sets, hold2, {at: near, was: "a = 7", is: "a = 1"}, {at: far, was: "c = 1", is: "c = 5"}, hold0, launch1}, "a = 7\nc = 5\n", "a, c"},
		// Not d, which the text saved over the link lacks too: it is in the result, so nothing of it is lost.
		"so, a look cut short at a save since":       {[]step{hold1, sets, hold2, {at: near, was: "a = 7", is: "a = 1"}, {at: far, was: "c = 1", is: "c = 5"}, hold0, {at: far, was: "c = 5\n", is: "c = 5\nd = 1\n"}, {run: "cut three"}, launch1}, "a = 7\nc = 5\nd = 1\n", "a, c"},
		"a look cut short at a save set back since":  {[]step{hold1, sets, hold2, {at: far, was: "c = 1", is: "c = 5"}, hold0, {at: far, was: "c = 5", is: "c = 6"}, {run: "cut three"}, {at: far, was: "c = 6", is: "c = 5"}}, "a = 7\nc = 5\n", ""},
		"so where those times did not read at first": {[]step{hold1, sets, hold2, {at: near, was: "a = 7", is: "a = 1"}, {at: far, was: "c = 1", is: "c = 5"}, hold0, {run: "unread one"}, launch1}, "a = 7\nc = 5\n", "a, c"},
		"set back there, a third's launch since":     {[]step{hold1, sets, hold2, {at: near, was: "a = 7", is: "a = 1"}, hold0, launch0, launch1}, "a = 1\nc = 1\n", ""},
		"the second saved as it was":                 {[]step{hold1, again, hold2, launch1}, "a = 1\nc = 1\n", ""},
		"so after one that changed something":        {[]step{hold1, adds, again, hold2, launch1}, "a = 1\nb = 1\nc = 1\n", ""},
	} {
		for _, ends := range [][]string{{"zero", "one", "two"}, {"two", "one", "zero"}} {
			t.Run(name+"/"+ends[0]+" ends first", func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					h := &placedHome{t: t, argv: argv, root: root, own: own, live: root + "/one/config.toml", target: root + "/elsewhere/tool.toml"}
					putAt(t, h.target, own)
					linkTo(t, h.target, far(h))
					program := t.TempDir() + "/helper"
					writeHostProgram(t, program, helper, 0o700)
					runs := map[string]homeSettings{}
					for _, box := range []string{"zero", "one", "two", "three"} {
						s := h.settingsOf(box, root+"/holds/"+box+"/config.toml")
						s.harness, s.helper, s.live = "codex", program, root+"/"+box+"/config.toml"
						linkTo(t, far(h), s.live)
						runs[box] = s
					}
					said, saved := "", ""
					does := func(cmd string) {
						code, words := h.runs(stands + cmd)
						if said += words; code != 0 {
							t.Fatalf("it exited %d saying %q", code, words)
						}
					}
					launches := func(box string) string {
						p := Paths{Home: root + "/" + box, Box: box}
						putAt(t, p.LaunchedSettings(), strings.Replace(readAt(runs[box].held), launchs, "", 1)+fmt.Sprintf(table, box))
						return launchedStands(runs[box], p) + "ownhome"
					}
					for i, one := range c.steps {
						what, box, _ := strings.Cut(one.run, " ")
						s := runs[box]
						switch what {
						case "hold":
							does(holdHomeShell(s.live, s.held, s.box, s.settle()))
						case "launch":
							does(launches(box))
							if info, err := os.Lstat(far(h)); err == nil && info.Mode().IsRegular() {
								putAt(t, far(h)+".times", "9000 9000\n") // our own write moves them
							}
						case "cut": // a look that ends as it notes when: the note before it stands
							when := far(h) + heldShared + heldWhen
							before := readAt(when)
							const ends = `stat() { case "$*" in "-c %%Y %%Z -- %[1]s") exit 1;; "-c %%Y %%Z -- "*) [ -s "$4.times" ] && cat "$4.times";; "-f %%m %%c -- "*) return 1;; *) command stat "$@";; esac; }; `
							code, words := h.runs(fmt.Sprintf(ends, far(h)) + holdHomeShell(s.live, s.held, s.box, s.settle()))
							if _, err := os.Lstat(when + ".new"); code == 0 || err != nil || before == "" || readAt(when) != before {
								t.Errorf("a look cut short exited %d saying %q, its note beside the place: %v; there stands %q, want %q", code, words, err, readAt(when), before)
							}
						case "unread": // a launch that can't read when the second was saved last changes nothing
							when := far(h) + heldShared + heldWhen
							had := []string{readAt(far(h)), readAt(h.live), readAt(h.target), readAt(when)}
							if err := errors.Join(os.Remove(when), os.Mkdir(when, 0o700)); err != nil {
								t.Fatal(err)
							}
							code, words := h.runs(stands + launches(box))
							if err := os.Remove(when); err != nil {
								t.Fatal(err)
							}
							putAt(t, when, had[3])
							if code == 0 || !slices.Equal(had, []string{readAt(far(h)), readAt(h.live), readAt(h.target), readAt(when)}) {
								t.Errorf("a launch exited %d saying %q, want it failed and no file changed", code, words)
							}
						default:
							path := one.at(h)
							read := readAt(path)
							if !strings.Contains(read, one.was) {
								t.Fatalf("%q reads %q, without %q", path, read, one.was)
							}
							text := strings.Replace(read, one.was, one.is, 1)
							if one.bare {
								text, _, _ = strings.Cut(text, launchs)
							}
							h.savedOver(path, text)
							if path == h.live {
								saved, _, _ = strings.Cut(text, launchs)
							}
							putAt(t, path+".times", fmt.Sprintf("%[1]d %[1]d\n", 100*(i+1)))
						}
					}
					for _, box := range append(slices.Clone(ends), "three") {
						if !slices.ContainsFunc(c.steps, func(s step) bool { return s.run == "hold "+box || s.run == "cut "+box }) {
							continue
						}
						does(runs[box].putBack())
					}
					for _, dir := range []string{filepath.Dir(far(h)), filepath.Dir(h.target)} {
						entries, err := os.ReadDir(dir)
						if err != nil {
							t.Fatal(err)
						}
						for _, one := range entries {
							// The settings files, the times this test states of them, and what is kept for the person.
							if name := one.Name(); !slices.Contains([]string{"config.toml", "tool.toml"}, strings.TrimSuffix(name, ".times")) &&
								!strings.HasPrefix(name, "config.toml"+heldAside) && !strings.HasPrefix(name, "tool.toml"+heldAside) {
								t.Errorf("%q stands in %q after the last end", name, dir)
							}
						}
					}
					lines := strings.SplitAfter(readAt(h.target), "\n")
					slices.Sort(lines)
					got, aside := strings.Join(lines, ""), ""
					for text, at := range h.kept() {
						if strings.Contains(said, at) && !strings.Contains(text, "crewlet_rt1") {
							aside += text
						}
					}
					// A run that never launched looks at the nearer path alone as it ends while the other holds the further.
					if name == "never launched" && ends[0] == "zero" && strings.Contains(aside, "b = 1\n") {
						got = strings.Replace(got, "c = 1\n", "b = 1\nc = 1\n", 1)
					}
					if got != c.want {
						t.Errorf("the file reads %q, want %q; said %q", got, c.want, said)
					}
					const otherwise = ", has it as it was before, or has it otherwise: "
					want := map[bool]int{true: 1}[c.since != ""]
					if n := strings.Count(said, otherwise); n != want || want != 0 && !strings.Contains(said, otherwise+c.since+". What ") {
						t.Errorf("it said %d times that the first has it otherwise, want %d, of %q: %q", n, want, c.since, said)
					}
					if _, kept, _ := strings.Cut(said, otherwise); want != 0 {
						_, kept, _ = strings.Cut(kept, " had is ")
						kept, _, _ = strings.Cut(kept, ", ")
						if text, _, _ := strings.Cut(readAt(kept), launchs); linesOf(text) != linesOf(saved) || strings.Contains(readAt(kept), "crewlet_rt1") {
							t.Errorf("%q reads %q, want what was saved, %q, and no address of a run's", kept, readAt(kept), saved)
						}
					}
				})
			})
		}
	}
}
