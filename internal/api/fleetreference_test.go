package api_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE REFERENCE'S GET /fleet EXAMPLE CARRIES EVERY FIELD THE ANSWER DOES, and
// none it does not — a node row, a seat row, a duty row, the activation and
// the answer's own top level, each compared both ways.
//
// The example is the only place a script author sees the answer whole. A field
// it lacks is one nobody builds an alert on; one it names that the answer does
// not send is an alert that never fires. So the answer is rendered with every
// optional field present (a whole node status, an apply record, an activation,
// an object-store record) and its keys are held to the example's, read by the
// same [exampleUnder] that holds the `objects` block to the renderer
// ([TestTheReferenceExampleIsTheRenderersOwnAnswer]).
func TestTheFleetReferenceExampleCarriesEveryFieldTheAnswerDoes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 23, 8, 14, 2, 0, time.UTC)
	backend := coordmemory.New()
	claim := func(resource, owner string, meta map[string]any) {
		t.Helper()
		if _, _, err := backend.TryAcquire(t.Context(), resource,
			coord.AcquireOptions{Owner: owner, TTL: time.Minute, Meta: meta},
		); err != nil {
			t.Fatal(err)
		}
	}
	// EVERY OPTIONAL HALF OF A STATUS PRESENT, so a field the renderer
	// omits when it is unset is still one this answer carries.
	logs := len(engine.Domains())
	claim(coord.NodeResource("core-1"), "core-1:8f2a", map[string]any{
		coord.StatusKey: coord.NodeStatus{
			InFlight: 1, Posture: "serve", StartedAt: at.Add(-12 * time.Minute),
			AppliersReady: logs, AppliersTotal: logs, AdminPosture: iam.AdminServe,
			// AN EVALUATED TABLE WITH ONE ALARM FIRING, the half a node
			// that has not evaluated its table yet leaves out.
			AlarmsEvaluated: true,
			Alarms:          []coord.AlarmMark{{Kind: "backup_age", Since: at.Add(-4 * time.Minute)}},
		}.Meta(),
		// AND A MACHINE WITHOUT WHAT TWO AGENTS NEED, which run nowhere, nor does a third
		// while this node takes none.
		placement.LacksKey: []any{"cell:container", "sign-in:claude"}, placement.ClosedKey: true,
	})
	waits := placement.Seat{ID: uuid.New(), Handle: "writer", Needs: placement.Needs{Work: [][]placement.Way{{{SignIn: "sign-in:claude"}}}}}
	was, _, err := backend.TryAcquire(t.Context(), coord.SeatResource(waits.ID),
		coord.AcquireOptions{Owner: "laptop-1:3c1d", TTL: time.Minute, Preferred: "laptop-1"})
	if err != nil || was == nil {
		t.Fatalf("premise: laptop-1 held no writer: %v", err)
	}
	if _, err := backend.Release(t.Context(), was.Resource, was.Owner, was.Epoch); err != nil {
		t.Fatal(err)
	}
	seat := uuid.New()
	claim(coord.SeatResource(seat), "core-1:8f2a", nil)
	claim(coord.WorkerResource("maintenance"), "core-1:8f2a", nil)

	plane := coordmemory.NewFleet()
	if err := plane.PutSeatBoxUse(t.Context(), coord.SeatBoxUse{Seat: seat, Boxes: []coord.BoxUse{
		{CPUMillicores: 3900, CPUAverageMillicores: 800, MemoryMiB: 3171, At: at}}}); err != nil {
		t.Fatal(err)
	}
	// AND WHAT ITS MACHINE IS DOING, and what the boxes on Kubernetes use, every
	// figure measured, on the status record the node wrote under its presence.
	present, err := backend.ListLive(t.Context(), coord.ClassNode)
	if err != nil || len(present) != 1 {
		t.Fatalf("premise: the fleet's presence reads %+v, %v; want core-1's", present, err)
	}
	if err := coordtest.PutNodeStatus(t.Context(), plane, coord.NodeStatusRecord{Node: "core-1",
		Epoch: present[0].Epoch, At: at, Machine: wholeReading(at), BoxPods: wholeBoxPods(at)}); err != nil {
		t.Fatal(err)
	}
	published, err := plane.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-7", Payload: []byte("{}"), At: at, Summary: "Add the support unit",
		Origin: coord.RevisionOrigin{Author: "maya", AuthorKind: "operator", Source: "api",
			CreatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := plane.RecordApply(t.Context(), coord.NodeApply{
		NodeID: "core-1", Epoch: published.Epoch, RevisionID: "rev-7",
		Applied: published.Epoch, Serving: "rev-7", Boots: "rev-7",
		Status: string(configplane.StatusOK), UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}

	registry := queries.NewRegistry()
	queries.Register(registry, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Coord: backend, Plane: plane, NodeStatuses: plane, SeatUses: plane, Objects: agreedNATS{plane}, NodeID: "core-1",
		PlacementSeats: func() []placement.Seat {
			return []placement.Seat{{ID: uuid.New(), Handle: "gpu-eng", Placement: placement.SeatPlacement{Labels: map[string]string{"gpu": "true"}}},
				{ID: uuid.New(), Handle: "qa", Needs: placement.Needs{
					Work: [][]placement.Way{{{In: []placement.Thing{"cell:container"}}}}}}, {ID: uuid.New(), Handle: "support"}, waits}
		},
		FleetNodes:   &fakeFleetNodes{away: []engine.AwayNode{wholeAwayNode(at)}},
		NodeRemovals: &fakeNodeRemovals{removals: []engine.NodeRemovalView{wholeNodeRemoval(at)}},
		NodeJoins:    &fakeNodeJoins{joins: []engine.NodeJoinView{wholeNodeJoin(at)}},
		// AND ONE ALARM ABOUT A TOOL SERVER, which is no node's.
		AlarmRuns: func() *coord.AlarmRuns {
			return &coord.AlarmRuns{Runs: []coord.AlarmRun{{Kind: "mcp_server_failing", Entry: "linear",
				Since: at.Add(-4 * time.Minute), Stands: true}}}
		},
		Now: func() time.Time { return at },
	})
	// ASKED AS A CREDENTIAL HOLDING ADMIN, which the fleet view takes: this
	// case is about the answer's shape rather than about who may read it.
	asker := iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: iam.TokenLogin("ops"), Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
	})
	data, err := registry.Answer(asker, "fleet", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var rendered map[string]any
	if err := json.Unmarshal(raw, &rendered); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "reference",
		"api-endpoints.md"))
	if err != nil {
		t.Fatal(err)
	}
	documented := exampleUnder(t, string(page), "### `GET /fleet`")

	// A DATA NODE APPLIES EVERY REGISTERED LOG, so the example's node, one
	// serving with every applier up, shows as many as the engine registers.
	// Typed by hand the figure falls behind the register, which every log a
	// release adds grows.
	node := firstEntry(t, documented, "nodes")
	for _, field := range []string{"appliers_ready", "appliers_total"} {
		if got := node[field]; got != float64(logs) {
			t.Errorf("the example's node shows %s %v, want %d: a data node applies "+
				"every log engine.Domains() registers", field, got, logs)
		}
	}

	holdFields(t, "the answer", documented, rendered)
	for _, list := range []string{"nodes", "alarms", "seats", "duties"} {
		holdFields(t, "a row of "+list, firstEntry(t, documented, list),
			firstEntry(t, rendered, list))
	}
	activation, _ := rendered["activation"].(map[string]any)
	example, _ := documented["activation"].(map[string]any)
	holdFields(t, "the activation", example, activation)
	holdEveryField(t, "a node's machine", node["machine"], firstEntry(t, rendered, "nodes")["machine"])
	holdEveryField(t, "what a node lacks", node["lacks"], firstEntry(t, rendered, "nodes")["lacks"])
	holdEveryField(t, "an agent that runs nowhere", documented["unplaceable"], rendered["unplaceable"])
	holdEveryField(t, "a seat's last runs", firstEntry(t, documented, "seats")["last_runs"],
		firstEntry(t, rendered, "seats")["last_runs"])
	holdEveryField(t, "the boxes on Kubernetes", documented["box_pods"], rendered["box_pods"])
	holdEveryField(t, "a node away", documented["away"], rendered["away"])
	holdEveryField(t, "a removed node", documented["removals"], rendered["removals"])
	holdEveryField(t, "a server that joins", documented["joins"], rendered["joins"])
}

