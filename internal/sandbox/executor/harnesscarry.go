package executor

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SEAT'S MEMORY IN A BOX (harnessmemory.go): a launch empties the
// runner's memory scopes before its config is written, lists what the config
// delivered into them, then writes the stored set around those files and
// records both, with each restored file's base, in the box's record of its
// launch. A take at the job's end lists the scopes again and hands back each
// file whose content or executable bit is not its base's, each base file gone
// (where the listing is whole), and names what it cannot take.
//
// THE RECORD IS THE MODEL'S TO REWRITE, as everything in the box is, so the
// launch hands its digest to the run's record ([sandbox.RunHandle.MemoryLaunch])
// and the take hands back the digest of what it read: a take whose record is
// not the launch's applies nothing ([sandbox.MemoryTake]).

// memoryLaunchRecord is where a box keeps the record of what its launch
// restored of the seat's memory.
func (p Paths) memoryLaunchRecord() string { return p.WorkDir() + "/harness-memory-launch.json" }

// memoryLaunchLast is where a clear sets that record aside until the launch writes its
// own ([setAsideRecord]).
func (p Paths) memoryLaunchLast() string { return p.WorkDir() + "/harness-memory-launch-last.json" }

// memoryAnnounced is where a launch names, for the run's script, the
// directory its harness keeps the announced scope in ([memoryStore.Announces]),
// a line, and the place it restored the scope to as well, a second line.
func (p Paths) memoryAnnounced() string { return p.WorkDir() + "/harness-memory-dir" }

// memoryCheckouts is where a box keeps each directory of its workspace a launch
// in it, of any harness, found to be a repository's checkout
// ([Runner.checkoutScopes]): under a name no launch clears, so none forgets whose
// files are there, one that did not read the seat's memory and keeps no record
// included. It goes with the box, and nothing removes it earlier.
func (p Paths) memoryCheckouts() string { return p.WorkDir() + "/harness-memory-checkouts" }

// memoryListing is where a listing of a box's memory scopes is staged for its
// read ([memoryListCommand]).
func (p Paths) memoryListing() string { return p.WorkDir() + "/harness-memory-listing" }

// memoryOwnerRead is where a file a memory row's owners name is staged for its
// read ([readIfAny]).
func (p Paths) memoryOwnerRead() string { return p.WorkDir() + "/harness-memory-read" }

// memorySetupCopy is where a box keeps its setup's copy of each file its setup
// listing names, by its path under the home ([memorySetup]): in the executor's
// own directory, never memory ([memoryStore.neverCarried]), kept with the box.
func (p Paths) memorySetupCopy() string { return p.WorkDir() + "/harness-memory-setup" }

// memorySetupRead is where a clear stages its read of a box's setup files.
func (p Paths) memorySetupRead() string { return p.WorkDir() + "/harness-memory-setup-read" }

// memoryStoreRead is where a take copies a store it could not open where it
// lies ([storeTake.reachable]).
func (p Paths) memoryStoreRead() string { return p.WorkDir() + "/harness-memory-store" }

// memoryLaunch is a box's record of its launch's restore.
type memoryLaunch struct {
	Harness string `json:"harness"`

	// SetAt is the log position the launch read the seat's set as of, packed.
	SetAt int64 `json:"set_at,omitempty"`

	// Open is the path of each text kept beside the set that the launch handed the run.
	Open []string `json:"open,omitempty"`

	// Delivered is each file the launch's config left in a scope, by its
	// digest, empty where the file was past what a listing reads: the
	// launch's, never the seat's ([executorkeep.LeftDelivered]).
	Delivered map[string]string `json:"delivered,omitempty"`

	// Base is each restored file's base, what a take's change is merged
	// against.
	Base map[string]executorkeep.FileBase `json:"base,omitempty"`

	// Stored is the stored digest of each file the launch laid in another
	// order than its own ([sandbox.HarnessMemoryFile.Stored]): Base says what
	// the run was given, and this what a change to the whole file is judged on.
	Stored map[string]string `json:"stored,omitempty"`

	// First is what the launch laid of each index in its own file, and More
	// what it laid in the file beside it, by the index's path
	// ([executorkeep.CutClaudeIndex]).
	First map[string]string `json:"first,omitempty"`
	More  map[string]string `json:"more,omitempty"`

	// Installed is each skill file the launch wrote and holds
	// ([memoryStore.Installs]), by its digest: the launch's, as is all of
	// its directory.
	Installed map[string]string `json:"installed,omitempty"`

	// Fetched is each skill the harness said, as the launch restored the seat's,
	// that it had fetched itself, by a digest of what it keeps of it: one a take
	// finds changed or new is the run's doing, over the seat's own maybe.
	Fetched map[string]string `json:"fetched,omitempty"`

	// Places is each placed scope's directory in the box, by its Dir, as the
	// launch placed it ([memoryScope.place]), and Left why it placed each other
	// placed scope nowhere: a placed scope Places does not name was neither
	// restored nor is taken. Dirs is each placed scope's directory as its
	// harness names it, absolute, where known, and Home the home it ran with:
	// what a take holds the harness's own statement to ([memoryStore.Stated]).
	Places map[string]string                     `json:"places,omitempty"`
	Left   map[string]executorkeep.LeftOutReason `json:"left,omitempty"`
	Dirs   map[string]string                     `json:"dirs,omitempty"`
	Home   string                                `json:"home,omitempty"`

	// Release is the harness's bare release as the launch read it to place the
	// row's scopes ([memoryFacts.Release]), empty where it read none; a record
	// without it, an earlier build's, reads as one whose launch read none.
	Release string `json:"release,omitempty"`

	// Moved is a launch that had the harness keep the row's movable scopes in a
	// directory of the box's own ([memoryStore.Move]).
	Moved bool `json:"moved,omitempty"`

	// Also is each placed scope's stated place the launch restored it to as
	// well, by its Dir ([Runner.placeAlso]); AlsoFiles each stored file it
	// restored there, which alone a take there judges removals among; and
	// AlsoRefused each stated place it would not restore to, and why.
	Also        map[string]string      `json:"also,omitempty"`
	AlsoFiles   map[string][]string    `json:"also_files,omitempty"`
	AlsoRefused map[string]alsoRefused `json:"also_refused,omitempty"`

	// Setup is what the box's setup left in each shared scope, by its stored path
	// ([setupListing]): the setup's, never the seat's. A shared scope that neither
	// it nor SetupUnseen names is as unknown as one listed without its files:
	// neither emptied, restored nor taken ([executorkeep.LeftSetupUnknown]), and a
	// box no next turn takes ([sandbox.ErrSetupUnknown]).
	Setup map[string]setupListing `json:"setup_scopes,omitempty"`

	// SetupLost is each shared scope, stored, a file of whose setup the clear
	// found changed and could not put back from the setup's copy: removed, and
	// the scope neither restored nor taken by this job alone
	// ([executorkeep.LeftSetupUnknown]).
	SetupLost []string `json:"setup_lost,omitempty"`

	// SetupUnseen is each shared scope, stored, whose setup no listing saw
	// ([setupState.Unseen]): neither emptied, restored nor taken by this job or
	// any after it in the box ([executorkeep.LeftSetupUnknown]).
	SetupUnseen []string `json:"setup_unseen,omitempty"`

	// SetupLinks is each directory of a scope, by its path under the box's home,
	// where the box's setup left a link ([noteSetupLinks]): a person's, so while a
	// link stands there no launch empties or restores the scope and no take reads it,
	// wherever it leads. Nil is not known; empty is none, so it is never omitted.
	SetupLinks []string `json:"setup_links"`

	// LinksUnsure is that SetupLinks was read where links stood after a job had run, no
	// record saying whose they were: left alone, and no next turn takes the box
	// ([Runner.dropRunLinks]).
	LinksUnsure bool `json:"links_unsure,omitempty"`

	// Uncleared is each scope, stored, whose directory the launch could not
	// empty, left a link, or found standing outside the box's home
	// ([memoryStore.scopesOutside]): neither restored nor taken
	// ([executorkeep.LeftPlaceUnusable]).
	Uncleared []string `json:"uncleared,omitempty"`

	// Unlisted is each scope, stored, the launch's listing did not reach the
	// end of: what the launch delivered into it is not known, so it was
	// neither restored nor is taken ([executorkeep.LeftUnlisted]).
	Unlisted []string `json:"unlisted,omitempty"`

	// InCheckout is each scope, stored, the launch found in a repository's
	// checkout, or that an earlier one in the box had ([Paths.memoryCheckouts]):
	// the repository's files, so a take leaves it out
	// ([executorkeep.LeftInCheckout]), whatever the run did to the `.git`.
	InCheckout []string `json:"in_checkout,omitempty"`

	// HeldBack is each scope, stored, left out for lying in a repository's checkout that the
	// seat has files of: the run was given none.
	HeldBack []string `json:"held_back,omitempty"`

	// NotRestored is each store the launch could not write into the box as its
	// object holds it, with its size: the harness ran without it, so nothing
	// there is taken and its stored copy stands ([executorkeep.LeftNotRestored]).
	NotRestored map[string]int64 `json:"not_restored,omitempty"`

	// Under is the setup's part of each layered file ([memoryStore.Layered]), by its stored
	// path; Base is the seat's own there. Withheld is each entry of the seat's in one that the
	// launch did not give its run, as the take names it, and each file no run has beside another
	// ([memoryStore.Rivals]). Own is what an entry was judged by, and what the take judges the
	// run's by.
	Under    map[string]executorkeep.FileBase `json:"under,omitempty"`
	Withheld []executorkeep.LeftOut           `json:"withheld,omitempty"`
	Own      launchOwn                        `json:"own,omitzero"`

	// Skipped is each stored file of a skill the launch did not restore, its
	// own standing at that path or the file not restored, by the stored copy's
	// digest: a take names it beside its skill's changes, so the apply does
	// not read it as another run's ([executorkeep.SkillFilesBeside]). So is each
	// file Withheld names, for the run to write another in its place.
	Skipped map[string]string `json:"skipped,omitempty"`

	// Unread is a launch whose read of the seat's memory failed: nothing of the
	// seat's was emptied or restored, and nothing is taken; it records what the
	// setup left for the jobs after it.
	Unread bool `json:"unread,omitempty"`

	// Unready is why the launch could not hand the harness the threads its
	// memory is of ([memoryThreads]), empty where it did: nothing made from them
	// is kept ([memoryThreads.check]).
	Unready string `json:"unready,omitempty"`

	// Handed is what it handed the harness of them.
	Handed memoryHanded `json:"handed,omitzero"`
}

// setupFile is a file as the box's setup left it: its content's digest and
// its owner's executable bit.
type setupFile struct {
	Digest     string `json:"digest"`
	Executable bool   `json:"executable,omitempty"`

	// Unread is one no digest is had of: a link, a file the box can't read, or one past
	// the per-file bound. It is the setup's while it is still one ([judgeSetup]), and
	// COSTS NOTHING BESIDE IT: a person who links one skill into the directory has the
	// harness keep the seat's others there.
	Unread bool `json:"unread,omitempty"`
}

// setupListing is what a box's setup left in one shared scope: each file by its path
// under the box's home, as the setup left it, empty for none. Nil is a listing that could
// not be had, so it is never omitted.
type setupListing struct {
	Files map[string]setupFile `json:"files"`
}

// setupState is what a launch knows of its box's setup in the shared scopes:
// the files it left in those listed (Files), the scopes it lost (Lost), those it
// never saw (Unseen) and those whose listing could not be had (Unknown), by stored
// path, and in any scope the links it left (Links, nil unknown), as a launch's
// record keeps them.
type setupState struct {
	Files map[string]setupFile
	Lost  map[string]bool
	Links []string // [memoryLaunch.SetupLinks]

	Unsure bool // [memoryLaunch.LinksUnsure]

	// Unknown is each that lies in the home and was not listed whole. Told from
	// Unseen, which was never the box's to put back: what a run left in one of these
	// can't be emptied, so no next turn takes the box ([Runner.RevertSetup]).
	Unknown map[string]bool

	// Unseen is each that lay outside the home, was hidden or, one of its harness's folders,
	// held more than a launch lists, as the setup was listed or a kept box was brought back to it.
	// RECORDED BY NAME, never told from the listing: whose files stand there later is not
	// known, so no launch while the box is kept lists or empties it.
	Unseen map[string]bool
}

// passedOver is each shared scope of row, stored, whose setup is unknown,
// lost or unseen: neither restored, listed nor taken.
func (s setupState) passedOver(row memoryStore) map[string]bool {
	out := map[string]bool{}
	for _, sc := range row.Scopes {
		if at := sc.stored(); sc.Shared && (s.Unknown[at] || s.Lost[at] || s.Unseen[at]) {
			out[at] = true
		}
	}
	return out
}

// memorySetup is what box's setup left in row's shared scopes, by path under
// the box's home, as src says to read it: listed in a box made for
// this job, before anything of the seat's runs in it; else carried from rec, the
// record of the job the box was made for ([setupRecord]). EACH SCOPE BY ITSELF: one is
// unknown where rec holds no listing of it, or its own is past what a clear lists or
// holds a name no record can, and the others are the setup's as listed. A
// scope of outside ([memoryStore.scopesOutside]) is not listed: what lies there is
// not the setup's to put back. It is unseen, as is a hidden one, a harness's folder that
// is not listed whole, and one a revert or the record names so ([setupState.Unseen]),
// never one the setup left nothing in.
// One of apart is not listed either, and is not unseen: at a link of the setup's, which
// left that and nothing else there, or among a repository's files ([repoScopes]).
func memorySetup(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	src sandbox.MemorySetup, rec memoryLaunch, outside, apart map[string]bool) (setupState, error) {
	switch {
	case !slices.ContainsFunc(row.Scopes, func(s memoryScope) bool { return s.Shared }):
		return setupState{}, nil
	case src.Made:
		unseen := maps.Clone(outside)
		for _, s := range src.Reverted.Unseen {
			unseen[s] = true
		}
		scopes := sharedListScopes(paths, row, bothOf(unseen, apart))
		read, err := listScopes(ctx, box, paths, row, nil, scopes, memoryListEach(memoryListBounds), memoryListBounds)
		if err != nil {
			return setupState{}, err
		}
		unknown := map[string]bool{}
		// A HARNESS'S FOLDER IS LEFT ALONE, never the reason no next turn takes the box
		// (memoryfolder.go).
		unlisted := func(s string) {
			if row.isFolder(s) {
				unseen[s] = true
			} else {
				unknown[s] = true
			}
		}
		for _, s := range read.unlisted {
			unlisted(s)
		}
		// A CARRIED PATH IS THE SEAT'S ALONE, a setup's write to it included
		// (`hermes skills install` writes Hermes's .usage.json): as the setup's,
		// it would be put back over the seat's at every launch of a kept box.
		setups := func(p string) bool { return !row.under(row.Carried, row.homeRel(paths, p)) }
		listed := read.listed()
		for p := range listed {
			// A NAME THE RECORD CAN'T HOLD (JSON) would be read back as another's, and the
			// file at it removed as nobody's.
			if s, in := row.scopeOf(paths, p); in && setups(p) && !utf8.ValidString(p) {
				unlisted(s.stored())
			}
		}
		// WHAT ANOTHER BOX'S RUN HOLDS A TEXT OF is the setup's, maybe, and not to
		// be read: the scope is let be while the box is kept, or that text would
		// be no owner's once it is back.
		for dir, hides := range read.held {
			if s, in := row.scopeOf(paths, dir); in && hides {
				unseen[s.stored()] = true
			}
		}
		for _, s := range read.hidden {
			unseen[s] = true
		}
		out := make(map[string]setupFile, len(listed))
		var copied []string
		for p := range listed {
			s, _ := row.scopeOf(paths, p)
			if !setups(p) || unknown[s.stored()] || unseen[s.stored()] {
				continue
			}
			f := row.homeRel(paths, p)
			if out[f] = read.asLeft(p); !out[f].Unread {
				copied = append(copied, f)
			}
		}
		parts, unread, err := row.setupParts(ctx, box, paths, bothOf(unseen, apart))
		if err != nil {
			return setupState{}, err
		}
		for f, part := range parts {
			out[f] = setupFile{Digest: executorkeep.FileDigest(part)}
		}
		for _, s := range unread {
			unseen[s] = true
		}
		maps.DeleteFunc(unseen, func(s string, _ bool) bool { return unknown[s] })
		slices.Sort(copied)
		return setupState{Files: out, Unseen: sharedOf(row, unseen), Unknown: unknown}, copySetup(ctx, box, paths, copied, parts)
	}
	state := rec.setupState(row)
	state.Lost = nil // that job's alone: this one judges the setup's files itself
	return state, nil
}

// bothOf is every name of a or of b.
func bothOf(a, b map[string]bool) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// sharedOf is each of scopes, stored, that is one of row's shared ones.
func sharedOf(row memoryStore, scopes map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, s := range row.Scopes {
		if at := s.stored(); s.Shared && scopes[at] {
			out[at] = true
		}
	}
	return out
}

// setupState is what rec records of its box's setup in row's shared scopes.
func (rec *memoryLaunch) setupState(row memoryStore) setupState {
	out := setupState{Files: map[string]setupFile{}, Lost: map[string]bool{}, Unseen: map[string]bool{},
		Unknown: map[string]bool{}, Links: rec.SetupLinks}
	for _, s := range rec.SetupLost {
		out.Lost[s] = true
	}
	for _, s := range rec.SetupUnseen {
		out.Unseen[s] = true
	}
	for _, sc := range row.Scopes {
		if at := sc.stored(); sc.Shared && !out.Unseen[at] {
			// A SCOPE RECORDED WITHOUT ITS LISTING is unknown, never one the setup left empty.
			listed := rec.Setup[at]
			if maps.Copy(out.Files, listed.Files); listed.Files == nil {
				out.Unknown[at] = true
			}
		}
	}
	return out
}

// setupRecordRefused is a read of a launch's memory record the box refused
// for what stands at its path, not for being unreachable: no regular file, one
// past what a read takes whole, or a path its links or modes close
// ([sandbox.PathRefusedError], a kubernetes box's denial among them).
func setupRecordRefused(err error) bool {
	_, refused := errors.AsType[*sandbox.PathRefusedError](err)
	return refused || errors.Is(err, sandbox.ErrNotRegularFile) || errors.Is(err, sandbox.ErrFileTooLarge) ||
		errors.Is(err, fs.ErrPermission)
}

// listings is s as a launch's record keeps it ([memoryLaunch.Setup]): each of row's
// shared scopes but the unseen, by its stored path.
func (s setupState) listings(paths Paths, row memoryStore) map[string]setupListing {
	out := map[string]setupListing{}
	for _, sc := range row.Scopes {
		switch at := sc.stored(); {
		case !sc.Shared || s.Unseen[at]:
		case s.Unknown[at]:
			out[at] = setupListing{}
		default:
			out[at] = setupListing{Files: map[string]setupFile{}}
		}
	}
	for f, was := range s.Files {
		if sc, in := row.scopeOfHome(paths, f); in && out[sc.stored()].Files != nil {
			out[sc.stored()].Files[f] = was
		}
	}
	return out
}

// copySetup copies each of files, paths under the box's home, into the
// setup's copy, keeping its mode (`cp -p`), and writes there each of parts, a text by such a path: what a
// clear puts back ([putBackSetup], [memoryStore.clearParts]). The listing bounds it: at most its bytes.
func copySetup(ctx context.Context, box sandbox.Sandbox, paths Paths, files []string, parts map[string]string) error {
	q, to := shellword.Quote, paths.memorySetupCopy()
	cmds := []string{"rm -rf -- " + q(to) + " && mkdir -p -- " + q(to)}
	for _, f := range files {
		cmds = append(cmds, "mkdir -p -- "+q(path.Dir(path.Join(to, f)))+" && cp -p -- "+
			q(path.Join(paths.Home, f))+" "+q(path.Join(to, f)))
	}
	if err := execEach(ctx, box, cmds, "copying what the box's setup left in the seat's shared memory"); err != nil {
		return err
	}
	for f, part := range parts {
		if err := box.WriteFile(ctx, path.Join(to, f), []byte(part)); err != nil {
			return fmt.Errorf("executor: copying what the box's setup left of %s: %w", f, err)
		}
	}
	return nil
}

// sharedListScopes is how a listing finds row's shared scopes, never keyed, but for those
// of apart: none of the box's ([memoryStore.scopesOutside]), at a link its setup left, or
// among a repository's files ([repoScopes]).
func sharedListScopes(paths Paths, row memoryStore, apart map[string]bool) []memoryListScope {
	return slices.DeleteFunc(memoryListScopes(paths, row, nil, apart), func(ls memoryListScope) bool {
		sc, _ := row.scopeOf(paths, ls.stored)
		return !sc.Shared
	})
}

// under reports whether home, a path under the box's home, is one of dirs or
// lies under one.
func (memoryStore) under(dirs []string, home string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return within(home, d) })
}

// unloaded reports whether rel, a path under row's root, lies under one of
// its [memoryStore.Unloaded] paths, whose names may be [path.Match] patterns.
func (row memoryStore) unloaded(paths Paths, rel string) bool {
	return row.declares(row.Unloaded, paths, rel)
}

// stateFile reports whether rel, stored, is one of row's StateFiles.
func (row memoryStore) stateFile(paths Paths, rel string) bool {
	return row.declares(row.StateFiles, paths, rel)
}

