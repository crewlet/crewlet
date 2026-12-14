package coord

import (
	"context"
	"time"
)

// A STORED INSTANT IS ITS BUCKET'S CLOCK, never the writer's: coord/kv reads it
// off the stream message, which the bucket's stream leader stamps as it
// proposes the write (nats-server's commitSingleMsg), and every replica keeps.
// So it is judged only against that same bucket's clock read now ([StoreNow]),
// exact while one leader stamps and judges and off by two members' disagreement
// across a failover, ADR-0201's premise (ADR-0210). The bucket is the type
// parameter: a stamp of one bucket judged against another's clock, or a raw
// time.Time, does not compile.

// StoreBucket is a bucket whose leader's clock stamps what it holds: the type
// parameter of [Stored] and [StoreNow]. Only the types below satisfy it.
type StoreBucket interface{ storeClock() BucketClock }

// BucketClock names a bucket's clock to a backend ([StoreClocks]).
type BucketClock string

// The buckets a stamp is judged in. Claims and spends are judged inside a
// backend alone; the rest by callers, through [ReadStoreNow].
const (
	PositionsClock   BucketClock = "positions"
	MailboxesClock   BucketClock = "mailboxes"
	DeliveriesClock  BucketClock = "deliveries"
	ClaimsClock      BucketClock = "claims"
	SpendsClock      BucketClock = "spends"
	ChatReadsClock   BucketClock = "chat_reads"
	NodeStatusClock  BucketClock = "node_status"
	ApplyStatusClock BucketClock = "apply_status"
	RunsClock        BucketClock = "runs"
)

type (
	// InPositions is the positions register's clock: its key classes,
	// platform mail, issue reports and insight records among them.
	InPositions struct{}
	// InMailboxes is the mailbox registry's clock.
	InMailboxes struct{}
	// InDeliveries is the delivery memory's clock, the edge record's with it.
	InDeliveries struct{}
	// InClaims is the [Claims] registry's clock.
	InClaims struct{}
	// InSpends is the [SpendClaims] registry's clock.
	InSpends struct{}
	// InChatReads is the [ChatReads] bucket's clock.
	InChatReads struct{}
	// InNodeStatus is the node status bucket's clock: every node's status
	// rows ([NodeStatusRecords]).
	InNodeStatus struct{}
	// InApplyStatus is the apply status bucket's clock: every node's last
	// [NodeApply] ([Plane.Fleet]).
	InApplyStatus struct{}
	// InRuns is the sandbox runs bucket's clock: every run's record and
	// parts ([SandboxRuns]).
	InRuns struct{}
)

func (InPositions) storeClock() BucketClock   { return PositionsClock }
func (InMailboxes) storeClock() BucketClock   { return MailboxesClock }
func (InDeliveries) storeClock() BucketClock  { return DeliveriesClock }
func (InClaims) storeClock() BucketClock      { return ClaimsClock }
func (InSpends) storeClock() BucketClock      { return SpendsClock }
func (InChatReads) storeClock() BucketClock   { return ChatReadsClock }
func (InNodeStatus) storeClock() BucketClock  { return NodeStatusClock }
func (InApplyStatus) storeClock() BucketClock { return ApplyStatusClock }
func (InRuns) storeClock() BucketClock        { return RunsClock }

// StoreClocks reads a bucket's clock now: its stream leader's, on coord/kv.
// Callers read it through [ReadStoreNow], which keeps the reading typed.
type StoreClocks interface {
	StoreClock(ctx context.Context, bucket BucketClock) (time.Time, error)
}

// ReadStoreNow reads bucket B's clock now. A judge that reads a record and the
// clock in one pass reads the record FIRST: a clock read after the stamp can
// only make a judgment later, never earlier.
func ReadStoreNow[B StoreBucket](ctx context.Context, clocks StoreClocks) (StoreNow[B], error) {
	var b B
	at, err := clocks.StoreClock(ctx, b.storeClock())
	if err != nil {
		return StoreNow[B]{}, err
	}
	return StoreNowOn[B](at), nil
}

