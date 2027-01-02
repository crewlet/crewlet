package queries

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The fleet, read from the LEASE TABLE rather than from a fan-out of /health
// probes.
//
// /health answers about the node that served it, so behind a load balancer a
// refresh tells a different story each time. The lease table is the one place
// that knows which node holds what, and every node reads the same rows.

// fleet answers the fleet question.
func (s Sources) fleet(ctx context.Context, _ Params) (any, error) {
	// WHICH NODES TAKE NO WORK, and why: one that restarts holds no lease for a while,
	// and one that drains gives its own up. READ BEFORE THE LEASES, since a node comes
	// off this record only once it holds its presence again: read after them, one that
	// came back in between is in neither, which is a node that is gone. An unreadable
	// record fails the answer for the same reason.
	var away []engine.AwayNode
	if s.FleetNodes != nil {
		var err error
		if away, err = s.FleetNodes.Away(ctx); err != nil {
			return nil, err
		}
	}
	// WHICH OF THEM SOMEBODY REMOVED, or has back, and how far that is.
	var removals []engine.NodeRemovalView
	if s.NodeRemovals != nil {
		var err error
		if removals, err = s.NodeRemovals.All(ctx); err != nil {
			return nil, err
		}
	}
	// AND WHICH SERVERS JOIN. Before the leases too: one that starts meanwhile is in both, and not in neither.
	var joins []engine.NodeJoinView
	if s.NodeJoins != nil {
		var err error
		if joins, err = s.NodeJoins.All(ctx); err != nil {
			return nil, err
		}
	}
	// AND WHETHER THE COMPANY'S DATA MOVES ONTO THREE OF THEM, or what became of that.
	var growth *engine.FleetGrowthView
	if s.FleetGrowth != nil {
		var err error
		if growth, err = s.FleetGrowth.Last(ctx); err != nil {
			return nil, err
		}
	}
	// The listings through ONE error path. Written out, they were
	// three identical checks of which a test could only ever exercise the
	// first — and three copies of "the lease table IS the fleet, so an
	// unreadable one must not answer an empty company" is three chances
	// for one of them to stop saying it.
	//
	classes := []coord.Class{coord.ClassNode, coord.ClassSeat, coord.ClassWorker}
	live := map[coord.Class][]coord.Lease{}
	for _, class := range classes {
		leases, err := s.Coord.ListLive(ctx, class)
		if err != nil {
			return nil, err
		}
		live[class] = leases
	}
	nodes, seats, duties := live[coord.ClassNode], live[coord.ClassSeat], live[coord.ClassWorker]
	clocks := s.leaseClocks(ctx, live)

	held := map[string]int{}
	seatRows := make([]map[string]any, 0, len(seats))
	byID := s.seatHandles()
	lately := s.lastRuns(ctx)
	for _, lease := range seats {
		node := nodeOf(lease.Owner)
		held[node]++
		row := map[string]any{
			"handle": seatHandleOf(byID, lease.Resource),
			"node":   node,
			"owner":  lease.Owner,
			"epoch":  lease.Epoch,
			// SINCE WHEN this node has held it: the tenure's start, which
			// a renewal does not move, so "node-2 since 08:02" means the
			// seat has not moved since 08:02.
			"acquired_at": isoOrEmpty(lease.AcquiredAt),
		}
		clocks.expiresIn(row, coord.ClassSeat, lease)
		// WHAT ITS RUNS OF LATE USED, which its next one may: what makes one node's
		// seats heavier than another's. ABSENT where none was measured.
		if used, measured := lately[lease.Resource]; measured {
			row["last_runs"] = used
		}
		seatRows = append(seatRows, row)
	}
	slices.SortFunc(seatRows, func(a, b map[string]any) int {
		return cmp.Compare(a["handle"].(string), b["handle"].(string))
	})

	applied := s.applyStatus(ctx)
	statuses := s.statuses(ctx, nodes, coord.NodeStatusRead{Machine: true, BoxPods: true, Alarms: true})
	target := s.activation(ctx)
	nodeRows := make([]map[string]any, 0, len(nodes))
	profiles := make([]placement.NodeProfile, 0, len(nodes))
	alarms := s.alarmsOf(nodes)
	wanted := s.seatsWanted()
	for i, lease := range nodes {
		id := nameIn(coord.ClassNode, lease.Resource)
		profile := placement.FromMeta(id, lease.Meta)
		profiles = append(profiles, profile)
		row := map[string]any{
			"id":    id,
			"roles": profile.Roles.Names(),
			// HOW ITS BROKER TAKES PART — member, leaf, client, or
			// `unknown` for a kind this build does not know (a newer
			// build's) — which the roles no longer imply: a node's broker
			// is what its stream block makes it.
			"broker":   profile.Broker.String(),
			"labels":   profile.Labels,
			"owner":    lease.Owner,
			"protocol": lease.Protocol,
			"seats":    held[id],
		}
		clocks.expiresIn(row, coord.ClassNode, lease)
		status := applied[id]
		row["config_epoch"] = status.Epoch
		row["config_status"] = status.Status
		row["config_error"] = status.Error
		// WHICH REVISION THIS NODE LAST ATTEMPTED, at `config_epoch`,
		// with `config_status` saying how that went — which the epoch
		// alone does not name. It was written by every node, stored by
		// the plane, read into this loop, and dropped here, so the screen
		// could compare epoch numbers and never name what they stood for.
		row["config_revision_id"] = status.RevisionID
		// AND WHICH ONE IT RUNS, which is not the same question: a node
		// that refused the fleet's revision goes on serving the one before
		// it, and "the active revision failed on node-b" is useless
		// without "node-b is still on P". It is the revision the node
		// booted on until its first apply; empty from a node that runs no
		// company, and from a build older than the field.
		row["config_serving_revision_id"] = status.Serving
		// AND WHICH ONE IT WOULD COME BACK ON, a third fact again: what a
		// node boots on moves only once an apply has succeeded, and that
		// write is local and best effort, so a node runs a revision it
		// would not restart on for as long as a failed write takes to be
		// repaired. Whoever keeps what a node needs in order to start — the
		// Kubernetes operator keeps a revision's sealed credentials while a
		// node still names it — reads this one rather than the one above.
		// ABSENT on a node that boots on nothing: one whose own database is
		// discarded at every start, one that has never applied a revision
		// and holds no offline choice, and a build older than the field.
		if status.Boots != "" {
			row["config_boot_revision_id"] = status.Boots
		}
		// AND WHICH EPOCH IT LAST APPLIED, which `config_epoch` is not when
		// `config_status` says that attempt failed: a refusal says the node
		// did not reach the epoch, never which one it did reach. A writer
		// judging whether its save reached each node compares the saved
		// epoch with this, as a node's own health push compares it with its
		// live epoch. ABSENT, never 0, from a node that has applied nothing
		// since it started and from a build older than the field: a 0 is an
		// epoch a client would compare.
		if status.Applied > 0 {
			row["config_applied_epoch"] = status.Applied
		}
		// WHEN this node last reported. Without it a node that stopped
		// reporting is indistinguishable from one that reported the same
		// epoch a second ago — and the one that stopped is exactly the
		// one an operator is looking for.
		row["config_reported_at"] = isoOrEmpty(status.UpdatedAt)
		// WHAT THAT NODE IS DOING, off its own presence heartbeat.
		// Absent when the node's heartbeat carried no status (a host
		// built without a Status hook, or a status read that did not
		// answer within its share of the beat), and absent is NOT zero: a
		// confident 0 would draw an idle row for a process that is simply
		// not saying.
		if live, ok := coord.StatusFromMeta(lease.Meta); ok {
			row["in_flight"] = live.InFlight
			row["draining"] = live.Draining
			row["started_at"] = isoOrEmpty(live.StartedAt)
			if live.Posture != "" {
				row["posture"] = live.Posture
			}
			// HOW FAR THIS NODE'S OWN COPY HAS COME UP, which is a
			// different question from its config epoch: a node can
			// hold the current revision and still be hydrating the
			// state it derives from the log, and only one of those
			// two makes its seats servable.
			//
			// ABSENT RATHER THAN ZERO when the node published none —
			// the meta only carries them when the total is non-zero
			// — for the reason `in_flight` is absent: a confident 0
			// of 0 reads as "ready" for a process that is simply not
			// saying.
			if live.AppliersTotal > 0 {
				row["appliers_ready"] = live.AppliersReady
				row["appliers_total"] = live.AppliersTotal
			}
			// AND WHETHER THIS NODE SERVES ADMIN — its own
			// `api.auth.admin`, `serve` or `refuse`.
			//
			// Applied at decision time, nothing written when it changes, so
			// `refuse` is immediate. A fleet whose nodes disagree is LEGAL (a
			// rolling restart, or an admin node beside published ones), but
			// whether somebody can administer would depend on the node a load
			// balancer chose: two postures on this view say so. ABSENT
			// RATHER THAN EMPTY on a node that declares none: a blank cell
			// must not read as a node that refuses.
			if live.AdminPosture != "" {
				row["admin"] = live.AdminPosture
			}
		}
		// WHAT IS WRONG ON THAT NODE, as its own alarm table found it, at its
		// last beat for a peer: each alarm firing there, the longest-standing
		// first, with when it was raised. The one place a person reads every
		// node's alarms at once; the health envelope names those of whichever
		// node served it.
		//
		// AN EMPTY LIST IS A NODE THAT LOOKED AND FOUND NOTHING, and absent is
		// a node with no table it has evaluated (one mid-boot): a blank drawn
		// as "no alarms" would call a node healthy that cannot say.
		if alarms := alarms[i]; alarms.said {
			marks := make([]map[string]any, 0, len(alarms.marks))
			for _, m := range alarms.marks {
				mark := map[string]any{"kind": m.Kind, "since": isoOrEmpty(m.Since)}
				// THIS BUILD'S WORDS for the kind, absent for one it does not
				// raise: a newer node's, partway through a roll.
				if title, person, ok := statelog.PersonWords(statelog.Kind(m.Kind)); ok {
					mark["title"], mark["person"] = title, person
				}
				marks = append(marks, mark)
			}
			row["alarms"] = marks
		}
		// WHAT ITS MACHINE IS WITHOUT of what agents that may run there need. ABSENT
		// where nothing is: agents that need it go to the nodes that have it.
		if lacks := lacksOf(profile, wanted); len(lacks) > 0 {
			row["lacks"] = lacks
		}
		// WHAT ITS MACHINE IS DOING, as the node itself last measured it.
		// ABSENT from a node not saying (one mid-boot, a build older than the
		// field), as is each figure inside it that machine does not give: a zero
		// would draw either as a machine doing nothing.
		if reading := statuses[id].Machine; reading != nil {
			row["machine"] = reading
		}
		nodeRows = append(nodeRows, row)
	}
	slices.SortFunc(nodeRows, func(a, b map[string]any) int {
		return cmp.Compare(a["id"].(string), b["id"].(string))
	})

	dutyRows := make([]map[string]any, 0, len(duties))
	for _, lease := range duties {
		row := map[string]any{
			"duty": nameIn(coord.ClassWorker, lease.Resource),
			"node": nodeOf(lease.Owner),
		}
		clocks.expiresIn(row, coord.ClassWorker, lease)
		dutyRows = append(dutyRows, row)
	}
	slices.SortFunc(dutyRows, func(a, b map[string]any) int {
		return cmp.Compare(a["duty"].(string), b["duty"].(string))
	})

	out := map[string]any{
		"nodes": nodeRows, "seats": seatRows, "duties": dutyRows,
		"unplaceable":    s.unplaceable(ctx, wanted, profiles, seatRows, removals),
		"unmanned_roles": unmannedRoles(nodeRows, s.currentCompany()),
		"this_node":      s.NodeID,
		// What the fleet is converging ON, so a lagging node reads as "3
		// epochs behind 41". ONE READ, TWO FIELDS: `target_epoch` is what
		// every node row is compared against and `activation` is what that
		// number STANDS FOR (revision, time, the activator's summary). Read
		// once: two reads of the pointer can disagree while an activation
		// lands between them, and "target 42" beside "revision r-41"
		// describes a fleet that never existed.
		"target_epoch": target.epoch,
		"activation":   target.detail,
	}
	if s.FleetNodes != nil {
		out["away"] = away
	}
	if s.NodeRemovals != nil {
		out["removals"] = removals
	}
	if s.NodeJoins != nil {
		out["joins"] = joins
	}
	if s.FleetGrowth != nil {
		out["growth"] = growth
	}
	// WHICH MODELS AND TOOL SERVERS SOMETHING IS WRONG WITH, each once, whichever nodes say
	// so. ABSENT where none has judged them, as a node's own list is.
	if runs := s.companyRuns(statuses); runs != nil {
		out["alarms"] = companyAlarms(runs.Runs)
		if runs.More > 0 {
			out["alarms_more"] = runs.More
		}
	}
	if s.Objects != nil {
		out["objects"] = s.objects(ctx)
	}
	// WHAT THE BOXES ON KUBERNETES USE TOGETHER, which run on machines no node is on.
	// ABSENT where no node counts any, or none could read them.
	if pods := coord.LatestBoxPods(statuses); pods != nil {
		out["box_pods"] = pods
	}
	return out, nil
}

