// Which nodes may run which seats, and what a node's row says of it. How the seats
// are spread over those nodes is spread_test.go's.
package placement

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// anywhere is the unconstrained placement, spelled out at every use site so
// the tests read the way a config does.
var anywhere = SeatPlacement{}

func seatsWith(p SeatPlacement, handles ...string) []Seat {
	out := make([]Seat, 0, len(handles))
	for _, h := range handles {
		out = append(out, Seat{Handle: h, Placement: p})
	}
	return out
}

// ── matching ─────────────────────────────────────────────────────────

func TestSeatPlacementMatches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		placement SeatPlacement
		nodeID    string
		labels    map[string]string
		want      bool
	}{
		{
			name:      "an empty placement matches everything",
			placement: anywhere,
			nodeID:    "whatever",
			want:      true,
		},
		{
			name:      "a node pin is exact",
			placement: SeatPlacement{Node: "sat-1"},
			nodeID:    "sat-1",
			want:      true,
		},
		{
			name:      "a node pin does not prefix match",
			placement: SeatPlacement{Node: "sat-1"},
			nodeID:    "sat-10",
			want:      false,
		},
		{
			name:      "a node pin rejects another node",
			placement: SeatPlacement{Node: "sat-1"},
			nodeID:    "core-1",
			want:      false,
		},
		{
			name:      "every label must match",
			placement: SeatPlacement{Labels: map[string]string{"zone": "eu", "gpu": "true"}},
			nodeID:    "n",
			labels:    map[string]string{"zone": "eu", "gpu": "true", "extra": "ok"},
			want:      true,
		},
		{
			name:      "a missing label fails",
			placement: SeatPlacement{Labels: map[string]string{"zone": "eu", "gpu": "true"}},
			nodeID:    "n",
			labels:    map[string]string{"zone": "eu"},
			want:      false,
		},
		{
			name:      "a differing label fails",
			placement: SeatPlacement{Labels: map[string]string{"zone": "eu", "gpu": "true"}},
			nodeID:    "n",
			labels:    map[string]string{"zone": "us", "gpu": "true"},
			want:      false,
		},
		{
			// A selector asking for an empty value must not match a node
			// that has never heard of the key — a missing key reads as the
			// zero value, and equality alone would place the seat anywhere.
			name:      "a required empty value still requires the key",
			placement: SeatPlacement{Labels: map[string]string{"zone": ""}},
			nodeID:    "n",
			labels:    map[string]string{"other": "x"},
			want:      false,
		},
		{
			name:      "a required empty value matches an empty value",
			placement: SeatPlacement{Labels: map[string]string{"zone": ""}},
			nodeID:    "n",
			labels:    map[string]string{"zone": ""},
			want:      true,
		},
		{
			// Both conditions, so a placement can only ever narrow.
			name:      "a node pin and labels are ANDed",
			placement: SeatPlacement{Node: "sat-1", Labels: map[string]string{"zone": "eu"}},
			nodeID:    "sat-1",
			labels:    map[string]string{"zone": "eu"},
			want:      true,
		},
		{
			name:      "the pin holding is not enough",
			placement: SeatPlacement{Node: "sat-1", Labels: map[string]string{"zone": "eu"}},
			nodeID:    "sat-1",
			labels:    map[string]string{"zone": "us"},
			want:      false,
		},
		{
			name:      "the labels holding are not enough",
			placement: SeatPlacement{Node: "sat-1", Labels: map[string]string{"zone": "eu"}},
			nodeID:    "sat-2",
			labels:    map[string]string{"zone": "eu"},
			want:      false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.placement.Matches(tc.nodeID, tc.labels); got != tc.want {
				t.Fatalf("Matches(%q, %v) = %v, want %v", tc.nodeID, tc.labels, got, tc.want)
			}
		})
	}
}

func TestSeatPlacementIsAnywhere(t *testing.T) {
	t.Parallel()

	if !anywhere.IsAnywhere() {
		t.Fatal("the zero placement must be anywhere")
	}
	if (SeatPlacement{Node: "n"}).IsAnywhere() {
		t.Fatal("a pin constrains")
	}
	if (SeatPlacement{Labels: map[string]string{"a": "b"}}).IsAnywhere() {
		t.Fatal("a selector constrains")
	}
}

// Two placements sharing a key share one fair share, so a collision would
// silently halve the share of both groups.
func TestSeatPlacementKeyIsInjective(t *testing.T) {
	t.Parallel()

	distinct := []SeatPlacement{
		anywhere,
		{Node: "a"},
		{Node: "b"},
		{Labels: map[string]string{"a": "b"}},
		{Labels: map[string]string{"a": "b", "c": "d"}},
		{Labels: map[string]string{"a=b": "c"}},
		{Labels: map[string]string{"a": "b=c"}},
		{Node: "a", Labels: map[string]string{"a": "b"}},
	}
	seen := map[string]SeatPlacement{}
	for _, p := range distinct {
		key := p.Key()
		if other, clash := seen[key]; clash {
			t.Fatalf("%v and %v collide on key %q", p, other, key)
		}
		seen[key] = p
	}

	// Label order is not part of the identity: two roles writing the same
	// selector must land in one group.
	a := SeatPlacement{Labels: map[string]string{"zone": "eu", "gpu": "true"}}
	b := SeatPlacement{Labels: map[string]string{"gpu": "true", "zone": "eu"}}
	if a.Key() != b.Key() {
		t.Fatalf("equal selectors keyed differently: %q vs %q", a.Key(), b.Key())
	}
}

