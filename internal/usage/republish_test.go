package usage_test

import (
	"cmp"
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// fleetLog is the usage log as two data nodes hold it: every record node-a
// publishes is applied into its own estate, and into the PEER's — the node
// that will re-anchor — only while the peer's applier follows the log.
//
// AND THE BROKER'S DUPLICATE WINDOW, which is what a republish has to get past:
// a record under an operation id the log already holds is collapsed onto that
// copy, applied nowhere new and answered as the copy's. Every id is held for
// the life of the case, which is the window at its widest — a republish
// minutes after the original is inside the real one.
type fleetLog struct {
	t          *testing.T
	own, peer  *store.DB
	mu         sync.Mutex
	seq        uint64
	peerFollow bool
	held       map[string]bool
	sent       []string
	unresolved int
	// writer is the node that publishes, node-a where it is empty.
	writer string
	// onSend runs once, as the next record is sent.
	onSend func()

	// at is the record the log holds at each sequence, and first where it starts.
	at    map[uint64]heldRecord
	first uint64
}

// heldRecord is one record as the log holds it.
type heldRecord struct {
	subject string
	body    []byte
}

func (l *fleetLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, held := l.at[seq]
	return rec.subject, rec.body, time.Time{}, held, nil
}

func (l *fleetLog) LastSeq(_ context.Context, subject string) (last uint64, found bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for seq, rec := range l.at {
		if rec.subject == subject {
			last, found = max(last, seq), true
		}
	}
	return last, found, nil
}

func (*fleetLog) Open(framed []byte) ([]byte, error) { return framed, nil }

func (l *fleetLog) Bounds(context.Context) (uint64, uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(l.first, 1), l.seq, nil
}

// restore takes every record past through away, with the operation each was sent
// under, and has another node write the log past where it ended.
func (l *fleetLog) restore(through uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for seq := range l.at {
		if seq > through {
			delete(l.at, seq)
		}
	}
	l.held = map[string]bool{}
	l.seq += 10
}

func (l *fleetLog) Publish(ctx context.Context, req statelog.Request) (statelog.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var decision statelog.Decision
	err := l.own.Replicated().Read(ctx, func(tx *sql.Tx) (err error) {
		decision, err = req.Decide(tx, statelog.Stamp{Writer: cmp.Or(l.writer, "node-a"), Gen: 1})
		return err
	})
	if err != nil {
		return statelog.Result{}, err
	}
	env, err := usage.Domain{}.Envelope(decision.Payload)
	if err != nil {
		return statelog.Result{}, err
	}
	l.sent = append(l.sent, env.Subject.String())
	if during := l.onSend; during != nil {
		l.onSend = nil
		during()
	}
	if l.unresolved > 0 {
		l.unresolved--
		return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: req.OpID}, nil
	}
	if l.held[req.OpID] {
		return statelog.Result{Outcome: statelog.OutcomeApplied, OpID: req.OpID,
			Collapsed: true}, nil
	}
	l.held[req.OpID] = true
	l.seq++
	if l.at == nil {
		l.at = map[uint64]heldRecord{}
	}
	l.at[l.seq] = heldRecord{body: decision.Payload,
		subject: topics.LogSubject(topics.UsageLogPrefix, env.Subject.Kind, env.Subject.ID)}
	rec := statelog.Record{Envelope: env, Payload: decision.Payload,
		Position: statelog.Position{Stream: usage.Domain{}.Stream().Name, Generation: 1, Seq: l.seq}}
	if err := applyRecord(ctx, l.own, rec); err != nil {
		return statelog.Result{}, err
	}
	if l.peerFollow {
		if err := applyRecord(ctx, l.peer, rec); err != nil {
			return statelog.Result{}, err
		}
	}
	return statelog.Result{Outcome: statelog.OutcomeApplied, OpID: req.OpID}, nil
}

// follow sets whether the peer's applier follows the log.
func (l *fleetLog) follow(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.peerFollow = on
}

