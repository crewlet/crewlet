package queries

import (
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
)

// StillLeases is a lease store whose clock stands at the moment it was made: a
// node a case claims stays live however long the case takes, since a page
// answers for live nodes alone and a case is not about a slow machine. One that
// is about a lapse moves the clock itself ([coordmemory.Backend.Advance]).
func StillLeases() *coordmemory.Backend {
	made := time.Now()
	leases := coordmemory.New()
	leases.Clock = func() time.Time { return made }
	return leases
}
