package executorkeep

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// A CONVERSATION'S BOX, SEALED TO MOVE (ADR-0204): where a kept box has to
// leave its node, its home is sealed into one object for the conversation's
// next turn, which restores it into a new box on whichever node it runs. The
// executor log names it ([BoxArchiveRow]); these are the words both the
// sandbox and the log use for it.

// BoxBase is what an archived box's home is held against.
type BoxBase string

const (
	// BoxBaseDelta is a container box's home less the cached home its setup
	// started from: what differs from it, and the paths the turn deleted from
	// it. A restore makes a box of the same setup, then applies both.
	BoxBaseDelta BoxBase = "delta"
	// BoxBaseWhole is the whole home: a direct box's, or a container box's
	// with no cached home to hold it against.
	BoxBaseWhole BoxBase = "whole"
)

// BoxBases are every base this build names.
var BoxBases = []BoxBase{BoxBaseDelta, BoxBaseWhole}

// Valid reports whether b is one this build names.
func (b BoxBase) Valid() bool { return slices.Contains(BoxBases, b) }

// BoxRelease is why a sealed box's row is taken off the executor log. Every
// removal names one.
type BoxRelease string

const (
	// BoxReleaseRestored is the next turn's box restored from it and live.
	BoxReleaseRestored BoxRelease = "restored"
	// BoxReleaseAged is its box past the age a box is continued in, from the
	// launch that dated it (internal/sandbox's KeptBoxMaxAge).
	BoxReleaseAged BoxRelease = "aged"
	// BoxReleaseSetupChanged is a next turn's setup differing from it, its
	// harness and cell alike: a revision changed its seat's image or setup
	// steps since.
	BoxReleaseSetupChanged BoxRelease = "setup_changed"
	// BoxReleaseMismatch is a next turn's launch whose harness or cell no
	// longer match it, or whose node's cached home is not the one its delta is
	// held against.
	BoxReleaseMismatch BoxRelease = "mismatch"
	// BoxReleaseMissing is its object gone from the store.
	BoxReleaseMissing BoxRelease = "missing"
	// BoxReleaseCorrupt is its object failing to open, to authenticate or to
	// match its digest, or holding what no archive the engine makes holds.
	BoxReleaseCorrupt BoxRelease = "corrupt"
	// BoxReleaseOverBudget is a newer archive of its seat past the seat's
	// box archive budget, which releases the oldest first.
	BoxReleaseOverBudget BoxRelease = "over_budget"
	// BoxReleaseSession is its turn's session released (the seat's session
	// budget, the retention, an absorption, a retirement, the seat's
	// removal): a box nobody continues.
	BoxReleaseSession BoxRelease = "session"
	// BoxReleaseUnstartable is a job started in a new box beside it, as many
	// launches in a row having failed with it as a box is tried ([BoxUnstartable]).
	BoxReleaseUnstartable BoxRelease = "unstartable"
)

// BoxReleases are every reason this build names.
var BoxReleases = []BoxRelease{BoxReleaseRestored, BoxReleaseAged, BoxReleaseSetupChanged,
	BoxReleaseMismatch, BoxReleaseMissing, BoxReleaseCorrupt, BoxReleaseOverBudget, BoxReleaseSession,
	BoxReleaseUnstartable}

// Valid reports whether r is one this build names.
func (r BoxRelease) Valid() bool { return slices.Contains(BoxReleases, r) }

// BoxArchiveRow is one sealed box as the executor log names it: the turn
// whose box it is, its object, what it is held against and what a restore
// must match.
type BoxArchiveRow struct {
	Handle          string
	Turn            string
	ConversationKey string

	Object objstore.Object

	// Base is what its home is held against, and BaseKey the cached home's
	// key where that is [BoxBaseDelta].
	Base    BoxBase
	BaseKey string

	// ImageID, Harness, Cell and Setup are what a restore's new box must
	// match: its container's image ("" in the direct cell), the harness and
	// cell its launch runs in, and the setup key its seat's steps make.
	ImageID string
	Harness string
	Cell    string
	Setup   string

	// BoxSince is its box's date, the runs bucket's stamp on the launch that
	// first made it, which the age a box is continued in is counted from;
	// MadeAt the broker's instant its row was named at.
	BoxSince time.Time
	MadeAt   time.Time

	// LeftOut are the paths its box's credential scan removed before it was
	// kept (at most [BoxLeftOutMax]), which the restoring turn's lead tells,
	// and LeftOutMore how many more. Paths the box's own code named.
	LeftOut     []string `untrusted:"name"`
	LeftOutMore int

	// MemoryLaunch is the digest of the record of what its box's last launch
	// restored of its harness's memory, "" for none: what a restore brings the
	// box's shared memory back to that launch's setup by (internal/sandbox's
	// SetupReverter).
	MemoryLaunch string

	// TakenBy is the next turn that took it for its restore, "" while none
	// has.
	TakenBy string

	// Tries is how many restores in a row were begun and came to no job, the one
	// under way counted, less those that failed for nothing the box is at fault for.
	Tries int

	// Version is where on its log the last act on the row stands, which tells one
	// take of a turn from its next.
	Version int64
}

// BoxLeftOutMax is how many paths a sealed box's row names of what its scan
// left out, as many as a kept box's record names (internal/sandbox's
// MaxKeptRemoved): the lead tells the same list either way.
const BoxLeftOutMax = 32
