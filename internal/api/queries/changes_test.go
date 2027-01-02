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
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
)

// changed is an event store holding what moved, each row as its writer leaves it: a
// revision under its author, whatever a node says of itself under the node.
func changed(t *testing.T, rows ...endedAt) queries.Sources {
	t.Helper()
	log := openStore(t).Events()
	for _, row := range rows {
		ev := events.NewFrom(row.data, events.TraceContext{})
		ev.Source, ev.Node, ev.Timestamp = row.node, row.node, row.at
		if _, company := row.data.(types.ConfigRevisionActivated); company {
			ev.Source, ev.Node = "maya", "node-a"
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{ID: row.id, Type: ev.Type, Source: ev.Source, Time: row.at,
			Category: "lifecycle", Actor: ev.Actor(), Summary: ev.Summary(), Tags: store.ExtractTags(raw),
			Payload: raw}); err != nil {
			t.Fatal(err)
		}
	}
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log),
		Now: func() time.Time { return backupNow }}
}

// flooredAt is an event log read as of one instant.
type flooredAt struct {
	queries.FleetEvents
	at time.Time
}

func (f flooredAt) List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	listed, read, err := f.FleetEvents.List(ctx, q)
	listed.FloorAt = f.at
	return listed, read, err
}

func askChanges(t *testing.T, s queries.Sources, params map[string]any) queries.ChangesAnswer {
	t.Helper()
	got, ok := answer(t, s, "changes", params).(queries.ChangesAnswer)
	if !ok {
		t.Fatal("changes answered something else")
	}
	return got
}

