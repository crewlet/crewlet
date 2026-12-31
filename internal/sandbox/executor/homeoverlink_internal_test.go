package executor

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// savedOver saves text at path as a program does that writes a new file and moves it there: a link
// at path is a plain file from then on.
func (h *placedHome) savedOver(path, text string) {
	h.t.Helper()
	putAt(h.t, path+".new", text)
	h.do(os.Rename(path+".new", path))
}

// A CHANGE SAVED OVER THE LINK A SETTINGS FILE IS KEPT AS STAYS, in the file the link leads to, the
// path the link again and the run's own entries nowhere: beside one saved at the link's end before it,
// and whether the run ended or was killed.
//
// Mutation, red: read the link's end alone.
func TestAChangeSavedOverALinkStays(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a link", "a link to a link", "a link in a linked directory"} {
		for _, cleared := range []bool{false, true} {
			t.Run(layout+map[bool]string{true: ", killed"}[cleared], func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, launch, back := launchedHome(t, argv, layout)
					h.launches(launch)
					h.savedOver(h.live, h.own+"mine\n"+runsLine)
					h.own += "mine\n"
					code, said := h.runs(map[bool]string{true: "che=1 chl=1; "}[cleared] + back)
					if code != 0 || len(h.kept()) != 0 {
						t.Errorf("the put-back exited %d saying %q, and kept %q, want nothing set aside", code, said, h.kept())
					}
					h.backAsItWas()
				})
			})
		}
	}
}

// linkedRuns is runs of up to three boxes at one settings file, each by the link paths names: one's or
// two's, both leading to end.
type linkedRuns struct {
	*placedHome
	end   string
	paths [3]string
	// closes has each launch close the file to others.
	closes bool
}

func newLinkedRuns(t *testing.T, argv []string, paths [3]string) *linkedRuns {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &linkedRuns{placedHome: &placedHome{t: t, argv: argv, root: root}, end: root + "/elsewhere/tool.json", paths: paths}
	putAt(t, h.end, "own\n")
	for _, path := range []string{"one", "two"} {
		linkTo(t, "../elsewhere/tool.json", root+"/"+path+"/settings.json")
	}
	writeHostProgram(t, root+"/helper", []byte(linesHelper), 0o700)
	return h
}

func (h *linkedRuns) run(i int) homeSettings {
	box := []string{"first", "second", "third"}[i]
	return homeSettings{harness: "muse-code", live: h.root + "/" + h.paths[i] + "/settings.json", held: h.root + "/" + box + "/held.json",
		helper: h.root + "/helper", home: h.root + "/" + h.paths[i], box: box,
		launched: Paths{Home: h.root + "/" + box + "/box", Box: box}.LaunchedSettings(), closes: h.closes}
}

// must runs cmd, which has to succeed, and returns what it said.
func (h *linkedRuns) must(cmd string) string {
	h.t.Helper()
	code, said := h.runs(cmd)
	if code != 0 {
		h.t.Fatalf("it exited %d saying %q", code, said)
	}
	return said
}

// starts has the ith run hold the file and launch.
func (h *linkedRuns) starts(i int) {
	h.t.Helper()
	s := h.run(i)
	h.must(holdHomeShell(s.live, s.held, s.box, s.settle()))
	p := Paths{Home: h.root + "/" + s.box + "/box", Box: s.box}
	putAt(h.t, p.LaunchedSettings(), readAt(s.held)+"run "+s.box+"\n")
	h.must(launchedStands(s, p) + "ownhome")
}

// linesOf is text with its lines in order: what a put-back adds goes where it finds a place.
func linesOf(text string) string {
	all := strings.Split(text, "\n")
	slices.Sort(all)
	return strings.Join(all, "\n")
}

// A LINE TAKEN OUT OF THE FILE STAYS OUT THOUGH A SAVE OVER A LINK HELD IT TOO, once that link was made again by the
// end of its run, others still at the file; what that save alone added stays, and so does the line where nobody took it out.
//
// Mutation, red: record no text of the file's beside the save.
func TestALineTakenOutOfTheFileStaysOutThoughASaveOverALinkHadIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		third, stays bool
	}{
		"taken out": {}, "taken out, a third run started before": {third: true}, "left there": {stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two", "two"})
				two := h.root + "/two/settings.json"
				h.starts(0)
				h.starts(1)
				h.savedOver(h.end, readAt(h.end)+"both\n")
				h.savedOver(two, readAt(two)+"path\n")
				said := h.must(h.run(1).putBack())
				if to, _ := os.Readlink(two); to == "" {
					t.Fatalf("the path is no link after its run's end; said %q", said)
				}
				if c.third {
					h.starts(2)
				}
				want := "own\npath\n"
				if c.stays {
					want = "own\nboth\npath\n"
				} else {
					h.savedOver(h.end, strings.Replace(readAt(h.end), "both\n", "", 1))
				}
				if c.third {
					said += h.must(h.run(2).putBack())
				}
				said += h.must(h.run(0).putBack())
				if to, _ := os.Readlink(two); linesOf(readAt(h.end)) != linesOf(want) || to == "" {
					t.Errorf("the file reads %q, want the lines of %q, the path a link to %q; said %q", readAt(h.end), want, to, said)
				}
			})
		})
	}
}

// WITH OTHER RUNS AT THE FILE A CHANGE SAVED OVER A LINK TO IT STAYS TOO, whichever of them ends first,
// beside one saved over another link to that file, one saved where they lead, and a run that starts in
// between: every path is its link again, the file has it all, and no run's entries or records are left.
//
// Mutations, each red: leave the link to the last run at the file, whatever path that came by; make it
// again while another run is at the same path; hold the text to what a launch by another path wrote.
func TestAChangeSavedOverALinkStaysBesideOtherRuns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		paths [3]string // each run's own way to the file, the third, where there is one, starting once one ended
		ends  [2]int    // of the first two
	}{
		"two links, the first ends first":  {[3]string{"one", "two", "one"}, [2]int{0, 1}},
		"two links, the second ends first": {[3]string{"one", "two", "two"}, [2]int{1, 0}},
		"one link, the first ends first":   {[3]string{"one", "one"}, [2]int{0, 1}},
		"one link, the second ends first":  {[3]string{"one", "one"}, [2]int{1, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, c.paths)
				root, end := h.root, h.end
				want := "own\n"
				adds := func(at, line string, save func(string, string)) {
					t.Helper()
					save(at, readAt(at)+line+"\n")
					want += line + "\n"
				}
				h.starts(0)
				h.starts(1)
				adds(h.run(0).live, "by the first's", h.savedOver)
				if c.paths[1] != c.paths[0] {
					adds(h.run(1).live, "by the second's", h.savedOver)
				}
				adds(end, "where they lead", func(at, text string) { putAt(t, at, text) })
				h.must(h.run(c.ends[0]).putBack())
				if c.paths[2] != "" {
					h.starts(2)
				}
				h.must(h.run(c.ends[1]).putBack())
				if c.paths[2] != "" {
					h.must(h.run(2).putBack())
				}
				lines := func(text string) string {
					all := strings.Split(text, "\n")
					slices.Sort(all)
					return strings.Join(all, "\n")
				}
				if got := readAt(end); lines(got) != lines(want) {
					t.Errorf("the file reads %q, want the lines of %q", got, want)
				}
				for _, at := range []string{root + "/one/settings.json", root + "/two/settings.json", end} {
					if to, _ := os.Readlink(at); at != end && to != "../elsewhere/tool.json" {
						t.Errorf("%s leads to %q and reads %q, want it the link again", at, to, readAt(at))
					}
					if beside, _ := filepath.Glob(at + ".*"); len(beside) != 0 {
						t.Errorf("still there after every end: %q", beside)
					}
				}
			})
		})
	}
}

