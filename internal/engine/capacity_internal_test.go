package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// capacityFixture is one node's half of the handshake: an engine with an
// identity, a mode and a coordination store, and nothing else. Admission and
// acknowledgement run before anything else in the constructor and touch only
// the fleet store, so they test without a broker.
func capacityFixture(t *testing.T, id string, mode statelog.MaintenanceMode) (
	*Engine, *coordmem.Fleet) {

	t.Helper()
	fleet := coordmem.NewFleet()
	return &Engine{
		id:          id,
		incarnation: id + ":boot-1",
		mode:        mode,
		backends:    &Backends{Fleet: fleet},
	}, fleet
}

// TestANormalNodeWritesItsAdmissionBeforeItReadsTheOperation: the order IS the
// guarantee. Reading first leaves a gap in which a coordinator opens a window
// and sends its request; writing first lets the loser of the race see it lost.
// So the admission is durable even on the refusing path, and withdrawn before
// the refusal returns, or a declined node blocks every later operation.
func TestANormalNodeWritesItsAdmissionBeforeItReadsTheOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeNormal)

	if err := e.admit(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
		t.Fatalf("a fleet with no operation refused a normal boot: %v", err)
	}
	admissions, err := fleet.Admissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(admissions) != 1 || admissions[0].NodeID != "node-1" ||
		admissions[0].Incarnation != e.incarnation {
		t.Fatalf("the node started without a durable admission: %+v", admissions)
	}

	// NOW ONE IS OPEN. The node must refuse, and must not leave the
	// admission behind: it is not publishing.
	_, _, err = fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseOpened, Attempt: 1,
		Participants: []string{"node-1"}, EnteredAt: time.Now().UTC(), By: "ops-3",
	})
	if err != nil {
		t.Fatal(err)
	}
	e2, _ := capacityFixture(t, "node-2", statelog.ModeNormal)
	e2.backends.Fleet = fleet
	err = e2.admit(ctx, []string{"CREWLET_TRACKER_LOG"})
	var excluded *ErrExcluded
	if !errors.As(err, &excluded) {
		t.Fatalf("a normal boot during an open operation was permitted: %v", err)
	}
	if excluded.OperationID != "op-1" || excluded.By != "ops-3" {
		t.Errorf("the refusal does not name the operation: %+v", excluded)
	}
	admissions, err = fleet.Admissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range admissions {
		if a.NodeID == "node-2" {
			t.Fatal("the refused node left its admission behind — it is not " +
				"publishing, and the key would block every later operation")
		}
	}
}

// A REFUSED BOOT IS TOLD THE MODE ITS WINDOW IS IN, and the status read in a
// form the harness takes: from `baselined` on the restart is into seal mode
// (the seal refuses a maintenance-mode acknowledgement), and the status read
// names the log, which the harness requires.
//
// Mutation: name maintenance mode at every phase, or drop -stream, and this
// fails.
func TestARefusedBootIsToldTheModeItsWindowIsIn(t *testing.T) {
	t.Parallel()
	for phase, mode := range map[coord.MaintenancePhase]string{
		coord.PhaseOpened:    "-mode maintenance",
		coord.PhaseBaselined: "-mode seal",
		coord.PhaseApplied:   "-mode seal",
		coord.PhaseSealing:   "-mode seal",
		coord.PhaseSealed:    "-mode seal",
		coord.PhaseConfirmed: "-mode seal",
	} {
		said := (&ErrExcluded{Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
			Phase: phase, By: "ops-3"}).Error()
		for _, want := range []string{"`crewlet run " + mode + "`",
			"`crewlet retention maintenance status -stream CREWLET_TRACKER_LOG`"} {
			if !strings.Contains(said, want) {
				t.Errorf("at %s the refusal %q doesn't say %s", phase, said, want)
			}
		}
	}
}

// A CEILING ALREADY AT THE TARGET OPENS NO WINDOW: a retry after the verb's
// own window closed (its answer lost) must not ask for three more fleet-wide
// restarts to set the ceiling the log has. A window already open on the same
// target is still a resume.
//
// Mutation: drop the check and a window opens.
func TestACeilingAlreadyAtTheTargetOpensNoWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeSeal)
	_, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
	}, jetstream.LogStats{MaxBytes: 1 << 33}, unstatedRoom)
	said, told := statelog.Tell(err)
	if !told || !strings.Contains(said, "already 8589934592 bytes") {
		t.Fatalf("a target the log already has answered %v, want it told that "+
			"there's nothing to change", err)
	}
	if held, found, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG"); err != nil || found {
		t.Fatalf("a window was opened to set the ceiling the log has (found=%t, "+
			"err=%v): %+v", found, err, held)
	}
}

// TestAnUnreadableOperationIsNotAnAbsentOne: reading a coordination failure as
// "no maintenance" would admit a publisher mid-window on the failure most
// likely to accompany one, the admission the handshake exists to prevent.
func TestAnUnreadableOperationIsNotAnAbsentOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeNormal)
	e.backends.Fleet = &blindFleet{fleetStore: fleet, readErr: errors.New("store unreachable")}

	err := e.admit(ctx, []string{"CREWLET_TRACKER_LOG"})
	if err == nil {
		t.Fatal("a node started publishing on a coordination store it could " +
			"not read — an unreadable operation was treated as an absent one")
	}
	if !strings.Contains(err.Error(), "CREWLET_TRACKER_LOG") {
		t.Errorf("the refusal does not name the stream it could not read: %v", err)
	}
	admissions, _ := fleet.Admissions(ctx)
	if len(admissions) != 0 {
		t.Fatalf("the node kept an admission it is not publishing behind: %+v",
			admissions)
	}
}

// TestOnlyANormalNodeAdmitsAndOnlyAMaintenanceNodeAcknowledges: the two halves
// are exclusive, and each is the other's evidence.
func TestOnlyANormalNodeAdmitsAndOnlyAMaintenanceNodeAcknowledges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	streams := []string{"CREWLET_TRACKER_LOG"}

	for _, mode := range []statelog.MaintenanceMode{
		statelog.ModeMaintenance, statelog.ModeSeal,
	} {
		e, fleet := capacityFixture(t, "node-1", mode)
		if err := e.admit(ctx, streams); err != nil {
			t.Fatalf("%s: admit: %v", mode, err)
		}
		admissions, _ := fleet.Admissions(ctx)
		if len(admissions) != 0 {
			t.Fatalf("%s wrote an admission — the key means `this process may "+
				"be publishing`, and that mode starts no publisher: %+v",
				mode, admissions)
		}
	}

	e, fleet := capacityFixture(t, "node-1", statelog.ModeNormal)
	// WITH AN OPERATION OPEN, the only state that writes an acknowledgement:
	// silence with nothing to answer would prove nothing about the mode.
	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseOpened, Attempt: 1,
		Participants: []string{"node-1"}, EnteredAt: time.Now().UTC(), By: "ops-3",
	}); err != nil {
		t.Fatal(err)
	}
	e.acknowledge(ctx, streams)
	acks, _ := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if len(acks) != 0 {
		t.Fatalf("a publishing node acknowledged a capacity operation, which "+
			"is the one claim its mode cannot make — its process is exactly "+
			"the one that may hold an outstanding request: %+v", acks)
	}
}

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

// dataNode and seatsNode are the two profiles a capacity window tells apart:
// one that holds the estate, and so admits itself to publish, and one that
// does not.
var (
	dataNode  = placement.NodeProfile{Roles: placement.Roles(placement.RoleData, placement.RoleSeats)}
	seatsNode = placement.NodeProfile{Roles: placement.Roles(placement.RoleSeats)}
)

// THE ADMISSION A CRASHED PROCESS LEFT IS GONE BY THE BOOT THAT ENTERS A
// WINDOW, and nothing else is touched.
//
// Each case boots a new incarnation with nobody holding the presence (no lease
// store), the evidence the old one is gone: a maintenance mode retires the
// claim, a data node in service replaces it, and a node without data leaves it
// to a look once it has booted ([TestANodeTakesBackWhatItsCrashedProcessLeft]):
// a boot in service makes no coordination read for a rare key, so boot bounds
// count no such step.
//
// Mutation: make supersede return at once and the two maintenance cases, and
// every case's window restart, fail.
func TestABootRetiresTheAdmissionItsNodesCrashedProcessLeft(t *testing.T) {
	t.Parallel()
	streams := []string{"CREWLET_TRACKER_LOG"}
	for _, tc := range []struct {
		name    string
		mode    statelog.MaintenanceMode
		profile placement.NodeProfile
		// holder is the process whose admission node-a holds once the
		// restart has booted: "" for none.
		holder string
	}{
		{"restarted into maintenance mode", statelog.ModeMaintenance, dataNode, ""},
		{"restarted into seal mode", statelog.ModeSeal, dataNode, ""},
		{"restarted in normal mode with data", statelog.ModeNormal, dataNode, "restarted"},
		{"restarted in normal mode without data", statelog.ModeNormal, seatsNode, "crashed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fleet := coordmem.NewFleet()
			crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
			if err := crashed.handshake(ctx, streams); err != nil {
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
			if err := restarted.handshake(ctx, streams); err != nil {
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
					"publisher a window sees that no longer exists", held["node-a"], want)
			}
			if held["node-b"] != "node-b:live" {
				t.Errorf("node-a's boot withdrew node-b's admission, a claim about a "+
					"process it knows nothing of (%+v)", admissions)
			}

			// THE WINDOW'S FIRST RESTART, into maintenance mode, leaves
			// node-a holding nothing whatever the boot before it left.
			window := nodeOn(fleet, "node-a", "window", statelog.ModeMaintenance, tc.profile)
			if err := window.handshake(ctx, streams); err != nil {
				t.Fatalf("the window's restart was refused: %v", err)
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

// A BOOT THAT CANNOT READ THE ADMISSIONS STILL BOOTS INTO A MAINTENANCE MODE,
// AND SAYS WHAT IT LEFT.
//
// The node publishes nothing there, so refusing it over a key it could not
// clear would cost the window a participant: it still acknowledges. The key
// still blocks the window by name, and the boot logs that it left it.
//
// Process-wide logging, so not parallel. Mutation: return from supersede before
// its warning, or drop the acknowledgement from the handshake, and this fails.
func TestAnUnreadableAdmissionDoesNotRefuseAMaintenanceBoot(t *testing.T) {
	logs := captureEngineLogs(t)
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	window := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "capacity:open",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseOpened, Attempt: 1,
		Participants: []string{"node-a"},
	}
	if _, _, err := fleet.OpenMaintenance(ctx, window); err != nil {
		t.Fatal(err)
	}
	blind := &blindFleet{fleetStore: fleet, admissionsErr: errors.New("store unreachable")}
	e := nodeOn(blind, "node-a", "restarted", statelog.ModeMaintenance, dataNode)
	if err := e.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
		t.Fatalf("a maintenance-mode boot was refused over an admission it could "+
			"not read: %v", err)
	}
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if len(acks) != 1 || acks[0].Incarnation != "node-a:restarted" ||
		acks[0].OperationID != window.OperationID {
		t.Errorf("acknowledgements %+v: want node-a:restarted's, for the open "+
			"window, whatever the admission read did", acks)
	}
	if lines := logs.about("admission_not_superseded", "node", "node-a"); len(lines) != 1 {
		t.Errorf("admission_not_superseded = %v: a boot that left a claim it "+
			"could not read has to say so", lines)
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
			if err := live.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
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
			if err := twin.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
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
// Mutation: don't look again; look again only in a maintenance mode; or go on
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
				streams := []string{"CREWLET_TRACKER_LOG"}
				crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
				if err := crashed.handshake(t.Context(), streams); err != nil {
					t.Fatal(err)
				}
				if _, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
					coord.AcquireOptions{Owner: "node-a:crashed", TTL: awayTTL}); err != nil {
					t.Fatal(err)
				}
				restarted := nodeOn(fleet, "node-a", "restarted", tc.mode, tc.profile)
				restarted.backends.Coord, restarted.leaseTTL = leases, awayTTL
				if err := restarted.handshake(t.Context(), streams); err != nil {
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

// A CRASHED NODE RESTARTED INTO MAINTENANCE MODE NO LONGER HOLDS THE WINDOW
// SHUT, which is the restart the refusal tells the operator to make.
//
// node-a crashes in normal mode holding its admission, which keeps the window
// shut while that process might be running. The restart the refusal asks for
// must retire the dead claim, or the refusal sends the operator round the same
// restart for ever.
func TestACrashedNodeRestartedIntoMaintenanceLetsTheWindowProceed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}

	crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
	if err := crashed.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	coordinator := nodeOn(fleet, "node-b", "boot-1", statelog.ModeMaintenance, dataNode)
	if err := coordinator.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	op := openWindow(t, coordinator)
	if _, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op); err == nil ||
		!strings.Contains(err.Error(), "node-a") {
		t.Fatalf("the window went past opened while node-a's process might still "+
			"be publishing (err %v)", err)
	}

	restarted := nodeOn(fleet, "node-a", "restarted", statelog.ModeMaintenance, dataNode)
	if err := restarted.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	next, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if err != nil {
		t.Fatalf("node-a restarted into maintenance mode as it was told to, and "+
			"the window is still refused: %v", err)
	}
	if next.Phase != coord.PhaseApplied {
		t.Errorf("the window stands at %s, want its request applied", next.Phase)
	}
}

// openWindow opens a capacity window on the tracker's log from e, as `crewlet
// retention set-capacity` does, and fails the test if it does not open.
func openWindow(t *testing.T, e *Engine) coord.MaintenanceOperation {
	t.Helper()
	op, err := e.openCapacity(context.Background(), CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err != nil {
		t.Fatalf("the window did not open: %v", err)
	}
	if op.Phase != coord.PhaseOpened {
		t.Fatalf("the window opened in phase %s, want opened", op.Phase)
	}
	return op
}

// TestAnAcknowledgementCarriesTheModeItWasMadeIn: the seal is established only
// from SEAL mode, which cannot write configuration, so the claimant cannot hold
// the request it retires. An ack without its mode would let a maintenance-mode
// restart satisfy the barrier.
func TestAnAcknowledgementCarriesTheModeItWasMadeIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeSeal)

	// NO OPERATION IS NOT A FAILURE (restarting into maintenance before the
	// verb runs is the ordinary first step): the boot still records which
	// process it is, in which mode, bound to nothing.
	e.acknowledge(ctx, []string{"CREWLET_TRACKER_LOG"})
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if len(acks) != 1 || !acks[0].Windowless() || acks[0].Mode != string(statelog.ModeSeal) ||
		acks[0].Incarnation != e.incarnation {
		t.Fatalf("a boot with no window open recorded %+v, want one windowless "+
			"acknowledgement of this process in seal mode", acks)
	}

	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseBaselined, Attempt: 2,
		Participants: []string{"node-1"}, EnteredAt: time.Now().UTC(), By: "ops-3",
	}); err != nil {
		t.Fatal(err)
	}
	e.acknowledge(ctx, []string{"CREWLET_TRACKER_LOG"})
	acks, err = fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if len(acks) != 1 {
		t.Fatalf("acks = %+v, want exactly this node's", acks)
	}
	got := acks[0]
	if got.Mode != string(statelog.ModeSeal) {
		t.Errorf("the ack does not say which mode made it (%q) — the barrier "+
			"filters on exactly that", got.Mode)
	}
	if got.Attempt != 2 {
		t.Errorf("the ack is against attempt %d rather than the operation's "+
			"current one: a restart for an earlier attempt is not evidence "+
			"for this one", got.Attempt)
	}
	if got.OperationID != "op-1" || got.Incarnation != e.incarnation {
		t.Errorf("the ack does not identify what restarted: %+v", got)
	}
}

// A BOOT THAT COULD NOT READ A STREAM RECORDS NO WINDOWLESS RESTART: a window
// may be open there, and an acknowledgement saying none was is a claim this
// boot cannot make. It records nothing, and the window's baseline names it.
func TestABootThatCouldNotReadAWindowRecordsNoWindowlessRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	e := nodeOn(&blindFleet{fleetStore: fleet, readErr: errors.New("store unreachable")},
		"node-1", "boot-1", statelog.ModeMaintenance, dataNode)
	e.acknowledge(ctx, []string{"CREWLET_TRACKER_LOG"})
	if acks, _ := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG"); len(acks) != 0 {
		t.Fatalf("a boot that could not read the window recorded %+v", acks)
	}
}

// A LOG WITH NO WINDOW OPEN IS RECORDED AS SUCH WHATEVER ANOTHER LOG HOLDS.
//
// A boot reads each log's window on its own, and the restart it records for a
// windowless log is what that log's next window baselines from. Withheld
// because another log has a window open, the next window there finds no
// restart but its coordinator's and asks for one more fleet-wide restart.
//
// Mutation: withhold a log's windowless record whenever another log has a
// window open and the pages window's baseline refuses node-b.
func TestARestartBesideAnOpenWindowRecordsTheOtherLogs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG", "CREWLET_PAGES_LOG"}
	for _, id := range []string{"node-a", "node-b"} {
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// THE TRACKER'S WINDOW IS OPEN BEFORE THE FLEET RESTARTS, as it is when
	// the verb runs from the first node up.
	openWindow(t, nodeOn(fleet, "node-a", "first", statelog.ModeMaintenance, dataNode))

	booted := map[string]*Engine{}
	for _, id := range []string{"node-a", "node-b"} {
		booted[id] = nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode)
		if err := booted[id].handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}
	op, err := booted["node-a"].openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_PAGES_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err != nil {
		t.Fatalf("the pages window did not open: %v", err)
	}
	applied, err := booted["node-a"].driveCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if err != nil {
		t.Fatalf("the pages window's baseline found no restart recorded beside "+
			"the tracker's open window: %v", err)
	}
	if applied.Phase != coord.PhaseApplied {
		t.Fatalf("the pages window stands at %s, want applied", applied.Phase)
	}
	if got := applied.WriteIncarnations["node-b"]; got != booted["node-b"].incarnation {
		t.Errorf("node-b is recorded as %q, want the process it restarted as (%s)",
			got, booted["node-b"].incarnation)
	}
}

// A LOG THE BOOT COULDN'T READ COSTS THAT LOG ITS RECORD AND NO OTHER: the
// window that may be open there is one this boot can say nothing about, and
// every log it did read still records the restart, bound or windowless.
//
// Mutation: withhold every windowless record once any log was unreadable and
// the pages log records nothing.
func TestAnUnreadableLogCostsOnlyItsOwnRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	e := nodeOn(&blindFleet{fleetStore: fleet, readErr: errors.New("store unreachable"),
		readErrOn: "CREWLET_TRACKER_LOG"}, "node-1", "boot-1", statelog.ModeMaintenance, dataNode)
	e.acknowledge(ctx, []string{"CREWLET_TRACKER_LOG", "CREWLET_PAGES_LOG"})
	if acks, _ := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG"); len(acks) != 0 {
		t.Errorf("a log the boot couldn't read was recorded: %+v", acks)
	}
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_PAGES_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if len(acks) != 1 || !acks[0].Windowless() || acks[0].Incarnation != e.incarnation {
		t.Fatalf("the log the boot did read recorded %+v, want this process's "+
			"windowless restart", acks)
	}
}

