package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// embeddedRoom is a broker in this process that says what it has left.
type embeddedRoom struct {
	room  int64
	holds bool
	err   error
	budgetOf
}

func (r embeddedRoom) CoordinationRoom() (int64, bool, error) { return r.room, r.holds, r.err }

// THE QUEUE FOR HARNESS MEMORY IS KEPT ONLY WHERE THE OTHER COORDINATION
// RECORDS KEEP 768 MiB BESIDE ITS WHOLE CEILING, to the byte: by the broker in
// this process, by an account's stated limit elsewhere, and by the server alone
// where nothing is stated. A room that does not read is never "no room".
//
// Mutations, each red: leave the queue's own ceiling out of what it needs; take
// a broker that holds no streams for one with no room; answer an unread room as
// none.
func TestTheHarnessQueueLeavesTheCoordinationRecordsTheirRoom(t *testing.T) {
	t.Parallel()
	const needs = 768<<20 + 256<<20
	stated := func(limit, committed int64) budgetOf {
		return budgetOf{Limit: limit, Committed: committed, Source: jetstream.BudgetAccount}
	}
	unread := errors.New("no answer")
	for name, c := range map[string]struct {
		broker any
		want   error
	}{
		"an embedded broker to the byte":   {embeddedRoom{room: needs, holds: true}, nil},
		"an embedded broker a byte short":  {embeddedRoom{room: needs - 1, holds: true}, coord.ErrNoHarnessPendingRoom},
		"an embedded broker over its room": {embeddedRoom{room: -1, holds: true}, coord.ErrNoHarnessPendingRoom},
		"an embedded broker unread":        {embeddedRoom{err: unread}, unread},
		"an account to the byte":           {embeddedRoom{budgetOf: stated(needs+7, 7)}, nil},
		"an account a byte short":          {embeddedRoom{budgetOf: stated(needs+7, 8)}, coord.ErrNoHarnessPendingRoom},
		"an account that states no limit":  {embeddedRoom{budgetOf: budgetOf{Limit: -1}}, nil},
		"a queue with no room to read":     {struct{}{}, nil},
	} {
		if err := roomForHarnessPending(t.Context(), c.broker); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if err := roomForHarnessPending(t.Context(), unreadBudget{}); err == nil || errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("an account that does not answer = %v, want an error that is no refusal", err)
	}
}

// keepingFleet is a fleet store whose broker answers a keep as err.
type keepingFleet struct {
	fleetBase
	err   error
	asked int
}

func (f *keepingFleet) KeepHarnessPending(context.Context, func(context.Context) error) error {
	f.asked++
	return f.err
}

// A BOOT GOES ON WITHOUT THE QUEUE WHERE THERE IS NO ROOM, and stops where the
// broker did not answer, or a node would take "not asked" for "none". A node in
// a maintenance mode reserves nothing.
//
// Mutations, each red: fail the boot for want of room; pass over an unanswered
// keep; ask in maintenance.
func TestABootKeepsTheHarnessQueueOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mode  statelog.MaintenanceMode
		err   error
		asked int
		fails bool
	}{
		"kept":           {statelog.ModeNormal, nil, 1, false},
		"no room":        {statelog.ModeNormal, coord.ErrNoHarnessPendingRoom, 1, false},
		"unanswered":     {statelog.ModeNormal, coord.ErrUnavailable, 1, true},
		"in maintenance": {statelog.ModeMaintenance, coord.ErrUnavailable, 0, false},
	} {
		fleet := &keepingFleet{err: c.err}
		e := &Engine{backends: &Backends{Fleet: fleet}, mode: c.mode}
		if err := e.keepHarnessPending(t.Context()); (err != nil) != c.fails || fleet.asked != c.asked {
			t.Errorf("%s: %v after %d asks, want a failure %t after %d", name, err, fleet.asked, c.fails, c.asked)
		}
	}
}

