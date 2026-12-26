package executor

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// placedHome is a home whose settings file a run holds: live, kept there as layout says,
// target, the file it leads to, link, what a link at live said, and own, what the person
// had, "" for no file. theirs is a directory no run may touch, with a file in it.
type placedHome struct {
	t                                           *testing.T
	argv                                        []string
	root, live, target, held, theirs, link, own string
	dir                                         string            // what live's directory was a link to, "" for none
	seen                                        map[string]string // theirs, as the change left it
}

const placedOwn, placedTheirs, placedRuns = "{\"theme\":\"dark\"}\n", "somebody else's\n", "the run's\n"

// placedLayouts is every way a home keeps the file.
var placedLayouts = []string{"a file", "a link", "a link to a link", "a link into a closed directory", "a link leading nowhere",
	"a linked directory", "a linked directory closed to new files", "a link in a linked directory", "a file in a closed directory",
	"no file", "no directory"}

// newPlacedHome holds the file and writes the run's in its place.
func newPlacedHome(t *testing.T, argv []string, layout string) *placedHome {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &placedHome{t: t, argv: argv, root: root, live: root + "/home/.tool/settings.json", held: root + "/home/.crewlet/held.json",
		theirs: root + "/theirs", own: placedOwn}
	putAt(t, h.theirs+"/settings.json", placedTheirs)
	h.do(os.MkdirAll(root+"/home", 0o700))
	switch layout {
	case "a link", "a link into a closed directory":
		h.target = root + "/dotfiles/tool.json"
		linkTo(t, "../../dotfiles/tool.json", h.live)
	case "a link to a link":
		h.target = root + "/dotfiles/tool.json"
		linkTo(t, "tool.json", root+"/dotfiles/first.json")
		linkTo(t, "../../dotfiles/first.json", h.live)
	case "a link leading nowhere":
		h.target, h.own = root+"/dotfiles/none.json", ""
		linkTo(t, "../../dotfiles/none.json", h.live)
	case "a linked directory", "a linked directory closed to new files":
		h.target = root + "/dotfiles/settings.json"
		linkTo(t, "../dotfiles", filepath.Dir(h.live))
	case "a link in a linked directory":
		h.target = root + "/elsewhere/tool.json"
		linkTo(t, "../elsewhere/tool.json", root+"/dotfiles/settings.json")
		linkTo(t, "../dotfiles", filepath.Dir(h.live))
	case "no file":
		h.target, h.own = h.live, ""
		h.do(os.MkdirAll(filepath.Dir(h.live), 0o700))
	case "no directory":
		h.target, h.own = h.live, ""
	default:
		h.target = h.live
	}
	if h.own != "" {
		putAt(t, h.target, h.own)
	}
	h.link, _ = os.Readlink(h.live)
	if _, err := os.Readlink(filepath.Dir(h.live)); err == nil {
		h.dir, err = filepath.EvalSymlinks(filepath.Dir(h.live))
		h.do(err)
	}
	if strings.Contains(layout, "closed") { // held as the run's own copy
		dir := filepath.Dir(h.target)
		h.do(os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	if code, said := h.runs(holdHomeShell(h.live, h.held, "box")); code != 0 {
		t.Fatalf("the hold exited %d saying %q", code, said)
	}
	putAt(t, h.live, placedRuns)
	return h
}

func (h *placedHome) do(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// runs runs cmd, a lock a killed one left broken after a few polls.
func (h *placedHome) runs(cmd string) (int, string) {
	h.t.Helper()
	code, _, said := saidUnder(h.t, h.argv, "", hastyLock(h.t, cmd))
	return code, said
}

// opened has the file's directory take new files, as whoever changes it there does.
func (h *placedHome) opened() {
	h.t.Helper()
	h.do(os.MkdirAll(filepath.Dir(h.target), 0o700))
	h.do(os.Chmod(filepath.Dir(h.target), 0o700)) //nolint:gosec // the test's own directory
}

// hastyLock is cmd breaking a lock that stands after four polls, for [heldLockBreak].
func hastyLock(t *testing.T, cmd string) string {
	t.Helper()
	const was = `"$hlb" -ge `
	if !strings.Contains(cmd, was+strconv.Itoa(heldLockBreak)+" ") {
		t.Fatal("no lock is waited for as this reads it")
	}
	return strings.ReplaceAll(cmd, was+strconv.Itoa(heldLockBreak)+" ", was+"4 ")
}

// points makes path a link to where, whatever stood there.
func (h *placedHome) points(path, where string) {
	h.t.Helper()
	h.do(os.RemoveAll(path))
	h.do(os.Symlink(where, path))
}

// putBack is the put-back of the box's run, which ends by itself, or was killed, so that
// the next clear puts back (clear).
func (h *placedHome) putBack(clear bool) string {
	return map[bool]string{true: "che=1 chl=1; "}[clear] + putBackHome(h.live, h.held, "box", sandbox.HomeLeftSettings)
}

func (h *placedHome) ends() string { return h.over(false) }

func (h *placedHome) over(clear bool) string {
	h.t.Helper()
	code, said := h.runs(h.putBack(clear))
	if code != 0 {
		h.t.Fatalf("the put-back exited %d saying %q", code, said)
	}
	return said
}

// alive has the run's last sign of life later than all it wrote, and notes what is theirs.
func (h *placedHome) alive() {
	h.t.Helper()
	h.aliveAt(time.Now().Add(5 * time.Second))
}

// aliveAt has the run's last sign of life at when, and notes what is theirs.
func (h *placedHome) aliveAt(when time.Time) {
	h.t.Helper()
	h.seen = h.theirsHold()
	signs, _ := filepath.Glob(h.target + heldShared + ".d/*")
	for _, at := range append(signs, h.held+heldPlace) {
		if err := os.Chtimes(at, time.Time{}, when); err != nil && !os.IsNotExist(err) {
			h.t.Fatal(err)
		}
	}
}

// kept is what a put-back set aside, by its text.
func (h *placedHome) kept() map[string]string {
	h.t.Helper()
	kept := map[string]string{}
	h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), heldAside) {
			kept[readAt(at)] = at
		}
		return err
	}))
	return kept
}

