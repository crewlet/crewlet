package coord_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A NODE HAS KEPT ITS ROW SINCE THE FIRST OF THOSE THAT FOLLOWED ONE ANOTHER IN TIME: this one, where
// it is the first, or comes too long after the last, or its node said nothing of any before.
//
// Mutation: go on with a run that had broken off, or from before the store's clock was set back, or
// begin another with each row.
func TestSinceWhenANodeKeptItsRow(t *testing.T) {
	t.Parallel()
	const within = 40 * time.Second
	first := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) coord.Stored[coord.InPositions] {
		return coord.StoredOn[coord.InPositions](first.Add(d))
	}
	for name, tc := range map[string]struct {
		since, to coord.Stored[coord.InPositions]
		want      time.Duration
	}{
		"the first of all":                 {want: time.Hour},
		"one that follows the last":        {at(0), at(time.Hour - within), 0},
		"one that comes too long after it": {at(0), at(time.Hour - within - time.Nanosecond), time.Hour},
		"one stored before the last":       {at(2 * time.Hour), at(3 * time.Hour), time.Hour},
	} {
		row := coord.NodePositions{StoredAt: at(time.Hour), KeptSince: tc.since, KeptTo: tc.to}
		if got := row.Kept(within); !got.Equal(at(tc.want)) {
			t.Errorf("%s: its node has kept its row since %v, want %v", name, got, at(tc.want))
		}
	}
	if got := (coord.NodePositions{}).Kept(within); !got.IsZero() {
		t.Errorf("a node with no row has kept it since %v", got)
	}
}

// A NODE LAST RAN AS IT WROTE ITS ROW, UNLESS THAT SAYS WHEN: a row of an older build says nothing of a
// start and is judged as one of a node that runs, and the first of a node that never ran begins its
// count. Never later than the row itself, though the store's clock was set back since.
//
// Mutation: answer what the row says alone, or the later of the two; have a row that says nothing be
// one of a node that never ran.
func TestWhenANodeLastRan(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) coord.Stored[coord.InPositions] {
		return coord.StoredOn[coord.InPositions](first.Add(d))
	}
	for name, tc := range map[string]struct {
		row  string
		want coord.Stored[coord.InPositions]
	}{
		"it runs, or an older build wrote the row": {`{"node_id":"node-a"}`, at(time.Hour)},
		"its start isn't over":                     {`{"node_id":"node-a","last_ran":"2026-12-26T09:00:00Z"}`, at(0)},
		"the store's clock was set back since":     {`{"node_id":"node-a","last_ran":"2026-12-26T13:00:00Z"}`, at(time.Hour)},
	} {
		var row coord.NodePositions
		var clock coord.NodeClock
		if err := errors.Join(json.Unmarshal([]byte(tc.row), &row), json.Unmarshal([]byte(tc.row), &clock)); err != nil {
			t.Fatal(err)
		}
		row.StoredAt, clock.StoredAt = at(time.Hour), at(time.Hour)
		if ran := row.Ran(); !ran.Equal(tc.want) {
			t.Errorf("%s: by its positions row it last ran at %v, want %v", name, ran, tc.want)
		}
		if ran := clock.Ran(); !ran.Equal(tc.want) {
			t.Errorf("%s: by its clock row it last ran at %v, want %v", name, ran, tc.want)
		}
	}
	if ran := (coord.NodePositions{}).Ran(); !ran.IsZero() {
		t.Errorf("a node with no row last ran at %v", ran)
	}
}

