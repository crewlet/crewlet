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
	"github.com/crewlet/crewlet/internal/coord"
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
	mu    sync.Mutex
	reads int // how many records were asked for by their number
	// created and each record's instant are compared by [statelog.SameRecord] alone: rows, the register and a node's answer
	// keep them to a microsecond, the log to a nanosecond.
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
	// before runs once as the next append leaves, and after once it's answered.
	before, after func()
	// answers is how many more reads the broker answers before none, 0 for every one ([fleetLog.gone]).
	answers int
}

// errUnread is a read the broker didn't answer.
var errUnread = errors.New("the broker did not answer the read")

// gone is whether the broker answers this read no more: from the read [fleetLog.answers] runs out
// at, every one until that is 0 again. counted is a read that comes one at a time: the ones a walk
// asks for at once count for nothing, or which of them fails would be another one each run.
func (l *fleetLog) gone(counted bool) bool {
	if counted && l.answers > 1 {
		l.answers--
	}
	return l.answers == 1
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
	l.once(&l.before)
	seq, dup, err := l.put(subject, id, expect, body)
	l.once(&l.after)
	return seq, dup, err
}

// AppendAfter lands as the next record after end or not at all, compared with the log's end first as a
// broker does.
func (l *fleetLog) AppendAfter(_ context.Context, subject, id string, end uint64, body []byte) (uint64, bool, error) {
	l.once(&l.before)
	l.mu.Lock()
	moved := uint64(len(l.recs)) != end
	l.mu.Unlock()
	if moved {
		return 0, false, &natsjs.APIError{ErrorCode: natsjs.JSErrCodeStreamWrongLastSequence, Code: 400,
			Description: "wrong last sequence"}
	}
	first := uint64(0)
	seq, dup, err := l.put(subject, id, &first, body)
	l.once(&l.after)
	return seq, dup, err
}

func (l *fleetLog) once(hook *func()) {
	l.mu.Lock()
	run := *hook
	*hook = nil
	l.mu.Unlock()
	if run != nil {
		run()
	}
}

func (l *fleetLog) put(subject, id string, expect *uint64, body []byte) (uint64, bool, error) {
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
	if l.gone(true) {
		return 0, false, errUnread
	}
	seq := l.lastOn(subject)
	return seq, seq > 0, nil
}

func (l *fleetLog) Next(_ context.Context, filter string, from uint64) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gone(true) {
		return 0, false, errUnread
	}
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
	if l.gone(true) {
		return time.Time{}, 0, 0, errUnread
	}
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
	l.reads++
	if l.gone(false) {
		return "", nil, time.Time{}, false, errUnread
	}
	if seq < l.first || seq == 0 || seq > uint64(len(l.recs)) {
		return "", nil, time.Time{}, false, nil
	}
	r := l.recs[seq-1]
	return r.subject, r.frame, r.at, r.subject != "", nil
}

// lost is whether the log holds nothing at seq although that lies between its two ends.
func (l *fleetLog) lost(seq uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return seq >= max(l.first, 1) && seq <= uint64(len(l.recs)) && l.recs[seq-1].subject == ""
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
	// empty is called by a fetch that found nothing more on the log.
	empty func()
}

func (f *fleetFetch) Fetch(ctx context.Context, most, _ int, _ time.Duration) ([]statelog.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l.mu.Lock()
	var out []statelog.Message
	for f.next = max(f.next, f.l.first, 1); f.next <= uint64(len(f.l.recs)) && len(out) < most; f.next++ {
		r := f.l.recs[f.next-1]
		if r.subject == "" {
			continue // the broker lost it
		}
		out = append(out, statelog.Message{Seq: f.next, StoredAt: r.at, Payload: r.frame, Ack: func() error { return nil }})
	}
	f.l.mu.Unlock()
	if len(out) == 0 {
		f.empty()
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
	opener  statelog.Opener
	stood   coord.StoodIn
	left    time.Time       // on a trim's row, the record after it
	opened  statelog.Opener // and what opened the trimming node's generation
	silent  bool            // it says that it asks nothing of what it had read

	unplaced bool // it can't say where its rows are, so the place is the last it says it had read to
}

// row is s as the register says it.
func (s fleetStands) row() coord.DomainPosition {
	if s.unplaced {
		return coord.DomainPosition{Unplaced: true, Stood: s.stood}
	}
	return coord.DomainPosition{Generation: s.gen, Seq: s.seq, StreamCreatedAt: s.created, CheckpointStoredAt: s.stored,
		OpenerSeq: s.opener.Seq, OpenerStoredAt: s.opener.StoredAt, Stood: s.stood}
}

type fleetNode struct {
	w      *fleetWorld
	id     string
	db     *store.DB
	estate store.ReplicatedHandle

	// evicts is whom a question of n takes as evicted already ([fleetNode.onceEvicted]).
	evicts []string

	// faulty makes a step of n's re-anchors fail, nil for none.
	faulty func(*statelog.ReanchorDeps)
	runner *statelog.Runner
	// drained is told as the applier has read the log to its end, or to a record the log lost
	// ([fleetNode.atHole]).
	drained chan struct{}
	// failing is told as the applier only fails ([fleetApplier]).
	failing chan error
	// haltedBy is the record it can't get past, in a world that lets one stand ([fleetWorld.letStand]).
	haltedBy error
	// fails is what each record fails on here, nil for none: a disk.
	fails error
	// failed is how often in a row the applier failed on the record at failedAt since it was started. OF ONE RECORD, since a good one
	// fetched with it is applied again before each try.
	failed   int
	failedAt uint64
	gate     *chatlet.GateWriter
	pub      *statelog.Publisher
	// astray is whether the rows hold what a restored log lost ([fleetWorld.shorten]), and shared
	// the last sequence up to which they are still this log's.
	astray bool
	shared uint64
	// line is the log these rows are of where they are astray: a longer copy can bring more of it back.
	line []fleetRecord
	// took is the gates whose outcome the rows have by a reanchor ([fleetWorld.taken]), whatever
	// they or their peers decided of the same node since.
	took map[string]bool
	// left is the gates that landed while the rows had left the line their writer stood on, and
	// given the ones a reanchor gave up with their generation: the rows forget either with the next.
	left, given map[string]bool
	// wentOn is the sequence of the record the last re-anchor of these rows was answered with, 0
	// for none on the log as it is now.
	wentOn uint64
	walks  statelog.GoneWalks
	// was is the rows n had when its database was last replaced, and follows whether n went on in
	// a generation that stood open since ([fleetWorld.asBefore]); neither once it took a peer's.
	was     *fleetNode
	follows bool
	// unsaid is what n's operator was told as it went on in a generation another node opened, until
	// its rows have read that ([fleetNode.dropsUnsaid]).
	unsaid *fleetUnsaid
	// had is the rooms in the rows that n had since it last took a peer's, before its database was
	// replaced, and went what its operator was told as it last re-anchored ([fleetNode.wentWithout]).
	had  map[string]bool
	went *fleetWent
}

// fleetWent is a re-anchor that was done on the log created then: up to which record of it something
// was named as given up, whether the operator gave the force flag, and who was evicted when they decided, with
// how many of such nodes' records the answer counts as void: the re-anchor's own record can make the eviction void.
type fleetWent struct {
	created time.Time
	upTo    uint64
	forced  bool
	gone    []string
	void    int
}

type fleetShown struct {
	id, by string
	at     time.Time // a restore gives a generation's number, and its record's id, out again
}

// fleetRoom is a room as it was opened, applied once its writer's own rows held it, and given once
// somebody was told that it's gone.
type fleetRoom struct {
	by, op, name   string
	seq            uint64
	created        time.Time
	applied, given bool
	// lost is that a restore took it off the log, and answered how many gates had been accepted by then.
	lost     bool
	answered int
	// shown is the generation records written from rows that held it, and by whom.
	shown []fleetShown
}

// fleetUnsaid is the records of the log created then after one and up to another, of which nobody
// was told that any is dropped but for given of nodes evicted before.
type fleetUnsaid struct {
	created     time.Time
	after, last int
	given       int
}

// fleetLoss is a record that the log lost, and how many gates had been accepted by then.
type fleetLoss struct {
	seq   uint64
	at    time.Time
	gates int
}

type fleetWorld struct {
	// letStand is whether a node whose applier only fails is left there, and the case goes on.
	letStand bool
	// lastSaid is when each node whose row in the register can't be read any more wrote it.
	lastSaid map[string]time.Time

	t        *testing.T
	log      *fleetLog
	nodes    []*fleetNode
	copies   []*fleetNode // [fleetNode.copied]
	register map[string]fleetStands
	unread   bool                    // the register can't be read, by a verb
	damaged  []string                // whose rows there can't be read, by a verb
	older    bool                    // rows are written by a build that doesn't say where a node stood
	facts    statelog.ReanchorInputs // what the last verb was decided from
	signer   *recordseal.Signer
	verifier *recordseal.Verifier
	said     []string
	accepted []fleetAccepted
	rooms    []*fleetRoom
	losses   []fleetLoss
	outs     int // how many nodes were left alone, evicted by one evicted itself
	// evicts is every eviction that landed, taken or not, and opened how many had as each
	// generation's record did.
	evicts []fleetEviction
	opened map[uint32]int
	passed map[uint32]fleetPassed
	// unasked is every node that a re-anchor without the force flag brought onto a log that holds
	// it evicted, or did ([fleetWorld.evictedBefore]), and its operator was told of no such thing.
	unasked []string
	ops     int
	// floor is what the last trim published, and quiet the nodes whose heartbeat reaches the
	// register no more: their rows there stay as they were.
	floor fleetStands
	quiet map[string]bool
	// floorBy published it, floors is every one before, floorUnread why a verb can't read it, and
	// floorStays that a restore of the log leaves it: a whole broker's brings back that of the copy.
	floorBy     string
	floors      []fleetFloor
	floorUnread error
	floorStays  bool
	// floorSilent is a trim whose row doesn't say which record it removed last, and floorDown a store
	// that can't be asked.
	floorSilent, floorDown bool
	// floorAsked is told each time that such a store is asked.
	floorAsked func()
	// runs is every node a re-anchor finds running beside it, and seenUnread that it can't tell.
	runs       map[string]bool
	seenUnread bool
	// hasty is an operator who readmits whom they evicted as soon as the other one has re-anchored, and tooEarly how often that was
	// refused.
	hasty    bool
	tooEarly int
	// asks is that the nodes ask what they had read, nil for a fleet whose nodes don't.
	asks *fleetAsks
}

// fleetFloor is what a trim published while the log ended at seq at.
type fleetFloor struct {
	fleetStands
	by string
	at int
}

type fleetAccepted struct {
	by, op, what string
	seq          uint64
	created      time.Time
	// live is whether its writer's rows were of that log, and not of one deleted before it, and
	// past the generations they had passed ([fleetNode.past]).
	live bool
	past map[uint32]bool
	// applied is whether it was answered so, in generation gen, and given whether an operator has
	// gone past its writer under the force flag since. abandoned is whether that gave up the very
	// generation it was written in: rows say so only until their next reanchor.
	applied, given bool
	abandoned      bool
	gen            uint32
}

// fleetPassed is a generation as its record landed on a log: how many gates had been accepted,
// and whether its operator gave the force flag.
type fleetPassed struct {
	created time.Time
	gates   int
	forced  bool
}

type fleetEviction struct {
	node    string
	created time.Time
}

func (w *fleetWorld) say(format string, args ...any) {
	w.said = append(w.said, fmt.Sprintf(format, args...))
}

func newFleetWorld(t *testing.T, names ...string) *fleetWorld {
	w := &fleetWorld{t: t, log: &fleetLog{clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		register: map[string]fleetStands{}, opened: map[uint32]int{}, quiet: map[string]bool{},
		passed: map[uint32]fleetPassed{}, signer: testSigner(t), verifier: testVerifier(t)}
	w.log.rebuild()
	for _, id := range names {
		w.join(id)
	}
	return w
}

func (w *fleetWorld) join(id string) *fleetNode {
	db, estate := storetest.OpenEstate(w.t, filepath.Join(w.t.TempDir(), id+".db"), store.Options{}, 1)
	w.t.Cleanup(func() { _ = db.Close() })
	n := &fleetNode{w: w, id: id, db: db, estate: estate, drained: make(chan struct{}, 1), failing: make(chan error, 1), took: map[string]bool{},
		left: map[string]bool{}, given: map[string]bool{}}
	w.nodes = append(w.nodes, n)
	n.build()
	return n
}

func (w *fleetWorld) standing() statelog.StandingLog { return statelog.StandingOf(w.log, w.verifier) }

// untrimmed is the log with what the trim removed, which no node can read and the judge can: a
// trim changes nobody's standing.
func (w *fleetWorld) untrimmed() *fleetLog {
	return &fleetLog{created: w.log.created, first: 1, recs: w.log.recs}
}

func (w *fleetWorld) whole() statelog.StandingLog {
	return statelog.StandingOf(w.untrimmed(), w.verifier)
}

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
		Domain: chatlet.Domain{}, Spec: spec, Verifier: w.verifier, Applier: &fleetApplier{Applier: chatlet.NewApplier(n.id, nil), n: n},
		Fetch: &fleetFetch{l: w.log, empty: n.atHole}, Log: w.log, Node: n.db, DB: n.estate, Checkpoint: cp.At,
		CheckpointKeyedTo: cp.KeyedTo, CheckpointStoredAt: cp.StoredAt, NewestStoredAt: cp.NewestAt,
		CheckpointOpener: cp.Opener, StreamCreatedAt: created, NodeID: n.id,
		Removed: w.removed,
		OnDrained: func() {
			select {
			case n.drained <- struct{}{}:
			default:
			}
		},
		Evicted: func(ctx context.Context, node string) (bool, error) {
			out, err := n.goneOn(ctx, false, node)
			return out[node], err
		},
	})
	w.must(err)
	rows, err := chatlet.NewRows(n.estate.Reader(), spec)
	w.must(err)
	fence := chatlet.NewFence(n.estate.Reader(), n.id)
	fence.Floor = func(_ context.Context, gen uint32) (uint64, error) {
		// THE PUBLISHED FLOOR ALONE, of whichever node's trim: where a node's rows stand is no floor.
		if w.floor.gen > gen && sameLog(w.floor.created, n.runner.StreamCreatedAt()) {
			return 0, fmt.Errorf("%w: a trim published it at %d and this node is on %d", statelog.ErrFloorAhead, w.floor.gen, gen)
		}
		if w.floor.gen == gen && sameLog(w.floor.created, n.runner.StreamCreatedAt()) {
			return w.floor.seq, nil
		}
		return 0, nil
	}
	fence.Ends = func(ctx context.Context) (statelog.LogEnds, error) {
		first, last, err := w.log.Bounds(ctx)
		ends := statelog.LogEnds{First: first, Last: last}
		if err == nil {
			_, err = n.runner.VerifyCheckpointWithin(ctx, ends) // as internal/engine's read of a log's ends has it
		}
		return ends, err
	}
	fence.Committed = n.runner.Committed
	reserve, err := statelog.NewReserve(spec, func(context.Context) (statelog.Usage, error) { return statelog.Usage{}, nil })
	w.must(err)
	n.pub, err = statelog.NewPublisher(statelog.Deps{
		Domain: chatlet.Domain{}, Spec: spec, Log: w.log, Standings: w.log, Peers: w.standsOn,
		Records: statelog.VerifiedLog{Log: w.log, Verifier: w.verifier}, Rows: rows, Fence: fence, Signer: w.signer,
		Gates: chatlet.NewGates(n.estate.Reader()), Waiter: fleetWaiter{n}, Voids: n.runner, Identity: n.runner,
		NodeID: n.id, Admission: reserve, Generation: func() uint32 { return n.runner.Committed().Generation },
		ResolveBudget: 300 * time.Millisecond,
	})
	w.must(err)
	n.gate, err = chatlet.NewGateWriter(chatlet.GateOptions{Publisher: n.pub})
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

