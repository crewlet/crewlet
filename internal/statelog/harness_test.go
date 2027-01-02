package statelog_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// The fakes below are the framework's own seams and nothing else: the write
// authority's branching is decided by what these seams answer, so a fake
// driven into each answer reaches branches a real domain cannot.

const (
	probeStream = "CREWLET_PROBE_LOG"
	probePrefix = "crewlet.probe.log"

	// probeMaxRecord is the probe log's largest record, 128 KiB: room for
	// the capacity cases' 60 KiB bodies and the gate record sized past the
	// soft ceiling, and small enough that its reserve leaves a test-sized
	// log most of itself.
	probeMaxRecord = 128 << 10
)

// probeDomain is a domain with one table and a strict log.
type probeDomain struct{}

func (probeDomain) Name() string { return "probe" }

func (probeDomain) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{
		Name:            probeStream,
		Subjects:        []string{probePrefix + ".>"},
		SubjectPrefix:   probePrefix,
		MaxBytes:        16 << 20,
		MaxRecordBytes:  probeMaxRecord,
		Duplicates:      2 * time.Minute,
		Replay:          statelog.ReplayStrict,
		ArbitratedKinds: []string{"object"},
	}
}

// specOf is a fake domain's stream as a node runs it — its own declaration,
// at its own ceiling, because a fake's runner and publisher are held to that
// declaration in everything but the ceiling ([statelog.StreamSpec.Instantiates]).
func specOf(d statelog.Domain) statelog.StreamSpec {
	return d.Stream()
}

func (probeDomain) RecordFields() statelog.RecordFields { return nil }

// Envelope decodes the half every build can read: a REAL decoder, since every
// branch of the apply loop turns on one of its fields, and a constant would
// exercise one path and report the rest green.
func (probeDomain) Envelope(payload []byte) (statelog.Envelope, error) {
	var env statelog.Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return statelog.Envelope{}, err
	}
	return env, nil
}

func (probeDomain) InstallsGate(statelog.Envelope) bool { return false }
func (probeDomain) NodeGate(statelog.Envelope) bool     { return false }

func (probeDomain) Tables() map[string]statelog.TableClass {
	return map[string]statelog.TableClass{
		"probe_rows":           statelog.Replicated,
		"probe_evictions":      statelog.Replicated,
		"probe_ops":            statelog.Divergent,
		"probe_log_deferred":   statelog.Local,
		"probe_deferred_scope": statelog.Local,
	}
}

func (probeDomain) DeferredTable() string    { return "probe_log_deferred" }
func (probeDomain) ScopeIndex() string       { return "probe_deferred_scope" }
func (probeDomain) OpsTable() string         { return "probe_ops" }
func (probeDomain) GatesSeatAdmission() bool { return true }
func (probeDomain) ClaimsIdentity() bool     { return true }
func (probeDomain) FeedGroup() string        { return "" }

// applier stands in for this node's own apply loop: what it has committed,
// and which operations it has written rows for.
type applier struct {
	mu        sync.Mutex
	committed statelog.Position
	ops       map[string]statelog.OpEntry

	// lost is the instant the ledger last lost rows before — zero while it
	// never has. See [harness.sweep].
	lost time.Time

	// lostReads counts LostBefore calls, and lostFrom, when non-zero, is
	// the read from which the loss is REPORTED — which is how a case lands
	// a loss in the middle of one write, between the check its decision
	// passed and the resolution of its append.
	lostReads int
	lostFrom  int

	// lossOpened is the generation a reanchor that gave records up opened, zero for none.
	lossOpened uint32

	// auto makes this node apply its own record the instant it is
	// acknowledged, which is the ordinary branch. Off, the node is
	// behind and every resolution has to say so.
	auto bool

	// applyErr makes WaitApplied fail, which is what a node that has
	// stopped applying looks like from the write path.
	applyErr error

	// frozen stops WaitReached advancing, which is what a node that
	// cannot catch up looks like: every round re-decides against the
	// same anchor and the round budget is what ends it.
	frozen bool

	// stalled makes WaitReached BLOCK: an applier that does not answer at
	// all, where frozen answers instantly and never moves. Only this
	// exercises the wait's own budget; without it an unbounded wait looks
	// like a fast one.
	stalled bool

	// foreign is what StreamIdentity answers: nil while this node's
	// positions are on the live stream, and a recreation once a reading
	// found them not to be.
	foreign error

	// truncated is what Truncated answers: nil while no peer's rows hold
	// records the log lost.
	truncated error

	// rules, when set, answers Voided: a REAL runner's reanchor rules
	// ([reanchorRules]), so the answer depends on the generation and
	// sequence asked about, as the applier's own drop does — a constant
	// answer would pass a resolution asking about (0, 0), where the rules
	// void nothing. voidedAsked is every question, in order.
	rules       statelog.Voids
	voidedAsked []voidedQuestion

	// budgets is what was left of each wait's context when the wait began —
	// the budget a write handed its applier — in order.
	budgets []time.Duration

	// armed is the instant each wait's context was armed to end at, in
	// order: what a served request's case holds its waits to ([armedToAnswerBy]).
	armed armedWaits

	// beforeOp, when set, runs as a ledger read begins — which is how a
	// case ends a caller's context between a wait that succeeded and the
	// read after it — and an error it returns fails that read, as a store
	// that is busy or closed fails it.
	beforeOp func() error
}