// sentOn counts the records sent on subjects of one day since the last reset.
func (l *fleetLog) sentOn(day string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.sent {
		if strings.Contains(s, day) {
			n++
		}
	}
	return n
}

func (l *fleetLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = nil
}

// seenGenerations is the fleet's usage generations as a case sets them — what
// the engine's heartbeat would have read off the positions register.
type seenGenerations struct {
	mu   sync.Mutex
	g    usage.Generations
	read bool
}

func (s *seenGenerations) set(g usage.Generations) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.g, s.read = g, true
}

func (s *seenGenerations) get() (usage.Generations, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.g, s.read
}

// fleetPublisher is node-a's publisher over its own store, into l, holding the
// generations seen reports.
func fleetPublisher(t *testing.T, own *store.DB, l *fleetLog, c *clock,
	seen *seenGenerations) *usage.Publisher {

	t.Helper()
	return fleetPublisherLogging(t, own, l, c, seen, &refusalLines{})
}

// fleetPublisherLogging is [fleetPublisher] writing its lines to lines.
func fleetPublisherLogging(t *testing.T, own *store.DB, l *fleetLog, c *clock,
	seen *seenGenerations, lines *refusalLines) *usage.Publisher {

	t.Helper()
	return buildFleetPublisher(t, own, l, l, c, seen, lines)
}

// fleetPublisherReading is [fleetPublisher] reading the log's records off records.
func fleetPublisherReading(t *testing.T, own *store.DB, l *fleetLog, records usage.Records,
	c *clock, seen *seenGenerations) *usage.Publisher {

	t.Helper()
	return buildFleetPublisher(t, own, l, records, c, seen, &refusalLines{})
}

func buildFleetPublisher(t *testing.T, own *store.DB, l *fleetLog, records usage.Records,
	c *clock, seen *seenGenerations, lines *refusalLines) *usage.Publisher {

	t.Helper()
	started(t, own, "node-a", c.now())
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(c.now, nil),
		Store: own, Log: l, Records: records, Estate: own.Replicated(), NodeID: "node-a",
		Caught:      caught,
		Generations: seen.get,
		Zone:        func() *time.Location { return santiago },
		Now:         c.now,
		FireHistory: fireHistory,
		Logger:      slog.New(slog.NewTextHandler(lines, nil)),
	})
	if err != nil {
		t.Fatalf("build the publisher: %v", err)
	}
	return p
}

