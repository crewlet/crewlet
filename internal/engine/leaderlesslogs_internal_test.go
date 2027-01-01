package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// onExternalBroker is a node that has yet to start, and the external broker that it keeps its logs on.
func onExternalBroker(t *testing.T) (*externaltest.Server, config.Bootstrap, *config.Company) {
	t.Helper()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Type, b.Stream.URL, b.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
	b.Coordination.Type = config.CoordinationEmbeddedKV
	b.Node.ID = coverageNodeID
	SeedStore(t, &b)
	return srv, b, cfg
}

// engineWithRecords is a node that is ready, on an external broker, with A RECORD ON EVERY LOG THAT CAN EVICT: without
// one it has read nothing there that a beat could verify, or that a peer could have gone past. again ends it and starts
// it anew, with between run while it is stopped.
func engineWithRecords(t *testing.T) (e *Engine, srv *externaltest.Server, again func(between ...func(*config.Bootstrap)) *Engine) {
	t.Helper()
	srv, b, cfg := onExternalBroker(t)
	rec, err := metrics.New() // A beat reads a log's lag for its gauge too.
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
	e, err = New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back, Metrics: rec})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
	if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "gone", OpID: statelog.NewOpID(time.Now(), "evict-gone"),
		By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("evict a node from every log: %+v, %v", res, err)
	}
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	return e, srv, func(between ...func(*config.Bootstrap)) *Engine {
		e.Stop(context.WithoutCancel(t.Context()))
		back.Close(context.WithoutCancel(t.Context()))
		for _, change := range between {
			change(&b)
		}
		next, _ := bootNodeWith(t, &b, cfg, func(*Backends) {})
		return next
	}
}

