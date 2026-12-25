package usage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The PUBLISHER: one per data node, publishing that node's own days and
// nothing else. A node without `data` runs none: its events are counted in the
// day of the data node that keeps them in custody (see the package doc).
//
// Not a duty. A data node's event log holds only what its own seats did and
// what it keeps in custody, so each data node alone can derive its day. The
// node in the subject makes N writers safe, and a node that leaves the fleet
// takes nothing with it: what it published stays for [History].

// A tick, every [FlushInterval], fingerprints today and yesterday (a turn that
// ended at 23:59:58 is written after midnight) and re-derives only a day whose
// fingerprint moved or a live turn segment overlaps ([PublisherDeps.Segments]),
// whose busy time grows with no row. Only an object whose content changed
// since this process last published it is published. A record carries the
// object's whole cumulative value, so a failed publish is repeated by the next
// tick.

// An older day whose kept rows changed. A day counts the rows this node KEEPS
// ([store.DB.UsageForDay]): counted on two nodes, a custody batch would be
// billed twice. A batch settled as kept makes rows count on the days they fall
// on, which may be days back after a partition that outlasted midnight. On an
// older day the settle leaves a mark in its own transaction
// ([store.DB.UsageRederive]): each tick derives every day from the oldest
// marked through the day before yesterday IN FULL, then clears the marks up to
// the newest it read, so a settle landing mid-pass is stamped above it and
// derived on the next tick. Spend counts in the day its charge named, and a
// mark carries the oldest such label, from which the pass starts when its cut
// is older than the instant marked ([Publisher.labelStart]).

// A day owed across a restart. A day this process could not settle, and the
// day the node stopped in (its tail is in no record), are held as ONE WATERMARK
// ([store.DB.UsageWatermark]): after each tick the start of yesterday, or of an
// older day still owed, written when it moves. A fresh process derives every
// day from it again, as far back as the floor below. The node's NEWEST ROW
// cannot stand in for it: the first custody batch or catch-up fire at boot
// makes that today.

// A day keeps the cut it was first given. A record names its day by label, cut
// into instants on the company's clock, which an apply can move. A day derived
// again keeps its first cut ([store.DB.PinUsageDay]): recut, a label replaced
// the record its old cut published while objects the new cut no longer reached
// kept theirs, so a row counted in two days or none. A day cut first abuts its
// neighbours' cuts and is clamped by any farther recorded cut, so every instant
// is in exactly one day ([Publisher.windowOf], [Publisher.dayAt]); around a
// clock move the label can run up to two off the local date, leaving a label
// with no instants (east) or a first day over two days long (west).

// Never below what the fleet holds. Inside the floor a day only GROWS, so a
// derivation SMALLER than the fleet's in any figure proves the event log lost
// rows the record counted (a restore beside a later-copied usage log, an empty
// start). Published, it would replace the day on every node with less. So
// EVERY publish is the derivation JOINED with what the fleet holds ([Applied],
// [Join]): per figure, the larger. A join cannot recover what was lost, so what the node
// does next counts in days of its own (life.go), and a figure published TOO HIGH is never
// lowered below it. A short derivation is said once per run as
// `usage_rederive_short` ([Publisher.noteShort]).

// Not before the applier has caught up. What the fleet holds is read off the
// rows this node's applier wrote, so NO day is derived until it has reached the
// end of the log since it started ([PublisherDeps.Caught]): right after a
// restore its rows are the copy's, and a short derivation joined with them
// would still replace the fleet's. Until then every day stays owed, which
// lowers the bound to today and yesterday.

// Never past the event log's floor. A day that STARTS before
// [store.EventHistory] under the fleet's earliest time is never derived again:
// its rows may be partly swept, and a short record would REPLACE the whole day
// every peer holds. The sweep counts back from that edge too, a day below; a
// floor on this node's fast clock would skip a day still owed. It keeps its
// last value; the tick says so once (`usage_rederive_past_floor`).
// The floor is exact except for a turn whose end states no tally, read off
// records reaching back to wherever it STARTED, which nothing bounds (a park
// lasts as long as its executor or a person's answer); the join holds every
// figure of it at the fleet's. The dispatch ledger keeps a fire for less
// ([PublisherDeps.FireHistory]), so a day older than IT is derived without its
// schedules, since a kept settle moves no schedule-day.

// A log that lost records lost days this node published into them, which its peers
// may never have applied. So a rise in this node's generation of the log, or in the
// fleet's highest (the positions register), or its own newest record gone from the
// log (ownlost.go), makes it publish every day its event log holds again, under
// operation ids that cannot collapse onto a copy from before the move. See
// republish.go.

// A refusal no retry changes is said once: a record larger than the log takes
// (`record_too_large`) or a log at its byte ceiling (`log_full`). Retried every
// tick, each would log the same warning on every node. So the object is logged
// ONCE, as `usage_publish_refused`, and skipped until its content changes. A
// full log is the LOG's property: the first append landing a subject NEW TO THE
// LOG proves room, and puts every object skipped for it back in line. Newness
// is asked of the replicated rows ([Applied]) before the append, never of this
// process's memory: after a restart every subject is unpublished, and each
// would reopen every skip and be refused, and said, again.

// One whose record on the log only a newer build reads (`deferred`), as after a rollback,
// is said once too, but its day stays owed: that build has to publish what this node did.

// What this process remembers: each object's last published derivation, last
// refusal and whether it was short, for every day the floor still lets it
// derive. An unchanged object costs no read of the fleet's rows. A fresh
// process remembers nothing and republishes a day whole, joined, which is
// harmless: the op id is the content's digest, so the broker's duplicate window
// collapses a repeat, and past it the apply replaces rows with the same rows.

// At the stop, [Publisher.Run] flushes once more on a context of its own (the
// loop's has ended), bounded by [FinalFlushBudget]: today and yesterday only.
// What an older day is owed stays in the marks and the watermark.

// Store is this node's records, as the publisher reads them. Satisfied by
// [store.DB].
type Store interface {
	UsageMark(ctx context.Context, w store.UsageWindow) (store.UsageMark, error)
	UsageForDay(ctx context.Context, w store.UsageWindow) (store.UsageDay, error)

	// UsageRederive and ClearUsageRederive are the marks kept custody
	// settles leave: the oldest day they changed, and a clear of every mark
	// up to the newest the publisher acted on.
	UsageRederive(ctx context.Context) (store.UsageRederive, bool, error)
	ClearUsageRederive(ctx context.Context, seq int64) (bool, error)

	// UsageWatermark and SetUsageWatermark are the oldest day this
	// publisher owes a derivation of on its own account, kept across a
	// restart: the boot derives every day from it again.
	UsageWatermark(ctx context.Context) (time.Time, bool, error)
	SetUsageWatermark(ctx context.Context, since time.Time) error

	// UsageRepublished and SetUsageRepublished are the usage log's
	// generation on every data node, and this node's copy of the estate, as
	// this publisher last republished every day under, kept across a restart
	// (republish.go).
	UsageRepublished(ctx context.Context) (store.UsageAnswered, bool, error)
	SetUsageRepublished(ctx context.Context, answered store.UsageAnswered) error

	// UsageOwed and SettleUsageOwed are the records this node keeps until they
	// are on the log again (putback.go).
	UsageOwed(ctx context.Context, after store.UsageOwed, limit int) ([]store.UsageOwed, error)
	SettleUsageOwed(ctx context.Context, records []store.UsageOwed) error

	// UsageFile, DecideUsageStarts, LowerUsageSince and RaiseUsageEdition are which usage days this
	// node's rows count in, and what says whether its file is an older copy (life.go).
	UsageFile(ctx context.Context) (store.UsageFile, error)
	DecideUsageStarts(ctx context.Context, life string) error
	LowerUsageSince(ctx context.Context, at time.Time) error
	RaiseUsageEdition(ctx context.Context, at time.Time) (int64, error)

	// UsageDayWindow, UsageDayContaining and PinUsageDay are the cut each
	// of this node's days was first given, which every later derivation of
	// the day keeps whatever the company's clock does since.
	UsageDayWindow(ctx context.Context, label string) (store.UsageWindow, bool, error)
	UsageDayContaining(ctx context.Context, t time.Time) (string, store.UsageWindow, bool, error)
	PinUsageDay(ctx context.Context, label string, w store.UsageWindow) (store.UsageWindow, error)
}

// FinalFlushBudget is how long the flush an orderly stop runs as
// [Publisher.Run] returns may take.
//
// THE STATE LOG'S OWN RESOLVE BUDGET ([statelog.DefaultResolveBudget]): the
// longest the log lets ONE write wait for this node's applier before it
// answers pending. The stop flushes before the logs come down
// (internal/engine's teardown), so the applier is running, and the flush is two
// fingerprints and the publish of whichever day moved: a healthy one needs a
// small fraction of the budget, and one that has not finished inside it is
// meeting a log no stop can wait out. A node whose applier had not caught up
// derives nothing ([PublisherDeps.Caught]) and keeps both days owed; the next
// start's watermark publishes them unless the event log's floor has passed.
const FinalFlushBudget = statelog.DefaultResolveBudget

