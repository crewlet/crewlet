package gather_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// storeTrip is one store read's round trip on a bubble's clock.
const storeTrip = time.Second

// paced is every store source of base, each read taking [storeTrip] and
// counted while it is in flight. The MCP listings are the node's memory, no
// store read, and are left as base answers them.
type paced struct {
	base gather.Sources

	mu             sync.Mutex
	inFlight, most map[string]int
	reads          int
}

func newPaced(base gather.Sources) *paced {
	return &paced{base: base, inFlight: map[string]int{}, most: map[string]int{}}
}

// trip is one read of kind, a listing or an estate read.
func (p *paced) trip(kind string) {
	p.mu.Lock()
	p.inFlight[kind]++
	p.reads++
	p.most[kind] = max(p.most[kind], p.inFlight[kind])
	p.mu.Unlock()
	time.Sleep(storeTrip) //fixedwait:simulated a store read's round trip
	p.mu.Lock()
	p.inFlight[kind]--
	p.mu.Unlock()
}

func (p *paced) Live(ctx context.Context, fresh statelog.Freshness) (atlasdomain.Live, error) {
	p.trip("estate")
	return p.base.Log.Live(ctx, fresh)
}

func (p *paced) LoadIntegrations(ctx context.Context) ([]integration.State, error) {
	p.trip("listing")
	return p.base.Integrations.LoadIntegrations(ctx)
}

func (p *paced) AllRecords(ctx context.Context) (map[integration.Kind]map[string]seataccess.Record, error) {
	p.trip("listing")
	return p.base.SeatAccess.AllRecords(ctx)
}

func (p *paced) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	p.trip("listing")
	return p.base.Nodes.ListLive(ctx, class)
}

func (p *paced) ListOAuthGrants(ctx context.Context, f coord.GrantFamily) ([]coord.OAuthGrant, error) {
	p.trip("listing")
	return p.base.SignIns.ListOAuthGrants(ctx, f)
}

func (p *paced) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	p.trip("listing")
	return p.base.NodeStatuses.NodeStatusRecords(ctx, read)
}

func (p *paced) ListSSHTests(ctx context.Context) ([]coord.SSHTest, error) {
	p.trip("listing")
	return p.base.ServerTests.ListSSHTests(ctx)
}

func (p *paced) HostUse(ctx context.Context, week, month time.Time, fresh statelog.Freshness) ([]accessdomain.HostUse, error) {
	p.trip("estate")
	return p.base.AccessLog.HostUse(ctx, week, month, fresh)
}

func (p *paced) Spend(ctx context.Context, q usage.SpendQuery) ([]usage.SpendRow, error) {
	p.trip("estate")
	return p.base.Usage.Spend(ctx, q)
}

func (p *paced) ServerToolCalls(ctx context.Context, q usage.ServerToolCallsQuery) ([]usage.ServerToolCallsRow, error) {
	p.trip("estate")
	return p.base.Usage.ServerToolCalls(ctx, q)
}

// AN ATLAS READ'S STORE READS RUN SIDE BY SIDE, EACH KIND UP TO ITS OWN
// CEILING AND NEVER PAST IT, AND IT ANSWERS WHAT IN SEQUENCE IT DID.
//
// Every turn's prompt reads the atlas, and its dozen store round trips in
// sequence held a loaded fleet's turns 12 to 44 s (crewlet/crewlet#2037).
// Listings and estate reads draw on different resources, so neither kind's
// ceiling holds the other's reads back.
//
// Mutation: read the sources one after another, share one ceiling between
// the kinds, or lift a ceiling, and this goes red.
func TestAnAtlasReadsStoreReadsRunSideBySideUnderItsCeiling(t *testing.T) {
	t.Parallel()
	c := company()
	base := records(t, c)
	want := gather.Read(context.Background(), base, gather.Request{Company: c, Revision: "r1", Now: now})
	synctest.Test(t, func(t *testing.T) {
		p := newPaced(base)
		src := base
		src.Log, src.Integrations, src.SeatAccess, src.Nodes, src.SignIns = p, p, p, p, p
		src.NodeStatuses, src.ServerTests, src.AccessLog, src.Usage = p, p, p, p
		got := gather.Read(t.Context(), src, gather.Request{Company: c, Revision: "r1", Now: now})
		for kind, ceiling := range map[string]int{"listing": gather.ListingsInFlight,
			"estate": gather.EstateReadsInFlight} {
			if p.most[kind] != ceiling {
				t.Errorf("at most %d %s reads of the read's %d were in flight at once, want %d: side by "+
					"side, and never past their ceiling", p.most[kind], kind, p.reads, ceiling)
			}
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