func TestSeatPlacementString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		placement SeatPlacement
		want      string
	}{
		{anywhere, "anywhere"},
		{SeatPlacement{Node: "sat-1"}, "node=sat-1"},
		{SeatPlacement{Labels: map[string]string{"zone": "eu", "gpu": "true"}}, "labels=gpu=true,zone=eu"},
		{SeatPlacement{Node: "sat-1", Labels: map[string]string{"zone": "eu"}}, "node=sat-1 labels=zone=eu"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			if got := tc.placement.String(); got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}

// ── the role vocabulary ──────────────────────────────────────────────

func TestParseRoles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		values  []string
		want    []string
		wantErr bool
	}{
		{
			name:   "nil is every role",
			values: nil,
			want:   []string{"data", "gitlet", "ingress", "mail", "seats", "workers"},
		},
		{
			name:   "empty is every role",
			values: []string{},
			want:   []string{"data", "gitlet", "ingress", "mail", "seats", "workers"},
		},
		{
			name:   "one role is one role",
			values: []string{"seats"},
			want:   []string{"seats"},
		},
		{
			name:   "duplicates collapse",
			values: []string{"seats", "seats", "workers"},
			want:   []string{"seats", "workers"},
		},
		{
			// A typo'd role in a bootstrap file must not silently subtract a
			// duty from the fleet, so this half fails closed.
			name:    "the plausible typo is rejected",
			values:  []string{"seat"},
			wantErr: true,
		},
		{
			name:    "one bad name rejects the whole list",
			values:  []string{"seats", "nonsense"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseRoles(tc.values)
			if tc.wantErr {
				if !errors.Is(err, ErrUnknownRole) {
					t.Fatalf("ParseRoles(%v) error = %v, want ErrUnknownRole", tc.values, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRoles(%v): %v", tc.values, err)
			}
			if !slices.Equal(got.Names(), tc.want) {
				t.Fatalf("ParseRoles(%v) = %v, want %v", tc.values, got.Names(), tc.want)
			}
		})
	}
}

// What a node wrote of its roles as a list reads back as its presence does: a role of a newer build stays itself, and a node that says none does
// everything.
//
// Mutation: read a list as one name, or refuse one with a name that this build doesn't know.
func TestRolesReadBackFromTheirList(t *testing.T) {
	t.Parallel()
	for _, roles := range []RoleSet{Roles(RoleSeats), Roles(RoleData, RoleGitlet, RoleMail), DefaultRoles()} {
		if back := RolesOf(roles.String()); !back.Equal(roles) {
			t.Errorf("%q reads back as %q", roles, back)
		}
	}
	if newer := RolesOf("data,telepathy"); !newer.Has(RoleData) || newer.Has(RoleSeats) {
		t.Errorf("beside a role of a newer build a node does %q, want only what it says", newer)
	}
	if silent := RolesOf(""); !silent.Has(RoleSeats) {
		t.Errorf("a node that names none does %q, want every role", silent)
	}
}

// The Go-native half of "a presence row with no meta reads as the old
// behaviour": a caller that never set Roles gets a node that does
// everything, not one that does nothing and drops out of the denominator.
func TestUnsetRoleSetIsEveryRole(t *testing.T) {
	t.Parallel()

	var unset RoleSet
	for _, role := range Vocabulary() {
		if !unset.Has(role) {
			t.Fatalf("the unset role set must have %q", role)
		}
	}
	if !unset.Equal(DefaultRoles()) {
		t.Fatalf("unset = %v, want every role", unset.Names())
	}

	zero := NodeProfile{ID: "n1"}
	if !zero.RunsSeats() || !zero.RunsWorkers() || !zero.RunsIngress() || !zero.HoldsData() {
		t.Fatalf("a profile with no declared roles must do everything, got %v", zero.Roles.Names())
	}

	declared := NodeProfile{ID: "api", Roles: Roles(RoleIngress)}
	if declared.RunsSeats() {
		t.Fatal("an ingress-only node must not run seats")
	}
	// AND A PEER THAT DECLARES NOTHING HOLDS DATA. A row naming no roles
	// reads as every role, and reading it as stateless would drop a
	// member's position out of the trim's minimum.
	if !zero.HoldsData() {
		t.Fatal("a profile with no declared roles must hold data")
	}
	stateless := NodeProfile{ID: "agent", Roles: Roles(RoleSeats)}
	if stateless.HoldsData() {
		t.Fatal("a seats-only node must not hold data")
	}
}

// DefaultRoles hands out a fresh set precisely so a careless insert cannot
// redefine the default fleet-wide.
func TestDefaultRolesIsNotShared(t *testing.T) {
	t.Parallel()

	first := DefaultRoles()
	first["nonsense"] = struct{}{}
	if _, leaked := DefaultRoles()["nonsense"]; leaked {
		t.Fatal("DefaultRoles handed out shared state")
	}
}

// ── the node profile on the wire ─────────────────────────────────────

func TestProfileRoundTripsThroughLeaseMeta(t *testing.T) {
	t.Parallel()

	me := NodeProfile{
		ID:        "n1",
		Roles:     Roles(RoleSeats, RoleWorkers, RoleData),
		Labels:    map[string]string{"zone": "eu"},
		Broker:    BrokerMember,
		Held:      7,
		Withdrawn: true,
		Closed:    true,
		Starting:  true,
		Failing:   true,
		Room:      Load{CPU: 7500, Memory: 28_672},
		Failed: map[uuid.UUID]int{uuid.MustParse("0f1d4c07-6d2a-4e2b-9a3c-5b8e17d04c21"): 3,
			uuid.MustParse("6a9f1f0e-2f5b-4a55-8b8e-0a4f3f1f7b10"): 0},
		Lacks: []Thing{docker, npx},
	}

	back := FromMeta("n1", me.Meta())
	assertProfile(t, back, me)

	// The lease store round-trips meta through JSON, which turns []string
	// into []any and map[string]string into map[string]any. A reader that
	// only understood this build's own types would read every peer as
	// unset — that is, as a node doing everything.
	raw, err := json.Marshal(me.Meta())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	assertProfile(t, FromMeta("n1", decoded), me)
}

// A row that does not say. "Does everything, labelled with nothing" is the
// only safe reading — the alternative is a node with no roles, which drops a
// live peer out of the fleet, and the seats it holds with it.
func TestFromMetaOfARowThatDoesNotSayDoesEverything(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		meta map[string]any
	}{
		{"absent", nil},
		{"empty", map[string]any{}},
		{"other fields only", map[string]any{"zone": "eu"}},
		{"explicit nulls", map[string]any{"roles": nil, "labels": nil}},
		{"an empty role list", map[string]any{"roles": []any{}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			back := FromMeta("silent", tc.meta)
			if !back.Roles.Equal(DefaultRoles()) {
				t.Fatalf("roles = %v, want every role", back.Roles.Names())
			}
			if len(back.Labels) != 0 {
				t.Fatalf("labels = %v, want none", back.Labels)
			}
			if !back.RunsSeats() {
				t.Fatal("a row that does not say must still count as a seat runner")
			}
			if back.ID != "silent" {
				t.Fatalf("id = %q, want %q", back.ID, "silent")
			}
		})
	}
}

