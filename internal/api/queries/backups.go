// What this fleet has backed up: the point each node last announced, the
// operator's newest acknowledgement of each log, where each node's own backup
// schedule stands, every backup a schedule or a person had a node take, and every
// test restore of one.

package queries

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/store"
)

// BackupHistoryPage is how many rows the history lists, newest first.
//
// A HUNDRED: three nodes on the default schedule take twelve backups a day between
// them and test three, so about a week, which is as much as one screen is read for.
// The rows are payload-free and tiny, so the bound is no saving in transfer. A
// history longer than the page says so (`more`), rather than reading as the whole
// one.
const BackupHistoryPage = 100

// BackupOwnerKind says who wrote a backup point.
type BackupOwnerKind string

const (
	// BackupOwnerNode — a node's own copy, announced when its manifest was
	// written. The owner is the node id.
	BackupOwnerNode BackupOwnerKind = "node"
	// BackupOwnerOperator — `crewlet retention ack`: a person's assertion
	// that a copy has left the host, which the engine cannot see for itself.
	BackupOwnerOperator BackupOwnerKind = "operator"
)

// BackupOwnerKinds is every owner kind, for the gate holding the dashboard's
// copy.
var BackupOwnerKinds = []BackupOwnerKind{BackupOwnerNode, BackupOwnerOperator}

// Valid reports whether k is a kind this build sends.
func (k BackupOwnerKind) Valid() bool { return slices.Contains(BackupOwnerKinds, k) }

// BackupRunKind says what a history row is of.
type BackupRunKind string

const (
	// BackupRunAsked — one somebody asked a node for, whom the row names.
	BackupRunAsked BackupRunKind = "asked"
	// BackupRunScheduled — a node's own, which nobody asked for: the row names
	// no actor. A schedule records the first of a row of failures, not each try.
	BackupRunScheduled BackupRunKind = "scheduled"
	// BackupRunTest — a node's test restore of its newest backup, whose directory
	// the row names. Nobody asked for it either, and a row of tests that could not
	// be run records the first.
	BackupRunTest BackupRunKind = "test"
)

// BackupRunKinds is every kind of history row, for the gate holding the
// dashboard's copy.
var BackupRunKinds = []BackupRunKind{BackupRunAsked, BackupRunScheduled, BackupRunTest}

// Valid reports whether k is a kind this build sends.
func (k BackupRunKind) Valid() bool { return slices.Contains(BackupRunKinds, k) }

// BackupOutcomes is what a history row can have come to — the two outcomes
// [types.BackupRequested], [types.ScheduledBackupEnded] and [types.BackupTested]
// document, since each is recorded once it has ended.
var BackupOutcomes = []types.AuditOutcome{types.AuditApplied, types.AuditFailed}

// BackupsAnswer is the `backups` answer.
type BackupsAnswer struct {
	// Policy is whose word the trim takes for what is backed up
	// (`stream.tracker_retention.backup_floor`): `engine` counts every
	// node's verified copy, `operator` the acknowledgement alone.
	Policy config.BackupFloor `json:"policy"`

	// Points is the fleet's register as it holds it: each node's NEWEST
	// backup, one row per node that has backed up, and the operator's
	// newest acknowledgement of each log, one row per log acknowledged —
	// an acknowledgement names one log, so it is filed under it
	// ([coord.BackupPointKey]). Newest first.
	Points []BackupPointRow `json:"points"`

	// Nodes is every live node that holds the company's data, by id, and where
	// its own backup schedule stands.
	Nodes []BackupNodeRow `json:"nodes"`

	// History is every backup a person asked a node for, every one a node's
	// schedule took and every test restore of one, newest first, from the event log
	// every data node keeps for the event-retention window — failures included,
	// which the register cannot hold.
	History []BackupRunRow `json:"history"`

	// More says the history filled its page, so older rows exist than the ones
	// listed.
	More bool `json:"more"`

	// Coverage names the nodes the history was read from. A node that did
	// not answer is named, because what it did is simply absent.
	Coverage eventfan.Coverage `json:"coverage"`
}

// BackupPointRow is one node's newest backup — a manifest's claims, as its
// taker announced them to the fleet — or the operator's newest
// acknowledgement of one log.
type BackupPointRow struct {
	Owner string          `json:"owner"`
	Kind  BackupOwnerKind `json:"kind"`
	// TakenAt is when the copy STARTED: nothing in it is older.
	TakenAt time.Time `json:"taken_at"`
	// Dir is where it was written, on the owner's host.
	Dir string `json:"dir,omitempty"`
	// Verified — the taker checked the copy it wrote. An unverified point
	// is counted by no policy.
	Verified bool `json:"verified"`
	// Bytes is the whole artefact, where the taker measured it: absent on
	// an acknowledgement, which asserts a copy the engine never saw.
	Bytes int64 `json:"bytes,omitempty"`
	// Covers is how far the copy reaches in each state-log stream.
	Covers []BackupCover `json:"covers"`
	// Counted — the trim may count it: the policy takes this owner's word
	// and the copy was verified. Each log's trim reads only the newest
	// counted point that covers it.
	Counted bool `json:"counted"`
	// Newest — some log's backup term reads this point: for at least one
	// log it covers, it is the newest verified point the policy counts.
	// More than one row can carry it, and under `operator` one per log
	// acknowledged does.
	Newest bool `json:"newest"`
}

