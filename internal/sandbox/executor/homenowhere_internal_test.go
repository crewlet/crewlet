package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// TWO RUNS THAT COME BY A LINK LEADING NOWHERE KEEP IT: each holds none and where it
// led, never the file the other run wrote in its place, and once both ended the link stands
// as it stood before them, whichever ended first, and nothing where it leads.
//
// Mutations, each red: hold the link for the first run alone; mark none without where it led.
func TestTwoRunsKeepALinkLeadingNowhere(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	for _, tc := range []struct {
		name string
		// lay lays out what homes 0 and 1 reach their file by, under root, and
		// names where the link leads.
		lay func(t *testing.T, root string, live [2]string) string
	}{
		{name: "a link each, leading nowhere", lay: func(t *testing.T, root string, live [2]string) string {
			at := root + "/shared/none.json"
			if err := os.MkdirAll(root+"/shared", 0o700); err != nil {
				t.Fatal(err)
			}
			for _, l := range live {
				linkTo(t, at, l)
			}
			return at
		}},
		{name: "one link leading nowhere in a linked directory", lay: func(t *testing.T, root string, live [2]string) string {
			at := root + "/shared/none.json"
			if err := os.MkdirAll(root+"/shared", 0o700); err != nil {
				t.Fatal(err)
			}
			linkTo(t, at, root+"/homes/settings.json")
			for _, l := range live {
				linkTo(t, root+"/homes", filepath.Dir(l))
			}
			return at
		}},
	} {
		for order, ends := range map[string][2]int{"the first ends first": {0, 1}, "the second ends first": {1, 0}} {
			t.Run(tc.name+", "+order, func(t *testing.T) {
				t.Parallel()
				inEveryBoxShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					live, held := [2]string{root + "/0/.tool/settings.json", root + "/1/.tool/settings.json"},
						[2]string{root + "/0/.crewlet/held.json", root + "/1/.crewlet/held.json"}
					at := tc.lay(t, root, live)
					if shut := root + "/shared"; filepath.Dir(at) == shut {
						if err := os.Chmod(shut, 0o500); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { _ = os.Chmod(shut, 0o700) })
					}
					lead := [2]string{}
					for i, l := range live {
						lead[i], _ = os.Readlink(l)
					}
					boxes := [2]string{"box-0", "box-1"}
					for i := range live {
						if code, _, said := saidUnder(t, argv, "", holdHomeShell(live[i], held[i], boxes[i], "")); code != 0 {
							t.Fatalf("run %d's hold exited %d: %s", i, code, said)
						}
						if _, err := os.Lstat(held[i]); err == nil {
							t.Errorf("run %d holds %q for the person's, who has no file", i, readAt(held[i]))
						}
						if err := os.WriteFile(live[i], []byte("run "+boxes[i]+"\n"), 0o600); err != nil {
							t.Errorf("run %d's write: %v", i, err)
						}
					}
					for _, i := range ends {
						if code, _, said := saidUnder(t, argv, "", putBackHome(live[i], held[i], boxes[i], "")); code != 0 {
							t.Errorf("run %d's put-back exited %d: %s", i, code, said)
						}
					}
					if _, err := os.Lstat(at); !os.IsNotExist(err) {
						t.Errorf("the link led nowhere, and leads to %q now (%v)", readAt(at), err)
					}
					for i, l := range live {
						if now, _ := os.Readlink(l); now != lead[i] {
							t.Errorf("home %d's file is a link to %q holding %q, was one to %q", i, now, readAt(l), lead[i])
						}
						beside, _ := filepath.Glob(l + ".crewlet*")
						if left := append(beside, namesIn(t, filepath.Dir(held[i]))...); len(left) != 0 {
							t.Errorf("still there once both ended: %q", left)
						}
					}
				})
			})
		}
	}
}