// A NODE STARTS WHILE NONE OF ITS LOGS HAS A LEADER, by what a member says of its own copy, waiting out a lookup's half
// minute at none of them. IT SERVES NOTHING OF A LOG until its rows were held against it: with a leader that says where
// the log ends, and answers no read of a record yet, a read is refused as with no leader. Then it admits seats.
//
// Mutations: have a start wait for a leader at any of the reads it makes of a log; verify its rows of each with nobody
// who leads it; serve them by the log's ends alone, as asked or as a look left them, or once their checkpoint couldn't be
// verified; ask a leader when the log was made that a peer stands on.
func TestANodeStartsWhileItsLogsHaveNoLeader(t *testing.T) {
	t.Parallel()
	e, srv, again := engineWithRecords(t)
	// A PEER'S ROW OF A LOG THAT WAS HERE BEFORE THIS ONE: at a later generation, so the start asks when this one was made.
	first := e.core.Load().log.running()[0]
	at := first.runner.Stance()
	if err := e.core.Load().log.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: map[string]coord.DomainPosition{
		first.domain.Name(): {Seq: 1, Generation: at.At.Generation + 1, StreamCreatedAt: at.KeyedTo.Add(-time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	var held []*jsapitest.Held
	for _, running := range e.core.Load().log.running() {
		held = append(held, jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(running.spec.Name), nats.Token(externaltest.Token)))
	}
	began := time.Now()
	next := again()
	if took := time.Since(began); took > time.Minute { //fixedwait:measure thirteen lookups' half minutes are six and a half, and a start is seconds
		t.Errorf("a node whose logs have no leader started after %s, want it to wait for none", took)
	}
	logs := next.core.Load().log.running()
	silent := jsapitest.Hold(t, srv.NATS(), jsapitest.MsgGet(logs[0].spec.Name), nats.Token(externaltest.Token))
	for _, log := range held {
		log.Release()
	}
	waitUntil(t, 60*time.Second, "a log whose leader answers to be served", func() bool { return readOfLog(t, logs[1]) == nil })
	if looks := looksAt(t.Context(), logs[:1], nil); looks[0].err != nil {
		t.Fatalf("premise: %s's leader says where it ends: %v", logs[0].domain.Name(), looks[0].err)
	}
	var refused *statelog.Refused
	if err := readOfLog(t, logs[0]); !errors.As(err, &refused) || refused.Code != statelog.RefuseBrokerUnreachable {
		t.Errorf("a read of %s, which nobody could hold its rows against, ends with %v, want it refused %s",
			logs[0].domain.Name(), err, statelog.RefuseBrokerUnreachable)
	}
	writes := func(log *runningLog) error {
		return next.core.Load().log.identityFor(log.domain, log.runner).Truncated()
	}
	if err := writes(logs[0]); !errors.Is(err, errUnverified) || statelog.TruncatedReason(err) != statelog.ReasonFloorUnknown {
		t.Errorf("a write of %s is refused over %v, want it to wait as its reads do", logs[0].domain.Name(), err)
	}
	if err := writes(logs[1]); err != nil {
		t.Errorf("a write of %s, whose rows were held against it, is refused over %v", logs[1].domain.Name(), err)
	}
	func() {
		s := next.core.Load().log
		s.publishing.Lock() // Between two beats: this one is made here, and has a second.
		defer s.publishing.Unlock()
		logs[0].unjudged.Store(false) // What the node had read was judged, which the checkpoint doesn't follow from.
		beat, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		s.beatOn(beat, logs[0], looksAt(beat, logs[:1], nil)[0], beatReading{at: time.Now(), rowsErr: errors.New("not asked for here")})
		if !logs[0].unverified.Load() {
			t.Errorf("a beat that couldn't read the record at %s's checkpoint takes its rows for held against it", logs[0].domain.Name())
		}
	}()
	silent.Release()
	waitUntil(t, 60*time.Second, "the node to admit seats once the logs have a leader", hydrated(t, next))
}

// readOfLog is how a read of log ends.
func readOfLog(t *testing.T, log *runningLog) error {
	_, err := log.reader.Read(t.Context(), statelog.Query{Level: statelog.ReadConsistentPrefix}, func(*sql.Tx) error { return nil })
	return err
}

// WHAT A NODE HAD READ IS HELD TO THE LOG TOO, once one that had no leader as the node started has one: with more of it
// read than its rows and the log hold, not one read is served in between, AND NO WRITE GETS ON THE LOG: the rows it
// would be decided from lack what was lost.
//
// Mutation: ask that at a start alone, or serve the rows once their checkpoint was verified; let a write go by them.
func TestAStartWithoutALeaderStillFindsWhatWasLost(t *testing.T) {
	t.Parallel()
	e, srv, again := engineWithRecords(t)
	tracker := worklet.Domain{}.Name()
	stream := e.core.Load().log.Domain(tracker).spec.Name
	if res, err := writesProject(t, e, "before", "ENG"); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("write a project: %+v, %v", res, err)
	}
	var unled *jsapitest.Held
	next := again(func(b *config.Bootstrap) {
		db, err := store.OpenNode(t.Context(), b.Store.Path, storeOptions(b, 0))
		if err != nil {
			t.Fatal(err)
		}
		known, err := statelog.ReadTo(t.Context(), db)
		own := known[stream]
		if err != nil || own.Stood.Seq == 0 {
			t.Fatalf("premise: its own database says %+v of %s, %v", own, stream, err)
		}
		own.Stood.Seq += 5
		own.Stood.StoredAt = own.Stood.StoredAt.Add(time.Second)
		if err := errors.Join(statelog.WriteReadTo(t.Context(), db, map[string]statelog.KnownRead{stream: own}), db.Close()); err != nil {
			t.Fatal(err)
		}
		unled = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(stream), nats.Token(externaltest.Token))
	})
	s := next.core.Load().log
	log := s.Domain(tracker)
	if log.runner.LostRead() != nil {
		t.Fatalf("premise: %s asks %+v with nobody who could say what the log holds", log.spec.Name, log.runner.LostRead())
	}
	s.recovering.Lock() // As while a recovery may replace the rows, so that no beat judges what the node had read.
	judges := sync.OnceFunc(s.recovering.Unlock)
	defer judges()
	func() {
		s.publishing.Lock() // Between two beats: the next one holds the rows against the log.
		defer s.publishing.Unlock()
		unled.Release()
		_, ends, err := log.log.Bounds(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		res, err := writesProject(t, next, "meanwhile", "ENG")
		var unavailable *statelog.Unavailable
		if !errors.As(err, &unavailable) || unavailable.Reason != statelog.ReasonFloorUnknown {
			t.Errorf("a write by rows that were held against nothing ends with %+v, %v, want it refused %s", res, err, statelog.ReasonFloorUnknown)
		}
		if _, now, err := log.log.Bounds(t.Context()); err != nil || now != ends {
			t.Errorf("the log ended at %d before that write and ends at %d (%v), want nothing of it stored", ends, now, err)
		}
	}()
	s.publishPositions(t.Context())
	if err := readOfLog(t, log); err == nil || !log.unverified.Load() {
		t.Errorf("a read of %s after a beat that couldn't judge what the node had read ends with %v, want it refused", stream, err)
	}
	judges()
	waitUntil(t, 60*time.Second, "the node to ask about what it had read", func() bool {
		if err := readOfLog(t, log); err == nil {
			t.Fatalf("a read of %s was served before that", stream)
		}
		return log.runner.LostRead() != nil && !log.unverified.Load() // which the same beat ends last
	})
	var refused *statelog.Refused
	if err := readOfLog(t, log); !errors.As(err, &refused) || refused.Code != statelog.RefuseWrongStream {
		t.Errorf("a read of %s then ends with %v, want it refused %s", stream, err, statelog.RefuseWrongStream)
	}
}

// losesLeaderAsItStarts has goes run as the node's start turns to its logs, whose streams it opened before. NOT BEFORE IT
// JOINED: beside a row that can't be read that asks each log's leader for the generation the fleet is on.
func losesLeaderAsItStarts(back *Backends, goes func()) {
	back.Queue = &startsLogs{Queue: back.Queue.(*jetstream.Queue), goes: sync.OnceFunc(goes)}
}

// losesLeaderAt has srv say that nobody leads stream from the first request on subject on, which answer answers as every
// later one, until back is called.
func losesLeaderAt(t *testing.T, srv *externaltest.Server, stream, subject string, answer func(*jsapitest.Read) error) (back func()) {
	t.Helper()
	var lost atomic.Bool
	at := jsapitest.AnswerAll(t, srv.NATS(), subject, func(r *jsapitest.Read) error {
		lost.Store(true)
		return answer(r)
	}, nats.Token(externaltest.Token))
	ends := jsapitest.AnswerAll(t, srv.NATS(), jsapitest.StreamInfo(stream), func(r *jsapitest.Read) error {
		if lost.Load() {
			return r.Unled()
		}
		return r.Pass()
	}, nats.Token(externaltest.Token))
	return func() {
		at.Release()
		ends.Release()
	}
}

// A LOG THAT LOSES ITS LEADER WHILE THE START IS AT IT IS ONE WITHOUT A LEADER, at whichever of the questions that the
// start still asks it, refused or met with silence: to make its reader, where the log ends, whether it holds the record that
// the node had read, and the one at its checkpoint. The node starts without waiting any of them out, serves nothing of the
// log, and does once its rows were held against a leader.
//
// Mutations: ask nobody meanwhile whether the log is led, and the start waits for minutes, which the other logs then lack;
// go on as with a leader after any of the three, and the log is served unheld.
func TestANodeStartsBesideALogThatLosesItsLeaderMeanwhile(t *testing.T) {
	t.Parallel()
	tracker := worklet.Domain{}
	stream := tracker.Stream().Name
	silence := func(*jsapitest.Read) error { return nil }
	for name, tc := range map[string]struct {
		subject string
		answer  func(*jsapitest.Read) error
		rows    bool // whether the node still has them: one without makes its reader anew, and asks for the record it had stood at
		placed  bool // whether its reader is made by then
	}{
		"as its reader is made":                                 {jsapitest.ConsumerCreate(stream), silence, false, false},
		"before it says where it ends":                          {jsapitest.ConsumerInfo(stream, ">"), (*jsapitest.Read).Pass, true, true},
		"before it says what it still holds":                    {jsapitest.MsgGet(stream), (*jsapitest.Read).Leaderless, false, true},
		"before it says what it still holds, in silence":        {jsapitest.MsgGet(stream), silence, false, true},
		"before it says what it holds at the node's checkpoint": {jsapitest.MsgGet(stream), (*jsapitest.Read).Leaderless, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, srv, again := engineWithRecords(t)
			var back func()
			began := time.Now()
			next := again(func(b *config.Bootstrap) {
				if !tc.rows {
					(&lostRead{node: *b}).drops(t, false)
				}
				back = losesLeaderAt(t, srv, stream, tc.subject, tc.answer)
				began = time.Now()
			})
			if took := time.Since(began); took > 2*time.Minute { //fixedwait:measure a start is seconds, and one that waits for the record's read takes this broker's five minutes or six
				t.Errorf("the node started after %s, want it not to wait out a question that nobody answers", took)
			}
			running := next.core.Load().log.Domain(tracker.Name())
			if placed := running.consumer.Placed(); placed != tc.placed {
				t.Errorf("premise: the log's reader is made: %v, want %v", placed, tc.placed)
			}
			if err := readOfLog(t, running); err == nil || !running.unverified.Load() {
				t.Errorf("a read of rows that were held against no leader ends with %v, want it refused", err)
			}
			back()
			waitUntil(t, 60*time.Second, "the log to be served", func() bool {
				return readOfLog(t, running) == nil && hydrated(t, next)()
			})
		})
	}
}

