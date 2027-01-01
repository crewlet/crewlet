package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// probe is a log of stored instants, less what is gone, and counts what was asked of it.
// searched, when set, is what its search looks through in place of stored: a leader just
// replaced.
type probe struct {
	stored   map[uint64]time.Time
	searched map[uint64]time.Time
	gone     map[uint64]bool
	fail     error
	asked    int
}

func (p *probe) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	p.asked++
	if p.fail != nil || p.gone[seq] {
		return "", nil, time.Time{}, false, p.fail
	}
	stored, held := p.stored[seq]
	return "", nil, stored, held, nil
}

func (p *probe) Since(_ context.Context, at time.Time) (uint64, time.Time, bool, error) {
	p.asked++
	if p.fail != nil {
		return 0, time.Time{}, false, p.fail
	}
	in := p.stored
	if p.searched != nil {
		in = p.searched
	}
	var oldest uint64
	for seq, stored := range in {
		if !p.gone[seq] && !stored.Before(at) && (oldest == 0 || seq < oldest) { //fixedwait:stated the instants the test stored its records at
			oldest = seq
		}
	}
	return oldest, in[oldest], oldest > 0, nil
}

// THE TRIM NEVER PASSES A RECORD INSIDE THE WINDOW: `min_age` is a floor on trimming, so
// every record younger than it, one exactly that old included, is at or above the answer.
// A gap says nothing of an age: on a log that keeps one record a subject it is where one
// was replaced, among the young as well as the old. An empty log has nothing to keep, and
// must not block a fresh company's trim. ON A STRICT LOG a gap is a loss, and only one
// that reaches the answer can hide a younger record: any other blocks nothing.
//
// Mutations: bisect by sequence with a gap read as old, and young records go; stop at a
// gap, and a trimmed log never trims again; answer the first record, and nothing goes;
// ask a compacted log for the record before its answer, and it never trims again.
func TestTheAgeFloorIsTheFirstRecordInsideTheWindow(t *testing.T) {
	t.Parallel()
	base := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	stored := map[uint64]time.Time{}
	for seq := uint64(1); seq <= 100; seq++ {
		stored[seq] = base.Add(time.Duration(seq) * time.Minute)
	}
	gaps := func(spans ...[2]uint64) map[uint64]bool {
		gone := map[uint64]bool{}
		for _, span := range spans {
			for seq := span[0]; seq <= span[1]; seq++ {
				gone[seq] = true
			}
		}
		return gone
	}
	for name, c := range map[string]struct {
		gone map[uint64]bool
		// cutoff is the minute the window begins at, which that record was stored at.
		cutoff int
		want   uint64
		// lost is that a strict log's answer is no floor.
		lost bool
	}{
		"a whole log":                        {cutoff: 50, want: 50},
		"a gap among the old":                {gone: gaps([2]uint64{20, 40}), cutoff: 50, want: 50},
		"a gap among the young":              {gone: gaps([2]uint64{40, 90}), cutoff: 30, want: 30},
		"a gap across the cutoff":            {gone: gaps([2]uint64{40, 60}), cutoff: 50, want: 61, lost: true},
		"a gap up to the cutoff":             {gone: gaps([2]uint64{40, 49}), cutoff: 50, want: 50, lost: true},
		"a gap from the first on":            {gone: gaps([2]uint64{1, 60}), cutoff: 50, want: 61, lost: true},
		"replaced throughout":                {gone: gaps([2]uint64{3, 29}, [2]uint64{32, 70}, [2]uint64{75, 99}), cutoff: 30, want: 30, lost: true},
		"every record inside the window":     {cutoff: 0, want: 1},
		"every record older than the window": {cutoff: 200, want: 101},
	} {
		for _, replay := range statelog.ReplayProtocols {
			t.Run(name+"/"+string(replay), func(t *testing.T) {
				t.Parallel()
				p := &probe{stored: stored, gone: c.gone}
				stats := jetstream.LogStats{FirstSeq: 1, LastSeq: 100, Messages: 100 - uint64(len(c.gone))}
				got, err := firstSince(t.Context(), p, replay, stats, base.Add(time.Duration(c.cutoff)*time.Minute))
				if c.lost && replay == statelog.ReplayStrict {
					if err == nil || got != 0 {
						t.Errorf("the age term keeps from %d (%v), want an error over a gap that reaches it", got, err)
					}
				} else if err != nil || got != c.want {
					t.Errorf("the age term keeps from %d (%v), want %d", got, err, c.want)
				}
				if p.asked > 2 {
					t.Errorf("finding it took %d reads, want at most 2", p.asked)
				}
			})
		}
	}
	for name, stats := range map[string]jetstream.LogStats{
		"never written": {}, "purged of all it held": {FirstSeq: 101, LastSeq: 100},
	} {
		for _, replay := range statelog.ReplayProtocols {
			p := &probe{}
			if got, err := firstSince(t.Context(), p, replay, stats, base); err != nil || got != stats.LastSeq+1 || p.asked > 0 {
				t.Errorf("%s, %s: the age term keeps from %d (%v) after %d reads, want %d after none",
					name, replay, got, err, p.asked, stats.LastSeq+1)
			}
		}
	}
}

// AN AGE NOBODY COULD READ IS NO FLOOR: the trim deletes by the answer. A broker that does
// not answer is one case, another a leader the cluster has just replaced, whose "nothing
// so new" leaves out the newest records, one that holds nothing between the ends it names,
// and a strict log's two reads answered by two leaders, the first of which lost a record.
//
// Mutations: take "none" as it comes, and every record inside the window may go; take a log
// of no messages for an empty one, and so may what the other members hold of it; take the
// record before the answer for old because it is held, and so may that one.
func TestAnAgeThatWasNotReadIsNoFloor(t *testing.T) {
	t.Parallel()
	base := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	old := map[uint64]time.Time{1: base, 2: base.Add(time.Minute)}
	down := errors.New("the leader did not answer")
	for name, c := range map[string]struct {
		log    *probe
		is     error
		none   bool
		strict bool
	}{
		"a broker that does not answer":     {log: &probe{fail: down}, is: down},
		"a leader that lacks the log's end": {log: &probe{stored: old}},
		"a search behind the log's own end": {log: &probe{stored: map[uint64]time.Time{1: base, 2: base.Add(time.Minute), 3: base.Add(3 * time.Hour)}, searched: old}},
		"a leader that holds none of it":    {log: &probe{}, none: true},
		"a leader that lost a record, then another": {strict: true, log: &probe{
			stored:   map[uint64]time.Time{1: base, 2: base.Add(2 * time.Hour), 3: base.Add(3 * time.Hour)},
			searched: map[uint64]time.Time{1: base, 3: base.Add(3 * time.Hour)}}},
	} {
		stats := jetstream.LogStats{FirstSeq: 1, LastSeq: 3, Messages: 3}
		if c.none {
			stats.Messages = 0
		}
		for _, replay := range statelog.ReplayProtocols {
			if c.strict && replay != statelog.ReplayStrict {
				continue
			}
			if got, err := firstSince(t.Context(), c.log, replay, stats, base.Add(time.Hour)); err == nil || got != 0 || c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("%s, %s: the age term keeps from %d (%v), want an error", name, replay, got, err)
			}
		}
	}
}

// floorFleet is a retention loop over the memory coordination twin.
func floorFleet(t *testing.T) *retention {
	t.Helper()
	return onDutysClock(&retention{fleet: coordmem.NewFleet(), nodeID: "node-a"})
}

// fleetFloors is every registered domain's published floor, read as every
// reader in this package reads them: one key a domain.
func fleetFloors(ctx context.Context, fleet coord.Fleet) ([]coord.TrimFloor, error) {
	read := readFloorsOf(ctx, fleet, registeredNames())
	var out []coord.TrimFloor
	for _, name := range registeredNames() {
		if row, published, err := read.row(name); err == nil && published {
			out = append(out, row)
		}
	}
	return out, read.unread()
}

// tickRows is every registered domain's row as a tick reads them before it decides: a node's
// own trim runs once as it starts, so one may stand wherever a case ticks by hand.
func tickRows(t *testing.T, fleet coord.Fleet) map[string]coord.TrimFloor {
	t.Helper()
	floors, err := fleetFloors(t.Context(), fleet)
	if err != nil {
		t.Fatalf("floors: %v", err)
	}
	rows := map[string]coord.TrimFloor{}
	for _, f := range floors {
		rows[f.Domain] = f
	}
	return rows
}

// TestABlockedTrimsClockSurvivesTheDutyMovingBetweenNodes is why
// `blocked_since` is published rather than held in memory: the trim is a fleet
// singleton on a lease, and a clock the holder kept would reset on every
// handover, so `trim_blocked` would never fire on a fleet whose lease flaps.
func TestABlockedTrimsClockSurvivesTheDutyMovingBetweenNodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := floorFleet(t)
	blocked := statelog.TrimDecision{
		BlockedBy: statelog.TermBackupFloor,
		Terms:     []statelog.Term{{Name: statelog.TermBackupFloor}},
	}
	first := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)

	if err := r.publish(ctx, worklet.Domain{}, 1, blocked, statelog.LogEnds{}, logMade, trimEdge{}, fleetInputs{
		at: first, previous: map[string]coord.TrimFloor{},
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	published, err := fleetFloors(ctx, r.fleet)
	if err != nil || len(published) != 1 {
		t.Fatalf("floors = %v (err %v)", published, err)
	}
	if !published[0].BlockedSince.Equal(first) {
		t.Fatalf("blocked_since = %s, want %s", published[0].BlockedSince, first)
	}
	if !published[0].RemovedFrom.Equal(logMade) {
		t.Fatalf("a tick that removed nothing names the stream created at %s, want %s",
			published[0].RemovedFrom, logMade)
	}

	// THE DUTY MOVES to another node three hours later.
	later := first.Add(3 * time.Hour)
	peer := onDutysClock(&retention{fleet: r.fleet, nodeID: "node-b"})
	if err := peer.publish(ctx, worklet.Domain{}, 1, blocked, statelog.LogEnds{}, logMade, trimEdge{}, fleetInputs{
		at: later, previous: map[string]coord.TrimFloor{"tracker": published[0]},
	}); err != nil {
		t.Fatalf("publish from the new holder: %v", err)
	}
	published, err = fleetFloors(ctx, peer.fleet)
	if err != nil || len(published) != 1 {
		t.Fatalf("floors = %v (err %v)", published, err)
	}
	if !published[0].BlockedSince.Equal(first) {
		t.Fatalf("blocked_since = %s after the duty moved, want the original %s "+
			"— a clock that restarts on a handover never reaches the "+
			"window trim_blocked fires at", published[0].BlockedSince, first)
	}
	if published[0].By != "node-b" {
		t.Fatalf("the floor names %q as its writer, want node-b", published[0].By)
	}
}

// A FLOOR OF A LOG DELETED SINCE IS NOT CARRIED ONTO THE NEW ONE, on either kind of log and
// at whatever generation the old one had reached: held to its number alone, a higher one
// stopped the new log's trim for good, and one level with it kept a floor of nothing here.
// Nor is how long the old one's trim was blocked.
//
// Mutation: carry the published row whatever stream it is of.
func TestATickCarriesNoFloorOfALogDeletedSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	blocked := statelog.TrimDecision{BlockedBy: statelog.TermBackupFloor,
		Terms: []statelog.Term{{Name: statelog.TermBackupFloor}}}
	for _, domain := range []statelog.Domain{worklet.Domain{}, usage.Domain{}} {
		for _, generation := range []uint32{1, 4} {
			r, name := floorFleet(t), domain.Name()
			old := coord.TrimFloor{Domain: name, Generation: generation, Floor: 900, TrimTo: 900, Removed: 900,
				BlockedBy: string(statelog.TermBackupFloor), BlockedSince: now.Add(-time.Hour), RemovedFrom: logMade.Add(-time.Hour)}
			if err := r.publish(t.Context(), domain, 1, blocked, statelog.LogEnds{First: 5, Last: 2_000}, logMade, trimEdge{},
				fleetInputs{at: now, previous: map[string]coord.TrimFloor{name: old}}); err != nil {
				t.Errorf("%s, over a floor at %d of the log deleted since: %v", name, generation, err)
				continue
			}
			row, found, err := r.fleet.Floor(t.Context(), name)
			if err != nil || !found || row.Generation != 1 || row.Floor != 5 || row.Removed != 0 ||
				!row.BlockedSince.Equal(now) || !row.RemovedFrom.Equal(logMade) {
				t.Errorf("%s, over a floor at %d of the log deleted since, publishes %+v (%v), want the new log's own at 1",
					name, generation, row, err)
			}
		}
	}
}

// A BLOCKED TRIM IS SAID WHEN IT STARTS, WHEN ITS TERM CHANGES AND WHEN IT
// ENDS — not on the ticks between, nor again by a holder that took the duty
// over mid-block: a healthy fleet lives in a block for weeks (a deployment
// awaiting its first backup, a log nobody writes to). Every line is a WARN, so
// a filter that shows a block's start shows its end, even one that started on
// an unreadable term and ended on one that permitted nothing yet.
func TestABlockedTrimIsSaidWhenItStartsChangesAndEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := floorFleet(t)
	r.logger = logger
	lines := func() []map[string]any {
		var out []map[string]any
		for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil &&
				strings.HasPrefix(line["msg"].(string), "retention_trim_") {
				out = append(out, line)
			}
		}
		return out
	}
	tick := func(r *retention, at time.Time, decision statelog.TrimDecision) {
		t.Helper()
		published, err := fleetFloors(ctx, r.fleet)
		if err != nil {
			t.Fatalf("floors: %v", err)
		}
		previous := map[string]coord.TrimFloor{}
		for _, f := range published {
			previous[f.Domain] = f
		}
		if err := r.publish(ctx, worklet.Domain{}, 1, decision, statelog.LogEnds{First: 1}, logMade, trimEdge{}, fleetInputs{
			at: at, previous: previous}); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	noBackup := statelog.TrimDecision{BlockedBy: statelog.TermBackupFloor,
		Detail: "no backup has been recorded",
		Terms:  []statelog.Term{{Name: statelog.TermBackupFloor}}}
	joining := statelog.TrimDecision{BlockedBy: statelog.TermApplied,
		Detail: "this term permits removing nothing yet",
		Terms: []statelog.Term{{Name: statelog.TermBackupFloor, Seq: 900, Known: true},
			{Name: statelog.TermApplied, Known: true}}}
	advancing := statelog.TrimDecision{To: 900,
		Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: 900, Known: true}}}
	t0 := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)

	// THE BLOCK STARTS, on a term nobody could read: one WARN.
	tick(r, t0, noBackup)
	// FOUR MORE TICKS OF IT say nothing.
	for i := 1; i <= 4; i++ {
		tick(r, t0.Add(time.Duration(i)*statelog.TrimInterval), noBackup)
	}
	// AND NEITHER DOES A HOLDER THAT TOOK THE DUTY OVER MID-BLOCK.
	peer := onDutysClock(&retention{fleet: r.fleet, nodeID: "node-b", logger: logger})
	tick(peer, t0.Add(5*statelog.TrimInterval), noBackup)
	got := lines()
	if len(got) != 1 || got[0]["msg"] != "retention_trim_blocked" ||
		got[0]["level"] != "WARN" || got[0]["term"] != string(statelog.TermBackupFloor) {
		t.Fatalf("six ticks of one block, across a handover, wrote %v; want the "+
			"one WARN that started it", got)
	}

	// THE TERM CHANGES (a backup landed; a node joining at zero holds it
	// now): said once, naming the term before, on the unrestarted clock.
	tick(peer, t0.Add(6*statelog.TrimInterval), joining)
	tick(peer, t0.Add(7*statelog.TrimInterval), joining)
	got = lines()
	if len(got) != 2 {
		t.Fatalf("a change of term wrote %d line(s) in all, want two: %v", len(got), got)
	}
	changed := got[1]
	if changed["msg"] != "retention_trim_blocked" || changed["level"] != "WARN" ||
		changed["term"] != string(statelog.TermApplied) ||
		changed["was"] != string(statelog.TermBackupFloor) ||
		changed["blocked_since"] != t0.Format(time.RFC3339) {
		t.Errorf("the change of term reads %v; want a WARN naming both terms and "+
			"the block's first instant", changed)
	}

	// IT ENDS: once, at the level it started at, with how long it lasted.
	tick(peer, t0.Add(8*statelog.TrimInterval), advancing)
	tick(peer, t0.Add(9*statelog.TrimInterval), advancing)
	got = lines()
	if len(got) != 3 {
		t.Fatalf("the end of the block wrote %d line(s) in all, want three: %v", len(got), got)
	}
	ended := got[2]
	if ended["msg"] != "retention_trim_unblocked" || ended["level"] != "WARN" ||
		ended["was"] != string(statelog.TermApplied) ||
		ended["for"] != (8*statelog.TrimInterval).String() {
		t.Errorf("the end of the block reads %v; want a WARN naming the last term "+
			"and its two hours", ended)
	}
}

