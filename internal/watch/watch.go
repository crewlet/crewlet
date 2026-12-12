// Package watch is the engine's watches: a check run on a work item's behalf,
// on a cadence and with no model turn, that wakes the item only when the
// check's result changes or matches (ADR-0162, "a watch is a wait the engine
// checks").
//
// # What a watch is
//
// An agent registers one on its item with `watch_work_item`; a plan's wait
// step registers one on its follow-up item. Registration sets the item's
// start to the watch's until and its wait reason to the watch's words, so the
// item reads `waiting` and is out of the ready set. The duty ([Duty]) runs
// each running watch at its cadence. A run whose result differs from the last
// one kept writes a `watch` record; a run that finds nothing new writes none,
// since its instants live in the coordination store ([Schedule]). A result
// that matches the watch's wake moves the item's start to now, so its
// assignee's pickup hands it once, and ends the watch. At until with no wake
// the start passes by itself.
//
// # What a watch may run
//
// A vendor probe or a public URL check, read with the credential the engine
// already reads that integration with ([check.Prober]) or anonymously. An
// engine route read and a setup requirement read are a person's: nothing in
// the engine reads a route with a seat's authority, so a watch refuses them
// rather than read as somebody it is not. An agent check costs the seat a
// model turn per run, the very cost a watch avoids, and is never watchable.
//
// # Caps
//
// Each value is a constant with its reason at the definition, and none is
// config: no company has an honest reason to differ yet.
package watch

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The caps (design 5.3).
const (
	// MinProbeInterval: a CI run takes minutes, and a GitHub installation's
	// 5,000 calls an hour are shared with the agent's own work; ten watches
	// at five minutes cost 120 an hour.
	MinProbeInterval = 5 * time.Minute
	// MinURLInterval: DNS and CDN changes move in minutes, and a faster
	// fetch only loads the company's own site.
	MinURLInterval = 5 * time.Minute
	// MaxDuration: the longest outside wait in the integrations (a store
	// review, DNS propagation, an account's verification) is days; longer is
	// a date, not a watch.
	MaxDuration = 14 * 24 * time.Hour
	// MaxPerSeat: a seat watching more than ten things at once is polling as
	// its work, which a watch is not for.
	MaxPerSeat = 10
	// MaxPerCompany bounds the duty's work per tick.
	MaxPerCompany = 200
	// Jitter spreads runs registered together, a tenth of the cadence each way.
	Jitter = 0.10
	// MaxBackoff is how far a vendor's rate limit stretches a watch's
	// cadence: doubled per limit, up to four times its own.
	MaxBackoff = 4
)

// The refusals a registration wraps.
var (
	ErrNotWatchable = errors.New("watch: the check is not one a watch may run")
	ErrCap          = errors.New("watch: a watch cap holds")
	ErrInvalid      = errors.New("watch: the watch is not valid")
)

// MinInterval is k's shortest cadence, false for a kind no watch runs.
func MinInterval(k check.Kind) (time.Duration, bool) {
	switch k {
	case check.KindVendorProbe:
		return MinProbeInterval, true
	case check.KindPublicURL:
		return MinURLInterval, true
	}
	return 0, false
}

// Registration is a watch as an agent or a plan asks for it. Until is the
// instant asked for, read on the registering node's clock ([Registration.End]).
type Registration struct {
	Item   string
	Seat   string
	Check  check.Spec
	Every  time.Duration
	Until  time.Time
	WakeOn worklet.WakeOn
}

// Running is how many watches already run: the seat's, and the company's.
type Running struct{ Seat, Company int }

// Validate holds r to the caps at now, every fault at once. The check's own
// binding is [check.Spec.Validate]'s, against the seat's bounds.
func (r Registration) Validate(now time.Time, running Running) error {
	var faults []error
	fault := func(err error, format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{err}, args...)...))
	}
	min, watchable := MinInterval(r.Check.Kind)
	switch r.Check.Kind {
	case check.KindAgent:
		fault(ErrNotWatchable, "an agent check costs its seat a model turn a run, the cost a watch "+
			"avoids; ask the seat once instead")
	case check.KindEngineRead, check.KindRequirement:
		fault(ErrNotWatchable, "a %s check reads a route as a person, and the engine reads no route "+
			"as a seat; watch a vendor probe or a public URL", r.Check.Kind)
	default:
		if !watchable {
			fault(ErrNotWatchable, "kind %q", r.Check.Kind)
		}
	}
	switch {
	case r.Item == "" || r.Seat == "":
		fault(ErrInvalid, "a watch names its item and its seat")
	case !r.WakeOn.Valid():
		fault(ErrInvalid, "wake_on %q is change, pass or fail", r.WakeOn)
	}
	if watchable && r.Every < min {
		fault(ErrInvalid, "every %s is shorter than a %s check's %s", r.Every, r.Check.Kind, min)
	}
	switch {
	case !r.Until.After(now):
		fault(ErrInvalid, "until %s is not in the future", r.Until.Format(time.RFC3339))
	case r.Until.Sub(now) > MaxDuration:
		fault(ErrInvalid, "until is more than %d days ahead; a longer wait is a date, not a watch",
			int(MaxDuration.Hours()/24))
	case r.Every > r.Until.Sub(now):
		fault(ErrInvalid, "every %s is longer than the watch lasts", r.Every)
	}
	if running.Seat >= MaxPerSeat {
		fault(ErrCap, "%s already runs %d watches, the most a seat may", r.Seat, MaxPerSeat)
	}
	if running.Company >= MaxPerCompany {
		fault(ErrCap, "the company already runs %d watches, the most it may", MaxPerCompany)
	}
	return errors.Join(faults...)
}

