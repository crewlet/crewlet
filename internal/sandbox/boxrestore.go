package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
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
	// pressed is an eviction whose bytes the node needs now: past what it keeps in an
	// outage ([Manager.KeptBoxesOutageMaxBytes]).
	pressed bool
	askers  map[*sealAsker]struct{}
	outcome sealOutcome
	// taken is a job stopped by a take of its box here ([Coordinator.stopSealing]).
	taken bool
}

// sealing are the boxes being sealed, or waiting to be, evicted or only asked for.
func (c *Coordinator) sealing() map[string]bool {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	boxes := make(map[string]bool, len(c.kept.sealing))
	for box := range c.kept.sealing {
		boxes[box] = true
	}
	return boxes
}

// leavingKept are the evicted ones of those, and their total bytes: out of the kept-box
// budget, and owed to the disk.
func (c *Coordinator) leavingKept() (map[string]bool, int64) {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	boxes := make(map[string]bool, len(c.kept.sealing))
	var bytes int64
	for box, job := range c.kept.sealing {
		if job.evicted {
			boxes[box] = true
			bytes += job.record.Bytes
		}
	}
	return boxes, bytes
}

// SealsPutOff is the kept boxes past the node's budget that an outage keeps from being
// sealed: how many, the seat of the one kept longest, since when, and what did not answer.
type SealsPutOff struct {
	Boxes     int
	Seat, Why string
	Since     time.Time
}

// SealsPutOff is the node's, zero where none waits.
func (c *Coordinator) SealsPutOff() SealsPutOff {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	return c.kept.putOff
}

// noSealWaits records that no kept box waits for its seal any more.
func (c *Coordinator) noSealWaits() {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	c.kept.putOff = SealsPutOff{}
}

// sealOff is why kept box r is deleted rather than sealed at its eviction, ""
// where it is sealed: the node seals none, its cell restores none, or the
// company seals none ([BoxArchives.Sealing]). One not known to is queued, and
// its seal asks again ([Coordinator.trySeal]).
func (c *Coordinator) sealOff(ctx context.Context, keeper boxKeeper) string {
	if c.kept.archives == nil {
		return "this node seals no box"
	}
	if _, ok := keeper.(boxSealer); !ok {
		return "the box's cell seals no box"
	}
	_, off, err := c.kept.archives.Sealing(ctx)
	if err != nil {
		log.DebugContext(ctx, "sandbox_sealing_unread", "error", err.Error())
	}
	return off
}

// sealTriedFor bounds how long a seal the node needs the bytes of ([Coordinator.mustGo]) is
// tried again where what it needs does not answer, and sealTriedEvery spaces the tries. TWO
// MINUTES: a revision reaches a node within seconds, and a restarted broker or store answers
// within a minute or two. Longer would keep new boxes from starting for it.
const (
	sealTriedFor   = 2 * time.Minute
	sealTriedEvery = 5 * time.Second
)

// sealTryMost is how long one try's upload may run while the node waits for the bytes of a
// box it evicted ([Coordinator.bytesDue]): a store that takes a box a little at a time neither
// fails the try nor ends it. SIX MINUTES: the largest box took 270 s on a store taking 6 MB/s,
// a quarter of the pace the docs assume. With no bytes due a slower one goes on to its end,
// since it still saves the work.
const sealTryMost = 6 * time.Minute

// errSealOverran is why such a try is ended.
var errSealOverran = fmt.Errorf("the upload was still running after %s, and the node needs the space", sealTryMost)

// sealRestsFor is how long after a seal that met such an outage no box is evicted for the
// budget alone: the launches and keeps in between would each try the store again. UNDER
// [KeptWatchEvery], so the watch's next pass tries.
const sealRestsFor = KeptWatchEvery - time.Minute

// sealRests reports whether the node's last seal met an outage within [sealRestsFor], so the
// kept boxes past a budget nobody set stay.
func (c *Coordinator) sealRests() bool {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	return !c.kept.sealFailed.IsZero() && time.Since(c.kept.sealFailed) < sealRestsFor
}

