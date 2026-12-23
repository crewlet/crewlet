package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// A WAKE IS ABOUT WHAT A RUN WROTE BY EXACT IDENTITY: its work item by ref, a
// key or project apart, or its conversation as the record was written; never
// another item or thread, a per-event fallback, an empty set or an item with
// no id.
//
// Mutation: compare an item by key, or match a conversation by prefix, and a
// case goes red.
func TestAWakeIsAboutWhatARunWroteByExactIdentity(t *testing.T) {
	t.Parallel()
	task := types.WorkItem{Backend: types.WorkWorklet, ID: "task-1", Key: "ENG-1", Project: "ENG"}
	change := gitlet.ChangeConversation("c-1")
	wrote := []types.WrittenRecord{types.ItemWritten(task), types.ConversationWritten(change)}
	for _, tc := range []struct {
		name  string
		wrote []types.WrittenRecord
		o     wakeOrigin
		want  bool
	}{
		{"its item, moved since", wrote, wakeOrigin{item: &types.WorkItem{Backend: types.WorkWorklet,
			ID: "task-1", Key: "OPS-9", Project: "OPS"}}, true},
		{"its change", wrote, wakeOrigin{conversation: change}, true},
		{"another item", wrote, wakeOrigin{item: &types.WorkItem{Backend: types.WorkWorklet, ID: "task-2"}}, false},
		{"the same id in another tracker", wrote, wakeOrigin{item: &types.WorkItem{Backend: "jira",
			ID: "task-1"}}, false},
		{"another change", wrote, wakeOrigin{conversation: gitlet.ChangeConversation("c-10")}, false},
		{"a per-event fallback", []types.WrittenRecord{types.ConversationWritten(notify.Fallback("e-1"))},
			wakeOrigin{conversation: notify.Fallback("e-1")}, false},
		{"an item with no id", []types.WrittenRecord{{Kind: types.WrittenItem, ID: string(types.WorkWorklet) + ":"}},
			wakeOrigin{item: &types.WorkItem{Backend: types.WorkWorklet}}, false},
		{"nothing written", nil, wakeOrigin{conversation: change, item: &task}, false},
	} {
		if got := wroteAbout(tc.wrote, tc.o); got != tc.want {
			t.Errorf("%s: about what the run wrote %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A WAKE ABOUT A RECORD THE RUN WROTE REACHES THE RUNNING RUN INSTEAD OF
// WAITING, WHOEVER WROTE IT. Before the run opens the change, the requester's
// comment on it waits as every wake about other work does; once the run's
// bridged call that opened it is recorded (the ledger handing its log the
// record), a fresh read files the comment on the run's record for its job, and a
// colleague's comment on the change with it. A comment on a change the run never
// wrote waits.
//
// Mutation: hand the store no Wrote from the ledger, read no written set in
// routeSeat, or file the requester's comment alone, and this goes red.
func TestAWakeAboutARecordTheRunWroteReachesTheRunningRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newChartRig(t)
	first := r.commentOn(t, "lead", "c-1", "rename the flag before it merges", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if got := r.filed(t); len(got) != 0 {
		t.Fatalf("before the run wrote the change, the record holds wakes %v, want the comment waiting", got)
	}

	row := mustRow(t, r.store, "run-1")
	ledger := newBridgeLedger(r.store)
	ledger.bind(sandbox.OpenedJob{LaunchID: r.job, Round: row.Round})
	opened := mcpbridge.Call{Call: tools.Call{Name: "code_open_change"}, Seq: 1,
		StartedAt: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC),
		Wrote:     []types.WrittenRecord{types.ConversationWritten(gitlet.ChangeConversation("c-1"))}}
	if err := ledger.Record(ctx, "run-1", opened); err != nil {
		t.Fatalf("record the call that opened the change: %v", err)
	}

	other := r.commentOn(t, "ceo", "c-1", "the migration also needs a down step", 8)
	unrelated := r.commentOn(t, "ceo", "c-2", "looks good", 9)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if got, want := r.filed(t), []string{first.ID.String(), other.ID.String()}; !slices.Equal(got, want) {
		t.Fatalf("after the run opened the change, the record holds wakes %v, want the requester's comment "+
			"and the colleague's %v, and never the one of another change, %s", got, want, unrelated.ID)
	}
}

// commentOn publishes to swe's inbox seat's comment on Gitlet change id as a
// person, from the code log's record at seq, stamped with the change's
// conversation as every code wake is.
func (r *routerRig) commentOn(t *testing.T, seat, change, words string, seq uint64) *events.Event {
	t.Helper()
	ev := events.New(types.ExternalNotification{NotificationSource: gitlet.Source, SourceEventType: "comment",
		Sender: seat, Body: words, Addressed: true, Comment: &types.NotificationComment{},
		Metadata: map[string]string{gitlet.MetaChangeID: change, gitlet.MetaVia: string(gitlet.ReasonThread)},
		Writer:   &types.NotificationWriter{Kind: iam.ActorHuman, Seat: seat}}, events.TraceContext{})
	conversation := gitlet.ChangeConversation(change)
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation,
		notify.TriggerField: statelog.Position{Stream: "code", Generation: 1, Seq: seq}.String()}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}