// placedChanges is every way a run, or somebody beside it, leaves the place. away is whether the
// file has no place to go back to, for a home that keeps it itself.
var placedChanges = map[string]struct {
	does func(h *placedHome)
	away bool
}{
	"nothing done":                       {does: func(*placedHome) {}},
	"replaced by a file, as sed -i does": {does: func(h *placedHome) { h.do(os.RemoveAll(h.live)); putAt(h.t, h.live, "the run's, edited\n") }},
	"deleted":                            {does: func(h *placedHome) { h.do(os.Remove(h.live)) }},
	"pointed at another file":            {does: func(h *placedHome) { h.points(h.live, h.theirs+"/settings.json") }},
	"pointed at a directory":             {does: func(h *placedHome) { h.points(h.live, h.theirs) }},
	"a directory in its own place":       {does: func(h *placedHome) { h.do(os.Remove(h.live)); putAt(h.t, h.live+"/left", "x") }},
	"pointed at a directory, the second layout": {does: func(h *placedHome) {
		h.points(h.live, h.theirs)
		putAt(h.t, h.theirs+heldShared, "x")
		putAt(h.t, h.theirs+heldShared+".d/another", "a-host\n"+h.held+"\nbox\n")
	}},
	"its directory deleted": {does: func(h *placedHome) { h.do(os.RemoveAll(filepath.Dir(h.live))) }},
	"its directory made again": {does: func(h *placedHome) {
		h.do(os.RemoveAll(filepath.Dir(h.live)))
		putAt(h.t, h.live, "the run's, again\n")
	}},
	"its directory a link by then": {away: true, does: func(h *placedHome) { h.points(filepath.Dir(h.live), h.theirs) }},
	"its directory a link by then, the second layout": {away: true, does: func(h *placedHome) {
		h.points(filepath.Dir(h.live), h.theirs)
		putAt(h.t, h.theirs+"/settings.json"+heldShared, h.own)
		putAt(h.t, h.theirs+"/settings.json"+heldShared+".d/another", "a-host\n/another/held.json\nanother\n")
	}},
	"its directory a file by then": {away: true, does: func(h *placedHome) {
		h.do(os.RemoveAll(filepath.Dir(h.live)))
		putAt(h.t, filepath.Dir(h.live), "a file\n")
	}},
	"moved to a checkout and linked": {does: func(h *placedHome) {
		h.do(os.Rename(h.live, h.theirs+"/adopted.json"))
		h.do(os.Symlink(h.theirs+"/adopted.json", h.live))
	}},
}

