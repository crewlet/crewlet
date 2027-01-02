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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// placedHome is a home whose settings file a run holds: live, kept there as layout says,
// target, the file it leads to, holds, the file it is held beside, link, what a link at live said,
// and own, what the person had, "" for no file. theirs is a directory no run may touch, with a file in it.
type placedHome struct {
	t                                                  *testing.T
	argv                                               []string
	root, live, target, holds, held, theirs, link, own string
	dir                                                string            // what live's directory was a link to, "" for none
	seen                                               map[string]string // theirs, as the change left it
	made                                               bool              // the hold made live's directory
}

const placedOwn, placedTheirs, placedRuns = "{\"theme\":\"dark\"}\n", "somebody else's\n", "the run's\n"

// placedLayouts is every way a home keeps the file.
var placedLayouts = []string{"a file", "a link", "a link to a link", "a link into a closed directory", "a link leading nowhere",
	"a linked directory", "a linked directory closed to new files", "a link in a linked directory", "a file in a closed directory",
	"no file", "no directory"}

// heldHomes is each home [newPlacedHome] was asked for, by its shell and layout: held once, by the
// real hold, and copied for every case, which meets a script at each of its steps.
var heldHomes sync.Map

// heldHome is a home as its hold left it: its files by their paths below the root, at when.
type heldHome struct {
	once sync.Once
	home placedHome
	tree []heldEntry
	when time.Time
}

type heldEntry struct {
	at, link string
	info     os.FileInfo
	text     []byte
}

// newPlacedHome is a home whose file a run holds, the run's in its place.
func newPlacedHome(t *testing.T, argv []string, layout string) *placedHome {
	t.Helper()
	kept, _ := heldHomes.LoadOrStore(strings.Join(argv, " ")+", "+layout, &heldHome{})
	held := kept.(*heldHome) //nolint:errcheck,forcetypeassert // the map holds nothing else
	held.once.Do(func() {
		home := holdPlacedHome(t, argv, layout)
		held.home, held.when, held.tree = *home, time.Now(), home.entries()
	})
	if held.tree == nil {
		t.Fatalf("no home was held for %q under %q", layout, argv)
	}
	return held.copied(t)
}

// entries is all below the home's root, a directory before what is in it.
func (h *placedHome) entries() []heldEntry {
	h.t.Helper()
	var all []heldEntry
	h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		e := heldEntry{at: strings.TrimPrefix(at, h.root)}
		if e.info, err = d.Info(); err != nil {
			return err
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			e.link, err = os.Readlink(at)
		case !d.IsDir():
			for _, other := range all {
				if os.SameFile(other.info, e.info) {
					return fmt.Errorf("%s and %s are one file, which a copy would make two", other.at, e.at)
				}
			}
			e.text, err = os.ReadFile(at) //nolint:gosec // the test's own directory
		}
		all = append(all, e)
		return err
	}))
	return all
}

// copied is the home at a root of t's own: its records name that root, and its times are as long
// ago as they were when it was held.
func (held *heldHome) copied(t *testing.T) *placedHome {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h, since := held.home, time.Since(held.when) //fixedwait:measure how much older the copied files are made, deciding nothing
	moved := func(text string) string { return strings.ReplaceAll(text, held.home.root, root) }
	h.t, h.root = t, root
	for _, at := range []*string{&h.live, &h.target, &h.holds, &h.held, &h.theirs, &h.dir} {
		*at = moved(*at)
	}
	for _, e := range held.tree {
		switch at := root + e.at; {
		case e.link != "":
			h.do(os.Symlink(moved(e.link), at))
		case e.info.IsDir():
			h.do(os.MkdirAll(at, 0o700))
		default:
			h.do(os.WriteFile(at, []byte(moved(string(e.text))), 0o600))
		}
	}
	for _, e := range slices.Backward(held.tree) { // a directory once all in it is there
		if e.link != "" {
			continue
		}
		at := root + e.at
		h.do(os.Chtimes(at, time.Time{}, e.info.ModTime().Add(since)))
		h.do(os.Chmod(at, e.info.Mode().Perm()))
		if e.info.IsDir() && e.info.Mode().Perm()&0o200 == 0 {
			t.Cleanup(func() { _ = os.Chmod(at, 0o700) }) //nolint:gosec // the test's own directory
		}
	}
	return &h
}

// A COPIED HOME READS AS ONE HELD ANEW, in every layout: the same files, links, modes and texts, but
// for the root and the hold's own token, and nothing in it leads to the home it was copied from.
//
// Mutations, each red: leave the root in a copied text or link; copy no mode.
func TestACopiedHomeReadsAsOneHeldAnew(t *testing.T) {
	t.Parallel()
	for _, layout := range placedLayouts {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			argv := []string{"dash"}
			reads := func(h *placedHome) []string {
				token := strings.TrimSpace(readAt(h.held + heldToken))
				if token == "" { // held for the box alone
					token = "no token"
				}
				var all []string
				for _, e := range h.entries() {
					all = append(all, strings.NewReplacer(h.root, "ROOT", token, "TOKEN").Replace(fmt.Sprintf("%s %s %q %q", e.at, e.info.Mode(), e.link, e.text)))
				}
				return all
			}
			copied, anew := newPlacedHome(t, argv, layout), holdPlacedHome(t, argv, layout)
			if got, want := reads(copied), reads(anew); !slices.Equal(got, want) {
				t.Errorf("a copied home reads\n%s\nand one held anew\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			kept, _ := heldHomes.Load("dash, " + layout)
			for _, e := range copied.entries() {
				if from := kept.(*heldHome).home.root; from == copied.root || strings.Contains(e.link+string(e.text), from) { //nolint:errcheck,forcetypeassert // the map holds nothing else
					t.Errorf("%s leads to the home it was copied from: %q %q", e.at, e.link, e.text)
				}
			}
		})
	}
}

// holdPlacedHome holds the file and writes the run's in its place.
func holdPlacedHome(t *testing.T, argv []string, layout string) *placedHome {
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
		h.target, h.own, h.made = h.live, "", true
	default:
		h.target = h.live
	}
	if h.own != "" {
		putAt(t, h.target, h.own)
	}
	h.link, _ = os.Readlink(h.live)
	if h.holds = h.target; layout == "a link leading nowhere" {
		h.holds = h.live
	}
	if _, err := os.Readlink(filepath.Dir(h.live)); err == nil {
		h.dir, err = filepath.EvalSymlinks(filepath.Dir(h.live))
		h.do(err)
	}
	if strings.Contains(layout, "closed") { // held as the run's own copy
		dir := filepath.Dir(h.target)
		h.do(os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	if code, said := h.runs(holdHomeShell(h.live, h.held, "box", "")); code != 0 {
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
	if cmd = soonLock(h.t, cmd); len(cmd) >= 128<<10 { // past one argument: from a file, which a box's shell reads as it does its own
		file := h.t.TempDir() + "/script.sh"
		putAt(h.t, file, cmd)
		cmd = ". " + shellword.Quote(file)
	}
	code, _, said := saidUnder(h.t, h.argv, "", cmd)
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

// soonLock is [hastyLock] breaking one after a single poll: for a lock whose holder is dead or
// stands still, never beside one at work, which a busy machine may hold up longer.
func soonLock(t *testing.T, cmd string) string {
	t.Helper()
	return strings.ReplaceAll(hastyLock(t, cmd), `"$hlb" -ge 4 `, `"$hlb" -ge 1 `)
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
	return map[bool]string{true: "che=1 chl=1; "}[clear] + putBackHome(h.live, h.held, "box", "")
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
	signs, _ := filepath.Glob(h.holds + heldShared + ".d/*")
	for _, at := range append(signs, h.held+heldPlace) {
		if err := os.Chtimes(at, time.Time{}, when); err != nil && !os.IsNotExist(err) {
			h.t.Fatal(err)
		}
	}
}

// aged has all the home holds written before the run's last sign of life, which came before any
// put-back began, as when a run ends: what a put-back writes is newer than both.
func (h *placedHome) aged() {
	h.t.Helper()
	before := time.Now().Add(-time.Minute)
	h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			err = os.Chtimes(at, time.Time{}, before)
		}
		return err
	}))
	h.aliveAt(before.Add(30 * time.Second))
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
// directory that leads elsewhere, or of a link that goes; leave the record; remove a directory in
// the file's place with what is in it.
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
	if away && h.holds != h.target && !strings.Contains(said, "Before the run it was a link to "+h.link) {
		h.t.Errorf("a link that has no place to go back to went unsaid: %q", said)
	}
	if (strings.HasPrefix(change, "pointed at ") || strings.HasPrefix(change, "moved to ")) && !strings.Contains(said, " led to ") {
		h.t.Errorf("a link that is not the home's went unsaid: %q", said)
	}
	for _, at := range kept {
		if !strings.Contains(said, at) {
			h.t.Errorf("%s was set aside unsaid: %q", at, said)
		}
	}
	if change == "a directory in its own place" && !slices.ContainsFunc(slices.Collect(maps.Values(kept)), func(at string) bool { return readAt(at+"/left") == "x" }) {
		h.t.Errorf("what was in the directory is gone, kept is %v; said %q", kept, said)
	}
	leads, _ := filepath.EvalSymlinks(filepath.Dir(h.live)) // "" for one that is gone
	if h.dir != "" && leads != h.dir {
		if !strings.Contains(said, h.live+" no longer leads to ") {
			h.t.Errorf("the home's directory led to %s and leads to %q, unsaid: %q", h.dir, leads, said)
		}
	} else if got, _ := os.Readlink(h.live); got != h.link && !away {
		h.t.Errorf("the home's path leads to %q, want %q as it was; said %q", got, h.link, said)
	}
	h.theirsStands()
	left, _ := filepath.Glob(h.held + "*")
	if !away || !itself {
		beside, _ := filepath.Glob(h.target + ".crewlet*")
		left = append(left, beside...)
	}
	if !away && h.holds != h.target {
		beside, _ := filepath.Glob(h.holds + ".crewlet*")
		left = append(left, beside...)
	}
	for _, at := range left {
		if !strings.Contains(at, heldAside) {
			h.t.Errorf("still held after the put-back: %q", at)
		}
	}
	if _, err := os.Lstat(filepath.Dir(h.live)); h.made && !away && len(kept) == 0 && !errors.Is(err, os.ErrNotExist) {
		h.t.Errorf("the directory the hold made is left: %v", err)
	}
	if change == "nothing done" && said != "" && len(kept) == 0 {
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
// Mutations, each red: remove the run's entry before the link is made; record nothing of what is
// moved aside; remove its own copy before the file is back; remove what stands at the link's path,
// where it is to be moved aside; make a missing file with no mark first, or only by a hard link.
func TestAPutBackKilledAtAnyStepIsFinishedByTheNext(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout, change string
		argv           []string
	}{
		"a file":                        {"a file", "nothing done", []string{"dash"}},
		"a file, its directory again":   {"a file", "its directory made again", []string{"bash"}},
		"a link replaced":               {"a link", "replaced by a file, as sed -i does", []string{"dash"}},
		"a file, its directory gone":    {"a file", "its directory deleted", []string{"busybox", "sh"}},
		"a link, its directory gone":    {"a link", "its directory deleted", []string{"mksh"}},
		"a copy of the run's own":       {"a link into a closed directory", "replaced by a file, as sed -i does", []string{"bash"}},
		"a link leading nowhere":        {"a link leading nowhere", "nothing done", []string{"dash"}},
		"one, its directory gone":       {"a link leading nowhere", "its directory deleted", []string{"busybox", "sh"}},
		"a file that was none":          {"no file", "nothing done", []string{"mksh"}},
		"a file, its directory another": {"a file", "its directory a link by then", []string{"dash"}},
		"a file gone, no hard links":    {"a file", "deleted", []string{"mksh"}},
	} {
		links := map[bool]string{true: noHardLinks}[strings.HasSuffix(name, "no hard links")]
		for _, other := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", then a clear", true: ", then another run"}[other], func(t *testing.T) {
				t.Parallel()
				if other && placedChanges[c.change].away {
					return // the other box's home has no such file
				}
				h, finished := newPlacedHome(t, c.argv, c.layout), map[string]bool{}
				h.opened()
				placedChanges[c.change].does(h)
				h.aged()
				_, stood := os.Lstat(h.live)
				_, shared := os.Lstat(h.holds + heldShared + ".d") // else no other run can know of the hold
				for _, step := range h.steps(links + h.putBack(false)) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					h.entryIsKnown(step.program)
					if _, err := os.Lstat(h.live); h.link != "" && stood == nil && err != nil && len(h.kept()) == 0 {
						t.Fatalf("killed as it started %s, the link's path is missing, and what stood there is not beside it: %v", step.program, err)
					}
					left := h.asLeft() + strings.ReplaceAll(step.said, h.root, "")
					if finished[left] {
						continue // another step left it just so
					}
					finished[left] = true
					if other {
						two := *h
						two.held = h.root + "/two/.crewlet/held.json"
						if code, heard := two.runs(holdHomeShell(h.live, two.held, "two", "")); code != 0 {
							t.Fatalf("killed as it started %s, the other run's hold exited %d saying %q", step.program, code, heard)
						}
						if got := readAt(two.held); shared == nil && c.change == "nothing done" && got != h.own {
							t.Fatalf("killed as it started %s, the other run holds %q for the person's, want %q", step.program, got, h.own)
						}
						putAt(t, h.live, "the other run's\n")
						two.aliveAt(time.Now().Add(time.Minute))
						if code, heard := two.runs(putBackHome(h.live, two.held, "two", "")); code != 0 {
							t.Fatalf("killed as it started %s, the other run's end exited %d saying %q", step.program, code, heard)
						}
					}
					said := step.said + h.over(true)
					// A lock with no hold beside it is the next hold's or look's to break
					// ([heldLockBreak], [dropDeadHold]).
					h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
					h.isBack(placedChanges[c.change].away, c.change, said)
					if links != "" && strings.Contains(said, "changed after the run") {
						t.Errorf("what the put-back itself had written is taken for an edit: %q", said)
					}
					if t.Failed() {
						t.Fatalf("killed as it started %s, which left\n%s", step.program, left)
					}
				}
			})
		}
	}
}

// onceFull is cmd as on a disk full from the nth on of the programs it starts that write: no link
// is made, and a `cp`, or a `cat` into a file, writes one byte and fails. It answers the exit, what
// was said and how many of them it started.
func (h *placedHome) onceFull(cmd string, n int) (int, string, int) {
	h.t.Helper()
	calls := h.t.TempDir()
	numbered := numberedPrograms(h.t, []string{"cat", "cp", "ln"}, calls, "[ $_sn -ge "+strconv.Itoa(n)+" ]", "if [ $n -ge "+strconv.Itoa(n)+" ]; then case $name in "+
		"cp) for at do :; done; printf '{' > \"$at\"; exit 1;; ln) exit 1;; "+
		"cat) if [ -f /proc/self/fd/1 ]; then printf '{'; exit 1; fi;; esac; fi")
	code, _, said := saidUnder(h.t, h.argv, "", numbered+soonLock(h.t, cmd))
	started, err := os.ReadDir(calls)
	h.do(err)
	return code, said, len(started)
}

