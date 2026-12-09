package coord

import (
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// StoredClockAllowance is what a reader adds to a window it judges a record's
// stored instant against on its own clock ([StoodFor]): twice
// [objstore.AssumedClockSkew], since the reader and the store member that took
// the write may each stand that far from the fleet's clock, the opposite ways.
const StoredClockAllowance = 2 * objstore.AssumedClockSkew

// StoodFor reports whether a record the store took at stored has stood at least
// d by a reader whose clock reads now, never early on any clock the engine
// allows: d and [StoredClockAllowance] must have passed by the reader's clock,
// so a reader up to the allowance behind the store waits up to twice it more.
//
// A STORED INSTANT IS THE STORE'S CLOCK, never the writer's: coord/kv reads it
// off the stream message, which the stream's leader stamps as it proposes the
// write (nats-server's commitSingleMsg; an unreplicated stream's
// processJetStreamMsg), and every replica keeps. A zero instant, a record a
// write answered rather than a read, has stood for nothing.
func StoodFor(stored, now time.Time, d time.Duration) bool {
	return !stored.IsZero() && now.Sub(stored) >= d+StoredClockAllowance
}
