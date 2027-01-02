package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// muteFleet is a coordination store that answers no read of the backups, or of the trim floors, while it is told to.
type muteFleet struct {
	wrappedFleet
	backups, floors bool
}

func (f *muteFleet) BackupPoints(ctx context.Context) ([]coord.BackupPoint, error) {
	if f.backups {
		return nil, errStoreDown
	}
	return f.wrappedFleet.BackupPoints(ctx)
}

func (f *muteFleet) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if f.floors {
		return coord.TrimFloor{}, false, errStoreDown
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// AN ANSWER THAT NOBODY GAVE MOVES NO ALARM. What the report couldn't read is neither "none" nor 0: an alarm that
// stands goes on, in the report and for whoever is told, and one that doesn't isn't raised.
//
// Mutations: drop the error of the backups' read, or of the floors', and judge by what came with it.
func TestAnAnswerNobodyGaveMovesNoAlarm(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}.Name()
	blocked := func(t *testing.T, r *retention) {
		r.cfg.MinAgeRaw = "1ns" // So its first record is older than the window.
		if err := coordtest.SetFloor(t.Context(), r.fleet, coord.TrimFloor{
			Domain: identity, Generation: r.state.Domain(identity).runner.Committed().Generation, Floor: 1,
			BlockedBy: string(statelog.TermAgeFloor), BlockedSince: time.Now().UTC().Add(-60 * 24 * time.Hour),
			Terms:       []coord.TrimTerm{{Name: string(statelog.TermAgeFloor), Detail: "the leader did not answer"}},
			RemovedFrom: r.state.Domain(identity).runner.StreamCreatedAt(), At: time.Now().UTC(), By: coverageNodeID,
		}); err != nil {
			t.Fatalf("publish the blocked floor: %v", err)
		}
	}
	for name, tc := range map[string]struct {
		kind   statelog.Kind
		set    func(t *testing.T, e *Engine, r *retention)
		mute   func(*muteFleet)
		stands bool
	}{
		"the backups, each log backed up": {statelog.KindBackupAge,
			func(t *testing.T, e *Engine, _ *retention) { backUp(t, e) },
			func(f *muteFleet) { f.backups = true }, false},
		"the backups, none taken": {statelog.KindBackupAge, nil,
			func(f *muteFleet) { f.backups = true }, true},
		"the trim floors, one blocked": {statelog.KindTrimBlocked,
			func(t *testing.T, _ *Engine, r *retention) { blocked(t, r) },
			func(f *muteFleet) { f.floors = true }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := mixedNode(t)
			r := quietRetention(t, e)
			fleet := &muteFleet{wrappedFleet: r.fleet}
			r.fleet = fleet
			// A NODE A DAY OLD, whose logs are owed a backup by now.
			owed := time.Now().UTC().Add(r.cfg.BackupMaxAge() + time.Hour)
			r.now = func() time.Time { return owed }
			if tc.set != nil {
				tc.set(t, e, r)
			}
			standing := func() (said, told bool) {
				r.beat(t.Context())
				_, told = r.alarms.Firing()[tc.kind]
				return alarmed(r.Report(t.Context()), tc.kind), told
			}
			if said, told := standing(); said != tc.stands || told != tc.stands {
				t.Fatalf("with every answer %s stands in the report %v and for who is told %v, want %v", tc.kind, said, told, tc.stands)
			}
			tc.mute(fleet)
			if said, told := standing(); said != tc.stands || told != tc.stands {
				t.Errorf("without the answer %s stands in the report %v and for who is told %v, want %v as before", tc.kind, said, told, tc.stands)
			}
		})
	}
}

