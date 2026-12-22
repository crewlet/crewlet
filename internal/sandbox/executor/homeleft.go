package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// homeLeaver is a harness whose clear can leave a [sandbox.HomeLeft]: it
// names itself as a person reads it, and where in the box's home each kind it
// leaves is, for the note a launch's transcript carries ([homeLeftNotes]).
type homeLeaver interface {
	homeLeft(p Paths, k sandbox.HomeLeftKind) (title, path string, ok bool)
}

// homeLeftNotes is one transcript note line for each of left, ended by a
// newline: the harness, the record lost and what may remain, and the file to
// check. A pair this build cannot place (a later build's kind, or a runner it
// does not register) is said in general words.
func homeLeftNotes(p Paths, left []sandbox.HomeLeft) string {
	var b strings.Builder
	for _, h := range left {
		var title, path string
		ok := false
		for _, r := range registeredInOrder() {
			if l, is := r.(homeLeaver); is && r.Name() == h.Harness {
				title, path, ok = l.homeLeft(p, h.What)
			}
		}
		var words string
		switch {
		case !ok:
			words = fmt.Sprintf("the clear before this launch found what a killed %s run kept in the box lost "+
				"(%s), so what it put in the box's home may remain there", h.Harness, h.What)
		case h.What == sandbox.HomeLeftSkills:
			words = fmt.Sprintf("the clear before this launch found a killed %s run's list of the skills it "+
				"copied into the box's home lost, so its copies may remain: check %s in the box", title, path)
		default:
			words = fmt.Sprintf("the clear before this launch found the copy a killed %s run held of the box "+
				"home's own %s lost, so the run's may remain in its place: check %s in the box", title,
				h.What, path)
		}
		b.WriteString(activityline.Words(activityline.TagNote, words) + "\n")
	}
	return b.String()
}

// homeRestored runs a [homeKeeper]'s put-back for the clear, or for a start
// that failed ([Runner.putBackRun]), `chl` set, so a
// record a run left lost is said and removed ([homeLost]): what of harness's
// home it leaves, from the lines its put-back printed. One that fails for any
// other reason fails the clear, as the home file would keep the killed run's
// settings.
func homeRestored(ctx context.Context, box sandbox.Sandbox, harness, restore string) ([]sandbox.HomeLeft, error) {
	res, err := sourced(ctx, box, PathsFor(box), "chl=1; "+restore)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: putting back the box home's own files a %s run held: %w", harness, err)
	}
	logHoldSaid(ctx, "harness", harness, res.Stderr)
	var left []sandbox.HomeLeft
	for _, line := range strings.Split(res.Stdout, "\n") {
		if k, ok := strings.CutPrefix(strings.TrimSpace(line), homeLeftMark); ok &&
			sandbox.HomeLeftKind(k).Valid() {
			left = append(left, sandbox.HomeLeft{Harness: harness, What: sandbox.HomeLeftKind(k)})
		}
	}
	return left, nil
}
