package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// restoreTalk is a broker that servers of a restore talk over, and dial a connection to it of one's own.
func restoreTalk(t *testing.T) (dial func() *nats.Conn) {
	t.Helper()
	srv, err := jetstream.StartServer(t.Context(), jetstream.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, ServerName: "node-talk"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Shutdown)
	return func() *nats.Conn {
		conn, err := srv.Conn()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
}

// restoreWaiter is a server that waits for a restore, with a connection in place of each broker that it starts.
type restoreWaiter struct {
	goes  context.CancelFunc
	ended chan struct{}

	// Once it has ended:
	opened []string // its brokers, in order
	said   []string
	is     string // the restore that is over
	err    error
}

type waiterBroker struct {
	conn   *nats.Conn
	stores uint64
}

func (b waiterBroker) Conn() *nats.Conn       { return b.conn }
func (b waiterBroker) Died() *jetstream.Death { return nil }
func (b waiterBroker) Stored() uint64         { return b.stores }
func (b waiterBroker) Seal() error            { return nil }
func (b waiterBroker) Close()                 { b.conn.Close() }

func serverWaits(t *testing.T, dial func() *nats.Conn, is restoreServer) *restoreWaiter {
	t.Helper()
	ctx, goes := context.WithCancel(t.Context())
	w := &restoreWaiter{goes: goes, ended: make(chan struct{})}
	open := func(what string) func(context.Context) (servingBroker, error) {
		return func(context.Context) (servingBroker, error) {
			w.opened = append(w.opened, what)
			return waiterBroker{dial(), uint64(len(is.Node))}, nil // Each stores a number of its own.
		}
	}
	go func() {
		defer close(w.ended)
		var broker servingBroker
		broker, w.is, w.err = serveRestore(ctx, is, servingBrokers{waits: open("waits"), runs: open("runs")},
			func(line string) { w.said = append(w.said, line) })
		broker.Close()
	}()
	t.Cleanup(func() { goes(); <-w.ended })
	return w
}

// restoreBegins has a restore called id begin on two servers that wait, as far as it does without a broker.
func restoreBegins(t *testing.T, conn *nats.Conn, id string) *restoreCluster {
	t.Helper()
	r := &restoreCluster{others: 2, self: "node-0", copies: 3, id: id}
	if _, err := r.gather(t.Context(), conn, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := r.all(t.Context(), conn, wantStop, r.ready, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := r.all(t.Context(), conn, wantStart, r.begun, func(string) {}); err != nil {
		t.Fatal(err)
	}
	return r
}

// THE SERVER WITH THE BACKUP WAITS FOR EACH OTHER ONE, and refuses those that a restore can't go onto together before anything is
// written: one that has its own name, and one that keeps another number of copies.
//
// Mutations: go on with fewer; take its own name, or another number of copies.
func TestARestoreGoesOntoServersThatFitTogether(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		others []restoreServer
		says   string // the refusal
	}{
		"two others":         {others: []restoreServer{{Node: "node-1", Copies: 3}, {Node: "node-2", Copies: 3}}},
		"one has its name":   {others: []restoreServer{{Node: "node-0", Copies: 3}, {Node: "node-2", Copies: 3}}, says: `another server has this one's name, "node-0"`},
		"one keeps one copy": {others: []restoreServer{{Node: "node-1", Copies: 3}, {Node: "node-2", Copies: 1}}, says: "stream.replicas is 1 on node-2 and 3 here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dial := restoreTalk(t)
			serverWaits(t, dial, tc.others[0])
			r := &restoreCluster{others: 2, self: "node-0", copies: 3, id: "this"}
			var said []string
			have, err := r.gather(t.Context(), dial(), func(line string) {
				said = append(said, line)
				if len(said) == 2 { // The first is there, and the restore says that it waits still.
					serverWaits(t, dial, tc.others[1])
				}
			})
			if len(said) != 2 || !strings.Contains(said[0], "0 of 2 there") || !strings.Contains(said[1], "1 of 2 there") {
				t.Errorf("it says %q, want that none of two is there, and then that one is", said)
			}
			if tc.says != "" {
				if !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), tc.says) {
					t.Errorf("it ends with %v, want %q", err, tc.says)
				}
				return
			}
			if err != nil || len(have) != 2 {
				t.Errorf("it goes on with %v (%v), want both", have, err)
			}
		})
	}
}

