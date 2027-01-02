// Package placement is the vocabulary a node's declaration and a seat's
// constraint share: what a process is willing to do (node.roles, node.labels)
// and where a seat is allowed to run (role.placement).
//
// It imports nothing from the engine but coord, so the config layer that
// PARSES this vocabulary and the seat host that DECIDES with it can both
// depend on it. Two layers that disagree about a name never raise — they
// quietly do different things, which is the same reason the topic grammar
// lives in exactly one place.
//
// Everything here works over plain data. No I/O, no goroutines, and no clock but
// the instant a caller hands in: the seat host is testable precisely because the
// arithmetic it runs every sweep can be exercised without a store.
//
// # Seats are spread by load, not by number
//
// One agent reads and writes text and another builds and tests a large project, so
// an even number of seats a node is an uneven fleet (ADR-3245). A node's LEVEL is how
// full its seats leave it: the more of two shares, the processor time they use of the
// cores it has for runs and the memory they use of its memory ([Load]). What a seat uses
// is what its runs used on average over the last days, and a little for being held at
// all; what a node has for runs is what its row says ([NodeProfile.Room]).
//
// NOBODY DECIDES FOR ANOTHER. Every node works the whole fleet's arrangement out
// from the same tables (the rows, the seats' leases, what each seat's runs used) and
// does only its own part of it ([Spread]): it takes the free seats that fall to it,
// and gives away those of its own the fleet is better off with elsewhere. So there
// is no coordinator to elect, and no stored plan to outlive the fleet it was made
// for. The lease alone says who holds a seat: two nodes that read the tables a
// moment apart cost one refused claim.
//
// # A free seat falls to one node
//
// To the node its lease last named, unless another would be under three quarters as
// full with it; else to the one it leaves least full. The seats are dealt in one
// order, those with the fewest nodes to serve them first and then the heaviest, each
// counted where it last was until it is dealt and on its new node from then on. Every
// seat some live node may run falls to one, so a seat pinned to a node is never
// crowded out of it.
//
// WHAT A NODE WILL NOT TAKE IT SAYS ITSELF, in its row: that it takes no seat now
// ([NodeProfile.Closed]), and which it failed to start or could not keep
// ([NodeProfile.Failed]), so that those fall to another. Its peers judge one thing for
// themselves: a seat still free after [Wait] falls to the next node, for as long as it
// stays free. A node that takes none now is waited for just as long where the seat was
// its own, and one that goes on taking others for longer: to [Patience] where another is
// ready for one, or the last of many slow starts would wait for minutes. In simulated
// restarts of a whole fleet, its nodes ready within 20 seconds of each other, every agent
// went back where it was; two in three did where nobody waited for the slower nodes, and two
// in five without the hint.
//
// A FAILURE COUNTS FOR LONGER EACH TIME ([Failures]), so that a seat its node
// cannot start is tried there once a day at the end and not at every chance. Another
// node takes it first meanwhile. While it is free, or being tried again, such a seat
// weighs nothing: it falls from node to node, and every other seat's answer would move
// along with it.
//
// # An agent goes where what it works with is
//
// No two machines need be alike (ADR-4657): one has Docker and the other a model's harness, or only
// one is signed in to a vendor. So a node's row says what its machine LACKS of what the company's
// seats need ([NodeProfile.Lacks]), and a company says what each needs ([Needs]), the same to
// every node. From the two comes how well a node serves a seat ([Fit]), which goes before how
// full it is: a node that cannot run the seat's work holds it no longer, and a seat that
// another serves better is given there, whatever room either has. Of a part of the work that
// more than one model can do, as each member of an LLM fleet can, one is enough ([Way]).
//
// WHAT A ROW SAYS IS WHAT IS MISSING, never what is there: a row that says nothing is that of
// a node which has not looked yet, and it is dealt seats like any other.
//
// A MISSING SIGN-IN KEEPS A SEAT FROM COMING, NOT FROM STAYING. Its turns would be refused, and
// an agent that is refused twice stands still until a person resumes it, while one that waits
// for its node goes on by itself ([Plan.Waits]), for as long as that is to come back: none waits
// for a node that somebody removed. Where nobody is signed in there is nowhere better, so it runs
// as it always did, and says what it is refused.
//
// # A seat is given away where that is worth an interrupted agent
//
// Only where both nodes end up less full than the giving one was, and the taking one
// under three quarters of it. Without a margin that wide, agents whose load drifts
// from one week to the next are passed back and forth for a gain nobody would notice.
// The moves are worked out in one order for the whole fleet, the fullest node's
// first, and a node makes its own once they hold of the fleet as it is, or two nodes
// would each give the same emptier one a seat. THE GIVER NAMES THE TAKER in the
// seat's lease as it lets go, so that every node deals the free seat to that one.
//
// ONLY TO A NODE THAT WILL START IT, or that is an agent stopped for nothing: one that
// takes seats, has started one since it last failed ([NodeProfile.Failing]), lately
// failed neither this seat nor to take one that was its own ([Rest]). And one seat at a
// time, to a node whose level is not about to change: while it is starting seats, or a
// free one falls to it, it looks emptier than it is and would be given several. So where
// such a node would draw the seat once it is free, it is given to no other in its place.
//
// # Who counts
//
// The live nodes PLACING seats: they run seats, and have not withdrawn
// ([NodeProfile.Withdrawn]). A seat only others may run is unplaceable, and is
// reported rather than believed served.
package placement

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// NodeRole is what a process is willing to do for the company. A node
// declares a subset; declaring nothing means all of them, which is the
// single-process deployment and the shape every config had before a fleet
// was possible.
type NodeRole string

