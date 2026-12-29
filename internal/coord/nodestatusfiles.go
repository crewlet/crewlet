package coord

import "github.com/crewlet/crewlet/internal/fleettime"

// FilesStatus is what a node says of the object stores that the company's files are in
// ([NodeStatusFiles]), which whoever moves the files goes by: how far it has come with the
// record of them, what it can't reach, and what may still put a file where new ones don't go.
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
}

// UnopenedStore is a store that a node can't use.
type UnopenedStore struct {
	// At is its place among those that the record names ([ObjectBackends.Named]), at the version
	// that the node goes by. NOT ITS NAME, which an address may make as long as a row is.
	At int `json:"at"`

	// Why is what keeps the node from it, in words for a person.
	Why string `json:"why"`
}

// MaxUnopenedWhyBytes bounds [UnopenedStore.Why] as [MaxMCPErrorBytes] does a server's failure:
// at most [MaxObjectBackends] of them, a row stores 1,800 bytes.
const MaxUnopenedWhyBytes = 512

// fitFiles is f within its row's bounds.
func fitFiles(f FilesStatus) FilesStatus {
	unopened := f.Unopened[:min(len(f.Unopened), MaxObjectBackends)]
	f.Unopened = make([]UnopenedStore, 0, len(unopened))
	for _, u := range unopened {
		f.Unopened = append(f.Unopened, UnopenedStore{At: u.At, Why: fitWithin(u.Why, MaxUnopenedWhyBytes)})
	}
	return f
}
