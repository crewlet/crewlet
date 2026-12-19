package executor

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RECORDED PLACE ("also"): where a seat's harness last said it kept a placed
// scope's directory ([sandbox.HarnessMemory.Placed]) when that is not where a
// launch places it, as a box's managed settings it cannot read may move it. A
// launch restores the scope there too, so the run starts with its memory and
// its take has a base; ADR-0211, "A stated place", has the threat it answers.
// The place came from a run, so a launch acts on it only where every check
// passes: here on its name ([memoryStore.alsoRefuses]), in the box on what
// lies there ([alsoCommand]), and on each file restored ([alsoCarries]).

// alsoRefused is a stated place a launch would not restore to, and why.
type alsoRefused struct {
	Place string                     `json:"place"`
	Why   executorkeep.LeftOutReason `json:"why"`
}

// alsoRefuses is why s, a place under row's root stated for sc, may not hold
// it, "" where it may: no path; in the workspace, whose checkouts every
// harness reads instructions from downward; what sc may not lie in; holding
// or lying in a directory any runner loads its configuration from, at any
// depth ([homeLoads.holds]); or holding or lying in a directory another scope,
// or sc itself, lies in at places.
func (row memoryStore) alsoRefuses(sc memoryScope, s string, places map[string]string,
	loads homeLoads) executorkeep.LeftOutReason {
	switch {
	case !executorkeep.ValidHarnessPath(s):
		return executorkeep.LeftBadPath
	case within(s, sandbox.WorkspaceSubdir):
		return executorkeep.LeftInCheckout
	}
	if why := sc.refuses(s); why != "" {
		return why
	}
	if loads.holds(s) {
		return executorkeep.LeftHoldsHarnessFiles
	}
	for _, o := range row.Scopes {
		if d, ok := o.inBox(places); ok && (within(s, d) || within(d, s)) {
			return executorkeep.LeftHoldsHarnessFiles
		}
	}
	return ""
}

// alsoCarries reports whether a stored file at rel, its executable bit exec,
// is restored at a stated place and taken from it: a markdown note no runner
// loads as instructions by its name, never executable, in no directory one
// loads from. Every other file is restored where the launch places it alone.
func alsoCarries(rel string, exec bool, loads homeLoads) bool {
	return strings.HasSuffix(rel, ".md") && !exec && !loads.loadedName(path.Base(rel)) &&
		!loads.holds(path.Dir(rel))
}

// alsoOwn is how a box has used a stated place: never; placed or restored it,
// by its own record ([memoryLaunch.Places], [memoryLaunch.Also]); or seen its
// harness name it, on its last run's init line, and never placed it.
type alsoOwn int

const (
	alsoNever alsoOwn = iota
	alsoPlacedHere
	alsoNamedHere
)

// The exits of [alsoCommand] past 0.
const (
	alsoExitNoHome    = 20
	alsoExitLinked    = 21
	alsoExitCheckout  = 22
	alsoExitOccupied  = 23
	alsoExitUnemptied = 24
)

// alsoCommand checks the stated place rel under home in the box, by what lies
// there, and empties it, and makes it where mkdir is set: on its physical path,
// refusing a link on any name of it below the home or an existing ancestor
// that is no directory (exit 21); a `.git` at it or any ancestor below the
// home, a checkout (22); a non-empty place the box never used, or one only
// its harness named holding anything but directories and `*.md` files with no
// executable bit (23). A place this box placed is emptied whole, as a launch
// empties its own. One command, so nothing the run does comes between; a
// racer in the box before the run is that box's own compromise.
func alsoCommand(home, rel string, own alsoOwn, mkdir bool) string {
	q := shellword.Quote
	clear := `rm -rf -- "$t" || exit ` + strconv.Itoa(alsoExitUnemptied)
	switch own {
	case alsoNever:
		clear = `exit ` + strconv.Itoa(alsoExitOccupied)
	case alsoNamedHere:
		clear = `! find "$t" ! -type d \( ! -type f -o ! -name '*.md' -o -perm -100 -o -perm -010 -o -perm -001 \) ` +
			`| grep -q . || exit ` + strconv.Itoa(alsoExitOccupied) + `; ` + clear
	}
	mk := ""
	if mkdir {
		mk = `mkdir -p -- "$t" || exit ` + strconv.Itoa(alsoExitUnemptied) + `; `
	}
	return `h=$(cd -P -- ` + q(home) + ` && pwd -P) || exit ` + strconv.Itoa(alsoExitNoHome) + `; t=$h/` + q(rel) + `; d=$t
while [ ! -e "$d" ] && [ ! -L "$d" ]; do d=${d%/*}; done
[ -d "$d" ] || exit ` + strconv.Itoa(alsoExitLinked) + `; p=$(cd -P -- "$d" && pwd -P) || exit ` + strconv.Itoa(alsoExitLinked) + `
[ "$p" = "$d" ] || exit ` + strconv.Itoa(alsoExitLinked) + `
a=$t; while [ "$a" != "$h" ]; do if [ -e "$a/.git" ] || [ -L "$a/.git" ]; then exit ` + strconv.Itoa(alsoExitCheckout) + `; fi; a=${a%/*}; done
if [ "$d" = "$t" ] && [ -n "$(ls -A -- "$t")" ]; then ` + clear + `; fi
` + mk + `exit 0`
}