// declares reports whether rel, stored, is or lies under one of globs, paths
// under the box's home, each name a [path.Match] pattern.
func (row memoryStore) declares(globs []string, paths Paths, rel string) bool {
	names := strings.Split(row.homeRel(paths, rel), "/")
	return slices.ContainsFunc(globs, func(d string) bool {
		glob := strings.Split(d, "/")
		if len(glob) > len(names) {
			return false
		}
		for i, g := range glob {
			if ok, err := path.Match(g, names[i]); err != nil || !ok {
				return false
			}
		}
		return true
	})
}

// homeRel is rel, a path under row's root, as a path under the box's home.
func (row memoryStore) homeRel(paths Paths, rel string) string {
	return strings.TrimPrefix(path.Join(row.Root(paths), rel), paths.Home+"/")
}

// memoryListingMaxBytes bounds what a listing writes of each scope, and what the
// engine reads of them all: its share of each ([shareListing]), so it holds no
// more of a box's memory than this at once. It holds the most a seat may
// keep (2 MiB), a file past that so its overflow is seen, and the largest set a
// harness syncs in beside it (Hermes 0.23.3's own skills, 2,941,156 bytes), and
// leaves 2 MiB for a box's setup. Past it, a clear fails the launch, since what
// it did not list it cannot show to be owned, and a restore and a take name each
// scope they did not reach the end of ([executorkeep.LeftUnlisted]).
const memoryListingMaxBytes = 8 << 20

// memoryListingMaxFiles bounds the files one listing reads, every scope of it
// together, so it ends inside its command's 120 seconds ([sandbox.ControlTimeout]):
// a file took up to 0.86 ms on a busy machine, so this many take 56, and the
// files read alone 37 more ([memoryAloneMaxFiles]). Both are CALCULATED, NOT RUN:
// no listing at these bounds was timed. One lost to the time is every scope
// lost, where one past the bound is that scope named unlisted.
const memoryListingMaxFiles = 1 << 16

// memoryAloneMaxFiles bounds the files of a listing read one at a time, each a
// file that changed while it was read with others and up to 9 ms. Past it such a
// file is unread at once, so a run's process still writing costs a listing 37
// seconds at most, beside the 56 of [memoryListingMaxFiles].
const memoryAloneMaxFiles = 4096

// memoryLaterMaxFiles is what a scope leaves of [memoryListingMaxFiles] for each
// directory after it, however many files it holds itself: six times what a seat
// may keep ([executorkeep.HarnessSetMaxFiles]), so a scope that uses its room up
// never keeps the memory in another from being taken, and the first of a row of
// sixteen directories still has half of the listing. A fixed room, not the
// equal shares bytes have ([shareListing]): how many files each scope holds is
// not known before find has named them, which is what this bounds.
const memoryLaterMaxFiles = 2048

// memoryBounds is how many files a listing reads: together, alone, and left to
// each later scope.
type memoryBounds struct{ files, alone, later int }

// left is the room a listing leaves for a scope it has not listed yet: one file
// for a scope that is one.
func (b memoryBounds) left(file bool) int {
	if file {
		return 1
	}
	return b.later
}

// memoryListBounds is what every listing is held to.
var memoryListBounds = memoryBounds{files: memoryListingMaxFiles, alone: memoryAloneMaxFiles, later: memoryLaterMaxFiles}

// memoryRead is a box's memory scopes as a listing read them, by stored
// path ([memoryStore.toStored]).
type memoryRead struct {
	files    map[string]string
	tooLarge []string
	unread   []string

	// partOf is the file each of files that is a part of one was had of (memorypart.go).
	partOf map[string]partedFile

	// links is each of unread named `L`: a link, or in a [memoryListEach]
	// listing whatever else is no regular file.
	links []string

	// misnamed is the content of each of unread that is a file read whole, at a path
	// no set holds ([executorkeep.ValidHarnessPath]): the setup's own is judged by its
	// content all the same ([memoryRead.asLeft]).
	misnamed map[string]string

	// unlisted is each scope, stored, the listing did not reach the end of
	// ([memoryListingMaxBytes]): what it holds past the cut is not known.
	unlisted []string

	// executable is each of files and misnamed with its owner's executable bit.
	executable map[string]bool

	// inCheckout is each scope, stored, that lies in a repository's checkout
	// ([executorkeep.LeftInCheckout]), and otherKeys each directory, in the
	// box, beside a keyed scope's own ([executorkeep.LeftOtherKey]), or in its
	// place where the listing looked in none.
	inCheckout []string

	// hidden is each scope, stored, that a clear's listing found hidden from
	// above ([memoryReached]): nothing can be put back in it.
	hidden    []string
	otherKeys []string

	// never is each path a scope holds that its row never carries
	// ([executorkeep.LeftNeverCarried] where it lies in a carried entry).
	never []string

	// held is each directory of a skill a run holds the file of, this box's or
	// another's ([writeRunSkills]), and whether the hold keeps a text that stood
	// there. The file is the run's, so it is in none of the above, but in
	// heldText, by its digest: "" past the per-file bound, "-" unread.
	held     map[string]bool
	heldText map[string]string

	// copied is each directory a run's copy of a repository's skill lies in, or
	// lay in and left what nobody landed ([copyLists]): in held too, and none of
	// its files in any of the above.
	copied map[string]bool

	// packages is each directory its harness fetched, of which the above hold the record
	// alone (memorypackages.go).
	packages map[string]bool
}

// leftIndexes makes of each index of row's, as the box holds it in one file or
// two, the one the run left ([memoryRead.joinIndexes]).
//
// A FILE THAT IS GONE, EMPTY OR NOT REACHED SAYS NOTHING OF ITS LINES, however the
// run ended, and none does of a run that did not end by itself: each line such a
// file was laid stays while its note does ([executorkeep.KeepClaudeIndex]), one
// going only where gone says the take removes it: judged here by itself, a line
// would go whose note the seat keeps. Passed is an index the launch laid nothing
// of where the take reads: a first take's place, a scope not read.
func (m *memoryRead) leftIndexes(row memoryStore, rec memoryLaunch, ended bool, gone, passed func(p string) bool) {
	listed := m.listed()
	for index, first := range rec.First {
		if passed(index) {
			continue
		}
		beside, _ := row.moreFor(index)
		halves := []struct{ at, laid, other string }{{index, first, beside}, {beside, rec.More[index], index}}
		if !ended {
			for _, h := range halves {
				if content, whole := m.files[h.at]; whole && !rec.delivers(h.at) {
					m.files[h.at] = executorkeep.WholeIndexLines(content, first+rec.More[index])
				}
			}
		}
		for _, h := range halves {
			content, whole := m.files[h.at]
			if listed[h.at] && !whole || rec.delivers(h.at) || ended && strings.TrimSpace(content) != "" {
				continue
			}
			kept, back := executorkeep.KeepClaudeIndex(content, h.laid, m.files[h.other], func(note string) bool {
				return !gone(path.Join(path.Dir(index), note))
			})
			if back || whole && !ended {
				m.files[h.at] = kept
			}
		}
	}
	m.joinIndexes(row, rec)
}

// joinIndexes makes one file of each index of row's, in one part or in two
// ([executorkeep.JoinClaudeIndex]), so everything after reads what the seat
// stores: one index, under its own path. One either part of which cannot be
// taken is as that part is, whole. With both gone, the index is.
func (m *memoryRead) joinIndexes(row memoryStore, rec memoryLaunch) {
	indexes := map[string]string{} // each index's other file, "" where it has none
	for p := range m.listed() {
		if index, ok := row.moreOf(p); ok && !rec.delivers(p) {
			indexes[index] = p
		} else if _, ok = row.moreFor(p); ok && indexes[p] == "" && !rec.delivers(p) {
			indexes[p] = ""
		}
	}
	for index, more := range indexes {
		m.joinIndex(index, more, rec.More[index])
	}
}

// joinIndex is [memoryRead.joinIndexes] for the index at index, whose other
// lines are in more, "" where the box holds no such file.
func (m *memoryRead) joinIndex(index, more, laid string) {
	first, whole := m.files[index]
	text := m.files[more]
	delete(m.files, more)
	delete(m.executable, more)
	for _, unfit := range []*[]string{&m.tooLarge, &m.unread} {
		if slices.Contains(*unfit, index) || more != "" && slices.Contains(*unfit, more) {
			*unfit = append(slices.DeleteFunc(*unfit, func(p string) bool { return p == index || p == more }), index)
			delete(m.files, index)
			return
		}
	}
	joined := executorkeep.JoinClaudeIndex(first, text, laid)
	if len(joined) > executorkeep.HarnessFileMaxBytes {
		m.tooLarge = append(m.tooLarge, index)
		delete(m.files, index)
		return
	}
	if whole || joined != "" {
		m.files[index] = joined
	}
}

// inHeld reports whether p lies in a directory of held ([memoryRead.held]).
func inHeld(held map[string]bool, p string) bool {
	for dir := range held {
		if within(p, dir) {
			return true
		}
	}
	return false
}

// isHeldText reports whether f, a path under the box's home, is the file of a
// skill of held, or lies in a directory of copied.
func (m memoryRead) isHeldText(row memoryStore, paths Paths, f string) bool {
	for dir := range m.copied {
		if within(f, row.homeRel(paths, dir)) {
			return true
		}
	}
	for p := range m.heldText {
		if row.homeRel(paths, p) == f {
			return true
		}
	}
	return false
}

// listed is every path the listing named, but a held skill's file.
func (m memoryRead) listed() map[string]bool {
	out := make(map[string]bool, len(m.files)+len(m.tooLarge)+len(m.unread))
	for p := range m.files {
		out[p] = true
	}
	for _, p := range slices.Concat(m.tooLarge, m.unread) {
		out[p] = true
	}
	return out
}

// passOver has the listing name p as one it read nothing of, whatever stands there.
func (m *memoryRead) passOver(p string) {
	is := func(at string) bool { return at == p }
	delete(m.files, p)
	m.tooLarge = slices.DeleteFunc(m.tooLarge, is)
	m.unread = append(slices.DeleteFunc(m.unread, is), p)
}

// asLeft is what is at p as a setup's listing keeps it.
func (m memoryRead) asLeft(p string) setupFile {
	content, whole := m.files[p]
	if !whole {
		content, whole = m.misnamed[p]
	}
	if !whole {
		return setupFile{Unread: true}
	}
	return setupFile{Digest: executorkeep.FileDigest(content), Executable: m.executable[p]}
}

// memoryListScope is one scope as a listing finds it: its directory in the
// box under the root, its stored one, what puts it in a checkout
// ([memoryScope.inCheckout]), and, for a keyed scope, the directory its key ones lie
// in and its own's name there. BESIDE ALONE is a keyed scope not looked in, or
// placed nowhere: what lies beside it is named all the same. FILE is a file
// scope ([memoryScope.File]), dir its file.
type memoryListScope struct {
	dir, stored, checkout, parent, key string
	besideAlone, file                  bool

	// skills is a scope runs' own skills may stand in ([heldSkillsShell]).
	skills bool

	// links are, of a take's listing, the links in dir read as the directories they lead
	// to, each file by its path below the link ([memoryStore.linkedSkills]).
	links []string

	// walk is find's words for a harness's folder ([memoryStore.walk]), and packages what it
	// passes over there of each one fetched ([packagesPassed]).
	walk     string
	packages *packages

	// enter is a take's listing, which reads the files behind a link at the
	// scope as the harness does ([listTaken]). Every other names the link
	// itself: a clear removes what it lists and no owner names, which behind a
	// link is a person's own files.
	enter bool

	// above is a restore's and a take's listing, which has no end mark for a
	// scope that a dangling link, or a directory the box cannot enter, above it
	// hides: it is not known to be missing ([memoryReached]). Every other names
	// such a scope, `H`, and whatever stands at a scope and is no directory by
	// its own path, for a clear to remove as it does a link.
	above bool
}

// memoryReached is a shell function that fails where what stands nearest at or
// above its argument, at which no directory is, is itself no directory the box
// can enter: a link leading nowhere, a closed directory, a file. What was at the
// path is then hidden or displaced, not known to be deleted.
const memoryReached = `reached() { a=$1; while [ ! -e "$a" ] && [ ! -L "$a" ]; do case $a in */*) a=${a%/*} ;; *) a=. ;; esac; done; ` +
	`[ -d "$a" ] && [ -x "$a" ]; }; `

// memoryPart is the shell of a listing's parts, each of its files a word: cut is
// the pipe holding one to [memoryListingMaxBytes], in part; the function `part`
// keeps it, its length in lens and its bytes in body, and `parts` writes the
// listing at out, a `P` and its length for each part, `T`, then their bytes, so
// a reader knows what each needs before it reads the first ([shareListing]). A
// part of a scope at a link, `part`'s argument, is a `Q`, and one that reached
// the bound is dropped: what a person's tree happened to list first is not the
// seat's memory. The function `said` adds a part of words the script knows
// itself ([memorySaid]).
func memoryPart(out, part, lens, body string) (cut, shell string) {
	return ` | head -c ` + strconv.Itoa(memoryListingMaxBytes) + ` > ` + part + `; `,
		`part() { k=P; n=$(wc -c < ` + part + `) || exit 1; n=${n##* }; if [ -L "$1" ]; then k=Q; ` +
			sizeWithin("n", memoryListingMaxBytes-1) + ` || return 0; fi; printf "$k"'%s\0' "$n" >> ` + lens +
			` && cat -- ` + part + ` >> ` + body + ` || exit 1; }
said() { printf 'P%s\0' "$1" >> ` + lens + ` || exit 1; shift; [ "$#" = 0 ] || printf '%s\0' "$@" >> ` + body + ` || exit 1; }
parts() { { cat -- ` + lens + ` && printf 'T\0' && cat -- ` + body + `; } > ` + out + ` || exit 1; }
`
}

// memorySaid is a listing's part of these records alone, which starts no program:
// most of a seat's scopes are missing, and each was four programs and a pipe.
func memorySaid(records ...string) string {
	n, words := 0, ""
	for _, record := range records {
		n += len(record) + 1
		words += " " + shellword.Quote(record)
	}
	return `said ` + strconv.Itoa(n) + words
}

// memoryListCommand writes into out a record of every file in scopes under
// root, each as [memoryListEach] names it: only the scopes, since a root may
// be the whole home. It writes parts ([memoryPart]): one for each keyed
// scope, an `S` and its path for each entry beside its key directory, ended by
// `D` and the scope's stored path; one for each scope, ended by `E` and its
// stored path. A part cut short, or that find could not walk whole, has no end,
// so a reader knows which it has whole. A scope in a checkout is `C` and its
// stored path alone. Paths are NUL-ended; a missing scope is an empty one, and
// so is every scope of a missing root, unless what is above hides it
// ([memoryReached]). Whatever a run left at out, in within, is removed first.
func memoryListCommand(root, within, out string, scopes []memoryListScope, each string,
	bounds memoryBounds) string {
	q, piece, tmp := shellword.Quote, out+".part", memoryListTmp(out)
	var ends, hides []string
	unreached := "" // where what is above a missing root hides it
	for _, s := range scopes {
		if s.parent != "" {
			ends = append(ends, "D"+s.stored)
		}
		if !s.besideAlone {
			ends = append(ends, "E"+s.stored)
		}
		if s.above {
			unreached = `exit 0`
		} else {
			hides = append(hides, "H"+s.stored)
		}
	}
	if unreached == "" {
		unreached = memorySaid(append(hides, ends...)...)
	}
	lens, body := q(path.Join(tmp, "lengths")), q(path.Join(tmp, "parts"))
	bounded, part := memoryPart(q(out), q(piece), lens, body)
	cmd := `LC_ALL=C; export LC_ALL; ` + memoryReached + part + `each=` + q(each) + `; ` +
		clearLaunchFiles(within, out, piece, tmp) + `; mkdir -p -- ` + q(tmp) + ` && : > ` + q(out) + ` && : > ` + lens + ` && : > ` + body + ` || exit 1
` + memoryFiles(tmp, bounds) + `cd -- ` +
		q(root) + ` 2>/dev/null || { if reached ` + q(root) + `; then ` + memorySaid(ends...) + `; else ` + unreached + `; fi; parts; exit; }`
	find := func(s memoryListScope) string {
		if s.enter {
			return `-H `
		}
		return ``
	}
	later := 0 // the room left for the scopes not listed yet
	for _, s := range scopes {
		if !s.besideAlone {
			later += bounds.left(s.file)
		}
	}
	files := func(at, script string) string {
		return `files ` + strconv.Itoa(later) + ` ` + q(at) + ` ` + script + ` `
	}
	for _, s := range scopes {
		if s.parent != "" {
			cmd += `; if [ -d ` + q(s.parent) + ` ]; then { ` + files("", `'shift; printf "S%s\0" "$@"'`) + find(s) + q(s.parent) +
				` -mindepth 1 -maxdepth 1 ! -name ` + q(s.key) + ` && printf 'D%s\0' ` + q(s.stored) + `; }` + bounded + `part ""; else ` +
				memorySaid("D"+s.stored) + `; fi`
		}
	}
	for _, s := range scopes {
		if s.besideAlone {
			continue
		}
		// WHAT IS AT NO DIRECTORY has no end where the scope is a link to one
		// entered, or something above hides it ([memoryListScope]).
		later -= bounds.left(s.file)
		itself := files("", `"$each"`) + q(s.dir) + ` -prune`
		linked, other, hidden := itself, itself, memorySaid("H"+s.stored, "E"+s.stored)
		if s.enter {
			linked = `false`
		}
		if s.above {
			other, hidden = `false`, memorySaid()
		}
		// A COPIED SKILL IS NOT WALKED: it is no owner's here, and as many as other
		// runs' repositories hold would take the bounds from the seat's.
		passing, passed := "", ""
		if s.skills {
			passing = eachCopied(s.dir, `set -- "$@" -path `+q(s.dir)+`/"$(printf '%s\n' "${skc##*/}" | `+
				`sed 's/[][*?\\]/\\&/g')" -prune -o; `)
		}
		if s.packages != nil {
			passing += packagesPassed(s.dir, tmp, s.packages)
		}
		if passing != "" {
			passing, passed = `set --; `+passing, ` "$@"`
		}
		list := `if [ -d ` + q(s.dir) + ` ]; then ` + passing + files(s.dir, `"$each"`) + find(s) +
			shellQuoteAll(slices.Concat([]string{s.dir}, s.links)) + passed + s.walk + ` ! -type d` +
			`; elif [ -L ` + q(s.dir) + ` ]; then ` + linked + `; else ` + other + `; fi`
		if s.file {
			// A FILE SCOPE IS ITS ONE PATH, never walked: what stands there is
			// read, a directory or a link as no file.
			list = itself
		}
		list = `if [ -e ` + q(s.dir) + ` ] || [ -L ` + q(s.dir) + ` ]; then { ` + list + ` && printf 'E%s\0' ` + q(s.stored) + `; }` +
			bounded + `part ` + q(s.dir) + `; elif reached ` + q(s.dir) + `; then ` + memorySaid("E"+s.stored) + `; else ` + hidden + `; fi`
		if s.checkout != "" {
			list = `if ` + s.checkout + `; then ` + memorySaid("C"+s.stored) + `; else ` + list + `; fi`
		}
		cmd += "; " + list
	}
	return cmd + `; parts; rm -rf -- ` + q(piece) + ` ` + q(tmp)
}

// memoryListTmp is the directory the listing out is written with ([memoryListEach]).
func memoryListTmp(out string) string { return out + ".d" }

// inCheckout is a test that s, at abs, lies in a checkout under the
// box's workspace, a directory between the two holding a `.git`, or the
// workspace itself where s says so ([memoryScope.WorkspaceRepo]), and "" for a
// scope outside the workspace. Repositories clone to `workspace/<repository>`,
// whose names no memory scope's directory may take
// (TestNoMemoryScopeLiesInACheckout); one cloned there by hand is the
// repository's all the same.
func (s memoryScope) inCheckout(paths Paths, abs string) string {
	ws := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	if !within(abs, ws) || abs == ws {
		return ""
	}
	var tests []string
	for at := abs; at != ws; at = path.Dir(at) {
		tests = append(tests, holdsGit(at))
	}
	if s.WorkspaceRepo {
		tests = append(tests, holdsGit(ws))
	}
	slices.Reverse(tests)
	return strings.Join(tests, " || ")
}

// holdsGit is a test that dir holds a `.git`, one that is a link leading nowhere
// in this box included.
func holdsGit(dir string) string {
	at := shellword.Quote(dir + "/.git")
	return `[ -e ` + at + ` ] || [ -L ` + at + ` ]`
}

// memoryListScopes is how a listing finds row's scopes in a box whose placed
// scopes places names; a placed scope it names no directory for is not looked
// in, nor is one of passed. A scope's checkout is judged where the box holds it.
func memoryListScopes(paths Paths, row memoryStore, places map[string]string,
	passed map[string]bool) []memoryListScope {
	var out []memoryListScope
	for _, sc := range row.Scopes {
		dir, ok := sc.inBox(places)
		unlooked := !ok || passed[sc.stored()]
		if unlooked && sc.Key == nil || sc.Part != nil { // which no shell reads ([memoryStore.listParts])
			continue
		}
		s := memoryListScope{dir: cmp.Or(dir, "."), stored: sc.stored(),
			checkout: sc.inCheckout(paths, path.Join(row.Root(paths), dir)), file: sc.File,
			skills: sc.Shared && sc.Kind == executorkeep.FileSkill}
		if sc.Folder != nil {
			s.walk, s.packages = row.walk(sc, places), sc.Folder.Packages
		}
		if sc.Key != nil {
			s.parent, s.besideAlone = sc.at(), unlooked
			if ok {
				s.key = path.Base(dir)
			}
		}
		out = append(out, s)
	}
	return out
}