// THE PERSON'S FILE IS BACK WHERE IT WAS TAKEN FROM, OR KEPT AND NAMED WHERE IT HAS NO PLACE,
// however the home keeps it, whatever was done to its path, and whether the run ends itself or
// the next clear does it; what the path was pointed at meanwhile is as it stood.
//
// Mutations, each red: ask the live path in place of the record; take
// every recorded place for what it was; drop the run's own copy where no hold stands; look
// for the hold elsewhere; make no link again; make no directory again; say nothing of a
// directory that leads elsewhere, or of a link that goes; leave the record.
func TestAHomeFileGoesBackWhereItWasTakenFrom(t *testing.T) {
	t.Parallel()
	shells, n := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}, 0
	for _, layout := range placedLayouts {
		for _, change := range slices.Sorted(maps.Keys(placedChanges)) {
			for _, clear := range []bool{false, true} {
				argv, c := shells[n%len(shells)], placedChanges[change]
				n++
				t.Run(change+", "+layout+", "+argv[0]+map[bool]string{true: ", cleared"}[clear], func(t *testing.T) {
					t.Parallel()
					h := newPlacedHome(t, argv, layout)
					h.opened()
					c.does(h)
					h.alive()
					said := h.over(clear)
					h.isBack(c.away, change, said)
				})
			}
			n++ // so that a layout's changes meet each shell both ways
		}
	}
}

// isBack checks the home after its put-back said what it said.
func (h *placedHome) isBack(away bool, change, said string) {
	h.t.Helper()
	kept, itself := h.kept(), h.target == h.live
	if got := readAt(h.target); got != h.own && (!away || !itself) {
		h.t.Errorf("the person's file holds %q, want %q; said %q", got, h.own, said)
	}
	if at, is := kept[h.own]; h.own != "" && away && itself && (!is || !strings.Contains(said, at)) {
		h.t.Errorf("the person's file has no place and is kept at %q, want it kept and named; said %q", at, said)
	}
	if (strings.HasPrefix(change, "pointed at ") || strings.HasPrefix(change, "moved to ")) && !strings.Contains(said, " led to ") {
		h.t.Errorf("a link that is not the home's went unsaid: %q", said)
	}
	for _, at := range kept {
		if !strings.Contains(said, at) {
			h.t.Errorf("%s was set aside unsaid: %q", at, said)
		}
	}
	leads, err := filepath.EvalSymlinks(filepath.Dir(h.live))
	if h.dir != "" && leads != h.dir {
		if !strings.Contains(said, h.live+" no longer leads to ") {
			h.t.Errorf("the home's directory led to %s and leads to %q, unsaid: %q", h.dir, leads, said)
		}
	} else if got, _ := os.Readlink(h.live); got != h.link && !away && err == nil {
		h.t.Errorf("the home's path leads to %q, want %q as it was; said %q", got, h.link, said)
	}
	h.theirsStands()
	left, _ := filepath.Glob(h.held + "*")
	if !away || !itself {
		beside, _ := filepath.Glob(h.target + ".crewlet*")
		left = append(left, beside...)
	}
	for _, at := range left {
		if !strings.Contains(at, heldAside) {
			h.t.Errorf("still held after the put-back: %q", at)
		}
	}
	if change == "nothing done" && said != "" {
		h.t.Errorf("the put-back said %q, want nothing", said)
	}
}

// backAsItWas checks the person's file, its link and what is theirs, and that no record stands.
func (h *placedHome) backAsItWas() {
	h.t.Helper()
	h.isBack(false, "", "")
	if got := readAt(h.live); got != h.own {
		h.t.Errorf("the home's path reads %q, want %q", got, h.own)
	}
}

func (h *placedHome) theirsStands() {
	h.t.Helper()
	if got := h.theirsHold(); h.seen != nil && !maps.Equal(got, h.seen) {
		h.t.Errorf("the directory that is not the run's holds %q, want it as it was, %q", got, h.seen)
	}
	if got := readAt(h.theirs + "/settings.json"); got != placedTheirs {
		h.t.Errorf("a file that is not the run's holds %q, want %q", got, placedTheirs)
	}
}

// theirsHold is every file of the directory no run may touch, by its path.
func (h *placedHome) theirsHold() map[string]string {
	h.t.Helper()
	hold := map[string]string{}
	h.do(filepath.WalkDir(h.theirs, func(at string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			hold[at] = readAt(at)
			if to, lerr := os.Readlink(at); lerr == nil {
				hold[at] = "a link to " + to
			}
		}
		return err
	}))
	return hold
}