// A RESTORED USAGE LOG WHOSE DAYS MOVED AFTER THE RESTORE CONVERGES AFTER THE
// REANCHOR.
//
// Days node-a published into the tail the log lost are in its own rows alone, and it
// sends them no more: on the peer both would stay stale 181 days. What reaches the
// peer is the rise in its generation: node-a republishes every day its event log
// holds, under operation ids no earlier copy carries (the broker would collapse an
// unchanged day onto a copy the log lost), and records the generations answered so a restart does not repeat.
// Mutations, each checked red: no pass on a rise; ids that do not cover the
// generations; the pass recorded as answered before it settles; a restart
// that does not read what was answered.
func TestARestoredUsageLogConvergesAfterTheReanchor(t *testing.T) {
	t.Parallel()
	own, peer := openStore(t), openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	c := &clock{t: noon}
	yesterday, older := daysBack(noon, 1, 10), daysBack(noon, 5, 10)
	ev := &events{t: t, db: own}
	ev.phase(yesterday, "seat-1", "t1", "execute", "", 5, 1)
	ev.phase(older, "seat-2", "t2", "execute", "", 7, 1)

	l := &fleetLog{t: t, own: own, peer: peer, peerFollow: true, held: map[string]bool{}}
	seen := &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0, "node-b": 0})
	p := fleetPublisher(t, own, l, c, seen)
	// THE FIRST PASS: a node that never answered any generations publishes
	// every day once — the older one included, which is what puts it in
	// the peer's rows before the restore.
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the first flush: %v", err)
	}
	if got := spendOn(t, peer, older); got["seat-2"] != 7 {
		t.Fatalf("before the restore the peer holds %v five days back, want seat-2's 7", got)
	}

	// THE TAIL THE RESTORE TAKES AWAY: the peer never applies what node-a publishes
	// from here on. NODE-A'S DAYS MOVE IN IT: yesterday's last turn written after midnight,
	// and a custody batch of five days back settled as kept.
	ev.phase(yesterday.Add(13*time.Hour), "seat-1", "t1b", "execute", "", 50, 1)
	keep(t.Context(), t, own, "late-batch", custodyPhase(t, "late", older.Add(time.Hour), santiago, "seat-2", 70))
	l.follow(false)
	c.set(noon.Add(time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush while the peer waits: %v", err)
	}
	if got := spendOn(t, own, yesterday); got["seat-1"] != 55 {
		t.Fatalf("node-a holds %v yesterday, want 55 — the late turn was not published", got)
	}

	// THE REANCHOR: the peer reads what is written from here on, and its row names
	// its next generation.
	l.follow(true)
	c.set(noon.Add(2 * time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("a flush before the rise is seen: %v", err)
	}
	if got := spendOn(t, peer, yesterday); got["seat-1"] != 5 {
		t.Fatalf("the peer holds %v yesterday before node-a sees the rise, want the "+
			"pre-restore 5 — the case is not reaching the state it is about", got)
	}
	seen.set(usage.Generations{"node-a": 0, "node-b": 1})
	c.set(noon.Add(3 * time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush that sees the rise: %v", err)
	}
	if got := spendOn(t, peer, yesterday); got["seat-1"] != 55 {
		t.Errorf("after the reanchor the peer holds %v yesterday, want node-a's 55", got)
	}
	if got := spendOn(t, peer, older); got["seat-2"] != 77 {
		t.Errorf("after the reanchor the peer holds %v five days back, want node-a's 77", got)
	}
	recorded, ok, err := own.UsageRepublished(t.Context())
	if err != nil || !ok || recorded.Generations != "node-a@0,node-b@1" {
		t.Errorf("node-a recorded %+v (%v, %v) as answered, want the generations of the rise",
			recorded, ok, err)
	}

	// A RESTART ANSWERS NOTHING IT ALREADY ANSWERED: the next start owes
	// today and yesterday by its watermark, and nothing older.
	l.reset()
	again := fleetPublisher(t, own, l, &clock{t: noon.Add(4 * time.Minute)}, seen)
	if err := again.Flush(t.Context()); err != nil {
		t.Fatalf("the restart's flush: %v", err)
	}
	if n := l.sentOn(older.Format(time.DateOnly)); n != 0 {
		t.Errorf("a restart sent %d record(s) five days back for a rise it had already "+
			"answered", n)
	}
}

// A PASS THAT DID NOT SETTLE IS ANSWERED AGAIN BY THE NEXT START.
//
// The generations a pass answers are recorded only once every day it derived
// has landed, so a process that stops with one publish unresolved leaves the
// rise unanswered, and its next start — seeing the same generations on its
// first beat — publishes every day again. Recorded at the start of the pass
// instead, a crash in the middle lost the rest of it for good.
func TestAPassThatDidNotSettleIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	own, peer := openStore(t), openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	older := daysBack(noon, 5, 10)
	ev := &events{t: t, db: own}
	ev.phase(older, "seat-2", "t2", "execute", "", 7, 1)

	l := &fleetLog{t: t, own: own, peer: peer, peerFollow: true, held: map[string]bool{},
		unresolved: 1}
	seen := &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0, "node-b": 1})
	first := fleetPublisher(t, own, l, &clock{t: noon}, seen)
	if err := first.Flush(t.Context()); err != nil {
		t.Fatalf("the first flush: %v", err)
	}
	if _, ok, err := own.UsageRepublished(t.Context()); err != nil || ok {
		t.Fatalf("a pass with a publish unresolved was recorded as answered (%v, %v)", ok, err)
	}

	l.reset()
	second := fleetPublisher(t, own, l, &clock{t: noon.Add(time.Minute)}, seen)
	if err := second.Flush(t.Context()); err != nil {
		t.Fatalf("the restart's flush: %v", err)
	}
	if n := l.sentOn(older.Format(time.DateOnly)); n == 0 {
		t.Error("the restart sent nothing five days back, so the rise the first " +
			"process never finished answering is lost")
	}
	if recorded, ok, err := own.UsageRepublished(t.Context()); err != nil || !ok ||
		recorded.Generations != "node-a@0,node-b@1" {
		t.Errorf("after the restart's pass node-a recorded %+v (%v, %v)", recorded, ok, err)
	}
}

