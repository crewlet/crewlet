package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Records is the usage log read by position. Satisfied by the engine's domain log.
type Records interface {
	// At is the record at seq, false with a nil error where the log holds none.
	At(ctx context.Context, seq uint64) (subject string, payload []byte, storedAt time.Time, ok bool, err error)

	// LastSeq is where the last record on a subject is, false where there is none.
	LastSeq(ctx context.Context, subject string) (seq uint64, found bool, err error)

	// Open answers the body of a signed record of this log, an error where this node
	// may not decide from it ([statelog.OpenRecord]).
	Open(framed []byte) (body []byte, err error)

	// Bounds is the log's first surviving sequence and its last.
	Bounds(ctx context.Context) (first, last uint64, err error)
}

// newestOwnSQL is the newest version of any row of one life's days, over the head
// table of every [Kind].
const newestOwnSQL = `
	SELECT COALESCE(MAX(version), 0) FROM (
		SELECT MAX(version) AS version FROM usage_turns WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_schedule_runs WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_schedule_superseded WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_person_tokens WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_repo_read_days WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_meter_days WHERE node = ?1)`

const unreadByThisBuild = "a newer build published usage days of this node that this one can't read"

// ownNewest is what the log says of the newest record of one of this node's lives.
type ownNewest struct {
	// edition is the file's as it was published ([Record.FileEdition]), 0 where the rows
	// hold none of the life. unread is why the log can't say it, "" where it does.
	edition int64
	unread  string

	// lost is that the log lost the record, so this node owes every day again.
	lost bool
}

// newestOwn is where the rows say the newest record of life is on the log, 0 for none.
func (p *Publisher) newestOwn(ctx context.Context, life string) (seq uint64, err error) {
	var packed int64
	if err = p.deps.Estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, newestOwnSQL, life).Scan(&packed)
	}); err != nil {
		return 0, fmt.Errorf("usage: read this node's newest record: %w", err)
	}
	if packed == 0 {
		return 0, nil
	}
	return statelog.Unpack(topics.UsageLogStream, packed).Seq, nil
}

// ownNewest looks the newest record of life, at seq, up on the log.
//
// BY ITS NEWEST RECORD ALONE: a restore takes the END of a log, so it took this one if
// it took any. In its place can stand a day of this node's that a peer put back
// (putback.go), so a record another node wrote counts as lost, which costs one pass at
// a start where nothing was. Gone from below the log's first record it was trimmed, which
// happens only to what the fleet's snapshots hold, or aged out. The broker removes a
// record no other way short of a hand purge, which counts as lost and costs one pass.
func (p *Publisher) ownNewest(ctx context.Context, life string, seq uint64) (ownNewest, error) {
	if seq == 0 {
		return ownNewest{}, nil
	}
	subject, body, _, held, err := p.deps.Records.At(ctx, seq)
	if err != nil {
		return ownNewest{}, fmt.Errorf("usage: read this node's newest record, at %d: %w", seq, err)
	}
	lost := ownNewest{lost: true, unread: "the usage log lost the newest record this node published"}
	if held {
		if !ownSubject(subject, life) {
			return lost, nil
		}
		rec, decodeErr := readable(Decode(body))
		switch {
		case errors.Is(decodeErr, errUnreadable):
			return ownNewest{unread: unreadByThisBuild}, nil
		case decodeErr != nil:
			return ownNewest{}, fmt.Errorf("usage: read who wrote this node's newest record, at %d: %w", seq, decodeErr)
		case rec.Writer != p.deps.NodeID:
			return lost, nil
		}
		return ownNewest{edition: rec.FileEdition}, nil
	}
	first, _, err := p.deps.Records.Bounds(ctx)
	if err != nil {
		return ownNewest{}, fmt.Errorf("usage: read the log's ends, which say whether this node's "+
			"newest record was trimmed: %w", err)
	}
	if seq < first {
		return ownNewest{unread: "the newest usage record this node published was trimmed from the log"}, nil
	}
	return lost, nil
}

// unreadOfLife is whether these rows hold back a record of a life this build can't read.
const unreadOfLife = `SELECT EXISTS (SELECT 1 FROM usage_log_deferred WHERE subject_id >= ? AND subject_id < ?)`

// holdsUnread reports whether a newer build published a day of life that this one can't read,
// as after a rollback: the write authority refuses that object until this node is upgraded.
func (p *Publisher) holdsUnread(ctx context.Context, life string) (held bool, err error) {
	id := coord.DocumentKey(life)
	if err = p.deps.Estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, unreadOfLife, id+coord.KeySeparator,
			id+string(coord.KeySeparator[0]+1)).Scan(&held)
	}); err != nil {
		return false, fmt.Errorf("usage: read whether a newer build published this node's days: %w", err)
	}
	return held, nil
}

// ownSubject reports whether subject is a day of life's.
func ownSubject(subject, life string) bool {
	_, id, ok := topics.LogPath(topics.UsageLogPrefix, subject)
	return ok && strings.HasPrefix(id, coord.DocumentKey(life)+coord.KeySeparator)
}

// checkOwn looks, once per process, for this node's newest record on the log. Gone, the log
// lost records this node published and it owes every day again; and where this file can't be
// the one that published it, a new life of the file begins (life.go).
//
// OWED ON DISK BEFORE THE LIFE BEGINS and before anything is published. The first record
// this node writes is its newest and the log holds it, and a new life has none, so a node
// killed after either would find nothing lost. The record of what it answered then names
// no copy of the rows, which every start reads as owing the pass, until one settles
// ([Publisher.settleRepublish]).
func (p *Publisher) checkOwn(ctx context.Context) error {
	file, err := p.readFile(ctx)
	if err != nil {
		return err
	}
	// THE CURRENT LIFE'S says whether this file published it, and the newest of ANY life's
	// whether the log lost records: a life just begun has none.
	life := file.Lives[len(file.Lives)-1].Key
	seq, err := p.newestOwn(ctx, life)
	if err != nil {
		return err
	}
	newest, err := p.ownNewest(ctx, life, seq)
	if err != nil {
		return err
	}
	if newest.unread == "" {
		var held bool
		if held, err = p.holdsUnread(ctx, life); err != nil {
			return err
		}
		if held {
			newest.unread = unreadByThisBuild
		}
	}
	last, lastSeq := life, seq
	for _, l := range file.Lives[:len(file.Lives)-1] {
		if seq, err = p.newestOwn(ctx, l.Key); err != nil {
			return err
		}
		if seq > lastSeq {
			last, lastSeq = l.Key, seq
		}
	}
	lost := newest.lost
	if last != life {
		var of ownNewest
		if of, err = p.ownNewest(ctx, last, lastSeq); err != nil {
			return err
		}
		lost = lost || of.lost
	}
	if lost {
		if err = p.deps.Store.SetUsageRepublished(ctx, store.UsageAnswered{}); err != nil {
			return fmt.Errorf("usage: record that this node owes every day again: %w", err)
		}
		p.answered, p.republishing, p.copied = nil, nil, ""
	}
	begun, why := "", newest.unread
	if newest.edition > file.Edition {
		why = "this node's file is an older copy than the one that published its newest usage record"
	}
	if why != "" {
		begun = store.NewUsageLife(p.deps.NodeID)
	}
	if err = p.deps.Store.DecideUsageStarts(ctx, begun); err != nil {
		return err
	}
	if begun != "" {
		if file, err = p.readFile(ctx); err != nil {
			return err
		}
		store.LogUsageLife(ctx, p.deps.Logger, begun, why)
	}
	p.lives = file.Lives
	p.ownChecked, p.ownGone = true, lost
	return nil
}
