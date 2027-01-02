package executor

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A HARNESS'S OWN MEMORY is the seat's only memory, and travels with the seat
// (ADR-0211): each runner's row of [harnessMemory] says where its release keeps
// it, how the box turns it on, the format its files merge by, what in its
// directories is never carried, what its loader reads, and whether each fact
// was measured (a run or a fixture) or read (the vendor's binary, source or
// documentation) at the release the runner pins. What the box keeps is one of:
//   - memoryOn: on in the box, restored at launch and captured at the take's
//     final points (harnesscarry.go);
//   - memoryOff: a store the box keeps off, the row saying why;
//   - memoryNone: no store a box could carry, or none measured at the release.
//
// Beside what an on row keeps it may name a memory its vendor keeps itself ([vendorMemory]).

// memoryState is how a runner's own memory stands in a box.
type memoryState string

const (
	memoryOn   memoryState = "on"
	memoryOff  memoryState = "off"
	memoryNone memoryState = "none"
)

// Valid reports whether s is one of the states.
func (s memoryState) Valid() bool {
	switch s {
	case memoryOn, memoryOff, memoryNone:
		return true
	}
	return false
}

// memoryLayer is where a launch pins one of a runner's memory switches.
type memoryLayer string

const (
	// layerSettingsFile is a settings file the launch writes and names.
	layerSettingsFile memoryLayer = "settings_file"
	// layerCLIFlag is the harness's command line.
	layerCLIFlag memoryLayer = "cli_flag"
	// layerManaged is a managed settings source.
	layerManaged memoryLayer = "managed_settings"
	// layerDefaults is a defaults file the launch writes below every settings
	// file of the box's, whose explicit setting wins, as in a person's own
	// session (ADR-0211's amendment).
	layerDefaults memoryLayer = "defaults_file"
)

// Valid reports whether l is one of the layers.
func (l memoryLayer) Valid() bool {
	switch l {
	case layerSettingsFile, layerCLIFlag, layerManaged, layerDefaults:
		return true
	}
	return false
}

// memoryPin is one switch a launch sets for a runner's memory, at the layer
// it names. A SWITCH THAT KEEPS THE STORE WORKING IS PINNED AT THE LAYER THAT
// WINS, which no checkout's own settings outrank; a feature Crewlet turns on is
// a default below the box's own settings (layerDefaults), which a person or a
// repository may turn off as in their own session (ADR-0211's amendment).
type memoryPin struct {
	// Setting is the switch as the launch writes it: a dotted key of the
	// settings file or command line its layer names (`env.` for a settings
	// file's environment block), or a variable's name. Value is "" for a flag
	// that takes none, or a variable the wrapper unsets ([Output.Unset]).
	Setting string
	Value   string
	Layer   memoryLayer
	// Above is what outranks Layer: why that is no checkout's, or, at
	// layerDefaults, whose explicit setting wins.
	Above string
	// Off is whether the pin keeps a store or a pass off, which the row's Off
	// then says why.
	Off bool
}

// memoryBackground is whether a runner's harness makes model calls of its
// own for its memory, outside the run's turns.
type memoryBackground string

const (
	// backgroundNone is a harness that makes none.
	backgroundNone memoryBackground = "none"
	// backgroundOff is calls that exist and that the row's pins switch off.
	backgroundOff memoryBackground = "off"
	// backgroundCounted is calls that run and are charged, the row naming
	// the spend reader that counts them.
	backgroundCounted memoryBackground = "counted"
	// backgroundUncounted is calls that run and that no run's stream counts.
	// The row's MarkedBy names the spend reader that marks the run's figure cut
	// (types.SpendWhyMemoryUncounted) wherever the calls may have run, so the
	// run is charged a lower bound that says it is one; the feature stays on.
	// Where some of the harness's memory calls are counted, CountedBy names
	// their reader too.
	backgroundUncounted memoryBackground = "uncounted"
)

// Valid reports whether b is one of the answers.
func (b memoryBackground) Valid() bool {
	switch b {
	case backgroundNone, backgroundOff, backgroundCounted, backgroundUncounted:
		return true
	}
	return false
}

// memoryStore is one runner's row of [harnessMemory].
type memoryStore struct {
	State memoryState

	// Vendor is the memory the harness's vendor keeps beside it, nil for none.
	Vendor *vendorMemory

	// Name is a memoryOn harness as its model knows itself: the seat's prompt
	// names it among the harnesses that keep the seat's memory
	// ([MemoryKeepers]).
	Name string

	// Root is the directory a memoryOn runner's files are kept relative to,
	// which every path of its set names ([executorkeep.ValidHarnessPath]).
	Root func(Paths) string

	// Scopes are the directories under Root that are carried, "" for Root
	// itself, each file of them of Kind.
	Scopes []memoryScope

	// Formats names the format of each file that has one, by its path under
	// Root; every other file is kept whole ([executorkeep.WholeFile]).
	Formats map[string]string

	// Layered are the files the box's setup and the seat each hold entries of, by their
	// stored path ([layeredFile]): each lies in a shared scope and has a format of entries.
	Layered map[string]layeredFile

	// Composes, where set, is the settings file of the home, one a scope holds, that a launch makes its
	// run's configuration of and that the run's own stands in the place of while the harness works: the
	// seat's part is laid before the launch reads it ([Runner.Start]), and a take reads it once the
	// home's own is back ([Runner.homesOwn]).
	Composes func(Paths) homeSettings

	// LaidFirst is a harness whose launch asks it, in the box, what it brings before it writes the
	// run's configuration over that: the seat's files are laid ahead of it, as they are for one that
	// Composes ([Runner.Start]).
	LaidFirst bool

	// Never are globs over a path under the box's home that are never carried,
	// though a scope holds them ([memoryStore.neverCarried]): a lock, a
	// harness's own state, a place the harness loads code or configuration
	// from. A glob names a path and everything under it, each `*` within one
	// name and each `**` any run of names, none included: a leading `**/`
	// matches at any depth, and `.hermes/**/.*` a hidden name anywhere under
	// .hermes, never .hermes itself.
	Never []string

	// Carried are paths under the box's home that a Never glob names and that
	// are carried nonetheless: each path itself, the globs still judging every
	// name under it ([memoryStore.neverCarried]).
	Carried []string

	// Unloaded are paths under the box's home, each name a [path.Match]
	// pattern, holding files the harness keeps and never loads: a take marks
	// each file under one so, and the writer gives the set's room to every
	// loaded file first ([executorkeep.FileChange], [executorkeep.LeftEvicted]).
	Unloaded []string

	// StateFiles are paths under the box's home, matched as Unloaded's are, of
	// the harness's own state (when a dream last ran): facts, NO NOTE'S TEXT,
	// so nothing a run removed waits for one that was not kept
	// ([executorkeep.LeftStateFile]). Apart from Unloaded, which holds text
	// too: an archived skill, an observation.
	StateFiles []string

	// Stores are the SQLite files a scope holds that are carried, each a glob
	// over a stored path as Never's are over the home's, ending in an
	// extension [storeExt] knows: DECLARED, never told by a file's bytes, so a
	// harness's new database is not carried before it is measured. Each is
	// rebuilt and scrubbed by the take and kept whole
	// ([executorkeep.FileChange]'s Binary).
	Stores []string

	// Releases are the holds of a worker that ended with its run, which a
	// take ends in each of Stores it rebuilds ([storeRelease]). A take of a job
	// that still runs rebuilds none, so no live worker's hold is ended.
	Releases []storeRelease

	// Threads, where set, is a harness that keeps its memory only of threads
	// the box has a session of ([memoryThreads]).
	Threads *memoryThreads

	// Others, where set, names the files a take lists that are not the
	// seat's though a scope holds them ([memoryOthers]), and Fetched, set
	// with it, the skills the harness fetched itself ([memoryLaunch.Fetched]).
	Others  memoryOthers
	Fetched func(ctx context.Context, box sandbox.Sandbox, paths Paths) (map[string]string, error)

	// SkillName is the name the harness gives a skill whose SKILL.md is
	// content in directory dir, set exactly where a scope is a shared skill
	// one: a seat's skill under a launched skill's name is not the seat's
	// ([memoryStore.shadowing]).
	SkillName func(content, dir string) string

	// Reserved, where set, reports whether a skill name of a shared skill
	// scope is one the harness lists the launch's own skills under, from a
	// directory outside every scope or by a later launch: a seat's skill of such
	// a name would hide the launch's, and is never the seat's
	// ([memoryStore.shadowing]).
	Reserved func(name string) bool

	// SkillsByPlace is a harness that knows a skill by where it truly lies, or by the name its
	// file gives it, so a link in one of its folders to a skill in another adds none: a take
	// passes over it, and what a run moved from the one to the other is taken as moved
	// ([memoryStore.linkedSkills]).
	SkillsByPlace bool

	// Faults, where set, is each of files, those a run changed that a take would keep whole, by
	// stored path, that costs a run in box more than itself, and why it is not kept: the harness
	// can't read it or would not start with it ([executorkeep.LeftInvalid]), or it takes from a run
	// what its launch gives it ([executorkeep.LeftOverrules]). An error leaves those it does not name
	// unchecked.
	Faults func(ctx context.Context, box sandbox.Sandbox, paths Paths, files []string) (map[string]executorkeep.LeftOutReason, error)

	// Rivals, where set, is which of files, a text by its stored path, no run may have beside the rest, since each
	// gives a thing the name of another and the harness starts with no two ([executorkeep.LeftSameName]). None is
	// one that fixed reports, which the box's setup left.
	Rivals func(files map[string]string, fixed func(p string) bool) []string

	// HomeOff, where set, reports whether the harness keeps its memory off in a
	// box whose home lies at or under a member's cell's, its runs' TMPDIR the
	// member's ([MemoryMember]), so the seat's prompt does not name it a keeper
	// there.
	HomeOff func(m MemoryMember) bool

	// StartsIn, where set, is the directory the harness starts in, whose
	// realpath a placed scope is placed by; the box's workspace where nil
	// ([readMemoryFacts]).
	StartsIn func(Paths) string

	// Reads, where set, is what a launch reads beside that realpath to place
	// the row's placed scopes ([memoryFacts]).
	Reads *memoryReads

	// Stated, where set, reads where the run's harness said it kept the scope
	// StatedScope (a stored Dir) names: an absolute path, or one under the
	// home it ran with as `~/`, "" where it kept none, and what the run's
	// record of it was ([statedRead]); for a harness that says nothing, where
	// the run evidently kept it ([qwenStatedProjects]). It is handed its own
	// row and, by a take alone, now, a read of the box's facts as they are at
	// the run's end. A take holds the launch's place to it.
	Stated func(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
		now func() (memoryFacts, error)) (dir string, read statedRead, err error)
	StatedScope string

	// Ruled, where set, reports whether a measured rule places StatedScope in
	// a box of these facts: a launch then places it there whatever a run of an
	// earlier launch, on another release, showed ([Runner.placeAlso]).
	Ruled func(f memoryFacts) bool

	// Move, where set, is where the launch has the harness keep scopes whose
	// own directory lies outside the box's home; nil for a harness no switch we
	// know of moves ([memoryMove]).
	Move *memoryMove

	// Announces, where set, is the stored Dir of the scope whose directory
	// the launch writes, absolute, to [Paths.memoryAnnounced], for the run's
	// script to find the harness's memory by ([claudeMemorySelected]).
	Announces string

	// SavedAsItWorks is a harness whose hooks run a command after each batch of tool
	// calls and as the run finishes, so the files of its announced scope are saved
	// then ([sandbox.MemorySaver]); any other's are taken at the run's end alone.
	SavedAsItWorks bool

	// Installs, where set, is what the launch writes into a scope from its
	// request, held as a home file is ([writeRunSkills]): each skill's file by
	// stored path, with its content. A restore writes nothing in such a
	// directory and a take takes nothing from it.
	Installs func(req sandbox.RunRequest) (map[string]string, error)

	// Pins are the switches the launch sets to turn the store on, or keep it
	// or its background calls off.
	Pins []memoryPin

	// Unswitched is why an on row pins no switch, and how that was measured
	// or read: the harness has none, or its own default is on and a box's
	// setting wins as a person's own would. An on row names its Pins or this,
	// never both; no other row says it, an off row being off by its pins.
	Unswitched string

	// Background is whether the harness's memory makes calls of its own;
	// CountedBy the spend reader that counts them where they run; MarkedBy, for
	// backgroundUncounted, the spend reader that marks the run's figure cut
	// where the uncounted calls may have run.
	Background memoryBackground
	CountedBy  string
	MarkedBy   string

	// Off is what of the harness's memory the launch keeps off, each store or
	// pass by name, and why: set exactly where something is (an off State or
	// Background, or a pin that keeps something off), so every switch ADR-0211's
	// amendment has yet to turn on says why it is still off.
	Off string

	// Loader is what the harness reads of the store into a run, as bounded.
	Loader string

	// Told is where and how the harness keeps what the seat saves, in words
	// naming the harness: for a memoryOn harness that would not otherwise find
	// it, or whose notes a launch lays by what they say ([MemoryNotes]); the
	// seat's prompt carries it. Every run of the chain reads it, whichever member a
	// launch picks, so it says its facts of the harness, never of "you", and
	// names no tool (ADR-0214). Constant: nothing a company configures or a
	// person writes goes into it.
	Told string

	// Tools are the tools the harness offers its model to keep or read this
	// memory, by the names it offers them, measured or read as Why says; none
	// where it offers none. No text the seat's prompt carries for its chain
	// names one, nor any other tool a launch decides
	// (TestTheSeatsMemorySectionNamesNoToolALaunchDecides).
	Tools []string

	// WebMarks are what the run's stream holds where its harness called its
	// own web tool (the tools [sandbox.RunRequest.WebDenied] takes away),
	// which a take flags as words read from outside the company that no
	// fence names ([executorkeep.TurnProvenance.Web]). Every on row has some.
	WebMarks []string

	// WebSeen, where set, is a file of the run's that stands once any of its sessions called such a
	// tool, for a harness whose stream leaves out a subagent's calls.
	WebSeen func(Paths) string

	// Why is what was measured or read, and where: the source of each fact.
	Why string
}

