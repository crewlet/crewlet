package engine

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT TELLS THE MOVE OF THE COMPANY'S FILES WHO MAY STILL PUBLISH: a node's admission, which a boot in normal mode writes and
// one in maintenance mode takes back from the process before it.

// dataNode and seatsNode are one that holds the estate, and so admits itself to publish, and one that doesn't.
var (
	dataNode  = placement.NodeProfile{Roles: placement.Roles(placement.RoleData, placement.RoleSeats)}
	seatsNode = placement.NodeProfile{Roles: placement.Roles(placement.RoleSeats)}
)

// nodeOn is one process of the node id on a shared fleet store, as a boot of
// it in mode, holding profile, would be: process names its incarnation, which
// every process mints afresh.
func nodeOn(fleet coord.Fleet, id, process string, mode statelog.MaintenanceMode,
	profile placement.NodeProfile) *Engine {

	profile.ID = id
	return &Engine{
		id: id, incarnation: id + ":" + process, mode: mode, profile: profile,
		backends: &Backends{Fleet: fleet},
	}
}

// fleetStore is an alias, so that a store which embeds the memory fleet has no field that shadows [coord.Fleet]'s own Fleet method.
type fleetStore = coordmem.Fleet

// blindAdmissions is a coordination store whose admissions can't be read.
type blindAdmissions struct{ *fleetStore }

func (blindAdmissions) Admissions(context.Context) ([]coord.Admission, error) {
	return nil, errors.New("store unreachable")
}

// deafAdmissions is one that takes none.
type deafAdmissions struct{ *fleetStore }

func (deafAdmissions) PutAdmission(context.Context, coord.Admission) error {
	return errors.New("store unreachable")
}

// ONLY A NODE THAT MAY PUBLISH ADMITS ITSELF, AND NONE PUBLISHES WITHOUT: one in normal mode that holds the estate has its
// admission written before its boot goes on, and a boot whose admission couldn't be written goes no further. One in maintenance
// mode publishes nothing, and neither does one without the estate, whose seats write through a node that admitted itself.
//
// Mutations: admit in maintenance mode, or a node without the estate; go on where the store took nothing.
func TestOnlyANodeThatMayPublishAdmitsItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode    statelog.MaintenanceMode
		profile placement.NodeProfile
		admits  bool
	}{
		"in service":                   {statelog.ModeNormal, dataNode, true},
		"in service, without data":     {statelog.ModeNormal, seatsNode, false},
		"in maintenance mode":          {statelog.ModeMaintenance, dataNode, false},
		"in maintenance, without data": {statelog.ModeMaintenance, seatsNode, false},
	} {
		fleet := coordmem.NewFleet()
		e := nodeOn(fleet, "node-a", "1", tc.mode, tc.profile)
		if err := e.handshake(t.Context()); err != nil {
			t.Errorf("%s: a boot is refused: %v", name, err)
		}
		held, found, err := heldAdmission(t.Context(), fleet, "node-a")
		if err != nil || found != tc.admits || found && held.Incarnation != "node-a:1" {
			t.Errorf("%s: it holds %+v (%v, %v), want an admission of its own: %v", name, held, found, err, tc.admits)
		}
		e.backends.Fleet = deafAdmissions{fleet}
		if err := e.handshake(t.Context()); (err != nil) != tc.admits {
			t.Errorf("%s: with a store that takes no admission the boot says %v, want it refused: %v", name, err, tc.admits)
		}
	}
}

