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

// runsLine is what a launch adds to the settings, which [linesHelper] takes out again.
const runsLine = "run\n"

// linesHelper stands in for the note helper: a settings file is its lines, the run's among them, and
// the copy as the launch left it is what each look starts at. A line of its own is kept where every text
// has it, the file's and one saved over a link to it, and one somebody added where any has. With no
// record of a launch, the copy is what the file held.
const linesHelper = `#!/bin/sh
umask 077
while [ $# -gt 0 ]; do case $1 in -now) n=$2;; -out) o=$2;; -kept) k=$2;; -none) x=$2;; -base) r=$2.ran;; esac; shift; done
l=$r/launched b=$k; [ ! -e "$x" ] || b=
if [ -e "$r/first" ]; then b=$r/first; elif [ -e "$r/nofirst" ]; then b=; fi
[ -d "$r" ] || l=${b:-/dev/null}
if [ -n "$n" ] && [ ! -s "$n" ] && [ -n "$b" ]; then echo "crewlet: it was left empty" >&2; exit 12; fi
tells() { # TEXT LAUNCHED: the lines of TEXT that are no launch's, and the copy's that LAUNCHED did not know
  while IFS= read -r line; do
    if { [ -n "$b" ] && grep -qxF -- "$line" "$b"; } || ! grep -qxF -- "$line" "$2"; then printf '%s\n' "$line"; fi 2> /dev/null
  done < "$1"
  [ -z "$b" ] || while IFS= read -r line; do
    grep -qxF -- "$line" "$1" || grep -qsxF -- "$line" "$2" || printf '%s\n' "$line"
  done < "$b"
}
if [ -n "$n" ]; then tells "$n" "$l"; elif [ -n "$b" ]; then cat "$b"; fi > "$o"
for v in "$r"/over.*; do
  [ -d "$v" ] || continue
  tells "$v/text" "$v/launched" > "$o.2"
  { while IFS= read -r line; do
      if [ -z "$b" ] || ! grep -qxF -- "$line" "$b" || grep -qxF -- "$line" "$o.2"; then printf '%s\n' "$line"; fi
    done < "$o"
    while IFS= read -r line; do
      { [ -n "$b" ] && grep -qxF -- "$line" "$b"; } || grep -qxF -- "$line" "$o" || printf '%s\n' "$line"
    done < "$o.2"
  } > "$o.3" 2> /dev/null; mv -f "$o.3" "$o"; rm -f "$o.2"
done
[ ! -s "$o" ] || [ ! -e "$x" ] && [ "$(cat "$o")" = "$(cat "$k" 2> /dev/null)" ] || exit 10
rm -f "$o"
`

// launchedHome is a home whose settings file a run holds, the person's own standing there yet, and
// the shell that has it hold what the run's launch wrote, and that gives it back.
func launchedHome(t *testing.T, argv []string, layout string) (h *placedHome, launch, back string) {
	t.Helper()
	h = newPlacedHome(t, argv, layout)
	h.do(os.Remove(h.target))
	if h.own != "" {
		h.own = "own\n"
		putAt(t, h.target, h.own)
		for _, copied := range []string{h.held, h.holds + heldShared} {
			putAt(t, copied, h.own)
		}
	}
	p := Paths{Home: h.root + "/box", Box: "box"}
	putAt(t, p.LaunchedSettings(), h.own+runsLine)
	s := h.settingsOf("box", h.held)
	writeHostProgram(t, s.helper, []byte(linesHelper), 0o700)
	return h, launchedStands(s, p) + "ownhome", s.putBack()
}

// settingsOf is the home's settings file as box holds it at held.
func (h *placedHome) settingsOf(box, held string) homeSettings {
	return homeSettings{harness: "muse-code", live: h.live, held: held, helper: h.root + "/helper", home: h.root, box: box}
}

// launches runs launch, which has the file hold what the run's launch wrote.
func (h *placedHome) launches(launch string) {
	h.t.Helper()
	if code, said := h.runs(launch); code != 0 || strings.ReplaceAll(readAt(h.target), "\n\n", "\n") != h.own+runsLine {
		h.t.Fatalf("the launch exited %d saying %q, the file reading %q", code, said, readAt(h.target))
	}
}