// THE CAPACITY PROCEDURE RUNS IN THE RESTARTS IT NAMES, on a fleet with a node
// that crashed in service.
//
// End to end: node-a crashed holding its admission; every node restarts into
// maintenance mode before anybody runs the verb, the procedure's first step;
// the verb from node-b baselines and applies in one call; and after the one
// seal restart the verb run again seals, verifies and confirms the window,
// which closes. No step may ask for a further restart.
//
// Mutation: drop the windowless acknowledgement and the baseline refuses
// node-a and node-c; drop the boot's admission retirement and it refuses
// node-a's admission.
func TestTheCapacityProcedureRunsInTheRestartsItNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}
	nodes := []string{"node-a", "node-b", "node-c"}

	// IN SERVICE: three data nodes, each admitted and each with a position.
	for _, id := range nodes {
		e := nodeOn(fleet, id, "service", statelog.ModeNormal, dataNode)
		if err := e.handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
		// node-a CRASHES; the other two stop cleanly and give theirs back.
		if id != "node-a" {
			if err := e.withdraw(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}

	// RESTART 1: every node into maintenance mode, before the verb.
	maintenance := map[string]*Engine{}
	for _, id := range nodes {
		maintenance[id] = nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode)
		if err := maintenance[id].handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}

	// THE VERB, from node-b: it opens the window, baselines it and applies
	// the target.
	resized := &ceilingLog{max: 1 << 32}
	op := openWindow(t, maintenance["node-b"])
	applied, err := maintenance["node-b"].driveCapacity(ctx, resized, op)
	if err != nil {
		t.Fatalf("the first run of the verb did not apply the target: %v", err)
	}
	if applied.Phase != coord.PhaseApplied {
		t.Fatalf("the window stands at %s, want applied", applied.Phase)
	}
	for _, id := range nodes {
		if got := applied.WriteIncarnations[id]; got != maintenance[id].incarnation {
			t.Errorf("%s is baselined as %q, want the process it restarted as (%s)",
				id, got, maintenance[id].incarnation)
		}
	}

	// THE WINDOWLESS RECORDS ARE NOT A SEAL, before the seal restart.
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if held, _ := statelog.SealHolds(applied, acks); held {
		t.Fatal("the seal held on the maintenance restarts that preceded the apply")
	}

	// RESTART 2: every node into seal mode, and the verb run again seals,
	// verifies and confirms the window, which closes.
	seal := map[string]*Engine{}
	for _, id := range nodes {
		seal[id] = nodeOn(fleet, id, "seal", statelog.ModeSeal, dataNode)
		if err := seal[id].handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := seal["node-a"].driveCapacity(ctx, resized, applied); err != nil {
		t.Fatalf("the verb run from seal mode: %v", err)
	}
	if held, found, err := fleet.Maintenance(ctx, op.Stream); err != nil || found {
		t.Fatalf("the window is still open after every node restarted into "+
			"seal mode (found=%t, err=%v): %+v", found, err, held)
	}
	if resized.sets != 1 {
		t.Errorf("the procedure sent %d configuration requests, want the one", resized.sets)
	}
}

// A WINDOW OUT OF ATTEMPTS CLOSES THE WAY ITS SENTENCE SAYS.
//
// After the last attempt's verify failed nothing sends the target again, so
// set-capacity alone stays blocked; abandoning the window and running
// set-capacity from seal mode closes it at the log's ceiling, sending nothing.
// The failed attempt's seal acknowledgements still hold the seal, so no
// restart is asked for.
//
// Mutation: let the verify after an abandon compare against the target again,
// or make the abandon clear what the seal already holds, and this fails.
func TestAWindowOutOfAttemptsClosesTheWayItsSentenceSays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	stream := worklet.Domain{}.Stream().Name
	nodes := []string{"node-a", "node-b"}
	op, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: stream, OperationID: "capacity:tracker", Phase: coord.PhaseSealed,
		Attempt: statelog.ControlRaiseAttempts, TargetMaxBytes: 1 << 33,
		OriginalMaxBytes: 1 << 32, ObservedMaxBytes: 1 << 32,
		Blocked: coord.BlockUnsealed, Participants: nodes,
		WriteIncarnations: map[string]string{"node-a": "node-a:maintenance",
			"node-b": "node-b:maintenance"},
		EnteredAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	seal := map[string]*Engine{}
	for _, id := range nodes {
		seal[id] = nodeOn(fleet, id, "seal", statelog.ModeSeal, dataNode)
		if err := seal[id].handshake(ctx, []string{stream}); err != nil {
			t.Fatal(err)
		}
	}
	resized := &ceilingLog{max: 1 << 32}

	// SET-CAPACITY ALONE is blocked again, which is why the sentence doesn't
	// offer it.
	if _, err := seal["node-a"].driveCapacity(ctx, resized, op); err == nil {
		t.Fatal("set-capacity on a window out of attempts went through")
	}
	op, found, err := fleet.Maintenance(ctx, stream)
	if err != nil || !found || op.Blocked != coord.BlockUnsealed {
		t.Fatalf("after set-capacity alone the window is %+v (found %t, err %v), want "+
			"it still blocked", op, found, err)
	}
	said := statelog.BlockedDetail(op, nil, nil)
	if want := "`crewlet retention maintenance abandon -stream " + stream +
		" -confirm capacity:tracker`"; !strings.Contains(said, want) {
		t.Fatalf("the sentence %q names no abandonment as the harness takes it", said)
	}

	// THE SENTENCE'S STEPS: abandon, then set-capacity from seal mode.
	abandoned, err := seal["node-a"].AbandonCapacity(ctx, stream, op.OperationID,
		iam.Actor{Name: "ana.admin", OperatorID: "pat:ana"})
	if err != nil {
		t.Fatalf("abandoning the window: %v", err)
	}
	acks, err := fleet.MaintenanceAcks(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	if said := statelog.BlockedDetail(abandoned, acks, nil); !strings.Contains(said,
		"Its seal is waiting on no node") {
		t.Errorf("the abandoned window says %q, want it to say set-capacity closes "+
			"it now", said)
	}
	if _, err := seal["node-a"].driveCapacity(ctx, resized, abandoned); err != nil {
		t.Fatalf("set-capacity after the abandonment: %v", err)
	}
	if held, found, err := fleet.Maintenance(ctx, stream); err != nil || found {
		t.Fatalf("the window is still open after the sentence's steps (found %t, "+
			"err %v): %+v", found, err, held)
	}
	if resized.sets != 0 {
		t.Errorf("closing the window sent %d configuration requests, want none",
			resized.sets)
	}
}

// A SEAL STILL WAITING ON A NODE IS AN ANSWER, NOT A FAULT.
//
// Running the verb from seal mode before every node restarted is the ordinary
// way to ask what the seal waits on. A pass that moves nothing writes nothing:
// a window rewritten every pass never settles, and the drive reports the
// "didn't settle" invariant breach, which the route answers as a fault.
//
// Mutation: make the seal write the window whatever it found and the first run
// from seal mode fails with the breach.
func TestASealStillWaitingOnANodeIsAnAnswerNotAFault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}
	for _, id := range []string{"node-a", "node-b"} {
		e := nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode)
		if err := e.handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	coordinator := nodeOn(fleet, "node-a", "maintenance", statelog.ModeMaintenance, dataNode)
	resized := &ceilingLog{max: 1 << 32}
	applied, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator))
	if err != nil || applied.Phase != coord.PhaseApplied {
		t.Fatalf("the verb from maintenance mode left %s (err %v)", applied.Phase, err)
	}

	// ONLY node-a restarts into seal mode.
	sealing := nodeOn(fleet, "node-a", "seal", statelog.ModeSeal, dataNode)
	if err := sealing.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	pending, err := sealing.driveCapacity(ctx, resized, applied)
	if err != nil {
		t.Fatalf("a seal waiting on node-b was reported as a fault: %v", err)
	}
	if pending.Phase != coord.PhaseSealing {
		t.Fatalf("the window stands at %s, want sealing", pending.Phase)
	}
	again, err := sealing.driveCapacity(ctx, resized, pending)
	if err != nil {
		t.Fatalf("asking again: %v", err)
	}
	if again.Revision != pending.Revision {
		t.Errorf("asking again rewrote a window nothing had moved (revision %d "+
			"to %d)", pending.Revision, again.Revision)
	}

	// AND node-b's restart is what moves it.
	if err := nodeOn(fleet, "node-b", "seal", statelog.ModeSeal, dataNode).
		handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	if _, err := sealing.driveCapacity(ctx, resized, again); err != nil {
		t.Fatalf("the verb once node-b restarted: %v", err)
	}
	if _, found, err := fleet.Maintenance(ctx, applied.Stream); err != nil || found {
		t.Fatalf("the window is still open once every node restarted into seal "+
			"mode (found=%t, err=%v)", found, err)
	}
}

// WINDOWS ON TWO LOGS RUN IN THE SAME RESTARTS, and each seals on its own
// acknowledgements.
//
// A fleet resizing two logs restarts once into each mode, running the verb per
// log, so every boot acknowledges each log's window. Keyed by node alone, the
// boot's second acknowledgement replaces its first, and the other window reads
// "acknowledged another operation" from every node: no restart seals it.
//
// Mutation: key an acknowledgement by its node alone and the tracker's window
// never closes.
func TestWindowsOnTwoLogsSealInTheSameRestarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG", "CREWLET_PAGES_LOG"}
	nodes := []string{"node-a", "node-b"}

	maintenance := map[string]*Engine{}
	for _, id := range nodes {
		maintenance[id] = nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode)
		if err := maintenance[id].handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	logs := map[string]*ceilingLog{}
	applied := map[string]coord.MaintenanceOperation{}
	for _, stream := range streams {
		logs[stream] = &ceilingLog{max: 1 << 32}
		op, err := maintenance["node-a"].openCapacity(ctx, CapacityRequest{
			Stream: stream, TargetMaxBytes: 1 << 33, By: "ops-3",
		}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
		if err != nil {
			t.Fatalf("the window on %s did not open: %v", stream, err)
		}
		if applied[stream], err = maintenance["node-a"].driveCapacity(ctx, logs[stream], op); err != nil {
			t.Fatalf("the verb on %s: %v", stream, err)
		}
		if applied[stream].Phase != coord.PhaseApplied {
			t.Fatalf("the window on %s stands at %s, want applied", stream,
				applied[stream].Phase)
		}
	}

	seal := map[string]*Engine{}
	for _, id := range nodes {
		seal[id] = nodeOn(fleet, id, "seal", statelog.ModeSeal, dataNode)
		if err := seal[id].handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}
	for _, stream := range streams {
		if _, err := seal["node-b"].driveCapacity(ctx, logs[stream], applied[stream]); err != nil {
			t.Fatalf("the verb on %s from seal mode: %v", stream, err)
		}
		if held, found, err := fleet.Maintenance(ctx, stream); err != nil || found {
			t.Errorf("the window on %s is still open at %s after every node "+
				"restarted into seal mode (found=%t, err=%v)", stream, held.Phase,
				found, err)
		}
	}
}

// A NODE RESTARTED BETWEEN THE BASELINE AND THE REQUEST IS NOT SEALED BY THAT
// RESTART.
//
// The seal's evidence is that each participant's process running as the
// request left is gone, so who runs is recorded as it leaves, not only at the
// baseline. Here node-b baselines and stops as its request would leave
// (outcome unknown), node-c restarts into seal mode meanwhile, and node-b,
// restarted, sends the request with node-c's seal-mode process running: a
// restart older than the request, which must not seal it.
//
// Mutation: send the resumed request without recording who is running first
// and the window closes with node-c never restarted after it.
func TestARestartBeforeTheRequestDoesNotSealIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}
	nodes := []string{"node-a", "node-b", "node-c"}
	boot := func(id, process string, mode statelog.MaintenanceMode) *Engine {
		t.Helper()
		e := nodeOn(fleet, id, process, mode, dataNode)
		if err := e.handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, id := range nodes {
		boot(id, "maintenance", statelog.ModeMaintenance)
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// node-b BASELINES, and stops as its request would leave.
	coordinator := nodeOn(fleet, "node-b", "maintenance", statelog.ModeMaintenance, dataNode)
	resized := &ceilingLog{max: 1 << 32, onSet: func(uint64) error {
		return errors.New("nats: timeout")
	}}
	if _, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator)); err == nil {
		t.Fatal("a request whose outcome is unknown was reported as applied")
	}
	stopped, _, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
	if err != nil || stopped.Phase != coord.PhaseBaselined {
		t.Fatalf("the window stands at %s (err %v), want baselined", stopped.Phase, err)
	}

	// node-c RESTARTS INTO SEAL MODE while the window waits.
	early := boot("node-c", "seal-early", statelog.ModeSeal)

	// node-b, RESTARTED INTO MAINTENANCE MODE, runs the verb again: the
	// request leaves now, with node-c's seal-mode process running.
	resumed := boot("node-b", "maintenance-2", statelog.ModeMaintenance)
	var recorded map[string]string
	resized.onSet = func(uint64) error {
		held, _, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
		if err != nil {
			return err
		}
		recorded = held.WriteIncarnations
		return nil
	}
	applied, err := resumed.driveCapacity(ctx, resized, stopped)
	if err != nil || applied.Phase != coord.PhaseApplied {
		t.Fatalf("the resumed verb left %s (err %v), want applied", applied.Phase, err)
	}
	if recorded["node-c"] != early.incarnation || recorded["node-b"] != resumed.incarnation {
		t.Errorf("the request left with %v recorded, want node-c as %s and node-b "+
			"as %s, the processes running as it left", recorded,
			early.incarnation, resumed.incarnation)
	}

	// node-a AND node-b RESTART INTO SEAL MODE; node-c does not.
	boot("node-a", "seal", statelog.ModeSeal)
	sealing := boot("node-b", "seal", statelog.ModeSeal)
	pending, err := sealing.driveCapacity(ctx, resized, applied)
	if err != nil {
		t.Fatalf("the verb from seal mode: %v", err)
	}
	if _, open, _ := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG"); !open {
		t.Fatal("the window sealed and closed on node-c's restart from before the " +
			"request: that process was running as the request left and may hold it")
	}
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if _, missing := statelog.SealRestarts(pending, acks); !slices.ContainsFunc(missing,
		func(m string) bool { return strings.HasPrefix(m, "node-c ") }) {
		t.Errorf("the seal waits on %q, want node-c named", missing)
	}

	// AND node-c's RESTART AFTER THE REQUEST is what seals it.
	boot("node-c", "seal-2", statelog.ModeSeal)
	if _, err := sealing.driveCapacity(ctx, resized, pending); err != nil {
		t.Fatalf("the verb once node-c restarted again: %v", err)
	}
	if _, open, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG"); err != nil || open {
		t.Fatalf("the window is still open once every node restarted after the "+
			"request (open=%t, err=%v)", open, err)
	}
}

// A READ-BACK THAT ISN'T THE TARGET SENDS ONE REQUEST AND ANSWERS.
//
// The window waits at `baselined` while a request's outcome is open, and from
// maintenance mode that phase sends a request. When the broker reads back the
// old ceiling, the drive must stop after one, say what it read and what
// retires it, and leave the request for the seal: going round again sends
// seven, each a journal record for the seal, and ends in the invariant fault.
//
// Mutation: drop the refusal after the read-back and the drive sends seven
// requests and answers the fault.
func TestAReadBackThatIsNotTheTargetSendsOneRequestAndAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coordinator, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if err := coordinator.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
		t.Fatal(err)
	}
	resized := &unmovedCeiling{ceilingLog: ceilingLog{max: 1 << 32}, was: 1 << 32}
	answered, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator))
	said, told := statelog.Tell(err)
	if !told {
		t.Fatalf("a read-back short of the target answered %v, want a refusal "+
			"the operator is told", err)
	}
	for _, want := range []string{"reads back as 4294967296 bytes",
		"crewlet fleet restart <node> -mode seal", "set-capacity CREWLET_TRACKER_LOG 8589934592"} {
		if !strings.Contains(said, want) {
			t.Errorf("the refusal %q doesn't say %q", said, want)
		}
	}
	if resized.sets != 1 {
		t.Errorf("the drive sent %d requests, want one", resized.sets)
	}
	held, _, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if held.Phase != coord.PhaseBaselined || len(held.Journal) != 1 ||
		held.Journal[0].State != coord.JournalIssued ||
		held.ObservedMaxBytes != 1<<32 {
		t.Errorf("the window stands at %s with journal %+v and observed %d, want "+
			"baselined, its one request still issued, and the ceiling it read",
			held.Phase, held.Journal, held.ObservedMaxBytes)
	}
	if answered.OperationID != held.OperationID || answered.ObservedMaxBytes != 1<<32 {
		t.Errorf("the answer carries %+v, want the window as the read-back left it",
			answered)
	}
}

// unmovedCeiling is a log whose broker takes every request and moves nothing:
// its ceiling reads back as it was.
type unmovedCeiling struct {
	ceilingLog
	was uint64
}

func (l *unmovedCeiling) Stats(context.Context) (jetstream.LogStats, error) {
	return jetstream.LogStats{MaxBytes: l.was}, nil
}

// A REQUEST IS COMPLETED ONLY BY ITS OWN READ-BACK.
//
// Every request leaves with its own journal record. Running the verb twice,
// the first outcome unknown, issues two, and the second's read-back says
// nothing about the first, which may still be in flight: completing it by
// another request's value is what the journal refuses. It stays issued for
// the seal.
//
// Mutation: complete every record of the attempt the same process issued and
// the first record reads completed.
func TestARequestIsCompletedOnlyByItsOwnReadBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coordinator, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if err := coordinator.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
		t.Fatal(err)
	}
	resized := &ceilingLog{max: 1 << 32, onSet: func(uint64) error {
		return errors.New("nats: timeout")
	}}
	if _, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator)); err == nil {
		t.Fatal("a request whose outcome is unknown was reported as applied")
	}
	resized.onSet = nil
	stopped, _, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	applied, err := coordinator.driveCapacity(ctx, resized, stopped)
	if err != nil || applied.Phase != coord.PhaseApplied {
		t.Fatalf("the second run left %s (err %v), want applied", applied.Phase, err)
	}
	var states []coord.JournalState
	for _, record := range applied.Journal {
		states = append(states, record.State)
	}
	if want := []coord.JournalState{coord.JournalIssued, coord.JournalCompleted}; !slices.Equal(states, want) {
		t.Fatalf("the journal reads %v, want the first request still issued and "+
			"the second completed", states)
	}
}

// A RELEASE THAT LOST ITS RACE RELEASES THE WINDOW AS IT NOW STANDS.
//
// The delete that ends a window is conditional on the revision the drive read,
// so an exclusion landing between the verify and the release refuses it. A
// refused delete is not a release: the drive releases the window at the
// revision it moved to, and a release that landed is not asked again.
//
// Mutation: take a moved record as released and the window is left open; drop
// the early return for a released window and the store is asked to delete it a
// third time.
func TestAReleaseThatLostItsRaceReleasesTheWindowAsItNowStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}
	nodes := []string{"node-a", "node-b"}
	for _, id := range nodes {
		if err := nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode).
			handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	coordinator := nodeOn(fleet, "node-a", "maintenance", statelog.ModeMaintenance, dataNode)
	resized := &ceilingLog{max: 1 << 32}
	applied, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator))
	if err != nil || applied.Phase != coord.PhaseApplied {
		t.Fatalf("the verb from maintenance mode left %s (err %v)", applied.Phase, err)
	}
	for _, id := range nodes {
		if err := nodeOn(fleet, id, "seal", statelog.ModeSeal, dataNode).
			handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}

	// AN EXCLUSION LANDS just as the release is sent.
	operator := nodeOn(fleet, "node-b", "seal", statelog.ModeSeal, dataNode)
	raced := &racedClose{fleetStore: fleet, before: func() {
		if _, err := operator.ExcludeParticipant(ctx, applied.Stream, "node-gone",
			iam.Actor{Name: "ops-3"}); err != nil {
			t.Errorf("the exclusion did not land: %v", err)
		}
	}}
	sealing := nodeOn(raced, "node-a", "seal", statelog.ModeSeal, dataNode)
	if _, err := sealing.driveCapacity(ctx, resized, applied); err != nil {
		t.Fatalf("the verb from seal mode, with the window moved under its release: %v", err)
	}
	if held, open, err := fleet.Maintenance(ctx, applied.Stream); err != nil || open {
		t.Fatalf("the window is still open at %s (open=%t, err=%v)", held.Phase, open, err)
	}
	if raced.closes != 2 {
		t.Errorf("the store was asked to delete the window %d times, want the "+
			"refused one and the one at the revision it moved to", raced.closes)
	}
}

// WHAT HOLDS THE FLEET OUT OF SERVICE IS READ ON EVERY LOG, three-valued.
//
// A node won't start in service while any log has a window open or can't be
// read, so the answer to a closing gesture names both: an unreadable log is
// never one with no window. An abandonment that clears its window answers
// none.
//
// Mutation: drop the unread log, or read it as having no window, and the
// first half fails; answer the cleared window and the second does.
func TestTheWindowsLeftAreEveryOpenLogAndEveryUnreadOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	coordinator := nodeOn(fleet, "node-1", "boot-1", statelog.ModeMaintenance, dataNode)
	opened := openWindow(t, coordinator)

	reader := nodeOn(&blindFleet{fleetStore: fleet, readErr: errors.New("store unreachable"),
		readErrOn: "CREWLET_PAGES_LOG"}, "node-1", "boot-1", statelog.ModeMaintenance, dataNode)
	open, unread := reader.CapacityWindows(ctx)
	if len(open) != 1 || open[0].OperationID != opened.OperationID {
		t.Errorf("the open windows are %+v, want the tracker's", open)
	}
	if !slices.Equal(unread, []string{"CREWLET_PAGES_LOG"}) {
		t.Errorf("the unread logs are %v, want the pages log", unread)
	}

	cleared, err := coordinator.AbandonCapacity(ctx, opened.Stream, opened.OperationID,
		iam.Actor{Name: "ops-3"})
	if err != nil {
		t.Fatalf("abandon from opened: %v", err)
	}
	if cleared.OperationID != "" {
		t.Errorf("an abandonment that cleared its window answered %+v, want none", cleared)
	}
	if open, unread := coordinator.CapacityWindows(ctx); len(open) != 0 || len(unread) != 0 {
		t.Errorf("after the clear the fleet still has %+v open and %v unread", open, unread)
	}
}