// WHAT WAS SAVED OVER A LINK IS HELD TO THE LAST LAUNCH THAT COULD BE READ THERE, not to one by another path since: what
// the person changed in the file itself in between stays as they made it, whichever of the two runs ends first, and
// where later launches have pushed that one's record out from beside the file.
//
// Mutations, each red: hold it to the last launch, whatever path was a link then; ask only the file's own records.
func TestAFileSavedOverALinkIsHeldToTheLastLaunchReadThere(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string][2]int{"the first ends first": {0, 1}, "the second ends first": {1, 0}, "its record pushed out": {0, 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two"})
				h.starts(0)
				at := h.run(0).live
				h.savedOver(at, readAt(at)+"over the link\n")
				putAt(t, h.end, strings.Replace(readAt(h.end), "own\n", "in its place\n", 1))
				h.starts(1)
				if name == "its record pushed out" {
					h.do(os.RemoveAll(h.end + heldShared + heldWrites + "/1"))
				}
				said := h.must(h.run(ends[0]).putBack()) + h.must(h.run(ends[1]).putBack())
				got := strings.Split(strings.TrimSpace(readAt(h.end)), "\n")
				slices.Sort(got)
				if want := []string{"in its place", "over the link"}; !slices.Equal(got, want) {
					t.Errorf("the file has the lines %q, want %q; said %q", got, want, said)
				}
			})
		})
	}
}

// movedOver is what the moved file holds, by what was made of it beside the move: the launch's text as
// it stood, without the run's line, and with a line of the person's.
var movedOver = map[string]func(own, stood string) (now, after string){
	"as it stood":           func(own, stood string) (string, string) { return stood, own },
	"without the run's":     func(own, _ string) (string, string) { return own, own },
	"with a line of theirs": func(own, stood string) (string, string) { return stood + "mine\n", own + "mine\n" },
}

// A FILE MOVED OVER THE LINK THAT LED TO IT IS THERE AFTER THE RUN, a plain file at the path with the
// person's text and nothing of the run's, and no file is made where the link led.
//
// Mutations, each red: take the link's end being gone for the settings' deletion; make the link again.
func TestAFileMovedOverItsLinkStaysThere(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a link", "a link to a link", "a link in a linked directory"} {
		for name, moved := range movedOver {
			for _, cleared := range []bool{false, true} {
				t.Run(layout+", "+name+map[bool]string{true: ", killed"}[cleared], func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						h, launch, back := launchedHome(t, argv, layout)
						h.launches(launch)
						now, after := moved(h.own, readAt(h.target))
						putAt(t, h.target, now)
						h.do(os.Rename(h.target, h.live))
						code, said := h.runs(map[bool]string{true: "che=1 chl=1; "}[cleared] + back)
						if code != 0 {
							t.Errorf("the put-back exited %d saying %q", code, said)
						}
						movedStays(t, h.live, h.target, after, said)
					})
				})
			}
		}
	}
}

// movedStays fails the test unless path is a plain file reading text, nothing is at end, and nothing
// beside either.
func movedStays(t *testing.T, path, end, text, said string) {
	t.Helper()
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || readAt(path) != text {
		to, _ := os.Readlink(path)
		t.Errorf("the path leads to %q and reads %q (%v), want a plain file reading %q; said %q", to, readAt(path), err, text, said)
	}
	if _, err := os.Lstat(end); err == nil {
		t.Errorf("a file reading %q stands where the link led, want none; said %q", readAt(end), said)
	}
	for _, at := range []string{path, end} {
		if beside, _ := filepath.Glob(at + ".*"); len(beside) != 0 {
			t.Errorf("still there: %q; said %q", beside, said)
		}
	}
}

// WITH A SECOND RUN AT THE FILE TOO THE MOVED ONE STAYS, whichever ends first, and whether that one
// came by the same link or by another, which leads nowhere then.
//
// Mutation, red: take the file for deleted while another run's path to it stands as one.
func TestAFileMovedOverItsLinkStaysBesideASecondRun(t *testing.T) {
	t.Parallel()
	for _, second := range []string{"one", "two"} {
		for first := range 2 {
			for name, moved := range movedOver {
				t.Run(fmt.Sprintf("by %s, run %d ends first, %s", second, first+1, name), func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						h := newLinkedRuns(t, argv, [3]string{"one", second})
						h.starts(0)
						h.starts(1)
						now, after := moved("own\n", readAt(h.end))
						putAt(t, h.end, now)
						h.do(os.Rename(h.end, h.run(0).live))
						said := h.must(h.run(first).putBack())
						said += h.must(h.run(1 - first).putBack())
						movedStays(t, h.run(0).live, h.end, after, said)
						if to, _ := os.Readlink(h.root + "/two/settings.json"); to != "../elsewhere/tool.json" {
							t.Errorf("the other link leads to %q, want it as it was", to)
						}
					})
				})
			}
		}
	}
}

// WHEREVER THE END IS KILLED THE PERSON'S TEXT IS AT ONE OF THE TWO PLACES, or, the end having begun to
// write the file, in the copy it writes; and once the home was
// looked at again it is the plain file at the path.
//
// Mutations, each red: drop the shared copy before the run's own has it; name the run's place before
// that copy stands.
func TestAFileMovedOverItsLinkIsThereWhereverTheEndIsKilled(t *testing.T) {
	t.Parallel()
	for i, name := range slices.Sorted(maps.Keys(movedOver)) {
		for j, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
			if i != j%len(movedOver) && i != 1 { // each shell at some
				continue
			}
			t.Run(name+"/"+argv[0], func(t *testing.T) {
				t.Parallel()
				h, launch, back := launchedHome(t, argv, "a link")
				h.launches(launch)
				now, after := movedOver[name](h.own, readAt(h.target))
				putAt(t, h.target, now)
				h.do(os.Rename(h.target, h.live))
				for _, step := range h.steps(back) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					stands := readAt(h.live) + readAt(h.target)
					if _, err := os.Stat(h.held + heldBegun); err == nil {
						stands += readAt(h.held)
					}
					for _, line := range strings.Split(strings.TrimSpace(after), "\n") {
						if !strings.Contains(stands, line+"\n") {
							t.Errorf("killed as it started %s: %q is at neither place: %q, %q", step.program, line, readAt(h.live), readAt(h.target))
						}
					}
					for _, at := range []string{h.live, h.target} {
						h.do(os.RemoveAll(at + heldShared + ".lock"))
					}
					code, said := h.runs("che=1 chl=1; " + back)
					if code != 0 {
						t.Errorf("killed as it started %s: the next clear exited %d", step.program, code)
					}
					if left, _ := filepath.Glob(h.held + "*"); len(left) != 0 {
						t.Errorf("killed as it started %s: records left: %q", step.program, left)
					}
					movedStays(t, h.live, h.target, after, "killed as it started "+step.program+": "+step.said+said)
				}
			})
		}
	}
}