// Segments is the turn segments a node runs: Running each tick, and Counted
// with those whose records its store now holds and the earliest instant a
// tick still derives, before which an ended segment counts on no day it reads.
type Segments interface {
	Running() []store.RunningSegment
	Counted(held []store.RunningSegment, endedBefore time.Time)
}

// Log is the domain's write authority, as the publisher uses it. Satisfied
// by [statelog.Publisher].
type Log interface {
	Publish(ctx context.Context, req statelog.Request) (statelog.Result, error)
}

// PublisherDeps is everything a publisher needs that it does not own.
type PublisherDeps struct {
	Store Store
	Log   Log

	// Records is the same log read by position, which says at a start whether it
	// still holds this node's newest record ([Publisher.checkOwn]). Required.
	Records Records

	// Estate is the replicated estate this node's applier writes the
	// domain's rows into, which the publisher reads what the fleet holds of
	// an object from before every publish ([Applied]) — the record it joins
	// its derivation with, and whether the subject is new to the log.
	Estate Estate

	// NodeID is this node's id, which the lives of its file are named after (life.go).
	NodeID string

	// Caught reports whether this node's applier of the usage log has
	// reached the end of the log since it started
	// ([statelog.Runner.Drained]). No day is derived until it has, today
	// and yesterday included: what a derivation is published as is its join
	// with the rows the applier wrote ([Applied], [Join]), and before it has
	// replayed the log those are whatever a restore brought back — older
	// than records this node published after the copy was taken. Required.
	Caught func() bool

	// Zone is the company's clock, read on every tick because a config
	// apply can move it. A day is cut on it.
	Zone func() *time.Location

	// Generations is the usage log's generation on every data node as the
	// engine last read the positions register — this node's own taken from
	// its runner, so its own reanchor is seen at once — and false before
	// any reading. Read on every tick: a rise past the generations this
	// publisher last answered makes it publish every day again
	// (republish.go). Required: without it every day this node published
	// into a tail the log lost stays stale on its peers for the life of the
	// history.
	Generations func() (Generations, bool)

	// Handle names a seat by its id from the organisation this node is
	// running, and false when it has none — a seat removed since, whose
	// day's own records are then the only name there is. Nil answers
	// false for every seat.
	Handle func(agentID string) (string, bool)

	// Segments is the turn segments this node runs, read once a tick and
	// counted as busy until the store holds their records (ADR-0202). Nil runs none.
	Segments Segments

	// Parked is the turns parked on runs whose seats this node holds, read
	// once a tick, each counted as working from its park (ADR-0207). Nil is none.
	Parked func() []store.RunningPark

	// Fleet is the fleet's time, which the tick cuts today on, as a budget
	// window is cut ([Publisher.today]). Required.
	Fleet fleettime.Clock

	// Now is this node's clock, which the live segments are counted to and
	// FireHistory is measured from, this node's own dispatch ledger's
	// horizon. The event log's floor is on Fleet ([Publisher.flush]). Nil is
	// [time.Now].
	Now func() time.Time

	// FireHistory is how long this node's dispatch ledger keeps a fire —
	// the maintenance sweep's retention for `scheduled_runs`
	// (maintenance.ScheduledRunRetention), which the engine hands in. A day
	// that starts before now − FireHistory is derived again without its
	// schedules: their fires may already be swept, and a schedule-day
	// derived from what is left would replace the whole one every peer
	// holds. Required: zero would say the ledger keeps nothing, which no
	// deployment's does.
	FireHistory time.Duration

	// Every is the cadence [Publisher.Run] ticks on. Zero is
	// [FlushInterval], which is what every production caller leaves it:
	// the cadence is the domain's decision, and a node publishing on
	// another would put its day behind the live meters it is read beside.
	// A test that must see a LIVE loop publish something written after
	// boot shortens it rather than waiting out fifteen seconds.
	Every time.Duration

	// Settled, when set, is told after each tick of [Publisher.Run] that
	// settled today and yesterday: what a test decides on, since a tick that
	// began after a change and settled has published it, while time having
	// passed says nothing on a stalled runner. Production leaves it nil.
	Settled func()

	Logger *slog.Logger
}

// Publisher is one node's usage publisher.
type Publisher struct {
	deps PublisherDeps

	// mu serialises ticks: the loop runs one, and a test or a shutdown
	// flush may run another.
	mu sync.Mutex

	// marks is the fingerprint each of the two days a tick fingerprints had
	// when it was last derived and every one of its objects was confirmed
	// published.
	marks map[string]dayMarks

	// held is the live segments this tick's derivations found recorded.
	held []store.RunningSegment

	// published is the digest of the derivation whose record this process
	// last published for each object — the derivation, not the record: what
	// went out is its join with the fleet's, which equals it on the ordinary
	// day — keyed by [objectKey], for every day the event log's floor still
	// lets it derive, so an unchanged derivation costs no read of the
	// fleet's rows. See the file's header.
	published map[string]publishedObject

	// refused is the content this process last saw refused for good for
	// each object, keyed as [Publisher.published] is: the object is skipped
	// while its digest is unchanged. See the file's header.
	refused map[string]refusal

	// short is every object, keyed as [Publisher.published] is, whose last
	// derivation came out SHORT of what the fleet holds of it — raised by
	// the join somewhere — so the line saying so is said when an object
	// becomes short rather than on every tick it stays so
	// ([Publisher.noteShort]).
	short map[string]bool

	// reopened is every day a landed publish put a full-log skip back in
	// line on: once the tick ends its fingerprint is forgotten and the
	// process's bound is lowered to it, so the next tick derives it again
	// whether it is still one of the two a tick fingerprints or not.
	reopened map[string]bool

	// since is the oldest instant this process still owes a derivation of
	// the day of, beside the store's marks: the watermark it read at boot,
	// a day a tick could not settle, a day a landed publish reopened —
	// each the START of a day as this node cuts it, which is what the
	// watermark is written as. Zero when there is none. What it names is
	// written to the store's watermark after every tick, so a restart owes
	// it too.
	since time.Time

	// ownChecked is whether this process looked for this node's newest record on the
	// log ([Publisher.checkOwn]), and ownGone that it was lost and the pass it owes
	// has not settled.
	ownChecked, ownGone bool

	// lives are the file's, oldest first, set once ownChecked is; edition is the one
	// the last derivation's records go out under, 0 before the first of them (life.go).
	lives   []store.UsageLife
	edition int64

	// caughtUp is whether the boot's read of the store's watermark has been
	// answered. Until it has, nothing writes the watermark either: written
	// over unread, the day it named would be gone.
	caughtUp bool

	// watermark is the value this process last wrote to — or read from —
	// the store's watermark, so a tick that would write the same writes
	// nothing. Zero when it has seen none.
	watermark time.Time

	// floorSaid is the range of days past the event log's floor this
	// process last said it would not derive, so a mark that stays put is
	// said once rather than every tick.
	floorSaid string

	// answered is the usage generations this publisher last published every
	// day under, as the store records them — nil when it never has — and
	// answeredRead whether the store has been asked yet. republishing is the
	// generations a pass in progress answers, nil when none is, and copied the
	// copy of the estate ([statelog.EstateInstance]) either is about. See
	// republish.go.
	answered     Generations
	answeredRead bool
	republishing Generations
	copied       string

	// putBackAt is the kept record the last tick stopped after, and left those it does
	// not try again: refused for good, by reason, or readable only by another build.
	// returned and found count, since the last line that said so, the records sent and
	// those the log already held. See putback.go.
	putBackAt       store.UsageOwed
	left            map[owedKey]statelog.Reason
	returned, found int

	// nudge wakes [Publisher.Run] before its next tick ([Publisher.Nudge]).
	nudge chan struct{}
}

// dayMarks is what one of a tick's two days read as when it last settled.
type dayMarks struct {
	// day is the whole day's fingerprint, nil where it has not settled, and earlier that
	// of each earlier life's part which has ([Publisher.deriveDay]).
	day     *store.UsageMark
	earlier map[string]store.UsageMark
}

// publishedObject is what this process last published for one object: the
// derivation's digest, and what the object counts toward its day's meters as
// published, joined with the fleet's ([Publisher.publishDay]).
type publishedObject struct {
	digest  string
	counted Meters
}

// refusal is one object's content the log refused, and why.
type refusal struct {
	opID   string
	reason statelog.Reason
}

// permanentRefusal reports the reason a publish was refused for good — one no
// retry of the same content changes — or false for every other failure, which
// the next tick retries. See the file's header for the two.
func permanentRefusal(err error) (statelog.Reason, bool) {
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) {
		return "", false
	}
	switch refused.Reason {
	case statelog.ReasonRecordTooLarge, statelog.ReasonLogFull:
		return refused.Reason, true
	}
	return "", false
}

// transient is what is left of a flush's failures once the permanent refusals
// are taken out — nil when there were only those. Each permanent refusal has
// already been logged by the publish that met it, and saying "re-derived on the
// next tick" about it would be untrue.
func transient(err error) error {
	if err == nil {
		return nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		if _, permanent := permanentRefusal(err); permanent {
			return nil
		}
		return err
	}
	var rest []error
	for _, one := range joined.Unwrap() {
		if left := transient(one); left != nil {
			rest = append(rest, left)
		}
	}
	return errors.Join(rest...)
}