// noteBudget records what is left of ctx's deadline as a wait begins, and the
// instant it was armed to end at. The caller holds mu.
func (a *applier) noteBudget(ctx context.Context) {
	a.armed.note(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		a.budgets = append(a.budgets, time.Until(deadline))
	}
}

// waitBudgets is every wait's budget so far.
func (a *applier) waitBudgets() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.budgets)
}

// voidedQuestion is one question a resolution asked the reanchor rules: a
// record stamped with generation Gen, at sequence Seq, a node gate or not.
type voidedQuestion struct {
	Gen      uint32
	Seq      uint64
	NodeGate bool
}

// Voided answers what the staged rules answer, recording the question; with
// none staged, no record is void.
func (a *applier) Voided(gen uint32, seq uint64, nodeGate bool) (statelog.Reason, bool) {
	a.mu.Lock()
	rules := a.rules
	a.voidedAsked = append(a.voidedAsked, voidedQuestion{Gen: gen, Seq: seq, NodeGate: nodeGate})
	a.mu.Unlock()
	if rules == nil {
		return "", false
	}
	return rules.Voided(gen, seq, nodeGate)
}

// MayLeaveOut is whether gen is one from before the staged loss.
func (a *applier) MayLeaveOut(gen uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return gen < a.lossOpened
}

// voidedQuestions is every question the reanchor rules were asked.
func (a *applier) voidedQuestions() []voidedQuestion {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]voidedQuestion(nil), a.voidedAsked...)
}

func (*applier) StandsAt() (statelog.BadRecord, bool) { return statelog.BadRecord{}, false }

func (a *applier) StreamIdentity() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.foreign
}

func (a *applier) Truncated() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.truncated
}

// truncatedBy is what a reading of the register establishes about this node
// once a peer's rows are found to hold records the log lost.
func (a *applier) truncatedBy(peer string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.truncated = fmt.Errorf("%w: %s stands past the probe log's end",
		statelog.ErrLogTruncated, peer)
}

// rebuilt is what a reading of a rebuilt log establishes about this node.
func (a *applier) rebuilt() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.foreign = fmt.Errorf("%w: the probe log was rebuilt under this node",
		statelog.ErrStreamRecreated)
}

// passedBy is what a reading of the register establishes about this node once a
// peer has re-anchored the log past it.
func (a *applier) passedBy() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.foreign = fmt.Errorf("%w: a peer re-anchored the probe log past this node",
		statelog.ErrGenerationPassed)
}

// asks is the node's open question about what it had read of the log ([statelog.LostRead]).
func (a *applier) asks() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.foreign = fmt.Errorf("%w: the probe log lost it", statelog.ErrReadBefore)
}

// rebuiltAndPassed is both findings, led by the peer's generation as
// [statelog.Runner.StreamIdentity] leads them.
func (a *applier) rebuiltAndPassed() {
	a.passedBy()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.foreign = fmt.Errorf("%w (and %w)", a.foreign, statelog.ErrStreamRecreated)
}

func newApplier() *applier {
	return &applier{
		committed: statelog.Position{Stream: probeStream, Generation: 1},
		ops:       map[string]statelog.OpEntry{},
		auto:      true,
	}
}