// startsLogs runs goes as the start asks for the time that its logs' consumers are given, the first it does once joined.
type startsLogs struct {
	*jetstream.Queue
	opened atomic.Bool
	goes   func()
}

func (q *startsLogs) DomainLog(ctx context.Context, stream string) (*jetstream.DomainLog, error) {
	q.opened.Store(true)
	return q.Queue.DomainLog(ctx, stream)
}

func (q *startsLogs) Clustered() jsprovision.Clustered {
	if q.opened.Load() {
		q.goes()
	}
	return q.Queue.Clustered()
}

// A WITNESS THAT CAN'T BE READ IS ASKED ABOUT though the start that found it heard no leader, and though the node ended
// before it heard one: the first beat writes over the node's row, as it must for its other logs, and the next start finds
// one that reads. NOR DO THE ROWS FILL UP FIRST, which would pass for rows that this node had all along.
//
// ONCE A LEADER HELD IT AGAINST A LOG WITH RECORDS IT WAITS FOR SOMEBODY, as one that a start with a leader asked: also
// where that log is built anew before the node's rows are, and holds nothing.
//
// Mutations: write the question down only once a leader is heard; let the applier go before the rows were judged; note no
// log for the question, as such a start or as the first leader's.
func TestAStartWithoutALeaderAsksWhatAnUnreadWitnessSaid(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		witness  statelog.ReadWitness
		lose     func(*lostRead, *testing.T)
		led      bool
		midstart bool // the leader goes once the start heard from it
	}{
		"its snapshot's manifest":               {statelog.WitnessSnapshot, (*lostRead).spoils, false, false},
		"its row in the register":               {statelog.WitnessRegister, (*lostRead).forgetsSnapshots, false, false},
		"its row, with a leader from the start": {statelog.WitnessRegister, (*lostRead).forgetsSnapshots, true, false},
		"its row, with a leader for a moment":   {statelog.WitnessRegister, (*lostRead).forgetsSnapshots, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := worklet.Domain{}
			n := readsPastACopy(t)
			n.brokerBack(t)
			n.drops(t, true)
			c.lose(n, t)
			srv := n.together(t)
			SeedStore(t, &n.node)
			var leads func()
			e, back := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) {
				if c.witness == statelog.WitnessRegister {
					unreadRow(t, back, n.node.Node.ID, false)
				}
				if !c.led {
					losesLeaderAsItStarts(back, func() {
						if c.midstart {
							leads = losesLeaderAt(t, srv, tracker.Stream().Name, jsapitest.ConsumerInfo(tracker.Stream().Name, ">"), (*jsapitest.Read).Pass)
							return
						}
						leads = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(tracker.Stream().Name), nats.Token(externaltest.Token)).Release
					})
				}
			})
			s := e.core.Load().log
			running := s.Domain(tracker.Name())
			if running.unverified.Load() == c.led {
				t.Fatalf("premise: the tracker's log had a leader as the node started: %v, want %v", !c.led, c.led)
			}
			for _, other := range s.running() {
				if other != running {
					waitUntil(t, 20*time.Second, other.domain.Name()+" to be read to its end", other.runner.Drained)
				}
			}
			s.publishPositions(t.Context())
			if _, held, err := back.Fleet.PositionsOf(t.Context(), n.node.Node.ID); err != nil || !held {
				t.Errorf("the node's row beside a log that has no leader is there: %v (%v), want it written", held, err)
			}
			if at := running.runner.Committed(); at.Seq > 0 && !c.led || !remembersAsked(t, e) {
				t.Errorf("with nobody who leads the log its rows moved to %s, and that the node asks is written down: %v; want neither moved, and it written",
					at, remembersAsked(t, e))
			}
			stopNode(e, back)

			e, back = bootNode(t, &n.node, n.cfg)
			running = e.core.Load().log.Domain(tracker.Name())
			if !c.led {
				leads()
			}
			waitUntil(t, 60*time.Second, "the node to ask what it had read", func() bool { return running.runner.LostRead() != nil })
			if lost := running.runner.LostRead(); lost.By != c.witness || lost.Unread == "" {
				t.Errorf("started again, the node asks %+v, want the question by %s", lost, c.witness)
			}
			waitUntil(t, 20*time.Second, "the loop to read the log to its end", running.runner.Drained)
			refusesTheTracker(t, e)
			stopNode(e, back)

			n.drops(t, false)
			n.node.Stream.URL = externaltest.Start(t, queue.MaxPayloadBytes).URL()
			e, back = bootNode(t, &n.node, n.cfg)
			running = e.core.Load().log.Domain(tracker.Name())
			if stats, err := running.log.Stats(t.Context()); err != nil || stats.LastSeq > 0 {
				t.Fatalf("premise: the log that was built anew ends at %d (%v)", stats.LastSeq, err)
			}
			if lost := running.runner.LostRead(); lost == nil || lost.By != c.witness || lost.Unread == "" {
				t.Errorf("over a log that was built anew the node asks %+v, want the question by %s that nobody decided", lost, c.witness)
			}
			stopNode(e, back)
		})
	}
}