// TestATrimThatAdvancesClearsItsBlockedClock is the other half: a stale
// instant left on an advancing domain ages into an alarm on a healthy fleet.
func TestATrimThatAdvancesClearsItsBlockedClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := floorFleet(t)
	first := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	was := coord.TrimFloor{
		Domain: "tracker", BlockedBy: string(statelog.TermBackupFloor),
		BlockedSince: first,
	}
	advancing := statelog.TrimDecision{
		To:    900,
		Terms: []statelog.Term{{Name: statelog.TermBackupFloor, Seq: 900, Known: true}},
	}
	if err := r.publish(ctx, worklet.Domain{}, 1, advancing, statelog.LogEnds{}, logMade, trimEdge{}, fleetInputs{
		at: first.Add(time.Hour), previous: map[string]coord.TrimFloor{"tracker": was},
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	published, _ := fleetFloors(ctx, r.fleet)
	if len(published) != 1 || published[0].Blocked() {
		t.Fatalf("an advancing trim published %+v", published)
	}
	if !published[0].BlockedSince.IsZero() {
		t.Fatalf("blocked_since = %s on an advancing trim — a stale instant here "+
			"ages into an alarm on a healthy fleet", published[0].BlockedSince)
	}
}

// TestATrimThatAdvancedAndBlockedAgainStartsANewClock: after an unblocked tick
// a block is new, and a clock carried from an older one reports a minute's
// block as a day's. There is no "blocked further along" case: [statelog.Trim]
// reports Blocked exactly when TrimTo is 0, so that state does not exist.
func TestATrimThatAdvancedAndBlockedAgainStartsANewClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := floorFleet(t)
	first := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	// The previous tick ADVANCED: no blocking term, no instant.
	was := coord.TrimFloor{Domain: "tracker", TrimTo: 100}
	now := first.Add(6 * time.Hour)

	if err := r.publish(ctx, worklet.Domain{}, 1, statelog.TrimDecision{
		BlockedBy: statelog.TermApplied,
		Terms:     []statelog.Term{{Name: statelog.TermApplied}},
	}, statelog.LogEnds{}, logMade, trimEdge{}, fleetInputs{at: now, previous: map[string]coord.TrimFloor{"tracker": was}}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	published, _ := fleetFloors(ctx, r.fleet)
	if len(published) != 1 || !published[0].BlockedSince.Equal(now) {
		t.Fatalf("blocked_since = %v after a trim that had been advancing "+
			"blocked, want %s", published, now)
	}
}

// TestABlockedTrimsClockSurvivesTheTermChangingUnderIt: a fleet whose blocking
// term rotates while the trim goes nowhere has been blocked throughout; a clock
// restarted on each rotation hides the longest outages.
func TestABlockedTrimsClockSurvivesTheTermChangingUnderIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := floorFleet(t)
	first := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	was := coord.TrimFloor{
		Domain: "tracker", BlockedBy: string(statelog.TermBackupFloor),
		BlockedSince: first,
	}
	if err := r.publish(ctx, worklet.Domain{}, 1, statelog.TrimDecision{
		BlockedBy: statelog.TermApplied,
		Terms:     []statelog.Term{{Name: statelog.TermApplied}},
	}, statelog.LogEnds{}, logMade, trimEdge{}, fleetInputs{
		at: first.Add(9 * time.Hour), previous: map[string]coord.TrimFloor{"tracker": was},
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	published, _ := fleetFloors(ctx, r.fleet)
	if len(published) != 1 || !published[0].BlockedSince.Equal(first) {
		t.Fatalf("blocked_since = %v after the blocking term changed, want the "+
			"original %s", published, first)
	}
	if published[0].BlockedBy != string(statelog.TermApplied) {
		t.Fatalf("the floor names %q as its blocking term, want the current one",
			published[0].BlockedBy)
	}
}

// TestTheFloorNeverMovesDownWithinAGeneration: the published floor bounds what
// is gone, not one tick's conclusion. A conclusion falls on a blocked tick or
// when the lowest counted node is below the log, yet what an earlier tick
// licensed is gone all the same; a floor that followed it down would clear
// exactly the node the write fence exists to refuse.
func TestTheFloorNeverMovesDownWithinAGeneration(t *testing.T) {
	t.Parallel()
	at := func(gen uint32, floor uint64) coord.TrimFloor {
		return coord.TrimFloor{Domain: "tracker", Generation: gen, Floor: floor}
	}
	for name, tc := range map[string]struct {
		previous  coord.TrimFloor
		had       bool
		eachOwn   bool
		to, first uint64
		last      uint64
		want      uint64
		at        uint32
		refused   bool
	}{
		"the first tick there has ever been": {to: 900, first: 1, want: 900},
		"a blocked tick keeps what an earlier one licensed": {
			previous: at(1, 900), had: true, to: 0, first: 10, want: 900},
		"a conclusion the counted minimum dragged down": {
			previous: at(1, 900), had: true, to: 300, first: 10, want: 900},
		"an advancing tick raises it": {
			previous: at(1, 900), had: true, to: 1_200, first: 900, want: 1_200},
		"the stream has lost more than any tick licensed": {
			previous: at(1, 900), had: true, to: 0, first: 1_500, want: 1_500},
		"a floor from a previous generation is not carried": {
			previous: at(0, 900), had: true, to: 50, first: 40, want: 50},
		"a floor from a generation ahead refuses": {
			previous: at(2, 900), had: true, to: 50, first: 40, refused: true},
		"on a log each node re-anchors itself it is carried, at its generation": {
			previous: at(2, 900), had: true, eachOwn: true, to: 50, first: 40, want: 900, at: 2},
		"and raised there": {
			previous: at(2, 900), had: true, eachOwn: true, to: 1_200, first: 40, want: 1_200, at: 2},
		"there, one past the end of a log that came back shorter holds nobody, at its generation": {
			previous: at(2, 900), had: true, eachOwn: true, to: 50, first: 40, last: 60, want: 50, at: 2},
		"nor at this node's own": {
			previous: at(1, 900), had: true, eachOwn: true, to: 0, first: 1, last: 10, want: 1},
		"but a log purged empty begins one past its end": {
			previous: at(2, 900), had: true, eachOwn: true, to: 0, first: 40, last: 899, want: 900, at: 2},
		"a log that claims identity keeps its floor past an end one member reports": {
			previous: at(1, 900), had: true, to: 50, first: 40, last: 60, want: 900},
		"a floor from before a restore, past the end of the log restored at 60, holds nobody": {
			previous: at(0, 900), had: true, eachOwn: true, to: 50, first: 40, want: 50},
	} {
		t.Run(name, func(t *testing.T) {
			ends := statelog.LogEnds{First: tc.first, Last: tc.last}
			if ends.Last == 0 {
				ends.Last = 2_000
			}
			got, gen, err := nextFloor(tc.previous, tc.had, tc.eachOwn, 1, tc.to, ends)
			if (err != nil) != tc.refused {
				t.Fatalf("nextFloor = (%d, %v), want refused=%v", got, err, tc.refused)
			}
			if want := max(tc.at, 1); !tc.refused && gen != want {
				t.Fatalf("nextFloor publishes at generation %d, want %d", gen, want)
			}
			if !tc.refused && got != tc.want {
				t.Fatalf("nextFloor(previous %d, to %d, first %d) = %d, want %d",
					tc.previous.Floor, tc.to, tc.first, got, tc.want)
			}
		})
	}
}

// TestABlockedTickPublishesTheFloorAnEarlierTickLicensed is the same property
// through the register: after an advance and a block, the conclusion reads
// zero and the floor reads what the advance licensed.
func TestABlockedTickPublishesTheFloorAnEarlierTickLicensed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := floorFleet(t)
	now := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	if err := r.publish(ctx, worklet.Domain{}, 1, statelog.TrimDecision{
		To:    900,
		Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: 900, Known: true}},
	}, statelog.LogEnds{First: 1}, logMade, trimEdge{}, fleetInputs{at: now, previous: map[string]coord.TrimFloor{}}); err != nil {
		t.Fatalf("publish the advance: %v", err)
	}
	advanced, err := fleetFloors(ctx, r.fleet)
	if err != nil || len(advanced) != 1 {
		t.Fatalf("floors = %v (err %v)", advanced, err)
	}
	if err := r.publish(ctx, worklet.Domain{}, 1, statelog.TrimDecision{
		BlockedBy: statelog.TermApplied,
		Terms:     []statelog.Term{{Name: statelog.TermApplied, Known: true}},
	}, statelog.LogEnds{First: 1}, logMade, trimEdge{}, fleetInputs{
		at: now.Add(statelog.TrimInterval), previous: map[string]coord.TrimFloor{"tracker": advanced[0]},
	}); err != nil {
		t.Fatalf("publish the block: %v", err)
	}
	floors, err := fleetFloors(ctx, r.fleet)
	if err != nil || len(floors) != 1 {
		t.Fatalf("floors = %v (err %v)", floors, err)
	}
	if floors[0].TrimTo != 0 || floors[0].Floor != 900 {
		t.Fatalf("a blocked tick after an advance to 900 published trim_to %d and "+
			"floor %d, want 0 and 900 — records below 900 may be gone, and a floor "+
			"that says zero clears every node to publish over them",
			floors[0].TrimTo, floors[0].Floor)
	}
	if got, err := readFloorsOf(ctx, r.fleet, []string{"tracker"}).floor(worklet.Domain{}, 1, time.Time{}); err != nil || got != 900 {
		t.Fatalf("the fence reads a floor of %d (err %v) after the block, want 900",
			got, err)
	}
}

// fleetRegister is [coord.Fleet] under a name that does not collide with the
// interface's own Fleet method, so a wrapper can embed it.
type fleetRegister = coord.Fleet

// agedStream is the log [openAged] opens, and agedRecords how many [filled] writes there: of
// 60 KB each, so the log's files, a quarter of its ceiling at most, are three.
const (
	agedStream  = "CREWLET_AGED_LOG"
	agedRecords = 180
)