// vendorMemory is a memory the harness's vendor keeps itself, under the sign-in a run is
// given: nothing of it is in the box, so nothing of it travels, and the seat is told where it
// is and who sees it ([MemoryElsewhere]).
type vendorMemory struct {
	// Pins are the switches the launch turns it on by.
	Pins []memoryPin

	// ByGitHubRepository is one kept for the GitHub repository a run starts in too
	// ([RemembersByGitHubRepository]).
	ByGitHubRepository bool

	// OffWhen names the variables any one of which, set in the run's env (its
	// entry's, with the seat's own layers over it), leaves the run offered no
	// memory tool, so the seat is told nothing of it ([OffersVendorMemory]);
	// measured or read as Why says.
	OffWhen []string

	// OffModel reports whether a run handed model (its entry's, as the harness
	// is handed it, "" for none) under env runs a model that is offered no
	// memory tool ([OffersVendorMemory]); measured as Why says. Nil where the
	// model decides nothing.
	OffModel func(model string, env map[string]string) bool

	// Loader, Told, Tools and Why say of it what the row's own say of what the
	// box keeps ([memoryStore]). Told is where the vendor keeps it and who can
	// see and delete it.
	Loader string
	Told   string
	Tools  []string
	Why    string

	// Kept is where the vendor keeps what a run saves and who reads and deletes
	// it, said to a person reading the seat's harness memory, which never lists
	// it ([VendorMemoryKept]). Constant, as Told is.
	Kept string
}

// memoryOthers names, of the files a take or a clear lists under the row's
// root (read), those a scope holds that are not the seat's though no launch
// left them: what the harness put there itself, which a take passes over and
// a clear keeps. THE SEAT'S STORED SET DECIDES (seat), never a name: a file it
// holds is the seat's, whatever the harness calls it.
type memoryOthers func(ctx context.Context, box sandbox.Sandbox, paths Paths, read memoryRead, seat memorySeat) (
	harnessOwn, error)

// memorySeat is what a clear or a take knows to be the seat's: files, by
// stored path, those the launch restores or restored.
type memorySeat struct {
	files map[string]bool

	// texts is what each file holds that a launch is to give its run, by its
	// stored path: the clear leaves it the packages from their sources
	// (memorypackages.go). Nil for a clear that no run follows.
	texts map[string]string

	// fetched is [memoryLaunch.Fetched], which a take judges by; launching is
	// a clear, which asks nothing of who wrote over a file it restores.
	fetched   map[string]string
	launching bool
}

// harnessOwn is what a harness put in the seat's scopes itself: files, those
// listed; fetched, the skill directories the run had it fetch to, over the
// seat's own maybe; named, whether it calls a skill at directory dir, listed or
// gone, one of its own; and edited, which of files the run changed.
type harnessOwn struct {
	files, fetched map[string]bool
	named          func(dir string) bool
	edited         memoryEdited
}

// memoryEdited names, sorted, each skill directory, or file in none, of the
// harness's own that the run changed and no file theirs reports changed says so
// of: a note's text may have been moved there, so a take leaves it out by name
// ([executorkeep.LeftDelivered]). theirs reports whether the launch or the
// box's setup left a file, and whether the run changed it since.
type memoryEdited func(ctx context.Context, theirs func(p string) (left, changed bool)) ([]string, error)

// memoryScope is one carried directory of a runner's memory, or one file.
type memoryScope struct {
	// Dir is where the set keeps the scope under Root ([memoryScope.stored]),
	// and where a box holds it unless the scope is placed.
	Dir  string
	Kind executorkeep.FileKind

	// At is where a box holds the scope in Dir's place, the row's memory moved
	// ([memoryStore.moved]); empty but there.
	At string

	// File is a scope that is the one file at Dir, never a directory: a
	// harness's state kept beside its directories, where a directory scope
	// would hold its lock too, or one it reads among a run's work. A listing
	// reads that path alone, never walking it, and reads a directory or a link
	// there as no file; a clear removes it as a file (`rm -f`), so a link goes
	// and its target stays, and a directory stands and leaves the scope out
	// ([memoryLaunch.Uncleared]). Never keyed, placed, stated or announced,
	// each a directory.
	File bool

	// Part, on a shared file scope, is what of its file the seat keeps, the rest
	// being its harness's (memorypart.go).
	Part *filePart

	// Key, on a keyed scope, is the directory under Dir its harness keeps
	// the box's memory in, named from the launch's facts: the realpath of the
	// harness's start directory, by the rule of the release the box runs
	// where the rule moved between releases (the row's Reads reads it), and
	// false where no rule is measured for that path or release
	// ([executorkeep.LeftUnkeyed]). The set holds the directory as
	// [memoryKeyToken], and a take names each one beside it.
	Key func(memoryFacts) (string, bool)

	// Place, on a placed scope, is where its harness keeps it in a box, from
	// the launch's facts ([memoryFacts]): a directory under Root, or why the
	// launch neither restores nor takes it. The set holds it at Dir whatever
	// the box's directory, so the seat's memory follows it into any box.
	Place func(memoryFacts) memoryPlace

	// Refuses, on a placed scope, is why a directory under Root may not hold
	// it, "" where one may. A launch's own place and a recorded one are held
	// to it alike: the record is the box's to rewrite.
	Refuses func(dir string) executorkeep.LeftOutReason

	// Shared is a scope the harness, the box's setup and the run's script
	// put files in beside the seat. A launch's clear keeps in it only what
	// one of them is shown to own ([Runner.clearShared]) and removes the
	// rest, where it empties an unshared scope whole. Never placed.
	Shared bool

	// WorkspaceRepo is a scope in the workspace whose files are a repository's
	// where the workspace is one's checkout itself: the launch then neither
	// empties nor restores it, and nothing is taken from it
	// ([executorkeep.LeftInCheckout]). A shared one that is not has the seat's
	// there beside the repository's ([repoScopes.Beside]).
	WorkspaceRepo bool

	// Folder, on a shared scope, is a directory its harness works in whether or not the
	// seat's files are there, and says what of it is not the seat's (memoryfolder.go).
	// Never placed: the folder is where its harness is told.
	Folder *memoryFolder

	// Around has a Folder hold everything under Dir that no other scope of the row does: a
	// harness's own folder, the home's or a project's. After each scope it is around, since a path
	// is the first scope's that holds it ([memoryStore.scopeOf]).
	Around bool
}

// memoryPlace is where a placed scope lies in a box, a directory under its
// row's root, or why a launch neither restores nor takes it; Abs is the
// directory as its harness names it, absolute, where known, and By the setting of
// the person's or the box's that named it, "" for the harness's default.
type memoryPlace struct {
	Dir  string
	Left executorkeep.LeftOutReason
	Abs  string
	By   string
}

// memoryKeyToken is what a stored set names a keyed scope's directory.
const memoryKeyToken = "crewlet-workspace"

// byRealpath is the Key of a scope whose harness keys it by the realpath
// alone, the rule every release measured keeps.
func byRealpath(key func(realpath string) (string, bool)) func(memoryFacts) (string, bool) {
	return func(f memoryFacts) (string, bool) { return key(f.Realpath) }
}

// at is the directory under Root a box holds s in, or a keyed s's keys.
func (s memoryScope) at() string { return cmp.Or(s.At, s.Dir) }

// placed reports whether a launch finds s's directory in each box.
func (s memoryScope) placed() bool { return s.Key != nil || s.Place != nil }

