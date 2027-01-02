package executorkeep

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// THE MERGE RULE (package doc, "A seat's harness files"): a turn's diff
// against the copy its box was given, applied onto the copy kept NOW, per
// entry where the file's format has entries and per file otherwise. A
// person's delete made during the turn sticks: an entry comes back only if the
// turn wrote it, and a file kept whole never does ([ChangedMeanwhile]).

// Entry is one entry of a harness file, as its [Format] splits it: its key,
// the format's own name for it, and its text as the file holds it.
type Entry struct {
	Key  string `json:"key" untrusted:"name"`
	Text string `json:"text" untrusted:"fence"`
}

// Format is how a harness's file is split into entries and joined back. Each
// runner's formats are registered in [BuiltinFormats] beside [WholeFile].
//
// Split answers a file's entries in file order, each key once and of
// [ValidEntryKey]'s alphabet, so that Join(Split(c)) is c, or says what c does
// where the format has a layout of its own ([ClaudeSettings]); what of a file
// no entry holds is an entry of its own (a header, a frame).
type Format interface {
	Name() string
	Split(content string) ([]Entry, error)
	Join(entries []Entry) string
}

// Index is a format whose entries name other files of its set, and so stays
// whole when one goes. Refers names the path, in the same set, of the file an
// entry of the file at path indexes: when that file goes, the entry goes with
// it, so a harness never loads an index naming a file that is gone (Claude
// Code's MEMORY.md line for a removed memory file). A format no entry of which
// names a file is no Index, and a change never reads its files to unlink.
type Index interface {
	Format
	Refers(path string, e Entry) (target string, ok bool)
}

// LinedIndex is an index an agent merges by the lines it lacks ([ClaudeMemoryIndex]).
type LinedIndex interface {
	Index
	LackedLines(index, other string, stands func(file string) bool) string
}

// SkillRecords is a format whose entries each record one skill of its set,
// keyed by the skill's name: a person's delete of a skill its harness loads
// takes that skill's entry with it, as the harness's own delete does.
// SkillName is the key of the record of the skill at dir whose skill file
// holds skill; Loads reports whether the harness loads the skill at dir as
// one of those the file at records keeps the records of, isSkill saying
// whether a directory of the set holds a skill file.
type SkillRecords interface {
	SkillName(dir, skill string) string
	Loads(records, dir string, isSkill func(dir string) bool) bool
}

// Resolver is a format that decides each entry itself against the base, where
// [MergeOn] writes every entry the turn changed: one whose entries the turn and
// the kept copy both rewrite as a rule, each a fact with its own time
// ([QwenMemoryMeta]). Resolve is the merged file's entries from stored's and
// captured's, base being each entry's digest in the turn's base (nil for none)
// and values the text it kept of an entry ([BaseValuer]).
type Resolver interface {
	Format
	Resolve(stored, captured []Entry, base, values map[string]string) []Entry
}

// BaseValuer is a format whose merge reads some entries' text in the base, not
// only whether the turn changed them: BaseValues names their keys, whose text
// [BaseOf] keeps beside their digest ([EntryDigest.Text]).
type BaseValuer interface {
	Format
	BaseValues() []string
}

// LastLineOpen is a format whose last entry may end without the newline it gets
// once another is written after it (Join): the harness then changed nothing of
// it, so an entry is compared without its last newline ([sameText]).
type LastLineOpen interface {
	Format
	LastLineMayBeOpen()
}

// AnyOrder is a format whose harness may write an entry again with its parts in another
// order, which changes nothing of it: AnyOrder is an entry's text in the one order two of
// them are compared in ([entryDigest]).
type AnyOrder interface {
	Format
	AnyOrder(text string) string
}

// EntryNamer is a format whose keys say more than the name a person knows an entry by.
type EntryNamer interface {
	Format
	EntryName(key string) string
}

// EntryName is what a person knows the entry of f's of key by: its key, less what tells it from
// others of its name.
func EntryName(f Format, key string) string {
	if n, ok := f.(EntryNamer); ok {
		return n.EntryName(key)
	}
	return key
}