const (
	// RoleData keeps the company's durable state on this node's own disk: a
	// copy of the replicated estate and the node's own database. A node
	// WITHOUT it keeps nothing that has to outlive it: its store is scratch,
	// and it reads and writes the company's tracker, knowledge base and chat
	// through a data node. It is what a small, disposable agent node runs.
	//
	// IT SAYS NOTHING ABOUT THE BROKER. Whether this node's broker is a
	// member of the fleet's JetStream cluster, a leaf of it or a client of
	// an external one is its [BrokerKind], derived from the stream block;
	// a question about who holds broker state asks that, never this.
	RoleData NodeRole = "data"

	// RoleGitlet serves Gitlet: the company's git repositories, over smart
	// HTTP at /git/ on the API listener, with a disposable cache of them on
	// this node's disk (internal/gitlet/cache). It needs RoleIngress, whose
	// listener it is served on (and so RoleData). It does nothing for a company
	// without code.backend: gitlet, so the unmanned-role check asks whether it
	// is NEEDED first (seat.Config.RoleNeeded).
	//
	// A NODE THAT DECLARES NO ROLES HAS IT, like every role. A node that LISTS
	// its roles serves Gitlet only where the list names it, so adding the role
	// to the vocabulary changes no listed node's behaviour.
	RoleGitlet NodeRole = "gitlet"

	// RoleIngress terminates inbound traffic: the HTTP API, the dashboard,
	// and the webhooks every integration posts to. A fleet with none of
	// these still runs its agents and never hears from the outside world.
	RoleIngress NodeRole = "ingress"

	// RoleMail makes the node a mail server: it takes the agents' email from the
	// mail servers of others, on a port of its own, and sends what they write
	// (internal/engine's emaildoor.go). It needs RoleData. It does nothing for a
	// company without email, so the unmanned-role check asks whether it is NEEDED
	// first (seat.Config.RoleNeeded).
	//
	// A NODE THAT DECLARES NO ROLES HAS IT, like every role, and still takes no
	// email unless `email.server_name` points to it. One that LISTS its roles is a
	// mail server only where the list names it.
	RoleMail NodeRole = "mail"

	// RoleSeats runs agents: claims seat leases, spawns the instances,
	// consumes the inboxes, executes turns. It is the only role this
	// package spreads anything over.
	RoleSeats NodeRole = "seats"

	// RoleWorkers runs the company-wide singleton duties behind
	// worker:{duty} leases — the scheduler tick, the maintenance sweep, the
	// launch-node watch, the integration reconcile, the atlas collect duty,
	// the atlas wake duty, the state logs' trim, the identity sweep, the
	// object store's collector, the storage count, the fleet settings duty,
	// the node removals, the files' move, the key renewal, the
	// trash reaper, Chatlet's message horizon, the code-retention duty,
	// the box meter, the machine history and the delegated decisions sweep.
	// Exactly one node does each at a time; a fleet with none of these does
	// none of them.
	RoleWorkers NodeRole = "workers"
)

// allRoles is the vocabulary, in the order a profile is written to the wire.
// Alphabetical, so two nodes describing the same role set produce byte-equal
// meta.
var allRoles = []NodeRole{RoleData, RoleGitlet, RoleIngress, RoleMail, RoleSeats, RoleWorkers}

// Vocabulary is every role, in wire order — a fresh slice per call.
//
// EXPORTED SO NOTHING WRITES THE LIST AGAIN. The fleet's unmanned-role check
// walked a copy of its own, and a copy is how a fourth role reaches every
// node's config and no node's warning about nobody holding it.
func Vocabulary() []NodeRole { return slices.Clone(allRoles) }