// AN ABANDONED WINDOW CLOSES AT THE CEILING ITS SEAL FINDS.
//
// Abandoning a window past `opened` stops it trying to reach its target; it
// still crosses the seal, since a request it sent may be in flight. The verify
// after that seal must not compare against the target, which would start
// another attempt the operator gave up on: it closes with the ceiling the seal
// found as the outcome, and sends nothing more.
//
// Mutation: verify an abandoned window against its target and it stands at
// opened, attempt 2, instead of closing.
func TestAnAbandonedWindowClosesAtTheCeilingItsSealFinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}
	nodes := []string{"node-a", "node-b"}
	for _, id := range nodes {
		if err := nodeOn(fleet, id, "maintenance", statelog.ModeMaintenance, dataNode).
			handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{
			NodeID: id, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	coordinator := nodeOn(fleet, "node-a", "maintenance", statelog.ModeMaintenance, dataNode)
	resized := &ceilingLog{max: 1 << 32, onSet: func(uint64) error {
		return errors.New("nats: timeout")
	}}
	if _, err := coordinator.driveCapacity(ctx, resized, openWindow(t, coordinator)); err == nil {
		t.Fatal("a request whose outcome is unknown was reported as applied")
	}
	held, _, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	abandoned, err := coordinator.AbandonCapacity(ctx, held.Stream, held.OperationID,
		iam.Actor{Name: "ops-3"})
	if err != nil || abandoned.Phase != coord.PhaseSealing {
		t.Fatalf("the abandonment left %s (err %v), want sealing", abandoned.Phase, err)
	}

	var sealing *Engine
	for _, id := range nodes {
		sealing = nodeOn(fleet, id, "seal", statelog.ModeSeal, dataNode)
		if err := sealing.handshake(ctx, streams); err != nil {
			t.Fatal(err)
		}
	}
	resized.onSet = nil
	closed, err := sealing.driveCapacity(ctx, resized, abandoned)
	if err != nil {
		t.Fatalf("the verb from seal mode on an abandoned window: %v", err)
	}
	if left, found, err := fleet.Maintenance(ctx, held.Stream); err != nil || found {
		t.Fatalf("the abandoned window is still open at %s, attempt %d (found=%t, "+
			"err=%v), want closed at the ceiling its seal found", left.Phase,
			left.Attempt, found, err)
	}
	if closed.Phase != coord.PhaseConfirmed || closed.ObservedMaxBytes != 1<<32 {
		t.Errorf("the window closed at %s with the ceiling at %d, want confirmed "+
			"at the 4294967296 it had", closed.Phase, closed.ObservedMaxBytes)
	}
	if resized.sets != 1 {
		t.Errorf("the window sent %d requests, want only the one it abandoned", resized.sets)
	}
}

// racedClose is a coordination store that runs before as its first close is
// sent, and counts every close.
type racedClose struct {
	*fleetStore
	before func()
	closes int
}

func (r *racedClose) CloseMaintenance(ctx context.Context, stream, operationID string,
	revision uint64) error {

	r.closes++
	if r.closes == 1 && r.before != nil {
		r.before()
	}
	return r.fleetStore.CloseMaintenance(ctx, stream, operationID, revision)
}

// ceilingLog is a log a capacity window drives end to end with no broker: its
// ceiling is what the last request set, and onSet, when given, runs as each
// request leaves and may refuse it.
type ceilingLog struct {
	mu    sync.Mutex
	max   uint64
	sets  int
	onSet func(maxBytes uint64) error
}

func (l *ceilingLog) SetMaxBytes(_ context.Context, maxBytes uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sets++
	if l.onSet != nil {
		if err := l.onSet(maxBytes); err != nil {
			return err
		}
	}
	l.max = maxBytes
	return nil
}

func (l *ceilingLog) Stats(context.Context) (jetstream.LogStats, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return jetstream.LogStats{MaxBytes: l.max}, nil
}

// TestTheBarrierRefusesEveryWayAnAcknowledgementCanBeTheWrongOne: each wrong
// ack looks like a satisfied barrier and would confirm an operation whose
// request may still be outstanding.
func TestTheBarrierRefusesEveryWayAnAcknowledgementCanBeTheWrongOne(t *testing.T) {
	t.Parallel()
	op := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1", Attempt: 2,
		Participants:      []string{"node-1", "node-2"},
		WriteIncarnations: map[string]string{"node-1": "node-1:old", "node-2": "node-2:old"},
	}
	good := func(node string) coord.MaintenanceAck {
		return coord.MaintenanceAck{
			Stream: "CREWLET_TRACKER_LOG", NodeID: node, OperationID: "op-1", Attempt: 2,
			Incarnation: node + ":new", Mode: string(statelog.ModeSeal),
		}
	}
	bend := func(node string, f func(*coord.MaintenanceAck)) []coord.MaintenanceAck {
		other := good("node-2")
		mine := good(node)
		f(&mine)
		return []coord.MaintenanceAck{mine, other}
	}

	cases := []struct {
		name string
		acks []coord.MaintenanceAck
		want bool
	}{
		{"every participant restarted for this attempt",
			[]coord.MaintenanceAck{good("node-1"), good("node-2")}, true},
		{"one never acknowledged at all",
			[]coord.MaintenanceAck{good("node-2")}, false},
		{"one acknowledged the previous attempt",
			bend("node-1", func(a *coord.MaintenanceAck) { a.Attempt = 1 }), false},
		{"one acknowledged a different operation",
			bend("node-1", func(a *coord.MaintenanceAck) { a.OperationID = "op-0" }), false},
		{"one acknowledged from the mode that can still write configuration",
			bend("node-1", func(a *coord.MaintenanceAck) {
				a.Mode = string(statelog.ModeMaintenance)
			}), false},
		{"one is the same process that was baselined",
			bend("node-1", func(a *coord.MaintenanceAck) { a.Incarnation = "node-1:old" }),
			false},
		{"one acknowledged another log's window",
			bend("node-1", func(a *coord.MaintenanceAck) { a.Stream = "CREWLET_PAGES_LOG" }),
			false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			incarnations, missing := statelog.SealRestarts(op, tc.acks)
			if restarted := len(missing) == 0; restarted != tc.want {
				t.Fatalf("the barrier reports restarted=%v, want %v", restarted, tc.want)
			}
			if !tc.want {
				return
			}
			if len(incarnations) != 2 {
				t.Fatalf("the barrier held but named %d incarnations", len(incarnations))
			}
			// THE SAME EVIDENCE THE SEAL PREDICATE READS, or a retirement
			// retires a record the seal then refuses.
			out := statelog.Retire(op, statelog.BarrierEvidence{
				Incarnations: incarnations, ObservedMaxBytes: 1 << 33,
				At: time.Now().UTC(),
			})
			if held, missing := statelog.SealHolds(out, tc.acks); !held {
				t.Fatalf("the barrier held but the seal does not: %s", missing)
			}
		})
	}
}

// TestAnExcludedParticipantIsTheOnlyThingThatWaivesAnAcknowledgement.
func TestAnExcludedParticipantIsTheOnlyThingThatWaivesAnAcknowledgement(t *testing.T) {
	t.Parallel()
	op := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1", Attempt: 1,
		Participants:      []string{"node-1", "node-2"},
		WriteIncarnations: map[string]string{"node-1": "node-1:old", "node-2": "node-2:old"},
	}
	acks := []coord.MaintenanceAck{{
		Stream: "CREWLET_TRACKER_LOG", NodeID: "node-1", OperationID: "op-1", Attempt: 1,
		Incarnation: "node-1:new", Mode: string(statelog.ModeSeal),
	}}
	if _, missing := statelog.SealRestarts(op, acks); len(missing) == 0 {
		t.Fatal("the barrier held with a participant that never came back")
	}
	op.Excluded = []string{"node-2"}
	incarnations, missing := statelog.SealRestarts(op, acks)
	if len(missing) > 0 {
		t.Fatal("an operator's exclusion did not waive the acknowledgement")
	}
	if _, named := incarnations["node-2"]; named {
		t.Error("the excluded node was given an incarnation it never wrote")
	}
}

// WHO EXCLUDED A NODE AND WHO ABANDONED THE WINDOW ARE ON THE WINDOW.
//
// An exclusion is the one fact the seal takes on somebody's word, and an
// abandonment a decision the fleet carries out until the seal restart, so the
// one record every node reads names who made each, not only its opener.
// Mutation: record either gesture without its party and its half goes red;
// check the abandonment's confirmation after the update, or not at all, and
// the refused abandonment changes the window.
func TestWhoExcludedANodeAndWhoAbandonedTheWindowAreOnTheWindow(t *testing.T) {
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
		TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32,
		Phase: coord.PhaseApplied, Attempt: 1,
		Participants: []string{"node-1", "node-2"}, EnteredAt: time.Now().UTC(),
		By: "ops-3",
	}); err != nil {
		t.Fatal(err)
	}
	sre := iam.Actor{Name: "dana.sre", Kind: iam.ActorOperator,
		OperatorID: "session:0192f00d-0000-7000-8000-0000000000dd"}
	lead := iam.Actor{Name: "ana.admin", Kind: iam.ActorOperator,
		OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a"}

	op, err := e.ExcludeParticipant(ctx, "CREWLET_TRACKER_LOG", "node-2", sre)
	if err != nil {
		t.Fatalf("exclude: %v", err)
	}
	want := coord.MaintenanceParty{By: sre.Name, OperatorID: sre.OperatorID}
	if got := op.ExcludedBy["node-2"]; got != want {
		t.Errorf("node-2's exclusion is recorded as %+v, want %+v", got, want)
	}

	// A CONFIRMATION NAMING ANOTHER OPERATION ABANDONS NOTHING, and says
	// which operation is open.
	if held, err := e.AbandonCapacity(ctx, "CREWLET_TRACKER_LOG", "op-0", lead); err == nil {
		t.Fatalf("an abandonment confirming op-0 ran against op-1: %+v", held)
	} else if mismatch := (*ConfirmMismatchError)(nil); !errors.As(err, &mismatch) ||
		mismatch.Open != "op-1" {
		t.Fatalf("a confirmation naming another operation was refused as %v, want "+
			"the mismatch naming op-1", err)
	}
	if held, _, _ := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG"); held.Phase != coord.PhaseApplied ||
		held.AbandonedBy.By != "" {
		t.Fatalf("a refused abandonment changed the window: %+v", held)
	}

	op, err = e.AbandonCapacity(ctx, "CREWLET_TRACKER_LOG", "op-1", lead)
	if err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if op.Phase != coord.PhaseSealing {
		t.Fatalf("an applied window abandoned into %s, want sealing — the "+
			"record would not be there to carry who abandoned it", op.Phase)
	}
	if want := (coord.MaintenanceParty{By: lead.Name, OperatorID: lead.OperatorID}); op.AbandonedBy != want {
		t.Errorf("the abandonment is recorded as %+v, want %+v", op.AbandonedBy, want)
	}
	// AND THE EXCLUSION SURVIVES IT: a later gesture on the window keeps
	// whose word waived node-2's acknowledgement.
	if got := op.ExcludedBy["node-2"]; got.By != sre.Name {
		t.Errorf("the abandon lost the exclusion's author: %+v", op.ExcludedBy)
	}

	// AND THE RETENTION REPORT SAYS IT, which is the banner `crewlet
	// retention status` leads with while the window holds the fleet.
	r := onDutysClock(&retention{fleet: fleet, state: runsLogs(&stateLog{},
		&runningLog{domain: worklet.Domain{}, spec: worklet.Domain{}.Stream()})})
	row := onlyWindow(t, r.openMaintenance(ctx, readWindows(ctx, r.fleet)))
	if row.AbandonedBy != op.AbandonedBy {
		t.Errorf("the report names %+v as having abandoned the window, want %+v",
			row.AbandonedBy, op.AbandonedBy)
	}
	// AND WHY IT IS BLOCKED IN WORDS, beside the code, since every screen
	// shows the words. Mutation: leave the report's sentence unset and this
	// fails.
	if want := statelog.BlockedDetail(op, nil, nil); want == "" || row.BlockedDetail != want {
		t.Errorf("the report says the window is blocked as %q, want %q",
			row.BlockedDetail, want)
	}
}

// THE REPORT AT OPENED SAYS WHAT THE BASELINE WAITS ON.
//
// `crewlet retention status` and the dashboard's banner say who a window waits
// on. At opened no node has written an acknowledgement bound to it, so the
// report names the participants with no restart recorded and the admissions;
// past it, the seal's acknowledgements and no admission, since no step reads
// one there.
//
// Mutation: count bound acknowledgements at opened, or drop the admissions,
// and the opened half fails; keep the admissions past opened and the
// baselined half does.
func TestTheReportAtOpenedSaysWhatTheBaselineWaitsOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	window := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "capacity:now",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseOpened, Attempt: 1,
		Participants: []string{"node-1", "node-2", "node-3"},
		EnteredAt:    time.Now().UTC(),
	}
	op, _, err := fleet.OpenMaintenance(ctx, window)
	if err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutMaintenanceAck(ctx, coord.MaintenanceAck{
		Stream: "CREWLET_TRACKER_LOG", NodeID: "node-1", OperationID: "capacity:before", Attempt: 2,
		Incarnation: "node-1:2", Mode: string(statelog.ModeMaintenance),
	}); err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutAdmission(ctx, coord.Admission{
		NodeID: "node-3", Incarnation: "node-3:1",
	}); err != nil {
		t.Fatal(err)
	}
	r := onDutysClock(&retention{fleet: fleet, state: runsLogs(&stateLog{},
		&runningLog{domain: worklet.Domain{}, spec: worklet.Domain{}.Stream()})})

	row := onlyWindow(t, r.openMaintenance(ctx, readWindows(ctx, r.fleet)))
	if !slices.Equal(row.ParticipantsMissing, []string{"node-2", "node-3"}) {
		t.Errorf("at opened the report waits on %v, want node-2 and node-3, the "+
			"nodes with no restart recorded", row.ParticipantsMissing)
	}
	if !slices.Equal(row.AdmissionsBlocking, []string{"node-3"}) {
		t.Errorf("at opened the report names admissions %v, want node-3's",
			row.AdmissionsBlocking)
	}

	op.Phase = coord.PhaseBaselined
	op.WriteIncarnations = map[string]string{"node-1": "node-1:2",
		"node-2": "node-2:1", "node-3": "node-3:1"}
	if err := fleet.UpdateMaintenance(ctx, op); err != nil {
		t.Fatal(err)
	}
	row = onlyWindow(t, r.openMaintenance(ctx, readWindows(ctx, r.fleet)))
	if !slices.Equal(row.ParticipantsMissing, []string{"node-1", "node-2", "node-3"}) {
		t.Errorf("past opened the report waits on %v, want every node the seal "+
			"has no acknowledgement from", row.ParticipantsMissing)
	}
	if len(row.AdmissionsBlocking) != 0 {
		t.Errorf("past opened the report names admissions %v, which no step reads",
			row.AdmissionsBlocking)
	}
}

// PAST `opened` THE REPORT WAITS ON WHO THE SEAL WAITS ON: an acknowledgement
// of the attempt counts only as the seal would take it, so a node restarted
// into maintenance mode, or still the process recorded as the request left, is
// outstanding.
//
// Mutation: count every acknowledgement of the attempt and node-1 and node-2
// drop out of the list.
func TestTheReportPastOpenedWaitsOnWhoTheSealWaitsOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	op, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "capacity:now",
		TargetMaxBytes: 1 << 33, Phase: coord.PhaseApplied, Attempt: 1,
		Participants: []string{"node-1", "node-2", "node-3", "node-4"},
		WriteIncarnations: map[string]string{"node-1": "node-1:1", "node-2": "node-2:1",
			"node-3": "node-3:1", "node-4": "node-4:1"},
		EnteredAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ack := range []coord.MaintenanceAck{
		// node-1 restarted into maintenance mode after the window opened.
		{NodeID: "node-1", Incarnation: "node-1:2", Mode: string(statelog.ModeMaintenance)},
		// node-2 is the process recorded as the request left.
		{NodeID: "node-2", Incarnation: "node-2:1", Mode: string(statelog.ModeSeal)},
		// node-3 restarted into seal mode after the request.
		{NodeID: "node-3", Incarnation: "node-3:2", Mode: string(statelog.ModeSeal)},
	} {
		ack.Stream, ack.OperationID, ack.Attempt = op.Stream, op.OperationID, op.Attempt
		if err := fleet.PutMaintenanceAck(ctx, ack); err != nil {
			t.Fatal(err)
		}
	}
	r := onDutysClock(&retention{fleet: fleet, state: runsLogs(&stateLog{},
		&runningLog{domain: worklet.Domain{}, spec: worklet.Domain{}.Stream()})})
	row := onlyWindow(t, r.openMaintenance(ctx, readWindows(ctx, r.fleet)))
	if want := []string{"node-1", "node-2", "node-4"}; !slices.Equal(row.ParticipantsMissing, want) {
		t.Errorf("the report waits on %v, want %v: the nodes the seal still waits on",
			row.ParticipantsMissing, want)
	}

	// ONCE IT HAS SEALED IT WAITS ON NOBODY BUT ITS OPERATOR, whatever the
	// nodes have written since: the verify and the release read no
	// acknowledgement, and the seal's rule would name a node restarted after
	// it (here into maintenance mode, as a refused boot is told to) that
	// nothing waits on.
	// Mutation: judge every phase past opened by the seal's rule and these
	// fail.
	for _, phase := range []coord.MaintenancePhase{coord.PhaseSealed, coord.PhaseConfirmed} {
		held, _, err := fleet.Maintenance(ctx, op.Stream)
		if err != nil {
			t.Fatal(err)
		}
		held.Phase = phase
		if err := fleet.UpdateMaintenance(ctx, held); err != nil {
			t.Fatal(err)
		}
		row := onlyWindow(t, r.openMaintenance(ctx, readWindows(ctx, r.fleet)))
		if len(row.ParticipantsMissing) != 0 {
			t.Errorf("a window at %s waits on %v, want nobody: nothing after the "+
				"seal waits on a node", phase, row.ParticipantsMissing)
		}
	}
}

// THE REPORT NAMES EVERY OPEN WINDOW, the oldest first, each with what it
// waits on, since a window is per log and two can be open at once.
//
// Mutation: report the oldest window alone and the pages log's is missing.
func TestTheReportNamesEveryOpenWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	now := time.Now().UTC()
	for _, w := range []struct {
		stream  string
		opened  time.Time
		waiting string
	}{
		{"CREWLET_PAGES_LOG", now, "node-2"},
		{"CREWLET_TRACKER_LOG", now.Add(-time.Hour), "node-1"},
	} {
		if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
			Stream: w.stream, OperationID: "capacity:" + w.stream,
			TargetMaxBytes: 1 << 33, Phase: coord.PhaseOpened, Attempt: 1,
			Participants: []string{"node-1", "node-2"}, EnteredAt: w.opened,
		}); err != nil {
			t.Fatal(err)
		}
		other := "node-1"
		if w.waiting == "node-1" {
			other = "node-2"
		}
		if err := fleet.PutMaintenanceAck(ctx, coord.MaintenanceAck{
			Stream: w.stream, NodeID: other, Incarnation: other + ":2",
			Mode: string(statelog.ModeMaintenance),
		}); err != nil {
			t.Fatal(err)
		}
	}
	r := onDutysClock(&retention{fleet: fleet, state: runsLogs(&stateLog{},
		&runningLog{domain: worklet.Domain{}, spec: worklet.Domain{}.Stream()},
		&runningLog{domain: doclet.Domain{}, spec: doclet.Domain{}.Stream()})})
	rows := r.openMaintenance(ctx, readWindows(ctx, r.fleet))
	var got []string
	for _, row := range rows {
		got = append(got, row.Stream+" waits on "+strings.Join(row.ParticipantsMissing, ","))
	}
	want := []string{"CREWLET_TRACKER_LOG waits on node-1", "CREWLET_PAGES_LOG waits on node-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("the report reads %q, want %q: every open window, the oldest first",
			got, want)
	}
}

// onlyWindow is the one window a report names, failing the case when it names
// another number.
func onlyWindow(t *testing.T, rows []statelog.MaintenanceReport) statelog.MaintenanceReport {
	t.Helper()
	if len(rows) != 1 {
		t.Fatalf("the report names %d windows, want the one open: %+v", len(rows), rows)
	}
	return rows[0]
}

// toldRefusal is err's told sentence ([statelog.Told]) as an error, failing the
// case where err tells nothing or names its package: the retention routes
// answer the sentence alone, so an untold refusal is answered as a fault with
// its remedy only in this node's log, and `engine:` is no word for a person.
func toldRefusal(t *testing.T, err error) error {
	t.Helper()
	said, told := statelog.Tell(err)
	if !told {
		t.Fatalf("%v tells its operator nothing, so the route answers it as a fault", err)
	}
	if strings.Contains(said, "engine:") || strings.Contains(said, "statelog:") {
		t.Errorf("it tells %q, carrying the package it was written in", said)
	}
	return errors.New(said)
}

// TestABaselineOfNothingIsRefusedRatherThanRecorded: the record names each
// participant's process as the request left, and an empty one shows nobody
// reached the first restart. So the window sends nothing until it can name
// every participant's process, and never says the seal could pass on a node
// that never came back: it takes only a later boot's acknowledgement.
func TestABaselineOfNothingIsRefusedRatherThanRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	op := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1", Attempt: 1,
		Participants: []string{"node-1", "node-2"},
	}

	_, _, refusal := e.capacityIncarnations(ctx, op, fleetNow{})
	if refusal == nil {
		t.Fatal("a participant with no restart recorded was recorded at nothing, " +
			"so a request would leave with no process named for it")
	}
	err := toldRefusal(t, refusal)
	if !strings.Contains(err.Error(), "node-2") {
		t.Errorf("the refusal does not name who has not restarted: %v", err)
	}
	// THE COMMAND IT NAMES IS ONE THE HARNESS RUNS (no `--exclude`), for this
	// window's stream and node, in a sentence that reads right for one node.
	// It says no restart is RECORDED: a node that restarted but couldn't
	// write its acknowledgement is the same refusal.
	// Mutation: break any of them and this fails.
	for _, want := range []string{
		"no restart into a maintenance mode is recorded for \"node-2\"",
		"`crewlet retention maintenance exclude -stream CREWLET_TRACKER_LOG " +
			"-node node-2 -confirm node-2`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "--exclude") || strings.Contains(err.Error(), "these nodes") {
		t.Errorf("the refusal names a flag the harness lacks or reads wrong for one node: %v", err)
	}
	if strings.Contains(err.Error(), "never came back") {
		t.Errorf("the refusal gives a reason the seal can't produce: %v", err)
	}

	// EITHER an acknowledgement or an exclusion resolves it — and nothing
	// else does.
	if err := fleet.PutMaintenanceAck(ctx, coord.MaintenanceAck{
		Stream: "CREWLET_TRACKER_LOG", NodeID: "node-2", OperationID: "op-1", Attempt: 1,
		Incarnation: "node-2:boot-9", Mode: string(statelog.ModeMaintenance),
	}); err != nil {
		t.Fatal(err)
	}
	incarnations, participants, err := e.capacityIncarnations(ctx, op, fleetNow{})
	if err != nil {
		t.Fatalf("capacityIncarnations: %v", err)
	}
	if incarnations["node-2"] != "node-2:boot-9" {
		t.Errorf("the baseline is %q rather than what node-2 acknowledged as",
			incarnations["node-2"])
	}
	// THIS NODE'S OWN IDENTITY IS NOT READ BACK FROM THE STORE: it is the
	// coordinator, it has not written an ack, and it knows what it is.
	if incarnations["node-1"] != e.incarnation {
		t.Errorf("the coordinator baselined itself as %q", incarnations["node-1"])
	}
	if len(participants) != 2 {
		t.Errorf("participants = %v", participants)
	}
}

