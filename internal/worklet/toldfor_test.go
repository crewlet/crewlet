package worklet_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

// engineTold is whom the newest record, one the engine wrote, is written for, held to name
// the carrier's field exactly where it carries somebody.
func (r *roundTrip) engineTold(what string) *types.WorkingFor {
	r.t.Helper()
	record, err := worklet.Decode(r.lastRecord(r.t))
	if err != nil {
		r.t.Fatalf("decode what %s left: %v", what, err)
	}
	if record.ActorKind != worklet.AuthorSystem {
		r.t.Fatalf("%s left a record by a %s, and the case is about the engine's", what, record.ActorKind)
	}
	if named := slices.Contains(record.Needs, workingForField); named != (record.WorkingFor != nil) {
		r.t.Errorf("%s carries %+v and its record needs %q", what, record.WorkingFor, record.Needs)
	}
	return record.WorkingFor
}

// WHAT THE ENGINE ITSELF TELLS OF AN ITEM IS FOR WHOEVER THE ITEM IS FOR (ADR-0109), as
// the pickup of that item is: its blocker ended, it waits on another, its pull request
// merged, it went quiet. The engine writes for nobody, so a word of its own that carried
// nobody would hand an outsider's item back as its holder's own work.
//
// Mutations, each red: carry nobody on the engine's record; tell a late wait for whom the
// item waited on is for.
func TestWhatTheEngineTellsOfAnItemIsForWhoeverTheItemIsFor(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/acme/web/pull/12"
	outsider := types.OutsiderOf(uuid.MustParse("7d9f3b52-1111-4222-8333-444455556666"))
	r := newRoundTrip(t)
	engine := r.writer.As("node-a", worklet.AuthorSystem, worklet.Provenance{})
	told := func(what string, err error) *types.WorkingFor {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		r.drain()
		return r.engineTold(what)
	}
	// EACH ITEM IS SWE'S, filed by cto in a turn for whom, or by swe itself in its own.
	for name, c := range map[string]struct {
		filer       string
		whom, wants *types.WorkingFor
	}{
		"outsiders": {filer: "cto", whom: outsider, wants: outsider},
		"adas":      {filer: "cto", whom: seatOf("ada"), wants: seatOf("ada")},
		"ctos":      {filer: "cto", wants: seatOf("cto")},
		"holders":   {filer: "swe"},
	} {
		w, id := r.writing(c.filer, c.whom), func(what string) string { return what + "-" + name }
		file := func(what, on string, status worklet.Status) worklet.Task {
			t.Helper()
			task := newTask(id(what))
			task.Key, task.Assignee, task.Status, task.StatusGroup = "", "swe", status, status.Group()
			if on != "" {
				task.Relations = []worklet.Relation{{Kind: worklet.RelationWaitingOn, Other: on}}
			}
			if _, err := w.CreateTask(t.Context(), "op-"+task.ID, task, nil); err != nil {
				t.Fatalf("file %s: %v", task.ID, err)
			}
			r.drain()
			return r.task(t, task.ID).Task
		}
		// THE ONE WAITED ON IS LIN'S, FILED BY HER: for nobody the notice names.
		r.fileAs(r.writing("lin", nil), id("blocker"), "lin")
		waiting := file("waiting", id("blocker"), worklet.StatusTodo)
		edges, err := worklet.ScanOneSided(t.Context(), r.db.Reader(), time.Now().Add(time.Hour), 100)
		if err != nil || !slices.ContainsFunc(edges, func(e worklet.OneSided) bool { return e.Dependent == waiting.ID }) {
			t.Fatalf("the edges with no mirror are %+v (%v), want %s's", edges, err, waiting.ID)
		}
		got := map[string]*types.WorkingFor{}
		for _, edge := range edges {
			_, err = engine.RepairOneSided(t.Context(), "op-mirror-"+edge.Dependent, edge, nil)
			got["that it waits on lin's"] = told("the late mirror", err)
		}
		from := r.end()
		r.setStatus(id("blocker"), worklet.StatusDone)
		scan := scanUnblocked(t, r, from)
		if len(scan.Pending) != 1 || scan.Pending[0].Task != waiting.ID {
			t.Fatalf("the scan found %+v, want %s alone", scan.Pending, waiting.ID)
		}
		_, err = engine.TellUnblocked(t.Context(), "op-tell-"+waiting.ID, scan.Pending[0])
		got["that its blocker ended"] = told("the unblocked notice", err)

		_, err = engine.SettleChange(t.Context(), "op-merged-"+name, file("pull", pr, worklet.StatusTodo),
			worklet.ChangeSettlement{Ref: pr, State: worklet.ChangeMerged, At: r.at,
				Source: worklet.SettledByWebhook, Host: "github"})
		got["that its pull request merged"] = told("the settled change", err)

		quiet := file("quiet", "", worklet.StatusInProgress)
		_, err = engine.RecordFlow(t.Context(), "op-quiet-"+name, worklet.FlowRecord{ID: "flow-" + name,
			Task: quiet.ID, State: worklet.FlowStuck, Since: &r.at, Notice: worklet.FlowToldLead, Told: "lin"})
		got["that it went quiet"] = told("the state notice", err)

		for what, whom := range got {
			if !reflect.DeepEqual(whom, c.wants) {
				t.Errorf("the item is the %s, and the engine tells %s for %+v, want %+v, as its pickup", name, what,
					whom, c.wants)
			}
		}
	}
}

