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
// places names: for a keyed one its key's, and the one its keys lie in.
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

// setupRecord is the record of the job box was made for, or that carried its listing on,
// as src names it ([sandbox.MemorySetup.From]), read before the clear removes it: empty
// where src names none. A RECORD NOT THE ONE THE ENGINE HOLDS is none either: what the
// box's code may have written is never the setup's, nor one it made unreadable (a pipe
// or an oversize file in its place, its mode taken away). A box that did not answer is
// no such record: its error is the launch's.
func setupRecord(ctx context.Context, box sandbox.Sandbox, paths Paths, src sandbox.MemorySetup) (memoryLaunch, error) {
	if src.Made || src.From == "" {
		return memoryLaunch{}, nil
	}
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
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
// than a scope left out.
func noteSetupLinks(ctx context.Context, box sandbox.Sandbox, paths Paths, harness string, row memoryStore, rec memoryLaunch,
	places map[string]string, prior priorMemory) ([]string, error) {
	if rec.Harness == harness && rec.SetupLinks != nil {
		return rec.SetupLinks, nil
	}
	links, err := linksAt(ctx, box, slices.Concat(row.scopeDirs(paths, places), prior.row.scopeDirs(paths, prior.places)))
	noted := []string{}
	for _, l := range slices.Sorted(maps.Keys(links)) {
		if rel, in := homeRelative(paths.Home, l); in {
			noted = append(noted, rel)
		}
	}
	return noted, err
}

// dropRunLinks removes each link at a directory of row's that rec, the last job's record
// in box, does not note as the setup's, and answers those that stay, absolute: a taken
// box's steps run again, and its launch notes what is a link after them, so a run's must
// be gone before. One in a checkout is the repository's, and one in a directory not
// known to lie in the home is not the box's to remove. A record that notes none it can
// vouch for removes nothing.
func (r *Runner) dropRunLinks(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	rec memoryLaunch) (map[string]bool, error) {
	if rec.Harness != r.harness.Name() || rec.SetupLinks == nil {
		return nil, nil
	}
	links, err := rec.setupLinksNow(ctx, box, paths)
	if err != nil {
		return nil, err
	}
	kept := row.recorded(rec)
	places, _ := kept.recordedPlaces(rec.Places, rec.Left)
	q := shellword.Quote
	cmd := homeInsideShell(paths.Home)
	seen := map[string]bool{}
	for _, at := range []memoryStore{row, kept} {
		for _, s := range at.Scopes {
			for _, dir := range s.dirs(at.Root(paths), places) {
				if seen[dir] || links[dir] {
					continue
				}
				seen[dir] = true
				rm := "if [ -L " + q(dir) + " ] && crinhome " + q(path.Dir(dir)) + "; then rm -f -- " + q(dir) + "; fi"
				if checkout := s.inCheckout(paths, dir); checkout != "" {
					rm = "{ " + checkout + "; } || " + rm
				}
				cmd += "\n" + rm
			}
		}
	}
	if err = execOK(ctx, box, cmd+"\n:", "removing the links the last run left at the seat's memory directories"); err != nil {
		return nil, err
	}
	return links, nil
}
