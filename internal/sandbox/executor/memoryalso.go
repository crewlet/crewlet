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
// the box on what lies there ([alsoCommand]), and on each file
// ([memoryStore.alsoCarries]).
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
func (row memoryStore) alsoRefuses(paths Paths, sc memoryScope, s string, places map[string]string,
	loads homeLoads) executorkeep.LeftOutReason {
	switch {
	case !executorkeep.ValidHarnessPath(s):
		return executorkeep.LeftBadPath
	case within(row.inHome(paths, s), sandbox.WorkspaceSubdir):
		return executorkeep.LeftInCheckout
	}
	if why := sc.refuses(s); why != "" {
		return why
	}
	if loads.holds(row.inHome(paths, s)) {
		return executorkeep.LeftHoldsHarnessFiles
	}
	for _, o := range row.Scopes {
		if d, ok := o.inBox(places); ok && (within(s, d) || within(d, s)) {
			return executorkeep.LeftHoldsHarnessFiles
		}
	}
	return ""
}

// alsoCarries reports whether p, a stored file of sc, its executable bit exec,
// is restored at place, a stated one under row's root, and taken from it: a
// markdown note no runner loads as instructions by its name (nor Copilot's
// `*.instructions.md`), never executable, in no directory one loads from and no
// `.git`; and at a keyed scope's, a directory of its harness's own beside the
// box's, a file the row declares carried and never loaded
// ([memoryStore.Unloaded]). Every other file is restored where the launch
// places it alone.
func (row memoryStore) alsoCarries(paths Paths, sc memoryScope, place, p string, exec bool, loads homeLoads) bool {
	rel := row.inHome(paths, path.Join(place, strings.TrimPrefix(p, sc.stored())))
	declared := sc.Key != nil && row.unloaded(paths, p)
	return (declared || strings.HasSuffix(rel, ".md")) && !exec && !loads.loadedName(path.Base(rel)) &&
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
	alsoCheck  alsoAct = iota // a take's, which changes nothing
	alsoEmpty                 // a launch's at a place it no longer restores to
	alsoMake                  // a launch's at the place it restores to
	alsoRemake                // the same where the box's last launch made it: a link there now is the run's, and goes
)

// alsoCommand checks the stated place rel under home in the box on its
// physical path, then does act: one reached through a link on any name below
// the home, or below a file, exits 21; one with a `.git` at it or any
// directory above it in the home, a checkout, 22; one it cannot empty or
// make, 23 (made after the clear, it is the launch's own). Emptied whole, as a
// launch empties its own place: every place is this box's own harness's. One
// command, so nothing the run does comes between; a racer in the box is that
// box's own compromise. A link [alsoRemake] replaces is judged by the directory
// it stands in, never by where it leads, and printed as [clearLinkNamed]'s.
func alsoCommand(home, rel string, act alsoAct) string {
	q, n := shellword.Quote, strconv.Itoa
	stands, rm, mk := "", "", ""
	if act == alsoRemake {
		stands = `; [ ! -L "$t" ] || d=${t%/*}`
	}
	if act != alsoCheck {
		rm = `if [ "$d" = "$t" ]; then rm -rf -- "$t" || exit ` + n(alsoExitUnusable) + "; fi\n"
	}
	if act == alsoRemake {
		rm = `if [ -L "$t" ]; then to=$(readlink -- "$t" 2>/dev/null); rm -f -- "$t" || exit ` + n(alsoExitUnusable) +
			`; printf 'L%s\n%s\0' "$t" "$to"; fi` + "\n" + rm
	}
	if act >= alsoMake {
		mk = `mkdir -p -- "$t" || exit ` + n(alsoExitUnusable) + "\n"
	}
	return `h=$(cd -P -- ` + q(home) + ` && pwd -P) || exit ` + n(alsoExitLinked) + `; t=$h/` + q(rel) + `; d=$t` + stands + `
while [ ! -e "$d" ] && [ ! -L "$d" ]; do d=${d%/*}; done
[ -d "$d" ] || exit ` + n(alsoExitLinked) + `; p=$(cd -P -- "$d" && pwd -P) || exit ` + n(alsoExitLinked) + `
[ "$p" = "$d" ] || exit ` + n(alsoExitLinked) + `
a=$d; while [ "$a" != "$h" ]; do if [ -e "$a/.git" ] || [ -L "$a/.git" ]; then exit ` + n(alsoExitCheckout) + `; fi; a=${a%/*}; done
` + rm + mk + `exit 0`
}