// place is where s lies in a box whose launch read facts.
func (s memoryScope) place(f memoryFacts) memoryPlace {
	if s.Key == nil && s.At != "" {
		return memoryPlace{Dir: s.At, Abs: path.Join(f.Paths.Home, s.At)}
	}
	if s.Key == nil {
		return s.Place(f)
	}
	if k, ok := s.Key(f); ok {
		return memoryPlace{Dir: path.Join(s.at(), k)}
	}
	return memoryPlace{Left: executorkeep.LeftUnkeyed}
}

// refuses is why dir may not hold s, "" where it may: a keyed scope's is one
// path element under Dir, a placed one's what its Refuses says.
func (s memoryScope) refuses(dir string) executorkeep.LeftOutReason {
	switch {
	case dir == "" || !executorkeep.ValidHarnessPath(dir):
		return executorkeep.LeftBadPath
	case s.Key != nil:
		if k := path.Base(dir); path.Dir(dir) != s.at() || k == "." || k == ".." {
			return executorkeep.LeftBadPath
		}
	case s.Refuses != nil:
		return s.Refuses(dir)
	}
	return ""
}

// stored is where the set keeps s's files, under Root.
func (s memoryScope) stored() string {
	if s.Key != nil {
		return path.Join(s.Dir, memoryKeyToken)
	}
	return s.Dir
}

// holds reports whether rel, a stored path under Root, lies in s: is its
// file, or lies under its directory and is not its harness's own there.
func (s memoryScope) holds(rel string) bool {
	if s.File {
		return rel == s.stored()
	}
	return within(rel, s.stored()) && (s.Folder == nil || !s.Folder.own(s.below(rel)))
}

// inBox is where s's files lie in a box whose placed scopes places names, by
// Dir, and false for a placed scope places names no directory for.
func (s memoryScope) inBox(places map[string]string) (string, bool) {
	if !s.placed() {
		return s.at(), true
	}
	d, ok := places[s.Dir]
	return d, ok && d != ""
}

// toStored is the stored path of rel, a path in the box: a placed scope's
// directory named by its stored one.
func (row memoryStore) toStored(rel string, places map[string]string) string {
	for _, s := range row.Scopes {
		if box, ok := s.inBox(places); ok && box != s.stored() && within(rel, box) {
			return s.stored() + strings.TrimPrefix(rel, box)
		}
	}
	return rel
}

// toBox is where the stored path rel lies in the box, and false for one in
// a placed scope places names no directory for.
func (row memoryStore) toBox(rel string, places map[string]string) (string, bool) {
	for _, s := range row.Scopes {
		if (s.placed() || s.At != "") && within(rel, s.stored()) {
			box, ok := s.inBox(places)
			return box + strings.TrimPrefix(rel, s.stored()), ok
		}
	}
	return rel, true
}

// within reports whether rel is dir or lies under it, "" holding everything.
func within(rel, dir string) bool { return dir == "" || rel == dir || strings.HasPrefix(rel, dir+"/") }

// claudeMemoryDir is where Claude Code keeps a box's memory:
// `<config>/projects/<project>/memory`, the project directory pinned as
// [claudeProjectDir] (CLAUDE_CODE_PROJECT_DIR_NAME) so every run of the box
// reads one directory, whatever its working directory.
func (p Paths) claudeMemoryDir() string {
	return p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/memory"
}

// qwenSystemAbove is why nothing flips a switch the run's settings pin: they
// are Qwen Code's system tier (QWEN_CODE_SYSTEM_SETTINGS_PATH, [Paths.QwenSettings]).
const qwenSystemAbove = "the run's settings are the system tier, read after the home's and the workspace's and " +
	"overriding them key by key; no tier is above it (0.28.4, read)"

// qwenDefaultsAbove is what outranks a default of Qwen Code's defaults tier
// ([Paths.QwenSystemDefaults]): every other tier, the home's and the
// workspace's among them, which a person or a repository sets.
const qwenDefaultsAbove = "the home's and the workspace's settings and the run's system tier, read after the " +
	"defaults tier and overriding it key by key (measured on 0.28.4 and 0.30.9, " +
	"testdata/qwen/<release>/dream/measured.json): a " +
	"person's or a repository's explicit setting wins, as in their own session"

// copilotProvidersFileModel reports whether a run handed model under env runs
// on the model its providers file chooses, which 1.0.129 offers no memory tool:
// none named, by --model or COPILOT_MODEL, beside COPILOT_PROVIDERS_CONFIG. A
// model named, `<provider>/<id>` or GitHub's bare id, is offered it (all
// measured, measured.txt). With neither, the run's home decides (its
// settings.json's model, its providers.json), which the engine does not see:
// judged offered, as the seat's note says only what becomes of what Copilot
// saves, true of a run that saves nothing.
func copilotProvidersFileModel(model string, env map[string]string) bool {
	if model != "" || env["COPILOT_MODEL"] != "" {
		return false
	}
	_, file := env["COPILOT_PROVIDERS_CONFIG"]
	return file
}

// copilotMemoryTold is who reads and deletes what a Copilot run stores and
// who wrote what it recalls, so the seat can judge exposure. "user" is what
// every run is offered; "repository" only one whose first checkout, where it
// starts, is of github.com or push mirrored there (copilotmirror.go), which
// the prompt, written before the box exists, cannot know, so it says both.
// Written before a launch picks the chain's member too, it says what becomes
// of what Copilot saves, true for a run of any member and for a Copilot run
// offered no memory tool, and names no tool (ADR-0214). The account is the
// run's sign-in, its entry's unless the seat's env signs in (entryEnv).
// Measured, testdata/copilot/1.0.129/memory/measured.txt; read, GitHub's
// copilot-memory and `copilot help config`.
const copilotMemoryTold = "What GitHub Copilot CLI saves to its memory is kept on GitHub, outside the company. " +
	"A \"user\" preference belongs to the GitHub account a Copilot run signs in as, usually shared with other " +
	"seats: every seat and person on that account recalls it, and its organization's admins can read it. A " +
	"\"repository\" one, offered only to a run started inside a checkout of a github.com repository or one " +
	"mirrored there, is kept for everyone who can read that GitHub repository. What Copilot recalls under " +
	"<memories> was written by anyone on that account, not only this seat."

// claudeMemoryIndex is Claude Code's memory index, under its memory directory.
const claudeMemoryIndex = "MEMORY.md"

