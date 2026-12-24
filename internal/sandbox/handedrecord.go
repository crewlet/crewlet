package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
)

// launchHanded is what a launch has handed its box so far, kept as it grows wherever
// whoever reaches the box next reads what to scrub it of: RECORDED FIRST, THEN WRITTEN
// INTO THE BOX, whatever becomes of the launch. That is the record of a box its turn took
// ([KeptBox.Handed]) and, where the launch continues in the box its turn ran in last, that
// job's set beside the run ([PendingStore.JoinHanded]) too, which the next job's captures
// are scrubbed of. A box the launch made has neither: it goes with a launch that fails.
type launchHanded struct {
	c   *Coordinator
	set HandedSecrets

	// store holds the record of the box taken, box, for the turn by; nil for none. was is
	// what earlier jobs were recorded there to have handed it.
	store KeptBoxes
	box   string
	by    string
	was   HandedSecrets

	// job is the last to run in the box the launch continues in, "" for another box.
	job string
}

// errUnrecorded is a value left out of a box since it could not be recorded first.
var errUnrecorded = errors.New("sandbox: what the box is handed could not be recorded")

// unheld is on a box's record in place of a set past its bound: the box is not kept, taken
// or sealed again, as a run's marked set refuses its captures.
const unheld = "incomplete"

// login adds what a login about to be written into the box holds ([Spec.Handing]).
func (h *launchHanded) login(ctx context.Context, values []string) error {
	var more HandedSecrets
	for _, v := range values {
		more.record(v, time.Time{})
	}
	return h.add(ctx, more)
}

// add grows the set by more, written to the taken box's record before it answers. On an
// error nothing of more may be written into the box.
func (h *launchHanded) add(ctx context.Context, more HandedSecrets) error {
	grown := h.set.union(more)
	if len(grown.Values) > len(h.set.Values) {
		if err := h.write(ctx, grown); err != nil {
			return err
		}
	}
	h.set = grown
	return nil
}

// write records set wherever the box's next reader looks.
func (h *launchHanded) write(ctx context.Context, set HandedSecrets) error {
	if h.store != nil {
		sealed, err := h.c.sealBoxHanded(h.box, set.union(h.was))
		if err != nil && h.job != "" {
			// THE TURN GOES ON in its box, as where its run's own set overflows.
			log.WarnContext(ctx, "sandbox_kept_handed_incomplete", "sandbox_id", h.box, "turn_id", h.by,
				"error", err.Error(), "detail", "the box is not kept for the conversation's next turn")
			sealed, err = unheld, nil
		}
		if err == nil {
			err = h.store.Hand(ctx, h.box, h.by, sealed)
		}
		if err != nil {
			return fmt.Errorf("%w: box %s's record: %w", errUnrecorded, h.box, err)
		}
	}
	if h.job == "" {
		return nil
	}
	var why string
	var cause error
	err := h.c.pending.JoinHanded(ctx, h.by, h.job, func(sealed string) (string, string) {
		var next string
		next, why, cause = h.c.addHanded(h.by, sealed, func(held *HandedSecrets) bool {
			grown := held.union(set)
			changed := !reflect.DeepEqual(grown, *held)
			*held = grown
			return changed
		})
		return next, why
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errUnrecorded, err)
	}
	if why != "" {
		log.WarnContext(ctx, "executor_session_scrub_incomplete", "turn_id", h.by, "launch", h.job, "reason", why,
			"error", cause.Error(), "detail", "no later capture of the run's session is kept")
	}
	return nil
}

// rejoins records the launch's set, before any of it is written, for the box its turn ran
// prior's job in, which it continues in: beside the run, and on the box's own record where
// the turn took it from an earlier one. A record that does not open, or that a later build
// wrote, is left: it lets nobody have the box, whatever this launch adds.
func (h *launchHanded) rejoins(ctx context.Context, m *Manager, turn string, prior PriorBox) error {
	h.by, h.job = turn, prior.Job
	keeper, store := keeperAndRecordsIn(m, Placement(prior.Placement))
	if keeper != nil && store != nil {
		records, err := store.List(ctx)
		if err != nil {
			return fmt.Errorf("%w: reading the box's record: %w", errUnrecorded, err)
		}
		if r, took := tookBox(records, turn, prior.SandboxID); took && !r.newer() {
			if was, openErr := h.c.openBoxHanded(r); openErr == nil {
				h.store, h.box, h.was = store, r.Box, was
			}
		}
	}
	return h.write(ctx, h.set)
}