// A PUT-BACK ON A DISK THAT FILLS UP HALFWAY IS FINISHED ONCE THERE IS ROOM, its beginning of the
// file never taken for the person's edit, nor called one, but kept beside it and named, being perhaps
// their own save ([heldBegun]), nor what it holds of the file moved where the box's end removes it, nor
// the link left a file: wherever the file has to be made, or written where it stands.
//
// Mutations, each red: write a missing file in its place; go by the time of a beginning; set no
// mark; let a copy that found no room go with the box; end with the link not made.
func TestAPutBackOnAFullDiskIsFinishedOnceThereIsRoom(t *testing.T) {
	t.Parallel()
	closed := func(h *placedHome) { h.do(os.Chmod(filepath.Dir(h.target), 0o500)) } //nolint:gosec // the test's own directory
	noHold := func(h *placedHome) {
		beside, _ := filepath.Glob(h.holds + heldShared + "*")
		for _, at := range beside {
			h.do(os.RemoveAll(at))
		}
	}
	edited := func(h *placedHome) { noHold(h); putAt(h.t, h.target, "edited since\n") }
	for name, c := range map[string]struct {
		layout string
		does   func(h *placedHome)
		argv   []string
		edits  bool                // somebody edited the file once the run was dead
		cut    func(h *placedHome) // what happens once the first put-back was cut short
	}{
		"as the run left it":                  {"a file", func(*placedHome) {}, []string{"dash"}, false, nil},
		"its directory gone":                  {"a file", placedChanges["its directory deleted"].does, []string{"busybox", "sh"}, false, nil},
		"its directory made again":            {"a file", placedChanges["its directory made again"].does, []string{"mksh"}, false, nil},
		"the link's directory gone":           {"a link", func(h *placedHome) { h.do(os.RemoveAll(filepath.Dir(h.target))) }, []string{"bash"}, false, nil},
		"a link saved over":                   {"a link", placedChanges["replaced by a file, as sed -i does"].does, []string{"mksh"}, false, nil},
		"in a closed directory":               {"a file in a closed directory", closed, []string{"bash"}, false, nil},
		"its hold gone, a closed directory":   {"a file", func(h *placedHome) { noHold(h); closed(h) }, []string{"dash"}, false, nil},
		"edited since, its hold gone":         {"a file", edited, []string{"dash"}, true, nil},
		"its hold gone once it was cut short": {"a file", func(*placedHome) {}, []string{"bash"}, false, noHold},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for n, steps := 1, 1; n <= steps; n++ {
				h := newPlacedHome(t, c.argv, c.layout)
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.target), 0o700) }) //nolint:gosec // the test's own directory
				h.opened()
				c.does(h)
				h.aged()
				if c.edits {
					h.do(os.Chtimes(h.target, time.Time{}, time.Now()))
				}
				var said, heard string
				_, said, steps = h.onceFull(h.putBack(c.edits), n)
				if c.cut != nil {
					c.cut(h)
				}
				_, heard, _ = h.onceFull(h.putBack(true), 1)
				said += heard + h.over(true) + h.over(true)
				_ = os.Chmod(filepath.Dir(h.target), 0o700) //nolint:gosec // the test's own directory
				want, kept := h.own, h.kept()
				if c.edits {
					want = "edited since\n"
				}
				if got := readAt(h.target); got != want {
					t.Errorf("the person's file holds %q, want %q", got, want)
				}
				for text, at := range kept {
					if !strings.Contains(said, at) || text == h.own && filepath.Dir(at) != filepath.Dir(h.target) || text == "" {
						t.Errorf("%q is kept at %s", text, at)
					}
				}
				if !c.edits && strings.Contains(said, "changed after the run that held it") {
					t.Error("the beginning of the put-back is called somebody's change")
				}
				if _, is := kept[h.own]; is != c.edits {
					t.Errorf("the text from before the run is kept: %v, want %v, in %q", is, c.edits, kept)
				}
				if to, _ := os.Readlink(h.live); to != h.link {
					t.Errorf("the home's path leads to %q, want %q", to, h.link)
				}
				left, _ := filepath.Glob(h.held + "*")
				if left = slices.DeleteFunc(left, func(at string) bool { return strings.Contains(at, heldAside) }); len(left) != 0 {
					t.Errorf("still held once there was room: %q", left)
				}
				if t.Failed() {
					t.Fatalf("full from program %d of %d on; said %q", n, steps, said)
				}
			}
		})
	}
}

// entryIsKnown checks that, as program started, an entry of the run's among the holders had a
// record of the run's beside it that says where, and is whether one stood.
func (h *placedHome) entryIsKnown(program string) bool {
	h.t.Helper()
	entries, err := filepath.Glob(h.holds + heldShared + ".d/*")
	h.do(err)
	if len(entries) != 0 && !strings.Contains(readAt(h.held+heldPlace)+readAt(h.held+heldTarget), h.holds) {
		h.t.Fatalf("killed as it started %s, the entry %q stands and no record of the run's says where", program, entries)
	}
	return len(entries) != 0
}

// A HOLD KILLED AT ANY STEP IS UNDONE BY THE NEXT CLEAR AND HOLD: its records come before its
// entry, so none stands that the clear, which looks where a record says, does not find, and the
// next run holds the person's own and gives it back, nothing left beside it.
//
// Mutation: write the records after the entry.
func TestAHoldKilledAtAnyStepIsUndoneByTheNext(t *testing.T) {
	t.Parallel()
	for layout, argv := range map[string][]string{"a file": {"dash"}, "a link": {"bash"}, "a linked directory": {"busybox", "sh"},
		"no file": {"mksh"}, "no directory": {"dash"}, "a link leading nowhere": {"bash"}} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			h := newPlacedHome(t, argv, layout)
			h.ends()
			stood, finished := false, map[string]bool{}
			for _, step := range h.steps(holdHomeShell(h.live, h.held, "box", "")) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				stood = h.entryIsKnown(step.program) || stood
				if left := h.asLeft(); finished[left] {
					continue
				} else {
					finished[left] = true
				}
				h.over(true)
				if got := readAt(h.live); got != h.own {
					t.Errorf("after the clear the home's path reads %q, want %q", got, h.own)
				}
				if _, err := os.Lstat(filepath.Dir(h.live)); layout == "no directory" && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the directory the hold made is left after the clear: %v", err)
				}
				// What its lock, and a copy with no entry yet, left there is the next hold's to remove.
				if code, said := h.runs(holdHomeShell(h.live, h.held, "box", "")); code != 0 {
					t.Errorf("the next hold exited %d saying %q", code, said)
				}
				putAt(t, h.live, placedRuns)
				h.ends()
				h.backAsItWas()
				if t.Failed() {
					t.Fatalf("killed as it started %s", step.program)
				}
			}
			if !stood {
				t.Error("no step had the entry standing")
			}
		})
	}
}

// A SAVE WITHIN A FIRST HOLD THAT IS THEN KILLED STANDS, OR IS KEPT, OR IS SAID TO BE GONE, at
// whatever step it comes and as soon as the hold's entry stands or as late as its last program: the
// entry is that run's last sign of life, so it is no newer than the hold's own look at the file.
// Not under busybox, whose test compares whole seconds: a save in the lock's own passes for the run's.
//
// Mutation: give the entry the time it is written at.
func TestASaveWithinAHoldThenKilledIsNeverLostUnsaid(t *testing.T) {
	t.Parallel()
	const saved, gone = "{\"theme\":\"saved just now\"}\n", "If you edited it since, that edit is gone"
	for _, shell := range []string{"dash", "bash", "mksh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			stood := 0
			for n := 1; ; n++ {
				h := newPlacedHome(t, []string{shell}, "a file")
				h.over(true)
				steps := h.stepsPast(holdHomeShell(h.live, h.held, "box", ""), n, "printf '%s' "+shellword.Quote(saved)+" > "+h.live+".new && mv -f "+h.live+".new "+h.live)
				if len(steps) == 0 {
					break
				}
				stands := slices.DeleteFunc(steps, func(s homeStep) bool {
					entries, err := filepath.Glob(s.tree + strings.TrimPrefix(h.holds, h.root) + heldShared + ".d/*")
					h.do(err)
					return len(entries) == 0
				})
				if len(stands) == 0 {
					continue
				}
				stood++
				kills := []homeStep{stands[0], stands[len(stands)-1]}
				for _, step := range kills[:min(len(stands), 2)] {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					said := step.said + h.over(true)
					_, kept := h.kept()[saved]
					if !kept && readAt(h.live) != saved && !strings.Contains(said, gone) {
						t.Errorf("saved as program %d started and killed as program %d, %s, did: the file reads %q and nothing says the save is gone: %q",
							n, step.n, step.program, readAt(h.live), said)
					}
				}
			}
			if stood == 0 {
				t.Error("no step had the entry standing")
			}
		})
	}
}

// A RUN WITH NO RECORD OF WHERE THE FILE LAY LOOKS FOR NO HOLD: once its end has put the file
// back or kept it, or with but one record left, the next clear touches nothing at the path the
// home's leads to by then, the second layout, whose entry names the run, standing there. A copy
// still held is kept and named.
//
// Mutations, each red: look for a hold wherever the path leads; look there for the run's token.
func TestAClearLooksForNoHoldWhereNoRecordSaysTheFileLay(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link", "a linked directory"} {
		for _, shared := range []string{"", heldNone} {
			t.Run(layout+", its copy "+heldShared+shared, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					for _, left := range []string{"ended", "no record", "the target", "the token", "the copy"} {
						h := newPlacedHome(t, argv, layout)
						token := readAt(h.held + heldToken)
						h.points(filepath.Dir(h.live), h.theirs)
						putAt(t, h.theirs+"/settings.json"+heldShared+shared, "x")
						putAt(t, h.theirs+"/settings.json"+heldShared+".d/"+token, "a-host\n"+h.held+"\nbox\n")
						h.alive()
						if left == "ended" {
							h.ends()
							h.theirsStands()
						} else {
							keeps := map[string]string{"the target": h.held + heldTarget, "the token": h.held + heldToken, "the copy": h.held}[left]
							records, err := filepath.Glob(h.held + "*")
							h.do(err)
							for _, at := range records {
								if at != keeps {
									h.do(os.Remove(at))
								}
							}
						}
						said := h.over(true)
						h.theirsStands()
						if at, is := h.kept()[h.own]; left == "the copy" && (!is || !strings.Contains(said, at)) {
							t.Errorf("%s left: the copy is kept at %q, want it kept and named; said %q", left, at, said)
						}
						records, _ := filepath.Glob(h.held + "*")
						if records = slices.DeleteFunc(records, func(at string) bool { return strings.Contains(at, heldAside) }); len(records) != 0 {
							t.Errorf("%s left: the records %q stand after the clear", left, records)
						}
						if t.Failed() {
							t.Fatalf("%s left: the clear said %q", left, said)
						}
					}
				})
			})
		}
	}
}

// WITH NO RECORD OF WHERE THE FILE LAY, NOTHING IS WRITTEN OR REMOVED WHERE THE HOME'S PATH LEADS:
// what is held is kept in the run's own directory and named, a file that was none said, whether
// the run ends itself or the next clear does it; and the next look says and does nothing more.
// With one of the two records left, the file goes back where that says. What is theirs is the
// same file throughout.
//
// Mutations, each red: put it back where the path leads by then; make the link there; drop what
// is held; say nothing of a file that was none.
func TestACopyWithNoRecordOfItsPlaceIsKeptAndNamed(t *testing.T) {
	t.Parallel()
	shells, n := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}, 0
	for _, layout := range placedLayouts {
		for _, gone := range [][]string{{heldPlace}, {heldTarget}, {heldToken}, {heldPlace, heldTarget}, {heldPlace, heldTarget, heldToken}} {
			for _, elsewhere := range []string{"its directory", "the file"} {
				for _, clear := range []bool{false, true} {
					argv := shells[n%len(shells)]
					n++
					t.Run(fmt.Sprintf("%s, without %v, %s elsewhere, cleared %v, %s", layout, gone, elsewhere, clear, argv[0]), func(t *testing.T) {
						t.Parallel()
						h := newPlacedHome(t, argv, layout)
						h.opened()
						theirs := h.theirs + "/settings.json"
						h.do(os.Chmod(theirs, 0o640)) //nolint:gosec // a mode no put-back would give it
						was, err := os.Stat(theirs)
						h.do(err)
						for _, record := range gone {
							if err = os.Remove(h.held + record); err != nil && !errors.Is(err, os.ErrNotExist) {
								t.Fatal(err)
							}
						}
						_, place := os.Stat(h.held + heldPlace)
						_, target := os.Stat(h.held + heldTarget)
						if elsewhere == "the file" {
							h.points(h.live, theirs)
						} else {
							h.points(filepath.Dir(h.live), h.theirs)
						}
						h.alive()
						said := h.over(clear)
						h.theirsStands()
						if is, serr := os.Stat(theirs); serr != nil || !os.SameFile(was, is) || is.Mode() != was.Mode() {
							t.Errorf("theirs is another file, or has another mode: %v", serr)
						}
						at, kept := h.kept()[h.own]
						if place != nil && target != nil {
							link, _ := os.Readlink(h.held + heldAside)
							if h.own != "" && !kept || h.own == "" && h.link != link || !strings.Contains(said, h.live+" was not put back") ||
								(h.own != "" || h.link != "") && !strings.Contains(said, h.held+heldAside) {
								t.Errorf("what is held is kept at %q, a link to %q", at, link)
							}
						} else if h.own != "" && readAt(h.target) != h.own && (!kept || !strings.Contains(said, at)) {
							t.Errorf("the person's file holds %q and is kept at %q", readAt(h.target), at)
						}
						left := h.asLeft()
						if again := h.over(true); again != "" || h.asLeft() != left {
							t.Errorf("the next look said %q and left\n%s\nwant nothing said or changed from\n%s", again, h.asLeft(), left)
						}
						if t.Failed() {
							t.Fatalf("it said %q", said)
						}
					})
				}
			}
			n++ // so that each meets every shell
		}
	}
}

// TWO RUNS ON ONE HOME, ITS DIRECTORY DELETED BEFORE THE SECOND STARTS: whichever ends first, the
// person's file is back, or kept and named, once both have ended.
//
// Mutation: hold a file in a directory that is not there as the run's own none.
func TestTheSecondRunsNoneNeverRemovesThePersonsOwn(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, first := range []string{"the first", "the second"} {
			h := newPlacedHome(t, argv, "a file")
			h.do(os.RemoveAll(filepath.Dir(h.live)))
			two := *h
			two.held = h.root + "/two/.crewlet/held.json"
			if code, said := h.runs(holdHomeShell(h.live, two.held, "box", "")); code != 0 {
				t.Fatalf("the second run's hold exited %d saying %q", code, said)
			}
			putAt(t, h.live, "the second run's\n")
			ends := []*placedHome{h, &two}
			if first == "the second" {
				slices.Reverse(ends)
			}
			said := ends[0].ends() + ends[1].ends()
			if at, kept := h.kept()[h.own]; readAt(h.live) != h.own && (!kept || !strings.Contains(said, at)) {
				t.Errorf("%s ended first: the file reads %q, the person's own is kept at %q; said %q", first, readAt(h.live), at, said)
			}
		}
	})
}

// A DIRECTORY A HOLD MADE GOES WITH THE LAST RUN THAT HOLDS THE FILE IN IT, whichever made it and
// whichever ends last, with those made above it and no higher, a run whose box is gone counted
// out by its lease; with anything else in it, it stays.
//
// Mutations, each red: keep the record from the others; leave the directory; remove the one the
// home had; remove it with what is in it.
func TestADirectoryAHoldMadeGoesWithTheLastRun(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, row := range []struct {
			ends  string
			stays string
		}{{"the first, the second", ""}, {"the second, the first", ""}, {"the second", ""}, {"the first, the second", "a harness's own"}} {
			root := t.TempDir()
			h := &placedHome{t: t, argv: argv, root: root, live: root + "/home/.tool/a/b/settings.json", held: root + "/home/.crewlet/held.json"}
			h.target = h.live
			h.do(os.MkdirAll(root+"/home/.tool", 0o700))
			two := *h
			two.held = root + "/two/.crewlet/held.json"
			for _, run := range []*placedHome{h, &two} {
				if code, said := h.runs(holdHomeShell(h.live, run.held, "box", "")); code != 0 {
					t.Fatalf("the hold exited %d saying %q", code, said)
				}
				putAt(t, h.live, "a run's\n")
			}
			if row.stays != "" {
				putAt(t, root+"/home/.tool/a/sessions", row.stays)
			}
			if row.ends == "the second" { // the first run's box is gone
				h.do(os.RemoveAll(filepath.Dir(h.held)))
				first := slices.DeleteFunc(func() []string { all, _ := filepath.Glob(h.live + heldShared + ".d/*"); return all }(),
					func(at string) bool { return strings.HasSuffix(at, readAt(two.held+heldToken)) })
				h.do(os.Chtimes(first[0], time.Time{}, time.Now().Add(-20*time.Minute)))
			}
			for _, run := range strings.Split(row.ends, ", ") {
				map[string]*placedHome{"the first": h, "the second": &two}[run].ends()
			}
			left := []string{}
			h.do(filepath.WalkDir(root+"/home/.tool", func(at string, _ os.DirEntry, err error) error {
				left = append(left, strings.TrimPrefix(at, root+"/home/"))
				return err
			}))
			want := []string{".tool"}
			if row.stays != "" {
				want = []string{".tool", ".tool/a", ".tool/a/sessions"}
			}
			if !slices.Equal(left, want) {
				t.Errorf("%s ended, %q in it: the home holds %q, want %q", row.ends, row.stays, left, want)
			}
		}
	})
}

// NOTHING IS MADE BEHIND A DIRECTORY'S LINK THAT LEADS NOWHERE, a disk not mounted, nor in the
// link's place, by the hold or its end.
//
// Mutation: make the directory the link leads to.
func TestNothingIsMadeBehindALinkThatLeadsNowhere(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		root := t.TempDir()
		h := &placedHome{t: t, argv: argv, root: root, live: root + "/home/.tool/settings.json", held: root + "/home/.crewlet/held.json"}
		linkTo(t, "../disk/tool", filepath.Dir(h.live))
		if code, said := h.runs(holdHomeShell(h.live, h.held, "box", "")); code != 0 {
			t.Fatalf("the hold exited %d saying %q", code, said)
		}
		said := h.over(true)
		if to, _ := os.Readlink(filepath.Dir(h.live)); to != "../disk/tool" || said != "" {
			t.Errorf("the directory leads to %q, and the put-back said %q", to, said)
		}
		if _, err := os.Lstat(root + "/disk"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a directory was made where the link leads: %v", err)
		}
		if left, _ := filepath.Glob(h.held + "*"); len(left) != 0 {
			t.Errorf("still held: %q", left)
		}
	})
}

