package executor

import (
	"cmp"
	"context"
	"errors"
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

	// Faults is the key of every entry of ask's that the harness in box says it can't read. Beside an
	// error it is what is enough to leave out for the rest to be read, some of which may be no fault.
	// Nil for a file the harness reads but for the entries it can't, which cost themselves alone.
	Faults func(ctx context.Context, box sandbox.Sandbox, ask layeredAsk) ([]string, error)

	// AtLaunch says that an entry its harness can't read ends the run, so a launch asks too: a release
	// may stop reading what an earlier one read.
	AtLaunch bool

	// MovesPoint reports whether the entry of key may move where the harness compacts
	// ([Runner.pointSettings]); nil where none does.
	MovesPoint func(key string) bool
}

// layeredIn is what an entry is judged by: the file it is of, the box's paths, what the launch gives its
// run, whether the setup's part of any such file holds an entry of a key, and the text of every file of
// the run's, each file by its stored path: nil where the box's own were not read, so that nothing is
// refused by them.
type layeredIn struct {
	at    string
	paths Paths
	own   launchOwn
	under func(key string) bool
	files map[string]string
}

// layeredAsk is what a harness is asked about one of its files: the seat's entries of it, laid over what the
// box's setup has there, and under what: its launch's switches ([unrequestedSwitches]) and, where a launch
// asks, the environment of its run.
type layeredAsk struct {
	layeredIn
	setups, seats []executorkeep.Entry
	wrote         func(executorkeep.Entry) bool // whether the run a take is of wrote one of them; nil where a launch asks
	switches      string
	env           map[string]string
}

// launchOwn is what a launch gives its run, BY NAME ALONE, the box holding the record of it: each
// variable it sets or takes away, and whether its value turns a switch on; each MCP server of
// Crewlet's own, and the tools it lists; each it was given, the company's among them; its seat's
// skills, as a harness lists them; and its model.
type launchOwn struct {
	Env     map[string]bool     `json:"env,omitempty"`
	Servers []string            `json:"servers,omitempty"`
	Tools   map[string][]string `json:"tools,omitempty"`
	Given   []string            `json:"given,omitempty"`
	Skills  []string            `json:"skills,omitempty"`
	Model   string              `json:"model,omitempty"`
}

// launchOwn is what a launch by req gives its run.
func (r *Runner) launchOwn(ctx context.Context, req sandbox.RunRequest, paths Paths, placing memoryPlacing) launchOwn {
	own := launchOwn{Env: map[string]bool{}, Servers: crewletServers(req.MCPServers), Tools: map[string][]string{},
		Given: slices.Sorted(maps.Keys(req.MCPServers)), Model: req.Model}
	for _, name := range own.Servers {
		own.Tools[name] = req.MCPServers[name].Tools
	}
	for _, s := range req.Skills {
		own.Skills = append(own.Skills, s.Listed())
	}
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

// layered is what the launch rec records judges an entry of the layered file at p by, in the box of
// paths, files being the run's.
func (rec memoryLaunch) layered(p string, paths Paths, files map[string]string) layeredIn {
	return layeredIn{at: p, paths: paths, own: rec.Own, files: files, under: func(key string) bool {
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
				"as a file that can't be read, a link or a file too large, so nothing of the seat's is laid there and nothing a run writes there is kept")
		}
	}
}