// publish is the node's row on the register, an empty database's at 0 of the log it reads, as the engine's is.
func (n *fleetNode) publish() {
	cp, found, err := statelog.CheckpointOf(n.w.t.Context(), n.estate, chatlet.Domain{}.Stream().Name)
	n.w.must(err)
	if !found {
		cp.KeyedTo = n.runner.KeyedTo()
	}
	if !n.w.quiet[n.id] {
		now, err := statelog.StoodIn(n.w.t.Context(), n.estate, chatlet.Domain{})
		n.w.must(err)
		n.w.register[n.id] = fleetStands{gen: cp.At.Generation, seq: cp.At.Seq, stored: cp.StoredAt, created: cp.KeyedTo,
			opener: cp.Opener, stood: statelog.StoodSince(n.w.register[n.id].stood, now, n.w.log.created)}
		if at := n.w.register[n.id]; n.w.asks != nil {
			if at.silent = !n.asking(); !at.silent {
				at.stood = n.w.asks.known[n.id].Stood
			}
			n.w.register[n.id] = at
		}
		if at := n.w.register[n.id]; n.w.older {
			at.stood = coord.StoodIn{}
			n.w.register[n.id] = at
		}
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
		if w.asks != nil {
			n.judgeRead()
			n.publish()
		}
		return // the trim passed it: it adopts
	}
	fleet := uint32(0)
	ids := slices.Sorted(maps.Keys(w.register))
	evicted, err := n.goneOn(ctx, false, ids...)
	w.mustJudge(err)
	for id, r := range w.register {
		if id != n.id && !evicted[id] && sameLog(r.created, created) && n.keyed(created) {
			fleet = max(fleet, r.gen)
		}
	}
	n.runner.ObserveFleetGeneration(fleet)
	// NOBODY STANDS PAST IT ANY MORE, by the register and by the log: it goes on from its rows, as
	// internal/engine's heartbeat has it.
	given := uint32(0)
	for id, r := range w.register {
		if evicted[id] && sameLog(r.created, created) && n.keyed(created) {
			given = max(given, r.gen)
		}
	}
	_, _, err = n.runner.RecheckPassed(ctx, statelog.GenerationHolders{Fleet: fleet, Evicted: given, Log: w.log,
		Runs: func(context.Context, string) (bool, error) { return true, nil },
		Openers: func(ctx context.Context, above uint32) (map[uint32]string, error) {
			return statelog.GenerationOpeners(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), chatlet.GenerationRecord{},
				w.standing(), above)
		}})
	w.mustJudge(err)
	if n.runner.StopLifted() {
		n.build()
	}
	n.runner.ObserveEnd(n.runner.Stance(), last)
	for n.runner.Stopped() == nil && !n.pastEnd() {
		n.follow(ctx)
		if at = n.runner.Committed(); at.Seq >= last || w.log.lost(at.Seq+1) || n.haltedBy != nil {
			break
		}
	}
	n.runner.ObserveGap(n.gap())
	n.dropsUnsaid(created)
	for _, room := range w.rooms {
		room.applied = room.applied || room.by == n.id && n.holdsOp(room.op)
	}
	n.judgeRead()
	n.wentWithout(created)
	n.publish()
}

// wentWithout finds the rooms somebody was told are applied and n's rows went on without, where its
// operator was told of no such thing. ONE THE LOG STILL HOLDS is named as given up, whoever wrote it:
// that its writer is evicted says nothing of what it had been told. One it doesn't is asked about where
// n's own rows had it, and a generation record on the log was written from rows that did: nothing else
// shows that it ever was. Mutation: let the eviction of its writer answer for one that the log holds.
func (n *fleetNode) wentWithout(created time.Time) {
	w, went := n.w, n.went
	if went == nil || !n.up() {
		return
	}
	if n.went = nil; !statelog.SameRecord(went.created, created) {
		return
	}
	var writers []string
	for _, room := range w.rooms {
		writers = append(writers, room.by)
		for _, by := range room.shown {
			writers = append(writers, by.by)
		}
	}
	evicted, err := n.evictedOn(w.t.Context(), writers...)
	w.mustJudge(err)
	rooms, rows := n.rooms(), n.rows()
	for _, room := range w.rooms {
		if !room.applied || room.given || n.holdsOp(room.op) || slices.Contains(rooms, room.name) {
			continue
		}
		on := func(is func(fleetRecord) bool) bool {
			at := slices.IndexFunc(w.log.recs, is)
			return at >= 0 && uint64(at)+1 >= w.log.first
		}
		held := sameLog(room.created, created) && on(func(rec fleetRecord) bool { return rec.id == room.op })
		// AN EVICTED NODE'S RECORD shows nothing that its eviction didn't give up.
		shows := func(by fleetShown) bool {
			return on(func(rec fleetRecord) bool { return rec.id == by.id && statelog.SameRecord(rec.at, by.at) }) &&
				(by.by == n.id || !evicted[by.by])
		}
		switch {
		case !held && (!n.had[room.op] || !slices.ContainsFunc(room.shown, shows)):
			continue
		case !held && (evicted[room.by] || rows[room.by]):
		case held && went.void > 0 && slices.Contains(went.gone, room.by):
			went.void-- // IN THE COUNT that the answer gives, as many as there are
		case held && room.seq <= went.upTo || !held && went.forced:
		default:
			w.unasked = append(w.unasked, fmt.Sprintf("LOST: %s was told that its %s at %d is applied, and %s went on without it "+
				"with nobody told", room.by, room.name, room.seq, n.id))
		}
		room.given = true
	}
}

// dropsUnsaid finds the rooms that n's rows went past without, where its operator went on in another
// node's generation and was told of no such thing. BY WHAT THE ROWS HOLD, never by who was evicted.
func (n *fleetNode) dropsUnsaid(created time.Time) {
	u, w := n.unsaid, n.w
	if u == nil || n.runner.Stopped() != nil {
		return
	}
	if n.unsaid = nil; !statelog.SameRecord(u.created, created) || len(w.log.recs) < u.last {
		return
	}
	var gone []string
	for i := u.after; i < u.last; i++ {
		body, err := statelog.OpenRecord(w.verifier, w.log.recs[i].frame)
		w.must(err)
		env, err := chatlet.Domain{}.Envelope(body)
		w.must(err)
		if !(chatlet.Domain{}).NodeGate(env) && !strings.HasPrefix(w.log.recs[i].subject, openerSubject) && !n.holdsOp(env.OpID) {
			gone = append(gone, fmt.Sprintf("%s's at %d", env.Writer, i+1))
		}
	}
	if len(gone) > u.given {
		w.unasked = append(w.unasked, fmt.Sprintf("UNSAID: %s went on without %v, and was told of %d", n.id, gone, u.given))
	}
}

