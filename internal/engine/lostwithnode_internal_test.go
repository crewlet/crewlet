package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE ANSWER OF AN EVICTION SAYS WHAT GOES WITH THE NODE ON EACH LOG, read before any of them takes the record: from then on the verb
// drops it without a question. A log where that couldn't be read in time says so, and is evicted from all the same. A readmission gives
// nothing up of the kind.
//
// Mutations: read it after the record; leave the unread log out; say it of another log; refuse the eviction for it.
func TestAnEvictionsAnswerSaysWhatTheLogsLostAndGoesWithTheNode(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	quietHeartbeat(e.core.Load().log)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	tracker, pages := running.domain.Name(), "pages"
	ends := func() uint64 {
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stats.LastSeq
	}
	gate, asked := e.NodeGate(), 0
	was, goes := ends(), []statelog.GoesToo{{LostRecord: statelog.LostRecord{Held: statelog.HeldRecord{Seq: 7}}}}
	then := &statelog.ReanchorThen{Stream: running.spec.Name, Asks: e.id, Evicts: []string{"node-x"}}
	gate.goesWith = func(_ context.Context, node string) map[string]goesWithNode {
		if asked++; node != "node-x" || ends() != was {
			t.Errorf("asked about %s with the log's end at %d, want node-x and %d, before its eviction", node, ends(), was)
		}
		return map[string]goesWithNode{tracker: {Lost: goes, Then: then}, pages: {Unread: errors.New("out of time")}}
	}
	check, err := gate.CheckEviction(t.Context(), "node-x", false)
	if err != nil || ends() != was || asked != 1 {
		t.Fatalf("the check = %+v (%v), asked %d times with the log's end at %d, want one question and nothing written past %d", check, err, asked, ends(), was)
	}
	res, err := gate.Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() || asked != 2 {
		t.Fatalf("the eviction = %+v (%v), asked %d times, want every log to hold it and one question more", res, err, asked)
	}
	for i, d := range res.Domains {
		if was := check.Domains[i]; was.Domain != d.Domain || !reflect.DeepEqual(was.Lost, d.Lost) || was.LostUnread != d.LostUnread || was.Then != d.Then {
			t.Errorf("before it %+v is said of it, and by its answer %+v", was, d)
		}
		if (d.Then == then) != (d.Domain == tracker) {
			t.Errorf("on %s a re-anchor gives up %+v then, want that of %s alone", d.Domain, d.Then, tracker)
		}
		if (len(d.Lost) == 1 && d.Lost[0].Held.Seq == 7) != (d.Domain == tracker) || d.LostUnread != (d.Domain == pages) {
			t.Errorf("on %s it gives up %+v (unread: %v), want record 7 of %s alone and %s unread", d.Domain, d.Lost, d.LostUnread, tracker, pages)
		}
	}
	back, err := gate.Readmit(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator})
	if err != nil || !back.Complete() || asked != 2 {
		t.Fatalf("the readmission = %+v (%v), asked %d times, want every log to hold it and no question", back, err, asked)
	}
	for _, d := range back.Domains {
		if len(d.Lost) > 0 || d.LostUnread || d.Then != nil {
			t.Errorf("the readmission gives up %+v on %s (unread: %v), want nothing", d.Lost, d.Domain, d.LostUnread)
		}
	}
}

// wentOnOver has node have opened running's next generation over rows up to held, which the log lost. THIS NODE DOESN'T FOLLOW, since its
// rows lack that as well.
func wentOnOver(t *testing.T, running *runningLog, node string) (held statelog.HeldRecord) {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	from := running.runner.Committed().Generation
	held = statelog.HeldRecord{StreamCreatedAt: stats.CreatedAt, Generation: from, Seq: stats.LastSeq + 3, StoredAt: time.Now().UTC().Add(-time.Hour)}
	record, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: from + 1, Case: statelog.ReanchorRestored, By: "ops-1", Writer: node, At: time.Now().UTC(),
		Rows: []statelog.ReanchoredRows{{Opened: from + 1, From: from, Restored: true, Held: held, Lacked: stats.LastSeq + 1}},
		Inputs: statelog.ReanchorInputs{Stream: running.spec.Name, StreamCreatedAt: stats.CreatedAt, KeyedTo: stats.CreatedAt,
			Generation: from, Through: []uint32{from}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+record.Subject.String(), record.OpID, nil,
		running.signer.Seal(record.Payload)); err != nil {
		t.Fatal(err)
	}
	return held
}