// runAlso runs [alsoCommand] in box, answering why it refused the place, ""
// where it took it. Every exit but 0 is a refusal, never the launch's failure:
// the place is the run's to break, the launch's own place stands.
func runAlso(ctx context.Context, box sandbox.Sandbox, home, rel string, act alsoAct,
	harness string) (executorkeep.LeftOutReason, error) {
	res, err := box.Exec(ctx, alsoCommand(home, rel, act), sandbox.ExecOptions{})
	switch {
	case err != nil:
		return "", fmt.Errorf("executor: checking where the seat's harness kept its memory: %w", err)
	case res.ExitCode == 0:
		logLinkReplaced(ctx, box, harness, strings.TrimSuffix(res.Stdout, "\x00"))
		return "", nil
	case res.ExitCode == alsoExitCheckout:
		return executorkeep.LeftInCheckout, nil
	}
	return executorkeep.LeftPlaceUnusable, nil
}

// statedPlace is stated, a directory as a harness names it (absolute, or `~/`
// and one under the home it ran with, tilde), as a place under root, the
// row's, which is the box's home or lies in it, and false for one outside it
// or root itself.
func statedPlace(stated, tilde, home, root string) (string, bool) {
	if stated == "" {
		return "", false
	}
	if rest, ok := strings.CutPrefix(stated, "~/"); ok {
		stated = path.Join(cmp.Or(tilde, home), rest)
	}
	return homeRelative(root, path.Clean(stated))
}

