package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// pointSettings is what the start of ask's run will do to those of box's settings that may move where its harness
// compacts ([layeredFile.MovesPoint]). THE BOX IS ASKED BEFORE THAT START, as the brief it hands the run goes by the
// answer, and has the seat's settings only as the job before left them there, if at all ([sandbox.PointAsk.Memory]).
// come is, of each file of the seat's, what the run is given and the box does not have. undone names a setting the
// job before changed and the run is not given: its start brings back the setup's, which no answer can go by.
func (r *Runner) pointSettings(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk) (come []sandbox.HarnessMemoryFile, undone string, err error) {

	row, _ := memoryOf(r.harness.Name())
	moving := slices.DeleteFunc(slices.Sorted(maps.Keys(row.Layered)), func(p string) bool {
		return row.Layered[p].MovesPoint == nil
	})
	if ask.Memory == nil || len(moving) == 0 {
		return nil, "", nil // a start that was handed no memory changes none of it
	}
	seats := map[string]string{}
	for _, f := range ask.Memory.Files {
		if slices.Contains(moving, f.Path) {
			seats[f.Path] = f.Content
		}
	}
	if len(seats) == 0 && ask.MemorySetup.Made {
		return nil, "", nil
	}
	paths, formats := PathsFor(box), executorkeep.BuiltinFormats()
	places := map[string]string{}
	for _, p := range moving {
		places[p] = path.Join(row.Root(paths), p)
	}
	there, err := standingAt(ctx, box, places) // in one question: OpenCode has ten such files, and a box few of them
	if err != nil {
		return nil, "", err
	}
	stands := map[string]string{}
	for _, p := range moving {
		if !there[p] {
			continue
		}
		raw, readErr := box.ReadFile(ctx, places[p])
		if readErr != nil {
			return nil, "", fmt.Errorf("executor: reading the settings a box has: %w", readErr)
		}
		stands[p] = paths.kept(string(raw))
	}
	rec, err := setupRecord(ctx, box, paths, ask.MemorySetup)
	if err != nil {
		return nil, "", fmt.Errorf("executor: %w", err)
	}
	if ask.MemorySetup.Made {
		if rec, err = asSetUp(ctx, box, paths, row, stands); err != nil {
			return nil, "", err
		}
	}
	rec.Own = r.launchOwn(ctx, sandbox.RunRequest{Model: ask.Model, Env: ask.Env}, paths, memoryPlacing{})
	changed := map[string]string{} // the name of a setting the start undoes, by file
	for _, p := range moving {
		if rec.delivers(p) {
			continue // the setup's whole ([Runner.parted])
		}
		file, format, in := row.Layered[p], formats[row.formatOf(p)], rec.layered(p, paths, nil)
		given, _ := format.Split(seats[p])
		given = slices.DeleteFunc(given, func(e executorkeep.Entry) bool {
			why, _ := file.Refuses(e, in)
			return why != "" || !file.MovesPoint(e.Key)
		})
		here, setups := executorkeep.BaseOf(format, stands[p]), rec.Under[p]
		for _, e := range slices.Concat(here.Entries, setups.Entries) {
			as := func(g executorkeep.Entry) bool { return g.Key == e.Key }
			if file.MovesPoint(e.Key) && !slices.ContainsFunc(given, as) &&
				(!slices.Contains(here.Entries, e) || !slices.Contains(setups.Entries, e)) {
				changed[p] = executorkeep.EntryName(format, e.Key)
			}
		}
		given = slices.DeleteFunc(given, func(e executorkeep.Entry) bool { return here.Says(format, e) })
		if len(given) > 0 {
			come = append(come, sandbox.HarnessMemoryFile{Path: p, Content: paths.laid(format.Join(given))})
		}
	}
	if len(come)+len(changed) == 0 {
		return nil, "", nil
	}
	alone, err := r.leftAlone(ctx, box, paths, row, ask.MemorySetup, rec)
	if err != nil {
		return nil, "", err
	}
	stays := func(p string) bool {
		scope, _ := row.scopeOf(paths, p)
		return alone[scope.stored()]
	}
	for _, p := range slices.Sorted(maps.Keys(changed)) {
		if !stays(p) {
			return nil, changed[p] + " in " + p, nil
		}
	}
	return slices.DeleteFunc(come, func(f sandbox.HarnessMemoryFile) bool { return stays(f.Path) }), "", nil
}

// settingsOver puts each of over in its place in under, an object's members in the object's, as a harness merges the
// settings files of a higher tier over a lower's.
func settingsOver(under, over map[string]json.RawMessage) {
	for name, raw := range over {
		if was, is := claudesettings.Members(under[name]), claudesettings.Members(raw); was != nil && is != nil {
			settingsOver(was, is)
			raw, _ = json.Marshal(was) // of values each of which was read as JSON
		}
		under[name] = raw
	}
}

// asSetUp is what a start will record of row's layered files, stands, in a box that has only its setup's: the parts of
// each, or the file itself where the seat's can't be laid over it ([Runner.parted]).
func asSetUp(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	stands map[string]string) (memoryLaunch, error) {

	rec := memoryLaunch{Under: map[string]executorkeep.FileBase{}, Delivered: map[string]string{}}
	at := func(p string) string { return path.Join(row.Root(paths), p) }
	var files []string
	for p, text := range stands {
		if text != "" {
			files = append(files, at(p))
		}
	}
	links, err := linksAt(ctx, box, files)
	if err != nil {
		return memoryLaunch{}, err
	}
	for p, text := range stands {
		if text == "" {
			continue
		}
		base := executorkeep.BaseOf(executorkeep.BuiltinFormats()[row.formatOf(p)], text)
		if base.Unsplit || links[at(p)] || len(text) > executorkeep.HarnessFileMaxBytes {
			rec.Delivered[p] = ""
		} else {
			rec.Under[p] = base
		}
	}
	return rec, nil
}

// leftAlone is each of row's scopes, stored, that a start neither empties nor lays any of the seat's in: one outside
// box's home, one that is a repository's ([repoScopes.In]), and one whose setup is not known ([setupState.passedOver]),
// by the record of the job before in its own box, rec, or by the revert of one taken for a next turn.
func (r *Runner) leftAlone(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	src sandbox.MemorySetup, rec memoryLaunch) (map[string]bool, error) {

	alone, err := row.scopesOutside(ctx, box, paths, nil)
	if err != nil {
		return nil, err
	}
	repos, err := r.checkoutScopes(ctx, box, paths, row)
	if err != nil {
		return nil, err
	}
	for _, s := range slices.Concat(repos.In, src.Reverted.Lost, src.Reverted.Unseen) {
		alone[s] = true
	}
	if src.Made {
		return alone, nil
	}
	setup := rec.setupState(row)
	setup.Lost = nil // that job's alone, as [memorySetup] has it
	return bothOf(alone, setup.passedOver(row)), nil
}
