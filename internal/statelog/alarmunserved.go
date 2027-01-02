package statelog

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

const (
	// UnservedGrace is how long agents may wait for a node that has what their model runs in before
	// somebody has to see to it: as long as a node is given to come back from a restart, which may be
	// the one that has it.
	UnservedGrace = NodeGoneGrace

	// unservedNamed is how many of those agents the alarm's line names.
	unservedNamed = 10
)

// ModelUnserved is what keeps agents that use a model entry from every live node: each of those they may
// run on is without something their work runs in, and it is this entry's. They wait then, and nothing of
// theirs fails where somebody would look.
type ModelUnserved struct {
	// Seats are those agents, by handle, sorted.
	Seats []string

	// Lacks is each thing that the entry's harness runs in and that one of those nodes is without.
	Lacks []ModelLack

	// For is how long the gathering node has found them waiting, at the least.
	For time.Duration
}

// ModelLack is one thing that a model entry's harness runs in and that some nodes are without.
type ModelLack struct {
	// Said is that it is missing, up to where the nodes' names follow: "no run starts in a container on".
	Said string

	// Nodes are those without it, by id, sorted.
	Nodes []string
}

// fresh reports whether they may only wait for what ends by itself. It raises no alarm then and ends none
// ([Unjudged]), so a node that has just begun to judge leaves what stands as it is.
func (u *ModelUnserved) fresh() bool { return u != nil && u.For < UnservedGrace }

// said is it in the alarm's sentence, of the entry called key.
func (u *ModelUnserved) said(key string) string {
	lacks := make([]string, len(u.Lacks))
	for i, lack := range u.Lacks {
		lacks[i] = lack.Said + " " + words.AndMore(lack.Nodes, signInNodesNamed)
	}
	return fmt.Sprintf("no node can run %s on %s: %s", words.AndMore(u.Seats, unservedNamed), key, strings.Join(lacks, "; "))
}
