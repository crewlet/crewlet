package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

// boxNames are the boxes under this backend's root, whatever they record; an
// error is a root that could not be listed.
func (l *Local) boxNames() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(l.root, "boxes"))
	switch {
	case absent(err):
		return nil, nil
	case err != nil:
		return nil, localErrorf("listing the boxes under %s: %v", l.root, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && checkBoxID(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// boxReacher is a backend that may hold a box's files and not reach what runs in
// it ([Local.Reaches]).
type boxReacher interface {
	Reaches(id string) bool
}

var _ boxReacher = (*Local)(nil)

// reachesBox reports whether box id of placement can be ended from here. ONE THAT
// CANNOT IS NOT LISTED TO ITS RECLAIMER, which would try it and fail on every
// pass: it is said instead ([LeftBoxes]).
func (m *Manager) reachesBox(placement Placement, id string) bool {
	provider, err := m.Provider(placement)
	if err != nil {
		return false
	}
	reacher, ok := provider.(boxReacher)
	return !ok || reacher.Reaches(id)
}

// LeftBox is a box on this host that no run and no check here will end, and why.
type LeftBox struct {
	SandboxID string
	Path      string
	Why       string
	// Others is whether it is another engine's ([EngineID]), which may be using it.
	Others bool
}

// Left are the boxes under the roots of this manager's local cells that no run and
// no check here ends: another engine's, one whose records cannot be read, one that says
// not who made it, and one made in a cell or a runtime this node does not have.
func (m *Manager) Left() ([]LeftBox, error) {
	seen := map[string]bool{}
	var out []LeftBox
	var failed []error
	for _, l := range m.here() {
		if seen[l.root] {
			continue
		}
		seen[l.root] = true
		engine, err := l.opts.Engine.id()
		if err != nil {
			failed = append(failed, err)
			continue
		}
		names, err := l.boxNames()
		failed = append(failed, err)
		for _, id := range names {
			layout := l.layoutOf(id)
			if why, others := m.leftWhy(layout, engine); why != "" {
				out = append(out, LeftBox{SandboxID: id, Path: layout.root, Why: why, Others: others})
			}
		}
	}
	return out, errors.Join(failed...)
}

// leftWhy is why neither a run nor a check here ends the box at layout, "" for one
// they end, and for the orphan reaper's unless it was made for something unknown.
func (m *Manager) leftWhy(layout boxLayout, engine uuid.UUID) (why string, others bool) {
	run, recorded, runErr := recordedRun(layout)
	made, madeErr := recordedMaker(layout)
	cell := Direct
	if made.Runtime != "" {
		cell = Container
	}
	elsewhere := !m.reachesBox(cell, layout.id)
	// WHAT NEITHER A RUN NOR A CHECK NAMES IS NO ENGINE'S: the orphan reaper of
	// whichever reaches it takes it.
	named := (recorded || runErr != nil) && !run.Build
	switch {
	case absent(madeErr) && !recorded && runErr == nil:
		return "", false
	case absent(madeErr):
		return "it does not say which engine made it", false
	case madeErr != nil:
		return "its record of what made it cannot be read", false
	case made.Engine != engine && (named || elsewhere):
		return fmt.Sprintf("it was made by another engine, %s", made.Engine), true
	case elsewhere && cell == Direct:
		return "it was made in the direct cell, which this node does not run now", false
	case elsewhere:
		return fmt.Sprintf("its container is in %s, which this node does not find, or runs with other settings",
			cmp.Or(made.CLI, "a container runtime")), false
	case runErr != nil:
		return "its record of what it was made for cannot be read, so it goes only once nothing has used it " +
			"for providers.sandbox.host_grace_seconds", false
	}
	return "", false
}

// leftSaidEvery is how often a box that is left is said again: it stays until a
// person acts, so a line a day keeps it in sight of whoever reads the log.
const leftSaidEvery = 24 * time.Hour

// LeftBoxes says the boxes nothing removes from a host ([Manager.Left]), each once
// as it is first found and then once a day, and another engine's in one line for
// all of them, which come and go with its runs. Its zero value has said none.
type LeftBoxes struct {
	mu   sync.Mutex
	said map[string]time.Time // by a box's path, another engine's by why it is left
}

// Say says those of m's host that are due at now. drawn is whether this engine's id
// is new with this start: another's boxes may then be its own node's, from before a
// store directory that did not last ([EngineID]), and nobody's now. A WARNING THEN,
// since only a person can tell.
func (b *LeftBoxes) Say(ctx context.Context, m *Manager, now time.Time, drawn bool) {
	left, err := m.Left()
	if err != nil {
		log.WarnContext(ctx, "sandbox_boxes_left_unlisted", "error", err.Error(), "detail", "the next pass tries again")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	said := make(map[string]time.Time, len(left))
	due := func(key string) bool {
		if _, now := said[key]; now {
			return false
		}
		last, before := b.said[key]
		if before && now.Sub(last) < leftSaidEvery {
			said[key] = last
			return false
		}
		said[key] = now
		return true
	}
	for _, box := range left {
		switch {
		case box.Others && drawn && due(box.Why):
			log.WarnContext(ctx, "sandbox_boxes_of_another_engine", "path", filepath.Dir(box.Path), "why", box.Why,
				"detail", "this node drew its engine id at this start. If its store's directory was lost or replaced, "+
					"these boxes are its own from before: nothing removes them, so delete them once nothing runs in "+
					"them, and keep that directory on storage that lives as long as the box root's")
		case box.Others && due(box.Why):
			log.InfoContext(ctx, "sandbox_boxes_of_another_engine", "path", filepath.Dir(box.Path), "why", box.Why,
				"detail", "that engine removes them; delete them yourself only if it is gone for good")
		case !box.Others && due(box.Path):
			log.WarnContext(ctx, "sandbox_box_left", "sandbox_id", box.SandboxID, "path", box.Path, "why", box.Why,
				"detail", "no run or check here ends the box: bring back the cell or the runtime it was made in and restart "+
					"the engine, or delete its directory once nothing runs in it")
		}
	}
	if err == nil {
		b.said = said
		return
	}
	// A ROOT UNREAD HAS NOT LOST ITS BOXES: what was said of them stands.
	if b.said == nil {
		b.said = map[string]time.Time{}
	}
	maps.Copy(b.said, said)
}