// A peer of a later build may run a role this one has never heard of. It has still
// said what it runs, so it is given no other: read as every role, it would be counted
// on for the agents, the data and the git repositories it does not have.
func TestAPeersUnknownRoleGivesItNoOther(t *testing.T) {
	t.Parallel()

	for name, roles := range map[string]any{
		"as this build writes a list": []string{"data", "nonsense"},
		"through JSON":                []any{"data", "nonsense"},
		"the unknown one first":       []any{"nonsense", "data"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			back := FromMeta("newer", map[string]any{"roles": roles})
			for _, role := range Vocabulary() {
				if has, want := back.Roles.Has(role), role == RoleData; has != want {
					t.Errorf("a node that lists data and a role nobody here knows has %q: %t, want %t", role, has, want)
				}
			}
			if got, want := back.Roles.String(), "data,nonsense"; got != want {
				t.Errorf("its roles are shown as %q, want what it listed: %q", got, want)
			}
		})
	}
}

// A peer's bad row must not take down the reader's sweep, and there is only
// one safe reading of one.
func TestFromMetaOfAMalformedRowDoesEverythingToo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		meta map[string]any
	}{
		{"roles as a bare string", map[string]any{"roles": "seats"}},
		{"no role name this build knows", map[string]any{"roles": []any{"nonsense"}}},
		{"a numeric role", map[string]any{"roles": []any{7}}},
		{"roles as a map", map[string]any{"roles": map[string]any{"seats": true}}},
		{"labels as a number", map[string]any{"labels": 7}},
		{"labels as a list", map[string]any{"labels": []any{"zone", "eu"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			back := FromMeta("weird", tc.meta)
			if !back.Roles.Equal(DefaultRoles()) {
				t.Fatalf("roles = %v, want every role", back.Roles.Names())
			}
			if len(back.Labels) != 0 {
				t.Fatalf("labels = %v, want none", back.Labels)
			}
		})
	}
}

