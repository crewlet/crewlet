package chatlet_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// ---- the broker -------------------------------------------------------- //

type fleetRecord struct {
	subject, id string
	frame       []byte
	at          time.Time
}

type fleetLog struct {
	mu      sync.Mutex
	created time.Time
	first   uint64
	recs    []fleetRecord
	ids     map[string]uint64
	clock   time.Time
	last    time.Time
	skew    time.Duration
	// idFirst is a cluster's order: the message id before the expectation.
	idFirst bool
	// lose: 1 the next append is never stored, 2 it is, and neither is answered.
	lose int
	// before runs once as the next append leaves.
	before func()
}

// instant is the next record's, on the log's own clock: a leader's, which another leads with
// skew off it.
func (l *fleetLog) instant() time.Time {
	l.clock = l.clock.Add(2 * time.Millisecond)
	at := l.clock.Add(l.skew)
	if l.skew == 0 && at.UnixNano() <= l.last.UnixNano() {
		at = l.last.Add(2 * time.Millisecond)
	}
	l.last = at
	return at
}

// forget is the broker past its duplicate window.
func (l *fleetLog) forget() { clear(l.ids) }

func (l *fleetLog) rebuild() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clock = l.clock.Add(time.Second)
	l.recs, l.first, l.ids = nil, 1, map[string]uint64{}
	l.created, l.last = l.clock, l.clock
}

func (l *fleetLog) lastOn(subject string) uint64 {
	for i := len(l.recs); i > 0; i-- {
		if uint64(i) < l.first {
			break
		}
		if l.recs[i-1].subject == subject {
			return uint64(i)
		}
	}
	return 0
}

func (l *fleetLog) Append(_ context.Context, subject, id string, expect *uint64, body []byte) (uint64, bool, error) {
	l.mu.Lock()
	before := l.before
	l.before = nil
	l.mu.Unlock()
	if before != nil {
		before()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	seen, dup := l.ids[id]
	if dup && l.idFirst {
		return seen, true, nil
	}
	if expect != nil && *expect != l.lastOn(subject) {
		return 0, false, &natsjs.APIError{ErrorCode: natsjs.JSErrCodeStreamWrongLastSequence, Code: 400,
			Description: "wrong last sequence"}
	}
	if dup {
		return seen, true, nil
	}
	lose := l.lose
	l.lose = 0
	if lose == 1 {
		return 0, false, errors.New("the broker did not answer")
	}
	l.recs = append(l.recs, fleetRecord{subject, id, append([]byte(nil), body...), l.instant()})
	seq := uint64(len(l.recs))
	l.ids[id] = seq
	if lose == 2 {
		return 0, false, errors.New("the broker did not answer")
	}
	return seq, false, nil
}

func (l *fleetLog) LastSeq(_ context.Context, subject string) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := l.lastOn(subject)
	return seq, seq > 0, nil
}

func (l *fleetLog) Next(_ context.Context, filter string, from uint64) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for seq := max(l.first, from, 1); seq <= uint64(len(l.recs)); seq++ {
		if server.SubjectMatchesFilter(l.recs[seq-1].subject, filter) {
			return seq, true, nil
		}
	}
	return 0, false, nil
}

func (l *fleetLog) Span(context.Context) (time.Time, uint64, uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.created, l.first, uint64(len(l.recs)), nil
}

func (l *fleetLog) Bounds(ctx context.Context) (uint64, uint64, error) {
	_, first, last, err := l.Span(ctx)
	return first, last, err
}

func (l *fleetLog) CreatedAt(ctx context.Context) (time.Time, error) {
	created, _, _, err := l.Span(ctx)
	return created, err
}

func (l *fleetLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq < l.first || seq == 0 || seq > uint64(len(l.recs)) {
		return "", nil, time.Time{}, false, nil
	}
	r := l.recs[seq-1]
	return r.subject, r.frame, r.at, true, nil
}

func (l *fleetLog) Since(_ context.Context, at time.Time) (uint64, time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for seq := max(l.first, 1); seq <= uint64(len(l.recs)); seq++ {
		if stored := l.recs[seq-1].at; stored.UnixNano() >= at.UnixNano() {
			return seq, stored, true, nil
		}
	}
	return 0, time.Time{}, false, nil
}