// pastEnd is whether the log ends below what the rows were read from, their own generation record
// included. The applier then applies nothing and asks again for ever, until a re-anchor.
func (n *fleetNode) pastEnd() bool {
	created, _, last, _ := n.w.log.Span(n.w.t.Context())
	cp, _ := n.checkpoint(n.w.t.Context())
	return n.keyed(created) && max(cp.At.Seq, cp.Opener.Seq) > last
}

// atHole ends the applier's run where the log lost the record after its rows. It asks for that one
// for ever, neither level nor stopped, and internal/engine's heartbeat is what says so
// (statelog_records_lost): this world has none.
func (n *fleetNode) atHole() {
	if n.runner.Stopped() == nil && n.w.log.lost(n.runner.Committed().Seq+1) {
		select {
		case n.drained <- struct{}{}:
		default:
		}
	}
}

// gap is internal/engine's observeGap: what the log lost right after n's rows, and whether another node's rows had it.
func (n *fleetNode) gap() (gap statelog.LogGap) {
	at := n.runner.Committed()
	for seq := at.Seq + 1; n.w.log.lost(seq); seq++ {
		if gap.Through = seq; gap.From == 0 {
			gap.From = seq
		}
	}
	for id, r := range n.w.register {
		if gap.From > 0 && id != n.id && r.gen == at.Generation && r.seq >= gap.Through {
			gap.By = append(gap.By, id)
		}
	}
	evicted, err := n.evictedOn(n.w.t.Context(), gap.By...)
	n.w.must(err)
	gap.By = slices.DeleteFunc(gap.By, func(id string) bool { return evicted[id] })
	return gap
}

// stuckAfter is how many times in a row a node's applier fails before the case does: not at once, since the store
// runs a transaction again that met another.
const stuckAfter = 5

// fleetApplier is the chat log's applier, which tells n once it only fails: a real one tries again for ever, and a
// case would end in a time-out that names nothing.
type fleetApplier struct {
	*chatlet.Applier
	n *fleetNode
}

func (a *fleetApplier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, opts statelog.ApplyOptions) (int, error) {
	wrote, err := a.Applier.Apply(ctx, tx, rec, opts)
	if err == nil {
		err = a.n.fails
	}
	if err == nil || ctx.Err() != nil {
		if rec.Position.Seq >= a.n.failedAt {
			a.n.failed = 0
		}
		return wrote, err
	}
	if rec.Position.Seq != a.n.failedAt {
		a.n.failedAt, a.n.failed = rec.Position.Seq, 0
	}
	if a.n.failed++; a.n.failed >= stuckAfter || a.n.w.letStand && a.n.failed > 1 {
		select {
		case a.n.failing <- fmt.Errorf("%s at %s: %w", rec.Kind, rec.Position, err):
		default:
		}
	}
	return wrote, err
}

// follow runs the applier until it has read the log to its end or to a lost record, or stops. One that can't get past a record
// fails the case.
func (n *fleetNode) follow(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case <-n.drained:
	default:
	}
	select {
	case <-n.failing:
	default:
	}
	n.haltedBy, n.failed = nil, 0
	done := make(chan error, 1)
	go func() { done <- n.runner.Run(ctx) }()
	select {
	case <-n.drained:
		cancel()
		<-done
	case err := <-n.failing:
		cancel()
		<-done
		if n.w.letStand {
			n.haltedBy = err
			return
		}
		n.w.fails("%s's log stands still, since its applier can't get past %v", n.id, err)
	case <-done:
	}
}

func sameLog(a, b time.Time) bool { return statelog.IdentityOf(a, b, true) == statelog.StreamSame }

func (n *fleetNode) checkpoint(ctx context.Context) (statelog.Checkpoint, bool) {
	cp, found, err := statelog.CheckpointOf(ctx, n.estate, chatlet.Domain{}.Stream().Name)
	n.w.must(err)
	return cp, found
}

// past is the generations the reanchors behind n's rows gave up, by the rows: an applier knows
// them only once it has run.
func (n *fleetNode) past() map[uint32]bool {
	ctx, past := n.w.t.Context(), map[uint32]bool{}
	n.w.must(n.estate.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT from_generation, generation FROM statelog_reanchored WHERE stream = ?`,
			chatlet.Domain{}.Stream().Name)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var from, opened uint32
			if err := rows.Scan(&from, &opened); err != nil {
				return err
			}
			for gen := from + 1; gen < opened; gen++ {
				past[gen] = true
			}
		}
		return rows.Err()
	}))
	return past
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
	s, err := statelog.NewStandings(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), n.standing(), n.estate.Reader())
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

// uncounted is whether the trim leaves node out on n, as internal/engine's logTombstones says it.
func (n *fleetNode) uncounted(ctx context.Context, node string) (bool, error) {
	rows, err := chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
	if err == nil && statelog.RowsFallShort(n.runner) {
		var s *statelog.Standings
		if s, err = statelog.NewStandings(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), n.standing(), n.estate.Reader()); err == nil {
			rows, _, err = s.InForce(ctx, rows)
		}
	}
	return slices.ContainsFunc(rows, func(row statelog.EvictionRow) bool { return row.NodeID == node && !row.Back }), err
}

// registerRows is internal/engine's stateLog.registerRows, over what of the model's register can be read.
func (n *fleetNode) registerRows(ctx context.Context, register map[string]fleetStands) (out []statelog.RegisterRow, evicted map[string]bool, err error) {
	w := n.w
	nodes := slices.Sorted(maps.Keys(register))
	evicted, err = n.evictedOn(ctx, slices.Concat(w.damaged, nodes, []string{n.id})...)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range nodes {
		if at := register[id]; id != n.id {
			out = append(out, statelog.RegisterRow{Node: id, Opener: at.opener, Stood: at.stood, Unplaced: at.unplaced, Runs: w.runs[id], Evicted: evicted[id],
				Held: statelog.HeldRecord{StreamCreatedAt: at.created, Generation: at.gen, Seq: at.seq, StoredAt: at.stored}})
		}
	}
	for _, id := range w.damaged {
		if id != n.id {
			out = append(out, statelog.RegisterRow{Node: id, Unread: true, Evicted: evicted[id]})
		}
	}
	return out, evicted, nil
}

// goneOn is internal/engine's stateLog.goneOn.
func (n *fleetNode) goneOn(ctx context.Context, passing bool, nodes ...string) (map[string]bool, error) {
	return n.goneOver(ctx, statelog.Register{Passing: passing}, 0, nodes...)
}

func (n *fleetNode) goneOver(ctx context.Context, by statelog.Register, below uint64, nodes ...string) (map[string]bool, error) {
	by.Stands, by.Walks = n.w.standsOn, &n.walks
	out := map[string]bool{}
	s, err := statelog.NewStandings(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), n.standing(), n.estate.Reader())
	for _, node := range nodes {
		if err == nil {
			out[node], err = s.Gone(ctx, node, by, below)
		}
	}
	return out, err
}

// standsOn is internal/engine's stateLog.standsOn, over the model's register.
func (w *fleetWorld) standsOn(_ context.Context, node string) (statelog.PeerStands, error) {
	at, listed := w.register[node]
	if !listed {
		return statelog.PeerStands{}, nil
	}
	return statelog.PeerStands{StreamCreatedAt: at.created, Generation: at.gen, Seq: at.seq, StoredAt: at.stored,
		OpenerSeq: at.opener.Seq, OpenerStoredAt: at.opener.StoredAt, LastRead: at.unplaced, SaidAt: w.lastSaid[node]}, nil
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

func (n *fleetNode) gates(node string, readmit bool, op string, past ...statelog.Position) (statelog.Result, error) {
	return n.gatesForced(node, readmit, false, op, past...)
}

// readmitsAnyhow is n's readmission of node, with the flag once it is refused without: by an operator who keeps what node holds.
func (n *fleetNode) readmitsAnyhow(node string) (statelog.Result, error) {
	op := n.w.op()
	res, err := n.gates(node, true, op)
	if refused, is := errors.AsType[*statelog.ReadmissionRefusal](err); is && refused.Forceable() {
		return n.gatesForced(node, true, true, op)
	}
	return res, err
}

// readmitsAsTold is n's readmission of asker by an operator who does what the answers say: with the flag, once the refusal without it
// names that, or, where none goes past it, once asker put its rows aside ([fleetNode.readmitsEmptied]). ASKER'S OWN ANSWER MAY NOT NAME ONE
// WITHOUT THE FLAG that is refused.
func (n *fleetNode) readmitsAsTold(asker *fleetNode) error {
	op := n.w.op()
	_, err := n.gates(asker.id, true, op)
	refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
	switch {
	case !is:
	case refused.Forceable():
		if says := asker.asksUnflagged(); strings.Contains(says, fmt.Sprintf("readmit %s -confirm %s`)", asker.id, asker.id)) {
			return fmt.Errorf("refused, though %s's own answer names it without the flag (%s): %w", asker.id, says, err)
		}
		_, err = n.gatesForced(asker.id, true, true, op)
	case refused.Left():
		if says := refused.Remedy().Detail; !strings.Contains(says, "Stop "+asker.id+", move its replicated database") ||
			!strings.Contains(says, "let it take the snapshot of a node that is at the log's current generation, and readmit it then") {
			return fmt.Errorf("refused, and the answer names no way on (%s): %w", says, err)
		}
		return n.readmitsEmptied(asker)
	}
	return err
}

// readmitsEmptied is n's readmission of asker, whose database is moved aside and which takes n's snapshot first. IT COUNTS AGAIN WITH
// NOTHING ELSE DONE: it follows the log, neither holds it evicted, and it has every room that n has.
func (n *fleetNode) readmitsEmptied(asker *fleetNode) error {
	n.w.say("  %s PUTS ITS ROWS ASIDE for %s's", asker.id, n.id)
	asker.startsEmpty()
	if asker.beat(true, map[string]bool{n.id: true}); !asker.up() {
		return fmt.Errorf("%s put its rows aside as it was told and doesn't take %s's snapshot", asker.id, n.id)
	}
	if res, err := n.gates(asker.id, true, n.w.op()); err != nil {
		return fmt.Errorf("%s put its rows aside as it was told and its readmission failed: %w", asker.id, err)
	} else if res.Outcome != statelog.OutcomeApplied {
		return fmt.Errorf("%s put its rows aside as it was told and its readmission is %q", asker.id, res.Outcome)
	}
	n.sync()
	asker.sync()
	for _, m := range []*fleetNode{n, asker} {
		if out, err := m.evictedOn(n.w.t.Context(), asker.id); err != nil {
			return fmt.Errorf("%s was readmitted as it was told, and %s can't say whether it counts: %w", asker.id, m.id, err)
		} else if out[asker.id] || !m.up() {
			return fmt.Errorf("%s was readmitted as it was told, and on %s it counts: %v, which follows the log: %v", asker.id, m.id,
				!out[asker.id], m.up())
		}
	}
	for _, room := range n.rooms() {
		if !slices.Contains(asker.rooms(), room) {
			return fmt.Errorf("%s was readmitted as it was told, without %s, which %s has", asker.id, room, n.id)
		}
	}
	return nil
}