// BackupCover is one stream's reach in a backup.
type BackupCover struct {
	Stream     string `json:"stream"`
	Generation uint32 `json:"generation"`
	Seq        uint64 `json:"seq"`
}

// BackupNodeRow is one live node that holds the company's data.
type BackupNodeRow struct {
	Node string `json:"node"`
	// Reported is whether the node's status record counts: where it does not, its
	// schedule is unknown, which is not the same as none.
	Reported bool `json:"reported"`
	// Schedule is null where the node runs none.
	Schedule *BackupScheduleRow `json:"schedule"`
}

// BackupScheduleRow is where one node's backup schedule stands
// ([coord.BackupSchedule]), as its last look at its disk left it.
type BackupScheduleRow struct {
	// Dir is where its backups go, on that node's host, and IntervalSeconds how
	// old the newest may be before another is taken.
	Dir             string `json:"dir"`
	IntervalSeconds int64  `json:"interval_seconds"`
	// Kept is how many finished ones it holds, Bytes what they take up, and Newest
	// when the last of them began: null where there is none.
	Kept   int        `json:"kept"`
	Bytes  int64      `json:"bytes"`
	Newest *time.Time `json:"newest"`
	// Next is when another may begin, and Taking when the one being written did:
	// null while none is.
	Next   time.Time  `json:"next"`
	Taking *time.Time `json:"taking"`
	// Owed is why the one that is due was not taken, one of the schedule's own
	// reasons ([backupschedule.Skips]) and empty where none is owed; Since is when
	// that was first so, null with it.
	Owed  string     `json:"owed"`
	Since *time.Time `json:"since"`
	// Needs and Free are the bytes a disk without the room wanted and had, Needs
	// zero where nobody could say.
	Needs int64 `json:"needs"`
	Free  int64 `json:"free"`
	// Test is where its test restores of them stand, and Copies its copies of them in
	// a bucket, null on a node that makes none.
	Test   BackupTestRow    `json:"test"`
	Copies *BackupCopiesRow `json:"copies"`
}

// BackupTestRow is where one node's test restores of its backups stand
// ([coord.BackupTests]).
type BackupTestRow struct {
	// Passed is when the last one that passed ended, null where none has, and
	// Refused when the backup began that the last one found no restore would take,
	// null where it passed. InARow is how many in a row have come to that.
	Passed  *time.Time `json:"passed"`
	Refused *time.Time `json:"refused"`
	InARow  int        `json:"in_a_row"`
	// Since is when one was first due that has not passed, null where none is, and
	// Owed why it could not be run, as [BackupScheduleRow.Owed] is, with the bytes
	// the disk wanted and had.
	Since *time.Time `json:"since"`
	Owed  string     `json:"owed"`
	Needs int64      `json:"needs"`
	Free  int64      `json:"free"`
	// Unproven is the node's word that nothing shows its backups would restore,
	// which the Advisor's `durability.backup_unproven` goes by and sends a person
	// here for.
	Unproven bool `json:"unproven"`
}

// BackupCopiesRow is where one node's copies of its backups in a bucket stand
// ([coord.BackupCopies]).
type BackupCopiesRow struct {
	// Where is the node's part of the bucket, as the provider's own tools name it.
	Where string `json:"where"`
	// Kept is how many finished ones are there, Newest when the backup began that the
	// last of them is of, null where there is none, and Copying when the one on its way
	// there did, null while none is.
	Kept    int        `json:"kept"`
	Newest  *time.Time `json:"newest"`
	Copying *time.Time `json:"copying"`
	// Since is when the node first had a backup newer than any there, null where it
	// has none, and Failure why the last try to copy it did not, the bucket's answer in
	// it, empty where none has failed.
	Since   *time.Time `json:"since"`
	Failure string     `json:"failure" untrusted:"fence"`
	// Overdue is the node's word that one has waited too long, which the Advisor's
	// `durability.backup_uncopied` goes by and sends a person here for.
	Overdue bool `json:"overdue"`
}