// WHATEVER A LAUNCH OR AN END KILLED AT ANY STEP LEFT, AND WHATEVER WAS DONE TO THE FILE SINCE, EVERY CLEAR AFTER IT
// SUCCEEDS: the next one finishes it, nothing of the hold's left and the home's path reading what the
// person has there, and two more find nothing to do.
//
// Mutation, red: take a moved file up from a copy that was dropped already.
func TestEveryClearAfterAKillSucceeds(t *testing.T) {
	t.Parallel()
	const mine = "mine\n"
	for name, c := range map[string]struct {
		does    func(h *placedHome)
		want    string // by the end, beside the person's own line
		deleted bool   // the file may be gone by the end
	}{
		"nothing done":                 {does: func(*placedHome) {}},
		"moved over the link":          {does: func(h *placedHome) { h.do(os.Rename(h.target, h.live)) }},
		"saved over the link":          {does: func(h *placedHome) { h.savedOver(h.live, mine+readAt(h.target)) }, want: mine},
		"the link's file deleted":      {does: func(h *placedHome) { h.do(os.Remove(h.target)) }, deleted: true},
		"the link deleted":             {does: func(h *placedHome) { h.do(os.Remove(h.live)) }},
		"both deleted":                 {does: func(h *placedHome) { h.do(os.Remove(h.live)); h.do(os.Remove(h.target)) }, deleted: true},
		"the file's directory deleted": {does: func(h *placedHome) { h.do(os.RemoveAll(filepath.Dir(h.target))) }, deleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, "a link")
				launching := h.steps(launch)
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(launching[0].tree, h.root))
				h.launches(launch)
				for _, step := range append(h.steps(back), launching[1:]...) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					_, held := os.Lstat(h.held + heldTarget)
					stood := readAt(h.target)
					if stood == "" {
						continue // killed as it wrote the file: no moment for a person to do it
					}
					c.does(h)
					when, said := fmt.Sprintf("killed as program %d started, %s", step.n, step.program), ""
					for n := range 3 {
						for _, at := range []string{h.live, h.target} {
							h.do(os.RemoveAll(at + heldShared + ".lock"))
						}
						code, heard := h.runs("che=1 chl=1; " + back)
						if said += heard; code != 0 {
							t.Errorf("%s: clear %d exited %d saying %q", when, n+1, code, heard)
						}
						for _, at := range []string{h.live + ".crewlet-*", h.target + ".crewlet-*", h.held + "*"} {
							if left, _ := filepath.Glob(at); len(left) != 0 {
								t.Errorf("%s: clear %d left %q", when, n+1, left)
							}
						}
					}
					got := strings.SplitAfter(readAt(h.live), "\n")
					slices.Sort(got)
					switch _, err := os.Stat(h.live); {
					case c.deleted && err != nil, held != nil && name == "the link deleted": // once the file is given back, a link deleted stays so
					case strings.Join(got, "") != c.want+h.own:
						t.Errorf("%s: the path reads %q, want the lines %q; said %q", when, readAt(h.live), c.want+h.own, said)
					}
				}
			})
		})
	}
}

// A LINK SOMEBODY DELETED IS THERE AGAIN AFTER THE RUN, WHICH SAYS SO, and says nothing of one that stood.
//
// Mutations, each red: say nothing; say it of every link.
func TestADeletedLinkIsMadeAgainAndSaid(t *testing.T) {
	t.Parallel()
	for _, does := range []string{"nothing", "deleted", "saved over"} {
		for _, killed := range []string{"", "che=1 chl=1; "} {
			deleted := does == "deleted"
			t.Run(fmt.Sprintf("%s, killed %t", does, killed != ""), func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, launch, back := launchedHome(t, argv, "a link")
					h.launches(launch)
					switch does {
					case "deleted":
						h.do(os.Remove(h.live))
					case "saved over":
						h.savedOver(h.live, h.own+runsLine)
					}
					code, said := h.runs(killed + back)
					if code != 0 || strings.Contains(said, h.live+" was deleted during the run, and is the link to ") != deleted {
						t.Errorf("the put-back exited %d saying %q, want the link's deletion in it: %t", code, said, deleted)
					}
					h.backAsItWas()
				})
			})
		}
	}
}

// A FILE SET ASIDE HOLDS NOTHING OF THE RUN'S, OR THE PUT-BACK SAYS IT MAY: one saved over the link,
// the directory of the linked file gone meanwhile.
//
// Mutations, each red: set it aside as it stands; say nothing where the box has no helper.
func TestAFileSetAsideHoldsNothingOfTheRuns(t *testing.T) {
	t.Parallel()
	for _, helper := range []bool{true, false} {
		t.Run(fmt.Sprintf("with the helper %t", helper), func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, "a link")
				h.launches(launch)
				h.savedOver(h.live, "own\nmine\n"+runsLine)
				h.do(os.RemoveAll(filepath.Dir(h.target)))
				if !helper {
					h.do(os.Remove(h.root + "/helper"))
				}
				_, said := h.runs(back)
				aside, err := filepath.Glob(h.live + heldAside + "*")
				if h.do(err); len(aside) != 1 {
					t.Fatalf("set aside are %q, want the one file; said %q", aside, said)
				}
				got := readAt(aside[0])
				if !strings.Contains(got, "mine\n") || strings.Contains(got, runsLine) == helper {
					t.Errorf("the file set aside reads %q, want the person's in it and the run's only without a helper", got)
				}
				if strings.Contains(said, aside[0]+" may still hold what a run's launch wrote") == helper {
					t.Errorf("it said %q, want it to name what may still be the run's only without a helper", said)
				}
			})
		})
	}
}