// ErrUnknownRole reports a role name that is not in the vocabulary. Config
// loading wraps it; nothing branches on it beyond refusing to boot.
var ErrUnknownRole = errors.New("unknown node role")

// RoleSet is the set of roles a node has declared.
//
// THE NIL SET MEANS EVERY ROLE, not none, deliberately breaking Go's "a nil map
// reads as empty": a peer whose row this build cannot read would otherwise drop
// out of the nodes the seats are spread over, and every other node would count the
// seats it holds as nobody's. "Declared nothing" and "does nothing" must never be
// the same answer.
// An empty non-nil set reads the same way, and a "roles": [] row round-trips to
// every role. Treat a RoleSet as immutable once it is in a profile.
type RoleSet map[NodeRole]struct{}

// DefaultRoles returns the every-role set an undeclared node resolves to.
// It is a function, not a package var, because a shared mutable set would be
// one careless insert away from redefining the default fleet-wide.
func DefaultRoles() RoleSet {
	out := make(RoleSet, len(allRoles))
	for _, r := range allRoles {
		out[r] = struct{}{}
	}
	return out
}

// Roles builds a set from explicit roles. Passing none yields the nil set,
// which reads as every role.
func Roles(roles ...NodeRole) RoleSet {
	if len(roles) == 0 {
		return nil
	}
	out := make(RoleSet, len(roles))
	for _, r := range roles {
		out[r] = struct{}{}
	}
	return out
}

// Has reports whether the node performs this role, resolving the unset set
// to every role.
func (s RoleSet) Has(role NodeRole) bool {
	if len(s) == 0 {
		return true
	}
	_, ok := s[role]
	return ok
}

// Names returns the declared roles as sorted strings — the wire form, and
// what a log line should carry.
func (s RoleSet) Names() []string {
	if len(s) == 0 {
		s = DefaultRoles()
	}
	// Every member, including one outside the vocabulary that a caller
	// built by hand: a profile that logs differently from how it behaves is
	// worse than one that logs something odd.
	out := make([]string, 0, len(s))
	for r := range s {
		out = append(out, string(r))
	}
	slices.Sort(out)
	return out
}

// Equal compares two sets by what they MEAN, so the unset set equals an
// explicit every-role set.
func (s RoleSet) Equal(other RoleSet) bool {
	return slices.Equal(s.Names(), other.Names())
}

// String renders the set for logs.
func (s RoleSet) String() string { return strings.Join(s.Names(), ",") }

// RolesOf reads what [RoleSet.String] wrote of a peer, by the rules of its presence ([FromMeta]).
func RolesOf(list string) RoleSet { return rolesFromMeta(strings.Split(list, ",")) }

// ParseRoles coerces role names from config, defaulting to every role.
//
// This half of the vocabulary fails CLOSED: an unknown name is an error
// rather than a skipped entry, because a typo'd role in a bootstrap file
// would otherwise silently subtract a duty from the fleet — nobody serving
// ingress, or nobody running the scheduler, with no single node's config
// looking wrong. Reading the same vocabulary back off a PEER's presence row
// fails open, for the opposite reason; see [FromMeta].
func ParseRoles(values []string) (RoleSet, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(RoleSet, len(values))
	for _, v := range values {
		role := NodeRole(v)
		if !slices.Contains(allRoles, role) {
			return nil, fmt.Errorf("%w: %q", ErrUnknownRole, v)
		}
		out[role] = struct{}{}
	}
	return out, nil
}

// SeatPlacement is where a seat may run. The zero value is "anywhere", which
// is what a role with no placement key means.
//
// Node pins to one node id; Labels requires every pair to be present and
// equal on the node. Give both and both must hold — the conditions are
// ANDed, so a placement can only ever narrow.
//
// Its JSON is the wire shape every answer that carries a placement sends
// (the fleet's unplaceable seats, a role): lower-case keys, and no key for a
// half the seat does not constrain.
type SeatPlacement struct {
	// Node is an exact node id, or empty for no pin.
	Node string `json:"node,omitempty"`
	// Labels are required node labels, compared exactly. Treat as
	// immutable.
	Labels map[string]string `json:"labels,omitempty"`
}

// IsAnywhere reports whether the placement constrains nothing.
func (p SeatPlacement) IsAnywhere() bool { return p.Node == "" && len(p.Labels) == 0 }