// Stored is an instant bucket B's leader stamped a record at. The zero Stored,
// a write's answer or a record nothing stamped, has stood for nothing.
//
// The empty [0]B makes each bucket's underlying type its own: with the instant
// alone, every instantiation would share one, and a conversion would move a
// stamp to another bucket's clock.
type Stored[B StoreBucket] struct {
	at time.Time
	_  [0]B
}

// StoreNow is bucket B's clock as one read found it. The zero StoreNow, a
// clock nothing read, lets no stamp stand. [0]B as in [Stored].
type StoreNow[B StoreBucket] struct {
	at time.Time
	_  [0]B
}

// StoredOn is the stamp t of bucket B: a DOOR, for a backend reading its
// entry's stamp, or a decoder resolving a copied-forward stamp to its
// revision's, under a `//coord:storeclock` marker.
func StoredOn[B StoreBucket](t time.Time) Stored[B] { return Stored[B]{at: t.UTC()} }

// StoreNowOn is bucket B's clock read as t: a DOOR, for a backend's reading
// ([StoreClocks]) under a `//coord:storeclock` marker.
func StoreNowOn[B StoreBucket](t time.Time) StoreNow[B] { return StoreNow[B]{at: t.UTC()} }

// StoodFor reports whether s has stood at least d by now. A zero s or now
// has not.
func (s Stored[B]) StoodFor(now StoreNow[B], d time.Duration) bool {
	return !s.at.IsZero() && !now.at.IsZero() && now.at.Sub(s.at) >= d
}

// Until is what is left of d after s by now, never negative: a wake's delay.
// All of d for a zero s or now, which have stood for nothing.
func (s Stored[B]) Until(now StoreNow[B], d time.Duration) time.Duration {
	if s.at.IsZero() || now.at.IsZero() {
		return d
	}
	return max(d-now.at.Sub(s.at), 0)
}

// Age is how long s has stood by now, never negative: a stamp past the clock
// read (a failover to a leader behind) has stood for nothing yet. Zero for a
// zero s or now, which have stood for nothing.
func (s Stored[B]) Age(now StoreNow[B]) time.Duration {
	if s.at.IsZero() || now.at.IsZero() {
		return 0
	}
	return max(now.at.Sub(s.at), 0)
}

// Before reports whether s was stamped before o: two stamps of one bucket,
// ordered by the stamps alone.
func (s Stored[B]) Before(o Stored[B]) bool { return s.at.Before(o.at) }

// Since is how long after o s was stamped: both on one bucket's clock, so the
// span is that clock's own. Zero where either is zero.
func (s Stored[B]) Since(o Stored[B]) time.Duration {
	if s.at.IsZero() || o.at.IsZero() {
		return 0
	}
	return s.at.Sub(o.at)
}

// IsZero reports the zero Stored, so a field tagged `omitzero` is omitted as a
// time.Time was.
func (s Stored[B]) IsZero() bool { return s.at.IsZero() }

// Equal reports whether s and o are one instant.
func (s Stored[B]) Equal(o Stored[B]) bool { return s.at.Equal(o.at) }

// Shown is s's instant for display, a log line, an encoding or an identifier,
// never judged against a clock but by ADR-0201's measure, whose subject is
// the store's clock against a node's.
func (s Stored[B]) Shown() time.Time { return s.at }

// String is s's instant, as time.Time prints it, for a log line or a message.
func (s Stored[B]) String() string { return s.at.String() }

// MarshalJSON is time.Time's, so a stored record keeps its bytes.
func (s Stored[B]) MarshalJSON() ([]byte, error) { return s.at.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC: a stamp a previous revision resolved.
func (s *Stored[B]) UnmarshalJSON(b []byte) error {
	if err := s.at.UnmarshalJSON(b); err != nil {
		return err
	}
	s.at = s.at.UTC()
	return nil
}

// IsZero reports a clock nothing read.
func (n StoreNow[B]) IsZero() bool { return n.at.IsZero() }

// String is n's instant, as time.Time prints it.
func (n StoreNow[B]) String() string { return n.at.String() }

// Shown is n's instant for display or a log line; never judged.
func (n StoreNow[B]) Shown() time.Time { return n.at }