// gatesForced is [fleetNode.gates], a readmission with the flag where force says so.
func (n *fleetNode) gatesForced(node string, readmit, force bool, op string, named ...statelog.Position) (statelog.Result, error) {
	if readmit {
		created, _ := n.w.log.CreatedAt(n.w.t.Context())
		_ = n.runner.ObserveStream(created)
		past, err := n.readmissible(n.w.t.Context(), node, force)
		if err != nil {
			n.w.say("  %s readmits %s: refused before any write: %v", n.id, node, err)
			return statelog.Result{}, err
		}
		if len(past) > 0 {
			n.w.say("  %s readmits %s WITH THE FLAG", n.id, node)
		}
	}
	return n.writesGate(node, readmit, op, named...)
}

// writesGate is n's gate on node as it's written once it was judged.
func (n *fleetNode) writesGate(node string, readmit bool, op string, named ...statelog.Position) (statelog.Result, error) {
	w := n.w
	created, _ := w.log.CreatedAt(w.t.Context())
	_ = n.runner.ObserveStream(created)
	live, past := n.stands().live, n.past()
	what, call := "evict", n.gate.EvictNode
	if readmit {
		what, call = "readmit", n.gate.ReadmitNode
	}
	if !readmit { // what its answer says of it is read before the record
		if in, unread := n.inputs(w.t.Context()); unread == nil {
			w.sureOfWhatGoes(n, []string{node}, in.GoesWith(node))
		}
	}
	res, err := call(w.t.Context(), fleetOperator, op, node, named...)
	if !readmit && slices.ContainsFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == op }) {
		w.evicts = append(w.evicts, fleetEviction{node, created})
	}
	var no *statelog.Unavailable
	switch {
	case errors.As(err, &no):
		w.say("  %s %ss %s: refused %s (dropped %v): %s", n.id, what, node, no.Reason, no.Dropped, no.Detail)
	case err != nil:
		w.say("  %s %ss %s: error %v", n.id, what, node, err)
	default:
		w.say("  %s %ss %s: %s at %v afterReanchor=%v", n.id, what, node, res.Outcome, res.Position, res.AfterReanchor)
		if res.Outcome == statelog.OutcomeApplied || res.Outcome == statelog.OutcomePending {
			w.accepted = append(w.accepted, fleetAccepted{by: n.id, op: op, what: what + " " + node, seq: res.Position.Seq,
				created: created, live: live, past: past, applied: res.Outcome == statelog.OutcomeApplied,
				gen: res.Position.Generation})
			for _, m := range w.nodes {
				if at := m.stands(); at.live && at.gen > res.Position.Generation {
					m.left[op] = true
				}
			}
		}
	}
	return res, err
}

// readmissible is internal/engine's stateLog.Readmissible, which every readmission passes before it's written: by node's row in the
// register, at the generation that stands open on the log.
func (n *fleetNode) readmissible(ctx context.Context, node string, force bool) ([]*statelog.ReadmissionRefusal, error) {
	w, d, spec := n.w, chatlet.Domain{}, chatlet.Domain{}.Stream()
	created, first, _, err := w.log.Span(ctx)
	if err != nil {
		return nil, err
	}
	cp, _ := n.checkpoint(ctx)
	bound := statelog.ReadmissionBound{Domain: d.Name(), First: first, StreamCreatedAt: created}
	at := uint32(0)
	if sameLog(cp.KeyedTo, created) {
		at = cp.At.Generation
	}
	openers, err := statelog.OpenedGenerations(ctx, d, spec, chatlet.GenerationRecord{}, n.standing())
	if err != nil {
		return nil, err
	}
	standings, err := statelog.NewStandings(ctx, d, spec, n.standing(), n.estate.Reader())
	if err != nil {
		return nil, err
	}
	rebuilt, err := standings.Rebuilt(ctx, n.id)
	if err != nil {
		return nil, err
	}
	trim := statelog.TrimSaid{First: first}
	if w.floorBy != "" && w.floorUnread == nil && sameLog(w.floor.created, created) {
		trim.Told, trim.Generation = true, w.floor.gen
	}
	bound.StandsAt(at, openers, rebuilt.Dropped, trim)
	if bound.Openings, err = statelog.Openings(ctx, n.estate.Reader(), d, spec, chatlet.GenerationRecord{}, n.standing(),
		cp.At.Generation, bound.Generation); err != nil {
		return nil, err
	}
	if w.floorBy != "" && w.floorUnread == nil && sameLog(w.floor.created, created) {
		if w.floor.gen > bound.Generation {
			return nil, statelog.ErrFloorAhead
		} else if w.floor.gen == bound.Generation {
			bound.Floor = w.floor.seq + 1
		}
	}
	var register []coord.NodePositions
	for id, at := range w.register {
		if slices.Contains(w.damaged, id) {
			continue
		}
		register = append(register, coord.NodePositions{NodeID: id, Domains: map[string]coord.DomainPosition{d.Name(): at.row()}})
	}
	if err := bound.Counts(n.id, register, w.damaged, func(nodes []string) (map[string]bool, error) {
		return n.evictedOn(ctx, nodes...)
	}); err != nil {
		return nil, err
	}
	return statelog.PermitReadmission(node, register, []statelog.ReadmissionBound{bound}, force)
}

// readmits is internal/engine's stateLog.readmits.
func (n *fleetNode) readmits(ctx context.Context, in statelog.ReanchorInputs) (map[string]error, error) {
	out, err := n.evictedOn(ctx, n.id)
	if err != nil {
		return nil, err
	}
	judged := map[string]error{}
	for _, node := range in.Readmitted(out[n.id]) {
		_, err := n.readmissible(ctx, node, false)
		if _, refused := errors.AsType[*statelog.ReadmissionRefusal](err); refused || err == nil {
			judged[node] = err
		}
	}
	return judged, nil
}

// forgets is n's sweep of the names of what a trim up to seq removed.
func (n *fleetNode) forgets(seq uint64) {
	at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Generation: n.stands().gen, Seq: seq}
	_, err := n.runner.PurgeConsumed(n.w.t.Context(), at)
	n.w.must(err)
}

// opensRoom is an ordinary write of n's, where it stands on the log: a record that evicts nobody.
func (n *fleetNode) opensRoom(z int) (op string) {
	w := n.w
	if n.sync(); !n.up() || n.rows()[n.id] {
		w.say("  %s opens no room: it isn't on the log", n.id)
		return ""
	}
	return n.writesUnread(z)
}

// writesUnread is [fleetNode.opensRoom] from where n's rows stand, whatever landed since it last read.
func (n *fleetNode) writesUnread(z int) (op string) {
	w := n.w
	at, name := n.stands(), "room-"+strconv.Itoa(z)
	rec := applyCreateRoom(fmt.Sprintf("00000000-0000-7000-8000-%012d", z), name)
	rec.OpID, rec.Gen, rec.Writer = w.op(), at.gen, n.id
	body, err := chatlet.Encode(rec)
	w.must(err)
	env, err := chatlet.Domain{}.Envelope(body)
	w.must(err)
	subject := chatlet.Domain{}.Stream().SubjectPrefix + "." + env.Subject.Kind + "." + env.Subject.ID
	seq, _, err := w.log.Append(w.t.Context(), subject, rec.OpID, nil, w.signer.Seal(body))
	w.must(err)
	w.say("  %s opens %s at %d", n.id, name, seq)
	created, _ := w.log.CreatedAt(w.t.Context())
	w.rooms = append(w.rooms, &fleetRoom{by: n.id, op: rec.OpID, name: name, seq: seq, created: created})
	return rec.OpID
}

// readsAtTheEnd is a linearizable read of n's: a barrier on the log, which leaves no trace in the rows of whoever reads past it.
func (n *fleetNode) readsAtTheEnd() {
	w := n.w
	body, err := chatlet.EncodeBarrier(statelog.Envelope{Kind: statelog.BarrierKind, Gen: n.stands().gen,
		Subject: statelog.Subject{Kind: statelog.BarrierKind}, Scope: statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}}})
	w.must(err)
	seq, _, err := w.log.Append(w.t.Context(), chatlet.Domain{}.Stream().SubjectPrefix+"."+statelog.BarrierKind, w.op(), nil, w.signer.Seal(body))
	w.must(err)
	w.say("  %s appends a read's barrier at %d", n.id, seq)
	n.sync()
}

