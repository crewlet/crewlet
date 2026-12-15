package coord

import (
	"context"
	"errors"
	"fmt"
)

// KeptHomes are what became of the kubernetes homes the fleet kept, one record
// per turn that left one (ADR-0204). A kept home is a claim holding its own
// record, so a deleted claim says nothing of why it went: whichever node
// deletes one writes why here first, and the conversation's next turn, on any
// node, reads it. In the positions register, which no clock ages: the
// maintenance sweep removes a record its age after its last write
// (internal/maintenance's KeptHomeJobs). Nothing writes one blind, so a writer
// that lost its race reads what the winner wrote before it judges again.
type KeptHomes interface {
	// KeptHome is turn's record, false where it left no home.
	KeptHome(ctx context.Context, turn string) (KeptHome, bool, error)
	// ListKeptHomes is every record, by turn.
	ListKeptHomes(ctx context.Context) ([]KeptHome, error)
	// CreateKeptHome writes h only where its turn has no record, and reports
	// whether it did.
	CreateKeptHome(ctx context.Context, h KeptHome) (bool, error)
	// UpdateKeptHome writes h over its turn's record at h.Version, reporting
	// whether that version still held. A version of zero never holds.
	UpdateKeptHome(ctx context.Context, h KeptHome) (bool, error)
	// DeleteKeptHome removes turn's record at a version, reporting whether
	// that version still held. A version of zero never holds.
	DeleteKeptHome(ctx context.Context, turn string, version uint64) (bool, error)
}

// KeptHome is why the home one turn left is not there for its next turn, as
// the node that let it go wrote it. Written at the keep as the loss of a home
// nobody let go, so a claim deleted outside the engine reads so.
type KeptHome struct {
	Turn string `json:"turn"`
	// Loss is the reason, a value of internal/executorkeep's BoxLoss.
	Loss string `json:"loss"`

	// Version is the store's version of the record as it was read, and
	// StoredAt the instant the register's leader stamped it. Neither is on
	// the wire, and a write's answer is told no instant.
	Version  uint64              `json:"-"`
	StoredAt Stored[InPositions] `json:"-"`
}

const (
	// KeptHomeClass is the key class the records are filed under.
	KeptHomeClass = "kept_home"
	// MaxKeptHomeTurnBytes bounds the turn a record names: several times any
	// turn id the engine mints.
	MaxKeptHomeTurnBytes = 256
	// MaxKeptHomeLossBytes bounds the reason: twice the longest one named.
	MaxKeptHomeLossBytes = 64
)

// KeptHomeKey is turn's key.
func KeptHomeKey(turn string) string { return DocumentKey(KeptHomeClass, turn) }

// KeptHomeTurn names the turn a key holds, false for any other key.
func KeptHomeTurn(key string) (string, bool) { return serverOf(KeptHomeClass, key) }

// Validate reports why a record cannot be kept.
func (h KeptHome) Validate() error {
	switch {
	case h.Turn == "":
		return errors.New("coord: a kept home's record names the turn that left it")
	case len(h.Turn) > MaxKeptHomeTurnBytes:
		return fmt.Errorf("coord: a kept home's record names a turn past %d bytes", MaxKeptHomeTurnBytes)
	case h.Loss == "" || len(h.Loss) > MaxKeptHomeLossBytes:
		return fmt.Errorf("coord: a kept home's record says why it went, in 1 to %d bytes", MaxKeptHomeLossBytes)
	}
	return nil
}
