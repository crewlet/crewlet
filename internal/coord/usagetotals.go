package coord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The series the company's usage totals are counted in (ADR-0190): the source,
// minted by the first read, and the epoch, which carries the largest totals any
// node has answered under it and is minted again only when the totals go back.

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

// The bounds the operate surface's contract states: a source's and an epoch's
// lengths, a meter name's, and how many meters an answer lists.
const (
	MaxUsageTotalsSource = 253
	MaxUsageTotalsEpoch  = 63
	MaxUsageMeterName    = 63
	MaxUsageMeters       = 32

	// MaxUsageAgents is the most agents an answer lists and the epoch keeps
	// the largest totals of: 4,096 hold the epoch's widest entry under
	// [MaxUsageTotalsBytes], each a 36-byte id and a total of up to 19 digits.
	MaxUsageAgents = 4096

	// MaxUsageAgentID is an agent id's length: a seat's derived UUID (ADR-0013).
	MaxUsageAgentID = 36

	// MaxUsageTotalsBytes bounds an entry of the series as stored: the epoch
	// at its widest, every meter and [MaxUsageAgents] agents at their longest
	// (TestEveryPositionsClassesWidestRecordFitsItsBound), under 256 KiB. Its read decides
	// the compare-and-set an answer waits on, and no boot reads it.
	MaxUsageTotalsBytes = 256 << 10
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

// UsageTotalsMark is one entry's value and when it was minted. The epoch's also
// carries its high-water mark: the largest totals answered under it, by meter,
// and the usage log position (generation, sequence) they were read at.
type UsageTotalsMark struct {
	Value      string           `json:"value"`
	MintedAt   time.Time        `json:"minted_at"`
	Totals     map[string]int64 `json:"totals,omitempty"`
	Generation uint32           `json:"generation,omitempty"`

	// Agents is the largest busy seconds answered under the epoch per agent,
	// by its seat's derived id (ADR-0204); at most [MaxUsageAgents].
	Agents map[string]int64 `json:"agents,omitempty"`

	Sequence uint64 `json:"sequence,omitempty"`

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
	case entry == UsageTotalsSourceEntry && (m.Totals != nil || m.Generation != 0 || m.Sequence != 0):
		return fmt.Errorf("%w: the source carries no totals", ErrInvalidUsageTotals)
	case len(m.Totals) > MaxUsageMeters:
		return fmt.Errorf("%w: %d meters, and an epoch holds at most %d", ErrInvalidUsageTotals, len(m.Totals),
			MaxUsageMeters)
	case entry == UsageTotalsSourceEntry && m.Agents != nil:
		return fmt.Errorf("%w: the source carries no agents", ErrInvalidUsageTotals)
	case len(m.Agents) > MaxUsageAgents:
		return fmt.Errorf("%w: %d agents, and an epoch holds at most %d", ErrInvalidUsageTotals, len(m.Agents),
			MaxUsageAgents)
	}
	for id, total := range m.Agents {
		if id == "" || len(id) > MaxUsageAgentID || total < 0 {
			return fmt.Errorf("%w: agent %q at %d; an agent is its seat's derived id, 1 to %d bytes, and "+
				"a total is not below zero", ErrInvalidUsageTotals, id, total, MaxUsageAgentID)
		}
	}
	for name, total := range m.Totals {
		if !UsageMeterNamed(name) || total < 0 {
			return fmt.Errorf("%w: meter %q at %d; a name is a lowercase letter then up to %d lowercase "+
				"letters, digits or '_', and a total is not below zero", ErrInvalidUsageTotals, name, total,
				MaxUsageMeterName-1)
		}
	}
	return nil
}

// UsageMeterNamed reports a meter name the contract admits:
// ^[a-z][a-z0-9_]{0,62}$.
func UsageMeterNamed(name string) bool {
	if name == "" || len(name) > MaxUsageMeterName || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		switch c := name[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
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

	// SetUsageTotalsEpoch writes the epoch entry (a raised mark, or a new
	// epoch over totals that went back) at next.Version, the version read,
	// and reports false, writing nothing, where another write moved it.
	SetUsageTotalsEpoch(ctx context.Context, next UsageTotalsMark) (UsageTotalsMark, bool, error)
}