// A PUT-BACK KILLED AT ANY STEP IS FINISHED BY THE NEXT LOOK, the box's own clear or another
// box's run, which takes what stands for the person's where it is theirs by then: nothing of
// the person's is lost, no path is missing, and no run's text stands for theirs.
//
// Mutations, each red: remove the run's entry before the link is made; remove its own copy
// before the file is back; clear the path before the link is there to take its place.
func TestAPutBackKilledAtAnyStepIsFinishedByTheNext(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout, change string
		argv           []string
	}{
		"a file":                        {"a file", "nothing done", []string{"dash"}},
		"a file, its directory again":   {"a file", "its directory made again", []string{"bash"}},
		"a link replaced":               {"a link", "replaced by a file, as sed -i does", []string{"dash"}},
		"a link, its directory gone":    {"a link", "its directory deleted", []string{"mksh"}},
		"a copy of the run's own":       {"a link into a closed directory", "replaced by a file, as sed -i does", []string{"bash"}},
		"a link leading nowhere":        {"a link leading nowhere", "nothing done", []string{"dash"}},
		"a file that was none":          {"no file", "nothing done", []string{"mksh"}},
		"a file, its directory another": {"a file", "its directory a link by then", []string{"dash"}},
	} {
		for _, other := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", then a clear", true: ", then another run"}[other], func(t *testing.T) {
				t.Parallel()
				if other && placedChanges[c.change].away {
					return // the other box's home has no such file
				}
				h, finished := newPlacedHome(t, c.argv, c.layout), map[string]bool{}
				h.opened()
				placedChanges[c.change].does(h)
				h.aliveAt(time.Now().Add(time.Minute)) // later than what the put-back writes, on a busy machine too
				_, stood := os.Lstat(h.live)
				for _, step := range h.steps(h.putBack(false)) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					if _, err := os.Lstat(h.live); h.link != "" && stood == nil && err != nil {
						t.Fatalf("killed as it started %s, the link's path is missing: %v", step.program, err)
					}
					left := h.asLeft() + strings.ReplaceAll(step.said, h.root, "")
					if finished[left] {
						continue // another step left it just so
					}
					finished[left] = true
					if other {
						two := *h
						two.held = h.root + "/two/.crewlet/held.json"
						if code, heard := two.runs(holdHomeShell(h.live, two.held, "two")); code != 0 {
							t.Fatalf("killed as it started %s, the other run's hold exited %d saying %q", step.program, code, heard)
						}
						putAt(t, h.live, "the other run's\n")
						two.aliveAt(time.Now().Add(time.Minute))
						if code, heard := two.runs(putBackHome(h.live, two.held, "two", sandbox.HomeLeftSettings)); code != 0 {
							t.Fatalf("killed as it started %s, the other run's end exited %d saying %q", step.program, code, heard)
						}
					}
					said := step.said + h.over(true)
					// A lock with no hold beside it is the next hold's or look's to break
					// ([heldLockBreak], [dropDeadHold]).
					h.do(os.RemoveAll(h.target + heldShared + ".lock"))
					h.isBack(placedChanges[c.change].away, c.change, said)
					if t.Failed() {
						t.Fatalf("killed as it started %s, which left\n%s", step.program, left)
					}
				}
			})
		}
	}
}

// homeStep is what a script had left, and said, as it started program: what a kill there leaves.
type homeStep struct{ program, tree, said string }