// wholeNodeJoin is a server's join with everything there is to say of one, none of it zero, as [wholeNodeRemoval] is of a removal.
func wholeNodeJoin(at time.Time) engine.NodeJoinView {
	return engine.NodeJoinView{ID: "7k3m9qxv", Step: nodejoin.Asked, By: "jane-founder", ByKind: iam.ActorHuman, OperatorID: "session:0f3c", At: at,
		Until: at, Machine: &nodejoin.Machine{Name: "build-box", System: "linux", Arch: "amd64", Cores: 8, Memory: 32 << 30, Version: "v0.2.0"},
		From: "203.0.113.7", AskedAt: &at, Characters: "K7QF-2M9D", Node: "build-box"}
}

// wholeNodeRemoval is a node's removal with everything there is to say of one, none of it zero, as [wholeAwayNode] is
// of a node away.
func wholeNodeRemoval(at time.Time) engine.NodeRemovalView {
	return engine.NodeRemovalView{Node: "core-3", Step: coord.RemovalMoves, By: "jane-founder", ByKind: iam.ActorHuman,
		OperatorID: "session:0f3c", At: at, Now: true, WithoutRoles: true, WithoutCopies: true, StaysOut: true, Copies: 12, Since: at,
		Waits: "core-3 is down, and nothing else has a copy of CREWLET_TRACKER_LOG", Unless: coord.LosesCopies, Behind: "core-2"}
}