// WHAT A DEAD RUN LEFT BESIDE A PATH THAT IS A LINK BY NOW GOES WITH THE NEXT LOOK OR HOLD, so
// that no file put there later is taken for the run's: a link that stands as it was is left, unsaid,
// another gives way to what was there before that run, said, and the file it leads to is as it was.
//
// Mutations, each red: look beside the file the link leads to alone, in the look or in the hold;
// write through the link; make again a link that stands.
func TestWhatADeadRunLeftBesideALinkGoes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout string
		leads  string // what the path is a link to by now, "" for what it was
	}{
		"the link again that it was":        {"a link leading nowhere", ""},
		"a link leading nowhere elsewhere":  {"a link leading nowhere", "ROOT/theirs/gone.json"},
		"a link to a file":                  {"a link leading nowhere", "ROOT/theirs/settings.json"},
		"a file's place, a link to another": {"a file", "ROOT/theirs/settings.json"},
		"a file's place, one nowhere":       {"a file", "ROOT/theirs/gone.json"},
	} {
		for _, by := range []string{"a look", "a hold"} {
			t.Run(name+", "+by, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h := newPlacedHome(t, argv, c.layout)
					leads := strings.Replace(c.leads, "ROOT", h.root, 1)
					if leads == "" {
						leads = h.link
					}
					h.points(h.live, leads)
					h.aliveAt(time.Now().Add(-10 * time.Minute))
					h.do(os.RemoveAll(filepath.Dir(h.held)))
					cmd, two := dropDeadHold(shellword.Quote(h.live), ""), h.root+"/two/.crewlet/held.json"
					if by == "a hold" {
						cmd = holdHomeShell(h.live, two, "two", "")
					}
					code, said := h.runs(cmd)
					if code != 0 || (c.leads == "") != (said == "") || c.leads != "" && !strings.Contains(said, " led to "+leads) {
						t.Errorf("exited %d saying %q", code, said)
					}
					if by == "a hold" {
						if got := readAt(two); got != h.own {
							t.Errorf("the next run holds %q, want %q", got, h.own)
						}
						putAt(t, h.live, "the next run's\n")
						if code, said = h.runs(putBackHome(h.live, two, "two", "")); code != 0 || said != "" {
							t.Errorf("the next run's end exited %d saying %q", code, said)
						}
					}
					if to, _ := os.Readlink(h.live); to != h.link || readAt(h.live) != h.own {
						t.Errorf("the path leads to %q and reads %q, want %q and %q", to, readAt(h.live), h.link, h.own)
					}
					if beside, _ := filepath.Glob(h.live + ".crewlet*"); len(beside) != 0 {
						t.Errorf("still beside the path: %q", beside)
					}
					h.theirsStands()
				})
			})
		}
	}
}

// WHAT A DEAD RUN LEFT BESIDE ANY PLACE A HOME'S LINKS LEAD BY IS FOUND, by a look and by a hold,
// the path's own place, one between and the last alike, missing or not: what lay there is back, and
// nothing is left beside it for a file put there later to be taken for the run's.
//
// Mutations, each red: look beside the first and the last alone; count a link from another
// directory; stop where the end is missing; let a hold skip what is beside the end that is missing.
func TestWhatADeadRunLeftOnTheWayGoes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout string
		by     string            // the home's path the next run comes by, in the root
		links  map[string]string // what is a link by now, in the root
		gone   bool              // the file is no more
	}{
		"a link held at its own path, reached by a link": {"a link leading nowhere", "/three/.tool/settings.json",
			map[string]string{"/three/.tool/settings.json": "../../home/.tool/settings.json", "/home/.tool/settings.json": "../../dotfiles/none.json"}, false},
		"a link held at its own path, reached by two": {"a link leading nowhere", "/three/.tool/settings.json",
			map[string]string{"/three/.tool/settings.json": "../../dotfiles/way.json", "/dotfiles/way.json": "../home/.tool/settings.json",
				"/home/.tool/settings.json": "../../dotfiles/none.json"}, false},
		"a file that is a link by now": {"a link", "/home/.tool/settings.json",
			map[string]string{"/dotfiles/tool.json": "../theirs/settings.json"}, false},
		"a file that is a link to a link by now": {"a link", "/home/.tool/settings.json",
			map[string]string{"/dotfiles/tool.json": "../elsewhere/next.json", "/elsewhere/next.json": "../theirs/settings.json"}, false},
		"a file that is a link back by now": {"a link", "/home/.tool/settings.json",
			map[string]string{"/dotfiles/tool.json": "../home/.tool/settings.json"}, false},
		"a file that is gone": {"a link", "/home/.tool/settings.json", nil, true},
	} {
		for _, by := range []string{"look", "hold"} {
			t.Run(name+", a "+by, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h := newPlacedHome(t, argv, c.layout)
					if c.gone {
						h.do(os.Remove(h.target))
					}
					for at, to := range c.links {
						h.do(os.MkdirAll(filepath.Dir(h.root+at), 0o700))
						h.points(h.root+at, to)
					}
					live := h.root + c.by
					was, _ := os.Readlink(live)
					h.aliveAt(time.Now().Add(-10 * time.Minute))
					h.do(os.RemoveAll(filepath.Dir(h.held)))
					cmd := dropDeadHold(shellword.Quote(live), "")
					if by == "hold" {
						cmd = holdHomeShell(live, h.two(), "two", "")
					}
					if code, said := h.runs(cmd); code != 0 {
						t.Errorf("exited %d saying %q", code, said)
					}
					if by == "hold" {
						if got := readAt(h.two()); got != h.own {
							t.Errorf("the next run holds %q, want %q", got, h.own)
						}
						h.do(os.WriteFile(live, []byte("the next run's\n"), 0o600))
						if code, said := h.runs(putBackHome(live, h.two(), "two", "")); code != 0 || said != "" {
							t.Errorf("the next run's end exited %d saying %q", code, said)
						}
					}
					if to, _ := os.Readlink(live); to != was {
						t.Errorf("the home's path leads to %q, want %q", to, was)
					}
					if to, _ := os.Readlink(h.live); to != h.link || readAt(h.target) != h.own {
						t.Errorf("the path held leads to %q, want %q, and the file reads %q, want %q", to, h.link, readAt(h.target), h.own)
					}
					if beside, _ := filepath.Glob(h.holds + ".crewlet*"); len(beside) != 0 {
						t.Errorf("still beside the place it was held at: %q", beside)
					}
					h.theirsStands()
				})
			})
		}
	}
}