// A STORE THAT STAYS SILENT IS ITSELF SAID, by the heartbeat and in the report, and neither a file that can't be measured nor
// spend that can't be read counts as none.
//
// Mutations: never date what is unread; take a file nobody could measure for an empty one; leave out a log that wasn't read.
func TestWhatTheReportCouldNotReadIsNamed(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	r := quietRetention(t, e)
	fleet := &muteFleet{wrappedFleet: r.fleet, backups: true}
	r.fleet = fleet
	// A NODE MEASURES ITS CLOCK FIRST at its second heartbeat, which this case doesn't wait for.
	e.fleetTime.mu.Lock()
	e.fleetTime.record(clockReading{skew: &skewMeasure{nodes: 1, joined: true}}, "not measured here")
	e.fleetTime.mu.Unlock()
	at := time.Now().UTC()
	r.now = func() time.Time { return at }
	r.beat(t.Context())
	at = at.Add(statelog.FloorCacheStale + time.Second)
	r.beat(t.Context())
	rep := r.Report(t.Context())
	if len(rep.Unread) != 1 || rep.Unread[0].Source != statelog.SourceBackups || rep.Unread[0].Since.IsZero() ||
		!slices.Contains(rep.Unread[0].Alarms, statelog.KindBackupAge) {
		t.Errorf("the report names as unread %+v, want the backups since the first heartbeat without them", rep.Unread)
	}
	if _, told := r.alarms.Firing()[statelog.KindAlarmsUnjudged]; !told || !alarmed(rep, statelog.KindAlarmsUnjudged) {
		t.Error("a store silent for more than a minute is no alarm")
	}
	fleet.backups = false
	r.beat(t.Context())
	if rep := r.Report(t.Context()); len(rep.Unread) > 0 || alarmed(rep, statelog.KindAlarmsUnjudged) {
		t.Errorf("once it answers the report still says unread %+v, alarms %+v", rep.Unread, rep.Alarms)
	}

	// A LOG THAT CAN'T SAY HOW FAR IT GOES, as before its leader was ever heard, may be the one furthest behind.
	first := r.state.running()[0]
	was := first.unverified.Swap(true)
	rep = r.Report(t.Context())
	first.unverified.Store(was)
	if len(rep.Unread) != 1 || rep.Unread[0].Source != statelog.SourceLogStreams || !slices.Contains(rep.Unread[0].Alarms, statelog.KindApplyLag) ||
		!slices.Contains(rep.Unjudged, statelog.AlarmRef{Kind: statelog.KindApplyLag}) {
		t.Errorf("with a log that can't say how far it goes the report names as unread %+v and leaves %+v unjudged", rep.Unread, rep.Unjudged)
	}

	ended, end := context.WithCancel(t.Context())
	end()
	reading := statelog.Reading{At: at}
	r.measures().spendUnread(ended, &reading, at)
	if _, unread := reading.Unread[statelog.SourceSpend]; !unread {
		t.Error("spend that couldn't be read counts as none")
	}

	// ITS DIRECTORY IS A FILE FOR A MOMENT, so that no size under it can be read.
	dir := filepath.Dir(r.db.ReplicatedFile())
	aside := dir + "-aside"
	if err := os.Rename(dir, aside); err != nil {
		t.Fatal(err)
	}
	failed := os.WriteFile(dir, nil, 0o600)
	replica, files := r.replica(), statelog.Reading{}
	r.measures().space(&files, at)
	if err := errors.Join(failed, os.Remove(dir), os.Rename(aside, dir)); err != nil {
		t.Fatal(err)
	}
	if replica.StoreUnmeasured == "" || replica.WithinWindow() {
		t.Errorf("a store that couldn't be measured is reported as %+v", replica)
	}
	if _, unread := files.Unread[statelog.SourceStoreFile]; !unread {
		t.Error("a write-ahead log that couldn't be measured counts as empty")
	}
}

