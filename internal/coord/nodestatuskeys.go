package coord

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// KeysStatus is what a node says of the fleet's keys, which whoever renews them goes by: a key
// comes into use once every node that runs says that it has it, and everybody is signed out once
// each says that it goes by the use of the one that does so (internal/fleetkeys). Its own row says
// so ([NodeStatusOwn]), and while it takes no work its entry among the nodes away ([NodeAway.Keys]).
//
// EVERY NODE WRITES ONE, so that one whose record has none is known for a node that says nothing
// of them, and is waited for.
type KeysStatus struct {
	// Newest names the newest that the node has, on its own disk too, of those that are in use or
	// may still come to be. It is empty where the node has none of them.
	Newest string `json:"newest"`

	// Store and Use are the last use that it goes by, as [FleetKey.Store] and [FleetKey.Use] name
	// it. A NUMBER ALONE WOULD SAY NOTHING once another store took the place of a lost one.
	Store string `json:"store,omitempty"`
	Use   int    `json:"use,omitempty"`

	// Shut names those that nothing in its file opens, of the one in use and the next one.
	Shut []string `json:"shut,omitempty"`

	// Extra is as [FilesStatus.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// maxKeysShut is how many [KeysStatus.Shut] may name: the one in use and the next one.
const maxKeysShut = 2

// fitKeys is k with no more names than that, and none that no key has.
func fitKeys(k KeysStatus) KeysStatus {
	shut := k.Shut
	k.Shut = nil
	for _, id := range shut {
		if len(k.Shut) < maxKeysShut && ValidFleetKeyID(id) {
			k.Shut = append(k.Shut, id)
		}
	}
	if !ValidFleetKeyID(k.Newest) {
		k.Newest = ""
	}
	if !ValidFleetKeyID(k.Store) {
		k.Store = ""
	}
	return k
}

var keysStatusFields = jsoncarry.Names(KeysStatus{})

// MarshalJSON writes it with what a later build says in it.
func (k KeysStatus) MarshalJSON() ([]byte, error) {
	type plain KeysStatus
	return jsoncarry.Encode(plain(k), k.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (k *KeysStatus) UnmarshalJSON(data []byte) error {
	type plain KeysStatus
	var p plain
	extra, err := jsoncarry.Decode(data, &p, keysStatusFields)
	if err != nil {
		return err
	}
	*k = KeysStatus(p)
	k.Extra = extra
	return nil
}
