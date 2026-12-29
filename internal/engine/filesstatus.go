package engine

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// memoryHolds is what keeps this node from holding the buffers of files beside those of the stores that it has, as it does while the company's
// files are moved there, nil where its memory keeps its floors with them: its lines sized on the memory that it read as it started, as it sizes
// them then ([Engine.floorsOn]), so that its next start isn't refused over them. A node that sized no lines (its memory unread) is held to none.
//
// ITS LINES STAY AS THEY ARE UNTIL THAT START. What the buffers take until then comes out of what the Go runtime may hold, whose limit counts
// them.
func (e *Engine) memoryHolds(files config.StoreObjects) error {
	sized := e.boxMemory.Load()
	if sized == nil {
		return nil
	}
	m := nodememory.Memory{Bytes: sized.memory, From: sized.from}
	if err := e.floorsOn(e.boot, e.budgetWith(files), m, sized.gitlet); err != nil {
		return fmt.Errorf("this node's memory can't keep its floors with the buffers of %s beside those of the store that the company's files are "+
			"in, both of which it holds until every file has moved: %w", files.Identity(), err)
	}
	return nil
}

// budgetWith is this node's work ([Engine.budgetNode]) with files beside the stores that it has, and WITH NO LINE FOR WHAT IT STARTS WITHOUT
// ([Engine.holdCompanyWork]): its agents' email, its modules' programs and Ask Crewlet's box.
func (e *Engine) budgetWith(files config.StoreObjects) nodebudget.Node {
	budget := e.budgetNode(e.boot, files)
	budget.Programs, budget.Assistant, budget.Email = false, false, 0
	return budget
}
