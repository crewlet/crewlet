package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// runsLine is what a launch adds to the settings, which [linesHelper] takes out again.
const runsLine = "run\n"

// linesHelper stands in for the note helper: a settings file is its lines, the run's among them, and
// the copy as the launch left it is what each look starts at. A line of its own is kept where every text
// has it, the file's and one saved over a link to it, and one somebody added where any has. One saved after another there
// changes what is made by then, by what it has otherwise than the text it was held to. What the file had as that link was made
// again (`beside`) is the file's alone to say. With no
// record of a launch, the copy is what the file held. A launch's record that lacks what it wrote is no answer,
// nor is a file set aside asked about without the launches' records. One left behind is its lines but a run's,
// told by that word or by the records; "strange" is one nobody can tell, given the copy.
//
// As the real one does, it gives the copy's lines first and what was added behind them, and takes a beginning of what
// the launch wrote for a save cut short, kept beside the file.
const linesHelper = `#!/bin/sh
umask 077
while [ $# -gt 0 ]; do case $1 in -adapter) a=$2;; -base) c=$2;; esac; case $1 in -now) n=$2;; -out) o=$2;; -kept) k=$2;; -none) x=$2;; -base) r=$2.ran;; -wrote) q=$2;; -say) y=$2;; -mine) p=$2;; -file) f=$2;; esac; shift; done
case $a in settings-put|settings-mode|settings-swap) exit 2;; esac # an older helper's answer: the script writes the file itself
if [ "$a" = settings-kept ]; then [ -n "$q" ] || exit 1; if grep -q "^strange" "$n"; then grep -v "^run" "$n" > "$o"; exit 13; fi; grep -q "^run" "$n" || exit 0; grep -v "^run" "$n" > "$o"; exit 10; fi
if [ "$a" = settings-left ]; then
  while IFS= read -r line; do
    case $line in run*) continue;; esac; u=
    for v in "$p"/* "$q"/*; do [ ! -f "$v/launched" ] || ! grep -qxF -- "$line" "$v/launched" || grep -qsxF -- "$line" "$v/from" || u=1; done
    [ -n "$u" ] || printf '%s\n' "$line"
  done < "$n" > "$o"; ! grep -q "^strange" "$n" || [ ! -f "$k" ] || exit 13
  ! cmp -s "$n" "$o" || exit 0
  [ -z "$y" ] || echo "crewlet: $y held what a run that is over had written there" >&2; exit 10; fi
for v in "$c".wrote/[0-9]*; do [ ! -d "$v" ] || [ -f "$v/launched" ] || [ -f "$v/launched.none" ] || exit 14; done
l=$r/launched b=$k; [ ! -e "$x" ] || b=
if [ -e "$r/first" ]; then b=$r/first; elif [ -e "$r/nofirst" ]; then b=; fi
[ -d "$r" ] || l=${b:-/dev/null}
w=10; [ -z "$n" ] || [ -e "$n" ] || n=
if [ -n "$n" ] && [ ! -s "$n" ] && [ -n "$b" ]; then
  echo "crewlet: it was left empty" >&2; w=13 n=$r/last; [ -e "$n" ] || n=
  s=12; for v in "$r"/over.*; do [ ! -d "$v" ] || s=; done; [ -z "$s" ] || exit 12
fi
cut() { # PATH TEXT LAUNCHED OWN: TEXT, which is not OWN, is a beginning of LAUNCHED, and is kept beside PATH
  [ -s "$2" ] && [ -s "$3" ] && ! cmp -s "$2" "$4" 2> /dev/null && [ "$(cat "$2")" != "$(cat "$3")" ] || return 1
  case $(cat "$3") in "$(cat "$2")"*) ;; *) return 1;; esac
  j=$1.crewlet-kept-$(cksum < "$2" | command cut -d " " -f 1); grep -v "^run" "$2" > "$j"
  echo "crewlet: $1 holds only the beginning of what stood there. What stood there now is $j" >&2; w=13
}
given() { # the file is neither the copy nor what an earlier look or the launch left, and a killed put-back's mark stands
  [ -e "$c.gave" ] && ! cmp -s "$n" "$k" && ! cmp -s "$n" "$l" && ! cmp -s "$n" "$r/last" || return 1
  j=$f.crewlet-kept-$(cksum < "$n" | command cut -d " " -f 1); grep -v "^run" "$n" > "$j"
  echo "crewlet: $f was changed after a put-back of it had been cut short. What stood there now is $j" >&2; w=13
}
if [ -n "$n" ] && [ "$w" = 10 ] && { cut "$f" "$n" "$l" "$b" || given; }; then n=$r/last; [ -e "$n" ] || n=; fi
tells() { # TEXT LAUNCHED: the copy's lines that TEXT has or LAUNCHED did not know, then those of TEXT that are neither's
  [ -z "$b" ] || while IFS= read -r line; do
    if grep -qxF -- "$line" "$1" || ! grep -qsxF -- "$line" "$2"; then printf '%s\n' "$line"; fi
  done < "$b"
  while IFS= read -r line; do
    { [ -n "$b" ] && grep -qxF -- "$line" "$b"; } || grep -qxF -- "$line" "$2" || printf '%s\n' "$line"
  done < "$1"
}
if [ -n "$n" ]; then tells "$n" "$l"; elif [ -n "$b" ]; then cat "$b"; fi > "$o"
for v in "$r"/over.*; do
  [ -d "$v" ] || continue
  h=$b; [ ! -e "$v/after" ] || h=$o
  ! cut "$(cat "$v/path")" "$v/text" "$v/launched" "$h" || continue
  if [ -e "$v/after" ]; then
    { while IFS= read -r line; do
        if grep -qxF -- "$line" "$v/text" || ! grep -qxF -- "$line" "$v/launched"; then printf '%s\n' "$line"; fi
      done < "$o"
      while IFS= read -r line; do
        grep -qxF -- "$line" "$v/launched" || grep -qxF -- "$line" "$o" || printf '%s\n' "$line"
      done < "$v/text"
    } > "$o.3"; mv -f "$o.3" "$o"; continue
  fi
  tells "$v/text" "$v/launched" > "$o.2"
  { while IFS= read -r line; do
      if [ -z "$b" ] || ! grep -qxF -- "$line" "$b" || grep -qxF -- "$line" "$o.2" || { [ -f "$v/beside" ] && ! grep -qxF -- "$line" "$v/beside"; }; then printf '%s\n' "$line"; fi
    done < "$o"
    while IFS= read -r line; do
      { [ -n "$b" ] && grep -qxF -- "$line" "$b"; } || grep -qxF -- "$line" "$o" || grep -qsxF -- "$line" "$v/beside" || printf '%s\n' "$line"
    done < "$o.2"
  } > "$o.3" 2> /dev/null; mv -f "$o.3" "$o"; rm -f "$o.2"
done
[ ! -s "$o" ] || [ ! -e "$x" ] && [ "$(cat "$o")" = "$(cat "$k" 2> /dev/null)" ] || exit "$w"
rm -f "$o"; [ "$w" = 10 ] || exit 12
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

// A PIPE AT THE PATH HOLDS NOTHING UP: a run's end and a clear make it the link to the person's own text
// again, and a launch is refused, the pipe standing. Nobody may ever write to it, or read it.
//
// Mutations, each red: have [sameFile] read whatever stands there; have a launch write to it.
func TestAPipeWhereTheLinkWasHoldsNothingUp(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		limited := append([]string{prereqtest.OnPath(t, "timeout", "the case ends a script that waits for good", "install coreutils"), "60"}, argv...)
		for _, does := range []string{"an end", "a clear", "a launch"} {
			t.Run(does, func(t *testing.T) {
				t.Parallel()
				h, launch, back := launchedHome(t, limited, "a link")
				if does != "a launch" {
					h.launches(launch)
				}
				h.do(os.Remove(h.live))
				h.do(syscall.Mkfifo(h.live, 0o600))
				if does == "a launch" {
					if code, said := h.runs(launch); code != 1 || !strings.Contains(said, "so the run was not started") {
						t.Errorf("the launch exited %d (124 is one that waited for good) saying %q, want it refused", code, said)
					}
					return
				}
				if code, said := h.runs(map[string]string{"a clear": "che=1 chl=1; "}[does] + back); code != 0 {
					t.Fatalf("the put-back exited %d (124 is one that waited for good) saying %q", code, said)
				}
				if to, err := os.Readlink(h.live); err != nil || readAt(h.target) != h.own {
					t.Errorf("the path leads to %q (%v), the file reading %q, want the link and %q", to, err, readAt(h.target), h.own)
				}
			})
		}
	})
}

// settingsOf is the home's settings file as box holds it at held.
func (h *placedHome) settingsOf(box, held string) homeSettings {
	return homeSettings{harness: "muse-code", live: h.live, held: held, helper: h.root + "/helper", home: h.root, box: box,
		launched: Paths{Home: h.root + "/" + box, Box: box}.LaunchedSettings()}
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
		"nothing, through a link":    {[]string{"dash"}, "a link", "own\nrun\n", "own\n", ""},
		"nothing, saved over a link": {[]string{"busybox", "sh"}, "a link", "own\nrun\n", "own\n", "own\nrun\n"},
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
				if strings.HasPrefix(name, "nothing") && step.said+said != "" {
					t.Errorf("killed as it started %s, two looks at what nobody changed say %q", step.program, step.said+said)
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

// isSetAside reports whether a file beside the home's path reads text, and said names it.
func isSetAside(h *placedHome, text, said string) bool {
	h.t.Helper()
	aside, err := filepath.Glob(h.live + heldAside + "*")
	h.do(err)
	return slices.ContainsFunc(aside, func(at string) bool { return strings.Contains(said, at) && readAt(at) == text })
}

// saveApart is how many programs [savesAt] goes on by, away from the settings file. 1 has it save at every one,
// nearly three times the work, and found no end that 7 doesn't.
const saveApart = 7

// savedEnd is how a save at one program ended: what the home's path reads, whether that was the link
// again as the script had ended, and whether what was saved is set aside, named.
type savedEnd struct {
	reads         string
	linked, aside bool
}

// savesAt is how a save ends at each of the programs started. It saves at each that names one of files or
// writes what the shell opened for it (a bare cat), at the one behind it, and at every [saveApart]th from
// offset on. Where two of those next to each other end differently, it saves at all between them; what it passes
// over is between two that end alike, and counts as they do. With no files it saves at every one.
func savesAt(started, files []string, offset int, save func(n int) savedEnd) []savedEnd {
	ends, saved := make([]savedEnd, len(started)), make([]bool, len(started))
	at := func(i int) {
		if !saved[i] {
			ends[i], saved[i] = save(i+1), true
		}
	}
	near := func(i int) bool {
		args := strings.Fields(started[i])
		return len(files) == 0 || len(args) == 1 && args[0] == "cat" || slices.ContainsFunc(args, func(a string) bool { return slices.Contains(files, a) })
	}
	last := 0
	for i := range started {
		if i != 0 && i != len(started)-1 && !near(i) && !near(i-1) && i%saveApart != offset%saveApart {
			continue
		}
		at(i)
		if ends[i] != ends[last] {
			for between := last + 1; between < i; between++ {
				at(between)
			}
		}
		for between := last + 1; between < i; between++ {
			if !saved[between] {
				ends[between] = ends[last]
			}
		}
		last = i
	}
	return ends
}

// A SAVE WITHIN A LAUNCH OR A PUT-BACK STAYS, at whatever program it comes, beside what was changed
// before it or in place of it, an earlier look having taken that up. Between the last look at the file
// and the write behind it, it is past help. Which programs it saves at is [savesAt]'s.
//
// Mutations, each red: write without looking whether the file still reads as it did; have a look start
// at the copy an earlier one changed; take a file left empty for one all of whose lines were removed;
// have the launch write a file saved over the link, in its place; set aside what was saved there since the
// end's look; leave that at the path.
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
		// The change it takes back was itself saved over the link.
		"the end, over the link, taking back what was saved there":               {"own\nmine\nrun\n", saves("own"), "own\n"},
		"the end, over the link, taking back what was saved there, its end gone": {"own\nmine\nrun\n", saves("own"), "own\n"},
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
				cmd = back
				switch {
				case c.before == "gone":
					h.do(os.Remove(h.target))
				case strings.Contains(within, "saved there"):
					h.savedOver(h.live, c.before)
					if strings.Contains(within, "gone") {
						h.do(os.Remove(h.target))
					}
				default:
					putAt(t, h.target, c.before)
				}
			}
			anew := h.startsAnew()
			started := h.programs(cmd)
			offset, saves := len(within), 0 // each case its own
			files := []string{h.live, h.target}
			if c.before == "gone" {
				files = nil // the looks at a file that is gone are the shell's own, no program's
			}
			ends := savesAt(started, files, offset, func(n int) savedEnd {
				anew()
				saves++
				h.argv = shells[n%len(shells)]
				codes, said, steps := whileAt(t, h.argv, n, cmd, strings.ReplaceAll(c.save, "AT", shellword.Quote(h.live)), false)
				to, _ := os.Readlink(h.live) // before the put-back past it, which may make the link
				code, heard := h.runs(back)
				// Saved as the link was being made, that is left to the next look.
				notYet := strings.Contains(within, "saved there") && strings.Contains(said[0], "was not made the link")
				if n > steps || codes[0] != 0 && !notYet || code != 0 {
					t.Fatalf("saved as program %d of %d started, it exited %d saying %q, and the put-back past it %d saying %q", n, steps, codes[0], said[0], code, heard)
				}
				// Saved over the link once the file was given back, it is the person's own file there.
				got := savedEnd{reads: readAt(h.live), linked: to != ""}
				got.aside = got.reads != c.want && isSetAside(h, c.want, said[0]+heard)
				return got
			})
			lost, met, linked, aside := []int{}, len(ends), 0, 0
			for i, end := range ends {
				if end.linked {
					linked++
				}
				if end.aside {
					aside++
				} else if end.reads != c.want {
					lost = append(lost, i+1)
					t.Logf("saved as program %d of %d started, the file ends as %q", i+1, met, strings.TrimSpace(end.reads))
				}
			}
			t.Logf("saved at %d of %d programs, every %dth from %d on among them", saves, met, saveApart, offset%saveApart)
			if met == 0 || len(lost) > pastHelp {
				t.Errorf("of %d saves those at programs %v are not there as made, want that of %d of them at most", met, lost, pastHelp)
			}
			// Past the file's return a save over the link is set aside, for only what takes a change back.
			if t.Logf("of %d saves %d are set aside, %d found the link again", met, aside, linked); aside > met*2/5 || aside != 0 && !strings.Contains(within, "saved there") {
				t.Errorf("of %d saves %d are set aside, want two in five at most, and none that adds something", met, aside)
			}
			// The next run at that path is to find the link.
			if strings.Contains(within, "over the link") && !strings.Contains(within, "gone") && linked < met*3/5 {
				t.Errorf("of %d saves over the link %d found it made again, want three in five", met, linked)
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
	for _, name := range []string{"the next end", "another run first", "over the link", "over the link, its end gone", "over the link, its end edited"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			between, over := name == "another run first", strings.HasPrefix(name, "over the link")
			layout := map[bool]string{false: "a file", true: "a link"}[over]
			h, launch, back := launchedHome(t, []string{"dash"}, layout)
			h.launches(launch)
			h.savedOver(h.live, "own\nmine\nrun\n")
			want := "own\n"
			if strings.HasSuffix(name, "gone") {
				h.do(os.Remove(h.target))
			} else if strings.HasSuffix(name, "edited") {
				putAt(t, h.target, "own\nend\n"+runsLine)
				want += "end\n"
			}
			finished, named := map[string]bool{}, 0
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
					putAt(t, p.LaunchedSettings(), "own\nmine\n"+runsLine)
					if code == 0 {
						code, said = h.runs(launchedStands(next, p) + "ownhome")
					}
					if got := readAt(h.target); code != 0 || got != "own\nmine\n"+runsLine {
						t.Fatalf("killed as it started %s, the next launch ended %d saying %q, the file reading %q", step.program, code, said, got)
					}
					ends = next.putBack()
				}
				save := "own\n"
				if stands := readAt(h.live); over && stands != "" {
					save = strings.Replace(stands, "mine\n", "", 1)
				} else if strings.HasSuffix(stands, runsLine) {
					save += runsLine
				}
				h.savedOver(h.live, save)
				code, said := h.runs(ends)
				if code == 0 && readAt(h.live) != want && isSetAside(h, strings.TrimSuffix(save, runsLine), said) {
					named++
					continue
				}
				if code != 0 || readAt(h.live) != want {
					t.Errorf("killed as it started %s and saved again, the next end exited %d saying %q, the file reading %q", step.program, code, said, readAt(h.live))
				}
			}
			most := len(finished) / 3
			if over && !strings.HasSuffix(name, "gone") {
				most = len(finished) * 3 / 8 // where the link was made again too: without its last line, nobody can tell a save from a write cut short
			}
			if t.Logf("of %d states a kill leaves, a save in %d is set aside", len(finished), named); named > most {
				t.Errorf("a save past %d of %d kills is set aside, want that of %d at most", named, len(finished), most)
			}
		})
	}
}

// A FILE LEFT EMPTY TAKES BACK NOTHING AN EARLIER LOOK TOOK UP, though a file saved over the link has
// the copy change meanwhile, and wherever that look is killed too.
//
// Mutation, red: have a look that the file told nothing drop what the one before it read.
func TestWhatALookTookUpOutlastsAnEmptyFile(t *testing.T) {
	t.Parallel()
	h, launch, back := launchedHome(t, []string{"dash"}, "a link")
	h.launches(launch)
	putAt(t, h.target, "own\nmine\n"+runsLine)
	first := h.steps(back)
	at := slices.IndexFunc(first, func(step homeStep) bool {
		return strings.Contains(readAt(strings.Replace(h.holds+heldShared, h.root, step.tree, 1)), "mine")
	})
	if at < 0 {
		t.Fatal("no kill left the change taken up, so nothing is shown")
	}
	h.do(os.RemoveAll(h.root))
	h.do(os.Rename(first[at].tree, h.root))
	h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
	putAt(t, h.target, "")
	h.savedOver(h.live, "own\nlate\n"+runsLine)
	for _, step := range h.steps("che=1 chl=1; " + back) {
		h.do(os.RemoveAll(h.root))
		h.do(os.Rename(step.tree, h.root))
		h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
		code, said := h.runs("che=1 chl=1; " + back)
		if got := strings.Fields(readAt(h.target)); code != 0 || len(got) != 3 || !slices.Contains(got, "mine") || !slices.Contains(got, "late") {
			t.Errorf("killed as it started %s, the next clear exited %d saying %q, the file reading %q, want own, mine and late", step.program, code, said, got)
		}
	}
}

// A CHANGE THE LINKED FILE TOOK BACK AFTER A KILLED PUT-BACK STAYS TAKEN BACK, wherever the next one is
// killed too, and what was saved over the link counts all the same.
//
// Mutations, each red: keep what an earlier look read once the file tells nothing; keep it where nothing
// is changed by then.
func TestAChangeTakenBackBetweenTwoKillsStaysSo(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]string{"a change over the link": "late\n", "none over the link": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, launch, back := launchedHome(t, []string{"dash"}, "a link")
			h.launches(launch)
			const changed = "own\nmine\n" + runsLine
			putAt(t, h.target, changed)
			h.savedOver(h.live, "own\n"+over+runsLine)
			first := h.steps(back)
			at := slices.IndexFunc(first, func(step homeStep) bool {
				in := func(path string) string { return readAt(strings.Replace(path, h.root, step.tree, 1)) }
				return in(h.holds+heldShared+heldRan+"/last") == changed && in(h.target) == changed
			})
			if at < 0 {
				t.Fatal("no kill left the change read and the file as it was, so nothing is shown")
			}
			h.do(os.RemoveAll(h.root))
			h.do(os.Rename(first[at].tree, h.root))
			h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
			putAt(t, h.target, "own\n"+runsLine)
			for _, step := range h.steps("che=1 chl=1; " + back) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				code, said := h.runs("che=1 chl=1; " + back)
				got := strings.Fields(readAt(h.live))
				slices.Sort(got)
				if want := strings.Fields(over + "own"); code != 0 || !slices.Equal(got, want) {
					t.Errorf("killed as it started %s, the next clear exited %d saying %q, the file reading %q, want %q", step.program, code, said, got, want)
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

	t.Run("its launch killed", func(t *testing.T) {
		t.Parallel()
		shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
		closed := 0
		for i, argv := range shells {
			h, back := open(t, argv, "a file")
			if i%2 == 1 {
				h.launches(closing(h, 0)) // the one killed is then the second
			}
			was, note := inodeOf(t, h.target), h.holds+heldShared+heldShut
			for _, step := range h.steps(closing(h, 1)) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
				// The tree is a copy, so the file is another there.
				if of, is := strings.CutPrefix(readAt(note), was+"\n"); is {
					putAt(t, note, inodeOf(t, h.target)+"\n"+of)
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
				was, note := inodeOf(t, h.target), h.holds+heldShared+heldShut
				for _, step := range h.steps("che=1 chl=1; " + back) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
					// The tree is a copy, so the file is another there.
					if of, is := strings.CutPrefix(readAt(note), was+"\n"); is {
						putAt(t, note, inodeOf(t, h.target)+"\n"+of)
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

// inodeOf is the number of the file at, which a tree a kill left, a copy, has another of.
func inodeOf(t *testing.T, at string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "ls", "-di", at).Output() //nolint:gosec // the test's own file
	if err != nil || len(strings.Fields(string(out))) != 2 {
		t.Fatalf("ls -di: %v, %q", err, out)
	}
	return strings.Fields(string(out))[0]
}

// TWO RUNS THAT CLOSE THE FILE WHILE THEY GO LEAVE IT AS OPEN AS IT WAS, whichever ends first and
// whichever is killed, the second launch coming after the first's end was killed at any step too; and it
// is closed for as long as one of them holds it.
//
// Mutations, each red: have the second launch forget that the first closed the file; note its mode as it
// stands.
func TestTwoLaunchesThatCloseTheFileLeaveItOpenAgain(t *testing.T) {
	t.Parallel()
	isAt := func(h *linkedRuns, when string, want os.FileMode) {
		h.t.Helper()
		info, err := os.Stat(h.end)
		h.do(err)
		if info.Mode().Perm() != want {
			h.t.Errorf("%s: the file is %v, want %v", when, info.Mode().Perm(), want)
		}
	}
	closing := func(t *testing.T, argv []string) *linkedRuns {
		h := newLinkedRuns(t, argv, [3]string{"one", "one"})
		h.closes = true
		h.do(os.Chmod(h.end, 0o644))
		h.starts(0)
		return h
	}
	const killed = "che=1 chl=1; "
	for first := range 2 {
		for name, by := range map[string][2]string{"both end": {}, "the first to end killed": {killed}, "the last to end killed": {"", killed}} {
			t.Run(fmt.Sprintf("run %d first, %s", first+1, name), func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h := closing(t, argv)
					h.starts(1)
					isAt(h, "both at work", 0o600)
					h.must(by[0] + h.run(first).putBack())
					isAt(h, "one at work", 0o600)
					said := h.must(by[1] + h.run(1-first).putBack())
					if isAt(h, "both over", 0o644); readAt(h.end) != "own\n" {
						t.Errorf("the file reads %q, want it as it was; said %q", readAt(h.end), said)
					}
				})
			})
		}
	}
	t.Run("the second launched past a killed end", func(t *testing.T) {
		t.Parallel()
		h := closing(t, []string{"dash"})
		was, note := inodeOf(t, h.end), h.end+heldShared+heldShut
		for _, step := range h.steps(h.run(0).putBack()) {
			h.do(os.RemoveAll(h.root))
			h.do(os.Rename(step.tree, h.root))
			h.do(os.RemoveAll(h.end + heldShared + ".lock"))
			if of, is := strings.CutPrefix(readAt(note), was+"\n"); is {
				putAt(t, note, inodeOf(t, h.end)+"\n"+of)
			}
			h.starts(1)
			isAt(h, "launched past an end killed as it started "+step.program, 0o600)
			h.must(h.run(1).putBack())
			h.must(killed + h.run(0).putBack())
			isAt(h, "both over, an end killed as it started "+step.program, 0o644)
		}
	})
}

// A FILE CLOSED AS A PUT-BACK IS AT WORK STAYS CLOSED, though nothing was saved in it, but where the
// put-back has it closed itself by then: the one mode over the other can't be told. By the note helper that is shorter.
//
// Mutations, each red: give the file the copy's mode whatever it has by then; go by the mode the file
// has as it is given back, and not by the one it was looked at with.
func TestAFileClosedWithinAPutBackStaysClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text     string
		was      os.FileMode
		pastHelp int
		helper   bool // the note helper's own words, and not an older one's
	}{
		"nothing changed":                  {"own\nrun\n", 0o644, 0, false},
		"the run's part taken out":         {"own\n", 0o644, 0, false},
		"a line added":                     {"own\nmine\nrun\n", 0o644, 0, false},
		"where the put-back closes it too": {"own\nmine\nrun\n", 0o664, 12, false},
		"where the note helper closes it":  {"own\nmine\nrun\n", 0o664, 8, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var opened []int
			for n, steps := 1, 1; n <= steps; n++ {
				h, launch, back := launchedHome(t, []string{"dash"}, "a file")
				for _, at := range []string{h.target, h.held, h.holds + heldShared} {
					h.do(os.Chmod(at, 0o644))
				}
				if c.helper {
					h.savesWithin("nothing", ":", true)
				}
				h.launches(launch)
				putAt(t, h.target, c.text)
				h.do(os.Chmod(h.target, c.was))
				var codes [2]int
				if codes, _, steps = whileAt(t, h.argv, n, back, "chmod 600 "+shellword.Quote(h.target), false); n > steps {
					break
				}
				info, err := os.Stat(h.target)
				h.do(err)
				if info.Mode().Perm() != 0o600 || codes[0] != 0 {
					opened = append(opened, n)
				}
			}
			if t.Logf("open again at programs %v", opened); len(opened) > c.pastHelp {
				t.Errorf("closed as programs %v started the file is open again, want that of %d at most", opened, c.pastHelp)
			}
		})
	}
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

// writes is the launches' records of the home's hold, wherever that is held, by their names.
func (h *placedHome) writes() []string {
	h.t.Helper()
	var all []string
	for _, base := range []string{h.holds + heldShared, h.held} {
		found, err := filepath.Glob(base + heldWrites + "/*")
		h.do(err)
		all = append(all, found...)
	}
	return all
}

// WHERE A LAUNCH'S RECORD CAN'T BE READ THE FILE STAYS AS IT IS, and held: the put-back fails, and the next, once the
// record reads again or was moved away, has the change and nothing of the run's. What a launch writes there is its owner's alone.
//
// Mutations, each red: go on as where the helper failed; make the records with the shell's own mask.
func TestAnUnreadLaunchLeavesTheFileHeld(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a file", "a link", "a file, its record moved away", "a link, its record moved away"} {
		layout, _, moved := strings.Cut(name, ",")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, layout)
				h.launches(launch)
				records := h.writes()
				if len(records) != 1 {
					t.Fatalf("one launch left the records %q", records)
				}
				h.do(filepath.WalkDir(filepath.Dir(records[0]), func(at string, d os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if info, infoErr := d.Info(); infoErr != nil || info.Mode().Perm()&0o077 != 0 {
						t.Errorf("%s is open to others: %v (%v)", at, info.Mode(), infoErr)
					}
					return nil
				}))
				saved := readAt(h.target) + "mine\n"
				putAt(t, h.target, saved)
				h.do(os.Rename(records[0]+"/launched", h.root+"/text"))
				if code, said := h.runs(back); code == 0 || readAt(h.target) != saved {
					t.Fatalf("with no record the put-back exited %d, the file reading %q, saying %q", code, readAt(h.target), said)
				}
				if moved { // as the note helper tells a person to
					h.do(os.Rename(records[0], h.root+"/away"))
				} else {
					h.do(os.Rename(h.root+"/text", records[0]+"/launched"))
				}
				if code, said := h.runs(back); code != 0 || readAt(h.target) != h.own+"mine\n" || len(h.writes()) != 0 {
					t.Errorf("the next exited %d, the file reading %q, the records %q still there, saying %q", code, readAt(h.target), h.writes(), said)
				}
			})
		})
	}
}

// unreadNamed is the record a put-back that failed says to move away, savedNamed what it says is in there of somebody's.
var (
	unreadNamed = regexp.MustCompile(`was not put back: (/\S+), a record of what`)
	savedNamed  = regexp.MustCompile(`that record holds what was saved over a link to \S+, as (\S+): with it`)
)

// WHOEVER DOES AS THE MESSAGE SAYS GETS OUT OF IT: with a launch's record that doesn't read, moving away what each
// clear names, three at most and none twice, ends in a clear that succeeds, whatever became of the file since. What the
// person wrote is in the file, or in a record moved away that the message said holds it. The note helper is the real one.
//
// Mutations, each red: name the last launch's record whichever it is; say nothing of what was saved over the link.
func TestMovingAwayWhatAClearNamesEndsItsFailures(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, mine = "model = \"own\"\n", "sandbox_mode = \"mine\"\n"
	const wrote = own + "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	acts := map[string]func(h *placedHome){
		"nothing since":       func(*placedHome) {},
		"changed":             func(h *placedHome) { putAt(h.t, h.target, mine+readAt(h.target)) },
		"saved over the link": func(h *placedHome) { h.savedOver(h.live, mine+readAt(h.target)) },
		"moved over the link": func(h *placedHome) {
			putAt(h.t, h.target, mine+readAt(h.target))
			h.do(os.Rename(h.target, h.live))
		},
	}
	for name, act := range acts {
		for _, damaged := range []string{"the file's", "the last launch's", "the box's"} {
			t.Run(name+", "+damaged, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, s, launch := heldCodex(t, argv, helper, true, own, wrote)
					if code, said := h.runs(launch); code != 0 {
						t.Fatalf("the launch exited %d saying %q", code, said)
					}
					text := map[string]string{"the file's": h.target + heldShared + heldWrites + "/1", "the last launch's": h.target + heldShared + heldRan, "the box's": h.held + heldMine + "/1"}[damaged] + "/launched"
					if readAt(text) != wrote {
						t.Fatalf("%s holds %q, want what the launch wrote", text, readAt(text))
					}
					putAt(t, text, wrote+"= {")
					act(h)
					var moved []string
					held := "" // what somebody saved, as a message named it
					for {
						code, said := h.runs("che=1 chl=1; " + s.putBack())
						if code == 0 {
							break
						}
						named := unreadNamed.FindStringSubmatch(said)
						if _, last, _ := strings.Cut(said, "was not put back whole, and is looked at again at the next launch. The lines before this say why."); last == "" {
							t.Errorf("the clear does not end by pointing at what it said before: %q", said)
						}
						if len(named) == 0 || slices.Contains(moved, named[1]) || len(moved) == 3 {
							t.Fatalf("after %q were moved away the clear exits %d saying %q", moved, code, said)
						}
						moved = append(moved, named[1])
						away := h.root + "/away" + strconv.Itoa(len(moved))
						h.do(os.Rename(named[1], away))
						if text := savedNamed.FindStringSubmatch(said); len(text) != 0 {
							held += readAt(away + "/" + text[1])
						}
					}
					t.Logf("%d moved away: %q", len(moved), moved)
					got := readAt(h.live)
					if !strings.Contains(got, own) || strings.Contains(got, "crewlet_rt1") || name != "nothing since" && !strings.Contains(got+held, mine) {
						t.Errorf("after %q were moved away the path reads %q, and what a message named %q", moved, got, held)
					}
				})
			})
		}
	}
}

// WHAT A RUN THAT IS OVER HAD WRITTEN IS NAMED ONCE AS IT IS TAKEN OUT, whenever it came into the file: what stood
// there as the hold began, by the hold, and by no look after it; what was saved there since, by the look that takes it
// out. A dead run's own, as its launch wrote it, goes unsaid. The note helper is the real one.
//
// Mutations, each red: note nothing at the hold; keep the note past a launch; leave the note as the hold ends, or a
// killed look's for the next to take for its own; note nothing once a look is through.
func TestWhatARunLeftIsNamedOnceWheneverItCame(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "model = \"own\"\n"
	server := func(token string) string {
		return "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1." + token + ".c2VhdA\"\n"
	}
	for name, c := range map[string]struct {
		// hold, launch, end and die, by the run's number; old and older save what another run had written, first what the
		// first did, link a change over the link, mine one in the file.
		does  string
		names int
	}{
		"nothing left":                                    {"hold1 launch1 end1", 0},
		"there before the hold":                           {"old hold1 launch1 end1", 1},
		"there before the hold, no launch":                {"old hold1 end1", 1},
		"there before two holds, one after the other":     {"old hold1 end1 hold2 end2", 1},
		"there before two holds side by side":             {"old hold1 hold2 launch1 launch2 end1 end2", 1},
		"saved after the hold":                            {"hold1 old end1", 1},
		"saved after the hold, before the launch":         {"hold1 old launch1 end1", 1},
		"saved after the hold, before another's":          {"hold1 old hold2 launch1 launch2 end2 end1", 1},
		"there before, and another's saved since":         {"old hold1 older launch1 end1", 2},
		"saved after what a killed look had noted":        {"hold1 noted mine hold2 old launch1 launch2 end2 end1", 1},
		"a dead run's":                                    {"hold1 launch1 die1 hold2 launch2 end2", 0},
		"a dead run's, saved again before the launch":     {"hold1 launch1 die1 hold2 first launch2 end2", 1},
		"a dead run's, saved again with no launch":        {"hold1 launch1 die1 hold2 first end2", 1},
		"there before, and again once a look was whole":   {"old hold1 hold2 launch1 launch2 link end1 old end2", 2},
		"there before, and again behind an end cut short": {"old hold1 launch1 cut old end1", 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, box, _ := heldCodex(t, argv, helper, true, own, "")
				all := ""
				does := func(cmd string) {
					t.Helper()
					code, said := h.runs(cmd)
					if all += said; code != 0 {
						t.Fatalf("it exited %d saying %q", code, said)
					}
				}
				run := func(n string) (homeSettings, Paths) {
					s := h.settingsOf("run"+n, h.root+"/run"+n+"/held.toml")
					s.harness, s.helper = "codex", box.helper
					return s, Paths{Home: h.root + "/run" + n, Box: "run" + n}
				}
				does("che=1 chl=1; " + box.putBack())
				for _, step := range strings.Fields(c.does) {
					s, p := run(step[len(step)-1:])
					switch strings.TrimRight(step, "12") {
					case "hold":
						does(holdHomeShell(s.live, s.held, s.box, s.settle()))
					case "launch":
						putAt(t, p.LaunchedSettings(), own+server(s.box))
						does(launchedStands(s, p) + "ownhome")
					case "end":
						does("che=1 chl=1; " + s.putBack())
					case "die":
						h.do(os.Remove(s.held + heldToken))
						lapse(t, h.target+heldShared+".d/*")
					case "old":
						putAt(t, h.target, own+server("old"))
					case "noted": // by a look killed before it was through
						putAt(t, h.target+heldShared+heldTold+".new", own+server("old"))
					case "cut": // an end, once it had given the file back with what was saved over the link
						h.do(os.RemoveAll(h.target + heldShared + heldRan))
						putAt(t, h.target, own)
					case "mine":
						putAt(t, h.target, own+"sandbox_mode = \"mine\"\n")
					case "older":
						putAt(t, h.target, own+server("older"))
					case "first":
						putAt(t, h.target, own+server("run1"))
					case "link":
						h.savedOver(h.live, "sandbox_mode = \"mine\"\n"+readAt(h.target))
					}
				}
				if got := readAt(h.live); strings.Contains(got, "crewlet_rt1") || !strings.Contains(got, own) {
					t.Errorf("the file reads %q, want the person's own", got)
				}
				if named := strings.Count(all, "mcp_servers.crewlet"); named != c.names {
					t.Errorf("a run's entry is named %d times, want %d: %q", named, c.names, all)
				}
				if left, _ := filepath.Glob(h.target + heldShared + "*"); len(left) != 0 {
					t.Errorf("still there: %q", left)
				}
			})
		})
	}
}

// A LOOK KILLED BEFORE IT IS THROUGH LEAVES WHAT IT TOOK OUT TO BE NAMED BY THE NEXT, where it had not said it: one of
// the two does, wherever that was. The note helper is the real one.
//
// Mutations, each red: note it as named before it is said; say nothing before a launch.
func TestWhatARunLeftIsNamedWhereverTheLookIsKilled(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "model = \"own\"\n"
	const old = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	for _, at := range []string{"the launch", "the end"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			h, s, launch := heldCodex(t, []string{"dash"}, helper, false, own, own+strings.ReplaceAll(old, "0123456789abcdef", "fedcba9876543210"))
			end := "che=1 chl=1; " + s.putBack()
			killed := map[string]string{"the launch": launch, "the end": end}[at]
			putAt(t, h.target, own+old)
			for _, step := range h.steps(killed) {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(step.tree, h.root))
				h.do(os.RemoveAll(h.target + heldShared + ".lock"))
				code, said := h.runs(end)
				if code != 0 || readAt(h.target) != own || !strings.Contains(said, "mcp_servers.crewlet") && !strings.Contains(step.said, "mcp_servers.crewlet") {
					t.Errorf("killed as program %d started, %s, saying %q, the next end exits %d saying %q, the file reading %q", step.n, step.program, step.said, code, said, readAt(h.target))
				}
			}
		})
	}
}

// A LOOK THAT CANNOT WRITE COSTS NOBODY THEIR CHANGE. Without its note it takes the change up all the same. Without its
// answer the file stays as it was saved, what a run had written in it too, which is said, until a look that can write: the
// same run's next, or that of another box's run, which finds it as after a killed one. The note helper is the real one.
//
// Mutations, each red: answer as for a helper that failed, for the note or for the answer.
func TestAChangeOutlastsALookThatCannotWrite(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, mine = "model = \"own\"\n", "model = \"own\"\nsandbox_mode = \"mine\"\n"
	server := func(token string) string {
		return "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1." + token + ".c2VhdA\"\n"
	}
	for name, c := range map[string]struct {
		blocked string // what the look can't write
		// old and first save mine with what another run or the first had written, block and free begin and end what is in
		// the look's way, launch! and end! fail, and next is another box's hold and end once the first is long dead.
		does  string
		names int
	}{
		"no note at the end":                    {heldTold + ".new", "old block end", 1},
		"no note at the launch":                 {heldTold + ".new", "old block launch end", 1},
		"no answer at the end":                  {heldOut, "old block end! free end", 1},
		"no answer at the launch":               {heldOut, "old block launch! free end", 1},
		"no answer after a launch":              {heldOut, "launch first block end! free end", 0},
		"no answer after a launch, another box": {heldOut, "launch first block end! free next", 0},
		"no answer, another box":                {heldOut, "old block end! free next", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, s, launch := heldCodex(t, argv, helper, true, own, own+server("first"))
				end := "che=1 chl=1; " + s.putBack()
				at, saved, all := h.target+heldShared+c.blocked, "", ""
				for _, step := range strings.Fields(c.does) {
					cmds := []string{map[string]string{"launch": launch, "end": end}[strings.TrimSuffix(step, "!")]}
					switch step {
					case "old", "first":
						saved, cmds = mine+server(step), nil
						putAt(t, h.target, saved)
					case "block":
						cmds = nil
						h.do(os.Mkdir(at, 0o700)) // no file can be written there
					case "free":
						cmds = nil
						h.do(os.RemoveAll(at))
					case "next":
						h.do(os.RemoveAll(s.held + heldToken))
						lapse(t, h.target+heldShared+".d/*")
						other := h.settingsOf("other", h.root+"/other/held.toml")
						other.harness, other.helper = s.harness, s.helper
						cmds = []string{holdHomeShell(other.live, other.held, other.box, other.settle()), "che=1 chl=1; " + other.putBack()}
					}
					for _, cmd := range cmds {
						code, said := h.runs(cmd)
						if !strings.HasSuffix(step, "!") {
							if all += said; code != 0 {
								t.Fatalf("%s exited %d saying %q", step, code, said)
							}
						} else if code == 0 || readAt(h.target) != saved || !strings.Contains(said, c.blocked+", the text it is to have, could not be written") ||
							strings.Contains(said, "taken out") || strings.Contains(said, "note helper") {
							t.Errorf("%s exited %d saying %q, the file reading %q", step, code, said, readAt(h.target))
						}
					}
				}
				if got := readAt(h.live); got != mine || strings.Count(all, "mcp_servers.crewlet") != c.names {
					t.Errorf("the file reads %q, want %q, and the entry is to be named %d times: %q", got, mine, c.names, all)
				}
				if left, _ := filepath.Glob(h.target + heldShared + "*"); len(left) != 0 {
					t.Errorf("still there: %q", left)
				}
			})
		})
	}
}

// writesCut is the note helper REAL, its settings-put stopped as the variable WRITES says: "scripts" has it know no such word, nor its
// like, as an older one, so that the script writes the file by itself; "nothing", that it did nothing; a number is the bytes there
// is room for; and "stepped" ([placedHome.steps]) starts a program while the file is empty, which it is within the write, and then
// writes it. No other it starts is numbered.
const writesCut = `#!/bin/sh
case ${WRITES-}:$2 in nothing:settings-put) exit 15;; scripts:settings-put|scripts:settings-mode|scripts:settings-swap) exit 2;; *:settings-put) ;; *) exec REAL "$@";; esac
[ -n "${WRITES-}" ] || exec REAL "$@"
was= file= number=; for a; do case $was in -file) file=$a;; -number) number=$a;; esac; was=$a; done
at=$(command -p ls -di -- "$file") && at=${at#"${at%%[! ]*}"} && [ "${at%% *}" = "$number" ] && [ -w "$file" ] || exec REAL "$@"
[ "$WRITES" = stepped ] || { head -c "$WRITES" > "$file"; exit 1; }
stood=$(command -p cat "$file"; echo .); : > "$file"; cat < /dev/null; printf %s "${stood%.}" > "$file"
exec REAL "$@"
`

// byWhom is who writes the file in a case about a write cut short, and the shell saying so to [writesCut].
var byWhom = map[string]string{"by the helper": "", "by the script": "export WRITES=scripts; "}

// NOTHING STARTS BETWEEN A PUT-BACK'S MARK AND ITS WRITE, so that what somebody saves there never reads as made from a half: not
// with the note helper, not on the first use of one nobody may run yet, not with an older one, and not where there is none.
//
// Mutations, each red: ask for the helper behind the mark; look at the file behind it where there is no helper.
func TestNothingStartsBetweenAPutBacksMarkAndItsWrite(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, wrote = "model = \"own\"\n", "model = \"own\"\n\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	for name, c := range map[string]struct {
		writes string
		change func(helper string) error
	}{
		"the helper":             {"", func(string) error { return nil }},
		"one not yet executable": {"", func(helper string) error { return os.Chmod(helper, 0o600) }},
		"none":                   {"", os.Remove},
		"an older one":           {"scripts", func(string) error { return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, s, launch := heldCodex(t, argv, helper, false, own, wrote)
				if code, said := h.runs(launch); code != 0 {
					t.Fatalf("the launch exited %d saying %q", code, said)
				}
				h.do(c.change(s.helper))
				var started []string
				marked := false
				for _, step := range h.steps("export WRITES=" + c.writes + "; " + s.putBack()) {
					at := step.tree + strings.TrimPrefix(h.target, h.root)
					_, err := os.Stat(at + heldShared + heldGave)
					marked = marked || err == nil
					if err == nil && readAt(at) == wrote {
						started = append(started, step.program)
					}
				}
				if !marked || len(started) != 0 || readAt(h.target) != own {
					t.Errorf("marked %t, and %q started before the write, want none; the file reads %q", marked, started, readAt(h.target))
				}
			})
		})
	}
}

// A SAVE BEHIND A HELPER THAT DID NOTHING IS WHERE THEY MADE IT, and none is set aside: the script looks at the file once more there,
// the write marked by then, and what it meets was made from the whole file.
//
// Mutation: leave the mark where the script met the save.
func TestASaveBehindAHelperThatDidNothingStays(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, ours = "model = \"own\"\n", "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	for _, program := range []string{"ls", "od"} {
		for how, save := range map[string]string{"by a rename": "command cat AT.saved > AT.mine; command mv -f AT.mine AT", "in place": "command cat AT.saved > AT"} {
			t.Run("as "+program+" starts, "+how, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, s, launch := heldCodex(t, argv, helper, false, own, own+ours)
					if code, said := h.runs(launch); code != 0 {
						t.Fatalf("the launch exited %d saying %q", code, said)
					}
					putAt(t, h.target+".saved", own+"late = 1\n"+ours)
					code, said := h.runs("export WRITES=nothing; " + strings.NewReplacer("PROGRAM", program, "SAVE", strings.ReplaceAll(save, "AT", shellword.Quote(h.target)), "AT", shellword.Quote(h.target)).Replace(
						`PROGRAM() { [ ! -e AT`+heldShared+heldGave+` ] || [ -e AT.did ] || { : > AT.did; SAVE; }; command PROGRAM "$@"; }; `) + s.putBack())
					if _, err := os.Stat(h.target + ".did"); err != nil {
						t.Fatalf("nothing was saved behind the mark: %v", err)
					}
					if got, kept := readAt(h.target), h.kept(); code != 0 || got != own+"late = 1\n" || len(kept) != 0 {
						t.Errorf("the file reads %q beside %q, want what they saved without the run's, alone; it exited %d saying %q", got, kept, code, said)
					}
				})
			})
		}
	}
}

// heldCodex is a home whose Codex settings, own, a run holds, kept as a link or not, and the shell of its launch, which
// has them read as wrote. helper is the box's note helper, which [writesCut] stands before.
func heldCodex(t *testing.T, argv []string, helper []byte, linked bool, own, wrote string) (h *placedHome, s homeSettings, launch string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h = &placedHome{t: t, argv: argv, root: root, own: own, live: root + "/.tool/config.toml", target: root + "/.tool/config.toml", held: root + "/holds/config.toml"}
	if linked {
		h.target = root + "/dotfiles/config.toml"
		linkTo(t, "../dotfiles/config.toml", h.live)
	}
	putAt(t, h.target, own)
	s = h.settingsOf("box", h.held)
	s.harness, s.helper = "codex", t.TempDir()+"/helper" // not among what [placedHome.asLeft] reads: it is megabytes
	real := t.TempDir() + "/helper"
	writeHostProgram(t, real, helper, 0o700)
	writeHostProgram(t, s.helper, []byte(strings.ReplaceAll(writesCut, "REAL", shellword.Quote(real))), 0o700)
	p := Paths{Home: h.root + "/box", Box: "box"}
	putAt(t, p.LaunchedSettings(), wrote)
	if code, said := h.runs(holdHomeShell(s.live, s.held, s.box, s.settle())); code != 0 {
		t.Fatalf("the hold exited %d saying %q", code, said)
	}
	return h, s, launchedStands(s, p) + "ownhome"
}

// WHAT SOMEBODY TAKES OUT OF THE FILE'S END AFTER A LAUNCH OR A PUT-BACK THAT WAS KILLED IS GONE, or it is back and the file as they
// saved it stands beside, named: what is left is a beginning of what the put-back was writing, or of what the launch wrote,
// and nobody can tell it from a write cut short. Wherever that one was killed, whether they saved in the file's place or in
// the file itself, whose number is the noted one then, as another file's may be by chance. Where nobody saved, the file is
// whole again, and one the kill left empty is not spoken of. The note helper is the real one.
//
// WITH THE RUN'S IN FRONT, what they leave of the file given back is no beginning of the launch's text. So what they took
// out stays out where they saved in its place, which makes another file, or in it, for as long as the launch's record
// is there to say so and the write's mark is not.
//
// Mutations, each red: write the rest over a piece without keeping it; take what is a beginning of the launch's text for
// what the killed one wrote; go by the text alone, whichever file it is in; keep the write's mark once it is whole.
func TestWhatIsTakenOutAfterAKillIsNeverBackUnsaid(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const rest, line = "model = \"own\"\n", "sandbox_mode = \"mine\"\n"
	const wrote = rest + line + "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for n, name := range []string{"a file, saved in its place", "a file, saved in it", "a link, saved in its end's place", "a link, saved in its end"} {
		for m, killed := range []string{"a launch", "a launch, and all behind it out", "an end", "an end, and all behind it out", "an end, the run's in front"} {
			t.Run(name+", "+killed, func(t *testing.T) {
				t.Parallel()
				wrote, front := wrote, strings.HasSuffix(killed, "front")
				if front {
					wrote = "approval_policy = \"never\"\n" + wrote
				}
				h, s, script := heldCodex(t, shells[(n+m)%len(shells)], helper, strings.HasPrefix(name, "a link"), rest+line, wrote)
				if strings.HasPrefix(killed, "an end") {
					if code, said := h.runs(script); code != 0 {
						t.Fatalf("the launch exited %d saying %q", code, said)
					}
					script = s.putBack()
				}
				finished, back, empty, whole, marked := map[string]bool{}, 0, 0, 0, 0
				for _, step := range h.steps(script) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					left := h.asLeft()
					if finished[left] {
						continue
					}
					finished[left] = true
					h.do(os.RemoveAll(h.target + heldShared + ".lock"))
					stood := readAt(h.target)
					before, behind, has := strings.Cut(stood, line)
					if strings.HasSuffix(killed, "out") {
						behind = ""
					}
					if has && strings.HasSuffix(name, "place") {
						h.savedOver(h.target, before+behind)
					} else if has {
						putAt(t, h.target, before+behind)
					}
					out := front && stood == h.own && strings.Contains(left, heldShared+heldRan) && !strings.Contains(left, heldGave)
					if out {
						whole++
					}
					if stood == h.own && strings.Contains(left, heldGave) {
						marked++
					}
					code, said := h.runs("che=1 chl=1; " + s.putBack())
					got, kept := readAt(h.target), h.kept()
					if at := kept[rest]; code != 0 || !strings.HasPrefix(got, rest) || strings.Contains(got, "crewlet_rt1") ||
						has && strings.Contains(got, line) && (at == "" || !strings.Contains(said, at)) ||
						out && strings.Contains(got, line) ||
						!has && (got != h.own || stood == "" && len(kept)+len(said) != 0) {
						t.Errorf("killed as program %d started, %s, with %q there, the clear exited %d saying %q, the file reading %q and %q kept", step.n, step.program, stood, code, said, got, kept)
					}
					if has && strings.Contains(got, line) {
						back++
					}
					if stood == "" {
						empty++
					}
				}
				if t.Logf("of %d states a kill leaves, the line is back in %d, the file stood empty in %d, and the line had to stay out in %d", len(finished), back, empty, whole); empty == 0 || back == len(finished) || front && whole == 0 {
					t.Error("no kill left the file empty, or the line never went, or never had to stay out")
				}
				if marked > 1 { // killed as the mark goes
					t.Errorf("the write's mark stood beside the whole file after %d kills, want it to go at once", marked)
				}
			})
		}
	}
}

// WHAT WAS SAVED OVER THE LINK AND TAKEN OUT OF THE LINKED FILE AGAIN STAYS OUT, or it is back and the file as they saved
// it stands beside, named: as the end goes on, or after it was killed anywhere, the file given back whole and the launch's
// record not gone yet among it, and whether they saved in the file or in its place. The note helper is the real one.
//
// Mutation, red: hold the file to the launch once it was given back whole.
func TestWhatIsTakenOutOfTheLinkedFileAgainStaysOut(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const model, behind = "model = \"own\"\n", "\n[mcp_servers.home]\ncommand = \"home-mcp\"\n"
	const own = model + behind
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for n, name := range []string{"in its place", "in it", "in its place, the line last", "in it, the line last"} {
		for m, killed := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", the end killed"}[killed], func(t *testing.T) {
				t.Parallel()
				h, s, launch := heldCodex(t, shells[(n+m)%len(shells)], helper, true, own, own+table)
				if code, said := h.runs(launch); code != 0 {
					t.Fatalf("the launch exited %d saying %q", code, said)
				}
				theirs := model + "sandbox_mode = \"mine\"\n" + behind
				if strings.HasSuffix(name, "last") {
					theirs = own + "[mcp_servers.mine]\ncommand = \"mine\"\n"
				}
				h.savedOver(s.live, theirs+table)
				save := "grep -v mine " + h.target + " > " + h.root + "/edited; if ! cmp -s " + h.root + "/edited " + h.target + "; then : > " + h.root + "/met; "
				if strings.HasPrefix(name, "in its") {
					save += "mv -f " + h.root + "/edited " + h.target + "; fi"
				} else {
					save += "cat " + h.root + "/edited > " + h.target + "; fi"
				}
				met, out := 0, 0
				judge := func(at string, said string) {
					t.Helper()
					if _, err := os.Stat(h.root + "/met"); err != nil {
						return // the file had not been given the line yet
					}
					met++
					code, last := h.runs("che=1 chl=1; " + s.putBack())
					said += last
					got, beside := readAt(h.target), false
					for kept, at := range h.kept() {
						beside = beside || strings.HasPrefix(kept, model) && !strings.Contains(kept, "mine") && strings.Contains(said, at)
					}
					if !strings.Contains(got, "mine") {
						out++
					} else if !beside {
						t.Errorf("%s, it is back, and no word is said of the save", at)
					}
					if code != 0 || !strings.HasPrefix(got, model) || !strings.Contains(got, strings.TrimSpace(behind)) || strings.Contains(got, "crewlet_rt1") {
						t.Errorf("%s, the clear exited %d saying %q, the file reading %q", at, code, said, got)
					}
				}
				if killed {
					finished := map[string]bool{}
					for _, step := range h.steps(s.putBack()) {
						h.do(os.RemoveAll(h.root))
						h.do(os.Rename(step.tree, h.root))
						left := h.asLeft()
						if finished[left] {
							continue
						}
						finished[left] = true
						h.do(os.RemoveAll(h.target + heldShared + ".lock"))
						h.do(os.RemoveAll(s.live + heldShared + ".lock"))
						h.do(exec.CommandContext(t.Context(), "sh", "-c", save).Run()) //nolint:gosec // the test's own files
						judge(fmt.Sprintf("killed as program %d started, %s", step.n, step.program), "")
					}
				} else {
					anew := h.startsAnew()
					for at, started := 1+n, 1+n; at <= started; at += 4 {
						anew()
						var said [2]string
						_, said, started = whileAt(t, h.argv, at, s.putBack(), save, false)
						judge(fmt.Sprintf("saved as program %d of %d started", at, started), said[0])
					}
				}
				if t.Logf("taken out %d times, it stayed out %d", met, out); met < 5 || !strings.HasSuffix(name, "last") && out < met/2 {
					t.Error("it was there too few times to show anything, or stayed out too seldom")
				}
			})
		}
	}
}

// AND WITH A SECOND RUN AT WORK on the same linked file, by a link of its own: the first's end, killed anywhere too, takes
// its own server out and leaves the second's, whose end takes that out. The line saved over the first's link comes into the
// file with the last end, the first's record long gone: taken out there again, it stays out or is said and kept. The note
// helper is the real one.
//
// Mutation, red: hold the file to the launch once it was given back whole.
func TestWhatIsTakenOutStaysOutBesideARunAtWork(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const model, behind = "model = \"own\"\n", "\n[mcp_servers.home]\ncommand = \"home-mcp\"\n"
	const own, first, second = model + behind, "crewlet_rt1.0123456789abcdef.c2VhdA", "crewlet_rt1.fedcba9876543210.c2VhdA"
	table := func(token string) string {
		return "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/" + token + "\"\n"
	}
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for n := range 2 * len(shells) {
		for _, killed := range []bool{true, false} {
			last, argv := n >= len(shells), shells[n%len(shells)]
			t.Run(map[bool]string{false: "the first's end, ", true: "the last end, "}[last]+argv[0]+map[bool]string{true: ", killed"}[killed], func(t *testing.T) {
				t.Parallel()
				h, s, launch := heldCodex(t, argv, helper, true, own, own+table(first))
				h.holds = h.target
				must := func(cmd string) string {
					t.Helper()
					code, said := h.runs(cmd)
					if code != 0 {
						t.Fatalf("it exited %d saying %q", code, said)
					}
					return said
				}
				must(launch)
				two := h.settingsOf("two", h.root+"/holds/two/config.toml")
				two.harness, two.helper, two.live = s.harness, s.helper, h.root+"/two/config.toml"
				linkTo(t, "../dotfiles/config.toml", two.live)
				must(holdHomeShell(two.live, two.held, two.box, two.settle()))
				p := Paths{Home: h.root + "/two", Box: "two"}
				putAt(t, p.LaunchedSettings(), own+table(second))
				must(launchedStands(two, p) + "ownhome")
				if got := readAt(h.target); !strings.Contains(got, second) {
					t.Fatalf("the second launch left %q", got)
				}
				h.savedOver(s.live, model+"sandbox_mode = \"mine\"\n"+behind+table(first))
				save := "grep -v mine " + h.target + " > " + h.root + "/edited; if ! cmp -s " + h.root + "/edited " + h.target + "; then : > " + h.root + "/met; mv -f " + h.root + "/edited " + h.target + "; fi"
				met, out, end := 0, 0, s
				firstOver := func(at, said string) string {
					t.Helper()
					said += must("che=1 chl=1; " + s.putBack())
					if got := readAt(h.target); !strings.Contains(got, second) || strings.Contains(got, first) || strings.Contains(got, "mine") {
						t.Errorf("%s, the file reads %q beside the second run at work, want its server alone; said %q", at, got, said)
					}
					return said
				}
				if last {
					firstOver("the first over", "")
					end = two
				}
				judge := func(at, said string) {
					t.Helper()
					if !last {
						said = firstOver(at, said)
					}
					said += must("che=1 chl=1; " + two.putBack())
					got, beside := readAt(h.target), false
					for kept, path := range h.kept() {
						beside = beside || strings.HasPrefix(kept, model) && !strings.Contains(kept, "mine") && strings.Contains(said, path)
					}
					if !strings.HasPrefix(got, model) || !strings.Contains(got, strings.TrimSpace(behind)) || strings.Contains(got, "crewlet_rt1") {
						t.Errorf("%s, both ended, the file reads %q; said %q", at, got, said)
					}
					if _, err := os.Stat(h.root + "/met"); err != nil {
						return // the file had not been given the line yet
					}
					if met++; !strings.Contains(got, "mine") {
						out++
					} else if !beside {
						t.Errorf("%s, the line is back, and no word is said of the save: %q", at, said)
					}
				}
				if killed {
					finished := map[string]bool{}
					for _, step := range h.steps(end.putBack()) {
						h.do(os.RemoveAll(h.root))
						h.do(os.Rename(step.tree, h.root))
						left := h.asLeft()
						if finished[left] {
							continue
						}
						finished[left] = true
						h.do(os.RemoveAll(h.target + heldShared + ".lock"))
						h.do(os.RemoveAll(end.live + heldShared + ".lock"))
						h.do(exec.CommandContext(t.Context(), "sh", "-c", save).Run()) //nolint:gosec // the test's own files
						judge(fmt.Sprintf("killed as program %d started, %s", step.n, step.program), "")
					}
				} else {
					anew := h.startsAnew()
					for at, started := 1+n%4, 1+n%4; at <= started; at += 4 {
						anew()
						var said [2]string
						_, said, started = whileAt(t, h.argv, at, end.putBack(), save, false)
						judge(fmt.Sprintf("saved as program %d of %d started", at, started), said[0])
					}
				}
				if t.Logf("taken out %d times, it stayed out %d", met, out); last != (met >= 3) || last && out == 0 {
					t.Error("it was there too few times to show anything, or never stayed out, or was there before the last end")
				}
			})
		}
	}
}

// WHAT SOMEBODY ADDS TO A FILE A KILLED END LEFT HALF WRITTEN COSTS NOTHING OF THEIR OWN: whatever stands there as they add
// it, the next clear leaves all they had before the run, and what they added too, or the file as they saved it beside, named.
// An empty file they put in its place is said to be given back. The note helper is the real one.
//
// Mutations, each red: hold what stands there to the launch, though the end was killed as it wrote; or take any file with a
// beginning of the copy for what it wrote.
func TestASaveIntoAHalfWrittenFileCostsNothing(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, added = "model = \"own\"\nmodel_verbosity = \"low\"\n", "sandbox_mode = \"mine\"\n"
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for n, name := range []string{"a file, saved in its place", "a file, saved in it", "a link, saved in its end's place", "a link, saved in its end"} {
		for whom, writes := range byWhom {
			t.Run(name+", written "+whom, func(t *testing.T) {
				t.Parallel()
				h, s, launch := heldCodex(t, shells[n], helper, strings.HasPrefix(name, "a link"), own, own+table)
				if code, said := h.runs(launch); code != 0 {
					t.Fatalf("the launch exited %d saying %q", code, said)
				}
				finished, half, emptied := map[string]bool{}, 0, 0
				for _, step := range h.steps(writes + s.putBack()) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					left := h.asLeft()
					if finished[left] {
						continue
					}
					finished[left] = true
					h.do(os.RemoveAll(h.target + heldShared + ".lock"))
					stood := readAt(h.target)
					texts := []string{stood}
					if stood == "" {
						half++
						texts = append(texts, "model = \"own\"\n") // a longer write's, cut short
					}
					anew := h.startsAnew()
					for i, text := range texts {
						if i > 0 {
							anew()
							putAt(t, h.target, text)
						}
						if strings.HasSuffix(name, "place") {
							h.savedOver(h.target, added+text)
						} else {
							putAt(t, h.target, added+text)
						}
						code, said := h.runs("che=1 chl=1; " + s.putBack())
						got, beside := readAt(h.target), false
						for kept, at := range h.kept() {
							beside = beside || strings.Contains(kept, added) && strings.Contains(said, at)
						}
						if code != 0 || strings.Contains(got, "crewlet_rt1") || !strings.Contains(got, own) || !strings.Contains(got, added) && !beside {
							t.Errorf("killed as program %d started, %s, with %q there, the clear exited %d saying %q, the file reading %q", step.n, step.program, text, code, said, got)
						}
					}
					if strings.HasSuffix(name, "place") && strings.Contains(left, heldGave) {
						emptied++
						anew()
						h.savedOver(h.target, "")
						if code, said := h.runs("che=1 chl=1; " + s.putBack()); code != 0 || said == "" || readAt(h.target) != own {
							t.Errorf("killed as program %d started, %s, and emptied by somebody since, the clear exited %d saying %q, the file reading %q", step.n, step.program, code, said, readAt(h.target))
						}
					}
				}
				if half == 0 || strings.HasSuffix(name, "place") && emptied == 0 {
					t.Error("no kill left the file empty, or as it was written, so this shows nothing")
				}
			})
		}
	}
}

// halfStopped leaves the home as cmd, killed, leaves it where found first holds, its locks another's by then.
func (h *placedHome) halfStopped(cmd string, found func() bool) {
	h.t.Helper()
	for _, step := range h.steps(cmd) {
		h.do(os.RemoveAll(h.root))
		h.do(os.Rename(step.tree, h.root))
		h.do(os.RemoveAll(h.target + heldShared + ".lock"))
		h.do(os.RemoveAll(h.live + heldShared + ".lock"))
		if found() {
			return
		}
	}
	h.t.Fatal("no kill left the file so")
}

// A SAVE MADE FROM A FILE THAT WAS ONLY HALF WRITTEN COSTS NOTHING OF THE PERSON'S OWN, whatever stopped the write, a put-back's
// or a launch's, killed or on a full disk, and wherever they saved: into the file, over a link to it, or with the file itself
// moved there. The next clear leaves all they had before the run, and the save lies beside it, named: what was taken out of a
// half is back too, since nobody can tell. That clear killed anywhere, the one behind it answers the same. The note helper is the real one.
//
// Mutations, each red: ask nothing of a file saved over a link; take the run's own hold of a file moved there for one whose
// write was over.
func TestASaveMadeFromAHalfCostsNothing(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const model, midst, last = "model = \"own\"\n", "model_verbosity = \"low\"\n", "review_model = \"theirs\"\n"
	const own, half, added = model + midst + last, model + midst, "sandbox_mode = \"mine\"\n"
	const table = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	saves := []struct {
		name, text string
		by         func(h *placedHome, text string)
	}{
		{"into it, a line more", added + half, func(h *placedHome, text string) { putAt(h.t, h.target, text) }},
		{"in its place, a line more", half + added, func(h *placedHome, text string) { h.savedOver(h.target, text) }},
		{"in its place, an entry out", midst, func(h *placedHome, text string) { h.savedOver(h.target, text) }},
		{"over the link, a line first", added + half, func(h *placedHome, text string) { h.savedOver(h.live, text) }},
		{"over the link, a line last", half + added, func(h *placedHome, text string) { h.savedOver(h.live, text) }},
		{"over the link, an entry out", midst, func(h *placedHome, text string) { h.savedOver(h.live, text) }},
		{"moved over the link", added + half, func(h *placedHome, text string) {
			h.do(os.Rename(h.target, h.live))
			putAt(h.t, h.live, text)
		}},
		{"over the link, the file gone", added + half, func(h *placedHome, text string) {
			h.savedOver(h.live, text)
			h.do(os.Remove(h.target))
		}},
	}
	full := func(h *placedHome, writes string) string {
		if writes == "" {
			return "export WRITES=" + strconv.Itoa(len(half)) + "; "
		}
		return writes + `cat() { if [ "$#" = 0 ] && [ ! -s ` + h.target + ` ]; then head -c ` + strconv.Itoa(len(half)) + `; return 1; fi; command cat "$@"; }; `
	}
	stops := map[string]func(h *placedHome, writes, launch, back string){
		"a killed end": func(h *placedHome, writes, launch, back string) {
			h.runsWhole(launch)
			h.halfStopped(writes+back, func() bool { return readAt(h.target) == "" })
		},
		"a killed launch": func(h *placedHome, writes, launch, _ string) {
			h.halfStopped(writes+launch, func() bool { return readAt(h.target) == "" })
		},
		"a killed launch, and its end": func(h *placedHome, writes, launch, back string) {
			h.halfStopped(writes+launch, func() bool { return readAt(h.target) == "" })
			putAt(h.t, h.target, half)
			h.halfStopped(writes+"che=1 chl=1; "+back, func() bool { return readAt(h.target) == "" })
		},
		"an end on a full disk": func(h *placedHome, writes, launch, back string) {
			h.runsWhole(launch)
			if code, said := h.runs(full(h, writes) + back); code == 0 || readAt(h.target) != half {
				h.t.Fatalf("the end exited %d saying %q, the file reading %q", code, said, readAt(h.target))
			}
		},
		"a launch on a full disk": func(h *placedHome, writes, launch, _ string) {
			if code, said := h.runs(full(h, writes) + launch); code == 0 || readAt(h.target) != half {
				h.t.Fatalf("the launch exited %d saying %q, the file reading %q", code, said, readAt(h.target))
			}
		},
	}
	judge := func(h *placedHome, stop, at, text, said, back string) {
		h.t.Helper()
		code, more := h.runs("che=1 chl=1; " + back)
		said += more
		if got, beside := readAt(h.live), h.kept()[text]; code != 0 || got != own || beside == "" || !strings.Contains(said, beside) {
			h.t.Errorf("%s: the clear exited %d saying %q, the file reading %q, want all that was theirs, and %q beside it, named", at, code, said, got, text)
		}
		// Where a launch and then a put-back stopped, it can't be told which of the two halves the save was made from.
		if put, run := strings.HasPrefix(stop, "a killed end") || strings.HasPrefix(stop, "an end"), strings.HasPrefix(stop, "a launch") || stop == "a killed launch"; strings.Contains(said, "after a put-back of it had") && !put ||
			strings.Contains(said, "while a run was writing it") && !run {
			h.t.Errorf("%s: %q names what did not stop there", at, said)
		}
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		for stop, stopped := range stops {
			for whom, writes := range byWhom {
				t.Run(stop+", written "+whom, func(t *testing.T) {
					t.Parallel()
					h, s, launch := heldCodex(t, argv, helper, true, own, own+table)
					stopped(h, writes, launch, s.putBack())
					putAt(t, h.target, half)
					anew := h.startsAnew()
					for _, save := range saves {
						anew()
						h.markedAnew()
						save.by(h, save.text)
						judge(h, stop, save.name, save.text, "", s.putBack())
					}
					// AND WITH THAT CLEAR KILLED, as the save was first seen or later: once in each shell for each of the two places.
					if stop != "a killed end" && stop != "a killed launch" {
						return
					}
					for _, save := range []int{1, 3} {
						anew()
						h.markedAnew()
						saves[save].by(h, saves[save].text)
						finished := map[string]bool{}
						for _, step := range h.steps(writes + "che=1 chl=1; " + s.putBack()) {
							h.do(os.RemoveAll(h.root))
							h.do(os.Rename(step.tree, h.root))
							left := h.asLeft()
							if finished[left] {
								continue
							}
							finished[left] = true
							h.do(os.RemoveAll(h.target + heldShared + ".lock"))
							h.do(os.RemoveAll(h.live + heldShared + ".lock"))
							judge(h, stop, fmt.Sprintf("%s, the clear killed as program %d started, %s", saves[save].name, step.n, step.program), saves[save].text, step.said, s.putBack())
						}
					}
				})
			}
		}
	})
}

// AND ONE MADE FROM THE WHOLE FILE COUNTS AS IT IS: a line added over the link is in the file, an entry taken out there stays
// out, though a put-back is cut short behind that save, and so does what is saved at that path next. Only once the link is
// there again is a save read from the half behind it. A second run's launch over a half makes the file whole: what is
// changed from then on is taken up, and nothing is said of a write cut short. The note helper is the real one.
//
// Mutations, each red: take every save over a link for one made from a half where the file is one by now; leave the
// put-back's mark when a launch has written the file.
func TestASaveMadeFromTheWholeFileCountsBesideAHalf(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const model, midst, last = "model = \"own\"\n", "model_verbosity = \"low\"\n", "review_model = \"theirs\"\n"
	const own, half, added = model + midst + last, model, "sandbox_mode = \"mine\"\n"
	const table, second = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n",
		"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.fedcba9876543210.c2VhdA\"\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		empty := func(h *placedHome) func() bool { return func() bool { return readAt(h.target) == "" } }
		judge := func(h *placedHome, at, cmd, want string, words bool) {
			h.t.Helper()
			code, said := h.runs(cmd)
			lines := strings.SplitAfter(readAt(h.live), "\n")
			slices.Sort(lines)
			wants := strings.SplitAfter(want, "\n")
			slices.Sort(wants)
			if got := strings.Join(lines, ""); code != 0 || got != strings.Join(wants, "") || strings.Contains(said, "cut short") != words {
				h.t.Errorf("%s: the clear exited %d saying %q, the file reading %q, want %q", at, code, said, got, want)
			}
		}
		t.Run("one run", func(t *testing.T) {
			t.Parallel()
			h, s, launch := heldCodex(t, argv, helper, true, own, own+table)
			clearing := "che=1 chl=1; " + s.putBack()
			h.runsWhole(launch)
			anew := h.startsAnew()
			h.savedOver(h.live, added+own+table)
			judge(h, "a line more over the link", clearing, own+added, false)
			anew()
			h.savedOver(h.live, model+midst+table)
			judge(h, "an entry out over the link", clearing, model+midst, false)
			anew()
			h.savedOver(h.live, model+midst+table)
			h.halfStopped(s.putBack(), empty(h))
			putAt(t, h.target, half)
			anew = h.startsAnew()
			judge(h, "an entry out before the write cut short", "che=1 chl=1; "+s.putBack(), model+midst, true) // the half itself is kept, and said
			anew()
			h.savedOver(h.live, added+model+midst+table)
			judge(h, "a line more at that path since", clearing, model+midst+added, true)
			anew()
			h.do(os.Remove(h.live))
			linkTo(t, "../dotfiles/config.toml", h.live)
			putAt(t, s.held+heldLinked, model+midst)
			h.savedOver(h.live, added+half)
			judge(h, "a line more once the link was there again", clearing, model+midst, true)
			if h.kept()[added+half] == "" {
				t.Error("that save is not kept")
			}
		})
		t.Run("a second run over a half", func(t *testing.T) {
			t.Parallel()
			h, s, launch := heldCodex(t, argv, helper, true, own, own+table)
			h.holds = h.target
			h.runsWhole(launch)
			h.halfStopped(s.putBack(), empty(h))
			putAt(t, h.target, half)
			two := h.settingsOf("two", h.root+"/holds/two/config.toml")
			two.harness, two.helper, two.live = s.harness, s.helper, h.root+"/two/config.toml"
			linkTo(t, "../dotfiles/config.toml", two.live)
			h.runsWhole(holdHomeShell(two.live, two.held, two.box, two.settle()))
			p := Paths{Home: h.root + "/two", Box: "two"}
			putAt(t, p.LaunchedSettings(), own+second)
			launch = launchedStands(two, p) + "ownhome"
			clearing := "che=1 chl=1; " + s.putBack() + " && " + two.putBack()
			before := h.startsAnew()
			h.runsWhole(launch)
			if got := readAt(h.target); got != own+second {
				t.Fatalf("the second launch left %q", got)
			}
			anew := h.startsAnew()
			for at, path := range map[string]string{"the file": h.target, "the second's link": two.live} {
				anew()
				h.savedOver(path, added+own+second)
				judge(h, "a line more, "+at, clearing, own+added, false)
			}
			// KILLED AS IT HAD WRITTEN THE FILE, before the mark was gone: a save over the link is known by the file, and one in the
			// file's place is kept beside it, a write of it having been cut short indeed.
			before()
			h.halfStopped(launch, func() bool { return readAt(h.target) == own+second && readAt(h.target+heldShared+heldGave) != "" })
			anew = h.startsAnew()
			h.savedOver(two.live, added+own+second)
			judge(h, "a line more over the link, the launch killed behind its write", clearing, own+added, false)
			anew()
			h.savedOver(h.target, added+own+second)
			judge(h, "a line more in the file, the launch killed behind its write", clearing, own, true)
			beside := false
			for kept := range h.kept() {
				beside = beside || strings.HasPrefix(kept, added+own) && !strings.Contains(kept, "crewlet_rt1")
			}
			if !beside {
				t.Errorf("that save is not kept without what was the run's: %q", h.kept())
			}
		})
	})
}

// NOR DOES ANOTHER RUN IN BETWEEN MAKE IT ONE FROM THE WHOLE FILE: that run's launch makes the file whole, by the same link or
// by one of its own, before anybody looked at what was saved, or its hold does, where the first run is long dead. All they
// had is there once both are over, and the save lies beside it, named, one that only took the half's last lines out too.
// The note helper is the real one.
//
// Mutations, each red: forget the paths that were files as a launch wrote the file; write over a half without keeping it; ask
// anew at each look what a save was made from.
func TestASaveMadeFromAHalfOutlastsAnotherRun(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const model, midst, last = "model = \"own\"\n", "model_verbosity = \"low\"\n", "review_model = \"theirs\"\n"
	const own, half, added = model + midst + last, model + midst, "sandbox_mode = \"mine\"\n"
	const table, second = "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n",
		"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.fedcba9876543210.c2VhdA\"\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, killed := range []string{"the end", "the launch"} {
			for whom, writes := range byWhom {
				t.Run(killed+" killed, written "+whom, func(t *testing.T) {
					t.Parallel()
					h, s, launch := heldCodex(t, argv, helper, true, own, own+table)
					h.holds = h.target
					empty := func() bool { return readAt(h.target) == "" }
					if killed == "the end" {
						h.runsWhole(launch)
						h.halfStopped(writes+s.putBack(), empty)
					} else {
						h.halfStopped(writes+launch, empty)
					}
					putAt(t, h.target, half)
					anew := h.startsAnew()
					for _, live := range []string{h.live, h.root + "/two/config.toml"} {
						two := h.settingsOf("two", h.root+"/holds/two/config.toml")
						two.harness, two.helper, two.live = s.harness, s.helper, live
						p := Paths{Home: h.root + "/two", Box: "two"}
						launched := launchedStands(two, p) + "ownhome"
						for _, dead := range []bool{false, true} {
							for path, text := range map[string]string{h.live: added + half, h.target: model} {
								at := fmt.Sprintf("%s killed, %q saved at %s, the second run by %s, the first dead %v", killed, text, path, live, dead)
								anew()
								h.markedAnew()
								if live != h.live {
									linkTo(t, "../dotfiles/config.toml", live)
								}
								if path == h.live {
									h.savedOver(path, text)
								} else {
									putAt(t, path, text)
								}
								if dead {
									entries, err := filepath.Glob(h.target + heldShared + ".d/*")
									h.do(err)
									for _, entry := range entries {
										aged(t, entry, 2*heldLapseSeconds*time.Second)
									}
								}
								putAt(t, p.LaunchedSettings(), own+second)
								said, clearing := "", "che=1 chl=1; "+s.putBack()
								for _, cmd := range []string{holdHomeShell(two.live, two.held, two.box, two.settle()), launched, two.putBack()} {
									code, more := h.runs(cmd)
									if said += more; code != 0 {
										t.Fatalf("%s: a step exited %d, all said %q", at, code, said)
									}
								}
								judge := func(at, said string) {
									code, more := h.runs(clearing)
									said += more
									beside := false
									for kept, named := range h.kept() {
										beside = beside || kept == text && strings.Contains(said, named)
									}
									if got := readAt(h.target); code != 0 || got != own || !beside {
										t.Errorf("%s: the clear exited %d, all said %q, the file reading %q, want all that was theirs, and that save beside it, named; kept are %q", at, code, said, got, h.kept())
									}
								}
								if dead || live == h.live || path != h.live || killed != "the end" {
									judge(at, said)
									continue
								}
								// AND THE FIRST LOOK AT THAT SAVE KILLED: nothing but its record says by then what it was made from.
								finished := map[string]bool{}
								for _, step := range h.steps(clearing) {
									h.do(os.RemoveAll(h.root))
									h.do(os.Rename(step.tree, h.root))
									left := h.asLeft()
									if finished[left] {
										continue
									}
									finished[left] = true
									h.do(os.RemoveAll(h.target + heldShared + ".lock"))
									h.do(os.RemoveAll(h.live + heldShared + ".lock"))
									judge(fmt.Sprintf("%s, the clear killed as program %d started, %s", at, step.n, step.program), said+step.said)
								}
							}
						}
					}
				})
			}
		}
	})
}

// WHAT A LAUNCH NOTES OF THE OTHER RUNS' PATHS IS OF THOSE THAT WERE FILES BY THEN ALONE: that launch killed between its note and
// its write, and run again, a save over a path that was a link still, made from the whole file, counts, and the one noted lies
// beside its path, named. The note helper is the real one.
//
// Mutation, red: note every run's path.
func TestALaunchsNoteOfOtherPathsLeavesTheLinksAlone(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, half, added, more = "model = \"own\"\nmodel_verbosity = \"low\"\n", "model = \"own\"\n", "sandbox_mode = \"mine\"\n", "review_model = \"mine\"\n"
	table := func(token string) string {
		return "\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1." + token + ".c2VhdA\"\n"
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		for whom, writes := range byWhom {
			t.Run("written "+whom, func(t *testing.T) {
				t.Parallel()
				h, s, launch := heldCodex(t, argv, helper, true, own, own+table("0123456789abcdef"))
				h.holds = h.target
				h.runsWhole(launch)
				clears, launches, lives := []string{s.putBack()}, map[string]string{}, map[string]string{}
				for _, box := range []string{"two", "three"} {
					run := h.settingsOf(box, h.root+"/holds/"+box+"/config.toml")
					run.harness, run.helper, run.live = s.harness, s.helper, h.root+"/"+box+"/config.toml"
					linkTo(t, "../dotfiles/config.toml", run.live)
					h.runsWhole(holdHomeShell(run.live, run.held, run.box, run.settle()))
					p := Paths{Home: h.root + "/" + box, Box: box}
					putAt(t, p.LaunchedSettings(), own+table(strings.Repeat(box[:1], 16)))
					launches[box], lives[box] = launchedStands(run, p)+"ownhome", run.live
					clears = append(clears, run.putBack())
				}
				h.halfStopped(writes+launches["two"], func() bool { return readAt(h.target) == "" })
				putAt(t, h.target, half)
				h.savedOver(h.live, added+half)
				notes := h.target + heldShared + heldHalves
				h.halfStopped(writes+launches["three"], func() bool {
					noted, _ := os.ReadDir(notes)
					return len(noted) != 0 && readAt(h.target) == half
				})
				h.runsWhole(launches["three"])
				if noted, err := os.ReadDir(notes); err != nil || len(noted) != 1 {
					t.Fatalf("noted are %v (%v), want the one path that was a file", noted, err)
				}
				h.savedOver(lives["two"], more+readAt(h.target))
				said := ""
				for _, clear := range clears {
					code, more := h.runs("che=1 chl=1; " + clear)
					if said += more; code != 0 {
						t.Fatalf("a clear exited %d, all said %q", code, said)
					}
				}
				got, beside := readAt(h.target), h.kept()[added+half]
				if !strings.Contains(got, own) || !strings.Contains(got, more) || strings.Contains(got, added) || strings.Contains(got, "crewlet_rt1") || beside == "" || !strings.Contains(said, beside) {
					t.Errorf("the clears said %q, the file reading %q, want the second's line in it and the first's save beside; kept are %q", said, got, h.kept())
				}
			})
		}
	})
}

// markedAnew has a put-back's mark name the file as it lies now: a copy of the home gave it another number.
func (h *placedHome) markedAnew() {
	h.t.Helper()
	mark := h.target + heldShared + heldGave
	if _, err := os.Stat(mark); err != nil {
		return
	}
	number, err := exec.CommandContext(h.t.Context(), "ls", "-i", h.target).Output() //nolint:gosec // the test's own file
	h.do(err)
	h.do(os.WriteFile(mark, []byte(strings.Fields(string(number))[0]), 0o600))
}

// runsWhole runs cmd, which has to succeed.
func (h *placedHome) runsWhole(cmd string) string {
	h.t.Helper()
	code, said := h.runs(cmd)
	if code != 0 {
		h.t.Fatalf("it exited %d saying %q", code, said)
	}
	return said
}

// A FILE MADE ANEW WHERE A LINK WAS TAKES NOTHING OUT OF THE FILE THAT LED TO, by a person or by another run that found
// no file there, and changed since: whichever of the runs ends first, a third by that path or not, one of them killed or
// not, and whatever was changed in the linked file meanwhile. That one has all its own again, or, where the new file has
// one entry as it was there, stands beside it as it was, named. What was added at either place is there or in the file set
// aside and named, and nothing of a run's is. The note helper is the real one.
//
// Mutation, red: hold a file saved over a link to the launch, whatever it shows.
func TestAFileMadeAnewWhereALinkWasTakesNothingOutOfItsFile(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "model = \"own\"\nspare = \"s\"\n[mcp_servers.home]\ncommand = \"home-mcp\"\n"
	// Each step a word: S a run starts, E it ends, C a clear ends it, L the link is deleted, N a file of one line is saved
	// over it and O one of that line and an entry as the linked file has it, P the line is added at the path and Q both, F one
	// in the linked file.
	for _, history := range []string{"S0 N E0", "S0 N S1 E1 E0", "S0 N S1 E0 E1", "S0 L S1 P E1 E0", "S0 L S1 P E0 E1", "S0 L S1 P E1 C0",
		"S0 F L S1 P E1 E0", "S0 F L S1 P E0 E1", "S0 L S1 F P E1 E0", "S0 S2 L S1 P E1 E0 E2", "S0 S2 L S1 P E0 E1 E2", "S0 S2 L S1 P E2 E1 E0",
		"S0 O E0", "S0 O S1 E1 E0", "S0 L S1 Q E1 E0", "S0 L S1 Q E0 E1"} {
		t.Run(history, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: argv, root: root, live: root + "/.tool/config.toml", target: root + "/dotfiles/config.toml"}
				putAt(t, h.target, own)
				linkTo(t, "../dotfiles/config.toml", h.live)
				writeHostProgram(t, root+"/helper", helper, 0o700)
				var heard strings.Builder
				does := func(step, cmd string) {
					code, said := h.runs(cmd)
					fmt.Fprintf(&heard, "%s: %q\n", step, said)
					if code != 0 {
						t.Fatalf("%s exited %d; all of it:\n%s", step, code, heard.String())
					}
				}
				for step := range strings.FieldsSeq(history) {
					box := "box" + step[1:]
					p, held := Paths{Home: root + "/" + box, Box: box}, root+"/holds/"+box+"/config.toml"
					s := h.settingsOf(box, held)
					s.harness = "codex"
					switch step[0] {
					case 'S':
						does(step, holdHomeShell(s.live, s.held, s.box, s.settle()))
						putAt(t, p.LaunchedSettings(), "approval_policy = \"never\"\n"+readAt(held)+"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1."+box+"\"\n")
						does(step, launchedStands(s, p)+"ownhome")
					case 'E':
						does(step, s.putBack())
					case 'C':
						does(step, "che=1 chl=1; "+s.putBack())
					case 'L':
						h.do(os.Remove(h.live))
					case 'N':
						h.savedOver(h.live, "k2 = 2\n")
					case 'O':
						h.savedOver(h.live, "k2 = 2\nmodel = \"own\"\n")
					case 'P':
						h.savedOver(h.live, "k2 = 2\n"+readAt(h.live))
					case 'Q':
						h.savedOver(h.live, "k2 = 2\nmodel = \"own\"\n"+readAt(h.live))
					case 'F':
						h.savedOver(h.target, "k1 = 1\n"+readAt(h.target))
					}
				}
				file, path := readAt(h.target), readAt(h.live)
				live := file + path
				for _, of := range []string{h.live, h.target} {
					kept, _ := filepath.Glob(of + ".crewlet-kept-*")
					for _, at := range kept {
						if !strings.Contains(heard.String(), at) {
							t.Errorf("%s was set aside and not named", at)
						}
						if path += readAt(at); of == h.target && strings.ContainsAny(history, "OQ") {
							file += readAt(at)
						}
					}
				}
				for _, want := range []string{"model = \"own\"", "spare = \"s\"", "home-mcp"} {
					if !strings.Contains(file, want) {
						t.Errorf("the linked file lost %s", want)
					}
				}
				if !strings.Contains(file+path, "k2 = 2") || strings.Contains(history, "F") && !strings.Contains(file+path, "k1 = 1") {
					t.Error("a line that was added is gone")
				}
				if strings.Contains(file+path, "crewlet_rt1") || strings.Contains(live, "approval_policy") {
					t.Error("something of a run's was left")
				}
				if t.Failed() {
					t.Logf("the linked file reads %q and the path %q; all of it:\n%s", file, path, heard.String())
				}
			})
		})
	}
}

// A SECOND SAVE OVER A LINK GOES ON TOP OF THE FIRST, held to what it was read from, the file once the link was made again:
// wherever the end that makes it is killed, a line of the first save that was in either place, or taken up, still is in the
// file, or named, whether the second is an editor's or a file made anew; one the second took out on purpose stays out, or that
// save is set aside whole and named, where the run held nothing any more. Another run ends in between or none goes, and
// nothing of a run's is left while the first one's hold stands. The note helper is the real one.
//
// Mutations, each red: hold the second to the launch; let go of the first as the second is taken up; take the two side by side;
// hold one saved since the link was made again to the first save's text.
func TestASecondSaveOverALinkTakesNothingOfTheFirstOut(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own = "model = \"own\"\nspare = \"s\"\n"
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for _, beside := range []bool{false, true} {
		for _, second := range []string{"an editor's", "made anew", "the first's line taken out"} {
			t.Run(map[bool]string{false: "alone, ", true: "another run beside it, "}[beside]+second, func(t *testing.T) {
				t.Parallel()
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: shells[0], root: root, live: root + "/one/config.toml", target: root + "/dotfiles/config.toml"}
				putAt(t, h.target, own)
				program := t.TempDir() + "/helper" // beside the homes, which are copied at each kill
				writeHostProgram(t, program, helper, 0o700)
				run := func(box string) homeSettings {
					linked := *h
					linked.live = root + "/" + box + "/config.toml"
					s := linked.settingsOf("box"+box, root+"/holds/"+box+"/config.toml")
					s.harness, s.helper = "codex", program
					return s
				}
				does := func(cmd string) string {
					t.Helper()
					code, said := h.runs(cmd)
					if code != 0 {
						t.Fatalf("it exited %d saying %q", code, said)
					}
					return said
				}
				starts := func(box string) {
					t.Helper()
					s, p := run(box), Paths{Home: root + "/box" + box, Box: "box" + box}
					linkTo(t, "../dotfiles/config.toml", s.live)
					does(holdHomeShell(s.live, s.held, s.box, s.settle()))
					putAt(t, p.LaunchedSettings(), readAt(s.held)+"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1."+box+"\"\n")
					does(launchedStands(s, p) + "ownhome")
				}
				if beside {
					starts("two")
				}
				starts("one")
				h.savedOver(h.live, "k1 = 1\n"+readAt(h.live))
				seen, met := map[string]bool{}, 0
				for _, step := range h.steps(run("one").putBack()) {
					h.do(os.RemoveAll(root))
					h.do(os.Rename(step.tree, root))
					if left := h.asLeft(); seen[left] {
						continue
					} else {
						seen[left] = true
					}
					met++
					h.argv = shells[met%len(shells)]
					text := "k3 = 3\n"
					if second != "made anew" {
						text += readAt(h.live)
					}
					if second == "the first's line taken out" {
						text = strings.Replace(text, "k1 = 1\n", "", 1)
					}
					had := strings.Contains(readAt(h.live), "k1 = 1")
					h.savedOver(h.live, text)
					first := readAt(h.live) + readAt(h.target) + readAt(h.target+heldShared) // where the first save is by then, its record too
					overs, _ := filepath.Glob(h.target + heldShared + heldRan + "/over.*/text")
					for _, at := range overs {
						first += readAt(at)
					}
					stood := strings.Contains(first, "k1 = 1")
					_, over := os.Lstat(run("one").held + heldPlace) // gone, that run holds nothing any more, and a save is the person's as it stands
					h.do(os.RemoveAll(h.target + heldShared + ".lock"))
					h.do(os.RemoveAll(h.live + heldShared + ".lock"))
					said := ""
					if beside {
						said = does(run("two").putBack())
					}
					said += does("che=1 chl=1; " + run("one").putBack())
					all := readAt(h.target) + readAt(h.live)
					if over == nil && strings.Contains(all, "crewlet_rt1") {
						t.Errorf("killed as it started %d, %s, then saved again as %q in %s: a run's server was left, the file reading %q; said %q", step.n, step.program, text, h.argv[0], readAt(h.target), said)
					}
					whole := false
					for _, of := range []string{h.live, h.target} { // and what was set aside and named
						aside, _ := filepath.Glob(of + heldAside + "*")
						for _, at := range aside {
							if strings.Contains(said, at) {
								all += readAt(at)
								whole = whole || readAt(at) == text
							}
						}
					}
					if second == "the first's line taken out" && had && !whole && strings.Contains(readAt(h.live), "k1 = 1") { // set aside whole and named, it is theirs to take over
						t.Errorf("killed as it started %d, %s, in %s: what was taken out of %q is back, the file reading %q; said %q", step.n, step.program, h.argv[0], text, readAt(h.target), said)
					}
					for _, want := range []string{"model = \"own\"", "spare = \"s\"", "k1 = 1", "k3 = 3"} {
						if !strings.Contains(all, want) && (want != "k1 = 1" || stood && second != "the first's line taken out") {
							t.Errorf("killed as it started %d, %s, then saved again as %q in %s: %s is gone, the file reading %q; said %q", step.n, step.program, text, h.argv[0], want, readAt(h.target), said)
						}
					}
				}
				if met < 5 {
					t.Errorf("the kills left %d states, too few to tell", met)
				}
			})
		}
	}
}

// A PUT-BACK KILLED AS IT DROPS THE LAUNCHES' RECORDS leaves no half of one to go by: what is saved then stays.
//
// Mutation, red: remove them where they stand.
func TestAPutBackKilledWithinTheLaunchesRemovalLeavesNoHalfOfOne(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h, launch, back := launchedHome(t, argv, "a file")
		h.launches(launch)
		putAt(t, h.target, readAt(h.target)+"mine\n")
		const cuts = `rm() { for rmd in "$@"; do if [ -f "$rmd/1/launched" ]; then command rm -f "$rmd/1/launched"; exit 9; fi; done; command rm "$@"; }; `
		if code, said := h.runs(cuts + back); code == 0 || readAt(h.target) != h.own+"mine\n" {
			t.Fatalf("the premise: the put-back exited %d having removed no records, the file reading %q; it said %q", code, readAt(h.target), said)
		}
		h.do(os.RemoveAll(h.holds + heldShared + ".lock"))
		putAt(t, h.target, readAt(h.target)+"more\n")
		if code, said := h.runs(back); code != 0 || readAt(h.target) != h.own+"mine\nmore\n" || len(h.writes()) != 0 {
			t.Errorf("the next exited %d, the file reading %q, the records %q still there, saying %q", code, readAt(h.target), h.writes(), said)
		}
	})
}

// A HOLD KEEPS THE LAST [heldLaunches] LAUNCHES, and one that writes its settings again counts once.
//
// Mutations, each red: keep them all; let the newest go; record the same launch each time.
func TestAHoldKeepsItsLastLaunches(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h, launch, back := launchedHome(t, argv, "a file")
		record := Paths{Home: h.root + "/box", Box: "box"}.LaunchedSettings()
		for n := 1; n <= heldLaunches+2; n++ {
			putAt(t, record, fmt.Sprintf("%srun %d\n", h.own, n))
			for range 2 {
				if code, said := h.runs(launch); code != 0 {
					t.Fatalf("launch %d exited %d saying %q", n, code, said)
				}
				putAt(t, h.target, h.own) // so that the same launch writes again
			}
		}
		var want []string
		for n := 3; n <= heldLaunches+2; n++ {
			want = append(want, fmt.Sprintf("%srun %d\n", h.own, n))
		}
		var got []string
		for _, at := range h.writes() {
			got = append(got, readAt(at+"/launched"))
		}
		slices.Sort(got)
		if slices.Sort(want); !slices.Equal(got, want) {
			t.Errorf("%d launches are kept, %q, want the last %d", len(got), got, heldLaunches)
		}
		if code, said := h.runs(back); code != 0 || len(h.writes()) != 0 {
			t.Errorf("the put-back exited %d, leaving %q, saying %q", code, h.writes(), said)
		}
	})
}

// A CLEAR THAT FAILS SAYS WHICH FILE AND WHAT TO DO, on its last line, whatever failed: a disk that is full
// from any of its programs on, or something of the file's or the hold's that can't be read or written, the box's own
// directory among them.
//
// Mutation, red: leave it at what the step that failed said.
func TestAClearThatFailsSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		layout string
		does   func(h *placedHome)
	}{
		"a file":              {"a file", func(*placedHome) {}},
		"a link":              {"a link", func(*placedHome) {}},
		"moved over its link": {"a link", func(h *placedHome) { h.do(os.Rename(h.target, h.live)) }},
		"saved over its link": {"a link", func(h *placedHome) { h.savedOver(h.live, "mine\n"+readAt(h.target)) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, launch, back := launchedHome(t, argv, c.layout)
				h.launches(launch)
				c.does(h)
				k, anew, failed := h.target+heldShared, h.startsAnew(), 0
				told := func(when string, code int, said string) {
					t.Helper()
					if code == 0 {
						return
					}
					failed++
					lines := strings.Split(strings.TrimSpace(said), "\n")
					if last := lines[len(lines)-1]; !strings.HasPrefix(last, "crewlet: "+h.live+" was not put back whole, and is looked at again at the next launch. The lines before this say why. Where none does, make room") ||
						!strings.HasSuffix(last, "be read and written") {
						t.Errorf("%s: the clear exited %d saying %q", when, code, said)
					}
				}
				clear := "che=1 chl=1; " + back
				for n, steps := 1, 1; n <= steps; n++ {
					anew()
					var code int
					var said string
					code, said, steps = h.onceFull(clear, n)
					told(fmt.Sprintf("full from program %d of %d on", n, steps), code, said)
				}
				if failed == 0 {
					t.Error("no clear failed on a full disk")
				}
				for at, mode := range map[string]os.FileMode{h.live: 0, k: 0, k + heldRan: 0, k + heldWrites: 0, h.held: 0, filepath.Dir(h.target): 0, filepath.Dir(h.held): 0o500} {
					anew()
					info, err := os.Stat(at)
					h.do(err)
					h.do(os.Chmod(at, mode))
					code, said := h.runs(clear)
					if _, err = os.Lstat(at); err == nil {
						h.do(os.Chmod(at, info.Mode().Perm()))
					}
					told("closed: "+strings.TrimPrefix(at, h.root), code, said)
				}
				if name != "a file" {
					return
				}
				anew()
				lock := k + ".lock"
				putAt(t, lock, "another-take")
				bin, _ := countingSleep(t, lock, true)
				code, _, said := saidUnder(t, argv, bin, soonLock(t, clear))
				if told("its lock taken", code, said); code == 0 || !strings.Contains(said, lock+" stayed taken") {
					t.Errorf("with its lock taken the clear exited %d saying %q", code, said)
				}
			})
		})
	}
}

// WHAT A HOLD OR A PUT-BACK THAT FAILED SAID IS PASSED ON WHOLE: the line of a program it ran comes first,
// and what to do last.
//
// Mutation, red: pass on its first line.
func TestAFailedPutBackPassesOnAllItSaid(t *testing.T) {
	t.Parallel()
	err := heldFailure(sandbox.ExecResult{ExitCode: 1, Stderr: "cp: no room\n\ncrewlet: a file stays\ncrewlet: make room\n"})
	if want := "exit 1: cp: no room; a file stays; make room"; err.Error() != want {
		t.Errorf("a failed put-back is told as %q, want %q", err, want)
	}
}

// EVERY NAME A PUT-BACK STAGES A TEXT UNDER IS THE HOLD'S OWN, wherever a file is saved over the link, and
// wherever the look that finds one there is killed: the others beside it are as they were, bytes and mode, and
// the next clear leaves nothing of the hold's.
//
// Mutations, each red: stage what is left of the home's path under its name and ".new"; leave the stage of the
// hold's own copy behind; stage a text open to others.
func TestAPutBackStagesUnderNamesOfItsHold(t *testing.T) {
	t.Parallel()
	const theirs, mode, late = "theirs\n", os.FileMode(0o640), "own\nlate\n"
	begins := func(t *testing.T, argv []string) (h *placedHome, back string, beside func(when string)) {
		t.Helper()
		h, launch, back := launchedHome(t, argv, "a link")
		h.launches(launch)
		others := []string{h.live + ".new", h.target + ".new", h.live + ".out", h.target + ".out"}
		for _, at := range others {
			putAt(t, at, theirs)
			h.do(os.Chmod(at, mode))
		}
		return h, back, func(when string) {
			t.Helper()
			for _, at := range others {
				if info, err := os.Stat(at); err != nil || info.Mode().Perm() != mode || readAt(at) != theirs {
					t.Errorf("%s: %s reads %q (%v), want %q and mode %v", when, at, readAt(at), err, theirs, mode)
				}
			}
		}
	}
	t.Run("saved at each program", func(t *testing.T) {
		t.Parallel()
		h, back, beside := begins(t, []string{"dash"})
		anew, started := h.startsAnew(), h.programs(back)
		save := strings.ReplaceAll("printf 'own\\nlate\\nrun\\n' > AT.mine; mv -f AT.mine AT", "AT", shellword.Quote(h.live))
		for n := 1; n <= len(started); n++ {
			anew()
			whileAt(t, h.argv, n, back, save, false)
			h.runs(back)
			beside(fmt.Sprintf("saved as program %d of %d started, %s", n, len(started), started[n-1]))
		}
	})
	t.Run("the hold's own copy, staged by a run killed at it", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			h, back, beside := begins(t, argv)
			putAt(t, h.target+heldShared+".new", late+runsLine)
			code, said := h.runs(back)
			if left, _ := filepath.Glob(h.target + ".crewlet-*"); code != 0 || len(left) != 0 {
				t.Errorf("the end exited %d saying %q and left %q", code, said, left)
			}
			beside("after the end")
		})
	})
	t.Run("killed at each program", func(t *testing.T) {
		t.Parallel()
		underEveryShell(t, func(t *testing.T, argv []string) {
			h, back, beside := begins(t, argv)
			// Killed once the hold beside the file was gone, the place still recorded, and then saved over the link.
			var past []string
			for _, step := range h.steps(back) {
				at := func(path string) bool {
					_, err := os.Lstat(step.tree + strings.TrimPrefix(path, h.root))
					return err == nil
				}
				if at(h.held+heldLed) && at(h.held+heldPlace) && !at(h.target+heldShared+".d") {
					past = append(past, step.tree)
				}
			}
			if len(past) < 2 {
				t.Fatalf("%d kills leave the place recorded and no hold beside the file, want some", len(past))
			}
			clear, staged := "che=1 chl=1; "+back, 0
			for _, from := range []string{past[0], past[len(past)-1]} {
				h.do(os.RemoveAll(h.root))
				h.do(os.Rename(from, h.root))
				h.do(os.RemoveAll(h.target + heldShared + ".lock"))
				h.do(os.Remove(h.live)) // by no name of the four
				putAt(t, h.live, late+runsLine)
				h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // others may read it, and never what is staged before it has its mode
				for _, step := range h.steps(clear) {
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					left, _ := filepath.Glob(h.live + heldShared + ".lockn.*")
					for _, at := range left {
						if info, err := os.Stat(at); strings.Contains(step.program, "chmod") && readAt(at) == late {
							staged++
							if err != nil || info.Mode().Perm() != 0o600 {
								t.Errorf("staged with the mode %v (%v), want it closed to others", info.Mode(), err)
							}
						}
					}
					for _, at := range []string{h.live, h.target} {
						h.do(os.RemoveAll(at + heldShared + ".lock"))
					}
					code, said := h.runs(clear)
					when := fmt.Sprintf("killed as program %d started, %s", step.n, step.program)
					info, err := os.Lstat(h.live)
					if got := readAt(h.live); code != 0 || got != late || err != nil || info.Mode() != 0o644 {
						t.Errorf("%s: the next clear exited %d saying %q, the file reading %q (%v), want %q and its mode", when, code, said, got, err, late)
					}
					beside(when)
					for _, at := range []string{h.live + ".crewlet-*", h.target + ".crewlet-*", h.held + "*"} {
						if left, _ := filepath.Glob(at); len(left) != 0 {
							t.Errorf("%s: left after the next clear: %q", when, left)
						}
					}
				}
			}
			if staged == 0 {
				t.Error("no kill met what was staged for the path")
			}
		})
	})
}
