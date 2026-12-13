package control

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// handedBack is a tenure the job's own compare-and-set ended as its person
// handed the browser back: its epoch and what they said, their note kept here
// only until the end is queued, kept untold and traced.
type handedBack struct {
	epoch  int64
	result browser.HandBackResult
	note   string
}

// errStale is a read finding live a tenure the job's own hand-back ended: an
// answer from before that write, never believed.
var errStale = errors.New("control: the read found live a tenure this job's hand-back ended, an answer the " +
	"store gave before that write")

// HandBack carries out owner's hand-back of the job's browser under their
// tenure at epoch, saying h (the package doc's "A hand-back is asked of the
// seat's holder"), within ctx: the live tenure the job last read as owner's is
// ended handed_back, a compare-and-set at the epoch for the owner, before
// anything is queued. Only a write that answered true keeps the person's word:
// the end's words and note queued in the move that drops the hold, their
// result on the run's record, both on the trace. Any other end is told and
// recorded as a read finds it, a write that failed answered unsettled, since
// it may have landed. Answers the holder's result, and why for every result
// but the two delivered.
//
//nolint:contextcheck // ctx bounds the write alone: the job tells, traces and records the end, and reads the lease again, on its own lifetime (j.life), as every end it reads
func (j *Job) HandBack(ctx context.Context, owner coord.BrowserControlOwner, epoch int64,
	h HandBack) (InputResult, string) {

	j.mu.Lock()
	result, why := j.handableLocked(owner, epoch)
	if result != "" {
		j.mu.Unlock()
		return result, why
	}
	j.handing = epoch
	j.mu.Unlock()
	control, ended, err := j.controls.class.EndBrowserControl(ctx, j.launch, owner, epoch, coord.ControlHandedBack)
	j.mu.Lock()
	j.handing = 0
	before := j.saidLocked()
	now := time.Now()
	switch {
	case j.closed:
		result, why = InputNotRunning, "the job's opening closed as its hand-back was written"
	case err != nil:
		result, why = InputUnsettled, "the store did not answer the hand-back's write, which may have landed: "+
			err.Error()
	case !ended:
		result, why = InputControlNotHeld, "the tenure had ended otherwise as it was handed back"
	default:
		j.handed = handedBack{epoch: epoch, result: h.Result, note: h.Note}
		j.live = nil
		j.endedLocked(epoch, control, true)
		j.recordEndsLocked(control, true)
		j.handed.note = ""
		j.trustLocked(now)
		j.idleLocked()
		result = InputNone
		if h.Note != "" {
			result = InputDelivered
		}
		log.InfoContext(j.life, "executor_browser_control_ended",
			j.attrs("epoch", epoch, "ended_by", string(coord.ControlHandedBack))...)
	}
	// A READ FINDS THE LEASE AS THE STORE LEFT IT, standing in for any that
	// landed while the write was out.
	j.askLocked(now)
	wake := j.movedLocked(before)
	j.mu.Unlock()
	if wake != nil {
		wake()
	}
	return result, why
}

// handableLocked is why owner cannot hand the job's browser back under their
// tenure at epoch now, and "" where they can: the job closed; its lease not
// read yet, or its word spent; a hand-back of the job being written; an epoch
// newer than its reads, which it asks a read for; or a tenure that is not
// owner's live one as the job last read the lease. Under mu.
func (j *Job) handableLocked(owner coord.BrowserControlOwner, epoch int64) (InputResult, string) {
	switch {
	case j.closed:
		return InputNotRunning, "the job's opening has closed"
	case !j.read:
		return InputUnavailable, "the job has not read who controls its browser yet"
	case j.unread:
		return InputUnavailable, "the job's last read of who controls its browser is past its word"
	case j.handing != 0:
		return InputUnavailable, "a hand-back of the job's browser is being written"
	case j.live != nil && j.live.Epoch == epoch && j.live.Owner == owner:
		return "", ""
	case epoch > j.newest:
		j.askLocked(time.Now())
		return InputUnavailable, "the job has not read the tenure yet"
	}
	return InputControlNotHeld, "the tenure is not the actor's live one as the job last read the lease"
}

// handedOf is the job's own hand-back that ended t, nil where none did: the
// one its compare-and-set wrote, for that epoch, and still handed_back. Under
// mu.
func (j *Job) handedOf(t coord.BrowserControlTenure) *handedBack {
	if j.handed.epoch == 0 || t.Epoch != j.handed.epoch || t.EndedBy != coord.ControlHandedBack {
		return nil
	}
	return &j.handed
}

// handedLive reports whether control, as a read found it, carries live a
// tenure the job's own hand-back ended. Under mu.
func (j *Job) handedLive(control coord.BrowserControl, found bool) bool {
	t, live := control.Held()
	return found && live && j.handed.epoch != 0 && t.Epoch == j.handed.epoch
}

// newestOf is the newest epoch control carries, 0 for none.
func newestOf(control coord.BrowserControl, found bool) int64 {
	if !found {
		return 0
	}
	var newest int64
	if control.Current != nil {
		newest = control.Current.Epoch
	}
	for _, t := range control.Earlier {
		newest = max(newest, t.Epoch)
	}
	return newest
}
