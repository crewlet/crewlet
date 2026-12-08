package assistant_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// A SECOND PROPOSAL OF THE SAME CHANGE IS REFUSED, NAMING THE FIRST: a task
// proposed and still waiting on the person is never proposed again in its
// conversation; the second call is refused before any card, saying the first
// waits on its card. Once the first applied, the same call asked again is a
// new card: a tool's call may rightly be made again, and only a create reads
// as already so (TestAnAppliedCreateIsAlreadySoAndAnAppliedActionIsNot).
// Mutation: propose without looking for this conversation's twin, or read an
// applied call as already so, and this fails.
func TestASecondProposalOfTheSameChangeIsRefusedNamingTheFirst(t *testing.T) {
	t.Parallel()
	task := map[string]any{"title": "Rotate keys"}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, "create_task")},
		Acts:  []string{"create_work_item"},
		Rounds: []evals.Round{
			evals.Call("c1", "create_task", task),
			evals.Call("c2", "create_task", task), evals.Say("It is already proposed."),
			evals.Call("c3", "create_task", task)}})
	ask := func(name, text string) {
		t.Helper()
		accepted, err := f.Ask(name, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
	}
	ask("first", "File a task to rotate keys")
	proposed := f.Store.Proposals()
	if len(proposed) != 1 || proposed[0].State != wire.ProposalProposed {
		t.Fatalf("the first question left %+v, want one proposal waiting", proposed)
	}
	ask("second", "File a task to rotate keys")
	answer, _ := lastToolAnswer(f, "c2")
	if !answer.Failed || !strings.Contains(answer.Content, "already proposed in this conversation as") ||
		!strings.Contains(answer.Content, "waits on the person's decision on its card") {
		t.Errorf("the second proposal of the same change answered %+v, want refused naming the first", answer)
	}
	if n := len(f.Store.Proposals()); n != 1 {
		t.Fatalf("the conversation holds %d proposals of one change, want 1", n)
	}
	f.Store.Settle(proposed[0].ID, wire.ProposalApplied)
	ask("third", "File a task to rotate keys")
	if answer, _ = lastToolAnswer(f, "c3"); answer.Failed || strings.Contains(answer.Content, "already so") {
		t.Errorf("the same call after the first applied answered %+v, want a new card", answer)
	}
	if n := len(f.Store.Proposals()); n != 2 {
		t.Errorf("the conversation holds %d proposals after the call applied and was asked again, want 2", n)
	}
}

// AN APPLIED CREATE IS ALREADY SO, AND AN APPLIED ACTION IS NOT: a schedule
// created moments ago in this conversation is not created twice, so the same
// create asked again within its lifetime is already so, with no card; a
// schedule's run applied moments ago may rightly run again, so the same run
// asked again is a new card for the person. Mutation: read every applied POST
// as already so, or none, and this fails.
func TestAnAppliedCreateIsAlreadySoAndAnAppliedActionIsNot(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /config/schedules/{id}", Action: authz.ActionConfigRead},
		{Pattern: "POST /config/schedules", Action: authz.ActionConfigWrite, Effect: authz.EffectCreates},
		{Pattern: "POST /config/schedules/{id}/run", Action: authz.ActionConfigWrite, Effect: authz.EffectRewrites},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, route string
		path        map[string]any
		body        map[string]any
		already     bool
	}{
		{"create", "POST /config/schedules", nil,
			map[string]any{"id": "weekly-digest", "cron": "0 9 * * 1", "role": "pm"}, true},
		{"run", "POST /config/schedules/{id}/run", map[string]any{"id": "weekly-digest"},
			map[string]any{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			person := evals.Person("grace", "grace", iam.GrantAdmin)
			call := map[string]any{"route": c.route, "body": c.body}
			if c.path != nil {
				call["path"] = c.path
			}
			f := assistanttest.NewRig(t, evals.RigOptions{
				Tools: catalog.GenericTools(table, person, nil), Person: &person,
				Handler: assistanttest.Routes(map[string]exec.Response{
					"GET /config/schedules/weekly-digest": evals.JSON(map[string]any{"id": "weekly-digest"})}),
				Rounds: []evals.Round{
					evals.Call("c1", catalog.ProposeAPIChangeTool, call),
					evals.Call("c2", catalog.ProposeAPIChangeTool, call), evals.Say("Done.")}})
			accepted, err := f.Ask("first", "Do it for the weekly digest", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			first := f.Store.Proposals()
			if len(first) != 1 {
				answer, _ := lastToolAnswer(f, "c1")
				t.Fatalf("the first ask recorded %d proposals, want 1: %s", len(first), answer.Content)
			}
			f.Store.Settle(first[0].ID, wire.ProposalApplied)
			if accepted, err = f.Ask("again", "Do it again", nil); err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			answer, _ := lastToolAnswer(f, "c2")
			want := 2
			if c.already {
				want = 1
			}
			if n := len(f.Store.Proposals()); n != want || strings.Contains(answer.Content, "already so") != c.already {
				t.Errorf("the same %s after the first applied left %d proposals and answered %q, "+
					"want %d and already so %v", c.name, n, answer.Content, want, c.already)
			}
		})
	}
}

