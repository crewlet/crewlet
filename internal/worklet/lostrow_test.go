package worklet_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// lostRows is what each record of a task, or of what tasks stand in, does where something before it was lost.
func lostRows() []statelogtest.Lost {
	const create, patch, turn, flow, watch = "task/create", "task/patch", "turn/turn", "flow/flow", "watch/watch"
	task := []string{create}
	whole := "the document is whole, and only its version tells of an earlier one"
	before := "the task as it was differs, and what this one changes stands"
	beside := "the project and its other tasks as they were differ, and what this one changes stands"
	out := []statelogtest.Lost{
		{Record: create, Without: []string{create, "project/create"}, Answer: statelogtest.Applies,
			Why: "a parent or a blocker that isn't there is kept by its id, as a purged one is"},
		{Record: create, Without: []string{"project/patch"}, Answer: statelogtest.Applies, Why: beside},
		{Record: patch, Without: task, Answer: statelogtest.LeftOut},
		{Record: patch, Without: []string{create, "project/patch"}, Answer: statelogtest.Applies, Why: beside},
		{Record: patch, Without: []string{patch, turn, flow, watch, "alias/create"}, Answer: statelogtest.Applies, Why: before},
		{Record: "task/tombstone", Without: task, Answer: statelogtest.LeftOut},
		{Record: "task/tombstone", Without: []string{patch, turn, "rankorder/patch"}, Answer: statelogtest.Applies, Why: before},
		{Record: "task/restore", Without: task, Answer: statelogtest.LeftOut},
		{Record: "task/restore", Without: []string{patch, turn, "task/tombstone"}, Answer: statelogtest.Applies, Why: before},
		{Record: "task/purge", Without: []string{create, patch, "task/restore"}, Answer: statelogtest.Applies,
			Why: "the marker is written all the same, and it keeps the task out"},
		{Record: turn, Without: task, Answer: statelogtest.LeftOut},
		{Record: turn, Without: []string{patch, turn}, Answer: statelogtest.Applies,
			Why: "it adds its own spend to what the task has"},
		{Record: flow, Without: task, Answer: statelogtest.LeftOut},
		{Record: watch, Without: task, Answer: statelogtest.LeftOut},
		{Record: watch, Without: []string{watch}, Answer: statelogtest.Applies,
			Why: "a result or an end of a watch that isn't there changes nothing"},
		{Record: "alias/create", Without: task, Answer: statelogtest.LeftOut},
		{Record: "rankorder/patch", Without: []string{create, patch, turn, "rankorder/patch"}, Answer: statelogtest.Applies,
			Why: "it places the tasks that are there, as they are"},
		{Record: "project/patch", Without: []string{"project/create"}, Answer: statelogtest.Applies, Why: whole},
	}
	return slices.Concat(out, statelogtest.LostFramework(), statelogtest.NothingLost("project/create", "tags/patch",
		"catalogue/patch", "view/patch", "person/patch", "file/patch", "counter/patch", "roster/patch"))
}