// steps runs cmd once, to its end, and is what a kill at each program it starts would leave:
// the home's root as it stood then, copied whole. One run a step, killed there, would start
// every program before it again.
func (h *placedHome) steps(cmd string) []homeStep {
	h.t.Helper()
	bin, trees := h.t.TempDir(), h.t.TempDir()
	program := func(name string) string {
		at, err := exec.LookPath(name)
		h.do(err)
		return at
	}
	cp, heard := program("cp"), trees+"/said"
	for _, name := range strings.Fields("cat chmod cp ln mkdir mv od readlink rm rmdir stat touch tr uname") {
		writeHostProgram(h.t, bin+"/"+name, []byte("#!/bin/sh\n"+cp+" "+heard+" "+trees+"/$$.said && "+
			cp+" -a "+h.root+" "+trees+"/$$."+name+" || echo $$ >> "+trees+"/uncopied\nexec "+program(name)+" \"$@\"\n"), 0o700)
	}
	said, err := os.Create(heard) //nolint:gosec // the test's own directory
	h.do(err)
	c := exec.CommandContext(h.t.Context(), h.argv[0], append(h.argv[1:len(h.argv):len(h.argv)], "-c", standIns(h.t, bin)+cmd)...) //nolint:gosec // the case's own shell
	c.Dir, c.Stderr = h.root, said
	err = errors.Join(c.Run(), said.Close())
	if missed := readAt(trees + "/uncopied"); err != nil || missed != "" {
		h.t.Fatalf("the put-back ended %v, not copied as programs %q started; it said %q", err, missed, readAt(heard))
	}
	entries, err := os.ReadDir(trees)
	h.do(err)
	var steps []homeStep
	for _, e := range entries {
		if pid, name, _ := strings.Cut(e.Name(), "."); e.IsDir() {
			steps = append(steps, homeStep{name, trees + "/" + e.Name(), readAt(trees + "/" + pid + ".said")})
		}
	}
	if len(steps) < 5 {
		h.t.Fatalf("the put-back started %d programs, too few to be stood in for", len(steps))
	}
	return steps
}

// asLeft is every path below the home's root with its mode and what it holds or leads to, a
// token's name and the root's own the same in each.
func (h *placedHome) asLeft() string {
	h.t.Helper()
	var left strings.Builder
	h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		to, _ := os.Readlink(at)
		fmt.Fprintf(&left, "%s %v %q %q\n", at, info.Mode(), to, map[bool]string{true: readAt(at)}[info.Mode().IsRegular()])
		return err
	}))
	return regexp.MustCompile(`[0-9a-f]{16,}`).ReplaceAllString(strings.ReplaceAll(left.String(), h.root, ""), "TOKEN")
}

// WHAT CHANGED AFTER THE RUN WAS LAST SEEN ALIVE IS NEVER DELETED: a file the person made at
// the link's path is set aside and named, and one that stands where no hold does any more
// stays, the text from before the run set aside in its place. What the run wrote while it
// lived is set aside where the hold is gone, and goes where it stands.
//
// Mutations, each red: take every file there for the run's; take every one for the person's;
// take one made in the moment of the last sign of life for the run's; write over a name
// already set aside.
func TestWhatChangedAfterTheRunDiedIsKept(t *testing.T) {
	t.Parallel()
	const later = "the person's, later\n"
	for name, c := range map[string]struct {
		layout            string
		gone              bool          // the hold is gone
		before            time.Duration // how long the change lies before the run's last sign of life
		stands, keptAside string
	}{
		"a file at the link's path":                     {"a link", false, -5 * time.Second, placedOwn, later},
		"a file at the link's path, made that moment":   {"a link", false, 0, placedOwn, later},
		"the run's at the link's path":                  {"a link", false, 5 * time.Second, placedOwn, ""},
		"a file whose hold is gone":                     {"a file", true, -5 * time.Second, later, placedOwn},
		"a file made that moment whose hold is gone":    {"a file", true, 0, later, placedOwn},
		"the run's in a file whose hold is gone":        {"a file", true, 5 * time.Second, placedOwn, later},
		"a file at the link's path whose hold is gone":  {"a link", true, -5 * time.Second, placedOwn, later},
		"the run's in a file there was none of, unheld": {"no file", true, 5 * time.Second, "", later},
		"a file there was none of, unheld":              {"no file", true, -5 * time.Second, later, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, c.layout)
				h.do(os.RemoveAll(h.live))
				putAt(t, h.live, later)
				putAt(t, h.live+heldAside, "an earlier one\n")
				if h.target != h.live { // written through the link before that went
					h.do(os.WriteFile(h.target, []byte(h.own), 0o600))
				}
				if c.gone {
					h.do(os.RemoveAll(h.target + heldShared + ".d"))
					h.do(os.RemoveAll(h.target + heldShared))
					h.do(os.RemoveAll(h.target + heldShared + heldNone))
				}
				seen := time.Now().Truncate(time.Second)
				h.aliveAt(seen)
				h.do(os.Chtimes(h.live, time.Time{}, seen.Add(-c.before)))
				said := h.over(true)
				if got := readAt(h.live); got != c.stands {
					t.Errorf("the path reads %q, want %q; said %q", got, c.stands, said)
				}
				kept := h.kept()
				if at := kept[c.keptAside]; c.keptAside != "" && (at == "" || !strings.Contains(said, at)) {
					t.Errorf("%q is kept at %q, want it kept and named; said %q", c.keptAside, at, said)
				}
				if want := map[bool]int{true: 1, false: 2}[c.keptAside == ""]; len(kept) != want || kept["an earlier one\n"] == "" {
					t.Errorf("set aside are %q, want the earlier one as it was and %d in all", kept, want)
				}
				for _, at := range kept {
					if info, err := os.Stat(at); err != nil || info.Mode().Perm()&0o077 != 0 {
						t.Errorf("%s is open to others (%v), as the file it was is not", at, info.Mode())
					}
				}
			})
		})
	}
}