// ONE THAT WAS STARTED AGAIN HOLDS NOTHING of what the others have: it isn't counted among those that the restore began with, which ends
// over it by name, and isn't told that all is done, however often the end is said. One that was there from the start is.
//
// Mutations: go by the server's name alone; tell the end to one that heard no beginning, or of another restore; take what a step says
// for the reason; leave out which stream is held there still.
func TestAServerThatWasStartedAgainIsNoneOfTheRestores(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	stays := serverWaits(t, dial, restoreServer{Node: "node-1", Copies: 3})
	goes := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3})
	conn := dial()
	r := restoreBegins(t, conn, "this")
	silent := errors.New("nobody answered")
	if err := r.over(t.Context(), conn, silent); !errors.Is(err, silent) || errors.Is(err, ErrRestoreServer) {
		t.Errorf("with both there a step that failed ends the restore over %v", err)
	}
	watched, stop := r.watched(t.Context(), conn)
	defer stop()
	goes.goes()
	<-goes.ended
	again := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3})
	select {
	case <-watched.Done():
	case <-time.After(2 * restoreSilence): //fixedwait:liveness
		t.Fatal("the restore goes on beside a server that was started again")
	}
	if err := context.Cause(watched); !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), `"node-2" went away or was started again`) {
		t.Errorf("the restore ends over %v, want node-2", err)
	}

	if err := r.over(t.Context(), conn, silent); !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), `"node-2" went away`) {
		t.Errorf("a step that gave up before the watch ends the restore over %v, want node-2", err)
	}
	held := fmt.Errorf("%w: node-2 of CREWLET_LOG", jetstream.ErrStillHeld)
	if err := r.over(t.Context(), conn, held); !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), "CREWLET_LOG") {
		t.Errorf("a wait for a stream's deletion ends the restore over %v, want node-2 and the stream", err)
	}
	if err := r.over(watched, conn, silent); !errors.Is(err, ErrRestoreServer) {
		t.Errorf("a step that the watch ended ends the restore over %v, want node-2", err)
	}
	other := &restoreCluster{others: 2, self: "node-0", copies: 3, id: "another", there: r.there}
	both := func(have map[string]restoreServer) bool { return len(have) == 2 }
	goesOn := func(is restoreServer) bool { return !is.Done }
	if have, err := other.ask(t.Context(), conn, wantDone, both); err != nil || len(other.lacks(have, goesOn)) > 0 {
		t.Fatalf("of another restore's end they say %+v (%v)", have, err) // One that took it for its own answers no more.
	}
	have, err := r.ask(t.Context(), conn, wantDone, both)
	if err != nil {
		t.Fatal(err)
	}
	if lacks := r.lacks(have, r.done); !slices.Equal(lacks, []string{"node-2"}) {
		t.Errorf("the end is not heard by %q, want node-2 alone", lacks)
	}
	if <-stays.ended; stays.is != "this" || stays.err != nil {
		t.Errorf("node-1 is told that %q is done (%v)", stays.is, stays.err)
	}
	again.goes()
	if <-again.ended; again.is != "" {
		t.Error("one that holds nothing of the restore is told that it is done")
	}
}

