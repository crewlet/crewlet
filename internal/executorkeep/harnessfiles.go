package executorkeep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// A SEAT'S HARNESS FILES (package doc, "A seat's harness files"): the memory,
// skill, instruction and configuration files a harness writes for its own seat,
// kept on the executor log per (seat, harness, path) and restored into whichever
// box the seat's next turn runs in. The shapes and bounds here are what the sandbox
// captures and restores by and the log's writer refuses or leaves out by.

// FileKind is what a harness wrote a file as. Valid is false for a kind this
// build has never heard of.
type FileKind string

const (
	// FileMemory is a file the harness keeps what it learned in.
	FileMemory FileKind = "memory"

	// FileSkill is a skill the harness wrote for its own seat.
	FileSkill FileKind = "skill"

	// FileInstructions is an instruction file the harness wrote for its own
	// seat (its CLAUDE.md or AGENTS.md).
	FileInstructions FileKind = "instructions"

	// FileConfig is a file of its harness's own configuration that it wrote for its
	// seat: a subagent, a command, an output style, a hook's script. WHAT ONE TURN
	// WRITES THERE EVERY LATER ONE RUNS WITH, so a person reads and deletes it as any
	// other, and it may take no more than its part of the set's room ([SetRoom]).
	FileConfig FileKind = "config"
)

// FileKinds are the four.
var FileKinds = []FileKind{FileMemory, FileSkill, FileInstructions, FileConfig}

// Valid reports whether a kind off the wire is one this build knows.
func (k FileKind) Valid() bool { return slices.Contains(FileKinds, k) }

// SkillFile is the file whose directory is a skill: the directory and every
// file under it are one entry, kept and deleted whole ([SkillDir]).
const SkillFile = "SKILL.md"

// SkillsFolder is the name of the folder every harness keeps its skills in, each a
// directory of it, skillFolder the other OpenCode gives its own, and archivedSkills that
// of the one Qwen Code moves a skill to that no run used for long.
const (
	SkillsFolder   = "skills"
	skillFolder    = "skill"
	archivedSkills = "archived-skills"
)

// IsSkillFile reports whether a file at p makes its directory a skill. A SKILL.md
// straight in the outermost folder of skills does not: no skill is the folder all of
// them stand in, or deleting that one would delete every skill the seat has.
func IsSkillFile(p string) bool {
	ofSkills := func(name string) bool { return name == SkillsFolder || name == skillFolder || name == archivedSkills }
	dir := path.Dir(p)
	return path.Base(p) == SkillFile &&
		(!ofSkills(path.Base(dir)) || slices.ContainsFunc(strings.Split(path.Dir(dir), "/"), ofSkills))
}

// SkillDir is the skill directory a skill file at p belongs to: the nearest
// ancestor directory d for which holds reports `d/SKILL.md` kept, so a skill
// nested in a category (`skills/<cat>/<name>/SKILL.md`) is its own. ok is
// false for a file under no such directory, which is its own entry.
func SkillDir(p string, holds func(string) bool) (dir string, ok bool) {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if at := d + "/" + SkillFile; IsSkillFile(at) && holds(at) {
			return d, true
		}
	}
	return "", false
}

// KeptAsOne parts files, in the order a set is filled in, into what the set has room for or not
// as one: each skill's among them, where the first of them stands, and every other alone. HALF
// OF A SKILL IS NONE: its text names a script that is not there. Of is a file's path and kind,
// and holds whether there is a file at a path, a skill's own being one the turn may have left
// as it was ([SkillDir]).
func KeptAsOne[F any](files []F, of func(F) (string, FileKind), holds func(p string) bool) [][]F {
	out, at := make([][]F, 0, len(files)), map[string]int{} // each skill's place in out, by its directory
	for i, f := range files {
		if p, kind := of(f); kind == FileSkill {
			if dir, ok := SkillDir(p, holds); ok {
				if n, seen := at[dir]; seen {
					out[n] = append(out[n], f)
					continue
				}
				at[dir] = len(out)
			}
		}
		out = append(out, files[i:i+1:i+1])
	}
	return out
}

// Together is a store files of a turn's memory mean nothing without: its path,
// the digest of it as the turn left it, "" for none there, and With, those
// files, each a file's path or a directory's for all under it. They name what
// the store holds, so without it, or beside another copy of it, they say nothing.
//
// Again is what of With the harness writes again from the store: one not kept for
// a reason of its own is [LeftRebuilt], and a stored one gives its room to a file
// nothing writes again.
type Together struct {
	Path   string   `json:"path" untrusted:"name"`
	Digest string   `json:"digest,omitempty"`
	With   []string `json:"with" untrusted:"name"`
	Again  []string `json:"again,omitempty" untrusted:"name"`
}

// TogetherMax bounds how many a turn names: a harness keeps one a format of its
// memory, and none kept more than two.
const TogetherMax = 8

// Holds reports whether the file at path means nothing without t's store.
func (t Together) Holds(path string) bool { return atOrUnder(t.With, path) }

// WrittenAgain reports whether the harness writes the file at path again from a
// store of kept ([Together]'s Again).
func WrittenAgain(kept []Together, path string) bool {
	return slices.ContainsFunc(kept, func(t Together) bool { return atOrUnder(t.Again, path) })
}

// atOrUnder reports whether path is one of places or lies under one.
func atOrUnder(places []string, path string) bool {
	return slices.ContainsFunc(places, func(at string) bool { return path == at || strings.HasPrefix(path, at+"/") })
}

// Valid reports whether t names a store and what is kept with it, itself not
// among them, and what the harness writes again among those.
func (t Together) Valid() bool {
	return ValidHarnessPath(t.Path) && (t.Digest == "" || FileBase{Digest: t.Digest}.Within()) && !t.Holds(t.Path) &&
		len(t.With) > 0 && len(t.With) <= TogetherMax && len(t.Again) <= TogetherMax &&
		!slices.ContainsFunc(t.With, func(at string) bool { return !ValidHarnessPath(at) }) &&
		!slices.ContainsFunc(t.Again, func(at string) bool { return !ValidHarnessPath(at) || !t.Holds(at) })
}

