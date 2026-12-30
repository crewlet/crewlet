package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A LINK THE BOX'S SETUP LEFT AT A MEMORY DIRECTORY is a person's, who keeps their
// harness's memory in a directory of their own: the link stays, and the scope is
// treated as one outside the home (memoryparent.go), neither emptied, restored nor
// taken, or moved where its harness has a variable for it. WHEREVER IT LEADS, the box's
// home included, and what leads there is never read.
//
// ONLY THE SETUP'S. A run may make a link there too, to keep its memory elsewhere in the
// box, and that one goes at the next launch as everything a run left does. So the job
// a box was made for notes the PLACES where the setup made one, never where it led, and
// each later job carries the note on ([memoryLaunch.SetupLinks]). A run may point the
// link elsewhere, which changes nothing, or put a directory in its place, which is then
// an ordinary one of the box's.

// scopeDirs is each directory of row's scopes, absolute, in a box whose placed scopes
// places names: for a keyed one its key's, and the one its keys lie in. Not one around
// others, which a launch judges by itself ([memoryStore.scopeSides]): a person's
// `~/.claude` that is a link costs the folder, never the memory below it.
func (row memoryStore) scopeDirs(paths Paths, places map[string]string) []string {
	var out []string
	for _, s := range row.Scopes {
		out = append(out, s.dirs(row.Root(paths), places)...)
	}
	return out
}

// dirs is the directories under root, absolute, a launch empties s at or restores it to
// in a box whose placed scopes places names ([memoryStore.scopeDirs]).
func (s memoryScope) dirs(root string, places map[string]string) []string {
	var out []string
	if s.Around {
		return out
	}
	if s.Place == nil {
		out = append(out, path.Join(root, s.at()))
	}
	if dir, ok := s.inBox(places); ok && s.placed() {
		out = append(out, path.Join(root, dir))
	}
	return out
}

// behindLinks is which of row's scopes, stored, are at, below or around one of links,
// each a directory, absolute, that is a link now: around it, as emptying the scope would
// remove the link.
func (row memoryStore) behindLinks(paths Paths, places map[string]string, links map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, s := range row.Scopes {
		if slices.ContainsFunc(s.dirs(row.Root(paths), places), func(d string) bool { return meetsLink(d, links) }) {
			out[s.stored()] = true
		}
	}
	return out
}

// meetsLink reports whether dir is, lies below or holds one of links.
func meetsLink(dir string, links map[string]bool) bool {
	for l := range links {
		if within(dir, l) || within(l, dir) {
			return true
		}
	}
	return false
}

// linksAt is which of dirs, absolute, are links in box now.
func linksAt(ctx context.Context, box sandbox.Sandbox, dirs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(dirs) == 0 {
		return out, nil
	}
	res, err := box.Exec(ctx, "for f in "+shellQuoteAll(dirs)+`; do [ ! -L "$f" ] || printf '%s\0' "$f"; done`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: reading which memory directories are links: %w", err)
	}
	for dir := range strings.SplitSeq(strings.TrimSuffix(res.Stdout, "\x00"), "\x00") {
		if dir != "" {
			out[dir] = true
		}
	}
	return out, nil
}

// setupLinksNow is which of the places rec notes a link of the setup's at are links in box
// now, absolute, wherever each leads.
func (rec *memoryLaunch) setupLinksNow(ctx context.Context, box sandbox.Sandbox, paths Paths) (map[string]bool, error) {
	at := make([]string, len(rec.SetupLinks))
	for i, rel := range rec.SetupLinks {
		at[i] = path.Join(paths.Home, rel)
	}
	return linksAt(ctx, box, at)
}

// errLinksUnknown is a box whose last launch's record can't say which links its setup
// left at the memory directories, so a run's would pass for one of them and keep the
// seat's memory out for as long as the box lives.
var errLinksUnknown = fmt.Errorf("%w; the record of its last launch's memory is not the engine's, or does not say "+
	"which links the setup left at the memory directories", sandbox.ErrSetupUnknown)

// setupRecord is the record of the job box was made for, or that carried its listing on,
// as src names it ([sandbox.MemorySetup.From]), read before the clear removes it: empty
// where src names none. A RECORD NOT THE ONE THE ENGINE HOLDS is none either: what the
// box's code may have written is never the setup's, nor one it made unreadable (a pipe
// or an oversize file in its place, its mode taken away). A box that did not answer is
// no such record: its error is the launch's. Where a launch since ended between its clear
// and its own record, the box holds none and the one set aside is read ([setAsideRecord]).
func setupRecord(ctx context.Context, box sandbox.Sandbox, paths Paths, src sandbox.MemorySetup) (memoryLaunch, error) {
	if src.Made || src.From == "" {
		return memoryLaunch{}, nil
	}
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	if err == nil && len(raw) == 0 { // none there
		raw, err = box.ReadFile(ctx, paths.memoryLaunchLast())
	}
	if setupRecordRefused(err) {
		raw = nil // no record, which no digest the engine holds is of
	} else if err != nil {
		return memoryLaunch{}, fmt.Errorf("reading the box's memory record for its setup listing: %w", err)
	}
	var rec memoryLaunch
	if memoryLaunchDigest(raw) == src.From && json.Unmarshal(raw, &rec) == nil {
		return rec, nil
	}
	return memoryLaunch{}, nil
}