// WHAT AN EARLIER RESTORE LEFT IS IN NO LATER ONE. A server that waits runs no streams before one has it start, and stops what runs of one
// that was broken off before the next has any start; its end is the end of that one.
//
// Mutations: go on with what runs; start for a restore that didn't have it stop.
func TestAServerThatWaitsStartsAnewForEachRestore(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	one := serverWaits(t, dial, restoreServer{Node: "node-1", Copies: 3})
	two := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3})
	conn := dial()
	restoreBegins(t, conn, "broken off")
	r := restoreBegins(t, conn, "again")
	if have, err := r.ask(t.Context(), conn, wantDone, func(have map[string]restoreServer) bool { return len(r.lacks(have, r.done)) == 0 }); err != nil {
		t.Fatalf("the end is told to %+v: %v", have, err)
	}
	for _, w := range []*restoreWaiter{one, two} {
		if <-w.ended; w.err != nil || w.is != "again" {
			t.Errorf("it ends with %q (%v), want the second restore", w.is, w.err)
		}
		if want := []string{"waits", "runs", "waits", "runs"}; !slices.Equal(w.opened, want) {
			t.Errorf("its brokers were %q, want %q", w.opened, want)
		}
		if !slices.Contains(w.said, "an earlier restore was broken off, starting empty for the new one") {
			t.Errorf("it says %q, and not why it starts empty", w.said)
		}
	}
}

// THE NEXT RESTORE BEGINS FROM WHEREVER THE ONE BEFORE ENDED, as the server with the backup goes down between the two words: one that is
// ready for that one and one that has started for it begin again alike.
//
// Mutation: have only those stop that wait for nothing.
func TestARestoreBeginsAgainFromBetweenTheTwoWords(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	ready := serverWaits(t, dial, restoreServer{Node: "node-1", Copies: 3, Ready: "went down"})
	runs := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3, Restore: "went down"})
	restoreBegins(t, dial(), "again")
	for w, want := range map[*restoreWaiter][]string{ready: {"waits", "runs"}, runs: {"waits", "waits", "runs"}} {
		w.goes()
		if <-w.ended; !slices.Equal(w.opened, want) {
			t.Errorf("its brokers were %q, want %q", w.opened, want)
		}
	}
}

// ONE THAT CAME BACK BETWEEN THE TWO WORDS ISN'T READY, though it was before: the restore doesn't go on with the others, and names it.
//
// Mutations: start for a restore that didn't have it stop; go on with those that answer.
func TestAServerThatCameBackIsReadyForNothing(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	stays := serverWaits(t, dial, restoreServer{Node: "node-1", Copies: 3})
	goes := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3})
	conn := dial()
	r := &restoreCluster{others: 2, self: "node-0", copies: 3, id: "this"}
	if _, err := r.gather(t.Context(), conn, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := r.all(t.Context(), conn, wantStop, r.ready, func(string) {}); err != nil {
		t.Fatal(err)
	}
	goes.goes()
	<-goes.ended
	again := serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3})
	if _, err := r.gather(t.Context(), conn, func(string) {}); err != nil { // From here on it hears each word.
		t.Fatal(err)
	}
	asks, cancel := context.WithCancel(t.Context())
	defer cancel()
	var said []string
	err := r.all(asks, conn, wantStart, r.begun, func(line string) {
		if said = append(said, line); line == `waiting for "node-2" to be ready` { // The other one may take a moment to be back, and is named till then.
			cancel()
		}
	})
	if !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), `: "node-2" went away, or was started again`) {
		t.Errorf("the restore goes on with %v, want ErrRestoreServer for node-2", err)
	}
	if asks.Err() == nil {
		t.Errorf("it says %q as it waits, and never that node-2 alone isn't ready", said)
	}
	for w, want := range map[*restoreWaiter][]string{stays: {"waits", "runs"}, again: {"waits"}} {
		w.goes()
		if <-w.ended; !slices.Equal(w.opened, want) {
			t.Errorf("its brokers were %q, want %q", w.opened, want)
		}
	}
}