// wholeAwayNode is a node away with everything there is to say of one, none of it zero,
// as [wholeReading] is of a machine.
func wholeAwayNode(at time.Time) engine.AwayNode {
	return engine.AwayNode{Node: "core-2", Peer: "k1Xq0RD8", Reason: coord.AwayRestart, State: coord.AwayWaiting,
		By: "jane-founder", ByKind: iam.ActorHuman, OperatorID: "session:0f3c", Since: at, InFlight: 1,
		Waits: "core-3 is still catching up on 2 streams", Overdue: true,
		Warning: "it no longer writes its copy of 1 stream, and it may be the last whole one",
		Failed:  &engine.AwayFailure{Error: "address already in use", Version: "v0.2.0", Tries: 3, Since: at, NextTry: at}}
}

// wholeBoxPods is a reading of the boxes on Kubernetes with every figure there is, none
// zero, as [wholeReading] is of a machine.
func wholeBoxPods(at time.Time) *coord.BoxPods {
	taken := &coord.QuotaTaken{Used: 1, Hard: 2}
	return &coord.BoxPods{At: at, Runs: 1, Checks: 1, Questions: 1, Measured: 2, Cores: new(0.5), Memory: new(int64(1 << 30)),
		Quota: &coord.BoxQuota{Pods: taken, RequestsCores: taken, RequestsMemory: taken, LimitsCores: taken,
			LimitsMemory: taken}}
}

// wholeReading is a reading with every figure a machine can give, none zero: one
// left out here would be a figure the reference never names.
func wholeReading(at time.Time) *machine.Reading {
	share, bytes := 0.5, int64(1<<30)
	uses := machine.Share{Cores: &share, Memory: &bytes}
	return &machine.Reading{At: at,
		CPU: &machine.CPU{Cores: 8, Limited: true, Used: &share, IOWait: &share, Steal: &share,
			LoadAverage: &[3]float64{1, 2, 3}},
		Memory: &machine.Memory{Total: bytes, Used: bytes, Available: bytes, Limited: true, SwapTotal: &bytes,
			SwapUsed: &bytes},
		Volumes: []machine.Volume{{Mount: "/", Holds: []machine.Holding{machine.HoldsStore}, Total: bytes,
			Used: bytes, Free: bytes, Read: &bytes, Written: &bytes}},
		Network:  &machine.Network{In: bytes, Out: bytes},
		Pressure: &machine.Pressure{CPU: &share, Memory: &share, IO: &share},
		Crewlet: &machine.Crewlet{Engine: uses, Runs: &machine.Together{Count: 1, Share: uses},
			Checks: &machine.Together{Count: 1, Share: uses},
			Boxes: []machine.Box{{ID: "b1", Agent: "dana", TurnID: "t1", Share: uses},
				{ID: "b2", Check: "c1", Share: uses}}},
		System: machine.System{OS: "Debian GNU/Linux 12", Kernel: "Linux 6.8", Arch: "arm64", BootedAt: at}}
}

