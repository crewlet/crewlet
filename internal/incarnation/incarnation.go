// Package incarnation names one running engine process: `{node}:{boot}`, its
// node's stable id (internal/config's node.id) and a fresh boot. It is the
// owner of the process's presence lease and of every lease the process holds
// as itself, and the address a request to one process names.
//
// A node id names a PLACEMENT and survives restarts; an incarnation names one
// process. A lease renews by owner string, so a draining predecessor holding
// the node's id would hold the seat beside its successor at one fencing epoch.
//
// A leaf, importing nothing of the module, so a package that may not reach
// config's graph (a state log domain) still makes the one cut.
package incarnation

import (
	"strings"

	"github.com/google/uuid"
)

// sep joins a node's id to a boot. No node id holds it (config.ValidNodeID),
// so the cut at its first occurrence is exact.
const sep = ":"

// New mints the incarnation of one process of node. No process-global cache:
// two engines in one process are two holders, and each calls it once, since a
// second mid-run fences it out of its own seats. The uuid is carried WHOLE: 32
// bits collide at tens of thousands.
func New(node string) string {
	return node + sep + uuid.NewString()
}

// Node is the node an incarnation belongs to: the id [New] wrote before the
// separator. ONE CUT, beside the one join, for every reader that holds a
// lease's owner and needs its node.
func Node(owner string) string {
	node, _, _ := strings.Cut(owner, sep)
	return node
}

// Split is owner's node and boot, ok only where owner has the shape [New]
// writes: a node, the separator, and a boot, neither empty. A reader that
// addresses one boot refuses any other shape, where [Node] would read "node"
// or "node:" as a boot of node.
func Split(owner string) (node, boot string, ok bool) {
	node, boot, ok = strings.Cut(owner, sep)
	return node, boot, ok && node != "" && boot != ""
}