// A STORE IS EMPTIED FOR A NEW RESTORE ALONE: never for the one that filled it, once a restore is over, at an engine's question, or before
// the restore has had every server stop.
//
// Mutations: stop for the restore that runs; for any once one is over; for one without a name; start without having stopped.
func TestWhatAServerThatWaitsDoesForARestore(t *testing.T) {
	t.Parallel()
	fresh, waits := restoreServer{Node: "node-1"}, restoreServer{Node: "node-1", Ready: "this"}
	runs, over := restoreServer{Node: "node-1", Restore: "this"}, restoreServer{Node: "node-1", Restore: "this", Done: true}
	for name, tc := range map[string]struct {
		is   restoreServer
		ask  restoreAsk
		does bool
	}{
		"a new one stops it":                   {is: fresh, ask: restoreAsk{Want: wantStop, Restore: "this"}, does: true},
		"another one stops what runs":          {is: runs, ask: restoreAsk{Want: wantStop, Restore: "next"}, does: true},
		"another one has it wait anew":         {is: waits, ask: restoreAsk{Want: wantStop, Restore: "next"}, does: true},
		"the same one asks again":              {is: waits, ask: restoreAsk{Want: wantStop, Restore: "this"}},
		"the one that runs asks again":         {is: runs, ask: restoreAsk{Want: wantStop, Restore: "this"}},
		"another one after the end":            {is: over, ask: restoreAsk{Want: wantStop, Restore: "next"}},
		"without a name":                       {is: runs, ask: restoreAsk{Want: wantStop}},
		"it starts for the one it waits for":   {is: waits, ask: restoreAsk{Want: wantStart, Restore: "this"}, does: true},
		"it starts for no other":               {is: waits, ask: restoreAsk{Want: wantStart, Restore: "next"}},
		"it starts for none before it stopped": {is: fresh, ask: restoreAsk{Want: wantStart}},
		"what runs starts once":                {is: runs, ask: restoreAsk{Want: wantStart, Restore: "this"}},
		"the end of what runs":                 {is: runs, ask: restoreAsk{Want: wantDone, Restore: "this"}, does: true},
		"the end of another":                   {is: runs, ask: restoreAsk{Want: wantDone, Restore: "next"}},
		"the end for one that waits":           {is: waits, ask: restoreAsk{Want: wantDone, Restore: "this"}},
		"who is there":                         {is: runs, ask: restoreAsk{Want: wantHere, Restore: "next"}},
		"a word of a later build":              {is: runs, ask: restoreAsk{Want: "?", Restore: "next"}},
	} {
		if does := tc.is.takes(tc.ask); does != tc.does {
			t.Errorf("%s: %t, want %t", name, does, tc.does)
		}
	}
}

// ONLY UNDER ITS OWN MARK is a store emptied, whoever asks. A power cut between that and the new start leaves the mark, so what the server
// has is a restore's still.
//
// Mutation: empty it without a look at the mark.
func TestAStoreIsEmptiedUnderItsMarkAlone(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.StoreDir = brokertest.TempDir(t)
	kept := filepath.Join(b.Stream.StoreDir, "jetstream", "a-stream")
	if err := os.MkdirAll(kept, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := startEmpty(t.Context(), &b); err == nil {
		t.Error("a server without a mark empties its store")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("what it held: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(b.Stream.StoreDir, "jetstream")); err != nil { // As far as the power cut let it get.
		t.Fatal(err)
	}
	if err := writeMarker(&b, "a backup"); err != nil {
		t.Fatal(err)
	}
	if anew, err := ownStreams(&b); err != nil || !anew {
		t.Errorf("with the mark and an empty store it begins anew: %t (%v)", anew, err)
	}
}

// NO STREAM IS MADE BEFORE THE CLUSTER COUNTS EVERY SERVER, and one that it doesn't count within the bound ends the restore by its name. A
// list without a leader is nobody's word.
//
// Mutations: go on with those that are counted; take a list without a leader; wait for ever.
func TestARestoreWaitsUntilEveryServerIsCounted(t *testing.T) {
	t.Parallel()
	group := func(leader string, names ...string) jetstream.MetaGroup {
		is := jetstream.MetaGroup{Leader: leader}
		for _, name := range names {
			is.Peers = append(is.Peers, jetstream.MetaPeer{Name: name})
		}
		return is
	}
	r := &restoreCluster{there: []string{"node-1", "node-2"}}
	synctest.Test(t, func(t *testing.T) {
		looks := []jetstream.MetaGroup{group("", "node-0", "node-1", "node-2"), group("node-0", "node-0", "node-1"), group("node-0", "node-0", "node-1", "node-2")}
		var said []string
		err := r.counted(t.Context(), func() (jetstream.MetaGroup, error) {
			is := looks[0]
			looks = looks[1:]
			return is, nil
		}, func(line string) { said = append(said, line) })
		if want := []string{`waiting for the cluster to count "node-1" and "node-2" among its servers`,
			`waiting for the cluster to count "node-2" among its servers`}; err != nil || len(looks) != 0 || !slices.Equal(said, want) {
			t.Errorf("it goes on with %v after it said %q and %d looks are left, want %q", err, said, len(looks), want)
		}
		from := time.Now()
		err = r.counted(t.Context(), func() (jetstream.MetaGroup, error) { return group("node-0", "node-0", "node-1"), nil }, func(string) {})
		if !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), "node-2") || strings.Contains(err.Error(), "node-1") || time.Since(from) != restoreCounted {
			t.Errorf("one that is never counted: %v after %s, want ErrRestoreServer for node-2 after %s", err, time.Since(from), restoreCounted)
		}
	})
}

