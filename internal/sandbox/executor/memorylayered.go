package executor

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A FILE THE BOX'S SETUP AND THE SEAT EACH HOLD A PART OF ([memoryStore.Layered]) is its harness's
// configuration: an image brings its own, and a run adds to it where it stands. So it is kept AN
// ENTRY AT A TIME. A launch lays the seat's over the setup's, in the place of one of the same key,
// and a take parts them again: what the launch laid, what the run added and what it changed of the
// setup's are the seat's, and the rest is the setup's, there again at the next launch whatever the
// run took out of it.
//
// NO ENTRY OF THE SEAT'S OVERRULES A LAUNCH: every later run would start by it. A take leaves such
// a one out, and a launch gives its run none it finds stored, since what a launch gives is its own
// to change: by another entry of the chain, by the seat's configuration, by a later build.

// layeredFile is what a harness's row says of such a file.
type layeredFile struct {
	// Refuses is why no run is given e, an entry of the seat's, and what it would do in one; ""
	// for an entry a run may have.
	Refuses func(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string)

	// Faults is the key of every entry of content, the seat's part by itself, that the harness in
	// box says it can't read, asked under switches ([unrequestedSwitches]). Nil for a file it reads
	// but for the entries it can't, which cost themselves alone.
	Faults func(ctx context.Context, box sandbox.Sandbox, paths Paths, switches, content string) ([]string, error)
}

// layeredIn is what an entry is judged by: the file it is of, what the launch gives its run, whether the
// setup's part of any such file holds an entry of a key, and the text of every file of the run's, each
// file by its stored path.
type layeredIn struct {
	at    string
	own   launchOwn
	under func(key string) bool
	files map[string]string
}

// launchOwn is what a launch gives its run, BY NAME ALONE, the box holding the record of it: each
// variable it sets or takes away, and whether its value turns a switch on, and each MCP server of
// Crewlet's own.
type launchOwn struct {
	Env     map[string]bool `json:"env,omitempty"`
	Servers []string        `json:"servers,omitempty"`
}

// launchOwn is what a launch by req gives its run.
func (r *Runner) launchOwn(ctx context.Context, req sandbox.RunRequest, paths Paths, placing memoryPlacing) launchOwn {
	own := launchOwn{Env: map[string]bool{}, Servers: crewletServers(req.MCPServers)}
	if !slices.Contains(own.Servers, config.ToolServerName) {
		own.Servers = append(own.Servers, config.ToolServerName) // another launch of the seat's has it
	}
	for _, env := range []map[string]string{req.Env, req.Held} {
		for name, value := range env {
			own.Env[name] = claudesettings.On(value)
		}
	}
	for _, name := range r.harness.Output(paths).Unset {
		own.Env[name] = false
	}
	for _, pin := range r.movedPins(placing, paths, r.harness.Pins(ctx, req, paths)) {
		own.Env[pin.Name] = claudesettings.On(pin.Value)
	}
	return own
}

// layered is what the launch rec records judges an entry of the layered file at p by, files being
// the run's.
func (rec memoryLaunch) layered(p string, files map[string]string) layeredIn {
	return layeredIn{at: p, own: rec.Own, files: files, under: func(key string) bool {
		for _, under := range rec.Under {
			if baseHolds(under, key) {
				return true
			}
		}
		return false
	}}
}

// baseHolds reports whether b, a file's base, held an entry of key.
func baseHolds(b executorkeep.FileBase, key string) bool {
	return slices.ContainsFunc(b.Entries, func(e executorkeep.EntryDigest) bool { return e.Key == key })
}

