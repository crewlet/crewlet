package gather_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// storeTrip is one store read's round trip on a bubble's clock.
const storeTrip = time.Second

// paced is every record source of base, each read taking [storeTrip] and
// counted while it is in flight.
type paced struct {
	base gather.Sources

	mu                    sync.Mutex
	inFlight, most, reads int
}

func (p *paced) trip() {
	p.mu.Lock()
	p.inFlight++
	p.reads++
	p.most = max(p.most, p.inFlight)
	p.mu.Unlock()
	time.Sleep(storeTrip) //fixedwait:simulated a store read's round trip
	p.mu.Lock()
	p.inFlight--
	p.mu.Unlock()
}

func (p *paced) LoadIntegrations(ctx context.Context) ([]integration.State, error) {
	p.trip()
	return p.base.Integrations.LoadIntegrations(ctx)
}

func (p *paced) AllRecords(ctx context.Context) (map[integration.Kind]map[string]seataccess.Record, error) {
	p.trip()
	return p.base.SeatAccess.AllRecords(ctx)
}

func (p *paced) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	p.trip()
	return p.base.Nodes.ListLive(ctx, class)
}

func (p *paced) MCPListings(ctx context.Context) ([]coord.MCPListing, error) {
	p.trip()
	return p.base.Listings.MCPListings(ctx)
}

func (p *paced) ListOAuthGrants(ctx context.Context, f coord.GrantFamily) ([]coord.OAuthGrant, error) {
	p.trip()
	return p.base.SignIns.ListOAuthGrants(ctx, f)
}

func (p *paced) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	p.trip()
	return p.base.NodeStatuses.NodeStatusRecords(ctx, read)
}

func (p *paced) ListSSHTests(ctx context.Context) ([]coord.SSHTest, error) {
	p.trip()
	return p.base.ServerTests.ListSSHTests(ctx)
}

func (p *paced) HostUse(ctx context.Context, week, month time.Time, fresh statelog.Freshness) ([]accessdomain.HostUse, error) {
	p.trip()
	return p.base.AccessLog.HostUse(ctx, week, month, fresh)
}

func (p *paced) Spend(ctx context.Context, q usage.SpendQuery) ([]usage.SpendRow, error) {
	p.trip()
	return p.base.Usage.Spend(ctx, q)
}

func (p *paced) ServerToolCalls(ctx context.Context, q usage.ServerToolCallsQuery) ([]usage.ServerToolCallsRow, error) {
	p.trip()
	return p.base.Usage.ServerToolCalls(ctx, q)
}

// AN ATLAS READ'S STORE READS RUN SIDE BY SIDE, NEVER MORE THAN ITS CEILING AT
// ONCE, AND IT ANSWERS WHAT IN SEQUENCE IT DID.
//
// Every turn's prompt reads the atlas, and its dozen store round trips in
// sequence held a loaded fleet's turns 12 to 44 s (crewlet/crewlet#2037). The
// ceiling keeps one read from taking the store's reader pool or the metadata
// group whole.
//
// Mutation: read the sources one after another, or lift the ceiling, and
// this goes red.
func TestAnAtlasReadsStoreReadsRunSideBySideUnderItsCeiling(t *testing.T) {
	t.Parallel()
	c := company()
	base := records(t, c)
	want := gather.Read(context.Background(), base, gather.Request{Company: c, Revision: "r1", Now: now})
	synctest.Test(t, func(t *testing.T) {
		p := &paced{base: base}
		src := base
		src.Integrations, src.SeatAccess, src.Nodes, src.Listings, src.SignIns = p, p, p, p, p
		src.NodeStatuses, src.ServerTests, src.AccessLog, src.Usage = p, p, p, p
		got := gather.Read(t.Context(), src, gather.Request{Company: c, Revision: "r1", Now: now})
		if p.most != gather.ReadsInFlight {
			t.Errorf("at most %d of the read's %d store reads were in flight at once, want %d: side by "+
				"side, and never past the ceiling", p.most, p.reads, gather.ReadsInFlight)
		}
		if len(got.View.Entries) != len(want.View.Entries) || len(got.Coverage) != len(want.Coverage) {
			t.Errorf("read side by side, the atlas answered %d entries over %d sources, want %d over %d",
				len(got.View.Entries), len(got.Coverage), len(want.View.Entries), len(want.Coverage))
		}
		for i := range want.Coverage {
			if got.Coverage[i] != want.Coverage[i] {
				t.Errorf("source %s read %+v, want %+v", want.Coverage[i].Source, got.Coverage[i], want.Coverage[i])
			}
		}
	})
}
