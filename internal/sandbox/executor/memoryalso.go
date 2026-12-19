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

// A STATED PLACE ("also"): where the box's own harness last said it kept its
// stated scope ([memoryStore.Stated]) when that is not where a launch places
// it, as a release past the one read or a setting the box cannot read may
// move it. A launch restores the scope there too, so the run starts with its
// memory and its take has a base. The place is this box's alone, learned from
// its own runs and never carried to another box ([Runner.lastStated]); a run
// could fill it as it can fill any file in the home, so a launch uses it only
// where every check passes: here on its name ([memoryStore.alsoRefuses]), in
// the box on what lies there ([alsoCommand]), and on each file ([alsoCarries]).
// ADR-0211, "A stated place".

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
// loads as instructions by its name (nor Copilot's `*.instructions.md`), never
// executable, in no directory one loads from and no `.git`. Every other file is restored where the launch places it alone.
func alsoCarries(rel string, exec bool, loads homeLoads) bool {
	return strings.HasSuffix(rel, ".md") && !exec && !loads.loadedName(path.Base(rel)) &&
		!strings.HasSuffix(strings.ToLower(rel), ".instructions.md") &&
		!slices.Contains(strings.Split(rel, "/"), ".git") && !loads.holds(path.Dir(rel))
}

// The exits of [alsoCommand] past 0.
const (
	alsoExitLinked   = 21
	alsoExitCheckout = 22
	alsoExitUnusable = 23
)

// alsoAct is what [alsoCommand] does at a stated place past checking it.
type alsoAct int

const (
	alsoCheck alsoAct = iota // a take's, which changes nothing
	alsoEmpty                // a launch's at a place it no longer restores to
	alsoMake                 // a launch's at the place it restores to
)

// alsoCommand checks the stated place rel under home in the box on its
// physical path, then does act: one reached through a link on any name below
// the home, or below a file, exits 21; one with a `.git` at it or any
// directory above it in the home, a checkout, 22; one it cannot empty or
// make, 23 (made after the clear, it is the launch's own). Emptied whole, as a
// launch empties its own place: every place is this box's own harness's. One command, so nothing the run does
// comes between; a racer in the box is that box's own compromise.
func alsoCommand(home, rel string, act alsoAct) string {
	q, n := shellword.Quote, strconv.Itoa
	rm, mk := "", ""
	if act != alsoCheck {
		rm = `if [ "$d" = "$t" ]; then rm -rf -- "$t" || exit ` + n(alsoExitUnusable) + "; fi\n"
	}
	if act == alsoMake {
		mk = `mkdir -p -- "$t" || exit ` + n(alsoExitUnusable) + "\n"
	}
	return `h=$(cd -P -- ` + q(home) + ` && pwd -P) || exit ` + n(alsoExitLinked) + `; t=$h/` + q(rel) + `; d=$t
while [ ! -e "$d" ] && [ ! -L "$d" ]; do d=${d%/*}; done
[ -d "$d" ] || exit ` + n(alsoExitLinked) + `; p=$(cd -P -- "$d" && pwd -P) || exit ` + n(alsoExitLinked) + `
[ "$p" = "$d" ] || exit ` + n(alsoExitLinked) + `
a=$t; while [ "$a" != "$h" ]; do if [ -e "$a/.git" ] || [ -L "$a/.git" ]; then exit ` + n(alsoExitCheckout) + `; fi; a=${a%/*}; done
` + rm + mk + `exit 0`
}