// WHAT A GENERATION WAS OPENED OVER AND THE LOG LOST GOES WITH WHO OPENED IT, on that log alone: its rows had read past the end of a
// restored log, and these never did. Nothing of it goes with another node. IT IS SAID ALSO WHERE THE TIME RUNS OUT on what a re-anchor gives up
// afterwards, which is then said as not counted.
//
// Mutations: build the gate without it; say it of every node; say it of every log; take a log as unread once the time is up;
// leave the re-anchor uncounted with time for it.
func TestWhatOnlyItsOpenerHadReadGoesWithIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	mustEvict(t, e, "a tracker write", "op-1", "node-x")
	running := s.Domain(worklet.Domain{}.Name())
	waitApplied(t, running)
	held := wentOnOver(t, running, "node-b")
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {Generation: held.Generation + 1, Seq: held.Seq - 2,
			AppliedThrough: held.Seq - 2, StreamCreatedAt: held.StreamCreatedAt}}}); err != nil {
		t.Fatal(err)
	}
	for node, goes := range map[string]bool{"node-b": true, "node-c": false} {
		for domain, on := range e.NodeGate().goesWith(t.Context(), node) {
			goes := goes && domain == running.domain.Name()
			if on.Unread != nil || goes != (len(on.Lost) == 1 && on.Lost[0].Held.Seq == held.Seq) || !goes && len(on.Lost) > 0 {
				t.Errorf("with %s goes %+v of %s (%v), want record %d: %v", node, on.Lost, domain, on.Unread, held.Seq, goes)
			}
			// This node follows no generation of node-b's, so it waits for its eviction to go on with its own.
			if waits := on.Then != nil; waits != goes || waits && (on.Then.Asks != e.id || !slices.Equal(on.Then.Evicts, []string{"node-b"}) ||
				len(on.Then.Void.Lost) > 0 || on.Then.Void.Uncounted) {
				t.Errorf("once %s is evicted a re-anchor here gives up %+v of %s, want something counted where it waits for that, apart from what goes with the node: %v",
					node, on.Then, domain, goes)
			}
		}
	}
	over, cancel := context.WithCancel(t.Context())
	defer cancel()
	late := e.goesWithOn(over, running, "node-b", time.Now().Add(time.Minute),
		func(ctx context.Context, on *runningLog, enc statelog.GenerationEncoder, nodes []string) statelog.VoidedBy {
			cancel()
			return e.onceEvicted(ctx, on, enc, nodes)
		})
	if late.Unread != nil || len(late.Lost) != 1 || late.Lost[0].Held.Seq != held.Seq || late.Then == nil || !late.Then.Void.Uncounted {
		t.Errorf("with the time up as it counts the re-anchor it says %+v, want record %d, and the re-anchor as not counted", late, held.Seq)
	}
}

