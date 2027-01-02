package statelog

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// readmission is how an answer names the readmission of an evicted node: AS THE RULE THAT WILL JUDGE IT DOES
// ([PermitReadmission]), so that nobody is sent to a step that is refused.
type readmission struct {
	verb   string // the command, with what it takes
	forced bool   // the flag is part of it
	refuse string // why it's refused with the flag too, "" where it isn't
	left   string // how it goes on without its rows, and with them, beside a node that counts further on ([ReadmissionRefusal.Left])
	silent bool   // it's refused since the register has no row of the node, which shows where it stands only once it runs

	past *ReadmissionRefusal // what the flag goes past, nil where it takes none
}

// EvictedPeers is every other evicted node that an answer may send to: those of the register, and those that only records of the log
// show to hold what this reanchor makes void.
func (in ReanchorInputs) EvictedPeers() (nodes []string) {
	for _, row := range in.Others {
		if row.Evicted {
			nodes = append(nodes, row.Node)
		}
	}
	for _, r := range in.Voids {
		for _, h := range r.Holders {
			if h.Evicted && !slices.Contains(nodes, h.Node) {
				nodes = append(nodes, h.Node)
			}
		}
	}
	return nodes
}

// readmitCommand is the command that readmits node, with flag after it, which is "" or " -force".
func readmitCommand(node, flag string) string {
	return fmt.Sprintf("`crewlet retention readmit %[1]s -confirm %[1]s%[2]s`", node, flag)
}

// readmits is the readmission of node by a node that isn't evicted, over [ReanchorInputs.Readmits]. ONE THAT COULDN'T BE JUDGED is
// left to the command, whose answer says it.
func (in ReanchorInputs) readmits(node string) readmission {
	r := readmission{verb: readmitCommand(node, "")}
	judged, known := in.Readmits[node]
	refusal, refused := errors.AsType[*ReadmissionRefusal](judged)
	switch {
	case known && judged == nil:
	case refused && refusal.Forceable():
		r.forced, r.past = true, refusal
		if r.verb = readmitCommand(node, " -force"); refusal.stops() != "" {
			r.verb += ", which " + refusal.stops()
		}
	case refused:
		r.silent = !refusal.Published
		if r.refuse = refusal.Tell(); refusal.Left() {
			r.left = refusal.without()
			if evict, gives := refusal.GoneFirst(); evict != "" {
				r.left += fmt.Sprintf(". %s, on a node that isn't evicted there, or, if there's none, on a new data node under another "+
					"id with an empty database. Then readmit %[2]s there with `-force`, and re-anchor the log on %[2]s. %[3]s", evict, node, gives)
			}
		}
	default:
		r.verb += ", whose answer says whether that takes `-force`"
	}
	return r
}

// Readmitted is the nodes whose readmission an answer from these facts can name, which [ReanchorInputs.Readmits] judges: every evicted
// peer it may send to, and this one where it's evicted or NOBODY CAN PLACE AN EVICTION of it (Unplaced), of which its rows may say nothing.
func (in ReanchorInputs) Readmitted(evicted bool) (nodes []string) {
	if evicted || slices.Contains(in.Unplaced, in.Node) {
		nodes = append(nodes, in.Node)
	}
	return append(nodes, in.EvictedPeers()...)
}

// afterwards is how this node is readmitted where it took the snapshot of a node that counts. WHAT REFUSES IT BEFORE, with the flag or
// without, is that the log left or lost the generation of the rows it has, or that they are behind a trim. THE FLAG GOES BY THOSE ROWS,
// and not by the snapshot: the node that gives one can be a generation back on another log itself. Where forcing it stops the others the
// command is the one without the flag, which is refused before the snapshot and stops nobody.
func (back readmission) afterwards() string {
	switch {
	case back.refuse != "":
		return fmt.Sprintf("This node is readmitted there then (%s), and not before: %s", back.verb, back.refuse)
	case back.forced && back.past.stops() != "":
		return fmt.Sprintf("This node is readmitted there then (%s, whose answer says whether that still takes `-force`). Don't force it before "+
			"this node has that snapshot: that %s", readmitCommand(back.past.NodeID, ""), back.past.stops())
	case back.forced:
		return fmt.Sprintf("This node is readmitted there then (%s, which needs the flag only while this node's rows are of another "+
			"generation of a log than the one it is at)", back.verb)
	}
	return fmt.Sprintf("This node is readmitted there then (%s)", back.verb)
}

// cannot is what is left for a node whose readmission is refused with the flag too, "" for one that can be readmitted.
func (back readmission) cannot() string {
	switch {
	case back.left != "":
		return "It can't go on from its rows: " + back.refuse + ". " + back.left
	case back.silent:
		return "Whether it can go on from its rows isn't known: " + back.refuse + ". Start it if it doesn't run, and ask here again once " +
			"`crewlet retention status` lists it"
	case back.refuse != "":
		return "It can't go on from its rows: " + back.refuse + ". It takes the snapshot of a node that has one to give by itself, which " +
			"gives up what only its rows hold. Keep " + copyOfRows + " before that"
	}
	return ""
}

// ReadmissionSaid is how node is readmitted once it has re-anchored a log, judged as [ReanchorInputs.Readmits] has it: the command, or
// why there is none. WHERE ANOTHER LOG'S ROWS ARE STILL A GENERATION BACK that log comes first: evicted after the others went on there
// too, the node goes on in it without the flag.
func ReadmissionSaid(node string, judged map[string]error) string {
	r := ReanchorInputs{Readmits: judged}.readmits(node)
	switch {
	case r.left != "":
		return "It can't be readmitted with the rows it has: " + r.refuse + ". " + r.left
	case r.refuse != "":
		return "It can't be readmitted yet: " + r.refuse
	case r.forced:
		price := ""
		if stops := r.past.stops(); stops != "" {
			price = ". Forced, that " + stops
		}
		return fmt.Sprintf("Re-anchor first what else this node's rows are a generation back on. Then readmit it on a node that isn't "+
			"evicted: %s, with `-force` where that log can't be re-anchored before%s", readmitCommand(node, ""), price)
	}
	return "Readmit it on a node that isn't evicted: " + r.verb
}

// readmitVerb is the command for one of nodes, each of them named where they take different ones. Those that can't be readmitted
// are left out, and can is false where none is left.
func (in ReanchorInputs) readmitVerb(nodes ...string) (verb string, can bool) {
	var forced, stops []string
	left := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool {
		r := in.readmits(node)
		if r.forced {
			if forced = append(forced, node); r.past.stops() != "" {
				stops = append(stops, fmt.Sprintf("; forced for %s, that %s", words.And([]string{node}), r.past.stops()))
			}
		}
		return r.refuse != ""
	})
	switch {
	case len(left) == 0:
		return "", false
	case len(nodes) == 1:
		return in.readmits(left[0]).verb, true
	}
	verb = readmitCommand("<node>", "")
	if len(forced) == len(left) {
		verb = readmitCommand("<node>", " -force")
	} else if len(forced) > 0 {
		verb += ", with `-force` for " + words.And(forced)
	}
	if len(left) < len(nodes) {
		verb += "; only " + words.And(left) + " can be, and for any other the command says why not"
	}
	return verb + strings.Join(stops, ""), true
}