// ONE CLOSED TO WRITES IN A DIRECTORY CLOSED TO NEW FILES STAYS, AND IS COPIED BY NO CLEAR, its
// hold gone: each says the person's own is still held, and it goes back, what stood there kept
// once, when the file takes writes again.
//
// Mutation: copy what stands there before asking whether it takes a write.
func TestAClosedFileItsHoldGoneIsCopiedOnce(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h := newPlacedHome(t, argv, "a file")
		h.do(os.RemoveAll(h.live + heldShared))
		h.do(os.RemoveAll(h.live + heldShared + ".d"))
		h.alive()
		h.do(os.Chmod(h.live, 0o400))
		h.do(os.Chmod(filepath.Dir(h.live), 0o500))                     //nolint:gosec // the test's own directory
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.live), 0o700) }) //nolint:gosec // the test's own directory
		for range 2 {
			said := h.over(true)
			if kept := h.kept(); len(kept) != 0 || !strings.Contains(said, "read-only") || readAt(h.live) != placedRuns {
				t.Fatalf("the clear said %q, kept %q and left %q, want the file as it stands", said, kept, readAt(h.live))
			}
		}
		h.do(os.Chmod(h.live, 0o600))
		said := h.over(true)
		if kept := h.kept(); len(kept) != 1 || !strings.Contains(said, kept[placedRuns]) || readAt(h.live) != h.own {
			t.Errorf("once it takes writes the clear said %q, kept %q and left %q", said, kept, readAt(h.live))
		}
	})
}

// A HOLD WHOSE RUN LOST EVERY RECORD IS GIVEN BACK ONCE ITS LEASE LAPSED: the run's clear
// leaves it as it stands, and the next look or hold of the file gives the person's own back.
//
// Mutation: have the clear drop the entry it finds by the path, or the copy with it.
func TestAHoldWithNoRecordLeftIsGivenBackOnceItsLeaseLapsed(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link", "a linked directory"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				for _, by := range []string{"a look", "a hold"} {
					h := newPlacedHome(t, argv, layout)
					h.do(os.RemoveAll(filepath.Dir(h.held)))
					h.over(true)
					if got := readAt(h.holds + heldShared); got != h.own {
						t.Fatalf("the clear with no record left the copy %q, want %q held", got, h.own)
					}
					h.do(os.Chtimes(h.target, time.Time{}, time.Now().Add(-20*time.Minute)))
					h.aliveAt(time.Now().Add(-10 * time.Minute))
					if by == "a look" {
						if code, said := h.runs(dropDeadHold(shellword.Quote(h.live), "")); code != 0 {
							t.Fatalf("the look exited %d saying %q", code, said)
						}
					} else {
						if code, said := h.runs(holdHomeShell(h.live, h.held, "box", "")); code != 0 {
							t.Fatalf("the hold exited %d saying %q", code, said)
						}
						h.ends()
					}
					h.backAsItWas()
				}
			})
		})
	}
}

// homePrograms are the programs a hold and a put-back start.
var homePrograms = strings.Fields("cat chmod cksum cp ln ls mkdir mv od readlink rm rmdir stat touch tr uname")

// numberedPrograms begins a script in which each program named takes the first number n nobody has,
// by a file of that name in at, and runs body before it goes on as itself, name, body meeting no
// stand-in on PATH. THE SCRIPT'S OWN SHELL TAKES THE NUMBER, and starts nothing more where when, a
// test of "$_sn", says that body has nothing to do: a case runs a script once for each program it
// starts. A pipe starts two at once, so the number is taken in one step, looked for from the last
// one noted. That one may be behind, and read as the other writes it, 99 becoming 100, it can be 900:
// one nobody has taken counts for nothing. A name reached past its function takes its number itself.
func numberedPrograms(t *testing.T, names []string, at, when, body string) string {
	t.Helper()
	dir := t.TempDir()
	one, last := dir+"/stand-in", dir+"/last"
	bin := dir + "/bin"
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, one, []byte("#!/bin/sh\nPATH="+shellword.Quote(os.Getenv("PATH"))+"\nname=${0##*/} n=${numbered-}; unset numbered\n"+
		"if [ -z \"$n\" ]; then n=1; set -C; until { printf '' > "+at+"/$n; } 2> /dev/null || [ $n -gt 9999 ]; do n=$((n+1)); done; set +C; fi\n"+
		body+"\nexec \"$name\" \"$@\"\n"), 0o700)
	script := "PATH=" + shellword.Quote(bin) + `:"$PATH"; _snum() { _sn=; { read -r _sn < ` + last + ` || :; } 2> /dev/null; ` +
		`case $_sn in ''|*[!0-9]*) _sn=1;; esac; [ -e ` + at + `/$_sn ] || _sn=1; case $- in *C*) _sc=;; *) _sc=1; set -C;; esac; ` +
		`until { true > ` + at + `/$_sn; } 2> /dev/null || [ $_sn -gt 9999 ]; do _sn=$((_sn+1)); done; ` +
		`echo $_sn >| ` + last + `; [ -z "$_sc" ] || set +C; ` + when + `; }; `
	for _, name := range names {
		if err := os.Symlink(one, bin+"/"+name); err != nil {
			t.Fatal(err)
		}
		itself, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		script += name + "() { if _snum; then numbered=$_sn " + bin + "/" + name + ` "$@"; else ` + itself + ` "$@"; fi; }; `
	}
	return script
}

// homeStep is what a script had left, and said, as it started program, its nth: what a kill there leaves.
type homeStep struct {
	n                   int
	program, tree, said string
}

// steps runs cmd once, to its end, and is what a kill at each program it starts would leave:
// the home's root as it stood then, copied whole. One run a step, killed there, would start
// every program before it again. TWO KILLS THAT LEAVE THE SAME ARE ONE STEP, the first's, its program
// naming both's: nearly half the programs only read, and what follows would only run again ([treeState]).
func (h *placedHome) steps(cmd string) []homeStep {
	h.t.Helper()
	all := h.stepsPast(cmd, 1, ":")
	if len(all) < 5 {
		h.t.Fatalf("the script started %d programs, too few to be stood in for", len(all))
	}
	var steps []homeStep
	first := map[string]int{}
	for _, step := range all {
		state := step.said + "\n" + treeState(h.t, step.tree)
		if at, again := first[state]; again {
			steps[at].program += ", " + step.program
			continue
		}
		first[state] = len(steps)
		steps = append(steps, step)
	}
	return steps
}

// treeState is all a script can find below tree, a copy of the home's root: each path with its mode, its time,
// what it holds or leads to, and the first path that is the same file. A mark names its file by that path here
// ([marksCopied]), since the file's number is another in every copy.
func treeState(t *testing.T, tree string) string {
	t.Helper()
	first := map[string]string{}
	number := func(info os.FileInfo) string { return strconv.FormatUint(info.Sys().(*syscall.Stat_t).Ino, 10) }
	walk := func(each func(at string, info os.FileInfo) error) {
		if err := filepath.WalkDir(tree, func(at string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return each(at, info)
		}); err != nil {
			t.Fatal(err)
		}
	}
	walk(func(at string, info os.FileInfo) error {
		if first[number(info)] == "" {
			first[number(info)] = strings.TrimPrefix(at, tree) + "/"
		}
		return nil
	})
	var state strings.Builder
	walk(func(at string, info os.FileInfo) error {
		var raw []byte
		var to string
		var err error
		switch {
		case info.Mode().IsRegular():
			raw, err = os.ReadFile(at) //nolint:gosec // the test's own directory
		case info.Mode()&os.ModeSymlink != 0:
			to, err = os.Readlink(at)
		}
		holds := string(raw)
		if strings.HasSuffix(at, heldBegun) || strings.HasSuffix(at, heldGave) {
			was, of, marked := strings.Cut(strings.TrimSpace(holds), ":")
			if !marked {
				was, of = "", was
			}
			if path := first[of]; path != "" {
				holds = was + ":" + path
			}
		}
		fmt.Fprintf(&state, "%s %v %d %q %q %q\n", strings.TrimPrefix(at, tree), info.Mode(), info.ModTime().UnixNano(), first[number(info)], holds, to)
		return err
	})
	return state.String()
}

// stepsPast is [placedHome.steps] from the nth program on, in their order, other run whole right
// before that one; none where cmd starts fewer. THE LATER ONES WAIT FOR OTHER'S END: the programs of
// a pipe start side by side, and a copy made meanwhile would miss a file other moves.
func (h *placedHome) stepsPast(cmd string, n int, other string) []homeStep {
	h.t.Helper()
	trees, from := h.t.TempDir(), strconv.Itoa(n)
	heard := trees + "/said"
	over := trees + "/over"
	numbered := numberedPrograms(h.t, homePrograms, h.t.TempDir(), "[ $_sn -ge "+from+" ]", "if [ $n -ge "+from+" ]; then "+
		"if [ $n = "+from+" ]; then "+other+"; : > "+over+"; else i=0; until [ -e "+over+" ] || [ $i -ge 12000 ]; do sleep 0.01; i=$((i+1)); done; "+
		"[ -e "+over+" ] || echo \"$n, the first never ran\" >> "+trees+"/uncopied; fi; "+
		"cp "+heard+" "+trees+"/$n.said && cp -a "+h.root+" "+trees+"/$n.$name || echo $n >> "+trees+"/uncopied; "+marksCopied(h.root, trees+"/$n.$name")+"fi")
	said, err := os.Create(heard) //nolint:gosec // the test's own directory
	h.do(err)
	c := exec.CommandContext(h.t.Context(), h.argv[0], append(h.argv[1:len(h.argv):len(h.argv)], "-c", numbered+cmd)...) //nolint:gosec // the case's own shell
	c.Dir, c.Stderr = h.root, said
	c.Env = append(os.Environ(), "WRITES=stepped") // [writesCut], where cmd says nothing else
	err = errors.Join(c.Run(), said.Close())
	if missed := readAt(trees + "/uncopied"); err != nil || missed != "" {
		h.t.Fatalf("the script ended %v, not copied as programs %q started; it said %q", err, missed, readAt(heard))
	}
	entries, err := os.ReadDir(trees)
	h.do(err)
	var steps []homeStep
	for _, e := range entries {
		if of, name, _ := strings.Cut(e.Name(), "."); e.IsDir() {
			number, err := strconv.Atoi(of)
			h.do(err)
			steps = append(steps, homeStep{number, name, trees + "/" + e.Name(), readAt(trees + "/" + of + ".said")})
		}
	}
	slices.SortFunc(steps, func(a, b homeStep) int { return a.n - b.n })
	return steps
}

// marksCopied is the shell having each mark of a write in copied, a copy of root, name the copy of the file it
// names in root ([heldBegun], [heldGave]): a file copied has another number.
func marksCopied(root, copied string) string {
	return `for m in $(find ` + copied + ` -name '*` + heldBegun + `' -o -name '*` + heldGave + `'); do was=$(cat "$m"); i=${was#*:}; f=; [ -z "$i" ] || f=$(find ` + root + ` -inum "$i" 2> /dev/null); ` +
		`[ -z "$f" ] || { i=$(ls -di "` + copied + `${f#` + root + `}"); case $was in *:*) was=${was%%:*}:;; *) was=;; esac; printf '%s' "$was${i%% *}" > "$m"; }; done; `
}

// programs is each program cmd starts, its name and arguments, by their numbers.
func (h *placedHome) programs(cmd string) []string {
	h.t.Helper()
	at := h.t.TempDir()
	h.runs(numberedPrograms(h.t, homePrograms, h.t.TempDir(), ":", `printf '%s' "$name $*" > `+at+"/$n") + cmd)
	entries, err := os.ReadDir(at)
	h.do(err)
	started := make([]string, len(entries))
	for i := range started {
		started[i] = readAt(at + "/" + strconv.Itoa(i+1))
	}
	return started
}

// asLeft is every path below the home's root with its mode and what it holds or leads to, a
// token's name, a file's number and the root's own the same in each.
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
	numbered := regexp.MustCompile(`((?:`+regexp.QuoteMeta(heldBegun)+`|`+regexp.QuoteMeta(heldGave)+`) \S+ "" "(?:1?:)?)[0-9]+"`).ReplaceAllString(left.String(), `${1}NUMBER"`)
	return regexp.MustCompile(`[0-9a-f]{16,}`).ReplaceAllString(strings.ReplaceAll(numbered, h.root, ""), "TOKEN")
}

// WHAT A CLEAR FINDS WHERE THE LINK LAY IS NEVER DELETED, whatever its time, nor a directory in the
// file's place: it is set aside and named, but where it reads as the person's own. A file whose
// hold is gone goes by its time: later than the run was last seen alive, it stays, the text from
// before the run set aside in its place; else it is set aside.
//
// Mutations, each red: go by the time of what stands where the link lay; delete it; take every
// file for the run's; take every one for the person's; take one made in the moment of the last
// sign of life for the run's; write over a name already set aside; delete the directory.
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
		"an older one at the link's path":               {"a link", false, time.Hour, placedOwn, later},
		"a directory at the link's path":                {"a link", false, time.Hour, placedOwn, "a directory"},
		"a directory in the file's place":               {"a file", false, time.Hour, placedOwn, "a directory"},
		"the person's own at the link's path":           {"a link", false, time.Hour, placedOwn, ""},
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
				switch {
				case c.keptAside == "a directory":
					putAt(t, h.live+"/inside", later)
				case name == "the person's own at the link's path":
					putAt(t, h.live, h.own)
				default:
					putAt(t, h.live, later)
				}
				putAt(t, h.live+heldAside, "an earlier one\n")
				if h.target != h.live { // written through the link before that went
					h.do(os.WriteFile(h.target, []byte(h.own), 0o600))
				}
				if c.gone {
					h.do(os.RemoveAll(h.holds + heldShared + ".d"))
					h.do(os.RemoveAll(h.holds + heldShared))
					h.do(os.RemoveAll(h.holds + heldShared + heldNone))
				}
				seen := time.Now().Truncate(time.Second)
				h.aliveAt(seen)
				h.do(os.Chtimes(h.live, time.Time{}, seen.Add(-c.before)))
				said := h.over(true)
				if got := readAt(h.live); got != c.stands {
					t.Errorf("the path reads %q, want %q; said %q", got, c.stands, said)
				}
				kept := h.kept()
				if at := h.live + heldAside + ".1"; c.keptAside == "a directory" && readAt(at+"/inside") == later {
					kept = map[string]string{c.keptAside: at, "an earlier one\n": h.live + heldAside}
				}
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

// A FILE SET ASIDE IS FOR ITS OWNER ALONE TO READ, however open the one it was, each way one is, and a second name the
// same file has elsewhere keeps its mode.
//
// Mutations, each red: close it on no one of those ways; close the file itself whatever names it has.
func TestAFileSetAsideIsItsOwnersAlone(t *testing.T) {
	t.Parallel()
	const later = "the person's, later\n"
	unheld := func(h *placedHome) {
		for _, end := range []string{"", heldNone, ".d"} {
			h.do(os.RemoveAll(h.holds + heldShared + end))
		}
	}
	// saved is a file with text, open to all, written before or after the run was last seen alive.
	saved := func(h *placedHome, text string, after time.Duration) {
		putAt(h.t, h.live, text)
		h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // the mode the case is about
		seen := time.Now().Truncate(time.Second)
		h.aliveAt(seen)
		h.do(os.Chtimes(h.live, time.Time{}, seen.Add(after)))
	}
	closed := func(h *placedHome) {
		dir := filepath.Dir(h.live)
		h.do(os.Chmod(dir, 0o500))                       //nolint:gosec // the test's own directory
		h.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // the test's own directory
	}
	for name, c := range map[string]struct {
		layout, kept string
		does         func(h *placedHome)
	}{
		"what the run left": {"a file", placedRuns, func(h *placedHome) { unheld(h); saved(h, placedRuns, -5*time.Second) }},
		"what the run left, the directory closed": {"a file", placedRuns, func(h *placedHome) {
			unheld(h)
			saved(h, placedRuns, -5*time.Second)
			closed(h)
		}},
		"the text from before the run": {"a file", placedOwn, func(h *placedHome) { unheld(h); saved(h, later, 5*time.Second) }},
		"the text from before the run, the directory closed": {"a file", placedOwn, func(h *placedHome) {
			unheld(h)
			saved(h, later, 5*time.Second)
			closed(h)
		}},
		"a copy with no record of its place": {"a file", placedOwn, func(h *placedHome) {
			records, err := filepath.Glob(h.held + ".*")
			h.do(err)
			for _, at := range records {
				h.do(os.Remove(at))
			}
		}},
		"what stands where the link lay": {"a link", later, func(h *placedHome) {
			h.do(os.Remove(h.live))
			saved(h, later, 5*time.Second)
		}},
		"what a put-back cut short had moved": {"a file", later, func(h *placedHome) {
			putAt(h.t, h.live+heldAside, later)
			putAt(h.t, h.held+heldMoved, h.live+"\n"+h.live+heldAside+"\n")
		}},
		"a piece of a put-back cut short": {"a file", placedOwn[:5], func(h *placedHome) {
			putAt(h.t, h.live, placedOwn[:5])
			putAt(h.t, h.held+heldBegun, ":"+inodeOf(h.t, h.live))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				for _, twice := range []bool{false, true} {
					h := newPlacedHome(t, argv, c.layout)
					h.aged()
					c.does(h)
					second := t.TempDir() + "/second"
					for _, at := range []string{h.held, h.live, h.live + heldAside} {
						if is, err := os.Lstat(at); err == nil && is.Mode().IsRegular() {
							h.do(os.Chmod(at, 0o644)) //nolint:gosec // the mode the case is about
							if twice && readAt(at) == c.kept {
								_ = os.Remove(second)
								h.do(os.Link(at, second))
							}
						}
					}
					said, kept := h.over(true), h.kept()
					at := kept[c.kept]
					if at == "" || !strings.Contains(said, at) {
						t.Fatalf("kept is %q, want %q kept and named; said %q", kept, c.kept, said)
					}
					if is, err := os.Stat(at); err != nil || is.Mode().Perm() != 0o600 {
						t.Errorf("%s has the mode %v (%v), want it its owner's alone", at, is.Mode(), err)
					}
					stands, _ := os.Stat(h.live)
					// A piece is written over where it stands, so its other name is the home's file still.
					if is, err := os.Stat(second); twice && (err != nil || is.Mode().Perm() != 0o644) && !os.SameFile(is, stands) {
						t.Errorf("the second name of the file set aside is %v (%v), want its mode kept; said %q", is, err, said)
					}
				}
			})
		})
	}
}

