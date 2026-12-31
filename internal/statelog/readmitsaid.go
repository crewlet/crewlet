package statelog

import (
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/words"
)

// readmission is how an answer names the readmission of an evicted node: AS THE RULE THAT WILL JUDGE IT DOES
// ([PermitReadmission]), so that nobody is sent to a step that is refused.
type readmission struct {
	verb   string // the command, with what it takes
	forced bool   // the flag is part of it
	refuse string // why it's refused with the flag too, "" where it isn't
}

// readmits is the readmission of node by a node that isn't evicted, over [ReanchorInputs.Readmits]. ONE THAT COULDN'T BE JUDGED is
// left to the command, whose answer says it.
func (in ReanchorInputs) readmits(node string) readmission {
	r := readmission{verb: fmt.Sprintf("`crewlet retention readmit %s -confirm %s`", node, node)}
	judged, known := in.Readmits[node]
	refusal, refused := errors.AsType[*ReadmissionRefusal](judged)
	switch {
	case known && judged == nil:
	case refused && refusal.Forceable():
		r.forced = true
		r.verb = fmt.Sprintf("`crewlet retention readmit %s -confirm %s -force`", node, node)
	case refused:
		r.refuse = refusal.Tell()
	default:
		r.verb += ", whose answer says whether that takes `-force`"
	}
	return r
}

// ReadmissionSaid is how node is readmitted once it has re-anchored a log, judged as [ReanchorInputs.Readmits] has it: the command, or
// why there is none. WHERE ANOTHER LOG'S ROWS ARE STILL A GENERATION BACK that log comes first: evicted after the others went on there
// too, the node goes on in it without the flag.
func ReadmissionSaid(node string, judged map[string]error) string {
	r := ReanchorInputs{Readmits: judged}.readmits(node)
	switch {
	case r.refuse != "":
		return "It can't be readmitted yet: " + r.refuse
	case r.forced:
		return fmt.Sprintf("Re-anchor first what else this node's rows are a generation back on. Then readmit it on a node that isn't "+
			"evicted: `crewlet retention readmit %s -confirm %s`, with `-force` where that log can't be re-anchored before", node, node)
	}
	return "Readmit it on a node that isn't evicted: " + r.verb
}

// readmitVerb is the command for one of nodes, each of them named where they take different ones. Those that can't be readmitted
// are left out, and can is false where none is left.
func (in ReanchorInputs) readmitVerb(nodes ...string) (verb string, can bool) {
	var forced []string
	left := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool {
		r := in.readmits(node)
		if r.forced {
			forced = append(forced, node)
		}
		return r.refuse != ""
	})
	switch {
	case len(left) == 0:
		return "", false
	case len(nodes) == 1:
		return in.readmits(left[0]).verb, true
	}
	verb = "`crewlet retention readmit <node> -confirm <node>`"
	if len(forced) == len(left) {
		verb = "`crewlet retention readmit <node> -confirm <node> -force`"
	} else if len(forced) > 0 {
		verb += ", with `-force` for " + words.And(forced)
	}
	if len(left) < len(nodes) {
		verb += "; only " + words.And(left) + " can be"
	}
	return verb, true
}