// A LOG THAT NOBODY WROTE TO IS ASKED ABOUT NO MORE once its leader says so: a start that heard none couldn't tell.
//
// ALSO WHERE THE NODE ENDED BEFORE THAT, and its next start hears one.
//
// Mutations: go on asking over an empty log; leave the question in the node's own database.
func TestAQuestionOverALogThatNobodyWroteToEndsWithItsLeader(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"as the node runs": false, "at its next start": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); asksNoMoreOfAnEmptyLog(t, restarts) })
	}
}

// WHAT A START ASKED THAT HEARD NO LEADER IS ASKED ANEW BY THE NEXT ONE, which by then may have rows: a peer's, that it takes
// first, or the ones the node had, put back. Over rows a start asks nothing by a witness it can't read, so neither does one
// that finds the question written down.
//
// ALSO WHERE THE NODE IS KILLED WITH A PEER'S ROWS INSTALLED and the question not yet gone. The other way round can't be: the
// rows come with one rename, and only a start that reads them takes the question back.
//
// Mutations: keep every question that was asked once over rows; leave this one in the node's own database.
func TestAQuestionThatNoLeaderHeardIsAskedAnewOverRows(t *testing.T) {
	t.Parallel()
	for name, peers := range map[string]bool{"a peer's": true, "its own, put back": false} {
		t.Run(name, func(t *testing.T) { t.Parallel(); asksAnewOverRows(t, peers) })
	}
}