// WHEREVER IT IS SET ASIDE SHORT, by a kill or a disk that fills up, a whole file holds what somebody
// wrote, and once the home was looked at again what is set aside holds that and nothing of the run's,
// or is said to.
//
// Mutations, each red: write the file set aside where it stands; forget it was moved before that.
func TestAFileSetAsideIsWholeWhereverThatIsCutShort(t *testing.T) {
	t.Parallel()
	starts := func(t *testing.T, argv []string) (h *placedHome, back string) {
		h, launch, back := launchedHome(t, argv, "a link")
		h.launches(launch)
		h.savedOver(h.live, "own\nmine\n"+runsLine)
		h.do(os.RemoveAll(filepath.Dir(h.target)))
		return h, back
	}
	stands := func(h *placedHome, when, said string) {
		h.t.Helper()
		found := false
		for text := range h.kept() {
			found = found || strings.Contains(text, "own\nmine\n")
		}
		if !found && !strings.Contains(readAt(h.live), "own\nmine\n") {
			h.t.Errorf("%s: no file holds what was written: the path reads %q, set aside is %q; said %q", when, readAt(h.live), h.kept(), said)
		}
	}
	over := func(h *placedHome, back, when, said string) {
		h.t.Helper()
		h.do(os.RemoveAll(h.live + heldShared + ".lock"))
		_, last := h.runs("che=1 chl=1; " + back)
		stands(h, when+", looked at again", said+last)
		for text, at := range h.kept() {
			if strings.Contains(text, runsLine) && !strings.Contains(said+last, at+" may still hold what a run's launch wrote") {
				h.t.Errorf("%s: %s reads %q; said %q", when, at, text, said+last)
			}
		}
	}
	for _, argv := range [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}} {
		t.Run("killed/"+argv[0], func(t *testing.T) {
			t.Parallel()
			h, back := starts(t, argv)
			for _, step := range h.steps(back) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				stands(h, "killed as it started "+step.program, step.said)
				over(h, back, "killed as it started "+step.program, step.said)
			}
		})
		t.Run("full/"+argv[0], func(t *testing.T) {
			t.Parallel()
			for n, writes := 1, 1; n <= writes; n++ {
				h, back := starts(t, argv)
				_, said, started := h.onceFull(back, n)
				writes = started
				stands(h, fmt.Sprintf("full from write %d on", n), said)
				over(h, back, fmt.Sprintf("full from write %d on", n), said)
			}
		})
	}
}

// WHAT WAS SAVED OVER ONE LINK OUTLASTS THE FILE'S MOVE OVER ANOTHER, the run that came by the first
// over by then: the file that stays at the second holds it.
//
// Mutation, red: begin the hold there without what was saved over the first.
func TestAChangeSavedOverOneLinkOutlastsTheFilesMoveOverAnother(t *testing.T) {
	t.Parallel()
	for name, moved := range movedOver {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two"})
				h.starts(0)
				h.starts(1)
				h.savedOver(h.run(1).live, readAt(h.run(1).live)+"by two\n")
				said := h.must(h.run(1).putBack())
				now, after := moved("own\n", readAt(h.end))
				putAt(t, h.end, now)
				h.do(os.Rename(h.end, h.run(0).live))
				said += h.must(h.run(0).putBack())
				lines := strings.SplitAfter(after+"by two\n", "\n")
				got := strings.SplitAfter(readAt(h.run(0).live), "\n")
				if slices.Sort(lines); !slices.Equal(slices.Sorted(slices.Values(got)), lines) {
					t.Errorf("the path reads %q, want the lines of %q; said %q", readAt(h.run(0).live), lines, said)
				}
				if beside, _ := filepath.Glob(h.run(0).live + ".*"); len(beside) != 0 {
					t.Errorf("still there: %q", beside)
				}
			})
		})
	}
}

// A FURTHER LINK ON THE WAY THAT A SAVE MADE A FILE IS THE LINK AGAIN as the path itself would be: what was changed
// there is in the file, nothing of the run's is anywhere, and the home's own path stays as it is. Killed at any step
// of the end, the next look has the same. One saved once the run is over stays a file, through the next run too.
//
// Mutations, each red: go by the home's own path alone; have the later links forgotten as one is made again.
func TestALinkOnTheWayIsTheLinkAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		over func(h *placedHome, between string)
		want string
	}{
		"saved there":                   {func(h *placedHome, at string) { h.savedOver(at, "own\nmine\n"+runsLine) }, "own\nmine\n"},
		"saved there without the run's": {func(h *placedHome, at string) { h.savedOver(at, "own\nmine\n") }, "own\nmine\n"},
		"the file moved there":          {func(h *placedHome, at string) { h.do(os.Rename(h.target, at)) }, "own\n"},
		"saved at both links": {func(h *placedHome, at string) {
			h.savedOver(at, "own\nmine\n"+runsLine)
			h.savedOver(h.live, "own\npath\n"+runsLine)
		}, "own\nmine\npath\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, "a link to a link")
				h.launches(launch)
				first, err := os.Readlink(h.live)
				h.do(err)
				between := first
				if !filepath.IsAbs(between) {
					between = filepath.Join(filepath.Dir(h.live), between)
				}
				second, err := os.Readlink(between)
				h.do(err)
				c.over(h, between)
				same := func(when, said string) {
					t.Helper()
					one, _ := os.Readlink(h.live)
					two, _ := os.Readlink(between)
					if one != first || two != second || linesOf(readAt(h.target)) != linesOf(c.want) {
						t.Errorf("%s: the links read %q and %q, want %q and %q, the file %q, want the lines of %q; said %q", when, one, two, first, second, readAt(h.target), c.want, said)
					}
					for _, at := range []string{h.live, between, h.target} {
						if beside, _ := filepath.Glob(at + ".crewlet*"); len(beside) != 0 && when == "at the end" {
							t.Errorf("%s: still there: %q; said %q", when, beside, said)
						}
					}
				}
				if argv[0] == "dash" {
					root, seen := h.root, map[string]bool{}
					for _, step := range h.steps(back) {
						h.do(os.RemoveAll(root))
						h.do(os.Rename(step.tree, root))
						if left := h.asLeft(); seen[left] {
							continue
						} else {
							seen[left] = true
						}
						for _, at := range []string{h.live, between, h.target} {
							h.do(os.RemoveAll(at + heldShared + ".lock"))
						}
						code, said := h.runs("che=1 chl=1; " + back)
						if same("killed as it started "+step.program, said); code != 0 {
							t.Errorf("killed as it started %s, the next look exited %d saying %q", step.program, code, said)
						}
					}
					return
				}
				code, said := h.runs(back)
				if same("at the end", said); code != 0 {
					t.Errorf("it exited %d saying %q", code, said)
				}
				h.savedOver(between, "own\nlater\n")
				if code, said = h.runs(back); code != 0 || readAt(between) != "own\nlater\n" {
					t.Errorf("saved once the run was over it reads %q, exit %d; said %q", readAt(between), code, said)
				}
				s, p := h.settingsOf("box", h.held), Paths{Home: h.root + "/box", Box: "box"}
				code, said = h.runs(holdHomeShell(h.live, h.held, "box", s.settle()))
				putAt(t, p.LaunchedSettings(), "own\nlater\n"+runsLine)
				started, heard := h.runs(launch)
				held := readAt(between)
				ended, last := h.runs(back)
				one, _ := os.Readlink(h.live)
				if code != 0 || started != 0 || ended != 0 || !strings.Contains(held, runsLine) || one != first || linesOf(readAt(between)) != linesOf("own\nlater\n") {
					t.Errorf("a run at that file exited %d, %d and %d, the file reading %q while it went and %q since, the path %q; said %q", code, started, ended, held, readAt(between), one, said+heard+last)
				}
				if _, err = os.Readlink(between); err == nil {
					t.Errorf("the file made between two runs is a link; said %q", said+heard+last)
				}
			})
		})
	}
}

// startsWith is [linkedRuns.starts] for a launch that writes a line more, one only its record tells for the run's.
func (h *linkedRuns) startsWith(i int, line string) {
	h.t.Helper()
	s := h.run(i)
	h.must(holdHomeShell(s.live, s.held, s.box, s.settle()))
	p := Paths{Home: h.root + "/" + s.box + "/box", Box: s.box}
	putAt(h.t, p.LaunchedSettings(), readAt(s.held)+"run "+s.box+"\n"+line)
	h.must(launchedStands(s, p) + "ownhome")
}