// mustJudge is [fleetWorld.must] of who is evicted by the log. A gate nobody can read leaves a beat without a verdict, as it does
// internal/engine's (statelog_generations_unread), in a world that lets one stand.
func (w *fleetWorld) mustJudge(err error) {
	w.t.Helper()
	_, unread := errors.AsType[statelog.UnreadGates](err)
	if _, opener := errors.AsType[*statelog.UnopenedRecord](err); w.letStand && (unread || opener) {
		return
	}
	w.must(err)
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

func (r fleetStream) AppendAfter(ctx context.Context, subject, id string, end uint64, body []byte) (uint64, bool, error) {
	return r.l.AppendAfter(ctx, subject, id, end, r.signer.Seal(body))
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

type fleetReset struct{ dies bool }

// errDied is a node that stops for good as its generation record has landed.
var errDied = errors.New("the node is gone")

func (r fleetReset) Reset(context.Context, uint64) error {
	if r.dies {
		return errDied
	}
	return nil
}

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
	register := w.register
	stood := n.hadRead() // known since it started, whether or not the register answers now
	if w.unread {
		register = nil
	}
	if len(w.damaged) > 0 {
		register = maps.Clone(register)
		for _, node := range w.damaged {
			delete(register, node)
		}
	}
	enc := chatlet.GenerationRecord{}
	db := n.estate.Reader()
	created, first, last, err := w.log.Span(ctx)
	if err != nil {
		return statelog.ReanchorInputs{}, err
	}
	cp, _ := n.checkpoint(ctx)
	in := statelog.ReanchorInputs{Node: n.id, Stream: spec.Name, StreamCreatedAt: created, KeyedTo: cp.KeyedTo,
		FirstSeq: first, LastSeq: last, Generation: cp.At.Generation, Position: cp.At.Seq, ClaimsIdentity: true,
		RegisterReadable: !w.unread && len(w.damaged) == 0, UnreadRows: w.damaged}
	if _, in.Diverged, err = statelog.CheckpointDiverged(ctx, w.log, cp, w.trimWord()); err != nil {
		return in, err
	}
	if bad, stands := n.runner.StandsAt(); stands {
		in.StandsAt = &bad
	}
	onLog := !in.Diverged
	in.Diverged = in.Diverged || n.runner.Diverged()
	if in.Opener = cp.Opener.Seq; in.Opener > 0 {
		stands := cp
		stands.Opener = statelog.Opener{}
		_, another, err := statelog.CheckpointDiverged(ctx, w.log, stands, w.trimWord())
		if err != nil {
			return in, err
		}
		onLog = !another
		earlier, err := statelog.EarlierOpeners(ctx, db, cp)
		if err != nil {
			return in, err
		}
		with, err := statelog.LostWith(ctx, w.log, cp, earlier, last, w.trimWord())
		if err != nil {
			return in, err
		}
		in.Repeats = statelog.RepeatOf(cp, with, statelog.LogEnds{First: first, Last: last}, another)
	}
	past := fleetPast{in.Generation, in.KeyedTo, created, statelog.IdentityOf(in.KeyedTo, created, true) != statelog.StreamSame}
	var candidates []string
	for id := range register {
		if id != n.id {
			candidates = append(candidates, id)
		}
	}
	in.FloorUnread = w.floorUnread
	if w.floorBy != "" && w.floorUnread == nil && sameLog(w.floor.created, created) && w.floor.seq+1 >= first {
		in.Trim = statelog.TrimmedAt{Known: true, Generation: w.floor.gen, Own: w.floorBy == n.id,
			Before: w.floor.seq > last, Floor: w.floor.seq, Left: w.floor.seq + 1, LeftAt: w.floor.left,
			Opened: w.floor.opened}
	}
	if in.Reanchors, err = statelog.JudgeReanchors(ctx, d, spec, db, n.standing(), in); err != nil {
		return in, err
	}
	floorPast := w.floorBy != "" && w.floorUnread == nil && past.passed(w.floor)
	if floorPast && w.floorBy != n.id {
		candidates = append(candidates, w.floorBy)
	}
	openers, err := statelog.GenerationOpeners(ctx, d, spec, enc, n.standing(), past.after())
	if err != nil {
		return in, err
	}
	standings, err := statelog.NewStandings(ctx, d, spec, n.standing(), db)
	if err != nil {
		return in, err
	}
	rebuilt, err := standings.Rebuilt(ctx, n.id)
	if err != nil {
		return in, err
	}
	in.Trimmed, in.Unplaced, in.Lasting = rebuilt.Trimmed, rebuilt.Unplaced, rebuilt.Lasting
	in.Out = rebuilt.Out
	for _, gen := range rebuilt.Dropped {
		delete(openers, gen)
		in.Abandon(gen)
	}
	for gen, writer := range openers {
		if writer == n.id {
			in.OwnOpened = max(in.OwnOpened, gen)
		} else if writer != "" {
			candidates = append(candidates, writer)
		}
	}
	if in.OwnOpened > in.Generation {
		if in.OwnHere, in.OwnElsewhere, err = statelog.OpenedOver(ctx, d, spec, enc, n.standing(), db, in.StreamCreatedAt,
			in.OwnOpened); err != nil {
			return in, err
		}
	}
	// WHERE internal/engine reads them, which spares a healthy log the walk ([stateLog.stampsPast]).
	stamps := statelog.Stamps{}
	short := in.Diverged || max(in.Position, in.Opener) > last
	if past.rebuilt || short || len(openers) > 0 || !statelog.Replayable(in.Position, first) || errors.Is(n.runner.StreamIdentity(), statelog.ErrGenerationPassed) {
		after := max(first, 1) - 1
		if !past.rebuilt && !short {
			after = max(after, in.Position)
		}
		if stamps, err = statelog.StampsPast(ctx, d, spec, enc, db, n.standing(), in.Generation, past.after(), after,
			last); err != nil {
			return in, err
		}
	}
	unopened := stamps.Unopened(openers)
	for _, gen := range unopened {
		candidates = append(candidates, stamps[gen]...)
	}
	evicted, err := n.goneOn(ctx, true, candidates...)
	if err != nil {
		return in, err
	}
	for _, gen := range unopened {
		live := slices.IndexFunc(stamps[gen], func(id string) bool { return id != n.id && !evicted[id] })
		if live < 0 {
			in.Abandon(gen)
			continue
		}
		openers[gen] = stamps[gen][live]
	}
	facts := statelog.FollowFacts{OnLog: onLog,
		Wrote:   func(gen uint32) bool { return stamps.Of(gen, n.id) },
		Stamped: slices.Collect(maps.Keys(stamps)),
		In: func(gen uint32) []string {
			seen := slices.Clone(stamps[gen])
			for id, at := range register {
				if at.gen == gen && sameLog(at.created, created) {
					seen = append(seen, id)
				}
			}
			return seen
		},
		Stood: stood, Unread: w.unread,
		Evictions: func(ctx context.Context) ([]statelog.EvictionRow, error) {
			return chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
		},
		Gone: func(ctx context.Context, node string) (bool, error) {
			out, err := n.goneOn(ctx, false, node)
			return out[node], err
		}}
	if in.Followed, err = statelog.FollowOf(ctx, d, spec, enc, n.standing(), db, in, facts); err != nil {
		return in, err
	}
	if in.ReadBefore, err = statelog.ReadBefore(ctx, db, w.log, in, stood, n.asking()); err != nil {
		return in, err
	}
	if in.Followed != nil {
		if evicted, err = n.goneOver(ctx, in.Register(),
			0, candidates...); err != nil {
			return in, err
		}
	}
	if from := in.Followed.PassesFrom(); from > 0 {
		past = fleetPast{from - 1, created, created, false}
		maps.DeleteFunc(openers, func(gen uint32, _ string) bool { return gen < from })
	}
	highest := in.Generation
	for _, id := range slices.Sorted(maps.Keys(register)) {
		at := register[id]
		if id == n.id || evicted[id] || !in.Weighs(at.gen) ||
			(!in.KeyedTo.IsZero() && !sameLog(at.created, in.KeyedTo)) {
			continue
		}
		on, err := statelog.HoldsRecord(ctx, w.log, at.seq, at.stored)
		if err != nil {
			return in, err
		}
		peer := statelog.GivenUp{Node: id, Generation: at.gen, Seq: at.seq, StoredAt: at.stored}
		if on {
			if in.Beside(at.gen) {
				in.OnLog = append(in.OnLog, peer)
			}
			continue
		}
		holds, err := statelog.RowsHold(ctx, d, spec, db, peer)
		if err != nil {
			return in, err
		}
		in.Ahead = append(in.Ahead, statelog.AheadPeer{GivenUp: peer, Held: holds})
		if at.gen > highest || at.gen == highest && at.seq > in.Highest {
			highest, in.Highest = at.gen, at.seq
		}
	}
	for _, id := range slices.Sorted(maps.Keys(register)) {
		if id == n.id || evicted[id] ||
			register[id].unplaced && slices.ContainsFunc(in.Ahead, func(p statelog.AheadPeer) bool { return p.Node == id }) {
			continue
		}
		lost, err := statelog.PeerReadBefore(ctx, d, spec, db, w.log, in, id, register[id].row())
		if err != nil {
			return in, err
		}
		if lost != nil {
			in.PeersRead = append(in.PeersRead, *lost)
		}
	}
	for id, at := range register {
		if evicted[id] && past.passed(at) {
			in.AbandonStood(at.gen, openers, evicted)
		}
	}
	if floorPast && evicted[w.floorBy] {
		in.AbandonStood(w.floor.gen, openers, evicted)
	}
	if floorPast && sameLog(w.floor.created, created) {
		in.PassedAt = max(in.PassedAt, w.floor.gen)
	}
	in.PassedAt = max(in.PassedAt, statelog.NumberUsed(time.Time{}, 0, stood, created))
	for _, at := range register {
		in.PassedAt = max(in.PassedAt, statelog.NumberUsed(at.created, at.gen, at.stood, created))
	}
	live := map[string]bool{}
	for id, at := range register {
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
			in.FurtherOnDeleted = append(in.FurtherOnDeleted, statelog.FurtherPeer{Node: id, Level: register[id].gen < past.own})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(live)) {
		if evicted[id] {
			in.GonePeers = append(in.GonePeers, id)
		}
	}
	counted := slices.Clone(in.ReanchoredPeers)
	for _, peer := range in.FurtherOnDeleted {
		counted = append(counted, peer.Node)
	}
	out, err := n.evictedOn(ctx, counted...)
	if err != nil {
		return in, err
	}
	for _, id := range counted {
		if out[id] {
			in.CameBack = append(in.CameBack, id)
		}
	}
	if len(in.ReanchoredPeers) > 0 {
		if in.Gated, err = standings.Gated(ctx); err != nil {
			return in, err
		}
	}
	unlisted := map[string]uint32{}
	for gen, writer := range openers {
		if evicted[writer] {
			in.Abandon(gen)
		} else if slices.Contains(in.ReanchoredPeers, writer) {
			in.PassedAt = max(in.PassedAt, gen)
			unlisted[writer] = max(unlisted[writer], gen)
		}
	}
	for _, id := range in.ReanchoredPeers {
		if at, listed := register[id]; listed && sameLog(at.created, created) {
			in.PassedAt = max(in.PassedAt, at.gen)
			in.Passed = append(in.Passed, statelog.GivenUp{Node: id, Generation: at.gen, Seq: at.seq, StoredAt: at.stored})
			delete(unlisted, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(unlisted)) {
		_, _, at, _, err := w.log.At(ctx, in.LastSeq)
		if err != nil {
			return in, err
		}
		in.Passed = append(in.Passed, statelog.GivenUp{Node: id, Generation: unlisted[id], Seq: in.LastSeq, StoredAt: at})
	}
	said, stands, err := n.registerRows(ctx, register)
	if err != nil {
		return in, err
	}
	in.OwnEvicted = stands[n.id]
	var peers []statelog.PeerStanding
	for _, id := range slices.Sorted(maps.Keys(w.register)) {
		if at := w.register[id]; id != n.id && !evicted[id] {
			peers = append(peers, statelog.PeerStanding{Live: sameLog(at.created, created), Created: created, Stood: at.stood,
				Runs: w.runs == nil || w.runs[id], Asks: w.asks != nil && w.asks.known[id].Asked, AsksNothing: at.silent, Unplaced: at.unplaced, Evicted: stands[id],
				GivenUp: statelog.GivenUp{Node: id, Generation: at.gen, Seq: at.seq, StoredAt: at.stored}})
		}
	}
	if err = in.Weigh(ctx, w.log, peers, openers, evicted); err != nil {
		return in, err
	}
	if err = statelog.WhoHolds(ctx, d, spec, enc, db, n.standing(),
		statelog.LogPlaces{Log: w.log, Trim: w.trimWord(), Wrote: stamps}, &in, said, facts.Gone); err != nil {
		return in, err
	}
	if in.Readmits, err = n.readmits(ctx, in); err != nil {
		return in, err
	}
	if in.Through, err = statelog.WentThrough(ctx, db, d, spec, enc, n.standing(), in.Generation); err != nil {
		return in, err
	}
	if evictees := in.Evictees(); len(evictees) > 0 {
		if in.AfterEviction, err = n.onceEvicted(ctx, evictees); err != nil {
			return in, err
		}
	}
	if in.EachWay, err = statelog.EachWay(ctx, d, spec, enc, n.standing(), in, n.peerGone); err != nil {
		return in, err
	}
	if in.Regained, in.Relost, err = statelog.Regained(ctx, d, spec, enc, n.standing(), in); err != nil {
		return in, err
	}
	if in.Behind, err = statelog.Behind(ctx, d, spec, enc, db, n.standing(), in); err != nil {
		return in, err
	}
	which, _, _ := in.Case()
	if which != statelog.ReanchorRestored && which != statelog.ReanchorRepeated {
		in.Skipped, err = statelog.SkippedBy(ctx, d, spec, enc, n.standing(), in, n.peerGone)
		return in, err
	}
	next := in.Next()
	opened, own, err := statelog.OwnGeneration(ctx, d, spec, enc, n.standing(), next, n.id)
	if err != nil {
		return in, err
	}
	bound := in.LastSeq
	if own {
		in.Opened, bound = opened, opened-1
	}
	if which == statelog.ReanchorRepeated {
		in.Unheld, err = statelog.VoidedTail(ctx, d, spec, enc, n.standing(), statelog.RepeatVoids{From: in.Repeats.From,
			Opens: next, After: in.Position, Last: bound, Node: n.id, Gone: n.peerGone, Below: in.Opened})
		return in, err
	}
	in.Unheld, err = statelog.UnheldTail(ctx, d, spec, db, n.standing(), in.Generation, in.FirstSeq, bound)
	if err == nil && in.Unheld != nil && in.FirstSeq > 1 {
		in.LackedBelow, err = statelog.LackedBelow(ctx, d, spec, enc, db, n.standing(), in, bound)
	}
	return in, err
}

// onceEvicted is internal/engine's Engine.onceEvicted.
func (n *fleetNode) onceEvicted(ctx context.Context, nodes []string) (statelog.VoidedBy, error) {
	before := n.evicts
	if !slices.ContainsFunc(nodes, func(node string) bool { return !slices.Contains(before, node) }) {
		return statelog.VoidedBy{Uncounted: true}, nil
	}
	defer func() { n.evicts = before }()
	n.evicts = slices.Concat(before, nodes)
	after, err := n.inputs(ctx)
	if err != nil {
		return statelog.VoidedBy{}, err
	}
	d := chatlet.Domain{}
	return statelog.OnceEvicted(ctx, d, d.Stream(), chatlet.GenerationRecord{}, n.standing(), after, n.peerGone), nil
}

// standing is the log as n asks it, with whom a question takes as evicted already.
func (n *fleetNode) standing() statelog.StandingLog {
	return statelog.Evicting(n.w.standing(), n.evicts)
}

func (n *fleetNode) peerGone(ctx context.Context, node string, over uint32, below uint64) (bool, error) {
	out, err := n.goneOver(ctx, statelog.Register{Passing: true, Over: over}, below, node)
	return out[node], err
}

// errDry stops a re-anchor that would have gone on.
var errDry = errors.New("this re-anchor would go on")

// fleetDry is a log and a consumer a re-anchor may not write: it keeps the record instead.
type fleetDry struct {
	fleetStream
	opens *fleetRecord
}

func (d fleetDry) AppendAfter(_ context.Context, subject, id string, _ uint64, body []byte) (uint64, bool, error) {
	*d.opens = fleetRecord{subject: subject, id: id, frame: d.signer.Seal(body), at: d.l.last.Add(time.Millisecond)}
	return 0, false, errDry
}
func (fleetDry) Reset(context.Context, uint64) error { return errDry }

// would is the record a re-anchor here would write, and whether it goes on, with nothing written.
func (n *fleetNode) would(force bool) (fleetRecord, bool) {
	in, err := n.inputs(n.w.t.Context())
	n.w.must(err)
	dry := fleetDry{n.stream(), &fleetRecord{}}
	_, err = statelog.Reanchor(n.w.t.Context(), n.reanchorDeps(dry, dry), in, fleetGuard(in, force))
	return *dry.opens, errors.Is(err, errDry)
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
		Evicted: chatlet.NewFence(n.estate.Reader(), n.id).Evicted, PeerGone: n.peerGone,
		Evictions: func(ctx context.Context) ([]statelog.EvictionRow, error) {
			return chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
		},
		Readers: func(context.Context) (statelog.LogReaders, error) { return nil, nil },
		DB:      n.estate, By: "ops", ByKind: iam.ActorHuman, OperatorID: "session:ops", NodeID: n.id}
}

// sees is internal/engine's runningPast, over the nodes that run here.
func (w *fleetWorld) sees(in *statelog.ReanchorInputs) {
	if w.seenUnread {
		in.RunningUnread = errUnread
		return
	}
	for _, id := range in.Passes() {
		if w.runs[id] {
			in.Running = append(in.Running, statelog.SeenPeer{Node: id, NodeSeen: statelog.NodeSeen{Live: true}})
		}
	}
	if u := in.Unheld; u != nil && u.Writer != in.Node && w.runs[u.Writer] {
		in.Writing = &statelog.SeenPeer{Node: u.Writer, NodeSeen: statelog.NodeSeen{Live: true}}
	}
}

func (n *fleetNode) reanchors(force bool) error { return n.reanchorsUntil(force, false) }

// reanchorsUntil is n's re-anchor, where dies stopped once its record is on the log and before
// anything of it is committed.
func (n *fleetNode) reanchorsUntil(force, dies bool) error {
	_, err := n.reanchorsAs(force, dies, true)
	return err
}

// reanchorsAs is [fleetNode.reanchorsUntil] that answers the plan too, where discard is whether
// n's operator lets it give records up.
func (n *fleetNode) reanchorsAs(force, dies, discard bool) (statelog.ReanchorPlan, error) {
	w, ctx := n.w, n.w.t.Context()
	in, err := n.inputs(ctx)
	if errors.Is(err, errUnread) {
		w.log.answers = 0
		w.say("  %s re-anchors: %v", n.id, err)
		return statelog.ReanchorPlan{}, err
	}
	w.must(err)
	w.sees(&in)
	w.facts = in
	w.toldBeforehand(n, in)
	landed, by := len(w.log.recs), n.sparedBy(force)
	w.asksForNothing(n, in)
	guard := fleetGuard(in, force)
	guard.Discard = discard
	deps := n.reanchorDeps(n.stream(), fleetReset{dies})
	if n.faulty != nil {
		n.faulty(&deps)
	}
	plan, err := statelog.Reanchor(ctx, deps, in, guard)
	w.log.answers = 0
	if said, told := statelog.Tell(n.forcing(in)); told && discard && !force && errors.Is(err, statelog.ErrReanchorRefused) && !strings.Contains(err.Error(), said) {
		w.fails("%s refuses over %v, and its operator was told %s", n.id, err, said)
	}
	if discard && !force {
		w.doesAsShown(n, in, err)
	}
	for _, rec := range w.log.recs[min(landed, len(w.log.recs)):] {
		if gen, opens := strings.CutPrefix(rec.subject, openerSubject); opens {
			number, _ := strconv.ParseUint(gen, 10, 32)
			w.opened[uint32(number)] = len(w.evicts)
			w.passed[uint32(number)] = fleetPassed{in.StreamCreatedAt, len(w.accepted), force}
			for _, room := range w.rooms {
				if n.holdsOp(room.op) || slices.Contains(n.rooms(), room.name) {
					room.shown = append(room.shown, fleetShown{rec.id, n.id, rec.at})
				}
			}
		}
	}
	for i := range w.accepted {
		a := &w.accepted[i]
		// THE QUESTION BEFORE A DISCARD named the newest of what it drops.
		dropped := plan.Discarded != nil && sameLog(a.created, in.StreamCreatedAt) && a.seq <= plan.Discarded.Seq
		if err == nil && (force || dropped) {
			a.given = true
			from := plan.From
			if plan.Case == statelog.ReanchorRecreated {
				from = 0 // that one's number is of the deleted log
			}
			a.abandoned = a.abandoned || sameLog(a.created, in.StreamCreatedAt) && a.gen > from && a.gen < plan.Generation
		}
	}
	if err != nil {
		w.say("  %s re-anchors: refused: %.900s", n.id, err)
		return plan, err
	}
	w.say("  %s re-anchors (%s) into %d from %d at %d", n.id, plan.Case, plan.Generation, plan.From, plan.Cursor)
	if n.answered(plan, by, landed); plan.Case == statelog.ReanchorServed {
		return plan, nil
	}
	if n.unsaid = nil; in.Followed != nil && in.Followed.Another && plan.Discarded == nil {
		n.unsaid = &fleetUnsaid{in.StreamCreatedAt, int(in.Followed.Seq), landed, plan.VoidOfEvicted}
	}
	if n.went == nil || !statelog.SameRecord(n.went.created, in.StreamCreatedAt) {
		n.went = &fleetWent{created: in.StreamCreatedAt}
	}
	n.went.gone, n.went.void = append(n.went.gone, in.GonePeers...), n.went.void+plan.VoidOfEvicted
	if n.went.forced = n.went.forced || force; plan.Discarded != nil {
		n.went.upTo = max(n.went.upTo, plan.Discarded.Seq)
	}
	for _, room := range w.rooms {
		// TOLD NOW, though n may stop before it reads on: whoever goes on in that generation has it so.
		if room.applied && sameLog(room.created, in.StreamCreatedAt) && room.seq <= min(plan.Cursor, n.went.upTo) &&
			!n.holdsOp(room.op) {
			room.given = true
		}
	}
	n.astray, n.wentOn = false, w.openedAt(plan.Generation)
	n.follows = plan.Case == statelog.ReanchorReplaced
	n.build()
	out, err := n.evictedOn(ctx, n.id)
	if w.must(err); !force && (out[n.id] || w.evictedBefore(n, in.StreamCreatedAt, w.openedAt(plan.Generation))) {
		w.unasked = append(w.unasked, fmt.Sprintf("UNASKED: %s re-anchored into %d on a log that evicts it, and nobody was told",
			n.id, plan.Generation))
	}
	return plan, nil
}

// asksForNothing finds the question that names, of what an evicted node wrote, a record that everybody
// refused where the log shows it: the newest word on its writer below it, of its generation, is an
// eviction that somebody was told is applied.
func (w *fleetWorld) asksForNothing(n *fleetNode, in statelog.ReanchorInputs) {
	asked := in.Behind.Evicted.Newest
	if asked == nil || asked.Seq > uint64(len(w.log.recs)) {
		return
	}
	about := func(seq uint64) statelog.Envelope {
		body, err := statelog.OpenRecord(w.verifier, w.log.recs[seq-1].frame)
		w.must(err)
		env, err := chatlet.Domain{}.Envelope(body)
		w.must(err)
		return env
	}
	record := about(asked.Seq)
	for seq := asked.Seq - 1; seq >= max(w.log.first, 1); seq-- {
		word := about(seq)
		if !(chatlet.Domain{}).NodeGate(word) || word.Subject.ID != record.Writer || word.Gen != record.Gen {
			continue
		}
		if slices.ContainsFunc(w.accepted, func(a fleetAccepted) bool {
			return a.applied && a.op == w.log.recs[seq-1].id && a.what == "evict "+record.Writer
		}) {
			w.unasked = append(w.unasked, fmt.Sprintf("REFUSED: %s is asked about %s's record at %d, and everybody refused it by the "+
				"eviction at %d", n.id, record.Writer, asked.Seq, seq))
		}
		return
	}
}

// evictedBefore is whether some node was told that its eviction of n is applied on the log built
// at created, below seq, and nobody took it back or gave it up since. ASKED OF WHAT WAS ANSWERED:
// n's own record can say that n counts.
func (w *fleetWorld) evictedBefore(n *fleetNode, created time.Time, seq uint64) bool {
	past, evicted := n.past(), false
	for _, a := range w.accepted {
		if !sameLog(a.created, created) {
			continue
		}
		switch a.what {
		case "readmit " + n.id:
			evicted = false
		case "evict " + n.id:
			evicted = evicted || a.applied && a.seq > 0 && a.seq < seq && w.log.recs[a.seq-1].id == a.op && !past[a.gen] && !w.told(a)
		}
	}
	return evicted
}

var fleetTables = []string{"chat_evictions", "chat_ops", "chat_log_generations", "statelog_cursor", "statelog_anchor",
	"statelog_consumed", "statelog_reanchored", "statelog_left_out", "chat_channels", "chat_channel_names", "chat_autojoin", "chat_members"}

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
	n.astray, n.shared, n.line, n.took, n.wentOn = from.astray, from.shared, from.line, maps.Clone(from.took), 0
	n.left, n.given, n.was, n.follows = maps.Clone(from.left), maps.Clone(from.given), nil, false
	n.had, n.went = nil, nil
	n.build()
}

// alone is what n's operator does once every other node is gone for good: each step a refusal
// names, until n stands on the log and writes there. It answers what is left in n's way.
//
// ONE THAT IS EVICTED, by the log or by its own rows, is readmitted by a node started with an
// empty database, which goes on first. One the trim passed is left: it lacks records only a
// snapshot brings.
func (n *fleetNode) alone() (found []string) {
	w := n.w
	out, err := n.evictedOn(w.t.Context(), n.id)
	w.must(err)
	if !out[n.id] && !n.rows()[n.id] {
		var no *statelog.Unavailable
		found, last := n.goesOnAlone()
		if last != nil && strings.Contains(last.Error(), "readmit this node on it") {
			return n.isReadmitted()
		}
		if !errors.As(last, &no) || no.Reason != statelog.ReasonEvicted {
			return found
		}
		// GOING PAST THE PEER makes void what counted it again, so it's told of the same way out.
	}
	e := w.join("e")
	w.say("  %s IS EVICTED: e starts with an empty database", n.id)
	if e.sync(); !e.up() {
		e.adopts(n)
	}
	if found, _ = e.goesOnAlone(n.id); len(found) > 0 || !e.up() {
		return found
	}
	if err := e.readmitsAsTold(n); err != nil && !n.isSetAside(e, err) {
		return []string{fmt.Sprintf("DEAD END: %s is evicted and e can't readmit it: %v", n.id, err)}
	}
	for range 3 {
		e.sync()
		n.beat(true, map[string]bool{e.id: true})
	}
	found, _ = n.goesOnAlone(e.id)
	return found
}

// isSetAside is whether by readmits n once its operator has done what by's refusal names: to keep n's database aside and let n take
// by's snapshot. SO IT IS WHERE BY WENT PAST N, which no flag undoes: what only n's rows held is in the copy alone.
func (n *fleetNode) isSetAside(by *fleetNode, refusal error) bool {
	refused, is := errors.AsType[*statelog.ReadmissionRefusal](refusal)
	if !is || !strings.Contains(refused.Remedy().Detail, "move its replicated database") {
		return false
	}
	n.w.say("  %s's DATABASE IS SET ASIDE, and it takes %s's snapshot", n.id, by.id)
	n.adopts(by)
	n.sync()
	return by.readmitsAsTold(n) == nil
}

// isReadmitted is what the operator of n does, left alone and evicted by one evicted itself, who is told
// to start a node empty and readmit n on it.
func (n *fleetNode) isReadmitted() []string {
	w, e := n.w, n.w.join("e")
	w.outs++
	w.say("  %s COUNTS ONLY FURTHER ON: e starts with an empty database", n.id)
	if w.log.first > 1 {
		e.adopts(n)
	}
	if e.sync(); e.up() && e.stands().gen > n.stands().gen {
		n.adopts(e)
		n.sync()
	} else if err := e.readmitsAsTold(n); err != nil {
		return []string{fmt.Sprintf("DEAD END: %s is told to start e, which can't readmit it: %v", n.id, err)}
	}
	found, _ := n.goesOnAlone(e.id)
	return found
}

// up is whether n stands on the log and follows it.
func (n *fleetNode) up() bool {
	at := n.stands()
	return n.runner.LostRead() == nil && at.live && !at.stopped && !n.pastEnd() && at.seq+1 >= n.w.log.first
}

// goesOnAlone is [fleetNode.alone] of a node that counts, whose operator does what each refusal names
// and nothing else ([fleetNode.goesByWord]), and evicts spared too once nothing else is left. It
// answers the last refusal too, nil once it went on.
func (n *fleetNode) goesOnAlone(spared ...string) (found []string, last error) {
	w := n.w
	if _, last = n.goesByWord(spared...); last != nil && len(spared) > 0 {
		_, last = n.goesByWord()
	}
	if !n.up() {
		return []string{fmt.Sprintf("DEAD END: %s is alone and no answer it gets names a way on: %v", n.id, last)}, last
	}
	if res, err := n.gates("z-alone", false, w.op()); err != nil || res.Outcome != statelog.OutcomeApplied {
		return []string{fmt.Sprintf("DEAD END: %s is alone and its write is %s (%v)", n.id, res.Outcome, err)}, nil
	}
	return nil, nil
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

// trims is the trim removing what is below first. IT PUBLISHES ITS FLOOR BEFORE THAT, at the generation
// the fleet is on: a node left behind publishes none ([internal/engine.nextFloor]).
func (w *fleetWorld) trims(first uint64) {
	created, _ := w.log.CreatedAt(w.t.Context())
	var by *fleetNode
	for _, n := range w.nodes {
		if cp, found := n.checkpoint(w.t.Context()); found && sameLog(cp.KeyedTo, created) &&
			(by == nil || n.stands().gen > by.stands().gen) {
			by = n
		}
	}
	if w.log.first = first; by == nil {
		return
	}
	opened, err := statelog.OpenedOn(w.t.Context(), by.estate, w.log, chatlet.Domain{}.Stream().Name)
	w.must(err)
	w.floor, w.floorBy = by.stands().floor(created, first-1), by.id
	if first > 1 && first-1 <= uint64(len(w.log.recs)) && !w.floorSilent {
		w.floor.stored = w.log.recs[first-2].at
		if first <= uint64(len(w.log.recs)) {
			w.floor.left, w.floor.opened = w.log.recs[first-1].at, opened
		}
	}
	w.floors = append(w.floors, fleetFloor{w.floor, by.id, len(w.log.recs)})
}

// removed is what the last trim's row says it removed, as a node reads it ([statelog.RemovedOf]).
func (w *fleetWorld) removed(_ context.Context, created time.Time, last uint64) (statelog.Removed, error) {
	switch {
	case w.floorDown:
		if w.floorAsked != nil {
			w.floorAsked()
		}
		return statelog.Removed{}, errUnread
	case w.floorBy == "" || !sameLog(w.floor.created, created):
		return statelog.Removed{}, nil
	case w.floor.seq > last:
		return statelog.Removed{Unstated: true}, nil
	}
	return statelog.Removed{Below: w.floor.seq + 1, LastAt: w.floor.stored, LeftAt: w.floor.left}, nil
}

func (w *fleetWorld) trimWord() statelog.TrimWord {
	return statelog.TrimWord{Of: w.removed, Exact: true}
}

// floor is what a trim of the log created then publishes from rows that stand at a.
func (a fleetAt) floor(created time.Time, seq uint64) fleetStands {
	return fleetStands{gen: a.gen, seq: seq, created: created}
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

// truths are the nodes that applied the whole log at the newest generation any node stands at on
// it: what they answered as applied is what everybody else must come to. One a restore left
// with rows of what it lost applied another history, which a reanchor makes the log's or not.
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
		if at := n.stands(); !at.live || at.stopped || at.gen != top || at.seq != last || last == 0 {
			continue
		}
		if !n.astray {
			out = append(out, n)
		}
	}
	return out
}

// alikeUpTo is how many records two logs begin with alike.
func alikeUpTo(a, b []fleetRecord) int {
	for i := range min(len(a), len(b)) {
		if !statelog.SameRecord(a[i].at, b[i].at) {
			return i
		}
	}
	return min(len(a), len(b))
}

// loses notes each of was, the log's records until now, that it no longer holds.
func (w *fleetWorld) loses(was []fleetRecord) {
	for i, rec := range was {
		if i >= len(w.log.recs) || !statelog.SameRecord(w.log.recs[i].at, rec.at) {
			w.losses = append(w.losses, fleetLoss{uint64(i) + 1, rec.at, len(w.accepted)})
		}
	}
}

// shorten is the log restored to recs, under every node: one whose rows go on past what they are of holds
// a history the log lost, until it re-anchors, takes another's rows or a longer copy brings it all back.
func (w *fleetWorld) shorten(recs []fleetRecord, ids map[string]uint64, first uint64) {
	was := slices.Clone(w.log.recs)
	w.log.recs, w.log.ids, w.log.first = recs, ids, first
	w.loses(was)
	for _, room := range w.rooms {
		on := slices.ContainsFunc(recs, func(rec fleetRecord) bool { return rec.id == room.op })
		if !on && !room.lost {
			room.answered = len(w.accepted)
		}
		room.lost = !on
	}
	created, _ := w.log.CreatedAt(w.t.Context())
	if !w.floorStays && sameLog(w.floor.created, created) {
		w.floors = slices.DeleteFunc(w.floors, func(f fleetFloor) bool {
			return f.at > len(recs) || !sameLog(f.created, created) || f.seq >= first
		})
		w.floor, w.floorBy = fleetStands{}, ""
		if last := len(w.floors) - 1; last >= 0 {
			w.floor, w.floorBy = w.floors[last].fleetStands, w.floors[last].by
		}
	}
	for _, m := range slices.Concat(w.nodes, w.copies) {
		if !m.astray {
			m.line = was
		}
		same := uint64(alikeUpTo(m.line, recs))
		cp, _ := m.checkpoint(w.t.Context())
		if m.wentOn > same {
			m.wentOn = 0
		}
		if m.astray = m.keyed(created) && max(cp.At.Seq, cp.Opener.Seq) > same; m.astray {
			m.shared = same
		}
	}
	for _, m := range w.nodes {
		m.build()
	}
}

// fleetDiffers is one node's reading that isn't what the rows of who applied it all say.
type fleetDiffers struct {
	reader *fleetNode
	says   string
}

// differ is every such reading as things stand. TWO MAY DIFFER FOR A WHILE, where a trim or a
// restore took what tells them apart, or a log was built again under one of them: what it may
// never do is lose a write meanwhile ([fleetWorld.judge]) or last ([fleetWorld.settles]).
func (w *fleetWorld) differ() (found []fleetDiffers) {
	ctx := w.t.Context()
	_, first, _, _ := w.log.Span(ctx)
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
			unread := uint64(1)
			switch {
			case at.live && n.astray:
				unread = n.shared + 1
			case at.live:
				unread = at.seq + 1
			}
			for _, x := range ids {
				if unread < first && !reads[x] {
					// THE STRICT SIDE: what the trim removed unread can have evicted x, and a
					// node that can't tell counts it.
					continue
				}
				if reads[x] != truth[x] {
					found = append(found, fleetDiffers{n, fmt.Sprintf("READS %s: %s reads %s evicted=%v, %s's rows say %v",
						how, n.id, x, reads[x], m.id, truth[x])})
				}
			}
		}
	}
	return found
}

