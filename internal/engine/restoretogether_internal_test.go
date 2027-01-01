package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
	"github.com/crewlet/crewlet/internal/statelog"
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
	opened  []string // its brokers, in order
	answers []int    // how much of its answering was left as each was closed
	said    []string
	is      string // the restore that is over
	err     error
}

type waiterBroker struct {
	conn   *nats.Conn
	stores uint64

	// answers is how many subscriptions were left over conn as each broker was closed, nil where nobody asks.
	answers *[]int
}

func (b waiterBroker) Conn() *nats.Conn       { return b.conn }
func (b waiterBroker) Died() *jetstream.Death { return nil }
func (b waiterBroker) Stored() uint64         { return b.stores }
func (b waiterBroker) JetStream() natsjs.JetStream {
	js, _ := jsapi.Account().Client(b.conn)
	return js
}
func (b waiterBroker) Seal(time.Duration) error { return nil }
func (b waiterBroker) CloseWithin(time.Duration) error {
	if b.answers != nil {
		*b.answers = append(*b.answers, b.conn.NumSubscriptions())
	}
	b.conn.Close()
	return nil
}

func serverWaits(t *testing.T, dial func() *nats.Conn, is restoreServer) *restoreWaiter {
	t.Helper()
	return serverWaitsUntil(t, dial, is, func(string) bool { return false })
}

// serverWaitsUntil is serverWaits beside a cluster that says by over which restore is over.
func serverWaitsUntil(t *testing.T, dial func() *nats.Conn, is restoreServer, over func(restore string) bool) *restoreWaiter {
	t.Helper()
	ctx, goes := context.WithCancel(t.Context())
	w := &restoreWaiter{goes: goes, ended: make(chan struct{})}
	open := func(what string) func(context.Context) (servingBroker, error) {
		return func(context.Context) (servingBroker, error) {
			w.opened = append(w.opened, what)
			return waiterBroker{dial(), uint64(len(is.Node)), &w.answers}, nil // Each stores a number of its own.
		}
	}
	go func() {
		defer close(w.ended)
		var broker servingBroker
		broker, w.is, w.err = serveRestore(ctx, is, servingBrokers{waits: open("waits"),
			runs: func(ctx context.Context, _ string) (servingBroker, error) { return open("runs")(ctx) },
			over: func(_ context.Context, _ servingBroker, restore string) bool { return over(restore) }},
			func(line string) { w.said = append(w.said, line) })
		_ = broker.CloseWithin(time.Minute)
	}()
	t.Cleanup(func() { goes(); <-w.ended })
	return w
}

// restoreBegins has a restore called id begin on so many servers that wait, as far as it does without a broker.
func restoreBegins(t *testing.T, conn *nats.Conn, id string, others int) *restoreCluster {
	t.Helper()
	r := &restoreCluster{others: others, self: "node-0", copies: 3, id: id}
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
	r := restoreBegins(t, conn, "this", 2)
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
	restoreBegins(t, conn, "broken off", 2)
	r := restoreBegins(t, conn, "again", 2)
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

// A SERVER ANSWERS OVER NO BROKER THAT IS CLOSED, which its answer reads: not as it starts anew for a restore, nor as its command ends, by
// that one's end, by hand, or by the cluster's word.
//
// Mutations: start anew, or end, and leave the answering to the broker's close.
func TestAServerHasAnsweredBeforeItsBrokerIsClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		is     restoreServer
		over   bool // as the cluster says
		ends   func(t *testing.T, conn *nats.Conn, w *restoreWaiter)
		closes int // how many brokers
	}{
		"its restore ends": {closes: 4, ends: func(t *testing.T, conn *nats.Conn, _ *restoreWaiter) {
			restoreBegins(t, conn, "broken off", 1)
			r := restoreBegins(t, conn, "again", 1)
			if _, err := r.ask(t.Context(), conn, wantDone, func(have map[string]restoreServer) bool { return len(r.lacks(have, r.done)) == 0 }); err != nil {
				t.Error(err)
			}
		}},
		"ended by hand":                {closes: 1, ends: func(_ *testing.T, _ *nats.Conn, w *restoreWaiter) { w.goes() }},
		"the one it was in is over":    {closes: 1, is: restoreServer{Began: "this"}, over: true},
		"its own is over, as it reads": {closes: 1, is: restoreServer{Restore: "this"}, over: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dial := restoreTalk(t)
			tc.is.Node, tc.is.Copies = "node-1", 3
			w := serverWaitsUntil(t, dial, tc.is, func(string) bool { return tc.over })
			conn := dial()
			if tc.ends != nil {
				one := &restoreCluster{others: 1, self: "node-0", copies: 3, id: "here"}
				if _, err := one.gather(t.Context(), conn, func(string) {}); err != nil { // It answers.
					t.Fatal(err)
				}
				tc.ends(t, conn, w)
			}
			<-w.ended
			if len(w.answers) != tc.closes || slices.Max(w.answers) > 0 {
				t.Errorf("as its brokers were closed, %v answerings were left over them, want none over each of %d", w.answers, tc.closes)
			}
		})
	}
}

