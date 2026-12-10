package gather_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// bounded is every source of base, noting the context each read was asked
// under, the deadline it gave the read and the kind of read it is.
type bounded struct {
	base gather.Sources

	mu    sync.Mutex
	reads []askedUnder
}

// askedUnder is one read's kind and the deadline its context carried.
type askedUnder struct {
	kind     string
	deadline time.Time
	bounded  bool
}

func (b *bounded) note(ctx context.Context, kind string) {
	deadline, ok := ctx.Deadline()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads = append(b.reads, askedUnder{kind: kind, deadline: deadline, bounded: ok})
}

func (b *bounded) Live(ctx context.Context, fresh statelog.Freshness) (atlasdomain.Live, error) {
	b.note(ctx, "estate")
	return b.base.Log.Live(ctx, fresh)
}

func (b *bounded) LoadIntegrations(ctx context.Context) ([]integration.State, error) {
	b.note(ctx, "listing")
	return b.base.Integrations.LoadIntegrations(ctx)
}

func (b *bounded) AllRecords(ctx context.Context) (map[integration.Kind]map[string]seataccess.Record, error) {
	b.note(ctx, "listing")
	return b.base.SeatAccess.AllRecords(ctx)
}

func (b *bounded) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	b.note(ctx, "listing")
	return b.base.Nodes.ListLive(ctx, class)
}

func (b *bounded) MCPListings(ctx context.Context) ([]coord.MCPListing, error) {
	b.note(ctx, "memory")
	return b.base.Listings.MCPListings(ctx)
}

func (b *bounded) ListOAuthGrants(ctx context.Context, f coord.GrantFamily) ([]coord.OAuthGrant, error) {
	b.note(ctx, "listing")
	return b.base.SignIns.ListOAuthGrants(ctx, f)
}

func (b *bounded) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	b.note(ctx, "listing")
	return b.base.NodeStatuses.NodeStatusRecords(ctx, read)
}

func (b *bounded) ListSSHTests(ctx context.Context) ([]coord.SSHTest, error) {
	b.note(ctx, "listing")
	return b.base.ServerTests.ListSSHTests(ctx)
}

func (b *bounded) HostUse(ctx context.Context, week, month time.Time, fresh statelog.Freshness) ([]accessdomain.HostUse, error) {
	b.note(ctx, "estate")
	return b.base.AccessLog.HostUse(ctx, week, month, fresh)
}

func (b *bounded) Spend(ctx context.Context, q usage.SpendQuery) ([]usage.SpendRow, error) {
	b.note(ctx, "estate")
	return b.base.Usage.Spend(ctx, q)
}

func (b *bounded) ServerToolCalls(ctx context.Context, q usage.ServerToolCallsQuery) ([]usage.ServerToolCallsRow, error) {
	b.note(ctx, "estate")
	return b.base.Usage.ServerToolCalls(ctx, q)
}

// EVERY STORE READ OF AN ATLAS READ IS ASKED UNDER THE BOUND OF ITS KIND ON
// ITS BROKER, AND THERE ARE AS MANY AS A CALLER IS SIZED FOR: a caller waiting
// on a read waits [gather.ReadDeadline], [gather.ReadWaves] of the longest
// bound, so a read asked under no bound or another kind's, a listing under
// another topology's ask term, or one more store read than
// [gather.StoreReads], waits longer than it was sized for. The MCP listings
// are this node's memory, no store read, and take no bound or slot.
//
// Mutation: ask a read under the read's own context, under the estate bound
// where it lists, or under a cluster's term on a solo broker, or add a store
// read without counting it: red.
func TestEveryStoreReadOfAnAtlasReadHasTheBoundOfItsKind(t *testing.T) {
	t.Parallel()
	if want := (gather.StoreReads + gather.ReadsInFlight - 1) / gather.ReadsInFlight; gather.ReadWaves != want {
		t.Errorf("ReadWaves is %d, want %d store reads in waves of %d: %d", gather.ReadWaves,
			gather.StoreReads, gather.ReadsInFlight, want)
	}
	for _, topology := range []jsprovision.Clustered{false, true} {
		t.Run(topologyName(topology), func(t *testing.T) {
			t.Parallel()
			storeReadsBoundedOn(t, topology)
		})
	}
}

func topologyName(c jsprovision.Clustered) string {
	if c {
		return "clustered"
	}
	return "solo"
}

