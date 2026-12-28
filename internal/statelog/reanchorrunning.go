package statelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// SeenPeer is a peer whose rows a reanchor would go past ([ReanchorInputs.Passes]) and which the fleet
// still sees, as an eviction of it would be judged ([PermitEviction]).
type SeenPeer struct {
	Node string
	NodeSeen
}

// PeerStanding is where the register has a peer that counts.
type PeerStanding struct {
	GivenUp

	// Live is whether its rows are of the live log, not of one that was deleted.
	Live bool

	// Serves is whether it follows the log, so that it has a snapshot to give, and Evicts whether an
	// eviction from its rows counts there. Reads is whether that log holds the next record they would read.
	Serves, Evicts, Reads bool
}

// waits is whether its rows are stopped below generation opened with nothing to re-anchor: the log holds all that they
// lack, and they can't write the eviction that would let them past.
func (p PeerStanding) waits(opened uint32) bool {
	return p.Live && p.Reads && !p.Evicts && p.Generation < opened
}

// Weigh fills in peers' standing on log, where openers opened its generations past these rows and evicted of
// them don't count.
//
// A NODE FOLLOWS THE LOG where it stands in the newest generation anybody opened, on a record the log holds
// or right below its first one. Any other stopped there as this one did, though it runs.
func (in *ReanchorInputs) Weigh(ctx context.Context, log LogReader, peers []PeerStanding, openers map[uint32]string,
	evicted map[string]bool) error {

	newest := max(in.OwnOpened, in.over())
	if IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamSame {
		newest = max(newest, in.Generation)
	}
	if in.Trim.Known && !in.Trim.Before && in.Trim.Generation > in.Abandoned {
		newest = max(newest, in.Trim.Generation)
	}
	for gen, writer := range openers {
		if !evicted[writer] {
			newest = max(newest, gen)
		}
	}
	for _, peer := range peers {
		if peer.Live {
			newest = max(newest, peer.Generation)
		}
	}
	for i := range peers {
		peer := &peers[i]
		if !peer.Live {
			peer.Evicts = in.FirstSeq <= 1
			continue
		}
		reads := Replayable(peer.Seq, in.FirstSeq)
		if reads && peer.Seq >= max(in.FirstSeq, 1) {
			held, err := HoldsRecord(ctx, log, peer.Seq, peer.StoredAt)
			if err != nil {
				return err
			}
			reads = held
		}
		peer.Reads, peer.Evicts = reads, reads && in.Trim.Evicts(peer.Generation, peer.Seq, in.FirstSeq)
		peer.Serves = reads && peer.Generation >= newest
	}
	in.Peers = peers
	return nil
}

// standing is where the register has node, nil where it says nothing of it.
func (in ReanchorInputs) standing(node string) *PeerStanding {
	at := slices.IndexFunc(in.Peers, func(p PeerStanding) bool { return p.Node == node })
	if at < 0 {
		return nil
	}
	return &in.Peers[at]
}

