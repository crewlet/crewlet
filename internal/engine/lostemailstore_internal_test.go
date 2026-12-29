package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE THAT NEVER MISSED A THING ITSELF GOES BY THE STOP TOO, though the store that the stop is kept in came back with the
// broker. Two nodes run through that, over a broker of its own; one of them had read an email that the copy lacks and stops
// email for it. Once it is evicted, nothing but the stop keeps the other from sending what it knows nothing of.
//
// Mutation: take the stop off the store only while this node writes no email.
func TestTheStopReachesANodeThatRanThroughItsBrokersReturn(t *testing.T) {
	t.Parallel()
	srv, cfg, keys := externaltest.Start(t, queue.MaxPayloadBytes), parseCompany(t, emailSettingsDoc(50)), testBootstrap(t).Secrets
	boot := func(id string) *lossBench {
		t.Helper()
		node := testBootstrap(t)
		node.Node.ID, node.Secrets = id, keys // one fleet's, or neither reads the other's records
		node.Store.Path = filepath.Join(t.TempDir(), id, "crewlet.db")
		node.Stream.Type, node.Stream.URL, node.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
		node.Coordination.Type = config.CoordinationEmbeddedKV
		SeedStore(t, &node)
		e, _ := bootNode(t, &node, cfg)
		waitUntil(t, 60*time.Second, id+" to admit seats", hydrated(t, e))
		return benchOf(t, e)
	}
	a, b := boot("node-a"), boot("node-b")
	b.goesOn(1)
	waitUntil(t, 20*time.Second, "node-a to have read it too", func() bool { return a.here().Seq >= b.here().Seq })
	a.beat(false)
	b.beat(false)
	copied := filepath.Join(t.TempDir(), "copy")
	srv.RestartAfter(queue.MaxPayloadBytes, func(store string) { copyStoppedBroker(t, copied, store) }, brokerConn(t, a.e), brokerConn(t, b.e))

	// SINCE THE COPY node-b alone has read one more email, and people have stopped email and lifted that a few times, which
	// both nodes have heard.
	a.s.haltApplier(a.running.domain.Name())
	b.goesOn(2)
	b.beat(false)
	for range 40 {
		if _, stopped, err := b.fleet.CreateEmailStop(t.Context(), omarsStop); err != nil || !stopped {
			t.Fatalf("stop email: %v, %v", stopped, err)
		}
		b.lift()
	}
	last, _, err := b.fleet.CreateEmailStop(t.Context(), omarsStop)
	if err != nil {
		t.Fatal(err)
	}
	goesBy := func(b *lossBench) uint64 {
		if stop, _ := b.e.emailStopped(); stop != nil {
			return stop.Version
		}
		return 0
	}
	// EACH HEARS IT ONLY ONCE IT WATCHES THE STORE ANEW, which it may try as late as this after the broker is back.
	const heard = seatPauseRewatchCeiling + time.Minute
	waitUntil(t, heard, "both to have heard the last of them", func() bool {
		return goesBy(a) == last.Version && goesBy(b) == last.Version
	})
	b.lift()
	waitUntil(t, heard, "both to have heard it lifted", func() bool { return goesBy(a) == 0 && goesBy(b) == 0 })

	srv.RestartAfter(queue.MaxPayloadBytes, func(store string) {
		if err := errors.Join(os.RemoveAll(store), os.CopyFS(store, os.DirFS(copied))); err != nil {
			t.Fatalf("put the broker's store back: %v", err)
		}
	}, brokerConn(t, a.e), brokerConn(t, b.e))
	// READ ON, or node-a's copy is out of service [statelog.ApplyRetryBudget] after the broker went, and takes no email again.
	a.s.resumeApplier(t.Context(), a.running.domain.Name())
	var stop coord.EmailStop
	waitUntil(t, 60*time.Second, "node-b to stop email for what the log lost", func() bool {
		b.beat(true)
		stop = b.stop()
		return stop.By == engineActor
	})
	if stop.Version >= last.Version {
		t.Fatalf("the premise: the stop is of version %d, after the %d that the nodes had heard of", stop.Version, last.Version)
	}
	if err := b.s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{b.running.domain.Name(): b.here()}}); err != nil {
		t.Fatal(err)
	}
	// ON THE LOG OF EMAILS ALONE: on a busy machine others may have lost what node-a had read, and those it can't write to.
	res, err := a.e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-b", Force: true, By: gateOperator,
		OpID: statelog.NewOpID(time.Now(), "gone")})
	if err != nil || !byDomain(res)[a.running.domain.Name()].done() {
		t.Fatalf("evict node-b: %+v, %v", res, err)
	}
	a.goesOn(3)
	if by := goesBy(a); by != stop.Version {
		t.Fatalf("node-a writes emails again and goes by the stop of version %d, with %d standing", by, stop.Version)
	}
	a.lift()
	a.leftAlone("once somebody has lifted it")
}

