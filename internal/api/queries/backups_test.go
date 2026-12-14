package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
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

// auditLog is one node's event store holding what three runtime calls left:
// a backup that landed, one that failed, and an operator tool call that is
// not a backup at all.
func auditLog(t *testing.T) *store.EventLog {
	t.Helper()
	log := openStore(t).Events()
	rows := []struct {
		id   string
		at   time.Time
		data events.Payload
		node string
	}{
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
	}
	for _, row := range rows {
		ev := events.NewFrom(row.data, events.TraceContext{})
		ev.Source, ev.Node, ev.Timestamp = types.OperatorSource, row.node, row.at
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
	return queries.Sources{FleetTime: fleettime.New(nil, nil),
		Backups: r, BackupFloor: floor, Events: fleetOf(auditLog(t)),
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

// THE HISTORY IS EVERY BACKUP A PERSON ASKED FOR, failures included — which
// the register, holding one point per owner, cannot say — and nothing else the
// runtime audit holds. Each row names the node whose disk holds the copy, who
// asked — the author, what sort of actor that is and the credential they asked
// through — and the directory, off the listing alone.
func TestTheHistoryIsEveryRequestedBackupWithItsHost(t *testing.T) {
	t.Parallel()
	got := askBackups(t, backupSources(t, fourOwners(), config.BackupFloorEngine))
	if len(got.History) != 2 {
		t.Fatalf("history has %d rows, want the two backups and not the tool call: %+v",
			len(got.History), got.History)
	}
	failed, landed := got.History[0], got.History[1]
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

// An unreadable register fails the answer rather than answering "never backed
// up", which is the claim that would send somebody to take a backup during a
// coordination outage.
func TestAnUnreadableRegisterIsNotANeverBackedUpFleet(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, backupSources(t, register{err: errors.New("broker down")}, ""))
	if _, err := r.Answer(everyGrant(t), "backups", nil); err == nil {
		t.Fatal("an unreadable register answered")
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
	for name, s := range map[string]queries.Sources{
		"no register": {Events: fleetOf(auditLog(t))},
		"no history":  {Backups: fourOwners()},
	} {
		bare := queries.NewRegistry()
		queries.Register(bare, s)
		if slices.Contains(bare.Names(), "backups") {
			t.Errorf("backups is registered with %s", name)
		}
	}
}

// THE BACKUPS SCREEN READS WHAT THIS ANSWER SENDS, every shape held both ways,
// and knows exactly the owner kinds and outcomes the engine sends.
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

	for name, engine := range map[string][]string{
		"BackupOwnerKind": stringsOf(queries.BackupOwnerKinds),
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