// A PUT-BACK KILLED ONCE THE SHARED MARK IS GONE LEAVES THE LINK, where the run itself held none:
// another run's end wrote where the link led into the mark, for the last holder to make it
// ([homePut]), and nothing else says it by then.
//
// Mutation: leave the run's own mark as it was made.
func TestALinkMadeForAnotherRunOutlastsAKill(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		path, target, first := root+"/dotfiles/settings.json", root+"/elsewhere/tool.json", root+"/one/.crewlet/held.json"
		h := &placedHome{t: t, argv: argv, root: root, live: root + "/two/.tool/settings.json", held: root + "/two/.crewlet/held.json",
			theirs: root + "/theirs", target: target, holds: path, own: placedOwn, link: "../elsewhere/tool.json"}
		putAt(t, h.theirs+"/settings.json", placedTheirs)
		putAt(t, target, placedOwn)
		linkTo(t, h.link, path)
		linkTo(t, "../dotfiles", root+"/one/.tool")
		linkTo(t, "../dotfiles", root+"/two/.tool")
		must := func(cmd string) {
			if code, said := h.runs(cmd); code != 0 {
				t.Fatalf("exited %d saying %q", code, said)
			}
		}
		must(holdHomeShell(root+"/one/.tool/settings.json", first, "one", ""))
		h.do(os.Remove(path)) // as a save by a rename leaves it for a moment
		must(holdHomeShell(h.live, h.held, "box", ""))
		putAt(t, path, placedRuns)
		must(putBackHome(root+"/one/.tool/settings.json", first, "one", ""))
		h.aged()
		for _, step := range h.steps(h.putBack(false)) {
			h.do(os.RemoveAll(root))
			h.do(os.Rename(step.tree, root))
			said := h.over(true)
			if to, _ := os.Readlink(path); to != h.link || readAt(target) != placedOwn {
				t.Fatalf("killed as it started %s, the path leads to %q and the file reads %q; the clear said %q", step.program, to, readAt(target), said)
			}
		}
	})
}

