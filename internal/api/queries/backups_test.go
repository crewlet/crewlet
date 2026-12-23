package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/store"
)

// provedAt is at as a backup point's instant: a proof stamped on a clock
// reading at, with no fleet measure to widen it.
func provedAt(at time.Time) fleettime.Proved {
	return fleettime.New(func() time.Time { return at }, nil).Proved()
}

// backupNow is the fixtures' "now", taken from the wall clock rather than
// written as a date: the history is the runtime audit read through the event
// log, whose listing pins no instant and so keeps only rows within
// store.EventHistory of the wall clock. A fixed date passes until thirty days
// after it and then fails for good with no file changed (store.EventHistory
// names the trap), which is how a 2026-09-30 date emptied the history on
// 2026-10-30. Truncated to the second so every instant derived from it
// round-trips through a stored timestamp unchanged.
var backupNow = time.Now().UTC().Truncate(time.Second)

// register is a backup register holding fixed points, or one that cannot be
// read.
type register struct {
	points []coord.BackupPoint
	err    error
}

func (r register) BackupPoints(context.Context) ([]coord.BackupPoint, error) {
	return r.points, r.err
}

func reach(seq uint64) map[string]coord.Position {
	return map[string]coord.Position{
		"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Generation: 2, Seq: seq},
		"CREWLET_PAGES_LOG":   {Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: seq / 2},
	}
}

// acknowledged is the operator's acknowledgement of one log, as the register
// files it: one stream, at the generation [reach] gives it, at one instant.
func acknowledged(stream string, seq uint64, at time.Time) coord.BackupPoint {
	return coord.BackupPoint{Owner: coord.OperatorBackupOwner, At: provedAt(at), Verified: true,
		Streams: map[string]coord.Position{stream: {
			Stream: stream, Generation: max(reach(0)[stream].Generation, 1), Seq: seq,
		}}}
}

// fourOwners is node-a's verified copy, node-b's NEWER verified one, node-c's
// newest of all and never verified, and the operator's acknowledgements of
// both logs, each older than every copy.
func fourOwners() register {
	return register{points: []coord.BackupPoint{
		{Owner: "node-a", At: provedAt(backupNow.Add(-26 * time.Hour)), Dir: "/var/backups/a",
			Verified: true, Bytes: 4096, Streams: reach(700)},
		{Owner: "node-b", At: provedAt(backupNow.Add(-2 * time.Hour)), Dir: "/var/backups/b",
			Verified: true, Bytes: 8192, Streams: reach(900)},
		{Owner: "node-c", At: provedAt(backupNow.Add(-time.Hour)), Dir: "/var/backups/c",
			Verified: false, Bytes: 16384, Streams: reach(950)},
		acknowledged("CREWLET_PAGES_LOG", 600, backupNow.Add(-28*time.Hour)),
		acknowledged("CREWLET_TRACKER_LOG", 600, backupNow.Add(-30*time.Hour)),
	}}
}