// BrokerLister is the fleet broker's membership as the fleet_broker question
// reads it — see [engine.FleetBroker.List]. Declared here, by the consumer.
type BrokerLister interface {
	List(ctx context.Context) (engine.BrokerView, error)
}

// AwayLister is the nodes that take no work as the fleet question reads them — see
// [engine.FleetNodes.Away].
type AwayLister interface {
	Away(ctx context.Context) ([]engine.AwayNode, error)
}

// RemovalLister is every removal of a node as the fleet question reads it — see [engine.NodeRemovals.All].
type RemovalLister interface {
	All(ctx context.Context) ([]engine.NodeRemovalView, error)
}

// JoinLister is the servers that join: every one as the fleet question reads it ([engine.NodeJoins.All]), and those that wait for somebody
// as the platform notices do ([engine.NodeJoins.Waiting]).
type JoinLister interface {
	All(ctx context.Context) ([]engine.NodeJoinView, error)
	Waiting(ctx context.Context) ([]engine.NodeJoinView, error)
}

// fleetBroker answers the fleet_broker question.
//
// A PRESENCE LISTING THAT FAILED IS AN ERROR, never an empty answer: with no
// presence rows there is nothing to hold the metadata group against, and an
// answer with no nodes would read as a broker nobody is a member of. A lease
// table that could not be reached is the coordination contract's own third
// answer and reaches the caller as unavailable — a blip to ask again about.
func (s Sources) fleetBroker(ctx context.Context, _ Params) (any, error) {
	return s.FleetBroker.List(ctx)
}