// memoryFiles starts a listing with tmp, an empty directory of its own, and is
// the shell function `files`: a script, its third argument, over what find
// prints of the rest, with tmp as its first. It fails where a file was not
// handed over ([shellword.OverFound]), so a listing that misses one never ends
// whole, and past bounds.files less those read before it and its first
// argument, the room of the scopes after it: then nothing is read where a link
// is at its second, a person's own tree, and the first of the files elsewhere. A
// path too long for a batch fails its scope: no program opens a path that long
// by its name, and no record could hold it.
func memoryFiles(tmp string, bounds memoryBounds) string {
	q := func(name string) string { return shellword.Quote(path.Join(tmp, name)) }
	// head and sed count lines, so a name's end and a newline in it change places.
	// Not `wc -l`, which needs 512 KiB of stack to itself (coreutils 9.7).
	// `w` IS 0 ONLY WHERE FIND AND EACH PROGRAM AFTER IT SUCCEEDED: names a full
	// disk cut would count as a smaller directory's.
	const swap = `tr '\n\000' '\000\n'`
	n := int64(bounds.files)
	return `: > ` + q("alone") + `; echo 0 > ` + q("used") + `
files() { r=$1; at=$2; e=$3; shift 3; u=; read -r u < ` + q("used") + `; ` + sizeWithin("u", n) + ` && ` + sizeWithin("r", n) + ` || return 1
l=$((` + strconv.Itoa(bounds.files) + `-u-r)); w=$({ { find "$@" -print0; echo "$?" >&3; } | { ` + swap + ` || echo failed >&3; } | { head -n "$((l+1))" > ` + q("names") + ` || echo failed >&3; }; } 3>&1)
c=$(sed -n '$=' ` + q("names") + `) && c=${c:-0} && ` + sizeWithin("c", n+1) + ` || return 1
fit=$c; if [ "$c" -gt "$l" ]; then
[ ! -L "$at" ] && head -n "$l" ` + q("names") + ` > ` + q("fit") + ` && mv -f -- ` + q("fit") + ` ` + q("names") + ` || return 1; fit=$l; w=1; fi
echo "$((u+fit))" > ` + q("used") + `
` + shellword.OverFound(swap+` < `+q("names"), `sh -c "$e" _ `+shellword.Quote(tmp)) + ` && [ "$w" = 0 ]; }
`
}

// memoryChunkFiles and memoryChunkBytes bound what [memoryListEach] reads at
// once. 64 files share its programs and 128 took as long; past that it slows,
// since a shell copies its whole list of files with each one it adds. The bytes,
// past which one more file adds at most its own bound, keep what a box holds
// aside within 2 MiB.
const (
	memoryChunkFiles = 64
	memoryChunkBytes = 1 << 20
)

// memoryListEach is the listing's script over the files [memoryFiles] hands it:
// `F`, its path, its size and its bytes for a regular file within the per-file
// bound, `X` for `F` where its owner's executable bit is set, the mode's own and
// never `[ -x ]`, which says no on a noexec mount; `B` and its path for one past
// it; `L` and its path for a link, never followed; `U` and its path for anything else,
// a file that will not read, or a name with a newline. The size is held by its digits
// ([sizePast]), which no 32-bit shell wraps.
//
// NO PROGRAM A FILE ([memoryChunkFiles]): wc sizes a chunk, the shell writes each
// header, one cat joins them and wc sizes the chunk again. One that is not what
// its headers say, a file having changed under it, is read again a file at a
// time ([memoryListOne]).
func memoryListEach(bounds memoryBounds) string {
	limit, chunk := int64(executorkeep.HarnessFileMaxBytes), int64(memoryChunkBytes)
	return "d=$1; shift; lf='\n'\n" + memoryListOne(bounds.alone) +
		// 255 stops xargs, which would go on with the next batch.
		//
		// put writes i files of s bytes with their headers, handed a header and
		// its file in turn, z the size and name of each: sized again once read,
		// since one that grew and one that shrank keep the sum.
		`put() { [ "$i" != 0 ] || return 0; cat -- "$@" 2>/dev/null | head -c "$((s+1))" > "$d/all"; ` +
		`m=$(wc -c < "$d/all") || exit 255; m=${m##* }; wc -c -- "$@" > "$d/after" 2>/dev/null; exec 4< "$d/after"; y=
while [ "$i" != 0 ]; do i=$((i-1)); IFS= read -r v <&4 && IFS= read -r v <&4 || v=; y=$y${v#"${v%%[! ]*}"}$lf; done
if [ "$m" = "$s" ] && [ "$y" = "$z" ]; then cat -- "$d/all" || exit 255; ` +
		`else while [ "$#" != 0 ]; do one "$2"; shift 2; done; fi; s=0; z=; }
` +
		// chunk reads its sizes, and which files are executable, in the order of
		// its files: a line that is not the file's is a later one's, wc having
		// passed over one that went.
		`chunk() { wc -c -- "$@" > "$d/sizes" 2>/dev/null; exec 3< "$d/sizes"
find "$@" -prune -type f -perm -100 > "$d/runs" 2>/dev/null; exec 5< "$d/runs"; r=; l=; i=0; s=0; z=; new=1
for f; do [ -z "$new" ] || { set --; new=; }
[ -n "$r" ] || IFS= read -r r <&5 || r=; k=F; [ "$r" != "$f" ] || { k=X; r=; }; [ -n "$l" ] || IFS= read -r l <&3 || l=
l=${l#"${l%%[! ]*}"}; [ "${l#* }" = "$f" ] || { one "$f"; continue; }; n=${l%% *}; l=
if ` + sizePast("n", limit) + `; then printf 'B%s\0' "$f"; continue; fi
` + sizeWithin("n", limit) + ` || { one "$f"; continue; }
i=$((i+1)); printf "$k"'%s\0%s\0' "$f" "$n" > "$d/$i"; s=$((s+n+${#f}+${#n}+3)); z=$z$n' '$f$lf; set -- "$@" "$d/$i" "$f"
if ` + sizePast("s", chunk) + `; then put "$@"; set --; fi; done; put "$@"; }
` +
		// What a file was when find met it may be a link or a pipe by now; and no
		// stored path holds a newline, which wc's lines could not be told apart by.
		`j=0; new=1; for f; do [ -z "$new" ] || { set --; new=; }
[ -f "$f" ] && [ ! -L "$f" ] && [ -r "$f" ] && [ "${f#*"$lf"}" = "$f" ] || { odd "$f"; continue; }
set -- "$@" "$f"; j=$((j+1))
if [ "$j" = ` + strconv.Itoa(memoryChunkFiles) + ` ]; then chunk "$@"; set --; j=0; fi; done
[ "$j" = 0 ] || chunk "$@"`
}

// memoryListOne is the shell function `one`, which writes the record of one
// file: a copy of it, so what is sized is what is written. Past alone of them
// in a listing, each a byte of the file `alone`, it is unread ([memoryAloneMaxFiles]).
func memoryListOne(alone int) string {
	limit := int64(executorkeep.HarnessFileMaxBytes)
	return `a=$(wc -c < "$d/alone"); a=${a##* }
one() { if [ -f "$1" ] && [ ! -L "$1" ] && ` + sizeWithin("a", int64(alone)-1) + ` && a=$((a+1)) && printf . >> "$d/alone" && head -c ` + strconv.FormatInt(limit+1, 10) + ` -- "$1" > "$d/one" 2>/dev/null; then n=$(wc -c < "$d/one"); n=${n##* }; k=F; [ -z "$(find "$1" -prune -perm -100)" ] || k=X
if ` + sizePast("n", limit) + `; then printf 'B%s\0' "$1"; else printf "$k"'%s\0%s\0' "$1" "$n"; cat -- "$d/one" || exit 255; fi
else odd "$1"; fi; }
odd() { k=U; [ ! -L "$1" ] || k=L; printf "$k"'%s\0' "$1"; }
`
}

// memorySkillHeadBytes is what a clear's listing reads of a skill file: the
// 4,000 characters Hermes reads its name within ([executorkeep.HermesSkillName]), each
// at most four bytes in UTF-8.
const memorySkillHeadBytes = 4000 * 4

// memoryNameEach is a clear's listing script over the files it is handed:
// `F`, its path, a size and that many bytes of a skill file's head, or the whole
// of a file named one of records ([packages.Record]); `L` and its path for a link,
// `B` for every other file, named and never read.
func memoryNameEach(records ...string) string {
	head, read := int64(memorySkillHeadBytes), executorkeep.SkillFile
	for _, record := range records {
		read += `|` + shellword.Quote(record)
	}
	return `shift; for f; do if [ -L "$f" ]; then printf 'L%s\0' "$f"; continue; fi; case ${f##*/} in ` + read + `) ;; *) printf 'B%s\0' "$f"; continue;; esac; ` +
		`if [ ! -f "$f" ]; then printf 'B%s\0' "$f"; continue; fi; ` +
		`n=$(wc -c < "$f" | tr -d ' ') || continue; case ${f##*/} in ` + executorkeep.SkillFile + `) if ` + sizePast("n", head) + `; then n=` +
		strconv.FormatInt(head, 10) + `; fi ;; esac; if ` + sizeWithin("n", int64(executorkeep.HarnessFileMaxBytes)) + `; then :; else printf 'B%s\0' "$f"; ` +
		`continue; fi; printf 'F%s\0%s\0' "$f" "$n"; head -c "$n" -- "$f"; done`
}

// listMemory lists row's scopes in box, whose placed scopes places names,
// keeping what lies in a scope and outside the row's never-carried globs, and
// not looking in a scope of passed ([setupState.passedOver]), of which it names
// what lies beside a keyed one alone.
func listMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	places map[string]string, passed map[string]bool) (memoryRead, error) {
	scopes := memoryListScopes(paths, row, places, passed)
	for i := range scopes {
		scopes[i].above = true
	}
	read, err := listScopes(ctx, box, paths, row, places, scopes, memoryListEach(memoryListBounds), memoryListBounds)
	if err == nil {
		err = row.listParts(ctx, box, paths, passed, &read)
	}
	return read, err
}

// listTaken is [listMemory] as a take lists: each scope's own link entered,
// so a memory directory the run moved behind one is read, never missing, and each
// of skills, the skills a run linked in, as the directory its link leads to. Nothing
// is listed of a scope of outside, the keys beside its own among it: they are
// other people's directories, whose names are not the seat's to read.
func listTaken(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	places map[string]string, skills []string, passed, outside map[string]bool) (memoryRead, error) {
	scopes := slices.DeleteFunc(memoryListScopes(paths, row, places, passed),
		func(s memoryListScope) bool { return outside[s.stored] })
	for i := range scopes {
		s := &scopes[i]
		s.above, s.enter = true, true
		for _, link := range skills {
			if path.Dir(link) == s.stored {
				s.links = append(s.links, path.Join(s.dir, path.Base(link)))
			}
		}
	}
	read, err := listScopes(ctx, box, paths, row, places, scopes, memoryListEach(memoryListBounds), memoryListBounds)
	if err == nil {
		err = row.listParts(ctx, box, paths, bothOf(passed, outside), &read)
	}
	return read, err
}

// listScopes lists scopes of row in box with each ([memoryListCommand]), held to
// bounds, reading at most [memoryListingMaxBytes] of the listing.
func listScopes(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore, places map[string]string,
	scopes []memoryListScope, each string, bounds memoryBounds) (memoryRead, error) {
	cmd := memoryListCommand(row.Root(paths), paths.WorkDir(), paths.memoryListing(), scopes, each, bounds)
	// NAMED BEFORE THE LISTING AND AFTER: a hold taken or let go of while it
	// reads is in one of the two, so no run's text is read as anybody's own.
	if held := heldSkillsShell(row.Root(paths), scopes); held != "" {
		cmd = held + "( " + cmd + "\n) > /dev/null; mlr=$?; " + held + "exit \"$mlr\""
	}
	res, err := box.Exec(ctx, cmd, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return memoryRead{}, fmt.Errorf("executor: listing the seat's memory: %w", err)
	}
	body, err := box.OpenFile(ctx, paths.memoryListing())
	if err != nil {
		return memoryRead{}, fmt.Errorf("executor: reading the listing of the seat's memory: %w", err)
	}
	defer func() { _ = body.Close() }()
	read := memoryRead{files: map[string]string{}, misnamed: map[string]string{}, executable: map[string]bool{},
		held: map[string]bool{}, heldText: map[string]string{}, copied: map[string]bool{}}
	for said := range strings.SplitSeq(res.Stdout, "\x00") {
		if said == "" {
			continue
		}
		dir := said[1:]
		read.held[dir] = read.held[dir] || said[0] == 'O'
		if said[0] == 'C' {
			read.copied[dir] = true
		}
	}
	for _, s := range scopes {
		if !s.besideAlone {
			read.unlisted = append(read.unlisted, s.stored)
		}
	}
	// A KEYED SCOPE IS WHOLE where what lies beside it is too.
	beside, entered := map[string]bool{}, map[string]bool{}
	for _, s := range scopes {
		beside[s.stored] = s.parent != ""
		for _, link := range s.links {
			entered[link] = true
		}
	}
	r := newListingReader(body)
	for {
		rec, err := r.next()
		if err != nil {
			read.passPackages(row)
			return read, nil // its end, or no listing: a scope not ended is in unlisted
		}
		rel := strings.TrimPrefix(rec.name, "./")
		switch rec.kind {
		case 'D':
			delete(beside, rec.name)
			continue
		case 'C', 'E':
			if rec.kind == 'E' && beside[rec.name] {
				continue
			}
			read.unlisted = slices.DeleteFunc(read.unlisted, func(s string) bool { return s == rec.name })
			if rec.kind == 'C' {
				read.inCheckout = append(read.inCheckout, rel)
			}
			continue
		case 'S':
			read.otherKeys = append(read.otherKeys, rel)
			continue
		case 'H':
			read.hidden = append(read.hidden, rec.name)
			continue
		}
		if rec.kind == 'L' && entered[rel] {
			continue // told by the files behind it
		}
		rel = row.toStored(rel, places)
		if inHeld(read.copied, rel) {
			continue
		}
		if _, in := row.scopeOf(paths, rel); !in {
			if _, in = row.inScope(rel); in && !slices.ContainsFunc(strings.Split(rel, "/"), skillRecord) {
				read.never = append(read.never, rel)
			}
			continue
		}
		if _, held := read.held[path.Dir(rel)]; held && path.Base(rel) == executorkeep.SkillFile {
			switch rec.kind {
			case 'F':
				read.heldText[rel] = executorkeep.FileDigest(rec.content)
			case 'B':
				read.heldText[rel] = ""
			default:
				read.heldText[rel] = "-"
			}
			continue
		}
		switch {
		case !executorkeep.ValidHarnessPath(rel) || (rec.kind != 'F' && rec.kind != 'B'):
			read.unread = append(read.unread, rel)
			switch rec.kind {
			case 'L', 'U':
				read.links = append(read.links, rel)
			case 'F':
				read.misnamed[rel], read.executable[rel] = rec.content, rec.executable
			}
		case rec.kind == 'B' || row.isStore(rel) || row.isStoreSide(rel):
			// A STORE OR ITS LOG IS NAMED, never handed on as text.
			read.tooLarge = append(read.tooLarge, rel)
		default:
			read.files[rel] = rec.content
			if rec.executable {
				read.executable[rel] = true
			}
		}
	}
}

// listingRecord is one record of a [memoryListEach] or [memoryNameEach]
// listing: its kind ('F' for a file read, its bytes in content, an `X`
// record's executable bit in executable; 'B', 'L', 'U', 'C', 'D', 'E', 'H' or 'S' for a
// path alone; 'P', 'Q' and 'T' for its parts, [memoryPart]) and its path as the
// box wrote it.
type listingRecord struct {
	kind       byte
	executable bool
	name       string
	content    string
}

// errListingCut is a listing that ends mid-record or holds a record no
// reader knows, past which no record can be trusted to start where it seems.
var errListingCut = errors.New("executor: the listing is cut short or holds a record of no known kind")

// listingReader reads the records of a [memoryListCommand] listing: of each
// part ([memoryPart]) its share of [memoryListingMaxBytes], and no part of a
// scope at a link that is longer than its own.
type listingReader struct {
	whole, part *bufio.Reader
	parts       []listingPart // nil until the lengths are read
	left        *io.LimitedReader
	past        int64 // what is not read of the part left reads
}

// listingPart is a part's length, the bytes of it read, and whether its scope
// is at a link.
type listingPart struct {
	length, share int64
	linked        bool
}

func newListingReader(r io.Reader) *listingReader {
	left := &io.LimitedReader{}
	return &listingReader{whole: bufio.NewReader(r), left: left, part: bufio.NewReader(left)}
}

// next is the next record, io.EOF at the listing's end: a part cut short ends
// at its own, and the next is read from where its length says it ends.
func (l *listingReader) next() (listingRecord, error) {
	if l.parts == nil {
		if err := l.lengths(); err != nil {
			return listingRecord{}, err
		}
		l.left.R = l.whole
	}
	for {
		if rec, err := nextListingRecord(l.part); err == nil && !strings.ContainsRune("PQT", rune(rec.kind)) {
			return rec, nil
		}
		if _, err := io.CopyN(io.Discard, l.whole, l.left.N+l.past); err != nil {
			return listingRecord{}, err
		}
		l.left.N, l.past = 0, 0
		if len(l.parts) == 0 {
			return listingRecord{}, io.EOF
		}
		p := l.parts[0]
		l.parts = l.parts[1:]
		if p.linked && p.share < p.length {
			p.share = 0
		}
		l.left.N, l.past = p.share, p.length-p.share
		l.part.Reset(l.left)
	}
}

// lengths reads the lengths a listing starts with, and gives each part its share.
func (l *listingReader) lengths() error {
	parts := []listingPart{}
	for {
		rec, err := nextListingRecord(l.whole)
		if err != nil {
			return err
		}
		if rec.kind == 'T' {
			break
		}
		n, err := strconv.ParseInt(rec.name, 10, 64)
		if err != nil || n < 0 || n > memoryListingMaxBytes || (rec.kind != 'P' && rec.kind != 'Q') {
			return errListingCut
		}
		parts = append(parts, listingPart{length: n, linked: rec.kind == 'Q'})
	}
	shareListing(parts, memoryListingMaxBytes)
	l.parts = parts
	return nil
}

// shareListing gives each of parts its share of total bytes, in the row's own
// order: an equal one each, and what a shorter part leaves of its own to those
// that are longer. So one scope of any size never costs another its whole read
// but where both are past an equal share.
func shareListing(parts []listingPart, total int64) {
	open := make([]*listingPart, len(parts))
	for i := range parts {
		open[i] = &parts[i]
	}
	for len(open) > 0 {
		each, longer := total/int64(len(open)), []*listingPart(nil)
		for _, p := range open {
			if p.share = min(p.length, each); p.length > each {
				longer = append(longer, p)
			} else {
				total -= p.length
			}
		}
		if len(longer) == len(open) {
			return
		}
		open = longer
	}
}

// nextListingRecord reads the next record of a listing from r, io.EOF at its
// end. It is the ONE reader of the listing's kinds: a kind one reader skipped
// by its name alone would leave its bytes to be parsed as further records.
func nextListingRecord(r *bufio.Reader) (listingRecord, error) {
	kind, err := r.ReadByte()
	if errors.Is(err, io.EOF) {
		return listingRecord{}, io.EOF
	}
	if err != nil {
		return listingRecord{}, errListingCut
	}
	name, err := r.ReadString(0)
	if err != nil {
		return listingRecord{}, errListingCut
	}
	rec := listingRecord{kind: kind, name: strings.TrimSuffix(name, "\x00")}
	switch kind {
	case 'B', 'L', 'U', 'C', 'D', 'E', 'H', 'P', 'Q', 'S', 'T':
		return rec, nil
	case 'F', 'X':
		rec.kind, rec.executable = 'F', kind == 'X'
	default:
		return listingRecord{}, errListingCut
	}
	size, err := r.ReadString(0)
	n, convErr := strconv.Atoi(strings.TrimSuffix(size, "\x00"))
	if err != nil || convErr != nil || n < 0 || n > executorkeep.HarnessFileMaxBytes {
		return listingRecord{}, errListingCut
	}
	buf := make([]byte, n)
	if _, err = io.ReadFull(r, buf); err != nil {
		return listingRecord{}, errListingCut
	}
	rec.content = string(buf)
	return rec, nil
}