// TestEveryMachineThatCouldHoldARequestMustAcknowledge: the participants are
// whose PROCESS could hold an outstanding request (every node with a position,
// every presence holder, and this node), not the retention counted set, whose
// position pins the trim: a node evicted from it can still run a publisher.
func TestEveryMachineThatCouldHoldARequestMustAcknowledge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-coordinator", statelog.ModeMaintenance)
	backend := coordmem.New()
	e.backends.Coord = backend

	if err := fleet.PutPositions(ctx, coord.NodePositions{
		NodeID: "node-with-a-position", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("node-holding-a-lease"),
		coord.AcquireOptions{Owner: "node-holding-a-lease:boot-1", TTL: time.Minute,
			Preferred: "node-holding-a-lease"}); err != nil {
		t.Fatal(err)
	}

	taking, err := e.capacityParticipants(ctx)
	if err != nil {
		t.Fatalf("capacityParticipants: %v", err)
	}
	got := taking.participants
	want := []string{"node-coordinator", "node-holding-a-lease", "node-with-a-position"}
	if len(got) != len(want) {
		t.Fatalf("participants = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("participants = %v, want %v", got, want)
		}
	}
}

// A NODE THAT CAME UP WHILE THE WINDOW WAITED TAKES PART IN IT, and one the
// window recorded stays in it.
//
// A window waits at `opened` as long as an admission or a missing
// acknowledgement holds it, so participants are read again at the baseline and
// joined with those recorded at the open: a broker member that came up
// meanwhile could hold the request, and a recorded node is not dropped for
// going quiet.
//
// Mutation: baseline over the recorded set alone and the first refusal goes
// missing; over the set read now alone and the second does.
func TestANodeThatCameUpWhileTheWindowWaitedTakesPart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	streams := []string{"CREWLET_TRACKER_LOG"}
	fleet := coordmem.NewFleet()
	coordinator := nodeOn(fleet, "node-1", "boot-1", statelog.ModeMaintenance, dataNode)
	op := openWindow(t, coordinator)
	if !slices.Equal(op.Participants, []string{"node-1"}) {
		t.Fatalf("participants = %v, want node-1 alone", op.Participants)
	}

	// NODE-7 COMES UP while the window waits, a data node publishing its
	// position.
	if err := fleet.PutPositions(ctx, coord.NodePositions{
		NodeID: "node-7", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op); err == nil ||
		!strings.Contains(err.Error(), "node-7") {
		t.Fatalf("the window baselined without node-7, which came up while it "+
			"waited (err %v)", err)
	}
	late := nodeOn(fleet, "node-7", "boot-1", statelog.ModeMaintenance, dataNode)
	if err := late.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	next, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if err != nil {
		t.Fatalf("the window still refuses with node-7 acknowledged: %v", err)
	}
	if !slices.Contains(next.Participants, "node-7") ||
		next.WriteIncarnations["node-7"] != late.incarnation {
		t.Errorf("node-7 is not baselined as the process it acknowledged as: "+
			"participants %v, incarnations %v", next.Participants, next.WriteIncarnations)
	}

	// AND A NODE THE WINDOW RECORDED IS NOT DROPPED for being nowhere now.
	recorded := coord.MaintenanceOperation{
		Stream: "CREWLET_PAGES_LOG", OperationID: "op-2", TargetMaxBytes: 1 << 33,
		Phase: coord.PhaseOpened, Attempt: 1, Participants: []string{"node-1", "node-9"},
		EnteredAt: time.Now().UTC(), By: "ops-3",
	}
	held, _, err := fleet.OpenMaintenance(ctx, recorded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, held); err == nil ||
		!strings.Contains(err.Error(), "node-9") {
		t.Fatalf("the window dropped node-9, which it recorded at the open and "+
			"nobody has shown stopped (err %v)", err)
	}
}

// TestAnUnreadablePositionRegisterRefusesRatherThanShrinkingTheSet: a
// participant set read from a store that failed is a set with nodes silently
// missing, and every one of them is a machine that may be publishing.
func TestAnUnreadablePositionRegisterRefusesRatherThanShrinkingTheSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	e.backends.Fleet = &blindFleet{fleetStore: fleet, positionsErr: errors.New("store unreachable")}

	if _, err := e.capacityParticipants(ctx); err == nil {
		t.Fatal("the participant set was formed from a register that could not " +
			"be read — every node missing from it may be publishing")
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

// AN UNREADABLE PRESENCE LISTING REFUSES RATHER THAN SHRINKING THE SET, for the
// register's reason: every presence it could not read names a node that may be
// publishing the estate's records, or a broker member holding a request.
func TestAnUnreadablePresenceListingRefusesRatherThanShrinkingTheSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, _ := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	e.backends.Coord = blindPresence{Backend: coordmem.New()}
	if _, err := e.capacityParticipants(ctx); err == nil {
		t.Fatal("the participant set was formed without the presence leases it " +
			"could not list — every node missing from it may be publishing")
	}
}

// AN ADMISSION WHOSE PROCESS ISN'T RUNNING STOPS THE WINDOW'S FIRST REQUEST,
// and the refusal names the way past it and the way out.
//
// node-9 holds an admission and nobody holds its presence: a process that
// stopped without giving it back. The window opens (it has sent nothing, and
// it records the operator's way past) and refuses its FIRST REQUEST, naming
// the node, the restart, the exclusion, and the abandonment, since an open
// window refuses every boot in service while it waits.
//
// Mutation: drop the admission check from the baseline and this goes red;
// check it without the window's exclusions and
// TestAnExcludedNodesAdmissionNoLongerStopsTheWindow does.
func TestAnAdmissionStopsTheWindowsFirstRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if err := fleet.PutAdmission(ctx, coord.Admission{
		NodeID: "node-9", Incarnation: "node-9:boot-1", At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	op := openWindow(t, e)
	_, refusal := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if refusal == nil {
		t.Fatal("the window baselined while a node held an admission")
	}
	err := toldRefusal(t, refusal)
	// THE COMMANDS IT NAMES ARE ONES THE HARNESS RUNS, for this window's stream
	// and this node, and the sentence reads right for one node.
	for _, want := range []string{
		`"node-9" holds an admission`, "-mode maintenance",
		"`crewlet retention maintenance exclude -stream CREWLET_TRACKER_LOG " +
			"-node node-9 -confirm node-9`",
		"`crewlet retention maintenance abandon -stream CREWLET_TRACKER_LOG " +
			"-confirm " + op.OperationID + "`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "these nodes") || strings.Contains(err.Error(), " hold an") {
		t.Errorf("the refusal reads wrong for one node: %v", err)
	}
	held, found, err := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
	if err != nil || !found {
		t.Fatalf("the window is gone (found %t, err %v)", found, err)
	}
	if held.Phase != coord.PhaseOpened || len(held.Journal) != 0 ||
		len(held.WriteIncarnations) != 0 {
		t.Fatalf("the window moved past opened, so a request may be on its way, "+
			"while a node is admitted: %+v", held)
	}
}

// stuckClose is a coordination store that cannot close a window.
type stuckClose struct{ *fleetStore }

func (stuckClose) CloseMaintenance(context.Context, string, string, uint64) error {
	return errors.New("store unreachable")
}

// A SERVING NODE'S ADMISSION LEAVES NO WINDOW BEHIND.
//
// node-9 runs in service: it holds an admission and its process holds the
// node's presence. A window left open over it would refuse every node
// restarting in service and send it into maintenance mode, so the window is
// closed again as soon as it opens and the verb refused, as also when nobody
// can read the admissions. A close that does not land leaves the window, and
// the refusal says how to close it.
//
// Mutation: keep the window whatever the presence says, and the first row
// fails; keep it when the admissions can't be read, and the second does.
func TestAServingNodesAdmissionLeavesNoWindowBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		blind       bool
		stuck       bool
		wantWindow  bool
		wantRefusal []string
	}{
		{name: "the node is running",
			wantRefusal: []string{`"node-9" is running and holds an admission`,
				"no window was opened", "-mode maintenance"}},
		{name: "nobody can read the admissions", blind: true,
			wantRefusal: []string{"couldn't tell", "no window was opened"}},
		{name: "the window can't be closed again", stuck: true, wantWindow: true,
			wantRefusal: []string{"still open",
				"`crewlet retention maintenance abandon -stream CREWLET_TRACKER_LOG -confirm "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
			backend := coordmem.New()
			e.backends.Coord = backend
			if tc.blind {
				e.backends.Fleet = &blindFleet{fleetStore: fleet,
					admissionsErr: errors.New("store unreachable")}
			}
			if tc.stuck {
				e.backends.Fleet = stuckClose{fleetStore: fleet}
			}
			serving := nodeOn(fleet, "node-9", "boot-1", statelog.ModeNormal, dataNode)
			if err := serving.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("node-9"),
				coord.AcquireOptions{Owner: "node-9:boot-1", TTL: time.Minute}); err != nil {
				t.Fatal(err)
			}

			op, err := e.openCapacity(ctx, CapacityRequest{
				Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
			}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
			if err == nil {
				t.Fatalf("a window opened over a node that may be publishing: %+v", op)
			}
			said := toldRefusal(t, err)
			for _, want := range tc.wantRefusal {
				if !strings.Contains(said.Error(), want) {
					t.Errorf("the refusal does not say %q: %v", want, err)
				}
			}
			_, found, readErr := fleet.Maintenance(ctx, "CREWLET_TRACKER_LOG")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if found != tc.wantWindow {
				t.Errorf("a window stands after the refusal: %t, want %t", found, tc.wantWindow)
			}
			if (op.OperationID != "") != tc.wantWindow {
				t.Errorf("the refusal carries operation %+v, want one only while a "+
					"window stands", op)
			}
			// THE SERVING NODE'S NEXT BOOT IN SERVICE IS ADMITTED, as it
			// was before the window: nothing was left to refuse it.
			if !tc.wantWindow {
				again := nodeOn(fleet, "node-9", "boot-2", statelog.ModeNormal, dataNode)
				if err := again.handshake(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
					t.Errorf("a boot in service was refused after the window "+
						"was closed again: %v", err)
				}
			}
		})
	}
}

// A NODE RUNNING AT THE BASELINE IS NAMED AS RUNNING, WITH THE WAY OUT.
//
// The window opened with nothing holding it, and node-9 then admitted itself
// and took its presence before it read the window: the one order the open
// cannot see. The baseline reads it as a process that may be publishing,
// sends nothing, and names the restart and the abandonment that closes the
// window, since the window refuses every boot in service while it stands.
func TestANodeRunningAtTheBaselineIsNamedWithTheWayOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	backend := coordmem.New()
	e.backends.Coord = backend
	op := openWindow(t, e)
	if err := fleet.PutAdmission(ctx, coord.Admission{
		NodeID: "node-9", Incarnation: "node-9:boot-1", At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("node-9"),
		coord.AcquireOptions{Owner: "node-9:boot-1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	_, refusal := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if refusal == nil {
		t.Fatal("the window baselined over a running node's admission")
	}
	err := toldRefusal(t, refusal)
	for _, want := range []string{
		`"node-9" is running and holds an admission, so it may be publishing`,
		"Nothing has been sent", "refuses every node that starts in service",
		"`crewlet retention maintenance abandon -stream CREWLET_TRACKER_LOG -confirm " +
			op.OperationID + "`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "exclude") {
		t.Errorf("the refusal offers to exclude a node that is running: %v", err)
	}
}

// WHERE A NODE IS SAYS WHAT ITS ADMISSION MEANS TO A WINDOW: made by a process
// that runs, it may be a publisher's; by one before a node that is coming back,
// or has, whether it is shows once that has started; and by one that ended, it
// waits for the operator. A node that can't run its engine isn't coming back,
// so that a window can still open over it.
//
// AND THE WINDOW WITHDRAWS NONE: which of two processes is the later is for the
// node itself to say, and the later one may publish.
//
// Mutation: judge by the presence alone; take a failing node for one that comes
// back; or withdraw the admission where another process holds the presence.
func TestAnAdmissionIsJudgedByWhereItsNodeIs(t *testing.T) {
	t.Parallel()
	says := func(process string, reason coord.AwayReason, state coord.AwayState) []coord.NodeAway {
		n := isAway("node-a", state)
		n.Boot, n.Reason = "node-a:"+process, reason
		return []coord.NodeAway{n}
	}
	lapsed := says("1", coord.AwayDrain, coord.AwayDrained)
	lapsed[0].Until = clockHere().DeadlineIn(-time.Hour)
	const runs, returns, ended = "runs", "returns", "ended"
	for name, tc := range map[string]struct {
		holds string
		away  []coord.NodeAway
		want  string
	}{
		"its process is at work":                      {holds: "node-a:1", want: runs},
		"its process was drained":                     {away: says("1", coord.AwayDrain, coord.AwayDrained), want: runs},
		"its process is being stopped":                {away: says("1", coord.AwayStop, coord.AwayDraining), want: runs},
		"its process drains to restart":               {away: says("1", coord.AwayRestart, coord.AwayDraining), want: returns},
		"its process has stopped to restart":          {away: says("1", coord.AwayRestart, coord.AwayGone), want: returns},
		"the next one starts":                         {away: says("2", coord.AwayStart, coord.AwayStarting), want: returns},
		"the next one starts, the old lease standing": {holds: "node-a:1", away: says("2", coord.AwayStart, coord.AwayStarting), want: returns},
		"the next one is about to take work":          {holds: "node-a:1", away: says("2", coord.AwayStart, coord.AwayJoining), want: returns},
		"the next one is at work":                     {holds: "node-a:2", want: returns},
		"the next one can't run its engine":           {away: says("2", coord.AwayRestart, coord.AwayFailed), want: ended},
		"nothing names its node":                      {want: ended},
		"its entry lapsed":                            {away: lapsed, want: ended},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := recordsAway(t.Context(), t, tc.away...), coordmem.New()
			if tc.holds != "" {
				holdsPresence(t, leases, "node-a", tc.holds)
			}
			made := coord.Admission{NodeID: "node-a", Incarnation: "node-a:1"}
			if err := fleet.PutAdmission(t.Context(), made); err != nil {
				t.Fatal(err)
			}
			e := nodeOn(fleet, "node-b", "1", statelog.ModeMaintenance, dataNode)
			e.backends.Coord = leases
			got, err := e.judgeAdmissions(t.Context(), coord.MaintenanceOperation{Stream: "CREWLET_TRACKER_LOG"})
			node := []string{"node-a"}
			want := map[string]admissionStanding{runs: {running: node}, returns: {returning: node}, ended: {silent: node}}[tc.want]
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("the window reads %+v (%v), want %+v", got, err, want)
			}
			if held, _, err := heldAdmission(t.Context(), fleet, "node-a"); held.Incarnation != made.Incarnation {
				t.Errorf("node-a holds %+v (%v) once a window has looked, want its process's still, %+v", held, err, made)
			}
		})
	}
}

// NO WINDOW OPENS OVER A NODE THAT CRASHED AND CAME STRAIGHT BACK: it has admitted
// itself, and publishes, while its presence still names the process before it.
// The verb is refused with the node to wait for, its admission stands, and the
// window is closed again. A window that such a node slips under sends nothing.
//
// Mutation: let a window open, or its first request leave, over a node on its
// way back.
func TestNoWindowOpensOverANodeThatCameStraightBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet, leases := coordmem.NewFleet(), coordmem.New()
	streams := []string{"CREWLET_TRACKER_LOG"}
	coordinator := nodeOn(fleet, "node-b", "1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = leases

	// OPENED WITH NOTHING IN ITS WAY, which node-a's admission then lands under.
	slipped := openWindow(t, coordinator)
	if err := fleet.PutAdmission(ctx, coord.Admission{NodeID: "node-a", Incarnation: "node-a:2"}); err != nil {
		t.Fatal(err)
	}
	holdsPresence(t, leases, "node-a", "node-a:1")
	back := isAway("node-a", coord.AwayStarting)
	back.Boot, back.Reason = "node-a:2", coord.AwayStart
	writesAway(ctx, t, fleet, back)
	resized := &ceilingLog{max: 1 << 32}
	_, err := coordinator.advanceCapacity(ctx, resized, slipped)
	said := toldRefusal(t, err).Error()
	if !strings.Contains(said, `"node-a" holds an admission and is restarting, or has just restarted, so whether it `+
		"may be publishing shows once it has started: run this again then") || strings.Contains(said, "exclude") || resized.sets != 0 {
		t.Errorf("its first request left (%d sent), or was refused with %q, want node-a to be waited for", resized.sets, said)
	}
	if _, err := coordinator.AbandonCapacity(ctx, slipped.Stream, slipped.OperationID, signingJane); err != nil {
		t.Fatal(err)
	}

	op, err := coordinator.openCapacity(ctx, CapacityRequest{Stream: streams[0], TargetMaxBytes: 1 << 33, By: "ops-3"},
		jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err == nil {
		t.Fatalf("a window opened over a node that may be publishing: %+v", op)
	}
	said = toldRefusal(t, err).Error()
	if !strings.Contains(said, `"node-a" holds an admission and is restarting, or has just restarted. So no window was opened`) ||
		!strings.Contains(said, "Run this again once it has started") {
		t.Errorf("the verb was refused with %q, want node-a to be waited for", said)
	}
	if _, open, err := fleet.Maintenance(ctx, streams[0]); err != nil || open {
		t.Errorf("the refused verb left its window open: %v (%v)", open, err)
	}
	if held, _, err := heldAdmission(ctx, fleet, "node-a"); held.Incarnation != "node-a:2" {
		t.Errorf("node-a holds %+v (%v), want its own admission", held, err)
	}
}

// slipFleet is a coordination store a node admits itself through at the worst
// moment there is: after the coordinator could have read the admissions and
// before its window's record lands, so the node finds no window and starts.
type slipFleet struct {
	*fleetStore
	slip coord.Admission
}

func (f *slipFleet) OpenMaintenance(ctx context.Context, op coord.MaintenanceOperation) (
	coord.MaintenanceOperation, bool, error) {

	if err := f.fleetStore.PutAdmission(ctx, f.slip); err != nil {
		return coord.MaintenanceOperation{}, false, err
	}
	return f.fleetStore.OpenMaintenance(ctx, op)
}

// A NODE ADMITTED JUST BEFORE THE WINDOW EXISTED IS SEEN BY ITS FIRST REQUEST.
//
// A node admitting itself between the coordinator's read of the admissions and
// its write of the window sees no window and starts publishing, so the
// admissions are read again after the window's record lands, as the handshake
// needs.
func TestAnAdmissionWrittenBeforeTheWindowLandedIsSeen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	e.backends.Fleet = &slipFleet{fleetStore: fleet, slip: coord.Admission{
		NodeID: "node-9", Incarnation: "node-9:boot-1", At: time.Now().UTC(),
	}}

	op := openWindow(t, e)
	if _, err := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op); err == nil ||
		!strings.Contains(err.Error(), "node-9") {
		t.Fatalf("the window baselined over a node that admitted itself just "+
			"before the window landed, and is publishing (err %v)", err)
	}
}

// stuckAdmissions is a coordination store that cannot withdraw an admission.
type stuckAdmissions struct{ *fleetStore }

func (stuckAdmissions) ForgetAdmission(context.Context, string, string) error {
	return errors.New("store unreachable")
}