// startsAnew returns what puts the home back as it stands now, its holds fresh: a case that runs a script
// once for each program it starts launches once.
func (h *placedHome) startsAnew() func() {
	h.t.Helper()
	now := h.t.TempDir() + "/now"
	cp := func(from, to string) {
		h.t.Helper()
		if out, err := exec.CommandContext(h.t.Context(), "cp", "-a", from, to).CombinedOutput(); err != nil { //nolint:gosec // the test's own directories
			h.t.Fatalf("cp: %v, %s", err, out)
		}
	}
	cp(h.root, now)
	return func() {
		h.t.Helper()
		h.do(os.RemoveAll(h.root))
		cp(now, h.root)
		held, err := filepath.Glob(h.holds + heldShared + ".d/*")
		h.do(err)
		for _, entry := range held {
			h.do(os.Chtimes(entry, time.Now(), time.Now()))
		}
	}
}

// A CHANGE IS TAKEN UP WHEREVER THE PUT-BACK IS KILLED: the next finds the file, the copy or both
// with it, and ends with the change in place, the run's own gone and nothing left beside the file.
//
// Mutations, each red: give the file back before the copy has the change; take the beginning a killed
// put-back wrote for somebody's text.
func TestAChangeIsTakenUpWhereverAPutBackIsKilled(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		argv         []string
		layout, left string // what stands there as the run ends, "" for no file
		want         string
		over         string // what was saved over the link by then
	}{
		"a line added":               {[]string{"dash"}, "a file", "own\nmine\nrun\n", "own\nmine\n", ""},
		"a line gone":                {[]string{"busybox", "sh"}, "a file", "mine\nrun\n", "mine\n", ""},
		"through a link":             {[]string{"bash"}, "a link", "own\nmine\nrun\n", "own\nmine\n", ""},
		"where there was no file":    {[]string{"mksh"}, "no file", "mine\nrun\n", "mine\n", ""},
		"the file deleted":           {[]string{"dash"}, "a file", "", "", ""},
		"nothing changed":            {[]string{"mksh"}, "a file", "own\nrun\n", "own\n", ""},
		"nothing, with no file then": {[]string{"bash"}, "no file", "run\n", "", ""},
		"over the link":              {[]string{"dash"}, "a link", "own\nrun\n", "own\nmine\n", "own\nmine\nrun\n"},
		"over the link and behind":   {[]string{"mksh"}, "a link to a link", "own\nmine\nrun\n", "own\nmine\nlate\n", "own\nlate\nrun\n"},
		"over a linked directory's":  {[]string{"busybox", "sh"}, "a link in a linked directory", "own\nrun\n", "mine\n", "mine\nrun\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, launch, back := launchedHome(t, c.argv, c.layout)
			h.launches(launch)
			h.do(os.Remove(h.target))
			if c.left != "" {
				putAt(t, h.target, c.left)
			}
			if c.over != "" {
				h.savedOver(h.live, c.over)
			}
			h.own = c.want
			finished := map[string]bool{}
			for _, step := range h.steps(back) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				left := h.asLeft()
				if finished[left] {
					continue
				}
				finished[left] = true
				code, said := h.runs("che=1 chl=1; " + back)
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				if h.isBack(false, "", step.said+said); code != 0 || t.Failed() {
					t.Fatalf("killed as it started %s, the next put-back exited %d saying %q; it had left\n%s", step.program, code, said, left)
				}
			}
		})
	}
}