// Clock is c held to [iam.WindowClockErr]: the clock a watch's end and its
// next run are minted and judged on.
func Clock(c fleettime.Clock) fleettime.Clock { return c.WithinAtMost(iam.WindowClockErr) }

// End is r's until converted at receipt (ADR-0203): what is left of it on
// now, the reading [Registration.Validate] held it to, minted on fleet, read
// right after now on this node. Never earlier than until relative to that
// reading, and at most 4·iam.WindowClockErr later. It is rounded UP to the
// microsecond the tracker's row keeps (store.EncodeTime), so the row and the
// record carry one end and neither is shortened.
func (r Registration) End(now time.Time, fleet fleettime.Clock) fleettime.Deadline {
	end := Clock(fleet).DeadlineIn(r.Until.Sub(now))
	return end.Plus((time.Microsecond - time.Duration(end.Shown().Nanosecond())%time.Microsecond) % time.Microsecond)
}

// Said is a check in the engine's words, the item's wait reason while it is
// watched: built from the check's kind and bound values only.
func Said(s check.Spec) string {
	var out string
	switch s.Kind {
	case check.KindVendorProbe:
		var parts []string
		for _, k := range []string{"repo", "app", "project", "zone", "monitor", "workflow", "track",
			"platform", "environment", "ref", "name", "service"} {
			if v := s.Target[k]; v != "" {
				parts = append(parts, v)
			}
		}
		out = "watching " + s.Integration + " " + strings.ReplaceAll(s.Probe, "_", " ")
		if len(parts) > 0 {
			out += " of " + strings.Join(parts, " ")
		}
	case check.KindPublicURL:
		if s.URL != nil && s.URL.Listing != "" {
			out = "watching the store listing of " + s.URL.Listing
		} else if s.URL != nil {
			out = "watching https://" + s.URL.Host + "/" + s.URL.Path
		}
	default:
		out = "watching a " + string(s.Kind) + " check"
	}
	if len(out) > worklet.MaxWatchSaid {
		out = out[:worklet.MaxWatchSaid]
	}
	return out
}

// Next is how long after a run a watch runs again: its cadence stretched by
// backoff (1 for none), with Jitter each way.
func Next(every time.Duration, backoff int, rnd *rand.Rand) time.Duration {
	if backoff < 1 {
		backoff = 1
	}
	d := float64(every) * float64(backoff)
	spread := (rnd.Float64()*2 - 1) * Jitter * d
	return time.Duration(d + spread)
}

// Wakes reports whether r wakes w's item: a result that differs from the
// first kept for change, a passed or failed one for pass or fail. An error,
// an unknown reading or a pending one (the vendor not settled yet) wakes
// nothing.
func Wakes(w worklet.Watch, r check.Result) bool {
	switch r.Outcome {
	case check.OutcomeError, check.OutcomeUnknown, check.OutcomePending:
		return false
	}
	switch w.WakeOn {
	case worklet.WakeOnPass:
		return r.Outcome == check.OutcomePassed
	case worklet.WakeOnFail:
		return r.Outcome == check.OutcomeFailed
	default:
		return w.First != nil && w.First.Digest != r.Digest
	}
}

// Changed reports whether r differs from the last result w kept, the one
// fact a run writes a record for.
func Changed(w worklet.Watch, r check.Result) bool {
	return w.Last == nil || w.Last.Digest != r.Digest || w.Last.Outcome != string(r.Outcome)
}

// Kept is r as a watch record keeps it.
func Kept(r check.Result) *worklet.WatchResult {
	return &worklet.WatchResult{Outcome: string(r.Outcome), Said: r.Said, Observed: r.Observed,
		Digest: r.Digest, At: r.At}
}

// Read is a kept result as a check reads it, nil for none.
func Read(r *worklet.WatchResult) *check.Result {
	if r == nil {
		return nil
	}
	return &check.Result{Outcome: check.Outcome(r.Outcome), Said: r.Said, Observed: r.Observed,
		Digest: r.Digest, At: r.At}
}

// SpecOf is a watch's check, as its registration wrote it.
func SpecOf(w worklet.Watch) (check.Spec, error) {
	var s check.Spec
	if err := json.Unmarshal(w.Check, &s); err != nil {
		return check.Spec{}, fmt.Errorf("watch %s: its check does not decode: %w", w.ID, err)
	}
	return s, nil
}