// THE WAIT FOR THE COPIES ENDS WHERE NOTHING MOVES, naming what is short: neither bytes nor streams for restoreStands. For as long as
// either does it goes on, however long that takes.
//
// Mutations: wait for good; end by the time alone, or by what is short alone; begin the time again at each look.
func TestARestoreEndsWhereItsCopiesStandStill(t *testing.T) {
	t.Parallel()
	errAway := errors.New("no stream answers")
	const long = 10 * time.Minute
	for name, tc := range map[string]struct {
		short  func(after time.Duration) ([]string, error)
		stored func(after time.Duration) uint64
		ends   time.Duration
		says   string // the refusal
	}{
		"one copy fills slowly": {ends: long,
			short: func(after time.Duration) ([]string, error) {
				if after >= long {
					return nil, nil
				}
				return []string{"BIG"}, nil
			},
			stored: func(after time.Duration) uint64 { return uint64(after / time.Minute) }},
		"one after the other is whole": {ends: 3 * time.Minute,
			short: func(after time.Duration) ([]string, error) {
				return []string{"A", "B", "C"}[min(int(after/time.Minute), 3):], nil
			},
			stored: func(time.Duration) uint64 { return 7 }},
		"nothing moves": {ends: restoreStands, says: `short of 3 copies is "A" and "B".`,
			short:  func(time.Duration) ([]string, error) { return []string{"A", "B"}, nil },
			stored: func(time.Duration) uint64 { return 7 }},
		"nothing moves any more": {ends: time.Minute + restoreStands, says: `short of 3 copies is "B".`,
			short: func(after time.Duration) ([]string, error) {
				return []string{"A", "B"}[min(int(after/time.Minute), 1):], nil
			},
			stored: func(time.Duration) uint64 { return 7 }},
		"nobody answers": {ends: restoreStands, says: errAway.Error(),
			short:  func(time.Duration) ([]string, error) { return nil, errAway },
			stored: func(time.Duration) uint64 { return 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				from := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 2*long)
				defer cancel()
				err := everyCopyWhole(ctx, 3, func(context.Context) ([]string, error) { return tc.short(time.Since(from)) },
					func(context.Context) uint64 { return tc.stored(time.Since(from)) }, func(string) {})
				if took := time.Since(from); took < tc.ends || took > tc.ends+restoreAskEvery {
					t.Errorf("it ends after %s, want %s", took, tc.ends)
				}
				if tc.says == "" && err != nil || tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
					t.Errorf("it ends with %v, want %q", err, tc.says)
				}
			})
		})
	}
}