// sealMet records how a try at a seal of box, begun at tried, ended: failed for an outage, or not,
// which ends the one before. It returns how long the node's seals have failed so, one begun more
// than [sealTriedFor] after the last failure counted anew: the boxes of one short disk share
// that time. FROM ITS BEGINNING: judged by its end, tries that each take longer than that to
// fail would never add up, and a box that has to go would stay as long as the outage.
func (c *Coordinator) sealMet(box string, tried time.Time, outage bool) time.Duration {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	now := time.Now()
	switch {
	case !outage:
		c.kept.sealFailing, c.kept.sealFailed, c.kept.putOff = time.Time{}, time.Time{}, SealsPutOff{}
		return 0
	case c.kept.sealFailed.IsZero() || tried.Sub(c.kept.sealFailed) > sealTriedFor:
		c.kept.sealFailing = now
	}
	c.kept.sealFailed = now
	if c.kept.unsealed == nil {
		c.kept.unsealed = map[string]time.Time{}
	}
	c.kept.unsealed[box] = now
	return now.Sub(c.kept.sealFailing)
}

// sealOrder is the order the kept boxes of records are evicted in: longest idle first, those
// whose last seal met an outage behind the others, the longest ago first. ONE THAT CAN NEVER BE
// STORED, too large for what is left of the store's quota, looks like an outage: first at each
// pass, which ends at the first failure, it would keep every other box from being sealed.
func (c *Coordinator) sealOrder(records []KeptBox) func(a, b KeptBox) int {
	kept := map[string]bool{}
	for _, r := range records {
		kept[r.Box] = true
	}
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	maps.DeleteFunc(c.kept.unsealed, func(box string, _ time.Time) bool { return !kept[box] })
	return sealsBefore(maps.Clone(c.kept.unsealed))
}

// sealsBefore is [Coordinator.sealOrder] by when each box's seal last met an outage.
func sealsBefore(unsealed map[string]time.Time) func(a, b KeptBox) int {
	return func(a, b KeptBox) int {
		return cmp.Or(unsealed[a.Box].Compare(unsealed[b.Box]), a.KeptAt.Compare(b.KeptAt))
	}
}

// evictKept takes kept box r out of the node's budget: sealed in the
// background where it may be ([Coordinator.sealOff]), else deleted, its next
// turn told it was evicted. left says it left the budget, and gone that its bytes
// did the disk, or are counted as leaving it ([Coordinator.sealing]). pressed is
// [sealJob.pressed].
func (c *Coordinator) evictKept(ctx context.Context, m *Manager, keeper boxKeeper, r KeptBox,
	pressed bool) (left, gone bool) {

	if why := c.sealOff(ctx, keeper); why != "" {
		log.DebugContext(ctx, "sandbox_kept_unsealed", "sandbox_id", r.Box, "turn_id", r.Turn, "detail", why)
		if r.naming() {
			c.stopSealing(r.Box)
		}
		return c.dropAsRead(ctx, m, r, executorkeep.BoxEvicted)
	}
	c.kept.mu.Lock()
	job, queued := c.kept.sealing[r.Box]
	if !queued {
		job = &sealJob{record: r, manager: m, done: make(chan struct{})}
		c.kept.sealing[r.Box] = job
	}
	job.evicted, job.pressed = true, job.pressed || pressed
	c.kept.mu.Unlock()
	c.wakeSealer()
	log.InfoContext(ctx, "sandbox_kept_sealing", "sandbox_id", r.Box, "turn_id", r.Turn, "bytes", r.Bytes,
		"detail", "the box leaves the node's kept-box budget and is sealed for its conversation's next turn")
	return true, true
}

// wakeSealer has the sealer look for a job.
func (c *Coordinator) wakeSealer() {
	select {
	case c.kept.sealWake <- struct{}{}:
	default:
	}
}