// beside is every file at the two links and where they lead, by its path, and every record left there.
func (h *linkedRuns) beside() (files map[string]string, records []string) {
	h.t.Helper()
	files = map[string]string{}
	for _, dir := range []string{"elsewhere", "one", "two"} {
		entries, err := os.ReadDir(h.root + "/" + dir)
		h.do(err)
		for _, e := range entries {
			at := h.root + "/" + dir + "/" + e.Name()
			if strings.Contains(at, heldShared) {
				records = append(records, at)
			} else if e.Type().IsRegular() {
				files[at] = readAt(at)
			}
		}
	}
	return files, records
}

// AN END KILLED ANYWHERE LEAVES NOTHING OF A RUN'S once the next look is over, though another home's run came to
// the file between the two: neither in the file, nor at a path, and what was saved over the first's link, before
// that kill or after it, is in one of them or in a file that is named.
//
// Mutations, each red: hold what was saved there to nothing once the file's records are gone; take what is saved at
// the path past that end as it stands.
func TestAKilledEndLeavesNothingOfItsRunThoughAnotherCame(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the kill", "as the other runs", "before the kill, that run forgotten"} {
		for _, late := range []bool{false, true} {
			forgotten := strings.HasSuffix(when, "forgotten") // the other's end drops its entry, as long dead
			if forgotten && !late {
				continue
			}
			t.Run(fmt.Sprintf("saved %s/cleared after the other's end %t", when, late), func(t *testing.T) {
				t.Parallel()
				h := newLinkedRuns(t, []string{"dash"}, [3]string{"one", "two"})
				at := h.run(0).live
				h.startsWith(0, "seat first\n")
				if when != "as the other runs" {
					h.savedOver(at, readAt(at)+"mine\n")
				}
				entry := h.end + heldShared + ".d/" + strings.TrimSpace(readAt(h.run(0).held+heldToken))
				seen := map[string]bool{}
				for _, step := range h.steps(h.run(0).putBack()) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					h.unlocked()
					now := treeText(t, h.root)
					if seen[now] {
						continue // the program before changed nothing
					}
					seen[now] = true
					_, err := os.Stat(h.run(0).held + heldPlace)
					h.starts(1)
					if when == "as the other runs" {
						if err != nil {
							continue // that end was over
						}
						h.savedOver(at, readAt(at)+"mine\n")
					}
					if _, err = os.Stat(entry); forgotten && err == nil {
						long := time.Now().Add(-time.Hour)
						h.do(os.Chtimes(entry, long, long))
					}
					var said string
					clear := "che=1 chl=1; " + h.run(0).putBack()
					if late {
						said = h.must(h.run(1).putBack()) + h.must(clear)
					} else {
						said = h.must(clear) + h.must(h.run(1).putBack())
					}
					files, records := h.beside()
					found := false
					for file, text := range files {
						found = found || strings.Contains(text, "mine\n") && (!strings.Contains(file, heldAside) || strings.Contains(said, file))
						if (strings.Contains(text, "run ") || strings.Contains(text, "seat ")) && !strings.Contains(said, file+" may still hold") {
							t.Errorf("killed as it started %s (%d): %s reads %q; said %q", step.program, step.n, file, text, said)
						}
					}
					if !found || len(records) != 0 || !strings.Contains(files[h.end], "own\n") {
						t.Errorf("killed as it started %s (%d): the files are %q, left are %q; said %q", step.program, step.n, files, records, said)
					}
				}
				if len(seen) < 10 {
					t.Errorf("only %d places differed", len(seen))
				}
			})
		}
	}
}

// A CHANGE TAKEN BACK OVER THE LINK STAYS SO wherever an end was killed that had taken it up, though another home's
// run launched since from a copy that holds it: it is live nowhere, whichever of the two is cleared first, and what
// was saved is where it was, or set aside and named.
//
// Mutations, each red: forget at a launch what was taken up; look past a file saved over the link once the end is all but over.
func TestAChangeTakenBackOverTheLinkStaysSoThoughAnotherLaunched(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} { // another run by the same link had ended, and taken it up
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("another ended before %t/cleared after the last end %t", before, late), func(t *testing.T) {
				t.Parallel()
				h := newLinkedRuns(t, []string{"dash"}, [3]string{"one", "one", "two"})
				at := h.run(0).live
				h.starts(0)
				if before {
					h.starts(1)
				}
				h.savedOver(at, readAt(at)+"mine\n")
				if before {
					h.must(h.run(1).putBack())
				}
				places := 0
				for _, step := range h.steps(h.run(0).putBack()) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					h.unlocked()
					if _, err := os.Stat(h.run(0).held + heldPlace); err != nil {
						continue // that end was over
					}
					was := readAt(at)
					if !strings.Contains(was, "own\n") {
						continue // the file was half written
					}
					places++
					h.savedOver(at, strings.ReplaceAll(was, "mine\n", ""))
					h.starts(2)
					var said string
					clear := "che=1 chl=1; " + h.run(0).putBack()
					if late {
						said = h.must(h.run(2).putBack()) + h.must(clear)
					} else {
						said = h.must(clear) + h.must(h.run(2).putBack())
					}
					files, records := h.beside()
					aside := false
					for file := range files {
						aside = aside || strings.Contains(file, heldAside) && strings.Contains(said, file)
					}
					if strings.Contains(files[h.end], "mine\n") && !aside || len(records) != 0 || !strings.Contains(files[h.end], "own\n") {
						t.Errorf("killed as it started %s (%d): the files are %q, left are %q; said %q", step.program, step.n, files, records, said)
					}
				}
				if places < 10 {
					t.Errorf("only %d places looked at", places)
				}
			})
		}
	}
}

// WHAT A KILLED END HAD TAKEN UP IS LOOKED AT ONCE MORE where another run's end has taken up something else since, also
// if it reads as at that first look again. What it lacks of the text saved there last is taken out, or it is back and the
// save stands beside, named: where that is a beginning of the last one, nobody can tell it from a write cut short.
//
// Mutation, red: pass over a file that reads as this run's own last look, whatever was taken up since.
func TestAChangeTakenBackPastTwoEndsStaysSo(t *testing.T) {
	t.Parallel()
	h := newLinkedRuns(t, []string{"dash"}, [3]string{"one", "one"})
	at := h.run(0).live
	h.starts(0)
	h.starts(1)
	h.savedOver(at, readAt(at)+"mine\n")
	places := 0
	for _, step := range h.steps(h.run(0).putBack()) {
		h.do(os.RemoveAll(h.root))
		h.do(os.Rename(step.tree, h.root))
		h.unlocked()
		info, err := os.Lstat(at)
		h.do(err)
		if !info.Mode().IsRegular() || readAt(h.run(0).held+heldSeen) == "" {
			continue
		}
		was := readAt(at)
		h.savedOver(at, was+"more\n")
		said := h.must(h.run(1).putBack())
		if info, err = os.Lstat(at); err != nil || !info.Mode().IsRegular() {
			continue // the killed run had let go of it, so the other's end made it the link
		}
		places++
		h.savedOver(at, was)
		said += h.must("che=1 chl=1; " + h.run(0).putBack())
		files, records := h.beside()
		kept := ""
		for name, text := range files {
			if strings.Contains(name, heldAside) && strings.Contains(said, name) {
				kept = text
			}
		}
		stays := files[h.end] == "own\nmine\n" && len(files) == 1
		back := files[h.end] == "own\nmine\nmore\n" && len(files) == 2 && kept == "own\nmine\n"
		if !stays && !back || len(records) != 0 {
			t.Errorf("killed as it started %s (%d): the files are %q, left are %q; said %q", step.program, step.n, files, records, said)
		}
	}
	if places == 0 {
		t.Error("no place looked at")
	}
}