// landed is what the appender calls when the broker acknowledges a record on
// subject. An id's FIRST row is kept, as the ledger's `ON CONFLICT DO NOTHING`
// does: a duplicate-window acknowledgement names the first record's sequence,
// so a write reusing the id on another subject must find the first subject.
func (a *applier) landed(opID, subject string, at statelog.Position) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.auto {
		return
	}
	if a.committed.Packed() < at.Packed() {
		a.committed = at
	}
	if _, held := a.ops[opID]; opID != "" && !held {
		a.ops[opID] = statelog.OpEntry{Position: at, Subject: subject}
	}
}

// advance moves this node's committed position without recording an
// operation, which is what applying a PEER's record looks like.
func (a *applier) advance(at statelog.Position) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.committed = at
}

func (a *applier) Committed() statelog.Position {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.committed
}

// Reached is Committed: this node applies a record and moves its position in
// one step, so it reaches nothing its commit has not.
func (a *applier) Reached() statelog.Position { return a.Committed() }

func (a *applier) WaitReached(ctx context.Context, p statelog.Position) error {
	a.mu.Lock()
	a.noteBudget(ctx)
	stalled := a.stalled
	if !a.frozen && a.committed.Packed() < p.Packed() {
		a.committed = p
	}
	a.mu.Unlock()
	if stalled {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (a *applier) WaitApplied(ctx context.Context, _ statelog.ScopeSet, p statelog.Position) error {
	a.mu.Lock()
	a.noteBudget(ctx)
	err, committed := a.applyErr, a.committed
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if committed.Packed() >= p.Packed() {
		return nil
	}
	// BEHIND: block on the caller's budget, as an applier that never
	// catches up does.
	<-ctx.Done()
	return ctx.Err()
}

func (a *applier) Op(ctx context.Context, opID string) (statelog.OpEntry, bool, error) {
	a.mu.Lock()
	before := a.beforeOp
	a.mu.Unlock()
	if before != nil {
		if err := before(); err != nil {
			return statelog.OpEntry{}, false, err
		}
	}
	// A READ ON AN ENDED CONTEXT FAILS, as the store's own does.
	if err := ctx.Err(); err != nil {
		return statelog.OpEntry{}, false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.ops[opID]
	return entry, ok, nil
}

// LostBefore answers the instant [harness.sweep] last lost rows before, for
// every subject kind alike: the probe domain declares no kind of its own.
func (a *applier) LostBefore(context.Context, string) (time.Time, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lostReads++
	if a.lostFrom > 0 && a.lostReads < a.lostFrom {
		return time.Time{}, false, nil
	}
	return a.lost, !a.lost.IsZero(), nil
}

// fakeRows hands back one snapshot the test composed.
type fakeRows struct {
	*applier
	log   statelog.Appender
	mu    sync.Mutex
	snap  statelog.Snap
	calls int

	// override, when a subject has one, is the anchor the snapshot reports
	// while the applier has written nothing newer for it: a row whose
	// anchor a trim or a reanchor left behind, which the durable row
	// reaches and a derived value never does.
	override map[string]statelog.Position

	// pinned, when a subject has one, is the anchor reported WHATEVER the
	// applier has committed: a restored log's reanchor PLACES the new
	// generation's checkpoint at the log's end, so a record at or below it
	// keeps an anchor in the generation before — breaking the fake's own
	// derivation, which reads every such record as consumed in this one.
	pinned map[string]statelog.Position

	// decideErr, when set, is what the domain's own decision returns.
	decideErr error

	// afterSnapshot, when set, runs once a snapshot has been taken and
	// before the publisher acts on it — which is how a test lands a
	// record on this node's applier between a decision and the checks
	// made about it.
	afterSnapshot func()

	// opens is how often the file was opened, raised by a case that replaces it.
	opens atomic.Uint64
}

func (r *fakeRows) Opening() uint64 { return r.opens.Load() }

func (r *fakeRows) Snapshot(ctx context.Context, subj statelog.Subject, _ statelog.ScopeSet,
	opID string, judge func(*sql.Tx, statelog.OpEntry) error,
	decide func(*sql.Tx, statelog.Position) (statelog.Decision, error)) (statelog.Snap, error) {
	// THE OPERATION FIRST, exactly as the real snapshot reads it: an
	// operation this node's ledger holds is judged and answered, and not
	// decided.
	if held, ok, _ := r.applier.Op(ctx, opID); ok {
		r.mu.Lock()
		r.calls++
		r.mu.Unlock()
		if err := judge(nil, held); err != nil {
			return statelog.Snap{}, err
		}
		return statelog.Snap{Held: held.Position, HeldOK: true}, nil
	}
	r.mu.Lock()
	snap, err := r.snap, r.decideErr
	staged, override := r.override[subj.String()]
	pinned, pin := r.pinned[subj.String()]
	after := r.afterSnapshot
	r.calls++
	r.mu.Unlock()
	// THE CHECKPOINT THE ROWS ARE AT, which a real snapshot reads in the
	// same transaction as the decision: the checkpoint commits with the
	// rows, so it is this node's committed position at this instant.
	snap.Checkpoint = r.applier.Committed()
	// THE ANCHOR IS WHATEVER THIS NODE'S APPLIER LAST WROTE for this
	// subject; an override holds only while the applier has nothing newer,
	// which is what makes the trimmed-anchor and stale-generation branches
	// reachable.
	snap.Anchor = r.anchorFor(ctx, subj)
	if override && snap.Anchor.Seq == 0 {
		snap.Anchor = staged
	}
	if pin {
		snap.Anchor = pinned
	}
	if err != nil {
		return statelog.Snap{}, err
	}
	// No transaction: what is under test is the branching on what the
	// snapshot SAYS. The decision gets the checkpoint the snapshot reports,
	// as the real snapshot's contract has it.
	d, derr := decide(nil, snap.Checkpoint)
	if derr != nil {
		return statelog.Snap{}, derr
	}
	snap.Decision = d
	if after != nil {
		after()
	}
	return snap, nil
}

// anchorFor derives the arbitration anchor the way a real applier writes it:
// the subject's last record AT OR BELOW this node's committed position. A
// record a peer wrote and this node has not applied is not this node's
// anchor, which is exactly the state a lost race leaves behind.
func (r *fakeRows) anchorFor(ctx context.Context, subj statelog.Subject) statelog.Position {
	committed := r.applier.Committed()
	last, found, err := r.log.LastSeq(ctx, probePrefix+"."+subj.String())
	if err != nil || !found || last > committed.Seq {
		return statelog.Position{Stream: probeStream, Generation: committed.Generation}
	}
	return statelog.Position{Stream: probeStream, Generation: committed.Generation, Seq: last}
}

func (r *fakeRows) stage(subj statelog.Subject, at statelog.Position) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.override == nil {
		r.override = map[string]statelog.Position{}
	}
	r.override[subj.String()] = at
}

// pin makes the snapshot report at as the subject's anchor whatever the applier
// has committed — see [fakeRows.pinned].
func (r *fakeRows) pin(subj statelog.Subject, at statelog.Position) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pinned == nil {
		r.pinned = map[string]statelog.Position{}
	}
	r.pinned[subj.String()] = at
}

func (r *fakeRows) set(fn func(*statelog.Snap)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.snap)
}

