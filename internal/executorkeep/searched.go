package executorkeep

import "slices"

// SearchedWhy is why one of the seat's other sessions a launch searched (the
// package doc's "A harness searches the seat's other sessions") is not in its
// run's store: the launch's reasons first, then the box's.
type SearchedWhy string

const (
	// SearchedPastBound is a head the log's read found past
	// [SearchedMaxSessions], the newest taken first.
	SearchedPastBound SearchedWhy = "past_bound"

	// SearchedPastBudget is a session past the plaintext
	// [SearchedPlainMaxBytes] leaves.
	SearchedPastBudget SearchedWhy = "past_budget"

	// SearchedPastWait is a session whose first read had not ended when the
	// launch's wait for them all did (internal/sandbox's searchedReadWait).
	SearchedPastWait SearchedWhy = "past_wait"

	// SearchedNotRestored is a session of a harness release or archive format
	// the launch's runner does not take in.
	SearchedNotRestored SearchedWhy = "not_restored"

	// SearchedUnreadable is a session the object store could not hand whole.
	SearchedUnreadable SearchedWhy = "unreadable"

	// SearchedNotWritten is a session whose archive could not be written into
	// the box.
	SearchedNotWritten SearchedWhy = "not_written"

	// SearchedBoxRelease is a session the box took none of in, its harness
	// being of a release other than the one whose schema it takes them in
	// under.
	SearchedBoxRelease SearchedWhy = "box_release"

	// SearchedInStore is a session the box's store holds already.
	SearchedInStore SearchedWhy = "in_store"

	// SearchedOtherSchema is a session whose archive carries a store schema
	// other than the one the box takes them in under.
	SearchedOtherSchema SearchedWhy = "other_schema"

	// SearchedNotTaken is a session the box could not read or its store
	// refused.
	SearchedNotTaken SearchedWhy = "not_taken"
)

// SearchedWhys is every [SearchedWhy] this build names.
var SearchedWhys = []SearchedWhy{SearchedPastBound, SearchedPastBudget, SearchedPastWait,
	SearchedNotRestored, SearchedUnreadable, SearchedNotWritten, SearchedBoxRelease, SearchedInStore,
	SearchedOtherSchema, SearchedNotTaken}

// Valid reports whether w is one this build names.
func (w SearchedWhy) Valid() bool { return slices.Contains(SearchedWhys, w) }

// SearchedLeftOut is one of the seat's other sessions a run's store does not
// hold, and why: named by the turn that kept it where the launch left it out,
// and by its harness's session id, which the box names it by, wherever that is
// known.
type SearchedLeftOut struct {
	Turn    string      `json:"turn,omitempty"`
	Session string      `json:"session,omitempty"`
	Why     SearchedWhy `json:"why"`
}

// SessionsSearched is what a launch of a harness that searches its own store
// handed its run of the seat's other sessions: how many, each it left out and
// why, and how many conversations past those the read's bound left unread.
// Unsearched is why it handed none at all, where nothing was searched: the
// company keeps no session, the harness searches none now (Qwen Code's dream
// not due, or none having followed the last ones handed), fewer can be handed
// than it searches, or the log could not be read.
type SessionsSearched struct {
	Handed  int               `json:"handed"`
	LeftOut []SearchedLeftOut `json:"left_out,omitempty"`
	// CutUnread counts the conversations past the heads the read named
	// ([SearchedMaxSessions] of them, then as many more named cut), whose
	// heads it did not read.
	//
	//wiregate:absent-is-zero no conversation past the named ones
	CutUnread  int    `json:"cut_unread,omitempty"`
	Unsearched string `json:"unsearched,omitempty"`
}
