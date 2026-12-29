package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// THE SETTINGS THE WHOLE FLEET HAS ONE VALUE OF (internal/config's SettingFleet), such as how many
// copies its streams keep. Two records. WHAT IT IS TO HAVE is what people set, and no node's file has a
// say in it: every write is at the version it was read at, so of two who change it at once one is told.
// HOW FAR IT HAS COME is the word of the one node that brings the streams there, for whoever asks any
// other. Nobody writes both, so a change is never refused for a step that was made meanwhile.

// FleetSettings is what the fleet is to have.
type FleetSettings struct {
	// Settings are those that somebody set, as a node's file would have them, in JSON. One that isn't
	// there stays as it is, and a name this build doesn't know is a later one's.
	Settings json.RawMessage `json:"settings"`

	// By, ByKind and OperatorID are who changed them last, as [SeatPause.By]'s are, and At is when.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	At         time.Time     `json:"at"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// FleetSettingsState is how far the fleet has come to what it is to have, as the node that brings it there
// last saw it.
type FleetSettingsState struct {
	// Of is the version of the settings it is about ([FleetSettings.Version]), 0 where nobody set any.
	Of uint64 `json:"of"`

	// Settings is each setting there is of the kind, set or not, by its path.
	Settings map[string]FleetSettingState `json:"settings"`

	// Node is who wrote it, and At when.
	Node string    `json:"node"`
	At   time.Time `json:"at"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// FleetSettingState is how far one of them has come.
type FleetSettingState struct {
	// Is is what the streams have now that it is about, as a node's file would say it: that of the one
	// farthest from what is asked for, and the least of them where nobody asked.
	Is json.RawMessage `json:"is"`

	// Streams is how many streams it is about, and Done how many of them have what is asked for.
	Streams int `json:"streams"`
	Done    int `json:"done"`

	// Since is when one more of them last came to have it, or when it was asked for where none has since. It is
	// zero where all of them have it, or nobody asked.
	Since time.Time `json:"since,omitzero"`

	// Waits is a sentence on what has to come first, empty where nothing does: they all have it, or the
	// next one is on its way. HoldsMore is whether that is for the streams to hold less than they do, which
	// is no fault and nobody's to see to.
	Waits     string `json:"waits,omitempty"`
	HoldsMore bool   `json:"holds_more,omitempty"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

var (
	fleetSettingsFields      = jsoncarry.Names(FleetSettings{})
	fleetSettingsStateFields = jsoncarry.Names(FleetSettingsState{})
	fleetSettingStateFields  = jsoncarry.Names(FleetSettingState{})
)

// MarshalJSON writes the record with what a later build keeps on it.
func (s FleetSettings) MarshalJSON() ([]byte, error) {
	type plain FleetSettings
	return jsoncarry.Encode(plain(s), s.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (s *FleetSettings) UnmarshalJSON(data []byte) error {
	type plain FleetSettings
	var p plain
	extra, err := jsoncarry.Decode(data, &p, fleetSettingsFields)
	if err != nil {
		return err
	}
	*s = FleetSettings(p)
	s.Extra = extra
	return nil
}

// MarshalJSON writes the record with what a later build says in it.
func (s FleetSettingsState) MarshalJSON() ([]byte, error) {
	type plain FleetSettingsState
	return jsoncarry.Encode(plain(s), s.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (s *FleetSettingsState) UnmarshalJSON(data []byte) error {
	type plain FleetSettingsState
	var p plain
	extra, err := jsoncarry.Decode(data, &p, fleetSettingsStateFields)
	if err != nil {
		return err
	}
	*s = FleetSettingsState(p)
	s.Extra = extra
	return nil
}

// MarshalJSON writes it with what a later build says of it.
func (s FleetSettingState) MarshalJSON() ([]byte, error) {
	type plain FleetSettingState
	return jsoncarry.Encode(plain(s), s.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (s *FleetSettingState) UnmarshalJSON(data []byte) error {
	type plain FleetSettingState
	var p plain
	extra, err := jsoncarry.Decode(data, &p, fleetSettingStateFields)
	if err != nil {
		return err
	}
	*s = FleetSettingState(p)
	s.Extra = extra
	return nil
}

const (
	// MaxFleetSettingsBytes is the most [FleetSettings.Settings] takes as stored. Every setting there is of
	// the kind, given at its longest, takes less than one kilobyte.
	MaxFleetSettingsBytes = 8 << 10

	// MaxFleetSettingStates is the most settings a state names, nearly twice what there are of the kind.
	MaxFleetSettingStates = 32

	// MaxFleetSettingPathBytes is the longest path that one of them goes by.
	MaxFleetSettingPathBytes = 64

	// MaxFleetSettingIsBytes is the most [FleetSettingState.Is] takes: a number, spelled out.
	MaxFleetSettingIsBytes = 32

	// MaxFleetSettingWaitsBytes is the most [FleetSettingState.Waits] takes as stored.
	MaxFleetSettingWaitsBytes = 256
)

// ErrInvalidFleetSettings refuses a record [FleetSettings.Validate] or [FleetSettingsState.Validate] refuses.
var ErrInvalidFleetSettings = errors.New("coord: the settings of the whole fleet were refused")

// Validate refuses settings that are no object, or that nobody could be asked about.
func (s FleetSettings) Validate() error {
	stored, err := json.Marshal(s.Settings)
	switch {
	case err != nil || len(stored) == 0 || stored[0] != '{':
		return fmt.Errorf("%w: they are no JSON object", ErrInvalidFleetSettings)
	case len(stored) > MaxFleetSettingsBytes:
		return fmt.Errorf("%w: they take %d bytes stored, and at most %d", ErrInvalidFleetSettings, len(stored),
			MaxFleetSettingsBytes)
	case s.By == "" || !s.ByKind.Valid():
		return fmt.Errorf("%w: they need who set them, and what sort of author that is", ErrInvalidFleetSettings)
	case s.At.IsZero():
		return fmt.Errorf("%w: they need when they were set", ErrInvalidFleetSettings)
	}
	if err := checkActor("the settings of the whole fleet", s.By, s.OperatorID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidFleetSettings, err)
	}
	return nil
}

// Validate refuses a state that names no node, or that takes too much.
func (s FleetSettingsState) Validate() error {
	switch {
	case s.Node == "" || !plainWithin(s.Node, MaxNodeIDBytes) || s.At.IsZero():
		return fmt.Errorf("%w: how far they have come needs which node saw it, and when", ErrInvalidFleetSettings)
	case len(s.Settings) > MaxFleetSettingStates:
		return fmt.Errorf("%w: it says how far %d of them have come, and at most %d", ErrInvalidFleetSettings,
			len(s.Settings), MaxFleetSettingStates)
	}
	for _, path := range slices.Sorted(maps.Keys(s.Settings)) {
		if err := s.Settings[path].validate(path); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidFleetSettings, err)
		}
	}
	return nil
}

func (s FleetSettingState) validate(path string) error {
	is, err := json.Marshal(s.Is)
	switch {
	case path == "" || !plainWithin(path, MaxFleetSettingPathBytes):
		return fmt.Errorf("a setting's path takes at most %d plain bytes", MaxFleetSettingPathBytes)
	case err != nil || len(is) > MaxFleetSettingIsBytes:
		return fmt.Errorf("what %s is takes at most %d bytes stored", path, MaxFleetSettingIsBytes)
	case s.Done < 0 || s.Done > s.Streams:
		return fmt.Errorf("%d of %d streams have %s", s.Done, s.Streams, path)
	case TextBytes(s.Waits) > MaxFleetSettingWaitsBytes:
		return fmt.Errorf("what %s waits for takes %d bytes stored, and at most %d", path, TextBytes(s.Waits),
			MaxFleetSettingWaitsBytes)
	}
	return nil
}

// UTC is s with its instant in UTC, as the store keeps it.
func (s FleetSettings) UTC() FleetSettings {
	s.At = s.At.UTC()
	return s
}

// UTC is s with its instants in UTC, as the store keeps them.
func (s FleetSettingsState) UTC() FleetSettingsState {
	s.At, s.Settings = s.At.UTC(), maps.Clone(s.Settings)
	for path, one := range s.Settings {
		one.Since = one.Since.UTC()
		s.Settings[path] = one
	}
	return s
}

// The two records' classes in the positions register, and the one entry each holds.
const (
	FleetSettingsClass      = "fleet_settings"
	FleetSettingsStateClass = "fleet_settings_state"
	fleetSettingsEntry      = "fleet"
)

// FleetSettingsKey is the settings' key.
func FleetSettingsKey() string { return FleetSettingsEntryKey(fleetSettingsEntry) }

// FleetSettingsEntryKey spells an entry's key in the settings' class, whose one entry [FleetSettingsKey] names.
func FleetSettingsEntryKey(entry string) string { return DocumentKey(FleetSettingsClass, entry) }

// FleetSettingsEntryOf names the entry a key of the settings' class holds, false for any other key.
func FleetSettingsEntryOf(key string) (string, bool) {
	entry, ok := serverOf(FleetSettingsClass, key)
	return entry, ok && entry == fleetSettingsEntry
}

// FleetSettingsStateKey is the key of how far they have come.
func FleetSettingsStateKey() string { return FleetSettingsStateEntryKey(fleetSettingsEntry) }

// FleetSettingsStateEntryKey spells an entry's key in that one's class, whose one entry [FleetSettingsStateKey]
// names.
func FleetSettingsStateEntryKey(entry string) string {
	return DocumentKey(FleetSettingsStateClass, entry)
}

// FleetSettingsStateEntryOf names the entry a key of that class holds, false for any other key.
func FleetSettingsStateEntryOf(key string) (string, bool) {
	entry, ok := serverOf(FleetSettingsStateClass, key)
	return entry, ok && entry == fleetSettingsEntry
}

// FleetSettingsRecords is the fleet's two records.
//
// Every read RAISES rather than answering empty when the store cannot be read: where nobody set anything the
// streams stay as they are, which one that couldn't be read doesn't say.
type FleetSettingsRecords interface {
	// FleetSettings reads what the fleet is to have, false where nobody ever set any of it.
	FleetSettings(ctx context.Context) (FleetSettings, bool, error)

	// SetFleetSettings writes s at the version it was read at (0: none written yet), and reports false,
	// writing nothing, where another write moved it first.
	SetFleetSettings(ctx context.Context, s FleetSettings) (FleetSettings, bool, error)

	// WatchFleetSettings streams what the fleet is to have, the marker, then the writes, of which a reader that is
	// behind may be handed the last alone. The channel closes when ctx ends or the watch stops hearing the store.
	WatchFleetSettings(ctx context.Context) (<-chan FleetSettingsUpdate, error)

	// FleetSettingsState reads how far it has come, false where no node ever looked.
	FleetSettingsState(ctx context.Context) (FleetSettingsState, bool, error)

	// SetFleetSettingsState writes s, as [FleetSettingsRecords.SetFleetSettings] does the settings.
	SetFleetSettingsState(ctx context.Context, s FleetSettingsState) (FleetSettingsState, bool, error)
}

// FleetSettingsUpdate is one answer of [FleetSettingsRecords.WatchFleetSettings].
type FleetSettingsUpdate struct {
	// Settings are the settings, nil where nobody ever set any (or on the marker).
	Settings *FleetSettings

	// Current marks the end of what existed when the watch started; every update after it is a change.
	Current bool
}