// A SNAPSHOT THAT REPLACED THE ROWS OWES EVERY DAY AGAIN, with no generation risen:
// a day this node published into a tail the log lost is in no log and not in the
// donor's rows, and it does not move, so no ordinary tick sends it. The donor holds
// it afterwards, as this node does.
func TestADayTheLogLostReachesTheDonorOnceItsRowsAreAdopted(t *testing.T) {
	t.Parallel()
	own, donor := openStore(t), openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	older := daysBack(noon, 5, 10)
	ev := &events{t: t, db: own}
	ev.phase(older, "seat-2", "t2", "execute", "", 7, 1)

	// THE TAIL: published, applied here alone, and gone from the restored log with
	// the operation it was sent under.
	l := &fleetLog{t: t, own: own, peer: donor, held: map[string]bool{}}
	seen := &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0, "node-b": 0})
	c := &clock{t: noon}
	p := fleetPublisher(t, own, l, c, seen)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush into the tail: %v", err)
	}
	if got := spendOn(t, own, older); got["seat-2"] != 7 {
		t.Fatalf("the premise: node-a holds %v, want 7", got)
	}
	l.reset()
	l.held = map[string]bool{}
	l.follow(true)

	// THE DONOR'S ROWS, which never held the day, in place of this node's.
	if err := own.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for _, table := range []string{"usage_tokens", "usage_turns", "usage_tool_calls"} {
			if _, err := tx.ExecContext(t.Context(), "DELETE FROM "+table); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("replace the rows: %v", err)
	}
	c.set(noon.Add(time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("a flush nobody told: %v", err)
	}
	if got := spendOn(t, own, older); got["seat-2"] != 0 {
		t.Fatalf("an ordinary tick sent the day again (%v), so the case shows nothing", got)
	}

	nameTheCopy(t, own, "the-donors-rows")
	c.set(noon.Add(2 * time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush after the adoption: %v", err)
	}
	for node, db := range map[string]*store.DB{"node-a": own, "the donor": donor} {
		if got := spendOn(t, db, older); got["seat-2"] != 7 {
			t.Errorf("%s holds %v five days back after the adoption, want 7", node, got)
		}
	}
}

// nameTheCopy names db's replicated rows a new copy, as an adoption names the file
// it is about to install.
func nameTheCopy(t *testing.T, db *store.DB, name string) {
	t.Helper()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_estate SET instance = ? WHERE id = 1`, name)
		return err
	}); err != nil {
		t.Fatalf("name the copy %s: %v", name, err)
	}
}

// THE DAYS ARE OWED ONCE FOR EACH COPY OF THE ROWS, WHEREVER THE NODE WAS KILLED.
//
// An adoption names its file before the rename that installs it, so a kill leaves
// one of two states: the old copy, which owes nothing, or the new one, which owes
// every day to the next start. A pass that began on the old rows and settles after
// the new ones are in place answers for the old: recorded for the new, the days the
// donor lacks would be owed by nobody.
// Mutations: settle for the copy the store holds at that moment; compare nothing.
func TestAnAdoptionOwesTheDaysOnce(t *testing.T) {
	t.Parallel()
	own, peer := openStore(t), openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	older := daysBack(noon, 5, 10)
	ev := &events{t: t, db: own}
	ev.phase(older, "seat-2", "t2", "execute", "", 7, 1)

	l := &fleetLog{t: t, own: own, peer: peer, peerFollow: true, held: map[string]bool{}}
	seen := &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0, "node-b": 0})
	c := &clock{t: noon}
	p := fleetPublisher(t, own, l, c, seen)
	ticks := 0
	flush := func(p *usage.Publisher) int {
		t.Helper()
		l.reset()
		ticks++
		c.set(noon.Add(time.Duration(ticks) * time.Minute))
		if err := p.Flush(t.Context()); err != nil {
			t.Fatalf("flush %d: %v", ticks, err)
		}
		return l.sentOn(older.Format(time.DateOnly))
	}
	restart := func() *usage.Publisher { t.Helper(); return fleetPublisher(t, own, l, c, seen) }

	once := flush(p)
	if once == 0 {
		t.Fatal("the premise: the first pass sent nothing five days back")
	}
	if n := flush(p); n != 0 {
		t.Fatalf("a tick with nothing moved sent %d record(s) five days back", n)
	}

	nameTheCopy(t, own, "first")
	end := l.seq
	if n := flush(p); n != once {
		t.Errorf("the tick after an adoption sent %d record(s) five days back, want one pass's %d", n, once)
	}
	if l.seq != end {
		t.Errorf("days the log holds took it from %d to %d, want nothing new on it", end, l.seq)
	}
	if n := flush(p); n != 0 {
		t.Errorf("the tick after the pass sent %d record(s) five days back again", n)
	}

	// KILLED BEFORE THE RENAME, or simply restarted: the same rows.
	if n := flush(restart()); n != 0 {
		t.Errorf("a restart on the same rows sent %d record(s) five days back", n)
	}

	// KILLED AFTER IT, with no publisher running. The broker has forgotten the
	// operations by now, so the days land a second time and count once.
	nameTheCopy(t, own, "second")
	l.held = map[string]bool{}
	p = restart()
	if n := flush(p); n != once {
		t.Errorf("the start after the kill sent %d record(s) five days back, want one pass's %d", n, once)
	}
	for node, db := range map[string]*store.DB{"node-a": own, "the peer": peer} {
		if got := spendOn(t, db, older); got["seat-2"] != 7 {
			t.Errorf("%s counts %v for a day that landed twice, want 7", node, got)
		}
	}
	if n := flush(restart()); n != 0 {
		t.Errorf("the start after that one sent %d record(s) five days back again", n)
	}

	// INSTALLED WHILE A PASS RUNS, and killed once that pass has settled.
	nameTheCopy(t, own, "third")
	l.onSend = func() { nameTheCopy(t, own, "fourth") }
	flush(p)
	if n := flush(restart()); n != once {
		t.Errorf("the start after a pass that settled over new rows sent %d record(s) "+
			"five days back, want one pass's %d", n, once)
	}
}

// A NODE JOINING IS NOT A REANCHOR.
//
// A joining data node appears at its donor snapshot's generation and lacks
// nothing a tail could hold, so a node first seen at zero starts no pass; only
// a rise does (above the generation last answered, or above zero for a node
// first seen). A change that rises nothing is recorded as answered.
//
// AND A FIRST START CLAIMS NO REANCHOR: a node whose store records no pass
// publishes every day once (nothing, on a fresh node), and its line says so
// rather than sending an operator after a reanchor nobody ran.
// Mutation: log the reanchor's detail on every pass, and the first start's
// line claims one.
func TestANodeJoiningIsNotAReanchor(t *testing.T) {
	t.Parallel()
	own, peer := openStore(t), openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	older := daysBack(noon, 5, 10)
	ev := &events{t: t, db: own}
	ev.phase(older, "seat-2", "t2", "execute", "", 7, 1)

	l := &fleetLog{t: t, own: own, peer: peer, peerFollow: true, held: map[string]bool{}}
	seen := &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0})
	c := &clock{t: noon}
	lines := &refusalLines{}
	p := fleetPublisherLogging(t, own, l, c, seen, lines)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the first flush: %v", err)
	}
	if first := lines.text(); !strings.Contains(first, "msg=usage_republish_started") ||
		strings.Contains(first, "lost records") {
		t.Errorf("a first start's pass logged %q, want usage_republish_started "+
			"claiming no loss — the log lost nothing", first)
	}

	l.reset()
	seen.set(usage.Generations{"node-a": 0, "node-c": 0})
	c.set(noon.Add(time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush after a node joined: %v", err)
	}
	if n := l.sentOn(older.Format(time.DateOnly)); n != 0 {
		t.Errorf("a node joining at generation zero sent %d record(s) five days back", n)
	}
	if recorded, _, _ := own.UsageRepublished(t.Context()); recorded.Generations != "node-a@0,node-c@0" {
		t.Errorf("the join was recorded as %+v, want the generations seen", recorded)
	}

	seen.set(usage.Generations{"node-a": 0, "node-c": 0, "node-d": 2})
	c.set(noon.Add(2 * time.Minute))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the flush after a node first seen above zero: %v", err)
	}
	if n := l.sentOn(older.Format(time.DateOnly)); n == 0 {
		t.Error("a node first seen above generation zero re-anchored its copy, and " +
			"nothing five days back was sent again")
	}
	if got := lines.text(); !strings.Contains(got, "lost records") {
		t.Errorf("the pass a rise started logged %q, want it to name the loss", got)
	}
}

// GENERATIONS ROUND-TRIP, AND A RISE IS A RISE.
func TestGenerationsRoundTripAndRise(t *testing.T) {
	t.Parallel()
	g := usage.Generations{"node-b": 3, "node-a": 0}
	if got := g.String(); got != "node-a@0,node-b@3" {
		t.Fatalf("Generations.String = %q, want the nodes in order", got)
	}
	back, err := usage.ParseGenerations(g.String())
	if err != nil || back.String() != g.String() {
		t.Fatalf("ParseGenerations(%q) = %v, %v", g.String(), back, err)
	}
	if empty, err := usage.ParseGenerations(""); err != nil || len(empty) != 0 {
		t.Fatalf("ParseGenerations(\"\") = %v, %v", empty, err)
	}
	if _, err := usage.ParseGenerations("node-a"); err == nil {
		t.Error("a node with no generation was read")
	}
	for _, tc := range []struct {
		name      string
		seen, was usage.Generations
		rises     bool
	}{
		{"unchanged", usage.Generations{"a": 1}, usage.Generations{"a": 1}, false},
		{"a node re-anchored", usage.Generations{"a": 2}, usage.Generations{"a": 1}, true},
		{"a node joined at zero", usage.Generations{"a": 1, "b": 0}, usage.Generations{"a": 1}, false},
		{"a node first seen above zero", usage.Generations{"b": 1}, usage.Generations{}, true},
		{"a node gone from the register", usage.Generations{}, usage.Generations{"a": 4}, false},
		{"another node follows the first to a generation", usage.Generations{"a": 1, "b": 1},
			usage.Generations{"a": 1, "b": 0}, false},
		{"self opens one below another node's", usage.Generations{"a": 3, "self": 1},
			usage.Generations{"a": 3, "self": 0}, true},
	} {
		if got := tc.seen.Rises(tc.was, "self"); got != tc.rises {
			t.Errorf("%s: %v rises above %v = %v, want %v", tc.name, tc.seen, tc.was, got, tc.rises)
		}
	}
}