// A FILE SET ASIDE THAT HAS A SECOND NAME IS CLOSED THOUGH ITS COPY ISN'T MADE WHOLE: cut short by an error it is closed itself, and
// killed anywhere it is by the next end. Neither leaves half a copy.
//
// Mutations, each red: leave the copy where it can't be made whole; leave the file open there.
func TestAFileSetAsideIsClosedThoughItsCopyIsCutShort(t *testing.T) {
	t.Parallel()
	const later = "the person's, later\n"
	open := func(t *testing.T, argv []string) *placedHome {
		h := newPlacedHome(t, argv, "a link")
		h.aged()
		h.do(os.Remove(h.live))
		putAt(t, h.live, later)
		seen := time.Now().Truncate(time.Second)
		h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // the mode the case is about
		h.aliveAt(seen)
		h.do(os.Chtimes(h.live, time.Time{}, seen.Add(5*time.Second)))
		h.do(os.Link(h.live, h.root+"/second"))
		return h
	}
	closed := func(t *testing.T, h *placedHome, when, said string) {
		t.Helper()
		kept := h.kept()
		at := kept[later]
		if at == "" || len(kept) != 1 {
			t.Errorf("%s: set aside is %q, want %q alone; said %q", when, kept, later, said)
			return
		}
		if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %s has the mode %v (%v), want it its owner's alone", when, at, info.Mode(), err)
		}
	}
	t.Run("by an error", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			h := open(t, argv)
			said := h.runsWhole(`cp() { case $2 in *.new) printf the > "$2"; : > ` + h.root + `/cut; return 1;; esac; command cp "$@"; }; ` + h.putBack(true))
			if _, err := os.Lstat(h.root + "/cut"); err != nil {
				t.Fatal("no copy was begun")
			}
			closed(t, h, "cut short", said)
		})
	})
	t.Run("by a kill", func(t *testing.T) {
		t.Parallel()
		h := open(t, []string{"dash"})
		back := h.putBack(true)
		for _, step := range h.steps(back) {
			h.do(os.RemoveAll(h.root))
			h.do(os.Rename(step.tree, h.root))
			locks, err := filepath.Glob(h.root + "/*/*" + heldShared + ".lock")
			h.do(err)
			for _, lock := range locks {
				h.do(os.RemoveAll(lock))
			}
			closed(t, h, fmt.Sprintf("killed at program %d, %s", step.n, step.program), h.runsWhole(back))
		}
	})
}

// ONLY A FILE SET ASIDE IS CLOSED TO OTHERS: one that goes back to its place has the mode it had there, where a
// put-back could not set it aside after all, or stopped as it gave one back.
//
// Mutations, each red: close the held copy before it is moved; name the second name of a file given back.
func TestAFileGivenBackKeepsItsMode(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(h *placedHome){
		"not set aside after all": func(h *placedHome) {
			dir, holds := filepath.Dir(h.live), filepath.Dir(h.held)
			h.do(os.RemoveAll(dir))
			putAt(h.t, dir, "a file in its place\n")
			h.do(os.Chmod(holds, 0o500)) //nolint:gosec // the test's own directory
			code, said := h.runs(h.putBack(false))
			h.do(os.Chmod(holds, 0o700)) //nolint:gosec // the test's own directory
			if code == 0 {
				h.t.Fatalf("the put-back into a closed directory passed, saying %q", said)
			}
			h.do(os.Remove(dir))
			h.do(os.MkdirAll(dir, 0o700))
		},
		"given back by a link": func(h *placedHome) {
			h.do(os.Link(h.live, h.live+heldAside))
			putAt(h.t, h.held+heldMoved, h.live+"\n"+h.live+heldAside+"\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: argv, root: root, own: placedOwn, live: root + "/home/.tool/settings.json", held: root + "/box/held.json"}
				h.target, h.holds = h.live, h.live
				putAt(t, h.live, placedOwn)
				h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // the mode the case is about
				h.runsWhole(holdHomeShell(h.live, h.held, "box", ""))
				does(h)
				said := h.over(true)
				if is, err := os.Stat(h.live); err != nil || is.Mode().Perm() != 0o644 || readAt(h.live) != placedOwn {
					t.Errorf("%s is %q with the mode %v (%v), want it as it was; said %q", h.live, readAt(h.live), is, err, said)
				}
				if kept := h.kept(); len(kept) != 0 {
					t.Errorf("kept is %q beside the file given back; said %q", kept, said)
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
				for _, why := range []string{"closed", "closed, its record lost", "the link's own closed, its record lost"} {
					h := newPlacedHome(t, argv, layout)
					dir := filepath.Dir(h.target)
					if strings.HasPrefix(why, "the link's") {
						if layout != "a link" {
							continue
						}
						dir = filepath.Dir(h.live)
					}
					if why != "closed" {
						if readAt(h.held+heldTarget) == "" {
							continue // nothing says then where to look
						}
						h.do(os.Remove(h.held + heldPlace))
					}
					h.do(os.Chmod(dir, 0))
					t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // the test's own directory
					if said := h.over(true); !strings.Contains(said, h.live+" was not put back") || !strings.Contains(said, "cannot be looked into") {
						t.Errorf("%s: the put-back said %q, want the directory it cannot look into", why, said)
					}
					h.do(os.Chmod(dir, 0o700)) //nolint:gosec // the test's own directory
					h.isBack(false, "", h.ends())
					if got := readAt(h.live); got != h.own {
						t.Errorf("%s: once open the home's path reads %q, want %q", why, got, h.own)
					}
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
				code, said := h.runs(without + dropDeadHold(shellword.Quote(h.live), ""))
				if got := readAt(h.target); code != 0 || got != h.own {
					t.Errorf("a dead run's: the look exited %d saying %q, the file reads %q, want %q", code, said, got, h.own)
				}
			})
		})
	}
}

// THE LOOK FOR A DEAD RUN'S HOLD FINDS IT WHERE THE LINK ENDS, the file there gone too, whatever
// `readlink -f` names then ([homeTarget]).
//
// Mutation: ask `readlink -f` for an end that is missing.
func TestADeadRunsHoldIsFoundWhereALinkLeadingNowhereEnds(t *testing.T) {
	t.Parallel()
	for by, named := range endsNamed {
		t.Run("a link"+by, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, "a link")
				h.aliveAt(time.Now().Add(-10 * time.Minute))
				h.do(os.RemoveAll(filepath.Dir(h.held)))
				h.do(os.Remove(h.target))
				code, said := h.runs(named + dropDeadHold(shellword.Quote(h.live), ""))
				if got := readAt(h.target); code != 0 || got != h.own {
					t.Errorf("the look exited %d saying %q, the file reads %q, want %q", code, said, got, h.own)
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
			strings.Join(h.argv, " ")+" -c "+shellword.Quote(hastyLock(t, h.putBack(false)))+"; }\n"), 0o700)
		two := *h
		two.held = h.root + "/two/.crewlet/held.json"
		if code, _, said := saidUnder(t, argv, bin, hastyLock(t, holdHomeShell(h.live, two.held, "two", ""))); code != 0 {
			t.Fatalf("the hold exited %d saying %q", code, said)
		}
		if got := readAt(two.held); got != placedOwn {
			t.Errorf("the second run holds %q, want the person's own", got)
		}
		putAt(t, h.live, "the other run's\n")
		if code, said := two.runs(putBackHome(h.live, two.held, "two", "")); code != 0 {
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

// A FILE GOES BACK WITH THE TIME AND THE MODE IT HAD, and nothing of it is open to others on the
// way there, wherever it is copied or written.
//
// Mutations, each red: leave it the time of the put-back; copy it with the mode of any new file;
// write it into the run's before that has its mode.
func TestAFileGoesBackWithItsTimeAndIsOpenToNobodyOnTheWay(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link", "a file in a closed directory"} {
		for _, change := range []string{"nothing done", "its directory deleted", "its directory made again"} {
			t.Run(layout+", "+change, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h := newPlacedHome(t, argv, layout)
					h.ends()
					taken := time.Now().Add(-40 * 24 * time.Hour).Truncate(time.Second)
					h.do(os.Chmod(h.target, 0o600))
					h.do(os.Chtimes(h.target, taken, taken))
					look := func(steps []homeStep) {
						for _, step := range steps {
							h.do(filepath.WalkDir(step.tree, func(at string, d os.DirEntry, err error) error {
								if err == nil && d.IsDir() {
									return os.Chmod(at, 0o700) //nolint:gosec // the copy's own, for its removal
								}
								if err != nil || !d.Type().IsRegular() {
									return err
								}
								text := readAt(at)
								info, err := d.Info()
								if err == nil && text != "" && strings.HasPrefix(h.own, text) && info.Mode().Perm()&0o077 != 0 {
									t.Errorf("as it started %s, %s was open to others: %v", step.program, strings.TrimPrefix(at, step.tree), info.Mode())
								}
								return err
							}))
						}
					}
					look(h.steps(holdHomeShell(h.live, h.held, "box", "")))
					h.opened()
					putAt(t, h.live, placedRuns)
					h.do(os.Chmod(h.target, 0o644)) //nolint:gosec // as open as a run may leave it
					placedChanges[change].does(h)
					h.alive()
					look(h.steps(h.putBack(false)))
					info, err := os.Stat(h.target)
					h.do(err)
					if got := readAt(h.target); got != h.own || info.Mode().Perm() != 0o600 || info.ModTime().Unix() != taken.Unix() {
						t.Errorf("the file is back as %q, %v, of %v, want %q, 0600, of %v", got, info.Mode(), info.ModTime(), h.own, taken)
					}
				})
			})
		}
	}
}

// AN EDIT MADE SINCE THE RUN DIED IS SAID TO BE GONE, too, where the run held a copy of its own,
// and the run's own text goes unsaid.
//
// Mutation: ask for the time only beside a shared hold.
func TestAnEditOfAFileHeldAsTheRunsOwnIsSaid(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, edited := range []bool{false, true} {
			h := newPlacedHome(t, argv, "a file in a closed directory")
			h.aged()
			if edited {
				h.do(os.WriteFile(h.live, []byte("edited since\n"), 0o600))
			}
			said := h.over(true)
			if got := readAt(h.live); got != h.own || strings.Contains(said, "that edit is gone") != edited {
				t.Errorf("edited %v: the file holds %q; said %q", edited, got, said)
			}
		}
	})
}

// A HOLD THAT CAN'T BE MADE SAYS WHAT TO DO ABOUT IT, naming the path, and leaves the home as it
// was: a line break in the path or where it leads, no room for its record, a directory where
// another run's copy stands.
//
// Mutations, each red: hold a path with a line break in it; say only what the shell says.
func TestAHoldThatCannotBeMadeSaysWhy(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for name, row := range map[string]struct {
			does func(h *placedHome)
			says string
		}{
			"a line break where its link leads": {func(h *placedHome) { linkTo(t, "../../dotfiles/tool.json\n", h.live) }, "holds a line break"},
			"a line break in a directory's name": {func(h *placedHome) {
				putAt(t, h.root+"/dot\nfiles/settings.json", h.own)
				linkTo(t, "../dot\nfiles", filepath.Dir(h.live))
			}, "holds a line break"},
			"no record of its place": {func(h *placedHome) { putAt(t, h.live, h.own); putAt(t, h.held+heldPlace+"/in", "x") }, heldPlace + " could not be written"},
			"a directory at the shared copy": {func(h *placedHome) {
				putAt(t, h.live, h.own)
				putAt(t, h.live+heldShared+"/in", "x")
				putAt(t, h.live+heldShared+".d/another", "a-host\n/another/held.json\nanother\n")
			}, "Remove that once no run uses"},
		} {
			h := &placedHome{t: t, argv: argv, root: t.TempDir(), own: placedOwn}
			h.live, h.held = h.root+"/home/.tool/settings.json", h.root+"/home/.crewlet/held.json"
			row.does(h)
			was := readAt(h.live)
			code, said := h.runs(holdHomeShell(h.live, h.held, "box", ""))
			if code == 0 || !strings.Contains(said, row.says) || !strings.Contains(said, h.live) && !strings.Contains(said, h.held) {
				t.Errorf("%s: the hold exited %d saying %q, want it to say %q", name, code, said, row.says)
			}
			if _, err := os.Lstat(h.held); !errors.Is(err, os.ErrNotExist) || readAt(h.live) != was {
				t.Errorf("%s: held all the same (%v), the path reads %q", name, err, readAt(h.live))
			}
		}
	})
}

// A HOLD OR A PUT-BACK THAT STOOD STILL WHILE ANOTHER RUN CAME AND WENT, whatever step it stood at
// and its lock broken from under it, leaves the person's file as it was once it has ended: it
// goes on only while the lock is its own.
//
// Mutation: take the entry away without asking for the lock.
func TestARunThatStoodStillLeavesThePersonsFile(t *testing.T) {
	t.Parallel()
	for name, layout := range map[string]string{"a hold": "a file", "a put-back": "a file",
		"a hold of a link": "a link in a linked directory", "a put-back of a link": "a link in a linked directory"} {
		stood := strings.TrimSuffix(name, " of a link")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
			for n, steps := 1, 1; n <= steps; n++ {
				argv := shells[n%len(shells)]
				h := newPlacedHome(t, argv, layout)
				h.ends()
				hold, back := holdHomeShell(h.live, h.held, "box", ""), h.putBack(false)
				two := h.root + "/two/.crewlet/held.json"
				other := "( " + soonLock(t, holdHomeShell(h.live, two, "two", "")) + " ) > /dev/null && printf 'the other run' > " + h.live + " && " +
					soonLock(t, putBackHome(h.live, two, "two", ""))
				cmd := hold
				if stood == "a put-back" {
					if code, said := h.runs(hold); code != 0 {
						t.Fatalf("the hold exited %d saying %q", code, said)
					}
					putAt(t, h.live, placedRuns)
					cmd = back
				}
				codes, said, started := whileAt(t, argv, n, cmd, other, false)
				if steps = started; n > steps {
					break // the two did not meet
				}
				if codes[1] != 0 {
					t.Fatalf("met at program %d of %d, the other run exited %d saying %q", n, steps, codes[1], said[1])
				}
				if stood == "a hold" && codes[0] == 0 {
					putAt(t, h.live, placedRuns)
				}
				all := said[0] + said[1] + h.ends()
				if at, kept := h.kept()[h.own]; readAt(h.live) != h.own && (!kept || !strings.Contains(all, at)) {
					t.Fatalf("met at program %d of %d, exited %d: the file holds %q; said %q", n, steps, codes[0], readAt(h.live), all)
				}
				if left := h.over(true); left != "" {
					t.Fatalf("met at program %d of %d: the next look said %q", n, steps, left)
				}
			}
		})
	}
}

// A PUT-BACK THAT STOOD STILL LEAVES THE SHARED COPY TO THE RUN AT WORK by then, whatever step it
// stood at and its lock broken from under it: a third run would take that run's text for the
// person's own where the copy is gone. One step is past help, that of the removal itself, its
// look at the lock just behind it ([heldLock]): then, and at the removal of its entry, the next
// clear may leave the other run's text in the file, the person's own beside it and named. The step
// is known by its program, which no shell starts twice: its number is not the same in each.
//
// Mutations, each red: remove the shared copy without asking for the lock; remove it twice.
func TestAPutBackThatStoodStillLeavesTheCopyOfARunAtWork(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link in a linked directory"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
			for _, argv := range shells {
				h, removals := newPlacedHome(t, argv, layout), 0
				for _, step := range h.programs(h.putBack(false)) {
					if step == "rm -rf -- "+h.holds+heldShared {
						removals++
					}
				}
				if removals != 1 {
					t.Errorf("%s removes the shared copy %d times, want once", argv[0], removals)
				}
			}
			for n, steps := 1, 1; n <= steps; n++ {
				argv := shells[n%len(shells)]
				h := newPlacedHome(t, argv, layout)
				two := h.root + "/two/.crewlet/held.json"
				other := "( " + soonLock(t, holdHomeShell(h.live, two, "two", "")) +
					" ) > /dev/null && printf 'the other run' > " + h.live
				codes, said, started, program := whileNamed(t, argv, n, h.putBack(false), other, false, false)
				if steps = started; n > steps {
					break // the two did not meet
				}
				copied := program == "rm -rf -- "+h.holds+heldShared
				if got := readAt(h.holds + heldShared); got == "" && !copied {
					t.Errorf("met at program %d of %d, %s: the copy beside the other run's file is gone", n, steps, program)
				} else if got == "" {
					t.Logf("met at program %d of %d, the removal itself: the copy is gone", n, steps)
				} else if got != h.own {
					t.Fatalf("met at program %d of %d: the copy beside the other run's file reads %q; said %q", n, steps, got, said)
				}
				if codes[1] != 0 {
					t.Fatalf("met at program %d of %d, the other's hold exited %d saying %q", n, steps, codes[1], said[1])
				}
				code, last := h.runs(putBackHome(h.live, two, "two", ""))
				last += h.over(true)
				if entry := strings.HasPrefix(program, "rm -f "+h.holds+heldShared+".d/"); readAt(h.live) != h.own && !copied && !entry {
					t.Errorf("met at program %d of %d, %s: the person's own is not in the file; said %q", n, steps, program, last)
				}
				if at, kept := h.kept()[h.own]; code != 0 || readAt(h.live) != h.own && (!kept || !strings.Contains(last, at)) {
					t.Fatalf("met at program %d of %d: after both ends (%d) the file holds %q; said %q", n, steps, code, readAt(h.live), last)
				}
			}
		})
	}
}