// clearMemory removes the box's record of an earlier launch's restore and,
// where this launch carries the seat's memory, empties its scopes: the
// stored set is the seat's memory, and what an earlier job left in the box
// was taken at its end or is lost with it. A shared scope keeps what its
// owners are shown to own ([Runner.clearShared]). The setup listing is had
// whether or not the seat's memory was read, for the jobs after this one. A
// placed scope is placed here, for the restore ([Runner.placeMemory]), and
// emptied where this launch places it and where the last one recorded it: a
// run that moved it left the seat's memory there, which its take took. One that
// stands outside the box's home is not emptied ([memoryStore.scopesOutside]), nor
// one at a link the box's setup left ([noteSetupLinks]) or among a repository's files
// ([repoScopes]).
func (r *Runner) clearMemory(ctx context.Context, box sandbox.Sandbox, paths Paths,
	req sandbox.RunRequest, stated string) (memoryCleared, error) {
	row, on := memoryOf(r.harness.Name())
	var setup memoryCleared
	var sides map[string]homeSide
	var prior priorMemory
	var facts memoryFacts
	var links, linked map[string]bool // the setup's links that stand, and the scopes at them
	seat := map[string]bool{}         // what this launch restores, and what the last one did
	if on {
		var err error
		if sides, err = row.scopeSides(ctx, box, paths, nil); err != nil {
			return memoryCleared{}, err
		}
		rec, err := setupRecord(ctx, box, paths, req.MemorySetup)
		if err != nil {
			return memoryCleared{}, err
		}
		seat = r.restored(rec)
		if prior, err = r.priorPlaces(ctx, box, paths, row); err != nil {
			return memoryCleared{}, err
		}
		var noted []string
		var unsure bool
		if facts, noted, unsure, err = r.notedLinks(ctx, box, paths, row, req, rec, prior); err != nil {
			return memoryCleared{}, err
		}
		here := map[string]string{} // where this launch places what a folder around it is not
		if facts.Paths.Home != "" {
			here, _ = row.memoryPlaces(facts)
		}
		if setup.repos, err = r.checkoutScopes(ctx, box, paths, row, here, prior.places); err != nil {
			return memoryCleared{}, err
		}
		if links, err = (&memoryLaunch{SetupLinks: noted}).setupLinksNow(ctx, box, paths); err != nil {
			return memoryCleared{}, err
		}
		linked = row.behindLinks(paths, nil, links)
		outside, apart := setup.repos.none(notInside(sides)), bothOf(linked, setup.repos.both())
		if err = r.letGoOfDeadSkills(ctx, box, paths, row, bothOf(outside, apart)); err != nil {
			return memoryCleared{}, err
		}
		if setup.setupState, err = memorySetup(ctx, box, paths, row.apartFrom(here, prior.places), req.MemorySetup, rec,
			outside, apart); err != nil {
			return memoryCleared{}, err
		}
		setup.Links, setup.Unsure = noted, unsure
		setup.Lost = map[string]bool{}
		for _, s := range req.MemorySetup.Reverted.Lost {
			setup.Lost[s] = true
		}
	}
	on = on && req.Memory != nil
	if on {
		var err error
		if row, setup.placing, err = placeMemory(ctx, box, paths, row, facts, links); err != nil {
			return memoryCleared{}, err
		}
		for dir := range setup.placing.places {
			if setup.repos.holds(setup.placing.dirs[dir]) { // as a fixed one of [repoScopes.In]
				delete(setup.placing.places, dir)
				setup.placing.left[dir] = executorkeep.LeftInCheckout
			}
		}
		linked = row.behindLinks(paths, setup.placing.places, links)
	}
	q := shellword.Quote
	cmd := setAsideRecord(paths) + "\n" + clearLaunchFiles(paths.WorkDir(), paths.memoryLaunchFiles()...) + "\n" +
		homeInsideShell(paths.Home)
	if on {
		for i, s := range row.Scopes {
			if slices.Contains(setup.repos.In, s.stored()) {
				continue
			}
			if s.Shared {
				if s.File && s.Part == nil && sides[s.stored()] == homeInside && !linked[s.stored()] {
					cmd += "\nif " + directoryAt(path.Join(row.Root(paths), s.at())) + "; then printf 'U%s%s\\0' " +
						strconv.Itoa(int(homeInside)) + " " + q(s.stored()) + "; fi"
				}
				continue // cleared below ([Runner.clearShared])
			}
			here := s.at()
			if s.Place != nil {
				here = setup.placing.places[s.Dir]
			}
			was := prior.row.Scopes[i].at()
			if s.Place != nil {
				was = prior.places[s.Dir]
			}
			for _, d := range dirsOf(here, was) {
				dir := path.Join(row.Root(paths), d)
				if meetsLink(dir, links) || setup.repos.holds(dir) {
					continue
				}
				rm := "rm -rf -- " + q(dir)
				if s.File {
					rm = "rm -f -- " + q(dir) // a link goes, its target stays; a directory stands
				}
				rm = clearLinkNamed(dir, rm)
				if checkout := s.inCheckout(paths, dir); checkout != "" {
					rm = "{ " + checkout + " || " + rm + "; }"
				}
				// A DIRECTORY THE CLEAR CANNOT EMPTY leaves its scope out, never the
				// launch: it is the run's to break, and the rest of the memory stands.
				// A place no longer used that will not empty is merely left. JUDGED IN
				// THE COMMAND THAT EMPTIES, so nothing outside the home is.
				inside := "crinhome " + q(path.Dir(dir))
				if d != here {
					cmd += "\n{ " + inside + " && " + rm + "; } || :"
				} else {
					cmd += "\n" + inside + "; crat=$?; if [ $crat != 0 ] || ! { " + rm + "; }; then printf 'U%s%s\\0' $crat " + q(s.stored()) + "; fi"
				}
			}
		}
	}
	res, err := box.Exec(ctx, cmd, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return setup, fmt.Errorf("executor: emptying the seat's memory: %w", err)
	}
	if !on {
		return setup, nil
	}
	left := map[homeSide][]string{}
	leave := func(side homeSide, stored string) {
		if !slices.Contains(setup.uncleared, stored) {
			setup.uncleared, left[side] = append(setup.uncleared, stored), append(left[side], stored)
		}
	}
	for rec := range strings.SplitSeq(res.Stdout, "\x00") {
		if logLinkReplaced(ctx, box, r.harness.Name(), rec) || len(rec) < 2 || rec[0] != 'U' {
			continue
		}
		leave(homeSide(rec[1]-'0'), rec[2:])
	}
	for _, s := range row.Scopes {
		if linked[s.stored()] && !slices.Contains(setup.repos.In, s.stored()) {
			leave(homeLinked, s.stored())
		}
	}
	if err = r.placeAlso(ctx, box, paths, row, stated, prior, &setup.placing); err != nil {
		return memoryCleared{}, err
	}
	for _, s := range row.Scopes {
		if side := sides[s.stored()]; s.Shared && side != homeInside {
			leave(side, s.stored())
		}
	}
	for _, s := range row.Scopes { // one named outside the home, which no command looked at
		if s.Place != nil && setup.placing.left[s.Dir] == executorkeep.LeftOutsideHome {
			left[homeOutside] = append(left[homeOutside], s.stored())
		}
	}
	logLeftAlone(ctx, box, r.harness.Name(), left, setup.placing.by)
	unseen := slices.DeleteFunc(slices.Sorted(maps.Keys(setup.Unseen)),
		func(s string) bool { return slices.Contains(setup.uncleared, s) })
	var unknown []string
	for _, s := range slices.Sorted(maps.Keys(setup.Unknown)) {
		if !slices.Contains(setup.uncleared, s) {
			unknown = append(unknown, s)
		}
	}
	logLeft(ctx, box, r.harness.Name(), unknown, nil, "what the box's setup left there could not be listed: it holds more than a "+
		"launch lists or a name that is not UTF-8, or the box's record of it is gone. The seat's files are neither put there nor taken "+
		"from there, and no next turn takes the box: a new one lists it again")
	logLeft(ctx, box, r.harness.Name(), unseen, nil, "what the box's setup left there could not be read as the box was made (hidden, "+
		"another run's skill stood over it, the harness's state is no JSON object, or its own folder holds more than a launch lists or "+
		"a name that is not UTF-8): "+
		"while this box is kept the seat's files are neither put there nor taken from there, and a new box gets them again, unless "+
		"its setup leaves the same there")
	alone := bothOf(bothOf(notInside(sides), linked), bothOf(setup.repos.both(), setup.Unseen))
	for s := range setup.Unknown {
		alone[s] = true
	}
	for _, f := range req.Memory.Files {
		seat[f.Path] = true
	}
	// A PACKAGE THIS LAUNCH GIVES ITS RUN NONE OF, for another's name, does not stand.
	texts := textsOf(req.Memory.Files)
	for _, p := range row.rivals(texts, func(string) bool { return false }) {
		delete(texts, p)
	}
	cleared, err := r.clearShared(ctx, box, paths, row.apartFrom(setup.placing.places, prior.places), setup.Files,
		memorySeat{files: seat, texts: texts, launching: true}, alone)
	maps.Copy(setup.Lost, cleared.lost)
	for _, s := range cleared.cut {
		setup.Unseen[s] = true
	}
	logLeft(ctx, box, r.harness.Name(), cleared.cut, nil, "the harness's own folder holds more files than a launch lists, so which "+
		"are the box's setup's and which an earlier run left is not known: while this box is kept the seat's files are neither put "+
		"there nor taken from there, and a new box gets them again")
	return setup, err
}

// restored is each file rec, the record of a box's last launch, says it
// restored: the seat's, so a clear leaves none of it, though the seat has
// since deleted one its harness would call its own.
func (r *Runner) restored(rec memoryLaunch) map[string]bool {
	out := map[string]bool{}
	if rec.Harness == r.harness.Name() {
		for p := range rec.Base {
			out[p] = true
		}
	}
	return out
}

// logLeftAlone logs the scopes a launch neither emptied nor restores, left, by
// why: the take's one reason ([executorkeep.LeftPlaceUnusable]) reads alike for
// a person's directory elsewhere and for one the box failed at. by is the setting
// that chose a scope's place. IT ADVISES NOTHING: a person who moved their
// directory into the home would have the next launch empty it.
func logLeftAlone(ctx context.Context, box sandbox.Sandbox, harness string, left map[homeSide][]string, by map[string]string) {
	for side, why := range map[homeSide]string{
		homeInside: "the box could not empty the directory, so the seat's memory is neither restored nor taken there",
		homeOutside: "the directory, or the harness's state, really lies outside the box's home, so it may be a person's and another box's: " +
			"the launch empties and restores nothing there, and nothing is taken from it, as the run works or at its end",
		homeUnknown: "the directory is behind a link that leads nowhere the box can enter, or the box cannot enter its home: " +
			"the launch empties and restores nothing there, and nothing is taken from it, as the run works or at its end",
		homeLinked: "the directory is a link the box's setup made or, of the harness's own folder and state, a run may have, so " +
			"what it leads to may be a person's: the launch empties and restores nothing there, and nothing is taken from it, as " +
			"the run works or at its end",
	} {
		logLeft(ctx, box, harness, left[side], by, why)
	}
}

// logLeft logs scopes, where there are any, as left alone, and why, with each setting
// of by that put one of them where it is.
func logLeft(ctx context.Context, box sandbox.Sandbox, harness string, scopes []string, by map[string]string, why string) {
	if len(scopes) == 0 {
		return
	}
	said := []any{"harness", harness, "scopes", scopes, "sandbox_id", box.ID(), "detail", why}
	settings := map[string]bool{}
	for _, s := range scopes {
		if by[s] != "" {
			settings[by[s]] = true
		}
	}
	if len(settings) > 0 {
		said = append(said, "settings", slices.Sorted(maps.Keys(settings)))
	}
	log.WarnContext(ctx, "harness_memory_left_alone", said...)
}