// A NODE THAT COULD NOT LOOK WRITES NO EMAIL UNTIL EVERY NODE HAS SAID ANEW WHAT IT HAD READ. The register comes back with
// the broker, as old as its copy, so the first look at it finds nothing where a node that runs is about to say more. And
// each look takes the stop as the store has it: this node hears of none by itself here.
//
// Mutations: let the first look after a failed one count, or the first at a register that came back older; leave out a look
// that has no register, or one before the first; take what the copy says for how it stands.
func TestANodeLooksAnewAfterItCouldNotLook(t *testing.T) {
	t.Parallel()
	store := &failingStops{}
	store.fails.Store("nothing")
	e, _ := aRunningNodeOver(t, emailSettingsDoc(50), Options{}, func(back *Backends) { store.sharedFleet, back.Fleet = back.Fleet, store })
	b := benchOf(t, e)
	b.goesOn(1)
	n := 1
	away := func() {
		t.Helper()
		store.fails.Store("read what each node had read")
		b.beat(false)
		store.fails.Store("nothing")
		if n++; b.takes(n) || errors.Is(b.refused, statelog.ErrLogTruncated) {
			t.Fatalf("while the register can't be read, an email is written, or refused over %v", b.refused)
		}
	}

	away()
	for _, moment := range []string{"at once", "a heartbeat later"} {
		b.beat(moment != "at once")
		if n++; b.takes(n) || errors.Is(b.refused, statelog.ErrLogTruncated) {
			t.Fatalf("%s, before each node has said anew what it had read, an email is written, or refused over %v", moment, b.refused)
		}
		if reported := b.reported(); reported == nil || reported.Code != string(statelog.ReasonFloorUnknown) {
			t.Errorf("%s the report says %+v", moment, reported)
		}
	}
	b.loses() // node-b says it now
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("what node-b said a moment later stops nothing: %+v", stop)
	}
	b.replaced()
	n++
	b.goesOn(n)
	b.lift()
	b.leftAlone("once lifted")

	// THE BROKER WAS GONE BETWEEN TWO BEATS, neither of which failed, and this node's own row came back older.
	rows, err := b.fleet.Positions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.NodeID == b.s.nodeID {
			row.At = row.At.Add(-time.Hour)
			if err := b.fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		b.beat(true)
		if n++; b.takes(n) {
			t.Fatal("on a register that came back older, an email is written before each node has said anew what it had read")
		}
	}
	b.goesOn(n)

	// WHOEVER WAITS IS HELD UP NO LONGER THAN THAT, where nobody has lost a thing.
	away()
	for range 3 {
		b.beat(true)
	}
	if n++; !b.takes(n) {
		t.Fatalf("three heartbeats after the register is back, an email is refused over %v", b.refused)
	}

	// BEFORE ITS FIRST LOOK a node that can't make one is no further.
	b.startsAnew()
	away()
	b.goesOn(n)

	// THE WATCH OF THE STOP HAS ENDED, and another node stops email for what this one finds in the register alone.
	e.leaveEmailStop()
	b.loses()
	b.replaced()
	loss := coord.EmailLoss{Upto: b.lost.StoredAt, Stopped: true}
	if _, err := stopEmailAnew(t.Context(), b.fleet, lossStops(loss)); err != nil {
		t.Fatal(err)
	}
	if err := tellEmailLoss(t.Context(), b.fleet, loss); err != nil {
		t.Fatal(err)
	}
	b.beat(false)
	if copied, _ := e.emailStopped(); copied == nil || *copied != b.stop() {
		t.Fatalf("this node goes by the stop %+v, and the store has %+v", copied, b.stop())
	}
	// AND THIS ONE STOPS IT ANEW for a later one, over the stop that it goes by.
	b.loses()
	b.beat(false)
	if copied, _ := e.emailStopped(); copied == nil || *copied != b.stop() || !strings.Contains(copied.Reason, lookAnew) {
		t.Fatalf("after a second loss this node goes by the stop %+v, and the store has %+v", copied, b.stop())
	}
	b.lift()
	b.replaced()
	b.leftAlone("once that is lifted")
}

// startsAnew has this node know as much of what the log lost as one that has just started.
func (b *lossBench) startsAnew() {
	l := &b.s.lostEmail
	l.looking.Lock()
	defer l.looking.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.found, l.said, l.unread, l.again, l.looked, l.why = nil, false, false, time.Time{}, false, nil
}