// AN EXCLUDED NODE'S ADMISSION STOPS COUNTING EVEN WHERE IT COULD NOT BE
// WITHDRAWN. The exclusion is the operator's word that the process is
// stopped, recorded on the window where its first request reads it: counting
// the key a store blip left would refuse the node it was told is gone. The key
// left behind is said in the log, never swallowed.
//
// Process-wide logging, so not parallel. Mutation: swallow the withdrawal's
// failure and the log half fails.
func TestAnExcludedNodesAdmissionNoLongerStopsTheWindow(t *testing.T) {
	logs := captureEngineLogs(t)
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if err := fleet.PutAdmission(ctx, coord.Admission{
		NodeID: "node-9", Incarnation: "node-9:boot-1", At: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	e.backends.Fleet = stuckAdmissions{fleetStore: fleet}
	op := openWindow(t, e)
	excluded, err := e.ExcludeParticipant(ctx, op.Stream, "node-9", iam.Actor{Name: "dana.sre"})
	if err != nil {
		t.Fatalf("the exclusion was refused: %v", err)
	}
	if _, found, _ := heldAdmission(ctx, fleet, "node-9"); !found {
		t.Fatal("the premise failed: node-9's admission was withdrawn")
	}
	if lines := logs.about("excluded_admission_not_withdrawn", "node", "node-9"); len(lines) != 1 {
		t.Errorf("excluded_admission_not_withdrawn = %v: an exclusion that left "+
			"the node's admission has to say so", lines)
	}
	if _, err := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, excluded); err != nil {
		t.Fatalf("an excluded node's admission still stops the window: %v", err)
	}
}

// A DEAD NODE'S ADMISSION IS WITHDRAWN BY EXCLUDING IT.
//
// node-a crashed holding its admission and will never boot again, so nothing
// retires its claim for it. The window opens (an exclusion is a gesture on an
// open window) and stops before its first request, and the exclusion, the
// operator's word recorded with their name, withdraws the admission and waives
// the node's acknowledgement together.
func TestADeadNodesAdmissionIsWithdrawnByExcludingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	streams := []string{"CREWLET_TRACKER_LOG"}

	crashed := nodeOn(fleet, "node-a", "crashed", statelog.ModeNormal, dataNode)
	if err := crashed.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	// A DATA NODE PUBLISHES ITS POSITION, which is what makes it a
	// participant whose acknowledgement the window waits for.
	if err := fleet.PutPositions(ctx, coord.NodePositions{
		NodeID: "node-a", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{},
	}); err != nil {
		t.Fatal(err)
	}
	coordinator := nodeOn(fleet, "node-b", "boot-1", statelog.ModeMaintenance, dataNode)
	if err := coordinator.handshake(ctx, streams); err != nil {
		t.Fatal(err)
	}
	op := openWindow(t, coordinator)
	if !slices.Contains(op.Participants, "node-a") {
		t.Fatalf("participants = %v, want node-a among them", op.Participants)
	}
	if _, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op); err == nil {
		t.Fatal("the window baselined over a dead node's admission")
	}

	sre := iam.Actor{Name: "dana.sre", OperatorID: "session:0192f00d-0000-7000-8000-0000000000dd"}
	excluded, err := coordinator.ExcludeParticipant(ctx, op.Stream, "node-a", sre)
	if err != nil {
		t.Fatalf("the exclusion was refused: %v", err)
	}
	if party := excluded.ExcludedBy["node-a"]; party.By != sre.Name {
		t.Errorf("the window records node-a as excluded by %+v, want %s", party, sre.Name)
	}
	if _, found, err := heldAdmission(ctx, fleet, "node-a"); err != nil || found {
		t.Fatalf("node-a's admission outlived its exclusion (found %t, err %v)", found, err)
	}
	next, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, excluded)
	if err != nil {
		t.Fatalf("the window still refuses with node-a excluded: %v", err)
	}
	if next.Phase != coord.PhaseApplied {
		t.Errorf("the window stands at %s, want its request applied", next.Phase)
	}
	if _, baselined := next.WriteIncarnations["node-a"]; baselined {
		t.Errorf("an excluded node was baselined: %+v", next.WriteIncarnations)
	}
}

// A TARGET THE LOG ALREADY HOLDS MORE THAN IS REFUSED BEFORE THE WINDOW OPENS.
//
// A resize is decided against the log's usage, the reason it runs with nothing
// publishing: a target under it reaches, after three restarts, a log refusing
// every append. Lowering a ceiling is a real gesture (a log created larger
// than its budget allows), so the line is at the usage and nowhere else.
func TestATargetTheLogAlreadyExceedsIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	current := jetstream.LogStats{Bytes: 5 << 30, MaxBytes: 8 << 30}
	for _, target := range []uint64{4 << 30, 5 << 30} {
		_, err := e.openCapacity(ctx, CapacityRequest{
			Stream: "CREWLET_PAGES_LOG", TargetMaxBytes: target, By: "ops-3",
		}, current, unstatedRoom)
		if err == nil {
			t.Fatalf("a %d-byte target on a log holding %d bytes was accepted",
				target, current.Bytes)
		}
		if !strings.Contains(err.Error(), "holds 5368709120 bytes") {
			t.Errorf("the refusal does not say what the log holds: %v", err)
		}
		if op, found, _ := fleet.Maintenance(ctx, "CREWLET_PAGES_LOG"); found {
			t.Fatalf("a window was opened anyway: %+v", op)
		}
	}

	// LOWERING PAST THE USAGE IS NOT LOWERING PAST THE CEILING: a target
	// under the old ceiling and above what the log holds is the gesture
	// that reclaims a reservation.
	op, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_PAGES_LOG", TargetMaxBytes: 6 << 30, By: "ops-3",
		OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a",
	}, current, unstatedRoom)
	if err != nil {
		t.Fatalf("a target above the usage and under the ceiling was refused: %v", err)
	}
	if op.OriginalMaxBytes != current.MaxBytes {
		t.Errorf("the window recorded an original ceiling of %d, want %d",
			op.OriginalMaxBytes, current.MaxBytes)
	}
	// WHO OPENED IT, and through what: the one record of who restarts the
	// fleet three times tells the author's own gesture from their token's.
	if op.By != "ops-3" || op.OperatorID != "pat:0192f00d-0000-7000-8000-00000000000a" {
		t.Errorf("the window records %q through %q, want ops-3 through the "+
			"token it was opened with", op.By, op.OperatorID)
	}
}

// A TARGET ONLY THE GATE RESERVE IS ABOVE THE USAGE IS A FULL LOG TOO.
//
// On a log that claims identity, ordinary writes are refused at the target
// less its gate reserve, so the usage is measured against that line; a log
// keeping no reserve, against its whole ceiling. The target the refusal names
// is exact: it opens, and a byte less does not. Every registered log is asked,
// each on the side its claim puts it.
func TestATargetOnlyTheGateReserveClearsIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	current := jetstream.LogStats{Bytes: 15 << 30, MaxBytes: 32 << 30}
	const target = 16 << 30 // a sixteenth of it is the reserve: 15 GiB left

	open := func(stream string, target uint64) error {
		e, _ := capacityFixture(t, "node-1", statelog.ModeMaintenance)
		_, err := e.openCapacity(ctx, CapacityRequest{
			Stream: stream, TargetMaxBytes: target, By: "ops-3",
		}, current, unstatedRoom)
		return err
	}
	reserved := 0
	for _, domain := range registeredDomains() {
		stream := domain.Stream().Name
		reservation, field, _ := capacityBounds(stream)
		if !domain.ClaimsIdentity() {
			// A LOG THAT KEEPS NO RESERVE is measured against its whole
			// ceiling, which clears what it holds.
			if reservation.Kept {
				t.Errorf("%s claims no identity and keeps a gate reserve", stream)
			}
			if err := open(stream, target); err != nil {
				t.Errorf("%s keeps no reserve, and a target above what it holds "+
					"was refused: %v", stream, err)
			}
			continue
		}
		reserved++
		if ordinary := reservation.Ordinary(target); !reservation.Kept ||
			ordinary > current.Bytes {
			t.Fatalf("%s holds its ordinary writes to %d of a %d-byte target, so a "+
				"log holding %d bytes is not the case this asks about", stream,
				ordinary, uint64(target), current.Bytes)
		}
		err := open(stream, target)
		if err == nil {
			t.Fatalf("a %d-byte target on %s, holding %d bytes, was accepted — "+
				"its ordinary writes are held to %d and would all be refused",
				uint64(target), stream, current.Bytes,
				reservation.Ordinary(target))
		}
		least := smallestTargetAbove(current.Bytes, reservation, uint64(field.Floor))
		for _, want := range []string{
			fmt.Sprintf("holds %d bytes", current.Bytes),
			fmt.Sprintf("ordinary writes are held to %d", reservation.Ordinary(target)),
			fmt.Sprintf("at least %d bytes", least),
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal on %s does not say %q: %v", stream, want, err)
			}
		}
		if err := open(stream, least); err != nil {
			t.Errorf("the target the refusal named, %d, was refused on %s: %v",
				least, stream, err)
		}
		if err := open(stream, least-1); err == nil {
			t.Errorf("a byte under the target the refusal named was accepted on "+
				"%s, so the number it tells an operator to type is not the "+
				"least that works", stream)
		}
	}
	if reserved < 9 {
		t.Fatalf("%d registered log(s) keep a gate reserve, want at least the "+
			"tracker's, the knowledge base's, the identity estate's, the "+
			"artifacts log's, the artifact datastore's, the assistant's, chat's, "+
			"the executor log's and the code log's", reserved)
	}
}

// A TARGET UNDER A LOG'S FLOOR IS REFUSED, AND ITS FLOOR IS ITS FIELD'S.
//
// Tier A refuses an explicit ceiling below its field's floor, and the verb
// must too, at each log's own floor (not one gibibyte for all: the identity
// estate's and usage log's go to 64 MiB). The expected floor is read from Tier
// A's own validation, not the register the verb reads, so the two cannot agree
// by sharing a mistake.
func TestATargetUnderTheFloorIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	current := jetstream.LogStats{Bytes: 1 << 20, MaxBytes: 4 << 30}
	keys := streamKeys(t)
	for _, domain := range registeredDomains() {
		stream := domain.Stream().Name
		_, field, known := capacityBounds(stream)
		if !known {
			t.Fatalf("%s is registered and the capacity verb reads no bounds for it", stream)
		}
		floor := tierAFloor(t, keys, field.Field, field.Bytes)
		e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
		_, err := e.openCapacity(ctx, CapacityRequest{
			Stream: stream, TargetMaxBytes: uint64(floor) - 1, By: "ops-3",
		}, current, unstatedRoom)
		if err == nil {
			t.Fatalf("a target a byte under the floor was accepted on %s", stream)
		}
		for _, want := range []string{fmt.Sprintf("at least %d bytes", floor), field.Field} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal on %s does not say %q: %v", stream, want, err)
			}
		}
		if op, found, _ := fleet.Maintenance(ctx, stream); found {
			t.Fatalf("a window was opened anyway on %s: %+v", stream, op)
		}
		e, _ = capacityFixture(t, "node-1", statelog.ModeMaintenance)
		if _, err := e.openCapacity(ctx, CapacityRequest{
			Stream: stream, TargetMaxBytes: uint64(floor), By: "ops-3",
		}, current, unstatedRoom); err != nil {
			t.Errorf("a target at %s's floor of %d was refused: %v", stream, floor, err)
		}
	}
}

// tierAFloor is the smallest value Tier A's own validation accepts for the
// stream field named field — found by asking it, not by reading a constant —
// bisected below accepted, a value it takes (the one an unset field derives,
// which [TestEveryRegisteredDomainIsSizedFromTierA] holds it to taking).
func tierAFloor(t *testing.T, keys map[string][]int, field string, accepted int64) int64 {
	t.Helper()
	index, found := keys[strings.TrimPrefix(field, "stream.")]
	if !found {
		t.Fatalf("%s is not a Tier A stream key", field)
	}
	accepts := func(v int64) bool {
		boot := testBootstrap(t)
		boot.Stream.StoreDir = t.TempDir()
		reflect.ValueOf(&boot.Stream).Elem().FieldByIndex(index).SetInt(v)
		return boot.Validate() == nil
	}
	// BISECTED between a byte, which no field accepts, and a value this
	// one does.
	low, high := int64(1), accepted
	if accepts(low) || !accepts(high) {
		t.Fatalf("%s accepts %v at 1 byte and %v at %d, so it has no floor "+
			"between them", field, accepts(low), accepts(high), high)
	}
	for high-low > 1 {
		mid := low + (high-low)/2
		if accepts(mid) {
			high = mid
		} else {
			low = mid
		}
	}
	return high
}

// unstatedRoom is a broker that states no limit this node can read, which
// holds no target back.
var unstatedRoom = jetstream.StorageBudget{Limit: -1, Source: jetstream.BudgetUnstated}

// A RAISE THE BROKER CANNOT RESERVE IS REFUSED BEFORE THE WINDOW OPENS.
//
// The broker refuses it at apply, and a failed apply is an unknown only the
// seal retires, costing the fleet restarts and attempts to learn a number the
// node can read up front. So the room is decided with the usage, and only
// where it is stated.
func TestARaiseTheBrokerCannotReserveIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	current := jetstream.LogStats{Bytes: 1 << 30, MaxBytes: 4 << 30}
	room := jetstream.StorageBudget{Limit: 10 << 30, Committed: 8 << 30,
		Source: jetstream.BudgetServerStore}

	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	_, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_PAGES_LOG", TargetMaxBytes: 6<<30 + 1, By: "ops-3",
	}, current, room)
	if err == nil {
		t.Fatal("a raise one byte past what the broker has left was accepted")
	}
	for _, want := range []string{
		"reserves 2147483649 more", "the broker has 2147483648 left",
		"at most 6442450944 bytes",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if op, found, _ := fleet.Maintenance(ctx, "CREWLET_PAGES_LOG"); found {
		t.Fatalf("a window was opened anyway: %+v", op)
	}

	for name, tc := range map[string]struct {
		target uint64
		room   jetstream.StorageBudget
	}{
		"a raise of exactly what is left": {6 << 30, room},
		// UNSTATED HOLDS NOTHING BACK: a limit this node cannot read is
		// the broker's to apply, not a guess to refuse on.
		"a raise against an unstated limit": {64 << 30, unstatedRoom},
		// LOWERING RESERVES NOTHING, so a spent broker does not refuse it:
		// it is how a log gives a reservation back.
		"a lowering on a spent broker": {2 << 30, jetstream.StorageBudget{
			Limit: 8 << 30, Committed: 8 << 30, Source: jetstream.BudgetServerStore}},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := capacityFixture(t, "node-1", statelog.ModeMaintenance)
			if _, err := e.openCapacity(ctx, CapacityRequest{
				Stream: "CREWLET_PAGES_LOG", TargetMaxBytes: tc.target, By: "ops-3",
			}, current, tc.room); err != nil {
				t.Fatalf("a %d-byte target was refused: %v", tc.target, err)
			}
		})
	}
}

// TestAnOpenOperationIsResumedAtItsOwnTargetAndNeverRetargeted: the verify
// compares against the target, so one moved mid-window makes an unapplied
// request indistinguishable from a changed mind.
func TestAnOpenOperationIsResumedAtItsOwnTargetAndNeverRetargeted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1",
		TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32,
		Phase: coord.PhaseApplied, Attempt: 1,
		Participants: []string{"node-1"}, EnteredAt: time.Now().UTC(), By: "ops-3",
	}); err != nil {
		t.Fatal(err)
	}

	held, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-4",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err != nil {
		t.Fatalf("the same target did not resume the open operation: %v", err)
	}
	if held.OperationID != "op-1" || held.Phase != coord.PhaseApplied {
		t.Fatalf("the resume did not return the open operation: %+v", held)
	}

	_, err = e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 34, By: "ops-4",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err == nil {
		t.Fatal("an open operation was retargeted, which makes a later " +
			"mismatch unreadable")
	}
	if !strings.Contains(err.Error(), "already open") {
		t.Errorf("the refusal does not say an operation holds the stream: %v", err)
	}
}

// TestAnUnknownCreateRetriesWithTheSameIdRatherThanOpeningASecondWindow: an
// unknown create may still be outstanding, so a fresh id could open a SECOND
// window on the stream, and the loser of that race is an exclusion nobody can
// find.
func TestAnUnknownCreateRetriesWithTheSameIdRatherThanOpeningASecondWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	flaky := &blindFleet{fleetStore: fleet, openFailures: 2}
	e.backends.Fleet = flaky

	op, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err != nil {
		t.Fatalf("openCapacity: %v", err)
	}
	if len(flaky.openedIDs) != 3 {
		t.Fatalf("the create was attempted %d times, want 3", len(flaky.openedIDs))
	}
	for _, id := range flaky.openedIDs {
		if id != op.OperationID {
			t.Fatalf("a retry minted a fresh id (%s vs %s) — the first create "+
				"may still be outstanding, so this opens a second window on "+
				"one stream", id, op.OperationID)
		}
	}
}

// TestAnUnknownCreateThatNeverResolvesRefusesRatherThanReportingNoWindow.
func TestAnUnknownCreateThatNeverResolvesRefusesRatherThanReportingNoWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	e.backends.Fleet = &blindFleet{fleetStore: fleet, openFailures: 99}

	_, err := e.openCapacity(ctx, CapacityRequest{
		Stream: "CREWLET_TRACKER_LOG", TargetMaxBytes: 1 << 33, By: "ops-3",
	}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	if err == nil {
		t.Fatal("a create whose outcome was never established reported success")
	}
	if !strings.Contains(err.Error(), "may already be excluded") {
		t.Errorf("the refusal does not say the fleet may already be excluded: %v", err)
	}
	if want := "`crewlet retention maintenance status -stream CREWLET_TRACKER_LOG`"; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal doesn't name the status read as the harness takes it, %s: %v",
			want, err)
	}
}

// TestOnlyAPeerAtALaterGenerationHasReanchoredTheStream: ONE DEFINITION, as the
// permission check counts these and the refusal names them; disagreeing, a
// reanchor would refuse naming nobody, or permit while naming someone.
func TestOnlyAPeerAtALaterGenerationHasReanchoredTheStream(t *testing.T) {
	t.Parallel()
	rows := []coord.NodePositions{
		{NodeID: "self", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 900},
		}},
		// A PEER STILL AT THIS NODE'S GENERATION is on the stream this
		// node's rows came from, however much it applied, and is the
		// most-caught-up rule's to weigh, never a refusal: counted here,
		// every peer on a lost stream would refuse every reanchor.
		{NodeID: "on-the-lost-stream", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 3, AppliedThrough: 900},
		}},
		{NodeID: "behind-a-reanchor", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 2, AppliedThrough: 900},
		}},
		// A PEER THAT HAS ALREADY RE-ANCHORED this stream holds the fleet's
		// history in that generation, whatever it has applied since.
		{NodeID: "already-reanchored", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 12},
		}},
		{NodeID: "reanchored-onto-an-empty-log", Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: 4, AppliedThrough: 0},
		}},
		{NodeID: "runs-another-domain", Domains: map[string]coord.DomainPosition{
			"usage": {Generation: 9, AppliedThrough: 900},
		}},
	}
	got, _ := reanchoredPeers(rows, "tracker", pastRows{own: 3}, nil, "self", nil)
	want := []string{"already-reanchored", "reanchored-onto-an-empty-log"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("re-anchored peers = %v, want exactly %v: this node is not its own "+
			"peer, a peer at this node's generation or an earlier one has not "+
			"re-anchored the stream, and one at a LATER generation has — a second "+
			"independent reanchor would keep a different prefix under the same "+
			"number", got, want)
	}
}

// ON A LOG BUILT AGAIN THE NUMBERS START AGAIN. A peer at 1 of the new stream is past rows
// that stood at 3 of the old one, and so is one whose opener the log holds. A node that
// came up on the new stream with no rows re-anchored nothing, and one at 1 of the old
// stream isn't past them either. An evicted peer counts as neither.
//
// Mutations: compare the new stream's numbers with the rows' own; count a node at 0; take
// a peer on the old stream for one on the new; leave out who only opened; count an evicted.
func TestOnALogBuiltAgainAnyOfItsNumbersIsPastTheRows(t *testing.T) {
	t.Parallel()
	old := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	anew := old.Add(time.Hour)
	row := func(node string, gen uint32, stream time.Time) coord.NodePositions {
		return coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: gen, StreamCreatedAt: stream}}}
	}
	rows := []coord.NodePositions{row("self", 3, old), row("on-the-new", 1, anew), row("fresh", 0, anew),
		row("below-on-the-old", 1, old), row("above-on-the-old", 4, old), row("evicted", 1, anew)}
	openers := map[uint32]string{1: "opened-alone", 2: "self", 3: "evicted"}
	past := pastOf(3, old, anew)
	if past.after() != 0 {
		t.Errorf("its openers are read after %d, want all of them", past.after())
	}
	got, further := reanchoredPeers(rows, "tracker", past, openers, "self", map[string]bool{"evicted": true})
	if want := []string{"on-the-new", "opened-alone"}; !slices.Equal(got, want) {
		t.Errorf("over a rebuilt log the peers past these rows are %v, want %v", got, want)
	}
	if want := []statelog.FurtherPeer{{Node: "above-on-the-old"}}; !slices.Equal(further, want) {
		t.Errorf("further on the deleted log are %v, want %v", further, want)
	}
	if same := pastOf(3, old, old); same.after() != 3 || same.passed(rows[1].Domains["tracker"]) {
		t.Errorf("over the stream the rows came from a peer at 1 is past rows at 3, or its openers read after %d", same.after())
	}
	// FROM ROWS ON THE NEW STREAM a higher number of the deleted one is past nothing.
	// Mutation: compare the numbers whatever the stream.
	got, further = reanchoredPeers(append(rows, row("later-on-the-new", 2, anew)), "tracker", pastOf(1, anew, anew), nil, "self", nil)
	if want := []string{"later-on-the-new"}; !slices.Equal(got, want) || len(further) != 0 {
		t.Errorf("past rows at 1 of the new stream are %v, want %v", got, want)
	}
}