// A LAUNCH KILLED AS IT WRITES THE SETTINGS IS NOBODY'S CHANGE, at whatever step: the person's own
// comes back byte for byte, nothing kept beside it and nothing said. So it does where the file then held
// what another run's launch had written, which that launch's record no longer says.
//
// Mutations, each red: write the file before its record; take the beginning of what the launch
// wrote, or what stood there before it, for somebody's text; leave a record that was never moved
// into its place out of account.
func TestALaunchKilledAsItWritesTheSettingsIsNobodysChange(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		argv   []string
		layout string
		over   bool // another run's launch wrote the file before
	}{
		"a file":                      {argv: []string{"dash"}, layout: "a file"},
		"a link":                      {argv: []string{"mksh"}, layout: "a link"},
		"no file":                     {argv: []string{"busybox", "sh"}, layout: "no file"},
		"a linked directory":          {argv: []string{"bash"}, layout: "a linked directory"},
		"a file, over another run's":  {[]string{"mksh"}, "a file", true},
		"no file then, another run's": {[]string{"dash"}, "no file", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, launch, back := launchedHome(t, c.argv, c.layout)
			if c.over {
				wrote := Paths{Home: h.root + "/box", Box: "box"}.LaunchedSettings()
				putAt(t, wrote, h.own+"earlier\n")
				if code, said := h.runs(launch); code != 0 || readAt(h.target) != h.own+"earlier\n" {
					t.Fatalf("the earlier launch exited %d saying %q, the file reading %q", code, said, readAt(h.target))
				}
				putAt(t, wrote, h.own+runsLine)
			}
			for _, step := range h.steps(launch) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				code, said := h.runs("che=1 chl=1; " + back)
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				if h.isBack(false, "", said); code != 0 || said != "" || t.Failed() {
					t.Fatalf("killed as it started %s, the put-back exited %d saying %q, want nothing said", step.program, code, said)
				}
			}
		})
	}
}

// WHAT A DEAD RUN'S LAUNCH WROTE SAYS NOTHING OF THE NEXT HOLD, which goes on from the copy the dead
// one's put-back left: a text that reads like it, saved since, is somebody's.
//
// Mutation, red: leave the launch's record beside the copy once the file is given back.
func TestADeadRunsLaunchIsForgottenByTheNextHold(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h, launch, _ := launchedHome(t, argv, "a file")
		h.launches(launch)
		h.do(os.Remove(h.held + heldToken)) // its box is gone
		lapse(t, h.holds+heldShared+".d/*")
		next := h.settingsOf("next", h.root+"/next-held")
		if code, said := h.runs(holdHomeShell(next.live, next.held, next.box, next.settle())); code != 0 || readAt(h.target) != h.own {
			t.Fatalf("the next hold exited %d saying %q, the file reading %q", code, said, readAt(h.target))
		}
		putAt(t, h.target, h.own+runsLine)
		if code, said := h.runs(next.putBack()); code != 0 || readAt(h.target) != h.own+runsLine {
			t.Errorf("the put-back exited %d saying %q, and the file reads %q, want what was saved", code, said, readAt(h.target))
		}
	})
}

// A SAVE WITHIN A LAUNCH OR A PUT-BACK STAYS, at whatever program it comes, beside what was changed
// before it or in place of it, an earlier look having taken that up. Between the last look at the file
// and the write behind it, it is past help.
//
// Mutations, each red: write without looking whether the file still reads as it did; have a look start
// at the copy an earlier one changed; take a file left empty for one all of whose lines were removed;
// have the launch write a file saved over the link, in its place.
func TestASaveWithinALaunchOrItsEndStays(t *testing.T) {
	t.Parallel()
	const pastHelp = 1
	shells := [][]string{{"dash"}, {"mksh"}} // by turns: a step is the same in both
	// The run's line is in what is saved as long as it is in the file.
	saves := func(lines ...string) string {
		return "{ printf '" + strings.Join(lines, "\\n") + "\\n'; ! grep '^run$' AT; } > AT.new; mv -f AT.new AT"
	}
	const adds = "{ grep -v '^run$' AT; echo late; ! grep '^run$' AT; } > AT.new; mv -f AT.new AT"
	for within, c := range map[string]struct {
		before string // what stands there as the end begins, "-" for the launch itself
		save   string // the shell saving AT
		want   string
	}{
		"the launch":                           {"-", adds, "own\nlate\n"},
		"the launch, over the link":            {"-", adds, "own\nlate\n"},
		"the end, over the link":               {"own\nmine\nrun\n", adds, "own\nmine\nlate\n"},
		"the end":                              {"own\nmine\nrun\n", adds, "own\nmine\nlate\n"},
		"the end, taking an added line back":   {"own\nmine\nrun\n", saves("own"), "own\n"},
		"the end, putting a removed line back": {"mine\nrun\n", saves("own", "mine"), "own\nmine\n"},
		"the end, putting a changed line back": {"other\nrun\n", saves("own"), "own\n"},
		"the end, writing what was left empty": {"", saves("own", "mine"), "own\nmine\n"},
		"the end, making a deleted file anew":  {"gone", saves("own", "mine"), "own\nmine\n"},
		"the end, making it as it was before":  {"gone", saves("own"), "own\n"},
	} {
		t.Run(within, func(t *testing.T) {
			t.Parallel()
			layout := "a file"
			if strings.Contains(within, "over the link") {
				layout = "a link"
			}
			h, launch, back := launchedHome(t, shells[0], layout)
			cmd := launch
			if c.before != "-" {
				h.launches(launch)
				if cmd = back; c.before == "gone" {
					h.do(os.Remove(h.target))
				} else {
					putAt(t, h.target, c.before)
				}
			}
			anew := h.startsAnew()
			lost, met, linked := []int{}, 0, 0
			for n, steps := 1, 1; n <= steps; n++ {
				anew()
				h.argv = shells[n%len(shells)]
				var codes [2]int
				var said [2]string
				at := shellword.Quote(h.live)
				codes, said, steps = whileAt(t, h.argv, n, cmd, strings.ReplaceAll(c.save, "AT", at), false)
				if n > steps {
					break
				}
				met++
				if to, _ := os.Readlink(h.live); to != "" {
					linked++
				}
				code, heard := h.runs(back)
				if codes[0] != 0 || code != 0 {
					t.Fatalf("saved as program %d of %d started, it exited %d saying %q, and the put-back past it %d saying %q", n, steps, codes[0], said[0], code, heard)
				}
				// Saved over the link once the file was given back, it is the person's own file there.
				if got := readAt(h.live); got != c.want {
					lost = append(lost, n)
					t.Logf("saved as program %d of %d started, the file ends as %q", n, steps, strings.TrimSpace(got))
				}
			}
			if met == 0 || len(lost) > pastHelp {
				t.Errorf("of %d saves those at programs %v are not there as made, want that of %d of them at most", met, lost, pastHelp)
			}
			// The next run at that path is to find the link.
			if strings.Contains(within, "over the link") && linked < met/2 {
				t.Errorf("of %d saves over the link %d found it made again, want half of them", met, linked)
			}
		})
	}
}

