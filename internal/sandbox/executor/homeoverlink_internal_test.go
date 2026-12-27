package executor

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// movedOver is what the moved file holds, by what was made of it beside the move: the launch's text as
// it stood, without the run's line, and with a line of the person's.
var movedOver = map[string]func(own, stood string) (now, after string){
	"as it stood":           func(own, stood string) (string, string) { return stood, own },
	"without the run's":     func(own, _ string) (string, string) { return own, own },
	"with a line of theirs": func(own, stood string) (string, string) { return "mine\n" + stood, "mine\n" + own },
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
				if strings.Contains(said, aside[0]+" may still hold what the run's launch wrote") == helper {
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
			if strings.Contains(text, runsLine) && !strings.Contains(said+last, at+" may still hold what the run's launch wrote") {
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

// WHERE THE PATH LEADS ELSEWHERE BY NOW, a link between it and the file being a plain file, the file
// has the person's own again and the end names the other, as long as something of the run's is in it. The
// file moved there is no deletion.
//
// Mutations, each red: say nothing; name one with nothing of the run's; take the file for deleted.
func TestAFileOverALinkOnTheWayIsNamed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		over  func(h *placedHome, between string)
		named bool
	}{
		"saved there":                   {func(h *placedHome, at string) { h.savedOver(at, "own\nmine\n"+runsLine) }, true},
		"saved there without the run's": {func(h *placedHome, at string) { h.savedOver(at, "own\nmine\n") }, false},
		"the file moved there":          {func(h *placedHome, at string) { h.do(os.Rename(h.target, at)) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, "a link to a link")
				h.launches(launch)
				between, err := os.Readlink(h.live)
				if h.do(err); !filepath.IsAbs(between) {
					between = filepath.Join(filepath.Dir(h.live), between)
				}
				c.over(h, between)
				stood := readAt(between)
				code, said := h.runs(back)
				if code != 0 || readAt(h.target) != h.own || readAt(between) != stood {
					t.Errorf("the put-back exited %d saying %q, the file reading %q and the other %q, want %q and %q", code, said, readAt(h.target), readAt(between), h.own, stood)
				}
				if strings.Contains(said, "leads to "+between+" by now") != c.named || strings.Contains(said, "was deleted") {
					t.Errorf("it said %q, want it to name %s: %t, and no deletion", said, between, c.named)
				}
			})
		})
	}
}
