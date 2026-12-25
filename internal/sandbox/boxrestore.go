package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A KEPT BOX SEALED TO MOVE, the coordinator's half (ADR-0204; boxarchive.go
// has the format): an eviction from the node's kept-box budget seals the box's
// home in the background and names it on the executor log rather than delete
// it, and a next turn finding no box of its last turn here restores the one the
// log names into a new box.

// boxSealer is a cell whose kept boxes' homes are sealed and restored
// ([Local]); a kubernetes box is kept by none, so sealed by none.
type boxSealer interface {
	// SealBox writes kept box id's home onto w as its archive
	// ([makeBoxArchive]), the box left as it is.
	SealBox(ctx context.Context, id string, w io.Writer) (SealedHome, error)
	// RestoreBox makes a new box for spec whose home is the one archive
	// holds, sealed under row, its cached steps' home first where the archive
	// is held against it. steps are the launch's setup steps but its
	// credential steps, as [Local.SetupKey] takes them.
	RestoreBox(ctx context.Context, spec Spec, steps []SetupStep, row executorkeep.BoxArchiveRow,
		archive io.Reader) (Sandbox, error)
}

// SealedHome is what [boxSealer.SealBox] wrote: what the home is held against,
// and the home's entries and regular-file bytes.
type SealedHome struct {
	Base    executorkeep.BoxBase
	BaseKey string
	End     boxEnd
}

// ErrBoxBaseMismatch is a delta whose cached home this node's cache does not
// make: another image, or another build of the same steps.
var ErrBoxBaseMismatch = errors.New("sandbox: this node's cached home is not the one the sealed box is held against")

// sealJob is one kept box being sealed ([Coordinator.sealKept]): cancelled by a
// take of the box here or its deletion, unless it is committing, naming the
// box on the log, which a take waits out. It is queued by an eviction
// (evicted), an ask (askers, [Coordinator.SealAsked]), or both; outcome is
// how it ended, read once done is closed.
type sealJob struct {
	// record is the box's, and manager the one whose records and cells it is of.
	record     KeptBox
	manager    *Manager
	cancel     context.CancelFunc
	done       chan struct{}
	committing bool
	evicted    bool
	askers     map[*sealAsker]struct{}
	outcome    sealOutcome
	// taken is a job stopped by a take of its box here ([Coordinator.stopSealing]).
	taken bool
}

// sealing are the boxes being sealed and their total bytes, which have left
// the kept-box budget but not yet the disk.
func (c *Coordinator) sealing() (map[string]bool, int64) {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	boxes := make(map[string]bool, len(c.kept.sealing))
	var bytes int64
	for box, job := range c.kept.sealing {
		boxes[box] = true
		bytes += job.record.Bytes
	}
	return boxes, bytes
}

// sealOff is why kept box r is deleted rather than sealed at its eviction, ""
// where it is sealed: the node seals none, its cell restores none, or the
// fleet seals none now ([BoxArchives.Sealing]).
func (c *Coordinator) sealOff(ctx context.Context, keeper boxKeeper) string {
	if c.kept.archives == nil {
		return "this node seals no box"
	}
	if _, ok := keeper.(boxSealer); !ok {
		return "the box's cell seals no box"
	}
	_, off := c.kept.archives.Sealing(ctx)
	return off
}

// evictKept takes kept box r out of the node's budget: sealed in the
// background where it may be ([Coordinator.sealOff]), else deleted, its next
// turn told it was evicted. left says it left the budget, and gone that its bytes
// did the disk, or are counted as leaving it ([Coordinator.sealing]).
func (c *Coordinator) evictKept(ctx context.Context, m *Manager, keeper boxKeeper, r KeptBox) (left, gone bool) {
	if why := c.sealOff(ctx, keeper); why != "" {
		log.DebugContext(ctx, "sandbox_kept_unsealed", "sandbox_id", r.Box, "turn_id", r.Turn, "detail", why)
		return c.dropKept(ctx, m, r, executorkeep.BoxEvicted)
	}
	c.kept.mu.Lock()
	job, queued := c.kept.sealing[r.Box]
	if !queued {
		job = &sealJob{record: r, manager: m, done: make(chan struct{})}
		c.kept.sealing[r.Box] = job
	}
	job.evicted = true
	c.kept.mu.Unlock()
	select {
	case c.kept.sealWake <- struct{}{}:
	default:
	}
	log.InfoContext(ctx, "sandbox_kept_sealing", "sandbox_id", r.Box, "turn_id", r.Turn, "bytes", r.Bytes,
		"detail", "the box leaves the node's kept-box budget and is sealed for its conversation's next turn")
	return true, true
}