// OF TWO DELETED STREAMS THE LATER ONE'S ROWS ARE FURTHER, whatever their numbers, which
// start again on each; and whichever of two nodes asks, both name the same one, or each
// would send an operator to the other. At 0 a node re-anchored nothing. The furthest is
// named first, and one whose next number is none above the rows' own says so.
//
// Mutations: compare the numbers across the streams; let 0 on the later stream be further;
// name them in node order; leave the level out.
func TestOfTwoDeletedLogsTheRowsOfTheLaterAreFurther(t *testing.T) {
	t.Parallel()
	first := time.Date(2031, 4, 1, 0, 0, 0, 0, time.UTC)
	second, third, live := first.Add(24*time.Hour), first.Add(48*time.Hour), first.Add(72*time.Hour)
	type rows struct {
		gen uint32
		of  time.Time
	}
	row := func(node string, r rows) coord.NodePositions {
		return coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			"tracker": {Generation: r.gen, StreamCreatedAt: r.of}}}
	}
	ask := func(self string, own rows, all ...coord.NodePositions) []statelog.FurtherPeer {
		passed, further := reanchoredPeers(all, "tracker", pastOf(own.gen, own.of, live), nil, self, nil)
		if len(passed) != 0 {
			t.Errorf("asked on %s, %v re-anchored the live log, want nobody", self, passed)
		}
		return further
	}
	for name, tc := range map[string]struct {
		a, b  rows
		level bool // of whichever is further, as the other reads it
		none  bool
	}{
		"b higher on the earlier": {a: rows{1, second}, b: rows{3, first}, level: true},
		"b level on the earlier":  {a: rows{3, second}, b: rows{3, first}},
		"b lower on the same":     {a: rows{2, first}, b: rows{1, first}},
		"b at 0 of the later":     {a: rows{1, first}, b: rows{0, second}},
		"b at 0 of the earlier":   {a: rows{1, second}, b: rows{0, first}},
		"b states no stream":      {a: rows{2, first}, b: rows{1, time.Time{}}},
		"both at 0":               {a: rows{0, second}, b: rows{0, first}, none: true},
	} {
		both := []coord.NodePositions{row("a", tc.a), row("b", tc.b)}
		if got := ask("a", tc.a, both...); len(got) != 0 {
			t.Errorf("%s: a is sent to %v, want a's rows to go on", name, got)
		}
		want := []statelog.FurtherPeer{{Node: "a", Level: tc.level}}
		if tc.none {
			want = nil
		}
		if got := ask("b", tc.b, both...); !slices.Equal(got, want) {
			t.Errorf("%s: b is sent to %v, want %v", name, got, want)
		}
	}
	got := ask("self", rows{2, first}, row("a", rows{5, first}), row("b", rows{1, third}), row("c", rows{4, second}),
		row("d", rows{2, third}))
	want := []statelog.FurtherPeer{{Node: "d"}, {Node: "b", Level: true}, {Node: "c"}, {Node: "a"}}
	if !slices.Equal(got, want) {
		t.Errorf("of four further peers it names %v, want the furthest first: %v", got, want)
	}
}

// fleetStore is an alias so blindFleet can embed the memory fleet without the
// field name shadowing [coord.Fleet]'s own Fleet method.
type fleetStore = coordmem.Fleet

// blindFleet fails specific reads, so the paths that must not read a failure
// as an absence are reachable.
type blindFleet struct {
	*fleetStore
	readErr error
	// readErrOn narrows readErr to one log's window, where it is set.
	readErrOn     string
	positionsErr  error
	admissionsErr error
	acksErr       error
	openFailures  int
	openedIDs     []string
}

func (b *blindFleet) Maintenance(ctx context.Context, stream string) (
	coord.MaintenanceOperation, bool, error) {

	if b.readErr != nil && (b.readErrOn == "" || b.readErrOn == stream) {
		return coord.MaintenanceOperation{}, false, b.readErr
	}
	return b.fleetStore.Maintenance(ctx, stream)
}

func (b *blindFleet) Admissions(ctx context.Context) ([]coord.Admission, error) {
	if b.admissionsErr != nil {
		return nil, b.admissionsErr
	}
	return b.fleetStore.Admissions(ctx)
}

func (b *blindFleet) MaintenanceAcks(ctx context.Context, stream string) (
	[]coord.MaintenanceAck, error) {

	if b.acksErr != nil {
		return nil, b.acksErr
	}
	return b.fleetStore.MaintenanceAcks(ctx, stream)
}

func (b *blindFleet) Positions(ctx context.Context) ([]coord.NodePositions, error) {
	if b.positionsErr != nil {
		return nil, b.positionsErr
	}
	return b.fleetStore.Positions(ctx)
}

func (b *blindFleet) OpenMaintenance(ctx context.Context, op coord.MaintenanceOperation) (
	coord.MaintenanceOperation, bool, error) {

	b.openedIDs = append(b.openedIDs, op.OperationID)
	if b.openFailures > 0 {
		b.openFailures--
		return coord.MaintenanceOperation{}, false, errors.New("store unreachable")
	}
	return b.fleetStore.OpenMaintenance(ctx, op)
}

// budgetHost is a broker that answers the two capacity questions and nothing
// else. The provisioning half of [domainHost] is unreachable here by
// construction (a refusal creates nothing), so those stubs panic, which stops
// a later change quietly depending on one.
//
// The embedded [queue.EventQueue] is deliberately NIL: it lets this sit in the
// engine's own Queue slot, where [Engine.capacityHost] reads its broker, so
// these cases take production's path rather than a field a test set. Every
// verb it contributes panics on the nil interface, as the stubs below do.
type budgetHost struct {
	queue.EventQueue
	room jetstream.StorageBudget
	err  error
}

func (h budgetHost) GrowthBudget(context.Context, int) (jetstream.StorageBudget, error) {
	return h.room, h.err
}

func (h budgetHost) StreamBudget(context.Context) (jetstream.StorageBudget, error) {
	return h.room, h.err
}

func (budgetHost) Clustered() jsprovision.Clustered { return false }

func (budgetHost) DomainStreamCeiling(context.Context, string) (int64, bool, error) {
	panic("a capacity refusal must not read a stream's ceiling")
}

func (budgetHost) EnsureDomainStream(context.Context, jetstream.DomainStream) error {
	panic("a capacity refusal must not provision anything")
}

func (budgetHost) DomainLog(context.Context, string) (*jetstream.DomainLog, error) {
	panic("a capacity refusal must not open a log")
}

func (budgetHost) DomainConsumer(context.Context, string, string, uint64) (*jetstream.DomainConsumer, error) {
	panic("a capacity refusal must not open a consumer")
}

// capacityNode is an engine holding ONE domain and a broker that answers about
// capacity and nothing else. Every refusal below runs before the first broker
// call on the log: the target's shape is decided before the exclusion opens,
// and that ordering is the point.
func capacityNode(t *testing.T, host budgetHost) (*Engine, *coordmem.Fleet, string) {
	t.Helper()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	domain := worklet.Domain{}
	e.backends.Queue = host
	s := &stateLog{volume: t.TempDir()}
	runsLogs(s, &runningLog{domain: domain, spec: domain.Stream()})
	e.core.Store(&core{log: s})
	return e, fleet, domain.Stream().Name
}

// A TARGET PAST int64 IS THE UNBOUNDED SETTING WEARING A LARGE NUMBER.
//
// A stream's ceiling is an int64 on the wire, so a larger target wraps
// NEGATIVE, JetStream's "unbounded": the stream a target of zero gives, which
// the verb refuses by name.
func TestACapacityTargetPastInt64IsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet, stream := capacityNode(t, budgetHost{room: unstatedRoom})

	_, err := e.SetCapacity(ctx, CapacityRequest{
		Stream: stream, TargetMaxBytes: math.MaxUint64, By: "ops-3"})
	if err == nil {
		t.Fatal("a target past int64 was accepted, which sets the log " +
			"unbounded while reporting a ceiling of eighteen exabytes")
	}
	if !strings.Contains(err.Error(), "unbounded") {
		t.Errorf("the refusal does not say what the number would actually "+
			"do:\n%v", err)
	}
	if _, found, ferr := fleet.Maintenance(ctx, stream); ferr != nil || found {
		t.Errorf("an operation was opened anyway (found=%t, err=%v): the "+
			"exclusion is the expensive half and it is taken after this check",
			found, ferr)
	}
}

// A REFUSED CONFIGURATION REQUEST IS NOT AN UNKNOWN ONE.
//
// A transport error may have landed, so its outcome is unknown and the
// operation stays open. A broker that checked the ceiling against its limit
// and declined wrote nothing, and its numbers are readable, so the refusal
// says what went wrong and that the seal will tell nothing more. The journal
// record stays `issued` either way, which is why this half too says to
// abandon.
func TestARefusedCeilingIsReportedAsARefusalAndNotAsAnUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, _, stream := capacityNode(t, budgetHost{room: jetstream.StorageBudget{
		Limit: 8 << 30, Committed: 7 << 30, Source: jetstream.BudgetServerStore}})
	op := coord.MaintenanceOperation{Stream: stream, OperationID: "capacity:open",
		TargetMaxBytes: 7 << 30}

	// THE SHAPE [jetstream.DomainLog.SetMaxBytes] PRODUCES, which names
	// the sentinel over the broker's own numberless answer.
	refused := e.applyFailure(ctx, op, fmt.Errorf("jetstream: set %q's ceiling "+
		"to %d: %w: %w", stream, op.TargetMaxBytes, jetstream.ErrInsufficientStorage,
		&natsjs.APIError{ErrorCode: 10047, Code: 500,
			Description: "insufficient storage resources available"}))
	if strings.Contains(refused.Error(), "the outcome is unknown") {
		t.Errorf("a refusal the broker answered is reported as a request that "+
			"may still be in flight:\n%v", refused)
	}
	// THE NUMBERS THE BROKER COMPARED, read at the refusal: what is left,
	// what is already reserved, the limit, and the field that sets it.
	for _, needle := range []string{
		"the broker refused", "abandon",
		strconv.FormatInt(1<<30, 10), // left to reserve
		strconv.FormatInt(7<<30, 10), // already reserved
		strconv.FormatInt(8<<30, 10), // the limit
		"stream.store_max_bytes",     // the lever
		// AND THE ABANDONMENT AS THE HARNESS TAKES IT, its confirmation
		// included: without -confirm the node refuses it as written.
		"`crewlet retention maintenance abandon -stream " + stream +
			" -confirm capacity:open`",
	} {
		if !strings.Contains(refused.Error(), needle) {
			t.Errorf("the refusal does not mention %q:\n%v", needle, refused)
		}
	}

	// AND THE OTHER HALF STAYS AN UNKNOWN. A transport error says
	// nothing about whether the request landed, and the barrier is what
	// resolves that.
	lost := e.applyFailure(ctx, op, errors.New("nats: timeout"))
	if !strings.Contains(lost.Error(), "the outcome is unknown") {
		t.Errorf("a lost request is reported as something other than an "+
			"unknown, which is the one thing the journal record is for:\n%v", lost)
	}
	if strings.Contains(lost.Error(), "the broker refused") {
		t.Errorf("a lost request is reported as a refusal:\n%v", lost)
	}
}

// AND A NODE THAT CANNOT READ THE ROOM STILL REPORTS THE REFUSAL.
//
// The clause is context, not the finding: the broker already said it refused,
// and an unreadable budget must not turn that answer back into an unknown the
// fleet has to seal to retire. An external broker whose account states no
// limit is the same case — "the limit is -1" is not a sentence.
func TestARefusalWithNoReadableRoomIsStillARefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, host := range map[string]budgetHost{
		"a budget that cannot be read":  {err: errors.New("no responders")},
		"a broker that states no limit": {room: unstatedRoom},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, stream := capacityNode(t, host)
			err := e.applyFailure(ctx, coord.MaintenanceOperation{
				Stream: stream, TargetMaxBytes: 7 << 30},
				fmt.Errorf("%w: refused", jetstream.ErrInsufficientStorage))
			if strings.Contains(err.Error(), "the outcome is unknown") {
				t.Errorf("a refusal became an unknown because the clause "+
					"beside it could not be built:\n%v", err)
			}
			if !strings.Contains(err.Error(), "the broker refused") {
				t.Errorf("the refusal is no longer named:\n%v", err)
			}
		})
	}
}

// WHO TAKES PART IN A CAPACITY SEAL IS DECIDED BY THE ESTATE AND BY THE
// BROKER, asked apart. The seal proves every broker process restarted and
// every publisher was admitted, so a live node takes part when it holds the
// estate (every data node, whatever its broker), when its broker is a member
// (it queues requests), or when its presence doesn't say its broker or roles,
// since leaving out a possible member or publisher could pass a seal. A
// dataless leaf or external-cluster client does neither.
func TestWhoTakesPartInACapacitySealIsTheEstateAndTheBrokerMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-coordinator", statelog.ModeMaintenance)
	backend := coordmem.New()
	e.backends.Coord = backend
	for id, meta := range map[string]map[string]any{
		"data-member":      {"roles": []string{"data", "seats"}, "broker": "member"},
		"data-client":      {"roles": []string{"data"}, "broker": "client"},
		"data-client-idle": {"roles": []string{"data"}, "broker": "client"},
		"dataless-member":  {"roles": []string{"seats"}, "broker": "member"},
		"an-older-build":   {"roles": []string{"seats"}},
		"a-newer-kind":     {"roles": []string{"seats"}, "broker": "observer"},
		"stateless-leaf":   {"roles": []string{"seats"}, "broker": "leaf"},
		"stateless-client": {"roles": []string{"seats"}, "broker": "client"},
		"estate-on-a-leaf": {"roles": []string{"data"}, "broker": "leaf"},
		"unreadable-roles": {"roles": "every one", "broker": "client"},
	} {
		if _, _, err := backend.TryAcquire(ctx, coord.NodeResource(id), coord.AcquireOptions{
			Owner: id + ":boot-1", TTL: time.Minute, Meta: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}
	taking, err := e.capacityParticipants(ctx)
	if err != nil {
		t.Fatalf("capacityParticipants: %v", err)
	}
	got := taking.participants
	want := []string{"a-newer-kind", "an-older-build", "data-client", "data-client-idle",
		"data-member", "dataless-member", "estate-on-a-leaf", "node-coordinator",
		"unreadable-roles"}
	if !slices.Equal(got, want) {
		t.Fatalf("participants = %v, want %v", got, want)
	}

	// AND A NODE THAT HOLDS NO DATA ADMITS NOTHING, whatever its broker: it
	// publishes to no state log, and an admission it wrote would be a
	// publisher a capacity operation waited on for ever.
	for _, broker := range []placement.BrokerKind{placement.BrokerLeaf, placement.BrokerMember} {
		stateless, _ := capacityFixture(t, "agent-1", statelog.ModeNormal)
		stateless.backends.Fleet = fleet
		stateless.profile = placement.NodeProfile{
			ID: "agent-1", Roles: placement.Roles(placement.RoleSeats), Broker: broker,
		}
		if err := stateless.admit(ctx, []string{"CREWLET_TRACKER_LOG"}); err != nil {
			t.Fatalf("admit: %v", err)
		}
	}
	admissions, err := fleet.Admissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(admissions) != 0 {
		t.Fatalf("a node that publishes to no state log recorded %+v", admissions)
	}
}

// TestADatalessMemberMustAcknowledgeASeal: a broker member that holds no data
// is a participant, and restarted into seal mode it acknowledges, so the seal
// holds once it has, and not before.
//
// Tier A refuses such a member in this node's configuration, but
// [Engine.capacityParticipants] reads OTHER nodes' presences, and one
// advertising it cannot be ruled out. Left out, its broker could hold a queued
// resize past the seal; named but unable to acknowledge, it wedges every seal.
// ITS PARTICIPATION IS FOUND FROM WHAT A SEAL-MODE NODE LEAVES BEHIND, never a
// lease the case writes: with no position or admission, the presence its seat
// host renews in every mode is the one record, so each node boots that host as
// the engine does, behind its claim gate.
func TestADatalessMemberMustAcknowledgeASeal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coordinator, fleet := capacityFixture(t, "data-a", statelog.ModeSeal)
	backend := coordmem.New()
	coordinator.backends.Coord = backend
	profiles := map[string]placement.NodeProfile{
		"data-a": {ID: "data-a", Roles: placement.Roles(placement.RoleData, placement.RoleSeats),
			Broker: placement.BrokerMember},
		"broker-1": {ID: "broker-1", Roles: placement.Roles(placement.RoleSeats),
			Broker: placement.BrokerMember},
		"agent-1": {ID: "agent-1", Roles: placement.Roles(placement.RoleSeats),
			Broker: placement.BrokerLeaf},
	}
	coordinator.profile = profiles["data-a"]
	nodes := map[string]*Engine{"data-a": coordinator}
	for _, id := range []string{"broker-1", "agent-1"} {
		node, _ := capacityFixture(t, id, statelog.ModeSeal)
		node.backends.Fleet = fleet
		node.profile = profiles[id]
		nodes[id] = node
	}
	for id, node := range nodes {
		if held := bootSeatHost(t, node, backend); len(held) != 0 {
			t.Fatalf("%s booted into seal mode holding %v", id, held)
		}
	}
	taking, err := coordinator.capacityParticipants(ctx)
	if err != nil {
		t.Fatalf("capacityParticipants: %v", err)
	}
	participants := taking.participants
	if want := []string{"broker-1", "data-a"}; !slices.Equal(participants, want) {
		t.Fatalf("participants = %v, want %v: a member that holds no data holds "+
			"queued requests all the same, and a leaf holds none", participants, want)
	}
	op := coord.MaintenanceOperation{
		Stream: "CREWLET_TRACKER_LOG", OperationID: "op-1", TargetMaxBytes: 1 << 33,
		Phase: coord.PhaseBaselined, Attempt: 1, Participants: participants,
		WriteIncarnations: map[string]string{"data-a": "data-a:old", "broker-1": "broker-1:old"},
		EnteredAt:         time.Now().UTC(), By: "ops-3",
	}
	if _, _, err := fleet.OpenMaintenance(ctx, op); err != nil {
		t.Fatal(err)
	}

	// EVERY NODE RESTARTS INTO SEAL MODE, each acknowledging as its own
	// profile says it must — the leaf included, which must write nothing.
	coordinator.acknowledge(ctx, []string{op.Stream})
	acks, err := fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	if _, missing := statelog.SealRestarts(op, acks); len(missing) == 0 {
		t.Fatal("the seal held before the dataless member restarted into seal mode")
	}
	for _, id := range []string{"broker-1", "agent-1"} {
		nodes[id].acknowledge(ctx, []string{op.Stream})
	}
	acks, err = fleet.MaintenanceAcks(ctx, "CREWLET_TRACKER_LOG")
	if err != nil {
		t.Fatal(err)
	}
	for _, ack := range acks {
		if ack.NodeID == "agent-1" {
			t.Errorf("a leaf that holds no data acknowledged: its broker queues " +
				"nothing and it is no participant, so the record is noise at best")
		}
	}
	incarnations, missing := statelog.SealRestarts(op, acks)
	if len(missing) > 0 {
		t.Fatalf("the seal does not hold with every participant restarted into "+
			"seal mode: the dataless member never acknowledged (acks: %+v)", acks)
	}
	if incarnations["broker-1"] != "broker-1:boot-1" {
		t.Errorf("the dataless member's evidence is %q, want the incarnation it "+
			"restarted as", incarnations["broker-1"])
	}
}

// bootSeatHost runs a node's seat host as the engine builds it — its profile
// advertised, behind the engine's own claim gate — over a company of two
// seats, and reports what the first sweep claimed. What it leaves in the lease
// store is what that node's boot leaves.
func bootSeatHost(t *testing.T, e *Engine, backend coord.Backend) []string {
	t.Helper()
	seats := []placement.Seat{{ID: uuid.New(), Handle: "ceo"}, {ID: uuid.New(), Handle: "cto"}}
	host, err := seat.New(seat.Config{
		Backend: backend, Owner: e.incarnation, NodeID: e.id, Profile: e.profile,
		Seats: func() []placement.Seat { return seats },
		Ready: e.seatsAdmitted,
	})
	if err != nil {
		t.Fatal(err)
	}
	host.Start(t.Context())
	t.Cleanup(func() { host.Stop(context.WithoutCancel(t.Context())) })
	return host.Held()
}

