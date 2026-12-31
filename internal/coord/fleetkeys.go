package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// THE FLEET'S KEYS, which everything that the company keeps is sealed and signed under: an entry for each, whose material is
// sealed under the keys in its nodes' files, and one for each time that a key came into use. internal/fleetkeys reads and writes
// them, and has the rules that they go by.

// FleetKey is an entry of the set: a key, or that one came into use.
type FleetKey struct {
	// ID names it in whatever is sealed or signed under it ([ValidFleetKeyID]).
	ID string `json:"id"`

	// Rank says which was made after which, 1 for a first one.
	Rank int `json:"rank"`

	// MadeAt is when it was made, and By which node made it.
	MadeAt fleettime.Started `json:"made_at"`
	By     string            `json:"by"`

	// SignsOut is the operation that signed everybody out and had the key made for it, "" for any other key. ONCE IT IS IN USE, OR ONE
	// THAT CAME AFTER IT, NOTHING COUNTS THAT ANY OTHER SIGNED FOR A PERSON. It names the operation, so that one that is asked for
	// again signs nobody out who has signed in since.
	SignsOut string `json:"signs_out,omitempty"`

	// After names the last such key of those that whoever made this one had read, "" where there was none. THE RANK DOESN'T SAY what
	// came after it: a node that was away may bring one of a higher rank that was there before.
	After string `json:"after,omitempty"`

	// Use is zero in the entry of a key itself, and in one that says that it came into use the number of that use, from 1. THE
	// STORE TAKES ONE UNDER EACH NUMBER, and nothing writes over it, so nodes that each bring a key at once come to go by the
	// same one. It has the whole key with it, so that a store that says what is in use has that key too. The one of the highest
	// number seals.
	Use int `json:"use,omitempty"`

	// UsedSince is when it did, zero where Use is.
	UsedSince fleettime.Started `json:"used_since,omitzero"`

	// Store is the store that a use was written for, by the name that the first one there drew ([ValidFleetKeyID]). ONE THAT NAMES
	// ANOTHER COUNTS FOR NOTHING: it was written for a store that was lost since, whose nodes are not the ones that run here.
	Store string `json:"store,omitempty"`

	// Sealed is its material, once under each key that a node's file held for it, so that any one of them opens it.
	Sealed []string `json:"sealed"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// MaxFleetKeySeals is how many keys of the nodes' files one may be sealed under: a fleet has one, or two while it changes
// that one. Each takes at most [MaxFleetKeySealBytes], which is 32 bytes of material under the longest name of a key.
const (
	MaxFleetKeySeals     = 32
	MaxFleetKeySealBytes = 384
)

// MaxFleetKeySignsOutBytes is the longest [FleetKey.SignsOut]. The longest id that such an operation has is 165 bytes: a caller's own
// key of 128, and which request it is for.
const MaxFleetKeySignsOutBytes = 192

var fleetKeyFields = jsoncarry.Names(FleetKey{})

// MarshalJSON writes the record with what a later build keeps on it.
func (k FleetKey) MarshalJSON() ([]byte, error) {
	type plain FleetKey
	return jsoncarry.Encode(plain(k), k.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (k *FleetKey) UnmarshalJSON(data []byte) error {
	type plain FleetKey
	var p plain
	extra, err := jsoncarry.Decode(data, &p, fleetKeyFields)
	if err != nil {
		return err
	}
	*k = FleetKey(p)
	k.Extra = extra
	return nil
}

// ErrInvalidFleetKey refuses an entry that [FleetKey.Validate] refuses, and a write over one that says that a key came into use.
var ErrInvalidFleetKey = errors.New("coord: the record of a fleet's key was refused")

// Validate refuses an entry that names no key, or that nobody could open or place among the others.
func (k FleetKey) Validate() error {
	switch {
	case !ValidFleetKeyID(k.ID):
		return fmt.Errorf("%w: %q is no name of one, which is 12 hexadecimal digits", ErrInvalidFleetKey, k.ID)
	case k.Rank < 1:
		return fmt.Errorf("%w: %s has rank %d, and the first is 1", ErrInvalidFleetKey, k.ID, k.Rank)
	case k.By == "" || !plainWithin(k.By, MaxNodeIDBytes) || k.MadeAt.IsZero():
		return fmt.Errorf("%w: %s needs which node made it, and when", ErrInvalidFleetKey, k.ID)
	case !plainWithin(k.SignsOut, MaxFleetKeySignsOutBytes):
		return fmt.Errorf("%w: %s signs everybody out for an operation of %d bytes, which have to be plain, and at most %d",
			ErrInvalidFleetKey, k.ID, len(k.SignsOut), MaxFleetKeySignsOutBytes)
	case k.After != "" && (!ValidFleetKeyID(k.After) || k.After == k.ID):
		return fmt.Errorf("%w: %s says that it came after %q, which names no other key", ErrInvalidFleetKey, k.ID, k.After)
	case k.Use < 0 || (k.Use == 0) != k.UsedSince.IsZero():
		return fmt.Errorf("%w: %s says use %d of it, and since %s: it needs a number from 1 and when that was, or neither",
			ErrInvalidFleetKey, k.ID, k.Use, k.UsedSince.Shown())
	case (k.Use > 0) != ValidFleetKeyID(k.Store) || k.Use == 0 && k.Store != "":
		return fmt.Errorf("%w: %s says use %d of it, for the store %q: a use names the store that it is for, by 12 hexadecimal digits, "+
			"and nothing else does", ErrInvalidFleetKey, k.ID, k.Use, k.Store)
	case len(k.Sealed) == 0 || len(k.Sealed) > MaxFleetKeySeals:
		return fmt.Errorf("%w: %s is sealed %d times, which has to be once, and at most %d times", ErrInvalidFleetKey, k.ID,
			len(k.Sealed), MaxFleetKeySeals)
	}
	for _, sealed := range k.Sealed {
		if sealed == "" || !plainWithin(sealed, MaxFleetKeySealBytes) {
			return fmt.Errorf("%w: %s has a seal of %d bytes, which has to be some, and at most %d", ErrInvalidFleetKey, k.ID,
				len(sealed), MaxFleetKeySealBytes)
		}
	}
	return nil
}

// ValidateChange is [FleetKey.Validate] of an entry that is written over. ONE THAT SAYS THAT A KEY CAME INTO USE NEVER IS: whoever
// read it may have sealed under that key since.
func (k FleetKey) ValidateChange() error {
	if k.Use != 0 {
		return fmt.Errorf("%w: use %d of the fleet's keys stays as it was written", ErrInvalidFleetKey, k.Use)
	}
	return k.Validate()
}

// Clone is k with nothing of what it holds shared.
func (k FleetKey) Clone() FleetKey {
	k.Sealed, k.Extra = slices.Clone(k.Sealed), maps.Clone(k.Extra)
	return k
}

// ValidFleetKeyID reports whether id could name one, or the store that they are in: 12 hexadecimal digits, all of one length, since
// what is sealed under a key holds its name.
func ValidFleetKeyID(id string) bool {
	return len(id) == 12 && strings.Trim(id, "0123456789abcdef") == ""
}

// useName comes before the number of a use in the name of its entry, which no key's own name has.
const useName = "use-"

// Name is what k is kept under: the number of a use, or the key's own name.
func (k FleetKey) Name() string {
	if k.Use > 0 {
		return useName + strconv.Itoa(k.Use)
	}
	return k.ID
}

// namesAUse reports whether name is what a use is kept under.
func namesAUse(name string) bool {
	use, _ := strconv.Atoi(strings.TrimPrefix(name, useName))
	return use > 0 && name == useName+strconv.Itoa(use)
}

// FleetKeyRecords is the set of them. IT ONLY GROWS: nothing takes one out, since whatever is sealed under it could never be
// opened again.
type FleetKeyRecords interface {
	// FleetKeys reads every entry, by its name. Each that was there as the read began is in the answer, as it was then or as it
	// was written since. One written since may be in it, or not, whichever of the others are.
	FleetKeys(ctx context.Context) ([]FleetKey, error)

	// CreateFleetKey writes k, and reports false, writing nothing, where there is an entry of its name ([FleetKey.Name]).
	CreateFleetKey(ctx context.Context, k FleetKey) (FleetKey, bool, error)

	// UpdateFleetKey writes k, a key's own entry, at the version it was read at, and reports false, writing nothing, where
	// another write moved it first.
	UpdateFleetKey(ctx context.Context, k FleetKey) (FleetKey, bool, error)

	// WatchFleetKeys streams every entry, the marker, then the writes, of which a reader that is behind may be handed the last to
	// each alone. The channel closes when ctx ends or the watch stops hearing the store.
	WatchFleetKeys(ctx context.Context) (<-chan FleetKeyUpdate, error)
}

// FleetKeyUpdate is one answer of [FleetKeyRecords.WatchFleetKeys].
type FleetKeyUpdate struct {
	// Key is the entry, nil where somebody took it out (or on the marker), and Name what it is kept under.
	Key  *FleetKey
	Name string

	// Current marks the end of what existed when the watch started; every update after it is a change.
	Current bool
}

// FleetKeyClass is the records' class in the positions register.
const FleetKeyClass = "fleet_keys"

// FleetKeyKey spells the store's key of the entry of that name ([FleetKey.Name]).
func FleetKeyKey(name string) string { return DocumentKey(FleetKeyClass, name) }

// FleetKeyNameOf is the name of the entry that a key of the class is, false for any other key.
func FleetKeyNameOf(key string) (string, bool) {
	name, ok := serverOf(FleetKeyClass, key)
	return name, ok && (ValidFleetKeyID(name) || namesAUse(name))
}