// A LINK THAT CANNOT BE MADE AGAIN IS SAID SO, in words of the put-back's own, and stays held for
// the next; one that landed in a directory made at the path by then is taken out of it.
//
// Mutations, each red: leave the link in that directory; let `ln` speak; take it for made.
func TestALinkThatCannotBeMadeAgainIsSaid(t *testing.T) {
	t.Parallel()
	ln, err := exec.LookPath("ln")
	if err != nil {
		t.Fatal(err)
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		for name, does := range map[string]string{"refused": "echo no >&2; exit 1", "a directory by then": "for at do :; done; mkdir \"$at\""} {
			h := newPlacedHome(t, argv, "a link leading nowhere")
			bin := newLockRig(t, "").stand(map[string]string{"ln": "case $1 in -s) " + does + ";; esac\nexec " + shellword.Quote(ln) + ` "$@"`})
			code, _, said := saidUnder(t, argv, bin, h.putBack(false))
			said, _, _ = strings.Cut(said, "crewlet: "+h.live+" was not put back whole, ") // the last line of any that fails
			if want := "crewlet: " + h.live + " was not made the link to " + h.link + " again that it was\n"; code == 0 || !strings.HasSuffix(said, want) || name == "refused" && said != want {
				t.Errorf("%s: the put-back exited %d saying %q, want %q", name, code, said, want)
			}
			if in, _ := os.ReadDir(h.live); len(in) != 0 {
				t.Errorf("%s: %q is in the directory", name, in)
			}
			if name == "refused" && readAt(h.live) != placedRuns {
				t.Errorf("the path reads %q, want what stood there given back", readAt(h.live))
			}
			h.over(true)
			if to, _ := os.Readlink(h.live); to != h.link {
				t.Errorf("%s: after the next clear the path leads to %q, want %q", name, to, h.link)
			}
		}
	})
}

// A LINK PUT AT THE PATH WHILE A RUN HOLDS IT IS NOT THE PERSON'S AS IT WAS: the next run holds what
// the first does, says so, and writes through no link.
//
// Mutations, each red: say nothing; hold where that link leads; leave it.
func TestALinkPutThereWhileARunHoldsThePathIsNotKept(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a link leading nowhere", "a file"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, layout)
				gone, two := h.theirs+"/gone.json", h.root+"/two/.crewlet/held.json"
				h.points(h.live, gone)
				h.alive()
				code, said := h.runs(holdHomeShell(h.live, two, "two", ""))
				if code != 0 || !strings.Contains(said, h.live+" led to "+gone+", put there while another run holds it") {
					t.Errorf("the hold exited %d saying %q", code, said)
				}
				if _, err := os.Lstat(h.live); err == nil || readAt(two) != h.own {
					t.Errorf("the second run holds %q, and what it writes to stands: %v", readAt(two), err)
				}
				putAt(t, h.live, "the second run's\n")
				if code, said = h.runs(putBackHome(h.live, two, "two", "")); code != 0 {
					t.Errorf("the second run's end exited %d saying %q", code, said)
				}
				h.ends()
				if to, _ := os.Readlink(h.live); to != h.link || readAt(h.live) != h.own {
					t.Errorf("the path leads to %q and reads %q, want %q and %q", to, readAt(h.live), h.link, h.own)
				}
				h.theirsStands()
			})
		})
	}
}

// A LINK LEADING NOWHERE IN A DIRECTORY THAT TAKES NO NEW FILE FAILS THE HOLD, saying why, the link
// as it was and nothing held: no run could write in its place.
//
// Mutation: hold it as none.
func TestALinkLeadingNowhereInAClosedDirectoryIsNotHeld(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		root := t.TempDir()
		live, held := root+"/.tool/settings.json", root+"/.crewlet/held.json"
		linkTo(t, "gone.json", live)
		if err := os.Chmod(filepath.Dir(live), 0o500); err != nil { //nolint:gosec // the test's own directory
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(live), 0o700) }) //nolint:gosec // the test's own directory
		code, _, said := saidUnder(t, argv, "", holdHomeShell(live, held, "box", ""))
		if want := "crewlet: " + live + " was not held: it is a link leading nowhere, and its directory takes no new file\n"; code == 0 || said != want {
			t.Errorf("the hold exited %d saying %q, want %q", code, said, want)
		}
		if to, _ := os.Readlink(live); to != "gone.json" {
			t.Errorf("the link leads to %q", to)
		}
		if _, err := os.Lstat(held + heldNone); err == nil {
			t.Error("the link is held as none")
		}
	})
}
