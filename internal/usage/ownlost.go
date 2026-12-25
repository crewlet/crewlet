package usage

import (
	"context"
	"database/sql"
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

// newestOwnSQL is the newest version of any row of one node's days, over the head
// table of every [Kind].
const newestOwnSQL = `
	SELECT COALESCE(MAX(version), 0) FROM (
		SELECT MAX(version) AS version FROM usage_turns WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_schedule_runs WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_schedule_superseded WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_person_tokens WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_repo_read_days WHERE node = ?1
		UNION ALL SELECT MAX(version) FROM usage_meter_days WHERE node = ?1)`

// ownLost reports whether the log lost records this node published.
//
// BY ITS NEWEST RECORD ALONE: a restore takes the END of a log, so it took this one if
// it took any. In its place can stand a day of this node's that a peer put back
// (putback.go), so a record another node wrote counts as lost, which costs one pass at
// a start where nothing was. Gone from below the log's first record it was trimmed, which
// happens only to what the fleet's snapshots hold, or aged out. The broker removes a
// record no other way short of a hand purge, which counts as lost and costs one pass.
func (p *Publisher) ownLost(ctx context.Context) (bool, error) {
	var packed int64
	if err := p.deps.Estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, newestOwnSQL, p.deps.NodeID).Scan(&packed)
	}); err != nil {
		return false, fmt.Errorf("usage: read this node's newest record: %w", err)
	}
	if packed == 0 {
		return false, nil
	}
	seq := statelog.Unpack(topics.UsageLogStream, packed).Seq
	subject, body, _, held, err := p.deps.Records.At(ctx, seq)
	if err != nil {
		return false, fmt.Errorf("usage: read this node's newest record, at %d: %w", seq, err)
	}
	if held {
		if !ownSubject(subject, p.deps.NodeID) {
			return true, nil
		}
		env, envErr := DecodeEnvelope(body)
		if envErr != nil {
			return false, fmt.Errorf("usage: read who wrote this node's newest record, at %d: %w", seq, envErr)
		}
		return env.Writer != p.deps.NodeID, nil
	}
	first, _, err := p.deps.Records.Bounds(ctx)
	if err != nil {
		return false, fmt.Errorf("usage: read the log's ends, which say whether this node's "+
			"newest record was trimmed: %w", err)
	}
	return seq >= first, nil
}

// ownSubject reports whether subject is a day of node's.
func ownSubject(subject, node string) bool {
	_, id, ok := topics.LogPath(topics.UsageLogPrefix, subject)
	return ok && strings.HasPrefix(id, coord.DocumentKey(node)+coord.KeySeparator)
}

// checkOwn looks, once per process, whether the log lost records this node published,
// and owes every day again if it did.
//
// OWED ON DISK BEFORE ANYTHING IS PUBLISHED: the first record this node writes is its
// newest and the log holds it, so a node killed after it would find nothing lost. The
// record of what it answered then names no copy of the rows, which every start reads as
// owing the pass, until one settles ([Publisher.settleRepublish]).
func (p *Publisher) checkOwn(ctx context.Context) error {
	lost, err := p.ownLost(ctx)
	if err != nil {
		return err
	}
	if lost {
		if err := p.deps.Store.SetUsageRepublished(ctx, store.UsageAnswered{}); err != nil {
			return fmt.Errorf("usage: record that this node owes every day again: %w", err)
		}
		p.answered, p.republishing, p.copied = nil, nil, ""
	}
	p.ownChecked, p.ownGone = true, lost
	return nil
}
