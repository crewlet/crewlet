package duty

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// WHAT A MODEL FINDS IS PAID FOR, so it stays with the run that paid until the log has it. The
// log can be away for minutes, while its stream has no leader, and a pass made again to write
// what the first had found costs what the first did. So a run's record waits behind its
// findings, and both are written at every tick that holds the lease until the log takes them.
// Each attempt decides anew against the findings as they then stand: what an earlier one wrote
// is not written twice, and what a person answered meanwhile stays answered.

// A PASS IS PAID FOR ONCE, WHATEVER CAME OF IT. One that reached its ceiling, or whose model
// declined, would do the same a minute later, so a run records that its model's pass was made
// and that it is over, beside what the pass concluded about.

// The scopes that mark a pass of the model's: the day's made, whatever came of it, the day's
// over, and an investigation's slot over.
const (
	PassTriedScope = "model_pass_tried"
	PassScope      = "model_pass"
	DeepPassScope  = "deep_pass"
)

// MarksAPass reports whether scope says that a pass was made rather than what one concluded
// about.
func MarksAPass(scope string) bool {
	return scope == PassTriedScope || scope == PassScope || scope == DeepPassScope
}

// marked is scope as a run records it done, with no finding of its own.
func marked(scope string) ScopeRun {
	return ScopeRun{Scope: scope, Status: ScopeDone, Steps: map[advisor.Step]int{}}
}

// marks reports whether r records scope.
func (r Run) marks(scope string) bool {
	return slices.ContainsFunc(r.Scopes, func(s ScopeRun) bool { return s.Scope == scope })
}

// over reports whether r's model came to an end of its own, which is paid for whatever ended
// the step after it.
func (r Run) over() bool { return r.marks(PassScope) || r.marks(DeepPassScope) }

// found is what a model found and explained on one run.
type found struct {
	// mu holds one attempt at a time: a press several people made is one run under several
	// records, some written beside the tick and some by it.
	mu sync.Mutex
	// made is when the model was done, on the fleet's time.
	made fleettime.Started
	// reading is what observed concludes about, of no group where it concludes nothing.
	reading  advisor.Reading
	observed []advisor.Observation
	// explained is each explanation the log has not taken.
	explained []advisor.Explained
	// steps is the count on the run's record of the steps taken, and took each finding's key
	// that is in it: a step written again, because nobody answered for it, counts once.
	steps   map[advisor.Step]int
	took    map[string]bool
	written bool
}

// finds leaves with run what its model, done by now, found and explained, and what that
// concludes about. It is the newest reading of a model's this holder has, so an older one that
// still waits is let go ([Duty.replaced]).
func (d *Duty) finds(run *Run, reading advisor.Reading, pass ModelRun) {
	run.found = &found{made: advisor.FleetReading(d.Fleet).Started(), reading: reading, observed: pass.Observations,
		explained: pass.Explained, took: map[string]bool{}}
	if len(reading.Groups) == 0 {
		return
	}
	scopes := scopesOf(reading)
	run.found.steps = scopes[0].Steps
	run.Scopes = append(run.Scopes, scopes...)
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	d.deep.newest = run.found.made
}

// settle writes what f holds that the log has not taken, and answers nil once nothing of it is
// left to write.
func (d *Duty) settle(ctx context.Context, f *found) error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for ; len(f.explained) > 0; f.explained = f.explained[1:] {
		e := f.explained[0]
		if err := d.Log.Explain(ctx, e); refused(err) {
			log.WarnContext(ctx, "advisor_explanation_not_recorded", "finding", e.ID, "error", err.Error())
		} else if err != nil {
			return fmt.Errorf("explain the finding %s: %w", e.ID, err)
		}
	}
	if f.written || len(f.reading.Groups) == 0 {
		return nil
	}
	live, err := d.Log.Live(ctx)
	if err == nil {
		f.reading.LastDone, err = d.Log.LastDone(ctx)
	}
	if err != nil {
		return fmt.Errorf("read the findings it decides about: %w", err)
	}
	// ASKED AFTER THE FINDINGS ARE READ, so none a newer reading opened is among them unseen.
	if d.replaced(f) {
		clear(f.steps)
	} else {
		for _, t := range advisor.Reconcile(live, f.observed, f.reading) {
			err := d.Log.Record(ctx, t, f.reading.At)
			if refused(err) {
				log.WarnContext(ctx, "advisor_finding_not_recorded", "step", string(t.Step), "error", err.Error())
				continue
			}
			if key := about(t).Key(); !f.took[key] {
				f.took[key] = true
				f.steps[t.Step]++
			}
			if err != nil {
				return fmt.Errorf("write a finding of the model's: %w", err)
			}
		}
	}
	f.written = true
	return nil
}

// replaced reports whether a model read the company again after f was found, on this holder or,
// by the log, on another: what that one found stands, and f, which would close it, is let go.
func (d *Duty) replaced(f *found) bool {
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	return d.deep.newest.After(f.made) || f.reading.LastDone[string(advisor.GroupModel)].After(f.made)
}

// about is the observation t is about: what the run observed, or what was stored.
func about(t advisor.Transition) *advisor.Observation {
	if t.Observed != nil {
		return t.Observed
	}
	return &t.Stored.Observation
}

// refused reports whether err is the log's answer that it never takes a write, which writing it
// again does not change.
func refused(err error) bool {
	return errors.Is(err, advisordomain.ErrInvalid) || errors.Is(err, advisordomain.ErrIllegalMove)
}