// inHome is s, a path under row's root, as one under the box's home, which
// is where a stated place's checks judge it ([alsoCommand], [homeLoads]).
func (row memoryStore) inHome(paths Paths, s string) string {
	if root, ok := homeRelative(paths.Home, row.Root(paths)); ok {
		return path.Join(root, s)
	}
	return s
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
// what was kept; "" where none ever said or the last line named none.
func (r *Runner) lastStated(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, error) {
	row, on := memoryOf(r.harness.Name())
	if !on || row.Stated == nil {
		return "", nil
	}
	stated, read, err := row.Stated(ctx, box, paths, row, nil)
	if err != nil {
		return "", err
	}
	return keepStated(ctx, box, paths, r.harness.Name(), stated, read)
}

// statedRead is what a run left of where its harness kept its memory.
type statedRead string

const (
	statedUnread statedRead = "unread" // a record that does not read whole
	statedSilent statedRead = "silent" // none: the run wrote nothing
	statedSaid   statedRead = "said"   // a whole record, naming a place or none (memory off)
)

// keepStated keeps stated, a directory a run's init line named, as the box's
// last for harness, and answers it; where the line named none (memory off) it
// forgets the place, and where there was no line it answers what the box kept.
// The file is the run's to break: one the box refuses to read is none kept
// ([setupRecordRefused]; a box it cannot reach fails), and one that will not
// clear or write keeps nothing, never failing a launch or a take
// ([clearLaunchFiles]).
func keepStated(ctx context.Context, box sandbox.Sandbox, paths Paths, harness, stated string,
	read statedRead) (string, error) {
	at := paths.memoryStated(harness)
	if read == statedSaid {
		res, err := box.Exec(ctx, clearLaunchFiles(paths.WorkDir(), at), sandbox.ExecOptions{})
		switch {
		case err != nil:
			return "", fmt.Errorf("executor: keeping where the seat's harness kept its memory: %w", err)
		case res.ExitCode == 0 && stated != "":
			_ = box.WriteFile(ctx, at, []byte(stated)) // unwritten, the next launch reads none
		}
		return stated, nil
	}
	raw, err := box.ReadFile(ctx, at)
	switch {
	case err != nil && setupRecordRefused(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("executor: reading where the seat's harness last kept its memory: %w", err)
	}
	return string(raw), nil
}

// placeAlso decides where this launch also restores row's stated scope
// ([memoryPlacing.also]), stated being where this box's harness last said it
// kept it ([Runner.lastStated]): where that is under the row's root and not
// where the launch places it, checked by name and in the box, emptied and
// made, or refused ([memoryPlacing.alsoRefused]). A keyed scope is restored
// there INSTEAD, its key predicted or none: its harness keeps one directory
// per start directory, so two restored copies would leave the take unable to
// tell which the run wrote, and the box's own word outranks a rule read off
// its packages, unless a measured one placed it ([memoryStore.Ruled]). It
// empties a place the box's last launch restored to that this one does not, as
// it empties a moved directory.
func (r *Runner) placeAlso(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	stated string, prior priorMemory, p *memoryPlacing) error {
	loads := allHomeLoads(paths)
	p.also, p.alsoRefused = map[string]string{}, map[string]alsoRefused{}
	at := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == row.StatedScope })
	s, named := statedPlace(stated, p.home, paths.Home, row.Root(paths))
	if at >= 0 && named && !p.ruled {
		sc := row.Scopes[at]
		if c, placed := p.places[sc.Dir]; s != c && (placed || sc.Key != nil) {
			why := row.alsoRefuses(paths, sc, s, p.places, loads)
			if why == "" {
				var err error
				act := alsoMake
				if prior.also[sc.Dir] == s {
					act = alsoRemake
				}
				if why, err = runAlso(ctx, box, paths.Home, row.inHome(paths, s), act, r.harness.Name()); err != nil {
					return err
				}
			}
			switch {
			case why != "":
				p.alsoRefused[sc.Dir] = alsoRefused{Place: s, Why: why}
			case sc.Key != nil:
				p.places[sc.Dir] = s
				delete(p.left, sc.Dir)
			default:
				p.also[sc.Dir] = s
			}
		}
	}
	for dir, was := range prior.also {
		if was == p.also[dir] || was == p.places[dir] {
			continue
		}
		if _, err := runAlso(ctx, box, paths.Home, row.inHome(paths, was), alsoEmpty, r.harness.Name()); err != nil {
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
			row.alsoRefuses(paths, sc, s, places, loads) != "" {
			continue
		}
		out[sc.Dir] = s
	}
	return out
}

// firstAtStated is which files, each stored, a first take at a stated place
// ([statedAt]) carries by time: those whose status last changed no earlier
// than the launch record's second, so a note written in that second is not
// missed. A run cannot set a file's ctime, so a file the box held before the
// launch (an image's, one whose mtime is from the future) is never taken, and
// one the run moved in, copied with its times or unpacked is. A place on a
// mount whose times come from another clock may differ (ADR-0211). It answers
// too each such scope, stored, the box cannot time, having no `stat`.
func (row memoryStore) firstAtStated(ctx context.Context, box sandbox.Sandbox, paths Paths,
	at map[string]statedAt) (map[string]bool, []string, error) {
	fresh := map[string]bool{}
	var untimed []string
	for _, sc := range row.Scopes {
		st, ok := at[sc.Dir]
		if !ok || !st.first {
			continue
		}
		changed, timed, err := runChanged(ctx, box, firstTakeCommand(paths.memoryLaunchRecord(),
			path.Join(row.Root(paths), st.place)))
		if err != nil {
			return nil, nil, err
		}
		if !timed {
			untimed = append(untimed, sc.stored())
			continue
		}
		for _, f := range changed {
			if rel, ok := strings.CutPrefix(f, "./"); ok {
				fresh[sc.stored()+"/"+rel] = true
			}
		}
	}
	return fresh, untimed, nil
}

// runChanged is the paths cmd, a [statusCommand], names in box, and false
// where the box cannot time them all.
func runChanged(ctx context.Context, box sandbox.Sandbox, cmd string) ([]string, bool, error) {
	res, err := box.Exec(ctx, cmd, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d", res.ExitCode)
	}
	if err != nil {
		return nil, false, fmt.Errorf("executor: reading when the run wrote the seat's memory: %w", err)
	}
	named, untimed := strings.CutSuffix(res.Stdout, firstTakeUntimed) // no path ends without its NUL
	return slices.DeleteFunc(strings.Split(named, "\x00"), func(p string) bool { return p == "" }), !untimed, nil
}

// wroteWherePlaced reports whether the run wrote in sc's directory where the
// launch placed it, in places: anything there, a directory included (whose
// status a removal changes), changed status after the launch record's second,
// or what it holds is not what the launch restored. THE RECORD'S OWN SECOND
// IS JUDGED BY CONTENT, never by time: the launch restores first and records
// after ([Runner.restoreMemory]), mostly within one second, so there a time
// alone would read the launch's restore as the run's write. A box that cannot
// time anything is judged by content alone, and a directory it cannot list
// whole counts as written: nothing shows the run left it alone.
func (row memoryStore) wroteWherePlaced(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch,
	sc memoryScope, places map[string]string) (bool, error) {
	changed, _, err := runChanged(ctx, box, changedAfterCommand(paths.memoryLaunchRecord(),
		path.Join(row.Root(paths), places[sc.Dir])))
	if err != nil || len(changed) > 0 {
		return len(changed) > 0, err
	}
	others := map[string]bool{}
	for _, s := range row.Scopes {
		others[s.stored()] = s.Dir != sc.Dir
	}
	read, err := listMemory(ctx, box, paths, row, places, others)
	if err != nil {
		return false, err
	}
	read.joinIndexes(row, rec)
	held := read.listed()
	for p, base := range rec.Base {
		if !within(p, sc.stored()) {
			continue
		}
		content, whole := read.files[p]
		if !whole || base.Digest != executorkeep.FileDigest(paths.kept(content)) || base.Executable != read.executable[p] {
			return true, nil
		}
		delete(held, p)
	}
	return len(held)+len(read.never)+len(read.unlisted) > 0, nil
}

// firstTakeUntimed ends the answer of a [statusCommand] that did not time every
// file, and is all of it in a box with no `stat`.
const firstTakeUntimed = "untimed\n"

// firstTakeCommand names every file below dir whose status changed no earlier
// than record's second ([statusCommand]).
func firstTakeCommand(record, dir string) string { return statusCommand(record, dir, "! -type d ", 1) }

// changedAfterCommand names dir and every path below it, directories too,
// whose status changed after record's second ([statusCommand]).
func changedAfterCommand(record, dir string) string { return statusCommand(record, dir, "", 0) }

// statusCommand names, each as find names it from dir (`./` and its path, or
// `.`) and NUL-ended, every path of find's which whose status changed after
// record's second, or in it where same is 1 (none where record is gone):
// `stat -c %Z`, which coreutils and busybox share, over every file found
// ([shellword.OverFound]). A box with no stat, or one that will not time the
// record, answers [firstTakeUntimed], and one that did not time every file ends
// its answer with it. A directory find cannot enter is no such one: what lies
// there is not read either.
func statusCommand(record, dir, which string, same int) string {
	q := shellword.Quote
	return `command -v stat >/dev/null 2>&1 || { printf '%s' ` + q(firstTakeUntimed) + `; exit 0; }
[ -e ` + q(record) + ` ] || [ -L ` + q(record) + ` ] || exit 0
r=$(stat -c %Z -- ` + q(record) + ` 2>/dev/null) || r=
case $r in '' | *[!0-9]*) printf '%s' ` + q(firstTakeUntimed) + `; exit 0 ;; esac
cd -- ` + q(dir) + ` 2>/dev/null || exit 0
` + shellword.OverFound(`{ find . `+which+`-print0 || :; }`, `sh -c `+q(firstTakeEach)+` _ "$r" `+strconv.Itoa(same)) +
		` || printf '%s' ` + q(firstTakeUntimed) + `
exit 0`
}

// firstTakeEach prints, NUL-ended, each path after its first two arguments
// whose status changed after the second $1, or in it where $2 is 1. Both times
// are stat's digits, with no leading zero (a padded one would order by its
// length). It compares them as digits, nine at a time behind a 1 (so never past
// 2³¹, nor read as octal): the clock passes 2³¹ on 2038-01-19, where a shell of
// 32-bit integers (mksh) wraps. No chunk is past ten digits, but the check that says
// so stays: it is what bounds x and y for the 32-bit gate
// (TestEveryBoxScriptHoldsItsNumbersInAShellOf32BitIntegers), and a file it
// fails is taken as not the run's, never compared on.
const firstTakeEach = `r=$1 same=$2; shift 2; for f; do c=$(stat -c %Z -- "$f" 2>/dev/null) || continue
case $c in '' | *[!0-9]*) continue ;; esac
a=$c b=$r ge=; [ ${#a} -gt ${#b} ] && ge=1; [ ${#a} -lt ${#b} ] && ge=0
while [ -z "$ge" ]; do case ${#a} in [1-9]) x=1$a y=1$b ;; *) x=1${a%"${a#?????????}"} y=1${b%"${b#?????????}"} ;; esac
if [ ${#x} -gt 10 ] || [ ${#y} -gt 10 ]; then ge=0; elif [ "$x" -ne "$y" ]; then if [ "$x" -gt "$y" ]; then ge=1; else ge=0; fi
else a=${a#"${x#1}"} b=${b#"${y#1}"}; [ -n "$a" ] || ge=$same; fi; done
[ "$ge" = 0 ] || printf '%s\0' "$f"; done`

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
