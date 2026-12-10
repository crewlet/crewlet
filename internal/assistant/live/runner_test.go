package live

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
)

// flakyLeases is a coordination store whose renewals go unanswered while down.
type flakyLeases struct {
	*coordmem.Backend
	down bool
}

func (l *flakyLeases) Renew(ctx context.Context, resource, owner string, epoch int64,
	ttl time.Duration) (bool, error) {
	if l.down {
		return false, errors.New("the coordination store is unreachable")
	}
	return l.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

// A STORE OUTAGE IS WARNED OF ONCE, AS IT STARTS, AND TOLD ONCE AS IT ENDS:
// a renewal goes unanswered every TTL / 4 for as long as the store is down,
// and a warning each time would bury the one that says when it began.
//
// Mutations, each red: warn at every failed beat; never tell the recovery.
func TestARunnerLeaseOutageIsLoggedOnceEachWay(t *testing.T) {
	t.Parallel()
	leases := &flakyLeases{Backend: coordmem.New()}
	logged := &aboveDebug{}
	r := &runnerLease{leases: leases, holder: bootOf("node-a"),
		resource: coord.AssistantRunnerResource(bootOf("node-a")), ttl: testLeaseTTL,
		every: testLeaseTTL / coord.KeptRenewals, log: slog.New(logged)}
	if err := r.claim(t.Context()); err != nil {
		t.Fatal(err)
	}
	count := func(msg string) int {
		return len(slices.DeleteFunc(logged.messages(), func(m string) bool { return m != msg }))
	}
	leases.down = true
	for range 3 {
		r.beat(t.Context())
	}
	if got := count("assistant_runner_lease_unanswered"); got != 1 {
		t.Fatalf("three unanswered renewals warned %d times, want once", got)
	}
	leases.down = false
	r.beat(t.Context())
	r.beat(t.Context())
	if got := count("assistant_runner_lease_recovered"); got != 1 {
		t.Fatalf("the store's return was told %d times, want once", got)
	}
	leases.down = true
	r.beat(t.Context())
	if got := count("assistant_runner_lease_unanswered"); got != 2 {
		t.Fatalf("a second outage warned %d times in all, want twice", got)
	}
}