func (r *fakeRows) snapshots() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// fakeFence is the two fences, each drivable into its own refusal.
type fakeFence struct {
	mu       sync.Mutex
	evicted  bool
	evictErr error
	zeroErr  error
	zeroes   atomic.Int64

	// reads, when set, is what the fence's own read of the live log
	// finds — which is where a real fence hands the stream's creation
	// instant to the applier, and so where a rebuild since the last
	// heartbeat is first seen.
	reads func()

	// cursors is every cursor ClearForZero was asked about, in order.
	cursors []statelog.Position

	// zero, when set, is the REAL zero fence this fake answers
	// ClearForZero with, over whatever reads a case composes — so the
	// refusal the publisher receives is the one a domain's fence produces,
	// not one a test typed out.
	zero *statelog.ZeroFence
}

func (f *fakeFence) Evicted(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.evicted, f.evictErr
}

func (f *fakeFence) ClearForZero(ctx context.Context, cursor statelog.Position) error {
	f.zeroes.Add(1)
	f.mu.Lock()
	f.cursors = append(f.cursors, cursor)
	reads, err, zero := f.reads, f.zeroErr, f.zero
	f.mu.Unlock()
	if reads != nil {
		reads()
	}
	if zero != nil {
		return zero.ClearForZero(ctx, cursor)
	}
	return err
}