// A FLEET PAST WHAT A WINDOW NAMES IS TOLD SO, AND NOTHING IS SENT: with more
// nodes taking part than coord.MaxMaintenanceParticipants, the verb opens no
// window, naming the count and the bound; a window whose fleet grew past it
// while it waited is blocked for a person, its sentence naming both, and sends
// no request; and a window with eight requests unresolved sends no ninth,
// blocked until a seal retires them.
//
// Mutation: drop the participant bound from openCapacity or recordRequest, or
// journal the ninth request, and its case sends.
func TestAWindowPastWhatItsRecordHoldsIsBlockedForAPersonAndSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	position := func(fleet coord.Fleet, node string) {
		t.Helper()
		if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			t.Fatal(err)
		}
	}
	nodes := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("node-%02d", i))
		}
		return out
	}
	past := coord.MaxMaintenanceParticipants + 1

	// AT THE OPEN: no window.
	fleet := coordmem.NewFleet()
	for _, node := range nodes(past) {
		position(fleet, node)
	}
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	_, err := coordinator.openCapacity(ctx, CapacityRequest{Stream: stream, TargetMaxBytes: 1 << 33,
		By: "ops-3"}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	said := toldRefusal(t, err).Error()
	if !strings.Contains(said, fmt.Sprint(past)) || !strings.Contains(said, fmt.Sprint(coord.MaxMaintenanceParticipants)) {
		t.Errorf("a fleet of %d is refused with %q, want the count and the bound", past, said)
	}
	if _, found, _ := fleet.Maintenance(ctx, stream); found {
		t.Error("a window past what one names was opened")
	}

	// WHILE IT WAITED: blocked, nothing sent.
	fleet = coordmem.NewFleet()
	coordinator = nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	op := openWindow(t, coordinator)
	for _, node := range nodes(past) {
		position(fleet, node)
	}
	resized := &ceilingLog{max: 1 << 32}
	_, err = coordinator.advanceCapacity(ctx, resized, op)
	said = toldRefusal(t, err).Error()
	held, _, readErr := fleet.Maintenance(ctx, stream)
	switch {
	case readErr != nil:
		t.Fatal(readErr)
	case held.Blocked != coord.BlockTooManyParticipants || held.Outgrown != past:
		t.Errorf("the outgrown window is blocked %q at %d, want %q at %d", held.Blocked, held.Outgrown,
			coord.BlockTooManyParticipants, past)
	case !strings.Contains(said, fmt.Sprint(past)) || !strings.Contains(said, "maintenance retire -node"):
		t.Errorf("the outgrown window is refused with %q, want it to name %d and how to retire a node", said,
			past)
	case !strings.Contains(statelog.BlockedDetail(held, nil, nil), "maintenance retire -node"):
		t.Errorf("the outgrown window's status says %q, naming no retirement", statelog.BlockedDetail(held, nil, nil))
	case resized.sets != 0:
		t.Errorf("the outgrown window sent %d requests, want none", resized.sets)
	}

	// EIGHT UNRESOLVED: no ninth.
	fleet = coordmem.NewFleet()
	coordinator = nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	opened := openWindow(t, coordinator)
	opened.Phase = coord.PhaseBaselined
	for i := range coord.MaxMaintenanceJournal {
		opened.Journal = append(opened.Journal, coord.JournalRecord{Attempt: 1, By: fmt.Sprintf("node-00:boot-%d", i),
			State: coord.JournalIssued, At: time.Now().UTC()})
	}
	if err := fleet.UpdateMaintenance(ctx, opened); err != nil {
		t.Fatal(err)
	}
	opened, _, err = fleet.Maintenance(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	resized = &ceilingLog{max: 1 << 32}
	_, err = coordinator.advanceCapacity(ctx, resized, opened)
	said = toldRefusal(t, err).Error()
	held, _, _ = fleet.Maintenance(ctx, stream)
	if held.Blocked != coord.BlockJournalFull || len(held.Journal) != coord.MaxMaintenanceJournal ||
		resized.sets != 0 || said != statelog.BlockedDetail(held, nil, nil) {
		t.Errorf("a ninth unresolved request left the window blocked %q with %d records and %d requests "+
			"sent, told %q", held.Blocked, len(held.Journal), resized.sets, said)
	}

	// THE SEAL THE SENTENCE ASKS FOR lifts it: the requests are retired, the
	// ceiling still reads otherwise, and the next attempt carries no block.
	sealer := nodeOn(fleet, "node-00", "seal-1", statelog.ModeSeal, dataNode)
	if err := sealer.handshake(ctx, []string{stream}); err != nil {
		t.Fatal(err)
	}
	if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 32}, held); err != nil {
		t.Fatalf("the seal the sentence asks for: %v", err)
	}
	if next, _, _ := fleet.Maintenance(ctx, stream); next.Attempt != held.Attempt+1 || next.Blocked != "" {
		t.Errorf("after the seal the window is at attempt %d, blocked %q, want attempt %d and no block",
			next.Attempt, next.Blocked, held.Attempt+1)
	}
}

// A FLEET SCALED DOWN OPENS ITS WINDOW ONCE ITS GONE IDS ARE RETIRED: eighteen
// data nodes each left a position row, and three still run. The open is
// refused naming every id counted for its row alone and the command that
// retires one, never the bound alone, since the live fleet is within it; a
// live node is refused retirement; once the fifteen gone are retired the
// window opens on the three; and a retired id that writes its row again takes
// part again.
//
// Mutation: count a standing retirement's row in capacityParticipants, or
// name only the bound in the refusal, and its step fails.
func TestAFleetScaledDownOpensItsWindowOnceItsGoneIDsAreRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	var gone []string
	for i := range 18 {
		node := fmt.Sprintf("data-%02d", i)
		if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: node,
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			if _, _, err := backend.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{
				Owner: node + ":boot-1", TTL: time.Minute, Preferred: node}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		gone = append(gone, node)
	}
	coordinator := nodeOn(fleet, "data-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = backend
	open := func() (coord.MaintenanceOperation, error) {
		return coordinator.openCapacity(ctx, CapacityRequest{Stream: stream, TargetMaxBytes: 1 << 33,
			By: "ops-3"}, jetstream.LogStats{MaxBytes: 1 << 32}, unstatedRoom)
	}

	_, err := open()
	said := toldRefusal(t, err).Error()
	for _, want := range append(slices.Clone(gone), "crewlet retention maintenance retire -node") {
		if !strings.Contains(said, want) {
			t.Errorf("the refusal %q does not name %q", said, want)
		}
	}
	if strings.Contains(said, "serves a fleet of at most") {
		t.Errorf("a fleet of three live nodes is told %q, the bound on a live fleet", said)
	}

	if _, err := coordinator.RetireNode(ctx, "data-01", signingJane); err == nil {
		t.Error("a node holding a live presence was retired")
	}
	for _, node := range gone {
		if _, err := coordinator.RetireNode(ctx, node, signingJane); err != nil {
			t.Fatalf("retire %s: %v", node, err)
		}
	}
	op, err := open()
	if err != nil {
		t.Fatalf("the window on the three live nodes: %v", err)
	}
	if want := []string{"data-00", "data-01", "data-02"}; !slices.Equal(op.Participants, want) {
		t.Errorf("the window names %v, want the three live nodes %v", op.Participants, want)
	}

	if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: "data-05",
		Domains: map[string]coord.DomainPosition{}}); err != nil {
		t.Fatal(err)
	}
	taking, err := coordinator.capacityParticipants(ctx)
	if err != nil || !slices.Contains(taking.participants, "data-05") {
		t.Errorf("a retired id that wrote its row again takes part as %v (%v), want it named",
			taking.participants, err)
	}
}

// A RETIRED PARTICIPANT IS WAIVED ONLY WHILE ITS RETIREMENT STANDS: a window
// recorded node-x as a participant as its request left, and node-x was then
// retired. While the retirement stands the seal waits for node-00 alone and the
// window closes; once node-x runs again, writing its row, the same seal waits
// for its acknowledgement and closes only once it has given it, and it takes
// part from its start on. Nothing of the retirement is written into the window's
// exclusions.
//
// Mutation: store a retirement in the window's exclusions, or judge it only at
// a request, and the returning node is never waited for; judge it by the
// presence and the rows alone, and one that starts isn't.
func TestARetiredParticipantIsWaivedOnlyWhileItsRetirementStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	window := func(t *testing.T) (*coordmem.Fleet, *Engine) {
		t.Helper()
		fleet := coordmem.NewFleet()
		for _, node := range []string{"node-00", "node-x"} {
			if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: node,
				Domains: map[string]coord.DomainPosition{}}); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
			Stream: stream, OperationID: "capacity:retired", Phase: coord.PhaseApplied, Attempt: 1,
			TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32, Participants: []string{"node-00", "node-x"},
			WriteIncarnations: map[string]string{"node-00": "node-00:boot-1", "node-x": "node-x:boot-1"},
			EnteredAt:         time.Now().UTC(), By: "ops-3"}); err != nil {
			t.Fatal(err)
		}
		sealer := nodeOn(fleet, "node-00", "seal-1", statelog.ModeSeal, dataNode)
		if _, err := sealer.RetireNode(ctx, "node-x", signingJane); err != nil {
			t.Fatal(err)
		}
		if err := sealer.handshake(ctx, []string{stream}); err != nil {
			t.Fatal(err)
		}
		return fleet, sealer
	}

	t.Run("while it stands", func(t *testing.T) {
		t.Parallel()
		fleet, sealer := window(t)
		state, err := sealer.CapacityStatus(ctx, stream)
		if err != nil || !slices.Equal(state.Op.Retired, []string{"node-x"}) || slices.Contains(state.Op.Excluded, "node-x") {
			t.Fatalf("the window reads retired %v, excluded %v (%v), want node-x retired and not excluded",
				state.Op.Retired, state.Op.Excluded, err)
		}
		held, _, _ := fleet.Maintenance(ctx, stream)
		if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 33}, held); err != nil {
			t.Fatalf("the seal with node-x retired: %v", err)
		}
		if _, open, _ := fleet.Maintenance(ctx, stream); open {
			t.Error("the window waits on node-x, whose retirement stands")
		}
	})

	t.Run("as it starts again", func(t *testing.T) {
		t.Parallel()
		fleet, sealer := window(t)
		writesAway(ctx, t, fleet, isAway("node-x", coord.AwayStarting))
		state, err := sealer.CapacityStatus(ctx, stream)
		if err != nil || len(state.Op.Retired) != 0 || !slices.Contains(statelog.SealOutstanding(state.Op, state.Acks), "node-x") {
			t.Fatalf("with node-x starting the window reads %+v (%v), want its seal waiting on node-x", state.Op, err)
		}
	})

	t.Run("once it runs again", func(t *testing.T) {
		t.Parallel()
		fleet, sealer := window(t)
		// READ WHILE IT STOOD, so the seal is handed a window judged before
		// node-x came back, and must judge it again itself.
		stale, err := sealer.CapacityStatus(ctx, stream)
		if err != nil || !slices.Equal(stale.Op.Retired, []string{"node-x"}) {
			t.Fatalf("premise: the window reads retired %v (%v)", stale.Op.Retired, err)
		}
		if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: "node-x",
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			t.Fatal(err)
		}
		if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 33}, stale.Op); err != nil {
			t.Fatalf("the seal with node-x back: %v", err)
		}
		state, err := sealer.CapacityStatus(ctx, stream)
		if err != nil || !state.Found || state.Op.Phase == coord.PhaseSealed ||
			!slices.Contains(statelog.SealOutstanding(state.Op, state.Acks), "node-x") {
			t.Fatalf("with node-x back the window reads %+v (%v), want its seal waiting on node-x", state.Op, err)
		}
		returned := nodeOn(fleet, "node-x", "seal-1", statelog.ModeSeal, dataNode)
		if err := returned.handshake(ctx, []string{stream}); err != nil {
			t.Fatal(err)
		}
		if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 33}, state.Op); err != nil {
			t.Fatalf("the seal with node-x acknowledged: %v", err)
		}
		if _, open, _ := fleet.Maintenance(ctx, stream); open {
			t.Error("the window is still open with node-x acknowledged")
		}
	})
}

// A WINDOW'S LAST PARTICIPANT CAN BE EXCLUDED BEFORE ITS FIRST REQUEST, AND
// NOT AFTER: with nothing sent, every recorded host rebuilt under a new id is
// excluded from another node like the rest; once a request has left, its seal
// needs that last node's restart, so the exclusion is refused in words and the
// window keeps it.
//
// Mutation: refuse a window with no participants whatever it excludes, and the
// first exclusion is an untold failure; drop the refusal after a request (and
// Validate's), and the window seals against nobody.
func TestAWindowsLastParticipantCanBeExcludedOnlyBeforeItsFirstRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	for _, sent := range []bool{false, true} {
		e, fleet := capacityFixture(t, "new-b", statelog.ModeMaintenance)
		op := coord.MaintenanceOperation{
			Stream: stream, OperationID: "capacity:old", Phase: coord.PhaseOpened, Attempt: 1,
			TargetMaxBytes: 1 << 33, Participants: []string{"old-a", "old-c"},
			EnteredAt: time.Now().UTC(), By: "ops-3"}
		if sent {
			op.Phase = coord.PhaseApplied
			op.Journal = []coord.JournalRecord{{Attempt: 1, By: "old-a:boot-1",
				State: coord.JournalIssued, At: time.Now().UTC()}}
		}
		if _, _, err := fleet.OpenMaintenance(ctx, op); err != nil {
			t.Fatal(err)
		}
		if _, err := e.ExcludeParticipant(ctx, stream, "old-a", signingJane); err != nil {
			t.Fatalf("exclude old-a: %v", err)
		}
		_, err := e.ExcludeParticipant(ctx, stream, "old-c", signingJane)
		held, _, readErr := fleet.Maintenance(ctx, stream)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !sent {
			if err != nil || len(held.Participants) != 0 ||
				!slices.Equal(held.Excluded, []string{"old-a", "old-c"}) {
				t.Fatalf("before any request the window reads participants %v, excluded %v (%v)",
					held.Participants, held.Excluded, err)
			}
			continue
		}
		said := toldRefusal(t, err).Error()
		if !strings.Contains(said, "last participant") || !slices.Equal(held.Participants, []string{"old-c"}) {
			t.Errorf("after a request, excluding the last participant said %q and left participants %v, "+
				"want it refused and old-c kept", said, held.Participants)
		}
		if sealed, _ := statelog.SealHolds(held, nil); sealed {
			t.Error("a window that sent a request seals with no acknowledgement")
		}
	}
}

// AN EXCLUSION IS REFUSED FOR A RUNNING NODE: the node asked, one holding a live
// presence lease, and one whose broker the metadata group hears (booting, its
// presence not yet claimed) are processes the assertion would be false of; a
// fleet nobody could read excludes nothing, and neither does a judgement the
// window moved under. The window is left as it was.
//
// Mutation: drop the running check from ExcludeParticipant, or judge it on
// presence alone, and node-2 or node-4 is excluded while it runs; answer a
// window that moved under the judgement as a fault, and it is told nothing.
func TestAnExclusionOfARunningNodeIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, fleet := capacityFixture(t, "node-1", statelog.ModeMaintenance)
	backend := coordmem.New()
	e.backends.Coord = backend
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{
		{Name: "node-1", Peer: raftpeer.IDOf("node-1"), Self: true, Current: true},
		{Name: "node-4", Peer: raftpeer.IDOf("node-4"), Current: true},
		{Name: "node-5", Peer: raftpeer.IDOf("node-5"), Offline: true},
	}}}
	if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("node-2"), coord.AcquireOptions{
		Owner: "node-2:boot-1", TTL: time.Minute, Preferred: "node-2"}); err != nil {
		t.Fatal(err)
	}
	op := openWindow(t, e)
	for _, node := range []string{"node-1", "node-2", "node-4"} {
		_, err := e.ExcludeParticipant(ctx, op.Stream, node, signingJane)
		if said := toldRefusal(t, err).Error(); !strings.Contains(said, node+" is running") &&
			!strings.Contains(said, node+" was not excluded") {
			t.Errorf("excluding %s said %q, want it refused as running", node, said)
		}
	}
	e.backends.Fleet = &movingFleet{fleetStore: fleet}
	_, err := e.ExcludeParticipant(ctx, op.Stream, "node-5", signingJane)
	if said := toldRefusal(t, err).Error(); !strings.Contains(said, "moved while node-5 was being judged") {
		t.Errorf("excluding node-5 under a moving window said %q, want it refused as moved", said)
	}
	e.backends.Fleet = fleet
	e.backends.Coord = blindPresence{backend}
	if _, err := e.ExcludeParticipant(ctx, op.Stream, "node-3", signingJane); err == nil {
		t.Error("node-3 was excluded with the presence unread")
	}
	if held, _, _ := fleet.Maintenance(ctx, op.Stream); len(held.Excluded) != 0 {
		t.Errorf("a refused exclusion changed the window: excluded %v", held.Excluded)
	}
	// AN OFFLINE VOTER IS NO RUNNING PROCESS: node-5 is excluded once nothing moves.
	e.backends.Coord = backend
	if _, err := e.ExcludeParticipant(ctx, op.Stream, "node-5", signingJane); err != nil {
		t.Errorf("node-5, an offline voter with no presence, was not excluded: %v", err)
	}
}

// A NODE THAT IS ONLY AWAY IS NEITHER EXCLUDED NOR RETIRED: a drained one runs on
// with no presence, and one that restarts, or can't run its engine yet, comes back.
// Each gesture says what the node does and changes nothing.
//
// Mutation: judge either by the presence alone.
func TestANodeThatIsOnlyAwayIsNeitherExcludedNorRetired(t *testing.T) {
	t.Parallel()
	drained := isAway("node-7", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	for does, away := range map[string]coord.NodeAway{
		"is drained":           drained,
		"is restarting":        isAway("node-7", coord.AwayGone),
		"can't run its engine": isAway("node-7", coord.AwayFailed),
	} {
		t.Run(does, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fleet := recordsAway(ctx, t, away)
			e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
			op := openWindow(t, e)
			_, excludeErr := e.ExcludeParticipant(ctx, op.Stream, "node-7", signingJane)
			_, retireErr := e.RetireNode(ctx, "node-7", signingJane)
			for gesture, err := range map[string]error{"exclusion": excludeErr, "retirement": retireErr} {
				if said := toldRefusal(t, err).Error(); !strings.HasPrefix(said, "node-7 "+does+", and a node that is only away") {
					t.Errorf("the %s was refused with %q, want what node-7 does", gesture, said)
				}
			}
			retired, err := fleet.NodeRetirements(ctx)
			if held, _, readErr := fleet.Maintenance(ctx, op.Stream); err != nil || readErr != nil ||
				len(held.Excluded) != 0 || len(retired) != 0 {
				t.Errorf("the refused gestures left it excluded from %v, or retired %v (%v, %v)",
					held.Excluded, retired, readErr, err)
			}
		})
	}
}

// movingFleet moves the window once, just after the first read of it, as
// another gesture landing between a read and its compare-and-set would.
type movingFleet struct {
	*fleetStore
	moved bool
}

func (m *movingFleet) Maintenance(ctx context.Context, stream string) (coord.MaintenanceOperation, bool, error) {
	op, found, err := m.fleetStore.Maintenance(ctx, stream)
	if found && err == nil && !m.moved {
		m.moved = true
		if err := m.fleetStore.UpdateMaintenance(ctx, op); err != nil {
			return op, found, err
		}
	}
	return op, found, err
}

// A NODE RUNNING ONLY BECAUSE THE FLEET'S BROKER HEARS IT IS TOLD SO, NEVER
// TOLD TO RESTART: a member killed without stopping stays a voter the group
// hears until nats-server's orphan sweep marks it offline, minutes later. An
// exclusion, a retirement and a request missing its acknowledgement each say
// the broker still hears it and to ask again within the bound.
//
// Mutation: drop the heard-only case from ExcludeParticipant, RetireNode or
// capacityIncarnations, and its answer prescribes a restart.
func TestANodeOnlyItsBrokerIsHeardForIsNeverToldToRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{
		{Name: "node-00", Peer: raftpeer.IDOf("node-00"), Self: true, Current: true},
		{Name: "dead-k", Peer: raftpeer.IDOf("dead-k"), Current: true},
	}}}
	op := openWindow(t, e)
	_, excludeErr := e.ExcludeParticipant(ctx, stream, "dead-k", signingJane)
	_, retireErr := e.RetireNode(ctx, "dead-k", signingJane)
	_, requestErr := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	for gesture, err := range map[string]error{"exclusion": excludeErr, "retirement": retireErr,
		"request": requestErr} {
		said := toldRefusal(t, err).Error()
		if !strings.Contains(said, "still hears") || !strings.Contains(said, "within 4 minutes") ||
			strings.Contains(said, "Restart") {
			t.Errorf("the %s refused with %q, want the broker still hearing dead-k, the bound, and "+
				"no restart", gesture, said)
		}
	}
}

// A MEMBER WHOSE CLUSTER IS ONLY NAMED JUDGES AS A SOLO MEMBER: with no route
// port nats-server runs its broker standalone, so there is no group to read and
// no peer it could hide, and a node holding no presence is excluded. Read as a
// group that is down, every judgement on it refused for good.
//
// Mutation: decide a member's group from its cluster's name, and the exclusion
// is refused.
func TestAMemberWhoseClusterIsOnlyNamedJudgesAsASoloMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, err := jetstream.StartServer(ctx, jetstream.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, ServerName: "node-00", ClusterName: "alone"})
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	fleet := coordmem.NewFleet()
	e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = srv
	op := openWindow(t, e)
	if _, err := e.ExcludeParticipant(ctx, op.Stream, "gone-x", signingJane); err != nil {
		t.Errorf("a solo member refused to exclude a node holding no presence: %v", err)
	}
}