// A SAVE AFTER A PUT-BACK THAT WAS KILLED COUNTS, whatever that one had taken up already, and wherever it
// was killed: it takes a change back that the first had found, with another run holding the file in between
// or not.
//
// Mutation: have a look start at the copy an earlier one changed.
func TestASaveAfterAKilledPutBackCounts(t *testing.T) {
	t.Parallel()
	for _, between := range []bool{false, true} {
		t.Run(map[bool]string{false: "the next end", true: "another run first"}[between], func(t *testing.T) {
			t.Parallel()
			h, launch, back := launchedHome(t, []string{"dash"}, "a file")
			h.launches(launch)
			putAt(t, h.target, "mine\nown\nrun\n")
			finished := map[string]bool{}
			for _, step := range h.steps(back) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				left := h.asLeft()
				if finished[left] {
					continue
				}
				finished[left] = true
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				ends := "che=1 chl=1; " + back
				if between {
					if entries, _ := os.ReadDir(h.holds + heldShared + ".d"); len(entries) != 0 {
						h.do(os.RemoveAll(h.held + heldToken))
						lapse(t, h.holds+heldShared+".d/*")
					}
					next := h.settingsOf("next", h.root+"/next-held")
					p := Paths{Home: h.root + "/next", Box: "next"}
					code, said := h.runs(holdHomeShell(next.live, next.held, next.box, next.settle()))
					putAt(t, p.LaunchedSettings(), "mine\nown\n"+runsLine)
					if code == 0 {
						code, said = h.runs(launchedStands(next, p) + "ownhome")
					}
					if got := readAt(h.target); code != 0 || got != "mine\nown\n"+runsLine {
						t.Fatalf("killed as it started %s, the next launch ended %d saying %q, the file reading %q", step.program, code, said, got)
					}
					ends = next.putBack()
				}
				save := "own\n"
				if strings.HasSuffix(readAt(h.target), runsLine) {
					save += runsLine
				}
				putAt(t, h.target, save)
				if code, said := h.runs(ends); code != 0 || readAt(h.target) != "own\n" {
					t.Fatalf("killed as it started %s and saved again, the next end exited %d saying %q, the file reading %q", step.program, code, said, readAt(h.target))
				}
			}
		})
	}
}

