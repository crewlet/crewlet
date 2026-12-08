package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// TakenRequests is the node file as a signed channel's guard keeps the ids of
// the writes it took (internal/signedask's Ledger): `signed_request_taken`,
// one row per channel and id, until the instant the channel stops admitting
// the request. A row this file holds is a replay's, so a restart forgets none.
//
// "KEPT" MEANS IT SURVIVES A CRASH: a Keep returns only once the [DB.Tx]
// holding its row has committed under `PRAGMA synchronous = FULL` (an fsync
// per commit, F_FULLFSYNC on Darwin; [connector]), so its id is on the disk
// before the request it records runs. Keeps share commits ([takenCommits]).
type TakenRequests struct{ db *DB }

// NewTakenRequests is d, the node's own file, as a guard's ledger. Every
// ledger over one handle shares the handle's commits, whatever channel keeps
// in it.
func NewTakenRequests(d *DB) TakenRequests { return TakenRequests{db: d} }

// maxTakenBatch is the most ids one commit carries: 32, whose inserts take
// ~2.4 ms inside the transaction (~76 µs an id, measured on the build VM),
// about one NVMe fsync, so no Keep waits much past its own fsync for a batch's
// inserts. One file still keeps ~4,600 ids a second that way, twenty times the
// ~200 writes a second an estate node commits (internal/statelog's
// BenchmarkArbitratedWrite), so only the arrivals of a disk stall reach it.
const maxTakenBatch = 32

// maxTakenBatchBytes bounds what one commit's ids and channel names hold
// together. 32 ordinary ids (26 characters, [signedask.NewID], beside a
// channel name of a few dozen) hold under 2 KiB, so 16 KiB, four pages, caps
// only a batch of ids a sender made far longer, which the guard does not
// refuse. A batch takes its first id whatever its size, so none is refused.
const maxTakenBatchBytes = 16 << 10

// takenCommits is a handle's line of Keeps (a group commit): a Keep that finds
// no commit in flight commits at once, alone, and those arriving while one is
// in flight join the next, up to [maxTakenBatch] ids and [maxTakenBatchBytes],
// so a burst costs one fsync per commit and nothing waits on a timer. A failed
// commit fails every Keep in it; each id is inserted on its own, so a second
// Keep of an id in one batch is not fresh. Its zero value is an empty line.
//
// NO GOROUTINE OF ITS OWN: the Keep that finds no commit in flight leads,
// committing the batch at the head of the line on its caller's goroutine, then
// hands the lead to the Keep first in line, if any. Nothing outlives the calls
// that use the line, so nothing is stopped at close: a commit on a closed file
// fails its batch like any other.
type takenCommits struct {
	mu       sync.Mutex
	inFlight bool
	waiting  []*takenKeep

	// joined, where a test set it (export_test.go), is told by each Keep
	// that joins the line, once it has let go of mu, its id and how many
	// Keeps waited as it joined.
	joined func(id string, waiting int)
}

// takenKeep is one Keep in the line.
type takenKeep struct {
	channel, id string
	until       time.Time

	// fresh and err are the commit's answer, set before done is closed.
	fresh bool
	err   error
	done  chan struct{}
	// lead is closed when this Keep is to commit the next batch.
	lead chan struct{}
}

// errNoTakenFile is a ledger built over no file: a wiring fault, refused at
// every call rather than a panic in a handler that serves the fleet.
var errNoTakenFile = errors.New("store: the signed requests' ledger has no node file")

// errTakenCommitAbandoned is the answer of a batch whose commit never
// returned: the leading Keep panicked.
var errTakenCommitAbandoned = errors.New("store: the commit keeping this batch of signed requests " +
	"did not return")

// ErrScratchLedger is a ledger over a SCRATCH node file ([DB.Scratch]), which
// is deleted at every boot and so keeps no id past a restart. Refused at every
// call, so a channel whose replay writes never starts on a node without the
// data role, rather than starting on a promise its file cannot keep.
var ErrScratchLedger = errors.New("store: this node's file is scratch, deleted at every boot, so it " +
	"keeps no signed request's id past a restart; a channel whose replay writes is served only on a " +
	"node with the data role (node.roles)")

// usable says why t can keep nothing: no file, or a scratch one.
func (t TakenRequests) usable() error {
	switch {
	case t.db == nil:
		return errNoTakenFile
	case t.db.Scratch():
		return ErrScratchLedger
	}
	return nil
}