// THE ADMISSION A CRASHED PROCESS LEFT IS GONE BY THE BOOT INTO MAINTENANCE
// MODE, and nothing else is touched.
//
// Each case boots a new incarnation with nobody holding the presence (no lease
// store), the evidence the old one is gone: a maintenance mode retires the
// claim, a data node in service replaces it, and a node without data leaves it
// to a look once it has booted ([TestANodeTakesBackWhatItsCrashedProcessLeft]):
// a boot in service makes no coordination read for a rare key, so boot bounds
// count no such step.
//
// Mutation: make supersede return at once, and the maintenance case, and
// every case's restart into maintenance mode, fail.
func TestABootRetiresTheAdmissionItsNodesCrashedProcessLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    statelog.MaintenanceMode
		profile placement.NodeProfile
		// holder is the process whose admission node-a holds once the
		// restart has booted: "" for none.
		holder string
	}{
		{"restarted into maintenance mode", statelog.ModeMaintenance, dataNode, ""},
		{"restarted in normal mode with data", statelog.ModeNormal, dataNode, "restarted"},
		{"restarted in normal mode without data", statelog.ModeNormal, seatsNode, "crashed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fleet := coordmem.NewFleet()
			crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
			if err := crashed.handshake(ctx); err != nil {
				t.Fatalf("the first boot was refused: %v", err)
			}
			// KILLED: nothing withdraws its admission. And a live peer's
			// stands beside it, which no other node's boot may touch.
			if err := fleet.PutAdmission(ctx, coord.Admission{
				NodeID: "node-b", Incarnation: "node-b:live",
			}); err != nil {
				t.Fatal(err)
			}

			restarted := nodeOn(fleet, "node-a", "restarted", tc.mode, tc.profile)
			if err := restarted.handshake(ctx); err != nil {
				t.Fatalf("the restart was refused: %v", err)
			}
			admissions, err := fleet.Admissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			held := map[string]string{}
			for _, a := range admissions {
				held[a.NodeID] = a.Incarnation
			}
			want := ""
			if tc.holder != "" {
				want = "node-a:" + tc.holder
			}
			if held["node-a"] != want {
				t.Errorf("node-a holds an admission as %q after the restart, want %q: "+
					"a crashed process's claim left by a maintenance boot is a "+
					"publisher the files' move waits for, and that no longer exists", held["node-a"], want)
			}
			if held["node-b"] != "node-b:live" {
				t.Errorf("node-a's boot withdrew node-b's admission, a claim about a "+
					"process it knows nothing of (%+v)", admissions)
			}

			// ITS RESTART INTO MAINTENANCE MODE leaves node-a holding
			// nothing, whatever the boot before it left.
			moving := nodeOn(fleet, "node-a", "moving", statelog.ModeMaintenance, tc.profile)
			if err := moving.handshake(ctx); err != nil {
				t.Fatalf("the restart into maintenance mode was refused: %v", err)
			}
			if held, found, err := heldAdmission(ctx, fleet, "node-a"); err != nil || found {
				t.Errorf("node-a still holds %+v after restarting into maintenance "+
					"mode (err %v)", held, err)
			}
			if held, _, _ := heldAdmission(ctx, fleet, "node-b"); held.Incarnation != "node-b:live" {
				t.Errorf("node-a's boot withdrew node-b's admission (%+v)", held)
			}
		})
	}
}

// A BOOT THAT CANNOT READ THE ADMISSIONS STILL BOOTS INTO MAINTENANCE MODE, AND SAYS WHAT IT LEFT: the node publishes nothing
// there. The key stands in the way of the files' move by name, and the node looks for it again.
//
// Process-wide logging, so not parallel. Mutation: return from supersede before its warning, or refuse the boot.
func TestAnUnreadableAdmissionDoesNotRefuseAMaintenanceBoot(t *testing.T) {
	logs := captureEngineLogs(t)
	e := nodeOn(blindAdmissions{coordmem.NewFleet()}, "node-a", "restarted", statelog.ModeMaintenance, dataNode)
	if err := e.handshake(t.Context()); err != nil {
		t.Fatalf("a boot into maintenance mode was refused over an admission it couldn't read: %v", err)
	}
	if lines := logs.about("admission_not_superseded", "node", "node-a"); len(lines) != 1 || !e.leftAdmission {
		t.Errorf("it says %v, and looks again: %v. A boot that left what it couldn't read says so, and does", lines, e.leftAdmission)
	}
}