// apart refuses, with a flag or without, where this node and each one it would go past run and none follows
// the log, nil elsewhere: no snapshot is there to give, and each would be sent to the other.
//
// THE ONE THAT REACHES FURTHEST GOES ON. The others are evicted for that, where an eviction counts, and take
// its snapshot once they're readmitted. A log that is another matter keeps its own answer.
func (in ReanchorInputs) apart() error {
	if !in.ClaimsIdentity || len(in.Running) == 0 || len(in.Elsewhere) > 0 ||
		slices.ContainsFunc(in.Peers, func(p PeerStanding) bool { return p.Serves }) {
		return nil
	}
	others, themselves := make([]string, len(in.Running)), true
	for i, peer := range in.Running {
		at := in.standing(peer.Node)
		if at == nil {
			return nil // nobody can say where it stands
		}
		others[i], themselves = peer.Node, themselves && at.Evicts
	}
	none := fmt.Sprintf("%s and this node run, and none of them follows %s: each stopped there, so none has a snapshot "+
		"to give, and no flag goes past a node that runs", words.And(others), in.Stream)
	const stale = "That's by the positions they last published: where one of them re-anchored only now, wait a minute " +
		"and ask again first"
	if refusal := in.apartFrom(others, themselves, none, stale); refusal != nil {
		return refusal
	}
	if keep := in.furthest(others); keep != "" {
		return refuseReanchor("%s. %s holds more than this node, so go on with those rows: run the verb on %s. Its answer "+
			"says whether this node is evicted first and readmitted afterwards. This node then takes its snapshot. %s", none,
			words.And([]string{keep}), words.And([]string{keep}), stale)
	}
	keeps, instead := "This node holds as much as any of them, so go on with its rows", ""
	if own := in.parted(in.further()); own != "" {
		keeps = fmt.Sprintf("This node reaches as far as any of them, but %s. No reanchor keeps what both hold. To give "+
			"that up, go on with this node's rows", own)
		instead = fmt.Sprintf(" To keep that instead, stop this node and re-anchor on %s, whose answer names what of this "+
			"node's is given up.", words.And(in.partedNodes()))
	}
	named, each, it := others[0], "", "It then takes"
	if len(others) > 1 {
		named, each, it = "<node>", " for each", "They then take"
	}
	where := "on this node"
	switch cannot := slices.ContainsFunc(others, func(node string) bool { return !in.evicts(node) }); {
	case in.FloorUnread != nil && (!cannot || themselves):
		return refuseReanchor("%s. %s. One of them has to be evicted for that, and the floor that the trim published "+
			"couldn't be read, so nothing says which node can still write an eviction there. %s.%s %s",
			none, keeps, askAgain(damagedFloor(in.Stream, in.FloorUnread)), instead, stale)
	case cannot && themselves:
		where = "on " + words.And(others) + " itself"
		if len(others) > 1 {
			where = "each on itself"
		}
	case cannot:
		return refuseReanchor("%s. %s. No eviction counts from "+
			"where they stand, so stop %s, re-run here with the force flag, and start %s again. %s this node's snapshot, "+
			"which gives up what only the replaced rows hold.%s %s", none, keeps, words.And(others), words.And(others), it,
			instead, stale)
	}
	return refuseReanchor("%s. %s: evict %s %s (`crewlet "+
		"retention evict %s -confirm %s -force`%s), re-run here, and readmit %s here (`crewlet retention readmit %s "+
		"-confirm %s`%s). %s this node's snapshot, which gives up what only the replaced rows hold.%s %s", none, keeps,
		words.And(others), where, named, named, each, words.And(others), named, named, each, it, instead, stale)
}

// apartFrom is [ReanchorInputs.apart] where one of the two opened the generation the other is stopped at, and no eviction
// counts from either: only the one that opened it goes on, HOWEVER MUCH THE OTHER HOLDS. Nil elsewhere.
func (in ReanchorInputs) apartFrom(others []string, themselves bool, none, stale string) error {
	if len(others) != 1 || themselves || in.evicts(others[0]) {
		return nil
	}
	if _, _, err := in.Case(); err != nil && slices.Contains(in.ReanchoredPeers, others[0]) {
		return refuseReanchor("%s. This node is stopped at the generation that %s opened, and no flag takes its rows past "+
			"it. So go on with the other's: run the verb on %s. Its answer says when to stop this node, which then takes its "+
			"snapshot. That gives up what only this node's rows hold, so keep a copy of its database. %s", none,
			words.And(others), words.And(others), stale)
	}
	if in.OwnOpened > in.Generation && in.standing(others[0]).waits(in.OwnOpened) {
		return refuseReanchor("%s. %s is stopped at generation %d, which this node opened, and no flag takes its rows past "+
			"it. Go on with this node's, so stop %s, re-run here with the force flag, and start %s again. It then takes this "+
			"node's snapshot. That gives up what only its rows hold, so keep a copy of its database. %s", none,
			words.And(others), in.OwnOpened, words.And(others), words.And(others), stale)
	}
	return nil
}

// furthest is which of nodes holds the most that these rows lack, "" where none does.
//
// A LATER GENERATION OF THE LIVE LOG COMES FIRST, however low its sequence: whoever opened it gave up what
// the older rows held beyond it. Where no record of it is left on the log, only its rows have what it wrote.
func (in ReanchorInputs) furthest(nodes []string) string {
	var later []GivenUp
	for _, peer := range in.Peers {
		if peer.Live && peer.Generation > in.Generation && slices.Contains(nodes, peer.Node) {
			later = append(later, peer.GivenUp)
		}
	}
	if len(later) > 0 {
		return furthestOf(later)
	}
	for _, peer := range in.FurtherOnDeleted { // the furthest first
		if slices.Contains(nodes, peer.Node) {
			return peer.Node
		}
	}
	ahead := slices.DeleteFunc(slices.Concat(givenOf(in.further()), in.fuller()), func(g GivenUp) bool {
		return !in.beyond(g) || !slices.Contains(nodes, g.Node)
	})
	if len(ahead) == 0 {
		return ""
	}
	return furthestOf(ahead)
}