// asked is every cursor ClearForZero was asked about, in order.
func (f *fakeFence) asked() []statelog.Position {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]statelog.Position(nil), f.cursors...)
}

// fakeGates answers whether a record is gated, which is one of the two
// questions that make an absent operation mean something other than "somebody
// else won" — the other is the ledger's own watermark ([applier.LostBefore]).
type fakeGates struct {
	mu     sync.Mutex
	reason statelog.Reason
	gated  bool

	// writer, when set, is the one writer the gate holds — a writer's gate
	// is an eviction, which drops a record by who wrote it — and asked is
	// every writer the publisher asked about, in order.
	writer string
	asked  []string

	// bodies is every body the publisher handed over, one per question.
	bodies [][]byte

	// afterAsked, when set, runs under mu once the nth question is answered.
	afterAsked func(n int)
}

func (g *fakeGates) GatedAt(_ context.Context, _ statelog.Subject, writer, _ string,
	_ statelog.Position, body []byte) (statelog.Reason, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, writer)
	g.bodies = append(g.bodies, body)
	if g.afterAsked != nil {
		defer g.afterAsked(len(g.asked))
	}
	if g.writer != "" && writer != g.writer {
		return "", false, nil
	}
	return g.reason, g.gated, nil
}

// holdWriter makes the gate hold writer's records, under reason, and no one
// else's.
func (g *fakeGates) holdWriter(writer string, reason statelog.Reason) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writer, g.reason, g.gated = writer, reason, true
}

// askedAbout is every writer the gate was asked about.
func (g *fakeGates) askedAbout() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.asked...)
}

// faultyRecords is the log read by position, as the publisher's resolution
// reads it, with a failure a case can inject.
type faultyRecords struct {
	inner statelog.LogReader
	mu    sync.Mutex
	err   error
	// once clears err after the first read it fails, which is what a
	// transient fault looks like to the read after it.
	once bool
}

func (r *faultyRecords) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	r.mu.Lock()
	err := r.err
	if r.once {
		r.err, r.once = nil, false
	}
	r.mu.Unlock()
	if err != nil {
		return "", nil, time.Time{}, false, err
	}
	return r.inner.At(ctx, seq)
}

func (r *faultyRecords) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

// failOnce fails the next read with err, and only that one.
func (r *faultyRecords) failOnce(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err, r.once = err, true
}

// sweep is this node's retention sweep deleting every ledger row, as a sweep
// whose cutoff is after all of them does, and recording that cutoff.
func (h *harness) sweep(cutoff time.Time) { h.lose(cutoff) }

// lose empties the ledger and moves its watermark to at, never backwards.
func (h *harness) lose(at time.Time) {
	h.applier.mu.Lock()
	defer h.applier.mu.Unlock()
	h.applier.ops = map[string]statelog.OpEntry{}
	if at.After(h.applier.lost) {
		h.applier.lost = at
	}
}

// countingAppender wraps the real broker so a test can assert that a fenced
// write never reached it — which is the only way to state "refused BEFORE the
// append" as an assertion rather than as a hope.
type countingAppender struct {
	inner   statelog.Appender
	applier *applier
	gen     func() uint32

	appends atomic.Int64
	lastSeq atomic.Int64

	mu sync.Mutex
	// expects is every expectation an append carried, in order. A nil
	// entry is an additive write, which forms none.
	expects []*uint64
	// failNext, when set, is returned instead of publishing — which is
	// how the ambiguous path is reached without unplugging a broker.
	failNext error
	// swallow drops the append silently and returns failNext, so the
	// record genuinely never lands.
	swallow bool
	// beforeLastSeq, when set, runs as the publisher asks the broker for a
	// subject's last message and before the broker answers — which is how
	// a case moves the log between the write's snapshot and the moment it
	// learns what the subject holds.
	beforeLastSeq func()
	// before, when set, runs once as the next append leaves, before the broker has it.
	before func()
	// lastSeqErr, when set, is what that question answers instead: a
	// broker nobody can probe, which leaves an ambiguous publish unknown.
	lastSeqErr error
}

