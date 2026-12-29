package coord

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// THE PLATFORM MAIL QUEUE (ADR-0189): one record per mail the engine hands to
// the operator's mail hook, from the moment it is queued until the hook takes
// or refuses it, or its deadline passes. Fleet-wide, because the node that
// queued a mail may be gone before the hook answers, and any node with the
// setting finishes it; an attempt is a compare-and-set on the record's
// version, so of the nodes that find one due, one sends. The mail itself is
// sealed under the fleet keyring (internal/platformmail), so the record holds
// no address or link in the clear. It lives in the positions register.

// PlatformMail is one queued mail.
type PlatformMail struct {
	// Key is the mail's idempotency key, the hook's dedupe key and the
	// record's entry.
	Key string `json:"key"`
	// Template is the hook template the mail renders, for logs and metrics.
	Template string `json:"template"`
	// Sealed is the mail sealed under the fleet keyring.
	Sealed string `json:"sealed"`
	// QueuedAt is the instant the register took the mail: written zero, read
	// as its first revision's stamp, and carried forward by every write
	// after (ADR-0210).
	QueuedAt Stored[InPositions] `json:"queued_at,omitzero"`
	// DeadlineAfter is how long after QueuedAt it stops being worth sending:
	// it is dropped then, sent or not.
	DeadlineAfter time.Duration `json:"deadline_after"`
	// NextAfter is how long after this revision's stamp a node may attempt
	// it: a claim writes the claim's hold, a failed attempt its backoff.
	NextAfter time.Duration `json:"next_after"`
	// StoredAt is the instant this revision was stamped; zero on a write's
	// answer. Not on the wire.
	StoredAt Stored[InPositions] `json:"-"`
	// Attempts is how many attempts were claimed, and Answer the hook's last
	// status code, 0 where it answered none.
	Attempts int `json:"attempts,omitempty"`
	Answer   int `json:"answer,omitempty"`
	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// MaxPlatformMailSealedBytes is the most a sealed mail may hold: the widest
// mail a template allows fits it (platformmail.TestTheWidestInvitationFitsItsRecord).
const MaxPlatformMailSealedBytes = 8 << 10

// MaxPlatformMailKeyBytes is the longest idempotency key the hook takes.
const MaxPlatformMailKeyBytes = 128

// The shapes a record's key and template are held to, compiled at first use
// for the insight records' reason.
var (
	platformMailKeyShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	})
	platformMailTemplateShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	})
)

// Validate refuses a record that is not the shape this file promises.
func (m PlatformMail) Validate() error {
	switch {
	case !platformMailKeyShape().MatchString(m.Key):
		return fmt.Errorf("coord: a platform mail's key must be 1 to %d characters of A-Z a-z 0-9 . _ : -",
			MaxPlatformMailKeyBytes)
	case !platformMailTemplateShape().MatchString(m.Template):
		return fmt.Errorf("coord: a platform mail's template must be a template name")
	case m.Sealed == "" || len(m.Sealed) > MaxPlatformMailSealedBytes:
		return fmt.Errorf("coord: a platform mail's sealed body must be 1 to %d bytes", MaxPlatformMailSealedBytes)
	case m.DeadlineAfter <= 0 || m.NextAfter < 0:
		return fmt.Errorf("coord: a platform mail needs a positive deadline and a next attempt no sooner than its write")
	case m.Attempts < 0:
		return fmt.Errorf("coord: a platform mail's attempts cannot be negative")
	case m.Answer != 0 && (m.Answer < 100 || m.Answer > 599):
		return fmt.Errorf("coord: a platform mail's answer %d is no HTTP status", m.Answer)
	}
	return nil
}

// ValidateQueued is [PlatformMail.Validate] for a mail being queued, whose
// QueuedAt only the register stamps.
func (m PlatformMail) ValidateQueued() error {
	if !m.QueuedAt.IsZero() {
		return fmt.Errorf("coord: a platform mail is queued with no queued instant: the register stamps it")
	}
	return m.Validate()
}

// ValidateUpdate is [PlatformMail.Validate] for a mail being rewritten, which
// carries forward the QueuedAt it was read with.
func (m PlatformMail) ValidateUpdate() error {
	if m.QueuedAt.IsZero() {
		return fmt.Errorf("coord: a platform mail is rewritten with the queued instant it was read with")
	}
	return m.Validate()
}

// Expired reports whether m's deadline has passed on the register's clock.
func (m PlatformMail) Expired(now StoreNow[InPositions]) bool {
	return m.QueuedAt.StoodFor(now, m.DeadlineAfter)
}

// Due reports whether a node may attempt m now, on the register's clock.
func (m PlatformMail) Due(now StoreNow[InPositions]) bool {
	return m.StoredAt.StoodFor(now, m.NextAfter)
}

// DueIn is how long until m falls due on the register's clock: its whole
// NextAfter where its stamp or the clock is missing.
func (m PlatformMail) DueIn(now StoreNow[InPositions]) time.Duration {
	return m.StoredAt.Until(now, m.NextAfter)
}

// PlatformMailClass is the key class of these records in the positions register.
const PlatformMailClass = "platform_mail"

// PlatformMailKey is the key of a mail's record.
func PlatformMailKey(key string) string { return DocumentKey(PlatformMailClass, key) }

// PlatformMailEntryOf recovers the idempotency key from a key of this class,
// reporting false for a key of another class or one this grammar did not write.
func PlatformMailEntryOf(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != PlatformMailClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// PlatformMails is the fleet's queue of platform mail.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "nothing queued" and "could not read" are two facts, and a sender that took
// the second for the first would leave mail waiting with nothing said.
type PlatformMails interface {
	// PlatformMail reads the mail queued under one key.
	PlatformMail(ctx context.Context, key string) (PlatformMail, bool, error)

	// ListPlatformMail returns every queued mail, ordered by key.
	ListPlatformMail(ctx context.Context) ([]PlatformMail, error)

	// CountPlatformMail counts the queued mail by what is stated beside it,
	// so a writer holding the queue to its bound moves a sealed body only
	// where the store had to read that mail by itself.
	CountPlatformMail(ctx context.Context) (int, error)

	// QueuePlatformMail writes m where its key holds no record, and reports
	// whether it did; where one is held, that one is handed back unchanged,
	// as the hook keeps the first mail of a key. m.QueuedAt is zero: the
	// register stamps it.
	QueuePlatformMail(ctx context.Context, m PlatformMail) (PlatformMail, bool, error)

	// UpdatePlatformMail writes m at m.Version, reporting whether that
	// version still held: of any number of nodes that read one version, one
	// claims its attempt, and a mail removed since is never written back.
	// m.QueuedAt is the one read, carried forward.
	UpdatePlatformMail(ctx context.Context, m PlatformMail) (PlatformMail, bool, error)

	// DeletePlatformMail removes m where it still holds at m.Version.
	DeletePlatformMail(ctx context.Context, m PlatformMail) (bool, error)
}