type fleetFetch struct {
	l    *fleetLog
	mu   sync.Mutex
	next uint64
}

func (f *fleetFetch) Fetch(ctx context.Context, most, _ int, _ time.Duration) ([]statelog.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l.mu.Lock()
	var out []statelog.Message
	for f.next = max(f.next, f.l.first, 1); f.next <= uint64(len(f.l.recs)) && len(out) < most; f.next++ {
		r := f.l.recs[f.next-1]
		out = append(out, statelog.Message{Seq: f.next, StoredAt: r.at, Payload: r.frame, Ack: func() error { return nil }})
	}
	f.l.mu.Unlock()
	if len(out) == 0 {
		return nil, ctx.Err()
	}
	return out, nil
}

func (f *fleetFetch) ResumeAt(_ context.Context, after uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next = after + 1
	return nil
}

func (f *fleetFetch) Pending(context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	if last := uint64(len(f.l.recs)); f.next <= last {
		return last - f.next + 1, nil
	}
	return 0, nil
}

// ---- a node ------------------------------------------------------------ //

type fleetStands struct {
	gen     uint32
	seq     uint64
	stored  time.Time
	created time.Time
}

type fleetNode struct {
	w      *fleetWorld
	id     string
	db     *store.DB
	estate store.ReplicatedHandle
	runner *statelog.Runner
	// drained is told as the applier has read the log to its end.
	drained chan struct{}
	gate    *chatlet.GateWriter
}

type fleetWorld struct {
	t        *testing.T
	log      *fleetLog
	nodes    []*fleetNode
	register map[string]fleetStands
	signer   *recordseal.Signer
	verifier *recordseal.Verifier
	said     []string
	accepted []fleetAccepted
	ops      int
}

type fleetAccepted struct {
	by, op, what string
	seq          uint64
	created      time.Time
}

func (w *fleetWorld) say(format string, args ...any) {
	w.said = append(w.said, fmt.Sprintf(format, args...))
}

func newFleetWorld(t *testing.T, names ...string) *fleetWorld {
	w := &fleetWorld{t: t, log: &fleetLog{clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, register: map[string]fleetStands{}, signer: testSigner(t), verifier: testVerifier(t)}
	w.log.rebuild()
	for _, id := range names {
		w.join(id)
	}
	return w
}

func (w *fleetWorld) join(id string) *fleetNode {
	db, estate := storetest.OpenEstate(w.t, filepath.Join(w.t.TempDir(), id+".db"), store.Options{}, 1)
	w.t.Cleanup(func() { _ = db.Close() })
	n := &fleetNode{w: w, id: id, db: db, estate: estate, drained: make(chan struct{}, 1)}
	w.nodes = append(w.nodes, n)
	n.build()
	return n
}

func (w *fleetWorld) standing() statelog.StandingLog { return statelog.StandingOf(w.log, w.verifier) }

func (w *fleetWorld) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatalf("%v\n%s", err, strings.Join(w.said, "\n"))
	}
}