// NewPublisher builds a node's publisher, refusing a dependency set that
// could not publish a correct record.
func NewPublisher(d PublisherDeps) (*Publisher, error) {
	switch {
	case d.Store == nil:
		return nil, fmt.Errorf("usage: a publisher needs this node's store")
	case d.Log == nil:
		return nil, fmt.Errorf("usage: a publisher needs the domain's write authority")
	case d.Records == nil:
		return nil, fmt.Errorf("usage: a publisher needs its log read by position, " +
			"which says whether a restore took what this node published")
	case d.Estate == nil:
		return nil, fmt.Errorf("usage: a publisher needs the replicated estate its " +
			"records are applied into — it is what says a subject is new to the log, " +
			"which is the one proof a full log has room again")
	case strings.TrimSpace(d.NodeID) == "":
		return nil, fmt.Errorf("usage: a publisher needs this node's id — it is " +
			"the node in every subject it derives a day for")
	case d.Caught == nil:
		return nil, fmt.Errorf("usage: a publisher needs to know whether this node's " +
			"usage applier has caught up with the log — every day it publishes is " +
			"joined with the rows it applied, which before then may be a restore's")
	case d.Zone == nil:
		return nil, fmt.Errorf("usage: a publisher needs the company's clock, " +
			"which is what a day is cut on")
	case d.Fleet.IsZero():
		return nil, fmt.Errorf("usage: a publisher needs the fleet's time (Fleet), " +
			"which today is cut at, as every budget window is")
	case d.Generations == nil:
		return nil, fmt.Errorf("usage: a publisher needs the usage log's generation " +
			"on every data node — a rise is a log restored from an older copy, " +
			"which lost what this node had published since")
	case d.Every < 0:
		return nil, fmt.Errorf("usage: a publisher's cadence of %v is negative; "+
			"leave it zero for %v", d.Every, FlushInterval)
	case d.FireHistory <= 0:
		return nil, fmt.Errorf("usage: a publisher needs how long this node's "+
			"dispatch ledger keeps a fire (got %v) — a day older than that is "+
			"derived again without the schedules it may already have swept", d.FireHistory)
	}
	if d.Every == 0 {
		d.Every = FlushInterval
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		// THE PACKAGE'S OWN LOGGER, never a discarding one — see [log].
		d.Logger = log
	}
	return &Publisher{deps: d, marks: map[string]dayMarks{},
		published: map[string]publishedObject{}, refused: map[string]refusal{},
		short: map[string]bool{}, reopened: map[string]bool{}, left: map[owedKey]statelog.Reason{},
		nudge: make(chan struct{}, 1)}, nil
}

// Nudge has [Publisher.Run] tick now rather than at its next interval: the
// engine calls it when this node's usage applier first drains after it starts
// — at boot, and after a reanchor of the usage log relaunches it — because no
// day is derived until then ([PublisherDeps.Caught]), and a pass over every day
// that a reanchor owes would otherwise wait out an interval for a
// precondition that had already ended (republish.go). It never blocks, and
// nudges that arrive before the loop wakes are one tick.
func (p *Publisher) Nudge() {
	select {
	case p.nudge <- struct{}{}:
	default:
	}
}

// Run flushes at once and then every [PublisherDeps.Every] — [FlushInterval]
// in production — until ctx ends, and then once more, so an orderly stop
// publishes what today and yesterday gained since the last tick.
//
// THE LAST FLUSH IS DETACHED from ctx, which has just ended, and bounded by
// [FinalFlushBudget] instead. Without it a node that stops and never starts
// again — the one case the next start cannot cover — takes up to a tick of its
// last day with it.
func (p *Publisher) Run(ctx context.Context) {
	ticker := time.NewTicker(p.deps.Every)
	defer ticker.Stop()
	for {
		settled, flushed := p.flush(ctx, false)
		if err := transient(flushed); err != nil && ctx.Err() == nil {
			p.deps.Logger.WarnContext(ctx, "usage_flush_failed", "err", err,
				"detail", "the day is re-derived and republished on the next tick")
		}
		if settled && p.deps.Settled != nil {
			p.deps.Settled()
		}
		select {
		case <-ctx.Done():
			p.finalFlush(ctx)
			return
		case <-ticker.C:
		case <-p.nudge:
		}
	}
}

// finalFlush is the stop's last tick. See [Run].
func (p *Publisher) finalFlush(ctx context.Context) {
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), FinalFlushBudget)
	defer cancel()
	_, flushed := p.flush(final, true)
	if err := transient(flushed); err != nil {
		p.deps.Logger.WarnContext(final, "usage_final_flush_failed", "err", err,
			"budget", FinalFlushBudget.String(),
			"detail", "what this node's day gained since its last tick is published "+
				"when it next starts, whose watermark names the day it stopped in; a "+
				"node that never starts again — or starts after the event log's read "+
				"floor has passed that day — leaves it unpublished")
	}
}

// Flush is one tick: re-derive what moved, publish what changed.
//
// It answers EVERY failure the tick met, joined — a permanent refusal among
// them, which [permanentRefusal] recognises and the tick has already logged.
func (p *Publisher) Flush(ctx context.Context) error {
	_, err := p.flush(ctx, false)
	return err
}

// flush is one tick, or — final — the stop's last: today and yesterday alone,
// with every older day the marks or the watermark owe left owed, reporting
// whether both of those settled. See the file's header.
func (p *Publisher) flush(ctx context.Context, final bool) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now, loc := p.deps.Now(), p.deps.Zone() //fleettime:local live segments and this node's dispatch ledger
	// THE EVENT LOG'S FLOOR, read ONCE a tick so every use of it agrees: on
	// the fleet's time at its earliest edge, the one the log's sweep counts
	// back from. See the file's header.
	floor := p.deps.Fleet.StartsAgedAt().Add(-store.EventHistory)
	var failed []error

	// WHAT A RESTART OWES, read once per process before anything that could
	// write over it.
	if !p.caughtUp && !final {
		since, ok, err := p.deps.Store.UsageWatermark(ctx)
		if err != nil {
			failed = append(failed, fmt.Errorf("usage: read the day this node last "+
				"owed a derivation of: %w", err))
		} else {
			p.caughtUp = true
			if ok {
				p.watermark = since
				p.lower(since)
			}
		}
	}

	// Read ONCE a tick, before the check below: a day is published only on a tick
	// that made it.
	caught := p.deps.Caught()

	// A LOG THAT LOST RECORDS, seen as a rise in its generation or as this node's
	// own newest record gone, before the bound below is read: the pass it
	// starts lowers that bound to the floor. See republish.go.
	if !final {
		if err := p.observeGenerations(ctx, caught, floor, loc); err != nil {
			failed = append(failed, err)
		}
	}

	// THE TWO DAYS A TICK FINGERPRINTS, each on the cut it was first given.
	// A tick that cannot say which instants they are derives nothing: cut
	// afresh, a day would count other instants than its record did.
	window, err := p.window(ctx, p.today(), loc)
	if err != nil {
		failed = append(failed, err)
		return false, errors.Join(failed...)
	}
	live := p.live(now)
	p.held = p.held[:0]

	// THE MARKS ARE READ BEFORE ANY DAY IS DERIVED, so a settle that lands
	// after the read is either in a derivation below or stamped above the
	// seq the clear compares against — never neither. On an error the tick
	// derives what it already knows of and clears nothing.
	var (
		mark   store.UsageRederive
		marked bool
		older  []period.Window
	)
	olderSettled := true
	if !final {
		var err error
		mark, marked, err = p.deps.Store.UsageRederive(ctx)
		if err != nil {
			failed = append(failed, fmt.Errorf("usage: read the re-derive marks: %w", err))
		}
		from := p.since
		if marked && (from.IsZero() || mark.Since.Before(from)) {
			from = mark.Since
		}
		// AND FROM THE OLDEST DAY THE MARKED ROWS WERE CHARGED IN, which can
		// be before the day they fall on: a row counts in its charge's day.
		// Unread, the marks stay for the next tick.
		if marked && mark.Label != "" {
			labelled, labelErr := p.labelStart(ctx, mark.Label, loc)
			if labelErr != nil {
				failed = append(failed, labelErr)
				olderSettled = false
			} else if from.IsZero() || labelled.Before(from) {
				from = labelled
			}
		}
		if older, err = p.olderDays(ctx, from, window[0], floor, loc); err != nil {
			failed = append(failed, err)
			olderSettled = false
		}
	}
	p.forget(floor, window, loc)

	// NOT BEFORE THE APPLIER HAS CAUGHT UP, today and yesterday included. A day is
	// joined with the rows the applier wrote ([Join]), and until it has replayed the
	// log those can be a restore's, older than what this node published since: joined
	// with them, a derivation from a restored event log would fall short of the
	// fleet's record and replace it. Every day stays owed: an older one by the bound,
	// the marks and the watermark, a window day as one this tick could not settle,
	// which lowers the bound below, or a node catching up across a midnight loses it.
	// NOR BEFORE THIS NODE'S OWN NEWEST RECORD WAS LOOKED FOR ([Publisher.checkOwn]).
	caught = caught && p.ownChecked
	if caught {
		if err := p.lowerSince(ctx, now); err != nil {
			failed = append(failed, err)
			caught = false
		}
	}
	if len(older) > 0 && !caught {
		older, olderSettled = nil, false
	}
	for _, day := range older {
		// IN FULL, with no fingerprint: nothing in this process saw the day move.
		settled, err := p.deriveDay(ctx, day, now, live, nil)
		failed = append(failed, err)
		olderSettled = olderSettled && settled
	}
	var unsettled []period.Window
	for _, day := range window {
		if !caught {
			unsettled = append(unsettled, day)
			continue
		}
		settled, err := p.flushDay(ctx, day, now, live)
		failed = append(failed, err)
		if !settled {
			unsettled = append(unsettled, day)
		}
	}

	if p.deps.Segments != nil {
		p.deps.Segments.Counted(p.held, window[0].Start)
	}
	if !final && olderSettled {
		// EVERY OLDER DAY THIS PROCESS OWED IS PUBLISHED.
		p.since = time.Time{}
	}
	// A DAY THIS TICK COULD NOT SETTLE is derived again however far the
	// window has moved by the next tick — yesterday's unresolved last change
	// is otherwise out of sight at the next midnight.
	for _, day := range unsettled {
		p.lower(day.Start)
	}
	// A DAY A LANDED PUBLISH REOPENED is derived again however far the
	// window has moved by the next tick: the objects it put back in line
	// were skipped as settled on this one. Its fingerprint is forgotten, so
	// a window day is derived again next tick, and the process's bound is
	// lowered to it, so a day the window leaves at midnight — yesterday,
	// reopened on the last tick before it — is derived as an older day
	// rather than out of sight with its skips already gone from `refused`.
	// A day whose cut cannot be read stays reopened for the next tick.
	for label := range p.reopened {
		delete(p.marks, label)
		natural, err := period.Parse(period.Day, label, loc)
		if err != nil {
			delete(p.reopened, label)
			continue
		}
		day, ok, err := p.windowOf(ctx, natural)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		delete(p.reopened, label)
		if ok {
			p.lower(day.Start)
		}
	}
	// WHAT THIS PROCESS STILL OWES IS WRITTEN DOWN before any mark is
	// cleared, so no crash between the two leaves a day owed by neither.
	watermarked := true
	if p.caughtUp {
		if err := p.keepWatermark(ctx, window[0]); err != nil {
			failed = append(failed, err)
			watermarked = false
		}
	}
	// A PASS OVER EVERY DAY IS ANSWERED once every day this tick derived
	// settled and what the process still owes is written down, so a crash
	// before then answers the same move again on the next start.
	if !final && caught && olderSettled && len(unsettled) == 0 && watermarked {
		if err := p.settleRepublish(ctx); err != nil {
			failed = append(failed, err)
		}
	}
	// THE MARKS ARE CLEARED once every day this tick derived settled — the
	// older ones the marks asked for, and the two a tick fingerprints, which
	// a settle that lands on them moves — up to the newest seq this tick
	// read. A settle since then is stamped above it, and the clear leaves
	// its mark.
	if marked && olderSettled && len(unsettled) == 0 && watermarked {
		if _, err := p.deps.Store.ClearUsageRederive(ctx, mark.Seq); err != nil {
			failed = append(failed, fmt.Errorf("usage: clear the re-derive marks: %w", err))
		}
	}
	// LAST, on what the tick has left: what the log lost of any node's days.
	if !final && caught {
		if err := p.putBack(ctx); err != nil {
			failed = append(failed, err)
		}
	}
	return caught && len(unsettled) == 0, errors.Join(failed...)
}