// reservingHost is a broker whose queue stream holds what it reserves, and which answers nothing else.
type reservingHost struct {
	domainHost
	stream string
	holds  int64
	err    error
}

func (h reservingHost) DomainStreamCeiling(_ context.Context, stream string) (int64, bool, error) {
	return h.holds, stream == h.stream, h.err
}

// WHAT THE QUEUE RESERVES IS READ OFF ITS OWN STREAM, and one that does not
// read counts as nothing, as an unread log's does.
//
// Mutation: read another stream, or fail on an unread one.
func TestTheHarnessQueuesReservationIsReadOffItsStream(t *testing.T) {
	t.Parallel()
	if kv.HarnessPendingStream != "KV_crewlet_harness_pending" {
		t.Errorf("the queue's stream is %q, want the one the docs name", kv.HarnessPendingStream)
	}
	for name, c := range map[string]struct {
		host reservingHost
		want int64
	}{
		"kept":        {reservingHost{stream: kv.HarnessPendingStream, holds: coord.HarnessPendingMaxBytes}, 256 << 20},
		"none":        {reservingHost{}, 0},
		"no ceiling":  {reservingHost{stream: kv.HarnessPendingStream}, 0},
		"not reading": {reservingHost{err: errors.New("no answer")}, 0},
	} {
		if got := harnessPendingReserved(t.Context(), c.host); got != c.want {
			t.Errorf("%s: %d bytes, want %d", name, got, c.want)
		}
	}
}

// A RESTART BESIDE THE QUEUE SIZES THE LOGS AS THE BOOT BEFORE IT DID, under a
// broker that states its limit and one that states none: the queue took what the
// logs left, so counted as another stream's it would shrink their pool at every
// boot after it was made.
//
// Mutation: leave the queue's reservation out of what the logs hold.
func TestARestartBesideTheHarnessQueueSizesTheLogsAsBefore(t *testing.T) {
	t.Parallel()
	const free = 64 * gib
	for name, budget := range map[string]jetstream.StorageBudget{
		"a stated limit": {Limit: 20 * gib, Source: jetstream.BudgetServerStore},
		"no limit":       {Limit: -1, Source: jetstream.BudgetUnstated},
	} {
		host := sizingHost{budget: budget, held: map[string]int64{}}
		first, err := sizeCeilings(t.Context(), host, config.Stream{}, free, "/var/lib/crewlet/stream")
		if err != nil {
			t.Fatalf("%s: sizeCeilings: %v", name, err)
		}
		for _, domain := range registeredDomains() {
			host.held[domain.Stream().Name] = first[domain.Name()].Bytes
			host.budget.Committed += first[domain.Name()].Bytes
		}
		host.held[kv.HarnessPendingStream] = coord.HarnessPendingMaxBytes
		host.budget.Committed += coord.HarnessPendingMaxBytes
		again, err := sizeCeilings(t.Context(), host, config.Stream{}, free, "/var/lib/crewlet/stream")
		if err != nil {
			t.Fatalf("%s: sizeCeilings: %v", name, err)
		}
		if !reflect.DeepEqual(first, again) {
			t.Errorf("%s: the first boot sized %+v and a restart beside the queue %+v", name, first, again)
		}
	}
}

// A DATA NODE WITH ROOM BOOTS WITH THE QUEUE, reserved at its whole ceiling on
// the broker it started.
//
// Mutation: leave the step out of the core's start.
func TestADataNodeBootsWithTheHarnessQueue(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	host, ok := e.backends.Queue.(domainHost)
	if !ok {
		t.Fatalf("premise: the node's queue is a %T, which reads no stream's ceiling", e.backends.Queue)
	}
	holds, found, err := host.DomainStreamCeiling(t.Context(), kv.HarnessPendingStream)
	if err != nil || !found || holds != coord.HarnessPendingMaxBytes {
		t.Fatalf("the queue's stream holds %d bytes (found %t, %v), want %d", holds, found, err,
			coord.HarnessPendingMaxBytes)
	}
}