// runSealer seals the node's evicted kept boxes, longest kept first, until ctx
// ends, which cancels the one being sealed; each seal holds one of the node's
// [SealsAtOnce] ([Coordinator.sealBox]).
func (c *Coordinator) runSealer(ctx context.Context) {
	for {
		if job, sealCtx := c.nextSeal(ctx); job != nil {
			c.sealKept(ctx, sealCtx, job)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-c.kept.sealWake:
		}
	}
}

// nextSeal starts the next job not yet started, under a context its stop
// cancels; nil for none. An asked one goes first while the box disk has
// [keptFreeFloor] free, then the longest kept. While the disk is short the
// evictions go first, longest kept, so free space never waits on an ask past
// the one seal running, however many asks come.
func (c *Coordinator) nextSeal(ctx context.Context) (*sealJob, context.Context) {
	short := c.diskShort()
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	rank := func(job *sealJob) int {
		switch {
		case short && !job.evicted:
			return 2
		case !short && len(job.askers) > 0:
			return 0
		}
		return 1
	}
	var next *sealJob
	for _, job := range c.kept.sealing {
		if job.cancel != nil {
			continue
		}
		if next == nil || rank(job) < rank(next) ||
			rank(job) == rank(next) && job.record.KeptAt.Before(next.record.KeptAt) {
			next = job
		}
	}
	if next == nil {
		return nil, nil
	}
	sealCtx, cancel := context.WithCancel(ctx)
	next.cancel = cancel
	return next, sealCtx
}

// diskShort reports whether a box disk of the node's has less than
// [keptFreeFloor] free now, the boxes being sealed not counted as freed: what
// orders the evictions ahead of the asks ([Coordinator.nextSeal]). A disk
// that cannot be read is not short.
func (c *Coordinator) diskShort() bool {
	m := c.mgr()
	if m == nil {
		return false
	}
	for _, placement := range m.Placements() {
		if keeper := c.diskKeeperOf(placement); keeper != nil {
			if free, err := keeper.FreeBytes(); err == nil && free < keptFreeFloor {
				return true
			}
		}
	}
	return false
}

// stopSealing stops the seal of box, waiting for it to end, and reports
// whether the box is still here: false where the seal had named it on the log
// (the box is then gone, or going, with its record).
func (c *Coordinator) stopSealing(box string) bool {
	c.kept.mu.Lock()
	job, held := c.kept.sealing[box]
	if !held {
		c.kept.mu.Unlock()
		return true
	}
	job.taken = true
	if job.cancel == nil {
		delete(c.kept.sealing, box)
		close(job.done)
		c.kept.mu.Unlock()
		return true
	}
	committing := job.committing
	if !committing {
		job.cancel()
	}
	c.kept.mu.Unlock()
	<-job.done
	return !committing
}

