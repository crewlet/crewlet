package sandbox

import "context"

// noCell is a cell that this node cannot have, whatever its company declares: every box of it is
// refused with why.
//
// THE NODE TAKES THE COMPANY ALL THE SAME, since its agents in other cells run there, and none that
// needs this one is given to it (internal/engine's seatlacks.go).
type noCell struct{ why error }

// NoCell is the provider of a cell that this node cannot have, for why.
func NoCell(why error) Provider { return noCell{why: why} }

func (c noCell) Create(context.Context, Spec) (Sandbox, error) { return nil, c.why }

func (c noCell) Connect(context.Context, string) (Sandbox, error) { return nil, c.why }

func (c noCell) Attach(context.Context, string) (Sandbox, error) { return nil, c.why }

func (c noCell) Kill(context.Context, string) error { return c.why }