// A SHARED COPY THAT GOES UNDER A HOLD IS NO SIGN THAT THERE WAS NO FILE, whatever step the hold
// is at as it goes: the hold fails and says so, or has its copy, and the file stays, its mode too.
//
// Mutations, each red: note a file that was none wherever no copy stands; go on with a copy whose
// mode could no longer be read.
func TestACopyGoneUnderAHoldIsNotAFileThatWasNone(t *testing.T) {
	t.Parallel()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	refused := 0
	for n, steps := 1, 1; n <= steps; n++ {
		argv := shells[n%len(shells)]
		h := newPlacedHome(t, argv, "a file")
		h.ends()
		h.do(os.Chmod(h.live, 0o640)) //nolint:gosec // the mode it is to come back with
		codes, said, started := whileAt(t, argv, n, holdHomeShell(h.live, h.held, "box", ""), "rm -f "+h.live+heldShared, true)
		if steps = started; n > steps {
			break // the two did not meet
		}
		if codes[0] == 0 {
			putAt(t, h.live, placedRuns)
		} else if refused++; !strings.Contains(said[0], "what was held of it is gone") && !strings.Contains(said[0], "crewlet-shared") {
			t.Errorf("gone at program %d of %d, the hold exited %d saying %q", n, steps, codes[0], said[0])
		}
		if last := h.ends(); readAt(h.live) != h.own {
			t.Fatalf("gone at program %d of %d, the hold exited %d: after the end the file holds %q; said %q", n, steps, codes[0], readAt(h.live), said[0]+last)
		} else if info, err := os.Stat(h.live); err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("gone at program %d of %d, the hold exited %d: after the end the file's mode is %v (%v); said %q", n, steps, codes[0], info.Mode(), err, said[0]+last)
		}
	}
	if refused == 0 {
		t.Error("no hold found its copy gone, so this shows nothing")
	}
}

// A RUN THAT ENDS WHILE ANOTHER BOX'S HOLD STANDS AT ANY STEP, the shared copy made and its entry
// not yet, say, leaves the person's file as it was: with the lock still held it waits for that
// hold, and with it lapsed it breaks it, and the hold stops there, saying so, and is taken anew.
//
// Mutation: make the entry, or note what is held, without asking for the lock again.
func TestARunsEndMeetsAHoldThatStandsStill(t *testing.T) {
	t.Parallel()
	for _, lapsed := range []bool{true, false} {
		t.Run(fmt.Sprintf("its lock lapsed %t", lapsed), func(t *testing.T) {
			t.Parallel()
			shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
			stopped := 0
			for n, steps := 1, 1; n <= steps; n++ {
				argv := shells[n%len(shells)]
				h := newPlacedHome(t, argv, "a file")
				h.do(os.RemoveAll(h.live + heldShared))
				h.do(os.RemoveAll(h.live + heldShared + ".d"))
				two := h.root + "/two/.crewlet/held.json"
				hold, back := holdHomeShell(h.live, two, "two", ""), h.putBack(false)
				if lapsed {
					back = soonLock(t, back)
				}
				codes, said, started := whileAt(t, argv, n, hold, back, !lapsed)
				if steps = started; n > steps {
					break // the two did not meet
				}
				if codes[1] != 0 {
					t.Fatalf("met at program %d of %d, the end exited %d saying %q", n, steps, codes[1], said[1])
				}
				if codes[0] != 0 {
					if stopped++; !lapsed || !strings.Contains(said[0], "the lock was broken from under the hold") {
						t.Fatalf("met at program %d of %d, the hold exited %d saying %q", n, steps, codes[0], said[0])
					}
					if code, again := h.runs(putBackHome(h.live, two, "two", "") + " && { " + hold + "; }"); code != 0 {
						t.Fatalf("met at program %d of %d, the hold taken anew exited %d saying %q", n, steps, code, again)
					}
				}
				putAt(t, h.live, "the other run's\n")
				code, last := h.runs(putBackHome(h.live, two, "two", ""))
				if at, kept := h.kept()[h.own]; code != 0 || (readAt(h.live) != h.own && (!kept || !strings.Contains(said[1], at))) {
					t.Fatalf("met at program %d of %d, the holds exited %v: after both ends (%d) the file holds %q; said %q and %q", n, steps, codes, code,
						readAt(h.live), said, last)
				}
			}
			if lapsed && stopped == 0 {
				t.Error("no hold lost its lock, so this shows nothing")
			}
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
					if code, _, said := saidUnder(t, argv, "", holdHomeShell(live[i], held[i], "box"+home[1:], "")); code != 0 {
						t.Fatalf("the hold exited %d saying %q", code, said)
					}
					if err = os.Remove(live[i]); err != nil {
						t.Fatal(err)
					}
					putAt(t, live[i], "the run's\n")
				}
				for n, i := range order {
					if code, _, said := saidUnder(t, argv, "", putBackHome(live[i], held[i], "box"+[]string{"one", "two"}[i], "")); code != 0 || (n == 0 && i == 0) != strings.Contains(said, "another run holds it as a file. Your own is "+target) {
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

// A RUN'S END LEAVES A PATH ANOTHER RUN STILL USES as that run has it, two homes over one linked
// directory both holding the linked file in it, one of them having saved by a rename: the link
// comes back as the other ends, or as its killed run's clear does. Two homes with a link each to
// one file have theirs back at their own ends.
//
// Mutations, each red: make the link again under the other run; leave a link that is this home's
// alone to the other run.
func TestAPathAnotherRunStillUsesIsLeftToItsEnd(t *testing.T) {
	t.Parallel()
	for _, saved := range []string{"the first, then the second", "the second, then the first", "the first alone"} {
		for _, each := range []bool{false, true} {
			for _, cleared := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, a link each %t, cleared %t", saved, each, cleared), func(t *testing.T) {
					t.Parallel()
					underEveryShell(t, func(t *testing.T, argv []string) {
						root, err := filepath.EvalSymlinks(t.TempDir())
						if err != nil {
							t.Fatal(err)
						}
						h := &placedHome{t: t, argv: argv, root: root}
						target := root + "/elsewhere/tool.json"
						putAt(t, target, placedOwn)
						linkTo(t, "../elsewhere/tool.json", root+"/dotfiles/settings.json")
						var live, held, runs [2]string
						for i, home := range []string{"/one", "/two"} {
							live[i], held[i], runs[i] = root+home+"/.tool/settings.json", root+home+"/.crewlet/held.json", home[1:]+"'s\n"
							if each {
								linkTo(t, "../../elsewhere/tool.json", live[i])
							} else {
								linkTo(t, "../dotfiles", filepath.Dir(live[i]))
							}
							if code, said := h.runs(holdHomeShell(live[i], held[i], "box"+home[1:], "")); code != 0 {
								t.Fatalf("the hold exited %d saying %q", code, said)
							}
							putAt(t, live[i], runs[i])
						}
						for _, i := range map[string][]int{"the first, then the second": {0, 1}, "the second, then the first": {1, 0}, "the first alone": {0}}[saved] {
							putAt(t, live[i]+".new", runs[i])
							h.do(os.Rename(live[i]+".new", live[i]))
						}
						before := time.Now().Add(-time.Minute)
						for _, at := range []string{live[0], live[1], target} {
							h.do(os.Chtimes(at, before, before))
						}
						ends := func(i int) string {
							che := map[bool]string{true: "che=1; chl=1; "}[cleared]
							code, said := h.runs(che + putBackHome(live[i], held[i], []string{"boxone", "boxtwo"}[i], ""))
							if code != 0 {
								t.Fatalf("the put-back exited %d saying %q", code, said)
							}
							return said
						}
						reads := readAt(live[1])
						said := ends(0)
						if got := readAt(live[1]); got != reads || strings.Contains(said, "another run still uses it") == each {
							t.Errorf("after the first's end the second reads %q, want %q; the end said %q", got, reads, said)
						}
						if to, _ := os.Readlink(live[0]); each && to != "../../elsewhere/tool.json" {
							t.Errorf("the first home's own link leads to %q after its end", to)
						}
						said = ends(1)
						for _, at := range live {
							if to, _ := os.Readlink(at); to == "" || readAt(at) != placedOwn {
								t.Errorf("after both ends %s leads to %q and reads %q; the last said %q", at, to, readAt(at), said)
							}
						}
					})
				})
			}
		}
	}
}

// A HOLD THAT NEVER HELD MAKES NOTHING OF ITS RECORD: killed with the place alone recorded, its
// next clear leaves the path as another run at work there has it since, holding the file or not.
//
// Mutation: make the link again by the record of the place alone.
func TestARecordOfThePlaceAloneMakesNothing(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, shared := range []bool{false, true} {
			h := newPlacedHome(t, argv, "a link")
			records, err := filepath.Glob(h.held + "*")
			h.do(err)
			for _, at := range records {
				if at != h.held+heldPlace {
					h.do(os.Remove(at))
				}
			}
			h.do(os.RemoveAll(h.holds + heldShared + ".d"))
			if shared {
				putAt(t, h.holds+heldShared+".d/another", "a-host\n/another/held.json\nanother\n")
			} else {
				h.do(os.Remove(h.holds + heldShared))
			}
			h.do(os.Remove(h.live))
			putAt(t, h.live, "another run's\n")
			said := h.over(true)
			if got := readAt(h.live); got != "another run's\n" || len(h.kept()) != 0 {
				t.Errorf("shared %t: the clear left %q and kept %q, saying %q", shared, got, h.kept(), said)
			}
			if left, _ := filepath.Glob(h.held + "*"); len(left) != 0 {
				t.Errorf("shared %t: the records %q stand after the clear", shared, left)
			}
		}
	})
}

// whileAt runs cmd, and other, another run's, whole at the nth program cmd starts, or as far as
// it gets before it waits for a lock cmd holds: it then goes on beside cmd where cmd goesOn, and
// else cmd stands still until other has ended. It answers what each exited and said, and how
// many programs cmd started.
func whileAt(t *testing.T, argv []string, n int, cmd, other string, goesOn bool) (codes [2]int, said [2]string, started int) {
	t.Helper()
	return whileProgram(t, argv, n, cmd, other, goesOn, false)
}

// whileProgram is [whileAt], cmd standing, where past, behind its nth program instead of before it,
// so behind what that program answered and before what its script does upon it.
func whileProgram(t *testing.T, argv []string, n int, cmd, other string, goesOn, past bool) (codes [2]int, said [2]string, started int) {
	t.Helper()
	codes, said, started, _ = whileNamed(t, argv, n, cmd, other, goesOn, past)
	return codes, said, started
}

// whileNamed is [whileProgram], and what that program is, its name and arguments.
func whileNamed(t *testing.T, argv []string, n int, cmd, other string, goesOn, past bool) (codes [2]int, said [2]string, started int, program string) {
	t.Helper()
	waits, at := t.TempDir(), t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	told := at + "/told" // a pipe, held open both ways, so that no writer waits for a reader
	writeHostProgram(t, waits+"/sleep", []byte("#!/bin/sh\n"+map[bool]string{true: "echo 1<> " + told + "\n"}[goesOn]+"exec "+sleep+" \"$@\"\n"), 0o700)
	script := at + "/other.sh"
	putAt(t, script, standIns(t, waits)+other)
	ran := [2]string{}
	if past {
		ran = [2]string{`"$name" "$@"; ran=$?; `, "exit $ran; "}
	}
	// The other keeps no output of the program's open, or a `$(...)` around it would wait for the
	// other, which may wait for the lock. It runs in a shell of its own, so that one killed is over too.
	numbered := numberedPrograms(t, homePrograms, at, "[ $_sn = "+strconv.Itoa(n)+" ]", "if [ $n = "+strconv.Itoa(n)+" ]; then printf '%s' \"$name $*\" > "+at+"/program; "+ran[0]+"mkfifo "+told+"; exec 9<> "+told+"; ( ( "+
		strings.Join(argv, " ")+" "+script+" > /dev/null 2> "+at+"/other-said 9>&-; echo $? > "+at+"/other-code; mv "+at+"/other-code "+at+"/other-done ); : > "+at+"/other-over; "+
		"echo 1<> "+told+" ) > /dev/null 9>&- & read -r _ <&9; exec 9>&-; "+ran[1]+"fi")
	c := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], "-c", numbered+cmd)...) //nolint:gosec // the case's own shell
	var stderr strings.Builder
	c.Dir, c.Stderr = t.TempDir(), &stderr // a pipe the other holds open too, so the wait is for both
	if err = c.Run(); err != nil {
		codes[0] = c.ProcessState.ExitCode()
	}
	entries, err := os.ReadDir(at)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, err = strconv.Atoi(e.Name()); err == nil {
			started++
		}
	}
	if started == 0 {
		t.Fatal("the script started no program that is stood in for")
	}
	if _, err = os.Stat(at + "/program"); err != nil && n <= started {
		t.Fatalf("program %d took its number and never ran, so the other run never began; the first said %q", n, stderr.String())
	}
	if n <= started { // a program whose error stream was put elsewhere holds none open for the other
		if err = exec.CommandContext(t.Context(), "sh", "-c", "until [ -e "+at+"/other-over ]; do "+sleep+" 0.01; done").Run(); err != nil { //nolint:gosec // the test's own directory
			t.Fatal(err)
		}
	}
	codes[1], err = strconv.Atoi(strings.TrimSpace(readAt(at + "/other-done")))
	if err != nil && n <= started {
		t.Fatalf("the other run did not end: %v", err)
	}
	return codes, [2]string{stderr.String(), readAt(at + "/other-said")}, started, readAt(at + "/program")
}

// underLock has meet called for each program cmd starts, by its number, while the lock beside path
// stands, where another run can break it, each number under one of the shells; ready is a home and
// what to run in it. Each shell runs cmd by itself once first, to learn the numbers. What two runs
// do at any other step is [TestARunsEndMeetsAnothersStartAtAnyStep]'s to show.
func underLock(t *testing.T, ready func(argv []string) (h *placedHome, path, cmd string), meet func(h *placedHome, n int, path, cmd string)) {
	t.Helper()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for i, argv := range shells {
		_, path, cmd := ready(argv)
		at := t.TempDir()
		numbered := numberedPrograms(t, homePrograms, at, ":", "[ ! -e "+path+heldShared+".lock ] || : > "+at+"/$n.locked")
		if code, _, said := saidUnder(t, argv, "", numbered+cmd); code != 0 {
			t.Fatalf("by itself it exited %d saying %q", code, said)
		}
		locked, _ := filepath.Glob(at + "/*.locked")
		if len(locked) == 0 {
			t.Fatal("by itself it held no lock there")
		}
		for _, each := range locked {
			n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(each), ".locked"))
			if err != nil {
				t.Fatal(err)
			}
			if n%len(shells) == i {
				h, path, cmd := ready(argv)
				meet(h, n, path, cmd)
			}
		}
	}
}