// dirsOf is each of dirs named, once.
func dirsOf(dirs ...string) []string {
	var out []string
	for _, d := range dirs {
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// clearLinkNamed is rm, a command removing what stands at dir, printing where
// a link there led once it is gone: `L`, dir, a newline and the link's target,
// NUL-ended.
func clearLinkNamed(dir, rm string) string {
	q := shellword.Quote
	return `{ to=; [ ! -L ` + q(dir) + ` ] || to=L$(readlink -- ` + q(dir) + ` 2>/dev/null); ` + rm +
		` && { [ -z "$to" ] || printf 'L%s\n%s\0' ` + q(dir) + ` "${to#L}"; }; }`
}

// logLinkReplaced logs rec, one [clearLinkNamed] printed, and reports whether
// it is one.
func logLinkReplaced(ctx context.Context, box sandbox.Sandbox, harness, rec string) bool {
	at, ok := strings.CutPrefix(rec, "L")
	if !ok {
		return false
	}
	dir, target, _ := strings.Cut(at, "\n")
	log.InfoContext(ctx, "harness_memory_link_replaced", "harness", harness, "link", dir,
		"target", redact.Secrets(target), "sandbox_id", box.ID(),
		"detail", "a launch restores the seat's memory at a path of its own, never behind a link; "+
			"what the link led to is untouched")
	return true
}

// memoryCleared is what a launch's clear hands its restore: what it knows of
// the box's setup, and where it placed the row's placed scopes.
type memoryCleared struct {
	setupState
	placing memoryPlacing

	// uncleared is each scope, stored, whose directory the clear could not
	// empty (a subdirectory it cannot enter), or that stands outside the box's
	// home: neither restored nor taken
	// ([memoryLaunch.Uncleared]).
	uncleared []string

	repos repoScopes // as [Runner.checkoutScopes] finds them
}

// repoScopes is which of a row's scopes in the workspace, stored, are among a repository's
// files at this launch or were at an earlier one in the box ([Runner.checkoutScopes]).
type repoScopes struct {
	// dirs is each directory in the workspace, absolute, that is a checkout or was.
	dirs []string

	// In is each that lies in a checkout: the repository's alone, neither emptied,
	// restored nor taken ([executorkeep.LeftInCheckout]).
	In []string

	// Beside is each shared one of a workspace that is itself a checkout, the seat's files
	// there being its own all the same ([memoryScope.WorkspaceRepo]). They are restored and
	// taken, but WHAT STANDS THERE MAY BE WORK IN THAT REPOSITORY: no launch removes a file or
	// puts one back, so none is told to be the setup's either. What stands as the seat has it
	// is the seat's ([memoryStore.standing]).
	Beside []string
}

// holds reports whether abs lies in one of those checkouts, the workspace's own included.
func (s repoScopes) holds(abs string) bool {
	return slices.ContainsFunc(s.dirs, func(dir string) bool { return within(abs, dir) })
}

// both is each of either.
func (s repoScopes) both() map[string]bool {
	out := map[string]bool{}
	for _, stored := range slices.Concat(s.In, s.Beside) {
		out[stored] = true
	}
	return out
}

// none is scopes but for those of either.
func (s repoScopes) none(scopes map[string]bool) map[string]bool {
	out := maps.Clone(scopes)
	for stored := range s.both() {
		delete(out, stored)
	}
	return out
}

// priorMemory is where the box's last launch placed row's placed scopes, and
// the stated places it restored them to as well; and the row as it kept it
// ([memoryStore.recorded]).
type priorMemory struct {
	places, also map[string]string
	row          memoryStore
}

// checkoutScopes is which of row's scopes are among a repository's files: in a directory
// of the workspace that is a checkout now, or that a launch in this box found to be one, a
// `.git` the run has since removed making nothing there the seat's. EVERY LAUNCH LOOKS,
// whether or not the seat's memory was read, since its run may be the one to remove it,
// and what it finds is kept before that run starts, for whichever harness is next
// ([repositoriesFound]). It looks at each scope's directory and above it, a placed
// one's where one of places has it.
func (r *Runner) checkoutScopes(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	places ...map[string]string) (repoScopes, error) {
	ws := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	var looks []string
	look := func(dir string) {
		for at := dir; within(at, ws); at = path.Dir(at) {
			if !slices.Contains(looks, at) {
				looks = append(looks, at)
			}
		}
	}
	for _, s := range row.Scopes {
		for _, in := range append(places, nil) {
			if dir, ok := s.inBox(in); ok {
				look(path.Join(row.Root(paths), dir))
			}
		}
	}
	if len(looks) == 0 {
		return repoScopes{}, nil
	}
	repos, err := repositoriesFound(ctx, box, paths)
	if err != nil {
		return repoScopes{}, err
	}
	var cmd strings.Builder
	for _, dir := range looks {
		if !slices.Contains(repos.dirs, dir) {
			cmd.WriteString("if " + holdsGit(dir) + "; then printf '%s\\0' " + shellword.Quote(dir) + "; fi\n")
		}
	}
	res, err := box.Exec(ctx, cmd.String()+":", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return repoScopes{}, fmt.Errorf("executor: finding which of the box's directories are a repository's: %w", err)
	}
	known := len(repos.dirs)
	for dir := range strings.SplitSeq(res.Stdout, "\x00") {
		if slices.Contains(looks, dir) {
			repos.dirs = append(repos.dirs, dir)
		}
	}
	for _, s := range row.Scopes {
		dir, fixed := s.inBox(nil)
		abs := path.Join(row.Root(paths), dir)
		switch {
		case !fixed || !repos.holds(abs):
		case s.WorkspaceRepo || slices.ContainsFunc(repos.dirs, func(d string) bool { return d != ws && within(abs, d) }):
			repos.In = append(repos.In, s.stored())
		case s.Shared:
			repos.Beside = append(repos.Beside, s.stored())
		}
	}
	if len(repos.dirs) == known {
		return repos, nil
	}
	at := paths.memoryCheckouts()
	raw, err := json.Marshal(repos.dirs)
	if err != nil {
		return repoScopes{}, err
	}
	if err = execOK(ctx, box, clearLaunchFiles(paths.WorkDir(), at), "clearing "+path.Base(at)); err != nil {
		return repoScopes{}, err
	}
	if err = box.WriteFile(ctx, at, raw); err != nil {
		return repoScopes{}, fmt.Errorf("executor: keeping which of the box's directories are a repository's: %w", err)
	}
	return repos, nil
}

// repositoriesFound is each directory of the workspace that a launch in this box found to be a checkout
// ([Paths.memoryCheckouts]), its launch's own among them once [Runner.clearMemory] has looked. The file is the
// run's to break, as the box's other records are: one that does not read is none kept, and what it names
// outside the workspace is nothing.
func repositoriesFound(ctx context.Context, box sandbox.Sandbox, paths Paths) (repoScopes, error) {
	raw, err := box.ReadFile(ctx, paths.memoryCheckouts())
	if err != nil && !setupRecordRefused(err) {
		return repoScopes{}, fmt.Errorf("executor: reading which of the box's directories are a repository's: %w", err)
	}
	var kept []string
	_ = json.Unmarshal(raw, &kept)
	return repoScopes{dirs: slices.DeleteFunc(kept, func(dir string) bool {
		return !within(dir, path.Join(paths.Home, sandbox.WorkspaceSubdir))
	})}, nil
}

// memoryLaunchFiles is what a launch's memory setup clears once it has read
// the box's record of the last ([Runner.priorPlaces]): that record, and what
// the setup stages and names for the run.
func (p Paths) memoryLaunchFiles() []string {
	return []string{p.memoryLaunchRecord(), p.memoryListing(), p.memoryOwnerRead(), p.memorySetupRead(), p.memoryStoreRead(),
		p.memorySettingsRead(), p.memoryAnnounced(), p.memorySavesDir(), p.CodexRemembered(), p.codexRememberIDs(),
		p.codexRememberedAnswer(), p.codexRememberedControl()}
}

// setAsideRecord moves the box's record of its last launch's memory aside, for the revert
// of a box whose launch ends before it writes its own ([setupRecord]): without one the box
// would go, the work in it too. MOVED, NOT LEFT, since a take that read it would name what
// the clear has emptied as the run's removals.
func setAsideRecord(paths Paths) string {
	q := shellword.Quote
	rec, last := q(paths.memoryLaunchRecord()), q(paths.memoryLaunchLast())
	return "if [ -f " + rec + " ] && [ ! -L " + rec + " ]; then " + clearLaunchFiles(paths.WorkDir(), paths.memoryLaunchLast()) +
		"; mv -f -- " + rec + " " + last + "; fi"
}

// clearLaunchFiles removes files the engine keeps, stages or leaves in the
// box, whatever a run left at one: a directory, a subdirectory it cannot
// enter (made enterable first, the run's files being the box user's). For a
// path below within (the work directory) and naming no `..`, it first opens
// each directory from within down to the path's parent, which a run may have
// locked. It opens nothing through a link and removes a link at a path, never
// its target; a link a run left in a parent it did not open is still followed
// by `rm`, as the box's own user, so with nothing gained. It removes every one
// it can, starting nothing for one that is not there ([mayStand]), then exits 1
// where one stayed.
func clearLaunchFiles(within string, files ...string) string {
	q := shellword.Quote
	quoted := make([]string, len(files))
	for i, f := range files {
		quoted[i] = q(f)
	}
	return "cl=0; clo=; for f in " + strings.Join(quoted, " ") + `; do case $f in ..|../*|*/../*|*/..) ;; ` + q(within) + `/*) clp=` +
		q(within) + `; clr=${f#"$clp"/}; while [ -d "$clp" ] && [ ! -L "$clp" ]; do case $clo in *"|$clp|"*) ;; ` +
		`*) chmod u+rwx -- "$clp" 2>/dev/null; clo="$clo|$clp|" ;; esac; case $clr in */*) ` +
		`clp=$clp/${clr%%/*}; clr=${clr#*/} ;; *) break ;; esac; done ;; esac; ` +
		`if [ -d "$f" ] && [ ! -L "$f" ]; then chmod -R u+rwx -- "$f" 2>/dev/null; fi; hdf=$f; ! ` + mayStand + ` || rm -rf -- "$f" || cl=1; done; ` +
		`[ "$cl" = 0 ] || exit 1`
}

// priorPlaces is where the box's record of its last launch placed row's
// placed scopes and their stated places, held as a take holds them
// ([memoryStore.recordedPlaces], [memoryStore.recordedAlso]); none where
// there is no record of this harness's, or what a run left in its place
// ([setupRecordRefused]).
func (r *Runner) priorPlaces(ctx context.Context, box sandbox.Sandbox, paths Paths,
	row memoryStore) (priorMemory, error) {
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	switch {
	case err != nil && setupRecordRefused(err):
		return priorMemory{row: row}, nil
	case err != nil:
		return priorMemory{}, fmt.Errorf("executor: reading the box's record of its last memory restore: %w", err)
	}
	var rec memoryLaunch
	_ = json.Unmarshal(raw, &rec) // one that does not read is no record, as a take reads it
	if rec.Harness != r.harness.Name() {
		return priorMemory{row: row}, nil
	}
	row = row.recorded(rec)
	places, _ := row.recordedPlaces(rec.Places, rec.Left)
	return priorMemory{places: places, also: row.recordedAlso(paths, rec.Also, places), row: row}, nil
}

// RevertSetup brings a box taken for a next turn, kept or sealed, back to its
// last setup in its shared memory scopes before its take runs the steps again
// ([sandbox.SetupReverter]): each emptied of everything but what the listing
// of the launch whose record digest from names holds, judged and put back as
// a clear does from that launch's copy, the harness's own files kept as a
// clear keeps them, and one among a repository's files left as it stands ([repoScopes]).
// A record not the engine's or refused, for any harness, or one shared
// scope in the home whose listing is unknown, is [sandbox.ErrSetupUnknown]; a box that did
// not answer, the read's error. A LINK A RUN MADE at any scope's directory goes first
// ([Runner.dropRunLinks]).
func (r *Runner) RevertSetup(ctx context.Context, box sandbox.Sandbox, from string) (sandbox.SetupReverted, error) {
	box = homeFiles(box)
	row, on := memoryOf(r.harness.Name())
	if !on {
		return sandbox.SetupReverted{}, nil
	}
	paths, src := PathsFor(box), sandbox.MemorySetup{From: from}
	rec, err := setupRecord(ctx, box, paths, src)
	if err != nil {
		return sandbox.SetupReverted{}, err
	}
	places, _ := row.recorded(rec).recordedPlaces(rec.Places, rec.Left)
	repos, err := r.checkoutScopes(ctx, box, paths, row, places)
	if err != nil {
		return sandbox.SetupReverted{}, err
	}
	links, err := r.dropRunLinks(ctx, box, paths, row, rec, repos)
	if err != nil || !slices.ContainsFunc(row.Scopes, func(s memoryScope) bool { return s.Shared }) {
		return sandbox.SetupReverted{}, err
	}
	outside, err := row.scopesOutside(ctx, box, paths, nil)
	if err != nil {
		return sandbox.SetupReverted{}, err
	}
	outside = repos.none(outside)
	apart := bothOf(row.behindLinks(paths, nil, links), repos.both())
	if err = r.letGoOfDeadSkills(ctx, box, paths, row, bothOf(outside, apart)); err != nil {
		return sandbox.SetupReverted{}, err
	}
	row = row.apartFrom(places)
	setup, err := memorySetup(ctx, box, paths, row, src, rec, outside, apart)
	switch {
	case err != nil:
		return sandbox.SetupReverted{}, err
	case len(setup.Unknown) > 0:
		// WHAT THE LAST RUN LEFT IN ONE CAN'T BE EMPTIED: the next would load it.
		return sandbox.SetupReverted{}, fmt.Errorf("%w: %s was not listed whole", sandbox.ErrSetupUnknown,
			strings.Join(slices.Sorted(maps.Keys(setup.Unknown)), ", "))
	}
	// WHAT THE REVERT PASSES OVER IS UNSEEN FROM HERE ON: the steps may bring it
	// back into the home with the seat's restored files in it.
	maps.Copy(outside, setup.Unseen)
	cleared, err := r.clearShared(ctx, box, paths, row, setup.Files, memorySeat{files: r.restored(rec), launching: true}, bothOf(outside, apart))
	if err == nil && len(cleared.cut) > 0 {
		// THE SETUP LEFT FEWER, so it is the last run's files that fill it: likewise.
		err = fmt.Errorf("%w: %s holds more files than a revert lists", sandbox.ErrSetupUnknown, strings.Join(cleared.cut, ", "))
	}
	unseen := sharedOf(row, outside)
	for _, s := range cleared.hidden {
		unseen[s] = true
		delete(cleared.lost, s)
	}
	return sandbox.SetupReverted{Lost: slices.Sorted(maps.Keys(cleared.lost)), Unseen: slices.Sorted(maps.Keys(unseen))}, err
}

// RevertsSetup implements [sandbox.SetupReverter]: a harness with a memory directory in
// the box, shared with its setup or not, since the setup may have left a link at any.
func (r *Runner) RevertsSetup() bool {
	_, on := memoryOf(r.harness.Name())
	return on
}

var _ sandbox.SetupReverter = (*Runner)(nil)

// letGoOfDeadSkills puts back what stood at each skill of row's shared scopes
// that only dead runs still hold ([dropDeadSkills]), before a listing: a dead
// run's text is no owner's, and what it held is. One that will not go back is
// left held, so passed over, and logged. No scope of apart is looked in.
func (r *Runner) letGoOfDeadSkills(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	apart map[string]bool) error {
	for _, s := range sharedListScopes(paths, row, apart) {
		if !s.skills {
			continue
		}
		dir := path.Join(row.Root(paths), s.dir)
		res, err := box.Exec(ctx, dropDeadSkills(dir), sandbox.ExecOptions{})
		if err != nil {
			return fmt.Errorf("executor: letting go of the skills dead runs hold in %s: %w", dir, err)
		}
		logHoldSaid(ctx, "skills", dir, res.Stderr)
	}
	return nil
}

// sharedCleared is what [Runner.clearShared] says of scopes, by stored path: those whose
// setup was lost, those hidden from above, and a harness's folders that hold more files
// than a listing reads, each left as it stands.
type sharedCleared struct {
	lost        map[string]bool
	hidden, cut []string
}

// clearShared empties row's shared scopes in box of everything no owner is
// shown to own, ON A FIRST LAUNCH TOO: what another seat or an older build
// left there would otherwise load into this seat's run, and be taken for its
// own. Kept are the harness's own files ([memoryStore.Others]), never one of
// seat nor what stands in its way, and its state ([memoryStore.Never]), every
// skill another box's run holds, whose own it puts back ([memoryRead.held]), each
// package from a source of the seat's (memorypackages.go), and
// the box's setup (setup, [memorySetup]) as [judgeSetup] finds it. A directory
// emptied is removed. None of alone is touched: one not the box's
// ([memoryStore.scopesOutside]), among a repository's files ([repoScopes]) or of a setup
// no listing saw ([setupState.Unseen]).
func (r *Runner) clearShared(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	setup map[string]setupFile, seat memorySeat, alone map[string]bool) (sharedCleared, error) {
	setup, lost, err := row.clearParts(ctx, box, paths, setup, alone)
	if err != nil {
		return sharedCleared{}, err
	}
	cleared, err := r.clearSharedDirs(ctx, box, paths, row, setup, seat, alone)
	cleared.lost = bothOf(cleared.lost, lost)
	return cleared, err
}

// clearSharedDirs is [Runner.clearShared] of the scopes that are directories.
func (r *Runner) clearSharedDirs(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	setup map[string]setupFile, seat memorySeat, alone map[string]bool) (sharedCleared, error) {
	setup = maps.Clone(setup)
	maps.DeleteFunc(setup, func(f string, _ setupFile) bool {
		s, in := row.scopeOfHome(paths, f)
		return in && alone[s.stored()]
	})
	scopes := sharedListScopes(paths, row, alone)
	if len(scopes) == 0 {
		return sharedCleared{}, nil
	}
	read, err := listScopes(ctx, box, paths, row, nil, scopes, memoryNameEach(row.packageRecords()...), memoryListBounds)
	if err != nil {
		return sharedCleared{}, err
	}
	cut := slices.DeleteFunc(slices.Clone(read.unlisted), func(s string) bool { return !row.isFolder(s) })
	if len(read.unlisted) > len(cut) {
		return sharedCleared{}, fmt.Errorf("executor: the seat's shared memory scopes under %s could not be listed whole: nothing in "+
			"them can be shown to be the harness's, the setup's or the seat's. Where they hold more than a clear lists "+
			"(%d files, or %d bytes of names), empty them in the box's setup or image; where the image has no xargs, add it",
			row.Root(paths), memoryListingMaxFiles, memoryListingMaxBytes)
	}
	if len(cut) > 0 {
		alone = bothOf(alone, nil)
		for _, s := range cut {
			alone[s] = true
		}
		rest, restErr := r.clearSharedDirs(ctx, box, paths, row, setup, seat, alone)
		rest.cut = cut
		return rest, restErr
	}
	keepSetup, putBack, lost, err := judgeSetup(ctx, box, paths, row, setup, read)
	if err != nil {
		return sharedCleared{}, err
	}
	var own harnessOwn
	if row.Others != nil {
		if own, err = row.Others(ctx, box, paths, read, seat); err != nil {
			return sharedCleared{}, err
		}
	}
	// WHAT STANDS WHERE A FILE OF THE SEAT'S GOES is no harness's: a link or a
	// file at one of its directories, or a directory at the file.
	seatDirs := map[string]bool{}
	for f := range seat.files {
		for dir := path.Dir(f); dir != "." && !seatDirs[dir]; dir = path.Dir(dir) {
			seatDirs[dir] = true
		}
	}
	inSeatsWay := func(p string) bool {
		if seatDirs[p] {
			return true
		}
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if seat.files[dir] {
				return true
			}
		}
		return false
	}
	root := row.Root(paths)
	listed := read.listed()
	// WHAT STANDS WHERE THE SETUP HAD A DIRECTORY, a link to one included, is
	// no owner's: the setup's files are put back in a directory of their own.
	setupDirs := map[string]bool{}
	for f := range setup {
		for dir := path.Dir(f); dir != "." && !setupDirs[dir]; dir = path.Dir(dir) {
			setupDirs[dir] = true
		}
	}
	kept := map[string]bool{}
	for p := range listed {
		at := row.homeRel(paths, p)
		kept[p] = keepSetup[at] || inHeld(read.held, p) || (!setupDirs[at] && !inSeatsWay(p) && own.files[p]) ||
			row.fromSource(paths, read, p, seat.texts[p])
	}
	// A SKILL NO OWNER NAMES GOES WHOLE, its never-listed state (.git, its
	// dependencies) with it, unless something kept lies under it.
	whole := row.packagesGone(paths, read, kept, setup, putBack)
	var keptPaths []string
	for p, k := range kept {
		if k {
			keptPaths = append(keptPaths, p)
		}
	}
	for p := range listed {
		s, _ := row.scopeOf(paths, p)
		if dir := path.Dir(p); s.Kind == executorkeep.FileSkill && executorkeep.IsSkillFile(p) && !kept[p] &&
			!slices.ContainsFunc(keptPaths, func(k string) bool { return within(k, dir) }) {
			whole = append(whole, dir)
		}
	}
	// WHAT A HARNESS'S FOLDER HELD goes with the directories it leaves empty, and no other of
	// its empty ones, which are its harness's to make.
	emptied := map[string]bool{}
	var gone, cmds []string
	for _, p := range slices.Sorted(maps.Keys(listed)) {
		if kept[p] || slices.ContainsFunc(whole, func(dir string) bool { return within(p, dir) }) {
			continue
		}
		s, _ := row.scopeOf(paths, p)
		if s.File { // a directory there stands, and leaves the scope out ([Runner.clearMemory])
			at := path.Join(root, p)
			cmds = append(cmds, "{ "+directoryAt(at)+" || rm -f -- "+shellword.Quote(at)+"; }")
			continue
		}
		gone = append(gone, "-f -- "+shellword.Quote(path.Join(root, p)))
		if s.Folder != nil {
			for dir := path.Dir(p); dir != s.at() && within(dir, s.at()); dir = path.Dir(dir) {
				emptied[dir] = true
			}
		}
	}
	for _, dir := range slices.Sorted(slices.Values(whole)) {
		gone = append(gone, "-rf -- "+shellword.Quote(path.Join(root, dir)))
	}
	q := shellword.Quote
	for _, rm := range gone {
		cmds = append(cmds, "rm "+rm)
	}
	for _, s := range scopes {
		if s.walk != "" || s.file {
			continue
		}
		dir := q(path.Join(root, s.dir))
		cmds = append(cmds, `if [ -d `+dir+` ]; then `+
			shellword.OverFound(`find `+dir+` -depth -mindepth 1 -type d -print0`, `rmdir --`)+` 2>/dev/null; fi; :`)
	}
	for _, dir := range slices.Backward(slices.Sorted(maps.Keys(emptied))) { // the deepest first
		cmds = append(cmds, "{ rmdir -- "+q(path.Join(root, dir))+" 2>/dev/null || :; }")
	}
	if err := execEach(ctx, box, cmds, "emptying the seat's shared memory of what no owner names"); err != nil {
		return sharedCleared{}, err
	}
	// THE SETUP'S PUT BACK LAST, over whatever the clear left at its paths.
	return sharedCleared{lost: lost, hidden: read.hidden}, putBackSetup(ctx, box, paths, putBack)
}

// putBackSetup puts each of files, paths under the box's home
// [judgeSetup] answered, back from the setup's copy, its mode kept.
func putBackSetup(ctx context.Context, box sandbox.Sandbox, paths Paths, files []string) error {
	q := shellword.Quote
	cmds := make([]string, 0, len(files))
	for _, f := range files {
		at, from := path.Join(paths.Home, f), path.Join(paths.memorySetupCopy(), f)
		cmds = append(cmds, "rm -rf -- "+q(at)+" && mkdir -p -- "+q(path.Dir(at))+" && cp -p -- "+q(from)+" "+q(at))
	}
	return execEach(ctx, box, cmds, "putting back what the box's setup left in the seat's shared memory")
}

// directoryAt is a test that a directory stands at the path at itself, not behind a link.
func directoryAt(at string) string {
	return "{ [ -d " + shellword.Quote(at) + " ] && [ ! -L " + shellword.Quote(at) + " ]; }"
}

// memoryCommandBytes bounds the paths one command names, which a program it
// starts is handed beside its environment: Linux takes 128 KiB of the two
// together at the least (ARG_MAX).
const memoryCommandBytes = 64 << 10

// execEach runs cmds in box in order, as many to one command as
// [memoryCommandBytes] holds, stopping at the first that fails.
func execEach(ctx context.Context, box sandbox.Sandbox, cmds []string, what string) error {
	for len(cmds) > 0 {
		n, size := 1, len(cmds[0])
		for ; n < len(cmds) && size+len(cmds[n]) < memoryCommandBytes; n++ {
			size += len(cmds[n]) + 4
		}
		if err := execOK(ctx, box, strings.Join(cmds[:n], " && "), what); err != nil {
			return err
		}
		cmds = cmds[n:]
	}
	return nil
}

// agedCommands gives each file, by its path in the box, the time the seat last wrote it: a
// launch writes every one anew, and a harness goes by that time. NEVER A LAUNCH'S FAILURE: a
// file whose time is not known, or that the box's touch cannot set, stays as new as the launch.
func agedCommands(written map[string]time.Time) []string {
	var cmds []string
	for _, at := range slices.Sorted(maps.Keys(written)) {
		if when := written[at]; !when.IsZero() {
			cmds = append(cmds, "{ TZ=UTC0 touch -c -t "+when.UTC().Format("200601021504.05")+" -- "+
				shellword.Quote(at)+" 2> /dev/null || :; }")
		}
	}
	return cmds
}

// judgeSetup judges each file setup lists against the box, never by its path
// alone, since a job continuing in the box may have changed it. One is kept
// where found, the clear's listing of the shared scopes, names it at its own
// path (find follows no link, so one reached through a linked directory is
// not) and its content and executable bit are the setup's. Else one whose
// copy has both, the listing alone vouching for a copy the box could write
// too, is put back. Else its scope is lost, neither restored nor taken, as is
// one hidden from above, where nothing can be put back. ONE NO DIGEST IS HAD OF
// ([setupFile.Unread]) is kept while it is still so. What a run put in its place is
// nobody's, and costs the scope nothing: the setup's next steps make it again.
func judgeSetup(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	setup map[string]setupFile, found memoryRead) (keep map[string]bool, putBack []string, lost map[string]bool,
	err error) {
	files := slices.Sorted(maps.Keys(setup))
	if len(files) == 0 {
		return nil, nil, nil, nil
	}
	inBox, err := readSetupFiles(ctx, box, paths, paths.Home, files)
	if err != nil {
		return nil, nil, nil, err
	}
	copies, err := readSetupFiles(ctx, box, paths, paths.memorySetupCopy(), files)
	if err != nil {
		return nil, nil, nil, err
	}
	inPlace := map[string]bool{}
	for p := range found.listed() {
		inPlace[row.homeRel(paths, p)] = true
	}
	keep, lost = map[string]bool{}, map[string]bool{}
	for _, f := range files {
		scope, _ := row.scopeOfHome(paths, f)
		switch want := setup[f]; {
		case slices.Contains(found.hidden, scope.stored()):
			lost[scope.stored()] = true
		case found.isHeldText(row, paths, f): // its run puts the setup's back
			keep[f] = true
		case want.Unread:
			_, readable := inBox[f]
			keep[f] = !readable
		case inPlace[f] && inBox[f] == want:
			keep[f] = true
		case copies[f] == want:
			keep[f] = true
			putBack = append(putBack, f)
		default:
			lost[scope.stored()] = true
		}
	}
	return keep, putBack, lost, nil
}

// memorySetupReadMaxBytes bounds a clear's read of the setup's files, in the
// box or its copy: what a listing holds, its content under names as long again.
// A read cut short vouches for no file it did not reach.
const memorySetupReadMaxBytes = 2 * memoryListingMaxBytes

// readSetupFiles is each of files, paths under dir, that is a regular file
// within the per-file bound ([memoryListEach]), as a setup's listing keeps
// one, read in one listing; a file it is not, or missing, is not in it.
func readSetupFiles(ctx context.Context, box sandbox.Sandbox, paths Paths, dir string,
	files []string) (map[string]setupFile, error) {
	q, out, tmp := shellword.Quote, paths.memorySetupRead(), memoryListTmp(paths.memorySetupRead())
	cmds := []string{clearLaunchFiles(paths.WorkDir(), out, tmp) + "; mkdir -p -- " + q(tmp) + " && : > " + q(out)}
	for len(files) > 0 {
		n, size := 0, 0
		for ; n < len(files) && (n == 0 || size+len(files[n]) < memoryCommandBytes); n++ {
			size += len(q(files[n])) + 1
		}
		args := make([]string, n)
		for i, f := range files[:n] {
			args[i] = q(f)
		}
		// find fails for a file that is missing, which has no record.
		cmds = append(cmds, `{ cd -- `+q(dir)+` 2>/dev/null || exit 0; LC_ALL=C; export LC_ALL; `+memoryFiles(tmp, memoryListBounds)+`files `+
			`0 "" `+q(memoryListEach(memoryListBounds))+` `+strings.Join(args, " ")+` -prune >> `+q(out)+` 2>/dev/null; :; }`)
		files = files[n:]
	}
	for _, cmd := range append(cmds, "rm -rf -- "+q(tmp)) {
		if err := execOK(ctx, box, cmd, "reading the box's setup files"); err != nil {
			return nil, err
		}
	}
	body, err := box.OpenFile(ctx, out)
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box's setup files: %w", err)
	}
	defer func() { _ = body.Close() }()
	return readListedFiles(bufio.NewReader(&io.LimitedReader{R: body, N: memorySetupReadMaxBytes})), nil
}

// readListedFiles is each file record of a [memoryListEach] listing in r, as a
// setup's listing keeps a file; a listing cut short vouches for no file past
// the cut.
func readListedFiles(r *bufio.Reader) map[string]setupFile {
	got := map[string]setupFile{}
	for {
		rec, err := nextListingRecord(r)
		if err != nil {
			return got
		}
		if rec.kind == 'F' {
			got[rec.name] = setupFile{Digest: executorkeep.FileDigest(rec.content), Executable: rec.executable}
		}
	}
}

// restoreMemory writes req's memory into box after its config, skipping a
// path the config delivered or the run's script installs, and records the
// restore, answering its record's digest; empty where the launch carries no
// memory. Each placed scope is restored where the clear placed it.
func (r *Runner) restoreMemory(ctx context.Context, box sandbox.Sandbox, paths Paths,
	req sandbox.RunRequest, setup memoryCleared) (string, error) {
	row, on := memoryOf(r.harness.Name())
	if !on {
		return "", nil
	}
	if setup.placing.moved {
		row = row.moved()
	}
	return r.restoreRow(ctx, box, paths, req, setup, row)
}