// build is the node started again on its rows.
func (n *fleetNode) build() {
	w, ctx := n.w, n.w.t.Context()
	w.t.Helper()
	spec := chatlet.Domain{}.Stream()
	cp, _, err := statelog.CheckpointOf(ctx, n.estate, spec.Name)
	w.must(err)
	created, _ := w.log.CreatedAt(ctx)
	n.runner, err = statelog.NewRunner(statelog.RunnerDeps{
		Domain: chatlet.Domain{}, Spec: spec, Verifier: w.verifier, Applier: chatlet.NewApplier(n.id, nil),
		Fetch: &fleetFetch{l: w.log}, Log: w.log, Node: n.db, DB: n.estate, Checkpoint: cp.At,
		CheckpointKeyedTo: cp.KeyedTo, CheckpointStoredAt: cp.StoredAt, NewestStoredAt: cp.NewestAt,
		CheckpointOpener: cp.Opener, StreamCreatedAt: created, NodeID: n.id,
		OnDrained: func() {
			select {
			case n.drained <- struct{}{}:
			default:
			}
		},
		Evicted: func(ctx context.Context, node string) (bool, error) {
			out, err := n.evictedOn(ctx, node)
			return out[node], err
		},
	})
	w.must(err)
	rows, err := chatlet.NewRows(n.estate.Reader(), spec)
	w.must(err)
	fence := chatlet.NewFence(n.estate.Reader(), n.id)
	fence.Floor = func(context.Context, uint32) (uint64, error) { return 0, nil }
	fence.Ends = func(ctx context.Context) (statelog.LogEnds, error) {
		first, last, err := w.log.Bounds(ctx)
		return statelog.LogEnds{First: first, Last: last}, err
	}
	fence.Committed = n.runner.Committed
	reserve, err := statelog.NewReserve(spec, func(context.Context) (statelog.Usage, error) { return statelog.Usage{}, nil })
	w.must(err)
	pub, err := statelog.NewPublisher(statelog.Deps{
		Domain: chatlet.Domain{}, Spec: spec, Log: w.log, Standings: w.log,
		Records: statelog.VerifiedLog{Log: w.log, Verifier: w.verifier}, Rows: rows, Fence: fence, Signer: w.signer,
		Gates: chatlet.NewGates(n.estate.Reader()), Waiter: fleetWaiter{n}, Voids: n.runner, Identity: n.runner,
		NodeID: n.id, Admission: reserve, Generation: func() uint32 { return n.runner.Committed().Generation },
		ResolveBudget: 300 * time.Millisecond,
	})
	w.must(err)
	n.gate, err = chatlet.NewGateWriter(chatlet.GateOptions{Publisher: pub})
	w.must(err)
	n.publish()
}

// fleetWaiter drives the node's own applier when a write waits for it.
type fleetWaiter struct{ n *fleetNode }

func (r fleetWaiter) Reached() statelog.Position { return r.n.runner.Reached() }
func (r fleetWaiter) WaitReached(ctx context.Context, p statelog.Position) error {
	if r.n.runner.Reached().Packed() >= p.Packed() {
		return nil
	}
	r.n.sync() //nolint:contextcheck // The applier runs under the test's context, never the waiter's.
	if r.n.runner.Reached().Packed() >= p.Packed() {
		return nil
	}
	return context.DeadlineExceeded
}
func (r fleetWaiter) WaitApplied(ctx context.Context, _ statelog.ScopeSet, p statelog.Position) error {
	return r.WaitReached(ctx, p)
}

// publish is the node's row on the register.
func (n *fleetNode) publish() {
	cp, found, err := statelog.CheckpointOf(n.w.t.Context(), n.estate, chatlet.Domain{}.Stream().Name)
	n.w.must(err)
	if found {
		n.w.register[n.id] = fleetStands{cp.At.Generation, cp.At.Seq, cp.StoredAt, cp.KeyedTo}
	}
}

// sync is a heartbeat and then the applier run until it has the log's end or stops.
func (n *fleetNode) sync() {
	w := n.w
	w.t.Helper()
	ctx := w.t.Context()
	created, first, last, _ := w.log.Span(ctx)
	_ = n.runner.ObserveStream(created)
	at := n.runner.Committed()
	if n.keyed(created) && at.Seq+1 < first {
		return // the trim passed it: it adopts
	}
	fleet := uint32(0)
	ids := slices.Sorted(maps.Keys(w.register))
	evicted, err := n.evictedOn(ctx, ids...)
	w.must(err)
	for id, r := range w.register {
		if id != n.id && !evicted[id] && sameLog(r.created, created) && n.keyed(created) {
			fleet = max(fleet, r.gen)
		}
	}
	n.runner.ObserveFleetGeneration(fleet)
	for n.runner.Stopped() == nil {
		n.follow(ctx)
		if at = n.runner.Committed(); at.Seq >= last {
			break
		}
	}
	n.publish()
}

// follow runs the applier until it has read the log to its end, or stops.
func (n *fleetNode) follow(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case <-n.drained:
	default:
	}
	done := make(chan error, 1)
	go func() { done <- n.runner.Run(ctx) }()
	select {
	case <-n.drained:
		cancel()
		<-done
	case <-done:
	}
}