func asksAnewOverRows(t *testing.T, peers bool) {
	t.Helper()
	tracker := worklet.Domain{}
	srv, b, cfg := onExternalBroker(t)
	b.Store.SnapshotDir = t.TempDir()
	b.Coordination.LeaseTTLSeconds = time.Hour.Seconds() // as long as a donor's presence is claimed for
	e, back := bootNode(t, &b, cfg)
	readsOne(t, e.core.Load().log.Domain(tracker.Name()))
	had, offered := trackerStands(e), func(*Backends) {}
	stopNode(e, back)
	if peers {
		had, offered = donatesWhatWasTrimmed(t, b, cfg)
	}
	rows, kept := store.ReplicatedPath(b.Store.Path, b.Store.ReplicatedPath), filepath.Join(t.TempDir(), "rows")
	copies := func(from, to string) {
		files, err := filepath.Glob(from + "*")
		if err != nil || len(files) == 0 {
			t.Fatalf("no database at %s (%v)", from, err)
		}
		for _, file := range files {
			if err := copyFile(to+strings.TrimPrefix(file, from), file); err != nil {
				t.Fatal(err)
			}
		}
	}
	copies(rows, kept)

	n := &lostRead{node: b}
	n.drops(t, true)
	SeedStore(t, &b)
	if err := errors.Join(os.RemoveAll(b.Store.SnapshotDir), os.MkdirAll(b.Store.SnapshotDir, 0o700),
		os.WriteFile(filepath.Join(b.Store.SnapshotDir, "snapshot-1-1.json"), []byte("{"), 0o600)); err != nil {
		t.Fatal(err)
	}
	unled := jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(tracker.Stream().Name), nats.Token(externaltest.Token))
	e, back = bootNode(t, &b, cfg)
	if at := trackerStands(e); !remembersAsked(t, e) || at.Seq > 0 {
		t.Fatalf("premise: a start with nobody who leads the log wrote its question down (%v), over no rows (%s)", remembersAsked(t, e), at)
	}
	stopNode(e, back)
	unled.Release()
	if !peers {
		n.drops(t, false)
		copies(kept, rows)
	}
	asksNothing := func(start string) {
		t.Helper()
		if at := trackerStands(e); at.Seq < had.Seq || peers != (adoptions(t, back) > 0) {
			t.Fatalf("premise: %s has its rows up to %s: %s, by %d adoptions", start, had, at, adoptions(t, back))
		}
		running := e.core.Load().log.Domain(tracker.Name())
		if lost := running.runner.LostRead(); lost != nil || remembersAsked(t, e) {
			t.Errorf("%s asks %+v, and its database says so: %v; want neither", start, lost, remembersAsked(t, e))
		}
		waitUntil(t, 60*time.Second, start+" to serve a read", func() bool { return readOfLog(t, running) == nil })
	}
	e, back = bootNodeWith(t, &b, cfg, offered)
	asksNothing("the next start")
	if err := statelog.WriteReadTo(t.Context(), e.core.Load().log.db, map[string]statelog.KnownRead{tracker.Stream().Name: {
		By: statelog.WitnessNode, Unread: errors.New("cut short"), UnreadOf: statelog.WitnessSnapshot}}); err != nil {
		t.Fatal(err)
	}
	stopNode(e, back)
	e, back = bootNode(t, &b, cfg)
	asksNothing("one after a kill that left the question")
	stopNode(e, back)
}

// donatesWhatWasTrimmed has another node beside b read the tracker's log and one record more, and the log trimmed up to that:
// where it stood, and what offers its snapshot to a node that starts.
func donatesWhatWasTrimmed(t *testing.T, b config.Bootstrap, cfg *config.Company) (statelog.Position, func(*Backends)) {
	t.Helper()
	tracker := worklet.Domain{}
	b.Node.ID, b.Store.Path, b.Store.SnapshotDir = "node-other", filepath.Join(t.TempDir(), "crewlet.db"), t.TempDir()
	SeedStore(t, &b)
	e, back := bootNode(t, &b, cfg)
	readsOne(t, e.core.Load().log.Domain(tracker.Name()))
	for _, running := range e.core.Load().log.running() {
		endsInABarrier(t, running)
	}
	had, offered := trackerStands(e), snapshotOf(t, e, b.Node.ID)
	stream, err := jetStreamOn(t, back).Stream(t.Context(), tracker.Stream().Name)
	if err == nil {
		err = stream.Purge(t.Context(), natsjs.WithPurgeSequence(had.Seq))
	}
	if err != nil {
		t.Fatal(err)
	}
	stopNode(e, back)
	return had, offered
}