// furthestOf is the node of the peer that stands furthest, by generation and then by sequence.
func furthestOf(peers []GivenUp) string {
	return slices.MaxFunc(peers, func(a, b GivenUp) int {
		return cmp.Or(cmp.Compare(a.Generation, b.Generation), cmp.Compare(a.Seq, b.Seq))
	}).Node
}

// Passes is every peer that counts and whose rows hold what a reanchor from these would give up: it takes
// this node's rows afterwards, whatever only its own held.
func (in ReanchorInputs) Passes() []string {
	if !in.ClaimsIdentity {
		return nil // every node re-anchors its own copy of such a log
	}
	past := slices.Clone(in.ReanchoredPeers)
	for _, peer := range in.FurtherOnDeleted {
		past = append(past, peer.Node)
	}
	for _, other := range in.Elsewhere {
		past = append(past, other.Peer)
	}
	for _, peer := range slices.Concat(givenOf(in.further()), in.fuller()) {
		past = append(past, peer.Node)
	}
	slices.Sort(past)
	return slices.DeleteFunc(slices.Compact(past), func(node string) bool { return node == "" || node == in.Node })
}

// fuller is the peers on the log whose rows hold what a trim took from it before these read it.
func (in ReanchorInputs) fuller() []GivenUp {
	if !in.below() {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(in.OnLog), func(g GivenUp) bool {
		return g.Generation < in.Generation || g.Generation == in.Generation && g.Seq <= in.reach()
	})
}

// givenUp is the peers' rows that a forced reanchor gives up, and what peers had read that lost theirs.
func (in ReanchorInputs) givenUp() []GivenUp {
	return slices.Concat(givenOf(in.further()), in.fuller(), in.Passed, in.readGivenUp())
}

// pastRunning refuses a reanchor that would go past a node which still runs or comes back, WHATEVER THE
// FLAGS: that node holds what this one lacks and serves it, so nothing is lost until this one goes on.
// An operator who means it stops that node first.
func (in ReanchorInputs) pastRunning() error {
	if len(in.Running) == 0 {
		return nil
	}
	are, nodes := make([]words.Said, len(in.Running)), make([]string, len(in.Running))
	var gives []string
	for i, peer := range in.Running {
		nodes[i], are[i] = peer.Node, words.Said(peer.Node+" is running")
		if peer.Away != "" {
			are[i] = words.Said(peer.Node + " " + peer.Away + ", so it still runs or comes back")
		}
		at := in.standing(peer.Node)
		if (at == nil || at.Serves) && (slices.Contains(in.ReanchoredPeers, peer.Node) ||
			slices.ContainsFunc(in.fuller(), func(g GivenUp) bool { return g.Node == peer.Node })) {
			gives = append(gives, peer.Node)
		}
	}
	its, it := "its", "it"
	if len(nodes) > 1 {
		its, it = "their", "them"
	}
	way := "Run the verb without a flag: its answer says how what both hold is kept"
	if len(gives) > 0 {
		way = fmt.Sprintf("This node takes a snapshot of %s by itself, which loses nothing, so there's nothing to re-anchor here",
			words.And(gives))
	}
	return refuseReanchor("%s, and this reanchor of %s would go past %s: what only %s rows hold would be gone, on "+
		"every node. No flag does that to a node that runs. %s. If %s is to go for good, stop %s first and re-run",
		words.And(are), in.Stream, words.And(nodes), its, way, words.And(nodes), it)
}

// unlooked is refusal, and that nobody could tell which of the peers it goes past still run: the force flag
// decides that, as it does for an eviction, so what it decides is said before it is given.
func (in ReanchorInputs) unlooked(refusal error) error {
	var told *Telling
	past := in.Passes()
	if in.RunningUnread == nil || len(past) == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	return &Telling{Say: fmt.Sprintf("%s. WHICH NODES RUN COULDN'T BE READ, so make sure yourself that %s is stopped "+
		"before you give the force flag: it goes past a node that runs as well then, and what only that one's rows "+
		"hold is lost", strings.TrimSuffix(told.Say, "."), words.And(past)), Err: told.Err}
}
