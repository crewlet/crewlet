// Package readaudit is WHO READ A UNIT'S REPOSITORY as the node that served
// the reads keeps them between flushes: every clone, fetch and download Gitlet
// served, and every server-side read the git reads answered, of a
// `visibility: unit` repository, folded per reader into ONE `code_fetched`
// record a flush (types.CodeFetched) — which the node's event store writes and
// its usage publisher derives into the day's repo_read record (internal/usage).
//
// # Off the read's path
//
// A read used to be published as it was answered: the fetch's response, and
// the git-lane slot a server-side read is answered in, waited for the broker's
// replicated, fsynced acknowledgement and the event store's commit behind it.
// While the event stream has no leader that is the client's five-second
// default a read, and sixty-four such reads hold every slot of a node's git
// lane, so the reads of every repository there — a company one's included —
// queue behind an audit nobody is waiting for. A refused publish lost its
// record for good. And every read was a message each replica of the event
// stream keeps for thirty days and a row the day's derivation scans again on
// every tick the day moves. The ledger is an internal/coalesce ledger, so a
// read is a fold under one lock, its record is published by a flush that
// holds up no read, and a refused record is published again by the next.
//
// # One record per reader per flush
//
// A record's key is everything a reader is and how it read: the company day,
// the repository, the principal kind and principal, the way (git or tool), a
// server-side read's or a download's kind (types.FetchedRaw,
// types.FetchedArchive: a download is its own record beside a fetch) and the
// seat it acted as. So a CI token fetching a repository every few seconds is
// a record a flush rather than a record a fetch, and a seat reading a file a
// line range at a time is one record of its reads of each kind. A record
// counts its reads and sums their bytes, names the repository as its newest
// read did, carries its first read's trace and is stamped with its newest
// read's instant — inside the day its key names, which keeps every read of
// the record inside that day.
//
// # What it costs an answer
//
// A read reaches its record at the next flush — within fifteen seconds, the
// usage domain's cadence — and the day's repo_read record at the usage
// publisher's tick after that. A process that dies loses the reads since its
// last flush and, during a broker outage, the refused records it still held
// (up to coalesce.MaxPending); its orderly stop flushes both once more, after
// Gitlet stops and before the usage publisher's own last flush, so a
// node stopped that way leaves its last reads in its last day.
//
// # Who owns the ledger
//
// The engine builds it once and stops it (internal/engine's codeReads and
// stopLedgers), not Gitlet: Gitlet is rebuilt at an apply, and a ledger built
// with it would drop the answered reads the old one had not flushed.
package readaudit

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coalesce"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("gitlet.readaudit")

// Read is one read handed to the ledger: its producer's types.CodeFetched
// (Reads 1), when it was answered, the company day that instant falls in, and
// the trace it was served under.
type Read struct {
	Fetched types.CodeFetched
	At      time.Time
	Day     string
	Trace   events.TraceContext
}

// key is one record's identity: everything a reader is and how it read.
type key struct {
	day, repo, principalKind, principal, via, readKind, seat string
}

// bucket is one key's reads since its last flush.
type bucket struct {
	// name is the repository as the newest read named it; last is that read's
	// instant.
	name string
	last time.Time
	// reads and bytes are the reads' count and the bytes they sent.
	reads, bytes int64
	// trace is the first read's.
	trace events.TraceContext
}

// Ledger is one node's reads of its `visibility: unit` repositories between
// flushes, published as one `code_fetched` record per key a flush every
// coalesce.FlushInterval. SAFE FOR CONCURRENT USE by every fetch and
// server-side read the node answers; nothing it does waits on the broker.
type Ledger struct {
	l *coalesce.Ledger[key, bucket]
}

// New is an empty ledger publishing through pub. A nil publisher (a node with
// no queue, which records no event of any kind) keeps and publishes nothing.
// mint is the instant of a record whose reads name none
// ([coalesce.Records.Mint]).
func New(pub coalesce.Publisher, mint func() fleettime.Started) *Ledger {
	return &Ledger{l: coalesce.New(pub, coalesce.Records[key, bucket]{
		Type: types.CodeFetched{}.EventType(),
		Seal: seal,
		Mint: mint,
		Held: func(held []*bucket) []any {
			var reads int64
			for _, b := range held {
				reads += b.reads
			}
			return []any{"reads", reads}
		},
		Lost:   "these reads are in no record, so who read each repository answers without them",
		Logger: log,
	})}
}

// Add files a read in its reader's record, holding the ledger's lock only for
// a fold and never waiting on the broker. A read counts its Reads, or one when
// that says none, as a call handed to the auxiliary-spend ledger does. Nil-safe.
func (l *Ledger) Add(r Read) {
	if l == nil {
		return
	}
	f := r.Fetched
	k := key{day: r.Day, repo: f.RepoID, principalKind: string(f.PrincipalKind), principal: f.Principal,
		via: string(f.Via), readKind: f.Kind, seat: f.Seat}
	l.l.Add(k, func(b *bucket, fresh bool) {
		if fresh {
			b.trace = r.Trace
		}
		b.reads += max(f.Reads, 1)
		b.bytes += max(f.Bytes, 0)
		if fresh || !r.At.Before(b.last) {
			b.name, b.last = f.RepoName, r.At
		}
	})
}

// seal cuts one key's bucket into its record.
func seal(k key, b *bucket) *events.Event {
	rec := types.CodeFetched{RepoID: k.repo, RepoName: b.name,
		PrincipalKind: types.CodeReaderKind(k.principalKind), Principal: k.principal, Seat: k.seat,
		Via: types.CodeFetchedVia(k.via), Kind: k.readKind, Reads: b.reads, Bytes: b.bytes}
	// THE ID AND THE INSTANT ARE FIXED HERE, ONCE: every retry of a refused
	// publish is the same event, which the store's (time, id) key collapses.
	ev := events.New(rec, b.trace)
	// THE NEWEST READ'S INSTANT, not the flush's: it is inside the key's day,
	// and it is the last read the readers' answer reports.
	if !b.last.IsZero() {
		ev.Timestamp = b.last.UTC()
	}
	// A SEAT'S READS ARE SOURCED TO THE SEAT, as all its events are; a
	// credential's to nobody, since the record's principal is its reader.
	if rec.PrincipalKind == types.CodeReaderAgent {
		ev.Source = rec.Seat
	}
	return ev
}

// Flush publishes every record now, and every one still waiting from a
// refused publish, oldest first. Nil-safe.
func (l *Ledger) Flush(ctx context.Context) {
	if l == nil {
		return
	}
	l.l.Flush(ctx)
}

// Run flushes on coalesce.FlushInterval until [Ledger.Stop]. A second Run while
// one is running does nothing. Nil-safe.
func (l *Ledger) Run(ctx context.Context) {
	if l == nil {
		return
	}
	l.l.Run(ctx)
}

// Stop ends the timer, waits for a flush in flight, and flushes once more on
// ctx, the stop's own budget. Its caller ORDERS it after Gitlet stops (no read
// is answered after it) and before the usage publisher's last flush and the
// stream's close. Nil-safe; a second Stop flushes what arrived since.
func (l *Ledger) Stop(ctx context.Context) {
	if l == nil {
		return
	}
	l.l.Stop(ctx)
}