// THE LAST TOOL SERVER OR MODEL TAKEN OUT OF THE COMPANY TAKES ITS ALARMS WITH IT: that there is none left is an answer. Before
// a node has a company it's none, and what stood stands.
//
// Mutation: gather nothing for a company with none of them.
func TestACompanyWithNoneLeftEndsTheirAlarms(t *testing.T) {
	t.Parallel()
	c := mcpAlarmFixture(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	leases, fleet := coordmemory.New(), coordmemory.NewFleet()
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-a", Epoch: liveNode(t, leases, "node-a"),
		MCP: []coord.MCPServerStatus{{Server: "docs", Shared: true, Failed: 1, DownSince: now.Add(-time.Hour), Error: "exit status 1"}}}); err != nil {
		t.Fatal(err)
	}
	e := epochEngine(c)
	e.backends, e.testNode = &Backends{Coord: leases, Fleet: fleet}, "node-b"
	tracker := statelog.NewTracker(nil, func() time.Time { return now })
	beat := func() statelog.Report {
		in := statelog.ReportInputs{NodeID: "node-b", At: now}
		e.entriesReading(t.Context(), now, &in.Reading)
		rep := statelog.NewReport(in)
		rep.Alarms = tracker.Hold(t.Context(), rep.Alarms, rep.Unjudged)
		tracker.Observe(t.Context(), rep.Alarms, rep.Unjudged...)
		return rep
	}
	stands := func() (said, told bool) {
		said = alarmed(beat(), statelog.KindMCPServerFailing)
		_, told = tracker.Firing()[statelog.KindMCPServerFailing]
		return said, told
	}
	if said, told := stands(); !said || !told {
		t.Fatalf("premise: the server that is down is said %v and told %v", said, told)
	}
	e.epoch.current.Store(nil)
	if said, told := stands(); !said || !told {
		t.Errorf("without a company it is said %v and told %v, want it to stand", said, told)
	}
	none := *c.Config
	none.MCPServers, none.Providers.LLM = nil, nil
	e.epoch.current.Store(&Company{Config: &none, Org: c.Org})
	if said, told := stands(); said || told {
		t.Errorf("with no server left it is still said %v and told %v", said, told)
	}
	var r statelog.Reading
	e.entriesReading(t.Context(), now, &r)
	if !r.ModelsAt.Equal(now) || !r.MCPServersAt.Equal(now) || len(r.Models)+len(r.MCPServers) > 0 {
		t.Errorf("a company with neither is read as %+v at %v and %+v at %v, want none of either now", r.Models, r.ModelsAt, r.MCPServers, r.MCPServersAt)
	}
}

// DEAD LETTERS NOBODY COULD COUNT SINCE THE START ARE NOT NONE, so an alarm from before it stands; later ones go by the last
// count that answered.
//
// Mutations: read a silent broker as holding none; call a last count none.
func TestDeadLettersNobodyCountedAreUnread(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	box := &letterBox{}
	box.set(errStoreDown, queue.Kept{Seq: 1, StoredAt: now.Add(-time.Hour), Expires: now.Add(24 * time.Hour)})
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, nil)
	for _, step := range []struct {
		fail         error
		unread, kept bool
		letters      int
	}{{errStoreDown, true, false, 0}, {nil, false, false, 1}, {errStoreDown, true, true, 1}} {
		box.failing(step.fail)
		var feeds, inbound statelog.Reading
		letters := w.read(t.Context(), boxFeeds, now, &feeds)["tracker"]
		w.readInbound(t.Context(), now, &inbound)
		for of, r := range map[string]statelog.Reading{"feeds": feeds, "inbound": inbound} {
			if u, unread := r.Unread[statelog.SourceDeadLetters]; unread != step.unread || u.Kept != step.kept || len(letters) != step.letters {
				t.Errorf("with the broker answering %v the %s' are unread %v, on a last word %v, %d held; want %+v", step.fail, of,
					unread, u.Kept, len(letters), step)
			}
		}
	}
}

// unheardUnder is a dead-letter stream that doesn't answer for one subtree.
type unheardUnder struct {
	*letterBox
	under string
}

func (b unheardUnder) DeadLetterMarks(ctx context.Context, under string) (queue.Marks, error) {
	if under == b.under {
		return queue.Marks{}, errStoreDown
	}
	return b.letterBox.DeadLetterMarks(ctx, under)
}

// A FEED'S DEAD LETTERS THAT WERE READ ARE TOLD though the inbound group's weren't, which stay unjudged beside them.
//
// Mutation: hold both back until both are read.
func TestAFeedsDeadLettersAreToldBesideUnreadInboundOnes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	box := &letterBox{}
	box.set(nil, queue.Kept{Seq: 1, StoredAt: now.Add(-time.Hour), Expires: now.Add(24 * time.Hour)})
	w := newDeadLetterWatch(newDeadLetterLedger(unheardUnder{box, inboundLettersUnder}, nil), nil, nil)
	r := statelog.Reading{At: now}
	r.FeedDeadLetters = w.read(t.Context(), boxFeeds, now, &r)["tracker"]
	r.InboundDeadLetters = w.readInbound(t.Context(), now, &r)
	raised := slices.ContainsFunc(statelog.Evaluate(r), func(a statelog.Alarm) bool { return a.Kind == statelog.KindFeedDeadLettered })
	unjudged := slices.Contains(statelog.Unjudged(r), statelog.AlarmRef{Kind: statelog.KindInboundDeadLettered})
	if !raised || !unjudged {
		t.Errorf("with a feed's letter read and the inbound group silent: the feed's alarm raised %v, the group's unjudged %v, want both", raised, unjudged)
	}
}

