package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// qaEnded is a session qa ended in conversation on the Worklet task item, "" for none, asked
// for by who.
func qaEnded(turn, conversation, item, who string) executordomain.Session {
	s := sessionOn(turn, conversation, item, executorkeep.WorkedForSeat)
	s.Handle, s.WorkedFor.Name, s.AskExcerpt = "qa", who, "the words of "+turn
	return s
}

// sessionsRig is a chart whose swe has the run run-a for cto, an agent whose grants need no
// directory, on the task 1, and turn as its tools are called for.
func sessionsRig(t *testing.T) (r *runsRig, turn *turnctx.Turn) {
	t.Helper()
	r = newRunsRig(t).charted(t)
	r.desk.item = func(_ context.Context, ref string) (*types.WorkItem, string) {
		id, ok := strings.CutPrefix(ref, "native:")
		if !ok {
			return nil, ""
		}
		return taskItem(id), "the task " + id
	}
	r.launchOn(t, "run-a", "swe", "cto", "1", "chatlet:c1")
	chart := r.e.Company().Org
	return r, &turnctx.Turn{RunID: "run-a", Seat: chart.SeatByHandle("swe"), Org: chart, Requester: "cto"}
}

// A RUN IS SHOWN A COLLEAGUE'S SESSIONS THAT A MEET CAN BE ABOUT: what they work on now, then
// the last session each conversation of theirs ended in, newest first, each by its task.
// Whoever it works for sees what was asked; anybody else only where it stands. One on another
// part of the run's goal is said to be. Left out: work an outsider is waiting for, and a
// session no turn can go on with, whose conversation is at work now, or that nothing can be
// said of.
//
// Mutations, each red: list an outsider's run; show another requester's words, or any as
// trusted ones; list a conversation twice, or an ended session of one at work; show no
// task's title; or relate one on another part of the goal, at work or ended, to nothing.
func TestARunIsShownAColleaguesSessionsAMeetCanBeAbout(t *testing.T) {
	t.Parallel()
	ctx, task := t.Context(), worklet.ItemConversation
	r, turn := sessionsRig(t)
	r.desk.tree = func(_ context.Context, q worklet.SameTreeQuery) (map[string]worklet.TreeTask, error) {
		tree := map[string]worklet.TreeTask{"4": {Title: "one part"}, "6": {Title: "another part"}}
		maps.DeleteFunc(tree, func(id string, _ worklet.TreeTask) bool { return !slices.Contains(q.Among, id) })
		return tree, nil
	}
	r.launchOn(t, "now", "qa", "cto", "1", task("1"))
	r.launchOn(t, "adas", "qa", "ada", "4", task("4"))
	r.begin(t, sandbox.PendingRun{TurnID: "bobs", AgentHandle: "qa", Role: "qa", Harness: "claude-code",
		ConversationKey: "mail:t1", WorkingFor: bob, CreatedAt: time.Now().UTC(),
		Steer: sandbox.RunSteer{Seat: r.steers.anchor("bobs", "qa", "qa")}})
	bare, live := qaEnded("bare", "chatlet:c7", "7", "cto"), qaEnded("live", "chatlet:c8", "8", "cto")
	bare.Object, live.Ending = objstore.Object{}, nil
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{
		qaEnded("change", "gitlet:change:c5", "1", "cto"), qaEnded("adas-old", task("6"), "6", "ada"),
		qaEnded("older", task("6"), "6", "cto"), qaEnded("at-work", task("4"), "4", "cto"), bare, live,
		qaEnded("wordless", "chatlet:c9", "", "ada"), qaEnded("talk", "chatlet:c10", "", "cto")}}

	got, err := r.desk.Sessions(ctx, turn, "qa")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	by := map[string]prompts.RunAround{}
	for _, s := range got {
		order, by[s.Turn] = append(order, s.Turn), s
	}
	if want := []string{"adas", "now", "change", "adas-old", "talk"}; !slices.Equal(order, want) {
		t.Fatalf("run-a is shown %v of qa's, want %v", order, want)
	}
	for name, want := range map[string]prompts.RunAround{
		"now": {Turn: "now", Seat: "qa", Stage: "running", Item: "1", ItemTitle: "the task 1", SameRequester: true,
			Relation: prompts.RelationSameItem, Title: "work of now", TakesMessages: true},
		"adas": {Turn: "adas", Seat: "qa", Stage: "running", Item: "4", ItemTitle: "the task 4", TakesMessages: true,
			Relation: prompts.RelationSameTopLevelItem},
		"change": {Turn: "change", Seat: "qa", Item: "ENG-1", ItemTitle: "the task 1", SameRequester: true,
			Relation: prompts.RelationSameItem, Title: "the words of change"},
		"adas-old": {Turn: "adas-old", Seat: "qa", Item: "ENG-6", ItemTitle: "the task 6",
			Relation: prompts.RelationSameTopLevelItem},
		"talk": {Turn: "talk", Seat: "qa", SameRequester: true, Title: "the words of talk"},
	} {
		s := by[name]
		if ended := s.Stage == ""; ended == s.Ended.IsZero() || s.Whole() != (s.For == "cto") {
			t.Errorf("%s is shown at stage %q, ended %s, for %q", name, s.Stage, s.Ended, s.For)
		}
		if want.Title != "" {
			want.Label = provenance.ExecutorSession("qa")
		}
		said := prompts.RunAround{Turn: s.Turn, Seat: s.Seat, Stage: s.Stage, Item: s.Item, ItemTitle: s.ItemTitle,
			SameRequester: s.SameRequester, Relation: s.Relation, Title: s.Title, Label: s.Label,
			TakesMessages: s.TakesMessages}
		if !reflect.DeepEqual(said, want) {
			t.Errorf("%s is shown as %+v, want %+v", name, said, want)
		}
	}
}