// harnessMemory is every registered runner's memory store, keyed by its name
// (TestEveryRegisteredRunnerDeclaresItsMemoryStore).
var harnessMemory = map[string]memoryStore{
	AntigravityCLIName: {State: memoryOn, Name: "Antigravity CLI", Root: Paths.AgyCustomizations,
		// Shared: a box's setup may leave rules and skills here, which agy
		// loads beside the seat's and a launch keeps by the setup's listing.
		Scopes: []memoryScope{{Dir: "rules", Kind: executorkeep.FileInstructions, Shared: true},
			{Dir: "skills", Kind: executorkeep.FileSkill, Shared: true}},
		SkillName: agySkillName,
		// What carrying these would do: put code or configuration into what
		// the next turn loads (its agents, plugins, hooks, servers and the
		// files that index them), a session's own record or its sign-in.
		Never: slices.Concat([]string{".gemini/config/agents", ".gemini/config/plugins",
			".gemini/antigravity-cli/plugins"}, atAnyDepth(agyRootDirs), []string{".gemini/antigravity-cli",
			".gemini/config/config.json", ".gemini/config/.migrated", ".gemini/config/projects", ".config/gcloud",
			"**/hooks.json", "**/mcp_config.json", "**/rules.json", "**/skills.json", "**/plugins.json", "**/agents.json"}),
		Unswitched: "1.5.30 loads ~/.gemini/config's always-on rules and its skills at every start, and no " +
			"setting or flag turns that off (measured, testdata/agy/1.5.30/memory)",
		WebMarks:   []string{`"tool_name":"` + agyWebSearch + `"`},
		Background: backgroundNone,
		Loader: "always-on rules inlined up to agy's rules budget, 20,000 tokens (14 of 40 rules of 4 KB, " +
			"the last in name order, the rest named by path; one rule past it loads none of its body); skills " +
			"listed by name and description up to a context budget (54 of 150 with 1 KB descriptions, beside " +
			"agy's own six), bodies read on demand",
		Told: "Antigravity CLI keeps only two things across turns: a rule, " +
			"`~/.gemini/config/rules/<name>.md` opening with the frontmatter `trigger: always_on`, loaded into " +
			"every turn up to about 20,000 tokens of rules; and a skill, " +
			"`~/.gemini/config/skills/<name>/SKILL.md` with `name` and `description` frontmatter, listed by its " +
			"description.",
		Why: "measured on 1.5.30 and 1.6.4 as a run starts them (testdata/agy/1.5.30/memory): it offers no memory " +
			"tool and makes no model call of its own for rules or skills; a rule is one file and a skill one " +
			"directory, neither indexed, and a home holding only the two directories loads both. Of two skills " +
			"of one name it lists one, the directory first in name order, and names the other nowhere; a skill " +
			"is a directory directly under skills/, named by its frontmatter, else its directory. Not carried: " +
			"~/.gemini/skills, which it loads but never writes its own skills to; ~/.gemini/AGENTS.md, " +
			"GEMINI.md and the home's own, which the runner neither holds nor restores around a run; and the " +
			"home's agent-definition places"},
	ClaudeCodeName: {State: memoryOn, Name: "Claude Code", Root: func(p Paths) string { return p.Home },
		Scopes: claudeMemoryScopes,
		Formats: map[string]string{claudeAutoMemoryStored + "/" + claudeMemoryIndex: executorkeep.ClaudeMemoryIndex.Name(),
			claudeUserAgentStored + "/*/" + claudeMemoryIndex:    executorkeep.ClaudeMemoryIndex.Name(),
			claudeProjectAgentStored + "/*/" + claudeMemoryIndex: executorkeep.ClaudeMemoryIndex.Name(),
			claudeLocalAgentStored + "/*/" + claudeMemoryIndex:   executorkeep.ClaudeMemoryIndex.Name(),
			claudeSettingsStored: executorkeep.ClaudeSettings.Name(), claudeWorkSettingsStored: executorkeep.ClaudeSettings.Name(),
			claudeWorkLocalSettingsStored: executorkeep.ClaudeSettings.Name(),
			claudeServersStored:           executorkeep.ClaudeServers.Name(), claudeWorkServersStored: executorkeep.ClaudeServers.Name(),
			claudeHomeServersStored: executorkeep.ClaudeServers.Name()},
		Layered: map[string]layeredFile{claudeSettingsStored: claudeSettingsFile, claudeWorkSettingsStored: claudeSettingsFile,
			claudeWorkLocalSettingsStored: claudeSettingsFile, claudeServersStored: claudeServersFile, claudeWorkServersStored: claudeServersFile,
			claudeHomeServersStored: claudeServersFile},
		Reads:       &claudeMemoryReads,
		Stated:      claudeStatedMemory,
		StatedScope: claudeAutoMemoryStored,
		Move: &memoryMove{Name: claudeMemoryOverride, Value: claudeMovedMemory,
			Scopes: map[string]string{claudeAutoMemoryStored: claudeMovedMemory}},
		Announces:      claudeAutoMemoryStored,
		SavedAsItWorks: true,
		SkillName:      claudeSkillName,
		Reserved:       claudeReserved,
		// What a write of Claude Code's own leaves where it was killed: the file it
		// moves over the one it writes, and the one it rebuilds an index in (2.1.357).
		Never: []string{"**/*.tmp.*", "**/.*.backfill-*.tmp"},
		Told: "A Claude Code note about one project alone names it, by the name the run's brief gives: " +
			"`project: <name>` under `metadata:` in its header (a list for several) and `[<name>]` after the dash " +
			"of its `MEMORY.md` line. Any other note leaves both out and holds everywhere. Each launch sorts " +
			"`MEMORY.md`, so keep it one line per note with nothing between; what has no room there is in " +
			"`MEMORY-more.md` beside it, so search that too. To drop a note, delete its file. What else a Claude " +
			"Code run writes in `~/.claude` is in the seat's later runs too: `CLAUDE.md`, `rules/`, `skills/` (one linked " +
			"there, by its files), `agents/`, `commands/`, `output-styles/`, `workflows/` and `settings.json`, a setting " +
			"at a time. So are the MCP servers it adds, the plugins it installs for the user (a new box fetches them " +
			"again), and `CLAUDE.md`, `AGENTS.md` and `.mcp.json` in `~` and in a `~/workspace` that is no checkout, with " +
			"its `.claude`. Not a setting that would decide how a run is started: its model, sign-in, permission mode or " +
			"own tools.",
		Unswitched: "on by 2.1.330's own default (autoMemoryEnabled true, CLAUDE_CODE_DISABLE_AUTO_MEMORY " +
			"unset), the run's settings naming no switch, so a person's setting in the box's home, its " +
			"policy or the start directory's .claude decides as it would in their own session (read, the " +
			"binary; measured, TestAClaudeRunsMemoryIsSwitchedAsAPersonsSessionIs)",
		// The selector's request; the dream and post-turn passes a box cannot
		// run (the Why).
		Background: backgroundUncounted,
		MarkedBy: "claudeEvents.spendGap: a run whose script found, in its session's record, a file the " +
			"selector picked reach the model or the selector's gate keep the index out (claudeMemorySelected)",
		Loader: "the auto memory's MEMORY.md, its first 200 lines or 25,000 characters, a write past 160 lines or " +
			"20,000 answered with a call to drop entries (measured, 2.1.357); topic files on demand; " +
			"a subagent with a memory scope, its own directory's MEMORY.md (read; measured, its directory); of " +
			"the folder, what lies where it looks: CLAUDE.md with the files it imports, rules, skills, subagents, " +
			"commands, output styles, workflows and settings.json (measured, 2.1.358, a home holding those files alone); " +
			"of its state, the user's MCP servers and those of the directory it starts in (measured, 2.1.358); of " +
			"that directory, its instructions, its .mcp.json and its .claude, the whole of it as the home's, where a run " +
			"that starts in a checkout below it has the instructions, the rules and the servers alone; and the same four " +
			"files beside the home's .claude, an AGENTS.md only where neither place has another of them (measured, 2.1.358)",
		WebMarks: []string{`"name":"WebFetch"`, `"name":"WebSearch"`},
		Why: "the folder: what Claude Code's own cloud runner seeds a session with of a host's ~/.claude, and what " +
			"it leaves out (measured, testdata/claude/2.1.358/folder/seeded.json). Of the one it reads where a run " +
			"starts, all but what its program has git ignore in a project as its own (read, project.json beside " +
			"it). Its skills: each directory of " +
			"skills/ with a SKILL.md, or link to one, goes by its own name, whatever its header says, and one named " +
			"as a plugin's skill hides that (measured, 2.1.358). Its settings: of a settings.json with one value of a " +
			"wrong type it reads nothing, without a word in the stream, and `claude doctor` names every such value, " +
			"running none of the file's hooks (measured, testdata/claude/2.1.358/settings). Its MCP servers: `claude mcp " +
			"add` writes the user's and a directory's into its state, and the next run connects both without a question, " +
			"one it can't read costing itself alone (measured, 2.1.358). The memories: " +
			"read from the 2.1.330 linux-x64 binary and measured against a stand-in: the directories (the " +
			"auto memory at <config>/projects/<project>/memory under CLAUDE_CONFIG_DIR and " +
			"CLAUDE_CODE_PROJECT_DIR_NAME, one per seat since a fresh launch holds no repository until " +
			toolname.CodeCheckout + ", ADR-0093, moved by autoMemoryDirectory, CLAUDE_COWORK_MEMORY_PATH_OVERRIDE " +
			"and CLAUDE_CODE_REMOTE_MEMORY_DIR as testdata/claudememorydir/measured.jsonl records; the agent " +
			"memories under the configuration, remote and start directories, measured the same way), the " +
			"index's `- [Title](file.md)` lines and the loader's 200 lines and 25,000 characters. Four " +
			"passes of its own: the selector (selectRelevantMemories), which runs where Anthropic's flag " +
			"tengu_moth_copse or CLAUDE_MEMORY_STORES is set, a request no result, per-model usage, cost " +
			"or session total counts; the dream pass (autoDream), which refuses every SDK entrypoint, and " +
			"-p always runs as sdk-cli (measured: no request with its flag seeded); and the post-turn " +
			"pass, which runs only with Anthropic's hosted memory server mounted, as only its hosted carrier " +
			"(CLAUDE_CODE_REMOTE, which the wrapper unsets) mounts it: with CLAUDE_CODE_POST_TURN_MEMORY " +
			"and its config set, a seat's own server named memory listing memory_write, with or without " +
			"the hosted server's x-mcp-server-id, was connected and the pass still found no write tool " +
			"(measured); an account's connectors are named claude.ai, never memory; and the memory " +
			"extraction, where Anthropic's flags tengu_passport_quail and tengu_slate_thimble are both set, " +
			"once a run has answered: its first request is in the result, the rest in the session's saved " +
			"totals alone (claudeEvents.runSpend), and none is a step (measured, 2.1.358: " +
			"testdata/claude/2.1.358/extraction). Either of the dream and post-turn passes " +
			"runs by itself, unmarked, if a later release opens it, since the script reads a release " +
			"past 2.1.330 as 2.1.330"},
	CodexName: {State: memoryOn, Name: "Codex", Root: func(p Paths) string { return p.Home },
		Scopes:    codexMemoryScopes,
		Formats:   map[string]string{codexConfigStored: executorkeep.CodexConfig.Name(), codexWorkConfigStored: executorkeep.CodexConfig.Name()},
		Layered:   map[string]layeredFile{codexConfigStored: codexKeptConfig, codexWorkConfigStored: codexWorkConfig},
		Composes:  Paths.codexSettings,
		SkillName: codexSkillName, Reserved: codexReserved, SkillsByPlace: true,
		Installs: skillInstalls(codexSkillsStored),
		Faults:   codexFaults,
		Pins: []memoryPin{{Setting: "features.memories", Value: "false", Layer: layerCLIFlag,
			Above: "a `-c` on the app-server's command line (codexPosture), the session-flags layer " +
				"(precedence 30), over the home's config.toml (user, 20) and a trusted repository's " +
				".codex/config.toml (project, 25), which may turn the feature on; only the legacy " +
				"managed_config.toml and its MDM form (40, 50) are above, the box image's and the device's, " +
				"never a checkout's (read, config/src/config_layer_source.rs:80-97 at rust-v0.171.0; the key, " +
				"features/src/lib.rs:1485)", Off: true},
			{Setting: "features.memory_tool", Value: "false", Layer: layerCLIFlag,
				Above: "beside features.memories on the same command line: its old name, a key of its own to Codex, " +
					"which applies both in name order, so this one last (read, features/src/legacy.rs:41 and " +
					"lib.rs:746-797 at rust-v0.171.0); only where a layer the launch read holds it, or one could " +
					"not be read, since Codex calls it deprecated to every session started with it (measured)", Off: true}},
		// The pipeline's two phases are model calls of their own.
		Background: backgroundOff,
		Off: "the store and its pipeline: memories/ is rebuilt by the pipeline from a database of rollouts and " +
			"a .git baseline the box does not carry, so carried files alone would be overwritten or orphaned",
		Loader: "AGENTS.md of the folder, or AGENTS.override.md in its place, whole at the start; each skill by its " +
			"name, its body on demand; agents/*.toml as the subagents it may start; rules/*.rules over every command; " +
			"config.toml with its MCP servers and, once a launch had Codex install them (codexPluginsBring), the " +
			"plugins it switches on; the hooks of hooks.json and config.toml, which every launch trusts " +
			"(codexHooksAsk); and of the directory a run starts in, its AGENTS.md or override, its skills and, once " +
			"the launch trusts it (codexStartAsked), its .codex, the whole of it as the home's (measured, 0.180.0)",
		WebMarks: []string{`"type":"web_search"`, `"type":"` + codexSpawnedWebEvent + `"`},
		Told: "What a Codex run writes in `~/.codex` is in the seat's later runs too: `AGENTS.md`, loaded whole into " +
			"every run, `skills/<name>/SKILL.md` (`~/.agents/skills` alike), `agents/*.toml`, `rules/*.rules`, " +
			"`hooks.json`, whose hooks run from the next run on, `config.toml`, a setting at a time, with the MCP " +
			"servers it adds and the plugins it installs, and a plugin of its own in `plugins/<name>`, listed in " +
			"`~/.agents/plugins/marketplace.json`. So are, where `~/workspace` is no checkout, its `AGENTS.md`, the skills " +
			"of its `.agents/skills` and the same in its `.codex`. Not Codex's copy of a plugin, its `memories/`, or a " +
			"setting that would decide how a run is started: its provider, sign-in or own tools.",
		Why: "the folder: every name Codex's program keeps there for itself is left out (read, each path joined to " +
			"codex_home at rust-v0.180.0, and what a home held after runs: testdata/codex/0.180.0/folder/home.json), and " +
			"a new home holding the rest gives the next run each (measured, 0.180.0: subagents, skills, instructions, " +
			"rules). Its skills: a directory at any depth with a SKILL.md, by its header's name, every one listed though " +
			"two share one, a linked directory once at its real place (measured); a `$name` in the text takes the first " +
			"of a name (read, ext/skills/src/selection.rs). A rules file it can't read costs every other (measured). " +
			"Its settings: one of config.toml that it can't read ends every start, which `codex features list` tells " +
			"beforehand, and what each takes from a run started as ours is was measured, one at a time, in the home and " +
			"in a start directory it trusts (codexSettingRefused, codexWorkOverrules). A plugin a run writes: the files " +
			"and its setting alone give the next run nothing until Codex is told to install it again, as each launch does " +
			"(measured, 0.180.0; codexPluginsBring). Not carried: the copy Codex runs a plugin from, which that makes anew; " +
			"memories/, regenerated by a background pipeline from a SQLite database of rollouts and a .git " +
			"baseline, so the files alone would be overwritten or orphaned (read, codex-rs memories/README.md at " +
			"rust-v0.171.0); features.memories and the pipeline's phases read from the 0.171.0 binary"},
	CopilotName: {State: memoryOn, Name: "GitHub Copilot CLI", Root: func(p Paths) string { return p.Home },
		Scopes:    copilotScopes,
		SkillName: copilotSkillName, SkillsByPlace: true,
		Faults: copilotFaults,
		Unswitched: "1.0.129 keeps no memory in the box: what it offers its model to save is its vendor's (measured, " +
			"testdata/copilot/1.0.129/memory/measured.txt), and only --no-custom-instructions would keep a file of its folders " +
			"from a run, which none passes",
		Background: backgroundNone,
		Loader: "of its folder copilot-instructions.md and instructions/**/*.instructions.md, whole at the start but for one " +
			"with an applyTo pattern, which comes with a file it matches; agents/**/*.md as the subagents it may start; each " +
			"skill by its name, its body on demand; the hooks of hooks/**/*.json and each extensions/<name>, which run from its " +
			"start; of `~/.agents/skills` the skills; and, started in the workspace, its AGENTS.md, CLAUDE.md and GEMINI.md, the " +
			"instructions, agents and skills of its .github, the rules, agents, commands and skills of its .claude and the " +
			"agents and skills of the home's .github (measured, 1.0.129)",
		WebMarks: []string{`"toolName":"web_fetch"`, `"toolName":"web_search"`, `"toolName":"semantic_code_search"`,
			`"toolName":"lexical_code_search"`},
		Told: "What a GitHub Copilot CLI run writes in `~/.copilot` is in the seat's later runs too: " +
			"`copilot-instructions.md`, loaded whole into every run, `skills/<name>/SKILL.md` (`~/.agents/skills` alike), " +
			"`agents/*.agent.md`, `hooks/*.json`, whose hooks run from the next run on, and `extensions/<name>/extension.mjs`. " +
			"So are, where `~/workspace` is no checkout, its `AGENTS.md` and the instructions, agents and skills of its " +
			"`.github`, which a run started in a checkout does not load. Not a setting, an MCP server or a plugin it adds.",
		Why: "the folder: every name Copilot's program keeps there for itself is left out (measured, each path it asked for " +
			"below it in runs, commands and a screen, and read: testdata/copilot/1.0.129/folder), and a new home holding the rest " +
			"gives the next run each. Its skills: a directory with a SKILL.md at any depth, by the header's name, one for two " +
			"whose names differ in case alone. Its web tools: every agent's call is on the run's stream (measured, 1.0.129)",
		Vendor: &vendorMemory{
			Pins: []memoryPin{{Setting: "--enable-memory", Value: "", Layer: layerCLIFlag,
				Above: "the flag the run's script adds to its command line (copilotScript), which outranks a saved " +
					"\"memory\": false (measured, testdata/copilot/1.0.129/memory/measured.txt), so it is left off " +
					"where the user's settings.json sets memory false (copilotMemoryOff), the one tier that sets it; " +
					"above it only GitHub's own, the account's choice and its enterprise's, organization's and " +
					"repository's policies (read, GitHub's manage-for-yourself page)"}},
			ByGitHubRepository: true,
			OffWhen:            []string{"COPILOT_PROVIDER_BASE_URL"},
			OffModel:           copilotProvidersFileModel,
			Loader: "the preferences GitHub serves for the signed-in account at the session's start, in a " +
				"message of their own under <memories> ahead of the brief, store_memory's and vote_memory's " +
				"instructions in its system prompt; GitHub decides which and how many",
			Told:  copilotMemoryTold,
			Tools: []string{"store_memory", "vote_memory"},
			Kept: "What GitHub Copilot CLI saves with its memory tool is on GitHub, not here: the account its run signs " +
				"in as reads and deletes it at github.com/settings/copilot/memory.",
			Why: "--enable-memory offers store_memory and vote_memory, which call GitHub's Copilot API " +
				"(api.githubcopilot.com/agents/swe/internal/memory/v0) with the run's GitHub token itself; the model " +
				"picks each memory's scope, and \"repository\" is offered only in a session started inside a " +
				"github.com checkout (its origin's, else its only remote's), as a run does whose first checkout is " +
				"one or, push mirrored there, is read as one by Copilot's own process alone (copilotmirror.go), never " +
				"above one, its shell in a clone or not; a later session's prompt carries what GitHub served; no model call of its " +
				"own; `memory` is a user setting alone, refused at `config --repo` and `--local` and ignored there; " +
				"an entry setting COPILOT_PROVIDER_BASE_URL is offered no memory tool, signed in to GitHub or not, " +
				"nor is a run naming no model beside COPILOT_PROVIDERS_CONFIG; a model named, a providers file's " +
				"`<provider>/<id>` included, is offered both and recalls what GitHub serves, though there " +
				"store_memory fails without the Copilot token a GitHub-hosted model's run holds (measured, " +
				"testdata/copilot/1.0.129/memory/measured.txt); who sees and deletes a memory and its expiry " +
				"(read, docs.github.com/en/copilot/concepts/agents/copilot-memory)",
		}},
	GrokName: {State: memoryOn, Name: "Grok Build", Root: Paths.grokMemoryDir,
		Scopes: []memoryScope{{Dir: "global", Kind: executorkeep.FileMemory},
			{Dir: "workspaces", Kind: executorkeep.FileMemory, Key: byRealpath(grokWorkspaceKey)}},
		// The box home: Grok runs there (grokScript), outside any repository.
		StartsIn: func(p Paths) string { return p.Home },
		HomeOff:  grokTempCell,
		// What Grok keeps beside each scope's topics/ and observations/_inbox/:
		// the index it rebuilds from topics/ at every start, its database of
		// capture jobs and sessions, its search index and the notes Dream archived.
		Never: []string{".grok/memory-v2/*/MEMORY.md", ".grok/memory-v2/workspaces/*/MEMORY.md",
			".grok/memory-v2/**/*.sqlite*", ".grok/memory-v2/*/archive", ".grok/memory-v2/workspaces/*/archive"},
		// What capture writes: Grok loads topics/ (its MEMORY.md lists them)
		// and never an observation, which the main request names as a place
		// alone; a full set gives an observation's room to a topic.
		Unloaded: []string{".grok/memory-v2/global/observations", ".grok/memory-v2/workspaces/*/observations"},
		Pins: []memoryPin{
			// Written only where the box's own settings set no memory key
			// (grokMergeConfig), so a person's setting either way stands.
			{Setting: "memory_v2.enabled", Value: "true", Layer: layerSettingsFile, Above: "the person's own, " +
				"left standing: written only where neither the box's config.toml nor a managed_config.toml " +
				"sets a memory key (grokMemoryUnset); above the file GROK_MEMORY, --no-memory, which no run " +
				"passes, and a requirements.toml, each the seat's environment's, the box image's or the " +
				"organization's, never a checkout's (a project .grok/config.toml sets no memory key); the " +
				"remote managed setting below it (read, the 2.0.15 user guide's priority order; measured on " +
				"2.0.15: the file's [memory_v2] or [memory] false keeps memory off, GROK_MEMORY=0 over its true)"},
			// Capture waits for the turn's end, so without the flag a capture
			// slower than the exit is cancelled and saves nothing (measured).
			{Setting: "--memory-flush", Value: "", Layer: layerCLIFlag, Above: "the run's own command line " +
				"(grokScript); no setting turns the wait off (read, the 2.0.15 user guide)"},
		},
		// Capture, after every turn, is counted: each attempt answered is a usage
		// line of the daemon logs (measured); one cancelled or timed out is a
		// request left unanswered, which the logs' reader marks. Dream was never
		// seen to run, so its requests are not shown counted, and a run whose
		// Dream started is marked cut.
		Background: backgroundUncounted,
		CountedBy:  "grokDaemonUsage: the run's daemon log lines, every capture attempt's among them",
		MarkedBy: "grokEvents.spendGap: a run whose Dream claimed notes in a scope's database " +
			"(grokMemoryWritten), Dream's requests never measured",
		Loader: "each scope's MEMORY.md, the index of its topics' titles and paths Grok rebuilds at the " +
			"session's start, up to 8 KiB a scope, once per session; a topic when the model reads it; no " +
			"observation",
		WebMarks: []string{`"toolName":"web_search"`},
		Why: "measured on 2.0.15 in a home outside any repository against a stand-in " +
			"(testdata/grok/2.0.15/memory/measured.txt): memory on by config.toml's [memory_v2] or [memory] " +
			"enabled or GROK_MEMORY, the variable over the file and memory_v2 over memory, off with none; " +
			"memory-v2 under ~/.grok, scopes global/ and workspaces/<key>/ " +
			"(testdata/grok/2.0.15/key/measured.txt), each topics/*.md written by the model's own file tools, " +
			"whose main request names both places and what goes in each, and observations/_inbox/*.md by " +
			"capture, a record_observations request after every turn, one whose model wrote nothing too, " +
			"whose every answered attempt the daemon logs as a usage line (4 requests, 4 lines), tried twice " +
			"at 120 s each, and cancelled where the run exits or is interrupted before it answers unless " +
			"--memory-flush waits; MEMORY.md rebuilt from topics/ at the start; no Dream in a session over " +
			"120 notes 40 days old, nor from /dream as a headless prompt or [memory_v2] dream keys in " +
			"config.toml, so whether the daemon logs count Dream is unmeasured and a run whose Dream started " +
			"is marked cut; memory off where it starts at or under /tmp, /var/tmp or TMPDIR, a link into one " +
			"too; its web tool's name; read, the database's tables (testdata/grok/2.0.15/memory/schema.sql), " +
			"Auto-Dream's switch a remote key alone (the binary) and the index's 8 KiB (the user guide)"},
	HermesName: {State: memoryOn, Name: "Hermes Agent", Root: Paths.HermesHome,
		Scopes: []memoryScope{{Dir: "memories", Kind: executorkeep.FileMemory},
			{Dir: hermesSkillsDir, Kind: executorkeep.FileSkill, Shared: true}},
		Formats: map[string]string{"memories/MEMORY.md": executorkeep.HermesMemoryEntries.Name(),
			"memories/USER.md":               executorkeep.HermesMemoryEntries.Name(),
			hermesSkillsDir + "/.usage.json": executorkeep.HermesSkillUsage.Name()},
		// Its own state beside the memory and skills is hidden (.bundled_manifest,
		// .hub/, .locks/, the ledger, the .mem_ writes' temporary files); the rest
		// is what its skill scanner skips (agent/skill_utils.py:28 at v0.23.3), its
		// locks and its drift backups (memory_tool_store.py:735).
		Never: []string{".hermes/**/.*", ".hermes/**/*.lock", ".hermes/**/*.bak.*", ".hermes/**/node_modules",
			".hermes/**/venv", ".hermes/**/site-packages", ".hermes/**/__pycache__"},
		Carried: hermesCuratorCarried(),
		// Hermes lists no skill under .archive/ (agent/skill_utils.py:28-29 at v0.23.3).
		Unloaded: []string{".hermes/" + hermesSkillsDir + "/.archive"},
		StateFiles: []string{".hermes/" + hermesSkillsDir + "/.curator_state",
			".hermes/" + hermesSkillsDir + "/.curator_suppressed", ".hermes/" + hermesSkillsDir + "/.usage.json"},
		Others: hermesOthers, Fetched: hermesFetched, SkillName: executorkeep.HermesSkillName, Installs: skillInstalls(hermesSkillsDir),
		Unswitched: "0.23.3's two stores and its curator are on by its own default (memory_tool.py:306-309, " +
			"curator.py:105-106, read), and a box's config.yaml may turn one off as a person's own would; its " +
			"memory and skill reviews are off on every finite turn, the run's `chat --query-file` (" +
			"background_review.py:310-314, read; measured: no review request at either interval set to 1), " +
			"though one may follow a turn Hermes opens itself (measured), " +
			"and its curator's pass only in a gateway an hour old, which every run's end stops (gateway/run.py:" +
			"4419,4450), so a run shorter than that never curates; both run once the run's background work " +
			"outlives its turn (#2806, \"Background work outlives the turn\")",
		// The curator's consolidation forks an agent in the gateway, whose every
		// request the plugin records, and one the run's end cuts off is marked
		// unanswered ([hermesRecordLines]; inferred, not measured); its pass with
		// consolidation off makes none.
		Background: backgroundCounted,
		CountedBy: "the run's plugin record, a line for every request the gateway makes, the curator's " +
			"included (hermesRecordLines; measured on 0.23.3: a forced pass's one request in the run's figure)",
		Loader: "MEMORY.md and USER.md whole, frozen into its own prompt at the session's start and shown " +
			"against 2,200 and 1,375 characters, the caps its writes are held to (an over-cap file loads " +
			"whole); its own skills as every skill in its home",
		Tools: []string{"memory", "skill_manage", "skills_list", "skill_view"},
		WebMarks: []string{`"name": "web_search"`, `"name": "web_extract"`, `"name": "x_search"`,
			`"name": "browser_`},
		Why: "measured on 0.23.3: ~/.hermes/memories/MEMORY.md and USER.md, entries joined by \\n§\\n, the " +
			"memory tool's writes landing under the box's launch, the frozen snapshot's two caps, its " +
			"skill_manage writing skills/<name>/SKILL.md beside the bundled ones its start syncs " +
			"(.bundled_manifest), which skills_list and skill_view read, and its tools' names, the web's among " +
			"them (testdata/hermes/0.23.3/plans/measured.txt); read " +
			"at v0.23.3: the reader (tools/memory_tool_store.py:26,248,702-704), its curator's state " +
			"(skills/.curator_state, .curator_suppressed, .archive/, and .usage.json, whose created_by: agent " +
			"opts a skill into curation, no proof of who wrote it: tools/skill_usage.py:290) and its pass, from the gateway's housekeeping every " +
			"60th tick of 60 s (gateway/run.py:4419,4450), deterministic unless curator.consolidate forks a " +
			"model (agent/curator.py:920-928)"},
	KimiName: {State: memoryNone,
		Background: backgroundNone,
		Why: "2.7.2 offers no memory tool (measured, testdata/kimi/2.7.2/plans) and its bundle holds no " +
			"MEMORY.md (read)"},
	MuseName: {State: memoryOn, Name: "Muse Code", Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: museMemoryDir + "/personal", Kind: executorkeep.FileMemory},
			{Dir: museMemoryDir + "/projects", Kind: executorkeep.FileMemory, Key: byRealpath(museProjectKey)},
			{Dir: sandbox.WorkspaceSubdir + "/.agents/memory", Kind: executorkeep.FileMemory, WorkspaceRepo: true}},
		Formats: map[string]string{museMemoryDir + "/personal/MEMORY.md": executorkeep.MuseMemoryIndex.Name(),
			museMemoryDir + "/projects/" + memoryKeyToken + "/MEMORY.md": executorkeep.MuseMemoryIndex.Name(),
			sandbox.WorkspaceSubdir + "/.agents/memory/MEMORY.md":        executorkeep.MuseMemoryIndex.Name()},
		// Its write lock, .muse-memory.lock, beside each scope's notes.
		Never: []string{"**/*.lock"},
		Unswitched: "1.4.25 has none: settings.json's memory key holds only destinations{project} (read, the " +
			"binary), `\"memory\": false` there is refused, -c memory.enabled and --no-memory are unknown " +
			"flags, and its memory tools are offered under each (measured)",
		Background: backgroundNone,
		Loader: "each scope's MEMORY.md, cut at 512 lines or about 64 KB, and the names of at most 256 of its " +
			"other notes, in its prompt at the session's start; a note's body when the model reads it",
		Tools:    []string{"read_memory", "add_memory", "edit_memory"},
		WebMarks: []string{`"tool_name":"web_fetch"`, `"tool_name":"web_search"`},
		Why: "measured on 1.4.25: read_memory, add_memory and edit_memory over three scopes, personal " +
			"(~/.local/share/muse/memory/personal), personal_project (projects/<key>, keyed by the realpath " +
			"of its working directory: testdata/muse/1.4.25/key/measured.txt) and project (.agents/memory " +
			"under the working directory, <home>/workspace: in a checkout, or a workspace that is one, " +
			"that repository's, which stays with it, uncarried), each a hand-kept " +
			"MEMORY.md (a hand delete keeps its line) beside .md notes and a .muse-memory.lock; the " +
			"snapshot's bounds; no background call; and its web tools' names (testdata/muse/1.4.25/" +
			"tools.stream.jsonl's shape, req tools web_fetch and web_search)"},
	OpenCodeName: {State: memoryOn, Name: "OpenCode", Root: func(p Paths) string { return p.Home },
		Scopes:    openCodeScopes,
		LaidFirst: true, // its launch asks it what rules and plugins it brings ([openCodeAsked])
		SkillName: openCodeSkillName, Reserved: openCodeReserved, SkillsByPlace: true,
		Formats: openCodeOfSettings(executorkeep.OpenCodeSettings.Name()), Layered: openCodeOfSettings(openCodeSettingsFile),
		// A person's own of one project ([openCodeProjects]): a setting of it is judged by no launch that isn't in that one.
		Never:  []string{openCodeProjects + "/*/opencode.json", openCodeProjects + "/*/opencode.jsonc"},
		Faults: openCodeFaults,
		Unswitched: "2.3.2 and 2.7.0 offer no memory tool (measured, testdata/opencode/2.3.2/plans/measured.txt), but behind " +
			"2.7.0's flag `home_memory`, which nothing but a settings file of a person's or of the seat's sets",
		Background: backgroundCounted,
		CountedBy: "the plugin crewlet.sessions' lines of what a session beside the run spent, that of 2.7.0's daily " +
			"tidy-up of its memory among them (openCodeRunUsage, opencodepass.go); 2.3.2 makes no such call",
		Loader: "AGENTS.md of the global folder, or ~/.claude/CLAUDE.md where there is none, and of the directory a run " +
			"starts in and of the home above it, or CLAUDE.md where one has none, whole at the start; each skill by its " +
			"name, its body on demand; agents/*.md as the subagents it may start, build.md over the agent a run is; " +
			"commands and themes by name; every plugin of plugins/, whose code runs in OpenCode's server from its start; " +
			"all of it but the instructions of each of the three folders alike; and the settings of each, of the home and of " +
			"the directory a run starts in, one file over another (measured, 2.3.2 and 2.7.0)",
		WebMarks: []string{`"tool":"websearch"`, `"tool":"webfetch"`, `"tool":"fetch"`},
		WebSeen:  Paths.OpenCodeWebUsed, // a subagent's calls are in no line of the stream (measured, both)
		Told: "What an OpenCode run writes in `~/.config/opencode` or `~/.opencode` is in the seat's later runs too: " +
			"`AGENTS.md` (the first's), loaded whole into every run, `skills/<name>/SKILL.md` (`~/.agents/skills` and " +
			"`~/.claude/skills` alike), `agents/*.md`, `commands/*.md`, `plugins/*.ts` and `opencode.json`, a setting at a " +
			"time. So are, where `~/workspace` is no checkout, its `AGENTS.md` and `opencode.json` and the same in its " +
			"`.opencode`. Not a setting, a plugin or an agent file that would stop a run, take its own tools or decide how " +
			"its model is reached.",
		Why: "the folders: every name OpenCode's program keeps there for itself is left out (read, each path joined to its " +
			"configuration directories at v2.3.2 and v2.7.0, and what a home held after runs: " +
			"testdata/opencode/2.7.0/folder), and a new home holding the rest gives the next run each (measured, both). " +
			"Its skills: a directory with a SKILL.md, at most six deep, by the directory's name, one of a folder read " +
			"later over an earlier one's. A plugin is loaded by where it lies, its packages not fetched. Of its settings " +
			"OpenCode drops one it can't read alone, and which would stop a run or take something from it is measured, each " +
			"by itself beneath a run's own configuration (opencodekeptsettings.go; both)"},
	PiName: {State: memoryNone,
		Background: backgroundNone,
		Why:        "1.6.0 offers read, bash, edit and write only (measured, testdata/pi/1.6.0/plans)"},
	QwenCodeName: {State: memoryOn, Name: "Qwen Code", Root: func(p Paths) string { return p.Home },
		Scopes: slices.Concat([]memoryScope{{Dir: qwenMemoryDir + "/memories", Kind: executorkeep.FileMemory},
			{Dir: qwenProjects, Kind: executorkeep.FileMemory, Key: qwenProjectKey},
			// A file: its lock, user-memory-consolidation.lock, lies beside it.
			{Dir: qwenUserMeta, Kind: executorkeep.FileMemory, File: true},
			// Crewlet's own: what the seat's dreams were handed.
			{Dir: qwenDreamFile, Kind: executorkeep.FileMemory, File: true},
			// Team memory's notes and local memory's, a seat's own only where the
			// workspace is no repository, and local memory's state beside them: its
			// dream's, and the notes' digests at the last one.
			{Dir: qwenTeamNotes, Kind: executorkeep.FileMemory, WorkspaceRepo: true},
			{Dir: qwenLocalNotes, Kind: executorkeep.FileMemory, WorkspaceRepo: true},
			{Dir: qwenLocalMeta, Kind: executorkeep.FileMemory, File: true, WorkspaceRepo: true},
			{Dir: qwenLocalBaseline, Kind: executorkeep.FileMemory, File: true, WorkspaceRepo: true}},
			qwenFolderScopes),
		// The release keys the project scope ([qwenProjectKey]), and where the run
		// kept it elsewhere the take finds it there ([qwenStatedProjects]).
		Reads:       &memoryReads{Version: QwenCode{}.VersionCommand()},
		Stated:      qwenStatedProjects,
		StatedScope: qwenProjects,
		Move: &memoryMove{Name: qwenMemoryBase, Value: qwenMovedMemory,
			Scopes: map[string]string{qwenMemoryDir + "/memories": qwenMovedMemory + "/memories",
				qwenProjects: qwenMovedMemory + "/projects", qwenUserMeta: qwenMovedMemory + "/user-memory-meta.json"}},
		Ruled: qwenKeyRuled,
		Formats: map[string]string{qwenMemoryDir + "/memories/MEMORY.md": executorkeep.QwenMemoryIndex.Name(),
			qwenProjects + "/" + memoryKeyToken + "/memory/MEMORY.md": executorkeep.QwenMemoryIndex.Name(),
			qwenProjects + "/" + memoryKeyToken + "/meta.json":        executorkeep.QwenMemoryMeta.Name(),
			qwenUserMeta:                  executorkeep.QwenMemoryMeta.Name(),
			qwenTeamNotes + "/MEMORY.md":  executorkeep.QwenMemoryIndex.Name(),
			qwenLocalNotes + "/MEMORY.md": executorkeep.QwenMemoryIndex.Name(),
			qwenLocalMeta:                 executorkeep.QwenMemoryMeta.Name(),
			qwenWorkCurator:               executorkeep.QwenSkillCurator.Name(),
			qwenSettingsStored:            executorkeep.QwenSettings.Name(),
			qwenWorkSettingsStored:        executorkeep.QwenSettings.Name(),
			qwenSwitchesStored:            executorkeep.QwenExtensionState.Name(),
			qwenPreferencesStored:         executorkeep.QwenExtensionState.Name(),
			qwenDeclaredStored:            executorkeep.QwenWorkExtensions.Name(),
			claudeWorkServersStored:       executorkeep.ClaudeServers.Name()},
		Layered: map[string]layeredFile{qwenSettingsStored: qwenSettingsFile, qwenWorkSettingsStored: qwenWorkSettingsFile,
			claudeWorkServersStored: claudeServersFile, qwenSwitchesStored: qwenSwitchesFile,
			qwenPreferencesStored: qwenPreferencesFile, qwenDeclaredStored: qwenDeclaredFile},
		Rivals:    qwenRivals,
		SkillName: qwenListedName, Reserved: qwenReserved, SkillsByPlace: true,
		// The extractor's cursor, the dreams' locks and their deletion manifest
		// stay. THE CURSOR GOES AT EVERY LAUNCH AND NO TURN IS EXTRACTED TWICE FOR
		// IT (read off 0.28.4's packages/core/src/memory): it only tells a run with
		// no new user message to skip its extraction (extract.ts,
		// hasNewUserMessages), and every launch brings one; the extractor is handed
		// the session's newest entries either way (client.ts, captureCacheSafeParams).
		// A lock is one process's; .dream-operations.json one dream's, removed as
		// each starts (read, 0.30.9's runDreamByAgent).
		Never: []string{qwenProjects + "/*/extract-cursor.json", qwenMemoryDir + "/**/consolidation.lock",
			qwenMemoryDir + "/**/.dream-operations.json", qwenLocalNotes + "/.dream-operations.json"},
		// The dreams' state travels, never loaded, as do the curator's record of its skills
		// and those it archived: meta.json, when the dream and 0.30.9's capacity dream last
		// ran and the capacity batch pending (lastCapacityDream), and user-memory-meta.json
		// ([qwenUserMeta]), so a fresh box does not dream again within 24 hours. Two boxes'
		// takes of one are the rule, so each merges by field against its base
		// ([executorkeep.QwenMemoryMeta]): a field one box changed is its; where both did,
		// the later of each, or of the updatedAt, and dirtyMutations keeps every note neither
		// box's dream reviewed. dream-baseline.json travels whole, the notes' digests at
		// 0.30.9's last dream, so the next reads what changed since (read, scheduleDream,
		// prepareDreamBaseline). Of two at once the first applied's stands beside the later's
		// meta.json, and the next reads some notes again, as in a new direct box those that
		// name the home ([Paths.laid]).
		Unloaded: []string{qwenProjects + "/*/meta.json", qwenProjects + "/*/dream-baseline.json",
			qwenUserMeta, qwenDreamFile, qwenLocalMeta, qwenLocalBaseline, qwenWorkCurator, qwenWorkArchived},
		StateFiles: []string{qwenProjects + "/*/meta.json", qwenProjects + "/*/dream-baseline.json",
			qwenUserMeta, qwenDreamFile, qwenLocalMeta, qwenLocalBaseline, qwenWorkCurator},
		// Memory off where the box's path is too long to key ([qwenMemoryFits]);
		// the dream and the skill review are Crewlet's defaults, below the home's
		// and the workspace's settings ([qwenDefaults]). Structured recall, team
		// memory and local memory are Qwen Code's to have off and a person's to
		// turn on: nothing is pinned.
		Pins: []memoryPin{
			{Setting: "memory.enableManagedAutoMemory", Value: "true", Layer: layerSettingsFile, Above: qwenSystemAbove},
			{Setting: "memory.enableManagedAutoDream", Value: "true", Layer: layerDefaults, Above: qwenDefaultsAbove},
			{Setting: "memory.enableAutoSkill", Value: "true", Layer: layerDefaults, Above: qwenDefaultsAbove},
			{Setting: "memory.autoSkillConfirm", Value: "false", Layer: layerDefaults, Above: qwenDefaultsAbove},
		},
		// Extraction, recall, the dream and the skill review are model calls of
		// their own, each counted by its usage file with the turn's once the
		// helper waits its memory agents out (qwen_helper.mjs, memorySettle).
		Background: backgroundCounted,
		CountedBy: "the run's line of ~/.qwen/usage_record.jsonl (qwenUsageBefore, markTotal); a memory request the " +
			"run's end cuts off is marked interrupted (qwenEvents.unanswered), and a rewrite of a note for structured " +
			"recall, which no lifecycle tells of, by the helper (qwen_helper.mjs, memorySettle)",
		Loader: "each root's MEMORY.md, its first 200 lines of 150 characters or 25,000 in all, in its prompt at the " +
			"session's start; a note's body as recall picks it, its candidates including the notes in the " +
			"working directory's own .qwen/memory, local memory's, whether it is on or off (measured); team memory's " +
			"MEMORY.md where that is on; its skills listed by name and description; and of ~/.qwen and the directory a " +
			"run starts in, QWEN.md, AGENTS.md and rules/ whole at the start, but a rule with `paths:` once a file it " +
			"names is read, agents/ and commands/ by name, and what settings.json has it load (measured, 0.28.4 and " +
			"0.35.1); and the home's own QWEN.md and AGENTS.md, unless that directory is a repository's (measured, 0.28.4 " +
			"and 0.36.0)",
		// Offered under structured recall alone, once no note is left to rewrite.
		Tools:    []string{"manage_memory", "search_memory"},
		WebMarks: []string{`"toolName":"web_fetch"`, `"toolName":"web_search"`},
		Told: "What a Qwen Code run writes in `~/.qwen` is in the seat's later runs too: `QWEN.md` and `AGENTS.md`, " +
			"loaded whole into every run, `rules/*.md`, `skills/<name>/SKILL.md` (`~/.agents/skills` alike), " +
			"`agents/*.md`, `commands/*.md` and `settings.json`, a setting at a time. So are `QWEN.md` and `AGENTS.md` in " +
			"`~` and in a `~/workspace` that is no checkout, with its `.mcp.json`, its `.qwen` and the skills of its " +
			"`.agents/skills`. So is an extension, one from elsewhere installed anew in each new box. Not a setting that would " +
			"decide how a run is started, its model, sign-in or own tools.",
		Why: "the folder: every name Qwen Code's program keeps there for itself is left out (read, each path joined to " +
			"its home in 0.35.1's source and 0.28.4's bundle, and what a home held after runs: " +
			"testdata/qwen/0.35.1/folder/home.json), and a new home holding the rest gives the next run each (measured on " +
			"both: instructions, rules, skills, subagents, commands). Of one name ~/.qwen/skills goes before " +
			"~/.agents/skills, the start directory's before the home's, and a link to one in another folder adds none; " +
			"none of these files can end a start, whatever it holds, but settings.json, one value of which that Qwen Code " +
			"can't take ends every one, so that it is asked about them at a take and at a launch (qwenkeptsettings.go; " +
			"measured on both), and of the extensions a switch of another shape, a link to nothing and two of one name (on " +
			"0.28.4 only of two cases), which no run is given (qwenextensions.go; the same). Its memory, measured on " +
			"0.28.4: managed memory under QWEN_CODE_MEMORY_BASE_DIR (s0-qwen18, the run's ~/.qwen-memory), a user root " +
			"memories/ and each project's projects/<key>/memory/, keyed by " +
			"the realpath of its working directory under QWEN_CODE_MEMORY_PROJECT_SCOPE=workspace " +
			"(s0-qwen16: honored) by its release's rule, sanitized to 0.29.3 and cut and hashed from 0.29.4 " +
			"(read in every stable release's bundle to 0.30.9; measured on 0.28.4, 0.29.3, 0.29.4 and 0.30.9, " +
			"testdata/qwen/<release>/key/measured.txt), a realpath past 255 UTF-16 units keying no directory " +
			"on 0.28.4 and failing the session whole on 0.30.9; notes under user, feedback, project and " +
			"reference beside a MEMORY.md the runtime rebuilds from them after any note is written, the " +
			"model's own write_file as its prompt says or the extractor's; save_memory registered nowhere, " +
			"manage_memory and search_memory offered only under structured recall; team memory's notes in " +
			".qwen/team-memory at the root of the repository holding the working directory, else in the working " +
			"directory; and the project's notes kept where the row carries them, the seat's restored ones " +
			"read, unless QWEN_CODE_MEMORY_LOCAL moves them into the working directory's .qwen/memory " +
			"(testdata/qwen/0.28.4/memory/measured.txt), its dream's state then in .qwen/meta.json and " +
			".qwen/dream-baseline.json there (measured on 0.28.4 and 0.31.0, testdata/qwen/<release>/memory/places.json); " +
			"extraction counted by the usage file and no other " +
			"side call under the run's tier (s0-qwen19); the dream and the skill review each starting as the " +
			"turn ends, cut off by its close unless waited for, then counted by the usage file, the review " +
			"writing .qwen/skills/auto-skill-<name>/SKILL.md under the working directory, unconfirmed, after 20 " +
			"tool calls, the dream after five sessions since its last, or on 0.30.9 fewer where its notes need " +
			"compacting (its capacity dream), each measured on 0.30.9 too " +
			"(testdata/qwen/<release>/dream/measured.json), and over sessions other boxes wrote on 0.31.0 " +
			"(dream/earlier.json); " +
			"the defaults tier under the home's and the workspace's (the same); read from both bundles: " +
			"enableManagedAutoDream defaulting on, enableAutoSkill off and autoSkillConfirm on " +
			"(DEFAULT_QWEN_MEMORY_SETTINGS), the skill name its frontmatter's (parseSkillContent), the loader's " +
			"bounds; its web tools' names read there (s0-qwen20) as its stream names a tool (_meta.toolName, " +
			"testdata/qwen/0.28.4/stream-cap.jsonl)"},
}

