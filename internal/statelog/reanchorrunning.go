package statelog

import (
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
	for _, peer := range slices.Concat(in.further(), in.fuller()) {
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

// givenUp is the peers' rows that a forced reanchor gives up.
func (in ReanchorInputs) givenUp() []GivenUp {
	return slices.Concat(in.further(), in.fuller(), in.Passed)
}

// pastRunning refuses a reanchor that would go past a node which still runs or comes back, WHATEVER THE
// FLAGS: that node holds what this one lacks and serves it, so nothing is lost until this one goes on.
// An operator who means it stops that node first.
func (in ReanchorInputs) pastRunning() error {
	if len(in.Running) == 0 {
		return nil
	}
	are, nodes, keeps := make([]words.Said, len(in.Running)), make([]string, len(in.Running)), true
	for i, peer := range in.Running {
		nodes[i], are[i] = peer.Node, words.Said(peer.Node+" is running")
		if peer.Away != "" {
			are[i] = words.Said(peer.Node + " " + peer.Away + ", so it still runs or comes back")
		}
		keeps = keeps && (slices.Contains(in.ReanchoredPeers, peer.Node) ||
			slices.ContainsFunc(in.fuller(), func(g GivenUp) bool { return g.Node == peer.Node }))
	}
	its, it := "its", "it"
	if len(nodes) > 1 {
		its, it = "their", "them"
	}
	way := "Run the verb without a flag: its answer says how what both hold is kept"
	if keeps {
		way = fmt.Sprintf("This node takes %s snapshot by itself, which loses nothing, so there's nothing to re-anchor here", its)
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