func (c *countingAppender) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	c.appends.Add(1)
	c.mu.Lock()
	fail, swallow := c.failNext, c.swallow
	before := c.before
	c.failNext, c.before = nil, nil
	c.expects = append(c.expects, expect)
	c.mu.Unlock()
	if before != nil {
		before()
	}
	if fail != nil && swallow {
		return 0, false, fail
	}
	seq, dup, err := c.inner.Append(ctx, subject, msgID, expect, body)
	if err != nil {
		return seq, dup, err
	}
	c.lastSeq.Store(int64(seq))
	c.applier.landed(msgID, subject, statelog.Position{Stream: probeStream, Generation: c.gen(), Seq: seq})
	if fail != nil {
		// THE RECORD LANDED AND THE ANSWER DID NOT, which is the whole
		// content of an ambiguous publish.
		return 0, false, fail
	}
	return seq, dup, nil
}

func (c *countingAppender) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	c.mu.Lock()
	before, fail := c.beforeLastSeq, c.lastSeqErr
	c.mu.Unlock()
	if before != nil {
		before()
	}
	if fail != nil {
		return 0, false, fail
	}
	return c.inner.LastSeq(ctx, subject)
}

// expectations is every expectation the publisher formed, in order.
func (c *countingAppender) expectations() []*uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*uint64(nil), c.expects...)
}

func (c *countingAppender) fail(err error, swallow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failNext, c.swallow = err, swallow
}

// harness is one publisher over a real embedded broker.
type harness struct {
	t       *testing.T
	q       *js.Queue
	pub     *statelog.Publisher
	metrics *metrics.Recorder
	rows    *fakeRows
	fence   *fakeFence
	gates   *fakeGates
	applier *applier
	appends *countingAppender
	records *faultyRecords
	log     *js.DomainLog

	// reserve is the log's gate reserve, nil for a domain that keeps none.
	reserve *statelog.Reserve
	gen     atomic.Uint32

	// peers is the register as pub reads it, [noPeers] where nil.
	peers statelog.PeerReader

	// deps is what pub was built from, for a case that builds a second
	// publisher over the same seams with one of them changed.
	deps statelog.Deps
}

func newHarness(t *testing.T) *harness { return newHarnessFor(t, probeDomain{}) }

// members is a member count a case STATES, for a read index whose appender is
// a fake with no stream to ask; a case over the harness's broker reads its
// log's own ([js.DomainLog.Members]).
func members(n int) func() int { return func() int { return n } }

// noCeiling is a gate reserve over a log with no byte ceiling, for a case
// about something other than capacity.
func noCeiling(t testing.TB) *statelog.Reserve {
	t.Helper()
	reserve, err := statelog.NewReserve(probeDomain{}.Stream(),
		func(context.Context) (statelog.Usage, error) { return statelog.Usage{}, nil })
	if err != nil {
		t.Fatalf("NewReserve: %v", err)
	}
	return reserve
}

// reserveOn is the gate reserve on the real log spec declares, reading its
// usage from the broker as the engine's does.
func reserveOn(t testing.TB, spec statelog.StreamSpec, log *js.DomainLog) *statelog.Reserve {
	t.Helper()
	reserve, err := statelog.NewReserve(spec,
		func(ctx context.Context) (statelog.Usage, error) {
			stats, err := log.Stats(ctx)
			return statelog.Usage{Bytes: stats.Bytes, MaxBytes: stats.MaxBytes}, err
		})
	if err != nil {
		t.Fatalf("NewReserve: %v", err)
	}
	return reserve
}

// newHarnessFor builds a publisher over a real embedded broker for one
// domain, so a case can vary what the domain DECLARES — which is what
// decides several of the write path's branches.
func newHarnessFor(t *testing.T, domain statelog.Domain) *harness {
	t.Helper()
	return newHarnessLogging(t, domain, nil)
}

// newHarnessLogging is [newHarnessFor] with the publisher writing its lines to
// logger, for a case that reads what a write logged; nil is the package's own
// logger, as the engine's publishers have.
func newHarnessLogging(t *testing.T, domain statelog.Domain, logger *slog.Logger) *harness {
	t.Helper()
	// A STORE DIRECTORY, ALWAYS: without one streams live in memory, and
	// every property here is about a stream that survives. And a declared
	// size, as brokertest requires: a cap derived from free space is a fact
	// about the machine. A full-log case fills the log's own ceiling, which
	// this leaves alone.
	return buildHarness(t, domain, js.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes}, logger)
}