// keepWatermark writes the store's watermark if it moved: the start of
// yesterday, or of an older day this process still owes — already a day's
// start as this node cuts it (see [Publisher.since]).
func (p *Publisher) keepWatermark(ctx context.Context, yesterday period.Window) error {
	want := yesterday.Start
	if !p.since.IsZero() && p.since.Before(want) {
		want = p.since
	}
	if want.Equal(p.watermark) {
		return nil
	}
	if err := p.deps.Store.SetUsageWatermark(ctx, want); err != nil {
		return fmt.Errorf("usage: write the day this node owes a derivation from: %w", err)
	}
	p.watermark = want
	return nil
}

// today is the instant the tick finds today at: the one a budget window is cut
// at (coord.CutAt), so the day a node publishes as today is the budget's day.
// An instant, not coord.WindowsAt's day: [Publisher.dayAt] finds the RECORDED
// cut holding it, which after a zone move need not be that day's label.
func (p *Publisher) today() time.Time { return coord.CutAt(p.deps.Fleet) }

// window is the two days a tick fingerprints — yesterday and today — each as
// this node cuts it, today the one holding now.
func (p *Publisher) window(ctx context.Context, now time.Time, loc *time.Location) (
	[]period.Window, error) {

	today, err := p.dayAt(ctx, now, loc)
	if err != nil {
		return nil, err
	}
	yesterday, err := p.step(ctx, today, -1)
	if err != nil {
		return nil, err
	}
	return []period.Window{yesterday, today}, nil
}

// dayAt is the day this node cuts t into: the recorded cut that holds it, or —
// where none does — the first cut of the label next to it that does, cut and
// recorded by [Publisher.windowOf].
//
// THAT LABEL NEED NOT BE t's DATE ON THE COMPANY'S CLOCK. A recorded label
// keeps its first instants, so after a move WEST t's own label can be one whose
// cut already ENDED before t, and after a move EAST one whose cut STARTS after
// t. So the walk steps from t's own label toward t until a cut holds it: one
// ahead of the local date after a move west, one behind after a move east, two
// for a move over a day. A label the clock left EMPTY is stepped past the same
// way. No zone is two days from another, so three steps reach it.
func (p *Publisher) dayAt(ctx context.Context, t time.Time, loc *time.Location) (period.Window, error) {
	label, w, ok, err := p.deps.Store.UsageDayContaining(ctx, t)
	if err != nil {
		return period.Window{}, fmt.Errorf("usage: read the day this node cut %s into: %w",
			t.UTC().Format(time.RFC3339), err)
	}
	if ok {
		return period.Window{Period: period.Day, Label: label,
			Start: w.Start.In(loc), End: w.End.In(loc)}, nil
	}
	day, ok, err := p.windowOf(ctx, period.At(period.Day, t, loc))
	if err != nil {
		return period.Window{}, err
	}
	for range 3 {
		if ok && day.Contains(t) {
			return day, nil
		}
		n := 1
		if t.Before(day.Start) {
			n = -1
		}
		if day, err = p.step(ctx, day, n); err != nil {
			return period.Window{}, err
		}
		ok = true
	}
	if day.Contains(t) {
		return day, nil
	}
	// ONLY A CLOCK MOVED BY MORE THAN A DAY leaves an instant outside every
	// cut it abuts, and no day of this node's can count it.
	return period.Window{}, fmt.Errorf("usage: no day this node cuts holds %s — the "+
		"company's clock moved by more than a day across it",
		t.UTC().Format(time.RFC3339))
}

// step is the day n days from `day` as this node cuts it — n is ±1 — passing
// over a day the company's clock left empty.
func (p *Publisher) step(ctx context.Context, day period.Window, n int) (period.Window, error) {
	natural := day
	// AT MOST TWO EMPTY DAYS IN A ROW: an empty one is a clock moved by a
	// day or more, and no zone is two days from another.
	for range 3 {
		natural = natural.Shift(n)
		next, ok, err := p.windowOf(ctx, natural)
		if err != nil {
			return period.Window{}, err
		}
		if ok {
			return next, nil
		}
	}
	return period.Window{}, fmt.Errorf("usage: the days either side of %s are all empty", day.Label)
}

// windowOf is the window this node cuts the day `natural` names on, and false
// for a day it cuts EMPTY (so a caller can tell which side an instant lies).
// THE FIRST CUT WINS ([store.DB.PinUsageDay]): a recorded label keeps its
// first instants, or a day derived after a clock move would replace its old
// record while objects the new cut no longer reaches kept theirs. A label cut
// for the FIRST time ABUTS its neighbours' recorded cuts, so the day a clock
// moved on is longer or shorter by the move, and is CLAMPED by a farther
// recorded cut reaching into it, or its rows would count in both days. A
// farther cut ending before this day starts (an outage) is left alone, or it
// would swallow the uncut day between. A day left with no instants is
// answered false rather than recorded.
func (p *Publisher) windowOf(ctx context.Context, natural period.Window) (period.Window, bool, error) {
	loc := natural.Start.Location()
	as := func(w store.UsageWindow) period.Window {
		return period.Window{Period: period.Day, Label: natural.Label,
			Start: w.Start.In(loc), End: w.End.In(loc)}
	}
	read := func(label string) (store.UsageWindow, bool, error) {
		w, ok, err := p.deps.Store.UsageDayWindow(ctx, label)
		if err != nil {
			return store.UsageWindow{}, false, fmt.Errorf("usage: read the cut of %s: %w", label, err)
		}
		return w, ok, nil
	}
	pinned, ok, err := read(natural.Label)
	if err != nil || ok {
		return as(pinned), ok, err
	}
	cut := store.UsageWindow{Start: natural.Start, End: natural.End}
	// THE NEAREST RECORDED CUT EACH SIDE, as far as [Publisher.step] passes
	// empty days: no zone is two days from another.
	for k := 1; k <= 3; k++ {
		prev, recorded, readErr := read(natural.Shift(-k).Label)
		if readErr != nil {
			return period.Window{}, false, readErr
		}
		if !recorded {
			continue
		}
		if k == 1 || prev.End.After(cut.Start) {
			cut.Start = prev.End
		}
		break
	}
	for k := 1; k <= 3; k++ {
		next, recorded, readErr := read(natural.Shift(k).Label)
		if readErr != nil {
			return period.Window{}, false, readErr
		}
		if !recorded {
			continue
		}
		if k == 1 || next.Start.Before(cut.End) {
			cut.End = next.Start
		}
		break
	}
	if !cut.Start.Before(cut.End) {
		return as(cut), false, nil
	}
	if pinned, err = p.deps.Store.PinUsageDay(ctx, natural.Label, cut); err != nil {
		return period.Window{}, false, fmt.Errorf("usage: record the cut of %s: %w", natural.Label, err)
	}
	return as(pinned), true, nil
}