// openAged opens [agedStream] on a broker with its store in dir, and how to stop that.
func openAged(t *testing.T, dir string) (*jetstream.DomainLog, func()) {
	t.Helper()
	q, err := jetstream.Open(t.Context(), jetstream.Config{ServerName: "member", StoreDir: dir,
		StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("open the broker: %v", err)
	}
	stop := func() { _ = q.Stop(context.WithoutCancel(t.Context())) }
	t.Cleanup(stop)
	if err := q.EnsureDomainStream(t.Context(), jetstream.DomainStream{Name: agedStream,
		Subjects: []string{"crewlet.aged.log.>"}, MaxBytes: 16 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatalf("create the log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), agedStream)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	return log, stop
}

// filled writes [agedStream]'s records on a broker in dir that it stops again, so the next
// has none of them in memory, and answers the instant the record at young was stored at.
func filled(t *testing.T, dir string, young uint64) time.Time {
	t.Helper()
	log, stop := openAged(t, dir)
	for range agedRecords {
		if _, _, err := log.Append(t.Context(), "crewlet.aged.log.object", "", nil, make([]byte, 60<<10)); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	_, _, cutoff, held, err := log.At(t.Context(), young)
	if err != nil || !held {
		t.Fatalf("read the record at %d: %v, %v", young, held, err)
	}
	stop()
	return cutoff
}

// agedTick is what a tick decides over log, whose state is stats, where the records from
// cutoff on are inside min_age and every other term permits all of it.
func agedTick(t *testing.T, log *jetstream.DomainLog, stats jetstream.LogStats, cutoff time.Time) statelog.TrimDecision {
	t.Helper()
	in := statelog.TrimInputs{CountedReadable: true, HoldsReadable: true, HasBackupFloor: true, BackupFloor: agedRecords,
		Counted: []statelog.NodePosition{{NodeID: "node-a", Seq: agedRecords}}, LogEnd: stats.LastSeq}
	var err error
	if in.AgeFloor, err = firstSince(t.Context(), log, statelog.ReplayStrict, stats, cutoff); err != nil {
		in.AgeUnread = err.Error()
	}
	d, _ := decideTrim(in, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq},
		func(uint64) (trimEdge, error) { return trimEdge{}, nil })
	return d
}

// THE TRIM REMOVES NOTHING WHERE THE RECORDS IT MUST KEEP CANNOT BE READ: the broker's
// search by instant goes past a file it cannot open and answers the first record of the
// next, which would let go of up to a file of records younger than min_age.
//
// Mutation: take that answer ([jsapi.Leader.ConfirmSince]), and the tick may remove below it.
func TestATickRemovesNothingWhereItsAgeCannotBeRead(t *testing.T) {
	t.Parallel()
	const young = uint64(5)
	dir := brokertest.TempDir(t)
	cutoff := filled(t, dir, young)
	log, _ := openAged(t, dir)
	stats, err := log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	mend := brokertest.UnopenableBlock(t, dir, agedStream, 1)
	if d := agedTick(t, log, stats, cutoff); d.BlockedBy != statelog.TermAgeFloor || d.To != 0 {
		t.Errorf("with the file of the records from %d on unreadable, a tick may remove below %d, blocked by %q: "+
			"want nothing, by %s", young, d.To, d.BlockedBy, statelog.TermAgeFloor)
	}
	mend()
	if d := agedTick(t, log, stats, cutoff); d.Blocked() || d.To != young {
		t.Errorf("once it opens, a tick may remove below %d, blocked by %q (%s): want %d", d.To, d.BlockedBy, d.Detail, young)
	}
}

// A TICK PURGES NOTHING WHERE THE LOG'S LEADER LOST A RECORD IT MUST KEEP: a file gone, or
// the rest of a damaged one. By sequence nothing marks the hole as one, the search by
// instant answers what stands past it, and a purge there is every member's, those that
// still hold the records included.
//
// Mutation: take the search's answer as it comes, and the tick purges past the hole.
func TestATickPurgesNothingWhereTheLeaderLostRecordsItMustKeep(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// young is the first record inside min_age, one of those lost.
		young uint64
		lose  func(t testing.TB, storeDir, stream string, block int)
		files []int
		// running is that the broker loses them while it runs.
		running bool
	}{
		"a file in the middle":                     {young: 100, lose: brokertest.LoseBlock, files: []int{2}},
		"a file in the middle, while it runs":      {young: 100, lose: brokertest.LoseBlock, files: []int{2}, running: true},
		"the first file":                           {young: 30, lose: brokertest.LoseBlock, files: []int{1}},
		"the first file, while it runs":            {young: 30, lose: brokertest.LoseBlock, files: []int{1}, running: true},
		"every file":                               {young: 30, lose: brokertest.LoseBlock, files: []int{1, 2, 3}},
		"every file, while it runs":                {young: 30, lose: brokertest.LoseBlock, files: []int{1, 2, 3}, running: true},
		"the rest of a damaged file in the middle": {young: 120, lose: brokertest.DamageBlock, files: []int{2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := brokertest.TempDir(t)
			cutoff := filled(t, dir, c.young)
			lose := func() {
				for _, file := range c.files {
					c.lose(t, dir, agedStream, file)
				}
			}
			if !c.running {
				lose()
			}
			log, _ := openAged(t, dir)
			stats, err := log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read the log: %v", err)
			}
			if c.running {
				lose()
			}
			if _, _, _, held, err := log.At(t.Context(), c.young); held || err != nil && !errors.Is(err, jsapi.ErrUnread) {
				t.Fatalf("the premise: the broker holds the record at %d (%v), want it lost", c.young, err)
			}
			d := agedTick(t, log, stats, cutoff)
			r := floorFleet(t)
			first, err := r.apply(t.Context(), log, worklet.Domain{}, 1, d, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq},
				stats.CreatedAt, trimEdge{}, fleetInputs{at: time.Now().UTC(), previous: map[string]coord.TrimFloor{
					// AN EARLIER TICK SAID THAT NONE WAS REMOVED: without a row all below the log's start counts as gone.
					worklet.Domain{}.Name(): {Domain: worklet.Domain{}.Name(), Generation: 1, RemovedFrom: stats.CreatedAt}}})
			if err != nil || first != stats.FirstSeq {
				t.Errorf("a tick over a log of %d to %d purged below %d (%v), want nothing: the records from %d on are inside min_age",
					stats.FirstSeq, stats.LastSeq, first, err, c.young)
			}
			if row, _, err := r.fleet.Floor(t.Context(), worklet.Domain{}.Name()); err != nil || row.Removed != 0 {
				t.Errorf("the tick says that it removed what is below %d (%v), want nothing", row.Removed, err)
			}
		})
	}
}

// A TICK THAT CANNOT FIND WHAT IT WOULD REMOVE IS BLOCKED, by the age term and with the
// broker's answer, so its row starts the clock `trim_blocked` reads: an error alone left
// the row as it was, and a log nobody trims any more would raise nothing.
//
// Mutations: go on without the instant, and the purge hides a restored log; ask it where
// nothing is removed, and each tick reads for nothing.
func TestATickThatCannotFindWhatItRemovesIsBlocked(t *testing.T) {
	t.Parallel()
	in := statelog.TrimInputs{CountedReadable: true, HoldsReadable: true, EachOwn: true, AgeFloor: 40, HasBackupFloor: true, BackupFloor: 90,
		Counted: []statelog.NodePosition{{NodeID: "node-a", Seq: 90}}, LogEnd: 90}
	permitted := statelog.Trim(in.Terms())
	if permitted.Blocked() || permitted.To != 40 {
		t.Fatalf("the premise: the terms permit removing below %d (%s: %s), want 40", permitted.To, permitted.BlockedBy, permitted.Detail)
	}
	at := time.Date(2031, 4, 1, 9, 0, 0, 0, time.UTC)
	var asked []uint64
	answer := func(err error) func(uint64) (trimEdge, error) {
		asked = nil
		return func(to uint64) (trimEdge, error) {
			asked = append(asked, to)
			return trimEdge{removed: at}, err
		}
	}
	ends := statelog.LogEnds{First: 1, Last: 90}
	if d, edge := decideTrim(in, ends, answer(nil)); d.Blocked() || d.To != 40 || !edge.removed.Equal(at) || !slices.Equal(asked, []uint64{40}) {
		t.Errorf("it removes below %d, the newest of %s, asked for %v; want 40, %s, once", d.To, edge.removed, asked, at)
	}
	d, edge := decideTrim(in, ends, answer(errors.New("the leader did not answer")))
	if d.BlockedBy != statelog.TermAgeFloor || d.To != 0 || edge != (trimEdge{}) ||
		!strings.Contains(d.Detail, "the leader did not answer") {
		t.Errorf("unanswered, it removes below %d, blocked by %q: %q; want nothing, by %s and with the answer",
			d.To, d.BlockedBy, d.Detail, statelog.TermAgeFloor)
	}
	if d, _ := decideTrim(in, statelog.LogEnds{First: 40, Last: 90}, answer(errors.New("down"))); d.Blocked() || asked != nil {
		t.Errorf("with nothing to remove it asked for %v and is blocked by %q", asked, d.BlockedBy)
	}
}

// THE NEWEST RECORD STAYS, whatever the terms permit. Judged by the end the purge goes by, they never permit it: every
// position past that end blocks. Judged by an end the log no longer has, as from before a restore, they do.
//
// Mutation: remove what the terms permit.
func TestATrimLeavesTheNewestRecord(t *testing.T) {
	t.Parallel()
	in := statelog.TrimInputs{CountedReadable: true, HoldsReadable: true, AgeFloor: 6, HasBackupFloor: true, BackupFloor: 90,
		Counted: []statelog.NodePosition{{NodeID: "node-a", Seq: 90}}, LogEnd: 90}
	if permitted := statelog.Trim(in.Terms()); permitted.Blocked() || permitted.To != 6 {
		t.Fatalf("the premise: the terms permit removing below %d (%s: %s), want 6, which is all of it",
			permitted.To, permitted.BlockedBy, permitted.Detail)
	}
	at := func(to uint64) (trimEdge, error) { return trimEdge{removed: time.Unix(int64(to), 0)}, nil }
	if d, edge := decideTrim(in, statelog.LogEnds{First: 1, Last: 5}, at); d.To != 5 || edge.removed.Unix() != 5 {
		t.Errorf("it removes below %d, and names the edge at %d; want 5, which stays", d.To, edge.removed.Unix())
	}
	if d, _ := decideTrim(in, statelog.LogEnds{First: 5, Last: 5}, at); removes(d, statelog.LogEnds{First: 5, Last: 5}) {
		t.Errorf("it removes below %d of a log that holds one record at 5", d.To)
	}
}

// AFTER A RESTORE A TICK REMOVES NOTHING by a position or a backup from before it, says whose it is, and looks for no
// record to name: neither says anything of what was written since.
//
// Mutation: judge no log by its end but the usage log.
func TestATickRemovesNothingByWhatStandsPastTheLogsEnd(t *testing.T) {
	t.Parallel()
	ends := statelog.LogEnds{First: 1, Last: 5}
	for term, c := range map[statelog.TermName]struct {
		node, backup uint64
		says         string
	}{
		statelog.TermApplied:     {90, 5, "node-a's last reported position is at 90, past this log's end at 5"},
		statelog.TermBackupFloor: {5, 90, "is at 90, past this log's end at 5, so it counts records the log lost; take a new backup"},
	} {
		in := statelog.TrimInputs{CountedReadable: true, HoldsReadable: true, AgeFloor: 6, HasBackupFloor: true, BackupFloor: c.backup,
			Counted: []statelog.NodePosition{{NodeID: "node-a", Seq: c.node}}, LogEnd: ends.Last}
		asked := false
		d, _ := decideTrim(in, ends, func(uint64) (trimEdge, error) { asked = true; return trimEdge{}, nil })
		if d.BlockedBy != term || !strings.Contains(d.Detail, c.says) || asked {
			t.Errorf("by %s past the end it removes below %d, blocked by %q: %q, and looked for a record: %v; want it blocked by "+
				"that, which says %q", term, d.To, d.BlockedBy, d.Detail, asked, c.says)
		}
	}
}

// THE TICK HAS EVERY LOG'S END, an identity log's above all, and says of a backup what this deployment has to do about it:
// under `backup_floor: operator` another copy moves nothing until somebody acknowledges it.
//
// Mutations: hand the end to the usage log's trim alone; leave out which policy decides.
func TestATickHoldsWhatAnIdentityLogsTrimGoesByAgainstItsEnd(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	for _, running := range identityLogs(t, e.core.Load().log) {
		endsInABarrier(t, running) // a log that holds nothing has nothing to trim, and its end is held against nobody
		name, at := running.domain.Name(), running.runner.Committed()
		if err := r.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-ahead-on-" + name, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: {Seq: 1_000_000, Generation: at.Generation}}}); err != nil {
			t.Fatal(err)
		}
		if term := termAfterTick(t, r, running, statelog.TermApplied); term.Known || !strings.Contains(term.Detail, "past this log's end") {
			t.Errorf("%s: with a node past the log's end the applied term reads %+v, want it unknown and why", name, term)
		}
	}
	running := identityLogs(t, e.core.Load().log)[0]
	stream := running.spec.Name
	for policy, owner := range map[config.BackupFloor]string{
		config.BackupFloorEngine: e.id, config.BackupFloorOperator: coord.OperatorBackupOwner} {
		r.cfg.BackupFloor = policy
		if err := r.fleet.PutBackupPoint(t.Context(), coord.BackupPoint{Owner: owner, At: provedAt(time.Now()), Verified: true,
			Streams: map[string]coord.Position{stream: {Stream: stream, Seq: 1_000_000,
				Generation: running.runner.Committed().Generation}}}); err != nil {
			t.Fatal(err)
		}
		term := termAfterTick(t, r, running, statelog.TermBackupFloor)
		if acks := strings.Contains(term.Detail, "crewlet retention ack"); term.Known || !strings.Contains(term.Detail, "take a new backup") ||
			acks != (policy == config.BackupFloorOperator) {
			t.Errorf("under %s a backup past the log's end reads %+v, want it unknown, a new one asked for, and an acknowledgement "+
				"where one counts", policy, term)
		}
	}
}

// WHAT A TRIM SAYS IT REMOVED LAST is the one record right below where it leaves the log, beside the one it leaves there,
// and nothing where the broker holds none: the one before it isn't what rows that end there read, and named in its place
// would stop them. A log that claims no identity keeps the newest there is, whichever sequence it has.
//
// Mutations: take the newest record below it on every log; leave a hole to block the trim.
func TestATrimNamesTheRecordRightBelowIt(t *testing.T) {
	t.Parallel()
	q, err := jetstream.Open(t.Context(), jetstream.Config{ServerName: "member", StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("open the broker: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	if err := q.EnsureDomainStream(t.Context(), jetstream.DomainStream{Name: agedStream,
		Subjects: []string{"crewlet.aged.log.>"}, MaxBytes: 16 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatalf("create the log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), agedStream)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	stored := map[uint64]time.Time{}
	const lost = "crewlet.aged.log.lost"
	for _, subject := range []string{"crewlet.aged.log.object", "crewlet.aged.log.object", lost, "crewlet.aged.log.object"} {
		seq, _, err := log.Append(t.Context(), subject, "", nil, []byte("{}"))
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		if _, _, stored[seq], _, err = log.At(t.Context(), seq); err != nil {
			t.Fatalf("read the record at %d: %v", seq, err)
		}
	}
	stream, err := q.JetStream().Stream(t.Context(), agedStream)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.Purge(t.Context(), natsjs.WithPurgeSubject(lost)); err != nil {
		t.Fatalf("lose the record at 3: %v", err)
	}
	for _, c := range []struct {
		domain statelog.Domain
		to     uint64
		want   trimEdge
	}{
		{worklet.Domain{}, 3, trimEdge{removed: stored[2]}},
		{worklet.Domain{}, 4, trimEdge{left: stored[4]}},
		{worklet.Domain{}, 2, trimEdge{removed: stored[1], left: stored[2]}},
		{usage.Domain{}, 4, trimEdge{removed: stored[2]}},
	} {
		at, err := edgeAt(t.Context(), log, c.domain, c.to)
		if err != nil || !at.removed.Equal(c.want.removed) || !at.left.Equal(c.want.left) {
			t.Errorf("a trim of %s's log up to %d names %+v (%v), want %+v", c.domain.Name(), c.to, at, err, c.want)
		}
	}
}

// logMade is when the log of a case that publishes a row by hand was created: every row
// names its stream.
var logMade = time.Date(2031, 4, 1, 0, 0, 0, 0, time.UTC)

// orderFleet is a register that notes what the log still held at the instant
// a floor reached it, and can refuse the write.
type orderFleet struct {
	fleetRegister
	stream *jetstream.DomainLog
	refuse error

	// lost is what the caller is told of a floor that was written, where set.
	lost error

	// then runs once a floor was written, where set.
	then func()

	// firstAt is the log's first surviving sequence when PutFloor ran.
	firstAt uint64
	puts    int
}

func (f *orderFleet) PutFloor(ctx context.Context, row coord.TrimFloor) (bool, error) {
	first, _, err := f.stream.Bounds(ctx)
	if err != nil {
		return false, err
	}
	f.firstAt, f.puts = first, f.puts+1
	if f.refuse != nil {
		return false, f.refuse
	}
	written, err := f.fleetRegister.PutFloor(ctx, row)
	if written && f.then != nil {
		f.then()
	}
	if written && f.lost != nil {
		return false, f.lost
	}
	return written, err
}

// trimmedTracker is one node on a real embedded broker with its own trim
// stopped and three records on the tracker's log, so every purge and floor a
// case sees is its own and a purge has something to remove.
func trimmedTracker(t *testing.T) (*Engine, *Backends, *runningLog) {
	t.Helper()
	b := testBootstrap(t)
	keepsStandIns(&b)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	// The node's own trim also writes the floor and the log's first
	// sequence; stopping it waits out an in-flight tick.
	e.stopRetention()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	if running == nil {
		t.Fatal("the tracker domain is not running")
	}
	for range 3 {
		barrierOn(t, running)
	}
	return e, back, running
}

// barrierOn puts one record on a domain's log that no gate drops and no build
// refuses to decode, and answers its sequence. It uses the domain's own
// encoding ([barrierEncoder]): a tracker-shaped barrier on another log need
// not decode there, and a case would be measuring that instead.
func barrierOn(t *testing.T, running *runningLog) uint64 {
	t.Helper()
	encode := barrierEncoder(running.domain)
	if encode == nil {
		t.Fatalf("%s has no barrier encoding to put a record on its log with",
			running.domain.Name())
	}
	body, err := encode(statelog.Envelope{
		Kind:    statelog.BarrierKind,
		Subject: statelog.Subject{Kind: statelog.BarrierKind},
		Gen:     running.runner.Committed().Generation,
		Scope:   statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}},
	})
	if err != nil {
		t.Fatalf("encode a barrier: %v", err)
	}
	// Signed: an applier refuses a frame its keyring does not open, so an
	// unsigned barrier would stop the log.
	seq, _, err := running.log.Append(t.Context(),
		running.spec.SubjectPrefix+"."+statelog.BarrierKind, "", nil,
		running.signer.Seal(body))
	if err != nil {
		t.Fatalf("append a barrier: %v", err)
	}
	return seq
}

// TestTheFloorIsPublishedBeforeThePurgeItLicenses is the order statelog's floor
// theorem assumes, on a real stream: the write fence clears an expectation of zero against the published floor, so every
// record the log has lost must already sit below it. Purged first, a node the
// purge left below the log is cleared against the old floor and publishes at
// zero over a record it never applied.
func TestTheFloorIsPublishedBeforeThePurgeItLicenses(t *testing.T) {
	t.Parallel()
	_, back, running := trimmedTracker(t)
	first, last, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("bounds: %v", err)
	}
	if last < first+2 {
		t.Fatalf("the log holds %d..%d, want at least three records to purge", first, last)
	}
	fleet := &orderFleet{fleetRegister: back.Fleet, stream: running.log}
	r := onDutysClock(&retention{fleet: fleet, nodeID: "node-a"})
	to := last
	after, err := r.apply(t.Context(), running.log, running.domain, running.runner.Committed().Generation,
		statelog.TrimDecision{
			To:    to,
			Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: to, Known: true}},
		}, statelog.LogEnds{First: first, Last: last}, running.runner.StreamCreatedAt(), trimEdge{}, fleetInputs{at: time.Now().UTC(), positions: registered(t, back), previous: tickRows(t, back.Fleet)})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if after != to {
		t.Fatalf("the tick answered %d as the log's first surviving sequence, want "+
			"the %d it purged to — the floor the anchor sweep removes below", after, to)
	}
	if fleet.puts != 1 {
		t.Fatalf("the tick published %d floor(s), want 1", fleet.puts)
	}
	if fleet.firstAt >= to {
		t.Fatalf("the floor reached the register when the log already started at %d "+
			"— the purge below %d had run first, so a write fence reading the "+
			"register in between cleared nodes the purge had left below the log",
			fleet.firstAt, to)
	}
	published, err := readFloorsOf(t.Context(), back.Fleet, []string{running.domain.Name()}).floor(running.domain,
		running.runner.Committed().Generation, running.runner.StreamCreatedAt())
	if err != nil || published < to {
		t.Fatalf("the published floor is %d (err %v), want at least the %d it licensed",
			published, err, to)
	}
	if now, _, err := running.log.Bounds(t.Context()); err != nil || now != to {
		t.Fatalf("after the tick the log starts at %d (err %v), want %d — the "+
			"purge the floor licensed did not run", now, err, to)
	}
}