// newHarnessOn is [newHarnessFor] over the broker cfg names: an external
// server's URL, for a case about a limit the embedded broker does not have.
func newHarnessOn(t *testing.T, domain statelog.Domain, cfg js.Config) *harness {
	t.Helper()
	return buildHarness(t, domain, cfg, nil)
}

// buildHarness is the one place a harness is built: over the broker cfg names,
// with the publisher writing its lines to logger (nil is the package's own).
func buildHarness(t *testing.T, domain statelog.Domain, cfg js.Config,
	logger *slog.Logger) *harness {

	t.Helper()
	q, err := js.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open a broker: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the broker: %v", err)
		}
	})
	return harnessOver(t, domain, q, logger)
}

// harnessOver is [buildHarness] over a queue already open: a cluster member's.
func harnessOver(t *testing.T, domain statelog.Domain, q *js.Queue, logger *slog.Logger) *harness {
	t.Helper()
	spec := specOf(domain)
	if err := q.EnsureDomainStream(t.Context(), js.DomainStream{
		Name:            spec.Name,
		Subjects:        spec.Subjects,
		MaxBytes:        spec.MaxBytes,
		MaxMessageBytes: spec.MaxAppendBytes(),
		Duplicates:      spec.Duplicates,
	}); err != nil {
		t.Fatalf("provision the log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}

	h := &harness{t: t, q: q, log: log, applier: newApplier()}
	h.gen.Store(1)
	h.rows = &fakeRows{applier: h.applier, log: log}
	h.fence = &fakeFence{}
	h.gates = &fakeGates{}
	h.appends = &countingAppender{inner: log, applier: h.applier, gen: h.gen.Load}
	h.records = &faultyRecords{inner: log}
	// A REAL RECORDER, because what the publisher counts a refusal as is an
	// operator's only view of which remedy a fleet needs, and a case that
	// asserts it has no other witness.
	if h.metrics, err = metrics.New(); err != nil {
		t.Fatalf("recorder: %v", err)
	}

	deps := statelog.Deps{
		Domain: domain, Spec: specOf(domain),
		Log:    h.appends,
		Signer: testSigner(t, domain),
		// THE LOG READ BY POSITION THROUGH THE SAME KEYRING, as the
		// engine's publisher reads it: every record on it is a signed
		// frame, and the resolution decodes a copy's envelope.
		Standings: log, Peers: func(ctx context.Context, node string) (statelog.PeerStands, error) {
			if h.peers == nil {
				return noPeers(ctx, node)
			}
			return h.peers(ctx, node)
		},
		Records:       statelog.VerifiedLog{Log: h.records, Verifier: testVerifier(t, domain)},
		Rows:          h.rows,
		Fence:         h.fence,
		Gates:         h.gates,
		Waiter:        h.applier,
		Voids:         h.applier,
		Identity:      h.applier,
		Metrics:       h.metrics,
		NodeID:        "node-a",
		Generation:    h.gen.Load,
		ResolveBudget: 250 * time.Millisecond,
		Logger:        logger,
	}
	// THE REAL LOG'S OWN RESERVE, where the domain keeps one: every write
	// through the harness is admitted against the broker's usage, as the
	// engine's are.
	if statelog.ReservationOf(domain).Kept {
		h.reserve = reserveOn(t, spec, log)
		deps.Admission = h.reserve
	}
	h.deps = deps
	pub, err := statelog.NewPublisher(deps)
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	h.pub = pub
	return h
}

// write is one ordinary arbitrated write of body onto subject.
func (h *harness) write(subject statelog.Subject, opID string, body string) (statelog.Result, error) {
	h.t.Helper()
	return h.pub.Publish(h.t.Context(), statelog.Request{
		Subject: subject,
		Scope:   statelog.ScopeSet{Paths: []string{subject.String()}},
		OpID:    opID,
		Pattern: statelog.PatternArbitrated,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return statelog.Decision{Payload: probeRecord(stamp, subject,
				statelog.ScopeSet{Paths: []string{subject.String()}}, opID, body), Version: 1}, nil
		},
	})
}

// writeSized is [harness.write] with a record of exactly size bytes — the
// body padded to it inside the decision, where the stamp it carries is known.
func (h *harness) writeSized(subject statelog.Subject, opID string, size int) (statelog.Result, error) {
	h.t.Helper()
	return h.pub.Publish(h.t.Context(), statelog.Request{
		Subject: subject,
		Scope:   statelog.ScopeSet{Paths: []string{subject.String()}},
		OpID:    opID,
		Pattern: statelog.PatternArbitrated,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			// A BODY OF `x` IS CARRIED AS IT IS, so the record grows by
			// exactly what the body does.
			pad := size - len(probeRecord(stamp, subject, statelog.ScopeSet{Paths: []string{subject.String()}}, opID, ""))
			return statelog.Decision{Payload: probeRecord(stamp, subject, statelog.ScopeSet{Paths: []string{subject.String()}}, opID,
				strings.Repeat("x", pad)), Version: 1}, nil
		},
	})
}