func idsOf(rows []queries.ChangeRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// everyKind is one change of each kind in the day before [backupNow], and one of each
// from two days earlier.
func everyKind() []endedAt {
	revision := func(id, said string) events.Payload {
		return types.ConfigRevisionActivated{RevisionID: id, RevisionSummary: said, CreatedBy: "maya", CreatedByKind: "human"}
	}
	setting := types.NodeChanged{What: types.NodeSetting, Name: "backup.dir", Before: "/srv/a", After: "/srv/b"}
	return []endedAt{
		{"start", backupNow.Add(-2 * time.Hour), types.OrgStarted{OrgName: "Acme"}, "node-b"},
		{"setting", backupNow.Add(-2*time.Hour + time.Second), setting, "node-b"},
		{"revision", backupNow.Add(-3 * time.Hour), revision("rev-2", "give the writers a bigger model"), "node-a"},
		{"old-start", backupNow.Add(-50 * time.Hour), types.OrgStarted{OrgName: "Acme"}, "node-a"},
		{"old-setting", backupNow.Add(-49 * time.Hour), setting, "node-a"},
		{"old-revision", backupNow.Add(-51 * time.Hour), revision("rev-1", ""), "node-a"},
		{"order", backupNow.Add(-2*time.Hour - time.Minute), ordered("restart", types.AuditApplied), "node-a"},
		{"refused-order", backupNow.Add(-2*time.Hour - 2*time.Minute), ordered("restart", types.AuditRefused), "node-a"},
		{"old-order", backupNow.Add(-50*time.Hour - time.Minute), ordered("drain", types.AuditUnknown), "node-a"},
		{"join", backupNow.Add(-2*time.Hour - 2*time.Minute - 30*time.Second), letIn(types.AuditApplied), "node-a"},
		{"refused-join", backupNow.Add(-2*time.Hour - 2*time.Minute - 45*time.Second), letIn(types.AuditRefused), "node-a"},
		{"old-join", backupNow.Add(-50*time.Hour - 90*time.Second), letIn(types.AuditUnknown), "node-a"},
		{"fleet", backupNow.Add(-2*time.Hour - 3*time.Minute), copiesSet(types.AuditApplied), "node-a"},
		{"refused-fleet", backupNow.Add(-2*time.Hour - 4*time.Minute), copiesSet(types.AuditRefused), "node-a"},
		{"old-fleet", backupNow.Add(-50*time.Hour - 2*time.Minute), copiesSet(types.AuditUnknown), "node-a"},
		{"store", backupNow.Add(-2*time.Hour - 5*time.Minute), storeGivenUp(types.AuditApplied), "node-a"},
		{"refused-store", backupNow.Add(-2*time.Hour - 6*time.Minute), storeGivenUp(types.AuditRefused), "node-a"},
		{"old-store", backupNow.Add(-50*time.Hour - 3*time.Minute), storeGivenUp(types.AuditUnknown), "node-a"},
		{"key", backupNow.Add(-2*time.Hour - 7*time.Minute), keyRenewed(types.AuditApplied), "node-a"},
		{"refused-key", backupNow.Add(-2*time.Hour - 8*time.Minute), keyRenewed(types.AuditRefused), "node-a"},
		{"old-key", backupNow.Add(-50*time.Hour - 4*time.Minute), keyRenewed(types.AuditUnknown), "node-a"},
	}
}

// letIn is a server that ada let in as node-d, through whichever node took it.
func letIn(outcome types.AuditOutcome) types.NodeJoinActed {
	return types.NewNodeJoinActed(types.NodeJoinActed{ActorName: "ada", Action: types.NodeJoinApprove, Machine: "build-box", Node: "node-d",
		Outcome: outcome})
}

// keyRenewed is another key for the whole fleet that ada asked for, through whichever node took it.
func keyRenewed(outcome types.AuditOutcome) types.FleetKeyActed {
	return types.NewFleetKeyActed(types.FleetKeyActed{ActorName: "ada", Action: types.FleetKeyRenew, Outcome: outcome})
}

// storeGivenUp is an object store that ada said is gone for good, through whichever node took it.
func storeGivenUp(outcome types.AuditOutcome) types.ObjectStoreGivenUp {
	return types.NewObjectStoreGivenUp(types.ObjectStoreGivenUp{ActorName: "ada", Outcome: outcome, Store: "nats"})
}

// copiesSet is the whole fleet's streams given another number of copies by ada, through whichever node took it.
func copiesSet(outcome types.AuditOutcome) types.FleetSettingsChanged {
	return types.NewFleetSettingsChanged(types.FleetSettingsChanged{ActorName: "ada", Outcome: outcome,
		Settings: []types.FleetSettingMove{{Name: "stream.replicas", Before: "1", After: "3"}}})
}

// ordered is node-b told by ada, through whichever node took it.
func ordered(action string, outcome types.AuditOutcome) types.NodeOrdered {
	return types.NewNodeOrdered(types.NodeOrdered{ActorName: "ada", Ordered: "node-b", Action: action, Outcome: outcome})
}

// WHAT CHANGED IS ONE LIST, newest first: the company's own changes and the whole fleet's
// with whose they are, and each node's, by the node. With no window it is the day before
// now. What was refused changed nothing, and an order is of the node that was told, or that
// was let in, not of the one that took it; a change of the whole fleet's is of none.
//
// Mutations: leave a kind out; keep each kind's own order; read the author or the node
// off the other; answer the whole log where no window is given; list a refused order, or
// a refused change of the fleet's, its files' or its key; say on which node one of those was asked for.
func TestWhatChangedIsOneListOfTheCompanysAndEachNodes(t *testing.T) {
	t.Parallel()
	s := changed(t, everyKind()...)
	s.Events = flooredAt{FleetEvents: s.Events, at: backupNow}
	got := askChanges(t, s, nil)
	want := []queries.ChangeRow{
		{ID: "setting", At: backupNow.Add(-2*time.Hour + time.Second), Kind: queries.ChangeNode, Node: "node-b",
			Said: "`backup.dir` went from /srv/a to /srv/b"},
		{ID: "start", At: backupNow.Add(-2 * time.Hour), Kind: queries.ChangeStart, Node: "node-b", Said: "Started"},
		{ID: "order", At: backupNow.Add(-2*time.Hour - time.Minute), Kind: queries.ChangeOrder, Node: "node-b", Author: "ada",
			Said: "ada told node-b to restart"},
		{ID: "join", At: backupNow.Add(-2*time.Hour - 2*time.Minute - 30*time.Second), Kind: queries.ChangeOrder, Node: "node-d", Author: "ada",
			Said: "ada let a server join as node-d"},
		{ID: "fleet", At: backupNow.Add(-2*time.Hour - 3*time.Minute), Kind: queries.ChangeFleet, Author: "ada",
			Said: "ada changed for the whole fleet: stream.replicas from 1 to 3"},
		{ID: "store", At: backupNow.Add(-2*time.Hour - 5*time.Minute), Kind: queries.ChangeFleet, Author: "ada",
			Said: "ada gave up the object store nats"},
		{ID: "key", At: backupNow.Add(-2*time.Hour - 7*time.Minute), Kind: queries.ChangeKey, Author: "ada",
			Said: "ada renewed the encryption key"},
		{ID: "revision", At: backupNow.Add(-3 * time.Hour), Kind: queries.ChangeCompany, Author: "maya", Revision: "rev-2",
			Said: "Config revision activated: give the writers a bigger model"},
	}
	if !slices.Equal(got.Changes, want) {
		t.Errorf("it answers\n%+v\nwant\n%+v", got.Changes, want)
	}
	if !got.Until.Equal(backupNow) || !got.Since.Equal(backupNow.Add(-24*time.Hour)) || got.More {
		t.Errorf("the window is %s to %s, more=%v; want the day before now, whole", got.Since, got.Until, got.More)
	}
	if reach := backupNow.Add(-store.EventHistory); !got.KeptFrom.Equal(reach) {
		t.Errorf("the log is said to reach back to %s, want %s", got.KeptFrom, reach)
	}
}

// A WINDOW HOLDS ITS START AND NOT ITS END, for each kind, so two that meet tell each
// change once; and one that is no window is refused.
//
// Mutations: read either bound off this node's clock alone; leave the end out of what
// is asked.
func TestAWindowOfChangesIsTheOneAskedFor(t *testing.T) {
	t.Parallel()
	s := changed(t, everyKind()...)
	at := func(ago time.Duration) string { return backupNow.Add(-ago).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		params map[string]any
		want   []string
	}{
		"up to an instant": {map[string]any{"until": at(2 * time.Hour)}, []string{"order", "join", "fleet", "store", "key", "revision"}},
		"from an instant":  {map[string]any{"since": at(2 * time.Hour)}, []string{"setting", "start"}},
		"between two": {map[string]any{"since": at(51 * time.Hour), "until": at(49 * time.Hour)},
			[]string{"old-start", "old-order", "old-join", "old-fleet", "old-store", "old-key", "old-revision"}},
	} {
		if got := idsOf(askChanges(t, s, tc.params).Changes); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	r := registryOver(t, s)
	for name, params := range map[string]map[string]any{
		"it ends before it begins": {"since": at(time.Hour), "until": at(2 * time.Hour)},
		"it holds no time":         {"since": at(time.Hour), "until": at(time.Hour)},
		"it is no instant":         {"until": "yesterday"},
	} {
		if _, err := r.Answer(everyGrant(t), "changes", params); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s: err = %v, want ErrBadParams", name, err)
		}
	}
}

// WHAT A NODE SAYS A MOMENT FROM NOW IS IN IT: its clock runs ahead of this one's, and
// what it says is the newest change there is.
//
// Mutation: ask for a window that ends now where none was given.
func TestTheNewestChangeOfANodeWhoseClockRunsAheadIsListed(t *testing.T) {
	t.Parallel()
	s := changed(t, endedAt{"ahead", backupNow.Add(2 * time.Second), types.OrgStarted{OrgName: "Acme"}, "node-b"})
	if got := idsOf(askChanges(t, s, nil).Changes); !slices.Equal(got, []string{"ahead"}) {
		t.Errorf("it answers %v, want the start two seconds ahead", got)
	}
}

// A FULL PAGE IS THE NEWEST OF EVERY KIND, and says there is more, of one kind alone too.
//
// Mutations: page each kind and join the pages, and a node that restarts all day hides
// the revision that broke it, or the page holds several times what it says; say there is
// more only of what the kinds together pass a page by.
func TestAFullPageOfChangesIsTheNewestOfEveryKind(t *testing.T) {
	t.Parallel()
	var rows []endedAt
	for i := range 60 {
		at := backupNow.Add(-time.Duration(i+1) * time.Minute)
		rows = append(rows,
			endedAt{fmt.Sprintf("n-%02d", i), at.Add(-time.Second), types.NodeChanged{What: types.NodeRelease, Before: "a", After: "b"}, "node-b"},
			endedAt{fmt.Sprintf("s-%02d", i), at.Add(-2 * time.Second), types.OrgStarted{OrgName: "Acme"}, "node-b"},
			endedAt{fmt.Sprintf("r-%02d", i), at.Add(-3 * time.Second), types.ConfigRevisionActivated{RevisionID: "r"}, "node-a"})
	}
	got := askChanges(t, changed(t, rows...), nil)
	if len(got.Changes) != queries.ChangesPage || !got.More {
		t.Fatalf("%d changes answer %d rows, more=%v; want a page of %d and more", len(rows), len(got.Changes),
			got.More, queries.ChangesPage)
	}
	for i, r := range got.Changes {
		if r.ID != rows[i].id {
			t.Fatalf("row %d is %s, want %s, the newest of every kind", i, r.ID, rows[i].id)
		}
	}
	var starts []endedAt
	for i := range queries.ChangesPage + 1 {
		starts = append(starts, endedAt{fmt.Sprintf("s-%03d", i), backupNow.Add(-time.Duration(i+1) * time.Minute),
			types.OrgStarted{OrgName: "Acme"}, "node-b"})
	}
	if got := askChanges(t, changed(t, starts...), nil); len(got.Changes) != queries.ChangesPage || !got.More {
		t.Errorf("%d starts answer %d rows, more=%v; want a page and more", len(starts), len(got.Changes), got.More)
	}
}

// EVERY KIND IS READ AT ONE INSTANT, the first one's: instants a moment apart are windows
// of their own, and a change can fall between them.
//
// Mutation: ask for each kind at its own.
func TestEveryKindOfChangeIsReadAtOneInstant(t *testing.T) {
	t.Parallel()
	s := changed(t, everyKind()...)
	spy := &askedOf{FleetEvents: s.Events}
	s.Events = spy
	askChanges(t, s, nil)
	if len(spy.asked) != len(queries.ChangeKinds)+2 {
		t.Fatalf("it asked %d times, want once a kind, and twice for what a node was told and for the whole fleet's", len(spy.asked))
	}
	for _, q := range spy.asked[1:] {
		if q.At.IsZero() || !q.At.Equal(spy.answered[0].At) || !q.FloorAt.Equal(spy.answered[0].FloorAt) {
			t.Errorf("%s was read at %s over %s, want the first kind's %s over %s", q.Type, q.At, q.FloorAt,
				spy.answered[0].At, spy.answered[0].FloorAt)
		}
	}
}

// askedOf is a fleet's event log that keeps what it was asked and what it answered.
type askedOf struct {
	queries.FleetEvents
	asked    []store.ListQuery
	answered []eventfan.Listing
}

func (a *askedOf) List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	rows, read, err := a.FleetEvents.List(ctx, q)
	a.asked, a.answered = append(a.asked, q), append(a.answered, rows)
	return rows, read, err
}