// A TRIM STOPPED BEFORE ITS PURGE HAS SAID WHAT IT REMOVES, and of which stream. Said
// after, a node killed between the two would leave a log short of records with a row
// that says nothing was removed, and a node back on it would re-anchor over the hole.
func TestATrimStoppedBeforeItsPurgeHasSaidWhatItRemoves(t *testing.T) {
	t.Parallel()
	_, back, running := trimmedTracker(t)
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	r := onDutysClock(&retention{fleet: &orderFleet{fleetRegister: back.Fleet, stream: running.log, then: stop}, nodeID: "node-a"})
	if _, err := r.apply(ctx, running.log, running.domain, running.runner.Committed().Generation, statelog.TrimDecision{
		To:    stats.LastSeq,
		Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: stats.LastSeq, Known: true}},
	}, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, stats.CreatedAt, trimEdge{},
		fleetInputs{at: time.Now().UTC(), positions: registered(t, back), previous: tickRows(t, back.Fleet)}); err == nil {
		t.Fatal("the premise: a tick stopped after its row was written purged all the same")
	}
	if first, _, err := running.log.Bounds(t.Context()); err != nil || first != stats.FirstSeq {
		t.Fatalf("the premise: the log starts at %d (%v), want the %d it held", first, err, stats.FirstSeq)
	}
	row, found, err := back.Fleet.Floor(t.Context(), running.domain.Name())
	if err != nil || !found || row.Removed != stats.LastSeq || !row.RemovedFrom.Equal(stats.CreatedAt) {
		t.Fatalf("the row says records were removed below %d of the stream created at %s (%v, %v), want %d of the one at %s",
			row.Removed, row.RemovedFrom, found, err, stats.LastSeq, stats.CreatedAt)
	}
}

// TestAFloorThatCouldNotBePublishedPurgesNothing is the failure half of that
// order: a purge whose publish failed leaves the register naming the old floor
// for as long as it refuses writes, and every write fence clears against it.
func TestAFloorThatCouldNotBePublishedPurgesNothing(t *testing.T) {
	t.Parallel()
	_, back, running := trimmedTracker(t)
	first, last, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("bounds: %v", err)
	}
	fleet := &orderFleet{fleetRegister: back.Fleet, stream: running.log,
		refuse: errors.New("the register refuses writes")}
	r := onDutysClock(&retention{fleet: fleet, nodeID: "node-a"})
	_, err = r.apply(t.Context(), running.log, running.domain,
		running.runner.Committed().Generation, statelog.TrimDecision{
			To:    last,
			Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: last, Known: true}},
		}, statelog.LogEnds{First: first, Last: last}, running.runner.StreamCreatedAt(), trimEdge{}, fleetInputs{at: time.Now().UTC(), positions: registered(t, back), previous: tickRows(t, back.Fleet)})
	if err == nil {
		t.Fatal("a tick whose floor could not be published reported success")
	}
	if now, _, err := running.log.Bounds(t.Context()); err != nil || now != first {
		t.Fatalf("the log starts at %d (err %v) after a tick whose floor was never "+
			"published, want the %d it held — the purge ran on a licence nobody "+
			"can read", now, err, first)
	}
}

// A ROW WHOSE WRITE WENT UNANSWERED STANDS, and the tick that wrote it can't know: it purges nothing, a second write over
// what it had read is refused, and the next tick reads its own row and goes on.
//
// Mutations: purge past the error; take the refusal for written.
func TestAFloorWhoseWriteWentUnansweredPurgesNothingUntilItIsRead(t *testing.T) {
	t.Parallel()
	_, back, running := trimmedTracker(t)
	first, last, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("bounds: %v", err)
	}
	unanswered := errors.New("no answer")
	fleet := &orderFleet{fleetRegister: back.Fleet, stream: running.log, lost: unanswered}
	r := onDutysClock(&retention{fleet: fleet, nodeID: "node-a"})
	apply := func(previous map[string]coord.TrimFloor) error {
		_, err := r.apply(t.Context(), running.log, running.domain, running.runner.Committed().Generation, statelog.TrimDecision{
			To:    last,
			Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: last, Known: true}},
		}, statelog.LogEnds{First: first, Last: last}, running.runner.StreamCreatedAt(), trimEdge{},
			fleetInputs{at: time.Now().UTC(), positions: registered(t, back), previous: previous})
		return err
	}
	startsAt := func(when string, want uint64) {
		t.Helper()
		if now, _, err := running.log.Bounds(t.Context()); err != nil || now != want {
			t.Fatalf("%s the log starts at %d (%v), want %d", when, now, err, want)
		}
	}
	read := tickRows(t, back.Fleet)
	if err := apply(read); !errors.Is(err, unanswered) {
		t.Fatalf("a tick whose write went unanswered says %v", err)
	}
	startsAt("after it", first)
	fleet.lost = nil
	if err := apply(read); err == nil || !strings.Contains(err.Error(), "changed since this tick read it") {
		t.Fatalf("written again over the row read before, it says %v, want that the row changed", err)
	}
	startsAt("after that", first)
	if err := apply(tickRows(t, back.Fleet)); err != nil {
		t.Fatalf("the next tick: %v", err)
	}
	startsAt("after the next tick", last)
}

// TestEachLogsTrimWaitsOnItsOwnWakeFeed, on a real stream: the feed term reads
// each log's own consumer. Another log's group never exists there, so the term
// would permit nothing and block that log on `feed_ack_floor` for ever. Each
// log's feed acknowledges a record, every other term is satisfied, and the
// tick must trim to it; a log with no feed reports the term absent.
func TestEachLogsTrimWaitsOnItsOwnWakeFeed(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	// min_age at a nanosecond, set on the loop past validated config's
	// 24-hour floor, so the age term permits everything written and the
	// other five decide.
	r := onDutysClock(&retention{fleet: back.Fleet, state: e.core.Load().log, nodeID: "node-a",
		estate: func() statelog.ReadEstate { return e.core.Load().log.estate().Reader() },
		cfg:    config.TrackerRetention{MinAgeRaw: "1ns"}})
	for _, name := range e.core.Load().log.held().order {
		running := e.core.Load().log.Domain(name)
		t.Run(name, func(t *testing.T) {
			group := running.domain.FeedGroup()
			if group == "" {
				if _, has, _ := r.feedTerm(t.Context(), running); has {
					t.Fatalf("%s declares no wake feed and its trim waits on one "+
						"anyway — a consumer nobody opens on this log", name)
				}
				return
			}
			at := barrierOn(t, running)
			var acked uint64
			waitUntil(t, 20*time.Second, name+"'s own feed to acknowledge the record",
				func() bool {
					floor, exists, err := running.log.GroupAckFloor(t.Context(), group)
					acked = floor
					return err == nil && exists && floor >= at
				})
			waitUntil(t, 20*time.Second, name+"'s applier to commit the record",
				func() bool { return running.runner.Committed().Seq >= at })

			seq, has, readable := r.feedTerm(t.Context(), running)
			if !has || !readable || seq < acked {
				t.Fatalf("%s's feed term is (%d, has %v, readable %v), want its own "+
					"feed %q's acknowledgement at %d — the term is reading a "+
					"consumer the wakes on this log never advance",
					name, seq, has, readable, group, acked)
			}

			// WHERE THE NODE STANDS NOW, in the register too: the trim looks there again before it removes anything.
			e.core.Load().log.publishPositions(t.Context())
			committed := running.runner.Committed()
			stream := running.spec.Name
			now := time.Now().UTC()
			floors, err := fleetFloors(t.Context(), back.Fleet)
			if err != nil {
				t.Fatalf("floors: %v", err)
			}
			previous := map[string]coord.TrimFloor{}
			for _, f := range floors {
				previous[f.Domain] = f
			}
			// Every other term satisfied up to the record (own committed
			// position, a verified backup covering it, no holds, a solo
			// fleet's snapshot term), so a refusal is the feed's.
			shared := fleetInputs{
				at: now, readable: true, previous: previous,
				positions: []coord.NodePositions{{
					NodeID: "node-a", At: now,
					Domains: map[string]coord.DomainPosition{name: {
						Generation: committed.Generation, Seq: committed.Seq,
						StreamCreatedAt: running.runner.KeyedTo(),
					}},
				}},
				backups: []coord.BackupPoint{{
					Owner: "node-a", At: provedAt(now), Verified: true,
					Streams: map[string]coord.Position{stream: {
						Stream: stream, Generation: committed.Generation, Seq: at,
					}},
				}},
			}
			if err := trimLog(t.Context(), r, running, shared); err != nil {
				t.Fatalf("the tick on %s: %v", name, err)
			}
			floors, err = fleetFloors(t.Context(), back.Fleet)
			if err != nil {
				t.Fatalf("floors: %v", err)
			}
			var row coord.TrimFloor
			for _, f := range floors {
				if f.Domain == name {
					row = f
				}
			}
			if row.Blocked() {
				t.Fatalf("%s's trim is blocked by %s with its own feed acknowledged "+
					"through %d and every other term past it", name, row.BlockedBy, acked)
			}
			if row.TrimTo != at {
				t.Fatalf("%s's tick licensed trimming to %d, want %d — the record "+
					"the backup covers", name, row.TrimTo, at)
			}
			if first, _, err := running.log.Bounds(t.Context()); err != nil || first != at {
				t.Fatalf("after the tick %s's log starts at %d (err %v), want %d",
					name, first, err, at)
			}
		})
	}
}

// TestTheBackupTermFollowsTheOperatorsOwnPolicy: the two `backup_floor` values
// differ only in which rows count. Under `operator` the engine's own copies do
// not satisfy the term: the policy is "trim only what has left the host", and
// the engine cannot see that a copy has.
func TestTheBackupTermFollowsTheOperatorsOwnPolicy(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	points := []coord.BackupPoint{
		{
			Owner: "node-a", At: provedAt(at), Verified: true,
			Streams: map[string]coord.Position{
				"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Seq: 900},
			},
		},
		{
			Owner: coord.OperatorBackupOwner, At: provedAt(at.Add(-time.Hour)), Verified: true,
			Streams: map[string]coord.Position{
				"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Seq: 400},
			},
		},
	}
	engineFloor := onDutysClock(&retention{cfg: config.TrackerRetention{
		BackupFloor: config.BackupFloorEngine,
	}})
	seq, _, _, have := engineFloor.backupTerm(points, "CREWLET_TRACKER_LOG", 0, false)
	if !have || seq != 900 {
		t.Fatalf("under `engine` the term is (%d, %v), want the newest copy at 900",
			seq, have)
	}
	operatorFloor := onDutysClock(&retention{cfg: config.TrackerRetention{
		BackupFloor: config.BackupFloorOperator,
	}})
	seq, _, _, have = operatorFloor.backupTerm(points, "CREWLET_TRACKER_LOG", 0, false)
	if !have || seq != 400 {
		t.Fatalf("under `operator` the term is (%d, %v), want the acknowledgement "+
			"at 400 — counting the engine's own copy trims against a backup "+
			"the policy does not recognise", seq, have)
	}
}

// TestAnUnverifiedBackupSatisfiesNoPolicy is the safety half of the same term:
// a file that exists and was never opened is not a backup, and deleting the
// log's only copy of a record against one is what the whole term prevents.
func TestAnUnverifiedBackupSatisfiesNoPolicy(t *testing.T) {
	t.Parallel()
	r := onDutysClock(&retention{})
	_, _, _, have := r.backupTerm([]coord.BackupPoint{{
		Owner: "node-a", At: provedAt(time.Now()), Verified: false,
		Streams: map[string]coord.Position{"S": {Stream: "S", Seq: 900}},
	}}, "S", 0, false)
	if have {
		t.Fatal("an unverified backup satisfied the backup term — the trim would " +
			"delete the log against a copy nobody opened")
	}
}

// TestABackupThatDoesNotCoverALogIsNotABackupAtZero is the three-valued edge:
// a fleet whose backup covers the tracker and not the knowledge base must BLOCK
// the knowledge base's trim, not permit it up to sequence zero.
func TestABackupThatDoesNotCoverALogIsNotABackupAtZero(t *testing.T) {
	t.Parallel()
	r := onDutysClock(&retention{})
	seq, _, _, have := r.backupTerm([]coord.BackupPoint{{
		Owner: "node-a", At: provedAt(time.Now()), Verified: true,
		Streams: map[string]coord.Position{
			"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Seq: 900},
		},
	}}, "CREWLET_PAGES_LOG", 0, true)
	if have {
		t.Fatalf("a backup covering another log answered (%d, true) for the "+
			"knowledge base's — an absent term must block rather than permit", seq)
	}
}

// THE TERM READS THE NEWEST COUNTED BACKUP THAT COVERS THE LOG, not the newest
// counted backup and then whether it covers the log: under `engine` a node's
// newest copy can leave a log out (a node that does not run it), and an older
// copy of another node's that covers it is still that log's backup.
func TestTheBackupTermReadsTheNewestBackupCoveringItsLog(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	points := []coord.BackupPoint{{
		Owner: "node-a", At: provedAt(at), Verified: true,
		Streams: map[string]coord.Position{
			"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Seq: 900},
		},
	}, {
		Owner: "node-b", At: provedAt(at.Add(-time.Hour)), Verified: true,
		Streams: map[string]coord.Position{
			"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Seq: 700},
			"CREWLET_PAGES_LOG":   {Stream: "CREWLET_PAGES_LOG", Seq: 300},
		},
	}}
	r := onDutysClock(&retention{cfg: config.TrackerRetention{BackupFloor: config.BackupFloorEngine}})
	if seq, _, _, have := r.backupTerm(points, "CREWLET_TRACKER_LOG", 0, false); !have || seq != 900 {
		t.Errorf("tracker term = (%d, %v), want node-a's newer 900", seq, have)
	}
	seq, taken, _, have := r.backupTerm(points, "CREWLET_PAGES_LOG", 0, false)
	if !have || seq != 300 || !taken.Equal(provedAt(at.Add(-time.Hour))) {
		t.Errorf("pages term = (%d at %v, %v), want node-b's 300 at its own "+
			"instant — node-a's newer copy does not reach this log", seq, taken.Shown(), have)
	}
}