// ONE RUN'S END AND ANOTHER'S START, AT WHATEVER STEP THEY MEET, LEAVE THE PERSON'S FILE AS IT
// WAS, once both have ended: two homes over one linked directory, in it a linked file, or a link
// leading nowhere, whatever `readlink -f` names there, the first run having saved by a rename. So do
// two starts, and a rename by a run at work while the other starts. Where the path stays a file, a
// run says where the person's own is; and where the first run's shared hold is gone, or there was
// none, it is kept and named where it can't go back under the other's.
//
// Mutations, each red: make the link again, or move one aside, or give back a file nobody holds
// any more, or a copy of the run's own, without the lock beside the path; or take a run that holds
// the path for one that holds the file its link led to.
func TestARunsEndMeetsAnothersStartAtAnyStep(t *testing.T) {
	t.Parallel()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for _, layout := range []string{
		"a linked file", "a link leading nowhere", "a link to itself", "a link leading nowhere" + byItsApplet, "a link into no directory",
		"a file, its hold gone", "a file, no shared hold",
	} {
		links := !strings.HasPrefix(layout, "a file")
		for _, meets := range []string{"the start within the end", "the end within the start", "a save within the start", "a start within the start"} {
			base := layout == "a linked file" || layout == "a link leading nowhere" || layout == "a link to itself"
			if !base && !strings.Contains(meets, "end") {
				continue
			}
			t.Run(layout+", "+meets, func(t *testing.T) {
				t.Parallel()
				for n, steps := 1, 1; n <= steps; n++ {
					argv := shells[n%len(shells)]
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					path, target, own := root+"/dotfiles/settings.json", root+"/elsewhere/tool.json", ""
					leads, says := "../elsewhere/tool.json", "Your own is "+target
					kind, by, _ := strings.Cut(layout, ",")
					named := ""
					if links && by != "" {
						named = endsNamed[","+by]
					}
					switch kind {
					case "a link into no directory":
						leads, target = "../nowhere/at/all/tool.json", root+"/nowhere/at/all/tool.json"
						says = "Your own is " + target
					case "a link to itself":
						leads, says = "settings.json", "another run holds it as a file.\n"
					}
					h := &placedHome{t: t, argv: argv, root: root}
					h.do(os.MkdirAll(root+"/elsewhere", 0o700))
					if !links {
						target = path
					}
					if layout == "a linked file" || !links {
						own = placedOwn
						putAt(t, target, own)
					}
					if links {
						linkTo(t, leads, path)
					}
					var live, hold, back [2]string
					for i, home := range []string{"/one", "/two"} {
						live[i] = root + home + "/.tool/settings.json"
						held := root + home + "/.crewlet/held.json"
						linkTo(t, "../dotfiles", filepath.Dir(live[i]))
						hold[i], back[i] = named+holdHomeShell(live[i], held, home[1:], ""), named+putBackHome(live[i], held, home[1:], "")
					}
					must := func(cmd string) string {
						code, _, said := saidUnder(t, argv, "", cmd)
						if code != 0 {
							t.Fatalf("exited %d saying %q", code, said)
						}
						return said
					}
					save := func(text string) string {
						return "printf '%s' " + shellword.Quote(text) + " > " + path + ".new && mv -f " + path + ".new " + path
					}
					cmd, other := hold[1], map[string]string{"the end within the start": back[0], "a save within the start": save("saved again\n"),
						"a start within the start": hold[0]}[meets]
					if other == "" {
						cmd, other = back[0], hold[1]
					}
					if layout == "a file, no shared hold" {
						h.do(os.Chmod(filepath.Dir(path), 0o500)) //nolint:gosec // the test's own directory
					}
					if other != hold[0] {
						must(hold[0])
						h.do(os.Chmod(filepath.Dir(path), 0o700)) //nolint:gosec // the test's own directory
						must(save("the first run's\n"))
					}
					if layout == "a file, its hold gone" {
						h.do(os.RemoveAll(path + heldShared))
						h.do(os.RemoveAll(path + heldShared + ".d"))
					}
					codes, said, started := whileAt(t, argv, n, cmd, other, true)
					if steps = started; n > steps {
						break // the two did not meet
					}
					if codes != [2]int{} {
						t.Fatalf("met at program %d of %d, they exited %v saying %q", n, steps, codes, said)
					}
					putAt(t, live[1], "the second run's\n")
					all := said[0] + said[1] + must(back[1]) + must(back[0])
					keptAt, isKept := h.kept()[own]
					if got := readAt(target); got != own && (links || !isKept || !strings.Contains(all, keptAt)) {
						t.Errorf("the person's file holds %q, want %q; its own is kept at %q", got, own, keptAt)
					}
					if to, _ := os.Readlink(path); links && to != leads && !strings.Contains(all, says) {
						t.Errorf("the path leads to %q, and nothing says where the person's own is", to)
					}
					for _, at := range []string{path, target} {
						beside, _ := filepath.Glob(at + ".*")
						if beside = slices.DeleteFunc(beside, func(at string) bool { return strings.Contains(at, heldAside) }); len(beside) != 0 {
							t.Errorf("still there after both put-backs: %q", beside)
						}
					}
					if t.Failed() {
						t.Fatalf("met at program %d of %d; said %q", n, steps, all)
					}
				}
			})
		}
	}
}

// endsNamed is what `readlink -f` answers where the end is missing, by the box's own, by one that
// names nothing, and by busybox's, which only some builds' sh prefers to the one on PATH.
var endsNamed = map[string]string{
	"":          "",
	unnamed:     `readlink() { case $1 in -f) [ -e "$3" ] || return 1;; esac; command readlink "$@"; }; `,
	byItsApplet: `readlink() { busybox readlink "$@"; }; `,
}

const unnamed, byItsApplet = ", its end not named", ", its end as busybox names it"

// A LINK LEADING NOWHERE IS TAKEN FOR WHERE IT ENDS ([homeTarget]), whatever `readlink -f` names there, each link counted from the directory it is in,
// never the home's; one whose end can't be told, links in a ring, for nowhere. A HOLD of it is of its
// own path, and the put-back makes the link again.
//
// Mutations, each red: ask `readlink -f` for that end; count a link from another directory; stop at
// the first link; let a link gone as it is read end the script.
func TestALinkLeadingNowhereIsHeldAtItsOwnPathAndLookedForWhereItEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		links map[string]string // what each link in the root reads
		ends  string            // in the root
		taken bool              // the second link goes as it is read
	}{
		"a missing file":             {map[string]string{"dotfiles/settings.json": "../elsewhere/tool.json"}, "/elsewhere/tool.json", false},
		"a missing file beside it":   {map[string]string{"dotfiles/settings.json": "tool.json"}, "/dotfiles/tool.json", false},
		"a missing directory":        {map[string]string{"dotfiles/settings.json": "../nowhere/at/all/tool.json"}, "/nowhere/at/all/tool.json", false},
		"a link to a link":           {map[string]string{"dotfiles/settings.json": "../elsewhere/next.json", "elsewhere/next.json": "deep/tool.json"}, "/elsewhere/deep/tool.json", false},
		"a link taken as it is read": {map[string]string{"dotfiles/settings.json": "../elsewhere/next.json", "elsewhere/next.json": "tool.json"}, "/elsewhere/next.json", true},
		"a ring further on":          {map[string]string{"dotfiles/settings.json": "../elsewhere/a", "elsewhere/a": "b", "elsewhere/b": "a"}, "", false},
		"by way of a linked home":    {map[string]string{"dotfiles/settings.json": "ROOT/linked/tool.json", "linked": "elsewhere"}, "/elsewhere/tool.json", false},
		"a link to itself":           {map[string]string{"dotfiles/settings.json": "settings.json"}, "", false},
		"two links in a ring":        {map[string]string{"dotfiles/settings.json": "../elsewhere/next.json", "elsewhere/next.json": "../dotfiles/settings.json"}, "", false},
	} {
		for by, named := range endsNamed {
			t.Run(name+by, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					for _, dir := range []string{"/dotfiles", "/elsewhere"} {
						if err = os.Mkdir(root+dir, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					for at, to := range c.links {
						linkTo(t, strings.Replace(to, "ROOT", root, 1), root+"/"+at)
					}
					named := named
					if c.taken {
						named = `readlink() { case $1 in */next.json) rm -f "$1"; return 1;; esac; command readlink "$@"; }; `
					}
					live, held := root+"/one/.tool/settings.json", root+"/one/.crewlet/held.json"
					linkTo(t, "../dotfiles", filepath.Dir(live))
					was, err := os.Readlink(live)
					if err != nil {
						t.Fatal(err)
					}
					ends := c.ends
					if ends != "" {
						ends = root + ends
					}
					if code, end, said := saidUnder(t, argv, "", named+homeTarget(shellword.Quote(live), "t")+`; printf '%s' "$t"`); code != 0 || end != ends || said != "" {
						t.Errorf("the look for its end exited %d with %q saying %q, want %q", code, end, said, ends)
					}
					if c.taken {
						linkTo(t, c.links["elsewhere/next.json"], root+"/elsewhere/next.json")
					}
					if code, _, said := saidUnder(t, argv, "", named+holdHomeShell(live, held, "one", "")); code != 0 || said != "" {
						t.Fatalf("the hold exited %d saying %q", code, said)
					}
					path := root + "/dotfiles/settings.json"
					if got, want := readAt(held+heldPlace), path+"\n"+was+"\n"+path+"\n"; got != want {
						t.Errorf("the record reads %q, want %q", got, want)
					}
					putAt(t, live, placedRuns)
					if code, _, said := saidUnder(t, argv, "", named+putBackHome(live, held, "one", "")); code != 0 || said != "" {
						t.Errorf("the put-back exited %d saying %q", code, said)
					}
					if to, _ := os.Readlink(live); to != was {
						t.Errorf("the path leads to %q, want %q", to, was)
					}
				})
			})
		}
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
					putBackHome(h.live, h.held, "box", "")+"; }; trap put EXIT; exit 3")
				if code != 3 || said != "" {
					t.Errorf("the script exited %d saying %q, want 3 and nothing", code, said)
				}
				h.backAsItWas()
			})
		})
	}
}

// stoodStill is another run that came and went by path while a script stood still, its lock broken
// from under it and its lease lapsed, somebody having written a text of their own there by then:
// the marker tells whether a lock beside that path was there to break.
func (h *placedHome) stoodStill(path, marker string) string {
	h.t.Helper()
	two := h.root + "/two/.crewlet/held.json"
	return "[ ! -e " + path + heldShared + ".lock ] || : > " + marker + "; for at in '' " + heldShared + " " + heldShared + heldNone + " " + heldShared + ".d; do rm -rf " + path + "$at; done; printf '%s' " + shellword.Quote(placedSince) +
		" > " + path + "; ( " + soonLock(h.t, holdHomeShell(path, two, "two", "")) + " ) > /dev/null && printf 'the other run' > " + path + " && " +
		soonLock(h.t, putBackHome(path, two, "two", ""))
}

const placedSince = "written since\n"

// noHardLinks has every hard link refused, as a FAT disk or some shares do.
const noHardLinks = `ln() { case $1 in -s) command ln "$@";; *) return 1;; esac; }; `

// A PUT-BACK THAT STOOD STILL NEVER TAKES WHAT CAME TO THE PATH SINCE, whatever step it stood at:
// where another run broke its lock, held what somebody had written there by then and gave it back,
// that text is still at the path, or set aside and named. One step is past help, that of the write
// into a file that stands, its look at the lock just behind it ([heldBack]).
//
// Mutations, each red: move the link over the path; remove a file that was none, or a directory in
// the file's place, where it stands.
func TestAPutBackThatStoodStillLeavesWhatCameSince(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout, change string
		path           func(h *placedHome) string
		within         int // the steps past help
	}{
		"a link saved over":     {"a link", "replaced by a file, as sed -i does", func(h *placedHome) string { return h.live }, 0},
		"a link pointed away":   {"a link", "pointed at another file", func(h *placedHome) string { return h.live }, 0},
		"a file deleted":        {"a file", "deleted", func(h *placedHome) string { return h.live }, 0},
		"no hard links":         {"a file", "deleted", func(h *placedHome) string { return h.live }, 0},
		"a directory in place":  {"a file", "a directory in its own place", func(h *placedHome) string { return h.live }, 0},
		"a file that was none":  {"no file", "nothing done", func(h *placedHome) string { return h.live }, 0},
		"a file, a link by now": {"a link", "nothing done", func(h *placedHome) string { return h.target }, 1},
		"a file as it was left": {"a file", "nothing done", func(h *placedHome) string { return h.live }, 1},
	} {
		for _, clear := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", a clear"}[clear], func(t *testing.T) {
				t.Parallel()
				links := map[bool]string{true: noHardLinks}[name == "no hard links"]
				met, lost := 0, []int{}
				underLock(t, func(argv []string) (*placedHome, string, string) {
					h := newPlacedHome(t, argv, c.layout)
					placedChanges[c.change].does(h)
					h.aged()
					return h, c.path(h), links + h.putBack(clear)
				}, func(h *placedHome, n int, path, cmd string) {
					broke := t.TempDir() + "/broke"
					codes, said, _ := whileAt(t, h.argv, n, cmd, links+h.stoodStill(path, broke), false)
					if codes[1] != 0 {
						t.Fatalf("met at program %d, the other run exited %d saying %q", n, codes[1], said[1])
					}
					if _, err := os.Lstat(broke); err != nil {
						return // no lock of the put-back's was broken
					}
					met++
					all := said[0] + said[1]
					if at, kept := h.kept()[placedSince]; readAt(path) != placedSince && (!kept || !strings.Contains(all, at)) {
						lost = append(lost, n)
						t.Logf("met at program %d, exited %d: %s reads %q; said %q", n, codes[0], path, readAt(path), all)
					}
					all += h.over(true)
					if at, kept := h.kept()[placedSince]; readAt(path) != placedSince && (!kept || !strings.Contains(all, at)) && !slices.Contains(lost, n) {
						t.Fatalf("met at program %d: the next look lost it: %s reads %q; said %q", n, path, readAt(path), all)
					}
					if got := readAt(h.target); got != h.own && got != placedSince {
						t.Fatalf("met at program %d: after the next look the file holds %q; said %q", n, got, all)
					}
				})
				if met == 0 {
					t.Error("no lock was broken, so this shows nothing")
				}
				if len(lost) > c.within {
					t.Errorf("met at programs %v, what came since was gone, want that at %d of them at most", lost, c.within)
				}
			})
		}
	}
}

// NO FILE IS GIVEN BACK EMPTY WHERE THE COPY MADE FOR IT GOES, whoever took it: another box's
// put-back whose process has the same number, as each box counts its own from one, or a take of
// the lock that sweeps what a dead one left. The file is whole, or it is not there and the next
// look brings it.
//
// Mutations, each red: name that copy by the process; make a file anew as its time is set.
func TestAFileWhoseCopyGoesOnTheWayIsNeverGivenBackEmpty(t *testing.T) {
	t.Parallel()
	for name, swept := range map[string]bool{"by a put-back of the same process number": false, "swept": true, "swept, no hard links": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			links := map[bool]string{true: noHardLinks}[strings.HasSuffix(name, "no hard links")]
			shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
			for n, steps := 1, 1; n <= steps; n++ {
				argv := shells[n%len(shells)]
				h := newPlacedHome(t, argv, "a file in a closed directory")
				two := h.root + "/two/.crewlet/held.json"
				putAt(t, h.live, h.own)
				if code, said := h.runs(holdHomeShell(h.live, two, "two", "")); code != 0 {
					t.Fatalf("the other hold exited %d saying %q", code, said)
				}
				h.opened()
				h.do(os.Remove(h.live))
				same := func(cmd string) string { return strings.ReplaceAll(cmd, "$$", "77") }
				other := same(putBackHome(h.live, two, "two", ""))
				if swept {
					other = "rm -f " + h.live + heldShared + ".lockn.*"
				}
				// READ AS THE PUT-BACK ENDS: the other, once it has the lock, would give the file back too.
				ended := "; hxe=$?; [ ! -e " + h.live + " ] || command cat " + h.live + " > " + h.root + "/ended; exit $hxe"
				codes, said, started := whileAt(t, argv, n, links+same(h.putBack(false))+ended, other, !swept)
				if steps = started; n > steps {
					break // the two did not meet
				}
				if _, err := os.Lstat(h.root + "/ended"); (err == nil || codes[0] == 0) && readAt(h.root+"/ended") != h.own {
					t.Fatalf("met at program %d of %d, exited %v: the file held %q, there: %t; said %q", n, steps, codes, readAt(h.root+"/ended"), err == nil, said)
				}
				if last := h.over(true); readAt(h.live) != h.own {
					t.Fatalf("met at program %d of %d: after the next look the file holds %q; said %q", n, steps, readAt(h.live), last)
				}
			}
		})
	}
}

// A TEXT IS KEPT WHOLE AND NAMED BESIDE A PUT-BACK OF THE SAME PROCESS NUMBER that keeps its own
// there, at whatever step the two meet: neither takes the copy the other is making.
//
// Mutation: name the file that asks whether the directory takes one by the process.
func TestAKeptTextIsWholeBesideAPutBackOfTheSameNumber(t *testing.T) {
	t.Parallel()
	const later = "edited since\n"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for n, steps := 1, 1; n <= steps; n++ {
		h := newPlacedHome(t, shells[n%len(shells)], "a file")
		two := h.root + "/two/.crewlet/held.json"
		if code, said := h.runs(holdHomeShell(h.live, two, "two", "")); code != 0 {
			t.Fatalf("the other hold exited %d saying %q", code, said)
		}
		for _, end := range []string{"", heldNone, ".d"} { // the holds gone from beside the file
			h.do(os.RemoveAll(h.holds + heldShared + end))
		}
		putAt(t, h.live, later)
		seen := time.Now().Truncate(time.Second)
		h.aliveAt(seen)
		h.do(os.Chtimes(two+heldPlace, time.Time{}, seen))
		h.do(os.Chtimes(h.live, time.Time{}, seen.Add(5*time.Second)))
		same := func(cmd string) string { return "che=1 chl=1; " + strings.ReplaceAll(cmd, "$$", "77") }
		codes, said, started := whileAt(t, h.argv, n, same(h.putBack(false)),
			same(putBackHome(h.live, two, "two", "")), true)
		if steps = started; n > steps {
			break // the two did not meet
		}
		if codes != [2]int{} || readAt(h.live) != later {
			t.Fatalf("met at program %d of %d, exited %v: the file holds %q; said %q", n, steps, codes, readAt(h.live), said)
		}
		for i, side := range said {
			_, named, _ := strings.Cut(side, "As it was before the run it is ")
			if at := strings.TrimSpace(named); !strings.HasPrefix(at, h.target+heldAside) || readAt(at) != h.own {
				t.Fatalf("met at program %d of %d: run %d kept %q at %q; said %q", n, steps, i, readAt(at), at, side)
			}
		}
	}
}