// A SERVER'S FIRST EMAIL WAITS FOR ITS NODE'S FIRST LOOK, which its first heartbeat makes, and no longer than whoever
// brought the email does. One that comes behind a finding is not written before email is stopped.
//
// Mutations: refuse what comes before the look; wait past the email's own end; let it in unlooked.
func TestAnEmailWaitsForTheFirstLook(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)
	comes := func(ctx context.Context, n int) <-chan error {
		t.Helper()
		b.startsAnew()
		answered, arrival := make(chan error, 1), emailToSWE(t, n)
		book := emailBook(t, e)
		go func() {
			_, err := book.Take(ctx, arrival)
			answered <- err
		}()
		waitUntil(t, 20*time.Second, "the email to wait for the first look", func() bool {
			b.s.lostEmail.mu.Lock()
			defer b.s.lostEmail.mu.Unlock()
			return b.s.lostEmail.first != nil
		})
		return answered
	}

	answered := comes(t.Context(), 2)
	if reported := b.reported(); reported != nil {
		t.Errorf("of a node that is about to look the report says %+v", reported)
	}
	b.beat(false)
	if err := <-answered; err != nil {
		t.Errorf("an email that waited for the first look is refused: %v", err)
	}

	ctx, leaves := context.WithCancel(t.Context())
	answered = comes(ctx, 3)
	leaves()
	if err := <-answered; !errors.Is(err, context.Canceled) {
		t.Errorf("an email whose server has gone away meanwhile is answered %v", err)
	}

	answered = comes(t.Context(), 4)
	b.loses()
	b.beat(false)
	if err := <-answered; err == nil && b.stop().By == "" {
		t.Error("a node that has just started writes an email on a log that lost records")
	}
}

// A RECORD THAT THE BROKER HOLDS AND CAN'T READ is no sign of a loss, since nobody can say what it is. Taken for a look that
// failed, it would keep every email out until a trim had passed it.
//
// Mutation: fail the look over it.
func TestARecordTheBrokerCantReadStopsNoEmail(t *testing.T) {
	t.Parallel()
	base, cfg, node := brokertest.TempDir(t), parseCompany(t, emailSettingsDoc(50)), testBootstrap(t)
	node.Store.Path = filepath.Join(base, "node", "crewlet.db")
	brokertest.StoreIn(&node.Stream, filepath.Join(base, "stream"))
	brokertest.GitletCacheIn(&node.Gitlet)
	SeedStore(t, &node)
	e, back := bootNode(t, &node, cfg)
	b := benchOf(t, e)
	b.goesOn(1)
	b.letGo()
	stopNode(e, back)

	e, _ = bootNodeWith(t, &node, cfg, func(*Backends) {
		t.Cleanup(brokertest.UnopenableBlock(t, node.Stream.StoreDir, emaildomain.Domain{}.Stream().Name, 1))
	})
	b = benchOf(t, e)
	if _, _, _, _, err := b.running.log.At(t.Context(), b.here().Seq); !errors.Is(err, jsapi.ErrUnread) {
		t.Fatalf("the premise: the broker reads the record at %d: %v", b.here().Seq, err)
	}
	b.leftAlone("the broker can't read what this node had read")
	if refused := b.s.lostEmail.refusal(); refused != nil {
		t.Errorf("every email is refused over a record that the broker can't read: %v", refused)
	}
}

// NOBODY IS TOLD TO DECIDE OVER ROWS THAT WAIT FOR THE STOP OF EMAIL ALONE, since whoever moved the database aside would throw
// away what shows the loss. The heartbeats see to it, and the next ask takes the peer's rows. Of another log's rows somebody
// decides as before, and is told of those alone.
//
// Mutations: say of both that somebody decides; name the emails' rows among what to decide; leave the log stopped over them.
func TestRowsThatShowALossOfEmailsAskNobodyToDecide(t *testing.T) {
	logs := captureLogs(t)
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	emails := statelog.LostRows{Stream: b.running.spec.Name, From: 7, To: 7}
	tasks := statelog.LostRows{Stream: worklet.Domain{}.Stream().Name, From: 9, To: 9}
	// A PEER HAS RE-ANCHORED the log of emails past this node, which needs its snapshot.
	b.s.rejoinMu.Lock()
	b.s.rejoin = nil
	b.s.rejoinMu.Unlock()
	passed := b.here()
	passed.Generation++
	b.reads("node-b", passed)
	b.beat(false)
	const waits, decides = "statelog_adoption_awaits_email_stop", "statelog_adoption_undecided"
	for name, tc := range map[string]struct {
		need  joinNeed
		lines []string
		stops bool
	}{
		"the emails' rows alone": {joinNeed{kept: []statelog.LostRows{emails}, untold: &emails}, []string{waits}, false},
		"another log's alone":    {joinNeed{kept: []statelog.LostRows{tasks}}, []string{decides}, true},
		"both":                   {joinNeed{kept: []statelog.LostRows{tasks, emails}, untold: &emails}, []string{waits, decides}, true},
	} {
		before := len(logs.records(t))
		b.s.sayUndecided(t.Context(), tc.need, "their logs lost them")
		var lines []string
		for _, record := range logs.records(t)[before:] {
			line, _ := record["msg"].(string)
			kept, _ := record["kept"].(string)
			if strings.HasPrefix(line, "statelog_adoption_") {
				lines = append(lines, line)
				if strings.Contains(kept, emails.Stream) != (line == waits) {
					t.Errorf("%s: %s names %s", name, line, kept)
				}
			}
		}
		if strings.Join(lines, " ") != strings.Join(tc.lines, " ") {
			t.Errorf("%s: an operator reads %v, want %v", name, lines, tc.lines)
		}
		b.s.snapshotAsked(joinKeptOut, tc.need)
		halt, stopped := b.running.runner.Halted(time.Now())
		if stopped != tc.stops || stopped && halt.Cause != statelog.StopUndecided {
			t.Errorf("%s: the log is stopped until somebody acts: %v, over %q; want %v", name, stopped, halt.Cause, tc.stops)
		}
	}
}