// BackupRunRow is one backup in the history, or one test restore, from its
// event-log row.
type BackupRunRow struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// Node is the node whose disk holds the copy — the envelope's own
	// origin, absent on a row whose publisher recorded none.
	Node string        `json:"node,omitempty"`
	Kind BackupRunKind `json:"kind"`
	// Actor is who asked, as [iam.ActorFor] names them — a person bound to
	// a seat by the seat, anybody else by their login; ActorKind is what
	// sort of actor that is (`human`, `operator`, …); OperatorID is the
	// CREDENTIAL they asked through. Three halves of one answer, because
	// "who" and "with what" are different questions an audit asks apart.
	Actor      string             `json:"actor"`
	ActorKind  string             `json:"actor_kind,omitempty"`
	OperatorID string             `json:"operator_id,omitempty"`
	Dir        string             `json:"dir"`
	Outcome    types.AuditOutcome `json:"outcome"`
	// Refused is a test restore that found no restore would take the backup: false
	// on one that could not be run, and on every backup.
	Refused bool   `json:"refused"`
	Summary string `json:"summary"`
}

// backups answers what this fleet has backed up.
//
// THREE SOURCES FOR THREE QUESTIONS. The register holds one point per node and
// one per acknowledged log — the newest, which is all the trim needs — so it
// cannot say that last night's copy failed or that three were taken this week.
// The event log can: every backup leaves one row on the node that took it, asked
// for (`POST /backup`, which `crewlet backup` is a client of) or its schedule's
// own, and every test restore one, failures included. And neither says what comes
// next, or why the one that was due did not: each node's status record does. None
// is derived from another.
func (s Sources) backups(ctx context.Context, _ Params) (any, error) {
	points, err := s.Backups.BackupPoints(ctx)
	if err != nil {
		return nil, err
	}
	countedPoints := coord.CountedBackups(points, s.BackupFloor == config.BackupFloorOperator)
	counted := map[string]bool{}
	for _, p := range countedPoints {
		counted[coord.BackupPointKey(p)] = true
	}
	// THE SAME RULE THE TRIM TAKES, PER LOG, through the same two functions,
	// so a row this screen marks newest is a point some log's backup term
	// reads. Every log any point reaches is asked: the newest counted point
	// overall is not that, since it reads for the logs it covers and for no
	// other — under `operator`, one acknowledgement's log alone.
	read := map[string]bool{}
	logs := map[string]bool{}
	for _, p := range points {
		for stream := range p.Streams {
			logs[stream] = true
		}
	}
	var generations map[string]uint32
	if s.LogGenerations != nil {
		generations = s.LogGenerations(ctx)
	}
	for stream := range logs {
		present, shared := generations[stream]
		if newest, ok := coord.NewestBackupOf(countedPoints, stream, present, !shared); ok {
			read[coord.BackupPointKey(newest)] = true
		}
	}

	policy := s.BackupFloor
	if policy == "" {
		policy = config.BackupFloorEngine
	}
	out := BackupsAnswer{Policy: policy, Points: []BackupPointRow{}, Nodes: []BackupNodeRow{}}
	for _, p := range points {
		key := coord.BackupPointKey(p)
		row := BackupPointRow{
			Owner: p.Owner, Kind: BackupOwnerNode, TakenAt: p.At.Shown(), Dir: p.Dir,
			Verified: p.Verified, Bytes: p.Bytes, Covers: []BackupCover{},
			Counted: counted[key] && p.Verified,
			Newest:  read[key],
		}
		if p.Owner == coord.OperatorBackupOwner {
			row.Kind = BackupOwnerOperator
		}
		for stream, at := range p.Streams {
			row.Covers = append(row.Covers, BackupCover{
				Stream: stream, Generation: at.Generation, Seq: at.Seq,
			})
		}
		slices.SortFunc(row.Covers, func(a, b BackupCover) int {
			return cmp.Compare(a.Stream, b.Stream)
		})
		out.Points = append(out.Points, row)
	}
	slices.SortFunc(out.Points, func(a, b BackupPointRow) int {
		// THE LOG BREAKS A TIE between two acknowledgements of copies taken
		// at one instant, the common case, since one backup run is
		// acknowledged log by log: they share an owner, and an order that
		// left them to the register's listing would differ between two
		// reads.
		return cmp.Or(b.TakenAt.Compare(a.TakenAt), cmp.Compare(a.Owner, b.Owner),
			cmp.Compare(firstStream(a), firstStream(b)))
	})

	nodes, err := s.backupNodes(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		out.Nodes = append(out.Nodes, BackupNodeRow{Node: n.id, Reported: n.said, Schedule: backupSchedule(n.backups)})
	}
	if out.History, out.More, out.Coverage, err = s.backupHistory(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// backupHistory is the newest page of every kind of row together, whether there
// are more, and which nodes it was read from.
func (s Sources) backupHistory(ctx context.Context) ([]BackupRunRow, bool, eventfan.Coverage, error) {
	page, more := []BackupRunRow{}, false
	var coverage eventfan.Coverage
	for i, of := range []struct {
		kind   BackupRunKind
		event  string
		source string
	}{
		{BackupRunAsked, types.BackupRequested{}.EventType(), types.OperatorSource},
		{BackupRunScheduled, types.ScheduledBackupEnded{}.EventType(), ""},
		{BackupRunTest, types.BackupTested{}.EventType(), ""},
	} {
		// UNPINNED: the fleet floors the history on its fleet time, the edge the
		// retention sweep counts back from ([eventfan.Fleet.List]).
		listed, read, err := s.Events.List(ctx, store.ListQuery{Type: of.event, Source: of.source,
			Limit: BackupHistoryPage})
		if err != nil {
			return nil, false, eventfan.Coverage{}, err
		}
		if more = more || listed.More; i == 0 {
			coverage = read
		} else {
			coverage = coverage.And(read)
		}
		for _, rec := range listed.Rows {
			page = append(page, backupRun(of.kind, rec))
		}
	}
	slices.SortFunc(page, func(a, b BackupRunRow) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID))
	})
	// A PAGE OF THEM TOGETHER: each listing holds its own newest page, so the
	// newest of all are here, and what any left out is older than those.
	shown := min(len(page), BackupHistoryPage)
	return page[:shown], more || len(page) > shown, coverage, nil
}