// backingUp is four nodes that hold the company's data, and one that does not:
// node-a owes a backup its disk has no room for, and a test restore of one no
// restore would take, and copies none to a bucket; node-b is up to date, tested and
// taking another, with one on its way to a bucket that refused the last try; node-c has
// said nothing yet; and node-d runs no schedule.
func backingUp(t *testing.T) coord.Backend {
	t.Helper()
	leases := coordmemory.New()
	six := 6 * time.Hour
	data := []string{"data", "seats"}
	presentNodeAs(t, leases, "node-a", data, &coord.NodeStatusRecord{Backups: &coord.BackupSchedule{
		Dir: "/var/lib/crewlet/backups/node-a", Interval: six, Kept: 1, Bytes: 4096,
		Newest: backupNow.Add(-9 * time.Hour), Next: backupNow.Add(time.Hour),
		Owed: string(backupschedule.SkipNoRoom), Since: backupNow.Add(-3 * time.Hour), Needs: 900, Free: 100,
		Tests: coord.BackupTests{Refused: backupNow.Add(-15 * time.Hour), InARow: 2,
			Since: backupNow.Add(-14 * time.Hour), Owed: string(backupschedule.SkipNoRoom), Needs: 700,
			Free: 100, Unproven: true}}})
	presentNodeAs(t, leases, "node-b", data, &coord.NodeStatusRecord{Backups: &coord.BackupSchedule{
		Dir: "/srv/backups/node-b", Interval: six, Kept: 4, Bytes: 32768,
		Newest: backupNow.Add(-six), Next: backupNow, Taking: backupNow,
		Tests: coord.BackupTests{Passed: backupNow.Add(-5 * time.Hour)},
		Copies: &coord.BackupCopies{Where: "s3://acme-backups/node-b/", Kept: 9,
			Newest: backupNow.Add(-2 * six), Copying: backupNow.Add(-six), Since: backupNow.Add(-six),
			Failure: "backup: list the copies in the bucket: access denied", Overdue: true}}})
	presentNodeAs(t, leases, "node-c", data, nil)
	presentNodeAs(t, leases, "node-d", data, &coord.NodeStatusRecord{})
	presentNodeAs(t, leases, "seats-1", []string{"seats"}, &coord.NodeStatusRecord{})
	return leases
}

// endedAt is one row of an event log a case writes: a backup or another act, and
// the node that recorded it.
type endedAt struct {
	id   string
	at   time.Time
	data events.Payload
	node string
}

// auditLog is one node's event store holding what three runtime calls left:
// a backup that landed, one that failed, and an operator tool call that is
// not a backup at all; two backups of the nodes' own schedules, one of each; and
// three test restores, one that passed, one that found the backup no good and one
// nobody could run.
func auditLog(t *testing.T) *store.EventLog {
	t.Helper()
	return logHolding(t, []endedAt{
		{"b-landed", backupNow.Add(-2 * time.Hour), types.NewBackupRequested(types.BackupRequested{
			ActorName: "maya", ActorKind: "human", OperatorID: "pat:maya-laptop",
			Dir: "/var/backups/b", Outcome: types.AuditApplied, Streams: 12,
		}), "node-b"},
		{"b-failed", backupNow.Add(-time.Hour), types.NewBackupRequested(types.BackupRequested{
			ActorName: "token:ops-cron", ActorKind: "operator",
			OperatorID: "token:ops-cron", Dir: "/full/disk",
			Outcome: types.AuditFailed,
		}), "node-a"},
		{"acted", backupNow.Add(-30 * time.Minute), types.NewOperatorActed(types.OperatorActed{
			ActorName: "maya", ActorKind: "human", OperatorID: "pat:maya-laptop",
			Transport: types.TransportAct, Tool: "update_work_item",
			Outcome: types.AuditApplied,
		}), "node-b"},
		{"s-landed", backupNow.Add(-3 * time.Hour),
			types.NewScheduledBackupEnded("/srv/backups/node-b/one", 12, ""), "node-b"},
		{"s-failed", backupNow.Add(-90 * time.Minute),
			types.NewScheduledBackupEnded("/var/lib/crewlet/backups/node-a/two", 0, "the disk is full"), "node-a"},
		{"t-passed", backupNow.Add(-100 * time.Minute),
			types.NewBackupTested("/srv/backups/node-b/one", "", ""), "node-b"},
		{"t-refused", backupNow.Add(-80 * time.Minute),
			types.NewBackupTested("/var/lib/crewlet/backups/node-a/one", types.BackupUnrestorable, "node.db is not the file"), "node-a"},
		{"t-unrun", backupNow.Add(-70 * time.Minute),
			types.NewBackupTested("/var/lib/crewlet/backups/node-a/one", types.BackupTestNotRun, "the disk is full"), "node-a"},
	})
}

