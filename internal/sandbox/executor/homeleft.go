package executor

import (
	"context"
	"fmt"
	"slices"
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

// recordShapes is how each of paths, records the work directory keeps, stands
// in box ([shapesOf]).
func recordShapes(ctx context.Context, box sandbox.Sandbox, paths ...string) ([]recordShape, error) {
	return shapesOf(ctx, box, "", paths...)
}

// shapesOf is how each of records stands in box, then the home file live
// where one is given, in one exec at the box's own user. A record that is a
// link, or under one in the work directory, reads as lost; live is judged as
// the home keeps it, through a link, lost only where it leads to no regular
// file. The box names only the paths where something stands, by their place;
// one it cannot look at (a directory above it closed) fails the exec rather
// than read as none.
func shapesOf(ctx context.Context, box sandbox.Sandbox, live string, records ...string) ([]recordShape, error) {
	var b strings.Builder
	// Each path's place is written in, so the script reads no number.
	b.WriteString(`crx() { d=${2%/*}; while [ -n "$d" ] && [ ! -e "$d" ]; do n=${d%/*}; [ "$n" != "$d" ] || n=; ` +
		`d=$n; done; [ -z "$d" ] || [ ! -d "$d" ] || [ -x "$d" ] || { echo "crewlet: $2 cannot be looked at: ` +
		`$d is closed" >&2; exit 1; }; }; crs() { if [ -L "$2" ] || [ -L "${2%/*}" ]; then echo "$1 lost"; ` +
		`elif [ -f "$2" ]; then echo "$1 file"; elif [ -e "$2" ]; then echo "$1 lost"; else crx "$@"; fi; }; ` +
		`crl() { if [ -f "$2" ]; then echo "$1 file"; elif [ -e "$2" ]; then echo "$1 lost"; ` +
		`elif [ ! -L "$2" ]; then crx "$@"; fi; }`)
	paths := records
	for i, p := range records {
		fmt.Fprintf(&b, "; crs %d %s", i, shellword.Quote(p))
	}
	if live != "" {
		paths = append(slices.Clip(records), live)
		fmt.Fprintf(&b, "; crl %d %s", len(records), shellword.Quote(live))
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
		case h.What == sandbox.HomeLeftHeld:
			words = fmt.Sprintf("the clear before this launch found a killed %s run's record of what it added "+
				"to %s's home settings lost, so it left them as they stand and set the home's own, as they "+
				"were before that run, aside: compare %s (numbered where an earlier clear's stood there) with "+
				"them in the box", title, title, path)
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
	res, err := sourced(ctx, box, PathsFor(box), "chl=1; "+restore)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: putting back the box home's own files a killed %s run held: %w", harness, err)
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
