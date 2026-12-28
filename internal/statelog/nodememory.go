package statelog

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// NodeMemory is how a Gitlet node divided its memory when it started, in bytes:
// what [KindCodeMaintenanceRefused]'s remedy gives of the node it fires on, since
// the lines differ by what each node runs and the memory it has. Filled by the
// engine, which computes them (internal/nodebudget, which imports this package
// through the git cache). Zero on a node serving no git.
type NodeMemory struct {
	// Memory is what the node had.
	Memory int64
	// Runtime, Answers, PageCache, ReadLane, Boxes, Rebuild, Parent, Programs, Assistant
	// and Email are the lines it keeps beside Gitlet's transfers, nodebudget.Lines'
	// of the same names. Zero for one it does not keep.
	Runtime, Answers, PageCache, ReadLane, Boxes, Rebuild, Parent, Programs, Assistant, Email int64
	// Transfers is how many git transfers it admits at once, each keeping
	// PerTransfer.
	Transfers   int
	PerTransfer int64
	// Floor is the least it leaves its background work, and Needed the least
	// memory that keeps the lines, the transfers and the floor.
	Floor, Needed int64
}

// said is the division in one sentence, or "" for a node that made none.
func (m NodeMemory) said() string {
	if m.Memory == 0 {
		return ""
	}
	var kept []words.Said
	keep := func(bytes int64, what string) {
		if bytes > 0 {
			kept = append(kept, words.Said(bytesHuman(bytes)+" for "+what))
		}
	}
	keep(m.Runtime, "the Go runtime's pools and buffers")
	keep(m.Answers, "the answers in flight")
	keep(m.PageCache, "the store's page cache")
	keep(m.ReadLane, "its read lane")
	keep(m.Boxes, "its boxes' runs")
	keep(m.Rebuild, "its boxes' session rebuilds")
	keep(m.Parent, "the engine's parent process")
	keep(m.Programs, "its modules' programs")
	keep(m.Assistant, "Ask Crewlet's box")
	keep(m.Email, "the agents' email")
	if m.Transfers > 0 {
		keep(m.PerTransfer, fmt.Sprintf("each of its %d transfers", m.Transfers))
	}
	keep(m.Floor, "its background work's floor")
	return fmt.Sprintf("When it started, this node had %s of memory and set aside %s; what was left serves git "+
		"and adds to the background work. It needs at least %s to keep that floor.", bytesHuman(m.Memory),
		words.And(kept), bytesHuman(m.Needed))
}