// A BACKUP OF THE LOG BEFORE IT WAS RE-ANCHORED STANDS FOR NO COPY OF IT NOW, however new:
// a node the reanchor passed goes on backing up its own rows. The trim and the alarm read
// the peer's older copy of the log as it is, and where there is none they say why, on a
// node that is itself the one passed too. A log each node re-anchors for itself goes by
// time alone, since a higher generation there says nothing of a newer copy.
//
// Mutations: choose by time alone; take the highest generation whatever the log is at; skip
// a copy where the log's generation is unread; judge by this node's own generation; order the
// usage log's copies by generation.
func TestABackupFromBeforeAReanchorStandsForNoLaterOne(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	s := e.core.Load().log
	tracker, days := s.Domain(worklet.Domain{}.Name()), s.Domain(usage.Domain{}.Name())
	was := tracker.runner.Committed().Generation
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: s.nodeID})
	now, logs := r.clock(), everyLog(s)
	stats, err := tracker.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A PEER RE-ANCHORED THE TRACKER'S LOG, and this node's rows are from before.
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
		NodeID: "node-peer", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {Generation: was + 1, Seq: stats.LastSeq,
			AppliedThrough: stats.LastSeq, StreamCreatedAt: stats.CreatedAt}},
	}); err != nil {
		t.Fatal(err)
	}
	put := func(owner string, age time.Duration, trackerGen, usageGen uint32) coord.BackupPoint {
		t.Helper()
		p := coveringEvery(owner, now.Add(-age), logs)
		p.Streams[tracker.spec.Name] = coord.Position{Stream: tracker.spec.Name, Generation: trackerGen, Seq: 7}
		p.Streams[days.spec.Name] = coord.Position{Stream: days.spec.Name, Generation: usageGen, Seq: 7}
		if err := e.backends.Fleet.PutBackupPoint(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	term := func(points ...coord.BackupPoint) statelog.Term {
		t.Helper()
		in := statelog.TrimInputs{Generation: was + 1, FleetTime: r.fleetTime.Pinned(), BackupMaxAge: r.cfg.BackupMaxAge()}
		in.BackupFloor, in.BackupAt, in.BackupFloorGen, in.HasBackupFloor =
			r.backupTerm(points, tracker.spec.Name, was+1, false)
		for _, term := range in.Terms() {
			if term.Name == statelog.TermBackupFloor {
				return term
			}
		}
		t.Fatal("the trim has no backup term")
		return statelog.Term{}
	}

	own := put(s.nodeID, time.Hour, was, 0)
	if got := term(own); got.Known || !strings.Contains(got.Detail, "is at generation") {
		t.Errorf("over a copy from before the reanchor alone the term says %+v, want it to name the generation", got)
	}
	fired := backupAlarms(t, r.Report(t.Context()))
	if detail := fired[tracker.domain.Name()]; !strings.Contains(detail, "since the log was re-anchored") {
		t.Errorf("nothing of the tracker's log as it is was backed up, and backup_age says %q", detail)
	}
	if len(fired) != 1 {
		t.Errorf("one log was re-anchored and backup_age names %v", fired)
	}

	peer := put("node-peer", 3*time.Hour, was+1, 5)
	if got := term(own, peer); !got.Known || got.Seq != 7 {
		t.Errorf("beside a peer's older copy of the log as it is the term says %+v", got)
	}
	// WHERE THE FLEET'S GENERATION IS UNREAD no copy is skipped for being ahead of it.
	present, upTo := r.presentGenerations(t.Context(), s.running(), s.statsNow(), registerRows{}, readFloorsOf(t.Context(), nil, registeredNames()))
	if name := tracker.domain.Name(); present[name] != was || upTo[name] != statelog.MaxGeneration {
		t.Errorf("with every floor unread the log is at %d and counts copies up to %d, want %d and every one", present[name], upTo[name], was)
	}
	// A GENERATION ABANDONED WITH ITS NODE leaves a copy that is of no log there is.
	gone := put("node-gone", 2*time.Hour, was+2, 0)
	if got := term(own, peer, gone); !got.Known || got.Seq != 7 || got.Detail != term(own, peer).Detail {
		t.Errorf("beside a copy of an abandoned generation the term says %+v", got)
	}
	if got := term(gone); got.Known {
		t.Errorf("over a copy of an abandoned generation alone the term says %+v, want no backup", got)
	}
	report := r.Report(t.Context())
	if fired := backupAlarms(t, report); len(fired) != 0 {
		t.Errorf("every log has a copy inside the policy and backup_age names %v", fired)
	}
	for _, d := range report.Domains {
		want := own.At.Shown()
		if d.Domain == tracker.domain.Name() {
			want = peer.At.Shown()
		}
		if !d.BackupAt.Equal(want) {
			t.Errorf("%s's trim counts the copy of %s, want that of %s", d.Domain, d.BackupAt, want)
		}
	}
}

// A NODE'S BACKUP IS FORGOTTEN ONLY WHERE NO LOG COUNTS THE NODE ANY MORE: a
// tombstone past the fence window on EVERY log that counts nodes, every one
// read. One log still counting it (an eviction not yet there, a readmission)
// is a node not gone; a tombstone inside the window is one
// [statelog.CountedSet] still counts behind; two tombstones on one log are one
// log, or a node evicted twice there reads as gone from both; an unread log,
// or one whose clock is unread, says nothing about anybody; and the operator's
// acknowledgements are never a node's. Each log ages its own tombstones, on
// its own clock (ADR-0210).
func TestOnlyANodeNoLogCountsLosesItsBackup(t *testing.T) {
	t.Parallel()
	now := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	past := now.Add(-statelog.EvictionFenceWindow - time.Second)
	inside := now.Add(-statelog.EvictionFenceWindow / 2)
	tomb := func(node string, at time.Time) statelog.Tombstone {
		return statelog.Tombstone{NodeID: node, At: at}
	}
	onLog := coord.LogAt(now)
	logs := []statelog.LogEvictions{
		{Read: true, Clock: onLog, Tombstones: []statelog.Tombstone{tomb("everywhere", past),
			tomb("one-log", past), tomb("young", past), tomb("twice", past),
			tomb("twice", past.Add(-time.Hour)), tomb(coord.OperatorBackupOwner, past)}},
		{Read: true, Clock: onLog, Tombstones: []statelog.Tombstone{tomb("everywhere", past),
			tomb("young", inside), tomb(coord.OperatorBackupOwner, past)}},
	}
	var points []coord.BackupPoint
	for _, owner := range []string{"everywhere", "one-log", "young", "twice",
		"live", coord.OperatorBackupOwner} {
		points = append(points, coord.BackupPoint{Owner: owner, At: provedAt(now)})
	}
	owners := func(points []coord.BackupPoint) []string {
		var out []string
		for _, p := range points {
			out = append(out, p.Owner)
		}
		return out
	}
	if got := owners(evictedPoints(statelog.EvictedFromAll(logs), points)); !slices.Equal(got, []string{"everywhere"}) {
		t.Errorf("forgotten = %v, want [everywhere] alone — a node one log still "+
			"counts is not gone, two tombstones on one log are one log, and an "+
			"acknowledgement is nobody's node", got)
	}
	unread := slices.Clone(logs)
	// WITH ITS EVICTIONS IN HAND, or the count alone would refuse.
	unread[1].Read = false
	if got := evictedPoints(statelog.EvictedFromAll(unread), points); len(got) != 0 {
		t.Errorf("with one log's evictions unread, %v were forgotten", owners(got))
	}
	unclocked := slices.Clone(logs)
	unclocked[1].Clock = coord.LogReading{}
	if got := evictedPoints(statelog.EvictedFromAll(unclocked), points); len(got) != 0 {
		t.Errorf("with one log's clock unread, %v were forgotten", owners(got))
	}
	// THE FENCE IS STRICT, in the log's microseconds: a tombstone exactly a
	// window old on its log is still counted there.
	edge := slices.Clone(logs)
	edge[1].Clock = coord.LogAt(past.Add(statelog.EvictionFenceWindow))
	if got := evictedPoints(statelog.EvictedFromAll(edge), points); len(got) != 0 {
		t.Errorf("with one log's clock at the fence's edge, %v were forgotten", owners(got))
	}
	edge[1].Clock = coord.LogAt(past.Add(statelog.EvictionFenceWindow + time.Microsecond))
	if got := owners(evictedPoints(statelog.EvictedFromAll(edge), points)); !slices.Equal(got, []string{"everywhere"}) {
		t.Errorf("a microsecond past the fence on every log forgot %v, want [everywhere]", got)
	}
	if got := evictedPoints(statelog.EvictedFromAll(nil), points); len(got) != 0 {
		t.Errorf("with no log counting anybody, %v were forgotten", owners(got))
	}
}

// AN EVICTED NODE'S BACKUP IS FORGOTTEN ONCE NO LOG COUNTS IT, on real logs
// through the gesture the route calls, by the trim's own tick — and nobody
// else's: left standing, under `backup_floor: engine` a log could be trimmed
// against a decommissioned host's copy. Inside the fence window the node and
// its copy are still counted, unread evictions make nobody gone, and the
// operator's acknowledgement and a live node's copy are never touched. Driven
// through the tick on the logs' clocks, because a tick that stopped asking
// would leave every point standing with the selection still right.
func TestAnEvictedNodesBackupIsForgottenOnceNoLogCountsIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	s := e.core.Load().log
	identity := identityLogs(t, s)
	const away, stays = "node-away", "node-stays"
	now := time.Now().UTC()
	put := func(owner string, at time.Time) {
		t.Helper()
		stream := identity[0].spec.Name
		if err := r.fleet.PutBackupPoint(t.Context(), coord.BackupPoint{
			Owner: owner, At: provedAt(at), Verified: true,
			Streams: map[string]coord.Position{stream: {Stream: stream, Seq: 1}},
		}); err != nil {
			t.Fatalf("record %s's backup: %v", owner, err)
		}
	}
	put(away, now)
	put(stays, now.Add(-time.Minute))
	put(coord.OperatorBackupOwner, now.Add(-time.Hour))
	owners := func() []string {
		t.Helper()
		points, err := r.fleet.BackupPoints(t.Context())
		if err != nil {
			t.Fatalf("read the backup points: %v", err)
		}
		var out []string
		for _, p := range points {
			out = append(out, p.Owner)
		}
		slices.Sort(out)
		return out
	}

	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	for _, running := range identity {
		waitApplied(t, running)
	}
	all := []string{away, stays, coord.OperatorBackupOwner}
	slices.Sort(all)

	// INSIDE THE WINDOW the node is still counted on every log, and so is
	// its copy.
	r.tick(t.Context())
	if got := owners(); !slices.Equal(got, all) {
		t.Fatalf("inside the fence window the register holds %v, want %v", got, all)
	}
	// A DUTY AHEAD OF THE LOGS FORGETS NOTHING inside the window on theirs:
	// a tombstone is its log's broker instant, aged on that log's clock
	// (ADR-0210), never on the duty's.
	r.now = func() time.Time { return time.Now().UTC().Add(statelog.EvictionFenceWindow + time.Minute) }
	r.tick(t.Context())
	if got := owners(); !slices.Equal(got, all) {
		t.Fatalf("a duty a fence window ahead of the logs left the register holding %v, want %v", got, all)
	}
	// AN UNREAD EVICTION IS NOBODY GONE: a loop with no store cannot read
	// the logs' evictions.
	past := time.Now().UTC().Add(statelog.EvictionFenceWindow + time.Minute)
	points, err := r.fleet.BackupPoints(t.Context())
	if err != nil {
		t.Fatalf("read the backup points: %v", err)
	}
	pastOnLogs := func(*runningLog) logClock { return logClockAt(past) }
	blind := onDutysClock(&retention{fleet: r.fleet, state: s, nodeID: s.nodeID, logClocks: pastOnLogs})
	blind.forgetEvicted(t.Context(), fleetInputs{at: past, readable: true, backups: points,
		gone: statelog.EvictedFromAll(blind.evictions(t.Context()))})
	if got := owners(); !slices.Equal(got, all) {
		t.Fatalf("with its evictions unread the register holds %v, want %v", got, all)
	}
	// PAST THE WINDOW on every log's clock the node is counted nowhere, and
	// the tick forgets its copy.
	r.now, r.logClocks = func() time.Time { return past }, pastOnLogs
	r.tick(t.Context())
	want := []string{stays, coord.OperatorBackupOwner}
	slices.Sort(want)
	if got := owners(); !slices.Equal(got, want) {
		t.Fatalf("past the fence window the register holds %v, want %v — the "+
			"evicted node's copy stays counted, or another's was taken with it",
			got, want)
	}
}

// provedAt is at as a backup point's instant: a proof stamped on a clock
// reading at, with no fleet measure to widen it.
func provedAt(at time.Time) fleettime.Proved {
	return fleettime.New(func() time.Time { return at }, nil).Proved()
}

// onDutysClock gives a case's retention the fleet's time the engine hands
// it, here the duty's own clock unmeasured, read through r.now as it moves.
func onDutysClock(r *retention) *retention {
	r.fleetTime = fleettime.New(r.clock, nil)
	return r
}

// logClockAt is a log's clock that reads at.
type logClockAt time.Time

func (c logClockAt) Clock(context.Context) (time.Time, error) { return time.Time(c), nil }

// pinOneLog puts one hold on one identity log of e, at seq 1 of the log's
// current generation, as a holder's put names it, and answers the log.
func pinOneLog(t *testing.T, e *Engine, r *retention) *runningLog {
	t.Helper()
	running := identityLogs(t, e.core.Load().log)[0]
	stream := running.spec.Name
	if err := r.fleet.PutHold(t.Context(), coord.TrimHold{
		Owner:  coord.HoldOwner("node-holder", "backup"),
		Reason: "a backup copying the log",
		Streams: map[string]coord.Position{stream: {Stream: stream,
			Generation: running.runner.Committed().Generation, Seq: 1}},
	}); err != nil {
		t.Fatalf("pin the %s log: %v", running.domain.Name(), err)
	}
	return running
}

// minHoldAfterTick runs one trim tick and answers the min_hold term the duty
// published for running's log.
func minHoldAfterTick(t *testing.T, r *retention, running *runningLog) coord.TrimTerm {
	t.Helper()
	return termAfterTick(t, r, running, statelog.TermMinHold)
}

// termAfterTick runs one trim tick and answers the term named name the duty
// published for running's log.
func termAfterTick(t *testing.T, r *retention, running *runningLog, name statelog.TermName) coord.TrimTerm {
	t.Helper()
	r.tick(t.Context())
	floor, published, err := r.fleet.Floor(t.Context(), running.domain.Name())
	if err != nil || !published {
		t.Fatalf("read the %s log's published floor: (published %v) %v",
			running.domain.Name(), published, err)
	}
	for _, term := range floor.Terms {
		if term.Name == string(name) {
			return term
		}
	}
	t.Fatalf("the %s log's floor carries no %s term: %+v", running.domain.Name(), name, floor.Terms)
	return coord.TrimTerm{}
}

