package coord

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// FilesStatus is what a node says of the object stores that the company's files are in, which
// whoever moves the files goes by: how far it has come with the record of them, what it can't
// reach, and what may still put a file where new ones don't go. Its status says so
// ([NodeStatusFiles]), and while it takes no work its entry among the nodes away
// ([NodeAway.Files]).
//
// EVERY NODE WRITES ONE, while no files move too, so that one whose record has none is known
// for a node that says nothing of it, and is waited for.
type FilesStatus struct {
	// Version is that of the record ([ObjectBackends]) that the node goes by.
	Version uint64 `json:"version"`

	// Unopened is each store that this names and that the node can't use, none where it can use
	// them all.
	Unopened []UnopenedStore `json:"unopened,omitempty"`

	// Puts is how many files are on their way from the node into a store that new ones don't go
	// into any more.
	Puts int `json:"puts"`

	// Signed is until when a client may put one into such a store by itself, at an address that
	// this node gave it, zero where it gave none.
	Signed fleettime.Deadline `json:"signed,omitzero"`

	// Extra is what a later build says that this one can't read, which stays where this one
	// writes another node's entry again ([NodesAway]).
	Extra map[string]json.RawMessage `json:"-"`
}

// UnopenedStore is a store that a node can't use.
type UnopenedStore struct {
	// At is its place among those that the record names ([ObjectBackends.Named]), at the version
	// that the node goes by. NOT ITS NAME, which an address may make as long as a row is.
	At int `json:"at"`

	// Why is what keeps the node from it, in words for a person.
	Why string `json:"why"`

	// Extra is as [FilesStatus.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// MaxUnopenedWhyBytes bounds [UnopenedStore.Why] as [MaxMCPErrorBytes] does a server's failure:
// at most [MaxObjectBackends] of them, a row stores 1,800 bytes.
const MaxUnopenedWhyBytes = 512

// MaxAwayUnopenedWhyBytes bounds it in an entry among the nodes away, all of which are one record: so
// an entry of a node that runs is no wider than one of a node whose engine failed.
const MaxAwayUnopenedWhyBytes = 192

// fitFiles is f with room for as many stores as a record names, and for that much of each reason.
func fitFiles(f FilesStatus, why int) FilesStatus {
	unopened := f.Unopened[:min(len(f.Unopened), MaxObjectBackends)]
	f.Unopened = make([]UnopenedStore, 0, len(unopened))
	for _, u := range unopened {
		u.Why = fitWithin(u.Why, why)
		f.Unopened = append(f.Unopened, u)
	}
	return f
}

var (
	filesStatusFields   = jsoncarry.Names(FilesStatus{})
	unopenedStoreFields = jsoncarry.Names(UnopenedStore{})
)

// MarshalJSON writes it with what a later build says in it.
func (f FilesStatus) MarshalJSON() ([]byte, error) {
	type plain FilesStatus
	return jsoncarry.Encode(plain(f), f.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (f *FilesStatus) UnmarshalJSON(data []byte) error {
	type plain FilesStatus
	var p plain
	extra, err := jsoncarry.Decode(data, &p, filesStatusFields)
	if err != nil {
		return err
	}
	*f = FilesStatus(p)
	f.Extra = extra
	return nil
}

// MarshalJSON writes the store with what a later build says of it.
func (u UnopenedStore) MarshalJSON() ([]byte, error) {
	type plain UnopenedStore
	return jsoncarry.Encode(plain(u), u.Extra)
}

// UnmarshalJSON reads the store, and keeps what this build can't read.
func (u *UnopenedStore) UnmarshalJSON(data []byte) error {
	type plain UnopenedStore
	var p plain
	extra, err := jsoncarry.Decode(data, &p, unopenedStoreFields)
	if err != nil {
		return err
	}
	*u = UnopenedStore(p)
	u.Extra = extra
	return nil
}
