package coord

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// StorageCount is how many bytes the company's files take, as one node last
// counted them from the rows that name them, never by listing the store: what
// a storage limit ([OperatorLimits.MaxStorageBytes]) is held to. The counting
// duty moves between data nodes, so the last count is the answer whoever
// wrote it.
type StorageCount struct {
	// Node is who counted.
	Node string `json:"node"`

	// Bytes is every object a required reference names, each once.
	Bytes int64 `json:"bytes"`

	// BackupBytes is each backup's size as its taker measured it, every
	// node's newest ([BackupPoint.Bytes]).
	BackupBytes int64 `json:"backup_bytes"`

	// CountedAt is when the rows were read, on the counting node's clock.
	CountedAt time.Time `json:"counted_at"`
}

// Validate refuses a count no reader could use.
func (c StorageCount) Validate() error {
	switch {
	case c.Node == "" || !plainWithin(c.Node, MaxNodeIDBytes):
		return fmt.Errorf("%w: it names no node of at most %d plain bytes", ErrInvalidStorageCount, MaxNodeIDBytes)
	case c.Bytes < 0 || c.BackupBytes < 0:
		return fmt.Errorf("%w: a byte count below zero", ErrInvalidStorageCount)
	case c.CountedAt.IsZero():
		return fmt.Errorf("%w: it needs when it was counted", ErrInvalidStorageCount)
	}
	return nil
}

// ErrInvalidStorageCount refuses a count [StorageCount.Validate] refuses.
var ErrInvalidStorageCount = errors.New("coord: the storage count was refused")

// StorageCounts is where the last storage count is kept. A read RAISES rather
// than answering none when the store cannot be read: no count and a count
// nobody could read are two facts.
type StorageCounts interface {
	// RecordStorageCount replaces the last count.
	RecordStorageCount(ctx context.Context, c StorageCount) error

	// StorageCount reads the last count, false where none was written.
	StorageCount(ctx context.Context) (StorageCount, bool, error)
}
