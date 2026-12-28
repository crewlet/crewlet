package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	}{
		{"the first's, looked at first", false, 0, [2]int{0, 1}, false},
		{"the first's, looked at last", false, 0, [2]int{1, 0}, false},
		{"the last's", true, 1, [2]int{1, 1}, false},
		{"the first's, a link further on", false, 0, [2]int{0, 1}, true},
	} {
		for j, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
			if (i+j)%2 != 0 { // each shell at some of them: a tree and two ends for each program
				continue
			}
			t.Run(c.name+"/"+argv[0], func(t *testing.T) {
				t.Parallel()
				s := newSharedLink(t, argv, c.further)
				s.starts(0)
				s.changes("before the second\n")
				s.starts(1)
				s.changes("beside both\n")
				if c.ended {
					s.must(s.back[0])
					s.changes("after the first\n")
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
// link's file by the last run's end, that end succeeds, what the person changed is at one of the two, and
// neither has a run's entries.
//
// Mutation, red: make the link before what it leads to can take the change.
func TestASharedPathWhoseLinkCannotTakeItStaysAFile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		does func(s *sharedLink)
		link bool // the path is the link again
	}{
		"the link's file deleted": {does: func(s *sharedLink) { s.do(os.Remove(s.end)) }},
		"its directory deleted":   {does: func(s *sharedLink) { s.do(os.RemoveAll(filepath.Dir(s.end))) }},
		"its directory closed":    {does: func(s *sharedLink) { s.do(os.Chmod(filepath.Dir(s.end), 0o500)) }}, //nolint:gosec // the test's own directory
		"the link's file closed":  {does: func(s *sharedLink) { s.do(os.Chmod(s.end, 0o400)) }},
		"the path deleted":        {does: func(s *sharedLink) { s.do(os.Remove(s.path)) }, link: true},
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
					clear := map[bool]string{true: "che=1 chl=1; "}[killed] + s.back[1]
					code, said := s.runs(clear)
					again, heard := s.runs("che=1 chl=1; " + s.back[1])
					_ = os.Chmod(filepath.Dir(s.end), 0o700) //nolint:gosec // the test's own directory
					to, _ := os.Readlink(s.path)
					var left []string
					for _, at := range []string{s.path, s.end, s.root + "/two/.crewlet/held.json"} {
						beside, _ := filepath.Glob(at + ".*")
						left = append(left, beside...)
					}
					t.Logf("exit %d, then %d; the path leads to %q and reads %q, the link's file %q; left %q; said %q, then %q",
						code, again, to, readAt(s.path), readAt(s.end), left, said, heard)
					if code != 0 || again != 0 || (to != "") != c.link {
						t.Errorf("the ends exited %d and %d, the path leading to %q", code, again, to)
					}
				})
			})
		}
	}
}