// WHAT THE ENGINE TELLS OF AN ITEM THAT IS NOBODY'S STILL SAYS WHOSE WORDS ARE ON IT (ADR-0109): the engine
// filed it, nobody holds it, and swe wrote on it at work for an outsider, or at its own with their words. Told
// for nobody, whoever hears of it would work on those words as the company's own.
//
// Mutation: tell it for nobody where no seat holds it.
func TestWhatTheEngineTellsOfNobodysItemSaysWhoseWordsAreOnIt(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	engine, title := r.writer.As("node-a", worklet.AuthorSystem, worklet.Provenance{}), "send the figures"
	for id, whom := range map[string]*types.WorkingFor{"theirs": outsiderOne, "with-words": withWordsOf("swe", outsiderOne), "ours": nil} {
		r.fileAs(engine, id, "")
		r.move(r.writing("swe", whom), "op-title-"+id, id, worklet.TaskPatch{Title: &title}, worklet.ChangeFields)
		if _, err := engine.RecordFlow(t.Context(), "op-quiet-"+id, worklet.FlowRecord{ID: "flow-" + id, Task: id,
			State: worklet.FlowStuck, Since: &r.at, Notice: worklet.FlowToldLead, Told: "lin"}); err != nil {
			t.Fatalf("tell of %s: %v", id, err)
		}
		r.drain()
		if told := r.engineTold(id); !reflect.DeepEqual(told, whom) {
			t.Errorf("%s: the engine tells of it for %+v, want %+v", id, told, whom)
		}
	}
}

// A REMOVED SEAT'S ITEM IS ITS LEAD'S FOR WHOEVER IT IS FOR, and one notice of several items
// left unassigned, each for whomever, is for nobody: a turn worked for one of them would
// hand the others' work on in that one's name.
//
// Mutations, each red: carry nobody on the engine's record; carry the item's on the notice
// of several.
func TestADepartedSeatsItemKeepsWhomItIsFor(t *testing.T) {
	t.Parallel()
	outsider := types.OutsiderOf(uuid.MustParse("7d9f3b52-1111-4222-8333-444455556666"))
	r := newRoundTrip(t)
	r.ledBy(departureLeads{projects: map[string]string{"ENG": "lin"}})
	file := func(id, holder string, status worklet.Status, whom *types.WorkingFor) {
		t.Helper()
		task := newTask(id)
		task.Key, task.Assignee, task.Status, task.StatusGroup = "ENG-"+id, holder, status, status.Group()
		if _, err := r.writing("cto", whom).CreateTask(t.Context(), "op-"+id, task, nil); err != nil {
			t.Fatalf("file %s: %v", id, err)
		}
		r.drain()
	}
	file("review", "ada", worklet.StatusInReview, outsider)
	file("one", "bob", worklet.StatusTodo, outsider)
	file("two", "bob", worklet.StatusTodo, seatOf("cto"))
	engine := r.writer.As("node-a", worklet.AuthorSystem, worklet.Provenance{})
	for holder, c := range map[string]struct {
		items int
		wants *types.WorkingFor
	}{"ada": {1, outsider}, "bob": {2, nil}} {
		moved, err := engine.RehomeDeparted(t.Context(), worklet.Departure{Handle: holder, At: r.at})
		if err != nil || len(moved) != c.items {
			t.Fatalf("%s's items were re-homed as %+v (%v), want %d", holder, moved, err, c.items)
		}
		r.drain()
		if got := r.engineTold(holder + "'s removal"); !reflect.DeepEqual(got, c.wants) {
			t.Errorf("%s's %d items tell the lead for %+v, want %+v", holder, c.items, got, c.wants)
		}
	}
}