// sealKept seals one kept box, evicted or asked for: its home archived and
// sealed into an object as it streams, named on the executor log under the
// seat's budget, then the box deleted and its record forgotten. A box past
// [executorkeep.BoxArchiveMaxBytes] is deleted, its next turn told why; a seal
// that fails otherwise deletes it as evicted. A seal cancelled by a take, or
// asked for by nobody still waiting ([Coordinator.sealWanted]), leaves the box
// as it was, and its object for the collector.
func (c *Coordinator) sealKept(ctx, sealCtx context.Context, job *sealJob) {
	var out sealOutcome
	defer func() {
		job.cancel()
		c.kept.mu.Lock()
		delete(c.kept.sealing, job.record.Box)
		job.outcome = out
		c.kept.mu.Unlock()
		close(job.done)
	}()
	r := job.record
	out = c.sealBox(sealCtx, job)
	switch {
	case sealCtx.Err() != nil && !job.committing:
		out = sealOutcome{stopped: true}
		log.InfoContext(ctx, "sandbox_kept_seal_stopped", "sandbox_id", r.Box, "turn_id", r.Turn,
			"detail", "the box is taken here, or deleted, before its seal was named")
		return
	case out.left:
		log.InfoContext(ctx, "sandbox_kept_seal_unasked", "sandbox_id", r.Box, "turn_id", r.Turn,
			"detail", "nobody waits for the asked seal now, so it is not named and the box stays kept")
		return
	case out.err != nil:
		log.WarnContext(ctx, "sandbox_kept_seal_failed", "sandbox_id", r.Box, "turn_id", r.Turn,
			"reason", string(out.loss), "error", out.err.Error(), "detail", "the box is deleted, and its "+
				"conversation's next turn starts in a new one")
	}
	if _, gone := c.dropKept(ctx, job.manager, r, out.loss); !gone && out.loss == "" {
		// ITS ARCHIVE IS THE BOX NOW, so no record may stand beside it: the box
		// left behind, recorded by nothing, is the sweep's.
		c.forgetKept(ctx, job.manager, r)
	}
	c.meterKept(ctx)
}

// sealBox is [Coordinator.sealKept]'s seal ([sealOutcome]).
func (c *Coordinator) sealBox(ctx context.Context, job *sealJob) sealOutcome {
	r := job.record
	keeper, store := keeperAndRecordsIn(job.manager, r.Placement)
	sealer, _ := keeper.(boxSealer)
	budget, off := c.kept.archives.Sealing(ctx)
	evicted := func(err error) sealOutcome { return sealOutcome{loss: executorkeep.BoxEvicted, err: err} }
	switch {
	case sealer == nil:
		return evicted(errors.New("the box's cell seals no box now"))
	case off != "":
		return evicted(errors.New(off))
	case c.restore == nil:
		return evicted(errors.New("this node reads no session row to name the box under"))
	case r.newer():
		return evicted(errors.New("a later build wrote its record"))
	case r.Handed != "":
		return evicted(errors.New("its home was not scrubbed of what a launch handed it"))
	}
	row, err := c.restore.Session(ctx, r.Handle, r.Turn)
	switch {
	case errors.Is(err, ErrTurnRowNotFound) || err == nil && !row.HasObject():
		return sealOutcome{} // ITS SESSION RELEASED: a box nobody continues
	case err != nil:
		return evicted(fmt.Errorf("its turn's row could not be read: %w", err))
	}
	release, err := c.holdSeal(ctx)
	if err != nil {
		return evicted(err)
	}
	pr, pw := io.Pipe()
	made := make(chan SealedHome, 1)
	go func() {
		home, sealErr := sealer.SealBox(ctx, r.Box, pw)
		made <- home
		_ = pw.CloseWithError(sealErr)
	}()
	obj, err := c.kept.archives.Put(ctx, r.Handle, r.Turn, pr)
	_ = pr.CloseWithError(errors.New("the sealed box's upload ended"))
	home := <-made
	release()
	switch {
	case errors.Is(err, ErrBoxArchiveTooLarge):
		return sealOutcome{loss: executorkeep.BoxTooLarge, err: err}
	case err != nil:
		return evicted(fmt.Errorf("its home could not be sealed: %w", err))
	case !c.sealWanted(ctx, job):
		return sealOutcome{left: true}
	}
	// COMMITTING: from here a take waits for the name rather than cancel it,
	// so a box is never both named and taken in place.
	c.kept.mu.Lock()
	if ctx.Err() != nil {
		c.kept.mu.Unlock()
		return sealOutcome{err: ctx.Err()}
	}
	job.committing = true
	c.kept.mu.Unlock()
	removed := r.Removed
	sealed := executorkeep.BoxArchiveRow{Handle: r.Handle, Turn: r.Turn, ConversationKey: row.ConversationKey,
		Object: obj, Base: home.Base, BaseKey: home.BaseKey, ImageID: r.ImageID, Harness: r.Harness,
		Cell: string(r.Placement), Setup: r.SetupKey, BoxSince: r.BoxSince.Shown(), LeftOut: removed,
		LeftOutMore: r.RemovedMore, MemoryLaunch: r.MemoryLaunch}
	name, cancel := detached(ctx)
	defer cancel()
	// THE BOX OUT OF REACH BEFORE ITS ARCHIVE IS IN IT: from here it is deleted
	// whatever the name's answer, and a process that dies between the two would
	// leave it for one turn to take in place and another to restore.
	leaving := r
	leaving.Gone, leaving.Bytes = executorkeep.BoxEvicted, 0
	if err = store.Keep(name, leaving); err != nil {
		return evicted(fmt.Errorf("its record could not be closed before its archive was named: %w", err))
	}
	err = c.kept.archives.Name(name, sealed, budget)
	switch {
	case errors.Is(err, ErrNoBoxArchive):
		return sealOutcome{} // its session released meanwhile, or already named
	case err != nil:
		return evicted(fmt.Errorf("the sealed box could not be named on the log: %w", err))
	}
	if c.kept.meter != nil {
		c.kept.meter.BoxSealed(home.Base, obj.Size)
	}
	log.InfoContext(ctx, "sandbox_kept_sealed", "sandbox_id", r.Box, "turn_id", r.Turn, "base", string(home.Base),
		"sealed_bytes", obj.Size, "home_bytes", home.End.Bytes, "entries", home.End.Entries,
		"left_out_sockets", home.End.Sockets, "left_out_pipes", home.End.Pipes,
		"left_out_devices", home.End.Devices, "detail", "the box's home moves with its conversation's next turn")
	return sealOutcome{object: obj}
}