// logHolding is an event store holding rows, each as the node that recorded it
// writes it: a person's acts under the operator's source, a node's own under its
// id.
func logHolding(t *testing.T, rows []endedAt) *store.EventLog {
	t.Helper()
	log := openStore(t).Events()
	for _, row := range rows {
		ev := events.NewFrom(row.data, events.TraceContext{})
		ev.Source, ev.Node, ev.Timestamp = types.OperatorSource, row.node, row.at
		switch row.data.(type) {
		case types.ScheduledBackupEnded, types.BackupTested:
			ev.Source = row.node
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: row.id, Type: ev.Type, Source: ev.Source, Time: row.at,
			Category: "lifecycle", Actor: ev.Actor(), Summary: ev.Summary(),
			Tags: store.ExtractTags(raw), Payload: raw,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

func backupSources(t *testing.T, r register, floor config.BackupFloor) queries.Sources {
	t.Helper()
	leases := backingUp(t)
	return queries.Sources{FleetTime: fleettime.New(nil, nil),
		Backups: r, BackupFloor: floor, Events: fleetOf(auditLog(t)),
		Coord: leases, NodeStatuses: recordsOf(leases),
		Now: func() time.Time { return backupNow },
	}
}

func askBackups(t *testing.T, s queries.Sources) queries.BackupsAnswer {
	t.Helper()
	got, ok := answer(t, s, "backups", nil).(queries.BackupsAnswer)
	if !ok {
		t.Fatalf("backups answered %T", got)
	}
	return got
}

// THE ROWS MARKED NEWEST ARE THE POINTS THE TRIM READS, under either policy.
//
// Under `engine` that is the newest VERIFIED copy — node-c's is newer and was
// never opened, which is exactly the file the trim must not delete the log
// against. Under `operator` the nodes' own copies count for nothing, however
// fresh, and each log's acknowledgement is the point that log's trim reads —
// both of them, since each names its own log.
func TestTheNewestBackupIsThePointThePolicyCounts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		floor   config.BackupFloor
		policy  config.BackupFloor
		newest  []string
		counted []string
	}{
		{"", config.BackupFloorEngine, []string{"node-b"},
			[]string{"node-a", "node-b", "operator", "operator"}},
		{config.BackupFloorOperator, config.BackupFloorOperator,
			[]string{"operator", "operator"}, []string{"operator", "operator"}},
	} {
		got := askBackups(t, backupSources(t, fourOwners(), c.floor))
		if got.Policy != c.policy {
			t.Errorf("floor %q answered policy %q, want %q", c.floor, got.Policy, c.policy)
		}
		var newest, counted []string
		for _, p := range got.Points {
			if p.Newest {
				newest = append(newest, p.Owner)
			}
			if p.Counted {
				counted = append(counted, p.Owner)
			}
		}
		if !slices.Equal(newest, c.newest) {
			t.Errorf("policy %s marked %v newest, want exactly %v", c.policy, newest, c.newest)
		}
		slices.Sort(counted)
		if !slices.Equal(counted, c.counted) {
			t.Errorf("policy %s counted %v, want %v", c.policy, counted, c.counted)
		}
	}
}

// Each point is a manifest's claims, newest first, the kind of owner said and
// its reach by stream in a stable order.
func TestEachPointCarriesWhatItsTakerAnnounced(t *testing.T) {
	t.Parallel()
	got := askBackups(t, backupSources(t, fourOwners(), config.BackupFloorEngine))
	owners := make([]string, 0, len(got.Points))
	for _, p := range got.Points {
		owners = append(owners, p.Owner)
	}
	if want := []string{"node-c", "node-b", "node-a", "operator", "operator"}; !slices.Equal(owners, want) {
		t.Fatalf("points in order %v, want newest first %v", owners, want)
	}
	b := got.Points[1]
	if b.Kind != queries.BackupOwnerNode || b.Dir != "/var/backups/b" || b.Bytes != 8192 ||
		!b.Verified || !b.TakenAt.Equal(backupNow.Add(-2*time.Hour)) {
		t.Errorf("node-b's point is %+v", b)
	}
	if want := []queries.BackupCover{
		{Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 450},
		{Stream: "CREWLET_TRACKER_LOG", Generation: 2, Seq: 900},
	}; !slices.Equal(b.Covers, want) {
		t.Errorf("node-b covers %+v, want %+v", b.Covers, want)
	}
	if op := got.Points[3]; op.Kind != queries.BackupOwnerOperator || op.Bytes != 0 ||
		!slices.Equal(op.Covers, []queries.BackupCover{
			{Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 600},
		}) {
		t.Errorf("the acknowledgement reads %+v, want the operator kind, no size "+
			"and the one log it names", op)
	}
}

// EACH LOG'S TRIM MARKS ITS OWN POINT, and a point that covers one log does not
// stand in for another's.
//
// The screen marked the newest counted point, whatever it covered, as the one
// "the trim reads". Under `operator` every acknowledgement names one log, so
// that marked the acknowledgement given last and showed every other log's
// acknowledgement as merely counted — the screen's version of the trim that
// blocked every log but the last one acknowledged. Under `engine` a node's
// newest copy can leave a log out, and an older copy of another node's that
// covers it is what that log's trim reads.
func TestEachLogsTrimMarksItsOwnPoint(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		floor  config.BackupFloor
		points []coord.BackupPoint
		newest []string
	}{
		"three logs acknowledged in turn": {
			floor: config.BackupFloorOperator,
			points: []coord.BackupPoint{
				acknowledged("CREWLET_TRACKER_LOG", 900, backupNow.Add(-3*time.Hour)),
				acknowledged("CREWLET_PAGES_LOG", 400, backupNow.Add(-2*time.Hour)),
				acknowledged("CREWLET_CHAT_LOG", 700, backupNow.Add(-time.Hour)),
			},
			newest: []string{"CREWLET_CHAT_LOG", "CREWLET_PAGES_LOG", "CREWLET_TRACKER_LOG"},
		},
		"a node's newer copy that leaves a log out": {
			floor: config.BackupFloorEngine,
			points: []coord.BackupPoint{
				{Owner: "node-a", At: provedAt(backupNow.Add(-time.Hour)), Verified: true,
					Streams: map[string]coord.Position{
						"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Generation: 2, Seq: 900},
					}},
				{Owner: "node-b", At: provedAt(backupNow.Add(-5 * time.Hour)), Verified: true,
					Streams: map[string]coord.Position{
						"CREWLET_PAGES_LOG": {Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 300},
					}},
			},
			newest: []string{"CREWLET_PAGES_LOG", "CREWLET_TRACKER_LOG"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := askBackups(t, backupSources(t, register{points: c.points}, c.floor))
			var newest []string
			for _, p := range got.Points {
				if !p.Newest {
					continue
				}
				for _, cover := range p.Covers {
					newest = append(newest, cover.Stream)
				}
			}
			slices.Sort(newest)
			if !slices.Equal(newest, c.newest) {
				t.Errorf("the rows marked newest cover %v, want one for each of %v",
					newest, c.newest)
			}
		})
	}
}