// forget drops what this process remembers of days it will never derive
// again: a fingerprint outside the two a tick takes, and an object's last
// publish and refusal on a day past the event log's floor, the tick's own.
func (p *Publisher) forget(floor time.Time, window []period.Window, loc *time.Location) {
	for day := range p.marks {
		if day != window[0].Label && day != window[1].Label {
			delete(p.marks, day)
		}
	}
	past := func(key string) bool {
		day, err := period.Parse(period.Day, dayOf(key), loc)
		return err != nil || day.Start.Before(floor)
	}
	for key := range p.published {
		if past(key) {
			delete(p.published, key)
		}
	}
	for key := range p.refused {
		if past(key) {
			delete(p.refused, key)
		}
	}
	for key := range p.short {
		if past(key) {
			delete(p.short, key)
		}
	}
}

// labelStart is the first instant of the day `label` names as this node cuts
// it, or of its natural day where that cut holds no instants: from there
// [Publisher.olderDays] walks on to the next day that holds some.
func (p *Publisher) labelStart(ctx context.Context, label string, loc *time.Location) (time.Time, error) {
	natural, err := period.Parse(period.Day, label, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("usage: a re-derive mark names day %q, which is no "+
			"company day: %w", label, err)
	}
	day, ok, err := p.windowOf(ctx, natural)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		return natural.Start, nil
	}
	return day.Start, nil
}

// lower moves the process's own bound back to t if t is older.
func (p *Publisher) lower(t time.Time) {
	if p.since.IsZero() || t.Before(p.since) {
		p.since = t
	}
}