// SkillFilesBeside is each file of given, what a turn's box was given by path
// and digest, in a skill changes changes and that changes does not name: with
// changes, all the turn knew of those skills, so an apply judges each whole. Nil
// where changes changes no file of a skill's, and else never nil, though none is
// beside them: an apply reads nil as a build that does not say.
func SkillFilesBeside(given map[string]string, changes []FileChange) map[string]string {
	changed := map[string]bool{}
	for _, c := range changes {
		changed[c.Path] = true
	}
	holds := func(p string) bool { _, ok := given[p]; return ok || changed[p] }
	var out map[string]string
	skills := map[string]bool{}
	for _, c := range changes {
		if c.Kind != FileSkill {
			continue
		}
		out = map[string]string{}
		if dir, ok := SkillDir(c.Path, holds); ok {
			skills[dir] = true
		}
	}
	for p, digest := range given {
		if dir, ok := SkillDir(p, holds); ok && skills[dir] && !changed[p] {
			out[p] = digest
		}
	}
	return out
}

// THE BOUNDS ON A SEAT'S HARNESS FILES, declared here because the sandbox
// captures to them and the log's writer leaves out what is past them (package
// doc, "A seat's harness files"). P2's measured loaders re-check each figure.
const (
	// HarnessPathMaxBytes bounds a file's path, relative to the root its
	// harness keeps it under (`memory/MEMORY.md`, `skills/deploy/SKILL.md`).
	// A box's home is the engine's own short path, so its deepest memory
	// path is under a hundred bytes; 256 leaves a harness's own nesting room.
	HarnessPathMaxBytes = 256

	// HarnessFileMaxBytes bounds one file's content. ONE MEBIBYTE: the
	// object store paces an object by the mebibyte begun
	// (objstore.PaceFor), so one file is one pace unit to upload and to
	// restore, and it is past any instruction file a loader reads whole.
	HarnessFileMaxBytes = 1 << 20

	// HarnessSetMaxBytes bounds what a seat keeps of one harness's files,
	// each counted as it is kept ([KeptBytes]). TWO MEBIBYTES: a restore
	// reads one harness's set as one read answer (statelog.AnswerBytes, 4
	// MiB), half of which this leaves to the rows' metadata at their caps; it
	// is a forty-seventh of the session a launch already restores
	// ([SessionKeptMaxBytes]), and what about 900 session rows of a seat put
	// in every data node's estate at two KiB each. The three quarters skills may
	// take ([SetRoom]) hold about ninety of Hermes Agent's typical size (its 185
	// shipped skills: median 14 to 20 KB, p90 120 to 140 KB, measured on 0.23.3).
	// Reaching it, an apply keeps what fits and names the rest ([LeftOut]).
	HarnessSetMaxBytes = 2 << 20

	// HarnessSetMaxFiles bounds the files of one harness a seat keeps, each a row and
	// a write into the box at restore, whose metadata at its caps fills the half of the
	// read answer the contents leave. Muse Code's three scopes, 256 names each, are the
	// store it cuts first. CODEX KEEPS 256 summaries of its threads by default, beside
	// its database, baseline and two texts, so 320: those 260, and sixty of the seat's
	// own notes and skills. THAT LEAVES ABOUT 4% OF THE ANSWER, 540 bytes a file: a
	// field added to a file or an entry takes from it, and past it this bound gives,
	// never the text's. ONE TAKE IS ONE RECORD and names fewer where paths are long:
	// 280 new files at paths of 84 bytes, Codex's 260 at up to some 119. RAISED, it
	// takes a field of its own on the record (internal/executordomain, HarnessFiles.Wide).
	HarnessSetMaxFiles = 320

	// HarnessSetMaxEntries bounds the entries a set's files hold in all, in
	// the formats that have entries ([Format]), each a row naming the turn
	// that wrote it: twice the files' bound, as an index holds about one
	// line per file it indexes (Claude Code's, Muse Code's, Qwen Code's), and
	// a format of entries holds them in one file (Hermes Agent's).
	HarnessSetMaxEntries = 2 * HarnessSetMaxFiles

	// HarnessSetMaxRemovals bounds the removed files a set keeps the instant of,
	// the oldest going first: more than a whole set. One without its instant counts
	// as removed after whatever waits, so past the bound a file stays gone. A NUMBER
	// OF ITS OWN, which never moves with the files': every node trims by it at each
	// apply, and no record's version tells a build that trims by another.
	HarnessSetMaxRemovals = 512

	// HarnessUnmergedMax and HarnessUnmergedMaxBytes bound the texts a set keeps that
	// something changed meanwhile stands in the place of, the oldest going first: as
	// many as the captures that may wait ([HarnessPendingMax]), so a full queue
	// applied at once that lost a note in each keeps them all, and room for a
	// hundred and thirty notes of the 2 KB a memory note typically has.
	HarnessUnmergedMax      = 32
	HarnessUnmergedMaxBytes = 256 << 10

	// HarnessUnmergedRuns is how many runs are shown such a text: a run that ends
	// at its limit is no reason to give up on it, and one three runs left alone is
	// for a person to judge, who finds it on the seat's page.
	HarnessUnmergedRuns = 3

	// EntryKeyMaxBytes bounds an entry's key, the format's own name for it
	// (the file an index line points at, a digest of a line): a SHA-256 in
	// hex fits, and keys are of [ValidEntryKey]'s alphabet, which JSON writes
	// as it is, so a key costs a record its length.
	EntryKeyMaxBytes = 64

	// FormatNameMaxBytes bounds a format's name, an identifier the engine
	// chooses.
	FormatNameMaxBytes = 32

	// TurnAuthorsMax bounds the authors a turn's provenance names, the rest
	// counted ([TurnProvenance.MoreAuthors]): a turn reads a thread or a
	// channel, a handful of writers, and eight keep a set's provenance at its
	// caps inside one read answer. Outside covers every author, named or not.
	TurnAuthorsMax = 8

	// TurnMoreAuthorsMax bounds the authors past the named that a ledger kept
	// as the turn reads ([AuthorLedger]) tells apart, one 8-byte hash each:
	// FIFTY-SIX, so it tells sixty-four authors apart in all, more than a turn
	// reads short of a public channel, in about a kibibyte of the run's row.
	// Past them it says more than that many and is written no more.
	TurnMoreAuthorsMax = 56

	// LeftOutNamedMax bounds the files an apply names as left out, the rest
	// counted ([LeftOuts.More]): sixteen paths at their bound, escaped, keep
	// the naming under a quarter of a record.
	LeftOutNamedMax = 16

	// HarnessPendingMax bounds the captures of one seat and harness that wait
	// for a node to apply them ([LeftPending]), one a job: a day of a seat that
	// runs some thirty, each writing memory. A turn of several jobs files one for
	// each.
	HarnessPendingMax = 32

	// HarnessLeftOutTakes bounds the takes of one set that keep what they left
	// out, the newest: TWICE THE QUEUE. A full queue dropped at once writes a
	// row for each, and at the queue's own bound the next take leaving a file
	// out would push out an end nobody has read. At twice, each stands until as
	// many takes again have left something out. Both count one seat and harness,
	// so no other takes the room, and 64 rows at their widest (some 26 KB) leave
	// a set at its caps inside one read answer (statelog.AnswerBytes).
	HarnessLeftOutTakes = 2 * HarnessPendingMax
)