// A CHANGE WHOSE CARD EXPIRED UNANSWERED IS PROPOSED AGAIN: a card the
// person never decided on lapses with its lifetime, and the same change asked
// for after it is a new card, never refused as still waiting. Mutation: judge
// the earlier proposal by its stored state rather than its state now, and
// this fails.
func TestAChangeWhoseCardExpiredUnansweredIsProposedAgain(t *testing.T) {
	t.Parallel()
	task := map[string]any{"title": "Rotate keys"}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, "create_task")},
		Acts:  []string{"create_work_item"},
		Rounds: []evals.Round{
			evals.Call("c1", "create_task", task),
			evals.Call("c2", "create_task", task)}})
	for _, name := range []string{"first", "again"} {
		accepted, err := f.Ask(name, "File a task to rotate keys", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
		f.Clock.Advance(proposal.TTL)
	}
	if answer, _ := lastToolAnswer(f, "c2"); answer.Failed {
		t.Errorf("the change asked for after its card expired was refused: %s", answer.Content)
	}
	if n := len(f.Store.Proposals()); n != 2 {
		t.Errorf("the conversation holds %d proposals, want a new card after the first expired", n)
	}
}

// A CREATE OF WHAT EXISTS IS ALREADY SO: a change sent to a record's own
// address is previewed from what the address holds, so one that holds
// exactly what the change would write is already so, said as such, with no
// card and nothing recorded, outside any plan; one that holds something else
// is a card that changes it. Mutation: refuse a change that moves nothing as
// an invalid call, or read the preview's no-change only inside a plan, and
// this fails.
func TestACreateOfWhatExistsIsAlreadySo(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /config/schedules/{id}", Action: authz.ActionConfigRead},
		{Pattern: "PUT /config/schedules/{id}", Action: authz.ActionConfigWrite, Absent: authz.CreatesWhenAbsent()},
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := map[string]any{"id": "weekly-digest", "cron": "0 9 * * 1", "role": "pm"}
	for _, c := range []struct {
		name      string
		held      map[string]any
		proposals int
	}{
		{"exists", digest, 0},
		{"differs", map[string]any{"id": "weekly-digest", "cron": "0 9 * * 5", "role": "pm"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			person := evals.Person("grace", "grace", iam.GrantAdmin)
			f := assistanttest.NewRig(t, evals.RigOptions{
				Tools: catalog.GenericTools(table, person, nil), Person: &person,
				Handler: assistanttest.Routes(map[string]exec.Response{
					"GET /config/schedules/weekly-digest": evals.JSON(c.held)}),
				Rounds: []evals.Round{
					evals.Call("c1", catalog.ProposeAPIChangeTool, map[string]any{
						"route": "PUT /config/schedules/{id}", "path": map[string]any{"id": "weekly-digest"},
						"body": digest}),
					evals.Say("Done.")}})
			accepted, err := f.Ask("create", "Add the weekly digest schedule", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			answer, _ := lastToolAnswer(f, "c1")
			if n := len(f.Store.Proposals()); n != c.proposals {
				t.Fatalf("the change recorded %d proposals, want %d: %s", n, c.proposals, answer.Content)
			}
			if c.proposals == 0 && (answer.Failed || !strings.Contains(answer.Content, "already so")) {
				t.Errorf("a create of what exists answered %+v, want already so", answer)
			}
		})
	}
}
