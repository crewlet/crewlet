package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// restoredVectors is the vectors' log as the embedding duty compares its rows with it
// after a restore ([search.RestoredLog]), and this node's own record of having done so.
type restoredVectors struct {
	log   *runningLog
	db    *store.DB
	fleet coord.Fleet
}

var _ search.RestoredLog = restoredVectors{}

// Newest is the log's newest sequence on each subject.
func (r restoredVectors) Newest(ctx context.Context) (map[string]uint64, error) {
	return r.log.log.Newest(ctx)
}

// Payload is a record's body, its signature opened. One this fleet did not sign is no
// record of its rows: every applier stops at one rather than apply it.
func (r restoredVectors) Payload(ctx context.Context, seq uint64) ([]byte, bool, error) {
	_, body, _, held, err := statelog.VerifiedLog{Log: r.log.log, Verifier: r.log.verifier}.At(ctx, seq)
	if errors.Is(err, statelog.ErrRecordTampered) {
		return nil, false, nil
	}
	return body, held, err
}

// Removed is what the trim removed of the stream this log is now.
func (r restoredVectors) Removed(ctx context.Context) (uint64, error) {
	stats, err := r.log.log.Stats(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the vector log's ends: %w", err)
	}
	name := r.log.domain.Name()
	gone, err := readFloorsOf(ctx, r.fleet, []string{name}).removed(name, stats.CreatedAt, stats.LastSeq)
	return gone.Below, err
}

// Compared is what this node last compared its vectors under.
func (r restoredVectors) Compared(ctx context.Context) (store.VectorsCompared, error) {
	return r.db.VectorsCompared(ctx)
}

// SetCompared records it.
func (r restoredVectors) SetCompared(ctx context.Context, at store.VectorsCompared) error {
	return r.db.SetVectorsCompared(ctx, at)
}