func storeReadsBoundedOn(t *testing.T, topology jsprovision.Clustered) {
	c := company()
	base := records(t, c)
	base.Coordination = topology
	synctest.Test(t, func(t *testing.T) {
		b := &bounded{base: base}
		src := base
		src.Log, src.Integrations, src.SeatAccess, src.Nodes, src.Listings, src.SignIns = b, b, b, b, b, b
		src.NodeStatuses, src.ServerTests, src.AccessLog, src.Usage = b, b, b, b
		// No time passes in the bubble while every fake answers at once, so
		// each read's own bound ends its bound from here.
		began := time.Now()
		gather.Read(t.Context(), src, gather.Request{Company: c, Revision: "r1", Now: now})
		bounds := map[string]time.Duration{"listing": jsprovision.LookupBudget + topology.AskTerm(),
			"estate": gather.EstateBound}
		stores := 0
		for _, r := range b.reads {
			bound, store := bounds[r.kind]
			switch {
			case !store && r.bounded:
				t.Errorf("a %s read was given until %s, want no bound of its own", r.kind, r.deadline)
			case store && (!r.bounded || !r.deadline.Equal(began.Add(bound))):
				t.Errorf("a %s read was given until %s (%t), want its kind's bound, %s from its start (%s)",
					r.kind, r.deadline, r.bounded, bound, began)
			}
			if store {
				stores++
			}
		}
		if stores != gather.StoreReads {
			t.Errorf("the read made %d store reads, want the %d it is sized for", stores, gather.StoreReads)
		}
	})
}

// stalledStatuses never answers the nodes' status records until its read is
// called off, as a loaded store's slowest listing did.
type stalledStatuses struct{}

func (stalledStatuses) NodeStatusRecords(ctx context.Context, _ coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A SOURCE PAST ITS BOUND COSTS THE READ THAT SOURCE ALONE: the read answers
// once the bound has passed, every other source as it answered, and the
// coverage names the late source and its bound. One slow listing used to hold
// every turn's whole atlas read (crewlet/crewlet#2037).
//
// Mutation: drop the per-read bound, or answer a late read as complete, and
// this goes red.
func TestASourcePastItsBoundIsLeftOutAloneAndNamed(t *testing.T) {
	t.Parallel()
	c := company()
	base := records(t, c)
	want := gather.Read(context.Background(), base, gather.Request{Company: c, Revision: "r1", Now: now})
	synctest.Test(t, func(t *testing.T) {
		src := base
		src.NodeStatuses, src.Coordination = stalledStatuses{}, true
		listing := gather.ListingBound(src.Coordination)
		began := time.Now()
		got := gather.Read(t.Context(), src, gather.Request{Company: c, Revision: "r1", Now: now})
		if took := time.Since(began); took != listing {
			t.Errorf("the read answered %s in, want at the stalled listing's bound, %s", took, listing)
		}
		for i, cov := range got.Coverage {
			switch {
			case cov.Source == gather.SourceNodes:
				if cov.Complete || !strings.Contains(cov.Reason, "within its bound of "+listing.String()) {
					t.Errorf("the late source reads %+v, want incomplete and naming its bound", cov)
				}
			case cov != want.Coverage[i]:
				t.Errorf("source %s read %+v beside a late one, want %+v", cov.Source, cov, want.Coverage[i])
			}
		}
		if len(got.View.Entries) != len(want.View.Entries) {
			t.Errorf("beside a late source the atlas holds %d entries, want every node still drawn: %d",
				len(got.View.Entries), len(want.View.Entries))
		}
	})
}

// AN ATLAS READ'S DEADLINE IS EVERY WAIT IT IS MADE OF, ON ITS BROKER: the
// settings' read, then its store reads in waves of [gather.ReadsInFlight],
// each wave up to the longest of their bounds, the listing's at the broker's
// own ask term. Shorter, a store answering every read inside its bound would
// still cost a caller the read; longer, a wedged store holds the caller past
// any read's bound. 165 s on a cluster, 210 s solo, from the constants.
//
// Mutation: move StoreReads past a wave, ReadsInFlight, a bound or a
// topology's term without moving the deadline, and this goes red.
func TestAnAtlasReadsDeadlineIsEveryWaitOfItOnItsBroker(t *testing.T) {
	t.Parallel()
	for _, topology := range []jsprovision.Clustered{false, true} {
		listing := jsprovision.LookupBudget + jsprovision.AskTerm(bool(topology))
		longest := max(listing, 2*statelog.ReadBudget+time.Second)
		waves := (gather.StoreReads + gather.ReadsInFlight - 1) / gather.ReadsInFlight
		want := jsprovision.LookupBudget + time.Duration(waves)*longest
		if got := gather.ReadDeadline(topology); got != want {
			t.Errorf("%s: the read's deadline is %s, want the settings' read (%s) and %d waves of %d "+
				"store reads, each up to %s: %s", topologyName(topology), got, jsprovision.LookupBudget,
				waves, gather.ReadsInFlight, longest, want)
		}
	}
}