// HarnessSealedMaxBytes is the largest object a harness file is stored as:
// [HarnessFileMaxBytes] sealed under a keyring key of the longest id a sealed
// stream can name.
var HarnessSealedMaxBytes = secrets.SealedStreamSize(HarnessFileMaxBytes,
	strings.Repeat("k", secrets.MaxStreamKeyIDBytes))

// HarnessStoresMaxBytes bounds the stores a set keeps, together, each as big
// as its file ([FileChange]'s Binary): 128 MiB, which a capture uploads once,
// about an hour at the store's pacing floor, beside the eight its write's text
// may take of the twelve a record may name an upload in (executordomain's
// HarnessWriteSealedMaxBytes). It holds Codex's memories_v2_1.sqlite at its
// 4,096-row clamp (about 38 MB) and its state_5 at about 1.75 KB a thread.
// The take holds the copies in one take's room, so a set at it is kept where
// it packs past 1.36 times.
const HarnessStoresMaxBytes = 128 << 20

// HarnessStoreSealedMaxBytes is the largest object a store is kept as:
// [HarnessStoresMaxBytes] sealed under the longest key id.
var HarnessStoreSealedMaxBytes = secrets.SealedStreamSize(HarnessStoresMaxBytes,
	strings.Repeat("k", secrets.MaxStreamKeyIDBytes))