// THE END OF THE ANSWERING WAITS FOR WHOEVER IS BEING ANSWERED, and nobody is after it, however often it is ended.
//
// Mutations: end it and wait for nobody; answer one that comes later.
func TestTheEndOfAnsweringWaitsForAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := &restoreAnswering{turn: make(chan struct{}, 1)}
		a.turn <- struct{}{}
		asked, ended, said := make(chan struct{}), make(chan struct{}), 0
		go a.one(func() { <-asked; said++ })
		synctest.Wait()
		go func() { defer close(ended); a.end() }()
		synctest.Wait()
		select {
		case <-ended:
			t.Error("it is over while somebody is being answered")
		default:
		}
		close(asked)
		<-ended
		a.one(func() { said++ })
		a.end()
		if said != 1 {
			t.Errorf("%d were answered, want the one that asked before the end", said)
		}
		(*restoreAnswering)(nil).end()
	})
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
	restoreBegins(t, dial(), "again", 2)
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
	err := r.all(ranOut{asks}, conn, wantStart, r.begun, func(line string) {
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

// ranOut is a context whose end is that of its time.
type ranOut struct{ context.Context }

func (c ranOut) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

// A RESTORE THAT IS ENDED BY HAND SAYS NOTHING OF THE OTHER SERVERS, which are there and wait: whoever read that they went away would
// look for what went wrong there.
//
// Mutations: name whoever isn't ready, or isn't counted, however the wait ends.
func TestARestoreEndedByHandBlamesNoOtherServer(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	conn, other := dial(), dial()
	jsapitest.Handle(t, other, restoreSubject, func(m *nats.Msg) { _ = m.Respond([]byte(`{"node":"node-1"}`)) })
	if err := other.Flush(); err != nil {
		t.Fatal(err)
	}
	r := &restoreCluster{others: 1, self: "node-0", copies: 2, id: "this", there: []string{"node-1"}}
	for name, waits := range map[string]func(context.Context, backup.Progress) error{
		"until all have stopped": func(ctx context.Context, progress backup.Progress) error {
			return r.all(ctx, conn, wantStop, r.ready, progress)
		},
		"until all are counted": func(ctx context.Context, progress backup.Progress) error {
			return r.counted(ctx, func() (jetstream.MetaGroup, error) { return jetstream.MetaGroup{Leader: "node-0"}, nil }, progress)
		},
	} {
		ctx, end := context.WithCancel(t.Context())
		var said []string
		err := waits(ctx, func(line string) {
			said = append(said, line)
			end()
		})
		end()
		if len(said) != 1 || !strings.Contains(said[0], `"node-1"`) {
			t.Errorf("%s: it says %q as it waits, want node-1 once", name, said)
		}
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRestoreServer) || strings.Contains(err.Error(), "node-1") {
			t.Errorf("%s: ended by hand it says %v, want only that it was ended", name, err)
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
	if err := writeMarker(&b, "a backup", ""); err != nil {
		t.Fatal(err)
	}
	if err := ownStreams(&b); err != nil {
		t.Errorf("with the mark and an empty store it takes no restore: %v", err)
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

// NO STREAM GOES IN BEFORE THE SERVERS HAVE LOOKED FOR CONSUMERS THAT NOBODY PLACED, counted from when all of them had started, and none
// waits where getting ready took longer than that.
//
// Mutations: don't wait; wait the whole time from here on; go on once the restore was ended.
func TestARestoreWaitsUntilItsServersHaveLooked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ since, waits time.Duration }{
		"they have just started":     {0, restoreSettles},
		"counting them took a while": {20 * time.Second, restoreSettles - 20*time.Second},
		"counting them took longer":  {restoreSettles + time.Second, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				from, said := time.Now(), 0
				if err := (&restoreCluster{began: from.Add(-tc.since)}).looked(t.Context(), func(string) { said++ }); err != nil || time.Since(from) != tc.waits || said != min(int(tc.waits), 1) {
					t.Errorf("it goes on after %s and %d lines (%v), want %s", time.Since(from), said, err, tc.waits)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		errEnded := errors.New("ended")
		ctx, end := context.WithCancelCause(t.Context())
		time.AfterFunc(time.Second, func() { end(errEnded) })
		if err := (&restoreCluster{began: time.Now()}).looked(ctx, nil); !errors.Is(err, errEnded) {
			t.Errorf("a restore that was ended meanwhile goes on: %v", err)
		}
	})
}

// THE RESTORE KEEPS TO THAT, and to every server's own word that a stream is gone: what it gives the streams' restore waits until all have looked,
// and asks each of the cluster's servers.
//
// Mutations: let the readers in at once; ask one server less; wait for that as long as it takes.
func TestTheStreamsGoOntoServersThatHaveLooked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		from, errStill := time.Now(), errors.New("one still has it")
		onto := (&restoreCluster{others: 2, began: from}).onto(func(_ context.Context, stream string, servers int, within time.Duration) error {
			if stream != "CREWLET_A" || servers != 3 || within != restoreSilence {
				t.Errorf("it asks %d servers about %s for %s, want 3 for %s", servers, stream, within, restoreSilence)
			}
			return errStill
		}, func(string) {})
		if onto.Servers != 3 {
			t.Errorf("the streams go onto %d servers, want 3", onto.Servers)
		}
		if err := onto.Gone(t.Context(), "CREWLET_A"); !errors.Is(err, errStill) {
			t.Errorf("a stream that one still has: %v", err)
		}
		if err := onto.BeforeReaders(t.Context()); err != nil || time.Since(from) != restoreSettles {
			t.Errorf("the first stream with readers goes in after %s (%v), want %s", time.Since(from), err, restoreSettles)
		}
	})
}

// THE SERVER THIS BUILD EMBEDS LOOKS WHEN restoreSettles SAYS. It tells nobody that it has, so its own source is what this holds to.
//
// Mutation: a restoreSettles below its half minute.
func TestTheServerLooksForUnplacedConsumersBeforeARestoreBegins(t *testing.T) {
	t.Parallel()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/nats-io/nats-server/v2").Output()
	if err != nil {
		t.Fatalf("find the server's source: %v", err)
	}
	source, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "server", "jetstream_cluster.go"))
	if err != nil {
		t.Fatal(err)
	}
	looks := regexp.MustCompile(`time\.AfterFunc\((\d+)\*time\.Second, js\.checkForOrphans\)`).FindAllSubmatch(source, -1)
	if len(looks) != 1 {
		t.Fatalf("the server sets its look for orphans in %d places, want one: read when it looks, and set restoreSettles by that", len(looks))
	}
	if after, _ := strconv.Atoi(string(looks[0][1])); time.Duration(after)*time.Second >= restoreSettles {
		t.Errorf("the server looks %d s after it began, and a restore goes on after %s", after, restoreSettles)
	}
}