// Matches reports whether a node with these labels may run the seat.
//
// A required label must be PRESENT and equal, never merely equal to the
// zero value a missing key reads as: a selector asking for an empty value
// would otherwise match every node that has never heard of the key.
func (p SeatPlacement) Matches(nodeID string, labels map[string]string) bool {
	if p.Node != "" && p.Node != nodeID {
		return false
	}
	for k, want := range p.Labels {
		got, ok := labels[k]
		if !ok || got != want {
			return false
		}
	}
	return true
}

// Key is the placement's identity: seats with the same key may run on the same
// nodes. Quoting each half keeps the encoding injective, so two different
// placements cannot collide into one and send each other's seats astray.
func (p SeatPlacement) Key() string {
	var b strings.Builder
	b.WriteString(strconv.Quote(p.Node))
	for _, k := range slices.Sorted(maps.Keys(p.Labels)) {
		b.WriteByte('\n')
		b.WriteString(strconv.Quote(k))
		b.WriteByte('=')
		b.WriteString(strconv.Quote(p.Labels[k]))
	}
	return b.String()
}

// String renders the constraint for an operator: this is what the host puts
// in seats_unplaceable, and it is the whole diagnosis when a seat is served
// by nobody.
func (p SeatPlacement) String() string {
	var parts []string
	if p.Node != "" {
		parts = append(parts, "node="+p.Node)
	}
	if len(p.Labels) > 0 {
		pairs := make([]string, 0, len(p.Labels))
		for _, k := range slices.Sorted(maps.Keys(p.Labels)) {
			pairs = append(pairs, k+"="+p.Labels[k])
		}
		parts = append(parts, "labels="+strings.Join(pairs, ","))
	}
	if len(parts) == 0 {
		return "anywhere"
	}
	return strings.Join(parts, " ")
}

// NodeProfile is a live node as its peers see it: what it does and its labels.
//
// It rides on the node's own presence lease (node:{id}) so every peer can
// answer "who is eligible for this seat" with no membership service. A node
// PRESENT but not running seats must not count among those the seats are spread
// over, or some would fall to a node that never takes one.
//
// The zero value does everything and carries no labels; see [RoleSet]. NOTHING
// ABOUT THE OBJECT STORE rides here: the fleet shares one. THE BROKER DOES, a
// fact about the PROCESS that starts and stops with the node's lease. The first
// four fields are the node's configuration; the rest is how it stands, which its
// seat host writes on every beat.
type NodeProfile struct {
	ID     string
	Roles  RoleSet
	Labels map[string]string

	// Broker is how this node's broker takes part in the fleet's. Read off
	// a peer's row, [BrokerUnknown] means the row did not say — see
	// [BrokerKind] for why that is never read as a leaf.
	Broker BrokerKind

	// Held is how many seat leases the node says it holds on PLACEABLE seats
	// (running, or undead, less any on a seat no live node may run), as of its
	// last presence renewal. The fleet's sum is compared with the placeable
	// seats, so a lease on any other seat would stand in for a free one. An
	// unreadable count reads zero, which errs toward looking: a low sum costs a
	// listing, never a seat.
	Held int

	// Withdrawn says the node runs seats but has stepped out of placement
	// for now: it cannot serve its seats' work, so it gives back every seat
	// and claims none until that clears. Seats fall to its peers, and one only
	// it may run is reported unplaceable. A row that does not say reads as not
	// withdrawn.
	//
	// NOT a node merely not ready to claim yet ([NodeProfile.Closed]): that one
	// keeps serving every seat it holds, so counting it out would make peers
	// report a seat it serves as unplaceable.
	Withdrawn bool

	// Closed says the node takes no seat now: its claim gate is shut, or a live
	// lease at an older protocol holds every newer node back. It keeps the seats
	// it holds and may give them away.
	Closed bool

	// Starting says that the node is taking seats as its row is read, so that what it
	// holds is about to change. Not said for a seat it lately failed to start, which it
	// tries again and again.
	Starting bool

	// Failing says that the node lately failed to start seats that others may start, and has
	// started none since ([Failures.Failing]): it takes its own back and those that no other
	// would, and is given none.
	Failing bool

	// Room is what the node's machine has for its agents' runs. Zero where it
	// says none, which a [Spread] reads as the mean of the nodes that do.
	Room Load

	// Failed is how often in a row the node lately failed to start or to keep each of the
	// seats it failed to, by seat id, at most [MaxFailed] of them: zero for one it failed
	// before that and may try again ([Failures.Row]).
	Failed map[uuid.UUID]int

	// Lacks is what the node's machine is without of what the company's seats need
	// ([Lacking]). A row that says nothing lacks nothing.
	Lacks []Thing
}