// A POSITIONS ROW AND A TRIM FLOOR ARE THE PINNED BYTES. Both are shared in
// the positions bucket with no age, written by one build and read by another
// through every rolling upgrade, so what a current node writes is pinned as
// literal bytes, every field included: "the same fields" is a claim a
// reordering, a renamed tag or an unintended field would all pass. A key here
// is a log's domain name and nothing else.
func TestAPositionsRowAndAFloorAreThePinnedBytes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	created := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	stored := time.Date(2026, 9, 28, 11, 59, 0, 0, time.UTC)
	snapped := time.Date(2026, 9, 28, 3, 0, 0, 0, time.UTC)

	row := coord.NodePositions{
		NodeID: "node-a", At: at, EngineVersion: "v0.0.0-test",
		KeptSince: coord.StoredOn[coord.InPositions](snapped), KeptTo: coord.StoredOn[coord.InPositions](stored),
		LastRan: coord.StoredOn[coord.InPositions](created),
		Domains: map[string]coord.DomainPosition{
			"tracker": {
				Seq: 7, Generation: 1, AppliedThrough: 6,
				StreamCreatedAt: created, CheckpointStoredAt: stored,
				OpenerSeq: 8, OpenerStoredAt: at,
				SnapshotSeq: 5, SnapshotGeneration: 1, SnapshotAt: snapped,
				Deferred: 1, LogDiverged: true,
			},
			"pages": {Seq: 3, Generation: 1, AppliedThrough: 3},
		},
		SnapshotBytes: 4096, SnapshotSkip: "lagging",
	}
	floor := coord.TrimFloor{
		Domain: "tracker", Generation: 1, TrimTo: 0, Floor: 5,
		BlockedBy: "applied", BlockedSince: snapped,
		Terms: []coord.TrimTerm{
			{Name: "applied", Detail: "the live data nodes could not be listed"},
			{Name: "max_age", Seq: 9, Known: true},
			{Name: "wake_feed", Known: true, Absent: true},
		},
		At: at, By: "node-a",
	}

	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"a positions row": {row, `{"node_id":"node-a","at":"2026-09-28T12:00:00Z",` +
			`"engine_version":"v0.0.0-test",` +
			`"kept_since":"2026-09-28T03:00:00Z","kept_to":"2026-09-28T11:59:00Z",` +
			`"last_ran":"2026-09-01T08:00:00Z","domains":{` +
			`"pages":{"seq":3,"generation":1,"applied_through":3},` +
			`"tracker":{"seq":7,"generation":1,"applied_through":6,` +
			`"stream_created_at":"2026-09-01T08:00:00Z",` +
			`"checkpoint_stored_at":"2026-09-28T11:59:00Z",` +
			`"opener_seq":8,"opener_stored_at":"2026-09-28T12:00:00Z",` +
			`"snapshot_seq":5,"snapshot_generation":1,"snapshot_at":"2026-09-28T03:00:00Z",` +
			`"deferred":1,"log_diverged":true}},` +
			`"snapshot_bytes":4096,"snapshot_skip":"lagging"}`},
		"a row with nothing but positions": {coord.NodePositions{NodeID: "node-b", At: at,
			Domains: map[string]coord.DomainPosition{"tracker": {Seq: 1, Generation: 1, AppliedThrough: 1}}},
			`{"node_id":"node-b","at":"2026-09-28T12:00:00Z","domains":{"tracker":` +
				`{"seq":1,"generation":1,"applied_through":1}}}`},
		"a blocked trim floor": {floor, `{"domain":"tracker","generation":1,"trim_to":0,"floor":5,` +
			`"blocked_by":"applied","blocked_since":"2026-09-28T03:00:00Z","terms":[` +
			`{"name":"applied","seq":0,"known":false,"detail":"the live data nodes could not be listed"},` +
			`{"name":"max_age","seq":9,"known":true},` +
			`{"name":"wake_feed","seq":0,"known":true,"absent":true}],` +
			`"at":"2026-09-28T12:00:00Z","by":"node-a"}`},
		"a floor that removed records": {coord.TrimFloor{Domain: "usage", Generation: 1, TrimTo: 5, Floor: 5,
			Removed: 5, RemovedFrom: created, RemovedAt: at, LeftAt: at, OpenedSeq: 3, OpenedAt: created, At: at, By: "node-a"},
			`{"domain":"usage","generation":1,"trim_to":5,"floor":5,"removed":5,` +
				`"removed_from":"2026-09-01T08:00:00Z","removed_at":"2026-09-28T12:00:00Z",` +
				`"left_at":"2026-09-28T12:00:00Z","opened_seq":3,"opened_at":"2026-09-01T08:00:00Z",` +
				`"at":"2026-09-28T12:00:00Z","by":"node-a"}`},
	} {
		got, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(got) != tc.want {
			t.Errorf("%s is written as\n\t%s\nand the pinned record is\n\t%s", name, got, tc.want)
		}
	}
}