// THE AGE FLOOR CUTS ON THE LOG'S CLOCK, whatever the duty's reads: a record's
// stored instant is its log's broker's, so a duty a min_age and an hour ahead
// keeps every record the log stamped moments ago, where on its own clock it
// would let the trim pass all of them (ADR-0210). Control: the log's clock a
// min_age and an hour on lets them go.
//
// Mutation: cut at the duty's clock, and the age term passes the log's head.
func TestTheAgeFloorCutsOnTheLogsClockWhateverTheDutysClockReads(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	// A RECORD ON THE TRACKER'S LOG, stamped moments ago by its broker.
	waitingTask(t, e, worklet.StatusInProgress)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.Messages == 0 {
		t.Fatalf("the tracker log holds %d records (%v), so no age floor has anything to keep", stats.Messages, err)
	}
	ahead := time.Now().UTC().Add(r.cfg.MinAge() + time.Hour)
	r.now = func() time.Time { return ahead }
	if term := termAfterTick(t, r, running, statelog.TermAgeFloor); !term.Known || term.Seq != stats.FirstSeq {
		t.Fatalf("a duty a min_age and an hour ahead published the %s log's age term %+v, want it keeping "+
			"every record from %d: the log stamped them moments ago", running.domain.Name(), term, stats.FirstSeq)
	}
	r.logClocks = func(*runningLog) logClock { return logClockAt(ahead) }
	if term := termAfterTick(t, r, running, statelog.TermAgeFloor); !term.Known || term.Seq <= stats.LastSeq {
		t.Errorf("with the log's clock a min_age and an hour on, the %s log's age term is %+v, want it past "+
			"%d", running.domain.Name(), term, stats.LastSeq)
	}
}

// THE BACKUP TERM JUDGES A POINT ON THE FLEET'S TIME: its taker stamped the
// copy's start there (coord.BackupPoint.At), so a taker three hours ahead and
// a duty three hours behind, each as its beat measured, refuse a copy an hour
// past backup_max_age, and a taker three hours behind trims on one an hour
// inside it; the backup-age alarm says the same of each. On the raw clocks
// the first read five hours young and the second two hours old.
//
// Mutation: judge the term or the alarm on the duty's raw clock, and the
// first trims on the copy, or stays quiet about it.
func TestTheBackupTermJudgesAPointOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	stream := running.spec.Name
	policy := r.cfg.BackupMaxAge()
	truth := time.Now().UTC()
	// node is a clock skew off the fleet's at its true instant at, measured.
	node := func(skew time.Duration, at time.Time) fleettime.Clock {
		return fleettime.New(func() time.Time { return at.Add(skew) },
			func() (time.Duration, time.Duration, bool) { return skew, 0, true })
	}
	for _, c := range []struct {
		name        string
		taker, duty time.Duration
		age         time.Duration
		known       bool
	}{
		{"a taker ahead, judged by a duty behind", 3 * time.Hour, -3 * time.Hour, policy + time.Hour, false},
		{"a taker behind", -3 * time.Hour, 0, policy - time.Hour, true},
	} {
		r.now = func() time.Time { return truth.Add(c.duty) }
		r.fleetTime = node(c.duty, truth)
		if err := e.backends.Fleet.PutBackupPoint(t.Context(), coord.BackupPoint{
			Owner: "node-backup", At: node(c.taker, truth.Add(-c.age)).Proved(), Verified: true,
			Streams: map[string]coord.Position{stream: {Stream: stream,
				Generation: running.runner.Committed().Generation, Seq: 1}},
		}); err != nil {
			t.Fatalf("%s: record the backup: %v", c.name, err)
		}
		if term := termAfterTick(t, r, running, statelog.TermBackupFloor); term.Known != c.known {
			t.Errorf("%s: a copy %s old reads the term %+v, want known %v under a %s policy",
				c.name, c.age, term, c.known, policy)
		}
		alarm, _ := alarmOf(r.Report(t.Context()), statelog.KindBackupAge)
		stale := slices.ContainsFunc(alarm.Domains, func(d statelog.AlarmDomain) bool {
			return slices.Contains(d.Domains, running.domain.Name())
		})
		if stale == c.known {
			t.Errorf("%s: a copy %s old raises backup_age %v, want %v", c.name, c.age, stale, !c.known)
		}
	}
}

// A HOLD PINS THE TRIM WHATEVER THE DUTY'S CLOCK READS. A duty holder two
// hours ahead of the holder is inside twice the clock skew the fleet allows,
// and a live pin it ignored would let it purge the records a backup or a join
// is copying. The trim judges a hold on what it watched, never on a clock.
func TestAHoldPinsTheTrimWhateverTheDutysClockReads(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	running := pinOneLog(t, e, r)
	ahead := time.Now().UTC().Add(2*time.Hour + 5*time.Minute)
	r.now = func() time.Time { return ahead }
	if term := minHoldAfterTick(t, r, running); !term.Known || term.Seq != 1 {
		t.Fatalf("with the duty's clock 2h5m ahead the min_hold term reads %+v, "+
			"want it known at 1: a live pin was ignored on a clock", term)
	}
}

// A HOLD PUT WHILE A TICK DECIDES STILL PINS: the holds are listed again once the floor is published, and the purge goes
// no further than those allow. One that a crashed holder left stays read past.
func TestAHoldPutWhileATrimDecidesStillPins(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		holdAt uint64 // zero for none
		listed bool   // the tick's own listing had it, past the bound
		first  uint64 // where the log begins afterwards

		was, now uint64 // where that node's row stood as the tick listed them and stands now, zero for no row

		before, since bool // that row can't be read as the tick listed them, and now
	}{
		"none":                {first: 4},
		"put since":           {holdAt: 1, first: 1},
		"put since, midway":   {holdAt: 2, first: 2},
		"a crashed holder's":  {holdAt: 1, listed: true, first: 4},
		"one past the trim's": {holdAt: 9, first: 4},
		// THE HOLD IS GONE AGAIN, and the rows that its holder went back to need what it held.
		"put and released, and its node went back": {was: 5, now: 2, first: 2},
		"put and released, and its node is new":    {now: 1, first: 1},
		"its node read on":                         {was: 1, now: 5, first: 4},
		// IT WENT BACK TO ROWS FROM BEFORE A RESTORE: where they stand says nothing of what they lack.
		"put and released, and its rows end past the log": {now: 1_000, first: 1},
		// WHERE THAT NODE STANDS NOW NOBODY CAN TELL, so it may have gone back. One whose row the tick couldn't read
		// either is the tick's own to count, which wouldn't have got here beside it but for its eviction.
		"its node's row can't be read since": {was: 5, now: 5, since: true, first: 1},
		"its node's row couldn't be read":    {was: 5, now: 5, before: true, since: true, first: 4},
		"its node's row reads again":         {was: 5, now: 1, before: true, first: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			e, _ := aRunningNode(t)
			r := quietRetention(t, e)
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			for range 4 {
				waitingTask(t, e, worklet.StatusInProgress)
			}
			stats, err := running.log.Stats(ctx)
			if err != nil || stats.FirstSeq != 1 || stats.LastSeq < 5 {
				t.Fatalf("the log holds %d to %d (%v), want at least five records", stats.FirstSeq, stats.LastSeq, err)
			}
			stream, generation := running.spec.Name, running.runner.Committed().Generation
			shared := fleetInputs{at: time.Now().UTC(), previous: tickRows(t, e.backends.Fleet)}
			stands := func(at uint64) {
				if at == 0 {
					return
				}
				if err := r.fleet.PutPositions(ctx, coord.NodePositions{NodeID: "node-holder", At: time.Now().UTC(),
					Domains: map[string]coord.DomainPosition{running.domain.Name(): {Seq: at, Generation: generation,
						StreamCreatedAt: stats.CreatedAt}}}); err != nil {
					t.Fatal(err)
				}
			}
			hides := func(is bool) {
				r.fleet = e.backends.Fleet
				if is {
					r.fleet = rowUnread{e.backends.Fleet, "node-holder"}
				}
			}
			stands(c.was)
			hides(c.before)
			if shared.positions, shared.unread, err = r.fleet.ReadablePositions(ctx); err != nil {
				t.Fatal(err)
			}
			stands(c.now)
			hides(c.since)
			if c.holdAt > 0 {
				if err = r.fleet.PutHold(ctx, coord.TrimHold{Owner: "node-holder/join", Reason: "a join",
					Streams: map[string]coord.Position{stream: {Stream: stream, Generation: generation, Seq: c.holdAt}}}); err != nil {
					t.Fatal(err)
				}
			}
			if c.listed {
				if shared.holds, err = r.fleet.Holds(ctx); err != nil {
					t.Fatal(err)
				}
				shared.silent = map[string]time.Duration{"node-holder/join": statelog.TrimHoldStale + time.Second}
			}
			first, err := r.apply(ctx, running.log, running.domain, generation, statelog.TrimDecision{To: 4},
				statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, stats.CreatedAt, trimEdge{}, shared)
			after, statErr := running.log.Stats(ctx)
			if err != nil || statErr != nil || first != c.first || after.FirstSeq != c.first {
				t.Fatalf("it answers that the log begins at %d (%v) and it begins at %d (%v), want %d",
					first, err, after.FirstSeq, statErr, c.first)
			}
		})
	}
}

// A HOLD NOBODY RENEWS IS IGNORED ONCE THE DUTY WATCHED IT PAST THE BOUND: one
// write listed at two ticks more than the bound apart, on the duty's own
// watch, is a crashed holder, and pinning on it would stop the trim for good.
func TestAHoldNobodyRenewsIsIgnoredOnceTheDutyWatchedItPastTheBound(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	running := pinOneLog(t, e, r)
	w0 := time.Now()
	r.watch.Now = func() time.Time { return w0 }
	if term := minHoldAfterTick(t, r, running); !term.Known || term.Seq != 1 {
		t.Fatalf("the hold's first listing reads %+v, want it known at 1", term)
	}
	past := w0.Add(statelog.TrimHoldStale + time.Nanosecond)
	r.watch.Now = func() time.Time { return past }
	if term := minHoldAfterTick(t, r, running); term.Seq != statelog.SeqUnbounded {
		t.Fatalf("a hold watched unrenewed past the %v bound reads %+v, want it "+
			"read past: a crashed holder pins the log until its ceiling",
			statelog.TrimHoldStale, term)
	}
}

// A STEP OF THE DUTY'S WALL CLOCK NEVER AGES A HOLD: the watch counts on its
// own clock, so a duty clock moved two minutes while the watch moved thirty
// seconds still reads the hold as live.
func TestAStepOfTheDutysWallClockNeverAgesAHold(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	running := pinOneLog(t, e, r)
	w0, t0 := time.Now(), time.Now().UTC()
	r.watch.Now = func() time.Time { return w0 }
	r.now = func() time.Time { return t0 }
	minHoldAfterTick(t, r, running)
	w1, t1 := w0.Add(30*time.Second), t0.Add(2*time.Minute)
	r.watch.Now = func() time.Time { return w1 }
	r.now = func() time.Time { return t1 }
	if term := minHoldAfterTick(t, r, running); !term.Known || term.Seq != 1 {
		t.Fatalf("after the duty's clock stepped two minutes and the watch's "+
			"thirty seconds the hold reads %+v, want it known at 1", term)
	}
}

// THE RETENTION DUTY READS ONE CLOCK, ITS ALARMS' AGES INCLUDED: every report,
// evaluation and tick reads [retention.clock], and so must the alarm tracker,
// or on a duty whose clock a case moves (the only way to reach a fence window
// or a log's first days) the evaluations and the ages disagree.
//
// Mutation: build the tracker on the wall clock again, and the age moves by
// the milliseconds the case takes.
func TestTheRetentionDutysAlarmAgesAreOnItsOwnClock(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	at := time.Date(2041, 3, 9, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return at }
	r.beat(t.Context())
	before, up := r.alarms.Firing()[statelog.KindBackupAge]
	if !up {
		t.Fatalf("a node that has never backed up raised no %s, so there is no "+
			"alarm to age: %v", statelog.KindBackupAge, r.alarms.Firing())
	}
	r.now = func() time.Time { return at.Add(5 * time.Hour) }
	after := r.alarms.Firing()[statelog.KindBackupAge]
	if got := after - before; got != 5*time.Hour {
		t.Errorf("five hours on the duty's clock aged %s by %s, want five hours — "+
			"the tracker reads another clock", statelog.KindBackupAge, got)
	}
}

// A LOG PAST ITS CENSUS NAMES ITS OWN CEILING FIELD, and no other log's —
// every log a read appends a barrier to, the field read from the register's
// own declaration: the identity estate's is `stream.iam_log_max_bytes`, sized
// from headcount and sign-ins, not the mutation log's.
func TestALogPastItsCensusNamesItsOwnCeilingField(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	recorder, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	// THE CEILING EACH LOG'S STREAM HOLDS, which a log whose census counts
	// readers of its own is sized by ([clientBarriers]).
	held := map[string]int64{}
	for _, running := range e.core.Load().log.running() {
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read %s's stream: %v", running.domain.Name(), err)
		}
		held[running.domain.Name()] = int64(stats.MaxBytes)
	}
	want := map[string]string{}
	for _, entry := range register() {
		if entry.Barrier == nil {
			continue
		}
		name := entry.Domain.Name()
		want[name] = entry.Ceiling(config.Stream{}, 0).Field
		// Past twice the log's own census as its domain declares it (and
		// past a declared zero on its first barrier), with the readers its
		// own sizing counts: the code log's git clients, a share of its
		// stream's ceiling at the min_age the duty reads. Left out, the code
		// log stays under its census and its line is never read.
		census := statelog.Census{Reads: *entry.Reads, Seats: 1}
		if clients := clientBarriers(name); clients != nil {
			census.Clients = clients(held[name], config.TrackerRetention{}.MinAge())
		}
		recorder.Add(metrics.StatelogBarriersApplied, uint64(3*census.Expected()+1),
			metrics.Attrs{"domain": name, "stream": entry.Domain.Stream().Name})
	}
	if len(want) < 9 {
		t.Fatalf("%d registered log(s) take barriers, want at least the tracker's, "+
			"the knowledge base's, the identity estate's, the artifacts log's, the "+
			"artifact datastore's, the assistant's, chat's, the executor log's and the "+
			"code log's: %v",
			len(want), want)
	}
	r := onDutysClock(&retention{state: e.core.Load().log, fleet: e.backends.Fleet, nodeID: "node-a",
		metrics: recorder, seats: func() int { return 1 }})
	report := r.Report(t.Context())
	got := map[string]string{}
	for _, alarm := range report.Alarms {
		if alarm.Kind == statelog.KindCensusDrift {
			for _, d := range alarm.Domains {
				for _, domain := range d.Domains {
					got[domain] = d.Detail
				}
			}
		}
	}
	for domain, field := range want {
		detail, past := got[domain]
		if !past {
			t.Errorf("%s took past twice its census and census_drift does not "+
				"name it: %v", domain, got)
			continue
		}
		if !strings.Contains(detail, "`"+field+"`") {
			t.Errorf("%s's line is %q, want it to name its own ceiling `%s`",
				domain, detail, field)
		}
		for other, otherField := range want {
			if other != domain && otherField != field && strings.Contains(detail, otherField) {
				t.Errorf("%s's line is %q, which names %s's ceiling", domain, detail, other)
			}
		}
	}
}