// union is with joined by what h holds; nil holds nothing.
func (h *launchHanded) union(with HandedSecrets) HandedSecrets {
	if h == nil {
		return with
	}
	return with.union(h.set)
}

// sealBoxHanded is set as box's record holds it ([KeptBox.Handed]).
func (c *Coordinator) sealBoxHanded(box string, set HandedSecrets) (string, error) {
	if c.keep == nil {
		return "", errors.New("this coordinator keeps no sessions' seals")
	}
	raw, err := set.encode()
	if err != nil {
		return "", err
	}
	return c.keep.SealBoxHanded(box, raw)
}

// openBoxHanded is the set r's record holds, empty for a home scrubbed whole since a
// launch last handed it anything.
func (c *Coordinator) openBoxHanded(r KeptBox) (HandedSecrets, error) {
	if r.Handed == "" {
		return HandedSecrets{}, nil
	}
	if r.Handed == unheld {
		return HandedSecrets{}, fmt.Errorf("%w: %w: %s", ErrHandedUnknown, ErrHandedIncomplete, handedOverflowed)
	}
	if c.keep == nil {
		return HandedSecrets{}, fmt.Errorf("%w: this coordinator keeps no sessions' seals", ErrHandedUnknown)
	}
	raw, err := c.keep.OpenBoxHanded(r.Box, r.Handed)
	if err != nil {
		return HandedSecrets{}, fmt.Errorf("%w: %w", ErrHandedUnknown, err)
	}
	set, err := decodeHanded(raw)
	if err != nil {
		return HandedSecrets{}, fmt.Errorf("%w: %w", ErrHandedUnknown, err)
	}
	return set, nil
}

// tookBox is the record among records of box, the one turn runs in, where turn took it from
// an earlier turn. THE BOX'S OWN ALONE: a turn whose take came to nothing runs in another
// box while the record it took still names it.
func tookBox(records []KeptBox, turn, box string) (KeptBox, bool) {
	i := slices.IndexFunc(records, func(r KeptBox) bool {
		return r.TakenBy == turn && r.Gone == "" && cmp.Or(r.pod, r.Box) == box
	})
	if i < 0 {
		return KeptBox{}, false
	}
	return records[i], true
}

// recordedHanded is every value the record of box, which turn leaves, holds, for its
// scrub: more than its run's own set only where that one is short. None for a box the
// turn made.
func (c *Coordinator) recordedHanded(records []KeptBox, turn, box string) ([]string, error) {
	r, took := tookBox(records, turn, box)
	switch {
	case !took:
		return nil, nil
	case r.newer():
		return nil, fmt.Errorf("%w: box %s", errLaterBuild, box)
	}
	set, err := c.openBoxHanded(r)
	return set.Values, err
}

// takenScrubber is a cell whose taken box is scrubbed before its take writes into it: on
// a node's disk, where [Local.TakeBox] puts the logins in.
type takenScrubber interface {
	ScrubTaken(ctx context.Context, kept KeptBox, secrets []string) error
}

// scrubTaken removes from r's box, which this launch took, what an earlier launch handed
// it, and only then has the record hold this launch's set alone ([launchHanded]). box is
// the box as taken, nil before it is: each cell scrubs where nothing of this launch is in
// the home yet, a node's disk before the take and a home of its own ([homeKeeper]) in its
// new pod. An error is a home not to be continued in: it may hold a value yet.
func (c *Coordinator) scrubTaken(ctx context.Context, keeper boxKeeper, r KeptBox, box Sandbox,
	handed *launchHanded) error {

	home, inBox := keeper.(homeKeeper)
	if r.Handed == "" || inBox != (box != nil) {
		return nil
	}
	was, err := c.openBoxHanded(r)
	if err != nil {
		return err
	}
	disk, onHost := keeper.(takenScrubber)
	switch {
	case inBox:
		err = home.ScrubHome(ctx, box, was.Values)
	case onHost:
		err = disk.ScrubTaken(ctx, r, was.Values)
	default:
		err = errors.New("its cell scrubs no taken box")
	}
	if err != nil {
		return fmt.Errorf("sandbox: scrubbing box %s of what an earlier launch handed it: %w", r.Box, err)
	}
	log.InfoContext(ctx, "sandbox_kept_scrubbed", "sandbox_id", r.Box, "turn_id", r.TakenBy,
		"values", len(slices.Compact(slices.Sorted(slices.Values(was.Values)))), "detail",
		"an earlier launch of the turn took the box and did not finish")
	return handed.write(ctx, handed.set)
}