// applyStatus is each node's last config outcome, keyed by node id.
//
// DEGRADES rather than fails: a fleet answer without the config column is
// still the answer to "which node holds what", and refusing the whole view
// because one of its columns is unreadable would blank the screen an operator
// opens when nodes are dying.
func (s Sources) applyStatus(ctx context.Context) map[string]coord.NodeApply {
	if s.Plane == nil {
		return nil
	}
	rows, err := s.Plane.Fleet(ctx)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_apply_status_failed", "error", err)
		return nil
	}
	out := make(map[string]coord.NodeApply, len(rows))
	for _, row := range rows {
		out[row.NodeID] = row
	}
	return out
}

// statuses is what each live node's status record says of the parts read names, by node
// id, counted against nodes' presence ([coord.LiveNodeStatuses]). DEGRADES as
// [Sources.applyStatus] does: a node whose record cannot be read is one not saying, and
// its row stands.
func (s Sources) statuses(ctx context.Context, nodes []coord.Lease,
	read coord.NodeStatusRead) map[string]coord.NodeStatusRecord {

	if s.NodeStatuses == nil {
		return nil
	}
	records, err := s.NodeStatuses.NodeStatusRecords(ctx, read)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_node_statuses_failed", "error", err)
		return nil
	}
	return coord.LiveNodeStatuses(records, nodes)
}