// A SECOND SAVE OVER A LINK COUNTS, at whatever program of an end it comes, whether it adds a line to what the first one
// saved, takes that out again or changes it, and whoever else is at the file. Taking it out, it reads as the launch wrote
// the file, and as the link's end still does while another run is there. What isn't taken up is kept beside, and named. Where the path is the
// link again by then, what is read there holds nothing of the first one yet, so the second takes none of it out; and one
// saved once the end is done with the path stays there.
//
// Mutation, red: pass over a save that reads as the file the link leads to, whatever was taken up there before.
func TestASecondSaveWithinAnEndCounts(t *testing.T) {
	t.Parallel()
	saves := map[string]struct{ made, want string }{
		"adds":    {"{ grep -v '^run' AT; echo late; ! grep '^run' AT; }", "own\nmine\nlate\n"},
		"takes":   {"grep -v '^mine$' AT", "own\n"},
		"changes": {"sed 's/^mine$/other/' AT", "own\nother\n"},
	}
	i := 0
	for _, second := range slices.Sorted(maps.Keys(saves)) {
		for _, beside := range []string{"", "one", "two"} {
			argvs := [][]string{{"dash"}}
			if second == "takes" && beside == "two" {
				argvs = append(argvs, []string{"bash"}, []string{"busybox", "sh"}, []string{"mksh"})
			}
			for _, argv := range argvs {
				i++
				t.Run(fmt.Sprintf("it %s, a run beside by %q, %s", second, beside, argv[0]), func(t *testing.T) {
					t.Parallel()
					h, c := newLinkedRuns(t, argv, [3]string{"one", beside}), saves[second]
					at := h.run(0).live
					if beside != "" {
						h.starts(1)
					}
					h.starts(0)
					h.savedOver(at, strings.Replace(readAt(at), "own\n", "own\nmine\n", 1))
					back := h.run(0).putBack()
					anew := h.startsAnew()
					read, saved := t.TempDir()+"/read", t.TempDir()+"/saved" // nobody saves while there is no file to read
					save := strings.NewReplacer("AT", shellword.Quote(at), "READ", shellword.Quote(read), "SAVED", shellword.Quote(saved)).Replace(
						"[ ! -f AT ] || { cat AT > READ; " + c.made + " > SAVED; cp SAVED AT.new && mv -f AT.new AT; }")
					ends := savesAt(h.programs(back), []string{at, h.end}, i, func(n int) savedEnd {
						anew()
						h.do(errors.Join(os.RemoveAll(read), os.RemoveAll(saved)))
						entries, err := filepath.Glob(h.end + heldShared + ".d/*")
						h.do(err)
						for _, entry := range entries {
							h.do(os.Chtimes(entry, time.Now(), time.Now()))
						}
						codes, heard, _ := whileAt(t, argv, n, back, save, false)
						said := heard[0]
						if beside != "" {
							said += h.must(h.run(1).putBack())
						}
						said += h.must("che=1 chl=1; " + h.run(0).putBack())
						files, _ := h.beside()
						want, got, aside := c.want, readAt(at), false
						if _, err := os.Stat(read); err != nil || second != "adds" && !strings.Contains(readAt(read), "mine\n") {
							want = "own\nmine\n"
						}
						if to, _ := os.Readlink(at); to == "" && strings.Contains(files[h.end], "mine\n") {
							want = readAt(saved)
						}
						for name := range files {
							aside = aside || strings.Contains(name, heldAside) && strings.Contains(said, name)
						}
						if codes[1] != 0 || codes[0] != 0 && !strings.Contains(heard[0], "was not made the link") || got != want && !aside || !strings.Contains(got, "own\n") {
							t.Errorf("saved as program %d started, exits %v: the path reads %q, want %q, the files are %q; said %q", n, codes, got, want, files, said)
						}
						return savedEnd{reads: got, aside: aside}
					})
					taken := 0
					for _, end := range ends {
						if end.reads == c.want {
							taken++
						}
					}
					if t.Logf("of %d saves %d are taken up", len(ends), taken); taken < len(ends)/2 {
						t.Errorf("of %d saves only %d are taken up", len(ends), taken)
					}
				})
			}
		}
	}
}

// ONE THAT AN END MOVED ASIDE AS IT WAS KILLED, saved since its last look, is named by the next clear, though it reads as
// the launch wrote the file: what was taken up there before it says that it is somebody's.
//
// Mutation, red: remove what was moved aside where it reads as the launch wrote it, whatever was taken up.
func TestASecondSaveMovedAsideByAKilledEndIsNamed(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newLinkedRuns(t, argv, [3]string{"one", "two"})
		s := h.run(0)
		h.starts(1)
		h.starts(0)
		wrote, met := readAt(s.live), 0
		h.savedOver(s.live, strings.Replace(wrote, "own\n", "own\nmine\n", 1))
		for _, step := range h.steps(s.putBack()) {
			h.do(os.RemoveAll(h.root))
			h.do(os.Rename(step.tree, h.root))
			h.unlocked()
			_, aside, _ := strings.Cut(strings.TrimSpace(readAt(s.held+heldMoved)), "\n")
			if aside == "" || readAt(aside) == "" || readAt(s.held+heldSeen) == "" {
				continue
			}
			met++
			putAt(t, aside, wrote)
			said := h.must(h.run(1).putBack()) + h.must("che=1 chl=1; "+s.putBack())
			if readAt(aside) != "own\n" || !strings.Contains(said, aside) {
				t.Errorf("killed as program %d started, %s: moved aside is %q, the path reads %q; said %q", step.n, step.program, readAt(aside), readAt(s.live), said)
			}
		}
		if met == 0 {
			t.Error("no kill came as the file was moved aside")
		}
	})
}