// WHAT THE SERVERS HOLD IS ALL OF THEIRS, each by its own word as it is asked.
//
// Mutations: leave out this server's own, or the others'.
func TestARestoreCountsWhatEveryServerStores(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	serverWaits(t, dial, restoreServer{Node: "one", Copies: 3})
	serverWaits(t, dial, restoreServer{Node: "three", Copies: 3})
	conn := dial()
	r := &restoreCluster{others: 2, self: "node-0", copies: 3, id: "this"}
	if _, err := r.gather(t.Context(), conn, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if all := r.stored(t.Context(), waiterBroker{conn, 100}); all != 108 {
		t.Errorf("they hold %d bytes, want 100, 3 and 5", all)
	}
}

// NO ENGINE JOINS A SERVER THAT WAITS for the end of a restore. Where none does, and on a broker that no restore goes onto like that, it
// starts; and an answer that can't be read isn't taken for nobody's.
//
// Mutations: start beside one that waits; take what can't be read for no server; ask on another kind of broker; ask only before it joins,
// or only once it has.
func TestAnEngineStaysOutWhileAServerWaitsForARestore(t *testing.T) {
	t.Parallel()
	member := testBootstrap(t)
	member.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
	alone := testBootstrap(t)
	dial := restoreTalk(t)
	conn := dial()
	if err := refuseWhileRestored(t.Context(), &member, conn); err != nil {
		t.Errorf("with nobody that waits: %v", err)
	}
	var cfg jetstream.Config
	asksToJoin(&member, &cfg)
	if err := cfg.MayMeet(t.Context(), conn); err != nil {
		t.Errorf("it is kept from joining with nobody that waits: %v", err)
	}
	js, err := jsapi.Account().Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	waits := dial()
	const inUse = "If this cluster is in use and none was, end `crewlet restore -serve` on node-1"
	for _, is := range []restoreServer{{Ready: "this"}, {Restore: "this"}, {}} { // Between the two words, after both, and before any.
		is.Node, is.Copies = "node-1", 3
		sub, err := answerRestore(waiterBroker{conn: waits}, is, make(chan restoreAsk, 1))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.MayMeet(t.Context(), conn); !errors.Is(err, ErrRestoreIncomplete) {
			t.Errorf("it joins one that is as %+v: %v, want ErrRestoreIncomplete", is, err)
		} else if said := err.Error(); !strings.Contains(said, "run the same `crewlet restore` again") || strings.Contains(said, inUse) != (is.Restore == "") {
			t.Errorf("beside one that is as %+v it says %q, want how a restore goes on, and how to end one that nobody began only where none is known", is, said)
		}
		if err := cfg.MayStay(t.Context(), js, jetstream.MetaGroup{}); !errors.Is(err, ErrRestoreIncomplete) {
			t.Errorf("it stays with one that is as %+v: %v, want ErrRestoreIncomplete", is, err)
		}
		if is.Ready+is.Restore != "" {
			if err := sub.Unsubscribe(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := refuseWhileRestored(t.Context(), &member, conn); !errors.Is(err, ErrRestoreIncomplete) || !strings.Contains(err.Error(), "on node-1") {
		t.Errorf("while node-1 waits: %v, want ErrRestoreIncomplete by its name", err)
	}
	if err := refuseWhileRestored(t.Context(), &alone, conn); err != nil {
		t.Errorf("a node on a broker of its own: %v", err)
	}
	waits.Close()
	silent := dial()
	if _, err := silent.Subscribe(restoreSubject, func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := silent.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.MayStay(t.Context(), js, jetstream.MetaGroup{}); err == nil {
		t.Error("one that doesn't answer is taken for one that doesn't wait")
	}
	silent.Close()
	unread := dial()
	if _, err := unread.Subscribe(restoreSubject, func(msg *nats.Msg) { _ = msg.Respond([]byte("?")) }); err != nil {
		t.Fatal(err)
	}
	if err := unread.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := refuseWhileRestored(t.Context(), &member, conn); err == nil {
		t.Error("an answer that can't be read is taken for nobody's")
	}
}

// THE NOTE TAKES THE MARK'S PLACE, and says of which backup it is: the same one again is only told to the others, and another one is a
// restore of its own. Either file has a server's streams be a restore's, and with neither they are the company's.
//
// SO IS WHAT IS KEPT BESIDE THEM, which holds what may be nowhere else, and nothing makes room of it during a restore.
//
// Mutations: keep the mark beside the note; take the note of another backup for this one's; replace streams that neither speaks of; look
// for the server's own files alone.
func TestTheNoteOfARestoreSaysWhichItIs(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
	b.Stream.StoreDir = t.TempDir()
	for folder, stream := range map[string]string{lastwhole.Dir: "CREWLET_A", shortcopy.AsideDir: "CREWLET_B"} {
		only := b
		only.Stream.StoreDir = t.TempDir()
		if err := os.MkdirAll(filepath.Join(only.Stream.StoreDir, folder, stream, "1"), 0o700); err != nil {
			t.Fatal(err)
		}
		anew, err := ownStreams(&only)
		if anew || !errors.Is(err, ErrClusterHolds) || !strings.Contains(err.Error(), folder) || !strings.Contains(err.Error(), stream) {
			t.Errorf("with %s alone the store may be replaced, or the refusal doesn't say what is in it: %v (%v)", folder, anew, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(b.Stream.StoreDir, "jetstream", "$G", "streams", "CREWLET_A"), 0o700); err != nil {
		t.Fatal(err)
	}
	owns := func(when string, want bool) {
		t.Helper()
		anew, err := ownStreams(&b)
		if anew != want || errors.Is(err, ErrClusterHolds) == want {
			t.Errorf("%s its streams may be replaced: %v (%v), want %v", when, anew, err, want)
		}
	}
	owns("with neither mark nor note", false)
	if err := writeMarker(&b, "here"); err != nil {
		t.Fatal(err)
	}
	owns("with the mark", true)
	if err := noteRestored(&b, "this", "here"); err != nil {
		t.Fatal(err)
	}
	owns("with the note", true)
	if _, err := os.Stat(RestoreMarker(&b)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the mark stands beside the note (%v)", err)
	}
	for from, want := range map[string]string{"here": "this", "there": ""} {
		if is, err := restoredFrom(&b, from); err != nil || is != want {
			t.Errorf("of the backup %q the restore %q is done here (%v), want %q", from, is, err, want)
		}
	}
	if err := restoredIsRun(&b); err != nil {
		t.Fatal(err)
	}
	owns("once an engine has run", false)
	if err := os.WriteFile(RestoredNote(&b), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if is, err := restoredFrom(&b, "here"); err == nil {
		t.Errorf("a note that can't be read says %q", is)
	}
}

// A POWER CUT BETWEEN THE NOTE AND THE MARK'S END leaves both, and the restore was whole: the same restore again and the engine's start take the
// mark away, on whichever server. NOT WHILE SOMEBODY RESTORES, who has both for a moment too: its mark stands, and no engine starts.
//
// Mutations: leave the mark; take it from a restore that runs; take one that stands alone.
func TestAMarkBesideItsNoteIsOver(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Store.ReplicatedPath = filepath.Join(filepath.Dir(b.Store.Path), "replicated.db")
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
	b.Stream.StoreDir = t.TempDir()
	marked := func() bool {
		_, err := os.Stat(RestoreMarker(&b))
		return err == nil
	}
	both := func() {
		t.Helper()
		if err := noteRestoredOver(&b); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeMarker(&b, "here"); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedRestore(&b); !errors.Is(err, ErrRestoreIncomplete) || !marked() {
		t.Errorf("a start on half a restore: %v, its mark there: %t, want ErrRestoreIncomplete and the mark", err, marked())
	}
	both()
	runs, err := flock.Try(b.Store.Path + ".lock") // As another process holds it: within one the store's claim is shared.
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedRestore(&b); !errors.Is(err, ErrRestoreIncomplete) || !marked() {
		t.Errorf("a start while a restore runs: %v, its mark there: %t, want ErrRestoreIncomplete and the mark", err, marked())
	}
	runs.Release()
	if err := refuseUnfinishedRestore(&b); err != nil || marked() {
		t.Errorf("a start where the restore was whole: %v, its mark there: %t, want neither", err, marked())
	}
	if is, err := restoredFrom(&b, "here"); err != nil || is != "this" {
		t.Errorf("its note says %q (%v), want the restore that is done", is, err)
	}
	both()
	ctx, stop := context.WithCancel(t.Context())
	stop() // Nobody is there to be told.
	if _, again, err := restoreAgain(ctx, &b, RestoreOptions{From: "here", Progress: func(string) {}}); !again || err == nil || marked() {
		t.Errorf("the same restore again: %t (%v), the mark there: %t, want it done here and only told, without the mark", again, err, marked())
	}
}

// A REMOVAL IS SYNCED BEFORE ANYTHING GOES BY IT, and one that can't be is an error: a note that a power cut brings back beside the mark says
// that a store is whole which is being filled.
//
// Mutations: don't sync; sync first; pass over what the sync says.
func TestWhatIsRemovedForGoodIsSynced(t *testing.T) {
	t.Parallel()
	path, errSync := filepath.Join(t.TempDir(), "note"), errors.New("the disk is gone")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var synced []string
	err := removeForGood(path, func(dir string) error {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("its directory is synced while it is there (%v)", err)
		}
		synced = append(synced, dir)
		return errSync
	})
	if !errors.Is(err, errSync) || !slices.Equal(synced, []string{filepath.Dir(path)}) {
		t.Errorf("it synced %v and says %v, want its directory and what the sync says", synced, err)
	}
	if err := removeForGood(path, func(string) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("of a file that isn't there it says %v, want ErrNotExist", err)
	}
}

// noteRestoredOver has the note of the restore "this" of the backup "here" on b beside the mark.
func noteRestoredOver(b *config.Bootstrap) error {
	if err := writeMarker(b, "here"); err != nil {
		return err
	}
	return os.WriteFile(RestoredNote(b), []byte(`{"restore":"this","from":"here"}`), 0o600)
}

// ONE SERVER OF THREE MAY MISS THE END, since the two others have a majority without it, and it is named. With both missing it the restore
// isn't over, whether they are gone, hold nothing since they were started again, or never said that it is done there.
//
// Mutations: let everybody miss it; let nobody.
func TestARestoreIsOverOnceAMajorityHeardSo(t *testing.T) {
	t.Parallel()
	heard := func(node string) restoreServer {
		return restoreServer{Node: node, Copies: 3, Restore: "this", Done: true}
	}
	waits := heard("node-2")
	waits.Done = false
	for name, tc := range map[string]struct {
		have   []restoreServer
		silent []string
		over   bool
	}{
		"both heard":                         {have: []restoreServer{heard("node-1"), heard("node-2")}, over: true},
		"one is gone":                        {have: []restoreServer{heard("node-1")}, silent: []string{"node-2"}, over: true},
		"one waits still":                    {have: []restoreServer{heard("node-1"), waits}, silent: []string{"node-2"}, over: true},
		"one was started again, one is gone": {have: []restoreServer{{Node: "node-1", Copies: 3}}, silent: []string{"node-1", "node-2"}},
		"both are gone":                      {silent: []string{"node-1", "node-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &restoreCluster{others: 2, self: "node-0", copies: 3, id: "this", there: []string{"node-1", "node-2"}}
			have := map[string]restoreServer{}
			for _, is := range tc.have {
				have[is.Node] = is
			}
			silent, err := r.heard(have, nil)
			if !slices.Equal(silent, tc.silent) {
				t.Errorf("it names %q, want %q", silent, tc.silent)
			}
			if tc.over != (err == nil) || err != nil && !errors.Is(err, ErrRestoreServer) {
				t.Errorf("it ends with %v, want that it is over: %t", err, tc.over)
			}
		})
	}
}