// SeatUseLister is what each seat's last boxes used, as the fleet answer reads it
// ([coord.BoxUses]).
type SeatUseLister interface {
	ListSeatBoxUses(ctx context.Context) ([]coord.SeatBoxUse, error)
}

// lastRuns is what a seat's runs of late used, each figure nil where it was read of
// none of them.
type lastRuns struct {
	Count      int      `json:"count"`
	Cores      *float64 `json:"cores,omitempty"`
	MostCores  *float64 `json:"most_cores,omitempty"`
	MostMemory *int64   `json:"most_memory_bytes,omitempty"`
}

// lastRunsOf is used, of count runs, as an answer says it: its zeros are what was not
// read ([coord.BoxUse]).
func lastRunsOf(used coord.BoxUse, count int) lastRuns {
	out := lastRuns{Count: count}
	if used.CPUAverageMillicores > 0 {
		out.Cores = new(float64(used.CPUAverageMillicores) / 1000)
	}
	if used.CPUMillicores > 0 {
		out.MostCores = new(float64(used.CPUMillicores) / 1000)
	}
	if used.MemoryMiB > 0 {
		out.MostMemory = new(used.MemoryMiB << 20)
	}
	return out
}

// lastRuns is each seat's, by its lease. DEGRADES as [Sources.applyStatus] does: a
// seat nothing can be told of keeps its row.
func (s Sources) lastRuns(ctx context.Context) map[string]lastRuns {
	if s.SeatUses == nil {
		return nil
	}
	kept, err := s.SeatUses.ListSeatBoxUses(ctx)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_last_runs_failed", "error", err)
		return nil
	}
	out := make(map[string]lastRuns, len(kept))
	for _, seat := range kept {
		if used, runs := sandbox.SeatUse(seat.Boxes, s.clock()); runs > 0 {
			out[coord.SeatResource(seat.Seat)] = lastRunsOf(used, runs)
		}
	}
	return out
}