// ValidHarness reports whether name is a harness's name as a seat's files are
// kept under it: lowercase letters, digits and inner dashes (`claude-code`,
// `opencode`), at most [HarnessMaxBytes], so it is one token of a subject and
// of a path with no escaping.
func ValidHarness(name string) bool {
	if name == "" || len(name) > HarnessMaxBytes || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// ValidHarnessPath reports whether p is a file's path as a set keeps it:
// relative, clean, slash-separated, valid UTF-8 with no control character, at
// most [HarnessPathMaxBytes]. A path past any of them is one a restore could
// not write back where the harness reads it, or could write outside its root.
func ValidHarnessPath(p string) bool {
	if p == "" || len(p) > HarnessPathMaxBytes || !utf8.ValidString(p) || strings.HasPrefix(p, "/") ||
		path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsRune(p, '\\') {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ValidEntryKey reports whether k is an entry's key: letters, digits and
// `. _ - / : ~ +`, at most [EntryKeyMaxBytes]. The empty key is a format's
// whole file, or what of a file no entry holds.
func ValidEntryKey(k string) bool {
	if len(k) > EntryKeyMaxBytes {
		return false
	}
	for i := range len(k) {
		c := k[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') &&
			!strings.ContainsRune("._-/:~+", rune(c)) {
			return false
		}
	}
	return true
}

// FileDigest is a file's content as a set names it: its SHA-256, lowercase hex.
func FileDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// FileChange is one file of a turn's capture, as it crosses to the log's
// writer: the base its box was given, by digests ([FileBase], nil where the
// box was given none), and what the turn left, as Digest and Size name it,
// carried inline (Captured) or sealed in an object (Object) by the node that
// took it; neither where the turn removed the file. Format names the
// [Format] its entries are merged by. Executable is whether the turn left it
// with its owner's executable bit, the one part of a file's mode a set keeps:
// a skill's script the harness runs by its path runs only with it. Unloaded
// is a file its harness keeps and never loads (Hermes's archived skills,
// Grok's observations): the writer gives the set's room to every loaded file
// of the turn first, and a full set's to a newer file over the oldest stored
// unloaded one, then over the oldest its harness writes again ([LeftEvicted]).
type FileChange struct {
	Path       string
	Kind       FileKind
	Format     string
	Base       *FileBase
	Digest     string
	Size       int64
	Executable bool
	Captured   *string
	Object     *SealedObject
	Unloaded   bool
	// Binary is a store its harness's row declares, a SQLite file kept whole:
	// never inline, merged or handed to a model, always in its Object, sealed
	// by the node that took it ([HarnessStoresMaxBytes]).
	Binary bool `json:",omitempty"`
	// StateFile is a file its harness's row declares its own state, holding
	// facts and no note's text: one not kept is [LeftStateFile].
	StateFile bool `json:",omitempty"`
}

// Removed reports a change that removed its file.
func (c FileChange) Removed() bool { return c.Captured == nil && c.Object == nil }

// EntryAuthor is one writer a turn read, as provenance.Author names one, kept
// beside the entries the turn wrote; its seat is declared a name, since a
// reader hands it to a model.
type EntryAuthor struct {
	Kind iam.ActorKind `json:"kind,omitempty"`
	Seat string        `json:"seat,omitempty" untrusted:"name"`
}

// Author is the writer as provenance names one.
func (a EntryAuthor) Author() provenance.Author { return provenance.Author{Kind: a.Kind, Seat: a.Seat} }

// TurnProvenance is what the turn that wrote an entry had read: the authors of
// every fenced result and inbound message it was served, at most
// [TurnAuthorsMax] named and the rest counted, whether any of them is outside
// the company (named or not), and whether it read web content nothing
// attributes (its harness's own web tools).
type TurnProvenance struct {
	Turn        string        `json:"turn"`
	Authors     []EntryAuthor `json:"authors,omitempty"`
	MoreAuthors int           `json:"more_authors,omitempty"`
	Outside     bool          `json:"outside,omitempty"`
	Web         bool          `json:"web,omitempty"`
}

// NewTurnProvenance is turn's provenance from every author it read, as an
// [AuthorLedger] counts them.
func NewTurnProvenance(turn string, authors []provenance.Author, web bool) TurnProvenance {
	var l AuthorLedger
	for _, a := range authors {
		l.Add(a)
	}
	l.Turn, l.Web = turn, web
	return l.TurnProvenance
}

// AuthorLedger is a turn's provenance as it is gathered while the turn reads
// (a run's row): the first [TurnAuthorsMax] authors named, and an 8-byte hash
// of each one past them in Seen, so reading an author again changes nothing.
// Past [TurnMoreAuthorsMax] hashes, MoreAuthors stops at one more than them,
// which says more than that many ([TurnProvenance.MorePast]).
type AuthorLedger struct {
	TurnProvenance
	Seen []string `json:"seen,omitempty"`
}

// Add records that the turn read a, answering whether the ledger changed: an
// author it already holds, or any past its count's stop, changes nothing. IT
// HOLDS ONLY WHAT [TurnProvenance.Validate] TAKES, since a name refused at the
// take costs the turn everything it wrote: a seat no handle spells and a kind no
// build names are left off, and what is left of a is judged.
func (l *AuthorLedger) Add(a provenance.Author) bool {
	if !iam.ValidSeatHandle(a.Seat) {
		a.Seat = ""
	}
	if !a.Kind.Valid() {
		a.Kind = ""
	}
	changed := false
	if a.Outside() && !l.Outside {
		l.Outside, changed = true, true
	}
	named := EntryAuthor{Kind: a.Kind, Seat: a.Seat}
	switch {
	case slices.Contains(l.Authors, named):
	case len(l.Authors) < TurnAuthorsMax:
		l.Authors, changed = append(l.Authors, named), true
	case l.MorePast():
	default:
		sum := sha256.Sum256([]byte(string(named.Kind) + "\x00" + named.Seat))
		h := hex.EncodeToString(sum[:8])
		switch {
		case slices.Contains(l.Seen, h):
		case len(l.Seen) < TurnMoreAuthorsMax:
			l.Seen, l.MoreAuthors, changed = append(l.Seen, h), len(l.Seen)+1, true
		default:
			l.MoreAuthors, changed = TurnMoreAuthorsMax+1, true
		}
	}
	return changed
}

// MorePast reports whether MoreAuthors is past [TurnMoreAuthorsMax]: more
// than that many authors past the named, however many more.
func (p TurnProvenance) MorePast() bool { return p.MoreAuthors > TurnMoreAuthorsMax }

// Validate refuses provenance no reader could trust: no turn or one past
// [TurnIDMaxBytes], authors past their bound, a kind no build names, a seat
// no handle spells, and an Outside that a named outside author contradicts.
func (p TurnProvenance) Validate() error {
	switch {
	case p.Turn == "" || len(p.Turn) > TurnIDMaxBytes:
		return fmt.Errorf("executorkeep: a turn's provenance names turn %q, which is no turn id", p.Turn)
	case len(p.Authors) > TurnAuthorsMax || p.MoreAuthors < 0:
		return fmt.Errorf("executorkeep: a turn's provenance names %d authors and %d more, past the %d it "+
			"names", len(p.Authors), p.MoreAuthors, TurnAuthorsMax)
	}
	for _, a := range p.Authors {
		switch {
		case a.Kind != "" && !a.Kind.Valid():
			return fmt.Errorf("executorkeep: author kind %q is not one of %s", a.Kind, words.Or(iam.ActorKinds))
		case a.Seat != "" && !iam.ValidSeatHandle(a.Seat):
			return fmt.Errorf("executorkeep: author seat %q is not a seat's handle", a.Seat)
		case a.Author().Outside() && !p.Outside:
			return fmt.Errorf("executorkeep: turn %s names an author outside the company and says none is",
				p.Turn)
		}
	}
	return nil
}

// LeftOutReason is why an apply left a file out. A newer build's reason is a
// value, said as it came.
type LeftOutReason string

const (
	// LeftTooLarge is a file past [HarnessFileMaxBytes].
	LeftTooLarge LeftOutReason = "too_large"

	// LeftNotText is a file that is not valid UTF-8: memory, skill and
	// instruction files are text, and a reader hands them to a model.
	LeftNotText LeftOutReason = "not_text"

	// LeftBadPath is a path past [ValidHarnessPath].
	LeftBadPath LeftOutReason = "bad_path"

	// LeftOverSet is a file the set's bytes ([HarnessSetMaxBytes]), files
	// ([HarnessSetMaxFiles]) or entries ([HarnessSetMaxEntries]) had no room
	// left for, or one of a skill they had none for whole ([KeptAsOne]).
	LeftOverSet LeftOutReason = "over_set"

	// LeftNoRoom is a change the record had no room for with every file's
	// content in an object: its entries and paths alone filled it. The file
	// stays as stored, less any entry naming a file the change made gone; where
	// that copy has no room either, it stays whole, and each file it names
	// stays too, its removal left out for the same reason.
	LeftNoRoom LeftOutReason = "no_room"

	// LeftEvicted is a stored file its harness never loads, the oldest
	// written, taken out of a full set for a newer file of the turn; or, once
	// none of those is left, one it writes again ([Together]'s Again), for a
	// file nothing does.
	LeftEvicted LeftOutReason = "evicted"

	// LeftDelivered is a file the harness wrote at a path its launch
	// delivered (a tool skill, a setup file, a file the engine keeps in
	// the home), or under a delivered skill's name: a seat may not shadow
	// what a person wrote around the gate that keeps it theirs. So is a
	// skill of the harness's own the run changed, named by its directory, or
	// by the file where the launch left or restored that; and a setting of
	// the setup's the run took out of the file it stands in.
	LeftDelivered LeftOutReason = "delivered"

	// LeftUnbased is a file of a box whose record of what its launch gave it
	// no longer matched the digest the run's row kept: no change can be told
	// from a base the run itself may have rewritten.
	LeftUnbased LeftOutReason = "unbased"

	// LeftUnapplied is a file of a capture no node applied and none will: the
	// queue it would have waited in refused it, or there is none; the log refused
	// it for good; it waited too long and was dropped ([TakeDropped]); or its
	// seat was removed. The stored copy stands. One a later node may still apply
	// is [LeftPending].
	LeftUnapplied LeftOutReason = "unapplied"

	// LeftPending is a file of a capture that waits, sealed, for a node that
	// can apply it: the stored copy stands until one does, and the take's own
	// row on the log then says what became of it.
	LeftPending LeftOutReason = "pending"

	// LeftStillRunning is a file a run changed while its harness was still
	// running when its box was read last (a stop or a cap whose end the job
	// did not take): a harness mid-write leaves a file no merge can trust.
	LeftStillRunning LeftOutReason = "still_running"

	// LeftUnkeyed is a memory directory its harness names after the box's
	// working directory, by a rule measured for characters, a length or
	// releases that directory's path or the box's harness does not keep to:
	// the directory the harness used is not known, so it is neither restored
	// nor taken, and the stored copy stands.
	LeftUnkeyed LeftOutReason = "unkeyed"

	// LeftOtherKey is a memory directory its harness named after a working
	// directory other than the box's own: not the one the seat's memory is
	// restored into, so not the seat's. Where the scope is left out too, as
	// unkeyed say, which of them is the box's own is not known.
	LeftOtherKey LeftOutReason = "other_key"

	// LeftInCheckout is a memory directory inside a repository's checkout:
	// the repository's to keep, not the seat's, so neither restored nor taken.
	// One a run made a link into a checkout, or around one, is not taken, nor is
	// a skill a run linked from the checkout of one of its repositories.
	LeftInCheckout LeftOutReason = "in_checkout"

	// LeftNeverCarried is a path inside what the take carries (a skill's directory,
	// a harness's own folder) that its harness's row never carries: a lock, its own
	// state, a repository's or a package manager's tree, or a file it would load code
	// or configuration from. The rest comes back without it.
	LeftNeverCarried LeftOutReason = "never_carried"

	// LeftHoldsSecret is a file of the harness's configuration ([FileConfig]) that holds
	// a value the job was handed as a secret, or what reads as one. KEPT NOWHERE, never
	// kept with the value taken out: a script or a definition with a word missing is one
	// that fails in every later run, where a note only reads oddly.
	LeftHoldsSecret LeftOutReason = "holds_secret"

	// LeftOverrules is an entry of the harness's settings ([LeftOut.Entry]), or a file the
	// harness runs or reads rules in, that would take from a run what its launch gives it, or
	// decide that in the launch's place: its model, its sign-in, its own tools. The turn's is
	// not kept, and an entry the seat holds is given to no run whose launch it would overrule.
	LeftOverrules LeftOutReason = "overrules_launch"

	// LeftInvalid is an entry the harness itself reads no setting in ([LeftOut.Entry]), or a
	// file it can't read or would not start with: Claude Code drops a whole settings file for
	// one value of a wrong type, Codex every command rule for one file it can't parse, and
	// OpenCode answers nothing beside a plugin whose setup never ends, so kept it would cost
	// the seat every other.
	LeftInvalid LeftOutReason = "invalid"

	// LeftSameName is a file, or an entry of one ([LeftOut.Entry]), that gives a thing the name
	// of another the run has, where the harness starts with no two of one name: Qwen Code's
	// extensions, whatever the case of their letters. The stored copy stands, and a run is given
	// it once the other is gone.
	LeftSameName LeftOutReason = "same_name"

	// LeftSetupUnknown is a memory directory the harness shares with the
	// box's setup, in a box whose setup the engine cannot list: what of it is
	// the setup's is not known, so it is neither emptied, restored nor taken.
	LeftSetupUnknown LeftOutReason = "setup_unknown"

	// LeftUnlisted is a memory directory a listing of the box did not read
	// whole: it holds more than its share of what a listing reads, the box
	// cannot enter it or did not hand over each of its files, a link or a file
	// stands where it was, or one of those hides it from above. At a launch it
	// is neither restored nor taken. At a take the files the listing did reach
	// are taken, none of a directory past its share behind a link, and no file
	// is read as deleted. Of skills a run linked in, those past as many as a
	// take reads through.
	LeftUnlisted LeftOutReason = "unlisted"

	// LeftOutsideHome is a memory directory a person's setting moved outside
	// the box's home: a mount or a place they chose, maybe shared with more
	// than the seat, which the seat's set, kept by paths under the home, does
	// not name. It is neither restored nor taken, and the stored copy stands.
	// Or a skill a run linked from there, whose files are not taken.
	LeftOutsideHome LeftOutReason = "outside_home"

	// LeftHoldsHarnessFiles is a memory directory a person's setting, or a
	// link a run left in its place, put at or around the harness's other files
	// (the home, its configuration directory, its sessions, credentials or
	// settings, or another scope the seat carries): carrying it would carry
	// them, so it is neither restored nor taken. Or a skill that is a link there.
	LeftHoldsHarnessFiles LeftOutReason = "holds_harness_files"

	// LeftPlaceUnchecked is a memory directory its harness did not say where
	// it kept: taken where its launch placed it, which the harness may have
	// moved by a setting the box could not read.
	LeftPlaceUnchecked LeftOutReason = "place_unchecked"

	// LeftPlaceUnusable is a memory directory a launch could not use: one
	// standing in a directory that really lies outside the box's home, one
	// reached through a link or below a file, or one it could not empty or
	// make. Where it is the place the box's harness last said it kept
	// the memory, the memory is restored where the launch places it alone;
	// where it is the launch's own, it is neither restored nor taken.
	LeftPlaceUnusable LeftOutReason = "place_unusable"

	// LeftHeldBySeat is a note a run changed where its harness kept the
	// memory but the launch restored nowhere (a box's first run there): the
	// run never saw the seat's copy, so its change is not taken and the
	// seat's version stands. What the run added is taken.
	LeftHeldBySeat LeftOutReason = "held_by_seat"

	// LeftPlaceUntimed is a memory directory a box's first run wrote where
	// its harness kept it, in a box with no `stat`: the run's notes there
	// cannot be told from the box's own by when they changed, so none is
	// taken.
	LeftPlaceUntimed LeftOutReason = "place_untimed"

	// LeftStoreRefused is a store its harness's row declares that the take's
	// rebuild refused (one the driver cannot read, a virtual table, a value
	// the scrub cannot fit) or that has no room to rebuild or keep: no
	// unscrubbed byte of it is kept, and the stored copy stands.
	LeftStoreRefused LeftOutReason = "store_refused"

	// LeftNotRestored is a store the launch could not write into the box as
	// its object holds it: the harness ran without it, so what the box holds
	// there is not the seat's to take, and the stored copy stands.
	LeftNotRestored LeftOutReason = "not_restored"

	// LeftChangedMeanwhile is a file kept whole, a store or a text file, that
	// the turn changed or removed and another turn or a person had changed or
	// deleted since its box was given it, while the turn ran or, for a capture
	// that waited, after: what was applied first stands, a delete too, and this
	// change is named ([ChangedMeanwhile]). So is a file such a capture lost an
	// entry of, one it removed whose index line another wrote after its filing,
	// and a store's second change while its first still waits, whose stored copy
	// is neither's yet.
	LeftChangedMeanwhile LeftOutReason = "changed_meanwhile"

	// LeftRemovalHeld is a file the turn removed, or one it took entries out
	// of, while a file it changed was not kept: what it took out may stand in
	// that change alone, so the stored copy keeps it ([LeftOutReason.HoldsRemovals]).
	LeftRemovalHeld LeftOutReason = "removal_held"

	// LeftStateFile is a file of its harness's own state (when a dream last
	// ran), no note's text in it ([FileChange]'s StateFile), whose change was
	// not kept, whatever for: the stored copy stands, and nothing the turn
	// removed waits for it.
	LeftStateFile LeftOutReason = "state_file"

	// LeftRebuilt is a file its harness writes again from the store it is kept
	// with ([Together]'s Again), which itself had no room or was no text the set
	// holds: the stored copy stands until then, and nothing the turn removed
	// waits for it, or a set filled by such files could never let one go. Said
	// only where the store is kept: else it is named for the store's reason.
	LeftRebuilt LeftOutReason = "rebuilt"

	// LeftUntaken is a memory directory no read took anything of: the take
	// failed or ran out of its time, what to scrub it of was not known, or the
	// box or its record of its launch was gone. So is what the seat held at a
	// link the run made below a memory directory, or the skill it lies in, which
	// no take follows; and a store the harness may have dropped threads from,
	// with what is kept with it ([LeftOutReason.ForWith]). What the run changed there is not known, and the stored
	// copy stands.
	LeftUntaken LeftOutReason = "untaken"

	// LeftUnanswered is a store, or a file kept with one ([Together]), of which
	// nothing answered whether it may be kept, however often the take asked what
	// the harness had left. The stored copy stands, and so does what the turn
	// removed: its text may lie in what was given up.
	LeftUnanswered LeftOutReason = "unanswered"

	// LeftUnmergedEvicted is an earlier turn's text no run had merged
	// ([LeftChangedMeanwhile]), the oldest kept, dropped for a newer one past what a
	// set keeps of them ([HarnessUnmergedMax]).
	LeftUnmergedEvicted LeftOutReason = "unmerged_evicted"

	// LeftChangedUnkept is [LeftChangedMeanwhile] of a text that is kept nowhere: it
	// is past what a record holds, or its turn lost more such texts than one take or
	// a set keeps.
	LeftChangedUnkept LeftOutReason = "changed_unkept"
)

// leftOutHolds answers, for each reason, whether a file left out for it is one
// the turn changed whose new content is kept nowhere: the turn may have moved
// another file's text into it, so what the turn removed stands as stored. A
// reason naming a place, or what a take of the same box names each time, holds
// nothing: a seat with one would never delete a note.
var leftOutHolds = map[LeftOutReason]bool{
	LeftTooLarge:         true,
	LeftNotText:          true,
	LeftBadPath:          true,
	LeftOverSet:          true,
	LeftNoRoom:           true,
	LeftDelivered:        true,
	LeftHoldsSecret:      true,
	LeftOverrules:        true,
	LeftInvalid:          true,
	LeftHeldBySeat:       true,
	LeftChangedMeanwhile: true,
	LeftChangedUnkept:    true,

	// Of these no change of the take lands, a removal included.
	LeftUnbased:      true,
	LeftUnapplied:    true,
	LeftPending:      true,
	LeftStillRunning: true,
	LeftUntaken:      true, // not read: a file it changed may lie there
	LeftUnanswered:   true, // read, and given up: likewise

	LeftEvicted:           false, // the writer's own, for the set's room
	LeftUnmergedEvicted:   false, // an earlier turn's text, never this one's
	LeftRemovalHeld:       false, // what holding leaves
	LeftStateFile:         false, // no note's text could have moved into it
	LeftRebuilt:           false, // its text is in the store
	LeftNeverCarried:      false, // in the box at every take
	LeftStoreRefused:      false, // refused at every take, and never restored
	LeftNotRestored:       false, // the stored copy, which the run never saw
	LeftUnkeyed:           false,
	LeftOtherKey:          false,
	LeftInCheckout:        false,
	LeftSetupUnknown:      false,
	LeftSameName:          false, // at every take while the other stands
	LeftUnlisted:          false,
	LeftOutsideHome:       false,
	LeftHoldsHarnessFiles: false,
	LeftPlaceUnchecked:    false,
	LeftPlaceUnusable:     false,
	LeftPlaceUntimed:      false,
}

// FileRank is a file's place among a set's as the set's bounds are filled: a
// store first, since it names what other files are of, then what its harness
// loads, its configuration after the seat's notes and skills ([FileConfig]) and
// what it writes again from a store last of that ([WrittenAgain]), then what it
// only keeps ([FileChange]'s Binary and Unloaded).
func FileRank(kind FileKind, store, again, unloaded bool) int {
	switch {
	case store:
		return 0
	case unloaded:
		return 4
	case again:
		return 3
	case kind == FileConfig:
		return 2
	}
	return 1
}

// Room is what files take of a set's bounds: how many they are, their text's bytes as
// kept ([KeptBytes]) and their keyed entries. A store's bytes are none of it: a set's
// stores have a bound of their own ([HarnessStoresMaxBytes]).
type Room struct {
	Files   int
	Bytes   int64
	Entries int
}

// plus is r and n times of, which takes of away where n is negative.
func (r Room) plus(of Room, n int) Room {
	return Room{Files: r.Files + n*of.Files, Bytes: r.Bytes + int64(n)*of.Bytes, Entries: r.Entries + n*of.Entries}
}

// within reports whether r is no more than quarters of a set's bounds.
func (r Room) within(quarters int) bool {
	return setQuarters*r.Files <= quarters*HarnessSetMaxFiles &&
		setQuarters*r.Bytes <= int64(quarters)*HarnessSetMaxBytes &&
		setQuarters*r.Entries <= quarters*HarnessSetMaxEntries
}

// How much of a set, in quarters, its harness's configuration ([FileConfig]) may take, and
// how much its skills and configuration together, WHICHEVER CAME FIRST. A person's own folder
// holds some tens of configuration files, a few KB each. Skills come by the pack: one command
// installs a public one of 19 in 478 files, past all of a set (github.com/anthropics/skills,
// counted in December 2026). A skill can be installed again, where a note is what a run
// learned: so notes and instructions keep a quarter, eighty files and half a mebibyte.
const (
	setQuarters    = 4
	configQuarters = 2
	skillQuarters  = 3
)

// SetRoom is what a set's files take of its bounds, what of that is its harness's
// configuration, and what its skills and configuration. Its zero is an empty set's.
type SetRoom struct{ all, skills, config Room }

// Add counts n more files of kind that take of each, or fewer where n is negative.
func (r *SetRoom) Add(kind FileKind, of Room, n int) {
	r.all = r.all.plus(of, n)
	if kind == FileSkill || kind == FileConfig {
		r.skills = r.skills.plus(of, n)
	}
	if kind == FileConfig {
		r.config = r.config.plus(of, n)
	}
}

// Fits reports whether a set of r has room for a file of kind that takes of.
func (r SetRoom) Fits(kind FileKind, of Room) bool {
	r.Add(kind, of, 1)
	return r.all.within(setQuarters) && (kind != FileSkill && kind != FileConfig || r.skills.within(skillQuarters)) &&
		(kind != FileConfig || r.config.within(configQuarters))
}

// LeftFor is why c, not kept for why, is named: a state file for being one,
// whatever for, and one its harness writes again ([WrittenAgain]) for that where
// why is the file's own, since nothing the turn removed waits for either.
func (c FileChange) LeftFor(why LeftOutReason, again bool) LeftOutReason {
	switch {
	case c.StateFile:
		return LeftStateFile
	case again && slices.Contains([]LeftOutReason{LeftTooLarge, LeftNotText, LeftBadPath, LeftOverSet, LeftNoRoom}, why):
		return LeftRebuilt
	}
	return why
}

// Left is c as it is named left out for why, of size bytes ([LeftOut.Size]).
func (c FileChange) Left(why LeftOutReason, size int64) LeftOut {
	return LeftOut{Path: c.Path, Why: why, Size: size, Config: c.Kind == FileConfig}
}

// ForWith is why a file kept with a store ([Together]) left out for r is named: a
// reason that speaks of the store alone holds none of the turn's removals, and the
// turn may have moved a text into that file.
func (r LeftOutReason) ForWith() LeftOutReason {
	switch r {
	case LeftStoreRefused, LeftNotRestored, LeftStateFile:
		return LeftUntaken
	}
	return r
}

// HoldsRemovals reports whether a turn that left a file out for r keeps, as
// stored, every file and entry it removed. A newer build's reason does: a
// removal held is said and made again, and lost text is neither.
func (r LeftOutReason) HoldsRemovals() bool {
	holds, known := leftOutHolds[r]
	return holds || !known
}

// LeftOutReasons are this build's reasons.
var LeftOutReasons = []LeftOutReason{LeftTooLarge, LeftNotText, LeftBadPath, LeftOverSet, LeftNoRoom,
	LeftDelivered, LeftUnbased, LeftUnapplied, LeftPending, LeftStillRunning, LeftUnkeyed, LeftOtherKey,
	LeftInCheckout, LeftNeverCarried, LeftHoldsSecret, LeftOverrules, LeftInvalid, LeftSameName, LeftSetupUnknown,
	LeftUnlisted, LeftEvicted, LeftOutsideHome,
	LeftHoldsHarnessFiles, LeftPlaceUnchecked, LeftPlaceUnusable, LeftHeldBySeat, LeftPlaceUntimed,
	LeftStoreRefused, LeftNotRestored, LeftChangedMeanwhile, LeftRemovalHeld, LeftStateFile,
	LeftRebuilt, LeftUntaken, LeftUnanswered, LeftUnmergedEvicted,
	LeftChangedUnkept}

// Valid is whether r is one of this build's reasons.
func (r LeftOutReason) Valid() bool { return slices.Contains(LeftOutReasons, r) }

// LeftOut is one file an apply did not keep, and why: its stored copy, if
// any, stands.
type LeftOut struct {
	Path string        `json:"path" untrusted:"name"`
	Why  LeftOutReason `json:"why"`

	// Size is how big what was not kept is, by why: a store's own bytes in its
	// box with its write-ahead log's ([LeftStoreRefused], [LeftStillRunning]);
	// its stored copy's ([LeftNotRestored]); its rebuilt copy's for every other
	// reason. Four size more than a store: [LeftChangedMeanwhile] a text file
	// too, the turn's copy, or for a removal the copy that stands;
	// [LeftChangedUnkept] the turn's copy; [LeftUnmergedEvicted] the text that
	// went; and [LeftOtherKey] its directory, the space all in it takes on the
	// box's disk. 0 is one not sized, or a file the run emptied.
	Size int64 `json:"size,omitempty"`

	// Config is one of the harness's configuration ([FileConfig]), or the directory it
	// lies in: NOTHING THE TURN REMOVED WAITS FOR IT ([LeftOut.Holds]).
	Config bool `json:"config,omitempty"`

	// Entry is the one entry of the file that was left out, as a person knows it
	// ([EntryName]): `env.NODE_ENV`, `hooks.Stop`. Empty for the file.
	Entry string `json:"entry,omitempty" untrusted:"name"`
}

// Holds reports whether what the turn removed stands as stored, f having been left out:
// where its reason says so ([LeftOutReason.HoldsRemovals]), but never for a file of the
// harness's configuration. A folder a program writes in may hold a picture or a log at
// every take, and a seat whose take always names one would never delete a note.
func (f LeftOut) Holds() bool { return !f.Config && f.Why.HoldsRemovals() }

// LeftOuts is what one apply left out: at most [LeftOutNamedMax] named, in
// the order it met them, a take's stores before the rest, and how many more, past that bound or a reason's
// own ([LeftOuts.Count]), sent even at none so a reader never guesses at a
// missing count.
type LeftOuts struct {
	Files []LeftOut `json:"files,omitempty"`
	More  int       `json:"more"`
}

// Add names one more file left out, or counts it past the bound, where the
// first whose reason holds the turn's removals is named in another's place, so
// a reader of the named ones alone knows they are held. A path that is no path
// is named by as much of it as is one.
func (l *LeftOuts) Add(p string, why LeftOutReason) { l.Name(LeftOut{Path: p, Why: why}) }

// AddSized names p left out for why, of size bytes, 0 for not sized ([LeftOut.Size]).
func (l *LeftOuts) AddSized(p string, why LeftOutReason, size int64) {
	l.Name(LeftOut{Path: p, Why: why, Size: size})
}

// AddStore names the store p left out for why, of size bytes, BEFORE THE REST, so
// a reader of the named ones alone knows it: what is kept with it ([Together])
// goes by what became of it.
func (l *LeftOuts) AddStore(p string, why LeftOutReason, size int64) {
	var named LeftOuts
	named.AddSized(p, why, size)
	l.Files = append(named.Files, l.Files...)
	if len(l.Files) > LeftOutNamedMax {
		last := l.Files[LeftOutNamedMax]
		l.Files = l.Files[:LeftOutNamedMax]
		l.Name(last)
	}
}

// Name is [LeftOuts.Add] of f as it stands.
func (l *LeftOuts) Name(f LeftOut) {
	f.Path = textcut.Bytes(strings.ToValidUTF8(f.Path, "�"), HarnessPathMaxBytes)
	f.Entry = textcut.Bytes(f.Entry, EntryKeyMaxBytes)
	if len(l.Files) >= LeftOutNamedMax {
		l.More++
		if f.Holds() && !l.HoldRemovals() {
			l.Files = slices.Clone(l.Files) // a copy of l shares the array
			l.Files[len(l.Files)-1] = f
		}
		return
	}
	l.Files = append(l.Files, f)
}

// Count counts n more files left out unnamed, which a reason's own bound
// keeps from crowding out the rest.
func (l *LeftOuts) Count(n int) { l.More += n }

// Join names every file other names, after l's, as [LeftOuts.Add] would.
func (l *LeftOuts) Join(other LeftOuts) {
	for _, f := range other.Files {
		l.Name(f)
	}
	if other.More > 0 {
		l.More += other.More
	}
}

// HoldRemovals reports whether any file named holds the turn's removals
// ([LeftOut.Holds]).
func (l LeftOuts) HoldRemovals() bool { return slices.ContainsFunc(l.Files, LeftOut.Holds) }

// Empty reports an apply that left nothing out.
func (l LeftOuts) Empty() bool { return len(l.Files) == 0 && l.More == 0 }

// Within reports whether what was left out is named within its bounds.
func (l LeftOuts) Within() bool {
	if len(l.Files) > LeftOutNamedMax || l.More < 0 {
		return false
	}
	for _, f := range l.Files {
		if len(f.Path) > HarnessPathMaxBytes || !utf8.ValidString(f.Path) || f.Why == "" || f.Size < 0 ||
			!ValidEntryKey(f.Entry) {
			return false
		}
	}
	return true
}

// TakeState is what a take of a seat's harness memory found its job in: part
// of the take's operation id (executordomain.HarnessApplyOpID), so a read that
// could keep no file never spends the id of a later one that can.
type TakeState string

const (
	// TakeFinal is a take of a job that is over, from a box holding the record
	// its launch wrote: the only one that changes files.
	TakeFinal TakeState = "final"

	// TakeStillRunning is a take whose harness outlived its stop
	// ([LeftStillRunning]).
	TakeStillRunning TakeState = "still_running"

	// TakeUnbased is a take whose box holds another record than its launch
	// wrote ([LeftUnbased]), whether or not its job is over.
	TakeUnbased TakeState = "unbased"

	// TakeUntaken is a take that read nothing ([LeftUntaken]).
	TakeUntaken TakeState = "untaken"

	// TakeDropped is the end of a take that waited and never will be applied
	// ([LeftPending]): it changes no file and names each ([LeftUnapplied]).
	TakeDropped TakeState = "dropped"
)

// TakeStates are the five.
var TakeStates = []TakeState{TakeFinal, TakeStillRunning, TakeUnbased, TakeUntaken, TakeDropped}

// Valid is whether s is one of this build's states.
func (s TakeState) Valid() bool { return slices.Contains(TakeStates, s) }

// KeptBytes is what a file costs its set's bound ([HarnessSetMaxBytes]): its
// content as a record encodes it where kept inline (escaping grows text up to
// sixfold, and the set's read answer carries it so), its size where an object
// holds it, which the answer only names.
func KeptBytes(size int64, encodedInline int, inline bool) int64 {
	if inline {
		return int64(encodedInline)
	}
	return size
}