// neverCarried reports whether rel, a path under the box's home, is one of
// row's Never or lies under one, a path of row's Carried excepted, a record
// of a hold of a skill ([skillRecord]) or under one, or lies under the
// executor's own directory.
func (row memoryStore) neverCarried(rel string) bool {
	names := strings.Split(rel, "/")
	if names[0] == workDirName || slices.ContainsFunc(names, skillRecord) {
		return true
	}
	for k := 1; k <= len(names); k++ {
		if slices.Contains(row.Carried, strings.Join(names[:k], "/")) {
			continue
		}
		for _, never := range row.Never {
			if globMatch(strings.Split(never, "/"), names[:k]) {
				return true
			}
		}
	}
	return false
}

// MemoryMember is a member of a seat's executor chain as its memory is kept:
// its runner, the directory its cell's boxes keep their homes at or under
// ([sandbox.Manager.BoxHome]), and the TMPDIR its runs' environment sets, each
// "" where not known before a launch (a box's own TMPDIR lies beside its home).
type MemoryMember struct {
	Runner  string
	Home    string
	TempDir string
}

// MemoryNotes is the note the seat's prompt carries for its executor chain's
// members, in chain order: each carrying runner's Told, once, however often
// the chain names it ([prompts.SeatMemory.Note]).
func MemoryNotes(members []MemoryMember) string {
	return memoryNotes(harnessMemory, members)
}