// leaseClocks is how long each listed class's leases have left, read on the
// STORE's clock for the class ([coord.TimeLeft]), never this node's: on a node
// whose clock runs ahead of the store's every lease would read as running out.
type leaseClocks map[coord.Class]func(coord.Lease) time.Duration

// leaseClocks reads the store's clock for each class live lists a lease of.
// DEGRADES as [Sources.applyStatus] does: a class whose clock cannot be read
// loses its countdown and keeps its rows.
func (s Sources) leaseClocks(ctx context.Context, live map[coord.Class][]coord.Lease) leaseClocks {
	out := leaseClocks{}
	for class, leases := range live {
		if len(leases) == 0 {
			continue
		}
		left, err := coord.TimeLeft(ctx, s.Coord, class)
		if err != nil {
			log.Log(ctx, logging.UnreadLevel(ctx), "fleet_store_clock_unavailable", "class", string(class), "error", err)
			continue
		}
		out[class] = left
	}
	return out
}

// expiresIn sets row's `expires_in`, the whole seconds lease has left, where its
// class's clock was read. ABSENT where it was not, never 0, which reads as a
// holder that stopped renewing.
func (c leaseClocks) expiresIn(row map[string]any, class coord.Class, lease coord.Lease) {
	if left := c[class]; left != nil {
		row["expires_in"] = int(left(lease) / time.Second)
	}
}

// activationTarget is the newest activation as this answer renders it.
//
// The epoch is 0 when there is none or it cannot be read, which is safe
// because the client compares against it only when non-zero: an unknown
// target renders as no comparison, not "every node is 41 epochs behind".
//
// The detail is NIL rather than an object of empty strings: "never activated"
// and "the pointer could not be read" both leave a screen nothing to render,
// and an empty object would draw a revision named "" at the zero time. The
// two are told apart in the log, where an operator looks for a failure.
type activationTarget struct {
	epoch  int64
	detail any
}

func (s Sources) activation(ctx context.Context) activationTarget {
	if s.Plane == nil {
		return activationTarget{}
	}
	target, found, err := s.Plane.Target(ctx)
	switch {
	case err != nil:
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_activation_unavailable", "error", err)
		return activationTarget{}
	case !found:
		return activationTarget{}
	}
	return activationTarget{epoch: target.Epoch, detail: map[string]any{
		"epoch":       target.Epoch,
		"revision_id": target.RevisionID,
		"at":          isoOrEmpty(target.At),
		"summary":     target.Summary,
	}}
}