// A MAINTENANCE BOOT WITHDRAWS ANOTHER PROCESS'S ADMISSION ONLY WHEN THAT
// PROCESS IS NOT RUNNING.
//
// A new incarnation is no proof the admission's process is gone: a second
// process under a live node's id boots exactly like a restart. So the boot
// reads who holds the node's presence, which a running process renews in every
// mode, and the record of the nodes away, which says that one runs on without
// it: named by either, the claim stays, whatever the other says; unreadable, it
// stays too, since nobody can say its process is gone.
//
// Mutation: drop either from supersede, or treat one that can't be read as
// saying nothing, and a row fails.
func TestAMaintenanceBootLeavesTheAdmissionOfAProcessStillRunning(t *testing.T) {
	t.Parallel()
	says := func(process string, state coord.AwayState) []coord.NodeAway {
		n := isAway("node-a", state)
		n.Boot = "node-a:" + process
		return []coord.NodeAway{n}
	}
	for _, tc := range []struct {
		name string
		// present is the process holding node-a's presence lease: "" for
		// none. away is what the record of the nodes away says of it.
		present             string
		away                []coord.NodeAway
		noLeases, noRecords bool
		// stays is whether node-a:live's admission survives the boot.
		stays bool
	}{
		{name: "the process it names holds the presence", present: "node-a:live", stays: true},
		{name: "nobody holds the presence"},
		{name: "another process holds the presence", present: "node-a:other"},
		{name: "the presence can't be read", present: "node-a:live", noLeases: true, stays: true},
		{name: "the process it names was drained", away: says("live", coord.AwayDrained), stays: true},
		{name: "the process it names has stopped to restart", away: says("live", coord.AwayGone)},
		{name: "the record names the one after it", away: says("twin", coord.AwayStarting)},
		{name: "and the presence still the one before", present: "node-a:live",
			away: says("twin", coord.AwayStarting), stays: true},
		{name: "the record can't be read", noRecords: true, stays: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fleet := coordmem.NewFleet()
			backend := coordmem.New()
			live := nodeOn(fleet, "node-a", "live", statelog.ModeNormal, dataNode)
			if err := live.handshake(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.present != "" {
				holdsPresence(t, backend, "node-a", tc.present)
			}
			writesAway(ctx, t, fleet, tc.away...)
			twin := nodeOn(fleet, "node-a", "twin", statelog.ModeMaintenance, dataNode)
			twin.backends.Coord = backend
			if tc.noLeases {
				twin.backends.Coord = unreachable{backend}
			}
			if tc.noRecords {
				twin.backends.Fleet = noRecord{fleet}
			}
			if err := twin.handshake(ctx); err != nil {
				t.Fatalf("the maintenance boot was refused: %v", err)
			}
			held, found, err := heldAdmission(ctx, fleet, "node-a")
			if err != nil {
				t.Fatal(err)
			}
			if found != tc.stays || (found && held.Incarnation != "node-a:live") {
				t.Errorf("node-a holds %+v (found %v) after the boot, want it held "+
					"by node-a:live: %v", held, found, tc.stays)
			}
			if twin.leftAdmission != tc.stays {
				t.Errorf("the boot is to look again: %v, want %v", twin.leftAdmission, tc.stays)
			}
		})
	}
}

// A NODE TAKES BACK ITSELF WHAT ITS CRASHED PROCESS LEFT, once that one's lease
// has lapsed. A boot straight after the crash still finds the lease, and can't
// tell a crash from a second process under the id, so the admission stays and
// the node looks again until it is gone, and then no more. One in service
// without data has no admission of its own to replace it with, and does so too.
//
// Mutation: don't look again; look again only in maintenance mode; or go on
// looking once it is gone.
func TestANodeTakesBackWhatItsCrashedProcessLeft(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode    statelog.MaintenanceMode
		profile placement.NodeProfile
	}{
		"restarted into maintenance mode":    {statelog.ModeMaintenance, dataNode},
		"restarted in service, without data": {statelog.ModeNormal, seatsNode},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet, leases := coordmem.NewFleet(), coordmem.New()
				crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
				if err := crashed.handshake(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
					coord.AcquireOptions{Owner: "node-a:crashed", TTL: awayTTL}); err != nil {
					t.Fatal(err)
				}
				restarted := nodeOn(fleet, "node-a", "restarted", tc.mode, tc.profile)
				restarted.backends.Coord, restarted.leaseTTL = leases, awayTTL
				if err := restarted.handshake(t.Context()); err != nil {
					t.Fatal(err)
				}
				restarted.goOnSuperseding(t.Context())
				defer restarted.stopSuperseding()

				time.Sleep(awayTTL - time.Second)
				synctest.Wait()
				if held, _, err := heldAdmission(t.Context(), fleet, "node-a"); held.Incarnation != "node-a:crashed" {
					t.Fatalf("while the crashed process holds the presence, node-a holds %+v (%v)", held, err)
				}
				time.Sleep(awayTTL/3 + time.Second)
				synctest.Wait()
				if held, found, err := heldAdmission(t.Context(), fleet, "node-a"); err != nil || found {
					t.Fatalf("once that has lapsed, node-a still holds %+v (%v)", held, err)
				}
				select {
				case <-restarted.superseding.done:
				default:
					t.Error("it looks on, with nothing left to look for")
				}
			})
		})
	}
}

