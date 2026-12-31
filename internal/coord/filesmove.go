package coord

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// HOW FAR THE COMPANY'S FILES HAVE COME to the object store that the settings of the whole fleet say they are to be in
// ([FleetSettings]). No step of a move goes by this record: the one of where they are ([ObjectBackends]) holds all that. It
// is the word of the one node that moves them, for whoever asks any other.

// FilesMove is how far they have come, as that node last saw it.
type FilesMove struct {
	// Of is the version of the settings that it is about ([FleetSettings.Version]), 0 where nobody set any, and Record that
	// of the record of where they are ([ObjectBackends.Version]).
	Of     uint64 `json:"of"`
	Record uint64 `json:"record"`

	// Done is whether they are all where they are to be, and each node that runs reaches them there.
	Done bool `json:"done"`

	// Since is when they last came any nearer, or when it was asked for where they haven't since. It is zero once Done.
	Since time.Time `json:"since,omitzero"`

	// Waits is a sentence on what has to come first, empty where nothing does, and GoesBy whether that is over by itself
	// before long, so that it is nobody's to see to.
	Waits  string `json:"waits,omitempty"`
	GoesBy bool   `json:"goes_by"`

	// Pass is the last look through the stores that they are to leave, nil before there was any. It stays once they left.
	Pass *FilesPass `json:"pass,omitempty"`

	// Emptying is what they left behind in the store that the fleet keeps itself, nil for nothing ([ObjectBackends.Emptying]).
	Emptying *FilesEmptying `json:"emptying,omitempty"`

	// Node is who wrote it, and At when.
	Node string    `json:"node"`
	At   time.Time `json:"at"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// FilesPass is one look through the stores that the files are to leave, which copies what the one they go to lacks.
type FilesPass struct {
	// Record is the version of the record of where they are that it goes by ([ObjectBackends.Version]).
	Record uint64 `json:"record"`

	// Held is what was there already, and Copied what it brought. About how many there are in all says [StorageCount].
	Held   FilesAmount `json:"held"`
	Copied FilesAmount `json:"copied"`

	// Damaged is what no store gives back whole, Failed what couldn't be copied, and Lost what no store had any more.
	Damaged FilesFound `json:"damaged"`
	Failed  FilesFound `json:"failed"`
	Lost    FilesFound `json:"lost"`

	// Ended is when it was over, zero while it is under way.
	Ended time.Time `json:"ended,omitzero"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

// FilesEmptying is how far the store is that they left, on its way to hold nothing.
type FilesEmptying struct {
	// Bytes is how much is still there, and From when that goes at the earliest.
	Bytes int64              `json:"bytes"`
	From  fleettime.Deadline `json:"from"`

	// Waits is a sentence on what keeps it there all the same, empty where nothing does.
	Waits string `json:"waits,omitempty"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

// FilesAmount is so many files, and what they take.
type FilesAmount struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// FilesFound is how many files something was found of, and the first [MaxFilesNamed] of them.
type FilesFound struct {
	Count int      `json:"count"`
	First []string `json:"first,omitempty"`
}

var (
	filesMoveFields     = jsoncarry.Names(FilesMove{})
	filesPassFields     = jsoncarry.Names(FilesPass{})
	filesEmptyingFields = jsoncarry.Names(FilesEmptying{})
)

// MarshalJSON writes the record with what a later build keeps on it.
func (m FilesMove) MarshalJSON() ([]byte, error) {
	type plain FilesMove
	return jsoncarry.Encode(plain(m), m.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (m *FilesMove) UnmarshalJSON(data []byte) error {
	type plain FilesMove
	var p plain
	extra, err := jsoncarry.Decode(data, &p, filesMoveFields)
	if err != nil {
		return err
	}
	*m = FilesMove(p)
	m.Extra = extra
	return nil
}

// MarshalJSON writes it with what a later build says of it.
func (p FilesPass) MarshalJSON() ([]byte, error) {
	type plain FilesPass
	return jsoncarry.Encode(plain(p), p.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (p *FilesPass) UnmarshalJSON(data []byte) error {
	type plain FilesPass
	var is plain
	extra, err := jsoncarry.Decode(data, &is, filesPassFields)
	if err != nil {
		return err
	}
	*p = FilesPass(is)
	p.Extra = extra
	return nil
}

// MarshalJSON writes it with what a later build says of it.
func (e FilesEmptying) MarshalJSON() ([]byte, error) {
	type plain FilesEmptying
	return jsoncarry.Encode(plain(e), e.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (e *FilesEmptying) UnmarshalJSON(data []byte) error {
	type plain FilesEmptying
	var p plain
	extra, err := jsoncarry.Decode(data, &p, filesEmptyingFields)
	if err != nil {
		return err
	}
	*e = FilesEmptying(p)
	e.Extra = extra
	return nil
}

const (
	// MaxFilesMoveWaitsBytes is the most [FilesMove.Waits] takes as stored, and [FilesEmptying.Waits]: a store's own words
	// ([MaxUnopenedWhyBytes]), and who heard them of which store.
	MaxFilesMoveWaitsBytes = 1 << 10

	// MaxFilesNamed is the most files that a [FilesFound] names.
	MaxFilesNamed = 5

	// MaxFilesNamedBytes is the most that the name of each of them takes as stored.
	MaxFilesNamedBytes = 256
)

// ErrInvalidFilesMove refuses a record that [FilesMove.Validate] refuses.
var ErrInvalidFilesMove = errors.New("coord: the record of how far the company's files have come was refused")

// Validate refuses a record that names no node, or that takes too much.
func (m FilesMove) Validate() error {
	switch {
	case m.Node == "" || !plainWithin(m.Node, MaxNodeIDBytes) || m.At.IsZero():
		return fmt.Errorf("%w: it needs which node saw it, and when", ErrInvalidFilesMove)
	case TextBytes(m.Waits) > MaxFilesMoveWaitsBytes:
		return fmt.Errorf("%w: what they wait for takes %d bytes stored, and at most %d", ErrInvalidFilesMove,
			TextBytes(m.Waits), MaxFilesMoveWaitsBytes)
	case m.Emptying != nil && TextBytes(m.Emptying.Waits) > MaxFilesMoveWaitsBytes:
		return fmt.Errorf("%w: what keeps the rest where they were takes %d bytes stored, and at most %d", ErrInvalidFilesMove,
			TextBytes(m.Emptying.Waits), MaxFilesMoveWaitsBytes)
	case m.Pass == nil:
		return nil
	}
	for _, found := range []FilesFound{m.Pass.Damaged, m.Pass.Failed, m.Pass.Lost} {
		if len(found.First) > min(found.Count, MaxFilesNamed) {
			return fmt.Errorf("%w: it names %d of %d files, and at most %d", ErrInvalidFilesMove, len(found.First),
				found.Count, MaxFilesNamed)
		}
		for _, name := range found.First {
			if TextBytes(name) > MaxFilesNamedBytes {
				return fmt.Errorf("%w: a file's name takes %d bytes stored, and at most %d", ErrInvalidFilesMove,
					TextBytes(name), MaxFilesNamedBytes)
			}
		}
	}
	return nil
}

// UTC is m with its instants in UTC, as the store keeps them.
func (m FilesMove) UTC() FilesMove {
	m.At, m.Since = m.At.UTC(), m.Since.UTC()
	if m.Pass != nil {
		pass := *m.Pass
		pass.Ended = pass.Ended.UTC()
		m.Pass = &pass
	}
	if m.Emptying != nil {
		emptying := *m.Emptying
		m.Emptying = &emptying
	}
	return m
}

// The record's class in the positions register, and the one entry that it holds.
const (
	FilesMoveClass = "files_move"
	filesMoveEntry = "fleet"
)

// FilesMoveKey is the record's key.
func FilesMoveKey() string { return FilesMoveEntryKey(filesMoveEntry) }

// FilesMoveEntryKey spells an entry's key in the record's class, whose one entry [FilesMoveKey] names.
func FilesMoveEntryKey(entry string) string { return DocumentKey(FilesMoveClass, entry) }

// FilesMoveEntryOf names the entry a key of the record's class holds, false for any other key.
func FilesMoveEntryOf(key string) (string, bool) {
	entry, ok := serverOf(FilesMoveClass, key)
	return entry, ok && entry == filesMoveEntry
}