// A label whose value is not a string still describes a real node; reading
// its other labels beats reading none of them.
func TestFromMetaCoercesLabelValues(t *testing.T) {
	t.Parallel()

	back := FromMeta("n", map[string]any{"labels": map[string]any{"zone": "eu", "rack": 7}})
	want := map[string]string{"zone": "eu", "rack": "7"}
	if !maps.Equal(back.Labels, want) {
		t.Fatalf("labels = %v, want %v", back.Labels, want)
	}
}

func TestFromLease(t *testing.T) {
	t.Parallel()

	profile := NodeProfile{ID: "n1", Roles: Roles(RoleSeats), Labels: map[string]string{"zone": "eu"}}
	lease := coord.Lease{Resource: coord.NodeResource("n1"), Meta: profile.Meta()}

	back, ok := FromLease(lease)
	if !ok {
		t.Fatal("a presence lease must read as a profile")
	}
	assertProfile(t, back, profile)

	// A caller sweeping the wrong prefix must not read a seat as a peer:
	// seats would fall to a node that does not exist.
	if _, ok := FromLease(coord.Lease{Resource: coord.SeatResource(
		uuid.MustParse("0f1d4c07-6d2a-4e2b-9a3c-5b8e17d04c21"))}); ok {
		t.Fatal("a seat lease must not read as a node profile")
	}
}

// ── who may run what ─────────────────────────────────────────────────

// The one placement failure that is otherwise invisible: the engine will not
// widen a selector to place a seat, so it has to say so.
func TestComputeReportsSeatsNoNodeMatches(t *testing.T) {
	t.Parallel()

	seats := []Seat{
		{Handle: "a", Placement: anywhere},
		{Handle: "gpu", Placement: SeatPlacement{Labels: map[string]string{"gpu": "true"}}},
		{Handle: "pinned", Placement: SeatPlacement{Node: "gone"}},
	}
	live := []NodeProfile{{ID: "n1"}, {ID: "n2"}}

	plan := Compute(seats, live[0], live)

	assertHandles(t, "unplaceable", plan.Unplaceable, []string{"gpu", "pinned"})
	assertHandles(t, "eligible", plan.Eligible, []string{"a"})
}

// ONLY THE NODES PLACING SEATS COUNT. One that serves the API or runs duties is
// live and never takes a seat, and one that has withdrawn gives back all it has:
// a seat that fell to either would wait for a node that never takes it, and one
// pinned to it would read as served. Each finds nothing for itself, and reports a
// seat nobody runs like every other node, without calling its peers' seats lost.
func TestComputeCountsOnlyTheNodesPlacingSeats(t *testing.T) {
	t.Parallel()

	out := NodeProfile{ID: "out", Withdrawn: true}
	api := NodeProfile{ID: "api", Roles: Roles(RoleIngress, RoleWorkers)}
	live := []NodeProfile{{ID: "n2"}, out, api, {ID: "n1"}}
	seats := append(seatsWith(anywhere, "a", "b"), seatsWith(SeatPlacement{Node: "out"}, "pin")...)

	for _, tc := range []struct {
		me       NodeProfile
		eligible []string
	}{
		{NodeProfile{ID: "n1"}, []string{"a", "b"}},
		{out, nil},
		{api, nil},
	} {
		t.Run(tc.me.ID, func(t *testing.T) {
			t.Parallel()
			plan := Compute(seats, tc.me, live)
			assertHandles(t, "nodes", nodeIDs(plan), []string{"n1", "n2"})
			assertHandles(t, "eligible", plan.Eligible, tc.eligible)
			assertHandles(t, "unplaceable", plan.Unplaceable, []string{"pin"})
		})
	}
}

// First sweep of the first node, and every store blip after. A node that is
// invisible to itself finds no node for any seat, so it claims nothing and
// reports every one unplaceable.
func TestComputeCountsThisNodeBeforeItsPresenceRowLands(t *testing.T) {
	t.Parallel()

	plan := Compute(seatsWith(anywhere, "a", "b"), NodeProfile{ID: "n1"}, nil)

	assertHandles(t, "nodes", nodeIDs(plan), []string{"n1"})
	assertHandles(t, "eligible", plan.Eligible, []string{"a", "b"})
	assertHandles(t, "unplaceable", plan.Unplaceable, nil)
}

// me is authoritative about itself. Its own presence row was written by its
// previous incarnation and can describe roles or labels this process no
// longer has; believing the row over the process would make a node claim
// seats it is no longer configured for.
func TestComputeIgnoresAStaleProfileForThisNode(t *testing.T) {
	t.Parallel()

	me := NodeProfile{ID: "n1", Labels: map[string]string{"zone": "us"}}
	stale := NodeProfile{ID: "n1", Labels: map[string]string{"zone": "eu"}}
	seats := []Seat{{Handle: "eu-seat", Placement: SeatPlacement{Labels: map[string]string{"zone": "eu"}}}}

	plan := Compute(seats, me, []NodeProfile{stale})

	assertHandles(t, "eligible", plan.Eligible, nil)
	assertHandles(t, "unplaceable", plan.Unplaceable, []string{"eu-seat"})

	// The same staleness in the other direction: a row claiming this node
	// runs seats does not resurrect a process that no longer does.
	quit := NodeProfile{ID: "n1", Roles: Roles(RoleIngress)}
	stalePlan := Compute(seatsWith(anywhere, "a"), quit, []NodeProfile{{ID: "n1"}})
	assertHandles(t, "nodes beside a stale row", nodeIDs(stalePlan), nil)
}

