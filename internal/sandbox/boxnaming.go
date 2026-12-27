package sandbox

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A SEAL'S LAST STEP IS ITS NAME ON THE EXECUTOR LOG, and the log may not say whether it
// landed. The box is then neither the archive's nor its own: deleted, its work is lost where
// the name did not land; taken here, it is two copies of one work where it did. So its record
// keeps the name, closed to every take, and the node asks that same name again, under the
// same operation, until the log says what came of it: a restart in between goes on from the
// record. It is asked by the sealer, with a seal's own pace in an outage
// ([Coordinator.sealMet]), and by whoever wants the box now ([Coordinator.settleName]).

// SealName is the name a box's seal asks the executor log for ([KeptBox.Naming]).
type SealName struct {
	// Row is the sealed box as the log is to name it, and Budget the seat's it is named under.
	Row    executorkeep.BoxArchiveRow
	Budget int64
}

// naming reports whether k's box is sealed, and its name not answered yet.
func (k KeptBox) naming() bool { return k.Naming != nil }

// onNode reports whether k's box is still the node's to keep: not deleted, nor to be.
func (k KeptBox) onNode() bool { return k.Gone == "" || k.naming() }

// sealNamed is k closed for name, before the log is asked for it. GONE BESIDE IT, evicted: a
// build that does not know the name reads a box that is deleted, never one it may take. Its
// bytes stay, since they stay on the disk for as long as the log is silent.
func (k KeptBox) sealNamed(name SealName) KeptBox {
	k.Naming, k.Gone = &name, executorkeep.BoxEvicted
	return k
}

// reopened is k as it waited before its seal.
func (k KeptBox) reopened() KeptBox {
	k.Naming, k.Gone = nil, ""
	return k
}

// errNameOpen is a name the log does not hold, and may still take.
var errNameOpen = errors.New("sandbox: the executor log does not name the box yet, and may still")

// nameBox asks the log for the name job's record holds, and says what becomes of the box: the
// archive's, deleted for good, or its own again. WHAT THE NAME'S ANSWER LEAVES OPEN IS READ
// OFF THE LOG ([BoxArchives.Naming]), a refusal too, which a node behind the log may give for
// a name that landed. It opens again only once no name of its object can land any more
// ([pastRecordWithin]).
func (c *Coordinator) nameBox(ctx context.Context, job *sealJob) sealOutcome {
	_, store := keeperAndRecordsIn(job.manager, job.record.Placement)
	reading, read := detached(ctx)
	r, found, err := recordOf(reading, store, job.record.Turn)
	read()
	switch {
	case err != nil:
		return sealOutcome{left: true, err: fmt.Errorf("the box's record could not be read: %w", err)}
	case !found || r.Box != job.record.Box || !r.naming():
		return sealOutcome{stopped: true} // SETTLED MEANWHILE
	}
	name := *r.Naming
	// EACH ASK ITS OWN TIME: a name that took all of it leaves the read none.
	naming, named := detached(ctx)
	asked := c.kept.archives.Name(naming, name.Row, name.Budget)
	named()
	switch {
	case asked == nil:
		return sealOutcome{object: name.Row.Object}
	case errors.Is(asked, ErrBoxNameRefused):
		return sealOutcome{loss: executorkeep.BoxEvicted, err: asked}
	}
	asking, done := detached(ctx)
	defer done()
	came, err := c.kept.archives.Naming(asking, name.Row)
	switch {
	case err != nil:
		return sealOutcome{left: true, err: fmt.Errorf("the log did not say whether it names the sealed box: %w",
			errors.Join(asked, err))}
	case came == executorkeep.BoxNamingNamed:
		return sealOutcome{object: name.Row.Object}
	case came == executorkeep.BoxNamingPassed, came == executorkeep.BoxNamingMoot:
		return sealOutcome{}
	case came != executorkeep.BoxNamingOpen || !pastRecordWithin(name.Row.Object.Key.String(), c.now()):
		return sealOutcome{left: true, err: fmt.Errorf("%w: %w", errNameOpen, asked)}
	case r.newer():
		return sealOutcome{stopped: true} // A LATER BUILD'S to open: written here, its record loses what only that build reads.
	}
	if err = store.Keep(asking, r.reopened()); err != nil {
		return sealOutcome{left: true, err: fmt.Errorf("its record could not be opened again: %w", err)}
	}
	return sealOutcome{left: true}
}

// queueName has the sealer ask r's name again, at a seal's own pace while one meets an outage.
func (c *Coordinator) queueName(m *Manager, r KeptBox) {
	if c.kept.archives == nil || c.sealRests() {
		return
	}
	c.kept.mu.Lock()
	if _, queued := c.kept.sealing[r.Box]; !queued {
		c.kept.sealing[r.Box] = &sealJob{record: r, manager: m, done: make(chan struct{})}
	}
	c.kept.mu.Unlock()
	c.wakeSealer()
}

// settleName has r's name asked now, for a turn that wants its box, and returns once the
// record says what came of it: nil, or what still leaves it open. A job queued for it is run
// here, since the sealer may be minutes into another box's upload; one running is waited for.
func (c *Coordinator) settleName(ctx context.Context, m *Manager, r KeptBox) error {
	if c.kept.archives == nil {
		return errors.New("this node reads no executor log to name the box on")
	}
	sealCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.kept.mu.Lock()
	job, queued := c.kept.sealing[r.Box]
	if !queued {
		job = &sealJob{record: r, manager: m, done: make(chan struct{})}
		c.kept.sealing[r.Box] = job
	}
	mine := job.cancel == nil
	if mine {
		job.cancel = cancel
	}
	c.kept.mu.Unlock()
	if mine {
		go c.sealKept(ctx, sealCtx, job) // ENDS with this wait, and one ask's own time
	}
	select {
	case <-job.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if job.outcome.left && job.outcome.err != nil {
		return job.outcome.err
	}
	return ctx.Err()
}

// nameSettled is r, the record of the box turn left, once its name is settled: as it is then,
// or not found for a box that is the archive's now, or gone. One still open is a
// [*HomeUnread] of a sealed box, for which the turn's message waits.
func (c *Coordinator) nameSettled(ctx context.Context, r KeptBox) (now KeptBox, found bool, err error) {
	m := c.mgr()
	if m == nil {
		return KeptBox{}, false, nil
	}
	if err = c.settleName(ctx, m, r); err != nil {
		if ctx.Err() != nil {
			return KeptBox{}, false, notLetGo(ctx, err)
		}
		return KeptBox{}, false, &HomeUnread{Sealed: true, Err: err}
	}
	if now, found, err = c.keptOf(ctx, r.Turn); err == nil && found && now.naming() {
		return KeptBox{}, false, &HomeUnread{Sealed: true, Err: errNameOpen}
	}
	return now, found, err
}

// untakenName is a take that met a record whose name is still open, its lead read before.
func (c *Coordinator) untakenName(ctx context.Context, req LaunchRequest, base string) keptTake {
	if req.Session.Unmoved != "" {
		return keptTake{reason: req.Session.Unmoved}
	}
	if c.kept.archives == nil {
		return keptTake{reason: executorkeep.BoxArchiveOff}
	}
	if _, off, _ := c.kept.archives.Sealing(ctx); off != "" {
		return keptTake{reason: executorkeep.BoxArchiveOff}
	}
	if unread := req.Session.HomeUnread; unread != nil {
		return c.sealedUnread(ctx, req, base, unread)
	}
	return c.sealedUnread(ctx, req, base, errNameOpen)
}