// Keep records id as taken on channel until until, returning once the commit
// carrying it has returned. fresh is false, and nothing changed, where the
// file holds the id already.
//
// UNTIL ITS ID IS CUT INTO A BATCH, ctx ends the wait: a Keep whose asker has
// gone leaves the line and writes nothing, as does one whose ctx ended before
// it joined, since its fsync helps nobody and the guard answers unrecorded
// either way. Once cut, it waits for that commit, which runs without ctx's
// cancellation: other Keeps share it, and a row it may have written cannot be
// taken back. A Keep at position p of the line waits for at most the commit in
// flight and ceil(p/[maxTakenBatch]) more, each bounded by the handle's
// transaction budget ([DB.Tx]).
func (t TakenRequests) Keep(ctx context.Context, channel, id string, until time.Time) (bool, error) {
	if err := t.usable(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("store: keep signed request %s of %s: %w", id, channel, err)
	}
	k := &takenKeep{channel: channel, id: id, until: until, done: make(chan struct{}),
		lead: make(chan struct{})}
	line := &t.db.taken
	line.mu.Lock()
	line.waiting = append(line.waiting, k)
	leads := !line.inFlight
	line.inFlight = true
	waiting, joined := len(line.waiting), line.joined
	line.mu.Unlock()
	if joined != nil {
		joined(id, waiting)
	}
	if !leads {
		select {
		case <-k.done:
			return k.fresh, k.err
		case <-k.lead:
		case <-ctx.Done():
		}
		// ITS ASKER HAS GONE, whether it woke for that or for a lead handed
		// to it meanwhile: it leaves, unless a batch holds it already.
		if err := ctx.Err(); err != nil {
			if line.leave(k) {
				return false, fmt.Errorf("store: keep signed request %s of %s: %w", id, channel, err)
			}
			<-k.done
			return k.fresh, k.err
		}
	}
	t.commitHead(context.WithoutCancel(ctx), line)
	return k.fresh, k.err
}

// leave takes k out of line where no batch holds it yet, reporting whether it
// did. A Keep handed the lead passes it to the next in line, or, the line
// empty, marks no commit in flight, so no Keep behind it is stranded and the
// next to arrive leads. Passing rather than committing, because its asker has
// gone: what it would commit is the line's, whose own head commits it.
func (line *takenCommits) leave(k *takenKeep) bool {
	line.mu.Lock()
	defer line.mu.Unlock()
	at := slices.Index(line.waiting, k)
	if at < 0 {
		return false
	}
	line.waiting = slices.Delete(line.waiting, at, at+1)
	select {
	case <-k.lead:
		if len(line.waiting) > 0 {
			close(line.waiting[0].lead)
		} else {
			line.inFlight = false
		}
	default:
	}
	return true
}

// commitHead commits the batch at the head of line, which holds the leading
// Keep, answers every Keep in it, and hands the lead to the next in line or
// marks no commit in flight.
func (t TakenRequests) commitHead(ctx context.Context, line *takenCommits) {
	line.mu.Lock()
	n, size := 0, 0
	for _, k := range line.waiting {
		size += len(k.channel) + len(k.id)
		if n > 0 && (n == maxTakenBatch || size > maxTakenBatchBytes) {
			break
		}
		n++
	}
	batch := slices.Clone(line.waiting[:n])
	clear(line.waiting[:n])
	line.waiting = line.waiting[n:]
	line.mu.Unlock()

	err := errTakenCommitAbandoned
	defer func() {
		for _, k := range batch {
			if err != nil {
				k.fresh = false
				k.err = fmt.Errorf("store: keep signed request %s of %s: %w", k.id, k.channel, err)
			}
			close(k.done)
		}
		line.mu.Lock()
		defer line.mu.Unlock()
		if len(line.waiting) > 0 {
			close(line.waiting[0].lead)
			return
		}
		line.inFlight = false
	}()
	err = t.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, k := range batch {
			// A RETRIED TRANSACTION RUNS THIS AGAIN on a fresh snapshot
			// ([DB.Tx]), so each attempt sets every answer anew.
			res, err := tx.ExecContext(ctx, `INSERT INTO signed_request_taken (channel, id, until)
				VALUES (?, ?, ?) ON CONFLICT (channel, id) DO NOTHING`, k.channel, k.id, EncodeTime(k.until))
			if err != nil {
				return err
			}
			rows, err := res.RowsAffected()
			if err != nil {
				return err
			}
			k.fresh = rows == 1
		}
		return nil
	})
}

// Forget deletes channel's ids whose until is not after now.
func (t TakenRequests) Forget(ctx context.Context, channel string, now time.Time) error {
	if err := t.usable(); err != nil {
		return err
	}
	err := t.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`DELETE FROM signed_request_taken WHERE channel = ? AND until <= ?`, channel, EncodeTime(now))
		return err
	})
	if err != nil {
		return fmt.Errorf("store: forget the signed requests %s no longer admits: %w", channel, err)
	}
	return nil
}
