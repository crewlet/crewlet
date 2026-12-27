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
	read  KeptBox
	by    string
	was   HandedSecrets
	// unread is why a login taken out of the box could not be read, nil for none: what the
	// box was handed is unknown from then on.
	unread error
	// scrubbed is what this launch's scrub removed from the box, which its lead, written
	// before the take, does not tell.
	scrubbed []string
	// from is the digest of the memory record the box taken was held to ([revertTaken]).
	from string

	// job is the last to run in the box the launch continues in, "" for another box.
	job string
}

// errUnrecorded is a value left out of a box since it could not be recorded first.
var errUnrecorded = errors.New("sandbox: what the box is handed could not be recorded")

// unheld is on a box's record in place of a set past its bound: the box is not kept, taken
// or sealed again, as a run's marked set refuses its captures.
const unheld = "incomplete"

// login adds what a login holds that is about to be written into the box, or taken out of
// it, one that could not be read having the set marked short ([Spec.Handing]).
func (h *launchHanded) login(ctx context.Context, values []string, unread error) error {
	var more HandedSecrets
	for _, v := range values {
		more.record(v, time.Time{})
	}
	if unread == nil || h.unread != nil {
		return h.add(ctx, more)
	}
	h.unread, h.set = unread, h.set.union(more)
	return h.write(ctx, h.set)
}

// add grows the set by more, written to the taken box's record before it answers. On an
// error nothing of more may be written into the box.
func (h *launchHanded) add(ctx context.Context, more HandedSecrets) error {
	grown := h.set.union(more)
	if len(grown.Values) > len(h.set.Values) || !grown.Files.equal(h.set.Files) {
		if err := h.write(ctx, grown); err != nil {
			return err
		}
	}
	h.set = grown
	return nil
}

// change rewrites the taken box's record as change leaves it, over what this launch last
// read or wrote there.
func (h *launchHanded) change(ctx context.Context, change func(*KeptBox)) error {
	err := h.store.Change(ctx, h.read, change)
	if err == nil {
		change(&h.read)
	}
	return err
}

// write records set wherever the box's next reader looks.
func (h *launchHanded) write(ctx context.Context, set HandedSecrets) error {
	if h.store != nil {
		sealed, err := h.c.sealBoxHanded(h.read.Box, set.union(h.was))
		if h.unread != nil {
			err = h.unread
		}
		if err != nil && (h.job != "" || h.unread != nil) {
			// THE TURN GOES ON in its box, as where its run's own set overflows.
			log.WarnContext(ctx, "sandbox_kept_handed_incomplete", "sandbox_id", h.read.Box, "turn_id", h.by,
				"error", err.Error(), "detail", "the box is not kept for the conversation's next turn")
			sealed, err = unheld, nil
		}
		if err == nil {
			err = h.change(ctx, func(r *KeptBox) { r.Handed = sealed })
		}
		if err != nil {
			return fmt.Errorf("%w: box %s's record: %w", errUnrecorded, h.read.Box, err)
		}
	}
	if h.job == "" {
		return nil
	}
	var why string
	var cause error
	err := h.c.pending.JoinHanded(ctx, h.by, h.job, set.Files, func(sealed string) (string, string) {
		if h.unread != nil {
			why, cause = handedUnread, h.unread
			return "", why
		}
		var next string
		next, why, cause = h.c.addHanded(h.by, sealed, func(held *HandedSecrets) bool {
			grown := held.union(set)
			grown.Files = held.Files // beside the set, as JoinHanded adds them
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

// memoryNext records digest as the memory record the launch is about to write in the box
// it took ([RunRequest.MemoryNext]), beside the one there now.
func (h *launchHanded) memoryNext(ctx context.Context, digest string) error {
	if h.store == nil || h.job != "" {
		return nil // NO TAKEN BOX, or its turn's own by now, recorded anew when it is kept
	}
	err := h.change(ctx, func(r *KeptBox) { r.MemoryLaunch, r.MemoryNext = h.from, digest })
	if err != nil {
		return fmt.Errorf("sandbox: recording the box's next memory record: %w", err)
	}
	return nil
}

// started has the record of the box the launch took count no failed launch: its job runs
// there, and the box is its turn's from here, reclaimed or kept as that ends. The removed
// paths it names are from here those its turn was not told of, for the turn's end to tell
// the next one with its own.
func (h *launchHanded) started(ctx context.Context) {
	if h.store == nil || h.job != "" {
		return
	}
	started := func(r *KeptBox) {
		r.Cut = 0
		r.Removed, r.RemovedMore = joinRemoved(KeptBox{}, h.scrubbed)
	}
	var err error
	for range keptTries {
		if err = h.change(ctx, started); err == nil {
			return
		}
	}
	log.WarnContext(ctx, "sandbox_kept_unrecorded", "sandbox_id", h.read.Box, "turn_id", h.by, "error", err.Error(),
		"detail", "the box's record still counts this launch as failed, until its run ends")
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
		r, took := tookBox(records, turn, prior.SandboxID)
		if err = unreadOf(err, prior.SandboxID); err != nil && !took {
			return fmt.Errorf("%w: reading the box's record: %w", errUnrecorded, err)
		}
		if took && !r.newer() {
			if was, openErr := h.c.openBoxHanded(r); openErr == nil {
				h.store, h.read, h.was = store, r, was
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
		return HandedSecrets{}, fmt.Errorf("%w: %w: %s, or %s", ErrHandedUnknown, ErrHandedIncomplete, handedOverflowed,
			handedUnread)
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
	ScrubTaken(ctx context.Context, kept KeptBox, secrets []string) (removed []string, err error)
}

// scrubTaken removes from r's box, which this launch took by r, what an earlier launch
// handed it, and only then has the record hold this launch's set alone ([launchHanded]),
// with the paths removed. r's SET IS THE WHOLE OF IT: the take went by it as read, and no
// other launch writes the record since ([KeptBoxes.Change]). box is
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
	var removed []string
	switch {
	case inBox:
		removed, err = home.ScrubHome(ctx, box, was.Values)
	case onHost:
		removed, err = disk.ScrubTaken(ctx, r, was.Values)
	default:
		err = errors.New("its cell scrubs no taken box")
	}
	if err != nil {
		return fmt.Errorf("sandbox: scrubbing box %s of what an earlier launch handed it: %w", r.Box, err)
	}
	log.InfoContext(ctx, "sandbox_kept_scrubbed", "sandbox_id", r.Box, "turn_id", handed.by, "removed", len(removed),
		"values", len(slices.Compact(slices.Sorted(slices.Values(was.Values)))), "detail",
		"an earlier launch of the turn took the box and did not finish")
	handed.scrubbed = removed
	sealed, err := c.sealBoxHanded(r.Box, handed.set)
	if err == nil {
		err = handed.change(ctx, func(k *KeptBox) {
			k.Handed = sealed
			k.Removed, k.RemovedMore = joinRemoved(*k, removed)
		})
	}
	if err != nil {
		return fmt.Errorf("%w: box %s's record: %w", errUnrecorded, r.Box, err)
	}
	return nil
}