func sameLog(a, b time.Time) bool { return statelog.IdentityOf(a, b, true) == statelog.StreamSame }

func (n *fleetNode) checkpoint(ctx context.Context) (statelog.Checkpoint, bool) {
	cp, found, err := statelog.CheckpointOf(ctx, n.estate, chatlet.Domain{}.Stream().Name)
	n.w.must(err)
	return cp, found
}

// keyed is whether the node's rows are of the live stream, or none.
func (n *fleetNode) keyed(created time.Time) bool {
	cp, found := n.checkpoint(n.w.t.Context())
	return !found || sameLog(cp.KeyedTo, created)
}

// evictedOn is internal/engine's stateLog.evictedOn.
func (n *fleetNode) evictedOn(ctx context.Context, nodes ...string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
	if err != nil {
		return nil, err
	}
	s, err := statelog.NewStandings(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), n.w.standing(), n.estate.Reader())
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		on, found, err := s.Evicted(ctx, node)
		if err != nil {
			return nil, err
		}
		if found {
			out[node] = on
			continue
		}
		for _, row := range rows {
			if row.NodeID == node {
				out[node] = !row.Back
			}
		}
	}
	return out, nil
}

// rows is who the node's rows alone hold evicted.
func (n *fleetNode) rows() map[string]bool {
	out := map[string]bool{}
	rows, err := chatlet.Domain{}.Evictions(n.w.t.Context(), n.estate.Reader())
	n.w.must(err)
	for _, row := range rows {
		out[row.NodeID] = !row.Back
	}
	return out
}

func (n *fleetNode) holdsOp(op string) bool {
	var count int
	n.w.must(n.estate.Read(n.w.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(n.w.t.Context(), `SELECT COUNT(*) FROM chat_ops WHERE op_id = ?`, op).Scan(&count)
	}))
	return count > 0
}

// ---- the gestures ------------------------------------------------------ //

var fleetOperator = chatlet.Actor{Handle: "founder", Kind: chatlet.AuthorOperator, OperatorID: "founder"}

func (n *fleetNode) gates(node string, readmit bool, op string) (statelog.Result, error) {
	w := n.w
	created, _ := w.log.CreatedAt(w.t.Context())
	_ = n.runner.ObserveStream(created)
	what := "evict"
	call := n.gate.EvictNode
	if readmit {
		what, call = "readmit", n.gate.ReadmitNode
	}
	res, err := call(w.t.Context(), fleetOperator, op, node)
	var no *statelog.Unavailable
	switch {
	case errors.As(err, &no):
		w.say("  %s %ss %s: refused %s (dropped %v): %s", n.id, what, node, no.Reason, no.Dropped, no.Detail)
	case err != nil:
		w.say("  %s %ss %s: error %v", n.id, what, node, err)
	default:
		w.say("  %s %ss %s: %s at %v afterReanchor=%v", n.id, what, node, res.Outcome, res.Position, res.AfterReanchor)
		if res.Outcome == statelog.OutcomeApplied || res.Outcome == statelog.OutcomePending {
			w.accepted = append(w.accepted, fleetAccepted{n.id, op, what + " " + node, res.Position.Seq, created})
		}
	}
	return res, err
}

func (w *fleetWorld) op() string {
	w.ops++
	return statelog.NewOpID(w.log.clock, "gate-"+strconv.Itoa(w.ops))
}

type fleetStream struct {
	statelog.VerifiedLog
	l      *fleetLog
	signer *recordseal.Signer
}

func (r fleetStream) Append(ctx context.Context, subject, id string, expect *uint64, body []byte) (uint64, bool, error) {
	return r.l.Append(ctx, subject, id, expect, r.signer.Seal(body))
}
func (r fleetStream) LastSeq(ctx context.Context, s string) (uint64, bool, error) {
	return r.l.LastSeq(ctx, s)
}
func (r fleetStream) CreatedAt(ctx context.Context) (time.Time, error) { return r.l.CreatedAt(ctx) }