// entryDigest is the digest an entry of f's is compared by: its text's, whatever order its
// parts stand in where f says that changes nothing.
func entryDigest(f Format, text string) string {
	if o, ok := f.(AnyOrder); ok {
		text = o.AnyOrder(text)
	}
	return FileDigest(text)
}

// sameText reports whether text is an entry digest is of in f. EITHER SPELLING
// MATCHES, not a digest of one: a base states each entry's digest as its launch
// read it, the newline included.
func sameText(f Format, text, digest string) bool {
	if entryDigest(f, text) == digest {
		return true
	}
	if _, open := f.(LastLineOpen); !open {
		return false
	}
	bare := strings.TrimSuffix(text, "\n")
	return FileDigest(bare) == digest || FileDigest(bare+"\n") == digest
}

// BaseValueMaxBytes bounds an entry's text a base keeps: the one kept is a
// count's JSON member (`  "dirtyMutations": 12`, some 25 bytes), so 256 is
// room past any count, while text at length would weigh every routed take,
// whose base is otherwise digests ([FileBase]).
const BaseValueMaxBytes = 256

// Formats is a set of formats by name.
type Formats map[string]Format

// WholeFile is the format of a file with no entries: the file is its one
// entry, under the empty key, so it is merged as a whole and indexes nothing.
var WholeFile Format = wholeFile{}

type wholeFile struct{}

func (wholeFile) Name() string { return "whole_file" }

func (wholeFile) Split(content string) ([]Entry, error) { return []Entry{{Text: content}}, nil }

func (wholeFile) Join(entries []Entry) string {
	if len(entries) == 0 {
		return ""
	}
	return entries[0].Text
}

// BuiltinFormats is every format this build keeps a seat's harness files in,
// by name: the whole file, and each runner's own (internal/sandbox/executor's
// memory table names which file of which runner is in which).
func BuiltinFormats() Formats {
	return Formats{WholeFile.Name(): WholeFile, ClaudeMemoryIndex.Name(): ClaudeMemoryIndex,
		ClaudeServers.Name(): ClaudeServers, ClaudeSettings.Name(): ClaudeSettings,
		CodexConfig.Name(): CodexConfig, HermesMemoryEntries.Name(): HermesMemoryEntries,
		HermesSkillUsage.Name(): HermesSkillUsage, MuseMemoryIndex.Name(): MuseMemoryIndex,
		OpenCodeSettings.Name(): OpenCodeSettings, QwenExtensionState.Name(): QwenExtensionState,
		QwenMemoryIndex.Name(): QwenMemoryIndex, QwenMemoryMeta.Name(): QwenMemoryMeta,
		QwenSettings.Name(): QwenSettings, QwenSkillCurator.Name(): QwenSkillCurator,
		QwenWorkExtensions.Name(): QwenWorkExtensions}
}

// MergedEntry is one entry of a merged file: its key, and whether the turn
// wrote it (added it, or changed it from what it and the kept copy held).
type MergedEntry struct {
	Key   string
	Wrote bool
}

// Merged is one file after a merge: its content, nil where the file goes;
// its entries in file order; and whether it differs from the kept copy.
//
// Overtaken is that some change of a late turn's stands as stored instead,
// another turn's or a person's ([MergeStanding]); OvertakenText that text the
// turn wrote is among what was not kept, not removals alone.
type Merged struct {
	Content *string
	Entries []MergedEntry
	Changed bool

	Overtaken, OvertakenText bool
}

// ErrUnsplit reports a copy its format could not split into entries a merge
// can key: the caller merges the file whole instead ([WholeFile]).
var ErrUnsplit = errors.New("executorkeep: the file's format cannot split it into keyed entries")

// FileBase is a file as a turn's box was given it, named by digests: the
// whole file's ([FileDigest]) and each entry's, as its format split it then.
// ALL A MERGE NEEDS OF THE BASE is which entries it held and whether the turn
// changed each, which a digest answers as the text did, so a turn's capture
// crosses the router without the base's bytes, which the stored copy already
// holds or a person deleted ([MergeOn]); only an entry its format reads the
// base's value of keeps its text too ([BaseValuer]). Unsplit is a base its
// format could not key, which merges whole.
//
// Executable is whether the box was given it with its executable bit, set by
// whoever wrote it there ([MergeExecutable]).
type FileBase struct {
	Digest     string        `json:"digest"`
	Entries    []EntryDigest `json:"entries,omitempty"`
	Unsplit    bool          `json:"unsplit,omitempty"`
	Executable bool          `json:"executable,omitempty"`
}