// parted records in rec the setup's part of each layered file of row that is among delivered, what
// the launch found there, for the take to part it from the seat's by. ONE THAT CAN'T BE PARTED IS
// THE SETUP'S WHOLE, as any other file it left: nothing of the seat's is laid there.
func (r *Runner) parted(ctx context.Context, paths Paths, row memoryStore, delivered memoryRead, rec *memoryLaunch) {
	for p := range row.Layered {
		under, read := delivered.files[p]
		base := executorkeep.BaseOf(executorkeep.BuiltinFormats()[row.formatOf(p)], paths.kept(under))
		if read && !base.Unsplit {
			if rec.Under == nil {
				rec.Under = map[string]executorkeep.FileBase{}
			}
			rec.Under[p] = base
		} else if read || slices.Contains(slices.Concat(delivered.unread, delivered.tooLarge), p) {
			log.WarnContext(ctx, "harness_settings_unread", "harness", r.harness.Name(), "file", p, "detail", "the box's setup left it "+
				"as no JSON object, a link or a file too large, so nothing of the seat's is laid there and nothing a run writes there is kept")
		}
	}
}

// lay is f, a layered file of the seat's, holding only what this launch gives its run of it, and
// the file that is laid, over the setup's part: "" for none of it. An entry the run is not given
// stays stored, and rec has it for the take to name. The run's files are those the launch found
// there, delivered, and those it restores, restored.
func (r *Runner) lay(ctx context.Context, paths Paths, row memoryStore, rec *memoryLaunch, f sandbox.HarnessMemoryFile,
	delivered map[string]string, restored []sandbox.HarnessMemoryFile) (seats sandbox.HarnessMemoryFile, whole string) {

	format := executorkeep.BuiltinFormats()[row.formatOf(f.Path)]
	stored, err := format.Split(f.Content)
	if err != nil {
		log.WarnContext(ctx, "harness_settings_unread", "harness", r.harness.Name(), "file", f.Path, "detail", err.Error())
		return f, ""
	}
	laid, _ := format.Split(paths.kept(delivered[f.Path])) // none where none stands; one that does was read ([Runner.parted])
	at := map[string]int{}
	for i, e := range laid {
		at[e.Key] = i
	}
	files := map[string]string{}
	maps.Copy(files, delivered)
	for _, other := range restored {
		files[other.Path] = other.Content
	}
	in := rec.layered(f.Path, files)
	var own []executorkeep.Entry
	for _, e := range stored {
		if why, does := row.Layered[f.Path].Refuses(e, in); why != "" {
			left := row.leftEntry(paths, f.Path, e.Key, why)
			if !slices.Contains(rec.Withheld, left) {
				rec.Withheld = append(rec.Withheld, left)
			}
			log.WarnContext(ctx, "harness_setting_withheld", "harness", r.harness.Name(), "file", f.Path, "setting", left.Entry,
				"why", does, "detail", "the seat keeps the setting, and this run is started without it")
			continue
		}
		own = append(own, e)
		if i, stands := at[e.Key]; stands {
			laid[i] = e
		} else {
			laid = append(laid, e)
		}
	}
	if len(own) == 0 {
		return f, ""
	}
	if part := format.Join(own); part != f.Content {
		f.Stored, f.Content = cmp.Or(f.Stored, executorkeep.FileDigest(f.Content)), part
	}
	return f, format.Join(laid)
}

// leftEntry is the entry of key in the layered file at p, as it is named left out for why.
func (row memoryStore) leftEntry(paths Paths, p, key string, why executorkeep.LeftOutReason) executorkeep.LeftOut {
	left := executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p)}.Left(why, 0)
	left.Entry = executorkeep.EntryName(executorkeep.BuiltinFormats()[row.formatOf(p)], key)
	return left
}