// AN END KILLED ANYWHERE STILL KNOWS WHAT ANOTHER RUN, over by then, wrote into the file saved over its link: the next
// clear leaves nothing of either's, also where that file was saved once more in between.
//
// Mutations, each red: drop the launches' records, or the run's entry, while its path is a file.
func TestAKilledEndStillKnowsWhatAnotherRunWrote(t *testing.T) {
	t.Parallel()
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("saved again %t", again), func(t *testing.T) {
			t.Parallel()
			h := newLinkedRuns(t, []string{"dash"}, [3]string{"one", "two"})
			at := h.run(0).live
			h.startsWith(0, "seat first\n")
			h.startsWith(1, "seat second\n")
			h.savedOver(at, readAt(at)+"mine\n")
			h.must(h.run(1).putBack())
			files := 0
			for _, step := range h.steps(h.run(0).putBack()) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.unlocked()
				if info, err := os.Lstat(at); err == nil && info.Mode().IsRegular() {
					if files++; again {
						h.savedOver(at, readAt(at)+"more\n")
					}
				}
				said := h.must("che=1 chl=1; " + h.run(0).putBack())
				left, records := h.beside()
				if all := strings.Join(slices.Collect(maps.Values(left)), ""); strings.Contains(all, "seat ") || strings.Contains(all, "run ") || !strings.Contains(all, "mine\n") || len(records) != 0 {
					t.Errorf("killed as it started %s (%d): the files are %q, left are %q; said %q", step.program, step.n, left, records, said)
				}
			}
			if files < 10 {
				t.Errorf("the path was a file at %d places only", files)
			}
		})
	}
}

// A FILE THAT STAYS WHERE THE LINK WAS IS SAID TO HOLD WHAT NOBODY CAN PLACE: the file the link led to is gone, and
// with it what the launches over it wrote, which another run's end took along.
//
// Mutation, red: hold it to the linked file alone.
func TestAFileThatStaysIsSaidToHoldWhatNobodyCanPlace(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newLinkedRuns(t, argv, [3]string{"one", "two"})
		at := h.run(0).live
		h.starts(0)
		h.starts(1)
		h.savedOver(at, "own\nstrange\n")
		left, err := filepath.Glob(h.end + "*")
		h.do(err)
		for _, file := range left {
			h.do(os.RemoveAll(file))
		}
		said := h.must(h.run(0).putBack())
		if files, records := h.beside(); files[at] != "own\nstrange\n" || len(files) != 1 || len(records) != 0 || !strings.Contains(said, at+" may still hold what a run's launch wrote") {
			t.Errorf("the files are %q, left are %q; said %q", files, records, said)
		}
	})
}

// treeText is what stands under dir, each file by its path and text, each link by where it leads.
func treeText(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.WalkDir(dir, func(at string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		to, _ := os.Readlink(at)
		fmt.Fprintf(&all, "%q %q %q\n", at, to, readAt(at))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// A RUN THAT STARTS BY A PATH THAT IS A FILE BY THEN takes nothing of the run before for the person's: its copy of
// that file is without it, whichever of the two ends first, and where the first is dead and nobody clears it.
//
// Mutation, red: leave that run's copy as it is as the first one ends.
func TestARunAtAFileSavedOverTheLinkKeepsNothingOfTheRunBefore(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string][]int{"the first ends first": {0, 1}, "the second ends first": {1, 0}, "the first is dead": {1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "one"})
				at, line := h.run(0).live, "seat first\n"
				if len(ends) == 1 {
					line = "run at /mcp/crewlet_rt1.first\n" // nobody with its record looks again: its form tells
				}
				h.startsWith(0, line)
				h.savedOver(at, readAt(at)+"mine\n")
				h.starts(1)
				said := ""
				for _, i := range ends {
					said += h.must(h.run(i).putBack())
				}
				if got := readAt(at); got != "own\nmine\n" {
					t.Errorf("the path reads %q, want the person's and their change; said %q", got, said)
				}
				if got := readAt(h.end); len(ends) == 2 && got != "own\n" && got != "own\nmine\n" {
					t.Errorf("the file reads %q, want nothing of a run's; said %q", got, said)
				}
			})
		})
	}
}

// A FILE DELETED DURING A RUN STAYS SO though another run starts by the same link before that one ends, and that is said.
//
// Mutation, red: take the file a launch put at the path for the person's own moved there.
func TestADeletedFileStaysSoThoughAnotherRunStarts(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string][]int{"the first ends first": {0, 1}, "the second ends first": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "one"})
				h.starts(0)
				h.do(os.Remove(h.end))
				h.starts(1)
				said := h.must(h.run(ends[0]).putBack()) + h.must(h.run(ends[1]).putBack())
				if _, err := os.Stat(h.end); !os.IsNotExist(err) || !strings.Contains(said, h.end+" was deleted during the run, and stays so") {
					t.Errorf("the file reads %q (%v), want it gone and that said; said %q", readAt(h.end), err, said)
				}
			})
		})
	}
}

// A FILE MOVED OVER ITS LINK STAYS LIVE WHEREVER ONE OF TWO ENDS WAS KILLED, both runs by that link and whichever is
// cleared first: the path never ends as a link that leads nowhere, the file set aside.
// What may lie beside it is the person's own as it was before the run, named.
//
// Mutations, each red: make the link again though the file it led to is gone; give the run's copy back there.
func TestAMovedFileStaysLiveWhereverOneOfTwoEndsIsKilled(t *testing.T) {
	t.Parallel()
	for name, clears := range map[string][]int{"that one is cleared first": {0, 1}, "that one is cleared last": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLinkedRuns(t, []string{"dash"}, [3]string{"one", "one"})
			h.starts(0)
			h.starts(1)
			at := h.run(0).live
			putAt(t, h.end, readAt(h.end)+"mine\n")
			h.do(os.Rename(h.end, at))
			for _, step := range h.steps(h.run(0).putBack()) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.unlocked()
				said := ""
				for _, i := range clears {
					said += h.must("che=1 chl=1; " + h.run(i).putBack())
				}
				info, err := os.Lstat(at)
				h.do(err)
				files, records := h.beside()
				if !info.Mode().IsRegular() || files[at] != "own\nmine\n" || files[h.end] != "" || len(records) != 0 {
					t.Errorf("killed as it started %s (%d): the files are %q, left are %q; said %q", step.program, step.n, files, records, said)
				}
				for file, text := range files {
					if file != at && (!strings.Contains(said, file) || text != "own\n") { // as it was before the run
						t.Errorf("killed as it started %s (%d): %s reads %q; said %q", step.program, step.n, file, text, said)
					}
				}
			}
		})
	}
}

// unlocked is every lock a killed script left gone, as its age has it be.
func (h *linkedRuns) unlocked() {
	h.t.Helper()
	locks, err := filepath.Glob(h.root + "/*/*.lock*")
	h.do(err)
	for _, lock := range locks {
		h.do(os.RemoveAll(lock))
	}
}

// formed is what a run nobody has a record of left, told by its form.
const formed = "run lost, at /mcp/crewlet_rt1.lost\n"