// pendingFleet is a coordination store whose harness memory answers as it is told to.
type pendingFleet struct {
	wrappedFleet
	err error
}

func (f *pendingFleet) ListHarnessPending(context.Context, string) (coord.HarnessPendingListing, error) {
	return coord.HarnessPendingListing{}, f.err
}

func (f *pendingFleet) HarnessPendingBytes(context.Context) (int64, error) { return 0, f.err }

// HARNESS MEMORY THAT NOBODY COULD COUNT ENDS NO ALARM, and neither does a start, until the sweeps have shown whose duty the
// count is. Each step is a sweep as the node makes it, whose duty is asked of the same store: one that can't say whose it is
// leaves the alarm standing for as long as it can't. Only the word that it's another node's ends it here.
//
// Mutations: take a claim that failed for another node's, or one that a killed process left; forget the count that failed;
// leave it unjudged for good after a start; end it at the start; keep the sample once the duty is another's.
func TestHarnessMemoryNobodyCountedIsUnread(t *testing.T) {
	t.Parallel()
	fleet := &pendingFleet{}
	e := epochEngine(mcpAlarmFixture(t))
	e.backends = &Backends{Fleet: fleet}
	var holds, leftOver bool
	var unclaimed, unnamed error
	sweeps, err := maintenance.New(maintenance.Options{Jobs: e.harnessPendingJobs(),
		ClaimDuty: e.harnessDuty(func(context.Context) (bool, error) { return holds && unclaimed == nil, unclaimed },
			func(context.Context) (bool, error) { return leftOver, unnamed })})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	type said struct{ unread, kept, unasked bool }
	for _, step := range []struct {
		name                      string
		unswept, holds, leftOver  bool
		unclaimed, unnamed, count error
		after                     time.Duration
		want                      said
	}{
		{name: "before any sweep", unswept: true, want: said{unasked: true}},
		{name: "with no sweep for longer than two take", unswept: true, after: harnessPendingSampleFor + time.Minute},
		{name: "nobody says whose duty it is", unclaimed: errStoreDown, want: said{unread: true}},
		{name: "its own, by a process that was killed", leftOver: true, want: said{unasked: true}},
		{name: "for as long as that one's claim runs", leftOver: true, after: maintenanceDutyTTL, want: said{unasked: true}},
		{name: "not its own, and nobody says whose", unnamed: errStoreDown, want: said{unread: true}},
		{name: "another node's duty"},
		{name: "this node's, and the store silent", holds: true, count: errStoreDown, want: said{unread: true}},
		{name: "counted", holds: true},
		{name: "counted, then the store silent", holds: true, count: errStoreDown, want: said{unread: true, kept: true}},
		{name: "counted again", holds: true},
		{name: "then nobody says whose duty it is", holds: true, unclaimed: errStoreDown, want: said{unread: true, kept: true}},
		{name: "for two hours", holds: true, unclaimed: errStoreDown, after: 2 * time.Hour, want: said{unread: true}},
		{name: "counted once more", holds: true},
		{name: "then no sweep for two hours", unswept: true, after: 2 * time.Hour, want: said{unread: true}},
		{name: "counted a last time", holds: true},
		{name: "then another node's duty"},
	} {
		if !step.unswept {
			holds, leftOver, unclaimed, unnamed, fleet.err = step.holds, step.leftOver, step.unclaimed, step.unnamed, step.count
			if _, err := sweeps.Tick(t.Context()); (err != nil) != (step.count != nil) {
				t.Errorf("%s: the sweep ends with %v, want the count's own failure, %v", step.name, err, step.count)
			}
		}
		at := time.Now()
		if step.unswept && step.after == 0 {
			at = start
		}
		var r statelog.Reading
		e.harnessPendingReading(at.Add(step.after), &r)
		u, missed := r.Unread[statelog.SourceHarness]
		if got := (said{missed, u.Kept, r.HarnessMemoryUnasked}); got != step.want {
			t.Errorf("%s: it says %+v, want %+v", step.name, got, step.want)
		}
	}
	if e.harnessWaiting.Load() != nil {
		t.Error("with the duty another node's, this one still keeps its last count, and its gauges")
	}
	if maintenance.Interval > statelog.TrimInterval {
		t.Errorf("it is counted every %s, and `alarms_unjudged` waits for a second miss within %s", maintenance.Interval, statelog.TrimInterval)
	}

	// THE NODE'S OWN SWEEP ASKS THE SAME WAY: one that runs no such duty knows that it's another's.
	seats := &Engine{profile: placement.NodeProfile{ID: "n1", Roles: placement.Roles(placement.RoleSeats)}}
	if holds, err := seats.maintenanceDuty()(t.Context()); holds || err != nil || harnessSweep(seats.harnessSweepWent.Load()) != harnessElsewhere {
		t.Errorf("a node without the workers role claims the sweep %v, %v, and takes the count for %d, want another node's", holds, err, seats.harnessSweepWent.Load())
	}
	leases := coordmemory.New()
	n, err := node.New(node.Config{Queue: queuememory.New(), Coord: leases, NodeID: "n1", Owner: "n1:2",
		Seats: func() []placement.Seat { return nil },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() }})
	if err != nil {
		t.Fatal(err)
	}
	worker := &Engine{profile: placement.NodeProfile{ID: "n1", Roles: placement.Roles(placement.RoleWorkers)}, node: n,
		backends: &Backends{Coord: leases}}
	for _, c := range []struct {
		node, owner string
		want        harnessSweep
	}{{"n1", "n1:1", harnessLeftOver}, {"n2", "n2:1", harnessElsewhere}} {
		before := schedule.ClaimNamedDuty(leases, maintenanceDutyName, c.owner, c.node, maintenanceDutyTTL)
		if holds, err := before(t.Context()); !holds || err != nil {
			t.Fatalf("premise: %s claims the sweep: %v, %v", c.owner, holds, err)
		}
		if holds, err := worker.maintenanceDuty()(t.Context()); holds || err != nil || harnessSweep(worker.harnessSweepWent.Load()) != c.want {
			t.Errorf("beside %s's claim n1:2 claims the sweep %v, %v, and takes the count for %d, want %d", c.owner, holds, err,
				worker.harnessSweepWent.Load(), c.want)
		}
		if _, err := releaseDuty(leases, maintenanceDutyName, c.owner)(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// storeWithoutOne is a coordination store that answers everything but what it is told to keep silent about.
type storeWithoutOne struct {
	wrappedFleet
	silent statelog.Source
}

func (f *storeWithoutOne) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	if f.silent == statelog.SourceStatuses {
		return nil, errStoreDown
	}
	return f.wrappedFleet.NodeStatusRecords(ctx, read)
}

func (f *storeWithoutOne) StoreClock(ctx context.Context, bucket coord.BucketClock) (time.Time, error) {
	if f.silent == statelog.SourceStatusClock {
		return time.Time{}, errStoreDown
	}
	return f.wrappedFleet.StoreClock(ctx, bucket)
}

func (f *storeWithoutOne) ListOAuthGrants(ctx context.Context, family coord.GrantFamily) ([]coord.OAuthGrant, error) {
	if f.silent == statelog.SourceGrants {
		return nil, errStoreDown
	}
	return f.wrappedFleet.ListOAuthGrants(ctx, family)
}

func (f *storeWithoutOne) SandboxRuns(ctx context.Context) ([]coord.Record, error) {
	if f.silent == statelog.SourceRuns {
		return nil, errStoreDown
	}
	return f.wrappedFleet.SandboxRuns(ctx)
}

// WHAT THE MODELS, THE TOOL SERVERS AND THE RUNS ARE JUDGED BY IS NAMED where the store is silent about it: with nothing to go
// by since the start, and on the last word after one answer. The time has no last word, nor have the listings, which a node
// that read them once goes on hearing of.
//
// Mutations: leave out any one of them; judge a server's sign-in by grants that nobody read.
func TestWhatTheEntriesAreJudgedByIsNamedWhereItIsSilent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for source, kept := range map[statelog.Source]bool{statelog.SourceStatuses: true, statelog.SourceStatusClock: false,
		statelog.SourceGrants: true, statelog.SourceRuns: true, statelog.SourceToolLists: false} {
		c := companyFor(t, needsDoc(onTheHost, "    llm: claude", ""))
		c.Config.MCPServers = []config.MCPServer{{Name: "docs", Command: "docs-mcp"},
			{Name: "crm", URL: "https://crm.example.com/mcp", OAuth: &config.MCPOAuth{}}}
		leases, fleet := coordmemory.New(), &storeWithoutOne{coordmemory.NewFleet(), source}
		liveNode(t, leases, "node-a")
		e := epochEngine(c)
		e.backends, e.testNode = &Backends{Coord: leases, Fleet: fleet}, "node-b"
		heard := source != statelog.SourceToolLists
		e.listings.answered, e.listings.presenceRead, e.reviews.answered = heard, heard, heard
		read := func() (out statelog.Reading) {
			e.entriesReading(t.Context(), now, &out)
			return out
		}
		only := func(when string, r statelog.Reading, kept bool) {
			if u, unread := r.Unread[source]; !unread || u.Kept != kept || len(r.Unread) != 1 {
				t.Errorf("with the store silent about %s %s the reading names %+v, want it alone, on a last word %v", source, when, r.Unread, kept)
			}
		}
		first := read()
		only("since the start", first, false)
		for _, s := range first.MCPServers {
			if unknown := s.Server == "crm" && source == statelog.SourceGrants; s.SignIn != nil && s.SignIn.Unread != unknown {
				t.Errorf("with the store silent about %s the sign-in of %s is unread: %v", source, s.Server, s.SignIn.Unread)
			}
		}
		if !heard {
			continue
		}
		fleet.silent = ""
		if r := read(); len(r.Unread) > 0 {
			t.Errorf("with every answer the reading names %+v", r.Unread)
		}
		fleet.silent = source
		only("after an answer", read(), kept)
	}

	fleet := &storeWithoutOne{coordmemory.NewFleet(), statelog.SourceStatuses}
	e := epochEngine(mcpAlarmFixture(t))
	e.backends, e.testNode = &Backends{Coord: coordmemory.New(), Fleet: fleet}, "node-b"
	for _, kept := range []bool{false, true} {
		var r statelog.Reading
		fleet.silent = statelog.SourceStatuses
		e.executorReading(t.Context(), now, &r)
		if u, unread := r.Unread[statelog.SourceStatuses]; !unread || u.Kept != kept {
			t.Errorf("with the statuses silent the runs' reading names %+v, want them on a last word %v", r.Unread, kept)
		}
		fleet.silent = ""
		e.executorReading(t.Context(), now, &r)
	}
}

// A NODE WITHOUT DATA SAYS TOO WHAT IT CAN'T JUDGE, a minute after its first pass without an answer, until one has it.
//
// Mutations: never note since when; note it and leave the reading undated.
func TestANodeWithoutDataSaysWhatItCantJudge(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	e := seatOnlyEngine("seats")
	l := e.newLocalAlarms(nodeMeasures{db: db}, func() (estate.AdvisorWriter, bool) { return nil, false })
	at := time.Now().UTC()
	l.now = func() time.Time { return at }
	ended, end := context.WithCancel(t.Context())
	end()
	for _, step := range []struct {
		ctx  context.Context
		past time.Duration
		want bool
	}{{ended, 0, false}, {ended, statelog.FloorCacheStale + time.Second, true}, {t.Context(), time.Second, false}} {
		at = at.Add(step.past)
		l.beat(step.ctx)
		if _, said := l.tracker.Firing()[statelog.KindAlarmsUnjudged]; said != step.want {
			t.Errorf("%s after the pass before, its reads failing %v, it says what it can't judge: %v", step.past, step.ctx.Err() != nil, said)
		}
	}
}