// noteSetupLinks is the places, under the box's home, where its setup left a link at a
// directory of row's: as rec, the box's last job's of harness, notes them, or, in a box
// whose setup just ran or whose job noted none it can vouch for, those that are links
// now, at the places of this launch and of the last one (prior). SO A LINK NO RECORD
// SPEAKS OF IS LEFT ALONE: whose it is is not known, and a person's file lost is worse
// than a scope left out. unsure is that a job has run and one is noted by where it stands
// alone, which no later turn's revert vouches for ([Runner.dropRunLinks]).
func noteSetupLinks(ctx context.Context, box sandbox.Sandbox, paths Paths, harness string, row memoryStore, rec memoryLaunch,
	places map[string]string, prior priorMemory, made bool) (noted []string, unsure bool, err error) {
	if rec.Harness == harness && rec.SetupLinks != nil {
		return rec.SetupLinks, rec.LinksUnsure, nil
	}
	links, err := linksAt(ctx, box, slices.Concat(row.scopeDirs(paths, places), prior.row.scopeDirs(paths, prior.places)))
	noted = []string{}
	for _, l := range slices.Sorted(maps.Keys(links)) {
		if rel, in := homeRelative(paths.Home, l); in {
			noted = append(noted, rel)
		}
	}
	return noted, !made && len(noted) > 0, err
}

// dropRunLinks removes each link at a directory of row's that rec, the last job's record
// in box, does not note as the setup's, and answers those that stay, absolute: a taken
// box's steps run again, and its launch notes what is a link after them, so a run's must
// be gone before. WHERE THAT CAN'T BE VOUCHED FOR THE BOX IS NOT TAKEN
// ([sandbox.ErrSetupUnknown]): a record not the engine's, one whose note is a guess, or a
// link that can't be removed or looked for. It costs a box, never the memory. One among a
// repository's files (repos) is the repository's, one in a directory not known to lie in the
// home not the box's to remove, and one BEHIND A LINK OF THE SETUP'S stands in a person's
// directory.
func (r *Runner) dropRunLinks(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	rec memoryLaunch, repos repoScopes) (map[string]bool, error) {
	if rec.Harness != r.harness.Name() || rec.SetupLinks == nil || rec.LinksUnsure {
		return nil, errLinksUnknown
	}
	links, err := rec.setupLinksNow(ctx, box, paths)
	if err != nil {
		return nil, err
	}
	kept := row.recorded(rec)
	places, _ := kept.recordedPlaces(rec.Places, rec.Left)
	q := shellword.Quote
	cmd := homeInsideShell(paths.Home) + dropLinkShell
	seen, among := map[string]bool{}, repos.both()
	for _, at := range []memoryStore{row, kept} {
		for _, s := range at.Scopes {
			for _, dir := range s.dirs(at.Root(paths), places) {
				if seen[dir] || among[s.stored()] || atOrBelow(dir, links) {
					continue
				}
				seen[dir] = true
				rm := "crdrop " + q(dir)
				if checkout := s.inCheckout(paths, dir); checkout != "" {
					rm = "{ " + checkout + "; } || " + rm
				}
				cmd += "\n" + rm
			}
		}
	}
	res, err := box.Exec(ctx, cmd+"\n:", sandbox.ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("executor: removing the links the last run left at the seat's memory directories: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("%w; a link the last run may have left at a memory directory can't be removed: %s",
			sandbox.ErrSetupUnknown, firstLine(res.Stderr, transcriptDetailLimit))
	}
	for dir := range strings.SplitSeq(res.Stdout, "\x00") {
		if dir != "" {
			log.InfoContext(ctx, "harness_memory_link_replaced", "harness", r.harness.Name(), "link", dir, "sandbox_id", box.ID(),
				"detail", "the last run left a link at a memory directory where the box's setup had none, so it is removed "+
					"before the setup runs again; what it led to is untouched")
		}
	}
	return links, nil
}

// dropLinkShell defines crdrop, which removes the link at $1 and prints $1, NUL-ended,
// where its parent lies in the home ([homeInsideShell]). It ends the shell where the link
// stays, or where a directory above it can't be entered, which would hide one.
const dropLinkShell = `crdrop() { crup=${1%/*}; crinhome "$crup" || return 0
if [ "$crid" != "$crup" ]; then crnx=${crup#"$crid"/}; crnx=$crid/${crnx%%/*}
[ ! -d "$crnx" ] || { echo "$crnx can't be entered" >&2; exit 1; }; return 0; fi
[ -L "$1" ] || return 0; rm -f -- "$1" || exit 1; printf '%s\0' "$1"; }`

// atOrBelow reports whether dir is one of links or lies below one.
func atOrBelow(dir string, links map[string]bool) bool {
	for l := range links {
		if within(dir, l) {
			return true
		}
	}
	return false
}