// busyStore is a store in which something else happens in the middle of a call, once: after the stop was read, or before a
// loss is written down.
type busyStore struct {
	sharedFleet
	meanwhile func()
}

func (b *busyStore) happens() {
	if meanwhile := b.meanwhile; meanwhile != nil {
		b.meanwhile = nil
		meanwhile()
	}
}

func (b *busyStore) EmailStop(ctx context.Context) (coord.EmailStop, bool, error) {
	stop, stands, err := b.sharedFleet.EmailStop(ctx)
	b.happens()
	return stop, stands, err
}

func (b *busyStore) SetEmailLosses(ctx context.Context, l coord.EmailLosses) (bool, error) {
	b.happens()
	return b.sharedFleet.SetEmailLosses(ctx, l)
}

// WHAT THE WATCH HEARS WHILE A LOOK READS THE STOP is newer than what that reads, so the look reads again. And one that
// changes nothing wakes nobody, or everything that email has would run with every heartbeat.
//
// Mutations: put what was read in the place of whatever the copy says; put it there although the copy says it already.
func TestALookKeepsWhatTheWatchHeardMeanwhile(t *testing.T) {
	t.Parallel()
	store := &busyStore{sharedFleet: memory.NewFleet()}
	e := &Engine{backends: &Backends{Fleet: store}}
	store.meanwhile = func() {
		stop, _, err := store.CreateEmailStop(t.Context(), omarsStop)
		if err != nil {
			t.Error(err)
		}
		e.adoptEmailStop(t.Context(), &stop)
	}
	kick := make(chan struct{}, 1)
	e.email.loop.runners = append(e.email.loop.runners, &emailRunner{kick: kick})
	for look := range 2 {
		if err := e.readEmailStop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if copied, _ := e.emailStopped(); copied == nil || copied.By != omarsStop.By {
			t.Fatalf("a stop that came while look %d read that there is none leaves this node with %+v", look+1, copied)
		}
		if woken := len(kick) > 0; woken != (look == 0) {
			t.Errorf("look %d, over which email was stopped: %t, wakes what email has: %t", look+1, look == 0, woken)
		}
		for len(kick) > 0 {
			<-kick
		}
	}
}

// WHOEVER IS SECOND TO WRITE DOWN A LOSS ADDS WHAT IT KNOWS, which can go further than the first one's.
//
// Mutation: take a lost race for written down.
func TestALossIsWrittenDownThoughAnotherNodeWasFaster(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, time.December, 29, 10, minute, 0, 0, time.UTC) }
	fleet := memory.NewFleet()
	tell := func(store coord.EmailStops, upto int) {
		t.Helper()
		if err := tellEmailLoss(t.Context(), store, coord.EmailLoss{After: at(10), Upto: at(upto), Stopped: true}); err != nil {
			t.Fatal(err)
		}
	}
	tell(&busyStore{sharedFleet: fleet, meanwhile: func() { tell(fleet, 20) }}, 30)
	told, err := fleet.EmailLosses(t.Context())
	if err != nil || len(told.Runs) != 1 {
		t.Fatalf("written down is %+v, %v", told, err)
	}
	for _, minute := range []int{20, 30} {
		if _, stopped := told.Answered(at(minute)); !stopped {
			t.Errorf("of a loss up to 10:30, with another node first, 10:%d is not answered: %+v", minute, told)
		}
	}
}