// THE HISTORY IS EVERY BACKUP, asked for or a schedule's own, and every test
// restore of one, failures included — which the register, holding one point per
// owner, cannot say — and nothing else the event log holds. Each row names the node
// whose disk holds the copy, who asked — the author, what sort of actor that is and
// the credential they asked through — and the directory, off the listing alone.
// Nobody asked for a schedule's or a test, which say so; and a backup that is no
// good is told from a test nobody could run.
//
// Mutations: list one kind after the other, and the newest is not first; leave out
// whether a test refused its backup.
func TestTheHistoryIsEveryBackupWithItsHost(t *testing.T) {
	t.Parallel()
	got := askBackups(t, backupSources(t, fourOwners(), config.BackupFloorEngine))
	var ids []string
	for _, r := range got.History {
		ids = append(ids, r.ID)
	}
	if want := []string{"b-failed", "t-unrun", "t-refused", "s-failed", "t-passed", "b-landed",
		"s-landed"}; !slices.Equal(ids, want) {
		t.Fatalf("history is %v, want every backup and test, newest first, and not the tool call: %v", ids, want)
	}
	kinds := map[byte]queries.BackupRunKind{'b': queries.BackupRunAsked, 's': queries.BackupRunScheduled,
		't': queries.BackupRunTest}
	for _, r := range got.History {
		want := kinds[r.ID[0]]
		if r.Kind != want || (r.Actor != "") != (want == queries.BackupRunAsked) {
			t.Errorf("%s is %s by %q, want %s and an actor only on what one asked for", r.ID, r.Kind, r.Actor, want)
		}
		if r.Refused != (r.ID == "t-refused") {
			t.Errorf("%s says a restore refused its backup: %t", r.ID, r.Refused)
		}
	}
	if own := got.History[3]; own.Outcome != types.AuditFailed || own.Node != "node-a" ||
		own.Dir != "/var/lib/crewlet/backups/node-a/two" || own.Summary != "Scheduled backup failed: the disk is full" {
		t.Errorf("node-a's own row is %+v, want the failure and its reason", own)
	}
	if test := got.History[4]; test.Outcome != types.AuditApplied || test.Node != "node-b" ||
		test.Dir != "/srv/backups/node-b/one" || test.Summary != "Test restore of /srv/backups/node-b/one passed" {
		t.Errorf("node-b's test is %+v, want one that passed and the backup it was of", test)
	}
	failed, landed := got.History[0], got.History[5]
	if failed.ID != "b-failed" || failed.Outcome != types.AuditFailed ||
		failed.Node != "node-a" || failed.Dir != "/full/disk" ||
		failed.Actor != "token:ops-cron" || failed.ActorKind != "operator" {
		t.Errorf("the newest row is %+v, want the failed backup on node-a", failed)
	}
	if landed.ID != "b-landed" || landed.Outcome != types.AuditApplied ||
		landed.Node != "node-b" || landed.Actor != "maya" || landed.ActorKind != "human" ||
		landed.OperatorID != "pat:maya-laptop" || landed.Dir != "/var/backups/b" {
		t.Errorf("the older row is %+v, want maya's backup on node-b", landed)
	}
	if !got.Coverage.Complete || got.More {
		t.Errorf("a one-node history answered coverage %+v more=%v", got.Coverage, got.More)
	}
}