// seatHandles is every seat the running company has, by the ID its lease is
// named under.
//
// A SEAT LEASE CARRIES NO HANDLE. It is named by the seat's agent id
// (ADR-0013), as its mailbox is. What a fleet view is FOR, though, is a person
// reading it, so every row is resolved back through the company here rather
// than showing a uuid — and this is the only place that resolution happens,
// so the row an operator reads and the set `unplaceable` compares against can
// never disagree about which seat a lease is.
//
// Empty for a node with no company, which is the same answer it gives for a
// seat the company no longer has: see [seatHandleOf].
func (s Sources) seatHandles() map[uuid.UUID]string {
	if s.Company == nil {
		return nil
	}
	_, roster := s.Company()
	if roster == nil {
		return nil
	}
	out := map[uuid.UUID]string{}
	for role := range roster.AllRoles() {
		if id, ok := roster.AgentIDFor(role); ok {
			out[id] = role.Handle()
		}
	}
	return out
}

// seatHandleOf names the seat a lease is for, falling back to the id.
//
// THE ID IS THE HONEST FALLBACK rather than an empty cell: a lease for a seat
// the active revision no longer declares is exactly the row an operator is
// looking for — a node still holding a seat that was removed — and a blank
// would hide it. The same goes for a node with no company of its own, which
// can still serve this view for a fleet that has one.
func seatHandleOf(byID map[uuid.UUID]string, resource string) string {
	id, ok := coord.SeatID(resource)
	if !ok {
		return nameIn(coord.ClassSeat, resource)
	}
	if handle, named := byID[id]; named {
		return handle
	}
	return id.String()
}

// seatsWanted are the company's agent seats as placement weighs them, by handle.
func (s Sources) seatsWanted() []placement.Seat {
	if s.PlacementSeats == nil {
		return nil
	}
	return s.PlacementSeats()
}

// machineThing is something of a node's machine that agents need ([placement.Thing]).
type machineThing struct {
	Kind placement.ThingKind `json:"kind"`
	Name string              `json:"name"`

	// Seats are the agents that need it of the node whose row it is on, by handle.
	Seats []string `json:"seats,omitempty"`
}

// lacksOf is what node's machine is without, by its own word, of what the seats that may run
// there by their placement need: what these go elsewhere for, and what leaves one with fewer
// tools there. A fallback's sign-in that no agent waits for is not said here.
func lacksOf(node placement.NodeProfile, seats []placement.Seat) []machineThing {
	needed := map[placement.Thing][]string{}
	for _, seat := range seats {
		if seat.Placement.Matches(node.ID, node.Labels) {
			for _, t := range seat.Needs.Missing(node.Lacks) {
				needed[t] = append(needed[t], seat.Handle)
			}
		}
	}
	var out []machineThing
	for _, t := range node.Lacks {
		if by := needed[t]; len(by) > 0 {
			out = append(out, machineThing{Kind: t.Kind(), Name: t.Name(), Seats: by})
		}
	}
	return out
}

// unplaceable are the agent seats that run nowhere and that no live node takes, with why.
//
// The question a fleet view exists to answer and the one a list of leases
// cannot: such a seat is not "unclaimed yet", and it stays so until somebody
// changes the config, starts a node, or gives one what it is without. Or until a node takes
// seats again, where each that could run it takes none now.
//
// THE PLAN THE SEAT HOSTS GO BY ([placement.Over]), over the same rows, so this view
// names every seat that their seats_unplaceable does: a node whose roles this build
// cannot read counts as running every role, and one that has withdrawn from
// placement as no home at all.
func (s Sources) unplaceable(ctx context.Context, wanted []placement.Seat, nodes []placement.NodeProfile,
	held []map[string]any, removals []engine.NodeRemovalView) []map[string]any {

	claimed := make(map[string]bool, len(held))
	for _, seat := range held {
		claimed[seat["handle"].(string)] = true
	}
	plan := placement.Over(wanted, nodes)
	var last map[string]string
	out := []map[string]any{}
	for _, seat := range wanted {
		if claimed[seat.Handle] {
			continue
		}
		row, on := map[string]any{"handle": seat.Handle, "placement": seat.Placement}, ""
		best, kept := plan.Best(seat.Handle), plan.KeptFrom(seat)
		if best == placement.Unsigned {
			if last == nil {
				last = s.lastNodes(ctx, removals)
			}
			on = last[coord.SeatResource(seat.ID)]
		}
		if plan.Waits(seat, on) {
			row["waits_for"] = on // SIGNED IN NOWHERE, it waits for the node it was on.
		} else if best < placement.Unfit {
			// Unclaimed but placeable is a moment rather than a fault: a
			// node could take it, unless every one that could takes none.
			closed := plan.Closed(seat.Handle)
			if len(closed) == 0 {
				continue
			}
			row["closed"] = closed
			for _, node := range closed { // A sign-in missing there would not keep it away.
				delete(kept, node)
			}
		}
		// WHAT KEEPS IT FROM EACH OTHER NODE IT MAY RUN ON, absent where its placement names none.
		if missing := missingOn(kept); len(missing) > 0 {
			row["missing"] = missing
		}
		out = append(out, row)
	}
	return out
}