// A LAUNCH KILLED AS IT DROPS AN EARLIER RUN'S RECORD LEAVES NONE OF ITS OWN BEHIND, however much of that
// record is gone by then.
//
// Mutation, red: remove the earlier record where it stands.
func TestALaunchKilledWithinARecordsRemovalLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h, launch, back := launchedHome(t, argv, "a file")
		wrote := Paths{Home: h.root + "/box", Box: "box"}.LaunchedSettings()
		putAt(t, wrote, h.own+"earlier\n")
		if code, said := h.runs(launch); code != 0 {
			t.Fatalf("the earlier launch exited %d saying %q", code, said)
		}
		putAt(t, wrote, h.own+runsLine)
		// A removal of a whole record goes no further than its first file, and the launch with it.
		const cuts = `rm() { for rmd in "$@"; do if [ -f "$rmd/launched" ] && [ -f "$rmd/whole" ]; then command rm -f "$rmd/launched"; exit 9; fi; done; command rm "$@"; }; `
		if code, said := h.runs(cuts + launch); code == 0 {
			t.Fatalf("the premise: the launch removed no record; it said %q", said)
		}
		h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
		if code, said := h.runs("che=1 chl=1; " + back); code != 0 || said != "" {
			t.Errorf("the put-back exited %d saying %q, want nothing said", code, said)
		}
		h.backAsItWas()
	})
}

