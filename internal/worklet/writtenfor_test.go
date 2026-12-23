package worklet_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/routing"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// workingForField is the versioned field a record written for somebody names.
const workingForField = "MutationRecord.WorkingFor"

// AN AGENT'S WRITE CARRIES WHOM IT WAS WRITTEN FOR (ADR-0109): a task filed in
// a turn ada woke records ada and names the field (a build that does not read it
// retains the record rather than waking the assignee for the agent) even if it
// wakes nobody, as the pickup reads a creation long after any wake; a turn nobody
// woke names none. An agent's writer stating nobody, and a person's handed a
// carrier, write nothing. A decoded actor already states it, so a data node
// never refuses an older node's write (held by internal/estate's
// TestATrackerActorCrossesTheWireAsItWasStated and
// TestAnAgentsWriteFromABuildWithoutTheCarrierRunsAsItsSeatsOwn, and by
// internal/engine's TestAnAgentsTrackerWriteFromABuildWithoutTheCarrierRunsForNobody).
// Mutation: no carrier on the record (ada's task carries nobody); carry only on
// a waking creation (the quiet one too); recordedFor not refusing (the unstated agent's task lands).
func TestAnAgentsWriteThatWakesSomebodyCarriesWhomItWasWrittenFor(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for _, c := range []struct {
		id         string
		kind       worklet.AuthorKind
		writtenFor types.WrittenFor
		woken      bool
		want       *types.WorkingFor
		needs      []string
	}{
		{"t-for-ada", worklet.AuthorAgent, types.ForTurn(ada), true, ada, []string{workingForField}},
		{"t-quiet-for-ada", worklet.AuthorAgent, types.ForTurn(ada), false, ada, []string{workingForField}},
		{"t-by-a-turn-nobody-woke", worklet.AuthorAgent, types.ForTurn(nil), true, nil, nil},
	} {
		w := r.writer.As("dev", c.kind, worklet.Provenance{WrittenFor: c.writtenFor})
		task := newTask(c.id)
		task.Key, task.Reporter = "", "dev"
		var wake *worklet.Notify
		if c.woken {
			wake = worklet.Wake{Kind: worklet.ChangeCreated, After: task}.Notify(nil)
		}
		if _, err := w.CreateTask(t.Context(), "op-"+c.id, task, wake); err != nil {
			t.Fatalf("dev files %s: %v", c.id, err)
		}
		r.drain()
		record, err := worklet.Decode(r.lastRecord(t))
		if err != nil {
			t.Fatalf("decode %s: %v", c.id, err)
		}
		if !reflect.DeepEqual(record.WorkingFor, c.want) || !slices.Equal(record.Needs, c.needs) {
			t.Errorf("%s is recorded written for %+v needing %q, want %+v needing %q",
				c.id, record.WorkingFor, record.Needs, c.want, c.needs)
		}
	}

	for _, c := range []struct {
		name       string
		kind       worklet.AuthorKind
		writtenFor types.WrittenFor
		cause      error
	}{
		{"an agent that states nobody", worklet.AuthorAgent, types.WrittenFor{}, types.ErrWrittenForUnstated},
		{"a person handed a carrier", worklet.AuthorHuman, types.ForTurn(ada), types.ErrWrittenForNotAnAgents},
	} {
		w := r.writer.As("dev", c.kind, worklet.Provenance{WrittenFor: c.writtenFor})
		task := newTask("t-refused")
		task.Key, task.Reporter = "", "dev"
		_, err := w.CreateTask(t.Context(), "op-refused-"+string(c.kind), task,
			worklet.Wake{Kind: worklet.ChangeCreated, After: task}.Notify(nil))
		if !errors.Is(err, c.cause) {
			t.Errorf("%s files a task: %v, want refused for %v", c.name, err, c.cause)
		}
	}
}