// A NODE THAT DID NOT ANSWER FOR ONE KIND IS NOT ANSWERED FOR, whichever it is: nothing
// listed for it is not nothing changed.
//
// Mutation: keep one listing's coverage.
func TestChangesMissingAnyKindNameTheNode(t *testing.T) {
	t.Parallel()
	for _, kind := range []events.Payload{types.ConfigRevisionActivated{}, types.NodeChanged{}, types.OrgStarted{},
		types.NodeOrdered{}, types.NodeJoinActed{}, types.FleetSettingsChanged{}, types.ObjectStoreGivenUp{}, types.FleetKeyActed{}} {
		s := changed(t, everyKind()...)
		s.Events = halfHeard{FleetEvents: s.Events, lost: kind.EventType()}
		if got := askChanges(t, s, nil).Coverage; got.Complete || !slices.ContainsFunc(got.Nodes,
			func(n eventfan.NodeCoverage) bool { return n.ID == "node-b" && !n.Answered }) {
			t.Errorf("node-b's %s rows are missing, and the changes cover %+v", kind.EventType(), got)
		}
	}
}

// THE FINDING'S PAGE READS WHAT THE ENGINE SENDS, field for field in both directions,
// and names every kind it sends.
func TestAFindingsPageReadsWhatTheChangesAnswerSends(t *testing.T) {
	t.Parallel()
	body := asMap(t, askChanges(t, changed(t, everyKind()...), nil))
	holdShape(t, "ChangesAnswer", []map[string]any{body}, false)
	holdShape(t, "ChangeRow", rowsOf(t, body["changes"]), false)
	got, err := clientsource.Union(clientsource.Tree(t), "ChangeKind")
	if err != nil {
		t.Fatalf("%v — this gate cannot run without the client's declaration", err)
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(stringsOf(queries.ChangeKinds))); !slices.Equal(got, want) {
		t.Errorf("the dashboard's ChangeKind is %v; the engine sends %v", got, want)
	}
	for _, k := range queries.ChangeKinds {
		if !k.Valid() {
			t.Errorf("kind %q is listed and not valid", k)
		}
	}
}