// backupRun is one row of the history.
func backupRun(kind BackupRunKind, rec store.EventRecord) BackupRunRow {
	row := BackupRunRow{ID: rec.ID, At: rec.Time.UTC(), Kind: kind, Node: rec.Tags["node"], Dir: rec.Tags["dir"],
		Outcome: types.AuditApplied, Refused: rec.Tags["error_kind"] == string(types.BackupUnrestorable), Summary: rec.Summary}
	if rec.Failed {
		row.Outcome = types.AuditFailed
	}
	if kind == BackupRunAsked {
		row.Actor, row.ActorKind, row.OperatorID = rec.Actor, rec.Tags["actor_kind"], rec.Tags["operator_id"]
	}
	return row
}

// backupNode is one live node that holds the company's data: where its own
// schedule stands, nil where it runs none, and whether it has said so at all.
type backupNode struct {
	id      string
	said    bool
	backups *coord.BackupSchedule
}

// backupNodes is each of them, by id. A node that holds none has nothing to back
// up and is not listed.
func (s Sources) backupNodes(ctx context.Context) ([]backupNode, error) {
	leases, records, err := s.liveStatuses(ctx, coord.NodeStatusRead{})
	if err != nil {
		return nil, err
	}
	var out []backupNode
	for _, lease := range leases {
		id := nameIn(coord.ClassNode, lease.Resource)
		if !placement.FromMeta(id, lease.Meta).Roles.Has(placement.RoleData) {
			continue
		}
		record, said := records[id]
		out = append(out, backupNode{id: id, said: said, backups: record.Backups})
	}
	slices.SortFunc(out, func(a, b backupNode) int { return cmp.Compare(a.id, b.id) })
	return out, nil
}

// backupSchedule is b as the answer sends it, nil for none.
func backupSchedule(b *coord.BackupSchedule) *BackupScheduleRow {
	if b == nil {
		return nil
	}
	set := func(at time.Time) *time.Time {
		if at.IsZero() {
			return nil
		}
		at = at.UTC()
		return &at
	}
	var copies *BackupCopiesRow
	if c := b.Copies; c != nil {
		copies = &BackupCopiesRow{Where: c.Where, Kept: c.Kept, Newest: set(c.Newest), Copying: set(c.Copying),
			Since: set(c.Since), Failure: c.Failure, Overdue: c.Overdue}
	}
	return &BackupScheduleRow{Dir: b.Dir, IntervalSeconds: int64(b.Interval / time.Second), Copies: copies,
		Kept: b.Kept, Bytes: b.Bytes, Newest: set(b.Newest), Next: b.Next.UTC(), Taking: set(b.Taking),
		Owed: b.Owed, Since: set(b.Since), Needs: b.Needs, Free: b.Free,
		Test: BackupTestRow{Passed: set(b.Tests.Passed), Refused: set(b.Tests.Refused), InARow: b.Tests.InARow,
			Since: set(b.Tests.Since), Owed: b.Tests.Owed, Needs: b.Tests.Needs, Free: b.Tests.Free,
			Unproven: b.Tests.Unproven}}
}

// firstStream is the first log a row reaches, in its covers' own order — the
// one log an acknowledgement names.
func firstStream(row BackupPointRow) string {
	if len(row.Covers) == 0 {
		return ""
	}
	return row.Covers[0].Stream
}