// WHAT HAS THE FORM OF A RUN'S IS TAKEN OUT AS A RUN STARTS OR ENDS THERE, and said, but never from a file another
// run still holds: that one's own stands there. Where it can't be taken out, that is said.
//
// Mutations, each red: copy the file for the hold as it stands; give the file back and look no more; look though
// another run holds it; say nothing where the box has no helper; write over the file with no look at what stands there;
// take a half for a save; say it is taken out before it is.
func TestWhatARunLeftUnrecordedGoesAsAnotherStartsOrEnds(t *testing.T) {
	t.Parallel()
	const took, stays = " held what a run that is over had written there", " still holds what looks like a run's, and it stays there: it could not be taken out"
	words, _, _ := strings.Cut(homesettings.Instructions("Answer."), "\n")
	for name, line := range map[string]string{"an address": formed, "instructions": "run " + words + "\n", "a file of the engine's": "run /srv/" + sandbox.WorkDirName + "/x\n"} {
		t.Run("as one starts, "+name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two"})
				putAt(t, h.end, "own\n"+line)
				s := h.run(0)
				said := h.must(holdHomeShell(s.live, s.held, s.box, s.settle()))
				if got := readAt(s.held); got != "own\n" || !strings.Contains(said, took) {
					t.Errorf("the hold has %q, want the person's own alone and that said; said %q", got, said)
				}
			})
		})
	}
	t.Run("as they end", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			h := newLinkedRuns(t, argv, [3]string{"one", "two"})
			h.starts(0)
			h.startsWith(1, "run at /mcp/crewlet_rt1.second\n")
			putAt(t, h.end, readAt(h.end)+formed+"mine\n")
			stood := readAt(h.end)
			if said := h.must(h.run(0).putBack()); readAt(h.end) != stood || strings.Contains(said, took) {
				t.Errorf("with a run at it still the file reads %q, want %q; said %q", readAt(h.end), stood, said)
			}
			if said := h.must(h.run(1).putBack()); readAt(h.end) != "own\nmine\n" || !strings.Contains(said, h.end+took) {
				t.Errorf("the file reads %q, want the person's and their change, and that said; said %q", readAt(h.end), said)
			}
			if _, records := h.beside(); len(records) != 0 {
				t.Errorf("still there: %q", records)
			}
		})
	})
	for name, always := range map[string]bool{"saved as it is taken out": false, "saved each time it is": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two"})
				h.starts(0)
				putAt(t, h.end, readAt(h.end)+formed+"mine\n")
				helper, armed := h.root+"/helper", h.root+"/armed"
				h.do(os.Rename(helper, helper+".real"))
				putAt(t, armed, "")
				disarm := map[bool]string{false: "rm -f " + armed + "; "}[always]
				writeHostProgram(t, helper, []byte("#!/bin/sh\n"+helper+".real \"$@\"; is=$?\ncase \"$*\" in *\"-say "+h.end+" \"*) if [ -e "+armed+
					" ]; then "+disarm+"echo late >> "+h.end+"; fi;; esac\nexit $is\n"), 0o700)
				want, says := "own\nmine\nlate\n", h.end+took
				if always {
					want, says = "own\n"+formed+"mine\n"+strings.Repeat("late\n", 5), h.end+" still holds what looks like a run's, and it stays there: it kept changing\n"
				}
				said := h.must(h.run(0).putBack())
				if got := readAt(h.end); got != want || !strings.Contains(said, says) || always == strings.Contains(said, h.end+took) {
					t.Errorf("the file reads %q, want %q and that said; said %q", got, want, said)
				}
				if _, records := h.beside(); len(records) != 0 {
					t.Errorf("still there: %q", records)
				}
			})
		})
	}
	for name, stopped := range map[string]string{
		"stopped once it is cut": ": > AT; kill -9 $$", "stopped within the text": "printf 'own\\nmi' > AT; kill -9 $$", "stopped, answering what nobody knows": ": > AT; exit 99",
		"saved from the half":         "printf 'own\\nmi' > AT; { cat AT; echo later; } > AT.mine; mv -f AT.mine AT; exit 17",
		"saved whole right behind it": "printf 'own\\nmine\\nlater\\n' > AT.mine; mv -f AT.mine AT; exit 17",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newLinkedRuns(t, argv, [3]string{"one", "two"})
				h.starts(0)
				putAt(t, h.end, readAt(h.end)+formed+"mine\n")
				// The first write is the put-back's own, the second takes out what no record names.
				h.savesWithin("never", ":", false)
				helper, met := h.root+"/helper", h.root+"/met"
				h.do(os.Rename(helper, helper+".whole"))
				writeHostProgram(t, helper, []byte("#!/bin/sh\ncase $2 in settings-put) echo >> "+met+"; if [ \"$(wc -l < "+met+")\" -eq 2 ]; then "+
					strings.ReplaceAll(stopped, "AT", h.end)+"; fi;; esac\nexec "+helper+".whole \"$@\"\n"), 0o700)
				code, said := h.runs(h.run(0).putBack())
				if code == 0 || strings.Count(readAt(met), "\n") != 2 {
					t.Errorf("with the second of %d writes stopped it exited %d saying %q, want it failed", strings.Count(readAt(met), "\n"), code, said)
				}
				again := h.must(h.run(0).putBack())
				if got := readAt(h.end); got != "own\nmine\n" {
					t.Errorf("the file reads %q past the next end, want the person's whole; the first said %q, that one %q", got, said, again)
				}
				files, records := h.beside()
				if len(records) != 0 {
					t.Errorf("still there: %q", records)
				}
				delete(files, h.end)
				kept := ""
				for at, text := range files {
					if kept += text; !strings.Contains(said+again, at) {
						t.Errorf("%s is kept unsaid; said %q, then %q", at, said, again)
					}
				}
				if saved := strings.HasPrefix(name, "saved "); saved != strings.Contains(kept, "later\n") {
					t.Errorf("beside the file is %q, a save among it: %t", files, saved)
				}
			})
		})
	}
	t.Run("with no helper", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			h := newLinkedRuns(t, argv, [3]string{"one", "two"})
			putAt(t, h.end, "own\n"+formed)
			h.do(os.Remove(h.root + "/helper"))
			h.starts(0)
			if said := h.must(h.run(0).putBack()); readAt(h.end) != "own\n"+formed || !strings.Contains(said, h.end+stays) {
				t.Errorf("the file reads %q, want it as it was and that said; said %q", readAt(h.end), said)
			}
		})
	})
}

// WHERE NO RUN'S COPY IS NAMED, a file set aside is looked at without one of the working directory's files being touched.
//
// Mutation, red: name what is written there by the run's copy alone.
func TestAFileSetAsideWithNoCopyNamedTouchesNothingElse(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newLinkedRuns(t, argv, [3]string{"one", "two"})
		h.starts(0)
		s, cwd := h.run(0), h.root+"/elsewhere"
		names := []string{heldOut, heldRan, heldLook, heldSeen, heldWrites}
		for _, name := range names {
			putAt(t, cwd+"/"+name, "theirs\n")
		}
		aside := h.root + "/one/aside"
		putAt(t, aside, "own\nmine\nrun first\n")
		script := "cd " + cwd + "; ( hln=; " + heldCopy + heldBack() + homeMade + s.settle() + "hwt=" + h.end + " k=$hwt" + heldShared + "; hztake " + aside + " )"
		if code, _, said := saidUnder(t, argv, "", script); code != 0 || said != "" {
			t.Errorf("it exited %d saying %q", code, said)
		}
		for _, name := range names {
			if got := readAt(cwd + "/" + name); got != "theirs\n" {
				t.Errorf("%s in the working directory reads %q", name, got)
			}
		}
		if got := readAt(aside); got != "own\nmine\n" {
			t.Errorf("the file set aside reads %q, want it without the run's", got)
		}
	})
}