func asksNoMoreOfAnEmptyLog(t *testing.T, restarts bool) {
	t.Helper()
	srv, b, cfg := onExternalBroker(t)
	e, back := bootNode(t, &b, cfg)
	var stream, name string
	for _, running := range e.core.Load().log.running() {
		if stats, err := running.log.Stats(t.Context()); err != nil {
			t.Fatal(err)
		} else if stats.LastSeq == 0 && running.domain.ClaimsIdentity() {
			stream, name = running.spec.Name, running.domain.Name()
			break
		}
	}
	if stream == "" {
		t.Fatal("premise: a new company wrote to every log")
	}
	stopNode(e, back)
	n := &lostRead{node: b, cfg: cfg}
	n.drops(t, true)
	SeedStore(t, &n.node)
	var unled *jsapitest.Held
	e, back = bootNodeWith(t, &n.node, cfg, func(back *Backends) {
		unreadRow(t, back, b.Node.ID, false)
		losesLeaderAsItStarts(back, func() {
			unled = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(stream), nats.Token(externaltest.Token))
		})
	})
	asks := func() bool {
		known, err := statelog.ReadTo(t.Context(), e.core.Load().log.db)
		if err != nil {
			t.Fatal(err)
		}
		return known[stream].Unread != nil
	}
	if !asks() {
		t.Errorf("a start that heard nobody who leads %s wrote down no question over the row it couldn't read", stream)
	}
	if restarts {
		stopNode(e, back)
	}
	unled.Release()
	if restarts {
		e, back = bootNode(t, &n.node, cfg)
	}
	running := e.core.Load().log.Domain(name)
	waitUntil(t, 60*time.Second, "a beat to hold the rows against the log", func() bool { return !running.unverified.Load() })
	if lost := running.runner.LostRead(); lost != nil || asks() {
		t.Errorf("of a log that nobody wrote to the node asks %+v, and its database says so: %v; want neither", lost, asks())
	}
	stopNode(e, back)
}

// ROWS THAT WERE HELD AGAINST NOTHING STAY AS THEY ARE, whoever would change them: the applier waits, and a snapshot, a
// peer's or the node's own, and a reanchor are refused until then. IT ENDS BY ITSELF once the log has a leader, status says
// meanwhile what the node waits for, and its other logs are read.
//
// Mutations: let the applier go at once, or never; drop the mark from a rejoin, a reanchor or the node's own snapshot; have
// status name the log's silence alone, or go by where the log ends.
func TestRowsHeldAgainstNoLogYetStayAsTheyAre(t *testing.T) {
	t.Parallel()
	e, srv, again := engineWithRecords(t)
	tracker := worklet.Domain{}
	if res, err := writesProject(t, e, "before", "ENG"); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("write a project: %+v, %v", res, err)
	}
	had := trackerStands(e)
	var unled *jsapitest.Held
	next := again(func(b *config.Bootstrap) {
		(&lostRead{node: *b}).drops(t, false)
		unled = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(tracker.Stream().Name), nats.Token(externaltest.Token))
	})
	s := next.core.Load().log
	log := s.Domain(tracker.Name())
	if !log.unverified.Load() {
		t.Fatal("premise: the tracker's log had a leader as the node started")
	}
	for _, other := range s.running() {
		if other != log {
			waitUntil(t, 20*time.Second, other.domain.Name()+" to be read to its end", other.runner.Drained)
		}
	}
	rep := next.retention.Load().Report(t.Context())
	for _, d := range rep.Domains {
		if d.Domain == tracker.Name() && (d.NotReady == nil || !strings.Contains(d.NotReady.Detail, "started while the log had no leader")) {
			t.Errorf("status says of a log that had no leader since the node started %+v, want what it waits for", d.NotReady)
		}
	}
	func() {
		s.publishing.Lock() // Between two beats: the next one holds the rows against the log.
		defer s.publishing.Unlock()
		unled.Release()
		if look := looksAt(t.Context(), []*runningLog{log}, nil)[0]; look.err != nil {
			t.Errorf("premise: %s's leader says where it ends: %v", log.spec.Name, look.err)
		} else if health, err := s.healthBy(t.Context(), log, look, s.readFloors(t.Context())); !errors.Is(err, errUnverified) {
			t.Errorf("by where the log ends its rows are %+v, %v, want them held against it first", health, err)
		}
		if err := next.rejoin(t.Context(), s); !errors.As(err, new(*fleetUnasked)) || !errors.Is(err, errUnverified) {
			t.Errorf("a rejoin over rows that were held against nothing ends with %v, want it to ask nobody", err)
		}
		_, err := next.Reanchor(t.Context(), ReanchorRequest{Stream: log.spec.Name, By: reanchorOperator})
		if said, told := statelog.Tell(err); !told || !strings.Contains(said, "hasn't held its rows") {
			t.Errorf("a reanchor then ends with %v, want it refused until they were", err)
		}
		_, err = next.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: log.spec.Name, By: reanchorOperator})
		if said, told := statelog.Tell(err); !told || !strings.Contains(said, "hasn't held its rows") {
			t.Errorf("going back to the node's own snapshot then ends with %v, want it refused until they were", err)
		}
		if at := log.runner.Committed(); at.Seq > 0 {
			t.Errorf("the rows moved to %s, held against nothing", at)
		}
	}()
	waitUntil(t, 60*time.Second, "the log to be read on by itself, and served", func() bool {
		return log.runner.Committed().Seq >= had.Seq && readOfLog(t, log) == nil
	})
}