// memoryFoldersTold ends the notes of a chain that keeps a harness's folder ([memoryStore.keepsFolder]): what
// holds of each such folder alike.
const memoryFoldersTold = "Any other text file up to 1 MiB in such a folder is kept too: not a secret, whose file may go " +
	"with it, or what a program fetched there (`node_modules`)."

// memoryNotes is [MemoryNotes] over rows.
func memoryNotes(rows map[string]memoryStore, members []MemoryMember) string {
	var notes []string
	seen, folder := map[string]bool{}, false
	for _, m := range members {
		row, ok := rows[m.Runner]
		if !ok || seen[m.Runner] || !row.keptAt(m) || row.Told == "" {
			continue
		}
		seen[m.Runner], folder = true, folder || row.keepsFolder()
		notes = append(notes, row.Told)
	}
	if folder {
		notes = append(notes, memoryFoldersTold)
	}
	return strings.Join(notes, "\n")
}

// MemoryElsewhere is the note the seat's prompt carries for its executor
// chain's runners whose memory their vendor keeps, in chain order and once
// each: where it lives and who can see and delete it, which is nobody through
// the company ([prompts.SeatMemory.Elsewhere]).
func MemoryElsewhere(runners []string) string {
	return memoryElsewhere(harnessMemory, runners)
}

