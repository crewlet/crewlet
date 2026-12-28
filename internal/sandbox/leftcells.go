package sandbox

import (
	"context"
	"errors"
	"maps"
	"time"
)

// WHAT LIES ON A HOST PAST THE CELL THAT MADE IT. A live reload keeps a dropped
// cell's backend ([Manager.carrying]); a restart has only the box root to go by, and
// this file makes the same retired backend from what lies there, so that the host's
// sweep, the poll of a job still running and the orphan reaper go on as after a
// reload. What no backend here may remove is said ([LeftBoxes]).

// LeftCells is a retired backend for each local cell that left boxes under
// opts.StateDir's root and that reached says nothing reaches yet: none for a root
// with no box of this engine's ([EngineID]). AN ERROR IS A ROOT THAT COULD NOT BE
// READ, an engine that cannot tell which it is or a runtime that did not answer, never
// an empty root: its caller asks again, and has the cells that could be told.
//
// THE CONTAINER CELL ONLY OVER THE RUNTIME THAT HOLDS A BOX THERE ([Local.holds]): over
// any other it would reach none. Where this host has none that does, the direct cell
// alone comes back, by which the boxes are listed and said.
func LeftCells(ctx context.Context, opts LocalOptions, reached func(Placement) bool) (map[Placement]Provider, error) {
	opts.Placement, opts.Image = Direct, ""
	direct, err := NewLocal(opts)
	if err != nil {
		return nil, err
	}
	names, err := direct.boxNames()
	if err != nil || len(names) == 0 {
		return nil, err
	}
	engine, err := opts.Engine.id()
	if err != nil {
		return nil, err
	}
	var plain bool
	var contained []containedBox
	for _, id := range names {
		layout := direct.layoutOf(id)
		made, err := recordedMaker(layout)
		switch {
		case absent(err) && time.Since(lastSeen(layout)) < minReapAge:
			// Another engine may be making it; a later ask finds one that stays.
		case err != nil:
			plain = true // Nobody says whose it is: to be reaped or said.
		case made.Engine != engine:
		case made.Runtime == "":
			plain = true
		default:
			contained = append(contained, containedBox{layout: layout, made: made})
		}
	}
	left := map[Placement]Provider{}
	var untold error
	if len(contained) > 0 && !reached(Container) {
		container, err := runtimeOf(ctx, direct, contained)
		if container != nil {
			left[Container] = container
		} else if untold = err; err == nil {
			plain = true
		}
	}
	if plain && !reached(Direct) {
		left[Direct] = direct
	}
	return left, untold
}

// containedBox is a container box and what it records made it.
type containedBox struct {
	layout boxLayout
	made   boxMaker
}

// runtimeOf is the container cell beside direct over the first runtime on this host that
// holds one of boxes, by the command each names: nil where none does, with an error
// where one did not answer.
func runtimeOf(ctx context.Context, direct *Local, boxes []containedBox) (*Local, error) {
	type cell struct {
		local *Local
		held  heldContainers
	}
	cells := map[string]cell{}
	var untold error
	for _, box := range boxes {
		over, known := cells[box.made.CLI]
		if !known {
			if path, err := ResolveContainerRuntime(box.made.CLI); err == nil {
				opts := direct.opts
				opts.Placement = Container
				over.local = &Local{opts: opts, root: direct.root,
					cli: containerCLI{path: path, declared: maps.Clone(opts.RuntimeEnv)}}
				over.held = over.local.held(ctx)
			}
			cells[box.made.CLI] = over
		}
		if over.local == nil {
			continue
		}
		err := over.local.holds(box.layout, box.made, over.held)
		if err == nil {
			return over.local, nil
		}
		if !errors.Is(err, errRuntimeElsewhere) {
			untold = err
		}
	}
	return nil, untold
}

// Reaches reports whether a backend here serves placement's boxes, one of a retired
// cell included.
func (m *Manager) Reaches(placement Placement) bool {
	if m == nil {
		return false
	}
	_, configured := m.providers[placement]
	_, retired := m.retired[placement]
	return configured || retired
}

// retiring is this manager with cells it does not reach kept as retired backends, a
// copy as [Manager.carrying]'s is. One it reaches already keeps its backend, so a
// root never has two of one cell.
func (m *Manager) retiring(cells map[Placement]Provider) *Manager {
	with := *m
	with.retired = maps.Clone(m.retired)
	if with.retired == nil {
		with.retired = map[Placement]Provider{}
	}
	for placement, provider := range cells {
		if !m.Reaches(placement) {
			with.retired[placement] = provider
		}
	}
	return &with
}

// ReapOrphans removes the boxes left on this host that record neither a run nor a
// check and that nothing uses ([Local.reapOrphans]), one cell after another. A launch
// does so too, and where no box is made any more nothing else would.
func (m *Manager) ReapOrphans(ctx context.Context) {
	for _, l := range m.here() {
		l.reapOrphans(ctx, l.opts.HostGrace)
	}
}