// sealedSetup is a launch's setup as a restore needs it ([boxKeeper.SetupKey]): its key, or
// why it could not be read, and its steps, the credential ones apart, of which those from
// uncached on run in a box made from the cached home.
type sealedSetup struct {
	key               string
	err               error
	credentials, rest []SetupStep
	uncached          int
}

// restoreSealed is a next turn's launch restoring the box its last turn left
// from the sealed archive the log names ([SessionContinuation.Sealed], read
// with its lead), where this node keeps no record of that box: matched to the
// launch's harness, cell and setup, taken on the log for this turn (which
// holds it to the row's object), opened, restored into a new box and set up as
// a kept box taken is ([Coordinator.takeKeptBox]). One that fails ends the launch
// (sealedtry.go). tried is false where nothing is sealed for it, so the caller's
// reason stands.
func (c *Coordinator) restoreSealed(ctx context.Context, m *Manager, req LaunchRequest, keeper boxKeeper,
	base string, setup sealedSetup) (took keptTake, tried bool) {

	sealer, _ := keeper.(boxSealer)
	want := req.Session
	if c.kept.archives == nil || sealer == nil || want == nil || want.Sealed == nil || want.Restored == "" ||
		want.Sealed.Turn != base || want.Sealed.Handle != req.Turn.AgentHandle {
		return keptTake{}, false
	}
	if _, off := c.kept.archives.Sealing(ctx); off != "" {
		return keptTake{reason: executorkeep.BoxArchiveOff}, true
	}
	unread := func(what string, err error) (keptTake, bool) {
		return c.sealedUnread(ctx, req, base, fmt.Errorf("%s: %w", what, err)), true
	}
	// AS IT STANDS NOW, not as its lead read it: an earlier launch of this turn may have
	// tried it since, which its count says.
	row, err := c.kept.archives.Read(ctx, req.Turn.AgentHandle, base)
	if errors.Is(err, ErrNoBoxArchive) {
		return keptTake{}, false
	}
	if err != nil {
		return unread("reading what the log names of it", err)
	}
	// THE AGE ON THE RUNS BUCKET'S CLOCK, the one its date was stamped on. FIRST, so that no
	// message waits on a sealed box for longer than one is continued in.
	runsNow, runsErr := c.pending.RunsNow(ctx)
	switch {
	case runsErr != nil:
		return unread("reading its age", runsErr)
	case row.BoxSince.IsZero() || sealedSince(row).StoodFor(runsNow, KeptBoxMaxAge):
		c.releaseSealed(ctx, row, executorkeep.BoxReleaseAged)
		return keptTake{reason: executorkeep.BoxAged}, true
	case row.Harness != req.Spec.Harness || row.Cell != string(req.Spec.Placement):
		c.releaseSealed(ctx, row, executorkeep.BoxReleaseMismatch)
		return keptTake{reason: executorkeep.BoxMismatch}, true
	case setup.err != nil:
		return unread("reading what a box is set up with now", setup.err)
	case row.Setup != setup.key:
		c.releaseSealed(ctx, row, executorkeep.BoxReleaseSetupChanged)
		return keptTake{reason: executorkeep.BoxMismatch}, true
	case row.MemoryLaunch == "" && revertsSetup(m, req.Spec.Harness):
		// NO RECORD TO BRING ITS MEMORY BACK BY, for good: refused before the
		// take and the restore, and released as a mismatch is.
		log.WarnContext(ctx, "sandbox_sealed_setup_unknown", "turn_id", req.Turn.TurnID, "sealed_turn", row.Turn,
			"detail", "the sealed box names no memory record, so the launch starts in a new box")
		c.releaseSealed(ctx, row, executorkeep.BoxReleaseMismatch)
		return keptTake{reason: executorkeep.BoxSetupUnknown}, true
	case row.Tries >= maxKeptCuts: // TRIED AS OFTEN AS IT IS: a new box says whose fault it is
		return c.besideSealed(ctx, req, row)
	}
	// ONE OF THE NODE'S RESTORES, waited for before the take, so a launch
	// that waits past [RestoreWait] has taken nothing.
	release, held := c.holdRestore(ctx)
	if held != nil {
		return unread("waiting for one of the node's restores", held)
	}
	switch err = c.kept.archives.Take(ctx, row, req.Turn.TurnID); {
	case errors.Is(err, ErrBoxArchiveTaken):
		release()
		return keptTake{reason: executorkeep.BoxTaken}, true
	case errors.Is(err, ErrNoBoxArchive):
		release()
		return keptTake{}, false
	case err != nil: // IT MAY HAVE LANDED, and counts then, as an engine that died in the restore
		release()
		return unread("recording that this turn takes it", err)
	}
	began := c.now()
	box, err := c.openRestore(ctx, sealer, req, setup.rest, row)
	release()
	var runner Runner
	var reverted SetupReverted
	if err == nil {
		runner, _, reverted, err = revertTaken(ctx, m, req.Spec.Harness, box, row.MemoryLaunch, "")
	}
	if err == nil {
		err = setUpTaken(ctx, box, slices.Concat(setup.credentials, setup.rest[setup.uncached:]), req.Spec.Env)
	}
	if err != nil {
		if box != nil {
			c.dropRestored(ctx, m, req.Spec.Placement, box.ID())
		}
		if loss := c.sealedLoss(ctx, row, err); loss != "" {
			return keptTake{reason: loss}, true
		}
		waits, spent := c.sealedFailed(ctx, req, row, true, err)
		if spent {
			return keptTake{reason: executorkeep.BoxUnstartable, besideSealed: &row}, true
		}
		return keptTake{err: fmt.Errorf("sandbox: restoring the box the conversation's last turn left: %w", err),
			waits: waits}, true
	}
	if c.kept.meter != nil {
		c.kept.meter.BoxRestored(row.Base, c.now().Sub(began))
	}
	log.InfoContext(ctx, "sandbox_sealed_restored", "turn_id", req.Turn.TurnID, "sandbox_id", box.ID(),
		"sealed_turn", row.Turn, "base", string(row.Base), "sealed_bytes", row.Object.Size)
	return keptTake{box: box, runner: runner, outcome: executorkeep.BoxRestored, sealed: &row,
		since: sealedSince(row), reverted: reverted}, true
}