// failures is how often the node's row says it lately failed the seat: one for a seat that a row
// counting as many as it has room for cannot name.
func (n NodeProfile) failures(seat uuid.UUID) int {
	if times, named := n.Failed[seat]; named {
		return times
	}
	counted := 0
	for _, times := range n.Failed {
		counted += min(times, 1)
	}
	return counted / MaxFailed
}

// Where a presence row carries how its node stands: [NodeProfile.Held], Withdrawn, Closed,
// Starting, Failing, Room, Failed and Lacks, each but the first only where it says something.
//
// ON THE PRESENCE ROW because it is the one read every sweep already makes, so a
// fleet at rest lists nothing else: with every seat held, the counts alone say that
// nothing is free.
const (
	HeldKey      = "seats_held"
	WithdrawnKey = "seats_withdrawn"
	ClosedKey    = "seats_closed"
	StartingKey  = "seats_starting"
	FailingKey   = "seats_failing"
	RoomKey      = "seats_room"
	FailedKey    = "seats_failed"
	LacksKey     = "seats_lack"
)

// RunsSeats reports whether this node is configured to run seats at all.
func (n NodeProfile) RunsSeats() bool { return n.Roles.Has(RoleSeats) }

// PlacesSeats reports whether this node takes part in seat placement now: it
// runs seats and has not withdrawn.
func (n NodeProfile) PlacesSeats() bool { return n.RunsSeats() && !n.Withdrawn }

// RunsWorkers reports whether this node runs the company-wide singleton
// duties.
func (n NodeProfile) RunsWorkers() bool { return n.Roles.Has(RoleWorkers) }

// RunsIngress reports whether this node serves inbound traffic.
func (n NodeProfile) RunsIngress() bool { return n.Roles.Has(RoleIngress) }

// RunsMail reports whether this node can be one of the company's mail servers.
func (n NodeProfile) RunsMail() bool { return n.Roles.Has(RoleMail) }

// HoldsData reports whether this node holds the company's durable state —
// a copy of the replicated estate on its own disk. A node that does not is
// stateless: see [RoleData]. It says nothing about the broker, which is
// [NodeProfile.Broker].
//
// READ OFF A PEER'S ROW, it fails the way every role read does — an unknown
// or unreadable set is every role — which is the safe reading for most
// questions and a NARROW one here: a peer whose row cannot be read is
// counted as holding data, so the trim may wait on a position that node does
// not report. The alternative reading would trim past a member's rows, which
// is the one thing a trim must never do.
func (n NodeProfile) HoldsData() bool { return n.Roles.Has(RoleData) }

// Meta is the lease payload for this node's presence row, in the shape
// [coord.AcquireOptions].Meta takes. Roles are written resolved and sorted,
// so a reader never has to know what this build's default was.
//
// THE BROKER ONLY WHEN IT IS KNOWN. Its absence is the one way to say
// [BrokerUnknown] — an empty string on the wire would be a value a reader had
// to know means nothing — and a profile nobody derived a kind for (a test's,
// a caller that built one by hand) must not claim one.
func (n NodeProfile) Meta() map[string]any {
	meta := map[string]any{
		"roles":  n.Roles.Names(),
		"labels": maps.Clone(n.Labels),
		HeldKey:  n.Held,
	}
	if n.Broker.Valid() {
		meta["broker"] = string(n.Broker)
	}
	for key, stands := range map[string]bool{WithdrawnKey: n.Withdrawn, ClosedKey: n.Closed,
		StartingKey: n.Starting, FailingKey: n.Failing} {
		if stands {
			meta[key] = true
		}
	}
	if n.Room.says() {
		meta[RoomKey] = map[string]any{roomCPU: n.Room.CPU, roomMemory: n.Room.Memory}
	}
	if len(n.Failed) > 0 {
		failed := make(map[string]any, len(n.Failed))
		for id, k := range n.Failed {
			failed[id.String()] = k
		}
		meta[FailedKey] = failed
	}
	if len(n.Lacks) > 0 {
		meta[LacksKey] = n.Lacks
	}
	return meta
}

// roomCPU and roomMemory are the two halves of a row's [RoomKey].
const (
	roomCPU    = "cpu_millicores"
	roomMemory = "memory_mib"
)