// A DIRECTORY THAT CANNOT BE LOOKED INTO IS NOT ONE THAT IS GONE: the person's copy stays
// held, which is said and fails no launch, and goes back once it is open. So too where the
// record of its place is lost, and with it, for a copy held as the run's own, every word of
// where the file lay.
//
// Mutations, each red: take a directory closed to the look for another's; a path nothing was
// found for, too.
func TestAHomeFileInADirectoryClosedToTheLookStaysHeld(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link", "a linked directory", "a file in a closed directory",
		"a linked directory closed to new files"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				for _, why := range []string{"closed", "closed, its record lost"} {
					h := newPlacedHome(t, argv, layout)
					if why != "closed" {
						h.do(os.Remove(h.held + heldPlace))
					}
					h.do(os.Chmod(filepath.Dir(h.target), 0))
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.target), 0o700) })
					if said := h.over(true); !strings.Contains(said, h.live+" was not put back") || !strings.Contains(said, "cannot be looked into") {
						t.Errorf("%s: the put-back said %q, want the directory it cannot look into", why, said)
					}
					h.do(os.Chmod(filepath.Dir(h.target), 0o700))
					h.ends()
					h.backAsItWas()
				}
			})
		})
	}
}

// A PUT-BACK ASKS NO dirname FOR A DIRECTORY, so one in a box that can't start it just then
// ends, the file back: where the directory it lay in is gone too, and its record lost, and for
// the look that gives back what another box's dead run held. The bound is on the shell's own
// time, for a look that would go on for ever.
//
// Mutation: ask dirname, in the walk up, for the directory made again or for the file led to.
func TestAPutBackAsksNoDirname(t *testing.T) {
	t.Parallel()
	const without = "ulimit -t 2; dirname() { return 1; }; "
	for _, layout := range []string{"a file", "a link", "a linked directory"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				for _, left := range []string{"as it was", "directory gone", "record lost"} {
					h := newPlacedHome(t, argv, layout)
					switch left {
					case "directory gone":
						h.do(os.RemoveAll(filepath.Dir(h.target)))
					case "record lost":
						h.do(os.Remove(h.held + heldPlace))
					}
					code, said := h.runs(without + h.putBack(false))
					if code != 0 {
						t.Errorf("%s: the put-back exited %d saying %q", left, code, said)
					}
					h.backAsItWas()
				}
				h := newPlacedHome(t, argv, layout)
				h.do(os.Chtimes(h.live, time.Time{}, time.Now().Add(-20*time.Minute)))
				h.aliveAt(time.Now().Add(-10 * time.Minute))
				h.do(os.RemoveAll(filepath.Dir(h.held)))
				code, said := h.runs(without + dropDeadHold(shellword.Quote(h.live)))
				if got := readAt(h.target); code != 0 || got != h.own {
					t.Errorf("a dead run's: the look exited %d saying %q, the file reads %q, want %q", code, said, got, h.own)
				}
			})
		})
	}
}

// A RECORD OF THE PLACE THAT IS NO FILE OF THE RUN'S IS NOT READ: the file goes back to where
// its hold stands, and the path is said to be as it was found.
//
// Mutation: read the record through a link.
func TestAPlaceThatIsALinkIsNotRead(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newPlacedHome(t, argv, "a link")
		putAt(t, h.root+"/other", h.theirs+"/settings.json\n\n"+h.theirs+"/settings.json\n")
		h.points(h.held+heldPlace, h.root+"/other")
		if said := h.ends(); !strings.Contains(said, "is no longer recorded") || !strings.Contains(said, h.target) {
			t.Errorf("the put-back said %q, want the lost record", said)
		}
		h.backAsItWas()
	})
}

