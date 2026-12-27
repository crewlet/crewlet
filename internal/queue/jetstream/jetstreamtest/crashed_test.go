package jetstreamtest

import (
	"slices"
	"testing"
	"time"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A MEMBER THAT CRASHED IS WAITED FOR UNTIL ITS COPY HAS STAYED WHOLE, half a minute after it was first
// seen so, and says of itself how long it has been up. One that stopped cleanly is taken for whole at
// once. And one that crashed and lost a block is never taken for whole, asked from its first answer on, also
// after a clean stop right after it came back.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: have the server not say how the run before ended, or always say that it ended cleanly; believe the
// first look; or have any clean stop end a crash.
func TestAMemberThatCrashedIsWaitedForUntilItsCopyStaysWhole(t *testing.T) {
	const bucket, stream, back = "crashed_claims", "KV_crashed_claims", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	bucketOfClaims(t, api, bucket, 50)
	asks, name, dir := c.Client(t, 0), c.Configs[back].ServerName, c.Configs[back].StoreDir
	// asked asks until done, of each answer in which the member had a part.
	asked := func(what string, done func(shortcopy.Others) bool) {
		t.Helper()
		eventually(t, 2*time.Minute, what, func() bool {
			got, err := asks.OthersLack(t.Context())
			_, heard := got.Heard[raftpeer.IDOf(name)]
			return err == nil && heard && done(got)
		})
	}
	crashes := func() { // A crash leaves no list of what the member held.
		t.Helper()
		if err := shortcopy.Forget(dir); err != nil {
			t.Fatal(err)
		}
		c.restartServer(t, back)
	}

	c.StopMember(back)
	c.restartServer(t, back)
	asked("a member that stopped cleanly to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			t.Fatalf("%+v is waited for after a clean stop", got.Settling)
		}
		return len(got.Uncompared) == 0
	})

	c.StopMember(back)
	crashes()
	up := time.Duration(0)
	asked("a member that crashed to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			up = got.Settling[0].Up
		}
		return len(got.Settling)+len(got.Uncompared)+len(got.Lacking) == 0
	})
	if up < 25*time.Second { // An asking may take three.
		t.Errorf("a member that crashed is whole after it was up for %v", up)
	}

	stopEmptied(t, c, api, back, stream)
	brokertest.LoseBlock(t, dir, stream, 1)
	crashes()
	c.StopMember(back)
	c.restartServer(t, back)
	asked("the copy that lost a block to be found short", func(got shortcopy.Others) bool {
		lacks := slices.Contains(got.Lacking[stream], name)
		if !lacks && !slices.ContainsFunc(got.Settling, func(s shortcopy.Settling) bool { return s.Member == name }) {
			t.Fatalf("a copy that lost a block is taken for whole: %+v", got)
		}
		return lacks
	})
}