// FromMeta reads a peer's profile back off its presence lease.
//
// It returns no error, deliberately: every malformed shape has one correct
// reading (a node that does everything, labelled with nothing), and the tempting
// wrong body, skipping the peer, drops a live seat-running node from the fleet
// so no seat falls to it. The broker's safe reading is [BrokerUnknown], which a
// count of members treats as one.
func FromMeta(nodeID string, meta map[string]any) NodeProfile {
	return NodeProfile{
		ID:     nodeID,
		Roles:  rolesFromMeta(meta["roles"]),
		Labels: labelsFromMeta(meta["labels"]),
		Broker: brokerFromMeta(meta["broker"]),
		Held:   int(countFromMeta(meta[HeldKey])),
		// Only a real true. Anything else — absent, a string, a number — is
		// the reading a build that never wrote the key gives: the node counts
		// and takes seats, and the worst that costs is a seat's [Wait].
		Withdrawn: meta[WithdrawnKey] == true,
		Closed:    meta[ClosedKey] == true,
		Starting:  meta[StartingKey] == true,
		Failing:   meta[FailingKey] == true,
		Room:      roomFromMeta(meta[RoomKey]),
		Failed:    failedFromMeta(meta[FailedKey]),
		Lacks:     lacksFromMeta(meta[LacksKey]),
	}
}

// countFromMeta accepts the whole number this build writes and the float64 a
// JSON round trip through the lease store returns, and reads anything else —
// absent, a string, a negative or fractional number — as ZERO, which every reader
// takes for a node that did not say.
func countFromMeta(raw any) int64 {
	switch v := raw.(type) {
	case int:
		return max(int64(v), 0)
	case int64:
		return max(v, 0)
	case float64:
		if v != float64(int64(v)) {
			return 0
		}
		return max(int64(v), 0)
	default:
		return 0
	}
}

// roomFromMeta is the room a row says, whole or not at all: half of one would
// weigh the node by the half alone.
func roomFromMeta(raw any) Load {
	said, _ := raw.(map[string]any)
	room := Load{CPU: countFromMeta(said[roomCPU]), Memory: countFromMeta(said[roomMemory])}
	if !room.says() {
		return Load{}
	}
	return room
}

// failedFromMeta is the seats a row says its node failed to start, less any entry that names
// none. A count that cannot be read is one that no longer counts.
func failedFromMeta(raw any) map[uuid.UUID]int {
	said, _ := raw.(map[string]any)
	var out map[uuid.UUID]int
	for key, count := range said {
		id, err := uuid.Parse(key)
		if err != nil {
			continue
		}
		if out == nil {
			out = make(map[uuid.UUID]int, len(said))
		}
		out[id] = int(countFromMeta(count))
	}
	return out
}

// FromLease reads a peer's profile off a presence lease, reporting false for
// a lease that does not name a node. The prefix lives in coord; a caller
// stripping "node:" by hand is how a seat lease ends up read as a peer.
func FromLease(lease coord.Lease) (NodeProfile, bool) {
	id, ok := coord.NodeID(lease.Resource)
	if !ok {
		return NodeProfile{}, false
	}
	return FromMeta(id, lease.Meta), true
}

// rolesFromMeta accepts both the []string this build writes and the []any a
// JSON round trip through the lease store returns.
//
// A NAME THIS BUILD DOES NOT KNOW IS A LATER BUILD'S ROLE, and is kept beside those
// it knows: such a peer has listed what it runs, and reading its row as every role
// would have this node count on it for work it never does. A row with no name this
// build knows, or anything else — a bare string, a number — resolves to the unset
// set, which means every role.
func rolesFromMeta(raw any) RoleSet {
	var names []string
	switch v := raw.(type) {
	case []string:
		names = v
	case []any:
		names = make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil
			}
			names = append(names, s)
		}
	default:
		return nil
	}
	roles := make(RoleSet, len(names))
	known := false
	for _, name := range names {
		role := NodeRole(name)
		roles[role] = struct{}{}
		known = known || slices.Contains(allRoles, role)
	}
	if !known {
		return nil
	}
	return roles
}

// labelsFromMeta coerces non-string values rather than dropping the row: a
// peer that wrote zone: 7 is describing a real node, and reading its other
// labels is better than reading none of them.
func labelsFromMeta(raw any) map[string]string {
	switch v := raw.(type) {
	case map[string]string:
		return maps.Clone(v)
	case map[string]any:
		out := make(map[string]string, len(v))
		for k, val := range v {
			if s, ok := val.(string); ok {
				out[k] = s
				continue
			}
			out[k] = fmt.Sprint(val)
		}
		return out
	default:
		return nil
	}
}