func TestComputeEligibilityFollowsPinsAndSelectors(t *testing.T) {
	t.Parallel()

	fleet := []NodeProfile{
		{ID: "core-1"},
		{ID: "sat-eu", Roles: Roles(RoleSeats), Labels: map[string]string{"zone": "eu"}},
		{ID: "sat-us", Roles: Roles(RoleSeats), Labels: map[string]string{"zone": "us"}},
	}
	seats := []Seat{
		{Handle: "free", Placement: anywhere},
		{Handle: "eu", Placement: SeatPlacement{Labels: map[string]string{"zone": "eu"}}},
		{Handle: "pinned", Placement: SeatPlacement{Node: "core-1"}},
		{Handle: "eu-pinned", Placement: SeatPlacement{Node: "sat-eu", Labels: map[string]string{"zone": "eu"}}},
		{Handle: "impossible", Placement: SeatPlacement{Node: "sat-us", Labels: map[string]string{"zone": "eu"}}},
	}

	tests := []struct {
		me           string
		wantEligible []string
	}{
		{"core-1", []string{"free", "pinned"}},
		{"sat-eu", []string{"free", "eu", "eu-pinned"}},
		{"sat-us", []string{"free"}},
	}

	for _, tc := range tests {
		t.Run(tc.me, func(t *testing.T) {
			t.Parallel()
			me := fleet[slices.IndexFunc(fleet, func(n NodeProfile) bool { return n.ID == tc.me })]
			plan := Compute(seats, me, fleet)
			assertHandles(t, "eligible", plan.Eligible, tc.wantEligible)
			// A pin ANDed with a selector its own node fails is a seat
			// nobody may run, and every node must say so.
			assertHandles(t, "unplaceable", plan.Unplaceable, []string{"impossible"})
		})
	}
}

// WHERE A SEAT MAY GO IS NARROWER THAN WHERE IT MAY BE: to a node that is not signed in for it
// only where none is, while one that has it there keeps it. One without what its work runs in
// may neither take nor keep it, and a seat that no node can run is reported as one that none
// matches is.
//
// Mutations: let it go wherever it may be; let it go nowhere while nobody is signed in; let a
// node keep it only where it might take it; count a node that cannot run it.
func TestComputeSaysWhereASeatMayGoAndWhereItMayStay(t *testing.T) {
	t.Parallel()
	const all = "n1 n2 n3"
	for _, tc := range []struct {
		name    string
		lacks   [3][]Thing
		to, may string // the nodes that may take it, and those that may have it
	}{
		{"nothing is missing", [3][]Thing{}, all, all},
		{"a tool server's program is", [3][]Thing{{npx}, {npx}}, all, all},
		{"n1 is not signed in", [3][]Thing{{signed, spare}}, "n2 n3", all},
		{"nobody is", [3][]Thing{{signed, spare}, {npx, signed, spare}, {signed, spare}}, all, all},
		{"n1 has no container, and n2 is not signed in", [3][]Thing{{docker}, {signed, spare}}, "n3", "n2 n3"},
		{"n1 has no container, and nobody else is signed in", [3][]Thing{{docker}, {signed, spare}, {signed, spare}}, "n2 n3", "n2 n3"},
		{"nobody has one", [3][]Thing{{docker}, {docker}, {docker}}, "", ""},
	} {
		seat := Seat{ID: uuid.New(), Handle: "x", Needs: coder}
		var nodes []NodeProfile
		for i, lacks := range tc.lacks {
			nodes = append(nodes, NodeProfile{ID: fmt.Sprintf("n%d", i+1), Lacks: lacks})
		}
		var takes, may []string
		for _, me := range nodes {
			plan := Compute([]Seat{seat}, me, nodes)
			if len(plan.Eligible) > 0 {
				may = append(may, me.ID)
			}
			takes = plan.Homes("x")
			if none := len(plan.Unplaceable) > 0; none != (tc.may == "") || none != (plan.Best("x") == Unfit) {
				t.Errorf("%s: unplaceable %v, and best served %v", tc.name, plan.Unplaceable, plan.Best("x"))
			}
		}
		if strings.Join(takes, " ") != tc.to || strings.Join(may, " ") != tc.may {
			t.Errorf("%s: it may go to %q and be on %q, want %q and %q", tc.name, takes, may, tc.to, tc.may)
		}
	}
}