func (r fleetStream) Next(ctx context.Context, filter string, from uint64) (uint64, bool, error) {
	return r.l.Next(ctx, filter, from)
}
func (r fleetStream) Span(ctx context.Context) (time.Time, uint64, uint64, error) {
	return r.l.Span(ctx)
}

type fleetReset struct{}

func (fleetReset) Reset(context.Context, uint64) error { return nil }

// fleetPast is internal/engine's pastRows.
type fleetPast struct {
	own            uint32
	keyed, created time.Time
	rebuilt        bool
}

func (p fleetPast) after() uint32 {
	if p.rebuilt {
		return 0
	}
	return p.own
}
func (p fleetPast) passed(at fleetStands) bool {
	if sameLog(at.created, p.created) {
		return at.gen > p.after()
	}
	return p.rebuilt && at.gen > p.own
}
func (p fleetPast) overtakenBy(at fleetStands) bool {
	switch {
	case sameLog(at.created, p.created):
		return at.gen > p.after()
	case !p.rebuilt:
		return false
	case at.created.IsZero() || sameLog(at.created, p.keyed):
		return at.gen > p.own
	}
	return at.gen > 0 && (p.own == 0 || at.created.UnixNano() > p.keyed.UnixNano())
}

// inputs is internal/engine's reanchorInputs, over the model's register.
func (n *fleetNode) inputs(ctx context.Context) (statelog.ReanchorInputs, error) {
	w, d, spec := n.w, chatlet.Domain{}, chatlet.Domain{}.Stream()
	enc := chatlet.GenerationRecord{}
	db := n.estate.Reader()
	created, first, last, _ := w.log.Span(ctx)
	cp, _ := n.checkpoint(ctx)
	in := statelog.ReanchorInputs{Node: n.id, Stream: spec.Name, StreamCreatedAt: created, KeyedTo: cp.KeyedTo,
		FirstSeq: first, LastSeq: last, Generation: cp.At.Generation, Position: cp.At.Seq, ClaimsIdentity: true, RegisterReadable: true}
	var err error
	if _, in.Diverged, err = statelog.CheckpointDiverged(ctx, w.log, cp, nil); err != nil {
		return in, err
	}
	in.Diverged = in.Diverged || n.runner.Diverged()
	if in.Opener = cp.Opener.Seq; in.Opener > 0 {
		stands := cp
		stands.Opener = statelog.Opener{}
		_, another, err := statelog.CheckpointDiverged(ctx, w.log, stands, nil)
		if err != nil {
			return in, err
		}
		earlier, err := statelog.EarlierOpeners(ctx, db, cp)
		if err != nil {
			return in, err
		}
		with, err := statelog.LostWith(ctx, w.log, cp, earlier, last, nil)
		if err != nil {
			return in, err
		}
		in.Repeats = statelog.RepeatOf(cp, with, statelog.LogEnds{First: first, Last: last}, another)
	}
	past := fleetPast{in.Generation, in.KeyedTo, created, statelog.IdentityOf(in.KeyedTo, created, true) != statelog.StreamSame}
	through := in.Generation
	var candidates []string
	for id, at := range w.register {
		if id != n.id && (at.gen >= in.Generation || past.overtakenBy(at)) {
			candidates = append(candidates, id)
			through = max(through, at.gen)
		}
	}
	openers, err := statelog.GenerationOpeners(ctx, d, spec, enc, w.standing(), past.after(), through)
	if err != nil {
		return in, err
	}
	standings, err := statelog.NewStandings(ctx, d, spec, w.standing(), db)
	if err != nil {
		return in, err
	}
	rebuilt, err := standings.Rebuilt(ctx)
	if err != nil {
		return in, err
	}
	in.Trimmed, in.Unplaced = rebuilt.Trimmed, rebuilt.Unplaced
	for _, gen := range rebuilt.Dropped {
		delete(openers, gen)
		in.Abandon(gen)
	}
	for _, writer := range openers {
		if writer != "" && writer != n.id {
			candidates = append(candidates, writer)
		}
	}
	evicted, err := n.evictedOn(ctx, candidates...)
	if err != nil {
		return in, err
	}
	for _, id := range slices.Sorted(maps.Keys(w.register)) {
		at := w.register[id]
		if id == n.id || evicted[id] || at.gen != in.Generation ||
			(!in.KeyedTo.IsZero() && !sameLog(at.created, in.KeyedTo)) {
			continue
		}
		on, err := statelog.HoldsRecord(ctx, w.log, at.seq, at.stored)
		if err != nil {
			return in, err
		}
		if on {
			continue
		}
		in.Ahead = append(in.Ahead, statelog.GivenUp{Node: id, Generation: at.gen, Seq: at.seq, StoredAt: at.stored})
		if at.seq > in.Highest {
			in.Highest, in.HighestPeer = at.seq, id
		}
	}
	for id, at := range w.register {
		if evicted[id] && past.passed(at) {
			in.Abandon(at.gen)
		}
	}
	live := map[string]bool{}
	for id, at := range w.register {
		if past.overtakenBy(at) {
			live[id] = sameLog(at.created, created)
		}
	}
	for _, writer := range openers {
		live[writer] = true
	}
	for _, id := range slices.Sorted(maps.Keys(live)) {
		switch {
		case id == "" || id == n.id || evicted[id]:
		case live[id]:
			in.ReanchoredPeers = append(in.ReanchoredPeers, id)
		default:
			in.FurtherOnDeleted = append(in.FurtherOnDeleted, statelog.FurtherPeer{Node: id, Level: w.register[id].gen < past.own})
		}
	}
	for gen, writer := range openers {
		if evicted[writer] {
			in.Abandon(gen)
		} else if slices.Contains(in.ReanchoredPeers, writer) {
			in.PassedAt = max(in.PassedAt, gen)
		}
	}
	for _, id := range in.ReanchoredPeers {
		if at := w.register[id]; sameLog(at.created, created) {
			in.PassedAt = max(in.PassedAt, at.gen)
			in.Passed = append(in.Passed, statelog.GivenUp{Node: id, Generation: at.gen, Seq: at.seq, StoredAt: at.stored})
		}
	}
	if in.Through, err = statelog.WentThrough(ctx, db, d, spec, enc, w.standing(), in.Generation); err != nil {
		return in, err
	}
	which, _, _ := in.Case()
	if which != statelog.ReanchorRestored && which != statelog.ReanchorRepeated {
		return in, nil
	}
	next := max(in.Generation, in.Abandoned) + 1
	opened, own, err := statelog.OwnGeneration(ctx, d, spec, enc, w.standing(), next, n.id)
	if err != nil {
		return in, err
	}
	bound := in.LastSeq
	if own {
		in.Opened, bound = opened, opened-1
	}
	if which == statelog.ReanchorRepeated {
		in.Unheld, err = statelog.VoidedTail(ctx, d, spec, enc, w.standing(), statelog.RepeatVoids{From: in.Repeats.From,
			Opens: next, After: in.Position, Last: bound, Node: n.id, Evicted: n.peerEvicted})
		return in, err
	}
	in.Unheld, err = statelog.UnheldTail(ctx, d, spec, db, w.standing(), in.Generation, in.FirstSeq, bound)
	return in, err
}