// A FULL PAGE IS THE NEWEST OF EVERY KIND, and says there is more: a schedule's
// many must not push what a person asked for off it, nor the other way round.
//
// Mutation: page each kind and join the pages, and a day of a schedule's hides a
// week's requests, or the page holds three times what it says.
func TestAFullHistoryIsTheNewestOfEveryKind(t *testing.T) {
	t.Parallel()
	var rows []endedAt
	for i := range 60 {
		at := backupNow.Add(-time.Duration(i) * time.Hour)
		rows = append(rows,
			endedAt{fmt.Sprintf("b-%02d", i), at, types.NewBackupRequested(types.BackupRequested{ActorName: "maya",
				ActorKind: "human", Dir: "/var/backups/b", Outcome: types.AuditApplied}), "node-b"},
			endedAt{fmt.Sprintf("s-%02d", i), at.Add(-time.Minute),
				types.NewScheduledBackupEnded("/srv/backups/node-b/one", 12, ""), "node-b"},
			endedAt{fmt.Sprintf("t-%02d", i), at.Add(-2 * time.Minute),
				types.NewBackupTested("/srv/backups/node-b/one", "", ""), "node-b"})
	}
	s := backupSources(t, fourOwners(), "")
	s.Events = fleetOf(logHolding(t, rows))
	got := askBackups(t, s)
	if len(got.History) != queries.BackupHistoryPage || !got.More {
		t.Fatalf("a history of %d answers %d rows, more=%v; want a page of %d and more", len(rows),
			len(got.History), got.More, queries.BackupHistoryPage)
	}
	for i, r := range got.History {
		if r.ID != rows[i].id {
			t.Fatalf("row %d is %s, want %s, the newest of every kind", i, r.ID, rows[i].id)
		}
	}
}