// THE WAIT FOR THE COPIES ENDS WHERE NOTHING MOVES, naming what is short: neither bytes nor streams for restoreStands. For as long as
// either does it goes on, however long that takes. A SERVER THAT ANSWERS EVERY OTHER LOOK moves nothing by that, neither with what it stores nor
// with the streams that are short without it. The end says how far each server got.
//
// Mutations: wait for good; end by the time alone, or by what is short alone; begin the time again at each look; hold a look to the one before;
// leave out who never answered; name every stream; name one that was whole.
func TestARestoreEndsWhereItsCopiesStandStill(t *testing.T) {
	t.Parallel()
	errAway := errors.New("no stream answers")
	const long = 10 * time.Minute
	servers := []string{"node-0", "node-1", "node-2"}
	alike := func(bytes uint64) map[string]uint64 {
		return map[string]uint64{"node-0": bytes, "node-1": bytes, "node-2": bytes}
	}
	every := func(after time.Duration) bool { return after/restoreAskEvery%2 == 0 } // other look
	for name, tc := range map[string]struct {
		short  func(after time.Duration) ([]string, error) // Each lacks what "it" says.
		stored func(after time.Duration) map[string]uint64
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
			stored: func(after time.Duration) map[string]uint64 { return alike(uint64(after / time.Minute)) }},
		"one after the other is whole": {ends: 3 * time.Minute,
			short: func(after time.Duration) ([]string, error) {
				return []string{"A", "B", "C"}[min(int(after/time.Minute), 3):], nil
			},
			stored: func(time.Duration) map[string]uint64 { return alike(7) }},
		"nothing moves": {ends: restoreStands, says: "and aren't whole: A (node-2 has 1 of 2 messages of A), " +
			"B (node-2 has 1 of 2 messages of B). In all, node-0 has 7 bytes; node-1 has 7 bytes; node-2 has 7 bytes. ",
			short:  func(time.Duration) ([]string, error) { return []string{"A", "B"}, nil },
			stored: func(time.Duration) map[string]uint64 { return alike(7) }},
		"six stand still": {ends: restoreStands, says: "messages of E), and 1 more stream. In all, ",
			short:  func(time.Duration) ([]string, error) { return []string{"A", "B", "C", "D", "E", "F"}, nil },
			stored: func(time.Duration) map[string]uint64 { return alike(7) }},
		"one was whole at one look alone": {ends: restoreAskEvery + restoreStands, says: "whole: B (node-2 has 1 of 2 messages of B). In all, ",
			short: func(after time.Duration) ([]string, error) {
				if after/restoreAskEvery == 1 {
					return []string{"B"}, nil
				}
				return []string{"A", "B"}, nil
			},
			stored: func(time.Duration) map[string]uint64 { return alike(7) }},
		"nothing moves any more": {ends: time.Minute + restoreStands, says: "whole: B (node-2 has 1 of 2 messages of B). In all, ",
			short: func(after time.Duration) ([]string, error) {
				return []string{"A", "B"}[min(int(after/time.Minute), 1):], nil
			},
			stored: func(time.Duration) map[string]uint64 { return alike(7) }},
		"nobody answers": {ends: restoreStands, says: errAway.Error(),
			short:  func(time.Duration) ([]string, error) { return nil, errAway },
			stored: func(time.Duration) map[string]uint64 { return nil }},
		"one with a full disk answers now and then": {ends: restoreStands,
			says: "whole: B (node-2 has 1 of 2 messages of B). In all, node-0 has 200 MiB; node-1 never said what it has; node-2 has 50 MiB. ",
			short: func(after time.Duration) ([]string, error) {
				if every(after) {
					return []string{"B"}, nil
				}
				return []string{"A", "B"}, nil
			},
			stored: func(after time.Duration) map[string]uint64 {
				holds := map[string]uint64{"node-0": 200 << 20}
				if every(after) {
					holds["node-2"] = 50 << 20
				}
				return holds
			}},
		"one fills slowly and answers now and then": {ends: long,
			short: func(after time.Duration) ([]string, error) {
				if after >= long {
					return nil, nil
				}
				return []string{"BIG"}, nil
			},
			stored: func(after time.Duration) map[string]uint64 {
				holds := map[string]uint64{"node-0": 200 << 20}
				if every(after) {
					holds["node-2"] = uint64(after / time.Minute)
				}
				return holds
			}},
		"one drops again and again what it took": {ends: restoreStands, says: "node-2 has 100 MiB. ",
			short: func(time.Duration) ([]string, error) { return []string{"A"}, nil },
			stored: func(after time.Duration) map[string]uint64 {
				holds := alike(200 << 20)
				if holds["node-2"] = 50 << 20; every(after) {
					holds["node-2"] = 100 << 20
				}
				return holds
			}},
		"one is silent at the end": {ends: restoreStands, says: `node-2 had 7 bytes, and doesn't answer now. `,
			short: func(time.Duration) ([]string, error) { return []string{"A"}, nil },
			stored: func(after time.Duration) map[string]uint64 {
				if after == 0 {
					return alike(7)
				}
				return map[string]uint64{"node-0": 7, "node-1": 7}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				from := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 2*long)
				defer cancel()
				err := everyCopyWhole(ctx, 3, servers, func(context.Context) (short []shortcopy.ShortRestored, err error) {
					names, err := tc.short(time.Since(from))
					for _, name := range names {
						short = append(short, shortcopy.ShortRestored{Stream: name, Lacks: []string{"node-2 has 1 of 2 messages of " + name}})
					}
					return short, err
				},
					func(context.Context) map[string]uint64 { return tc.stored(time.Since(from)) }, func(string) {})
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
	want := map[string]uint64{"node-0": 100, "one": 3, "three": 5}
	if all := r.stored(t.Context(), waiterBroker{conn: conn, stores: 100}); !maps.Equal(all, want) {
		t.Errorf("they hold %v, want %v", all, want)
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
		answers, err := answerRestore(waiterBroker{conn: waits}, is, make(chan restoreAsk, 1))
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
			answers.end()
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
// for the server's own files alone; take the note for new once an engine has run; go by one that can't be read.
func TestTheNoteOfARestoreSaysWhichItIs(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
	b.Stream.StoreDir = t.TempDir()
	for folder, stream := range map[string]string{lastwhole.Dir: "CREWLET_A", shortcopy.AsideDir: "CREWLET_B"} {
		only := b
		only.Stream.StoreDir = t.TempDir()
		// WITH A NOTE THAT CAN'T BE READ, which hides nothing.
		if err := errors.Join(os.MkdirAll(filepath.Join(only.Stream.StoreDir, folder, stream, "1"), 0o700),
			os.WriteFile(filepath.Join(only.Stream.StoreDir, folder, "note.json"), []byte("{"), 0o600)); err != nil {
			t.Fatal(err)
		}
		err := ownStreams(&only)
		if !errors.Is(err, ErrClusterHolds) || !strings.Contains(err.Error(), folder) || !strings.Contains(err.Error(), stream) {
			t.Errorf("with %s alone the store may be replaced, or the refusal doesn't say what is in it: %v", folder, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(b.Stream.StoreDir, "jetstream", "$G", "streams", "CREWLET_A"), 0o700); err != nil {
		t.Fatal(err)
	}
	owns := func(when string, want bool) {
		t.Helper()
		if err := ownStreams(&b); (err == nil) != want || errors.Is(err, ErrClusterHolds) == want {
			t.Errorf("%s its streams may be replaced: %v, want %v", when, err, want)
		}
	}
	owns("with neither mark nor note", false)
	if err := writeMarker(&b, "here", ""); err != nil {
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
	quiet := func(string) {}
	for from, want := range map[string]bool{"here": true, "there": false} {
		if _, over, err := restoreOverBefore(t.Context(), &b, RestoreOptions{From: from, Progress: quiet}); err != nil || over != want {
			t.Errorf("of the backup %q a restore is done here: %t (%v), want %t", from, over, err, want)
		}
	}
	if _, over, err := restoreOverBefore(t.Context(), &b, RestoreOptions{From: "here", Force: true, Progress: quiet}); err != nil || over {
		t.Errorf("a forced one is taken for done: %t (%v)", over, err)
	}
	if err := restoredIsRun(&b); err != nil {
		t.Fatal(err)
	}
	owns("once an engine has run", false)
	if _, over, err := restoreOverBefore(t.Context(), &b, RestoreOptions{From: "here", Progress: quiet}); err != nil || over {
		t.Errorf("a restore onto a server whose engine has run is taken for done: %t (%v)", over, err)
	}
	emptied := b // In place: the note lies there still.
	emptied.Stream.StoreDir = t.TempDir()
	if err := ownStreams(&emptied); err != nil {
		t.Errorf("a server that was emptied since can't be restored onto: %v", err)
	}
	if err := os.WriteFile(RestoredNote(&b), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	owns("with a note that can't be read", false)
	if _, over, err := restoreOverBefore(t.Context(), &b, RestoreOptions{From: "here", Progress: quiet}); err != nil || over {
		t.Errorf("with a note that can't be read a restore is done here: %t (%v)", over, err)
	}
	if is, _, err := saysOf(RestoredNote(&b)); err == nil {
		t.Errorf("a note that can't be read says %+v", is)
	}
	if err := errors.Join(restoredIsRun(&b), restoredIsRun(&b)); err != nil {
		t.Errorf("an engine doesn't start over a note that can't be read, or without one: %v", err)
	}
	if _, err := os.Stat(RestoredNote(&b)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an engine leaves a note that can't be read (%v)", err)
	}

	// THE NEXT RESTORE'S MARK TAKES THE NOTE AWAY: an engine that finds both takes the mark for one that a power cut left ([dropMarkerBesideNote]),
	// and would start on half a restore.
	if err := errors.Join(noteRestoredOver(&b), writeMarker(&b, "here", "the next")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(RestoredNote(&b)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the note of the restore before stands beside the mark of the next (%v)", err)
	}
}

// A POWER CUT BETWEEN THE NOTE AND THE MARK'S END leaves both, and the restore was whole: the same restore again and the engine's start take the
// mark away, on whichever server. NOT WHILE SOMEBODY RESTORES, who has both for a moment too: its mark stands, and no engine starts.
//
// Mutations: leave the mark; take it from a restore that runs; take one that stands alone, or beside a note that can't be read.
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
	if err := writeMarker(&b, "here", ""); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedRestore(&b); !errors.Is(err, ErrRestoreIncomplete) || !marked() {
		t.Errorf("a start on half a restore: %v, its mark there: %t, want ErrRestoreIncomplete and the mark", err, marked())
	}
	if err := os.WriteFile(RestoredNote(&b), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedRestore(&b); !errors.Is(err, ErrRestoreIncomplete) || !marked() {
		t.Errorf("a start beside a note that can't be read: %v, its mark there: %t, want ErrRestoreIncomplete and the mark", err, marked())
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
	if is, _, err := saysOf(RestoredNote(&b)); err != nil || is.Restore != "this" {
		t.Errorf("its note says %+v (%v), want the restore that is done", is, err)
	}
	both()
	if _, over, err := restoreOverBefore(t.Context(), &b, RestoreOptions{From: "here", Progress: func(string) {}}); !over || err != nil || marked() {
		t.Errorf("the same restore again: %t (%v), the mark there: %t, want it done here, without the mark", over, err, marked())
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
	if err := writeMarker(b, "here", "this"); err != nil {
		return err
	}
	return os.WriteFile(RestoredNote(b), []byte(`{"restore":"this","from":"here"}`), 0o600)
}

// A SERVER THAT MISSED THE END FINDS IT BY ITSELF, once the cluster says that the very restore is over: one that has it whole says so to
// whoever asks still, and ends as if it had heard. One that was started again since ends too, and says that it has nothing. The end of
// an earlier restore, which the backup may bring, is nobody's.
//
// Mutations: look for no end; end at any; take one that was started again for whole; end without a word to who asks.
func TestAServerThatMissedTheEndFindsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		is  restoreServer
		err error
	}{
		"it has everything":    {is: restoreServer{Restore: "this"}},
		"it was started again": {is: restoreServer{Began: "this"}, err: errRestoreOver},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dial := restoreTalk(t)
			asked, over := make(chan string, 16), make(chan struct{})
			tc.is.Node, tc.is.Copies = "node-1", 3
			w := serverWaitsUntil(t, dial, tc.is, func(restore string) bool {
				asked <- restore
				if len(asked) < 2 { // At the first look only the one before is over.
					return false
				}
				close(over)
				return true
			})
			select {
			case <-over:
			case <-time.After(restoreSilence): //fixedwait:liveness ends a server that never looks
				t.Fatalf("it looked %d times for the restore's end", len(asked))
			}
			if tc.err == nil {
				r, conn := &restoreCluster{others: 1, id: "this", there: []string{"node-1"}}, dial()
				// By its own look: asked whether it is there, and not told of the end.
				waitUntil(t, restoreSilence, "the server to say that it knows the end", func() bool {
					ctx, cancel := context.WithTimeout(t.Context(), restoreAskEvery/4)
					defer cancel()
					have, _ := r.ask(ctx, conn, wantHere, func(have map[string]restoreServer) bool { return len(have) > 0 })
					return have["node-1"].Done
				})
				if silent := r.tell(t.Context(), conn); len(silent) > 0 {
					t.Errorf("%q says nothing of the end that it found", silent)
				}
			}
			if <-w.ended; w.is != "this" || !errors.Is(w.err, tc.err) {
				t.Errorf("it ends with %q (%v), want this restore and %v", w.is, w.err, tc.err)
			}
			if want := []string{"waits"}; !slices.Equal(w.opened, want) {
				t.Errorf("its brokers were %q, want %q", w.opened, want)
			}
			for len(asked) > 0 {
				if one := <-asked; one != "this" {
					t.Errorf("it looks for the end of %q", one)
				}
			}
		})
	}
}

// restoresEnd writes to the cluster that conn reaches that restore is over, as the server with the backup does.
func restoresEnd(t *testing.T, b *config.Bootstrap, conn *nats.Conn, restore uuid.UUID) {
	t.Helper()
	js, err := jsapi.Account().Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := kv.OpenFleet(t.Context(), js, coordinationStoresOf(b).fleet)
	if err != nil {
		t.Fatal(err)
	}
	if err = fleet.SetRestoreOver(t.Context(), coord.RestoreOver{Restore: restore, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// A RESTORE THAT IS OVER KEEPS NO ENGINE OUT, though a server waits for its end still: by the cluster's word or by this server's own note. An
// earlier one's end is no word of this one, one server that waits for another is enough to stay out, and what can't be read is said to be that.
//
// Mutations: don't ask the cluster; take any end for this one's; ask one server alone; take what can't be read for no end; don't look at the note, or go by
// it on a server that was emptied.
func TestAnEngineStartsBesideAServerThatMissedTheEnd(t *testing.T) {
	t.Parallel()
	this, before := uuid.New(), uuid.New()
	runs := func(node string, restore uuid.UUID) restoreServer {
		return restoreServer{Node: node, Copies: 3, Restore: restore.String()}
	}
	again := restoreServer{Node: "node-1", Copies: 3, Began: this.String()}
	for name, tc := range map[string]struct {
		waits []restoreServer
		over  uuid.UUID
		note  uuid.UUID
		ran   bool   // An engine has run here since,
		holds bool   // and the server has streams.
		half  bool   // The note can't be read.
		says  string // of why it doesn't start
	}{
		"it isn't over":               {waits: []restoreServer{runs("node-1", this)}, says: "the cluster has no word that it is over"},
		"it is over":                  {waits: []restoreServer{runs("node-1", this)}, over: this},
		"one that was started again":  {waits: []restoreServer{again}, over: this},
		"and it isn't over":           {waits: []restoreServer{again}, says: "the cluster has no word that it is over"},
		"an earlier one is over":      {waits: []restoreServer{runs("node-1", this)}, over: before, says: "the cluster has no word that it is over"},
		"another one waits":           {waits: []restoreServer{runs("node-1", this), runs("node-2", before)}, over: this, says: "node-2 waits"},
		"it was done here":            {waits: []restoreServer{runs("node-1", this)}, note: this},
		"and it has run since":        {waits: []restoreServer{runs("node-1", this)}, note: this, ran: true, holds: true},
		"and it was emptied since":    {waits: []restoreServer{runs("node-1", this)}, note: this, ran: true, says: "the cluster has no word that it is over"},
		"it ran after an earlier one": {waits: []restoreServer{runs("node-1", this)}, note: before, ran: true, holds: true, says: "the cluster has no word that it is over"},
		"another one waits beside it": {waits: []restoreServer{runs("node-1", this), runs("node-2", before)}, note: this, says: "node-2 waits"},
		"its note can't be read":      {waits: []restoreServer{runs("node-1", this)}, half: true, says: "the cluster has no word that it is over"},
		"but the cluster says so":     {waits: []restoreServer{runs("node-1", this)}, half: true, over: this},
		"an earlier one was":          {waits: []restoreServer{runs("node-1", this)}, note: before, says: "the cluster has no word that it is over"},
		"one that waits for none too": {waits: []restoreServer{runs("node-1", this), {Node: "node-2", Copies: 3}}, over: this, says: "runs on node-2 for none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
			dial := restoreTalk(t)
			conn := dial()
			for _, is := range tc.waits {
				serverWaits(t, dial, is)
			}
			waitUntil(t, restoreSilence, "each server to wait", func() bool {
				have, _ := whoWaits(t.Context(), conn)
				return len(have) == len(tc.waits)
			})
			if tc.over != uuid.Nil {
				restoresEnd(t, &b, conn, tc.over)
			}
			if tc.note != uuid.Nil {
				if err := (restoreSays{Restore: tc.note.String()}).write(RestoredNote(&b)); err != nil {
					t.Fatal(err)
				}
			}
			b.Stream.StoreDir = t.TempDir()
			var err error
			if tc.ran {
				err = restoredIsRun(&b)
			}
			if tc.holds {
				err = errors.Join(err, os.MkdirAll(filepath.Join(b.Stream.StoreDir, "jetstream", "$G", "streams", "CREWLET_A"), 0o700))
			}
			if tc.half {
				err = errors.Join(err, os.WriteFile(RestoredNote(&b), []byte(`{"restore":"`+this.String()+`","ran":tr`), 0o600))
			}
			if err != nil {
				t.Fatal(err)
			}
			err = refuseWhileRestored(t.Context(), &b, conn)
			if tc.says == "" && err != nil {
				t.Errorf("it stays out: %v", err)
			}
			if tc.says != "" && (!errors.Is(err, ErrRestoreIncomplete) || !strings.Contains(err.Error(), tc.says)) {
				t.Errorf("it is told %v, want ErrRestoreIncomplete with %q", err, tc.says)
			}
		})
	}
	t.Run("what can't be read", func(t *testing.T) {
		t.Parallel()
		b := testBootstrap(t)
		b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
		b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
		dial := restoreTalk(t)
		conn := dial()
		serverWaits(t, dial, runs("node-1", this))
		restoresEnd(t, &b, conn, this)
		js, err := jsapi.Account().Client(conn)
		if err != nil {
			t.Fatal(err)
		}
		bucket, err := jsprovision.LookupBucket(t.Context(), js, "crewlet_statelog_positions")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = bucket.Put(t.Context(), coord.RestoreOverKey(), []byte("{not json")); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), restoreAskEvery) // As long as the one that meets the others has.
		defer cancel()
		err = refuseWhileRestored(ctx, &b, conn)
		if !errors.Is(err, ErrRestoreIncomplete) || !strings.Contains(err.Error(), "too few servers run to say whether it is over") {
			t.Errorf("it is told %v, want that it can't be read", err)
		}
	})
}

// A SERVER THAT SERVES AGAIN GOES BY WHAT STANDS THERE. One that is done keeps its note, or nothing could end its wait or start its engine: no
// restore that a mark names would ever be over. One without either gets a mark, which says how to do without a restore, and only where that is
// true: the mark of a restore that began, or of one onto a node that was no cluster's, stands over what is half written. THE MARK OF THE NEXT ONE
// COUNTS where a power cut left it beside the note of the one before: others may be emptied by then.
//
// Mutations: write a mark on one that is done; go by a note after which an engine ran; offer to remove any mark; say of one that is done that it is
// partly restored; go by the note beside the mark of another restore, as an engine starts or as the restore is run again.
func TestAServerServesAgainByWhatStandsThere(t *testing.T) {
	t.Parallel()
	const none, how = "none has begun here", "and start the engine"
	for name, tc := range map[string]struct {
		mark, note *restoreSays
		was        string
		done       bool
		noted      bool         // The note stands though it isn't what counts.
		left       *restoreSays // the mark, nil for none
		says       string       // in the refusal of its engine's start
		starts     bool         // The engine may, with nothing changed by hand.
		without    bool         // It is told how to do without a restore.
	}{
		"a new one":                    {left: &restoreSays{From: onAnotherServer}, without: true},
		"one that waited for one":      {mark: &restoreSays{From: onAnotherServer}, left: &restoreSays{From: onAnotherServer}, without: true},
		"one that is done":             {note: &restoreSays{Restore: "this"}, was: "this", done: true, starts: true},
		"a power cut as it was":        {mark: &restoreSays{Restore: "this", From: onAnotherServer}, note: &restoreSays{Restore: "this"}, was: "this", done: true, starts: true},
		"the next one's mark is there": {mark: &restoreSays{Restore: "next", From: onAnotherServer}, note: &restoreSays{Restore: "this"}, was: "next", noted: true, left: &restoreSays{Restore: "next", From: onAnotherServer}, says: "of restore next, from " + onAnotherServer},
		"an engine ran since":          {note: &restoreSays{Restore: "this", Ran: true}, left: &restoreSays{From: onAnotherServer}, without: true},
		"it was stopped inside":        {mark: &restoreSays{Restore: "this", From: onAnotherServer}, was: "this", left: &restoreSays{Restore: "this", From: onAnotherServer}},
		"before it was a cluster's":    {mark: &restoreSays{From: "/backup"}, left: &restoreSays{From: "/backup"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			b.Stream.StoreDir = t.TempDir()
			b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
			for path, says := range map[string]*restoreSays{RestoreMarker(&b): tc.mark, RestoredNote(&b): tc.note} {
				if says == nil {
					continue
				}
				if err := says.write(path); err != nil {
					t.Fatal(err)
				}
			}
			locks := &storeLocks{held: map[string]func(){}}
			was, done, err := servesAfter(&b, locks)
			locks.release()
			if err != nil || was.Restore != tc.was || done != tc.done {
				t.Errorf("it serves after %q, done %t (%v), want %q and %t", was.Restore, done, err, tc.was, tc.done)
			}
			mark, marked, err := saysOf(RestoreMarker(&b))
			if mark.Says = ""; err != nil || marked != (tc.left != nil) || marked && mark != *tc.left {
				t.Errorf("its mark is %+v, there %t (%v), want %+v", mark, marked, err, tc.left)
			}
			if _, noted := noteOf(&b); noted != (tc.done || tc.noted) {
				t.Errorf("its note is there: %t, want %t", noted, tc.done || tc.noted)
			}
			ended := servedNone(&b, context.Canceled)
			if !errors.Is(ended, context.Canceled) || errors.Is(ended, ErrPartlyRestored) != (!tc.starts && !tc.without) || strings.Contains(ended.Error(), none) != tc.without {
				t.Errorf("ended there it says %v", ended)
			}
			look, end := context.WithCancel(t.Context())
			end() // No other server runs, so nobody is asked.
			if _, over, _ := restoreOverBefore(look, &b, RestoreOptions{Progress: func(string) {}}); over != tc.done {
				t.Errorf("the same restore again is done already: %t, want %t", over, tc.done)
			}
			start := refuseUnfinishedRestore(&b)
			if start != nil && !strings.Contains(start.Error(), tc.says) {
				t.Errorf("its engine's start: %v, want it to name %q", start, tc.says)
			}
			if tc.starts != (start == nil) || start != nil && (!errors.Is(start, ErrRestoreIncomplete) || strings.Contains(start.Error(), none) != tc.without) {
				t.Errorf("its engine's start: %v", start)
			}
			if !tc.without {
				return
			}
			// WHAT IT SAYS TO DO is enough.
			if !strings.Contains(start.Error(), "remove "+RestoreMarker(&b)+" "+how) {
				t.Errorf("it doesn't say what to remove: %v", start)
			}
			if err := os.Remove(RestoreMarker(&b)); err != nil {
				t.Fatal(err)
			}
			if err := refuseUnfinishedRestore(&b); err != nil {
				t.Errorf("without the mark: %v", err)
			}
		})
	}
}

// WHAT WAS STOPPED IN THE MIDDLE OF A RESTORE THAT IS OVER ENDS HERE WITH IT: its streams go, which may not have been written out, and its
// databases stay, which no other server has. Of another backup it changes nothing.
//
// Mutations: keep the streams; end it for another backup; leave the mark; leave the snapshots of the databases before.
func TestARestoreThatIsOverEndsHere(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222"}}
	b.Stream.StoreDir = brokertest.TempDir(t)
	streams := filepath.Join(b.Stream.StoreDir, "jetstream")
	snapshots := b.Store.SnapshotDirFor()
	for _, dir := range []string{filepath.Join(streams, "$G", "streams", "CREWLET_A"), snapshots} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := filepath.Join(snapshots, "snapshot-00000000000000000001.db")
	for _, file := range []string{b.Store.Path, snapshot} {
		if err := os.WriteFile(file, []byte("rows"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := statelog.SnapshotFiles(snapshots); err != nil || len(files) != 1 {
		t.Fatalf("premise: the snapshots are %q (%v)", files, err)
	}
	if err := writeMarker(&b, "here", "this"); err != nil {
		t.Fatal(err)
	}
	is := func(when string, want map[string]bool) {
		t.Helper()
		for path, there := range want {
			if _, err := os.Stat(path); (err == nil) != there {
				t.Errorf("%s: %s is there: %t, want %t", when, path, err == nil, there)
			}
		}
	}
	quiet := func(string) {}
	began, _, err := saysOf(RestoreMarker(&b))
	if err != nil || began.Restore != "this" || began.From != "here" {
		t.Fatalf("the mark says %+v (%v), want this restore and its backup", began, err)
	}
	if err = endRestoreHere(t.Context(), &b, nil, RestoreOptions{From: "there", Progress: quiet}, began); !errors.Is(err, ErrClusterHolds) || !strings.Contains(err.Error(), "of here,") {
		t.Errorf("a restore of another backup: %v, want ErrClusterHolds with the backup it was", err)
	}
	is("for another backup", map[string]bool{streams: true, snapshot: true, RestoreMarker(&b): true, RestoredNote(&b): false})
	if err = letGo(&b, began); err != nil {
		t.Fatal(err)
	}
	is("once it is over", map[string]bool{streams: false, snapshot: false, b.Store.Path: true, RestoreMarker(&b): false, RestoredNote(&b): true})
	if note, _, err := saysOf(RestoredNote(&b)); err != nil || note.Restore != "this" || note.From != "here" {
		t.Errorf("its note says %+v (%v), want this restore", note, err)
	}
}

// heldBy is a cluster whose other servers hold everything once held is closed, or never, with err.
type heldBy struct {
	js    natsjs.JetStream
	asked chan string
	held  chan struct{}
	err   error
}

func (h heldBy) JetStream() natsjs.JetStream { return h.js }
func (h heldBy) Close()                      {}

func (h heldBy) HeldElsewhere(_ context.Context, self string, others int, stood shortcopy.Stood, say func(string)) error {
	say("CREWLET_A on node-2")
	h.asked <- fmt.Sprintf("%s and %d others, %v", self, others, stood.Ends)
	<-h.held
	return h.err
}

// A SERVER LETS GO OF ITS STREAMS ONLY ONCE EVERY OTHER ONE HOLDS THEM: another may have been emptied a moment ago, and these are the only copies
// then. It asks by how they stood as the restore ended, keeps all of it while it waits, says for what, and for good where they never do.
//
// Mutations: let go without asking; let go of what the others don't hold; ask about one server less.
func TestAServerKeepsItsStreamsUntilTheOthersHoldThem(t *testing.T) {
	t.Parallel()
	for name, never := range map[string]error{"they get them": nil, "they never do": errors.New("node-2 is gone")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Node.ID = "node-0"
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			b.Stream.StoreDir = brokertest.TempDir(t)
			b.Stream.Cluster = config.StreamCluster{Name: "acme", Host: "127.0.0.1", Port: 6222, Peers: []string{"nats://127.0.0.2:6222", "nats://127.0.0.3:6222"}}
			stream := filepath.Join(b.Stream.StoreDir, "jetstream", "$G", "streams", "CREWLET_A")
			if err := os.MkdirAll(stream, 0o700); err != nil {
				t.Fatal(err)
			}
			this, conn := uuid.New(), restoreTalk(t)()
			js, err := jsapi.Account().Client(conn)
			if err != nil {
				t.Fatal(err)
			}
			fleet, err := kv.OpenFleet(t.Context(), js, coordinationStoresOf(&b).fleet)
			if err != nil {
				t.Fatal(err)
			}
			if err = fleet.SetRestoreOver(t.Context(), coord.RestoreOver{Restore: this, At: time.Now(), Streams: map[string]uint64{"CREWLET_A": 7}}); err != nil {
				t.Fatal(err)
			}
			mark := restoreSays{Restore: this.String(), From: onAnotherServer}
			if err = writeMarker(&b, mark.From, mark.Restore); err != nil {
				t.Fatal(err)
			}
			is := func(when string, holds, marked bool) {
				t.Helper()
				if _, err := os.Stat(stream); (err == nil) != holds {
					t.Errorf("%s: it has its stream: %t, want %t", when, err == nil, holds)
				}
				if _, err := os.Stat(RestoreMarker(&b)); (err == nil) != marked {
					t.Errorf("%s: it has its mark: %t, want %t", when, err == nil, marked)
				}
			}
			others := heldBy{js: js, asked: make(chan string, 1), held: make(chan struct{}), err: never}
			var said []string
			ended := make(chan error, 1)
			go func() {
				ended <- endHere(t.Context(), &b, others, mark, func(line string) { said = append(said, line) })
			}()
			select {
			case asked := <-others.asked:
				if asked != "node-0 and 2 others, map[CREWLET_A:7]" {
					t.Errorf("it asks as %q", asked)
				}
				is("while the others don't hold it", true, true)
			case err := <-ended:
				t.Fatalf("it ends without asking the others (%v)", err)
			}
			close(others.held)
			err = <-ended
			if !errors.Is(err, never) || (never != nil) != errors.Is(err, ErrRestoreIncomplete) {
				t.Errorf("it ends with %v, want %v", err, never)
			}
			if !strings.Contains(strings.Join(said, "\n"), "CREWLET_A on node-2") {
				t.Errorf("it doesn't say what it waits for: %q", said)
			}
			is("at the end", never != nil, never != nil)
		})
	}
}

// THOSE THAT DON'T HEAR THE END ARE NAMED, and hold nothing up: one that is gone, one that was started again.
//
// Mutation: name nobody.
func TestTheSilentAreNamed(t *testing.T) {
	t.Parallel()
	dial := restoreTalk(t)
	heard := serverWaits(t, dial, restoreServer{Node: "node-1", Copies: 3, Restore: "this"})
	serverWaits(t, dial, restoreServer{Node: "node-2", Copies: 3, Began: "this"})
	r := &restoreCluster{others: 3, self: "node-0", copies: 3, id: "this", there: []string{"node-1", "node-2", "node-3"}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*restoreAskEvery) // It asks as often for those that never say so.
	defer cancel()
	if silent := r.tell(ctx, dial()); !slices.Equal(silent, []string{"node-2", "node-3"}) {
		t.Errorf("it names %q, want the two that didn't hear", silent)
	}
	<-heard.ended
}

// A SERVER WITH A DATABASE OF ITS OWN SERVES NO RESTORE: it would ask the others for what their logs never had. It says which files, and
// leaves no mark.
//
// Mutation: serve all the same.
func TestAServerWithADatabaseServesNoRestore(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.StoreDir = brokertest.TempDir(t)
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Host: "127.0.0.1", Port: 6222, Peers: []string{"nats://127.0.0.2:6222"}}
	if err := os.WriteFile(b.Store.Path, []byte("a company"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := ServeRestore(ctx, &b, func(line string) {
		t.Errorf("it says %q", line)
		cancel()
	})
	if !errors.Is(err, ErrNotEmpty) || !strings.Contains(err.Error(), b.Store.Path) {
		t.Errorf("it ends with %v, want ErrNotEmpty and the file", err)
	}
	if _, err := os.Stat(RestoreMarker(&b)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it has a mark (%v)", err)
	}
}

// WHOEVER RAN A RESTORE THAT ENDED READS WHAT TO DO NOW, once: the end over a lost server says itself where to serve again.
//
// Mutations: say nothing of the others; say it twice; lose the error.
func TestARestoreThatEndsSaysWhatToDoNow(t *testing.T) {
	t.Parallel()
	for is, others := range map[error]int{fmt.Errorf("%w: node-2 went away", ErrRestoreServer): 0, context.DeadlineExceeded: 1} {
		said := andNow(is)
		if n := strings.Count(said.Error(), "`crewlet restore -serve`"); !errors.Is(said, is) || n != others ||
			!strings.HasSuffix(said.Error(), "the same command with -force here: every server starts empty for that, and the backup is untouched") {
			t.Errorf("%v: %q sends to the others %d times, want %d, and says what to run here", is, said, n, others)
		}
	}
}