// WHOEVER LOOKS AT THE FLEET FROM OUTSIDE reads the plan that its nodes go by, and is none of them: no seat
// may be on it, and it is another node's peer in nothing. What keeps a seat from a node is said of each that
// its placement names, and only of one that couldn't take it.
//
// Mutations, each red: count the one that asks as a node, or have it hold a seat; leave out a node that is
// there; name one that takes no seats as a home; say what keeps it from a node of another zone, from one that
// could take it, or by a tool.
func TestThePlanAsSeenFromOutsideTheFleet(t *testing.T) {
	t.Parallel()
	seats := append(seatsWith(anywhere, "free"), seatsWith(SeatPlacement{Node: "n3"}, "pinned")...)
	plan := Over(seats, []NodeProfile{{ID: "n1"}, {ID: "n2", Lacks: []Thing{docker}}, {ID: "n3", Withdrawn: true}})
	assertHandles(t, "held by whoever asks", plan.Eligible, nil)
	assertHandles(t, "without a node", plan.Unplaceable, []string{"pinned"})
	if got := plan.Homes("free"); !slices.Equal(got, []string{"n1", "n2"}) {
		t.Errorf("free may go to %q, want n1 and n2", got)
	}
	if got := plan.Homes("pinned"); len(got) != 0 {
		t.Errorf("pinned may go to %q, which takes no seats", got)
	}
	if may, starts := plan.Elsewhere(seats[0].ID); !may || !starts {
		t.Errorf("another node may run free: %v, and would start it: %v, want both", may, starts)
	}

	eu := map[string]string{"zone": "eu"}
	coding := Seat{Handle: "coding", Needs: coder, Placement: SeatPlacement{Labels: eu}}
	kept := Over([]Seat{coding}, []NodeProfile{
		{ID: "n1", Labels: eu, Lacks: []Thing{npx, spare, signed, docker}},
		{ID: "n2", Labels: eu, Lacks: []Thing{npx, spare, signed}},
		{ID: "n3", Labels: eu, Lacks: []Thing{npx}},
		{ID: "n4", Lacks: []Thing{docker}},
	}).KeptFrom(coding)
	if want := map[string][]Thing{"n1": {docker}, "n2": {signed, spare}}; !maps.EqualFunc(kept, want, slices.Equal) {
		t.Errorf("coding is kept from %v, want %v", kept, want)
	}
}

// Eligible keeps the order the seats came in, the org's and not a map's.
func TestComputePreservesSeatOrder(t *testing.T) {
	t.Parallel()

	eu := SeatPlacement{Labels: map[string]string{"zone": "eu"}}
	seats := []Seat{
		{Handle: "z", Placement: anywhere},
		{Handle: "m", Placement: eu},
		{Handle: "a", Placement: anywhere},
		{Handle: "b", Placement: eu},
	}
	me := NodeProfile{ID: "n1", Labels: map[string]string{"zone": "eu"}}

	// Repeated across runs: a plan built off Go's randomised map iteration
	// would drift between sweeps and make what a node does non-repeatable.
	for range 20 {
		plan := Compute(seats, me, []NodeProfile{me})
		assertHandles(t, "eligible", plan.Eligible, []string{"z", "m", "a", "b"})
	}
}

// ANOTHER NODE MAY RUN A SEAT, AND WOULD START IT NOW, ARE TWO ANSWERS: one that takes no seats, or
// lately failed this one, may run it yet. The node that asks is no other, and any one that would
// start it is enough.
//
// Mutation: count the node that asks; go by the first of the others, or the last; say of one that
// takes no seats that it would start it, or that it may not run it.
func TestAnotherNodeMayRunASeatItWouldNotStartNow(t *testing.T) {
	t.Parallel()
	seats := []Seat{
		{ID: seatID("free"), Handle: "free", Placement: anywhere},
		{ID: seatID("mine"), Handle: "mine", Placement: SeatPlacement{Node: "me"}},
		{ID: seatID("shut"), Handle: "shut", Placement: SeatPlacement{Node: "a"}},
		{ID: seatID("failed"), Handle: "failed", Placement: SeatPlacement{Node: "b"}},
		{ID: seatID("nobody's"), Handle: "nobody's", Placement: SeatPlacement{Node: "gone"}},
	}
	me := NodeProfile{ID: "me"}
	plan := Compute(seats, me, []NodeProfile{me, {ID: "a", Closed: true},
		{ID: "b", Failed: map[uuid.UUID]int{seatID("failed"): 1}}, {ID: "c", Closed: true}})
	for handle, want := range map[string][2]bool{"free": {true, true}, "mine": {}, "shut": {true, false},
		"failed": {true, false}, "nobody's": {}, "unknown": {}} {
		if may, starts := plan.Elsewhere(seatID(handle)); may != want[0] || starts != want[1] {
			t.Errorf("%s: another node may run it: %v, and would start it now: %v, want %v", handle, may, starts, want)
		}
	}
}