// settles plays on while readings differ: the operator of each node that doesn't follow the log
// asks it to re-anchor, and it goes on, or is told why it may not and so writes nothing. It
// answers the readings that then still differ, of a node that goes on or was told nothing.
func (w *fleetWorld) settles(up map[string]bool) (found []string) {
	told := map[*fleetNode]bool{}
	for range 3 {
		if len(w.differ()) == 0 {
			return nil
		}
		w.say("  THE READINGS DIFFER, and whoever stands still is asked to go on")
		w.log.forget()
		for _, n := range w.nodes {
			if told[n] = false; up[n.id] && !n.up() {
				told[n] = n.reanchors(false) != nil
			}
		}
		for _, n := range w.nodes {
			n.beat(true, up)
		}
		found = append(found, w.judge()...)
	}
	for _, f := range w.differ() {
		if f.reader.up() || !told[f.reader] {
			found = append(found, f.says)
		}
	}
	return found
}

// judge is what was answered and isn't so in the rows of who applied it all, and who may go on
// past whom.
func (w *fleetWorld) judge() (found []string) {
	ctx := w.t.Context()
	created, _, _, _ := w.log.Span(ctx)
	for _, m := range w.truths() {
		for i, a := range w.accepted {
			if !sameLog(a.created, created) || a.seq > m.stands().seq || m.holdsOp(a.op) {
				continue
			}
			_, _, _, held, _ := w.log.At(ctx, a.seq)
			switch {
			case !held || w.log.recs[a.seq-1].id != a.op || m.took[a.op] || m.given[a.op] || a.abandoned || w.givenBack(m, a.seq):
			case w.taken(m, a.seq):
				m.took[a.op] = true
			case a.applied && !w.told(a):
				found = append(found, fmt.Sprintf("LOST: %s's %s at %d was applied, and %s went past it with nobody told", a.by,
					a.what, a.seq, m.id))
			case w.voided(m, a.seq):
				m.given[a.op] = true
			case !a.live && !m.left[a.op] || !w.contested(m, a, i):
				found = append(found, fmt.Sprintf("LOST: %s's %s at %d was accepted, and %s applied it nowhere", a.by, a.what, a.seq, m.id))
			}
		}
	}
	found = append(append(append(found, w.asBefore()...), w.alike()...), w.unasked...)
	return append(append(found, w.pastEachOther()...), w.turnedAway()...)
}