// olderDays is every day from the one `from` falls in through the day before
// yesterday that is not past the event log's floor, the tick's own — see the
// file's header — each as this node cuts it, saying once which days the floor
// kept it from.
func (p *Publisher) olderDays(ctx context.Context, from time.Time, yesterday period.Window,
	floor time.Time, loc *time.Location) ([]period.Window, error) {

	if from.IsZero() || !from.Before(yesterday.Start) {
		return nil, nil
	}
	var (
		kept period.Window
		err  error
	)
	if !from.Before(floor) {
		if kept, err = p.dayAt(ctx, from, loc); err != nil {
			return nil, err
		}
	}
	if from.Before(floor) || kept.Start.Before(floor) {
		// THE FIRST DAY THAT STARTS AT OR AFTER THE FLOOR, found by the
		// calendar rather than by walking from a mark that may be years
		// back on a clock nobody trusted — and never by cutting the days
		// before it, which nothing will derive.
		first := period.At(period.Day, from, loc).Label
		if kept, err = p.floorDay(ctx, floor, loc); err != nil {
			return nil, err
		}
		through := kept.Shift(-1).Label
		said := first + ".." + through
		if p.floorSaid != said {
			p.floorSaid = said
			p.deps.Logger.WarnContext(ctx, "usage_rederive_past_floor",
				"from", first, "through", through,
				"history", store.EventHistory.String(),
				"detail", "days this node owes a derivation of — a custody settle "+
					"changed them, or the node stopped in them and was down since — "+
					"are older than the event log is read back; they keep the value "+
					"last published, because their rows may already be swept and a "+
					"derivation of what is left would replace each whole day on "+
					"every node with less")
		}
	}
	var out []period.Window
	// BY LABEL, which a day's cut cannot move: the labels sort as their
	// dates do.
	for day := kept; day.Label < yesterday.Label; {
		out = append(out, day)
		if day, err = p.step(ctx, day, 1); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// usageWindow is a day as the store's reads take it.
func usageWindow(day period.Window, live *store.UsageLive) store.UsageWindow {
	return store.UsageWindow{Start: day.Start, End: day.End, Label: day.Label, Live: live}
}

// live is the turn segments this node runs at now, nil for none.
func (p *Publisher) live(now time.Time) *store.UsageLive {
	var live store.UsageLive
	if p.deps.Segments != nil {
		live.Running = p.deps.Segments.Running()
	}
	if p.deps.Parked != nil {
		live.Parked = p.deps.Parked()
	}
	if len(live.Running) == 0 && len(live.Parked) == 0 {
		return nil
	}
	live.Now = now
	return &live
}

// runsIn reports whether a live segment overlaps day, whose busy time then
// moves with no row of the day saying so.
func runsIn(live *store.UsageLive, day period.Window) bool {
	if live == nil {
		return false
	}
	for _, r := range live.Running {
		from := r.StartedAt
		if r.Park != nil && r.Park.Since.Before(from) {
			from = r.Park.Since
		}
		if from.Before(day.End) && (r.EndedAt.IsZero() || r.EndedAt.After(day.Start)) {
			return true
		}
	}
	for _, r := range live.Parked {
		if r.Park.Since.Before(day.End) && r.Until.After(day.Start) {
			return true
		}
	}
	return false
}

// flushDay re-derives one day of the two a tick fingerprints if it moved, and
// publishes each object that changed — reporting whether the day settled.
func (p *Publisher) flushDay(ctx context.Context, day period.Window, now time.Time, live *store.UsageLive) (bool, error) {
	w := usageWindow(day, live)
	mark, err := p.deps.Store.UsageMark(ctx, w)
	if err != nil {
		return false, fmt.Errorf("usage: fingerprint %s: %w", day.Label, err)
	}
	seen := p.marks[day.Label]
	if seen.day != nil && *seen.day == mark && !runsIn(live, day) {
		return true, nil
	}
	if seen.earlier == nil {
		seen.earlier = map[string]store.UsageMark{}
	}
	settled, err := p.deriveDay(ctx, day, now, live, seen.earlier)
	seen.day = nil
	if settled {
		// EVERY OBJECT LANDED, OR WAS REFUSED FOR GOOD AND SAID SO: the
		// mark is kept, so an unchanged day costs the next tick two counts.
		seen.day = &mark
	}
	p.marks[day.Label] = seen
	// OTHERWISE THE MARK IS NOT KEPT, so the next tick derives this day
	// again and retries whatever did not land. An object that did land is
	// remembered by its digest and is not sent twice.
	return settled, err
}

// publishDay publishes each object of one life's derived day whose derivation
// changed, joined with what the fleet holds of it ([Publisher.publish]),
// reporting whether every one settled — landed, unchanged, or refused for good
// and said.
func (p *Publisher) publishDay(ctx context.Context, life, day string, derived store.UsageDay) (bool, error) {

	records, err := p.Records(life, day, derived)
	if err != nil {
		return false, err
	}
	uncapped := map[string]int64{}
	for _, s := range derived.Seats {
		for _, t := range s.Tools {
			uncapped[s.AgentID] += t.Calls
		}
	}
	var (
		failed []error
		meters Meters
	)
	settled := true
	derivedObjects := map[Subject]bool{}
	for _, rec := range records {
		sent, counted, publishErr := p.publish(ctx, day, rec, uncapped[rec.Subject.Seat])
		failed = append(failed, publishErr)
		settled = settled && sent
		meters = meters.plus(counted)
		derivedObjects[rec.Subject] = true
	}
	// THE DAY'S METERS ARE ITS OBJECTS AS PUBLISHED, each joined with the
	// fleet's, plus every seat and person the fleet holds of the day that this
	// derivation lost whole (an emptied store); the meters' own join keeps the
	// larger of that and the fleet's.
	held, heldErr := heldCounts(ctx, p.deps.Estate, life, day)
	if heldErr != nil {
		return false, errors.Join(append(failed, heldErr)...)
	}
	for subject, counted := range held {
		if !derivedObjects[subject] {
			meters = meters.plus(counted)
		}
	}
	if !meters.zero() {
		sent, _, err := p.publish(ctx, day, Record{
			RecordEnvelope: RecordEnvelope{
				Subject: Subject{Kind: KindMeters, Node: life, Day: day},
				Writer:  p.deps.NodeID,
			},
			Meters: &meters,
		}, 0)
		failed = append(failed, err)
		settled = settled && sent
	}
	return settled, errors.Join(failed...)
}

// Records turns one derived day into the records of life's day, in subject
// order.
//
// DETERMINISTIC, which is the property everything above leans on: an
// unchanged day yields byte-identical records, so its digest is unchanged and
// nothing is published.
func (p *Publisher) Records(life, day string, d store.UsageDay) ([]Record, error) {
	var out []Record
	for _, s := range d.Seats {
		rec := Record{
			RecordEnvelope: RecordEnvelope{
				Subject: Subject{Kind: KindSeat, Node: life, Day: day, Seat: s.AgentID},
				Writer:  p.deps.NodeID,
			},
			Handle: s.Handle,
			Role:   s.Role,
			Turns: &Turns{
				Count: s.Turns.Count, Failed: s.Turns.Failed,
				Reviewed: s.Turns.Reviewed, FirstPass: s.Turns.FirstPass,
				SentBack: s.Turns.SentBack, LastEndedAt: s.Turns.LastEndedAt,
			},
			// NONE FOR A DAY WITH NO CHANGE OR REVIEW, so such a day stays
			// the base format every build reads.
			Code: codeDayOf(CodeDay{ChangesOpened: s.Code.ChangesOpened, ReviewsGiven: s.Code.ReviewsGiven,
				FindingsReceived: s.Code.FindingsReceived, ChecksFailed: s.Code.ChecksFailed,
				Ejections: s.Code.Ejections}),
		}
		if p.deps.Handle != nil {
			// THE ORGANISATION NAMES A SEAT IT STILL HOLDS, which is
			// the name every reader resolves a handle filter against;
			// the day's own records are the fallback for a seat that
			// has since left it.
			if handle, ok := p.deps.Handle(s.AgentID); ok && handle != "" {
				rec.Handle = handle
			}
		}
		for _, d := range s.Turns.Durations {
			rec.Turns.Durations.Add(d)
		}
		// ONLY A DAY BUSY OR WITH TURNS CARRIES IT: one with neither stays
		// the format every build reads.
		if s.Turns.Count > 0 || s.Turns.Busy > 0 {
			busyMS := s.Turns.Busy.Milliseconds()
			rec.Turns.BusyMS = &busyMS
		}
		if s.Turns.Working > 0 {
			workingMS := s.Turns.Working.Milliseconds()
			rec.Turns.WorkingMS = &workingMS
		}
		for _, t := range s.Tokens {
			rec.Tokens = append(rec.Tokens, Tokens{
				Phase: t.Phase, Worker: t.Worker, Model: t.Model,
				ProviderKey: t.ProviderKey, Input: t.Input, Output: t.Output,
				CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Total: t.Total,
				Calls: t.Calls, Gapped: t.Gapped,
			})
		}
		reads := make([]Read, 0, len(s.Reads))
		for _, r := range s.Reads {
			reads = append(reads, Read{PageID: r.PageID, Backend: r.Backend, Via: r.Via,
				Count: r.Count, LastAt: r.LastAt, LastTurnID: r.LastTurnID,
				LastWorkKey: r.LastWorkKey, LastQuery: r.LastQuery})
		}
		rec.Reads, rec.ReadsElided = capReads(reads)
		tools := make([]ToolCalls, 0, len(s.Tools))
		for _, t := range s.Tools {
			tools = append(tools, ToolCalls{Server: t.Server, Tool: t.Tool, Calls: t.Calls,
				Failed: t.Failed, Unavailable: t.Unavailable, Refused: t.Refused,
				TotalMS: t.TotalMS, LastAt: t.LastAt})
		}
		rec.Tools, rec.ToolsElided = capTools(tools)
		ledger := make([]LedgerRow, 0, len(s.Turns.Ledger))
		for _, l := range s.Turns.Ledger {
			t := l.Tokens
			ledger = append(ledger, LedgerRow{Wake: l.Wake, Disposition: types.WakeDisposition(l.Disposition),
				Outcome: l.Outcome, Turns: l.Turns,
				Input: int64(t.Input), Output: int64(t.Output), CacheRead: int64(t.CacheRead),
				CacheWrite: int64(t.CacheWrite), Gapped: int64(t.Gapped)})
		}
		rec.Ledger, rec.LedgerElided = capLedger(ledger)
		rec.LedgerUntallied = s.Turns.Untallied
		refusals := make([]RefusalRow, 0, len(s.Turns.Refusals))
		for _, f := range s.Turns.Refusals {
			refusals = append(refusals, RefusalRow{Server: f.Server, Tool: f.Tool, Class: f.Class,
				Calls: int64(f.Calls)})
		}
		rec.Refusals, rec.RefusalsElided = capRefusals(refusals)
		out = append(out, rec)
	}
	for _, person := range d.People {
		rec := Record{
			RecordEnvelope: RecordEnvelope{
				Subject: Subject{Kind: KindPerson, Node: life, Day: day,
					Person: person.Handle},
				Writer: p.deps.NodeID,
			},
			Role: person.Role,
		}
		for _, t := range person.Tokens {
			rec.Tokens = append(rec.Tokens, Tokens{
				Phase: t.Phase, Worker: t.Worker, Model: t.Model,
				ProviderKey: t.ProviderKey, Input: t.Input, Output: t.Output,
				CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Total: t.Total,
				Calls: t.Calls,
			})
		}
		out = append(out, rec)
	}
	for _, s := range d.Schedules {
		rec := Record{
			RecordEnvelope: RecordEnvelope{
				Subject: Subject{Kind: KindSchedule, Node: life, Day: day,
					ScopeType: s.ScopeType, ScopeID: s.ScopeID, Schedule: s.Name},
				Writer: p.deps.NodeID,
			},
		}
		for _, f := range s.Fires {
			rec.Fires = append(rec.Fires, Fire{At: f.At, ScheduledAt: f.ScheduledAt,
				FireLabel: f.FireLabel, Target: f.Target, Outcome: f.Outcome,
				TraceID: f.TraceID, TurnID: f.TurnID})
		}
		for _, sup := range s.Superseded {
			rec.Superseded = append(rec.Superseded, Superseded{TraceID: sup.TraceID, At: sup.At})
		}
		out = append(out, rec)
	}
	out = append(out, p.repoReadRecords(life, day, d.RepoReads)...)
	for i := range out {
		// IN THE ORDER [Join] WRITES THEM, which is the order the store
		// derives them in — so the join of a day with an earlier derivation
		// of it is that day byte for byte.
		slices.SortFunc(out[i].Tokens, compareCell)
		slices.SortStableFunc(out[i].Fires, compareFire)
		slices.SortStableFunc(out[i].Superseded, compareSuperseded)
		if err := out[i].Subject.Validate(); err != nil {
			return nil, fmt.Errorf("usage: this node derived an object it cannot "+
				"address on %s: %w", day, err)
		}
	}
	return out, nil
}

// repoReadRecords is one record per unit repository the day's reads name — its
// readers, the most-read [ReadersPerRepoDay] of them, and its name as the
// day's newest read gave it — from the store's entries, which come in
// (repository, reader) order.
//
// A READER THIS BUILD CANNOT NAME — a principal kind or a way Gitlet on a
// newer peer recorded in a custody batch this node keeps — is counted with the
// elided rather than written: this build has no field to name that would hold
// back the builds it would be lost on, and an answer
// that names fewer readers than the day had must say so.
func (p *Publisher) repoReadRecords(life, day string, reads []store.UsageRepoRead) []Record {
	var out []Record
	for i := 0; i < len(reads); {
		repo := reads[i].RepoID
		rec := Record{
			RecordEnvelope: RecordEnvelope{
				Subject: Subject{Kind: KindRepoRead, Node: life, Day: day, Repo: repo},
				Writer:  p.deps.NodeID,
			},
			RepoName: reads[i].RepoName,
		}
		unnamed := 0
		for ; i < len(reads) && reads[i].RepoID == repo; i++ {
			r := reads[i]
			if !types.CodeReaderKind(r.PrincipalKind).Valid() || !types.CodeFetchedVia(r.Via).Valid() ||
				len(r.Principal) > maxReaderBytes || len(r.Seat) > maxSeatBytes {
				unnamed++
				continue
			}
			rec.RepoReads = append(rec.RepoReads, RepoRead{PrincipalKind: r.PrincipalKind,
				Principal: r.Principal, Seat: r.Seat, Via: r.Via, Reads: r.Reads, Bytes: r.Bytes,
				LastAt: r.LastAt})
		}
		if len(rec.RepoReads) == 0 {
			// EVERY READER UNNAMED: no record this build can write, and a
			// day of none is no record (validateRepoReads).
			continue
		}
		rec.RepoReads, rec.RepoReadersElided = capRepoReads(rec.RepoReads)
		rec.RepoReadersElided += unnamed
		out = append(out, rec)
	}
	return out
}

// capRepoReads keeps the [ReadersPerRepoDay] most-read readers and counts the
// rest.
//
// THE MOST-READ SURVIVE, a tie broken by the reader's key, so two derivations
// of one day are equal value for value — the publisher's no-change rule — and
// the survivors are put back in reader order, so a record's bytes do not move
// when two readers swap rank. It takes the slice it is handed as its own.
func capRepoReads(reads []RepoRead) ([]RepoRead, int) {
	elided := 0
	if len(reads) > ReadersPerRepoDay {
		slices.SortStableFunc(reads, func(a, b RepoRead) int {
			if c := cmp.Compare(b.Reads, a.Reads); c != 0 {
				return c
			}
			return compareRepoReader(a, b)
		})
		elided = len(reads) - ReadersPerRepoDay
		reads = reads[:ReadersPerRepoDay]
	}
	slices.SortFunc(reads, compareRepoReader)
	return reads, elided
}

// capReads keeps the [ReadsPerSeatDay] most-read entries and counts the rest.
//
// THE MOST-READ SURVIVE, the newest breaking a tie, because the question the
// entries answer is "what does this seat lean on" — and the survivors are then
// put back in key order, so a record's bytes do not move when two entries
// swap rank. It takes the slice it is handed as its own.
func capReads(reads []Read) ([]Read, int) {
	elided := 0
	if len(reads) > ReadsPerSeatDay {
		slices.SortStableFunc(reads, func(a, b Read) int {
			if c := cmp.Compare(b.Count, a.Count); c != 0 {
				return c
			}
			if c := b.LastAt.Compare(a.LastAt); c != 0 {
				return c
			}
			return compareReadKey(a, b)
		})
		elided = len(reads) - ReadsPerSeatDay
		reads = reads[:ReadsPerSeatDay]
	}
	slices.SortFunc(reads, compareReadKey)
	return reads, elided
}

// capTools keeps the [ToolsPerSeatDay] most-called entries and counts the
// rest, on [capReads]' terms: the most-called survive, the newest breaking a
// tie, and the survivors go back in key order. Nil for a seat-day that called
// none, so a record without calls carries no `tools` key and does not name it.
// It takes the slice it is handed as its own.
func capTools(tools []ToolCalls) ([]ToolCalls, int) {
	if len(tools) == 0 {
		return nil, 0
	}
	elided := 0
	if len(tools) > ToolsPerSeatDay {
		slices.SortStableFunc(tools, func(a, b ToolCalls) int {
			if c := cmp.Compare(b.Calls, a.Calls); c != 0 {
				return c
			}
			if c := b.LastAt.Compare(a.LastAt); c != 0 {
				return c
			}
			return compareToolKey(a, b)
		})
		elided = len(tools) - ToolsPerSeatDay
		tools = tools[:ToolsPerSeatDay]
	}
	slices.SortFunc(tools, compareToolKey)
	return tools, elided
}

// capLedger keeps the [LedgerPerSeatDay] rows with the most turns and counts the
// rest, in key order.
func capLedger(rows []LedgerRow) ([]LedgerRow, int) {
	if len(rows) == 0 {
		return nil, 0
	}
	elided := 0
	if len(rows) > LedgerPerSeatDay {
		slices.SortStableFunc(rows, func(a, b LedgerRow) int {
			return cmp.Or(cmp.Compare(b.Turns, a.Turns), compareLedgerKey(a, b))
		})
		elided = len(rows) - LedgerPerSeatDay
		rows = rows[:LedgerPerSeatDay]
	}
	slices.SortFunc(rows, compareLedgerKey)
	return rows, elided
}

// capRefusals keeps the [RefusalsPerSeatDay] most-refused rows and counts the
// rest, in key order.
func capRefusals(rows []RefusalRow) ([]RefusalRow, int) {
	if len(rows) == 0 {
		return nil, 0
	}
	elided := 0
	if len(rows) > RefusalsPerSeatDay {
		slices.SortStableFunc(rows, func(a, b RefusalRow) int {
			return cmp.Or(cmp.Compare(b.Calls, a.Calls), compareRefusalKey(a, b))
		})
		elided = len(rows) - RefusalsPerSeatDay
		rows = rows[:RefusalsPerSeatDay]
	}
	slices.SortFunc(rows, compareRefusalKey)
	return rows, elided
}

func compareReadKey(a, b Read) int {
	return cmp.Or(cmp.Compare(a.Backend, b.Backend), cmp.Compare(a.PageID, b.PageID),
		cmp.Compare(a.Via, b.Via))
}

// publish sends one object if its derivation changed since this process last
// published it, reporting whether the object is settled — published and
// confirmed, unchanged, or refused for good and logged — so the day's
// fingerprint may be kept.
//
// WHAT IT SENDS IS THE JOIN of the derivation and what the fleet already holds
// of the object ([Applied], [Join]): never below the fleet's record in any
// figure, and — the ordinary case — the derivation itself. See join.go.
//
// It answers what the object counts toward its day's meters as sent ([countOf]),
// `uncapped` being a seat's tool calls before its entries were capped.
func (p *Publisher) publish(ctx context.Context, day string, rec Record, uncapped int64) (bool, Meters, error) {
	derived, err := rec.Encode()
	if err != nil {
		return false, Meters{}, fmt.Errorf("usage: encode %s: %w", rec.Subject, err)
	}
	derivedSum := contentDigest(derived)
	key := objectKey(day, rec.Subject)
	if held, ok := p.published[key]; ok && held.digest == derivedSum {
		return true, held.counted, nil
	}
	// ROWS THAT MOVED UNDER THE JOIN are read and joined again: another node put a
	// day back between the read and the append ([Publisher.append]).
	for range appendTries {
		settled, counted, err := p.publishOnce(ctx, key, derivedSum, derived, rec, uncapped)
		if !errors.Is(err, errRowsMoved) {
			return settled, counted, err
		}
	}
	return false, Meters{}, fmt.Errorf("usage: publish %s: %w", rec.Subject, errRowsMoved)
}

// publishOnce is [Publisher.publish] over one reading of what the fleet holds,
// [errRowsMoved] where the append found another.
func (p *Publisher) publishOnce(ctx context.Context, key, derivedSum string, derived []byte,
	rec Record, uncapped int64) (bool, Meters, error) {

	// WHAT THE FLEET HOLDS OF IT, read before anything is sent: the join is
	// taken against it, and whether it holds the subject at all is the one
	// proof a full log has room again (below).
	seen, err := appliedNow(ctx, p.deps.Estate, rec.Subject)
	if err != nil {
		return false, Meters{}, fmt.Errorf("usage: read what the fleet holds of %s before "+
			"publishing it: %w", rec.Subject, err)
	}
	held, body := seen.version != 0, derived
	if held {
		joined := Join(rec, seen.rec)
		if body, err = joined.Encode(); err != nil {
			return false, Meters{}, fmt.Errorf("usage: encode %s: %w", rec.Subject, err)
		}
		// SHORT IS A FIGURE, NEVER A LABEL: a handle or a role the join
		// carried from the fleet's record where the derivation states none
		// is no row this node's log lost, so the join is compared with the
		// derivation under the join's labels. What this process remembers
		// stays the bare derivation's digest, so an unchanged derivation is
		// still skipped on the next tick.
		labelled := rec
		labelled.Handle, labelled.Role, labelled.RepoName = joined.Handle, joined.Role, joined.RepoName
		var plain []byte
		if plain, err = labelled.Encode(); err != nil {
			return false, Meters{}, fmt.Errorf("usage: encode %s: %w", rec.Subject, err)
		}
		// A DAY'S METERS ARE SHORT EXACTLY WHEN ITS OBJECTS ARE, which say so
		// themselves: said again, one lost row would be two lines.
		if rec.Subject.Kind != KindMeters {
			p.noteShort(ctx, key, rec, seen.rec, joined, !bytes.Equal(body, plain))
		}
		rec = joined
	} else {
		delete(p.short, key)
	}
	// THE OP ID IS THE CONTENT'S DIGEST, taken over the record before the
	// id is stamped on it: an unchanged object carries the same id on
	// every derivation, which is what lets the broker collapse a repeat,
	// and a changed one carries a new id, which is what stops the broker
	// collapsing a real update into the one before it.
	//
	// AND THE GENERATIONS IT IS PUBLISHED UNDER ([Publisher.salt]), so a
	// pass that answers a peer's reanchor sends ids no copy before the
	// reanchor carries: collapsed onto the copy the peer skipped, an
	// unchanged day would land nowhere. See republish.go.
	opID := "usage-" + saltedDigest(body, p.salt())
	if last := p.refused[key]; last.opID == opID {
		// REFUSED FOR GOOD AT THIS CONTENT, and logged when it was: see
		// the file's header.
		return last.reason != statelog.ReasonDeferred, countOf(rec, uncapped), nil
	}
	// WHETHER THE SUBJECT IS NEW TO THE LOG is the replicated rows' answer
	// from before the append — see the file's header.
	fresh := !held
	res, err := p.append(ctx, rec, opID, seen)
	if errors.Is(err, errRowsMoved) {
		return false, Meters{}, err
	}
	if err != nil {
		// THE LOG HOLDS ONE ONLY A NEWER BUILD READS: that build publishes the day, so it
		// stays owed, and until then no try of this one can.
		if refused := (*statelog.Unavailable)(nil); errors.As(err, &refused) && refused.Reason == statelog.ReasonDeferred {
			p.deps.Logger.WarnContext(ctx, "usage_publish_refused",
				"subject", rec.Subject.String(), "op_id", opID, "reason", string(refused.Reason),
				"err", err, "detail", "a newer build published this object, and it is sent again "+
					"once this node runs a build that reads it")
			p.refused[key] = refusal{opID: opID, reason: refused.Reason}
			return false, countOf(rec, uncapped), nil
		}
		if reason, permanent := permanentRefusal(err); permanent {
			p.deps.Logger.WarnContext(ctx, "usage_publish_refused",
				"subject", rec.Subject.String(), "op_id", opID, "reason", string(reason),
				"err", err, "detail", "this object is not sent again until its "+
					"content changes"+refusalRemedy(reason))
			p.refused[key] = refusal{opID: opID, reason: reason}
			return true, countOf(rec, uncapped), fmt.Errorf("usage: publish %s: %w", rec.Subject, err)
		}
		return false, Meters{}, fmt.Errorf("usage: publish %s: %w", rec.Subject, err)
	}
	if res.Outcome == statelog.OutcomeUnknown {
		// UNRESOLVED IS NOT SENT. The object's day is derived again next
		// tick and the same bytes go out under the same op id: inside
		// the broker's duplicate window a copy that did land collapses,
		// and past it the apply replaces the rows with the same rows.
		// Counting it as sent instead would lose the day's last change
		// for good whenever nothing moved after it — which is exactly
		// the end of every day.
		p.deps.Logger.InfoContext(ctx, "usage_publish_unresolved",
			"subject", rec.Subject.String(), "op_id", opID)
		return false, countOf(rec, uncapped), nil
	}
	counted := countOf(rec, uncapped)
	p.published[key] = publishedObject{digest: derivedSum, counted: counted}
	delete(p.refused, key)
	if !fresh {
		return true, counted, nil
	}
	// THE LOG TOOK A NEW SUBJECT, so it is not full any more: every object
	// skipped for a full log goes back in line. Only a NEW subject proves
	// it — a compacted log at its ceiling still takes a record that
	// replaces its subject's last one when it does not grow it, so
	// reopening on any landed record would retry every skipped object on
	// every tick of a log that is still full. New is the replicated rows'
	// answer from before the append, never "this process had not published
	// it": a restart, or an older day's first pass, publishes subjects the
	// log has held for days.
	for skipped, r := range p.refused {
		if r.reason != statelog.ReasonLogFull {
			continue
		}
		delete(p.refused, skipped)
		p.reopened[dayOf(skipped)] = true
	}
	maps.DeleteFunc(p.left, func(_ owedKey, r statelog.Reason) bool { return r == statelog.ReasonLogFull })
	return true, counted, nil
}

// appendTries is how often one object is joined again within a tick because its rows
// moved: each time another node's record of it landed, and a node puts a day back once.
const appendTries = 3

// errRowsMoved is an append whose decision found other rows of the object than the
// record was joined with.
var errRowsMoved = errors.New("the rows it was joined with were replaced meanwhile")

// append sends rec under opID, provided the object's newest record on the log is the
// one the rows in `seen` came from: [errRowsMoved] where this node holds another by now.
//
// CONDITIONAL, although a day has one node that derives it: any node may put back a day
// the log lost (putback.go), and an apply REPLACES, so of two records that did not see
// each other the later one would take the other's figures with it. The condition is the
// log's own last record of the subject, never the version of the rows: this log keeps no
// anchor, so the framework reads it there (statelog's Publisher), and a version is a
// position in a number space a restored log counts through again.
func (p *Publisher) append(ctx context.Context, rec Record, opID string, seen applied) (statelog.Result, error) {
	rec.OpID, rec.FileEdition = opID, 0
	if p.mine(rec.Subject.Node) {
		// THE ONE PLACE a record of this file's days leaves, so none goes without it.
		// Neither the content nor its op id: an unchanged day stays unchanged.
		var err error
		if rec.FileEdition, err = p.raise(ctx); err != nil {
			return statelog.Result{}, err
		}
	}
	// THE REQUEST IS FORMED FROM THE RECORD'S OWN ENVELOPE, so the subject, the
	// scope and the op id are the record's rather than a second spelling of them.
	// The stamp moves none of the three.
	body, err := rec.Encode()
	if err != nil {
		return statelog.Result{}, fmt.Errorf("encode it: %w", err)
	}
	env, err := Domain{}.Envelope(body)
	if err != nil {
		return statelog.Result{}, fmt.Errorf("the record this node just wrote does not decode: %w", err)
	}
	// THE OP ID CARRIES NO MINT INSTANT, and needs none: the instant is what
	// an operation LEDGER is vouched by ([statelog.OpMintedAt]), and this
	// domain keeps none — so the digest stays a pure function of the
	// content, which is what lets a republish of an unchanged object
	// collapse in the broker's window.
	return p.deps.Log.Publish(ctx, statelog.Request{
		Subject: env.Subject,
		Scope:   env.Scope,
		OpID:    opID,
		Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			now, err := appliedIn(ctx, tx, rec.Subject)
			if err != nil {
				return statelog.Decision{}, err
			}
			same, err := now.same(seen)
			if err != nil {
				return statelog.Decision{}, err
			}
			if !same {
				return statelog.Decision{}, errRowsMoved
			}
			// THE FRAMEWORK'S STAMP: the publisher refuses a record that does not
			// carry the writer and generation it was decided under. The digest
			// covers neither: the same content after a reanchor is the same content.
			stamped := rec
			stamped.Gen, stamped.Writer = stamp.Gen, stamp.Writer
			payload, err := stamped.Encode()
			return statelog.Decision{Payload: payload}, err
		},
	})
}

// contentDigest is the digest a record's bytes are known by: what this process
// remembers a derivation by.
func contentDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:16])
}