// AN EDIT MADE AFTER A RUN DIED IS SAID TO BE GONE BY WHOEVER FINISHES the put-back that writes
// over it, at whatever step that was killed, for as long as the write's mark stands.
//
// Mutations, each red: keep no word of the edit with the mark; ask for the time before the mark;
// take the mark away before the edit is said.
func TestAnEditAPutBackCutShortWroteOverIsSaid(t *testing.T) {
	t.Parallel()
	for layout, argv := range map[string][]string{"a file": {"dash"}, "a link": {"busybox", "sh"}, "a file in a closed directory": {"mksh"},
		"no file": {"bash"}} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			const edit = "edited after the run died\n"
			h := newPlacedHome(t, argv, layout)
			h.opened()
			h.aged() // so that the time the file goes back with is older than the run
			putAt(t, h.live, edit)
			met := 0
			for _, step := range h.steps(h.putBack(true)) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.entryIsKnown(step.program)
				if readAt(h.target) != edit {
					met++
				}
				said := step.said
				if strings.HasPrefix(readAt(h.held+heldBegun), "1") {
					said = "" // whoever heard the killed one is gone with it: the next says it again
				}
				said += h.over(true)
				if _, kept := h.kept()[edit]; readAt(h.target) != h.own || !kept && !strings.Contains(said, "changed after the run") {
					t.Fatalf("killed as it started %s, the file holds %q, and no word is said of the edit: %q", step.program, readAt(h.target), said)
				}
			}
			if met < 2 {
				t.Errorf("%d steps came after the edit was written over, too few to show anything", met)
			}
		})
	}
}

// A FILE SAVED IN THE PLACE OF A PIECE, as the put-back that was cut short in it is finished, is never written over
// unsaid, though it reads as a beginning of the person's own too: it is another file than the mark names. It stands, or is
// set aside and named, or its edit is said to be gone, an empty one's too. With nobody saving, an empty piece is made
// whole and nothing said.
//
// Mutations, each red: go by the text alone, whichever file it is in; or by the mark alone, as it stands by then.
func TestAFileSavedAsAPieceIsFinishedIsNotTakenForIt(t *testing.T) {
	t.Parallel()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for _, layout := range []string{"a file", "a link"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			for _, argv := range shells {
				h := newPlacedHome(t, argv, layout)
				h.aged()
				putAt(t, h.target, "")
				putAt(t, h.held+heldBegun, ":"+inodeOf(t, h.target))
				if said := h.over(true); said != "" || readAt(h.target) != h.own || len(h.kept()) != 0 {
					t.Errorf("under %s, with nobody saving, the file holds %q, %q is kept; said %q", argv[0], readAt(h.target), h.kept(), said)
				}
				// ANOTHER FILE, AS EMPTY, IS SOMEBODY'S: its number alone says so, and nothing of it can be kept.
				h = newPlacedHome(t, argv, layout)
				h.aged()
				putAt(t, h.target, "")
				putAt(t, h.held+heldBegun, ":"+inodeOf(t, h.target))
				putAt(t, h.target+".new", "")
				h.do(os.Rename(h.target+".new", h.target))
				if said := h.over(true); readAt(h.target) != h.own || !strings.Contains(said, "changed after the run") {
					t.Errorf("under %s, emptied by another file, the file holds %q; said %q", argv[0], readAt(h.target), said)
				}
			}
			for n, steps := 1, 1; n <= steps; n++ {
				h := newPlacedHome(t, shells[n%len(shells)], layout)
				h.aged()
				theirs := h.own[:len(h.own)-1]
				putAt(t, h.target, h.own[:len(h.own)/2])
				putAt(t, h.held+heldBegun, ":"+inodeOf(t, h.target))
				other := "printf %s " + shellword.Quote(theirs) + " > " + h.target + ".new; mv -f " + h.target + ".new " + h.target
				_, said, started := whileAt(t, h.argv, n, h.putBack(true), other, false)
				if steps = started; n > steps {
					break // it came to nothing
				}
				last := said[0] + h.over(true)
				at, kept := h.kept()[theirs]
				if readAt(h.target) != theirs && (!kept || !strings.Contains(last, at)) && !strings.Contains(last, "changed after the run") {
					t.Errorf("saved as program %d of %d started: the file holds %q, and no word is said of the save: %q", n, steps, readAt(h.target), last)
				}
			}
		})
	}
}

// WHAT SOMEBODY MAKES WHERE NOTHING STANDS, as a put-back is about to fill that place, is never
// written over or deleted, a directory with all in it neither: it is still there, or set aside and
// named, or the put-back that follows says the edit is gone.
//
// Mutations, each red: move the copy, or the link, over what stands there by then; write into what
// stands there where no hard link can be made; let a copy, or a link, made inside a directory pass
// for the path.
func TestWhatIsMadeWhereAPutBackIsAboutToWriteStays(t *testing.T) {
	t.Parallel()
	const theirs = "made meanwhile\n"
	for change, layout := range map[string]string{"deleted": "a file", "deleted, no hard links": "a file", "replaced by a file, as sed -i does": "a link"} {
		change, bare := strings.CutSuffix(change, ", no hard links")
		links := map[bool]string{true: noHardLinks}[bare]
		for made, by := range map[string]string{"a file": "", "a directory": "/inside"} {
			for _, clear := range []bool{false, true} {
				t.Run(layout+" "+change+map[bool]string{true: ", no hard links"}[bare]+", "+made+map[bool]string{true: ", a clear"}[clear], func(t *testing.T) {
					t.Parallel()
					shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
					met := 0
					for n, steps := 1, 1; n <= steps; n++ {
						h := newPlacedHome(t, shells[n%len(shells)], layout)
						placedChanges[change].does(h)
						h.aged()
						if bare {
							putAt(t, h.held+heldBegun, ":") // a killed one's, read between the look and the create
						}
						other := "[ -e " + h.live + " ] || [ -L " + h.live + " ] || { mkdir -p " + filepath.Dir(h.live+by) + "; printf '" + strings.TrimSpace(theirs) + "\\n' > " + h.live + by + "; " +
							"for at in " + h.live + heldShared + ".lockn.*; do [ \"$(cat $at 2> /dev/null)\" != " +
							shellword.Quote(strings.TrimSpace(h.own)) + " ] || : > " + h.root + "/filled; done; }"
						_, said, started := whileAt(t, h.argv, n, links+h.putBack(clear), other, false)
						if steps = started; n > steps {
							break // it came to nothing
						}
						find := func(all string) (string, bool) {
							if readAt(h.live+by) == theirs {
								return h.live, true
							}
							found := ""
							h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
								if err == nil && strings.Contains(at, heldAside) && d.Type().IsRegular() && readAt(at) == theirs {
									found = strings.TrimSuffix(at, by)
								}
								return err
							}))
							return found, found != "" && strings.Contains(all, found) || made == "a file" && strings.Contains(all, "changed after the run")
						}
						// Gone, it was never made, something standing there, or a run's end took it for the
						// run's own: not once that end had its copy ready to fill the empty place.
						_, err := os.Lstat(h.root + "/filled")
						if at, _ := find(""); at == "" && err != nil {
							continue
						}
						met++
						if at, is := find(said[0]); !is {
							t.Fatalf("made at program %d of %d: it is at %q; said %q", n, steps, at, said)
						} else if in, _ := os.ReadDir(at); len(in) > 1 {
							t.Fatalf("made at program %d of %d: %s got something of the put-back's: %v; said %q", n, steps, at, in, said)
						}
						_, last := h.runs(h.putBack(true))
						if at, is := find(said[0] + last); !is {
							t.Fatalf("made at program %d of %d: after the next look it is at %q; said %q then %q", n, steps, at, said, last)
						}
					}
					if met == 0 {
						t.Error("nothing was missing at any step, so this shows nothing")
					}
				})
			}
		}
	}
}

// A LINK IS NOT LEFT WHERE ANOTHER RUN HAS TAKEN HOLD SINCE, that run finding nothing there and
// writing its file only after: through the link it would write into the person's own.
//
// Mutation: ask for the lock before the link is made, and not again after.
func TestALinkIsNotLeftWhereAnotherRunHasTakenHoldSince(t *testing.T) {
	t.Parallel()
	for _, clear := range []bool{false, true} {
		t.Run(map[bool]string{false: "a run's end", true: "a clear"}[clear], func(t *testing.T) {
			t.Parallel()
			const others = "the other run"
			underLock(t, func(argv []string) (*placedHome, string, string) {
				h := newPlacedHome(t, argv, "a link")
				placedChanges["replaced by a file, as sed -i does"].does(h)
				h.aged()
				return h, h.live, h.putBack(clear)
			}, func(h *placedHome, n int, _, cmd string) {
				two := h.root + "/two/.crewlet/held.json"
				codes, said, _ := whileAt(t, h.argv, n, cmd, soonLock(t, holdHomeShell(h.live, two, "two", "")), false)
				if codes[1] != 0 {
					t.Fatalf("met at program %d, the other's hold exited %d saying %q", n, codes[1], said[1])
				}
				putAt(t, h.live, others)
				code, last := h.runs(putBackHome(h.live, two, "two", ""))
				last += h.over(true)
				if code != 0 || readAt(h.target) != h.own || readAt(h.live) == others {
					t.Fatalf("met at program %d, exited %d: after both ends (%d) the person's file holds %q and the path %q; said %q then %q",
						n, codes[0], code, readAt(h.target), readAt(h.live), said, last)
				}
			})
		})
	}
}

// A SCRIPT THAT STOOD STILL OVER THE SETTINGS ITS HARNESS IS ABOUT TO READ LEAVES WHAT CAME SINCE,
// at whatever step, its lock broken from under it: written again as its launch wrote them, or
// taken away where that left none. The step of
// the write itself is past help, its look at the lock just behind it.
//
// Mutations, each red: write them again, or take them away, without asking for the lock.
func TestAScriptThatStoodStillLeavesTheSettingsThatCameSince(t *testing.T) {
	t.Parallel()
	for name, within := range map[string]int{"written again": 1, "taken away": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken, lost := 0, []int{}
			underLock(t, func(argv []string) (*placedHome, string, string) {
				h := newPlacedHome(t, argv, "a file")
				p := Paths{Home: h.root + "/box", Box: "box"}
				putAt(t, h.live, "another launch's\n")
				cmd := launchedStands(homeSettings{live: h.live, held: h.held}, p) + "ownhome"
				switch name {
				case "taken away":
					putAt(t, p.LaunchedSettings()+heldNone, "")
				default:
					putAt(t, p.LaunchedSettings(), "the run's\n")
				}
				return h, h.live, cmd
			}, func(h *placedHome, n int, path, cmd string) {
				broke := h.root + "/broke"
				codes, said, _ := whileAt(t, h.argv, n, cmd, h.stoodStill(path, broke), false)
				if codes[1] != 0 {
					t.Fatalf("met at program %d, the other run exited %d saying %q", n, codes[1], said[1])
				}
				if _, err := os.Stat(broke); err != nil {
					return // no lock of the script's was broken
				}
				broken++
				if readAt(path) != placedSince {
					lost = append(lost, n)
				}
			})
			if broken == 0 || len(lost) > within {
				t.Errorf("%d locks were broken, and met at programs %v what came since was gone, want that at %d of them at most", broken, lost, within)
			}
		})
	}
}

// A HOLD THAT STOOD STILL AS IT GAVE A DEAD RUN'S COPY BACK LEAVES THE PERSON'S OWN, behind whatever
// program it stood: another run broke its lock, gave the file back, ran and ended meanwhile, the copy
// gone with it. The hold then looks again from the start and holds the person's own, or is refused
// and says why, the file as it is; held or refused, the file is the person's once the run has ended.
//
// Mutations, each red: open the file, or close it to others, before the copy is open; go on over a
// copy given back; fail there; refuse where the lock goes once the entry stands; begin again
// without giving back what that entry stood for.
func TestAHoldThatStoodStillOverADeadRunsCopyLeavesThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a file", "a link", "a link in a linked directory"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			met, again, alone := 0, 0, map[string]int{}
			ready := func(argv []string) (*placedHome, string, string) {
				h := newPlacedHome(t, argv, layout)
				died := time.Now().Add(-2 * heldLapseSeconds * time.Second)
				h.aliveAt(died)
				h.do(os.Chtimes(h.target, time.Time{}, died.Add(-time.Minute)))
				h.do(os.RemoveAll(filepath.Dir(h.held)))                                          // the dead run's box is gone
				h.do(errors.Join(os.Chmod(h.holds+heldShared, 0o640), os.Chmod(h.target, 0o644))) //nolint:gosec // the test's own files
				return h, h.target, holdHomeShell(h.live, h.root+"/two/.crewlet/held.json", "two", "")
			}
			underLock(t, ready, func(h *placedHome, n int, path, cmd string) {
				if alone[h.argv[0]] == 0 { // how many programs a hold that begins once starts
					_, _, once := ready(h.argv)
					_, _, alone[h.argv[0]] = whileProgram(t, h.argv, 1<<20, once, ":", false, true)
				}
				two, three := h.root+"/two/.crewlet/held.json", h.root+"/three/.crewlet/held.json"
				broke := t.TempDir() + "/broke"
				codes, said, started := whileProgram(t, h.argv, n, cmd, "[ ! -e "+path+heldShared+".lock ] || : > "+broke+"; ( "+
					soonLock(t, holdHomeShell(h.live, three, "three", ""))+" ) > /dev/null && printf 'the other run' > "+h.live+" && "+
					soonLock(t, putBackHome(h.live, three, "three", "")), false, true)
				if codes[1] != 0 {
					t.Fatalf("met behind program %d, the other run exited %d saying %q", n, codes[1], said[1])
				}
				if _, err := os.Lstat(broke); err != nil {
					return // no lock of the hold's was broken
				}
				met++
				info, err := os.Stat(h.target)
				h.do(err)
				mode := info.Mode().Perm()
				if got := readAt(h.target); mode != 0o640 || got != h.own && codes[0] != 0 { // held, it is the runs' to write
					t.Errorf("met behind program %d, exited %d: the file holds %q, its mode %o, want the person's own, 640; said %q", n, codes[0], got, mode, said[0])
				}
				if codes[0] == 0 {
					if started > alone[h.argv[0]] {
						again++
					}
					if got := readAt(two); got != h.own {
						t.Errorf("met behind program %d: the run holds %q, want the person's own; said %q", n, got, said[0])
					}
					putAt(t, h.live, placedRuns)
				} else if !strings.Contains(said[0], "the lock was broken from under") {
					t.Errorf("met behind program %d, exited %d: want why; said %q", n, codes[0], said[0])
				}
				if code, end := h.runs(putBackHome(h.live, two, "two", "")); code != 0 || readAt(h.target) != h.own {
					t.Errorf("met behind program %d, exited %d: after the run's end (%d) the file holds %q; said %q", n, codes[0], code, readAt(h.target), end)
				}
			})
			if met == 0 || again == 0 {
				t.Errorf("a lock was broken %d times, the file looked at from the start again and held %d times: want both", met, again)
			}
		})
	}
}

// NO SCRIPT OPENS A HOME FILE TO WRITE BEFORE THE COPY IT WRITES FROM: `cat COPY > FILE` empties
// FILE, and only then finds COPY gone; with `cat < COPY > FILE` FILE is never opened.
//
// Mutation: name the copy as cat's argument in any of them.
func TestACopyIsOpenedBeforeTheHomeFileItIsWrittenTo(t *testing.T) {
	paths := PathsFor(sandbox.NewFakeSandbox("box"))
	of := regexp.MustCompile(`\bcat (?:-- )?[^-<>|&;()\s][^<>|&;()]*>>? *([^\s;|&)]+)`)
	for name, script := range map[string]string{
		"a hold":                       holdHomeShell("/l", "/h", "box", ""),
		"a put-back":                   putBackHome("/l", "/h", "box", ""),
		"the drop of a dead hold":      dropDeadHold("/l", ""),
		"the skills' hold":             holdRunSkills([]runSkill{{name: "s", file: []byte("s")}}, "/skills", func(n string) string { return "/held/" + n }, paths),
		"a launch's settings again":    launchedStands(homeSettings{live: "/l", held: "/h"}, paths),
		"Muse Code's settings again":   musePluginStands(paths),
		"Codex's configuration":        codexInstallConfig(paths, "/config"),
		"the text this is to refuse":   `cat "$2" > "$1"`,
		"what is read, not written to": `cat "$2" > /dev/null; x=$(cat "$k"); cat < "$2" > "$1"`,
	} {
		var bad []string
		for _, m := range of.FindAllStringSubmatch(script, -1) {
			if m[1] != "/dev/null" {
				bad = append(bad, m[0])
			}
		}
		if refused := name == "the text this is to refuse"; (len(bad) != 0) != refused {
			t.Errorf("%s: %q open what they write to first", name, bad)
		}
	}
}