// A NODE THAT DID NOT ANSWER FOR ONE KIND IS NOT ANSWERED FOR, whichever it is:
// those rows are missing from the page, which says whose.
//
// Mutation: keep one listing's coverage, and a case calls the history whole.
func TestAHistoryMissingAnyKindNamesTheNode(t *testing.T) {
	t.Parallel()
	for _, kind := range []events.Payload{types.BackupRequested{}, types.ScheduledBackupEnded{}, types.BackupTested{}} {
		s := backupSources(t, fourOwners(), "")
		s.Events = halfHeard{FleetEvents: s.Events, lost: kind.EventType()}
		if got := askBackups(t, s).Coverage; got.Complete || !slices.ContainsFunc(got.Nodes,
			func(n eventfan.NodeCoverage) bool { return n.ID == "node-b" && !n.Answered }) {
			t.Errorf("node-b's %s rows are missing, and the history covers %+v", kind.EventType(), got)
		}
	}
}

// halfHeard is a fleet whose node-b does not answer for one event type.
type halfHeard struct {
	queries.FleetEvents
	lost string
}

func (h halfHeard) List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	rows, _, err := h.FleetEvents.List(ctx, q)
	return rows, eventfan.Coverage{Complete: q.Type != h.lost, Nodes: []eventfan.NodeCoverage{
		{ID: "node-a", Answered: true}, {ID: "node-b", Answered: q.Type != h.lost}}}, err
}

// EVERY NODE THAT HOLDS THE COMPANY'S DATA IS THERE, by id, with where its own
// schedule stands: one that has said nothing is unknown rather than without one,
// and one that holds none has nothing to back up.
//
// Mutations: list the records alone, and a node that has said nothing is
// missing; leave its silence out, and it reads as running no schedule.
func TestEachNodeSaysWhereItsOwnBackupsStand(t *testing.T) {
	t.Parallel()
	got := askBackups(t, backupSources(t, fourOwners(), "")).Nodes
	at := func(ago time.Duration) *time.Time {
		instant := backupNow.Add(-ago)
		return &instant
	}
	want := []queries.BackupNodeRow{
		{Node: "node-a", Reported: true, Schedule: &queries.BackupScheduleRow{Dir: "/var/lib/crewlet/backups/node-a",
			IntervalSeconds: 21600, Kept: 1, Bytes: 4096, Newest: at(9 * time.Hour), Next: backupNow.Add(time.Hour),
			Owed: "no_room", Since: at(3 * time.Hour), Needs: 900, Free: 100, Test: queries.BackupTestRow{
				Refused: at(15 * time.Hour), InARow: 2, Since: at(14 * time.Hour), Owed: "no_room", Needs: 700,
				Free: 100, Unproven: true}}},
		{Node: "node-b", Reported: true, Schedule: &queries.BackupScheduleRow{Dir: "/srv/backups/node-b",
			IntervalSeconds: 21600, Kept: 4, Bytes: 32768, Newest: at(6 * time.Hour), Next: backupNow, Taking: at(0),
			Test: queries.BackupTestRow{Passed: at(5 * time.Hour)},
			Copies: &queries.BackupCopiesRow{Where: "s3://acme-backups/node-b/", Kept: 9, Newest: at(12 * time.Hour),
				Copying: at(6 * time.Hour), Since: at(6 * time.Hour),
				Failure: "backup: list the copies in the bucket: access denied", Overdue: true}}},
		{Node: "node-c"},
		{Node: "node-d", Reported: true},
	}
	if g, w := string(mustJSON(t, got)), string(mustJSON(t, want)); g != w {
		t.Errorf("the nodes are\n%s\nwant\n%s", g, w)
	}
}

// WHAT CANNOT BE READ IS AN ERROR, never a fleet that is not backed up: that is
// the claim that would send somebody to take a backup during a coordination
// outage.
func TestAnUnreadableFleetIsNotANeverBackedUpOne(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*queries.Sources){
		"the register":       func(s *queries.Sources) { s.Backups = register{err: errors.New("broker down")} },
		"who is live":        func(s *queries.Sources) { s.Coord = unreadableLeases{coordmemory.New()} },
		"the status records": func(s *queries.Sources) { s.NodeStatuses = unreadableRecords{} },
	} {
		s := backupSources(t, fourOwners(), "")
		spoil(&s)
		r := queries.NewRegistry()
		queries.Register(r, s)
		if _, err := r.Answer(everyGrant(t), "backups", nil); err == nil {
			t.Errorf("%s could not be read, and the question answered", name)
		}
	}
}