// A REQUEST MISSING ACKNOWLEDGEMENTS NAMES EVERY NODE HOLDING IT BACK, each
// with its own answer: node-7 runs and never restarted into maintenance mode,
// so it is told to; node-8 is restarting, and dead-k only heard by the fleet's
// broker, so they are waited for. Named alone, dead-k cost a four-minute wait
// before node-7 was named.
//
// Mutation: answer the heard-only nodes alone, and node-7 is not named; tell
// node-8 to restart, or that it holds no presence.
func TestARequestNamesEveryParticipantMissingAnAcknowledgement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	e.backends.Coord = backend
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{
		{Name: "node-00", Peer: raftpeer.IDOf("node-00"), Self: true, Current: true},
		{Name: "dead-k", Peer: raftpeer.IDOf("dead-k"), Current: true},
	}}}
	if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("node-7"), coord.AcquireOptions{
		Owner: "node-7:boot-1", TTL: time.Minute, Preferred: "node-7"}); err != nil {
		t.Fatal(err)
	}
	writesAway(ctx, t, fleet, isAway("node-8", coord.AwayGone))
	if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: "node-8",
		Domains: map[string]coord.DomainPosition{}}); err != nil {
		t.Fatal(err)
	}
	op := openWindow(t, e)
	_, err := e.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	said := toldRefusal(t, err).Error()
	if !strings.Contains(said, `. Restart "node-7" with`) || !strings.Contains(said, `. "dead-k" holds no presence`) ||
		!strings.Contains(said, `. "node-8" is restarting: run this again once it has started`) {
		t.Errorf("the request refused with %q, want node-7 told to restart, and node-8 and dead-k waited for", said)
	}
}

// A CLUSTERED MEMBER WHOSE OWN JETSTREAM IS OFF READS NOBODY AS STOPPED: its
// group read answers ErrMetaGroupDown, never a solo member's answer, and with no
// other member to ask, an exclusion, a retirement and a request each refuse.
//
// Mutation: read ErrMetaGroupDown as solo, and node-x is excluded unseen.
func TestAMemberWhoseJetStreamIsOffJudgesNobodyStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	op := openWindow(t, e)
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = &fakeMember{groupOK: jetstream.ErrMetaGroupDown}
	resized := &ceilingLog{max: 1 << 32}
	if _, err := e.ExcludeParticipant(ctx, stream, "node-x", signingJane); err == nil {
		t.Error("node-x was excluded with the group unread")
	}
	if _, err := e.RetireNode(ctx, "node-x", signingJane); err == nil {
		t.Error("node-x was retired with the group unread")
	}
	if _, err := e.advanceCapacity(ctx, resized, op); err == nil || resized.sets != 0 {
		t.Errorf("the request left (%d sent, %v) with the group unread", resized.sets, err)
	}
	if held, _, _ := fleet.Maintenance(ctx, stream); len(held.Excluded) != 0 {
		t.Errorf("the window excludes %v with the group unread", held.Excluded)
	}
}

// AN EXCLUDED NODE WHOSE BROKER HAS REJOINED IS RUNNING, before it acknowledges
// or claims presence: node-x, excluded while down, came back as a member. The
// metadata group hears its broker, which can hold the request from then on, so
// its exclusion lapses: with no acknowledgement the request is not sent at
// all, and once node-x acknowledges (still holding no presence) the request
// records it and the seal waits for it. A membership nobody could read sends
// nothing while an exclusion stands.
//
// Mutation: lapse an exclusion on presence alone, and the request leaves with
// node-x waived; read an unreadable group as nobody running, and it leaves too.
func TestAnExcludedNodeWhoseBrokerRejoinedIsRecordedAndWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.profile.Broker = placement.BrokerMember
	member := &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{
		{Name: "node-00", Peer: raftpeer.IDOf("node-00"), Self: true, Current: true},
		{Name: "node-x", Peer: raftpeer.IDOf("node-x"), Offline: true},
	}}}
	coordinator.backends.broker = member
	openWindow(t, coordinator)
	// EXCLUDED WHILE IT WAS DOWN, its voter offline.
	op, err := coordinator.ExcludeParticipant(ctx, stream, "node-x", signingJane)
	if err != nil {
		t.Fatal(err)
	}
	resized := &ceilingLog{max: 1 << 32}

	// UNREAD: nothing is sent while an exclusion stands.
	member.groupOK = errors.New("monitoring unavailable")
	if _, err := coordinator.advanceCapacity(ctx, resized, op); err == nil || resized.sets != 0 {
		t.Errorf("the request left (%d sent, %v) with the broker's members unread", resized.sets, err)
	}
	member.groupOK = nil

	// ITS BROKER REJOINS, before it acknowledges or claims presence.
	member.group.Peers[1] = jetstream.MetaPeer{Name: "node-x", Peer: raftpeer.IDOf("node-x"), Current: true}
	_, err = coordinator.advanceCapacity(ctx, resized, op)
	if said := toldRefusal(t, err).Error(); !strings.Contains(said, `"node-x" holds no presence`) ||
		resized.sets != 0 {
		t.Errorf("with node-x's broker back and no acknowledgement the window said %q and sent %d, "+
			"want nothing sent and node-x named as heard", said, resized.sets)
	}

	// AND IT ACKNOWLEDGES, still holding no presence.
	if err := nodeOn(fleet, "node-x", "boot-2", statelog.ModeMaintenance, dataNode).
		handshake(ctx, []string{stream}); err != nil {
		t.Fatal(err)
	}
	op, _, _ = fleet.Maintenance(ctx, stream)
	applied, err := coordinator.advanceCapacity(ctx, resized, op)
	if err != nil {
		t.Fatalf("the request with node-x acknowledged: %v", err)
	}
	if !slices.Contains(applied.Participants, "node-x") || slices.Contains(applied.Excluded, "node-x") ||
		applied.WriteIncarnations["node-x"] != "node-x:boot-2" {
		t.Fatalf("the request recorded participants %v with %v, excluded %v; want node-x recorded as "+
			"boot-2", applied.Participants, applied.WriteIncarnations, applied.Excluded)
	}
	sealer := nodeOn(fleet, "node-99", "boot-1", statelog.ModeSeal, dataNode)
	if err := sealer.handshake(ctx, []string{stream}); err != nil {
		t.Fatal(err)
	}
	if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 33}, applied); err != nil {
		t.Fatalf("the seal-mode drive: %v", err)
	}
	held, _, _ := fleet.Maintenance(ctx, stream)
	acks, _ := fleet.MaintenanceAcks(ctx, stream)
	if held.Phase != coord.PhaseSealing || !slices.Contains(statelog.SealOutstanding(held, acks), "node-x") {
		t.Errorf("the window stands at %s waiting on %v, want sealing and waiting on node-x",
			held.Phase, statelog.SealOutstanding(held, acks))
	}
}

// AN EXCLUDED NODE THAT SENDS THE REQUEST TAKES PART IN IT: node-00 was
// excluded while it was down, came back in maintenance mode and drove the
// window. Its process holds the request, so the window records it, with its
// process, and the seal a seal-mode node runs waits for node-00 to restart.
// Left excluded, the window recorded nobody and sealed at once against no
// process at all.
//
// Mutation: keep every excluded node out in withFleet, and the request leaves
// recording nobody and node-99 confirms the window.
func TestAnExcludedNodeSendingTheRequestIsRecordedAndWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = backend
	op := openWindow(t, coordinator)
	// EXCLUDED WHILE IT WAS DOWN, which the verb refuses of a running node.
	op.Participants, op.Excluded = nil, []string{"node-00"}
	op.ExcludedBy = map[string]coord.MaintenanceParty{"node-00": partyOf(signingJane)}
	if err := fleet.UpdateMaintenance(ctx, op); err != nil {
		t.Fatal(err)
	}
	op, _, _ = fleet.Maintenance(ctx, op.Stream)
	applied, err := coordinator.driveCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	if err != nil {
		t.Fatalf("the driver's request: %v", err)
	}
	if !slices.Equal(applied.Participants, []string{"node-00"}) || len(applied.Excluded) != 0 ||
		len(applied.ExcludedBy) != 0 || applied.WriteIncarnations["node-00"] != "node-00:boot-1" {
		t.Fatalf("the request recorded participants %v with %v, excluded %v by %v; want node-00 "+
			"recorded as boot-1 and excluded no longer", applied.Participants, applied.WriteIncarnations,
			applied.Excluded, applied.ExcludedBy)
	}
	sealer := nodeOn(fleet, "node-99", "boot-1", statelog.ModeSeal, dataNode)
	sealer.backends.Coord = backend
	if err := sealer.handshake(ctx, []string{op.Stream}); err != nil {
		t.Fatal(err)
	}
	if _, err := sealer.driveCapacity(ctx, &ceilingLog{max: 1 << 33}, applied); err != nil {
		t.Fatalf("the seal-mode drive: %v", err)
	}
	held, _, _ := fleet.Maintenance(ctx, op.Stream)
	acks, _ := fleet.MaintenanceAcks(ctx, op.Stream)
	if held.Phase != coord.PhaseSealing || !slices.Equal(statelog.SealOutstanding(held, acks),
		[]string{"node-00"}) {
		t.Errorf("the window stands at %s waiting on %v, want sealing and waiting on node-00, which "+
			"sent its request and never restarted", held.Phase, statelog.SealOutstanding(held, acks))
	}
}

// A WINDOW THAT WOULD RECORD PAST WHAT IT KEEPS IS BLOCKED FOR THAT, IN ITS OWN
// WORDS: thirty-one retired ids recorded beside node-00 and a new node make
// thirty-three recorded and two counted. Retiring more lowers nothing, so the
// refusal names the retired ones to exclude and the stored sentence says the
// same, never the fleet-size block's "retire"; excluding one sends the request.
//
// Mutation: store the fleet-size block for it, or drop recordedPast, and the
// sentences are wrong; drop the bound, and the request leaves.
func TestAWindowRecordingPastWhatItKeepsIsBlockedForThatInItsOwnWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = backend
	recorded := []string{"node-00"}
	for i := 1; i < coord.MaxMaintenanceRecorded; i++ {
		id := fmt.Sprintf("r-%02d", i)
		recorded = append(recorded, id)
		if err := fleet.RetireNode(ctx, coord.NodeRetirement{NodeID: id, By: "jane.doe",
			ByKind: iam.ActorHuman, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: stream, OperationID: "capacity:x", Phase: coord.PhaseOpened, Attempt: 1,
		TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32, Participants: recorded,
		EnteredAt: time.Now().UTC(), By: "ops-3"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := backend.TryAcquire(ctx, coord.NodeResource("new-a"), coord.AcquireOptions{
		Owner: "new-a:boot-1", TTL: time.Minute, Preferred: "new-a"}); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"node-00", "new-a"} {
		if err := nodeOn(fleet, node, "boot-1", statelog.ModeMaintenance, dataNode).
			handshake(ctx, []string{stream}); err != nil {
			t.Fatal(err)
		}
	}
	resized := &ceilingLog{max: 1 << 32}
	op, _, _ := fleet.Maintenance(ctx, stream)
	_, err := coordinator.advanceCapacity(ctx, resized, op)
	said := toldRefusal(t, err).Error()
	if !strings.Contains(said, "record 33 participants") || !strings.Contains(said, "Exclude at least 1 ") ||
		!strings.Contains(said, "r-31") {
		t.Errorf("the refusal says %q, want 33 recorded and one of the retired ids to exclude", said)
	}
	held, _, _ := fleet.Maintenance(ctx, stream)
	detail := statelog.BlockedDetail(held, nil, nil)
	switch {
	case held.Blocked != coord.BlockTooManyRecorded || held.Outgrown != coord.MaxMaintenanceRecorded+1:
		t.Errorf("the window is blocked %q at %d, want %q at %d", held.Blocked, held.Outgrown,
			coord.BlockTooManyRecorded, coord.MaxMaintenanceRecorded+1)
	case !strings.Contains(detail, "would record 33 participants") ||
		!strings.Contains(detail, "maintenance exclude") || strings.Contains(detail, "Retire each"):
		t.Errorf("the stored sentence says %q, want the 33 recorded and the exclusion", detail)
	case resized.sets != 0:
		t.Errorf("the window sent %d requests past what it keeps, want none", resized.sets)
	}

	excluded, err := coordinator.ExcludeParticipant(ctx, stream, "r-01", signingJane)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := coordinator.advanceCapacity(ctx, resized, excluded)
	if err != nil || resized.sets != 1 || sent.Blocked != "" {
		t.Errorf("with r-01 excluded the window sent %d requests, blocked %q (%v), want one, unblocked",
			resized.sets, sent.Blocked, err)
	}
}

// A WINDOW RECORDING PAST WHAT IT KEEPS COUNTS DOWN AS ITS EXCLUSIONS LAND: ten
// exclusions already, thirty-one retired ids beside node-00, four new live
// nodes and two dormant rows no request recorded make 38 to record, six over
// with room for six. Excluding the dormant dormant-d, retiring the dormant
// dormant-e and excluding four retired participants each recount what is left,
// whether or not the node was recorded, so every answer prescribes the
// exclusions still to make, never abandonment, and the last says set-capacity
// sends, which it then does.
//
// Mutation: lower Outgrown only for a node in op.Participants, or skip the
// recount on a retirement, and an answer says abandon.
func TestARecordedPastWindowCountsDownAsItsExclusionsLand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = backend
	recorded := []string{"node-00"}
	for i := 1; i < coord.MaxMaintenanceRecorded; i++ {
		id := fmt.Sprintf("r-%02d", i)
		recorded = append(recorded, id)
		if err := fleet.RetireNode(ctx, coord.NodeRetirement{NodeID: id, By: "jane.doe",
			ByKind: iam.ActorHuman, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
		Stream: stream, OperationID: "capacity:x", Phase: coord.PhaseOpened, Attempt: 1,
		TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32, Participants: recorded,
		EnteredAt: time.Now().UTC(), By: "ops-3"}); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if _, err := coordinator.ExcludeParticipant(ctx, stream, fmt.Sprintf("gone-%02d", i),
			signingJane); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range []string{"dormant-d", "dormant-e"} {
		if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: node,
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			t.Fatal(err)
		}
	}
	nodes := []string{"node-00"}
	for i := 1; i <= 4; i++ {
		node := fmt.Sprintf("new-%d", i)
		nodes = append(nodes, node)
		if _, _, err := backend.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":boot-1", TTL: time.Minute, Preferred: node}); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range nodes {
		if err := nodeOn(fleet, node, "boot-1", statelog.ModeMaintenance, dataNode).
			handshake(ctx, []string{stream}); err != nil {
			t.Fatal(err)
		}
	}
	resized := &ceilingLog{max: 1 << 32}
	op, _, _ := fleet.Maintenance(ctx, stream)
	if _, err := coordinator.advanceCapacity(ctx, resized, op); err == nil {
		t.Fatal("the window sent a request recording 38")
	}
	steps := []struct {
		name string
		do   func() error
	}{
		{"exclude dormant-d", func() error {
			_, err := coordinator.ExcludeParticipant(ctx, stream, "dormant-d", signingJane)
			return err
		}},
		{"retire dormant-e", func() error {
			_, err := coordinator.RetireNode(ctx, "dormant-e", signingJane)
			return err
		}},
	}
	for k := 1; k <= 4; k++ {
		node := fmt.Sprintf("r-%02d", k)
		steps = append(steps, struct {
			name string
			do   func() error
		}{"exclude " + node, func() error {
			_, err := coordinator.ExcludeParticipant(ctx, stream, node, signingJane)
			return err
		}})
	}
	for i, step := range steps {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		held, _, _ := fleet.Maintenance(ctx, stream)
		said := statelog.BlockedDetail(held, nil, nil)
		want := fmt.Sprintf("Exclude at least %d retired", 5-i)
		if i == len(steps)-1 {
			want = "which sends it"
		}
		if !strings.Contains(said, want) || strings.Contains(said, "so abandon") {
			t.Errorf("after %s the window says %q, want %q", step.name, said, want)
		}
	}
	op, _, _ = fleet.Maintenance(ctx, stream)
	if sent, err := coordinator.advanceCapacity(ctx, resized, op); err != nil || resized.sets != 1 ||
		sent.Blocked != "" {
		t.Errorf("with the count within the bound the window sent %d requests, blocked %q (%v), "+
			"want one", resized.sets, sent.Blocked, err)
	}
}

// A STATUS WHOSE RETIREMENTS COULDN'T BE JUDGED STILL SHOWS THE WINDOW, waiving
// nobody and saying why, and a gesture whose write landed is not failed by it;
// a step that decides on retirements still refuses.
//
// Mutation: return judgeWindow's error from CapacityStatus or reread, and the
// window or the exclusion is lost; swallow it in recordRequest, and the request
// leaves on a fleet nobody read.
func TestARetirementNobodyCouldJudgeHidesNoWindowAndDecidesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	op := openWindow(t, coordinator)
	if err := fleet.RetireNode(ctx, coord.NodeRetirement{NodeID: "gone-x", By: "jane.doe",
		ByKind: iam.ActorHuman, At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	coordinator.backends.Fleet = &blindFleet{fleetStore: fleet, positionsErr: errors.New("store unreachable")}

	state, err := coordinator.CapacityStatus(ctx, stream)
	if err != nil || !state.Found || state.RetiredErr == nil || len(state.Op.Retired) != 0 {
		t.Fatalf("the status read found=%t retired=%v judgement error %v (%v), want the window, "+
			"none retired and why", state.Found, state.Op.Retired, state.RetiredErr, err)
	}
	excluded, err := coordinator.ExcludeParticipant(ctx, stream, "gone-x", signingJane)
	if err != nil || !slices.Contains(excluded.Excluded, "gone-x") {
		t.Errorf("the exclusion that landed answered %v (%v), want the window with gone-x excluded",
			excluded.Excluded, err)
	}
	resized := &ceilingLog{max: 1 << 32}
	if _, err := coordinator.advanceCapacity(ctx, resized, op); err == nil || resized.sets != 0 {
		t.Errorf("the request left (%d sent, %v) on a fleet whose retirements nobody read", resized.sets, err)
	}
}

// A GESTURE WHOSE ANSWER COULDN'T JUDGE RETIREMENTS SAYS SO, never what an
// empty Retired would: an abandonment that landed while the positions couldn't
// be read answers the window marked unjudged, and its sentence says it can't
// tell which nodes the seal waits on rather than telling the operator to
// restart gone-x, which they retired. Judged, the sentence names node-00 alone.
//
// Mutation: drop the mark from judgeWindow, or BlockedDetail's case for it,
// and the answer names gone-x for a restart.
func TestAGestureThatCouldntJudgeRetirementsSaysSo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	for _, readable := range []bool{true, false} {
		fleet := coordmem.NewFleet()
		e := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
		if err := fleet.RetireNode(ctx, coord.NodeRetirement{NodeID: "gone-x", By: "jane.doe",
			ByKind: iam.ActorHuman, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := fleet.OpenMaintenance(ctx, coord.MaintenanceOperation{
			Stream: stream, OperationID: "capacity:x", Phase: coord.PhaseBaselined, Attempt: 1,
			TargetMaxBytes: 1 << 33, OriginalMaxBytes: 1 << 32, Participants: []string{"gone-x", "node-00"},
			EnteredAt: time.Now().UTC(), By: "ops-3"}); err != nil {
			t.Fatal(err)
		}
		if !readable {
			e.backends.Fleet = &blindFleet{fleetStore: fleet, positionsErr: errors.New("store unreachable")}
		}
		op, err := e.AbandonCapacity(ctx, stream, "capacity:x", signingJane)
		if err != nil {
			t.Fatalf("the abandonment (positions readable %t): %v", readable, err)
		}
		said := statelog.BlockedDetail(op, nil, nil)
		switch {
		case readable && (op.RetiredUnjudged || strings.Contains(said, "gone-x") ||
			!strings.Contains(said, "node-00")):
			t.Errorf("judged, the abandonment says %q, want node-00 alone named", said)
		case !readable && (!op.RetiredUnjudged || strings.Contains(said, "gone-x") ||
			!strings.Contains(said, "couldn't judge which participants are retired")):
			t.Errorf("unjudged (marked %t), the abandonment says %q, want it to say it couldn't "+
				"judge and name nobody", op.RetiredUnjudged, said)
		}
	}
}

// A FLEET TOO LARGE IS SAID IN WHAT THE CAP COUNTS: a dormant node the
// operator already excluded is neither counted nor named for retirement, a
// dormant one it did not is named, and seventeen live nodes beside it are
// said to be past the bound themselves.
//
// Mutation: name every dormant row, or count the live as the counted less the
// dormant, and the sentence names gone-x or leaves the live bound out.
func TestAFleetTooLargeIsSaidInWhatTheCapCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stream := "CREWLET_TRACKER_LOG"
	fleet := coordmem.NewFleet()
	backend := coordmem.New()
	coordinator := nodeOn(fleet, "node-00", "boot-1", statelog.ModeMaintenance, dataNode)
	coordinator.backends.Coord = backend
	if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: "gone-x",
		Domains: map[string]coord.DomainPosition{}}); err != nil {
		t.Fatal(err)
	}
	openWindow(t, coordinator)
	if _, err := coordinator.ExcludeParticipant(ctx, stream, "gone-x", signingJane); err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutPositions(ctx, coord.NodePositions{NodeID: "dead-y",
		Domains: map[string]coord.DomainPosition{}}); err != nil {
		t.Fatal(err)
	}
	for i := range 17 {
		node := fmt.Sprintf("node-%02d", i)
		if _, _, err := backend.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":boot-1", TTL: time.Minute, Preferred: node}); err != nil {
			t.Fatal(err)
		}
	}
	op, _, _ := fleet.Maintenance(ctx, stream)
	_, err := coordinator.advanceCapacity(ctx, &ceilingLog{max: 1 << 32}, op)
	said := toldRefusal(t, err).Error()
	if strings.Contains(said, "gone-x") || !strings.Contains(said, `"dead-y" holds no live presence`) ||
		!strings.Contains(said, "17 of them are live") {
		t.Errorf("the block says %q, want gone-x unnamed, dead-y named and the seventeen live nodes past "+
			"the bound", said)
	}
}