// Seat is one seat as the host deals with it: what it is called, what it IS,
// and where it is allowed to run.
type Seat struct {
	// ID is the seat's durable identity, and it is what every durable name
	// for this seat is built from — its lease resource, its mailbox subject
	// and its consumer group: the agent id derived from its handle
	// (ADR-0013).
	//
	// CARRIED RATHER THAN RESOLVED, which is the whole reason it is a field
	// here. A host has to be able to RELEASE a seat, and releasing it means
	// naming its lease and detaching its mailbox — on exactly the paths
	// where the company view may be gone: a shutdown, a failed apply, an
	// acquire whose hook raised. A resolver would answer "unknown" there and
	// leave the seat held by a node that is no longer serving it.
	ID uuid.UUID

	// Handle is what the seat answers to, and it is what every log line,
	// every hook and every screen names it by. ID is derived from it
	// (ADR-0013), and the lease and the mailbox are named by the ID.
	Handle string

	// Placement is where a person lets it run, and Needs what its work needs there.
	Placement SeatPlacement
	Needs     Needs
}

// Plan is what the live nodes' rows alone say of a company's seats: which of them
// this node may run and which nobody may. Who takes which is a [Spread]'s answer,
// which reads the seats' leases too.
type Plan struct {
	// Eligible are the seat handles this node is allowed to hold, in the
	// order the seats were given. Eligibility is not a preference to be
	// sorted: a seat outside this list is one this node may never claim,
	// however empty it is.
	Eligible []string

	// Unplaceable are the seats no live node placing seats may run: a pin to a
	// node that is down or withdrawn, a label nobody carries, or a program that no
	// node has where the seat may run. Not something the engine can fix, since
	// widening the selector is exactly what the operator asked it not to do, but it
	// must be reported rather than dropped: the seat is simply not being served, and
	// every node's sweep otherwise looks perfectly healthy. The host logs
	// seats_unplaceable from this.
	Unplaceable []string

	// Nodes are the live nodes placing seats, by id, this one's own profile among
	// them where it is one.
	Nodes []NodeProfile

	me      string
	seats   []Seat               // the placeable ones, by handle
	homes   map[string][]int     // by handle: the indexes of the nodes that may take it
	fits    map[string]fits      // by handle: how well each node serves it
	handles map[uuid.UUID]string // the placeable ones' handles
}

// fits is how well each of a plan's nodes serves a seat, by the node's index: nil where every
// one the seat's placement names serves it whole, which is every seat of a fleet of like machines.
type fits []Fit

func (f fits) at(node int) Fit {
	if f == nil {
		return Whole
	}
	return f[node]
}

// Best is how well the seat is served by those nodes that may take it which serve it best, and
// [Unfit] for one that no node may run.
func (p Plan) Best(handle string) Fit {
	best, serve := Unfit, p.fits[handle]
	for _, i := range p.homes[handle] {
		best = min(best, serve.at(i))
	}
	return best
}

// KeptFrom is what keeps the seat from each node that its placement names ([Needs.KeptBy]), by
// the node's id, and nothing of one that could take it.
func (p Plan) KeptFrom(seat Seat) map[string][]Thing {
	out := map[string][]Thing{}
	for _, n := range p.Nodes {
		if !seat.Placement.Matches(n.ID, n.Labels) {
			continue
		}
		if missing := seat.Needs.KeptBy(n.Lacks); len(missing) > 0 {
			out[n.ID] = missing
		}
	}
	return out
}

// Waits reports whether a free seat waits for the node its lease last named, and falls to none:
// no node is signed in for its work, and that one may run it and is not there, or has lost a
// program it needs. On any other every turn would be refused.
//
// NOT WHERE THAT NODE IS AMONG THOSE THAT MAY TAKE IT, or where there never was one: nothing says
// then that the seat would fare better anywhere, and the reading of a sign-in can be wrong where
// a harness signs in by a way that its profile does not name.
func (p Plan) Waits(seat Seat, last string) bool {
	if last == "" || seat.Placement.Node != "" || p.Best(seat.Handle) != Unsigned {
		return false
	}
	i := slices.IndexFunc(p.Nodes, func(n NodeProfile) bool { return n.ID == last })
	return i < 0 || !slices.Contains(p.homes[seat.Handle], i) && seat.Placement.Matches(last, p.Nodes[i].Labels)
}

// Closed is the nodes that may take the seat where none of them takes any now
// ([NodeProfile.Closed]), by id, and nothing where one does.
func (p Plan) Closed(handle string) []string {
	if slices.ContainsFunc(p.homes[handle], func(i int) bool { return !p.Nodes[i].Closed }) {
		return nil
	}
	return p.Homes(handle)
}

// Placeable are the seats some live node placing seats may run, by handle.
func (p Plan) Placeable() []Seat { return p.seats }

// Homes are the nodes that may take the seat, by id.
func (p Plan) Homes(handle string) []string {
	out := make([]string, 0, len(p.homes[handle]))
	for _, i := range p.homes[handle] {
		out = append(out, p.Nodes[i].ID)
	}
	return out
}