// revertsSetup says whether a box taken for harness is brought back to its
// last setup ([SetupReverter.RevertsSetup]).
func revertsSetup(m *Manager, harness string) bool {
	runner, err := m.RunnerFor(harness)
	reverter, ok := runner.(SetupReverter)
	return err == nil && ok && reverter.RevertsSetup()
}

// dropRestored deletes a box restored for a launch that cannot use it.
func (c *Coordinator) dropRestored(ctx context.Context, m *Manager, placement Placement, box string) {
	kill, cancel := detached(ctx)
	defer cancel()
	provider, err := m.Provider(placement)
	if err == nil {
		err = EndBox(kill, provider, box)
	}
	if err != nil {
		log.WarnContext(ctx, "sandbox_restored_unreclaimed", "sandbox_id", box, "error", err.Error())
	}
}

// openRestore opens row's archive and restores it into a new box.
func (c *Coordinator) openRestore(ctx context.Context, sealer boxSealer, req LaunchRequest, rest []SetupStep,
	row executorkeep.BoxArchiveRow) (Sandbox, error) {

	archive, err := c.kept.archives.Open(ctx, row)
	if err != nil {
		return nil, err
	}
	defer func() { _ = archive.Close() }()
	return sealer.RestoreBox(ctx, req.Spec, rest, row, archive)
}