// A HOLD TAKES THE FILE ITS PATH LEADS TO ONCE IT HAS THE LOCK: another run's end may make the
// path the link again that it was while the hold waits.
//
// Mutation: go on with where the path led before the lock.
func TestAHoldLooksWhereThePathLeadsUnderItsLock(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newPlacedHome(t, argv, "a link")
		h.do(os.Remove(h.live))
		putAt(t, h.live, placedRuns)
		bin := t.TempDir()
		ln, err := exec.LookPath("ln")
		h.do(err)
		// The first `ln` is the hold's take of the lock.
		writeHostProgram(t, bin+"/ln", []byte("#!/bin/sh\n"+ln+" \"$@\" || exit\n[ -e "+bin+"/calls-done ] || { : > "+bin+"/calls-done; "+
			strings.Join(h.argv, " ")+" -c "+shellword.Quote(h.putBack(false))+"; }\n"), 0o700)
		two := *h
		two.held = h.root + "/two/.crewlet/held.json"
		if code, _, said := saidUnder(t, argv, bin, holdHomeShell(h.live, two.held, "two")); code != 0 {
			t.Fatalf("the hold exited %d saying %q", code, said)
		}
		if got := readAt(two.held); got != placedOwn {
			t.Errorf("the second run holds %q, want the person's own", got)
		}
		putAt(t, h.live, "the other run's\n")
		if code, said := two.runs(putBackHome(h.live, two.held, "two", sandbox.HomeLeftSettings)); code != 0 {
			t.Fatalf("its end exited %d saying %q", code, said)
		}
		h.backAsItWas()
	})
}

// A LINKED DIRECTORY POINTED ELSEWHERE IS LEFT SO, and the person's file goes back to the one
// it was taken from: the other's file of the same name is not the run's, a link there neither.
//
// Mutation: put back at the live path.
func TestAHomeFileGoesBackToTheDirectoryItWasTakenFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, layout, theirs string }{
		{"a linked directory", "a linked directory", ""},
		{"a linked directory closed to new files", "a linked directory closed to new files", ""},
		{"to one with a link of that name", "a linked directory", "kept.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, c.layout)
				if there := h.theirs + "/settings.json"; c.theirs != "" {
					h.do(os.Rename(there, h.theirs+"/"+c.theirs))
					h.do(os.Symlink(c.theirs, there))
				}
				h.points(filepath.Dir(h.live), h.theirs)
				h.ends()
				if got := readAt(h.target); got != placedOwn {
					t.Errorf("the person's file holds %q, want %q", got, placedOwn)
				}
				h.theirsStands()
			})
		})
	}
}

// A FILE THE PERSON HAD NONE OF, whose directory the run deleted, stays none, and nothing is
// said of it.
//
// Mutations, each red: ask for a held copy alone; make the directory again.
func TestAHomeFileThatWasNoneStaysNonePastItsDeletedDirectory(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newPlacedHome(t, argv, "no file")
		h.do(os.RemoveAll(filepath.Dir(h.live)))
		if said := h.ends(); said != "" {
			t.Errorf("the put-back said %q, want nothing", said)
		}
		if _, err := os.Lstat(filepath.Dir(h.live)); !os.IsNotExist(err) {
			t.Errorf("the directory the run deleted stands again for no file (%v)", err)
		}
		if left, _ := filepath.Glob(h.held + "*"); len(left) != 0 {
			t.Errorf("still held after the put-back: %q", left)
		}
	})
}

// A LINK THAT CANNOT BE MADE AGAIN KEEPS NOTHING ELSE FROM GOING BACK: the file it led to is
// restored, and only the link is said.
//
// Mutation: end the put-back there.
func TestALinkThatCannotBeMadeAgainIsSaidAlone(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newPlacedHome(t, argv, "a link")
		dir := filepath.Dir(h.live)
		h.do(os.RemoveAll(dir))
		h.do(os.WriteFile(dir, []byte("a file\n"), 0o600)) // no directory can stand there
		if said := h.ends(); strings.Count(said, "\n") != 1 || !strings.Contains(said, h.live+" was not made the link") {
			t.Errorf("the put-back said %q, want the link alone", said)
		}
		if got := readAt(h.target); got != placedOwn {
			t.Errorf("the person's file holds %q, want %q", got, placedOwn)
		}
	})
}