// Elsewhere reports whether a node other than this one may run the seat, and whether one of those
// would start it now: it takes seats, and has not lately failed this one.
func (p Plan) Elsewhere(seat uuid.UUID) (may, starts bool) {
	for _, i := range p.homes[p.handles[seat]] {
		if n := p.Nodes[i]; n.ID != p.me {
			may, starts = true, starts || !n.Closed && n.failures(seat) == 0
		}
	}
	return may, starts
}

// Compute reads a company's seats against the live nodes as me, one of them, does.
//
// me is always counted as live whether or not the presence read returned it
// (no row exists before the first renew). A node that does not place seats, or
// has withdrawn, is eligible for nothing, as its peers compute it. me also WINS
// over any profile for its id in live: the row may be its previous
// incarnation's, with roles or labels this process no longer has.
//
// WHERE A SEAT MAY GO IS NARROWER THAN WHERE IT MAY BE: to a node that is not
// signed in for it only where none is ([Unsigned]), while one that holds it there
// keeps it, and gives it away as [Spread] says.
func Compute(seats []Seat, me NodeProfile, live []NodeProfile) Plan {
	return weigh(seats, me.ID, seatRunners(append(slices.Clone(live), me)))
}

// Over reads them as whoever asks what becomes of each seat does, and is no node that holds one.
func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, "", seatRunners(live)) }

// weigh reads the seats against those nodes, me being the id of the one that reads.
func weigh(seats []Seat, me string, nodes []NodeProfile) Plan {
	plan := Plan{Nodes: nodes, me: me, homes: make(map[string][]int, len(seats)),
		fits: map[string]fits{}, handles: make(map[uuid.UUID]string, len(seats))}
	byPlacement := map[string][]int{}
	for _, seat := range seats {
		key := seat.Placement.Key()
		named, known := byPlacement[key]
		if !known {
			for i, node := range plan.Nodes {
				if seat.Placement.Matches(node.ID, node.Labels) {
					named = append(named, i)
				}
			}
			byPlacement[key] = named
		}
		homes, serve := named, plan.serve(seat, named)
		if serve != nil {
			homes = nil
			for _, upTo := range []Fit{Short, Unsigned} {
				if len(homes) == 0 {
					homes = slices.DeleteFunc(slices.Clone(named), func(i int) bool { return serve.at(i) > upTo })
				}
			}
			plan.fits[seat.Handle] = serve
		}
		if len(homes) == 0 {
			plan.Unplaceable = append(plan.Unplaceable, seat.Handle)
			continue
		}
		plan.homes[seat.Handle] = homes
		plan.handles[seat.ID] = seat.Handle
		plan.seats = append(plan.seats, seat)
		if slices.ContainsFunc(named, func(i int) bool { return plan.Nodes[i].ID == me && serve.at(i) < Unfit }) {
			plan.Eligible = append(plan.Eligible, seat.Handle)
		}
	}
	slices.SortFunc(plan.seats, func(a, b Seat) int { return strings.Compare(a.Handle, b.Handle) })
	return plan
}

// serve is how well each node serves the seat, those its placement names by what they lack.
func (p Plan) serve(seat Seat, named []int) fits {
	var out fits
	for _, i := range named {
		fit := seat.Needs.fit(p.Nodes[i].Lacks)
		if out == nil && fit == Whole {
			continue
		}
		if out == nil {
			out = make(fits, len(p.Nodes))
			for j := range out {
				out[j] = Unfit
			}
			for _, j := range named {
				out[j] = Whole
			}
		}
		out[i] = fit
	}
	return out
}

// seatRunners resolves the fleet the seats are spread over: one row an id, the last
// of those live has, filtered to the nodes placing seats ([NodeProfile.PlacesSeats])
// and put in one order, by id.
func seatRunners(live []NodeProfile) []NodeProfile {
	index := make(map[string]int, len(live))
	fleet := make([]NodeProfile, 0, len(live))

	for _, node := range live {
		if node.ID == "" {
			// A presence row with no id names no node, and no seat may fall
			// to one nobody runs.
			continue
		}
		if i, ok := index[node.ID]; ok {
			fleet[i] = node
			continue
		}
		index[node.ID] = len(fleet)
		fleet = append(fleet, node)
	}
	runners := make([]NodeProfile, 0, len(fleet))
	for _, node := range fleet {
		if node.PlacesSeats() {
			runners = append(runners, node)
		}
	}
	slices.SortFunc(runners, func(a, b NodeProfile) int { return strings.Compare(a.ID, b.ID) })
	return runners
}