// A RECORD A LATER TURN READS CARRIES WHOM IT WAS WRITTEN FOR, AND NO OTHER DOES
// (ADR-0109). The pickup reads creations and assignee moves (any patch changing
// the assignee, a status move taking the item too), so they carry it whatever
// they wake; a reassertion and a move's alias for the old key are neither. Any
// other record carries it only where its wake proves an agent besides the
// writer may start a turn, a status move's fallback lead included; the rest name
// only what else they carry (a quiet comment, its author's statement).
// Mutation: drop the creation-and-move arm (the self-assigned creation and the
// self-take carry nobody); decide a move by kind (the self-take does); carry on
// any assignee-kind record (the reassertion carries ada); carry on every
// OpCreate (the alias does); decide with noticeWakes (the lead fallback carries
// nobody); carry on every wake (the quiet comments and the watch carry ada).
func TestARecordALaterTurnReadsCarriesWhomItWasWrittenFor(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	ctx := t.Context()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	dev := r.writer.As("dev", worklet.AuthorAgent, worklet.Provenance{WrittenFor: types.ForTurn(ada)})
	last := func(t *testing.T, what string) worklet.MutationRecord {
		t.Helper()
		r.drain()
		record, err := worklet.Decode(r.lastRecord(t))
		if err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		return record
	}
	// update writes patch to id as dev, its wake built as the write paths build
	// it, then adjusted by shape and tweak.
	update := func(t *testing.T, op, id string, patch worklet.TaskPatch, kind worklet.ChangeKind,
		leads worklet.Leads, shape func(*worklet.Wake), tweak func(*worklet.Notify)) worklet.MutationRecord {
		t.Helper()
		detail, err := r.reader.Task(ctx, id, worklet.DetailWants{},
			statelog.Freshness{Level: statelog.ReadSession})
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		w := worklet.Wake{Kind: kind, Before: detail.Task, After: detail.Task}
		if shape != nil {
			shape(&w)
		}
		n := w.Notify(leads)
		if tweak != nil {
			tweak(n)
		}
		if _, err := dev.UpdateTask(ctx, op, id, "ENG", worklet.NoIfMatch, patch, kind, n); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		return last(t, op)
	}
	no := false
	comment := func(op string) (worklet.TaskPatch, func(*worklet.Wake)) {
		c := worklet.Comment{ID: op, Author: "dev", AuthorKind: worklet.AuthorAgent, Body: "noted",
			CreatedAt: wednesday}
		return worklet.TaskPatch{Comment: &c}, func(w *worklet.Wake) {
			c.Task = w.After.ID
			w.Comment, w.Asks = &c, &no
		}
	}

	// THE ITEMS: ana's, nobody's, dev's own with a watcher who left, and one
	// only dev ever touched.
	fileFor(t, r, "w-ana", "ana", worklet.StatusTodo, worklet.PriorityNormal)
	fileFor(t, r, "w-free", "", worklet.StatusTodo, worklet.PriorityNormal)
	watched := newTask("w-watched")
	watched.Key, watched.Reporter, watched.Assignee = "", "dev", "dev"
	watched.Watchers = []string{"wanda"}
	if _, err := dev.CreateTask(ctx, "op-w-watched", watched, nil); err != nil {
		t.Fatalf("file w-watched: %v", err)
	}
	r.drain()
	own := newTask("w-own")
	own.Key, own.Reporter, own.Assignee = "", "dev", "dev"
	// A SELF-ASSIGNED CREATION THAT WAKES NOBODY: its only candidates are dev.
	if _, err := dev.CreateTask(ctx, "op-w-own", own,
		worklet.Wake{Kind: worklet.ChangeCreated, After: own}.Notify(nil)); err != nil {
		t.Fatalf("file w-own: %v", err)
	}
	created := last(t, "w-own's creation")

	devHandle, anaHandle := "dev", "ana"
	started := worklet.StatusInProgress
	commentPatch, commentShape := comment("c-quiet-ana")
	ownPatch, ownShape := comment("c-quiet-own")
	answerPatch, answerShape := comment("c-answers-qa")
	owingPatch, owingShape := comment("c-owing-qa")
	for _, c := range []struct {
		name   string
		record func(t *testing.T) worklet.MutationRecord
		want   *types.WorkingFor
		needs  []string
	}{
		{"a self-assigned creation that wakes nobody", func(*testing.T) worklet.MutationRecord { return created },
			ada, []string{workingForField}},
		{"a reassertion of the holder, which moves nothing", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-reassert", "w-ana", worklet.TaskPatch{Assignee: &anaHandle},
				worklet.ChangeAssignee, nil, nil, nil)
		}, nil, nil},
		{"the alias a move claims for the item's old key", func(t *testing.T) worklet.MutationRecord {
			if _, err := r.writer.WriteDocument(t.Context(), "op-project-ops", worklet.ProjectSubject("OPS"), "",
				worklet.Project{V: 1, Key: "OPS", Name: "Operations", CreatedAt: wednesday, UpdatedAt: wednesday},
				worklet.ChangeProjectCreated, nil); err != nil {
				t.Fatalf("seed OPS: %v", err)
			}
			r.drain()
			fileFor(t, r, "w-moved", "ana", worklet.StatusTodo, worklet.PriorityNormal)
			from, err := r.log.End(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			if _, err := dev.MoveTaskToProject(t.Context(), "op-move", "w-moved", "OPS", nil); err != nil {
				t.Fatalf("dev moves w-moved to OPS: %v", err)
			}
			r.drain()
			to, err := r.log.End(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			for seq := from + 1; seq <= to; seq++ {
				if record := r.recordAt(t, seq); record.Op == worklet.OpCreate &&
					record.Subject.Kind == worklet.AliasSubject("ENG-1", 1).Kind {
					return record
				}
			}
			t.Fatalf("the move of w-moved claimed no alias between %d and %d", from, to)
			return worklet.MutationRecord{}
		}, nil, nil},
		{"a self-take recorded as a status move that wakes nobody", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-take", "w-free", worklet.TaskPatch{Status: &started, Assignee: &devHandle},
				worklet.ChangeStatus, nil, func(w *worklet.Wake) {
					w.After.Status, w.After.StatusGroup, w.After.Assignee = started, started.Group(), "dev"
				}, nil)
		}, ada, []string{workingForField}},
		{"a status move told only to a watcher, falling back on the lead", func(t *testing.T) worklet.MutationRecord {
			record := update(t, "op-start-watched", "w-watched", worklet.TaskPatch{Status: &started},
				worklet.ChangeStatus, fixedLeads{project: "lena"}, func(w *worklet.Wake) {
					w.After.Status, w.After.StatusGroup = started, started.Group()
				}, nil)
			// ROUTED BY A ROSTER WANDA HAS LEFT, it wakes the lead.
			routed := worklet.Route(worklet.Candidates(record.Notify),
				func(h string) bool { return h != "wanda" }, "dev")
			if !slices.ContainsFunc(routed, func(c routing.Candidate[worklet.Reason]) bool {
				return c.Handle == "lena"
			}) {
				t.Errorf("the status move routed without wanda reached %+v, want the lead", routed)
			}
			return record
		}, ada, []string{workingForField}},
		{"a comment that asks nothing and names nobody, on ana's item", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-c-quiet-ana", "w-ana", commentPatch, worklet.ChangeComment, nil, commentShape, nil)
		}, nil, []string{"Snapshot.CommentAsks"}},
		{"a comment that asks nothing, which nobody else hears", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-c-quiet-own", "w-own", ownPatch, worklet.ChangeComment, nil, ownShape, nil)
		}, nil, []string{"Snapshot.CommentAsks"}},
		{"a watch gesture", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-watch", "w-ana", worklet.TaskPatch{Watch: &worklet.WatchIntent{
				Handle: "designer", Watch: true}}, worklet.ChangeWatchers, nil, func(w *worklet.Wake) {
				w.After.Watchers = append(slices.Clone(w.After.Watchers), "designer")
			}, nil)
		}, nil, nil},
		{"a comment that asks nothing and answers an agent's ask", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-c-answers-qa", "w-own", answerPatch, worklet.ChangeComment, nil, answerShape,
				func(n *worklet.Notify) { n.Snapshot.AnsweredAuthor = "qa" })
		}, ada, []string{workingForField, "Snapshot.CommentAsks"}},
		{"a reply that asks nothing in a thread that still owes an agent", func(t *testing.T) worklet.MutationRecord {
			return update(t, "op-c-owing-qa", "w-own", owingPatch, worklet.ChangeComment, nil, owingShape,
				func(n *worklet.Notify) { n.Snapshot.ThreadOwing = []string{"qa"} })
		}, ada, []string{workingForField, "Snapshot.CommentAsks", "Snapshot.ThreadOwing"}},
	} {
		record := c.record(t)
		switch {
		case !reflect.DeepEqual(record.WorkingFor, c.want):
			t.Errorf("%s is recorded written for %+v, want %+v", c.name, record.WorkingFor, c.want)
		case !slices.Equal(record.Needs, c.needs):
			t.Errorf("%s says it needs %q, want %q: a build without a field it names and does not "+
				"carry retains it for nothing", c.name, record.Needs, c.needs)
		}
	}
}