// EntryDigest is one entry of a [FileBase]: its key and its text's digest
// ([entryDigest]), and the text itself where its format reads it ([BaseValuer]),
// at most [BaseValueMaxBytes].
type EntryDigest struct {
	Key    string `json:"key" untrusted:"name"`
	Digest string `json:"digest"`
	Text   string `json:"text,omitempty" untrusted:"fence"`
}

// BaseOf is content's base in format f: its digest, and each entry's where f
// keys it, else Unsplit.
func BaseOf(f Format, content string) FileBase {
	b := FileBase{Digest: FileDigest(content)}
	entries, err := split(f, &content)
	if err != nil {
		b.Unsplit = true
		return b
	}
	keep := map[string]bool{}
	if v, ok := f.(BaseValuer); ok {
		for _, k := range v.BaseValues() {
			keep[k] = true
		}
	}
	b.Entries = make([]EntryDigest, 0, len(entries))
	for _, e := range entries {
		d := EntryDigest{Key: e.Key, Digest: entryDigest(f, e.Text)}
		if keep[e.Key] && len(e.Text) <= BaseValueMaxBytes {
			d.Text = e.Text
		}
		b.Entries = append(b.Entries, d)
	}
	return b
}

// Whole is b as [WholeFile] keys it: the file is its one entry.
func (b FileBase) Whole() FileBase {
	return FileBase{Digest: b.Digest, Entries: []EntryDigest{{Digest: b.Digest}}, Executable: b.Executable}
}

// Says reports whether e is an entry of b in format f, as b had it; false for
// no base, or one that keyed no entry.
func (b *FileBase) Says(f Format, e Entry) bool {
	return b != nil && slices.ContainsFunc(b.Entries, func(was EntryDigest) bool {
		return was.Key == e.Key && sameText(f, e.Text, was.Digest)
	})
}

// Within reports whether b names a digest and entries a set could hold, each
// key once and of [ValidEntryKey]'s alphabet, and any text kept within
// [BaseValueMaxBytes] and its entry's digest's: a base a writer can trust to
// say what its box held.
func (b FileBase) Within() bool {
	if !validDigest(b.Digest) || len(b.Entries) > HarnessSetMaxEntries || (b.Unsplit && len(b.Entries) > 0) {
		return false
	}
	seen := make(map[string]bool, len(b.Entries))
	for _, e := range b.Entries {
		if seen[e.Key] || !ValidEntryKey(e.Key) || !validDigest(e.Digest) {
			return false
		}
		if e.Text != "" && (len(e.Text) > BaseValueMaxBytes || FileDigest(e.Text) != e.Digest) {
			return false
		}
		seen[e.Key] = true
	}
	return true
}

// validDigest reports whether d is a [FileDigest]: 64 lowercase hex digits.
func validDigest(d string) bool {
	if len(d) != 64 {
		return false
	}
	for i := range len(d) {
		if (d[i] < '0' || d[i] > '9') && (d[i] < 'a' || d[i] > 'f') {
			return false
		}
	}
	return true
}

// Merge is [MergeOn] from the base's bytes: base is the copy the turn's box
// was given, nil where it was given none.
func Merge(f Format, stored, base, captured *string) (Merged, error) {
	var b *FileBase
	if base != nil {
		of := BaseOf(f, *base)
		b = &of
	}
	return MergeOn(f, stored, b, captured)
}

// MergeOn is the file a turn leaves kept: the turn's diff from base (what its
// box was given, by digests, nil where it was given none) to captured (what it
// left), applied onto stored (what is kept now) in format f. Nil is a copy that
// does not exist.
//
// Per entry: one the turn added or changed is written as the turn left it,
// whatever stored holds (so it comes back where a person deleted it during
// the turn); one the turn removed goes; one the turn did not touch stays as
// stored has it, absent where a person deleted it. Stored's order is kept and
// a new entry is placed after the entry captured had before it ([placeNew]).
// A file left with no entry goes. A [Resolver] decides each entry itself.
func MergeOn(f Format, stored *string, base *FileBase, captured *string) (Merged, error) {
	return MergeStanding(f, stored, base, captured, nil, nil)
}