// runSealer seals the node's evicted kept boxes in their order ([Coordinator.nextSeal]) until ctx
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
// [keptFreeFloor] free, then in the evictions' order ([Coordinator.sealOrder]). While the
// disk is short the evictions go first, so free space never waits on an ask past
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
	before := sealsBefore(c.kept.unsealed)
	var next *sealJob
	for _, job := range c.kept.sealing {
		if job.cancel == nil &&
			(next == nil || cmp.Or(rank(job)-rank(next), before(job.record, next.record)) < 0) {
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

// mustGo reports whether the node needs the bytes of job's box now, sealed or not: an
// eviction, not a box only asked for, past what the node keeps in an outage or with its box
// disk short.
func (c *Coordinator) mustGo(job *sealJob) bool {
	c.kept.mu.Lock()
	evicted, pressed := job.evicted, job.pressed
	c.kept.mu.Unlock()
	return evicted && (pressed || c.diskShort())
}

// bytesDue reports whether the node waits for the bytes of a box it evicted, job's or, nil, any
// one's: past a budget somebody set, or with its box disk short.
func (c *Coordinator) bytesDue(job *sealJob) bool {
	short := c.diskShort()
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	for _, j := range c.kept.sealing {
		if (job == nil || j == job) && j.evicted &&
			(short || j.pressed || j.manager.KeptBoxesOutageMaxBytes() < math.MaxInt64) {
			return true
		}
	}
	return false
}

// endOverlong ends the upload running under ctx once it has run for [sealTryMost] and bytes are
// due, those of a box waiting behind it among them, until ctx ends.
func (c *Coordinator) endOverlong(ctx context.Context, end context.CancelCauseFunc) {
	for wait := sealTryMost; ; wait = sealTriedEvery {
		look := time.NewTimer(wait)
		select {
		case <-look.C:
		case <-ctx.Done():
			look.Stop()
			return
		}
		if c.bytesDue(nil) {
			end(errSealOverran)
			return
		}
	}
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
	if !committing || job.record.naming() {
		job.cancel() // A NAME ASKED IS WAITED OUT, and not asked again: its record says so
	}
	c.kept.mu.Unlock()
	<-job.done
	return !committing
}

// sealKept seals one kept box, evicted or asked for: its home archived and
// sealed into an object as it streams, named on the executor log under the
// seat's budget, then the box deleted and its record forgotten. A box past
// [executorkeep.BoxArchiveMaxBytes] is deleted, its next turn told why; a seal
// that fails otherwise deletes it as evicted, but for an outage, which leaves it
// kept ([Coordinator.sealBox]) and ends the pass ([Coordinator.putOffSeals]). A
// seal cancelled by a take, or asked for by nobody still waiting
// ([Coordinator.sealWanted]), leaves the box as it was, and its object for the
// collector.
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
	out = c.sealBox(sealCtx, job)
	r := job.record
	switch {
	case out.stopped:
		return
	case sealCtx.Err() != nil && out.left:
		return // STOPPED, its name asked or not: the record says which
	case sealCtx.Err() != nil && !job.committing:
		out = sealOutcome{stopped: true}
		log.InfoContext(ctx, "sandbox_kept_seal_stopped", "sandbox_id", r.Box, "turn_id", r.Turn,
			"detail", "the box is taken here, or deleted, before its seal was named")
		return
	case out.left && out.err != nil:
		c.putOffSeals(ctx, job, out)
		return
	case out.left && job.record.naming():
		log.WarnContext(ctx, "sandbox_kept_seal_unnamed", "sandbox_id", r.Box, "turn_id", r.Turn,
			"detail", "the log never took the sealed box's name and no longer can, so the box waits again, to "+
				"be taken here or sealed anew")
		c.KickKeptWatch()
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
	if r.naming() && !errors.Is(out.err, ErrBoxNameRefused) {
		out.loss = "" // NO RECORD STAYS TO SAY IT IS LOST: the log may name its archive yet
	}
	if !r.naming() {
		// NOT OUT OF REACH: a take that began before the seal was queued may have it by now.
		c.dropAsRead(ctx, job.manager, r, out.loss)
	} else if _, gone := c.dropKept(ctx, job.manager, r, out.loss); !gone && out.loss == "" {
		// ITS ARCHIVE IS THE BOX NOW, so no record may stand beside it: the box
		// left behind, recorded by nothing, is the sweep's.
		c.forgetKept(ctx, job.manager, r)
	}
	c.meterKept(ctx)
}

// putOffSeals ends the sealer's pass at job, whose seal met an outage, every other waiting
// one answered as it was: each would try the same silent store to its end. Their boxes stay
// kept, past a budget nobody set, until the watch's next pass; past one somebody set, the
// pass asked for here evicts them again, to go ([Coordinator.roomFor]).
func (c *Coordinator) putOffSeals(ctx context.Context, job *sealJob, out sealOutcome) {
	c.kept.mu.Lock()
	boxes, bytes := c.sealsWaitLocked(job, out.err)
	for box, j := range c.kept.sealing {
		if j != job && j.cancel == nil {
			j.outcome = out
			delete(c.kept.sealing, box)
			close(j.done)
		}
	}
	c.kept.mu.Unlock()
	// ONE LINE A PASS, never one a box.
	log.WarnContext(ctx, "sandbox_kept_seals_put_off", "boxes_past_budget", boxes, "bytes_past_budget", bytes,
		"sandbox_id", job.record.Box, "error", out.err.Error(), "detail", "what sealing a kept box needs does not "+
			"answer, so the node's boxes stay kept until a later pass seals them, past the kept-box budget "+
			"unless kept_boxes_max_bytes sets one")
	c.KickKeptWatch()
	c.meterKept(ctx)
}

// sealsWaitLocked records that job's seal met an outage, for why: the evicted boxes that wait,
// job's and those no seal has begun of, for the node's alarm ([Coordinator.SealsPutOff]). It
// says how many and their bytes. Caller holds kept.mu.
func (c *Coordinator) sealsWaitLocked(job *sealJob, why error) (boxes int, bytes int64) {
	var first KeptBox
	for _, j := range c.kept.sealing {
		if !j.evicted && !j.record.naming() || j != job && j.cancel != nil {
			continue
		}
		if boxes == 0 || j.record.KeptAt.Before(first.KeptAt) {
			first = j.record
		}
		boxes++
		bytes += j.record.Bytes
	}
	if boxes > 0 {
		since := c.kept.putOff.Since
		if since.IsZero() {
			since = time.Now()
		}
		c.kept.putOff = SealsPutOff{Boxes: boxes, Seat: first.Handle, Why: why.Error(), Since: since}
	}
	return boxes, bytes
}

// sealBox is [Coordinator.sealKept]'s seal. ONE THAT MEETS AN OUTAGE DELETES NO WORK: the box
// is left kept, its error said, and so past a budget nobody set. Only one that has to go
// ([Coordinator.mustGo]) is tried again for [sealTriedFor] and then evicted, at once where its
// upload overran ([sealTryMost]): another would too.
func (c *Coordinator) sealBox(ctx context.Context, job *sealJob) sealOutcome {
	for {
		tried := time.Now()
		out := c.trySeal(ctx, job)
		outage := out.left && out.err != nil
		if ctx.Err() != nil || out.stopped {
			return out // CUT, or settled by another, which says nothing of what it asks
		}
		failing := c.sealMet(job.record.Box, tried, outage)
		switch {
		case errors.Is(out.err, errSealOverran) && c.bytesDue(job):
			return sealOutcome{loss: executorkeep.BoxEvicted, err: out.err}
		case !outage, !c.mustGo(job):
			return out
		case failing >= sealTriedFor:
			return sealOutcome{loss: executorkeep.BoxEvicted, err: out.err}
		}
		c.kept.mu.Lock()
		c.sealsWaitLocked(job, out.err)
		c.kept.mu.Unlock()
		again := time.NewTimer(sealTriedEvery)
		select {
		case <-again.C:
		case <-ctx.Done():
			again.Stop()
			return out
		}
	}
}

// errUploadEnded is what a seal's writes meet once its upload ended before it did.
var errUploadEnded = errors.New("the sealed box's upload ended")

// trySeal is one try at [Coordinator.sealBox]'s seal ([sealOutcome]).
func (c *Coordinator) trySeal(ctx context.Context, job *sealJob) sealOutcome {
	r := job.record
	keeper, store := keeperAndRecordsIn(job.manager, r.Placement)
	// SEALED BEFORE, its name not answered, which the job may have been queued without
	// knowing: sealed anew, its first archive and its second could both be restored.
	if now, found, err := recordOf(ctx, store, r.Turn); err == nil && found && now.Box == r.Box && now.naming() {
		r = now
	}
	c.kept.mu.Lock()
	job.record, job.committing = r, r.naming()
	c.kept.mu.Unlock()
	if r.naming() {
		return c.nameBox(ctx, job)
	}
	sealer, _ := keeper.(boxSealer)
	evicted := func(err error) sealOutcome { return sealOutcome{loss: executorkeep.BoxEvicted, err: err} }
	unanswered := func(what string, err error) sealOutcome {
		return sealOutcome{left: true, err: fmt.Errorf("%s: %w", what, err)}
	}
	if sealer == nil {
		return evicted(errors.New("the box's cell seals no box now"))
	}
	budget, off, err := c.kept.archives.Sealing(ctx)
	switch {
	case err != nil:
		return unanswered("whether the company seals boxes could not be read", err)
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
		return unanswered("its turn's row could not be read", err)
	}
	release, err := c.holdSeal(ctx)
	if err != nil {
		return evicted(err)
	}
	upload, end := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.endOverlong(upload, end)
	}()
	pr, pw := io.Pipe()
	var home SealedHome
	var sealErr error
	made := make(chan struct{})
	go func() {
		defer close(made)
		home, sealErr = sealer.SealBox(upload, r.Box, pw)
		_ = pw.CloseWithError(sealErr)
	}()
	obj, err := c.kept.archives.Put(upload, r.Handle, r.Turn, pr)
	_ = pr.CloseWithError(errUploadEnded)
	<-made
	overran := errors.Is(context.Cause(upload), errSealOverran)
	end(nil)
	<-watched
	release()
	wanted, unread := true, error(nil)
	if err == nil {
		wanted, unread = c.sealWanted(ctx, job)
	}
	switch {
	case errors.Is(err, ErrBoxArchiveTooLarge):
		return sealOutcome{loss: executorkeep.BoxTooLarge, err: err}
	case err != nil && overran:
		return unanswered("its home could not be stored", errSealOverran)
	case err != nil && sealErr != nil && !errors.Is(sealErr, errUploadEnded) && !errors.Is(sealErr, io.ErrClosedPipe):
		return evicted(fmt.Errorf("its home could not be read: %w", sealErr)) // ITS OWN FAULT, met by every try
	case err != nil:
		return unanswered("its home could not be stored", err)
	case unread != nil:
		return unanswered("whether its asker holds the seat could not be read", unread)
	case !wanted:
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
	sealed := executorkeep.BoxArchiveRow{Handle: r.Handle, Turn: r.Turn, ConversationKey: row.ConversationKey,
		Object: obj, Base: home.Base, BaseKey: home.BaseKey, ImageID: r.ImageID, Harness: r.Harness,
		Cell: string(r.Placement), Setup: r.SetupKey, BoxSince: r.BoxSince.Shown(), LeftOut: r.Removed,
		LeftOutMore: r.RemovedMore, MemoryLaunch: r.MemoryLaunch}
	// THE BOX OUT OF REACH, AND ITS NAME ON RECORD, BEFORE ITS ARCHIVE IS IN IT: a process
	// that dies between the two would else leave it for one turn to take in place and
	// another to restore. Not written, nothing is asked, and the box stays as it was.
	naming := r.sealNamed(SealName{Row: sealed, Budget: budget})
	closing, cancel := detached(ctx)
	err = store.Return(closing, r, naming) // ONLY AS IT WAS READ: a take that began before the seal may have landed
	cancel()
	switch {
	case errors.Is(err, errNotTaken) || errors.Is(err, fs.ErrNotExist):
		log.InfoContext(ctx, "sandbox_kept_seal_stopped", "sandbox_id", r.Box, "turn_id", r.Turn,
			"detail", "the box was taken here as it was sealed, so its archive is not named")
		return sealOutcome{stopped: true}
	case err != nil:
		return unanswered("its record could not be closed before its archive was named", err)
	}
	c.kept.mu.Lock()
	job.record = naming
	c.kept.mu.Unlock()
	out := c.nameBox(ctx, job)
	if out.object.Key.IsZero() {
		return out
	}
	if c.kept.meter != nil {
		c.kept.meter.BoxSealed(home.Base, obj.Size)
	}
	log.InfoContext(ctx, "sandbox_kept_sealed", "sandbox_id", r.Box, "turn_id", r.Turn, "base", string(home.Base),
		"sealed_bytes", obj.Size, "home_bytes", home.End.Bytes, "entries", home.End.Entries,
		"left_out_sockets", home.End.Sockets, "left_out_pipes", home.End.Pipes,
		"left_out_devices", home.End.Devices, "detail", "the box's home moves with its conversation's next turn")
	return out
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
	unread := func(what string, err error) (keptTake, bool) {
		return c.sealedUnread(ctx, req, base, fmt.Errorf("%s: %w", what, err)), true
	}
	switch _, off, err := c.kept.archives.Sealing(ctx); {
	case err != nil: // THE BOX MAY WELL BE RESTORED, and a new one would leave it to nobody
		return unread("reading whether the company restores sealed boxes", err)
	case off != "":
		return keptTake{reason: executorkeep.BoxArchiveOff}, true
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
	// WHOSE IT IS, before anything takes it from there: nothing below releases a box a turn
	// may still give back.
	switch hold, holdErr := c.sealedHeld(ctx, row, req.Turn.TurnID); {
	case holdErr != nil:
		return unread("reading whether the turn that took it is still at work", holdErr)
	case hold == heldRestoring:
		return unread("waiting for the turn that took it", ErrBoxArchiveTaken)
	case hold == heldRestored: // THE WORK GOES ON IN THAT TURN'S BOX, whose own release never landed
		c.releaseSealed(ctx, row, executorkeep.BoxReleaseRestored)
		return keptTake{reason: executorkeep.BoxTaken}, true
	case hold == heldAside:
		return keptTake{reason: executorkeep.BoxTaken}, true
	}
	// THE AGE ON THE RUNS BUCKET'S CLOCK, the one its date was stamped on. FIRST, so that no
	// message waits on a sealed box for longer than one is continued in.
	runsNow, runsErr := c.pending.RunsNow(ctx)
	switch {
	case runsErr != nil:
		return unread("reading its age", runsErr)
	case sealedAged(row, runsNow):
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
	switch err = c.takeSealed(ctx, &row, req.Turn.TurnID); {
	case errors.Is(err, ErrNoBoxArchive):
		release()
		return keptTake{}, false
	case err != nil:
		// IT MAY HAVE LANDED, and counts then, as an engine that died in the restore. One
		// refused ([ErrBoxArchiveTaken]) waits as well, for what became of it since the read.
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
		if err = clearOwnFolder(ctx, box, req.given.OwnFolder); err == nil {
			err = setUpTakenAnew(ctx, box, req.Spec, setup.credentials, setup.rest, setup.uncached)
		}
	}
	if err != nil {
		if box != nil {
			c.dropRestored(ctx, m, req.Spec.Placement, box.ID())
		}
		if loss := c.sealedLoss(ctx, row, err); loss != "" {
			return keptTake{reason: loss}, true
		}
		waits, spent := c.sealedFailed(ctx, req, &row, true, err)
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

// releaseSealed takes row off the log for reason, asked again until the log answers
// ([Coordinator.releaseAgain]): a row left behind is another turn's to restore. Where the
// engine stops first, the conversation's next turn or the age sweep releases it.
func (c *Coordinator) releaseSealed(ctx context.Context, row executorkeep.BoxArchiveRow,
	reason executorkeep.BoxRelease) {

	free, cancel := detached(ctx)
	defer cancel()
	if err := c.kept.archives.Release(free, row, reason); err != nil {
		log.WarnContext(ctx, "sandbox_sealed_unreleased", "sealed_turn", row.Turn, "reason", string(reason),
			"error", err.Error(), "detail", "the release is asked again until the executor log answers")
		c.Detach(func(ctx context.Context) { c.releaseAgain(ctx, row, reason) })
	}
}

// releaseAgainFirst and releaseAgainMost bound the wait between two asks of a release the
// log did not answer: an outage's, so as far apart as a restore's own tries.
const (
	releaseAgainFirst = 30 * time.Second
	releaseAgainMost  = 5 * time.Minute
)

// releaseAgain asks for row's release until it is answered, ctx ends or row is past the age
// at which the sweep releases it. It names the turn that held the box, so one that lands
// late takes nothing from a later one.
func (c *Coordinator) releaseAgain(ctx context.Context, row executorkeep.BoxArchiveRow,
	reason executorkeep.BoxRelease) {

	began := time.Now()
	for attempt := 1; time.Since(began) < KeptBoxMaxAge; attempt++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.Doubling(attempt, releaseAgainFirst, releaseAgainMost)):
		}
		asking, done := context.WithTimeout(ctx, discardGrace)
		err := c.kept.archives.Release(asking, row, reason)
		done()
		if err == nil {
			return
		}
		log.DebugContext(ctx, "sandbox_sealed_unreleased", "sealed_turn", row.Turn, "reason", string(reason),
			"attempt", attempt, "error", err.Error())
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

// sealedAged reports whether row's box is past the age one is continued in at now.
func sealedAged(row executorkeep.BoxArchiveRow, now coord.StoreNow[coord.InRuns]) bool {
	return row.BoxSince.IsZero() || sealedSince(row).StoodFor(now, KeptBoxMaxAge)
}