// AN EVICTION THAT ASKS FIRST GIVES NOTHING UP ON THAT LOG until it's written there, and then says it all: node-b alone applied what the log
// lost from between two records, where this node waits. What else goes with it is TOLD HERE, since a log that a peer re-anchored past this
// node asks about no record. The other logs take the eviction both times and lost nothing.
//
// Mutations: say what goes of a log that refused; leave it out where this node waits at a record; ask once more over a record that was named.
func TestAnEvictionThatAsksFirstGivesUpOnlyWhatItTakes(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	mustEvict(t, e, "a tracker write", "op-1", "node-x")
	running, at, last := loseRecords(t, e, q, 2)
	if comes := haveWhatIsLost(t, s, running, at, last, "node-b"); !comes() {
		t.Fatalf("no snapshot is to bring the records %d through %d, which node-b has applied", at.Seq+1, last-1)
	}
	gate, held := e.NodeGate(), statelog.HeldRecord{Seq: last + 3}
	gate.lostWith = func(context.Context, string) (map[string][]statelog.GoesToo, map[string]error) {
		return map[string][]statelog.GoesToo{running.domain.Name(): {{LostRecord: statelog.LostRecord{Held: held}}}}, nil
	}
	req := GateRequest{Node: "node-b", OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator}
	evict := func() (on DomainGate) {
		t.Helper()
		res, err := gate.Evict(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range res.Domains {
			if d.Stream == running.spec.Name {
				on = d
			} else if !d.done() || len(d.Lost) > 0 || d.LostUnread {
				t.Errorf("on %s it ended as %q, %v, and gives up %+v (unread: %v), want it written and nothing", d.Domain, d.Outcome, d.Err, d.Lost, d.LostUnread)
			}
		}
		return on
	}
	d := evict()
	refused, asks := errors.AsType[*statelog.Unavailable](d.Err)
	if !asks || refused.Reason != statelog.ReasonNameRecord || len(refused.Name) != 1 || refused.Name[0].Seq != at.Seq+1 {
		t.Fatalf("the eviction ended as %q, %v, want it to ask for %d", d.Outcome, d.Err, at.Seq+1)
	}
	if len(d.Lost) > 0 || d.LostUnread || d.GivesUp != nil {
		t.Errorf("a log that refused the eviction gives up %+v and %v (unread: %v), want nothing", d.Lost, d.GivesUp, d.LostUnread)
	}
	req.Past = refused.Name
	if d = evict(); d.Outcome != statelog.OutcomePending || d.StandsAt == nil || d.StandsAt.At.Seq != at.Seq+1 {
		t.Errorf("with the record named it ended as %q at %+v, %v, want it pending, and this node waiting at %d", d.Outcome, d.StandsAt, d.Err, at.Seq+1)
	}
	if len(d.Lost) != 1 || d.Lost[0].Held.Seq != held.Seq || d.LostUnread {
		t.Errorf("once written it gives up %+v (unread: %v), want what goes with node-b, up to %d", d.Lost, d.LostUnread, held.Seq)
	}
}

// WHAT COULDN'T BE READ IN TIME IS SAID OF EACH LOG, and of none that it lost nothing.
//
// Mutation: take a log that can't be read for one that lost nothing.
func TestWhatGoesWithANodeIsUnreadWhereTheTimeIsUp(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	goes := e.lostWithNode(over, "node-x")
	for _, running := range e.core.Load().log.running() {
		if name := running.domain.Name(); (goes[name].Unread != nil) != running.domain.ClaimsIdentity() || len(goes[name].Lost) > 0 {
			t.Errorf("of %s, with no time left, it says %+v, want that it couldn't be read, on a log that takes evictions alone", name, goes[name])
		}
	}
	// The check says that not all was read, and refuses nothing for it. It takes less than a client waits for it.
	gate := e.NodeGate()
	gate.goesWith = func(context.Context, string) map[string]goesWithNode { return goes }
	if check, err := gate.CheckEviction(t.Context(), "node-x", false); err != nil || check.AllRead || len(check.Domains) == 0 || !check.Domains[0].LostUnread {
		t.Errorf("the check over it = %+v (%v), want every log unread", check, err)
	}
}

// A CHECK IS JUDGED AS THE EVICTION IS, and says that all was read only where it was: the node's own report as well as each log.
//
// Mutations: check a node that runs; say that all was read of one with no report, of one whose row can't be read, or beside a log that can't be.
func TestWhatAnEvictionComesToIsJudgedAsTheEviction(t *testing.T) {
	t.Parallel()
	reported, seen, unseen := time.Now(), statelog.NodeSeen{}, error(nil)
	var unread, lost error
	gate := &NodeGate{logs: []gateLog{{domain: "tracker", stream: "T"}},
		goesWith: func(context.Context, string) map[string]goesWithNode {
			return map[string]goesWithNode{"tracker": {Unread: lost}}
		},
		seen: func(context.Context, string) (statelog.NodeSeen, error) { return seen, unseen },
		readPast: func(context.Context, string) (map[string]statelog.HeldRecord, time.Time, error) {
			return nil, reported, unread
		}}
	all := func(force bool) (bool, error) {
		t.Helper()
		found, err := gate.CheckEviction(t.Context(), "node-x", force)
		if err == nil && (len(found.Domains) != 1 || found.Domains[0].Domain != "tracker") {
			t.Errorf("the check names %+v, want each log", found.Domains)
		}
		return found.AllRead, err
	}
	if read, err := all(false); !read || err != nil {
		t.Errorf("with all of it read it says so: %v (%v)", read, err)
	}
	reported = time.Time{}
	if read, err := all(false); read || err != nil {
		t.Errorf("of a node with no report it says that all was read: %v (%v)", read, err)
	}
	reported, unread = time.Now(), errors.New("no answer")
	if read, err := all(false); read || err != nil {
		t.Errorf("of a row that can't be read it says that all was read: %v (%v)", read, err)
	}
	unread, lost = nil, errors.New("no answer")
	if read, err := all(false); read || err != nil {
		t.Errorf("of a log that can't be read it says that all was read: %v (%v)", read, err)
	}
	seen, lost = statelog.NodeSeen{Live: true}, nil
	var refused *statelog.EvictionRefusal
	if _, err := all(false); !errors.As(err, &refused) {
		t.Errorf("of a node that runs the check ends with %v, want the eviction's refusal", err)
	}
	if _, err := all(true); err != nil {
		t.Errorf("forced it ends with %v", err)
	}
	seen, unseen = statelog.NodeSeen{}, errors.New("coordination is gone")
	var unjudged *GateUnjudged
	if _, err := all(false); !errors.As(err, &unjudged) {
		t.Errorf("where nobody can tell whether it runs the check ends with %v, want that", err)
	}
	if _, err := gate.CheckEviction(t.Context(), "node x", true); !errors.Is(err, ErrInvalidGate) {
		t.Errorf("of a node id that none could run under it ends with %v", err)
	}
}