// restoreRow is [Runner.restoreMemory] for the harness's row.
func (r *Runner) restoreRow(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest,
	setup memoryCleared, row memoryStore) (string, error) {
	placing := setup.placing
	mem := req.Memory
	if mem == nil {
		return writeMemoryLaunch(ctx, box, paths, req.MemoryNext, memoryLaunch{Harness: r.harness.Name(),
			Setup:     setup.listings(paths, row),
			SetupLost: slices.Sorted(maps.Keys(setup.Lost)), SetupLinks: setup.Links, LinksUnsure: setup.Unsure,
			SetupUnseen: slices.Sorted(maps.Keys(setup.Unseen)), Unread: true})
	}
	if err := announceMemory(ctx, box, paths, row, placing); err != nil {
		return "", err
	}
	passed := setup.passedOver(row)
	for _, u := range slices.Concat(setup.uncleared, setup.repos.In) {
		passed[u] = true
	}
	delivered, err := listMemory(ctx, box, paths, row, placing.places, passed)
	if err != nil {
		return "", err
	}
	// A LINK STILL AT A SCOPE, one no clear empties ([repoScopes.Beside]), leads to files
	// that are not the launch's: a restore would write over them, and a take call them
	// the seat's.
	var links []string
	for _, s := range row.Scopes {
		if p := s.stored(); !s.File && slices.Contains(delivered.unread, p) {
			passed[p], links = true, append(links, p)
		}
	}
	setup.uncleared = append(setup.uncleared, links...)
	logLeft(ctx, box, r.harness.Name(), links, nil, "a link stands at the directory, and what it leads to is not the launch's: "+
		"nothing is restored behind it, and nothing is taken from it")
	rec := memoryLaunch{Harness: r.harness.Name(), SetAt: mem.At, Delivered: map[string]string{},
		Base: map[string]executorkeep.FileBase{}, Places: placing.places, Left: placing.left, Dirs: placing.dirs,
		Home: placing.home, Release: placing.release, Moved: placing.moved, Setup: setup.listings(paths, row),
		SetupLost: slices.Sorted(maps.Keys(setup.Lost)), SetupUnseen: slices.Sorted(maps.Keys(setup.Unseen)),
		SetupLinks: setup.Links, LinksUnsure: setup.Unsure, Unlisted: delivered.unlisted, Uncleared: setup.uncleared,
		InCheckout: slices.Concat(setup.repos.In, delivered.inCheckout)}
	if dir, saves := r.SavedMemoryDir(); saves {
		// A DIRECTORY THE LAUNCH LEFT ALONE IS NAMED TO NO HELPER: what is there is a
		// repository's or a person's, and a text merged into it is the seat's no more.
		if _, placed := placing.places[dir]; placed && !passed[dir] &&
			!slices.Contains(slices.Concat(delivered.inCheckout, delivered.unlisted), dir) {
			if err = box.WriteFile(ctx, paths.memorySavesDir(), []byte(placing.dirs[dir]+"\n")); err != nil {
				return "", fmt.Errorf("executor: naming the directory the run saves its notes from: %w", err)
			}
		}
		for _, t := range mem.Open {
			if strings.HasPrefix(t.Path, dir+"/") { // the run is handed no other
				rec.Open = append(rec.Open, t.Path)
			}
		}
	}
	if len(placing.also) > 0 {
		rec.Also, rec.AlsoFiles = placing.also, map[string][]string{}
	}
	if len(placing.alsoRefused) > 0 {
		rec.AlsoRefused = placing.alsoRefused
	}
	loads := allHomeLoads(paths)
	if len(row.Layered) > 0 {
		rec.Own = r.launchOwn(ctx, req, paths, placing)
	}
	r.parted(ctx, paths, row, delivered, &rec)
	standing := row.standing(paths, delivered, setup, mem.Files)
	for p, content := range delivered.files {
		if _, parted := rec.Under[p]; !parted && !standing[p] {
			rec.Delivered[p] = executorkeep.FileDigest(content)
		}
	}
	for _, p := range slices.Concat(delivered.tooLarge, delivered.unread, row.trees(paths, delivered)) {
		rec.Delivered[p] = ""
	}
	if row.Installs != nil {
		files, installErr := row.Installs(req)
		if installErr != nil {
			return "", installErr
		}
		rec.Installed = map[string]string{}
		for p, content := range files {
			if rec.Installed[p] = executorkeep.FileDigest(content); len(content) > executorkeep.HarnessFileMaxBytes {
				rec.Installed[p] = "" // past what a take reads
			}
		}
	}
	formats := executorkeep.BuiltinFormats()
	// restored records f as what the run was given of it.
	restored := func(f sandbox.HarnessMemoryFile) {
		if f.Stored != "" {
			rec.Stored = setIn(rec.Stored, f.Path, f.Stored)
		}
		base := executorkeep.BaseOf(formats[row.formatOf(f.Path)], f.Content)
		base.Executable = f.Executable
		rec.Base[f.Path] = base
	}
	root := row.Root(paths)
	var files []sandbox.HarnessMemoryFile
	dirs := map[string]bool{}
	var boxPaths []string
	closed := slices.Concat(slices.Collect(maps.Keys(passed)), delivered.inCheckout, delivered.unlisted)
	blocked, err := row.blocked(ctx, box, paths, placing.places, rec.Delivered, mem.Files)
	if err != nil {
		return "", err
	}
	packaged := row.packagesIn(textsOf(mem.Files))
	row.blockPackages(blocked, packaged, delivered.packages, rec.Delivered, mem.Files)
	// runs is the text of each file the run starts with: what the launch found there, and the seat's over it.
	runs := map[string]string{}
	maps.Copy(runs, delivered.files)
	for _, f := range mem.Files {
		if !blocked[f.Path] {
			runs[f.Path] = row.laidWhole(f.Path, paths.kept(delivered.files[f.Path]), f.Content)
		}
	}
	rivals := row.rivals(runs, rec.delivers)
	for _, p := range rivals {
		delete(runs, p)
	}
	for _, f := range row.askedLast(mem.Files) {
		scope, in := row.scopeOf(paths, f.Path)
		at, placed := row.toBox(f.Path, placing.places)
		if s := scope.stored(); in && !slices.Contains(rec.HeldBack, s) &&
			(slices.Contains(rec.InCheckout, s) || placing.left[scope.Dir] == executorkeep.LeftInCheckout) {
			rec.HeldBack = append(rec.HeldBack, s)
		}
		runs := installedIn(rec.Installed, f.Path) || inHeld(delivered.held, f.Path)
		if (blocked[f.Path] || runs) && scope.Kind == executorkeep.FileSkill {
			rec.skip(f)
		}
		// A PATH THAT IS ANOTHER SCOPE'S IN THIS BOX is that one's: the memory placed inside
		// a folder around it.
		if !in || !placed || blocked[f.Path] || runs || row.toStored(at, placing.places) != f.Path ||
			slices.Contains(closed, scope.stored()) || !executorkeep.ValidHarnessPath(f.Path) {
			continue
		}
		if slices.Contains(rivals, f.Path) {
			rec.skip(f)
			rec.Withheld = append(rec.Withheld, executorkeep.FileChange{Path: f.Path, Kind: scope.kindOf(f.Path)}.Left(executorkeep.LeftSameName, 0))
			log.WarnContext(ctx, "harness_file_withheld", "harness", r.harness.Name(), "file", f.Path, "detail", "what it gives a name has "+
				"that of another the run has, and the harness starts with no two: the seat keeps the file, and this run is started without it")
			continue
		}
		// OF A PACKAGE ITS RECORD ALONE IS LAID, and not over the one of a package that stands. Whatever
		// else the set holds there is from before it was one, so the take has the seat lose it.
		if dir, _ := row.packageDir(f.Path); packaged[dir] && (standing[f.Path] || row.recordAt(f.Path) == nil) {
			restored(f)
			continue
		}
		files, boxPaths = append(files, f), append(boxPaths, path.Join(root, at))
		dirs[path.Dir(path.Join(root, at))] = true
		if s, ok := placing.also[scope.Dir]; ok {
			at = path.Join(s, strings.TrimPrefix(f.Path, scope.stored()))
			if row.alsoCarries(paths, scope, s, f.Path, f.Executable, loads) {
				files, boxPaths = append(files, f), append(boxPaths, path.Join(root, at))
				dirs[path.Dir(path.Join(root, at))] = true
				rec.AlsoFiles[scope.Dir] = append(rec.AlsoFiles[scope.Dir], f.Path)
			}
		}
	}
	if len(dirs) > 0 {
		var at map[string]string
		if at, err = makeInHome(ctx, box, paths.Home, slices.Sorted(maps.Keys(dirs))); err != nil {
			return "", fmt.Errorf("executor: making the seat's memory directories: %w", err)
		}
		for i, p := range boxPaths {
			boxPaths[i] = path.Join(at[path.Dir(p)], path.Base(p))
		}
	}
	var runnable []string
	written := map[string]time.Time{}
	for i, f := range files {
		if f.Store != nil {
			if err = restoreStore(ctx, box, f, boxPaths[i]); err != nil {
				if ctx.Err() != nil {
					return "", err
				}
				log.WarnContext(ctx, "harness_store_not_restored", "harness", r.harness.Name(), "store", f.Path,
					"bytes", f.Store.Size, "detail", err.Error())
				if rec.NotRestored == nil {
					rec.NotRestored = map[string]int64{}
				}
				rec.NotRestored[f.Path] = f.Store.Size
				delete(rec.Base, f.Path)
				rec.skip(f)
			} else if _, lost := rec.NotRestored[f.Path]; !lost {
				rec.Base[f.Path] = executorkeep.FileBase{Digest: f.Store.Digest}
			}
			continue
		}
		content := f.Content
		_, layered := row.Layered[f.Path]
		if layered {
			if f, content = r.lay(ctx, box, paths, req, row, &rec, f, paths.kept(delivered.files[f.Path]), runs); content == "" {
				continue
			}
		}
		// AS THE BOX HOLDS IT before an index is cut, whose harness counts what it reads.
		content = paths.laid(content)
		if more, ok := row.moreFor(f.Path); ok && !rec.delivers(more) {
			var rest string
			if content, rest = executorkeep.CutClaudeIndex(content); rest != "" {
				at := path.Join(path.Dir(boxPaths[i]), path.Base(more))
				if err = box.WriteFile(ctx, at, []byte(rest)); err != nil {
					return "", fmt.Errorf("executor: restoring the rest of the seat's memory index %q: %w", f.Path, err)
				}
				rec.More, written[at] = setIn(rec.More, f.Path, rest), f.WrittenAt
			}
			rec.First = setIn(rec.First, f.Path, content)
		}
		if s, _ := row.scopeOf(paths, f.Path); s.Part != nil {
			err = s.putPart(ctx, box, paths, delivered.partOf[f.Path], content)
		} else {
			err = box.WriteFile(ctx, boxPaths[i], []byte(content))
			if !layered { // which holds more than the seat's, and a home file's hold goes by its time ([heldReapBy])
				written[boxPaths[i]] = f.WrittenAt
			}
		}
		if err != nil {
			return "", fmt.Errorf("executor: restoring the seat's memory file %q: %w", f.Path, err)
		}
		if restored(f); f.Executable {
			runnable = append(runnable, "chmod 700 -- "+shellword.Quote(boxPaths[i]))
		}
	}
	if row.Fetched != nil && len(rec.Base) > 0 {
		if rec.Fetched, err = row.Fetched(ctx, box, paths); err != nil {
			return "", err
		}
	}
	// A BOX'S WRITE GIVES EVERY FILE 0600, so an executable one is made so after.
	if err = execEach(ctx, box, runnable, "making the seat's memory scripts executable"); err != nil {
		return "", err
	}
	if err = execEach(ctx, box, agedCommands(written), "giving the seat's memory files their age"); err != nil {
		return "", err
	}
	if row.Threads != nil {
		if rec.Unready, err = row.Threads.ready(ctx, box, paths, req, &rec); err != nil {
			return "", err
		}
	}
	return writeMemoryLaunch(ctx, box, paths, req.MemoryNext, rec)
}

// textsOf is the text of each of files by its stored path.
func textsOf(files []sandbox.HarnessMemoryFile) map[string]string {
	out := make(map[string]string, len(files))
	for _, f := range files {
		out[f.Path] = f.Content
	}
	return out
}

// rivals is [memoryStore.Rivals] of files, none for a harness that has none.
func (row memoryStore) rivals(files map[string]string, fixed func(p string) bool) []string {
	if row.Rivals == nil {
		return nil
	}
	return row.Rivals(files, fixed)
}

// standing is which of files, a seat's stored set, the clear left standing as the seat has them, as
// read lists them: each in a scope no launch empties ([repoScopes.Beside]), and the record of each
// package from a source of the seat's (memorypackages.go). Left there by an earlier launch or run in
// the box, so THE SEAT'S STILL, restored where they stand, and a change a run makes to one is taken.
func (row memoryStore) standing(paths Paths, read memoryRead, setup memoryCleared, files []sandbox.HarnessMemoryFile) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		content, stands := read.files[f.Path]
		if !stands {
			continue
		}
		s, _ := row.scopeOf(paths, f.Path)
		switch _, setups := setup.Files[row.homeRel(paths, f.Path)]; {
		case slices.Contains(setup.repos.Beside, s.stored()):
			out[f.Path] = paths.kept(content) == f.Content && read.executable[f.Path] == f.Executable
		case !setups:
			out[f.Path] = row.fromSource(paths, read, f.Path, f.Content)
		}
	}
	return out
}

// standingAt is which of places, absolute paths in box by a name, anything stands at.
func standingAt(ctx context.Context, box sandbox.Sandbox, places map[string]string) (map[string]bool, error) {
	if len(places) == 0 {
		return nil, nil
	}
	var look strings.Builder
	for _, name := range slices.Sorted(maps.Keys(places)) {
		at := shellword.Quote(places[name])
		look.WriteString("if [ -e " + at + " ] || [ -L " + at + " ]; then printf '%s\\0' " + shellword.Quote(name) + "; fi\n")
	}
	res, err := box.Exec(ctx, look.String()+":", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: finding which of the seat's files a box has: %w", err)
	}
	stand := map[string]bool{}
	for name := range strings.SplitSeq(res.Stdout, "\x00") {
		stand[name] = true
	}
	return stand, nil
}

// blocked is which of files, a seat's stored set, no launch can write, for what is where it
// would: a file or a link the launch found there or above it (delivered), a directory that
// stands there, or another of files below it. A set may hold a file and one below it, the
// removal of the first held ([executorkeep.LeftRemovalHeld]). Each stored copy stands:
// TRIED, IT WOULD FAIL THIS LAUNCH and every later one of the seat's.
func (row memoryStore) blocked(ctx context.Context, box sandbox.Sandbox, paths Paths, places,
	delivered map[string]string, files []sandbox.HarnessMemoryFile) (map[string]bool, error) {
	out, dirs := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		for dir := path.Dir(f.Path); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	at := map[string]string{} // each file whose scope no clear empties whole, where it would lie
	var look []string
	for _, f := range files {
		_, stands := delivered[f.Path]
		if out[f.Path] = stands || dirs[f.Path] || throughDelivered(delivered, f.Path); out[f.Path] {
			continue
		}
		if s, _ := row.scopeOf(paths, f.Path); s.Shared {
			if dir, ok := row.toBox(f.Path, places); ok {
				abs := path.Join(row.Root(paths), dir)
				at[abs], look = f.Path, append(look, abs)
			}
		}
	}
	for len(look) > 0 {
		n, size := 0, 0
		for ; n < len(look) && (n == 0 || size+len(look[n]) < memoryCommandBytes); n++ {
			size += len(shellword.Quote(look[n])) + 1
		}
		res, err := box.Exec(ctx, "for f in "+shellQuoteAll(look[:n])+`; do [ ! -d "$f" ] || printf '%s\0' "$f"; done`, sandbox.ExecOptions{})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
		}
		if err != nil {
			return nil, fmt.Errorf("executor: reading what stands where the seat's memory goes: %w", err)
		}
		for dir := range strings.SplitSeq(res.Stdout, "\x00") {
			if p, ok := at[dir]; ok {
				out[p] = true
			}
		}
		look = look[n:]
	}
	return out, nil
}

// setIn is in with value under key, made where it is nil.
func setIn(in map[string]string, key, value string) map[string]string {
	if in == nil {
		in = map[string]string{}
	}
	in[key] = value
	return in
}

// delivers reports whether the launch's config left the file at p.
func (rec memoryLaunch) delivers(p string) bool {
	_, ok := rec.Delivered[p]
	return ok
}

// withheld reports whether the launch gave its run none of the seat's file at p for another's name.
func (rec memoryLaunch) withheld(p string) bool {
	return slices.ContainsFunc(rec.Withheld, func(l executorkeep.LeftOut) bool { return l.Path == p && l.Entry == "" })
}

// onStored is base, of the file at p, as its change is sent: by the digest of
// the copy the set holds, which a change to the whole file is judged on
// ([executorkeep.ChangedMeanwhile]), where the launch laid that copy in another
// order. By the box's own, every such change would read as made on a copy
// somebody has replaced.
func (rec memoryLaunch) onStored(p string, base executorkeep.FileBase) *executorkeep.FileBase {
	if stored, ok := rec.Stored[p]; ok {
		base.Digest = stored
	}
	return &base
}

// skip records f, a stored file the launch does not restore, in Skipped.
func (rec *memoryLaunch) skip(f sandbox.HarnessMemoryFile) {
	if rec.Skipped == nil {
		rec.Skipped = map[string]string{}
	}
	if rec.Skipped[f.Path] = executorkeep.FileDigest(f.Content); f.Store != nil {
		rec.Skipped[f.Path] = f.Store.Digest
	}
}

// announceMemory writes, for the run's script, the directory of row's
// announced scope as its harness names it ([memoryStore.Announces]), where
// the launch knows it, and on a second line its stated place where the launch
// restored it there too ([memoryPlacing.also]); the clear removed an earlier
// launch's.
func announceMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	placing memoryPlacing) error {
	dir, ok := placing.dirs[row.Announces]
	if row.Announces == "" || !ok {
		return nil
	}
	announced := dir + "\n"
	if s, also := placing.also[row.Announces]; also {
		announced += path.Join(paths.Home, s) + "\n"
	}
	if err := box.WriteFile(ctx, paths.memoryAnnounced(), []byte(announced)); err != nil {
		return fmt.Errorf("executor: naming the memory's directory for the run: %w", err)
	}
	return nil
}

// writeMemoryLaunch writes rec as the box's record of its launch's restore,
// answering its digest, which next is told first ([sandbox.RunRequest.MemoryNext]).
func writeMemoryLaunch(ctx context.Context, box sandbox.Sandbox, paths Paths,
	next func(context.Context, string) error, rec memoryLaunch) (string, error) {

	raw, err := json.Marshal(rec)
	if err != nil {
		return "", fmt.Errorf("executor: recording the seat's memory restore: %w", err)
	}
	digest := memoryLaunchDigest(raw)
	if next != nil {
		if err = next(ctx, digest); err != nil {
			return "", err
		}
	}
	if err = box.WriteFile(ctx, paths.memoryLaunchRecord(), raw); err != nil {
		return "", fmt.Errorf("executor: recording the seat's memory restore: %w", err)
	}
	return digest, nil
}

// installedIn reports whether p lies in the directory of a skill the launch
// wrote, of installed ([memoryLaunch.Installed]).
func installedIn(installed map[string]string, p string) bool {
	for i := range installed {
		if within(p, path.Dir(i)) {
			return true
		}
	}
	return false
}

// readIfAny is the regular file at p in box, at most a file's bound of it,
// and empty where there is none or it will not read: an owner's record the
// harness writes only once it has something to record.
func readIfAny(ctx context.Context, box sandbox.Sandbox, paths Paths, p string) ([]byte, error) {
	q := shellword.Quote
	if err := execOK(ctx, box, clearLaunchFiles(paths.WorkDir(), paths.memoryOwnerRead())+`; mkdir -p -- `+
		q(path.Dir(paths.memoryOwnerRead()))+` && { if [ -f `+q(p)+` ] && [ ! -L `+
		q(p)+` ] && [ -r `+q(p)+` ]; then head -c `+strconv.Itoa(executorkeep.HarnessFileMaxBytes)+` -- `+q(p)+`; fi; } > `+
		q(paths.memoryOwnerRead()), "reading "+path.Base(p)); err != nil {
		return nil, err
	}
	return box.ReadFile(ctx, paths.memoryOwnerRead())
}

// memoryPlacing is where a launch placed its row's placed scopes in a box
// ([memoryLaunch.Places]).
type memoryPlacing struct {
	places map[string]string
	left   map[string]executorkeep.LeftOutReason
	dirs   map[string]string
	by     map[string]string // the setting that chose a scope's place, by its stored name
	home   string

	// release is [memoryLaunch.Release], and ruled whether a measured rule
	// placed the row's stated scope ([memoryStore.Ruled]).
	release string
	ruled   bool

	// moved is whether the harness is to keep the row's movable scopes in a
	// directory of the box's own ([memoryStore.Move]).
	moved bool

	// also and alsoRefused are [memoryLaunch.Also] and AlsoRefused.
	also        map[string]string
	alsoRefused map[string]alsoRefused
}

// memoryFacts reads what row places its scopes by in box ([readMemoryFacts]),
// under the switches the harness's launch sets for a request naming nothing,
// as a read of its release does ([releaseAsk]): no pin a request moves places
// memory. env is the launch's, nil at a take, whose launch's is not kept.
func (r *Runner) memoryFacts(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	env map[string]string) (memoryFacts, error) {
	switches, err := unrequestedSwitches(ctx, r.harness, paths)
	if err != nil {
		return memoryFacts{}, err
	}
	return readMemoryFacts(ctx, box, paths, row, env, switches)
}

// notedLinks is the places where box's setup left a link at a directory of row's
// ([noteSetupLinks]), and the facts row's placed scopes are placed by
// ([Runner.memoryFacts]), which a launch reads where it carries the seat's memory or has
// to look for those links. A row with no placed scope reads none. A launch that carries
// no memory is never failed by them: its links are not known, and its record says so.
func (r *Runner) notedLinks(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore, req sandbox.RunRequest,
	rec memoryLaunch, prior priorMemory) (memoryFacts, []string, bool, error) {
	var facts memoryFacts
	var places map[string]string
	noted := rec.Harness == r.harness.Name() && rec.SetupLinks != nil
	if slices.ContainsFunc(row.Scopes, memoryScope.placed) && (req.Memory != nil || !noted) {
		var err error
		switch facts, err = r.memoryFacts(ctx, box, paths, row, req.Env); {
		case err != nil && req.Memory == nil:
			return memoryFacts{}, nil, false, nil
		case err != nil:
			return memoryFacts{}, nil, false, err
		}
		places, _ = row.memoryPlaces(facts)
	}
	links, unsure, err := noteSetupLinks(ctx, box, paths, r.harness.Name(), row, rec, places, prior, req.MemorySetup.Made)
	return facts, links, unsure, err
}