// alsoCommandRefusal is why an [alsoCommand] exit refuses its place, and
// false for an exit that is no refusal.
func alsoCommandRefusal(code int) (executorkeep.LeftOutReason, bool) {
	switch code {
	case alsoExitLinked, alsoExitOccupied:
		return executorkeep.LeftPlaceHoldsOtherFiles, true
	case alsoExitCheckout:
		return executorkeep.LeftInCheckout, true
	}
	return "", false
}

// runAlso runs [alsoCommand] in box, answering why it refused the place, ""
// where it took it; an exit no refusal names is an error.
func runAlso(ctx context.Context, box sandbox.Sandbox, home, rel string, own alsoOwn,
	mkdir bool) (executorkeep.LeftOutReason, error) {
	res, err := box.Exec(ctx, alsoCommand(home, rel, own, mkdir), sandbox.ExecOptions{})
	if err != nil {
		return "", fmt.Errorf("executor: checking where the seat's harness kept its memory: %w", err)
	}
	if res.ExitCode == 0 {
		return "", nil
	}
	if why, ok := alsoCommandRefusal(res.ExitCode); ok {
		return why, nil
	}
	return "", fmt.Errorf("executor: checking where the seat's harness kept its memory: exit %d: %s",
		res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
}

// statedPlace is stated, a directory as a harness names it (absolute, or `~/`
// and one under the home it ran with, tilde), as a place under the box's
// home, and false for one outside it or the home itself.
func statedPlace(stated, tilde, home string) (string, bool) {
	if stated == "" {
		return "", false
	}
	if rest, ok := strings.CutPrefix(stated, "~/"); ok {
		stated = path.Join(cmp.Or(tilde, home), rest)
	}
	return homeRelative(home, path.Clean(stated))
}

// lastStated is where the box's last run's harness said it kept its stated
// memory ([memoryStore.Stated]), "" where it said nothing a take reads.
func (r *Runner) lastStated(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, error) {
	row, on := memoryOf(r.harness.Name())
	if !on || row.Stated == nil {
		return "", nil
	}
	stated, checked, err := row.Stated(ctx, box, paths)
	if !checked {
		stated = ""
	}
	return stated, err
}

// placeAlso decides where this launch also restores row's stated scope
// ([memoryPlacing.also]), stated being where the last run's harness said it
// kept it ([Runner.lastStated]): where the seat's set records a place for it
// that is not where the launch places it, checked and made in the box, or refused
// ([memoryPlacing.alsoRefused]); and empties a place the box's last launch
// restored to that this one does not, as it empties a moved directory.
func (r *Runner) placeAlso(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	recorded map[string]string, stated string, prior priorMemory, p *memoryPlacing) error {
	loads := allHomeLoads(paths)
	named, _ := statedPlace(stated, p.home, paths.Home)
	p.also, p.alsoRefused = map[string]string{}, map[string]alsoRefused{}
	for _, sc := range row.Scopes {
		c, placed := p.places[sc.Dir]
		s := recorded[sc.stored()]
		if sc.Dir != row.StatedScope || sc.Key != nil || !placed || s == "" || s == c {
			continue
		}
		why := row.alsoRefuses(sc, s, p.places, loads)
		if why == "" {
			own := alsoNever
			switch {
			case prior.places[sc.Dir] == s || prior.also[sc.Dir] == s:
				own = alsoPlacedHere
			case named == s:
				own = alsoNamedHere
			}
			var err error
			if why, err = runAlso(ctx, box, paths.Home, s, own, true); err != nil {
				return err
			}
		}
		if why != "" {
			p.alsoRefused[sc.Dir] = alsoRefused{Place: s, Why: why}
			continue
		}
		p.also[sc.Dir] = s
	}
	for dir, was := range prior.also {
		sc := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == dir })
		if sc < 0 || was == p.also[dir] || was == p.places[dir] ||
			row.alsoRefuses(row.Scopes[sc], was, p.places, loads) != "" {
			continue
		}
		if _, err := runAlso(ctx, box, paths.Home, was, alsoPlacedHere, false); err != nil {
			return err
		}
	}
	return nil
}

// recordedAlso is what of a launch record's stated places applies: each its
// scope may lie in beside the record's places ([memoryStore.alsoRefuses]), as
// a launch's own is held, the record being the box's to rewrite.
func (row memoryStore) recordedAlso(paths Paths, recorded, places map[string]string) map[string]string {
	loads := allHomeLoads(paths)
	out := map[string]string{}
	for _, sc := range row.Scopes {
		s, ok := recorded[sc.Dir]
		if !ok || sc.Dir != row.StatedScope || sc.Key != nil || s == places[sc.Dir] ||
			row.alsoRefuses(sc, s, places, loads) != "" {
			continue
		}
		out[sc.Dir] = s
	}
	return out
}
