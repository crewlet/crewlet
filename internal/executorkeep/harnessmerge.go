package executorkeep

import (
	"errors"
	"fmt"
	"slices"
)

// THE MERGE RULE (package doc, "A seat's harness files"): a turn's diff
// against the copy its box was given, applied onto the copy kept NOW, per
// entry where the file's format has entries and per file otherwise. A
// person's delete made during the turn sticks: an entry comes back only if the
// turn wrote it.

// Entry is one entry of a harness file, as its [Format] splits it: its key,
// the format's own name for it, and its text as the file holds it.
type Entry struct {
	Key  string `json:"key" untrusted:"name"`
	Text string `json:"text" untrusted:"fence"`
}

// Format is how a harness's file is split into entries and joined back, and
// how its index stays whole when a file it indexes goes. Each runner's
// formats are registered in [BuiltinFormats] beside [WholeFile].
//
// Split answers a file's entries in file order, each key once and of
// [ValidEntryKey]'s alphabet, so that Join(Split(c)) is c; what of a file no
// entry holds is an entry of its own (a header, a frame). Refers names the
// path, in the same set, of the file an entry of the file at path indexes:
// when that file goes, the entry goes with it, so a harness never loads an
// index naming a file that is gone (Claude Code's MEMORY.md line for a
// removed memory file).
type Format interface {
	Name() string
	Split(content string) ([]Entry, error)
	Join(entries []Entry) string
	Refers(path string, e Entry) (target string, ok bool)
}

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

func (wholeFile) Refers(string, Entry) (string, bool) { return "", false }

// BuiltinFormats is every format this build keeps a seat's harness files in,
// by name.
func BuiltinFormats() Formats { return Formats{WholeFile.Name(): WholeFile} }

// MergedEntry is one entry of a merged file: its key, and whether the turn
// wrote it (added it, or changed it from what it and the kept copy held).
type MergedEntry struct {
	Key   string
	Wrote bool
}

// Merged is one file after a merge: its content, nil where the file goes;
// its entries in file order; and whether it differs from the kept copy.
type Merged struct {
	Content *string
	Entries []MergedEntry
	Changed bool
}

// ErrUnsplit reports a copy its format could not split into entries a merge
// can key: the caller merges the file whole instead ([WholeFile]).
var ErrUnsplit = errors.New("executorkeep: the file's format cannot split it into keyed entries")

// Merge is the file a turn leaves kept: the turn's diff from base (what its
// box was given) to captured (what it left), applied onto stored (what is kept
// now) in format f. Nil is a copy that does not exist.
//
// Per entry: one the turn added or changed is written as the turn left it,
// whatever stored holds (so it comes back where a person deleted it during
// the turn); one the turn removed goes; one the turn did not touch stays as
// stored has it, absent where a person deleted it. Stored's order is kept and
// a new entry is placed after the entry captured had before it ([placeNew]).
// A file left with no entry goes.
func Merge(f Format, stored, base, captured *string) (Merged, error) {
	s, err := split(f, stored)
	if err != nil {
		return Merged{}, err
	}
	b, err := split(f, base)
	if err != nil {
		return Merged{}, err
	}
	c, err := split(f, captured)
	if err != nil {
		return Merged{}, err
	}
	was := byKey(s)
	before := byKey(b)
	after := byKey(c)
	wrote := map[string]bool{}
	for _, e := range c {
		if prior, ok := before[e.Key]; !ok || prior != e.Text {
			wrote[e.Key] = true
		}
	}
	out := make([]Entry, 0, len(s)+len(c))
	for _, e := range s {
		_, kept := after[e.Key]
		if _, had := before[e.Key]; had && !kept {
			continue
		}
		if wrote[e.Key] {
			e.Text = after[e.Key]
		}
		out = append(out, e)
	}
	out = placeNew(out, c, wrote)
	return finish(f, stored, out, func(e Entry) bool {
		prior, ok := was[e.Key]
		return wrote[e.Key] && (!ok || prior != e.Text)
	}), nil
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
// that refers to a file gone reports taken out ([Format.Refers]).
func Unlink(f Format, path string, stored string, gone func(target string) bool) (Merged, error) {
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