// placeMemory places row's placed scopes in box from facts ([Runner.notedLinks]), and
// answers the row as this launch keeps it: moved where the harness's own directory lies
// outside the box's home, or is at one of links, the setup's ([memoryStore.movable]).
func placeMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	facts memoryFacts, links map[string]bool) (memoryStore, memoryPlacing, error) {
	if !slices.ContainsFunc(row.Scopes, memoryScope.placed) {
		return row, memoryPlacing{}, nil
	}
	p := row.placing(facts)
	if row.Move == nil {
		return row, p, nil
	}
	outside, err := row.scopesOutside(ctx, box, paths, p.places)
	if err != nil {
		return row, memoryPlacing{}, err
	}
	if row.movable(bothOf(outside, row.behindLinks(paths, p.places, links)), facts) {
		row = row.moved()
		p = row.placing(facts)
		p.moved = true
	}
	return row, p, nil
}

// placing is where row's placed scopes lie in a box whose launch read facts.
func (row memoryStore) placing(facts memoryFacts) memoryPlacing {
	p := memoryPlacing{dirs: map[string]string{}, by: map[string]string{}, home: cmp.Or(facts.Env["HOME"], facts.Paths.Home),
		release: facts.Release, ruled: row.Ruled != nil && row.Ruled(facts)}
	for _, s := range row.Scopes {
		if s.Place != nil {
			at := s.place(facts)
			if at.Abs != "" {
				p.dirs[s.Dir] = at.Abs
			}
			if at.By != "" {
				p.by[s.stored()] = at.By
			}
		}
	}
	p.places, p.left = row.memoryPlaces(facts)
	return p
}

// boxWorkspace is the realpath of the box's workspace, made if missing: the
// working directory a harness that keys by its path keys by.
func boxWorkspace(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, error) {
	return boxRealpath(ctx, box, path.Join(paths.Home, sandbox.WorkspaceSubdir), "the box's workspace")
}

// boxRealpath is the realpath of dir in box, made if missing; what names dir
// in an error.
func boxRealpath(ctx context.Context, box sandbox.Sandbox, dir, what string) (string, error) {
	q := shellword.Quote(dir)
	res, err := box.Exec(ctx, "mkdir -p -- "+q+" && cd -- "+q+" && pwd -P", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", fmt.Errorf("executor: resolving %s: %w", what, err)
	}
	return strings.TrimSuffix(res.Stdout, "\n"), nil
}

// memoryOtherKeysNamedMax bounds the directories beside a keyed scope's own
// one take names, the rest counted: one appears only where the harness was
// started in this box from elsewhere than the workspace, so a few show where,
// and the bound keeps them from crowding the take's files out of the
// [executorkeep.LeftOutNamedMax] it names.
const memoryOtherKeysNamedMax = 4

// diskSizesCommand prints the KiB each of dirs takes on the box's disk, a line
// each, 0 for one du cannot measure. THE SHELL ONLY PRINTS THEM, so one past
// 2³¹ holds in a 32-bit shell; a name du prints with a newline in it stays out,
// its first line alone being read.
func diskSizesCommand(dirs []string) string {
	cmd := "for d in"
	for _, d := range dirs {
		cmd += " " + shellword.Quote(d)
	}
	return cmd + `; do du -sk "$d" 2> /dev/null | { n=; read -r n _; echo "${n:-0}"; }; done`
}

// diskSizes is the bytes each of dirs, under root, takes on the box's disk, 0
// for one not measured, and asks the box nothing where there is none. A size
// only tells a person how much was left out, so none it cannot read fails a
// take.
func diskSizes(ctx context.Context, box sandbox.Sandbox, root string, dirs []string) []int64 {
	sizes := make([]int64, len(dirs))
	if len(dirs) == 0 {
		return sizes
	}
	at := make([]string, len(dirs))
	for i, d := range dirs {
		at[i] = path.Join(root, d)
	}
	res, err := box.Exec(ctx, diskSizesCommand(at), sandbox.ExecOptions{})
	said := strings.Fields(res.Stdout)
	if err != nil || res.ExitCode != 0 || len(said) != len(dirs) {
		return sizes
	}
	for i, s := range said {
		if kib, err := strconv.ParseInt(s, 10, 64); err == nil && kib > 0 && kib <= math.MaxInt64>>10 {
			sizes[i] = kib << 10
		}
	}
	return sizes
}

// shadowing is each file read lists in a skill of row's shared skill scopes that
// takes, from another directory, the name of a skill the launch left in one of them
// (launched: its config's, the box's setup's or the run's script's, by stored
// path), even one the run has since removed, or a name the row reserves for
// the launch's skills ([memoryStore.Reserved]). ONE NAME, WHICHEVER FOLDER: Hermes,
// Antigravity CLI and Qwen Code each load one skill of a name, Claude Code the
// home's before the start directory's, and Codex takes the first where a text names
// one, so a seat's would hide the launch's, and is never the seat's
// ([executorkeep.LeftDelivered]; condition 4 of #2612). A skill the harness
// never loads ([memoryStore.Unloaded]) hides none.
func (row memoryStore) shadowing(paths Paths, read memoryRead, launched map[string]string) map[string]bool {
	inSkills := func(p string) bool {
		return slices.ContainsFunc(row.Scopes, func(s memoryScope) bool {
			return s.Shared && s.Kind == executorkeep.FileSkill && s.holds(p)
		})
	}
	listed := read.listed()
	names := map[string]string{} // a skill's directory: its name
	for p := range listed {
		if path.Base(p) == executorkeep.SkillFile && inSkills(p) && !row.unloaded(paths, p) {
			names[path.Dir(p)] = row.SkillName(read.files[p], path.Base(path.Dir(p)))
		}
	}
	launchedNames, launchedDirs := map[string]bool{}, map[string]bool{}
	isLaunched := func(p string) bool { _, ok := launched[p]; return ok }
	for p, digest := range launched {
		dir := path.Dir(p)
		if path.Base(p) != executorkeep.SkillFile {
			// A LINK IN A SKILL'S PLACE, whose SKILL.md no listing reads, takes the name
			// it stands at.
			if _, inSkill := executorkeep.SkillDir(p, isLaunched); digest != "" || inSkill {
				continue
			}
			dir = p
		}
		if inSkills(p) {
			launchedNames[cmp.Or(names[dir], row.SkillName("", path.Base(dir)))], launchedDirs[dir] = true, true
		}
	}
	out := map[string]bool{}
	isSkill := func(p string) bool { _, ok := names[path.Dir(p)]; return ok && path.Base(p) == executorkeep.SkillFile }
	for p := range listed {
		dir, ok := executorkeep.SkillDir(p, isSkill)
		reserved := ok && row.Reserved != nil && row.Reserved(names[dir])
		if ok && (reserved || launchedNames[names[dir]] && !launchedDirs[dir]) {
			out[p] = true
		}
	}
	return out
}

// memoryNeverNamedMax bounds the never-carried paths one take names, the rest
// counted, as [memoryOtherKeysNamedMax] does: a skill's .git or dependency
// tree is one path each ([memoryStore.neverInEntries]), and a few show what
// the entries came back without.
const memoryNeverNamedMax = 4

// neverInEntries is each never-carried path of read that lies in an entry the
// take carries, a skill whose SKILL.md own reports the seat's, each named once
// by its outermost never-carried directory, sorted.
func (row memoryStore) neverInEntries(paths Paths, read memoryRead, own func(string) bool) []string {
	holds := func(p string) bool { _, ok := read.files[p]; return ok && own(p) }
	named := map[string]bool{}
	for _, p := range read.never {
		if _, ok := executorkeep.SkillDir(p, holds); !ok {
			continue
		}
		top := p
		for at := path.Dir(p); at != "."; at = path.Dir(at) {
			if row.neverCarried(strings.TrimPrefix(path.Join(row.Root(paths), at), paths.Home+"/")) {
				top = at
			}
		}
		named[top] = true
	}
	return slices.Sorted(maps.Keys(named))
}

// throughDelivered reports whether p, stored, lies below a path the launch
// found standing as no directory, a link: it restored nothing below it, so what
// a run made there is judged against no stored copy.
func throughDelivered(delivered map[string]string, p string) bool {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if _, ok := delivered[d]; ok {
			return true
		}
	}
	return false
}

// behindLinks is what of a seat's stored set a run put behind a link below a
// scope, which no listing follows: each such link, or whatever else that is no
// file, and each skill any part of which lies there. A skill another run holds
// ([memoryRead.held]) hides the seat's as a link does.
type behindLinks struct {
	links, skills []string
	held          map[string]bool
	skillOf       func(p string) (string, bool)
}

// keptBehind is [behindLinks] of read, what a take listed, over base, what the
// launch restored. A skill is ONE ENTRY ([executorkeep.SkillDir]):
// half of one, its text newer than the files it names, is no skill the seat ever
// had, so it is kept as it was stored, whole, and the rest of the scope is taken.
func keptBehind(read memoryRead, base map[string]executorkeep.FileBase) behindLinks {
	b := behindLinks{held: read.held, skillOf: func(p string) (string, bool) {
		return executorkeep.SkillDir(p, func(f string) bool { _, ok := base[f]; return ok })
	}}
	for _, u := range slices.Concat(read.unread, slices.Collect(maps.Keys(read.held))) {
		hides := false
		for p := range base {
			if !within(p, u) {
				continue
			}
			hides = hides || p != u // a file that is no file now is named itself
			if dir, ok := b.skillOf(p); ok && !slices.Contains(b.skills, dir) {
				b.skills = append(b.skills, dir)
			}
		}
		if hides {
			b.links = append(b.links, u)
		}
	}
	return b
}

// holds reports whether p, stored, is kept as it was: behind a link, or part of
// a skill some of which is.
func (b behindLinks) holds(p string) bool {
	if slices.ContainsFunc(b.links, func(l string) bool { return within(p, l) }) || inHeld(b.held, p) {
		return true
	}
	dir, ok := b.skillOf(p)
	return ok && slices.Contains(b.skills, dir)
}

// named is what a take names for them, sorted: each skill, and each link that
// is in none and holds none.
func (b behindLinks) named() []string {
	out := slices.Clone(b.skills)
	for _, l := range b.links {
		if !slices.ContainsFunc(b.skills, func(dir string) bool { return within(l, dir) || within(dir, l) }) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// memoryLaunchDigest is a launch record's digest, as the run's record holds it.
func memoryLaunchDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TakeMemory takes the seat's memory from box at the job's end
// ([sandbox.MemoryTaker]): each file whose content, scrubbed of scrub, or
// executable bit is not its base's, each base file gone from a scope listed
// whole, and each file and scope it cannot take, named; of a run that did not
// end by itself, no line of an index alone ([memoryRead.leftIndexes]). A box
// with no record of a restore takes nothing.
func (r *Runner) TakeMemory(ctx context.Context, box sandbox.Sandbox, scrub []string,
	room sandbox.MemoryRoom, ended bool) (sandbox.MemoryTake, error) {
	box = homeFiles(box)
	row, on := memoryOf(r.harness.Name())
	if !on {
		return sandbox.MemoryTake{}, nil
	}
	return r.takeRow(ctx, box, scrub, room, ended, row, nil, "")
}

// takeRow is [Runner.TakeMemory] for the harness's row, or of a job that saved
// ([Runner.TakeSavedMemory]), with what its agent did with the texts it was handed to merge
// into the scope texts, "" for none ([Runner.takeTexts]).
func (r *Runner) takeRow(ctx context.Context, box sandbox.Sandbox, scrub []string, room sandbox.MemoryRoom,
	ended bool, row memoryStore, saved map[string]*executorkeep.FileBase, texts string) (sandbox.MemoryTake, error) {
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	// WHAT A RUN LEFT IN THE RECORD'S PLACE reads as a record that does not
	// read ([setupRecordRefused]), never the take's failure.
	refused := err != nil && setupRecordRefused(err)
	switch {
	case err != nil && !refused:
		return sandbox.MemoryTake{}, fmt.Errorf("executor: reading the box's record of its memory restore: %w", err)
	case len(raw) == 0 && !refused:
		return sandbox.MemoryTake{}, nil
	}
	take := sandbox.MemoryTake{Harness: r.harness.Name(), Launch: memoryLaunchDigest(raw)}
	var rec memoryLaunch
	// A RECORD THAT DOES NOT READ is taken as an empty one: its digest is not
	// the launch's, so the take names every file it would have applied.
	_ = json.Unmarshal(raw, &rec)
	if rec.Unread {
		return sandbox.MemoryTake{}, nil // nothing was restored, so nothing is the seat's to take
	}
	take.SetAt, take.Open = rec.SetAt, rec.Open
	row = row.recorded(rec)
	places, left := row.recordedPlaces(rec.Places, rec.Left)
	row = row.apartFrom(places)
	also := row.recordedAlso(paths, rec.Also, places)
	now := func() (memoryFacts, error) { return r.memoryFacts(ctx, box, paths, row, nil) }
	atAlso, err := row.heldToStated(ctx, box, paths, r.harness.Name(), rec, places, left, also, now, &take)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	fresh, untimed, err := row.firstAtStated(ctx, box, paths, atAlso)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	// name names p, a stored path or a scope's, left out for why, by its kind: nothing the
	// run removed waits for its harness's configuration ([executorkeep.LeftOut.Holds]).
	name := func(p string, why executorkeep.LeftOutReason) {
		take.LeftOut.Name(executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p)}.Left(why, 0))
	}
	loads := allHomeLoads(paths)
	setup := rec.setupState(row)
	skipped := setup.passedOver(row)
	for _, s := range slices.Sorted(maps.Keys(skipped)) {
		why := executorkeep.LeftSetupUnknown
		if slices.Contains(rec.Uncleared, s) { // why its setup is not known
			why = executorkeep.LeftPlaceUnusable
		}
		name(s, why)
	}
	for _, s := range untimed {
		skipped[s] = true
		name(s, executorkeep.LeftPlaceUntimed)
	}
	repos := map[string]string{} // where each scope whose files are a repository's lies, by its stored path
	among := func(s memoryScope) {
		dir, _ := s.inBox(places)
		repos[s.stored()] = path.Join(row.Root(paths), dir)
	}
	for _, s := range row.Scopes {
		p := s.stored()
		switch {
		case skipped[p]:
		case slices.Contains(rec.Uncleared, p):
			skipped[p] = true
			name(p, executorkeep.LeftPlaceUnusable)
		case slices.Contains(rec.Unlisted, p):
			skipped[p] = true
			name(p, executorkeep.LeftUnlisted)
		case slices.Contains(rec.InCheckout, p):
			skipped[p] = true
			among(s)
		}
	}
	outside, err := row.scopesElsewhere(ctx, box, paths, places)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	// JUDGED AGAIN, as the run may have put a link back where it had made a directory.
	links, err := rec.setupLinksNow(ctx, box, paths)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	outside = bothOf(outside, row.behindLinks(paths, places, links))
	for _, p := range slices.Sorted(maps.Keys(outside)) {
		if !skipped[p] {
			skipped[p] = true
			name(p, executorkeep.LeftPlaceUnusable)
		}
	}
	if err = row.passLinkedAway(ctx, box, paths, places, skipped, &take.LeftOut); err != nil {
		return sandbox.MemoryTake{}, err
	}
	linked, err := row.linkedSkills(ctx, box, paths, places, skipped, func(p string) bool {
		_, setups := setup.Files[row.homeRel(paths, p)]
		return setups || rec.delivers(p) || installedIn(rec.Installed, p)
	})
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	// THE SETTINGS FILE A RUN'S OWN STOOD IN THE PLACE OF is read once it is the home's again, and else not
	// at all: named as one that was not taken, whatever the run removed of it staying.
	notBack := ""
	if p, settings := row.composed(paths); p != "" {
		if scope, _ := row.scopeOf(paths, p); !skipped[scope.stored()] && !r.homesOwn(ctx, box, settings, room != nil) {
			notBack = p
		}
	}
	read, err := listTaken(ctx, box, paths, row, places, linked.read, skipped, outside)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	if notBack != "" {
		read.passOver(notBack)
	}
	read.unread = slices.DeleteFunc(read.unread, func(p string) bool { return linked.doubles[p] })
	// WHAT A CUT LISTING READ IS STILL TAKEN, each file being whole; what it
	// no longer holds is not told from what it did not reach.
	for _, p := range read.unlisted {
		skipped[p] = true
		name(p, executorkeep.LeftUnlisted)
	}
	for _, s := range row.Scopes {
		p, why := s.stored(), left[s.Dir]
		if _, ok := s.inBox(places); !ok && !outside[p] {
			skipped[p] = true
			if why == executorkeep.LeftInCheckout && s.Dir != row.StatedScope && rec.Dirs[s.Dir] != "" {
				repos[p] = rec.Dirs[s.Dir]
			} else {
				name(p, why)
			}
		} else if slices.Contains(read.inCheckout, p) {
			skipped[p] = true
			among(s)
		}
	}
	// WHAT A REPOSITORY KEEPS IS NAMED WHERE THERE IS ANY, or the run went without the seat's: a
	// workspace that is a checkout holds most of these scopes, and few of them have a file.
	stand, err := standingAt(ctx, box, repos)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	for _, p := range slices.Sorted(maps.Keys(repos)) {
		if stand[p] || slices.Contains(rec.HeldBack, p) {
			name(p, executorkeep.LeftInCheckout)
		}
	}
	held := keptBehind(read, rec.Base)
	listed := read.listed()
	// gone reports whether the run removed p: a file the launch restored that no
	// listing names where the take would have found it. ONE JUDGEMENT, the
	// removals' and the index lines' alike, so no line goes without its note.
	gone := func(p string) bool {
		if _, restored := rec.Base[p]; !restored || listed[p] {
			return false
		}
		scope, _ := row.scopeOf(paths, p)
		st, at := atAlso[scope.Dir]
		// A TAKE AT A STATED PLACE judges removals only among the files the
		// launch restored there: one it restored where it placed the scope
		// alone is not missing from where the harness kept it. A first take
		// there judges none: the launch restored nothing there.
		return !skipped[scope.stored()] && !held.holds(p) &&
			(!at || !st.first && slices.Contains(rec.AlsoFiles[scope.Dir], p))
	}
	read.leftIndexes(row, rec, ended, gone, func(index string) bool {
		scope, _ := row.scopeOf(paths, index)
		s := scope.stored()
		// A listing cut short read some of its scope, any other skipped one none.
		return atAlso[scope.Dir].first || skipped[s] && !slices.Contains(read.unlisted, s)
	})
	// ONCE NO LINE IS JUDGED BY WHAT THE LAUNCH RESTORED: the removals are of what the
	// job saved last, and a note it saved may lie behind a link too.
	rec.savedAs(saved)
	held, listed = keptBehind(read, rec.Base), read.listed()
	for p := range maps.Clone(fresh) {
		if index, ok := row.moreOf(p); ok {
			fresh[index] = true
		}
	}
	// THE LAUNCH'S OWN PLACE IS NO OTHER KEY where the take reads the scope
	// elsewhere or nowhere ([memoryStore.heldToStated]): the launch wrote it.
	launchPlaces := slices.Collect(maps.Values(rec.Places))
	read.otherKeys = slices.DeleteFunc(read.otherKeys, func(p string) bool { return slices.Contains(launchPlaces, p) })
	named := read.otherKeys[:min(len(read.otherKeys), memoryOtherKeysNamedMax)]
	sizes := diskSizes(ctx, box, row.Root(paths), named)
	for i, p := range named {
		take.LeftOut.AddSized(p, executorkeep.LeftOtherKey, sizes[i])
	}
	take.LeftOut.Count(len(read.otherKeys) - len(named))
	if take.Web, err = r.readWeb(ctx, box, paths, row); err != nil {
		return sandbox.MemoryTake{}, err
	}
	var own harnessOwn
	// theirs reports whether the launch, its script or the box's setup left p,
	// and whether the run changed it: one with no digest then, as past what a
	// listing reads, is told changed only where its content is read now. A
	// file the launch restored is the seat's, but where the run had the harness
	// fetch a skill over it (own) no take carries it, so it is judged here too:
	// read as the run's, it would hold the seat's removals untouched.
	theirs := func(p string) (left, changed bool) {
		content, whole := read.files[p]
		not := func(was string) bool {
			return whole && was != executorkeep.FileDigest(content) || !whole && was != ""
		}
		if was, ok := rec.Delivered[p]; ok {
			return true, not(was)
		}
		if _, layered := row.Layered[p]; layered {
			return false, false // which entries the setup left, [Runner.part] says
		}
		if throughDelivered(rec.Delivered, p) {
			return true, true
		}
		if installedIn(rec.Installed, p) {
			_, installed := rec.Installed[p] // judged below: the home's own is back at it
			return true, !installed
		}
		if was, ok := setup.Files[row.homeRel(paths, p)]; ok {
			return true, not(was.Digest)
		}
		base, ok := rec.Base[p]
		content, ok = paths.kept(content), ok && own.files[p]
		return ok, ok && not(base.Digest)
	}
	// leave names p, a file of the seat's the take cannot keep, for why; a
	// state file for being one, so nothing the run removed waits for it.
	leave := func(p string, why executorkeep.LeftOutReason) {
		sandbox.LeaveOut(&take.LeftOut, executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p),
			StateFile: row.stateFile(paths, p)}, why, row.together(""))
	}
	if row.Others != nil {
		if own, err = row.Others(ctx, box, paths, read, memorySeat{files: r.restored(rec), fetched: rec.Fetched}); err != nil {
			return sandbox.MemoryTake{}, err
		}
		changed, editedErr := own.edited(ctx, theirs)
		if editedErr != nil {
			return sandbox.MemoryTake{}, editedErr
		}
		for _, p := range changed {
			name(p, executorkeep.LeftDelivered)
		}
	}
	for _, p := range held.named() {
		// NOT UNLISTED, which holds no removal: what the turn took out of a note
		// may lie behind the link alone, and the next launch replaces the link.
		name(p, executorkeep.LeftUntaken)
	}
	if err = r.nameChangedSkills(ctx, box, paths, rec.Installed, read, &take); err != nil {
		return sandbox.MemoryTake{}, err
	}
	// unchanged is each index the job left as it saved it: sent beside what else it
	// changed, since the set may have lost a line of it with a note this job writes again.
	var unchanged []executorkeep.FileChange
	launched := maps.Clone(rec.Delivered)
	if launched == nil {
		launched = map[string]string{}
	}
	maps.Copy(launched, rec.Installed)
	// ONE OF THE HARNESS'S OWN SHADOWS NO FILE OF THE SEAT'S: a new box has it
	// only once its harness starts, and takes the seat's edit all the same.
	if own.named != nil {
		maps.DeleteFunc(launched, func(p, _ string) bool {
			_, installed := rec.Installed[p]
			return !installed && (own.files[p] || !listed[p] && own.named(path.Dir(p)))
		})
	}
	shadowing := row.shadowing(paths, read, launched)
	// nameEntry names an entry of a layered file once for each reason: a list's go by one name.
	entries := map[executorkeep.LeftOut]bool{}
	nameEntry := func(left executorkeep.LeftOut) {
		if !entries[left] {
			entries[left] = true
			take.LeftOut.Name(left)
		}
	}
	for _, left := range rec.Withheld {
		if _, anew := read.files[left.Path]; anew && left.Entry == "" {
			continue // the run wrote another there, judged below
		}
		nameEntry(left)
	}
	formats := executorkeep.BuiltinFormats()
	secrets := newScrubber(paths.scrubbed(scrub))
	over := room != nil || ended // nothing is kept of a job that still runs, and its harness, at work there, is asked nothing
	for _, p := range slices.Sorted(maps.Keys(read.files)) {
		content := read.files[p]
		if left, changed := theirs(p); left {
			if changed {
				name(p, executorkeep.LeftDelivered)
			}
			continue
		}
		if own.files[p] || held.holds(p) {
			continue
		}
		if shadowing[p] {
			// One the launch restored is the run's only once changed: named
			// untouched, it would hold the seat's removals at every take.
			if base, had := rec.Base[p]; !had || base.Digest != executorkeep.FileDigest(paths.kept(content)) {
				name(p, executorkeep.LeftDelivered)
			}
			continue
		}
		if !utf8.ValidString(content) {
			leave(p, executorkeep.LeftNotText)
			continue
		}
		if _, layered := row.Layered[p]; layered {
			if change := r.part(ctx, box, paths, row, rec, over, read.files, p, secrets, nameEntry); change != nil {
				take.Changes = append(take.Changes, *change)
			}
			continue
		}
		scope, _ := row.scopeOf(paths, p)
		st, at := atAlso[scope.Dir]
		if at && !row.alsoCarries(paths, scope, st.place, p, read.executable[p], loads) {
			name(p, executorkeep.LeftNeverCarried)
			continue
		}
		if st.first && !fresh[p] {
			continue // the box's before the run: never the seat's
		}
		kind := scope.kindOf(p)
		if of := row.recordAt(p); of != nil && read.packages[path.Dir(p)] {
			if content = of.Source(content); content == "" {
				leave(p, executorkeep.LeftInvalid)
				continue
			}
		}
		scrubbed := secrets.written(p, content)
		if kind == executorkeep.FileConfig && scrubbed != content && !onlyProse(p, content, scrubbed) {
			leave(p, executorkeep.LeftHoldsSecret)
			continue
		}
		content = paths.kept(scrubbed)
		base, had := rec.Base[p]
		digest := executorkeep.FileDigest(content)
		switch {
		case had && st.first:
			kept, changed, added := heldOnly(formats[row.formatOf(p)], base, content, read.executable[p])
			if changed {
				leave(p, executorkeep.LeftHeldBySeat)
			}
			if !added {
				continue
			}
			base = kept
		case had && base.Digest == digest && base.Executable == read.executable[p]:
			if _, index := formats[row.formatOf(p)].(executorkeep.Index); index && saved != nil {
				unchanged = append(unchanged, executorkeep.FileChange{Path: p, Kind: kind, Format: row.formatOf(p),
					Digest: digest, Size: int64(len(content)), Executable: base.Executable, Captured: &content, Base: rec.onStored(p, base),
					Unloaded: row.unloaded(paths, p), StateFile: row.stateFile(paths, p)})
			}
			continue
		}
		change := executorkeep.FileChange{Path: p, Kind: kind, Format: row.formatOf(p), Digest: digest,
			Size: int64(len(content)), Executable: read.executable[p], Captured: &content,
			Unloaded: row.unloaded(paths, p), StateFile: row.stateFile(paths, p)}
		switch {
		case had && st.first:
			change.Base = &base // what the take itself read ([heldOnly])
		case had:
			change.Base = rec.onStored(p, base)
		case rec.withheld(p):
			// ONE THE RUN WROTE WHERE IT WAS GIVEN NONE: no other run changed the seat's meanwhile.
			was := executorkeep.FileBase{Digest: rec.Skipped[p]}.Whole()
			change.Base = &was
		}
		take.Changes = append(take.Changes, change)
	}
	if over {
		faults := r.faulty(ctx, box, paths, row, take.Changes)
		take.Changes = slices.DeleteFunc(take.Changes, func(c executorkeep.FileChange) bool { return faults[c.Path] != "" })
		for _, p := range slices.Sorted(maps.Keys(faults)) {
			leave(p, faults[p])
		}
	}
	if len(take.Changes) > 0 {
		take.Changes = append(take.Changes, unchanged...)
	}
	// others passes over p, a file not the seat's the take read no content of,
	// naming one the launch or the setup left that the run changed; one kept
	// behind a link is named by the link ([behindLinks]).
	others := func(p string) bool {
		left, changed := theirs(p)
		if changed {
			name(p, executorkeep.LeftDelivered)
		}
		return left || own.files[p] || held.holds(p)
	}
	for _, p := range slices.Sorted(maps.Keys(rec.NotRestored)) {
		take.LeftOut.AddStore(p, executorkeep.LeftNotRestored, rec.NotRestored[p])
	}
	stores := storeTake{harness: r.harness.Name(), box: box, scrub: secrets, room: room,
		releases: row.Releases}
	for _, p := range read.tooLarge {
		_, lost := rec.NotRestored[p]
		switch {
		case others(p), lost, row.isStoreSide(p):
			continue
		case !row.isStore(p):
			leave(p, executorkeep.LeftTooLarge)
			continue
		}
		scope, _ := row.scopeOf(paths, p)
		st, at := atAlso[scope.Dir]
		base, had := rec.Base[p]
		switch {
		case at && !row.alsoCarries(paths, scope, st.place, p, false, loads):
			take.LeftOut.Add(p, executorkeep.LeftNeverCarried)
			continue
		case st.first && !fresh[p]:
			continue
		case st.first && had:
			take.LeftOut.Add(p, executorkeep.LeftHeldBySeat) // a store merges whole, so the seat's stands
			continue
		}
		inBox, _ := row.toBox(p, places)
		change := executorkeep.FileChange{Path: p, Kind: scope.kindOf(p), Format: executorkeep.WholeFile.Name(),
			Unloaded: row.unloaded(paths, p), Binary: true}
		if had {
			change.Base = &base
		}
		if err = stores.keep(ctx, &take, change, path.Join(row.Root(paths), inBox)); err != nil {
			return sandbox.MemoryTake{}, err
		}
	}
	for _, p := range read.unread {
		why := cmp.Or(linked.refused[p], executorkeep.LeftBadPath)
		if p == notBack {
			why = executorkeep.LeftUntaken
		}
		if !others(p) {
			leave(p, why)
		}
	}
	seats := func(p string) bool {
		_, delivered := rec.Delivered[p]
		return !delivered && !installedIn(rec.Installed, p) && !own.files[p] && !shadowing[p]
	}
	// The trees the launch found standing are the setup's, whatever is in them now.
	never := slices.Concat(row.neverInEntries(paths, read, seats),
		slices.DeleteFunc(row.trees(paths, read), rec.delivers))
	slices.Sort(never)
	never = slices.Compact(never) // a tree in a skill is in both
	for i, p := range never {
		if i == memoryNeverNamedMax {
			take.LeftOut.Count(len(never) - i)
			break
		}
		name(p, executorkeep.LeftNeverCarried)
	}
	for _, p := range slices.Sorted(maps.Keys(rec.Base)) {
		if !gone(p) {
			continue
		}
		if inHeld(own.fetched, p) { // what the harness fetched there has none: the run deleted nothing
			name(p, executorkeep.LeftDelivered)
			continue
		}
		take.Changes = append(take.Changes, executorkeep.FileChange{Path: p, Kind: row.kindAt(paths, p),
			Format: row.formatOf(p), Base: rec.onStored(p, rec.Base[p]), Binary: row.isStore(p), StateFile: row.stateFile(paths, p)})
	}
	given := make(map[string]string, len(rec.Base)+len(rec.Skipped))
	maps.Copy(given, rec.Skipped)
	for p, base := range rec.Base {
		given[p] = base.Digest
	}
	if row.Threads != nil {
		left := rec.Base[row.Threads.Store].Digest
		for _, c := range take.Changes {
			if c.Path == row.Threads.Store {
				left = c.Digest
			}
		}
		take.Together = row.together(left)
	}
	take = boundTake(take, given)
	if row.Threads != nil {
		asked := take
		take.Check = func(ctx context.Context) (string, error) {
			return row.Threads.check(ctx, box, paths, rec, asked, stores.came, room)
		}
	}
	// A TEXT MERGED WHERE THIS TAKE READS NO NOTE OF THE SEAT'S is in none it brings, so none
	// is said to be merged: the apply would drop the seat's only copy. So in a scope left
	// out, and in one first found where the harness kept it, whose changed notes stay there.
	if texts != "" && !skipped[texts] && !atAlso[texts].first {
		if err = r.takeTexts(ctx, box, paths, texts, &take); err != nil {
			log.WarnContext(ctx, "harness_memory_texts_untaken", "harness", r.harness.Name(), "detail", err.Error())
		}
	}
	return take, nil
}