// THE SEARCH ALARMS' INPUTS ARE ACTUALLY FED: `search_scoped` and
// `search_slow` are properties of this node's answers, readable only off a
// [statelog.Reading]; unrecorded, both stay silent, indistinguishable from a
// healthy node.
func TestTheSearchAlarmsReadWhatTheAnswersActuallyCovered(t *testing.T) {
	t.Parallel()
	recorder, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	e := &Engine{metrics: recorder}

	// Four answers: one over part of the corpus, three complete.
	e.reportSearch(search.Answer{BucketsAnswered: 64}, 10*time.Millisecond)
	e.reportSearch(search.Answer{BucketsAnswered: 64}, 12*time.Millisecond)
	e.reportSearch(search.Answer{
		BucketsAnswered: 32, BucketsMissing: 32, Absent: []string{"node-b"},
	}, 15*time.Millisecond)
	e.reportSearch(search.Answer{BucketsAnswered: 64}, 11*time.Millisecond)

	r := onDutysClock(&retention{metrics: recorder})
	var reading statelog.Reading
	r.observed(&reading, r.measures().window())

	if got := reading.SearchScopedFraction; got != 0.25 {
		t.Errorf("one of four answers was over part of the corpus and the "+
			"reading says %.3f — a fraction nobody counts is an alarm that "+
			"never fires", got)
	}
	if reading.SearchP95 <= 0 {
		t.Error("four measured searches left the p95 at zero, so `search_slow` " +
			"has no input and cannot fire")
	}

	// AND THE ALARM TABLE FIRES ON THEM: a field filled in and never read
	// is the same silence.
	if !firedKind(statelog.Evaluate(reading), statelog.KindSearchScoped) {
		t.Error("search_scoped did not fire on a reading that says it should")
	}
}

// A PERCENTILE INSIDE ITS BUDGET FIRES NOTHING, AND ONE PAST IT FIRES. A
// histogram's quantile is the upper boundary of its bucket, so an alarm whose
// budget is not a boundary fires just past the boundary below it. Each
// instrument is recorded at four fifths of its budget (past that boundary
// under powers of two) and then just past it.
//
// Mutation: put back a boundary set without the budgets in it, and the four
// fifths fire.
func TestAPercentileInsideItsBudgetFiresNothing(t *testing.T) {
	t.Parallel()
	answer := search.Answer{BucketsAnswered: 64}
	for _, tc := range []struct {
		kind   statelog.Kind
		budget time.Duration
		record func(*Engine, *metrics.Recorder, time.Duration)
	}{
		{statelog.KindBarrierSlow, statelog.ReadBudget / 4, func(_ *Engine, r *metrics.Recorder, d time.Duration) {
			r.Observe(metrics.StatelogBarrierDuration, d, metrics.Attrs{"domain": "tracker"})
		}},
		{statelog.KindSearchSlow, statelog.InteractiveSearchTarget, func(e *Engine, _ *metrics.Recorder, d time.Duration) {
			e.reportSearch(answer, d)
		}},
		{statelog.KindPoolStarved, statelog.PoolWaitAlarm, func(_ *Engine, r *metrics.Recorder, d time.Duration) {
			r.Observe(metrics.StorePoolWait, d, metrics.Attrs{"file": "node"})
		}},
	} {
		for _, arm := range []struct {
			took  time.Duration
			fires bool
		}{
			{tc.budget * 4 / 5, false},
			{tc.budget + time.Millisecond, true},
		} {
			t.Run(fmt.Sprintf("%s at %v", tc.kind, arm.took), func(t *testing.T) {
				t.Parallel()
				recorder, err := metrics.New()
				if err != nil {
					t.Fatalf("recorder: %v", err)
				}
				e := &Engine{metrics: recorder}
				for range 20 {
					tc.record(e, recorder, arm.took)
				}
				var reading statelog.Reading
				r := onDutysClock(&retention{metrics: recorder})
				window := r.measures().window()
				r.measures().read(t.Context(), &reading, time.Now(), window)
				r.observed(&reading, window)
				if fired := firedKind(statelog.Evaluate(reading), tc.kind); fired != arm.fires {
					t.Errorf("every observation at %v against a %v budget: %s fired = %v, want %v — the "+
						"percentiles read as barrier %v, search %v, pool wait %v", arm.took,
						tc.budget, tc.kind, fired, arm.fires, reading.BarrierP95, reading.SearchP95,
						reading.PoolWaitP95)
				}
			})
		}
	}
}

// THE PROSE NAMES THE TARGET THE SCANS ARE HELD TO: the metrics catalogue
// (which cannot import the alarm table) and the search guide state it in
// words, so a retune of statelog.InteractiveSearchTarget fails here rather
// than leaving an operator reading a target no alarm uses.
func TestTheScanTargetIsStatedAsTheAlarmHoldsIt(t *testing.T) {
	t.Parallel()
	if statelog.InteractiveSearchTarget != time.Second {
		t.Fatalf("the prose calls the target a second; it is %v: say there what it is, and here",
			statelog.InteractiveSearchTarget)
	}
	var shows string
	for _, in := range metrics.Catalogue() {
		if in.Name == metrics.TrackerSearchScanDuration {
			shows = in.Shows
		}
	}
	for _, want := range []string{"held to a second at p95 (`search_slow`)"} {
		if !strings.Contains(shows, want) {
			t.Errorf("%s's catalogue entry does not say %q: %s", metrics.TrackerSearchScanDuration, want, shows)
		}
	}
	path := filepath.Join(sourcetree.Root(t), "docs", "guides", "search.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	guide := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{"over their one-second p95 target"} {
		if !strings.Contains(guide, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
}

// THE SEARCH ROSTER IS WHO IS ALIVE, NOT WHO HELD THE LOG BACK: a position row
// outlives a node gone for hours (the trim must still wait for it), while a
// presence lease expires. A dead node on the roster is handed a bucket range
// nobody scans, so every search reports a partial answer while its row lasts.
func TestTheSearchRosterIsWhoIsAliveRatherThanWhoHeldTheLogBack(t *testing.T) {
	t.Parallel()
	backend := coordmem.New()
	lister := &countingLister{Backend: backend}
	view, err := coord.NewLeaseView(lister, coord.ClassNode,
		coord.ViewOptions{Every: time.Hour, Trust: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{backends: &Backends{Coord: backend}, dataView: view}

	for _, id := range []string{"node-b", "node-a"} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(id),
			coord.AcquireOptions{
				Owner: id + ":1", TTL: time.Minute,
				Meta: map[string]any{"roles": []string{"data", "seats"}},
			}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	// AND ONE THAT IS ALIVE AND HOLDS NOTHING: with no index, a roster
	// counting it hands it a range nobody scans, as for a dead node.
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("agent-1"),
		coord.AcquireOptions{
			Owner: "agent-1:1", TTL: time.Minute,
			Meta: map[string]any{"roles": []string{"seats"}},
		}); err != nil {
		t.Fatalf("register the stateless node: %v", err)
	}
	// AND ONE THAT IS GONE: its lease expired, though the positions
	// register would still name it.
	if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("node-dead"),
		coord.AcquireOptions{
			Owner: "node-dead:1", TTL: time.Nanosecond,
			Meta: map[string]any{"roles": []string{"data", "seats"}},
		}); err != nil {
		t.Fatalf("register the dead node: %v", err)
	}

	// UNKNOWN UNTIL THE VIEW HAS LISTED, never an empty fleet: a search
	// handed an empty roster would take every bucket and report complete.
	if _, err := e.dataRoster(t.Context()); !errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("a roster read before the view listed answered %v, want unknown", err)
	}
	e.startDataView(t.Context())
	t.Cleanup(e.stopWatchingDataNodes)
	var roster []string
	deadline := time.Now().Add(5 * time.Second)
	for {
		if roster, err = e.dataRoster(t.Context()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("roster: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// AND EVERY LATER READ IS ANSWERED FROM MEMORY: a listing per search
	// and per tool call is an O(fleet) coordination-store read each.
	for range 50 {
		if _, err := e.dataRoster(t.Context()); err != nil {
			t.Fatalf("roster: %v", err)
		}
	}
	if got := lister.calls.Load(); got != 1 {
		t.Fatalf("fifty roster reads listed the fleet %d times, want once", got)
	}
	slices.Sort(roster)
	if want := []string{"node-a", "node-b"}; !slices.Equal(roster, want) {
		t.Fatalf("the roster is %v, want %v — a node on it that cannot answer "+
			"costs every search a bucket range nobody scans", roster, want)
	}

	// AND THE DIVISION OVER IT COVERS THE CORPUS EXACTLY ONCE, which is
	// what makes the roster the input rather than a display value.
	covered := 0
	for _, a := range search.Divide(roster) {
		covered += a.Shards.Width()
	}
	if covered != search.SearchShards {
		t.Fatalf("the roster divides into %d buckets, not %d", covered,
			search.SearchShards)
	}
}

// AN ALARM THAT CANNOT GO OUT IS AN ALARM AN OPERATOR LEARNS TO IGNORE. Each
// reading here is a threshold, which latches against a counter that only
// grows: from [metrics.Recorder.Read]'s cumulative totals one partial search
// lights `search_scoped` for the life of the process, and one slow
// observation makes `search_slow` or `barrier_slow` permanent. Hence
// [metrics.Window]: `crewlet retention status` derives its exit code from
// these, so a latched alarm is a cron that fires for ever.
//
// THE ASSERTION IS THAT TIME PASSING CLEARS IT, so the clock is injected
// rather than waited out.
func TestAnAlarmClearsOnceItsHourRollsOutOfTheWindow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	recorder, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	recorder = recorder.WithClock(func() time.Time { return at })
	e := &Engine{metrics: recorder}
	r := onDutysClock(&retention{metrics: recorder})

	// One partial search, and three complete ones, all in one hour.
	e.reportSearch(search.Answer{BucketsAnswered: 32, BucketsMissing: 32,
		Absent: []string{"node-b"}}, 11*time.Millisecond)
	for range 3 {
		e.reportSearch(search.Answer{BucketsAnswered: 64}, 10*time.Millisecond)
	}

	var lit statelog.Reading
	r.observed(&lit, r.measures().window())
	if lit.SearchScopedFraction <= 0 {
		t.Fatal("a partial search left the fraction at zero, so this case " +
			"proves nothing about clearing")
	}
	if !firedKind(statelog.Evaluate(lit), statelog.KindSearchScoped) {
		t.Fatal("search_scoped did not fire on a partial search")
	}

	// A DAY LATER WITH NOTHING SINCE. The hour that held it has rolled out.
	at = at.Add(metrics.Buckets*time.Hour + time.Hour)
	var cleared statelog.Reading
	r.observed(&cleared, r.measures().window())
	if cleared.SearchScopedFraction != 0 {
		t.Errorf("SearchScopedFraction = %.3f a day after the last partial "+
			"search, so the alarm is reading a cumulative counter and can "+
			"never go out", cleared.SearchScopedFraction)
	}
	if firedKind(statelog.Evaluate(cleared), statelog.KindSearchScoped) {
		t.Error("search_scoped is still lit a day after the search that lit it")
	}
	if cleared.SearchP95 != 0 {
		t.Errorf("SearchP95 = %v a day after the last search, so `search_slow` "+
			"is reading a maximum with no window", cleared.SearchP95)
	}
}

// firedKind reports whether an evaluation raised one alarm.
func firedKind(alarms []statelog.Alarm, want statelog.Kind) bool {
	for _, a := range alarms {
		if a.Kind == want {
			return true
		}
	}
	return false
}

// backupAlarms is each log's `backup_age` detail from one report, by domain:
// the entries of the one alarm the kind raises ([statelog.Alarm.Domains]).
func backupAlarms(t *testing.T, report statelog.Report) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, a := range report.Alarms {
		if a.Kind != statelog.KindBackupAge {
			continue
		}
		if len(a.Domains) == 0 {
			t.Fatalf("backup_age reads %q and names no log", a.Detail)
		}
		for _, d := range a.Domains {
			for _, domain := range d.Domains {
				out[domain] = d.Detail
			}
		}
	}
	return out
}

// everyLog is the stream of every log a running node holds, by domain.
func everyLog(s *stateLog) map[string]string {
	out := map[string]string{}
	for _, running := range s.running() {
		out[running.domain.Name()] = running.spec.Name
	}
	return out
}

// coveringEvery is a node's verified backup reaching every stream in logs.
func coveringEvery(owner string, at time.Time, logs map[string]string) coord.BackupPoint {
	p := coord.BackupPoint{Owner: owner, At: provedAt(at), Verified: true,
		Streams: map[string]coord.Position{}}
	for _, stream := range logs {
		p.Streams[stream] = coord.Position{Stream: stream, Seq: 1}
	}
	return p
}

// A COMPANY WITH NO BACKUP HANDS IN AN ABSENCE, NOT A FABRICATED AGE — on every
// log, by name. The alarm must fire (`backup_floor` refuses until a backup
// exists, so such a company never trims), but on the absence: an age filled in
// to reach the threshold names a backup nobody took, beside a trim term saying
// none was recorded. And not before its logs are as old as the policy: a new
// company is owed none yet.
//
// Mutation: leave out when a log was made, and the first report raises it.
func TestANodeWithNoBackupReportsTheAbsenceRatherThanAnAge(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	s := e.core.Load().log
	logs := everyLog(s)
	if len(logs) == 0 {
		t.Fatal("the node runs no log, so this case evaluates nothing")
	}
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: "node-a"})
	if young := backupAlarms(t, r.Report(t.Context())); len(young) != 0 {
		t.Errorf("a node made just now raised backup_age: %v", young)
	}

	owed := time.Now().UTC().Add(r.cfg.BackupMaxAge() + time.Hour)
	r.now = func() time.Time { return owed }
	none := r.Report(t.Context())
	fired := backupAlarms(t, none)
	for domain := range logs {
		detail, ok := fired[domain]
		if !ok {
			t.Errorf("%s has no backup and raised no backup_age — the trim will "+
				"not advance it until one exists (alarms %v)", domain, none.Alarms)
			continue
		}
		if strings.Contains(detail, " old") {
			t.Errorf("%s: detail = %q names an age for a backup that does not exist",
				domain, detail)
		}
	}
	for _, d := range none.Domains {
		if !d.BackupAt.IsZero() {
			t.Errorf("%s reports a backup taken at %v, and none was", d.Domain, d.BackupAt)
		}
	}

	// AND A REAL BACKUP IS STILL MEASURED, per log, so the absence above is
	// the state rather than a field nothing fills.
	taken := owed.Add(-2 * time.Hour)
	if err := e.backends.Fleet.PutBackupPoint(t.Context(),
		coveringEvery("node-a", taken, logs)); err != nil {
		t.Fatal(err)
	}
	report := r.Report(t.Context())
	if got := backupAlarms(t, report); len(got) != 0 {
		t.Errorf("every log is inside its backup policy and raised %v", got)
	}
	for _, d := range report.Domains {
		if !d.BackupAt.Equal(taken) {
			t.Errorf("%s reports its backup at %v, want %v", d.Domain, d.BackupAt, taken)
		}
	}
}

// THE ALARM AGES THE BACKUP THE TRIM COUNTS, under the operator's own policy:
// under `backup_floor: operator` the trim ignores the nodes' own copies, so an
// alarm aging any owner's newest point shows green beside a trim that cannot
// move — the one state the alarm exists to name.
func TestTheBackupAlarmAgesThePointThePolicyCounts(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	s := e.core.Load().log
	logs := everyLog(s)
	// On logs a day old, which are owed a backup by now.
	owed := time.Now().UTC().Add(config.TrackerRetention{}.BackupMaxAge() + time.Hour)
	if err := e.backends.Fleet.PutBackupPoint(t.Context(),
		coveringEvery("node-a", owed.Add(-time.Hour), logs)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		floor config.BackupFloor
		fires bool
	}{
		// The node's own copy an hour ago is inside the default day.
		{config.BackupFloorEngine, false},
		// Nobody acknowledged anything, so no log has a counted backup.
		{config.BackupFloorOperator, true},
	} {
		r := onDutysClock(&retention{state: s, fleet: e.backends.Fleet, nodeID: "node-a",
			cfg: config.TrackerRetention{BackupFloor: c.floor}, now: func() time.Time { return owed }})
		fired := backupAlarms(t, r.Report(t.Context()))
		for domain := range logs {
			if _, got := fired[domain]; got != c.fires {
				t.Errorf("backup_floor %s: %s backup_age fired=%v, want %v — the "+
					"alarm must age the point the trim counts", c.floor, domain,
					got, c.fires)
			}
		}
	}
}

