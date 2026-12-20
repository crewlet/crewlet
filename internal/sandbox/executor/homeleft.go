package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// recordShape is how a record a run's launch or script keeps in the work
// directory stands when a clear reads it.
type recordShape int

const (
	// shapeAbsent is no entry at the path.
	shapeAbsent recordShape = iota

	// shapeFile is a regular file, read as written.
	shapeFile

	// shapeLost is anything else a run can leave in its place: a directory,
	// a link (to anything), a fifo. It is never read, so it neither fails the
	// clear nor leads a read elsewhere ([sandbox.HomeLeft]).
	shapeLost
)

// recordShapes is how each of paths stands in box, in one exec, at the box's
// own user: a link at the path, or a directory above it in the work directory
// that is one, reads as lost. The box names only the paths where something
// stands, by their place in paths, so a box that names none holds none.
func recordShapes(ctx context.Context, box sandbox.Sandbox, paths ...string) ([]recordShape, error) {
	var b strings.Builder
	// Each path's place is written in, so the script reads no number.
	b.WriteString(`crs() { if [ -L "$2" ] || [ -L "${2%/*}" ]; then echo "$1 lost"; elif [ -f "$2" ]; then ` +
		`echo "$1 file"; elif [ -e "$2" ]; then echo "$1 lost"; fi; }`)
	for i, p := range paths {
		fmt.Fprintf(&b, "; crs %d %s", i, shellword.Quote(p))
	}
	res, err := box.Exec(ctx, b.String(), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: looking at what a killed run left: %w", err)
	}
	shapes := make([]recordShape, len(paths))
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if line == "" {
			continue
		}
		at, shape, _ := strings.Cut(line, " ")
		i, err := strconv.Atoi(at)
		if err != nil || i < 0 || i >= len(paths) || shape != "file" && shape != "lost" {
			return nil, fmt.Errorf("executor: looking at what a killed run left: the box answered %q", line)
		}
		shapes[i] = shapeFile
		if shape == "lost" {
			shapes[i] = shapeLost
		}
	}
	return shapes, nil
}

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
		case h.What == sandbox.HomeLeftServers:
			words = fmt.Sprintf("the clear before this launch found a killed %s run's record of the MCP servers "+
				"it added lost, so servers a past run added to %s's home settings may remain: check %s in "+
				"the box", title, title, path)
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

// homeRestored runs a [homeKeeper]'s put-back for the clear, `chl` set, so a
// record a run left lost is said and removed ([homeLost]): what of harness's
// home it leaves, from the lines its put-back printed. One that fails for any
// other reason fails the clear, as the home file would keep the killed run's
// settings.
func homeRestored(ctx context.Context, box sandbox.Sandbox, harness, restore string) ([]sandbox.HomeLeft, error) {
	res, err := box.Exec(ctx, "chl=1; "+restore, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: putting back the box home's own files a killed %s run held: %w", harness, err)
	}
	var left []sandbox.HomeLeft
	for _, line := range strings.Split(res.Stdout, "\n") {
		if k, ok := strings.CutPrefix(strings.TrimSpace(line), homeLeftMark); ok &&
			sandbox.HomeLeftKind(k).Valid() {
			left = append(left, sandbox.HomeLeft{Harness: harness, What: sandbox.HomeLeftKind(k)})
		}
	}
	return left, nil
}