// A FILE MADE PRIVATE DURING A RUN STAYS PRIVATE, with a change taken up from it or none, and saved so at whatever
// program its put-back starts; one left as it was has its mode again, though the put-back was killed, and the next.
//
// Mutations, each red: give the copy the home's mode whatever the file's is; ask the mode alone whether
// the file is the one the put-back closed; forget, killed, the mode that one had.
func TestAFileMadePrivateStaysPrivate(t *testing.T) {
	t.Parallel()
	mode := func(t *testing.T, at string) os.FileMode {
		t.Helper()
		info, err := os.Stat(at)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	open := func(t *testing.T, argv []string, layout string) (*placedHome, string) {
		t.Helper()
		h, launch, back := launchedHome(t, argv, layout)
		for _, at := range []string{h.target, h.held, h.holds + heldShared} {
			h.do(os.Chmod(at, 0o644))
		}
		h.launches(launch)
		return h, back
	}
	// A LAUNCH THAT CLOSES THE FILE for its token did so itself, a second one over the first's too.
	// Each writes a text of its own: the same again would write nothing.
	closing := func(h *placedHome, n int) string {
		s := h.settingsOf("box", h.held)
		s.closes = true
		putAt(t, Paths{Home: h.root + "/box", Box: "box"}.LaunchedSettings(), h.own+strings.Repeat("\n", n)+runsLine)
		return launchedStands(s, Paths{Home: h.root + "/box", Box: "box"}) + "ownhome"
	}
	t.Run("closed by its launches", func(t *testing.T) {
		underEveryShell(t, func(t *testing.T, argv []string) {
			for _, launches := range []int{1, 2} {
				for end, want := range map[os.FileMode]os.FileMode{0: 0o644, 0o400: 0o400} {
					h, back := open(t, argv, "a link")
					for n := range launches {
						h.launches(closing(h, n))
						if got := mode(t, h.target); got != 0o600 {
							t.Errorf("launched, the file is %v, want it closed", got)
						}
					}
					if end != 0 {
						h.do(os.Chmod(h.target, end))
					}
					code, said := h.runs(back)
					if got := mode(t, h.target); end == 0 && code != 0 || got != want {
						t.Errorf("%d launches, set to %v, the end exited %d saying %q, the file %v, want %v", launches, end, code, said, got, want)
					}
				}
			}
		})
	})
	t.Run("closed before its launch", func(t *testing.T) {
		underEveryShell(t, func(t *testing.T, argv []string) {
			h, _, back := launchedHome(t, argv, "a file")
			for _, at := range []string{h.target, h.held, h.holds + heldShared} {
				h.do(os.Chmod(at, 0o600))
			}
			h.launches(closing(h, 0))
			code, said := h.runs(back)
			if got := mode(t, h.target); code != 0 || got != 0o600 || readAt(h.target) != h.own {
				t.Errorf("the end exited %d saying %q, the file %v reading %q, want it closed as it was", code, said, got, readAt(h.target))
			}
		})
	})
	inode := func(t *testing.T, at string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "ls", "-di", at).Output() //nolint:gosec // the test's own file
		if err != nil || len(strings.Fields(string(out))) != 2 {
			t.Fatalf("ls -di: %v, %q", err, out)
		}
		return strings.Fields(string(out))[0]
	}
	t.Run("its launch killed", func(t *testing.T) {
		t.Parallel()
		shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
		closed := 0
		for i, argv := range shells {
			h, back := open(t, argv, "a file")
			if i%2 == 1 {
				h.launches(closing(h, 0)) // the one killed is then the second
			}
			was, note := inode(t, h.target), h.holds+heldShared+heldShut
			for _, step := range h.steps(closing(h, 1)) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				// The tree is a copy, so the file is another there.
				if of, is := strings.CutPrefix(readAt(note), was+"\n"); is {
					putAt(t, note, inode(t, h.target)+"\n"+of)
				}
				if mode(t, h.target) == 0o600 {
					closed++
				}
				code, said := h.runs("che=1 chl=1; " + back)
				if got := mode(t, h.target); code != 0 || got != 0o644 || readAt(h.target) != h.own {
					t.Errorf("%v: killed as it started %s, the next clear exited %d saying %q, the file %v reading %q, want it open", argv, step.program, code, said, got, readAt(h.target))
				}
			}
		}
		if closed == 0 {
			t.Error("no kill left the file closed, so nothing is shown")
		}
	})
	t.Run("and nothing else", func(t *testing.T) {
		underEveryShell(t, func(t *testing.T, argv []string) {
			for _, text := range []string{"own\nrun\n", "own\n"} { // as launched, and with the run's taken out
				h, back := open(t, argv, "a file")
				putAt(t, h.target, text)
				h.do(os.Chmod(h.target, 0o600))
				code, said := h.runs(back)
				if got := mode(t, h.target); code != 0 || got != 0o600 || readAt(h.target) != h.own {
					t.Errorf("reading %q then, the end exited %d saying %q, the file %v reading %q", text, code, said, got, readAt(h.target))
				}
			}
		})
	})
	t.Run("a change with it", func(t *testing.T) {
		underEveryShell(t, func(t *testing.T, argv []string) {
			for end, want := range map[os.FileMode]os.FileMode{0o600: 0o600, 0o640: 0o640, 0o644: 0o644, 0o664: 0o644} {
				for _, over := range []bool{false, true} {
					h, back := open(t, argv, "a link")
					at := h.target
					if over {
						at = h.live
						h.savedOver(at, "own\nmine\nrun\n")
					} else {
						putAt(t, at, "own\nmine\nrun\n")
					}
					h.do(os.Chmod(at, end))
					code, said := h.runs(back)
					if got := mode(t, h.target); code != 0 || got != want || readAt(h.target) != "own\nmine\n" {
						t.Errorf("left %v (over the link: %t), the end exited %d saying %q, the file %v reading %q, want %v", end, over, code, said, got, readAt(h.target), want)
					}
				}
			}
		})
	})
	// Left open to more than the copy is, the file is closed for the write.
	for name, left := range map[string]os.FileMode{"saved within the end": 0o600, "saved within the end that closed it": 0o664} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
			met, opened := 0, []int{}
			for n, steps := 1, 1; n <= steps; n++ {
				h, back := open(t, shells[n%len(shells)], "a file")
				h.do(os.Chmod(h.target, left))
				at := shellword.Quote(h.target)
				var codes [2]int
				var said [2]string
				codes, said, steps = whileAt(t, h.argv, n, back, strings.ReplaceAll("( umask 077; { cat AT; echo late; } > AT.new ); mv -f AT.new AT", "AT", at), false)
				if n > steps {
					break
				}
				if !strings.Contains(readAt(h.target), "late") {
					continue // saved between the last look and the write
				}
				met++
				if codes[0] != 0 {
					t.Errorf("saved as program %d of %d started, the end exited %d saying %q", n, steps, codes[0], said[0])
				}
				if mode(t, h.target) != 0o600 {
					opened = append(opened, n)
				}
			}
			// Between the last look at which file it is and the change of its mode, one is past help.
			if met < 5 || len(opened) > 1 {
				t.Errorf("of %d saves those at programs %v are open to others, want that of one of five at most", met, opened)
			}
		})
	}
	t.Run("killed", func(t *testing.T) {

		closed, copied := 0, 0
		for left, want := range map[os.FileMode]os.FileMode{0o644: 0o644, 0o640: 0o640, 0o664: 0o644} {
			h, back := open(t, []string{"dash"}, "a file")
			putAt(t, h.target, "own\nmine\nrun\n")
			h.do(os.Chmod(h.target, left))
			// killed is what a kill at each step of the put-back leaves, the file closed for its write or not.
			killed := func(then func(step homeStep, shut bool)) {
				was, note := inode(t, h.target), h.holds+heldShared+heldShut
				for _, step := range h.steps("che=1 chl=1; " + back) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
					// The tree is a copy, so the file is another there.
					if of, is := strings.CutPrefix(readAt(note), was+"\n"); is {
						putAt(t, note, inode(t, h.target)+"\n"+of)
					}
					then(step, mode(t, h.target) == 0o600)
				}
			}
			ends := func(step homeStep) {
				t.Helper()
				code, said := h.runs("che=1 chl=1; " + back)
				if got := mode(t, h.target); code != 0 || got != want || readAt(h.target) != "own\nmine\n" {
					t.Errorf("left %v and killed as it started %s, the next end exited %d saying %q, the file %v reading %q, want %v", left, step.program, code, said, got, readAt(h.target), want)
				}
			}
			killed(func(step homeStep, shut bool) {
				// Whatever holds the change by then is open to nobody the file is not.
				h.do(filepath.WalkDir(h.root, func(at string, d os.DirEntry, err error) error {
					if err != nil || !d.Type().IsRegular() || at == h.target || !strings.Contains(readAt(at), "mine") {
						return err
					}
					copied++
					if got := mode(t, at); got&^left&0o077 != 0 {
						t.Errorf("left %v and killed as it started %s, %s is %v with the change in it", left, step.program, filepath.Base(at), got)
					}
					return nil
				}))
				if shut {
					if closed++; closed == 1 {
						killed(func(step homeStep, _ bool) { ends(step) }) // and the next one too
						return
					}
				}
				ends(step)
			})
		}
		if closed == 0 || copied == 0 {
			t.Errorf("%d kills left the file closed and %d a copy with the change, so the rest tells nothing", closed, copied)
		}
	})
}

