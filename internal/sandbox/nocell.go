package sandbox

import (
	"context"
	"fmt"
)

// noCell is a cell that this node cannot have, whatever its company declares: every box of it is
// refused with why.
//
// THE NODE TAKES THE COMPANY ALL THE SAME, since its agents in other cells run there, and none that
// needs this one is given to it (internal/engine's seatlacks.go).
//
// A BOX THAT IS THERE, from when this node had the cell, is out of its reach as a container's is whose
// runtime has gone ([errRuntimeElsewhere]): its run goes on in a new one, wherever the agent goes.
type noCell struct{ why error }

// NoCell is the provider of a cell that this node cannot have, for why.
func NoCell(why error) Provider { return noCell{why: why} }

func (c noCell) Create(context.Context, Spec) (Sandbox, error) { return nil, c.why }

func (c noCell) Connect(context.Context, string) (Sandbox, error) { return nil, c.outOfReach() }

func (c noCell) Attach(context.Context, string) (Sandbox, error) { return nil, c.outOfReach() }

func (c noCell) Kill(context.Context, string) error { return c.outOfReach() }

func (c noCell) outOfReach() error { return fmt.Errorf("%w: %w", errRuntimeElsewhere, c.why) }
