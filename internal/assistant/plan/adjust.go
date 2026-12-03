package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// Adjustment is what a plan step's run changes of the rest of its goal plan
// once it finds something the plan did not know (ADR-0186): steps no longer
// needed, steps that must change, and new steps, with why in one line.
type Adjustment struct {
	// Drop are steps no longer needed, by id.
	Drop []string
	// Change are steps that must change, each under the id it replaces.
	Change []GoalStep
	// Add are new steps, in order, placed after the step After names.
	Add   []GoalStep
	After string
	// Reason is what the run found, drawn as "Updated after: <reason>".
	Reason string
	// Running is the step whose run adjusts the plan: it ends itself with
	// browser_end, so it is never dropped or changed here.
	Running string
}

// Adjust is prev's next revision with a applied, every fault named at once.
// A step it keeps is carried exactly as it was bound, a step it changes or
// adds is bound as [Compose] binds one, and where each browser step's file
// goes is bound again over the new order ([uploads]), so a step whose file
// now goes elsewhere counts as changed. A step that happened ([Happened]) and
// the running step are never dropped or changed, nor is the page that takes
// their file.
// prev is the plan as evaluated now.
func Adjust(ctx context.Context, prev wire.PlanCard, g Goal, a Adjustment) (wire.PlanCard, error) {
	switch {
	case prev.Source != wire.PlanFromGoal:
		return wire.PlanCard{}, fmt.Errorf("%w: a setup plan is the integration's own and is never "+
			"adjusted", ErrStep)
	case prev.Stopped:
		return wire.PlanCard{}, fmt.Errorf("%w: the person stopped this plan", ErrStep)
	}
	var faults []string
	reason := strings.TrimSpace(a.Reason)
	if reason == "" || len(reason) > MaxTitleBytes*2 || strings.ContainsAny(reason, "\n") {
		faults = append(faults, fmt.Sprintf("reason: one line of at most %d bytes", MaxTitleBytes*2))
	}
	if len(a.Drop)+len(a.Change)+len(a.Add) == 0 {
		faults = append(faults, "name a step to drop, change or add")
	}
	byID := map[string]wire.PlanStep{}
	for _, s := range prev.Steps {
		byID[s.ID] = s
	}
	// THE STEPS IT REMOVES OR REWRITES: later work, never what happened.
	touched := map[string]string{}
	touch := func(id, how string) {
		was, ok := byID[id]
		switch {
		case !ok:
			faults = append(faults, fmt.Sprintf("%s: the plan has no such step to %s", id, how))
		case touched[id] != "":
			faults = append(faults, fmt.Sprintf("%s: named to %s and to %s", id, touched[id], how))
		case id == a.Running:
			faults = append(faults, fmt.Sprintf("%s: this run's own step ends with browser_end, "+
				"never by an adjustment", id))
		case Happened(was):
			faults = append(faults, fmt.Sprintf("%s: it happened (%s), so it stays", id, was.State))
		}
		touched[id] = how
	}
	for _, id := range a.Drop {
		touch(id, "drop")
	}
	for _, s := range a.Change {
		touch(s.ID, "change")
	}
	for _, s := range prev.Steps {
		if settled(s, a) && s.Browser != nil && touched[s.Browser.Upload] == "drop" {
			faults = append(faults, fmt.Sprintf("%s: it takes the file %s brings, so it stays",
				s.Browser.Upload, s.ID))
		}
	}
	for _, s := range a.Add {
		switch _, ok := byID[s.ID]; {
		case ok:
			faults = append(faults, s.ID+": the plan has a step by this id; add a new step by a new id")
		case slices.Contains(g.Retired, s.ID):
			faults = append(faults, s.ID+": an earlier revision dropped a step by this id; name a "+
				"new step by a new id")
		}
	}
	if _, ok := byID[a.After]; len(a.Add) > 0 && (!ok || touched[a.After] == "drop") {
		faults = append(faults, fmt.Sprintf("after: %q is no step the plan keeps", a.After))
	}
	if n := len(prev.Steps) - len(a.Drop) + len(a.Add); n > MaxSteps {
		faults = append(faults, fmt.Sprintf("steps: the plan would hold %d, at most %d", n, MaxSteps))
	}
	next := prev.Revision + 1
	changed, bad := bindEach(ctx, g, a.Change, next)
	faults = append(faults, bad...)
	added, bad := bindEach(ctx, g, a.Add, next)
	faults = append(faults, bad...)
	if len(faults) > 0 {
		return wire.PlanCard{}, &Faults{List: faults}
	}
	steps, kept := adjusted(prev, a, changed, added)
	uploads(ctx, g.Binder, steps, kept)
	rev := &wire.PlanRevision{Reason: reason}
	for _, s := range steps {
		switch was, ok := byID[s.ID]; {
		case !ok:
			rev.Added = append(rev.Added, s.ID)
		case fingerprint(s) != fingerprint(was):
			rev.Edited = append(rev.Edited, s.ID)
		}
	}
	for _, id := range a.Drop {
		rev.Dropped = append(rev.Dropped, wire.PlanDropped{ID: id, Title: byID[id].Title})
	}
	taint := g.Taint
	if taint == "" {
		taint = prev.Taint
	}
	card := wire.PlanCard{PlanID: prev.PlanID, Source: wire.PlanFromGoal, Title: prev.Title,
		From: prev.From, Revision: next, Revised: rev, Steps: steps, Taint: taint}
	return Evaluate(card, assistantdomain.PlanState{}, Facts{}), nil
}

// settled reports whether s stays exactly as bound, where its file goes
// included: it happened, or it is the step whose run adjusts the plan.
func settled(s wire.PlanStep, a Adjustment) bool { return Happened(s) || s.ID == a.Running }

// adjusted is prev's steps with a applied, the changed and added steps bound,
// and the [settled] steps, whose file's destination stays as it was.
func adjusted(prev wire.PlanCard, a Adjustment, changed, added []wire.PlanStep) ([]wire.PlanStep, map[string]bool) {
	kept := map[string]bool{}
	var out []wire.PlanStep
	for _, was := range prev.Steps {
		if slices.Contains(a.Drop, was.ID) {
			continue
		}
		if i := slices.IndexFunc(changed, func(s wire.PlanStep) bool { return s.ID == was.ID }); i >= 0 {
			changed[i].Added = was.Added
			out = append(out, changed[i])
		} else {
			kept[was.ID] = settled(was, a)
			out = append(out, asBound(was))
		}
		if was.ID == a.After {
			out = append(out, added...)
		}
	}
	return out, kept
}

// asBound is s, a step of an evaluated card, as it was bound: what
// [Evaluate] and the plan's marks set on it are left for them to set again.
func asBound(s wire.PlanStep) wire.PlanStep {
	s.State, s.Check, s.Run, s.Watch, s.Reopenable, s.AwaitsPress = "", nil, nil, "", false, false
	if s.Change != nil {
		change := *s.Change
		change.ProposalID, change.ProposalState = nil, ""
		s.Change = &change
	}
	return s
}