// lostHistory is a record of every operation this log has, each about what the ones before it made.
func lostHistory() ([][]byte, error) {
	at := time.Unix(1_700_000_000, 0).UTC()
	const project, first, second, third = "ENG", "t-1", "t-2", "t-3"
	var records []worklet.MutationRecord
	var failed error
	about := func(on worklet.Subject, op worklet.OpKind, payload any) {
		body, err := json.Marshal(payload)
		if err != nil && failed == nil {
			failed = err
		}
		rec := taskRecord(on.ID, op, nil, nil)
		rec.OpID, rec.Subject, rec.Mutation = fmt.Sprintf("op-lost-%d", len(records)), on, body
		if on.Kind != worklet.KindTask {
			rec.Kind = ""
		}
		records = append(records, rec)
	}
	task := func(id, key, parent string) {
		t := newTask(id)
		if t.Key = key; parent != "" {
			t.Parent = &parent
		}
		about(worklet.TaskSubject(id), worklet.OpCreate, t)
	}
	eng := worklet.Project{V: worklet.DocumentVersion, Key: project, Name: "Engineering", CreatedAt: at, UpdatedAt: at}
	about(worklet.ProjectSubject(project), worklet.OpCreate, eng)
	eng.Purpose = "what runs"
	about(worklet.ProjectSubject(project), worklet.OpPatch, eng)
	about(worklet.CounterSubject(project), worklet.OpPatch, worklet.Counter{V: worklet.DocumentVersion, Project: project, Last: 3})
	about(worklet.TagsSubject(project), worklet.OpPatch, worklet.TagSet{V: worklet.DocumentVersion, Project: project, UpdatedAt: at})
	about(worklet.CatalogueSubject("fields"), worklet.OpPatch, worklet.FieldCatalogue{V: worklet.DocumentVersion, UpdatedAt: at})
	about(worklet.ViewSubject("view-1"), worklet.OpPatch, worklet.View{V: worklet.DocumentVersion, ID: "view-1", Name: "Mine",
		Type: worklet.ViewList, Container: worklet.Container{Kind: "workspace"}, CreatedAt: at, UpdatedAt: at})
	about(worklet.PersonSubject("ana"), worklet.OpPatch, worklet.Person{V: worklet.DocumentVersion, Handle: "ana", UpdatedAt: at})
	about(worklet.RosterSubject(), worklet.OpPatch, worklet.Roster{V: worklet.DocumentVersion,
		Seats: []string{"ana"}, UpdatedAt: at})
	about(worklet.FileSubject(project, "notes.md"), worklet.OpPatch, worklet.File{V: worklet.DocumentVersion, Project: project,
		Path: "notes.md", Hash: objstore.HashOf([]byte("words")), Size: 5, Object: objstore.KeyAt(at), CreatedAt: at, UpdatedAt: at})

	task(first, "ENG-1", "")
	task(second, "ENG-2", first)
	task(third, "ENG-3", "")
	title, body := "another title", "another body"
	about(worklet.TaskSubject(first), worklet.OpPatch, worklet.TaskPatch{Title: &title})
	about(worklet.TaskSubject(first), worklet.OpPatch, worklet.TaskPatch{Body: &body})
	for _, run := range []string{"run-1", "run-2"} {
		about(worklet.TurnSubject(first), worklet.OpTurn, worklet.TurnRecord{Task: first, Seat: "dev", TurnID: run,
			Trigger: "work_item", Outcome: "done", Spend: worklet.TurnSpend{Turns: 1, Rounds: 1, Input: 10, Output: 1}})
	}
	about(worklet.FlowSubject(first), worklet.OpFlow, worklet.FlowRecord{Task: first, State: worklet.FlowStuck, Since: &at,
		Seat: "ana", ID: worklet.FlowChangeID(first, worklet.FlowStuck, "", &at, "")})
	until := fleettime.New(func() time.Time { return at }, nil).DeadlineIn(time.Hour)
	about(worklet.WatchSubject(first), worklet.OpWatch, worklet.WatchRecord{Watch: "w-1", Task: first,
		Event: worklet.WatchRegistered, Seat: "ana", Every: 300, Until: &until, WakeOn: worklet.WakeOnChange, Said: "watching a page",
		Check: json.RawMessage(`{"kind":"public_url","url":{"host":"acme.example"},"cond":{"op":"equals","value":"200"}}`)})
	about(worklet.WatchSubject(first), worklet.OpWatch, worklet.WatchRecord{Watch: "w-1", Task: first,
		Event: worklet.WatchChanged, Result: &worklet.WatchResult{Outcome: "met", Observed: "200", Digest: "200", At: at}})
	about(worklet.AliasSubject("OPS-7", 1), worklet.OpCreate, worklet.KeyAlias{Key: "OPS-7", TaskID: first})
	about(worklet.RankOrderSubject(project), worklet.OpPatch, worklet.RankOrder{V: worklet.DocumentVersion, Project: project,
		Placements: []worklet.Placement{{Task: second, Rank: "aa"}, {Task: first, Rank: "bb"}}})
	about(worklet.TaskSubject(first), worklet.OpTombstone, worklet.TaskPatch{})
	about(worklet.TaskSubject(first), worklet.OpRestore, worklet.TaskPatch{})
	about(worklet.TaskSubject(third), worklet.OpPurge, map[string]string{"reason": "asked for"})
	if failed != nil {
		return nil, failed
	}
	return statelogtest.EncodedHistory(records, worklet.MutationRecord.Encode, encodeSuiteFramework,
		worklet.KindEviction, worklet.KindGeneration, worklet.KindBarrier, worklet.KindTrimmed)
}

// encodeSuiteFramework is a record of one of the framework's own kinds.
func encodeSuiteFramework(kind, id, opID string, _ []string) ([]byte, error) {
	at := time.Unix(1_700_000_000, 0).UTC()
	rec := worklet.MutationRecord{RecordEnvelope: worklet.RecordEnvelope{OpID: opID, CreatedAt: at, Writer: "suite-node",
		Subject: worklet.Subject{Kind: worklet.ObjectKind(kind), ID: id}, Op: worklet.OpKind(kind),
		Scope: worklet.ScopeSet{Subject: true}}, Actor: "suite", ActorKind: worklet.AuthorSystem}
	var payload any
	switch worklet.ObjectKind(kind) {
	case worklet.KindEviction:
		return encodeSuiteGate(id, false)
	case worklet.KindGeneration:
		rec.Subject, payload = worklet.GenerationSubject(2), worklet.Generation{Gen: 2, ReanchoredBy: "suite", NewStreamCreatedAt: at}
	default:
		return rec.Encode()
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	rec.Mutation = body
	return rec.Encode()
}
