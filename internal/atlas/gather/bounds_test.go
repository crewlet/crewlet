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
	"github.com/crewlet/crewlet/internal/store"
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

// EVERY STORE READ OF AN ATLAS READ IS ASKED IN THE POOL AND UNDER THE BOUND
// OF ITS KIND ON ITS BROKER, AND EACH KIND MAKES AS MANY AS A CALLER IS SIZED
// FOR: [gather.ReadDeadline] counts each kind's reads in waves of its own
// ceiling and bound, so a read in neither pool (no bound), in the other
// kind's, a listing under another topology's ask term, or a read of either
// kind beyond its count, waits longer than it was sized for. The MCP listings
// are this node's memory, no store read, and take no bound or slot.
//
// Mutation: ask a read under the read's own context, in the estate pool
// where it lists, or under a cluster's term on a solo broker, move the
// estate bound, or add a read of either kind without counting it: red.
func TestEveryStoreReadOfAnAtlasReadHasTheBoundOfItsKind(t *testing.T) {
	t.Parallel()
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
			"estate": 2*statelog.ReadBudget + time.Second}
		made := map[string]int{}
		for _, r := range b.reads {
			bound, store := bounds[r.kind]
			switch {
			case !store && r.bounded:
				t.Errorf("a %s read was given until %s, want no bound of its own", r.kind, r.deadline)
			case store && (!r.bounded || !r.deadline.Equal(began.Add(bound))):
				t.Errorf("a %s read was given until %s (%t), want its kind's bound, %s from its start (%s)",
					r.kind, r.deadline, r.bounded, bound, began)
			}
			made[r.kind]++
		}
		if made["listing"] != gather.ListingReads || made["estate"] != gather.EstateReads {
			t.Errorf("the read made %d listings and %d estate reads, want the %d and %d it is sized for",
				made["listing"], made["estate"], gather.ListingReads, gather.EstateReads)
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
// settings' read, then the longer of its listings' and its estate reads'
// waits, each kind in waves of its own ceiling, each wave up to its kind's
// bound, the listing's at the broker's own ask term. Shorter, a store
// answering every read inside its bound would still cost a caller the read;
// longer, a wedged store holds the caller past any read's bound. 75 s on a
// cluster, 90 s solo, from the constants.
//
// Mutation: move a bound, a ceiling or a topology's term without moving the
// deadline, or count a kind's reads at the other's ceiling: red.
func TestAnAtlasReadsDeadlineIsEveryWaitOfItOnItsBroker(t *testing.T) {
	t.Parallel()
	waves := func(reads, inFlight int) time.Duration { return time.Duration((reads + inFlight - 1) / inFlight) }
	for _, topology := range []jsprovision.Clustered{false, true} {
		listing := jsprovision.LookupBudget + jsprovision.AskTerm(bool(topology))
		estate := 2*statelog.ReadBudget + time.Second
		want := jsprovision.LookupBudget + max(waves(gather.ListingReads, gather.ListingsInFlight)*listing,
			waves(gather.EstateReads, gather.EstateReadsInFlight)*estate)
		if got := gather.ReadDeadline(topology); got != want {
			t.Errorf("%s: the read's deadline is %s, want the settings' read (%s) and the longer of %d "+
				"listings %d at a time, each up to %s, and %d estate reads %d at a time, each up to %s: %s",
				topologyName(topology), got, jsprovision.LookupBudget, gather.ListingReads,
				gather.ListingsInFlight, listing, gather.EstateReads, gather.EstateReadsInFlight, estate, want)
		}
	}
}

// AN ATLAS READ TAKES NO MORE THAN ONE CLIENT'S SHARE OF THE STORE'S READER
// POOL: its floor (store.MinReaderConns) is sized at four queries a client,
// so two turn starts reading the atlas at once still leave it room.
//
// Mutation: raise the estate ceiling past half the floor, and this goes red.
func TestAnAtlasReadTakesOneClientsShareOfTheReaderPool(t *testing.T) {
	t.Parallel()
	if share := store.MinReaderConns / 2; gather.EstateReadsInFlight > share {
		t.Errorf("an atlas read holds up to %d estate reads at once, want at most %d, half the reader "+
			"pool's floor of %d", gather.EstateReadsInFlight, share, store.MinReaderConns)
	}
}