// lay is f, a layered file of the seat's, holding only what this launch gives its run of it, and
// the file that is laid, over the setup's part: "" for none of it. An entry the run is not given
// stays stored, and rec has it for the take to name. That part is under, and files the run's, each as
// it starts with it ([memoryStore.laidWhole]).
func (r *Runner) lay(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest, row memoryStore,
	rec *memoryLaunch, f sandbox.HarnessMemoryFile, under string, files map[string]string) (seats sandbox.HarnessMemoryFile, whole string) {

	file, format := row.Layered[f.Path], executorkeep.BuiltinFormats()[row.formatOf(f.Path)]
	own, err := format.Split(f.Content)
	if err != nil {
		log.WarnContext(ctx, "harness_settings_unread", "harness", r.harness.Name(), "file", f.Path, "detail", err.Error())
		return f, ""
	}
	setups, _ := format.Split(under) // none where none stands; one that does was read ([Runner.parted])
	withheld := func(e executorkeep.Entry, why executorkeep.LeftOutReason, does string) bool {
		if why == "" {
			return false
		}
		left := row.leftEntry(paths, f.Path, e.Key, why)
		if !slices.Contains(rec.Withheld, left) {
			rec.Withheld = append(rec.Withheld, left)
		}
		log.WarnContext(ctx, "harness_setting_withheld", "harness", r.harness.Name(), "file", f.Path, "setting", left.Entry,
			"why", does, "detail", "the seat keeps the setting, and this run is started without it")
		return true
	}
	in := rec.layered(f.Path, paths, files)
	own = slices.DeleteFunc(own, func(e executorkeep.Entry) bool {
		why, does := file.Refuses(e, in)
		return withheld(e, why, does)
	})
	if file.AtLaunch && len(own) > 0 {
		faults, askErr := r.faults(ctx, box, file, layeredAsk{layeredIn: in, setups: setups, seats: own, env: req.Env})
		if askErr != nil {
			log.WarnContext(ctx, "harness_settings_unchecked", "harness", r.harness.Name(), "file", f.Path, "detail", askErr.Error())
		}
		own = slices.DeleteFunc(own, func(e executorkeep.Entry) bool {
			return slices.Contains(faults, e.Key) && withheld(e, executorkeep.LeftInvalid, "its harness can't read it")
		})
	}
	if len(own) == 0 {
		return f, ""
	}
	if part := format.Join(own); part != f.Content {
		f.Stored, f.Content = cmp.Or(f.Stored, executorkeep.FileDigest(f.Content)), part
	}
	return f, format.Join(laidOver(setups, own))
}

// laidWhole is the file at p with text, the seat's part of it, laid over under, the setup's: both parts of a
// layered one, before any entry of it is judged, and of any other the seat's alone.
func (row memoryStore) laidWhole(p, under, text string) string {
	if _, layered := row.Layered[p]; !layered {
		return text
	}
	format := executorkeep.BuiltinFormats()[row.formatOf(p)]
	setups, _ := format.Split(under)
	seats, _ := format.Split(text)
	return format.Join(laidOver(setups, seats))
}

// askedLast is files, each a launch asks the box's harness about ([layeredFile.AtLaunch]) after the rest,
// so that whatever one of its entries names of the seat's is there by then: in the order of their paths, the
// home's (`.qwen/…`) before that of the directory a run starts in (`workspace/…`), which is asked about beside it.
func (row memoryStore) askedLast(files []sandbox.HarnessMemoryFile) []sandbox.HarnessMemoryFile {
	var first, last []sandbox.HarnessMemoryFile
	for _, f := range files {
		if row.Layered[f.Path].AtLaunch {
			last = append(last, f)
		} else {
			first = append(first, f)
		}
	}
	slices.SortFunc(last, func(a, b sandbox.HarnessMemoryFile) int { return strings.Compare(a.Path, b.Path) })
	return append(first, last...)
}