// THE DEPLOYMENT'S, and so admin's — every row names a directory on a named
// host holding the company's sealed credentials — and unregistered without
// both halves.
func TestTheBackupsAnswerIsTheDeployments(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, backupSources(t, fourOwners(), ""))
	requiresExactly(t, r, "backups", iam.GrantAdmin)
	for name, spoil := range map[string]func(*queries.Sources){
		"no register":       func(s *queries.Sources) { s.Backups = nil },
		"no history":        func(s *queries.Sources) { s.Events = nil },
		"no lease table":    func(s *queries.Sources) { s.Coord = nil },
		"no status records": func(s *queries.Sources) { s.NodeStatuses = nil },
	} {
		s := backupSources(t, fourOwners(), "")
		spoil(&s)
		bare := queries.NewRegistry()
		queries.Register(bare, s)
		if slices.Contains(bare.Names(), "backups") {
			t.Errorf("backups is registered with %s", name)
		}
	}
}

// THE BACKUPS SCREEN READS WHAT THIS ANSWER SENDS, every shape held both ways,
// and knows exactly the kinds, reasons and outcomes the engine sends.
func TestTheBackupsScreenReadsWhatTheAnswerSends(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, backupSources(t, fourOwners(), ""))
	raw, err := r.Answer(everyGrant(t), "backups", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := asMap(t, raw)
	holdShape(t, "BackupsAnswer", []map[string]any{body}, false)
	points := rowsOf(t, body["points"])
	holdShape(t, "BackupPointRow", points, false)
	var covers []map[string]any
	for _, p := range points {
		covers = append(covers, rowsOf(t, p["covers"])...)
	}
	holdShape(t, "BackupCover", covers, false)
	holdShape(t, "BackupRunRow", rowsOf(t, body["history"]), false)
	nodes := rowsOf(t, body["nodes"])
	holdShape(t, "BackupNodeRow", nodes, false)
	var schedules, tests, copies []map[string]any
	for _, n := range nodes {
		if schedule, ok := n["schedule"].(map[string]any); ok {
			schedules, tests = append(schedules, schedule), append(tests, asMap(t, schedule["test"]))
			if made, ok := schedule["copies"].(map[string]any); ok {
				copies = append(copies, made)
			}
		}
	}
	holdShape(t, "BackupScheduleRow", schedules, false)
	holdShape(t, "BackupTestRow", tests, false)
	holdShape(t, "BackupCopiesRow", copies, false)

	for name, engine := range map[string][]string{
		"BackupOwnerKind": stringsOf(queries.BackupOwnerKinds),
		"BackupOwed":      append(stringsOf(backupschedule.Skips), ""),
		"BackupRunKind":   stringsOf(queries.BackupRunKinds),
		"BackupOutcome":   stringsOf(queries.BackupOutcomes),
		"BackupPolicy":    stringsOf(config.BackupFloors),
	} {
		got, err := clientsource.Union(clientsource.Tree(t), name)
		if err != nil {
			t.Fatalf("%v — this gate cannot run without the client's declaration", err)
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(engine)); !slices.Equal(got, want) {
			t.Errorf("the dashboard's %s is %v; the engine sends %v", name, got, want)
		}
	}
	for _, k := range queries.BackupOwnerKinds {
		if !k.Valid() {
			t.Errorf("owner kind %q is listed and not valid", k)
		}
	}
	for _, k := range queries.BackupRunKinds {
		if !k.Valid() {
			t.Errorf("history kind %q is listed and not valid", k)
		}
	}
}

// stringsOf renders a named-string enum's values for a comparison against the
// dashboard's own copy.
func stringsOf[S ~string](values []S) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, string(v))
	}
	return out
}