// EVERYTHING THERE IS TO GIVE IS IN [wholeReading], [wholeBoxPods], [wholeAwayNode] AND
// [wholeNodeRemoval], so the reference is held to all of it: a field added to [machine.Reading],
// [coord.BoxPods], [engine.AwayNode] or [engine.NodeRemovalView] is one the example has to name too.
func TestTheReferencesReadingsHaveEveryFigure(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, whole := range map[string]any{"wholeReading": *wholeReading(now), "wholeBoxPods": *wholeBoxPods(now),
		"wholeAwayNode": wholeAwayNode(now), "wholeNodeRemoval": wholeNodeRemoval(now)} {
		for path, v := range leaves(reflect.ValueOf(whole)) {
			if v.IsZero() {
				t.Errorf("%s leaves %s out, so the reference's example is never held to it", name, path)
			}
		}
	}
}

// THE DASHBOARD HAS WORDS FOR EVERYTHING A VOLUME HOLDS, and for nothing the
// engine never says: one it does not know it draws as the engine spells it.
func TestTheDashboardKnowsEverythingAVolumeHolds(t *testing.T) {
	t.Parallel()
	var holds []string
	for _, h := range machine.Holdings {
		holds = append(holds, string(h))
	}
	holdStrings(t, clientsource.Tree(t), "MACHINE_HOLDINGS", holds, "thing a volume holds")
}

// leaves is every field v's structs, pointers and lists lead to, by its path; a
// nil pointer or an empty list is one itself. A list's entry holds a field where
// any of them does: a box is a run's or a check's, never both.
func leaves(v reflect.Value) map[string]reflect.Value {
	out := map[string]reflect.Value{}
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
		return leaves(v.Elem())
	case v.Kind() == reflect.Slice && v.Len() > 0:
		for i := range v.Len() {
			for path, leaf := range leaves(v.Index(i)) {
				if held, seen := out[path]; !seen || held.IsZero() {
					out[path] = leaf
				}
			}
		}
		return out
	case v.Kind() != reflect.Struct || v.Type() == reflect.TypeFor[time.Time]():
		return map[string]reflect.Value{"": v}
	}
	for i := range v.NumField() {
		for path, leaf := range leaves(v.Field(i)) {
			out[strings.TrimSuffix(v.Type().Field(i).Name+"."+path, ".")] = leaf
		}
	}
	return out
}

// holdEveryField is [holdFields] of two objects and of every object and list of
// objects inside them, each list by the fields its entries hold between them.
func holdEveryField(t *testing.T, what string, documented, rendered any) {
	t.Helper()
	doc, isDoc := heldFields(documented)
	got, isGot := heldFields(rendered)
	if isDoc != isGot {
		t.Errorf("%s is %v in the reference and %v in the answer: one of them is no object", what, documented, rendered)
	}
	if !isDoc || !isGot {
		return
	}
	holdFields(t, what, doc, got)
	for key := range got {
		holdEveryField(t, what+"'s "+key, doc[key], got[key])
	}
}

// heldFields is an object's fields, or those a list of objects hold between them,
// and false for what is neither.
func heldFields(v any) (map[string]any, bool) {
	list, isList := v.([]any)
	if !isList {
		object, isObject := v.(map[string]any)
		return object, isObject
	}
	all := map[string]any{}
	for _, entry := range list {
		object, isObject := entry.(map[string]any)
		if !isObject {
			return nil, false
		}
		maps.Copy(all, object)
	}
	return all, len(list) > 0
}

// firstEntry is the first object in one of an answer's lists.
func firstEntry(t *testing.T, answer map[string]any, list string) map[string]any {
	t.Helper()
	entries, _ := answer[list].([]any)
	if len(entries) == 0 {
		t.Fatalf("%s carries no row to compare", list)
	}
	first, ok := entries[0].(map[string]any)
	if !ok {
		t.Fatalf("the first of %s is %#v, not an object", list, entries[0])
	}
	return first
}

// holdFields fails for every field one side carries and the other does not.
func holdFields(t *testing.T, what string, documented, rendered map[string]any) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(rendered)) {
		if _, ok := documented[key]; !ok {
			t.Errorf("%s carries %q and the reference's example does not", what, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(documented)) {
		if _, ok := rendered[key]; !ok {
			t.Errorf("the reference's example names %q on %s, which does not carry it", key, what)
		}
	}
}

// agreedNATS is the fleet's object-store record as a node that agreed the
// default `nats` store at boot reads it — [engine.Backends.ObjectCollection]'s
// reading, which only a node's backends hold the agreed identity for.
type agreedNATS struct{ records engine.CollectionRecords }

func (a agreedNATS) ObjectCollection(ctx context.Context) (engine.CollectionReport, bool, error) {
	return engine.ObjectCollection(ctx, a.records, "nats")
}
