package coord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The series the company's usage totals are counted in (ADR-0189): the source,
// minted once with the estate, and the epoch, minted again only by a restore.

// UsageTotalsClass is the class's key class in the positions register.
const UsageTotalsClass = "usage_totals"

// The class's two entries.
const (
	UsageTotalsSourceEntry = "source"
	UsageTotalsEpochEntry  = "epoch"
)

// UsageTotalsEntryKey spells an entry's key in the class.
func UsageTotalsEntryKey(entry string) string { return DocumentKey(UsageTotalsClass, entry) }

// UsageTotalsEntryOf names the entry a key holds, false for any other key.
func UsageTotalsEntryOf(key string) (string, bool) {
	entry, ok := serverOf(UsageTotalsClass, key)
	return entry, ok && (entry == UsageTotalsSourceEntry || entry == UsageTotalsEpochEntry)
}

// MaxUsageTotalsSource and MaxUsageTotalsEpoch bound the two values: the
// lengths the operate surface's contract states for them.
const (
	MaxUsageTotalsSource = 253
	MaxUsageTotalsEpoch  = 63
)

// epochSpelled reports an epoch of 1 to [MaxUsageTotalsEpoch] letters, digits,
// dots, underscores and hyphens; a loop rather than a regexp compiled at init.
func epochSpelled(epoch string) bool {
	if epoch == "" || len(epoch) > MaxUsageTotalsEpoch {
		return false
	}
	for i := 0; i < len(epoch); i++ {
		switch c := epoch[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// UsageTotalsMark is one entry's value and when it was minted.
type UsageTotalsMark struct {
	Value    string    `json:"value"`
	MintedAt time.Time `json:"minted_at"`

	// Version is the store's version of the entry as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// UsageTotalsSeries is the series the totals are counted in.
type UsageTotalsSeries struct {
	Source UsageTotalsMark
	Epoch  UsageTotalsMark
}

// ErrInvalidUsageTotals refuses a source or an epoch the contract cannot
// carry, written or read.
var ErrInvalidUsageTotals = errors.New("coord: the usage totals series was refused")

// ValidateUsageTotalsMark holds one entry's value to its contract: a source
// of 1 to [MaxUsageTotalsSource] bytes, an epoch of 1 to [MaxUsageTotalsEpoch]
// of letters, digits, dots, underscores and hyphens, and a mint instant.
func ValidateUsageTotalsMark(entry string, m UsageTotalsMark) error {
	switch {
	case entry == UsageTotalsSourceEntry && (m.Value == "" || len(m.Value) > MaxUsageTotalsSource):
		return fmt.Errorf("%w: a source is 1 to %d bytes, and %q is %d", ErrInvalidUsageTotals,
			MaxUsageTotalsSource, m.Value, len(m.Value))
	case entry == UsageTotalsEpochEntry && !epochSpelled(m.Value):
		return fmt.Errorf("%w: an epoch is 1 to %d letters, digits, '.', '_' or '-', and %q is not",
			ErrInvalidUsageTotals, MaxUsageTotalsEpoch, m.Value)
	case entry != UsageTotalsSourceEntry && entry != UsageTotalsEpochEntry:
		return fmt.Errorf("%w: %q is no entry of the series", ErrInvalidUsageTotals, entry)
	case m.MintedAt.IsZero():
		return fmt.Errorf("%w: the %s needs when it was minted", ErrInvalidUsageTotals, entry)
	}
	return nil
}

// MintUsageTotalsSeries is a new series minted at `at`: a random UUID for the
// source and a version 7 UUID, time-ordered as a ULID is, for the epoch.
func MintUsageTotalsSeries(at time.Time) UsageTotalsSeries {
	at = at.UTC()
	return UsageTotalsSeries{
		Source: UsageTotalsMark{Value: uuid.NewString(), MintedAt: at},
		Epoch:  UsageTotalsMark{Value: uuid.Must(uuid.NewV7()).String(), MintedAt: at},
	}
}

// Validate holds both entries to [ValidateUsageTotalsMark].
func (s UsageTotalsSeries) Validate() error {
	return errors.Join(ValidateUsageTotalsMark(UsageTotalsSourceEntry, s.Source),
		ValidateUsageTotalsMark(UsageTotalsEpochEntry, s.Epoch))
}

// UsageTotalsRecords is the series the company's usage totals are counted in.
// A read that cannot reach the store raises rather than minting: a series made
// up here would read as a restart of the totals.
type UsageTotalsRecords interface {
	// AgreeUsageTotals records each entry of `proposed` that has none
	// recorded and answers what is recorded: nodes minting at once all
	// answer the values the store kept.
	AgreeUsageTotals(ctx context.Context, proposed UsageTotalsSeries) (UsageTotalsSeries, error)

	// RenewUsageTotalsEpoch replaces the epoch with `next`, the source
	// untouched, and answers the one it replaced (empty where none was):
	// a restore's, whose totals are older than any reported before it.
	RenewUsageTotalsEpoch(ctx context.Context, next UsageTotalsMark) (previous string, err error)
}