func (n *fleetNode) peerEvicted(ctx context.Context, node string) (bool, error) {
	out, err := n.evictedOn(ctx, node)
	return out[node], err
}

// errDry stops a re-anchor that would have gone on.
var errDry = errors.New("this re-anchor would go on")

// fleetDry is a log and a consumer a re-anchor may not write.
type fleetDry struct{ fleetStream }

func (fleetDry) Append(context.Context, string, string, *uint64, []byte) (uint64, bool, error) {
	return 0, false, errDry
}
func (fleetDry) Reset(context.Context, uint64) error { return errDry }

// would is whether a re-anchor here goes on, with nothing written.
func (n *fleetNode) would(force bool) bool {
	in, err := n.inputs(n.w.t.Context())
	n.w.must(err)
	dry := fleetDry{n.stream()}
	_, err = statelog.Reanchor(n.w.t.Context(), n.reanchorDeps(dry, dry), in, fleetGuard(in, force))
	return errors.Is(err, errDry)
}

func (n *fleetNode) stream() fleetStream {
	return fleetStream{statelog.VerifiedLog{Log: n.w.log, Verifier: n.w.verifier}, n.w.log, n.w.signer}
}

func fleetGuard(in statelog.ReanchorInputs, force bool) statelog.ReanchorGuard {
	return statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Discard: true, Force: force}
}