// writeNoWait is [harness.write] with [statelog.Request.NoWait] set, so the
// two differ in exactly the field a case is about.
func (h *harness) writeNoWait(subject statelog.Subject, opID string, body string) (statelog.Result, error) {
	h.t.Helper()
	return h.pub.Publish(h.t.Context(), statelog.Request{
		Subject: subject,
		Scope:   statelog.ScopeSet{Paths: []string{subject.String()}},
		OpID:    opID,
		Pattern: statelog.PatternArbitrated,
		NoWait:  true,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return statelog.Decision{Payload: probeRecord(stamp, subject, statelog.ScopeSet{Paths: []string{subject.String()}}, opID, body), Version: 1}, nil
		},
	})
}

// probeRecord is one probe-domain record on subject, declaring scope — the
// objects its apply may make stale — and carrying the stamp its decision was
// handed and the op id it is published under, plus an opaque body.
//
// In [probeDomain.Envelope]'s own shape, which the publisher decodes and an
// applier files by: the publisher refuses a record without its stamp and op
// id, and an applier anchors by SUBJECT and stops on a record with no SCOPE
// ([TestAWriteRunsTheWholeWritePathOnARealApplier]). ALWAYS an object, even
// published where a gate belongs: the kind is what the record IS
// ([TestALogFullForOrdinaryWritesStillTakesAGateRecord]).
func probeRecord(stamp statelog.Stamp, subject statelog.Subject, scope statelog.ScopeSet,
	opID, body string) []byte {
	payload, err := json.Marshal(struct {
		statelog.Envelope
		Body string
	}{
		Envelope: statelog.Envelope{
			Kind: "object", Subject: subject, OpID: opID,
			Gen: stamp.Gen, Writer: stamp.Writer, Scope: scope,
		},
		Body: body,
	})
	if err != nil {
		panic(fmt.Sprintf("encode a probe record: %v", err))
	}
	return payload
}

// anchorAt stages a durable row whose anchor is seq in the current
// generation — a row the applier wrote and the world has since moved past.
func (h *harness) anchorAt(subj statelog.Subject, seq uint64) {
	h.rows.stage(subj, statelog.Position{
		Stream: probeStream, Generation: h.gen.Load(), Seq: seq,
	})
}

// testRing is the keyring every case in this package signs and verifies
// under. One key, because the rotation arms have their own cases.
func testRing() recordseal.Keyring { return recordseal.OneKey("k1", "test-material") }

func testSigner(t *testing.T, d statelog.Domain) *recordseal.Signer {
	t.Helper()
	signer, err := recordseal.NewSigner(d.Name(), testRing())
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func testVerifier(t *testing.T, d statelog.Domain) *recordseal.Verifier {
	t.Helper()
	verifier, err := recordseal.NewVerifier(d.Name(), testRing())
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

// gatedUnder is how many records the runner counted as gated under reason.
func gatedUnder(h *applyHarness, reason statelog.Reason) uint64 {
	var total uint64
	for _, snapshot := range h.metrics.Read() {
		if snapshot.Name == metrics.StatelogRecordsGated && snapshot.Attrs["gate"] == string(reason) {
			total += snapshot.Total
		}
	}
	return total
}

// appliedAs is how many records the runner counted consumed with result.
func appliedAs(h *applyHarness, result string) uint64 {
	var total uint64
	for _, snapshot := range h.metrics.Read() {
		if snapshot.Name == metrics.StatelogApplyRecords && snapshot.Attrs["result"] == result {
			total += snapshot.Total
		}
	}
	return total
}

// noPeers is the register of a fleet of one.
func noPeers(context.Context, string) (statelog.PeerStands, error) { return statelog.PeerStands{}, nil }
