package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/store"
)

// ttlBackend is a coord.Backend that reports a lease TTL, which is the shape
// the KV one has and the in-process one does not.
type ttlBackend struct {
	coord.Backend
	ttl time.Duration
}

func (b ttlBackend) TTL() time.Duration { return b.ttl }

// THE TTL IN FORCE IS WHAT THIS NODE ACQUIRES WITH, not the one its own file
// asks for. The KV backend ADOPTS the lease bucket, so on a fleet the TTL is
// whichever member created it, and validateTTL refuses a claim longer than the
// bucket's. Configured LONGER, every acquire is refused: the node holds no
// seats while passing every health check. Configured SHORTER, it renews on a
// cadence the bucket outlives, since the heartbeat and the release budget are
// fractions of the TTL.
func TestTheLeaseTTLInForceBeatsThisNodesOwnConfig(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Coordination.LeaseTTLSeconds = 90
	configured := 90 * time.Second

	// A PEER GOT THERE FIRST, with a shorter bucket.
	live := 45 * time.Second
	if got := effectiveLeaseTTL(&b, ttlBackend{ttl: live}); got != live {
		t.Errorf("this node would acquire with %v against a bucket of %v — "+
			"validateTTL refuses that, so the node holds nothing", got, live)
	}

	// A LONGER BUCKET is taken too: the arbiter is the bucket either way,
	// and claiming less than it would lapse a lease early for no reason.
	longer := 5 * time.Minute
	if got := effectiveLeaseTTL(&b, ttlBackend{ttl: longer}); got != longer {
		t.Errorf("a bucket of %v resolved to %v", longer, got)
	}

	// A BACKEND WITH NO CEILING TO REPORT leaves the configured value
	// alone: the in-process one is this node's own and nobody else's.
	if got := effectiveLeaseTTL(&b, coordmem.New()); got != configured {
		t.Errorf("the in-process backend resolved to %v, want the configured %v",
			got, configured)
	}

	// AND A BACKEND REPORTING NOTHING falls back rather than minting a zero
	// TTL, which is a lease that has already lapsed.
	if got := effectiveLeaseTTL(&b, ttlBackend{ttl: 0}); got != configured {
		t.Errorf("a backend reporting no TTL resolved to %v, want %v", got, configured)
	}
}

// THE DEFAULT LEASE TTL IS ONE A DEPLOYMENT COULD HAVE WRITTEN: an unset
// coordination.lease_ttl_seconds takes the seat layer's constant here
// ([leaseTTL]; config must not import it), and Tier A refuses a set one below
// [config.MinLeaseTTL] for the watchdog's sake. The two packages cannot see
// each other, so only this test keeps a lowered default from booting every
// deployment that set nothing on a TTL the floor exists to refuse.
func TestTheDefaultLeaseTTLIsNotBelowTheFloor(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Coordination.LeaseTTLSeconds = 0
	if got := leaseTTL(&b); got < config.MinLeaseTTL {
		t.Fatalf("an unset lease TTL takes %v, below the %v floor Tier A holds a set "+
			"one to", got, config.MinLeaseTTL)
	}
}

// A NODE'S PAGE CACHE IS SHARED BY EVERY CONNECTION IT HOLDS: on a data node
// both files', the replicated estate's pinned writers for the whole register
// included; on a node without data its own file's alone.
//
// Mutation: size it by the node's own file's connections on a data node.
func TestANodesPageCacheIsSharedByEveryConnectionItHolds(t *testing.T) {
	t.Parallel()
	const memory = int64(8) << 30
	for _, c := range []struct {
		roles []string
		logs  int
	}{
		{nil, estateLogs()},
		{[]string{string(placement.RoleSeats)}, 0},
	} {
		b := testBootstrap(t)
		b.Node.Roles = c.roles
		b.Store.Scratch = c.logs == 0
		opts := storeOptions(&b, memory)
		if want := store.PageCacheKiB(memory, opts.NodeConnections(c.logs)); opts.PageCacheKiB != want {
			t.Errorf("roles %v: each connection caches %d KiB, want %d, a share over the %d connections "+
				"of the files the node holds", c.roles, opts.PageCacheKiB, want, opts.NodeConnections(c.logs))
		}
	}
}

// THE STATE LOGS A NODE'S MEMORY IS SIZED FOR ARE THE REGISTER'S: each pins a
// writer whose connection shares the page cache, and the reference page and
// every memory line count them from nodeshape's constant, which cannot import
// the register.
//
// Mutation: register a log, or change the constant.
func TestTheStateLogsANodeIsSizedForAreTheRegisters(t *testing.T) {
	t.Parallel()
	if nodeshape.StateLogs != estateLogs() {
		t.Errorf("nodeshape.StateLogs is %d and the register holds %d: a node's page cache would be shared by "+
			"other connections than it opens", nodeshape.StateLogs, estateLogs())
	}
}

// THE REFERENCE SIZES A DATA NODE'S PAGE CACHE AS THE NODE DOES: its
// connections at the default readers on up to eight cores, each row's figure for
// one connection and for all of them, and the line's rule, the part of the memory
// and a connection's floor and cap, from the options the engine opens its store
// with.
//
// Mutations, each red: another share, floor or cap; a log more or less.
func TestTheReferenceSizesThePageCacheAsTheNodeDoes(t *testing.T) {
	t.Parallel()
	page := nodeshape.MemoryReference()
	b := testBootstrap(t)
	b.Store.MaxOpenConns = store.MinReaderConns
	conns := storeOptions(&b, 0).NodeConnections(estateLogs())
	kib := func(memory int64) int { return storeOptions(&b, memory).PageCacheKiB }
	wants := []string{
		fmt.Sprintf("A data node on up to %d cores holds %d connections", store.MinReaderConns, conns),
		fmt.Sprintf("| one part in %d of the memory, from %d MiB to %d MiB a connection |",
			(8<<20)/(conns*kib(8<<30)), kib(1)>>10, kib(1<<50)>>10),
	}
	for _, gib := range []int64{2, 4, 8, 16} {
		each := kib(gib << 30)
		wants = append(wants, fmt.Sprintf("| %d GiB | %.1f MiB | %s MiB |", gib, float64(each)/1024,
			spacedCount(int64(conns*each+512)>>10)))
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Errorf("crewlet reference memory does not say %q", want)
		}
	}
}