func (n *fleetNode) reanchorDeps(stream statelog.ReanchorStream, consumer statelog.ReanchorConsumer) statelog.ReanchorDeps {
	return statelog.ReanchorDeps{Domain: chatlet.Domain{}, Spec: chatlet.Domain{}.Stream(), Stream: stream,
		Record: chatlet.GenerationRecord{}, Consumer: consumer, Runner: n.runner,
		Evicted: chatlet.NewFence(n.estate.Reader(), n.id).Evicted, PeerEvicted: n.peerEvicted,
		Evictions: func(ctx context.Context) ([]statelog.EvictionRow, error) {
			return chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
		},
		Readers: func(context.Context) (statelog.LogReaders, error) { return nil, nil },
		DB:      n.estate, By: "ops", ByKind: iam.ActorHuman, OperatorID: "session:ops", NodeID: n.id}
}

func (n *fleetNode) reanchors(force bool) error {
	w, ctx := n.w, n.w.t.Context()
	in, err := n.inputs(ctx)
	w.must(err)
	plan, err := statelog.Reanchor(ctx, n.reanchorDeps(n.stream(), fleetReset{}), in, fleetGuard(in, force))
	if err != nil {
		w.say("  %s re-anchors: refused: %.900s", n.id, err)
		return err
	}
	w.say("  %s re-anchors (%s) into %d from %d at %d", n.id, plan.Case, plan.Generation, plan.From, plan.Cursor)
	n.build()
	return nil
}

var fleetTables = []string{"chat_evictions", "chat_ops", "chat_log_generations", "statelog_cursor", "statelog_anchor",
	"statelog_consumed", "statelog_reanchored"}

// adopts installs from's rows, as a snapshot of them does.
func (n *fleetNode) adopts(from *fleetNode) {
	w, ctx := n.w, n.w.t.Context()
	w.must(n.estate.Tx(ctx, func(tx *sql.Tx) error {
		for _, table := range fleetTables {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return err
			}
			var cols []string
			var all [][]any
			if err := from.estate.Read(ctx, func(src *sql.Tx) error {
				rows, err := src.QueryContext(ctx, "SELECT * FROM "+table)
				if err != nil {
					return err
				}
				defer func() { _ = rows.Close() }()
				all = nil
				if cols, err = rows.Columns(); err != nil {
					return err
				}
				for rows.Next() {
					row := make([]any, len(cols))
					into := make([]any, len(cols))
					for i := range row {
						into[i] = &row[i]
					}
					if err := rows.Scan(into...); err != nil {
						return err
					}
					all = append(all, row)
				}
				return rows.Err()
			}); err != nil {
				return err
			}
			for _, row := range all {
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+" ("+strings.Join(cols, ",")+") VALUES (?"+
					strings.Repeat(",?", len(cols)-1)+")", row...); err != nil {
					return fmt.Errorf("%s: %w", table, err)
				}
			}
		}
		return nil
	}))
	n.build()
}

// ---- what is compared -------------------------------------------------- //

type fleetAt struct {
	live    bool
	stopped bool
	gen     uint32
	seq     uint64
}

func (n *fleetNode) stands() fleetAt {
	created, _ := n.w.log.CreatedAt(n.w.t.Context())
	cp, _ := n.checkpoint(n.w.t.Context())
	return fleetAt{n.keyed(created), n.runner.Stopped() != nil, cp.At.Generation, cp.At.Seq}
}