// blindPresence is a lease store that cannot list the presence leases.
type blindPresence struct{ coord.Backend }

func (b blindPresence) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if class == coord.ClassNode {
		return nil, errors.New("coordination timed out")
	}
	return b.Backend.ListLive(ctx, class)
}

// WHAT A REMOVED NODE'S LAST PROCESS WAS ADMITTED TO HOLDS NOTHING UP ONCE THE NODE IS OUT, AND COUNTS AGAIN AS SOON AS IT IS HEARD OF: one
// that came back unasked, since nobody could tell it that it was removed, may store a file where nobody looks for it any more. It is
// heard of by its row, which a node that publishes writes for as long as it runs, by the admission of its next process, and by its presence,
// which one that comes back has before either.
//
// Mutations: count it although it is out; pass over a row that can't be read, or fail on it; let one go that is still on its way out; go by the row alone, by the admission alone, or by the
// removal whatever came since; pass over one that has a presence; take presences that can't be read for none.
func TestARemovedNodeMayPublishAgainOnceItIsHeardOf(t *testing.T) {
	t.Parallel()
	removed := func(t *testing.T, fleet *coordmem.Fleet, step coord.RemovalStep) {
		t.Helper()
		asksFor(t, fleet, func(is *coord.NodeRemoval) { is.Step = step }, "node-7")
	}
	for name, tc := range map[string]struct {
		then func(*testing.T, *Engine, *coordmem.Fleet) error
		may  string // which nodes may publish, by commas
		says string // why nobody can tell
	}{
		"nobody removed it": {may: "node-7,node-8", then: func(*testing.T, *Engine, *coordmem.Fleet) error { return nil }},
		"it is on its way": {may: "node-7,node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalLeaves)
			return nil
		}},
		"it is out": {may: "node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			return nil
		}},
		"it writes its row": {may: "node-7,node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			fleet.JumpStoreClock(time.Second)
			return fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-7", At: time.Now().UTC()})
		}},
		"it is out, and its row can't be read": {may: "node-8", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			e.backends.Fleet = rowUnread{e.backends.Fleet, "node-7"}
			return nil
		}},
		"it writes its row, which can't be read": {may: "node-7,node-8", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			e.backends.Fleet = rowUnread{e.backends.Fleet, "node-7"}
			fleet.JumpStoreClock(time.Second)
			return fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-7", At: time.Now().UTC()})
		}},
		"its next process admits itself": {may: "node-7,node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			fleet.JumpStoreClock(time.Second)
			return fleet.PutAdmission(t.Context(), coord.Admission{NodeID: "node-7", Incarnation: "node-7:2"})
		}},
		"it is back, and has written nothing yet": {may: "node-7,node-8", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			holdsPresence(t, e.backends.Coord, "node-7", "node-7:2")
			return nil
		}},
		"nobody can say whether it is back": {says: "coordination timed out", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			removed(t, fleet, coord.RemovalOut)
			e.backends.Coord = blindPresence{e.backends.Coord}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			e := nodeOn(fleet, "node-00", "1", statelog.ModeMaintenance, dataNode)
			e.backends.Coord = coordmem.New()
			for _, node := range []string{"node-8", "node-7"} {
				if err := errors.Join(fleet.PutAdmission(t.Context(), coord.Admission{NodeID: node, Incarnation: node + ":1"}),
					fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC()})); err != nil {
					t.Fatal(err)
				}
			}
			fleet.JumpStoreClock(time.Second)
			if err := tc.then(t, e, fleet); err != nil {
				t.Fatal(err)
			}
			may, err := e.publishing(t.Context())
			if got := strings.Join(may, ","); got != tc.may || (err != nil) != (tc.says != "") || err != nil && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%q may publish (%v), want %q", got, err, tc.may)
			}
			held := cmp.Or(tc.says, "each holds an admission: "+words.And(strings.Split(tc.may, ","))+". ")
			if err := e.stillStoring(t.Context()); err == nil || !strings.Contains(err.Error(), held) {
				t.Errorf("the files' move is held up by %v, want %q", err, held)
			}
		})
	}
}
