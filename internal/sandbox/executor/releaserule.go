package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// releaseRule is WHICH RELEASES OF A HARNESS CONTINUE A SESSION, one rule for
// every runner: a box at least as new as the release that wrote the session, which
// is at least the floor its runner is written for. A release reads what it and
// those before it wrote, never what a later one adds. The box's own copy is held to
// it as a carried one is, since a box downgraded since holds a newer release's.
//
// A RELEASE THAT CANNOT BE READ CONTINUES NOTHING, a pre-release among them
// ([releaseOf]): it can be shown to be neither, and a fresh session that says so
// costs less than one continued wrong.
//
// Asked by the engine before the launch ([releaseRule.continues]) and by the run's
// script as it starts ([releaseRule.gate]), in one reading and the same words.
type releaseRule struct {
	// harness is the harness's name in a person's words.
	harness string

	// floor is the oldest release whose sessions the runner continues.
	floor string

	// exact says floor alone continues, a newer release's box and session neither:
	// the engine's side alone, for a script that refuses every other release itself.
	exact bool
}

// ruleReleaseDigits is the most digits of one of a release's numbers the rule
// compares, what every box's shell holds in its integers (mksh's are 32 bits).
const ruleReleaseDigits = 9

// ruleReads reports whether release is one the rule can place.
func ruleReads(release string) bool {
	if release != releaseOf(release) || !releaseReads(release) {
		return false
	}
	for field := range strings.SplitSeq(release, ".") {
		if len(field) > ruleReleaseDigits {
			return false
		}
	}
	return true
}

// continues reports whether a box of release box continues a session release writer
// wrote, and if not, why ([carrier.Continues]).
func (r releaseRule) continues(box, writer string) (bool, string) {
	// THE WRITER FIRST, as the script is told of it before it reads its box.
	if ok, why := r.writer(writer); !ok {
		return false, why
	}
	if ok, why := r.inPlace(box); !ok {
		return false, why
	}
	if !releaseAtLeast(box, writer) {
		return false, r.boxOlder(box, writer)
	}
	return true, ""
}

// inPlace is the rule judged of the box alone.
func (r releaseRule) inPlace(box string) (bool, string) {
	switch {
	case !ruleReads(box):
		return false, r.boxUnread()
	case !releaseAtLeast(box, r.floor):
		return false, r.boxBelow(box)
	case r.exact && box != r.floor:
		return false, fmt.Sprintf("this build continues %s sessions only on %s, and this box runs %s", r.harness, r.floor, box)
	}
	return true, ""
}

// writer is the rule judged of the writer alone ([carrier.ContinuesWriter]).
func (r releaseRule) writer(writer string) (bool, string) {
	switch {
	case !ruleReads(writer):
		return false, writerNamedNoRelease(r.harness)
	case !releaseAtLeast(writer, r.floor):
		return false, fmt.Sprintf("the session was written by %s %s, older than %s, the oldest whose sessions "+
			"are continued", r.harness, writer, r.floor)
	case r.exact && writer != r.floor:
		return false, fmt.Sprintf("this build continues %s sessions only on %s, and the session was written by %s",
			r.harness, r.floor, writer)
	}
	return true, ""
}

func (r releaseRule) boxUnread() string {
	return fmt.Sprintf("this box's %s named no release this build reads, so it continues no session, its own "+
		"copy nor one carried from another box", r.harness)
}

func (r releaseRule) boxBelow(box string) string {
	return fmt.Sprintf("this box runs %s %s, older than %s, the oldest that continues a session", r.harness, box, r.floor)
}

func (r releaseRule) boxOlder(box, writer string) string { return carriedOlder(r.harness, box, writer) }

// gate is [releaseRule.continues] in the run's script, once h says whether the box's
// copy is the one the run would continue: it sets w to why the run continues neither
// that copy nor the archive carried to it, and leaves w as it stands where it may.
// The box's release is read again, off v as `--version` printed it, into rv: the
// engine's check may be a box's update old.
func (r releaseRule) gate(session Session, paths Paths) string {
	return bareReleaseShell("rv") + `if [ -n "$h" ]; then` + "\n" + r.judge(session.Writer) +
		"elif [ -s " + shellword.Quote(paths.SessionCarried()) + " ]; then\n" + r.judge(session.CarriedWriter) +
		"else w=" + shellword.Quote(neitherHeldNorCarried) + "; fi\n"
}

// neitherHeldNorCarried is why a run continues a session its box does not hold.
const neitherHeldNorCarried = "it is not in this box, and no archive of it was carried here"

// judge sets w where the box of release rv continues no session writer wrote.
func (r releaseRule) judge(writer string) string {
	q := shellword.Quote
	if ok, why := r.writer(writer); !ok {
		return "w=" + q(why) + "\n"
	}
	// THE BOX'S RELEASE STANDS IN ITS SENTENCE as the shell's own variable.
	const mark = "\x00"
	said := func(why string) string {
		before, after, _ := strings.Cut(why, mark)
		return q(before) + `"$rv"` + q(after)
	}
	return `rvx=${rv%%.*} rvz=${rv#*.}; rvy=${rvz%%.*} rvz=${rvz#*.}` + "\n" +
		fmt.Sprintf(`if [ -z "$rv" ] || [ ${#rvx} -gt %[1]d ] || [ ${#rvy} -gt %[1]d ] || [ ${#rvz} -gt %[1]d ]; then w=%[2]s`+"\n",
			ruleReleaseDigits, q(r.boxUnread())) +
		fmt.Sprintf("elif %s; then w=%s\n", releaseBelow(r.floor), said(r.boxBelow(mark))) +
		fmt.Sprintf("elif %s; then w=%s; fi\n", releaseBelow(writer), said(r.boxOlder(mark, writer)))
}

// releaseBelow is the shell condition that the release rvx.rvy.rvz is older than
// floor, each number compared as one.
func releaseBelow(floor string) string {
	n, _ := releaseNumbers(floor)
	return fmt.Sprintf(`{ [ "$rvx" -lt %[1]d ] || { [ "$rvx" -eq %[1]d ] && { [ "$rvy" -lt %[2]d ] || `+
		`{ [ "$rvy" -eq %[2]d ] && [ "$rvz" -lt %[3]d ]; }; }; }; }`, n[0], n[1], n[2])
}