// A presence row that names no node cannot be placed on, and one node's two rows
// are one node.
func TestASeatWhoseEveryNodeTakesNoneNowIsSaidWithThem(t *testing.T) {
	t.Parallel()
	seats := seatsWith(SeatPlacement{}, "ceo")
	seats = append(seats, seatsWith(SeatPlacement{Node: "b"}, "pinned")...)
	nodes := []NodeProfile{{ID: "b", Closed: true}, {ID: "a", Closed: true}}
	said := func() string {
		plan := Over(seats, nodes)
		return fmt.Sprint(plan.Closed("ceo"), plan.Closed("pinned"), plan.Closed("nobody"))
	}
	if got := said(); got != "[a b] [b] []" {
		t.Errorf("with both taking none now: %s, want [a b] [b] []", got)
	}
	nodes[1].Closed = false
	if got := said(); got != "[] [b] []" {
		t.Errorf("with node-a taking some: %s, want [] [b] []", got)
	}
}

func TestComputeIgnoresAnonymousAndDuplicatePeers(t *testing.T) {
	t.Parallel()

	live := []NodeProfile{{ID: ""}, {ID: "n1"}, {ID: "n2"}, {ID: "n2"}}
	plan := Compute(seatsWith(anywhere, "a"), live[1], live)
	assertHandles(t, "nodes", nodeIDs(plan), []string{"n1", "n2"})
}

func TestComputeWithNoSeats(t *testing.T) {
	t.Parallel()

	plan := Compute(nil, NodeProfile{ID: "n1"}, []NodeProfile{{ID: "n1"}, {ID: "n2"}})
	assertHandles(t, "eligible", plan.Eligible, nil)
	assertHandles(t, "unplaceable", plan.Unplaceable, nil)
	assertHandles(t, "nodes", nodeIDs(plan), []string{"n1", "n2"})
}

// ── helpers ──────────────────────────────────────────────────────────

func assertHandles(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func assertProfile(t *testing.T, got, want NodeProfile) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("profile = %+v, want %+v", got, want)
	}
}

func nodeIDs(plan Plan) []string {
	var out []string
	for _, node := range plan.Nodes {
		out = append(out, node.ID)
	}
	return out
}

// PRESENCE IS A NODE'S PROFILE AND NOTHING ELSE, and a node with nothing more to
// say writes no key for it: how it stands is on every row of every beat, which a
// peer reads as the same whether it is absent or false.
func TestARowSaysOnlyWhatItsNodeHasToSay(t *testing.T) {
	t.Parallel()
	meta := NodeProfile{ID: "n1", Roles: Roles(RoleData)}.Meta()
	if got := slices.Sorted(maps.Keys(meta)); !slices.Equal(got, []string{"labels", "roles", HeldKey}) {
		t.Errorf("a row at rest carries %q, want its roles, labels and count alone", got)
	}
}

// HOW A NODE STANDS READS OFF ITS ROW ONLY AS A REAL TRUE, each by its own key. Anything
// else is the reading a build that never wrote the key gives (the node counts, takes seats and
// starts them), because a value this build cannot read must not take a node that is placing seats
// out of the fleet. Only one that has withdrawn stops counting: the others keep what they hold.
func TestHowANodeStandsReadsOnlyAsARealTrue(t *testing.T) {
	t.Parallel()
	for key, stands := range map[string]func(NodeProfile) bool{
		WithdrawnKey: func(n NodeProfile) bool { return n.Withdrawn },
		ClosedKey:    func(n NodeProfile) bool { return n.Closed },
		StartingKey:  func(n NodeProfile) bool { return n.Starting },
		FailingKey:   func(n NodeProfile) bool { return n.Failing },
	} {
		for _, raw := range []any{true, false, nil, "true", float64(1)} {
			got, want := FromMeta("node-a", map[string]any{key: raw}), raw == true
			said := 0
			for _, does := range []bool{got.Withdrawn, got.Closed, got.Starting, got.Failing} {
				if does {
					said++
				}
			}
			if stands(got) != want || want && said != 1 || !want && said != 0 {
				t.Errorf("%s = %v read as %+v", key, raw, got)
			}
			if !got.RunsSeats() || got.PlacesSeats() == (want && key == WithdrawnKey) {
				t.Errorf("%s = %v: the node places seats: %v", key, raw, got.PlacesSeats())
			}
		}
	}
}

// A NODE'S SEAT COUNT READS OFF ITS ROW, and a count it cannot read is zero.
//
// Peers sum these counts to learn whether any seat is free. The count arrives
// as an int from this process and as a float64 after a round trip through the
// lease store; anything else — absent, or not a whole non-negative number —
// reads as zero, which only ever sends the summing sweep to try.
func TestASeatCountReadsOffTheRowAndAnUnreadableOneIsZero(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  any
		want int
	}{
		"written here":       {raw: 3, want: 3},
		"after a round trip": {raw: float64(3), want: 3},
		"zero, said":         {raw: float64(0), want: 0},
		"absent":             {raw: nil, want: 0},
		"a string":           {raw: "3", want: 0},
		"negative":           {raw: float64(-1), want: 0},
		"a fraction":         {raw: 2.5, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			meta := map[string]any{}
			if tc.raw != nil {
				meta[HeldKey] = tc.raw
			}
			if got := FromMeta("node-a", meta).Held; got != tc.want {
				t.Fatalf("Held = %d, want %d", got, tc.want)
			}
		})
	}
}