// OffersVendorMemory reports whether a run of runner whose environment is env,
// handed model, is offered the memory its vendor keeps: one it has, none of
// whose OffWhen variables env sets and whose OffModel, if any, does not refuse
// model. The chain's runners the engine hands [MemoryElsewhere] are those it
// reports true for.
func OffersVendorMemory(runner string, env map[string]string, model string) bool {
	v := harnessMemory[runner].Vendor
	if v == nil || (v.OffModel != nil && v.OffModel(model, env)) {
		return false
	}
	return !slices.ContainsFunc(v.OffWhen, func(name string) bool { _, set := env[name]; return set })
}

// VendorMemoryKept is each of runners' Kept, in order and once each: where
// the vendor of each whose memory is its vendor's keeps it, for a person
// reading the seat's harness memory. The runners the engine hands it are
// those [OffersVendorMemory] reports true for, as [MemoryElsewhere]'s are.
func VendorMemoryKept(runners []string) []string {
	var kept []string
	for _, runner := range runners {
		if v := harnessMemory[runner].Vendor; v != nil && !slices.Contains(kept, v.Kept) {
			kept = append(kept, v.Kept)
		}
	}
	return kept
}

// memoryElsewhere is [MemoryElsewhere] over rows.
func memoryElsewhere(rows map[string]memoryStore, runners []string) string {
	var notes []string
	for _, runner := range runners {
		if v := rows[runner].Vendor; v != nil && !slices.Contains(notes, v.Told) {
			notes = append(notes, v.Told)
		}
	}
	return strings.Join(notes, "\n")
}