// A DIRECTORY WHERE A HOME FILE'S LINK LEADS IS LEFT AND SAID: the person's own stays held, and
// goes back once the directory is out of its way.
//
// Mutations, each red: give the person's own back all the same; leave a link moved unsaid.
func TestADirectoryAHomeFilesLinkLeadsToStays(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a link", "a link into a closed directory"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, layout)
				h.do(os.Chmod(filepath.Dir(h.target), 0o700))
				h.do(os.Remove(h.target))
				putAt(t, h.target+"/kept", "mine")
				if said := h.ends(); !strings.Contains(said, h.live+" was not put back") || !strings.Contains(said, h.target) {
					t.Errorf("the put-back said %q, want both paths named", said)
				}
				if got := readAt(h.target + "/kept"); got != "mine" {
					t.Fatalf("the directory's file holds %q, want it as it was", got)
				}
				if got, _ := os.Readlink(h.live); got != h.link {
					t.Errorf("the home's path leads to %q, want %q as it was", got, h.link)
				}
				h.do(os.Rename(h.target, h.root+"/moved"))
				h.ends()
				h.backAsItWas()
			})
		})
	}
}

// TWO HOMES OVER ONE LINKED DIRECTORY, IN IT A LINKED FILE, whose first run saved by a rename,
// so that the second holds a plain file at the path: whichever ends last, the file the link led
// to holds the person's own, and a run that leaves the path to the other says where that is.
//
// Mutation: make the link under the other run.
func TestTheFileBehindALinkTwoHomesShareGoesBack(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][2]int{"the first": {1, 0}, "the second": {0, 1}} {
		t.Run(name+" ends last", func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				path, target := root+"/dotfiles/settings.json", root+"/elsewhere/tool.json"
				putAt(t, target, placedOwn)
				linkTo(t, "../elsewhere/tool.json", path)
				var live, held [2]string
				for i, home := range []string{"/one", "/two"} {
					live[i], held[i] = root+home+"/.tool/settings.json", root+home+"/.crewlet/held.json"
					linkTo(t, "../dotfiles", filepath.Dir(live[i]))
					if code, _, said := saidUnder(t, argv, "", holdHomeShell(live[i], held[i], "box"+home[1:])); code != 0 {
						t.Fatalf("the hold exited %d saying %q", code, said)
					}
					if err = os.Remove(live[i]); err != nil {
						t.Fatal(err)
					}
					putAt(t, live[i], "the run's\n")
				}
				for n, i := range order {
					if code, _, said := saidUnder(t, argv, "", putBackHome(live[i], held[i], "box"+[]string{"one", "two"}[i],
						sandbox.HomeLeftSettings)); code != 0 || (n == 0 && i == 0) != strings.Contains(said, "another run holds it as a file. Your own is "+target) {
						t.Fatalf("the put-back exited %d saying %q, want the first run's alone to name the file while the second holds the path", code, said)
					}
				}
				if got := readAt(target); got != placedOwn {
					t.Errorf("the person's file holds %q, want %q", got, placedOwn)
				}
				for _, at := range []string{path, target} {
					if beside, _ := filepath.Glob(at + ".*"); len(beside) != 0 {
						t.Errorf("still held after both put-backs: %q", beside)
					}
				}
			})
		})
	}
}

// A SCRIPT THAT FAILED PUTS THE HOME'S FILE BACK AS ONE THAT DID NOT: its EXIT trap runs the
// put-back, whose steps judge by their own status, never the script's.
//
// Mutation, red under mksh: end a step of the put-back's with a bare return.
func TestAFailedScriptsExitTrapPutsTheHomeFileBack(t *testing.T) {
	t.Parallel()
	const replaced = ", replaced by a file"
	for _, name := range []string{"a file", "a link", "a link" + replaced, "a link into a closed directory", "a linked directory"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			layout, isReplaced := strings.CutSuffix(name, replaced)
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, layout)
				if isReplaced {
					h.do(os.Remove(h.live))
					putAt(t, h.live, placedRuns)
				}
				code, _, said := saidUnder(t, argv, "", "put() { "+
					putBackHome(h.live, h.held, "box", sandbox.HomeLeftSettings)+"; }; trap put EXIT; exit 3")
				if code != 3 || said != "" {
					t.Errorf("the script exited %d saying %q, want 3 and nothing", code, said)
				}
				h.backAsItWas()
			})
		})
	}
}