// Stands reports whether an entry a turn changed, or removed, stands as stored
// instead: a line of an index stands with the file it names, whose change was
// left out, and every entry removed stands where the turn's removals are held
// ([LeftOutReason.HoldsRemovals]). Asked of the entry as the turn left it, or
// of the stored one it removed.
type Stands func(e Entry, removed bool) bool

// MergeStanding is [MergeOn] with each entry stands reports left as stored
// has it, absent where stored has none; nil reports none. A [Resolver] is never
// asked: its entries are facts written together, not text, and one kept beside
// the rest of a newer group would be a state its harness never wrote; nor is
// since.
//
// since is given for a capture that waited to be applied, where somebody changed
// the file after it was filed: an entry changed, added or deleted since the base
// ([ChangedMeanwhile]) stands so where since says that was after the filing, and
// the merge says it was [Merged.Overtaken]. What else the turn changed lands,
// what it added included. Nil is a turn applied in order.
func MergeStanding(f Format, stored *string, base *FileBase, captured *string, stands Stands,
	since Since) (Merged, error) {
	decides, own := f.(Resolver)
	if own {
		stands, since = nil, nil // each entry is its own to decide, whoever wrote it
	}
	if stands == nil {
		stands = func(Entry, bool) bool { return false }
	}
	s, err := split(f, stored)
	if err != nil {
		return Merged{}, err
	}
	before, values, err := baseDigests(f, base)
	if err != nil {
		return Merged{}, err
	}
	c, err := split(f, captured)
	if err != nil {
		return Merged{}, err
	}
	was := byKey(s)
	after := byKey(c)
	var overtook map[string]bool
	if since != nil {
		overtook = overtaken(f, base, s, c, since)
	}
	wrote := map[string]bool{}
	for _, e := range c {
		prior, had := before[e.Key]
		if (had && sameText(f, e.Text, prior)) || overtook[e.Key] || stands(e, false) {
			continue
		}
		wrote[e.Key] = true
	}
	var out []Entry
	if own {
		out = decides.Resolve(s, c, before, values)
	} else {
		out = make([]Entry, 0, len(s)+len(c))
		for _, e := range s {
			_, kept := after[e.Key]
			if _, had := before[e.Key]; had && !kept && !overtook[e.Key] && !stands(e, true) {
				continue
			}
			if wrote[e.Key] {
				e.Text = after[e.Key]
			}
			out = append(out, e)
		}
		out = placeNew(out, c, wrote)
	}
	m := finish(f, stored, out, func(e Entry) bool {
		prior, ok := was[e.Key]
		return wrote[e.Key] && (!ok || !sameText(f, e.Text, entryDigest(f, prior)))
	})
	m.Overtaken = len(overtook) > 0
	for key := range overtook {
		if _, written := after[key]; written {
			m.OvertakenText = true
		}
	}
	return m, nil
}

// ChangedMeanwhile reports whether a turn's change to a file kept whole met
// another's: the turn left it otherwise than its base, and what is kept now is
// neither that base nor what the turn left. Each is a [FileDigest], empty for a
// copy that does not exist, so a file made, changed or deleted meanwhile all
// answer alike. No merge holds both, so the caller keeps what is stored and
// names the turn's change ([LeftChangedMeanwhile]).
func ChangedMeanwhile(stored, base, captured string) bool {
	return captured != base && stored != base && stored != captured
}

// MergeExecutable is whether a turn leaves a file kept executable, by
// [MergeOn]'s rule for one entry: as the turn left it (captured) where the
// turn changed the bit, its box was given no such file, or none is kept now
// (stored nil), and as stored has it otherwise.
func MergeExecutable(stored *bool, base *FileBase, captured bool) bool {
	if stored == nil || base == nil || base.Executable != captured {
		return captured
	}
	return *stored
}