// A ROOM READS WHOLE OR NOT AT ALL, and one that does not read is a node that says
// none, which is weighed by the others' mean: half of one would weigh the node by
// that half alone, and a zero would be a division by it.
func TestARoomReadsOffTheRowWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  any
		want Load
	}{
		"both":               {map[string]any{"cpu_millicores": float64(4000), "memory_mib": float64(8192)}, Load{4000, 8192}},
		"no memory":          {map[string]any{"cpu_millicores": float64(4000)}, Load{}},
		"no processor":       {map[string]any{"cpu_millicores": float64(0), "memory_mib": float64(8192)}, Load{}},
		"a negative half":    {map[string]any{"cpu_millicores": float64(-1), "memory_mib": float64(8192)}, Load{}},
		"halves of no count": {map[string]any{"cpu_millicores": "4", "memory_mib": "8Gi"}, Load{}},
		"one number":         {float64(4000), Load{}},
		"absent":             {nil, Load{}},
	} {
		if got := FromMeta("n1", map[string]any{RoomKey: tc.raw}).Room; got != tc.want {
			t.Errorf("%s: room = %+v, want %+v", name, got, tc.want)
		}
	}
}

// THE SEATS A NODE FAILED TO START READ ONE BY ONE: an entry that names no seat is
// dropped, one whose count cannot be read counts no more, and the rest still say what they say.
func TestTheFailedSeatsReadOffTheRowOneByOne(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("0f1d4c07-6d2a-4e2b-9a3c-5b8e17d04c21")
	other := uuid.MustParse("6a9f1f0e-2f5b-4a55-8b8e-0a4f3f1f7b10")
	got := FromMeta("n1", map[string]any{FailedKey: map[string]any{
		id.String(): float64(2), other.String(): "often", "somebody": float64(1)}}).Failed
	if want := (map[uuid.UUID]int{id: 2, other: 0}); !maps.Equal(got, want) {
		t.Errorf("failed = %v, want %v", got, want)
	}
	for _, raw := range []any{nil, "x", []any{id.String()}, map[string]any{}} {
		if got := FromMeta("n1", map[string]any{FailedKey: raw}).Failed; got != nil {
			t.Errorf("%v read as failed seats %v", raw, got)
		}
	}
}

// ── the broker kind on the wire ──────────────────────────────────────

// EVERY KIND A NODE ADVERTISES READS BACK AS ITSELF, through the JSON round
// trip the lease store puts every row through. A kind that came back as
// unknown would count a leaf as a member of every seal — safe, and a seal that
// waits on a node that can never acknowledge it.
func TestEveryAdvertisedBrokerKindRoundTrips(t *testing.T) {
	t.Parallel()
	for _, kind := range BrokerKinds() {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(NodeProfile{ID: "n1", Broker: kind}.Meta())
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if got := FromMeta("n1", decoded).Broker; got != kind {
				t.Fatalf("advertised %q, read back %q", kind, got)
			}
		})
	}
}

// A ROW THAT DOES NOT SAY IS UNKNOWN, NEVER A LEAF — a row with no kind, a
// value of the wrong type, a kind a newer build added. A leaf is the one
// reading that would let a member that runs be taken out of the broker's group,
// so it is the one a row that says nothing must never be given; unknown counts
// as a member there.
func TestABrokerKindTheRowDoesNotStateIsUnknownNeverALeaf(t *testing.T) {
	t.Parallel()
	for name, meta := range map[string]map[string]any{
		"a row with no kind":         {"roles": []any{"data"}},
		"no meta at all":             nil,
		"an empty string":            {"broker": ""},
		"a value of the wrong type":  {"broker": 7},
		"a list":                     {"broker": []any{"member"}},
		"a kind a newer build added": {"broker": "observer"},
		"another spelling":           {"broker": "Member"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := FromMeta("n1", meta).Broker
			if got != BrokerUnknown {
				t.Fatalf("read %q; a row that does not say must read as unknown", got)
			}
			if got.String() != "unknown" {
				t.Errorf("an unknown kind renders as %q, want \"unknown\" — an "+
					"empty cell reads as nothing to look at", got.String())
			}
		})
	}
}

// A PROFILE WITH NO KIND WRITES NONE, so absence stays the one way to say
// unknown and a profile nobody derived a kind for does not claim one.
func TestAnUnknownBrokerKindIsNotWritten(t *testing.T) {
	t.Parallel()
	if _, ok := (NodeProfile{ID: "n1"}).Meta()["broker"]; ok {
		t.Fatal("a profile with no broker kind advertised one")
	}
	if BrokerUnknown.Valid() {
		t.Fatal("unknown is valid: it would be written onto a presence row as a kind")
	}
}