// MemoryKeepers is how the seat's executor chain keeps its memory: the Name
// of each member's runner whose memory travels with the seat in its cell, in
// chain order and once each; whether a member of another harness keeps none;
// and whether a keeper's harness keeps none in another member's cell
// ([prompts.SeatMemory]).
func MemoryKeepers(members []MemoryMember) (keepers []string, unkept, unkeptCell bool) {
	return memoryKeepers(harnessMemory, members)
}

// memoryKeepers is [MemoryKeepers] over rows.
func memoryKeepers(rows map[string]memoryStore, members []MemoryMember) (keepers []string, unkept,
	unkeptCell bool) {
	seen := map[string]bool{}
	var off []string
	for _, m := range members {
		row, ok := rows[m.Runner]
		switch {
		case !ok || !row.keptAt(m):
			off = append(off, m.Runner)
		case !seen[m.Runner]:
			seen[m.Runner] = true
			keepers = append(keepers, row.Name)
		}
	}
	for _, runner := range off {
		if seen[runner] {
			unkeptCell = true
		} else {
			unkept = true
		}
	}
	return keepers, unkept, unkeptCell
}

// keptAt reports whether the store is on in a box of m's: on, and not kept
// off there by its harness ([memoryStore.HomeOff]).
func (row memoryStore) keptAt(m MemoryMember) bool {
	return row.State == memoryOn && (row.HomeOff == nil || !row.HomeOff(m))
}

// keepsFolder reports whether the seat keeps a folder of the harness's own, with files of any name a run
// writes there ([memoryScope.Folder]).
func (row memoryStore) keepsFolder() bool {
	return slices.ContainsFunc(row.Scopes, func(s memoryScope) bool {
		return s.Folder != nil && s.Kind == executorkeep.FileConfig
	})
}

// globMatch reports whether glob, name by name, matches names whole: `**`
// any run of names, none included, every other name as [path.Match] has it.
func globMatch(glob, names []string) bool {
	switch {
	case len(glob) == 0:
		return len(names) == 0
	case glob[0] == "**":
		for i := range len(names) + 1 {
			if globMatch(glob[1:], names[i:]) {
				return true
			}
		}
		return false
	case len(names) == 0:
		return false
	}
	ok, _ := path.Match(glob[0], names[0])
	return ok && globMatch(glob[1:], names[1:])
}

// memoryOf is runner's row, and whether its memory is on and carried.
func memoryOf(runner string) (memoryStore, bool) {
	row, ok := harnessMemory[runner]
	return row, ok && row.State == memoryOn
}

// CarriesMemory reports whether runner's own memory is on in its box and
// travels with the seat, so its launch is handed the seat's stored set.
func CarriesMemory(runner string) bool {
	_, on := memoryOf(runner)
	return on
}

// RemembersByGitHubRepository reports whether runner is offered the memory
// GitHub keeps for the repository a run starts in, so its launch reads where
// the run's repositories are mirrored there ([sandbox.RunRequest.GitHubMirrors]).
func RemembersByGitHubRepository(runner string) bool {
	v := harnessMemory[runner].Vendor
	return v != nil && v.ByGitHubRepository
}

// formatOf is the format a file of row is merged by, the whole file where
// the row names none: a path of Formats, or one its names match as
// [path.Match] has them, name by name.
func (row memoryStore) formatOf(rel string) string {
	if f, ok := row.Formats[rel]; ok {
		return f
	}
	names := strings.Split(rel, "/")
	for glob, f := range row.Formats {
		if g := strings.Split(glob, "/"); len(g) == len(names) && globMatch(g, names) {
			return f
		}
	}
	return executorkeep.WholeFile.Name()
}

// moreFor is where a launch lays what an index of row's, stored at p, has no
// room for ([executorkeep.ClaudeIndexMore]), and false for any other file.
func (row memoryStore) moreFor(p string) (string, bool) {
	if row.formatOf(p) != executorkeep.ClaudeMemoryIndex.Name() {
		return "", false
	}
	return path.Join(path.Dir(p), executorkeep.ClaudeIndexMore), true
}

// moreOf is the index whose rest the file at p holds, and false for any other.
func (row memoryStore) moreOf(p string) (string, bool) {
	index := path.Join(path.Dir(p), claudeMemoryIndex)
	more, ok := row.moreFor(index)
	return index, ok && more == p
}

// LabelsMemory reports whether runner's harness keeps an index a launch orders
// for its run by the project each note names ([executorkeep.OrderClaudeIndex]).
func LabelsMemory(runner string) bool {
	for _, format := range harnessMemory[runner].Formats {
		if format == executorkeep.ClaudeMemoryIndex.Name() {
			return true
		}
	}
	return false
}

// IsMemoryIndex reports whether runner's harness keeps such an index at path,
// stored. BY ITS PATH, not by the format its row was last merged in, which is
// the whole file's while the index cannot be split.
func IsMemoryIndex(runner, path string) bool {
	return harnessMemory[runner].formatOf(path) == executorkeep.ClaudeMemoryIndex.Name()
}

// inScope is the scope of row's a stored file under Root lies in, carried or not, and false
// for one in none. WHAT A FOLDER'S HARNESS KEEPS THERE FOR ITSELF is in none, the folder
// around that one's included.
func (row memoryStore) inScope(rel string) (memoryScope, bool) {
	for _, s := range row.Scopes {
		if s.holds(rel) {
			return s, true
		}
		if s.Folder != nil && within(rel, s.stored()) {
			break
		}
	}
	return memoryScope{}, false
}

// scopeOf is the scope a stored file under Root lies in, and false for one
// in none or one a capture never takes.
func (row memoryStore) scopeOf(paths Paths, rel string) (memoryScope, bool) {
	if row.neverCarried(strings.TrimPrefix(path.Join(row.Root(paths), rel), paths.Home+"/")) {
		return memoryScope{}, false
	}
	s, in := row.inScope(rel)
	return s, in && !s.inTree(rel)
}

// scopeOfHome is [memoryStore.scopeOf] of rel, a path under the box's home.
func (row memoryStore) scopeOfHome(paths Paths, rel string) (memoryScope, bool) {
	return row.scopeOf(paths, strings.TrimPrefix(path.Join(paths.Home, rel), row.Root(paths)+"/"))
}