// baseDigests is base's entry digests by key and the text it kept of any
// ([BaseValuer]), none for no base, refused [ErrUnsplit] where the base's
// format could not key it or it names keys a merge cannot tell apart.
func baseDigests(f Format, base *FileBase) (map[string]string, map[string]string, error) {
	if base == nil {
		return nil, nil, nil
	}
	if base.Unsplit {
		return nil, nil, fmt.Errorf("%w: %s could not split the turn's base", ErrUnsplit, f.Name())
	}
	out := make(map[string]string, len(base.Entries))
	values := map[string]string{}
	for _, e := range base.Entries {
		if _, twice := out[e.Key]; twice || !ValidEntryKey(e.Key) {
			return nil, nil, fmt.Errorf("%w: %s's base names key %q twice or past its alphabet", ErrUnsplit,
				f.Name(), e.Key)
		}
		out[e.Key] = e.Digest
		if e.Text != "" {
			values[e.Key] = e.Text
		}
	}
	return out, values, nil
}

// placeNew inserts each entry the turn wrote that out lacks after the entry
// captured held before it that out has (first where none is), and past every
// entry following that one which captured lacks: entries another write added
// meanwhile keep their place ahead of this turn's, as two appends land in the
// order they were kept.
func placeNew(out, captured []Entry, wrote map[string]bool) []Entry {
	saw := byKey(captured)
	anchor := -1
	for _, e := range captured {
		if i := slices.IndexFunc(out, func(o Entry) bool { return o.Key == e.Key }); i >= 0 {
			anchor = i
			continue
		}
		if !wrote[e.Key] {
			continue
		}
		for anchor+1 < len(out) {
			if _, seen := saw[out[anchor+1].Key]; seen {
				break
			}
			anchor++
		}
		anchor++
		out = slices.Insert(out, anchor, e)
	}
	return out
}

// Unlink is the file at path, kept as stored in format f, with every entry
// that refers to a file gone reports taken out ([Index.Refers]).
func Unlink(f Index, path string, stored string, gone func(target string) bool) (Merged, error) {
	s, err := split(f, &stored)
	if err != nil {
		return Merged{}, err
	}
	out := slices.DeleteFunc(slices.Clone(s), func(e Entry) bool {
		target, ok := f.Refers(path, e)
		return ok && gone(target)
	})
	return finish(f, &stored, out, func(Entry) bool { return false }), nil
}

// Without is the file kept as stored in format f with the entry keyed key
// taken out, and false where it holds none.
func Without(f Format, stored string, key string) (Merged, bool, error) {
	s, err := split(f, &stored)
	if err != nil {
		return Merged{}, false, err
	}
	out := slices.DeleteFunc(slices.Clone(s), func(e Entry) bool { return e.Key == key })
	if len(out) == len(s) {
		return Merged{}, false, nil
	}
	return finish(f, &stored, out, func(Entry) bool { return false }), true, nil
}

// finish is the merged file of entries out, in format f, against stored.
func finish(f Format, stored *string, out []Entry, wrote func(Entry) bool) Merged {
	m := Merged{Entries: make([]MergedEntry, 0, len(out))}
	for _, e := range out {
		m.Entries = append(m.Entries, MergedEntry{Key: e.Key, Wrote: wrote(e)})
	}
	if len(out) > 0 {
		joined := f.Join(out)
		m.Content = &joined
	}
	switch {
	case m.Content == nil || stored == nil:
		m.Changed = (m.Content == nil) != (stored == nil)
	default:
		m.Changed = *m.Content != *stored
	}
	return m
}

// split is a copy's entries, none for a copy that does not exist, refused
// [ErrUnsplit] where the format answers keys a merge cannot tell apart or a
// record cannot carry.
func split(f Format, content *string) ([]Entry, error) {
	if content == nil {
		return nil, nil
	}
	entries, err := f.Split(*content)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnsplit, f.Name(), err)
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if seen[e.Key] || !ValidEntryKey(e.Key) {
			return nil, fmt.Errorf("%w: %s splits a file into key %q twice or past its alphabet",
				ErrUnsplit, f.Name(), e.Key)
		}
		seen[e.Key] = true
	}
	return entries, nil
}

// byKey is entries' texts by key.
func byKey(entries []Entry) map[string]string {
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.Key] = e.Text
	}
	return out
}