// saltedDigest is a record's operation id without its prefix: the content's
// digest, and — under any generations at all — the generations it is
// published under too, after a separator no encoded record contains.
func saltedDigest(body []byte, salt string) string {
	if salt == "" {
		return contentDigest(body)
	}
	h := sha256.New()
	h.Write(body)
	h.Write([]byte{0})
	h.Write([]byte(salt))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// noteShort says once, when an object's derivation first comes out SHORT of
// what the fleet holds of it — the join raised one of its figures, never a
// label alone — that this node's event log no longer holds every row the
// fleet's record counted, and forgets it once a derivation is short no longer,
// so the next time it is says so again. See join.go for what does and does
// not follow.
//
// ONCE PER RUN OF SHORT DERIVATIONS, not once per derivation: a day still being
// written changes every tick, and the condition — the log lost rows the fleet's
// record counted — holds across all of them until the node's own count passes
// the fleet's.
func (p *Publisher) noteShort(ctx context.Context, key string, derived, applied, joined Record,
	short bool) {

	if !short {
		delete(p.short, key)
		return
	}
	if p.short[key] {
		return
	}
	p.short[key] = true
	p.deps.Logger.WarnContext(ctx, "usage_rederive_short",
		"subject", derived.Subject.String(),
		"derived", summary(derived), "fleet", summary(applied), "published", summary(joined),
		"detail", "this node's event log counts less of this object than the record "+
			"the fleet holds of it — a store restored beside a newer usage log, one "+
			"started empty, or a turn whose earlier records the event log's sweep "+
			"removed — so each figure is published at the larger of the two: the "+
			"day never shrinks, and the rows the log lost are not recovered")
}

// summary is what a log line says one record amounts to.
func summary(r Record) string {
	var total, calls int64
	for _, t := range r.Tokens {
		total += t.Total
		calls += t.Calls
	}
	out := fmt.Sprintf("total=%d calls=%d", total, calls)
	if r.Turns != nil {
		out += fmt.Sprintf(" turns=%d failed=%d reviewed=%d first_pass=%d sent_back=%d",
			r.Turns.Count, r.Turns.Failed, r.Turns.Reviewed, r.Turns.FirstPass, r.Turns.SentBack)
	}
	if len(r.Reads) > 0 || r.ReadsElided > 0 {
		out += fmt.Sprintf(" reads=%d", len(r.Reads)+r.ReadsElided)
	}
	if len(r.Fires) > 0 {
		out += fmt.Sprintf(" fires=%d", len(r.Fires))
	}
	if len(r.Superseded) > 0 {
		out += fmt.Sprintf(" superseded=%d", len(r.Superseded))
	}
	if len(r.RepoReads) > 0 || r.RepoReadersElided > 0 {
		var reads, bytes int64
		for _, rd := range r.RepoReads {
			reads, bytes = reads+rd.Reads, bytes+rd.Bytes
		}
		out += fmt.Sprintf(" readers=%d repo_reads=%d repo_bytes=%d",
			len(r.RepoReads)+r.RepoReadersElided, reads, bytes)
	}
	if m := r.Meters; m != nil {
		out += fmt.Sprintf(" agent_runs=%d busy_ms=%d input_tokens=%d output_tokens=%d tool_calls=%d agents=%d",
			m.AgentRuns, m.BusyMS, m.InputTokens, m.OutputTokens, m.ToolCalls, len(m.Agents))
	}
	return out
}

// objectKey is how this process remembers one object's last publish: its day,
// then its subject, so a day's entries are dropped by the day alone.
func objectKey(day string, s Subject) string { return day + "\x00" + s.String() }

// dayOf is the day an [objectKey] was made for.
func dayOf(key string) string {
	day, _, _ := strings.Cut(key, "\x00")
	return day
}

// refusalRemedy is what the refused-publish line adds about what makes room.
func refusalRemedy(reason statelog.Reason) string {
	if reason == statelog.ReasonLogFull {
		return ", or until a publish lands again — the usage log is at its byte " +
			"ceiling, so raise `stream.usage_log_max_bytes` and restart, or " +
			"wait for the horizon to age a day out"
	}
	return " — re-deriving the same day reproduces the same record, so no " +
		"retry places it"
}