func (w *fleetWorld) line() string {
	var b strings.Builder
	created, first, last, _ := w.log.Span(w.t.Context())
	fmt.Fprintf(&b, "log %d..%d", first, last)
	_ = created
	for _, n := range w.nodes {
		at := n.stands()
		mark := ""
		if !at.live {
			mark = "/deleted"
		}
		if at.stopped {
			mark += "/stopped"
		}
		var out []string
		for id, e := range n.rows() {
			if e {
				out = append(out, id)
			}
		}
		slices.Sort(out)
		fmt.Fprintf(&b, " | %s %d@%d%s rows evict %v", n.id, at.gen, at.seq, mark, out)
	}
	return b.String()
}

// truths are the nodes that applied the whole log at the newest generation any node stands at on it.
func (w *fleetWorld) truths() []*fleetNode {
	_, _, last, _ := w.log.Span(w.t.Context())
	top := uint32(0)
	for _, n := range w.nodes {
		if at := n.stands(); at.live {
			top = max(top, at.gen)
		}
	}
	var out []*fleetNode
	for _, n := range w.nodes {
		if at := n.stands(); at.live && !at.stopped && at.gen == top && at.seq == last && last > 0 {
			out = append(out, n)
		}
	}
	return out
}

// judge compares every reading with the rows of who applied it all.
func (w *fleetWorld) judge() (found []string) {
	ctx := w.t.Context()
	created, first, last, _ := w.log.Span(ctx)
	ids := []string{}
	for _, n := range w.nodes {
		ids = append(ids, n.id)
	}
	for _, m := range w.truths() {
		truth := m.rows()
		for _, n := range w.nodes {
			if n == m {
				continue
			}
			reads, err := n.evictedOn(ctx, ids...)
			w.must(err)
			at := n.stands()
			how := "level"
			switch {
			case !at.live:
				how = "rebuilt"
			case at.stopped || at.gen < m.stands().gen:
				how = "passed"
			case at.seq < m.stands().seq:
				how = "behind"
			}
			if at.live && at.seq > last {
				// Past the end of a log restored from an older copy: which rows go on is what
				// the reanchor decides.
				continue
			}
			unread := uint64(1)
			if at.live {
				unread = at.seq + 1
			}
			for _, x := range ids {
				if unread < first && !reads[x] {
					// THE STRICT SIDE: what the trim removed unread can have evicted x, and a
					// node that can't tell counts it.
					continue
				}
				if reads[x] != truth[x] {
					found = append(found, fmt.Sprintf("READS %s: %s reads %s evicted=%v, %s's rows say %v", how, n.id, x, reads[x], m.id, truth[x]))
				}
			}
		}
		for _, a := range w.accepted {
			if sameLog(a.created, created) && a.seq <= m.stands().seq && !m.holdsOp(a.op) {
				if _, _, _, held, _ := w.log.At(ctx, a.seq); held && w.log.recs[a.seq-1].id == a.op && !w.voided(m, a.seq) {
					found = append(found, fmt.Sprintf("LOST: %s's %s at %d was accepted, and %s applied it nowhere", a.by, a.what, a.seq, m.id))
				}
			}
		}
	}
	return append(found, w.pastEachOther(ids)...)
}

// pastEachOther is every two nodes that may each re-anchor past the other: each re-anchor goes
// on, and each node reads the other evicted.
func (w *fleetWorld) pastEachOther(ids []string) (found []string) {
	reads := map[string]map[string]bool{}
	for _, n := range w.nodes {
		if at := n.stands(); at.live && !at.stopped || !n.would(false) {
			continue
		}
		out, err := n.evictedOn(w.t.Context(), ids...)
		w.must(err)
		reads[n.id] = out
	}
	for a, readsA := range reads {
		for b, readsB := range reads {
			if a < b && readsA[b] && readsB[a] {
				found = append(found, fmt.Sprintf("BOTH: %s and %s may each re-anchor past the other", a, b))
			}
		}
	}
	return found
}

// voided is whether m's own reanchors gave up the generation the gate at seq was written in.
func (w *fleetWorld) voided(m *fleetNode, seq uint64) bool {
	_, payload, _, _, err := w.standing().At(w.t.Context(), seq)
	w.must(err)
	env, err := chatlet.Domain{}.Envelope(payload)
	w.must(err)
	_, void := m.runner.Voided(env.Gen, seq, true)
	return void
}