// laidOver is under with each of over in the place of the one of its key, and beside them where there
// is none.
func laidOver(under, over []executorkeep.Entry) []executorkeep.Entry {
	out, at := slices.Clone(under), map[string]int{}
	for i, e := range under {
		at[e.Key] = i
	}
	for _, e := range over {
		if i, stands := at[e.Key]; stands {
			out[i] = e
		} else {
			out = append(out, e)
		}
	}
	return out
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
// the same list, where nothing says which entry it wrote another in the place of. over says that the
// run's job is: of one that still runs nothing is kept, and its harness is at work, so it is not asked.
func (r *Runner) part(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore, rec memoryLaunch, over bool,
	files map[string]string, p string, scrub scrubber, left func(executorkeep.LeftOut)) *executorkeep.FileChange {

	file, format := row.Layered[p], executorkeep.BuiltinFormats()[row.formatOf(p)]
	change := executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p), Format: format.Name()}
	entries, err := format.Split(paths.kept(files[p]))
	if err != nil {
		left(change.Left(executorkeep.LeftInvalid, 0))
		return nil
	}
	base, laid := rec.Base[p]
	under, in := rec.Under[p], rec.layered(p, paths, files)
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
	var setups, kept []executorkeep.Entry
	for _, e := range entries {
		if here[e.Key] = true; !baseHolds(base, e.Key) && under.Says(format, e) {
			setups = append(setups, e)
			continue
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
	if over && slices.ContainsFunc(kept, writes) {
		faults, askErr := r.faults(ctx, box, file, layeredAsk{layeredIn: in, setups: setups, seats: kept, wrote: writes})
		if askErr != nil {
			// NONE GOES THEN: it may be no fault, and what a take leaves out is lost.
			faults = nil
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

// composed is the stored path of the settings file row's launch composes its run's from, and that file; "" for
// none ([memoryStore.Composes]).
func (row memoryStore) composed(paths Paths) (string, homeSettings) {
	if row.Composes == nil {
		return "", homeSettings{}
	}
	s := row.Composes(paths)
	return strings.TrimPrefix(s.live, row.Root(paths)+"/"), s
}

// homesOwn reports whether s is the home's own again, as its run's script leaves it at its end. A RUN KILLED
// OUTRIGHT LEFT ITS OWN THERE, with the address of its bridge: once the job is over, that is given back here as
// the next launch's clear would, what the run changed of the home's in it. An error is a no.
func (r *Runner) homesOwn(ctx context.Context, box sandbox.Sandbox, s homeSettings, over bool) bool {
	held, err := s.stillHeld(ctx, box)
	if held && over {
		var res sandbox.ExecResult
		if res, err = box.Exec(ctx, everyStep(s.putBack()), sandbox.ExecOptions{}); err == nil && res.ExitCode != 0 {
			err = heldFailure(res)
		}
		if err == nil {
			logHoldSaid(ctx, "harness", r.harness.Name(), res.Stderr)
			held, err = s.stillHeld(ctx, box)
		}
	}
	if err != nil {
		log.WarnContext(ctx, "harness_settings_not_back", "harness", r.harness.Name(), "file", s.live, "detail", err.Error())
	}
	return err == nil && !held
}

// faults is the key of every entry of ask's the box's harness can't read ([layeredFile.Faults]), under its
// launch's switches.
func (r *Runner) faults(ctx context.Context, box sandbox.Sandbox, file layeredFile, ask layeredAsk) ([]string, error) {
	if file.Faults == nil {
		return nil, nil
	}
	var err error
	if ask.switches, err = unrequestedSwitches(ctx, r.harness, ask.paths); err != nil {
		return nil, err
	}
	return file.Faults(ctx, box, ask)
}

// noWayOut is what stands before the command of such a question, for its harness to find no way out of the box.
const noWayOut = "HTTPS_PROXY=http://127.0.0.1:9 https_proxy=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 " +
	"http_proxy=http://127.0.0.1:9 NO_PROXY= no_proxy= "

// unreadable is the key of each of entries a harness can't read, one that says of a file only whether it
// reads it: reads is that answer for some of them, in their order, over what stands there without them.
// EACH IS LOOKED FOR BY HALVES, as the first that those before it are read without, and left out before the
// next is looked for, until the rest is read. One that only named another further on is then given back.
// Beside an error it is every one not seen to be read by then.
func unreadable(entries []executorkeep.Entry, reads func([]executorkeep.Entry) (bool, error)) ([]string, error) {
	if whole, err := reads(entries); whole || err != nil {
		return nil, err
	}
	var out []string
	first := func(n int) []executorkeep.Entry { // the first n of them, but for out
		return slices.DeleteFunc(slices.Clone(entries[:n]), func(e executorkeep.Entry) bool { return slices.Contains(out, e.Key) })
	}
	read, all := 0, len(entries) // first(read) is read
	unread := func(err error) ([]string, error) {
		for _, e := range entries[read:] {
			out = append(out, e.Key)
		}
		return out, err
	}
	switch without, err := reads(nil); {
	case err != nil:
		return unread(err)
	case !without:
		return nil, errors.New("what stands there without them can't be read either")
	}
	for whole := false; !whole; {
		not := all // first(not) is not read
		for not-read > 1 {
			half := (read + not) / 2
			switch ok, err := reads(first(half)); {
			case err != nil:
				return unread(err)
			case ok:
				read = half
			default:
				not = half
			}
		}
		out, read = append(out, entries[read].Key), not
		if whole = read == all; !whole {
			var err error
			if whole, err = reads(first(all)); err != nil {
				return unread(err)
			}
		}
	}
	// THE LAST FIRST, since what one named may be such a one itself. The only one left is a fault.
	for i := len(out) - 1; i >= 0 && len(out) > 1; i-- {
		back := out[i]
		out = slices.Delete(out, i, i+1)
		ok, err := reads(first(all))
		if !ok {
			out = slices.Insert(out, i, back)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