// faulty is each file of changes, a take's so far, that no run is to be given, with why
// ([memoryStore.Faults]). ONE THE HARNESS DID NOT ANSWER FOR IS KEPT: a word lost is worse than a
// word that has to be put right.
func (r *Runner) faulty(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	changes []executorkeep.FileChange) map[string]executorkeep.LeftOutReason {
	if row.Faults == nil || len(changes) == 0 {
		return nil
	}
	files := make([]string, len(changes))
	for i, c := range changes {
		files[i] = c.Path
	}
	faults, err := row.Faults(ctx, box, paths, files)
	if err != nil {
		log.WarnContext(ctx, "harness_files_unchecked", "harness", r.harness.Name(), "detail", err.Error())
	}
	return faults
}

// nameChangedSkills names in take each of installed, the skill files the
// launch wrote, that is not told to read as written when the run gave it up
// ([Paths.RunSkillsUnchanged]): a note's text may have gone into one, and the
// home's own stands there since. Where nothing gave it up, a killed run's, the
// file still stands as the run left it and is judged as it reads.
func (r *Runner) nameChangedSkills(ctx context.Context, box sandbox.Sandbox, paths Paths,
	installed map[string]string, read memoryRead, take *sandbox.MemoryTake) error {
	if len(installed) == 0 {
		return nil
	}
	raw, err := readIfAny(ctx, box, paths, paths.RunSkillsUnchanged())
	if err != nil {
		return fmt.Errorf("executor: reading which of the run's skills it left as they were: %w", err)
	}
	unchanged := strings.Split(string(raw), "\n")
	for _, p := range slices.Sorted(maps.Keys(installed)) {
		text, stands := read.heldText[p]
		if !slices.Contains(unchanged, path.Base(path.Dir(p))) && (!stands || text != installed[p]) {
			take.LeftOut.Add(p, executorkeep.LeftDelivered)
		}
	}
	return nil
}

// MemoryPlaces is each directory the runner's harness keeps the seat's memory
// in, as the seat's set names it ([memoryScope.stored]): never the key a box
// filed one under. Nil where the harness carries none.
func (r *Runner) MemoryPlaces() []string {
	row, on := memoryOf(r.harness.Name())
	if !on {
		return nil
	}
	out := make([]string, len(row.Scopes))
	for i, s := range row.Scopes {
		out[i] = s.stored()
	}
	return out
}

// boundTake is take holding no more than a set may ([withinSet]), each file
// past it left out ([executorkeep.LeftOverSet]): no set could keep more of one
// turn, so nothing past it is sealed or sent. What given, the files its box was
// given by digest, holds beside its changes ([sandbox.MemoryTake]'s Beside) is
// named AFTER: of a skill past the bound the take says nothing.
func boundTake(take sandbox.MemoryTake, given map[string]string) sandbox.MemoryTake {
	kept, over := withinSet(take.Changes, given, take.Together)
	take.Changes = kept
	for _, c := range over {
		sandbox.LeaveOut(&take.LeftOut, c, executorkeep.LeftOverSet, take.Together)
		delete(take.Stores, c.Path)
	}
	take.Beside = executorkeep.SkillFilesBeside(given, take.Changes)
	return take
}

// withinSet parts changes into those a set may hold, in their own order, and
// the written files past it: the stores first, which name what the other files
// are of, then the files their harness loads, its configuration and those it
// writes again as together says last of them, then those it only keeps, each in
// path order, as the log's writer ranks them, up to a set's bounds
// ([executorkeep.SetRoom]), A SKILL WHOLE OR NOT AT ALL ([executorkeep.KeptAsOne]).
// A removal frees room, so every one is kept and none counted; a store's bytes
// are bounded as it is rebuilt ([storeTake.keep]).
func withinSet(changes []executorkeep.FileChange, given map[string]string, together []executorkeep.Together) (kept,
	over []executorkeep.FileChange) {

	written := make([]executorkeep.FileChange, 0, len(changes))
	changed := map[string]bool{}
	for _, c := range changes {
		if c.Digest != "" {
			written, changed[c.Path] = append(written, c), true
		}
	}
	slices.SortFunc(written, func(a, b executorkeep.FileChange) int {
		return cmp.Or(executorkeep.FileRank(a.Kind, a.Binary, executorkeep.WrittenAgain(together, a.Path), a.Unloaded)-
			executorkeep.FileRank(b.Kind, b.Binary, executorkeep.WrittenAgain(together, b.Path), b.Unloaded),
			strings.Compare(a.Path, b.Path))
	})
	past := map[string]bool{}
	var set executorkeep.SetRoom
	for _, one := range executorkeep.KeptAsOne(written, func(c executorkeep.FileChange) (string, executorkeep.FileKind) {
		return c.Path, c.Kind
	}, func(p string) bool { _, had := given[p]; return had || changed[p] }) {
		room := set
		fits := !slices.ContainsFunc(one, func(c executorkeep.FileChange) bool {
			of := executorkeep.Room{Files: 1, Bytes: c.Size}
			if c.Binary {
				of.Bytes = 0
			}
			if !room.Fits(c.Kind, of) {
				return true
			}
			room.Add(c.Kind, of, 1)
			return false
		})
		if fits {
			set = room
			continue
		}
		for _, c := range one {
			past[c.Path], over = true, append(over, c)
		}
	}
	for _, c := range changes {
		if !past[c.Path] {
			kept = append(kept, c)
		}
	}
	return kept, over
}

// statedAt is where a take reads a stated scope: the place, and whether it is
// the first take there, the launch having restored nowhere at it.
type statedAt struct {
	place string
	first bool
}

// heldToStated holds the launch's place of row's stated scope to where its
// harness said it kept it ([memoryStore.Stated]), in places and left, and
// answers where the take reads it, by Dir, keeping that place for the box's
// next launch ([keepStated]). Where the harness kept it where the launch also
// restored it ([memoryLaunch.Also]), it is taken there. Where elsewhere under
// the row's root and the place passes every check a launch makes, by name and in
// the box, it is the first take there: what the run added is taken and the
// seat's own notes stand ([firstAtStated]). Else the scope is left out, its
// stored copy standing, named why. Where the harness said nothing a take
// reads, it is taken where the launch placed it, [executorkeep.LeftPlaceUnchecked].
func (row memoryStore) heldToStated(ctx context.Context, box sandbox.Sandbox, paths Paths, harness string,
	rec memoryLaunch, places map[string]string, left map[string]executorkeep.LeftOutReason,
	also map[string]string, now func() (memoryFacts, error), take *sandbox.MemoryTake) (map[string]statedAt, error) {
	at := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == row.StatedScope })
	if row.Stated == nil || at < 0 {
		return nil, nil
	}
	if rec.Harness != harness {
		return nil, nil // another harness's record, or a forged one: no place of this one's
	}
	sc := row.Scopes[at]
	stated, read, err := row.Stated(ctx, box, paths, row, now)
	if err == nil {
		_, err = keepStated(ctx, box, paths, harness, stated, read)
	}
	switch {
	case err != nil:
		return nil, err
	case read == statedUnread:
		if _, ok := places[sc.Dir]; ok {
			take.LeftOut.Add(sc.stored(), executorkeep.LeftPlaceUnchecked)
		}
		return nil, nil
	case stated == "":
		return nil, nil // the harness kept no such memory: nothing it wrote is elsewhere
	}
	if stated = rec.statedPath(paths, stated); stated == path.Clean(rec.Dirs[sc.Dir]) {
		return nil, nil
	}
	rel, under := homeRelative(row.Root(paths), stated)
	if s, ok := also[sc.Dir]; ok && under && rel == s {
		places[sc.Dir] = s
		return map[string]statedAt{sc.Dir: {place: s}}, nil
	}
	why := executorkeep.LeftOutsideHome
	switch {
	case stated == row.Root(paths):
		why = executorkeep.LeftHoldsHarnessFiles
	case under:
		why = row.alsoRefuses(paths, sc, rel, places, allHomeLoads(paths))
		if r := rec.AlsoRefused[sc.Dir]; why == "" && r.Place == rel && r.Why.Valid() {
			why = r.Why
		}
		if why == "" {
			if why, err = runAlso(ctx, box, paths.Home, row.inHome(paths, rel), alsoCheck, harness); err != nil {
				return nil, err
			}
		}
		if why == "" {
			places[sc.Dir] = rel
			return map[string]statedAt{sc.Dir: {place: rel, first: true}}, nil
		}
		row.overlapping(rel, sc.Dir, places, left)
	}
	delete(places, sc.Dir)
	left[sc.Dir] = why
	return nil, nil
}

// statedPath is stated, a directory as the harness of rec's launch names it, absolute.
func (rec *memoryLaunch) statedPath(paths Paths, stated string) string {
	if rest, ok := strings.CutPrefix(stated, "~/"); ok {
		stated = path.Join(cmp.Or(rec.Home, paths.Home), rest)
	}
	return path.Clean(stated)
}

// overlapping names the stated scope at dir [executorkeep.LeftHoldsHarnessFiles]
// where another scope's directory holds or lies in rel, where the harness said
// it kept it, as [memoryStore.settle] names two scopes a launch placed over one
// directory, and leaves a placed other out with it: it would take the stated
// scope's files under its own name.
func (row memoryStore) overlapping(rel, dir string, places map[string]string,
	left map[string]executorkeep.LeftOutReason) {
	for _, o := range row.Scopes {
		d, placed := o.inBox(places)
		if o.Dir == dir || (o.placed() && !placed) || (!within(rel, d) && !within(d, rel)) {
			continue
		}
		left[dir] = executorkeep.LeftHoldsHarnessFiles
		if o.placed() {
			delete(places, o.Dir)
			left[o.Dir] = executorkeep.LeftHoldsHarnessFiles
		}
	}
}

// readWeb reports whether the run called a web tool of its harness's own: whether its stream,
// the file its harness's stdout goes to ([Output]), holds any of row's WebMarks, or the file
// that says so for every session stands ([memoryStore.WebSeen]).
func (r *Runner) readWeb(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore) (bool, error) {
	if len(row.WebMarks) == 0 {
		return false, nil
	}
	// A RUN WITH NO STREAM SHOWS NOTHING (exit 1); one whose stream will not
	// read may have hidden its web use, so it shows it (exit 0). grep's own
	// failure is 2.
	q, stream := shellword.Quote, shellword.Quote(r.harness.Output(paths).Stdout)
	cmd := "[ -f " + stream + " ] || exit 1; [ -r " + stream + " ] || exit 0; grep -q -F"
	if row.WebSeen != nil {
		cmd = "[ ! -e " + q(row.WebSeen(paths)) + " ] || exit 0; " + cmd
	}
	for _, m := range row.WebMarks {
		cmd += " -e " + q(m)
	}
	res, err := box.Exec(ctx, cmd+" -- "+stream, sandbox.ExecOptions{})
	switch {
	case err != nil:
		return false, fmt.Errorf("executor: reading whether the run used its web tools: %w", err)
	case res.ExitCode > 1:
		return false, fmt.Errorf("executor: reading whether the run used its web tools: exit %d: %s", res.ExitCode,
			firstLine(res.Stderr, transcriptDetailLimit))
	}
	return res.ExitCode == 0, nil
}