// runAlso runs [alsoCommand] in box, answering why it refused the place, ""
// where it took it. Every exit but 0 is a refusal, never the launch's failure:
// the place is the run's to break, the launch's own place stands.
func runAlso(ctx context.Context, box sandbox.Sandbox, home, rel string, act alsoAct) (executorkeep.LeftOutReason, error) {
	res, err := box.Exec(ctx, alsoCommand(home, rel, act), sandbox.ExecOptions{})
	switch {
	case err != nil:
		return "", fmt.Errorf("executor: checking where the seat's harness kept its memory: %w", err)
	case res.ExitCode == 0:
		return "", nil
	case res.ExitCode == alsoExitCheckout:
		return executorkeep.LeftInCheckout, nil
	}
	return executorkeep.LeftPlaceUnusable, nil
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

// memoryStated is where a box keeps, per harness, the directory its harness
// last named for its stated scope ([Runner.lastStated]): in WorkDir under a
// name no artefact clear and no other harness's launch removes, so another
// harness's run, a run that died before saying it, or a launch that failed
// after its clear does not forget a place the next run would read stale.
func (p Paths) memoryStated(harness string) string {
	return p.WorkDir() + "/harness-memory-stated-" + harness
}

// lastStated is where this box's own harness last said it kept its stated
// memory: its last run's stream's init line ([memoryStore.Stated]), read
// before the launch clears the stream and kept ([Paths.memoryStated]), else
// what was kept; "" where none ever said. A line naming no directory (memory
// off) keeps what was kept.
func (r *Runner) lastStated(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, error) {
	row, on := memoryOf(r.harness.Name())
	if !on || row.Stated == nil {
		return "", nil
	}
	stated, checked, err := row.Stated(ctx, box, paths)
	if err != nil {
		return "", err
	}
	return keepStated(ctx, box, paths, r.harness.Name(), stated, checked)
}

// keepStated keeps stated, a directory a run's init line named, as the box's
// last for harness, and answers it; where the line named none (or there was no
// line), it answers what the box kept.
func keepStated(ctx context.Context, box sandbox.Sandbox, paths Paths, harness, stated string,
	checked bool) (string, error) {
	at := paths.memoryStated(harness)
	if checked && stated != "" {
		if err := box.WriteFile(ctx, at, []byte(stated)); err != nil {
			return "", fmt.Errorf("executor: keeping where the seat's harness kept its memory: %w", err)
		}
		return stated, nil
	}
	raw, err := box.ReadFile(ctx, at)
	if err != nil {
		return "", fmt.Errorf("executor: reading where the seat's harness kept its memory: %w", err)
	}
	return string(raw), nil
}

// placeAlso decides where this launch also restores row's stated scope
// ([memoryPlacing.also]), stated being where this box's harness last said it
// kept it ([Runner.lastStated]): where that is under the home and not where
// the launch places it, checked by name and in the box, emptied and made, or
// refused ([memoryPlacing.alsoRefused]). It empties a place the box's last
// launch restored to that this one does not, as it empties a moved directory.
func (r *Runner) placeAlso(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	stated string, prior priorMemory, p *memoryPlacing) error {
	loads := allHomeLoads(paths)
	p.also, p.alsoRefused = map[string]string{}, map[string]alsoRefused{}
	at := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == row.StatedScope })
	s, named := statedPlace(stated, p.home, paths.Home)
	if at >= 0 && row.Scopes[at].Key == nil && named {
		sc := row.Scopes[at]
		if c, placed := p.places[sc.Dir]; placed && s != c {
			why := row.alsoRefuses(sc, s, p.places, loads)
			if why == "" {
				var err error
				if why, err = runAlso(ctx, box, paths.Home, s, alsoMake); err != nil {
					return err
				}
			}
			if why != "" {
				p.alsoRefused[sc.Dir] = alsoRefused{Place: s, Why: why}
			} else {
				p.also[sc.Dir] = s
			}
		}
	}
	for dir, was := range prior.also {
		if was == p.also[dir] || was == p.places[dir] {
			continue
		}
		if _, err := runAlso(ctx, box, paths.Home, was, alsoEmpty); err != nil {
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

// firstAtStated is which of files, each stored, a first take at a stated place
// ([statedAt]) carries by time: those whose status last changed no earlier
// than the launch record's second, so a note written in that second is not
// missed. A run cannot set a file's ctime, so a file the box held before the
// launch (an image's, one whose mtime is from the future) is never taken, and
// one the run moved in, copied with its times or unpacked is. A place on a
// mount whose times come from another clock may differ (ADR-0211). A record
// the run removed leaves nothing taken by time.
func (row memoryStore) firstAtStated(ctx context.Context, box sandbox.Sandbox, paths Paths,
	places map[string]string, at map[string]statedAt, files []string) (map[string]bool, error) {
	var ask []string
	for _, p := range files {
		if scope, in := row.scopeOf(paths, p); in && at[scope.Dir].first {
			ask = append(ask, p)
		}
	}
	if len(ask) == 0 {
		return nil, nil
	}
	slices.Sort(ask)
	var boxPaths []string
	for _, p := range ask {
		b, _ := row.toBox(p, places)
		boxPaths = append(boxPaths, path.Join(row.Root(paths), b))
	}
	res, err := box.Exec(ctx, firstTakeCommand(paths.memoryLaunchRecord(), boxPaths), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d", res.ExitCode)
	}
	if err != nil {
		return nil, fmt.Errorf("executor: reading when the run wrote the seat's memory: %w", err)
	}
	said := strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")
	if len(said) != len(ask) {
		return nil, fmt.Errorf("executor: reading when the run wrote the seat's memory: %d answers for %d files",
			len(said), len(ask))
	}
	out := map[string]bool{}
	for i, p := range ask {
		out[p] = said[i] == "1"
	}
	return out, nil
}

// firstTakeCommand prints, for each of files in turn, 1 where its status
// changed no earlier than record's second, else 0 (a file gone included; every
// file where record is gone): `stat -c %Z`, which coreutils and busybox share.
func firstTakeCommand(record string, files []string) string {
	q := shellword.Quote
	args := ""
	for _, f := range files {
		args += " " + q(f)
	}
	return "set --" + args + "\nr=$(stat -c %Z -- " + q(record) + ") || r=9999999999999\n" +
		`for f; do c=$(stat -c %Z -- "$f" 2>/dev/null) && [ "$c" -ge "$r" ] && echo 1 || echo 0; done`
}

// heldOnly is what a first take at a stated place carries of content, a file
// the seat held at the launch (its base held): only the entries the seat did
// not hold. It answers a base that names each held entry as the run left it,
// so a merge reads those as untouched and the seat's version stands; whether
// the run changed any held entry; and whether it added any. A whole file has
// one entry, so a run's version of a whole note the seat held is never taken.
func heldOnly(f executorkeep.Format, held executorkeep.FileBase, content string,
	exec bool) (executorkeep.FileBase, bool, bool) {
	left := executorkeep.BaseOf(f, content)
	if left.Unsplit {
		return executorkeep.FileBase{}, true, false
	}
	was := map[string]string{}
	for _, e := range held.Entries {
		was[e.Key] = e.Digest
	}
	base := executorkeep.FileBase{Digest: left.Digest, Executable: exec, Entries: []executorkeep.EntryDigest{}}
	changed := false
	for _, e := range left.Entries {
		if d, ok := was[e.Key]; ok {
			base.Entries = append(base.Entries, e)
			changed = changed || d != e.Digest
		}
	}
	return base, changed, len(base.Entries) < len(left.Entries)
}