// part is the run's change to the seat's part of the layered file at p, of files, the run's as the
// take reads them; nil where that part stands as the launch laid it. What is not kept is handed to
// left, and ITS STORED COPY STANDS: the change speaks neither of it nor of what the run took out of
// the same list, where nothing says which entry it wrote another in the place of.
func (r *Runner) part(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore, rec memoryLaunch,
	files map[string]string, p string, scrub scrubber, left func(executorkeep.LeftOut)) *executorkeep.FileChange {

	file, format := row.Layered[p], executorkeep.BuiltinFormats()[row.formatOf(p)]
	change := executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p), Format: format.Name()}
	entries, err := format.Split(paths.kept(files[p]))
	if err != nil {
		left(change.Left(executorkeep.LeftInvalid, 0))
		return nil
	}
	base, laid := rec.Base[p]
	under, in := rec.Under[p], rec.layered(p, files)
	stands := map[string]bool{} // the names of the entries the change does not speak of
	refuse := func(e executorkeep.Entry, why executorkeep.LeftOutReason, does string) {
		out := row.leftEntry(paths, p, e.Key, why)
		stands[out.Entry] = true
		if why == executorkeep.LeftHoldsSecret {
			// THE SECRET MAY BE ITS NAME: what it stands in is said for it then.
			without, splitErr := format.Split(scrub.written(p, e.Text))
			if splitErr != nil || len(without) != 1 || executorkeep.EntryName(format, without[0].Key) != out.Entry {
				out.Entry = out.Entry[:max(strings.Index(out.Entry, "."), 0)]
			}
		}
		left(out)
		log.InfoContext(ctx, "harness_setting_left_out", "harness", r.harness.Name(), "file", p, "setting", out.Entry, "why", does)
	}
	writes := func(e executorkeep.Entry) bool { return !base.Says(format, e) }
	here := map[string]bool{}
	var kept []executorkeep.Entry
	for _, e := range entries {
		if here[e.Key] = true; !baseHolds(base, e.Key) && under.Says(format, e) {
			continue // the setup's
		}
		// A SECRET FIRST: what else is said of an entry may quote it.
		if scrub.written(p, e.Text) != e.Text {
			refuse(e, executorkeep.LeftHoldsSecret, "it holds a secret")
			continue
		}
		if writes(e) {
			if why, does := file.Refuses(e, in); why != "" {
				refuse(e, why, does)
				continue
			}
		}
		kept = append(kept, e)
	}
	for _, e := range under.Entries {
		if !here[e.Key] {
			left(row.leftEntry(paths, p, e.Key, executorkeep.LeftDelivered)) // the next launch has it again
		}
	}
	if slices.ContainsFunc(kept, writes) {
		faults, askErr := r.faults(ctx, box, paths, file, format.Join(kept))
		if askErr != nil {
			log.WarnContext(ctx, "harness_settings_unchecked", "harness", r.harness.Name(), "file", p, "detail", askErr.Error())
		}
		kept = slices.DeleteFunc(kept, func(e executorkeep.Entry) bool {
			switch {
			case !slices.Contains(faults, e.Key):
				return false
			case writes(e):
				refuse(e, executorkeep.LeftInvalid, "its harness can't read it")
			default: // the launch laid it, and this release can't read it any more: it goes
				left(row.leftEntry(paths, p, e.Key, executorkeep.LeftInvalid))
			}
			return true
		})
	}
	base.Entries = slices.DeleteFunc(slices.Clone(base.Entries), func(was executorkeep.EntryDigest) bool {
		return stands[executorkeep.EntryName(format, was.Key)] &&
			!slices.ContainsFunc(kept, func(e executorkeep.Entry) bool { return e.Key == was.Key })
	})
	if len(kept) == len(base.Entries) && !slices.ContainsFunc(kept, writes) {
		return nil
	}
	content := format.Join(kept)
	if len(content) > executorkeep.HarnessFileMaxBytes {
		left(change.Left(executorkeep.LeftTooLarge, 0))
		return nil
	}
	change.Digest, change.Size, change.Captured = executorkeep.FileDigest(content), int64(len(content)), &content
	if laid {
		change.Base = rec.onStored(p, base)
	}
	return &change
}

// faults is the key of every entry of content the box's harness can't read ([layeredFile.Faults]).
func (r *Runner) faults(ctx context.Context, box sandbox.Sandbox, paths Paths, file layeredFile,
	content string) ([]string, error) {

	if file.Faults == nil {
		return nil, nil
	}
	switches, err := unrequestedSwitches(ctx, r.harness, paths)
	if err != nil {
		return nil, err
	}
	return file.Faults(ctx, box, paths, switches, content)
}