// turnedAway is every node that was told it went on, and whose rows then evict it by a gate from
// before the record it went on with.
func (w *fleetWorld) turnedAway() (found []string) {
	for _, n := range w.nodes {
		if n.wentOn == 0 || !n.stands().live {
			continue
		}
		rows, err := chatlet.Domain{}.Evictions(w.t.Context(), n.estate.Reader())
		w.must(err)
		for _, row := range rows {
			from := statelog.Unpack(chatlet.Domain{}.Stream().Name, int64(row.From))
			if row.NodeID == n.id && !row.Back && from.Seq < n.wentOn {
				found = append(found, fmt.Sprintf("TURNED AWAY: %s was told it went on at %d, and its rows evict it as of %d",
					n.id, n.wentOn, from.Seq))
			}
		}
	}
	return found
}

// told is whether an operator gave a up: by the force flag, or in evicting its writer since the
// generation it was written in was opened. An eviction from before that says nothing of a node
// that came back by opening it.
func (w *fleetWorld) told(a fleetAccepted) bool {
	since := min(w.opened[a.gen], len(w.evicts))
	return a.given || slices.Contains(w.evicts[since:], fleetEviction{a.by, a.created})
}

// openerSubject is a generation record's, but for its number.
const openerSubject = "crewlet.chat.log.generation."