// EACH LOG IS TRIMMED AND AGED BY ITS OWN ACKNOWLEDGEMENT: under
// `backup_floor: operator` the operator acknowledges one log at a time, so a
// later acknowledgement must not replace an earlier one. Every log the node
// runs is acknowledged in turn through the register, and each must be
// trimmable at its own reach and aged by its own instant.
func TestEachLogIsTrimmedAndAgedByItsOwnAcknowledgement(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	s := e.core.Load().log
	logs := everyLog(s)
	if len(logs) < 2 {
		t.Fatalf("the node runs %v, and acknowledging one log proves nothing "+
			"about a second", logs)
	}
	r := onDutysClock(&retention{state: s, fleet: e.backends.Fleet, nodeID: "node-a",
		cfg: config.TrackerRetention{BackupFloor: config.BackupFloorOperator}})
	acknowledge := func(stream string, seq uint64, at time.Time) {
		t.Helper()
		if err := e.backends.Fleet.PutBackupPoint(t.Context(), coord.BackupPoint{
			Owner: coord.OperatorBackupOwner, At: provedAt(at), Verified: true,
			Streams: map[string]coord.Position{stream: {Stream: stream, Seq: seq}},
		}); err != nil {
			t.Fatalf("acknowledge %s: %v", stream, err)
		}
	}

	now := time.Now().UTC()
	type ack struct {
		seq uint64
		at  time.Time
	}
	want := map[string]ack{}
	var i int
	for _, domain := range slices.Sorted(maps.Keys(logs)) {
		i++
		want[domain] = ack{seq: uint64(100 * i), at: now.Add(-time.Duration(i) * time.Minute)}
		acknowledge(logs[domain], want[domain].seq, want[domain].at)
	}

	shared, err := r.read(t.Context())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for domain, stream := range logs {
		seq, at, _, have := r.backupTerm(shared.backups, stream, statelog.MaxGeneration, false)
		if !have {
			t.Errorf("%s: the backup term has no backup after every log was "+
				"acknowledged in turn — a later acknowledgement withdrew this one",
				domain)
			continue
		}
		if seq != want[domain].seq || !at.Equal(provedAt(want[domain].at)) {
			t.Errorf("%s: the term reaches %d at %v, want its own acknowledgement's "+
				"%d at %v", domain, seq, at.Shown(), want[domain].seq, want[domain].at)
		}
	}
	report := r.Report(t.Context())
	if got := backupAlarms(t, report); len(got) != 0 {
		t.Errorf("every log was acknowledged minutes ago and backup_age fired: %v", got)
	}
	for _, d := range report.Domains {
		if !d.BackupAt.Equal(want[d.Domain].at) {
			t.Errorf("%s reports its backup at %v, want its own acknowledgement's %v",
				d.Domain, d.BackupAt, want[d.Domain].at)
		}
	}

	// ONE LOG'S ACKNOWLEDGEMENT GOES STALE, and the alarm names that log
	// alone: the others' fresh acknowledgements are not its age.
	stale := slices.Sorted(maps.Keys(logs))[0]
	acknowledge(logs[stale], want[stale].seq, now.Add(-30*time.Hour))
	fired := backupAlarms(t, r.Report(t.Context()))
	if len(fired) != 1 || !strings.Contains(fired[stale], "30h") {
		t.Errorf("after %s's acknowledgement aged past the policy backup_age "+
			"fired %v, want %s alone at its own 30h", stale, fired, stale)
	}
}

// THE REPORT SHOWS A DOMAIN'S TRIM FLOOR ONLY FROM A ROW AT THAT DOMAIN'S OWN
// GENERATION: the row is a conclusion about one number space, and just after a
// reanchor it is the OLD stream's. Every other reader of the row (the write
// fence, readiness, the trim) reads another generation's row as no floor at
// all, and so does the report.
func TestTheRetentionReportShowsOnlyAFloorAtTheDomainsGeneration(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	// THE ENGINE'S OWN TRIM DUTY IS ENDED FIRST: its first tick can land
	// after the reanchor below and publish a floor at the pages log's NEW
	// generation, failing the case for a reason other than the rule.
	e.stopRetention()
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: "node-a"})
	trackerName, pagesName := worklet.Domain{}.Name(), doclet.Domain{}.Name()

	// A FLOOR AT EACH DOMAIN'S CURRENT GENERATION, blocked, so every field
	// the row carries is one the report could show.
	for _, name := range []string{trackerName, pagesName} {
		gen := s.Domain(name).runner.Committed().Generation
		if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{
			Domain: name, Generation: gen, Floor: 918_100_000,
			RemovedFrom: s.Domain(name).runner.StreamCreatedAt(),
			BlockedBy:   string(statelog.TermBackupFloor),
			Terms: []coord.TrimTerm{{
				Name: string(statelog.TermBackupFloor), Known: false,
			}},
		}); err != nil {
			t.Fatalf("publish %s's floor: %v", name, err)
		}
	}

	// THE PAGES LOG IS REBUILT AND RE-ANCHORED, which moves the pages domain
	// to the next generation and leaves its published row behind it.
	rebuildLog(t, js, s.Domain(pagesName).spec)
	s.publishPositions(t.Context())
	stream := s.Domain(pagesName).spec.Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	live := view.CreatedAt
	if _, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(live), By: reanchorOperator,
	}); err != nil {
		t.Fatalf("Reanchor: %v", err)
	}

	// WHAT THE REANCHOR LEFT, then each of the two that hide it alone: the number, as a
	// reanchor that keeps its stream leaves one behind, and the stream, at this number.
	left, found, err := e.backends.Fleet.Floor(t.Context(), pagesName)
	if err != nil || !found {
		t.Fatalf("read the pages floor: %v, %v", found, err)
	}
	behind, deleted := left, left
	behind.RemovedFrom, deleted.Generation = live, 1
	for name, floor := range map[string]coord.TrimFloor{
		"left by the reanchor": left, "of the generation before": behind, "of the deleted stream": deleted,
	} {
		if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, floor); err != nil {
			t.Fatalf("%s: publish the pages floor: %v", name, err)
		}
		report := r.Report(t.Context())
		rows := map[string]statelog.DomainReport{}
		for _, d := range report.Domains {
			rows[d.Domain] = d
		}
		if got := rows[trackerName]; got.TrimFloor != 918_100_000 || got.BlockedBy == "" ||
			got.TrimFloorState != statelog.TrimFloorPublished {
			t.Errorf("%s: the tracker's row is %+v, want its own generation's floor and "+
				"blocking term", name, got)
		}
		got := rows[pagesName]
		if got.Generation != 1 {
			t.Fatalf("%s: the pages row is at generation %d, want 1 after the reanchor", name, got.Generation)
		}
		// AND IT SAYS SO, rather than leaving zeros that read as "floor 0 · advancing".
		if got.TrimFloor != 0 || got.TrimTo != 0 || got.BlockedBy != "" || len(got.Terms) != 0 ||
			!got.BlockedSince.IsZero() || got.TrimFloorState != statelog.TrimFloorNoneAtGeneration {
			t.Errorf("%s: the pages row is %+v — another number space's floor beside the "+
				"adopted stream's sequences", name, got)
		}
		if slices.Contains(report.Blocked(), pagesName) {
			t.Errorf("%s: the report calls the pages trim blocked on a conclusion about "+
				"another number space", name)
		}
		// NO TERMS ARE AN EMPTY LIST: null crashed both retention screens.
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), `"terms":[]`) {
			t.Errorf("%s: the pages row encodes %s, want an empty terms list", name, encoded)
		}
	}
}

// A REPORT THAT COULD NOT READ A LOG'S EVICTIONS SAYS SO ON THAT LOG'S ROW. An
// unread log contributes no tombstone, which keeps COUNTED on the trim's
// conservative side but shows every node as not evicted there; read as a fact,
// that is a readmission, and the dashboard offers "Evict…" again — a second
// record on every log, re-dating the first.
func TestTheRetentionReportSaysWhichLogsEvictionsItCouldNotRead(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	closed := storetest.OpenNode(t, filepath.Join(t.TempDir(), "closed.db"), store.Options{})
	t.Cleanup(func() { _ = closed.Close() })
	if err := closed.CloseReplicated(); err != nil {
		t.Fatalf("close its replicated estate: %v", err)
	}
	for name, tc := range map[string]struct {
		db     *store.DB
		unread bool
	}{
		"rows that were read":                            {e.backends.Store, false},
		"an estate closed for an adoption or a shutdown": {closed, true},
		"no store at all":                                {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, db: tc.db, nodeID: "node-a"})
			report := r.Report(t.Context())
			if len(report.Domains) == 0 {
				t.Fatal("the report carries no domain rows, so this case shows nothing")
			}
			identity := 0
			for _, d := range report.Domains {
				claims := s.Domain(d.Domain).domain.ClaimsIdentity()
				if claims {
					identity++
				}
				// ONLY A LOG THAT CARRIES EVICTIONS CAN HAVE LEFT THEM UNREAD.
				if want := tc.unread && claims; d.EvictionsUnreadable != want {
					t.Errorf("%s's row says evictions_unreadable %v, want %v",
						d.Domain, d.EvictionsUnreadable, want)
				}
				encoded, err := json.Marshal(d)
				if err != nil {
					t.Fatal(err)
				}
				if on := strings.Contains(string(encoded), `"evictions_unreadable":true`); on != d.EvictionsUnreadable {
					t.Errorf("%s's row encodes %s", d.Domain, encoded)
				}
			}
			if identity == 0 {
				t.Fatal("no domain claims identity, so this case shows nothing")
			}
		})
	}
}

// A DOMAIN THIS NODE REFUSES SAYS SO ON THE REPORT, NAMING THE FINDING: the
// retention guide sends an operator to `crewlet retention status` to find a
// recreated log, "shows the domain as not ready, naming the recreation".
func TestTheRetentionReportNamesARecreatedLog(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	s := e.core.Load().log
	e.stopRetention()
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: "node-a"})
	pagesName := doclet.Domain{}.Name()

	rebuildLog(t, js, s.Domain(pagesName).spec)
	s.publishPositions(t.Context())

	report := r.Report(t.Context())
	for _, d := range report.Domains {
		if d.Domain != pagesName {
			if d.NotReady != nil {
				t.Errorf("%s, whose log nobody touched, reports not ready: %+v",
					d.Domain, d.NotReady)
			}
			continue
		}
		if d.NotReady == nil {
			t.Fatalf("the rebuilt pages log is reported ready: %+v", d)
		}
		if d.NotReady.Code != string(statelog.RefuseWrongStream) ||
			!slices.Contains(d.NotReady.Causes, statelog.CauseRecreated) {
			t.Errorf("the rebuilt pages log reports %+v, want wrong_stream naming "+
				"the recreation", d.NotReady)
		}
		if !strings.Contains(d.NotReady.Detail, "created at") {
			t.Errorf("the refusal's sentence does not name the creation instants: %s",
				d.NotReady.Detail)
		}
		return
	}
	t.Fatal("the report carries no pages row")
}

// countingLister counts the listings a view makes of the store.
type countingLister struct {
	coord.Backend
	calls atomic.Int64
}

func (c *countingLister) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	c.calls.Add(1)
	return c.Backend.ListLive(ctx, class)
}

// THE REPORT LISTS THE PRESENCE LEASES ONCE, and takes its counted mark from
// that listing: the live data nodes are both who is live and who every log's
// counted set counts. A second listing costs every tick a certified round trip
// and can disagree with the first about who is there. One that failed is said to
// have: a report that names no node live would have every one of them gone. WHO WAS
// REMOVED is on their rows: a readmission of one is refused.
func TestTheReportListsPresenceOnce(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	e.stopRetention()
	lister := &countingLister{Backend: e.backends.Coord}
	if _, _, err := lister.TryAcquire(t.Context(), coord.NodeResource("node-joiner"), coord.AcquireOptions{
		Owner: "node-joiner:1", TTL: standInLease, Meta: map[string]any{"roles": []string{"data"}},
	}); err != nil {
		t.Fatal(err)
	}
	asksFor(t, e.backends.Fleet, nil, "node-joiner")
	looks := &Engine{id: e.id, backends: &Backends{Coord: lister, Fleet: e.backends.Fleet}}
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: "node-a", where: looks.whereAll})
	report := r.Report(t.Context())
	if n := lister.calls.Load(); n != 1 {
		t.Errorf("one report listed the presence leases %d times, want once", n)
	}
	i := slices.IndexFunc(report.Nodes, func(n statelog.NodeReport) bool { return n.NodeID == "node-joiner" })
	if i < 0 {
		t.Fatalf("the report has no row of a live data node: %+v", report.Nodes)
	}
	if node := report.Nodes[i]; !node.Counted || !node.Live || node.Removal == "" {
		t.Errorf("a live data node with no position that somebody removes is marked counted %v, live %v, removal %q; want all three",
			node.Counted, node.Live, node.Removal)
	}
	lost := func(context.Context) (fleetWhere, error) { return fleetWhere{}, errStoreDown }
	unread := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: "node-a", where: lost})
	if !report.PresenceReadable || unread.Report(t.Context()).PresenceReadable {
		t.Errorf("a report says %v that it could tell who is live, and want false only of the one that couldn't",
			report.PresenceReadable)
	}
}

// ONE DOMAIN'S UNREADABLE FLOOR STOPS THAT DOMAIN'S TRIM ALONE, on a real
// node's tick. The trim carries each domain's floor forward from its row, so a
// domain whose row nobody could ask for publishes and purges nothing; read as one
// listing, that row would stop every log's trim, and every log would grow
// toward its ceiling.
func TestOneDomainsUnreadableFloorStopsThatDomainsTrimAlone(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	unread := doclet.Domain{}.Name()
	fleet := silentFloor{back.Fleet, unread}
	// A ROW IS JUDGED BY WHO WROTE IT, NEVER BY WHEN: the node's own boot
	// tick publishes every floor and under load ends as late as the stop
	// that waits it out, so a time window passes its rows for this tick's.
	// Only this loop publishes under its own node id ([coord.TrimFloor.By]),
	// which must not be the node's.
	r := onDutysClock(&retention{fleet: fleet, state: e.core.Load().log, nodeID: "node-a",
		estate: func() statelog.ReadEstate { return e.core.Load().log.estate().Reader() },
		cfg:    config.TrackerRetention{MinAgeRaw: "1ns"}})
	if own := e.core.Load().log.nodeID; own == r.nodeID {
		t.Fatalf("the node is named %s, as this case's tick is, so its boot tick's "+
			"rows would pass for this tick's", own)
	}
	r.tick(t.Context())

	for _, running := range e.core.Load().log.running() {
		name := running.domain.Name()
		if name == unread {
			continue
		}
		row, found, err := back.Fleet.Floor(t.Context(), name)
		if err != nil || !found || row.By != r.nodeID {
			t.Fatalf("%s's trim published (%+v, found %v, %v) on a tick beside a "+
				"knowledge base floor that does not read, want a row this tick wrote "+
				"as %s", name, row, found, err, r.nodeID)
		}
	}
	if row, found, err := back.Fleet.Floor(t.Context(), unread); err != nil ||
		(found && row.By == r.nodeID) {
		t.Fatalf("the knowledge base's trim published %+v over a floor it could not "+
			"read (%v)", row, err)
	}
}
