package coord

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// THE LIMITS WHATEVER RUNS THE ENGINE SET: one record for the whole company,
// written only through the operate grant (internal/api's operate.go) and read
// where each limit is enforced. The whole company agrees on it, since any node
// may take the write a limit refuses. Every write is at the version it read,
// so two operate calls racing never both win.

// OperatorLimits is the company's operator-set limits. A nil limit sets none.
type OperatorLimits struct {
	// MaxPeople is the most people the company holds: persons at every
	// stage and open invitations together.
	MaxPeople *int `json:"max_people,omitempty"`

	// MaxAgentSeats is the most agent seats the company document declares.
	MaxAgentSeats *int `json:"max_agent_seats,omitempty"`

	// MaxStorageBytes is the most bytes the company's files take in the
	// object store, counted from the rows that name them ([StorageCount]).
	MaxStorageBytes *int64 `json:"max_storage_bytes,omitempty"`

	// StorageCountsBackups counts the company's backups against
	// MaxStorageBytes too, as their takers measured them.
	StorageCountsBackups bool `json:"storage_counts_backups,omitempty"`

	// SetAt is when the limits were written.
	SetAt time.Time `json:"set_at"`

	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// MaxOperatorLimit bounds every limit: past a million people or seats the
// number is a unit mistake, never a company.
const MaxOperatorLimit = 1_000_000

// MaxStorageLimit bounds the storage limit: past a pebibyte the number is a
// unit mistake, never a company's files.
const MaxStorageLimit int64 = 1 << 50

// Validate refuses limits no company could be held to: a people limit below
// one (nobody could ever be invited, the company's own administrators
// included) and any limit past [MaxOperatorLimit].
func (l OperatorLimits) Validate() error {
	switch {
	case l.MaxPeople != nil && (*l.MaxPeople < 1 || *l.MaxPeople > MaxOperatorLimit):
		return fmt.Errorf("%w: max_people is %d, and it is 1 to %d", ErrInvalidOperatorLimits,
			*l.MaxPeople, MaxOperatorLimit)
	case l.MaxAgentSeats != nil && (*l.MaxAgentSeats < 0 || *l.MaxAgentSeats > MaxOperatorLimit):
		return fmt.Errorf("%w: max_agent_seats is %d, and it is 0 to %d", ErrInvalidOperatorLimits,
			*l.MaxAgentSeats, MaxOperatorLimit)
	case l.MaxStorageBytes != nil && (*l.MaxStorageBytes < 0 || *l.MaxStorageBytes > MaxStorageLimit):
		return fmt.Errorf("%w: max_storage_bytes is %d, and it is 0 to %d", ErrInvalidOperatorLimits,
			*l.MaxStorageBytes, MaxStorageLimit)
	case l.SetAt.IsZero():
		return fmt.Errorf("%w: they need when they were set", ErrInvalidOperatorLimits)
	}
	return nil
}

// ErrInvalidOperatorLimits refuses limits [OperatorLimits.Validate] refuses.
var ErrInvalidOperatorLimits = errors.New("coord: operator limits were refused")

// OperatorLimitsClass is the record's class in the positions register.
const OperatorLimitsClass = "operator_limits"

// operatorLimitsEntry is the one entry the class holds.
const operatorLimitsEntry = "company"

// OperatorLimitsKey is the record's key.
func OperatorLimitsKey() string { return OperatorLimitsEntryKey(operatorLimitsEntry) }

// OperatorLimitsEntryKey spells an entry's key in the class, whose one entry
// [OperatorLimitsKey] names.
func OperatorLimitsEntryKey(entry string) string { return DocumentKey(OperatorLimitsClass, entry) }

// OperatorLimitsEntryOf names the entry a key holds, false for any other key.
func OperatorLimitsEntryOf(key string) (string, bool) {
	entry, ok := serverOf(OperatorLimitsClass, key)
	return entry, ok && entry == operatorLimitsEntry
}

// OperatorLimitsRecords is the company's one record of operator limits.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "no limits set" and "could not read them" are two facts, and the first lets
// a write through that the second must not.
type OperatorLimitsRecords interface {
	// OperatorLimits reads the record, false where none was ever written.
	OperatorLimits(ctx context.Context) (OperatorLimits, bool, error)

	// SetOperatorLimits writes l at the version it was read at (0: none
	// written yet), and reports false, writing nothing, where another
	// write moved it first.
	SetOperatorLimits(ctx context.Context, l OperatorLimits) (OperatorLimits, bool, error)
}