// A TASK'S TITLE IS SHOWN ONLY WHERE THE TURN MAY READ THE TRACKER FOR WHOM IT WORKS FOR
// (ADR-0109), its key always; and what is listed is bounded, the newest kept: as many ended
// ones as ever where the newest is in a conversation at work.
//
// Mutations, each red: read the title whatever the turn may; list every session; or fewer for
// each that is left out.
func TestAColleaguesSessionsAreShownWithinWhatTheTurnMayRead(t *testing.T) {
	t.Parallel()
	r, turn := sessionsRig(t)
	r.launchOn(t, "at-work", "qa", "cto", "5", "chat:busy")
	kept := []executordomain.Session{qaEnded("before-it", "chat:busy", "5", "cto")}
	for i := range maxSeatSessions + 2 {
		id := fmt.Sprintf("%d", 10+i)
		kept = append(kept, qaEnded("old-"+id, worklet.ItemConversation(id), id, "cto"))
	}
	r.e.executorSessions = keptSessions{kept: kept}
	for name, tc := range map[string]struct {
		grants []iam.Grant
		title  string
	}{
		"work read through Worklet":  {[]iam.Grant{iam.GrantWorklet}, "the task 10"},
		"work with no task tracking": {[]iam.Grant{iam.GrantDoclet}, ""},
	} {
		turn.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "cto", Grants: &tc.grants}
		got, err := r.desk.Sessions(t.Context(), turn, "qa")
		if err != nil || len(got) != 1+maxSeatSessions || got[0].Turn != "at-work" {
			t.Fatalf("%s: %d sessions, %v; want the one at work and the newest %d that ended", name, len(got), err, maxSeatSessions)
		}
		if first := got[1]; first.Turn != "old-10" || first.Item != "ENG-10" || first.ItemTitle != tc.title {
			t.Errorf("%s: shown first of those %+v, want old-10 on ENG-10, titled %q", name, first, tc.title)
		}
	}
}

// A COLLEAGUE'S SESSIONS ARE SHOWN TO NO RUN THAT MAY NOT CALL THEM, NOR TO ONE THAT IS OVER,
// and a log that cannot be read is no empty answer.
//
// Mutations, each red: list for a seat the chart does not let it call; or answer a failed
// read with what the runs alone say.
func TestAColleaguesSessionsAreRefusedWhereTheyCannotBeMet(t *testing.T) {
	t.Parallel()
	r, turn := sessionsRig(t)
	r.e.executorSessions = keptSessions{}
	over := *turn
	over.RunID = "gone"
	if _, err := r.desk.Sessions(t.Context(), &over, "qa"); refusedFor(err) != builtin.RunRefusedCallerDone {
		t.Errorf("a run with no record is answered %v", err)
	}
	if _, err := r.desk.Sessions(t.Context(), turn, "nobody"); refusedFor(err) != builtin.RunRefusedUnreachable {
		t.Errorf("a seat the chart lets swe call for nothing is answered %v", err)
	}
	r.e.executorSessions = keptSessions{fails: errors.New("no answer")}
	if got, err := r.desk.Sessions(t.Context(), turn, "qa"); err == nil || refusedFor(err) != "" {
		t.Errorf("a log that cannot be read answers %+v, %v", got, err)
	}
}