// A LINK PUT THERE BEHIND A SAVE IS NOT FOLLOWED: the put-back that closed the file gives a save made
// in it since its mode again, and never the file somebody's link leads to by then.
//
// Mutation: have a put-back's own closing told by the number alone.
func TestALinkPutThereBehindASaveIsNotFollowed(t *testing.T) {
	t.Parallel()
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	met := 0
	for n, steps := 1, 1; n <= steps; n++ {
		h, launch, back := launchedHome(t, shells[n%len(shells)], "a file")
		for _, at := range []string{h.target, h.held, h.holds + heldShared} {
			h.do(os.Chmod(at, 0o644))
		}
		h.launches(launch)
		h.do(os.Chmod(h.target, 0o664)) // so the put-back closes it
		theirs, armed := h.root+"/theirs.json", h.root+"/armed"
		putAt(t, theirs, "somebody else's\n")
		h.do(os.Chmod(theirs, 0o640))
		at := strings.NewReplacer("AT", shellword.Quote(h.target), "THEIRS", shellword.Quote(theirs), "ARMED", shellword.Quote(armed))
		behind := at.Replace(`ls() { command ls "$@"; hls=$?; [ ! -e ARMED ] || { command rm -f ARMED AT; command ln -s THEIRS AT; }; return "$hls"; }; `)
		_, _, steps = whileAt(t, h.argv, n, behind+back, at.Replace("echo late >> AT; : > ARMED"), false)
		if n > steps {
			break
		}
		if _, err := os.Stat(armed); err == nil {
			continue // no question for the file's number came behind the save
		}
		met++
		info, err := os.Stat(theirs)
		h.do(err)
		if info.Mode().Perm() != 0o640 || readAt(theirs) != "somebody else's\n" {
			t.Fatalf("saved as program %d of %d started: the file the link leads to is %v, reading %q", n, steps, info.Mode(), readAt(theirs))
		}
	}
	if met == 0 {
		t.Error("no link came behind a save, so nothing is shown")
	}
}