// pastEachOther is every two nodes that may each re-anchor past the other: each goes on though
// the other's record is on the log before its own. Where one stops the other, the first decides.
func (w *fleetWorld) pastEachOther() (found []string) {
	opens := map[*fleetNode]fleetRecord{}
	for _, n := range w.nodes {
		if at := n.stands(); at.live && !at.stopped {
			continue
		}
		// ONE THAT GOES ON IN AN OPEN GENERATION writes nothing that another could pass.
		if rec, goes := n.would(false); goes && rec.subject != "" {
			opens[n] = rec
		}
	}
	past := func(n, m *fleetNode) bool {
		kept := w.log.recs
		w.log.recs = append(slices.Clone(kept), opens[m])
		defer func() { w.log.recs = kept }()
		_, goes := n.would(false)
		return goes
	}
	for n := range opens {
		for m := range opens {
			if n.id < m.id && past(n, m) && past(m, n) {
				found = append(found, fmt.Sprintf("BOTH: %s and %s may each re-anchor past the other", n.id, m.id))
			}
		}
	}
	return found
}

func gateSubject(node string) string {
	return chatlet.Domain{}.Stream().SubjectPrefix + "." + chatlet.Domain{}.EvictionSubject(node).String()
}

// givenBack is whether the gate at seq evicts a node that has forced its own way on since, over a
// log nobody could put in order, behind m's rows: its record says that it counts all the same. Only
// one its operator asked for with the force flag: whoever evicted the node was told otherwise.
func (w *fleetWorld) givenBack(m *fleetNode, seq uint64) bool {
	gate, _ := w.gateAt(seq)
	past := m.past()
	for gen := uint32(1); gen <= m.stands().gen; gen++ {
		opened := w.openedAt(gen)
		if past[gen] || opened <= seq || !w.passed[gen].forced {
			continue
		}
		_, payload, _, _, err := w.whole().At(w.t.Context(), opened)
		w.must(err)
		env, err := chatlet.Domain{}.Envelope(payload)
		w.must(err)
		says, err := chatlet.GenerationRecord{}.GenerationDecided(payload)
		w.must(err)
		if gate.evicts && says.Gates.Back && env.Writer == gate.node {
			return true
		}
	}
	return false
}

// contested is whether m's rows drop a, the i-th gate accepted, though it holds for rows where
// its writer stood, which m's had left when it landed: for whoever stands there and goes on, it
// counts. Until somebody does, m's rows and the nodes left behind answer differently, by
// design. One accepted while m's rows stood there too was m's to take or to make void.
func (w *fleetWorld) contested(m *fleetNode, a fleetAccepted, i int) bool {
	line, past, left := w.genAt(a.seq), m.past(), m.left[a.op]
	for gen := line + 1; gen <= m.stands().gen; gen++ {
		at := w.passed[gen]
		left = left || !past[gen] && sameLog(at.created, a.created) && at.gates <= i
	}
	return left && !w.taken(m, a.seq) && w.holds(a.seq, line, a.past)
}

// openedAt is where the newest record that opened gen landed, trimmed or not.
func (w *fleetWorld) openedAt(gen uint32) uint64 {
	subject, _ := chatlet.GenerationRecord{}.GenerationSubject(gen)
	return w.untrimmed().lastOn(chatlet.Domain{}.Stream().SubjectPrefix + "." + subject.String())
}

// holds is whether the gate at seq applies for rows at generation line: it is of one that they
// went through, and the last gate on its writer before it that applies there is no eviction.
func (w *fleetWorld) holds(seq uint64, line uint32, past map[uint32]bool) bool {
	gate, held := w.gateAt(seq)
	if !held || gate.gen > line || past[gate.gen] {
		return false
	}
	for at := seq - 1; at > 0; at-- {
		if on, is := w.gateAt(at); is && on.node == gate.writer && w.holds(at, line, past) {
			return !on.evicts
		}
	}
	return true
}

// fleetGate is a gate as the log holds it.
type fleetGate struct {
	node, writer, op string
	gen              uint32
	evicts           bool
}

func (w *fleetWorld) genAt(seq uint64) uint32 {
	gate, _ := w.gateAt(seq)
	return gate.gen
}

func (w *fleetWorld) gateAt(seq uint64) (fleetGate, bool) {
	subject, body, _, held, err := w.whole().At(w.t.Context(), seq)
	w.must(err)
	node, isGate := strings.CutPrefix(subject, gateSubject("")+".")
	if !held || !isGate {
		return fleetGate{}, false
	}
	env, err := chatlet.Domain{}.Envelope(body)
	w.must(err)
	says, err := chatlet.Domain{}.Evicts(body)
	w.must(err)
	return fleetGate{node, env.Writer, env.OpID, env.Gen, says.Evicts}, true
}

// taken is whether m's rows have the gate at seq by the reanchor of a restored log, which takes
// the outcome of the ones it never read and no operation of theirs: they say what it did, or
// another gate on that node came after it.
func (w *fleetWorld) taken(m *fleetNode, seq uint64) bool {
	ctx := w.t.Context()
	cp, _ := m.checkpoint(ctx)
	for gen := cp.At.Generation; gen > 0; gen-- {
		opened := w.openedAt(gen)
		if opened <= seq {
			continue
		}
		_, payload, _, _, err := w.whole().At(ctx, opened)
		w.must(err)
		says, err := chatlet.GenerationRecord{}.GenerationDecided(payload)
		w.must(err)
		if says.Gates.Since == 0 {
			continue
		}
		gate := w.log.recs[seq-1].subject
		if w.untrimmed().lastOn(gate) > seq {
			return true
		}
		_, body, _, _, err := w.whole().At(ctx, seq)
		w.must(err)
		on, err := chatlet.Domain{}.Evicts(body)
		w.must(err)
		return m.rows()[gate[strings.LastIndex(gate, ".")+1:]] == on.Evicts
	}
	return false
}

// voided is whether m's own reanchors gave up the generation the gate at seq was written in.
func (w *fleetWorld) voided(m *fleetNode, seq uint64) bool {
	_, payload, _, _, err := w.standing().At(w.t.Context(), seq)
	w.must(err)
	env, err := chatlet.Domain{}.Envelope(payload)
	w.must(err)
	return m.past()[env.Gen]
}