// A NODE GOES ON WHILE NONE OF ITS LOGS HAS A LEADER, as can be with two members of five down: its row in the
// positions register is written within a beat or two, or the fleet takes it for silent, and its alarms are judged as
// soon, by the report that a person's command waits for too. A log that has a leader is read beside those without. What
// the node says of itself goes out in time, and so does a no to whoever asks whether it may claim seats, whom its logs
// evicted, or for a join that could not begin. What only an unheard log can tell is left as it stands, or unread.
//
// Mutations: read one log after another in a beat, or each to a lookup's end; ask a log again for its gauge, whom it
// evicted, the fleet's generation or who opened a later one; ask one after another whom they evicted; have the node say
// nothing of itself where none is ready, or 0 where none was read, or give it the whole budget; wait for a leader to
// answer about seats or evictions, or for all of a peer's time; begin a join with the logs unheard, or tell nobody that
// it didn't; take the emails' log for one that lost records; have the report take a figure it couldn't read for read, or say nothing of it.
func TestANodeGoesOnWhileItsLogsHaveNoLeader(t *testing.T) {
	t.Parallel()
	e, srv, _ := engineWithRecords(t)
	s := e.core.Load().log
	logs := s.running()
	last := len(logs) - 1
	var held []*jsapitest.Held
	unled := func(logs []*runningLog) {
		for _, running := range logs {
			held = append(held, jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(running.spec.Name), nats.Token(externaltest.Token)))
		}
	}
	unled(logs[:last])
	look, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
	defer cancel()
	if looks := looksAt(look, logs, nil); look.Err() != nil || looks[last].err != nil || looks[0].err == nil {
		t.Errorf("a look says %v of a log that has a leader, beside %d without one, the first of which says %v (%v); want the one with a leader read, within a beat",
			looks[last].err, last, looks[0].err, look.Err())
	}
	budget, cancel := context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid != nil || status.AppliersReady == 0 || status.AppliersReady >= status.AppliersTotal {
		t.Errorf("with %d of %d logs without a leader the node says of itself %+v, %v; want its other logs' state in time",
			last, len(logs), status, unsaid)
	}
	pass, cancel := context.WithTimeout(t.Context(), 2*servingRead)
	defer cancel()
	if may, _ := s.Established(pass, true); may || pass.Err() != nil {
		t.Errorf("with logs that have no leader, whether the node may claim seats is %v (%v), want a no within %v", may, pass.Err(), servingRead)
	}
	asker, cancel := context.WithTimeout(t.Context(), servingRead)
	defer cancel()
	if e.estateBackend(e.core.Load(), nil).Admits(asker) || asker.Err() != nil {
		t.Errorf("a peer that asks for seats got no refusal in the time it has (%v)", asker.Err())
	}
	unled(logs[last:])
	budget, cancel = context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid == nil {
		t.Errorf("with no log that says how it stands the node says of itself %+v, want nothing: that none is ready would be made up", status)
	}
	// ONE LOG THAT A PEER STANDS PAST THIS NODE ON, and the others held as passed by somebody who is gone:
	// a beat asks the log about both. BETWEEN TWO BEATS, or one that heard the last log asks it as well.
	func() {
		s.publishing.Lock()
		defer s.publishing.Unlock()
		at := logs[0].runner.Stance()
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: map[string]coord.DomainPosition{
			logs[0].domain.Name(): {Seq: at.At.Seq, Generation: at.At.Generation + 1, StreamCreatedAt: at.KeyedTo}}}); err != nil {
			t.Errorf("write a peer's row: %v", err)
		}
		for _, running := range logs[1:] {
			running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1)
		}
	}()
	// ONE AT A TIME IS WRITTEN, and the node's own may go first, twice where it is quick to ask again.
	beats, cancel := context.WithTimeout(t.Context(), 2*statelog.PositionHeartbeat)
	defer cancel()
	s.publishPositions(beats)
	if beats.Err() != nil {
		t.Errorf("a beat with %d logs that have no leader took two beats' time", len(logs))
	}
	s.publishing.Lock()
	unanswered := s.unanswered
	s.publishing.Unlock()
	if got := strings.Split(unanswered, ", "); len(got) != len(logs) {
		t.Errorf("a beat with no log that says how it stands names %q as unanswered, want all %d", unanswered, len(logs))
	}
	// NOR IS THE EMAILS' LOG ONE THAT LOST RECORDS, which would stop the company's email.
	s.lostEmail.looking.Lock()
	lost, unread := len(s.lostEmail.found), s.lostEmail.unread
	s.lostEmail.looking.Unlock()
	if lost > 0 || !unread {
		t.Errorf("of a log without a leader the node says that it lost %d records of emails, and that it couldn't ask: %v", lost, unread)
	}
	// SEVEN SECONDS, a look and one read of the queued checks, and the rest for a loaded box.
	judged, cancel := context.WithTimeout(t.Context(), 2*statelog.PositionHeartbeat)
	defer cancel()
	rep := e.retention.Load().Report(judged)
	if judged.Err() != nil {
		t.Errorf("what the alarms are judged by took two beats' time with %d logs that have no leader", len(logs))
	}
	for _, kind := range []statelog.Kind{statelog.KindApplyLag, statelog.KindCodeChecksBacklog} {
		if !slices.Contains(rep.Unjudged, statelog.AlarmRef{Kind: kind}) {
			t.Errorf("%s is judged by logs that have no leader, want what stood to stand; left alone are %v", kind, rep.Unjudged)
		}
	}
	for _, running := range logs {
		if ref := (statelog.AlarmRef{Kind: statelog.KindLogHeadroom, Domain: running.domain.Name()}); !slices.Contains(rep.Unjudged, ref) {
			t.Errorf("%s is judged for how full it is with nobody who leads it, want what stood to stand", running.domain.Name())
		}
	}
	passed := map[string]bool{} // Of those that can evict.
	for _, running := range logs[1:] {
		passed[running.domain.Name()] = running.domain.ClaimsIdentity()
	}
	for _, d := range rep.Domains {
		if d.EvictionsUnreadable != passed[d.Domain] {
			t.Errorf("whom %s evicted is unread in the report: %v, want %v", d.Domain, d.EvictionsUnreadable, passed[d.Domain])
		}
	}
	asks, cancel := context.WithTimeout(t.Context(), 2*lookTerm)
	defer cancel()
	evicted := e.readEvictions(asks)
	for _, running := range logs {
		name := running.domain.Name()
		if _, read := evicted[name]; asks.Err() != nil || read == passed[name] {
			t.Errorf("asked of all the logs, whom %s evicted is read: %v (%v), want %v within a look", name, read, asks.Err(), !passed[name])
		}
	}
	peer, cancel := context.WithTimeout(t.Context(), estate.EvictedAttempt)
	defer cancel()
	if nodes, err := e.answersEvicted(peer); err == nil || peer.Err() != nil {
		t.Errorf("a peer that asks whom the executor log evicted is told %v, %v (%v); want a refusal in the time it has", nodes, err, peer.Err())
	}
	// NO BEAT FROM HERE ON, and the first log is held as passed too: what it says is what the joins below leave.
	s.publishing.Lock()
	defer s.publishing.Unlock()
	logs[0].runner.ObserveFleetGeneration(logs[0].runner.Committed().Generation + 1)
	for range 2 { // One that failed says nothing of the next.
		join, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
		if err := e.rejoin(join, s); !errors.As(err, new(*fleetUnasked)) || join.Err() != nil {
			t.Errorf("a join with %d logs that have no leader says %v (%v), want a refusal while the appliers run", len(logs), err, join.Err())
		}
		cancel()
	}
	if halt, stands := logs[0].runner.Halted(time.Now().Add(2 * statelog.StallGrace)); !stands || halt.Cause != statelog.StopNotAsked {
		t.Errorf("a log that a peer went past, and for which nobody could be asked twice, stands still over %q (%v) a minute later, want %q",
			halt.Cause, stands, statelog.StopNotAsked)
	}
	// ALL ANSWER AGAIN BUT THE ONE THAT NOBODY CAN BE PASSED ON, and none is ready: the others are held as passed until a
	// beat asks them about that.
	unnamed := 0
	for i, running := range logs {
		if !running.domain.ClaimsIdentity() {
			unnamed++
			continue
		}
		running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1)
		held[i].Release()
	}
	if unnamed != 1 {
		t.Fatalf("premise: %d logs claim no identity, want one", unnamed)
	}
	budget, cancel = context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid != nil || status.AppliersReady != 0 || status.AppliersTotal != len(logs) {
		t.Errorf("with no log ready and one of %d without a leader the node says of itself %+v, %v; want none ready, in time",
			len(logs), status, unsaid)
	}
}