// WHAT A HOLD COULD NOT GIVE BACK STAYS HELD, as it says: where a dead run's file lay is a
// directory by the time the hold gives the person's own back, at whatever step it became one. A
// link to one that is put there gives way, or the copy stays held.
//
// Mutation: drop the shared copy whatever came of the put-back.
func TestAHoldKeepsTheCopyItSaysItKeeps(t *testing.T) {
	t.Parallel()
	for _, link := range []bool{false, true} {
		t.Run(map[bool]string{false: "a directory", true: "a link to one"}[link], func(t *testing.T) {
			t.Parallel()
			holdMeetsADirectory(t, link)
		})
	}
}

// holdMeetsADirectory is [TestAHoldKeepsTheCopyItSaysItKeeps] for a directory, or a link to one.
func holdMeetsADirectory(t *testing.T, link bool) {
	t.Helper()
	kept := 0
	underLock(t, func(argv []string) (*placedHome, string, string) {
		h := newPlacedHome(t, argv, "a link")
		died := time.Now().Add(-2 * heldLapseSeconds * time.Second)
		h.aliveAt(died)
		h.do(os.Chtimes(h.target, time.Time{}, died.Add(-time.Minute)))
		h.do(os.RemoveAll(filepath.Dir(h.held))) // the dead run's box is gone
		return h, h.target, holdHomeShell(h.live, h.root+"/two/.crewlet/held.json", "two", "")
	}, func(h *placedHome, n int, path, cmd string) {
		at, was := h.root+"/a-directory", h.root+"/was"
		becomes := "rm -f " + path + " && mkdir " + path
		if link {
			becomes = "mkdir " + at + " && { cp " + path + " " + was + " 2> /dev/null || :; } && rm -f " + path + " && ln -s " + at + " " + path
		}
		codes, said, _ := whileProgram(t, h.argv, n, cmd, becomes, false, true)
		if codes[1] != 0 {
			t.Fatalf("behind program %d the other exited %d saying %q", n, codes[1], said[1])
		}
		if in, _ := os.ReadDir(at); link && len(in) != 0 {
			t.Errorf("behind program %d: %q is in the directory", n, in)
		}
		// Given back before the link came, or in its place since; what came then is not the hold's.
		if link && (readAt(was) == h.own || readAt(path) == h.own) || !link && !strings.Contains(said[0], "Move that away for the next launch to put your own back") {
			return
		}
		kept++
		if got := readAt(path + heldShared); got != h.own {
			t.Errorf("behind program %d, exited %d: the shared copy holds %q, want the person's own; said %q", n, codes[0], got, said[0])
		}
	})
	if kept == 0 && !link {
		t.Error("no hold met a directory as it gave the file back")
	}
}

// A PUT-BACK WHOSE RECORD OF WHAT GOES ASIDE CANNOT BE WRITTEN, on a full disk, says so and leaves
// what stands there, and no name it took: however often it is tried, and once there is room it is
// finished.
//
// Mutations, each red: leave the name taken; say nothing.
func TestAPutBackWithNoRoomForItsRecordLeavesNoEmptyFile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ layout, change string }{
		"a link saved over":    {"a link", "replaced by a file, as sed -i does"},
		"a file that was none": {"no file", "nothing done"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, c.layout)
				placedChanges[c.change].does(h)
				h.aged()
				stands := readAt(h.live)
				for try := range 3 {
					_ = os.Remove(h.held + heldMoved)
					h.do(os.Symlink("/dev/full", h.held+heldMoved))
					code, said := h.runs(h.putBack(false))
					if code == 0 || !strings.Contains(said, h.held+heldMoved+" could not be written") || readAt(h.live) != stands {
						t.Errorf("try %d exited %d saying %q, %s reading %q; want it left as it stands, said", try, code, said, h.live, readAt(h.live))
					}
					if left := h.kept(); len(left) != 0 {
						t.Errorf("try %d left %q", try, left)
					}
				}
				_ = os.Remove(h.held + heldMoved)
				h.ends()
				h.backAsItWas()
			})
		})
	}
}

// A LINK COMES BACK THOUGH ANOTHER RUN CAME WHILE IT WAS AWAY: a put-back cut short with the path
// empty leaves it to a run that finds no file there, and that hold carries the link from the box's
// next clear on, whoever ends last, or drops it for dead.
//
// Mutations, each red: end the clear with the link not noted; remove the file and make no link;
// hold the path once it is the link again.
func TestALinkComesBackThoughARunFoundNoFileThere(t *testing.T) {
	t.Parallel()
	ends := func(h *placedHome, name string) {
		h.t.Helper()
		if code, said := h.runs(putBackHome(h.live, h.root+"/"+name+"/.crewlet/held.json", name, "")); code != 0 {
			h.t.Fatalf("the end of %s exited %d saying %q", name, code, said)
		}
	}
	holds := func(h *placedHome, name string) {
		h.t.Helper()
		if code, said := h.runs(holdHomeShell(h.live, h.root+"/"+name+"/.crewlet/held.json", name, "")); code != 0 {
			h.t.Fatalf("the hold of %s exited %d saying %q", name, code, said)
		}
	}
	for name, last := range map[string]func(h *placedHome){
		"the run ends": func(h *placedHome) { ends(h, "two") },
		"the box runs again and ends last": func(h *placedHome) {
			holds(h, "again")
			ends(h, "two")
			putAt(h.t, h.live, placedRuns)
			ends(h, "again")
		},
		"the run dies": func(h *placedHome) {
			signs, _ := filepath.Glob(h.live + heldShared + ".d/*")
			for _, at := range signs {
				h.do(os.Chtimes(at, time.Time{}, time.Now().Add(-2*heldLapseSeconds*time.Second)))
			}
			h.do(os.RemoveAll(h.root + "/two"))
			holds(h, "three")
			if got := readAt(h.root + "/three/.crewlet/held.json"); got != h.own {
				h.t.Errorf("the next run holds %q, want the person's own", got)
			}
			putAt(h.t, h.live, placedRuns)
			ends(h, "three")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newPlacedHome(t, argv, "a link")
				placedChanges["replaced by a file, as sed -i does"].does(h)
				h.aged()
				met, noted := 0, 0
				for _, step := range h.steps(h.putBack(false)) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					if _, err := os.Lstat(h.live); err == nil {
						continue // the path is not empty there
					}
					met++
					holds(h, "two")
					putAt(t, h.live, placedRuns)
					if said := h.over(true); strings.Contains(said, "makes it the link as it ends") {
						noted++
					}
					last(h)
					to, _ := os.Readlink(h.live)
					beside, _ := filepath.Glob(h.live + heldShared + "*")
					if to != h.link || readAt(h.target) != h.own || len(beside) != 0 {
						t.Fatalf("cut short as it started %s: the path leads to %q, want %q; the file holds %q; still held: %q", step.program, to, h.link, readAt(h.target), beside)
					}
				}
				if met == 0 || noted == 0 {
					t.Errorf("the path was empty at %d steps, the link noted at %d: want both", met, noted)
				}
			})
		})
	}
}

// A LINK THAT COMES AS A FILE IS GIVEN BACK IS NOT WRITTEN THROUGH, behind whatever program of the
// put-back, whether the run's own end, the box's next clear, a look or another run's hold gives it
// back, or as a link leading nowhere is held: the file it leads to keeps its text, its mode and its time, and
// the link stands once that run has ended, or the person's own is back and it is said where it led.
//
// Mutations, each red: ask for no link before the write; before the mode is narrowed; before it is
// set again; leave the file as it is where one is found; go by the link first read where another is
// moved aside; hold the text of the file it leads to.
func TestALinkPutThereWithinAPutBackIsNotWrittenThrough(t *testing.T) {
	t.Parallel()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for name, c := range map[string]struct {
		layout, by string
		other      bool // the home's path is a link elsewhere before
	}{
		"a file, the run's end":                  {"a file", "end", false},
		"a file, the clear":                      {"a file", "clear", false},
		"a file, a look":                         {"a file", "look", false},
		"a file, a hold":                         {"a file", "hold", false},
		"a link, the clear":                      {"a link", "clear", false},
		"a file gone, no hard links":             {"a file", "clear", false},
		"a file with its mode alone changed":     {"a file", "clear", false},
		"no file, the clear":                     {"no file", "clear", false},
		"a link leading nowhere, the run's end":  {"a link leading nowhere", "end", false},
		"a link leading nowhere, the clear":      {"a link leading nowhere", "clear", false},
		"a link leading nowhere, a look":         {"a link leading nowhere", "look", false},
		"a link leading nowhere, a hold":         {"a link leading nowhere", "hold", false},
		"a link leading nowhere, the first hold": {"a link leading nowhere", "first hold", false},
		"another link by then, the run's end":    {"a link leading nowhere", "end", true},
		"another link by then, the clear":        {"a file", "clear", true},
		"another link by then, a look":           {"a link leading nowhere", "look", true},
		"the home's link another by then, clear": {"a link", "clear", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			back := 0
			for n, steps := 1, 1; n <= steps; n++ {
				h := newPlacedHome(t, shells[n%len(shells)], c.layout)
				at, theirs, link := h.holds, h.theirs+"/settings.json", ""
				if at == h.live || c.other {
					at, link = h.live, h.link
				}
				if h.do(os.Chmod(at, 0o604)); c.other { //nolint:gosec // neither the person's mode nor theirs
					h.points(at, h.theirs+"/gone.json")
				}
				h.do(os.Chmod(theirs, 0o640)) //nolint:gosec // a mode no put-back would give it
				links := ""
				switch name {
				case "a file gone, no hard links":
					h.do(os.Remove(at))
					links = noHardLinks
				case "a file with its mode alone changed":
					h.do(os.WriteFile(at, []byte(h.own), 0o604)) //nolint:gosec // as above
				}
				h.aged()
				h.do(os.Chtimes(theirs, time.Time{}, time.Unix(1e9, 0))) // no time a put-back would give it
				cmd := h.putBack(c.by == "clear")
				if c.by != "end" && c.by != "clear" {
					cmd = h.overDead(c.by)
				}
				// No text is copied through a link at the path: a hold killed then would have it for the person's.
				copied := h.root + "/copied"
				cmd = `cp() { [ ! -L "$1" ] || echo "$1" > ` + copied + `; command cp "$@"; }; ` + links + cmd
				was, err := os.Stat(theirs)
				h.do(err)
				codes, said, started := whileProgram(t, h.argv, n, cmd, "rm -f "+at+" && ln -s "+theirs+" "+at, false, true)
				if steps = started; n > steps {
					break
				}
				if strings.HasSuffix(c.by, "hold") && codes[0] == 0 {
					code, end := h.runs(putBackHome(h.live, h.two(), "two", ""))
					codes[0], said[0] = code, said[0]+end
				}
				if by := readAt(copied); by != "" {
					t.Fatalf("put there behind program %d of %d: a text was copied by way of %s", n, steps, by)
				}
				is, err := os.Stat(theirs)
				h.do(err)
				if got := readAt(theirs); got != placedTheirs || is.Mode().Perm() != 0o640 || !is.ModTime().Equal(was.ModTime()) {
					t.Fatalf("put there behind program %d of %d, exited %v: the file it leads to reads %q with mode %o, its time kept: %t", n, steps, codes, got, is.Mode().Perm(), is.ModTime().Equal(was.ModTime()))
				}
				if to, _ := os.Readlink(at); to == theirs && (codes[0] == 0 || strings.Contains(said[0], stopped)) {
					continue
				}
				back++
				if to, _ := os.Readlink(at); to != link || readAt(at) != h.own || codes[0] != 0 || !strings.Contains(said[0], " led to "+theirs) {
					t.Fatalf("put there behind program %d of %d, exited %v: the path leads to %q and reads %q, want %q, %q and the link said; said %q", n, steps, codes, to, readAt(at), link, h.own, said[0])
				}
			}
			if back == 0 {
				t.Error("no put-back met the link")
			}
		})
	}
}

// stopped is what a put-back says that finds something at the path as it makes the link again: that
// stands, and the link stays held for the next.
const stopped = " was not made the link to "

// two is where another run's hold keeps what it holds.
func (h *placedHome) two() string { return h.root + "/two/.crewlet/held.json" }

// overDead is what gives the file back of a run dead long since, whose box is gone: a look, or
// another run's hold; or a first hold, that run cleared before.
func (h *placedHome) overDead(by string) string {
	h.t.Helper()
	if by == "first hold" {
		h.over(true)
		return holdHomeShell(h.live, h.two(), "two", "")
	}
	h.aliveAt(time.Now().Add(-10 * time.Minute))
	h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && !strings.Contains(at, heldShared) {
			err = os.Chtimes(at, time.Time{}, time.Now().Add(-20*time.Minute))
		}
		return err
	}))
	h.do(os.RemoveAll(filepath.Dir(h.held)))
	return map[string]string{"look": dropDeadHold(shellword.Quote(h.live), ""), "hold": holdHomeShell(h.live, h.two(), "two", "")}[by]
}

// A SAVE THAT LANDS AS A DEAD RUN'S HOLD IS GIVEN BACK STANDS, OR IS KEPT, OR IS SAID TO BE GONE, at
// whatever step it comes, whether the box's next clear, a look or another run's hold gives it back:
// each asks again what it moves aside, or is about to write over, whether that changed since. So
// does the hold of a link leading nowhere of what stands there last, up to its last question, and
// that run's end then leaves the save. One kept is its owner's alone to read.
//
// Mutations, each red: leave one that is only named as open as it was; go by the first look where a file is removed, where it is written as it
// stands, where that is the piece of a put-back cut short, where a link goes back over a file that
// read as the person's own, or where a link made way that a file has replaced since; hold a path
// as the link it was; hold what stands where a dead run's link was just made again as that run's.
func TestASaveWithinAPutBackIsNeverLostUnsaid(t *testing.T) {
	t.Parallel()
	const saved, gone = "{\"theme\":\"saved just now\"}\n", "If you edited it since, that edit is gone"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for name, c := range map[string]struct {
		layout, by string
		stands     string // what stands at the path by then, where not the run's
	}{
		"a file, the clear":                      {"a file", "clear", ""},
		"no file, the clear":                     {"no file", "clear", ""},
		"a link, the clear":                      {"a link", "clear", ""},
		"a link leading nowhere, the clear":      {"a link leading nowhere", "clear", ""},
		"a link saved over, the clear":           {"a link", "clear", "the person's own"},
		"a link made another, the clear":         {"a link leading nowhere", "clear", "a link"},
		"a file cut short, the clear":            {"a file", "clear", "a piece"},
		"a file, a look":                         {"a file", "look", ""},
		"no file, a look":                        {"no file", "look", ""},
		"a file, a hold":                         {"a file", "hold", ""},
		"no file, a hold":                        {"no file", "hold", ""},
		"a link leading nowhere, a look":         {"a link leading nowhere", "look", ""},
		"a link leading nowhere, a hold":         {"a link leading nowhere", "hold", ""},
		"a link leading nowhere, the first hold": {"a link leading nowhere", "first hold", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for n, steps := 1, 1; n <= steps; n++ {
				h := newPlacedHome(t, shells[n%len(shells)], c.layout)
				at, two := h.holds, h.two()
				switch c.stands {
				case "the person's own":
					h.do(os.Remove(h.live))
					putAt(t, h.live, h.own)
					at = h.live
				case "a link":
					h.points(h.live, h.theirs+"/gone.json")
				case "a piece":
					putAt(t, h.live, h.own[:4])
					info, err := os.Stat(h.live)
					h.do(err)
					putAt(t, h.held+heldBegun, fmt.Sprintf(":%d", info.Sys().(*syscall.Stat_t).Ino))
				}
				h.aged()
				cmd := h.putBack(true)
				if c.by != "clear" {
					cmd = h.overDead(c.by)
				}
				codes, said, started := whileAt(t, h.argv, n, cmd, "printf '%s' "+shellword.Quote(saved)+" > "+at+".new && chmod 644 "+at+".new && mv -f "+at+".new "+at, false)
				if steps = started; n > steps {
					break
				}
				if c.layout == "a link leading nowhere" && strings.HasSuffix(c.by, "hold") {
					if n > steps-holdLetsGo {
						continue
					}
					code, end := h.runs(putBackHome(h.live, two, "two", ""))
					if codes[0] += code; codes[0] != 0 && !strings.Contains(said[0], stopped) {
						t.Fatalf("saved as program %d of %d started, the hold and its end exited %d saying %q", n, steps, codes[0], said[0]+end)
					}
					said[0] += end
				}
				aside, kept := h.kept()[saved]
				if is, err := os.Stat(aside); kept && (err != nil || is.Mode().Perm() != 0o600) {
					t.Errorf("saved as program %d of %d started, %s has the mode %v (%v), want it its owner's alone", n, steps, aside, is.Mode(), err)
				}
				if !kept && readAt(at) != saved && readAt(two) != saved && !strings.Contains(said[0], gone) {
					t.Fatalf("saved as program %d of %d started, exited %v: the file reads %q and nothing says the save is gone: %q", n, steps, codes, readAt(at), said[0])
				}
			}
		})
	}
}

// holdLetsGo is how many programs a hold starts behind its last look at the path, to give its lock
// back: what stands there from then on is taken for its run's.
const holdLetsGo = 2