// sealedLoss is why a restore that failed with err can never be made, which starts the
// launch in a new box and releases row: its object gone or not its own, this node's cached
// home another, or a setup nobody can tell. "" for one that may be made yet.
func (c *Coordinator) sealedLoss(ctx context.Context, row executorkeep.BoxArchiveRow, err error) executorkeep.BoxLoss {
	event, release := "sandbox_sealed_unrestorable", executorkeep.BoxReleaseMismatch
	var loss executorkeep.BoxLoss
	switch {
	case errors.Is(err, ErrBoxArchiveMissing):
		release, loss = executorkeep.BoxReleaseMissing, executorkeep.BoxArchiveMissing
	case errors.Is(err, ErrBoxArchiveCorrupt) || errors.Is(err, errUntarRefused):
		release, loss = executorkeep.BoxReleaseCorrupt, executorkeep.BoxArchiveMissing
	case errors.Is(err, ErrBoxBaseMismatch):
		loss = executorkeep.BoxMismatch
	case errors.Is(err, ErrSetupUnknown): // its record is not the engine's, for good
		event, loss = "sandbox_sealed_setup_unknown", executorkeep.BoxSetupUnknown
	default:
		return ""
	}
	log.WarnContext(ctx, event, "sealed_turn", row.Turn, "error", err.Error(), "detail", "the launch starts in a new box")
	c.releaseSealed(ctx, row, release)
	return loss
}

// releaseSealed takes row off the log for reason, said where it could not be:
// the seat's budget or the age sweep releases it later.
func (c *Coordinator) releaseSealed(ctx context.Context, row executorkeep.BoxArchiveRow,
	reason executorkeep.BoxRelease) {

	free, cancel := detached(ctx)
	defer cancel()
	if err := c.kept.archives.Release(free, row, reason); err != nil {
		log.WarnContext(ctx, "sandbox_sealed_unreleased", "sealed_turn", row.Turn, "reason", string(reason),
			"error", err.Error())
	}
}

// SealedBoxOf is the sealed box turn of handle left, where the log names one:
// what a next turn's lead is written from before its launch restores it. A
// node that seals none answers none.
func (c *Coordinator) SealedBoxOf(ctx context.Context, handle, turn string) (executorkeep.BoxArchiveRow, bool,
	error) {

	if c.kept.archives == nil {
		return executorkeep.BoxArchiveRow{}, false, nil
	}
	row, err := c.kept.archives.Read(ctx, handle, turn)
	switch {
	case errors.Is(err, ErrNoBoxArchive):
		return executorkeep.BoxArchiveRow{}, false, nil
	case err != nil:
		return executorkeep.BoxArchiveRow{}, false, err
	}
	return row, true, nil
}

// sealedSince is a sealed box's date as its row carries it: the runs bucket's
// stamp ([PendingRun.BoxSince]), copied through the executor log.
//
//coord:storeclock
func sealedSince(row executorkeep.BoxArchiveRow) coord.Stored[coord.InRuns] {
	return coord.StoredOn[coord.InRuns](row.BoxSince)
}