// nodeMissing is what one node is without of what a seat needs.
type nodeMissing struct {
	Node  string         `json:"node"`
	Lacks []machineThing `json:"lacks"`
}

func missingOn(by map[string][]placement.Thing) []nodeMissing {
	out := make([]nodeMissing, 0, len(by))
	for _, node := range slices.Sorted(maps.Keys(by)) {
		row := nodeMissing{Node: node}
		for _, t := range by[node] {
			row.Lacks = append(row.Lacks, machineThing{Kind: t.Kind(), Name: t.Name()})
		}
		out = append(out, row)
	}
	return out
}

// lastNodes is the node that each seat's lease last named, by its resource, less any that
// somebody removed: no seat waits for one.
//
// DEGRADES: without it a seat that waits for its node reads as one that a node is
// about to take, which the next answer puts right.
func (s Sources) lastNodes(ctx context.Context, removals []engine.NodeRemovalView) map[string]string {
	last, err := s.Coord.PreferredNodes(ctx, coord.ClassSeat)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_last_nodes_failed", "error", err)
		return map[string]string{}
	}
	maps.DeleteFunc(last, func(_, node string) bool {
		return slices.ContainsFunc(removals, func(r engine.NodeRemovalView) bool {
			return r.Node == node && r.Step != coord.RemovalReturns
		})
	})
	return last
}

// unmannedRoles are the node roles the company needs and no live node is
// running.
//
// A company whose workers role is unmanned still answers webhooks and still
// runs turns; what it stops doing is every scheduled and background duty, with
// no error anywhere. That silence is the whole reason this is a field.
//
// ONLY A ROLE THE COMPANY NEEDS ([config.Company.NeedsRole], the rule each
// node's own unmanned-role warning reads): gitlet serves nothing for a company
// that hosts no code, and listing it named a role missing on every fleet that
// declares its nodes' roles without it.
func unmannedRoles(nodes []map[string]any, company *config.Company) []string {
	running := map[string]bool{}
	for _, node := range nodes {
		for _, role := range node["roles"].([]string) {
			running[role] = true
		}
	}
	out := []string{}
	for _, role := range placement.Vocabulary() {
		if company.NeedsRole(role) && !running[string(role)] {
			out = append(out, string(role))
		}
	}
	slices.Sort(out)
	return out
}

// currentCompany is the current epoch's company, nil where this answer has no
// reader of it.
func (s Sources) currentCompany() *config.Company {
	if s.Company == nil {
		return nil
	}
	company, _ := s.Company()
	return company
}

// nodeOf reads the node id out of an owner incarnation ({node}:{random}).
//
// The incarnation is what fences a restarted process; the node id is what an
// operator recognises and what everything else is keyed on.
func nodeOf(owner string) string {
	id, _, _ := strings.Cut(owner, ":")
	return id
}

func isoOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// nameIn is a lease's name within its class, for a listing that already asked
// for that class.
//
// Through [coord.Class.Name] rather than a bare TrimPrefix: the prefix is the
// class AND its separator, and trimming the class alone leaves the separator
// on the front of every handle the dashboard renders.
func nameIn(class coord.Class, resource string) string {
	name, _ := class.Name(resource)
	return name
}