// A DATA NODE HOLDS THE REPLICATED ESTATE SIZED FOR THE WHOLE REGISTER, AND A
// NODE WITHOUT `data` HOLDS NONE. Each domain's apply loop pins one connection
// of the replicated pool for life, and an applier short of one never moves its
// domain's rows; every data node runs every domain, so [holdEstate] opens the
// estate for the whole register, and since the store refuses reopening it for
// another count, reopening for the register's is the check. The node's own
// file pins nothing: no apply loop writes it ([storeOptions]). A node without
// data gets a scratch store, discarded at boot, answering [store.ErrNoEstate],
// never an empty database that reads as a company with nothing in it.
//
// Mutation: size holdEstate's open from anything but the register and the
// second open refuses; drop its role check and the stateless node holds one.
func TestADataNodeHoldsTheEstateForTheWholeRegister(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		roles []string
		holds bool
	}{
		{"every role", nil, true},
		{"data alone", []string{string(placement.RoleData)}, true},
		{"seats without data", []string{string(placement.RoleSeats)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Node.Roles = c.roles
			b.Store.Path = filepath.Join(t.TempDir(), "node.db")
			b.Store.Scratch = !c.holds
			opts := storeOptions(&b, 0)
			if opts.Scratch == c.holds {
				t.Errorf("roles %v open the node's own file with scratch=%v, want %v: "+
					"only a node that holds no data may discard its store at boot",
					c.roles, opts.Scratch, !c.holds)
			}
			db, err := store.OpenNode(t.Context(), b.Store.Path, opts)
			if err != nil {
				t.Fatalf("open the node's store: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := holdEstate(t.Context(), db, &b); err != nil {
				t.Fatalf("hold the estate: %v", err)
			}
			if !c.holds {
				if _, err := db.ReplicatedDB(); !errors.Is(err, store.ErrNoEstate) {
					t.Errorf("roles %v hold a replicated estate (%v), want none: a "+
						"node without data asks a data node for everything", c.roles, err)
				}
				return
			}
			if _, err := db.ReplicatedDB(); err != nil {
				t.Fatalf("roles %v hold no replicated estate after holdEstate: %v",
					c.roles, err)
			}
			if _, err := db.OpenReplicated(t.Context(), len(register())); err != nil {
				t.Errorf("roles %v opened the estate for some count other than the "+
					"register's %d, so an apply loop comes up short of a pin: %v",
					c.roles, len(register()), err)
			}
		})
	}
}

// electing is a fleet store whose runs have no leader for the first refusals listings.
type electing struct {
	fleetUnderTest
	refusals int
}

func (f *electing) SandboxRunStandings(ctx context.Context) ([]coord.StoodRun, error) {
	if f.refusals > 0 {
		f.refusals--
		return nil, fmt.Errorf("%w: %w", coord.ErrUnavailable, jsapi.LeaderlessInfo())
	}
	return f.fleetUnderTest.SandboxRunStandings(ctx)
}

// A START THAT MEETS AN ELECTION WAITS IT OUT: a node on no member, which holds none of
// the streams its member waits for, may come up as the fleet elects the runs' leader, and
// the listing its seats' floors are read from is refused where that outlasts its bound.
//
// Mutation: read the floors once, and the start ends on the first refusal.
func TestASeatsFloorIsReadOnceItsRunsHaveALeader(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := &electing{fleetUnderTest: coordmem.NewFleet(), refusals: 3}
		if err := floorSeatEpochs(t.Context(), nil, fleet, "here"); err != nil {
			t.Fatalf("the floor over a store that elected a leader = %v", err)
		}
		if fleet.refusals != 0 {
			t.Errorf("it went on with %d refusals to come", fleet.refusals)
		}
	})
	// AND NO LONGER THAN IT IS GIVEN, naming what never had one.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		never := &electing{fleetUnderTest: coordmem.NewFleet(), refusals: 1 << 20}
		err := floorSeatEpochs(ctx, nil, never, "here")
		var none *jsprovision.NoLeader
		if !errors.As(err, &none) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the floor over a store that never elected one = %v, want its election named", err)
		}
	})
}

// THE FLOOR'S ERROR SENDS THE OPERATOR WHERE THE BUCKET IS: stream.store_dir
// only where this node's own broker keeps it, the external cluster on
// stream.type nats, and the data members on a leaf.
func TestTheRunsBucketIsNamedWhereItLives(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream config.Stream
		want   string
	}{
		"embedded": {stream: config.Stream{Type: config.StreamEmbedded}, want: "stream.store_dir"},
		"external": {stream: config.Stream{Type: config.StreamNATS}, want: "stream.url"},
		"leaf": {stream: config.Stream{Type: config.StreamEmbedded,
			Leaf: config.StreamLeaf{URLs: []string{"nats-leaf://member-a.example.com:7422"}}}, want: "stream.leaf.urls"},
	} {
		got := runsBucketHome(&config.Bootstrap{Stream: tc.stream})
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q does not name %s", name, got, tc.want)
		}
		if tc.want != "stream.store_dir" && strings.Contains(got, "stream.store_dir") {
			t.Errorf("%s: %q names stream.store_dir, which holds none of this bucket", name, got)
		}
	}
}
