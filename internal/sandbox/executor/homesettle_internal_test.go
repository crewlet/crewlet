package executor

import (
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// runsLine is what a launch adds to the settings, which [linesHelper] takes out again.
const runsLine = "run\n"

// linesHelper stands in for the note helper: a settings file is its lines, the run's among them.
const linesHelper = `#!/bin/sh
while [ $# -gt 0 ]; do case $1 in -now) n=$2;; -out) o=$2;; -kept) k=$2;; -none) x=$2;; -base) l=$2.ran/launched;; esac; shift; done
: > "$o"
while IFS= read -r line; do
  if { [ ! -e "$x" ] && grep -qxF -- "$line" "$k"; } || ! grep -qxF -- "$line" "$l"; then printf '%s\n' "$line" >> "$o"; fi 2> /dev/null
done < "$n"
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
	if code, said := h.runs(launch); code != 0 || readAt(h.target) != h.own+runsLine {
		h.t.Fatalf("the launch exited %d saying %q, the file reading %q", code, said, readAt(h.target))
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
	}{
		"a line added":               {[]string{"dash"}, "a file", "own\nmine\nrun\n", "own\nmine\n"},
		"a line gone":                {[]string{"busybox", "sh"}, "a file", "mine\nrun\n", "mine\n"},
		"through a link":             {[]string{"bash"}, "a link", "own\nmine\nrun\n", "own\nmine\n"},
		"where there was no file":    {[]string{"mksh"}, "no file", "mine\nrun\n", "mine\n"},
		"the file deleted":           {[]string{"dash"}, "a file", "", ""},
		"nothing changed":            {[]string{"mksh"}, "a file", "own\nrun\n", "own\n"},
		"nothing, with no file then": {[]string{"bash"}, "no file", "run\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, launch, back := launchedHome(t, c.argv, c.layout)
			h.launches(launch)
			h.do(os.Remove(h.target))
			if c.left != "" {
				putAt(t, h.target, c.left)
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
// comes back byte for byte, nothing kept beside it. So it does where the file then held what another
// run's launch had written, which that launch's record no longer says.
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
				if h.isBack(false, "", said); code != 0 || t.Failed() {
					t.Fatalf("killed as it started %s, the put-back exited %d saying %q", step.program, code, said)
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
// before it. Between the last look at the file and the write behind it, it is past help.
//
// Mutation, red: write without looking whether the file still reads as it did.
func TestASaveWithinALaunchOrItsEndStays(t *testing.T) {
	t.Parallel()
	const pastHelp = 1
	for _, within := range []string{"the launch", "the end"} {
		for _, shell := range []string{"dash", "mksh"} {
			t.Run(within+", "+shell, func(t *testing.T) {
				t.Parallel()
				lost, met := []int{}, 0
				for n, steps := 1, 1; n <= steps; n++ {
					h, launch, back := launchedHome(t, []string{shell}, "a file")
					want, cmd := "own\nlate\n", launch
					if within == "the end" {
						h.launches(launch)
						putAt(t, h.target, "own\nmine\nrun\n")
						want, cmd = "own\nmine\nlate\n", back
					}
					var codes [2]int
					var said [2]string
					at := shellword.Quote(h.live)
					codes, said, steps = whileAt(t, h.argv, n, cmd, "{ grep -v '^run$' "+at+"; echo late; ! grep '^run$' "+at+"; } > "+at+".new; mv -f "+at+".new "+at, false)
					if n > steps {
						break
					}
					met++
					code, heard := h.runs(back)
					if codes[0] != 0 || code != 0 {
						t.Fatalf("saved as program %d of %d started, it exited %d saying %q, and the put-back past it %d saying %q", n, steps, codes[0], said[0], code, heard)
					}
					if got := readAt(h.target); got != want {
						lost = append(lost, n)
						t.Logf("saved as program %d of %d started, the file ends as %q", n, steps, strings.TrimSpace(got))
					}
				}
				if met == 0 || len(lost) > pastHelp {
					t.Errorf("of %d saves those at programs %v are not there as made, want that of %d of them at most", met, lost, pastHelp)
				}
			})
		}
	}
}
