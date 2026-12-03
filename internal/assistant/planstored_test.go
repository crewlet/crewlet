package assistant_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
)

// raceOn lands race on the conversation's active plan the moment before the
// move made under key is decided, once.
func raceOn(t *testing.T, f *assistanttest.Rig, key string, race func(*assistantdomain.PlanState) error) {
	t.Helper()
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var fired atomic.Bool
	f.Store.BeforeMove(func(w assistant.Write) {
		ours := w.Key == key || (key == "" && slices.Contains(w.Steps, "revise"))
		if !ours || !fired.CompareAndSwap(false, true) {
			return
		}
		if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID,
			Key: "raced"}, f.Conversation, id, race); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() { f.Store.BeforeMove(nil) })
}

// A MOVE DECIDES ON THE PLAN AS STORED (ADR-0186): a check whose record lands
// after a Stop is refused and records nothing, so no answer draws the plan
// running again; and a move's answer carries the version its own record
// counted, never the one a move landing between its read and its record took.
// Mutation: decide on the plan read before the record, or answer from it, and
// this fails.
func TestAMoveDecidesOnThePlanAsStored(t *testing.T) {
	t.Parallel()
	for name, race := range map[string]func(*assistantdomain.PlanState) error{
		"stopped": func(st *assistantdomain.PlanState) error { st.Stopped = true; return nil },
		"moved":   func(*assistantdomain.PlanState) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _, _ := reopenRig(t)
			before, err := f.MovePlan(t.Context(), "before", assistant.PlanRead, "", "")
			if err != nil {
				t.Fatal(err)
			}
			raceOn(t, f, evals.Key("check"), race)
			checked, err := f.MovePlan(t.Context(), "check", assistant.PlanCheckStep, "reader", "")
			after, readErr := f.MovePlan(t.Context(), "after", assistant.PlanRead, "", "")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if name == "stopped" {
				if !errors.Is(err, assistant.ErrPlanStep) || !strings.Contains(err.Error(), "stopped") {
					t.Errorf("a check landing after a Stop answered %+v, %v; want it refused", checked, err)
				}
				if !after.Stopped || after.Version != before.Version+1 {
					t.Errorf("after the refused check the plan reads stopped %v at version %d, want "+
						"stopped at %d with only the Stop recorded", after.Stopped, after.Version,
						before.Version+1)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if checked.Version != before.Version+2 || after.Version != checked.Version {
				t.Errorf("versions before %d, checked %d, after %d: want the check's own record, "+
					"counted after the move that landed first", before.Version, checked.Version,
					after.Version)
			}
		})
	}
}

// A CHOICE OF MODE NAMES THE REVISION IT WAS MADE ON (ADR-0186), wherever it
// is made: Service.Plan refuses a mode move, ChooseMode one naming no
// revision, and a revision recorded on the plan as stored between the
// choice's read and its record refuses it, so the person reads the plan
// again. Mutation: take a mode move without a revision, or judge the
// revision only on the plan read before the record, and this fails.
func TestAChoiceOfModeNamesTheRevisionItWasMadeOn(t *testing.T) {
	t.Parallel()
	f, _, _ := reopenRig(t)
	ctx := t.Context()
	read, err := f.MovePlan(ctx, "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	card, err := f.Store.Transcript(ctx, f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	var c assistantdomain.Card
	for _, at := range card.Cards {
		if at.Card.Plan != nil && at.Card.Plan.PlanID == read.PlanID {
			c = at
		}
	}
	unnamed := func(err error) bool {
		return errors.Is(err, assistant.ErrPlanStep) && strings.Contains(err.Error(), "name the plan's revision")
	}
	if _, err := f.Svc.Plan(ctx, f.Person, c, f.Grant("plan"), assistant.PlanChooseMode, "",
		wire.PlanAuto, "key-plan"); !unnamed(err) {
		t.Errorf("a mode move made through Plan answered %v, want it refused for naming no revision", err)
	}
	if _, err := f.Svc.ChooseMode(ctx, f.Person, c, f.Grant("none"), wire.PlanAuto, 0,
		"key-none"); !unnamed(err) {
		t.Errorf("a mode move naming no revision answered %v, want it refused", err)
	}
	raceOn(t, f, "key-late", func(st *assistantdomain.PlanState) error {
		st.Revision = read.Revision + 1
		return nil
	})
	if _, err := f.Svc.ChooseMode(ctx, f.Person, c, f.Grant("late"), wire.PlanAuto, read.Revision,
		"key-late"); !errors.Is(err, assistant.ErrPlanStep) || !strings.Contains(err.Error(), "read it again") {
		t.Errorf("a choice made on a revision older than the one recorded answered %v, want it refused", err)
	}
	if now, err := f.MovePlan(ctx, "now", assistant.PlanRead, "", ""); err != nil || now.Mode.Valid() {
		t.Errorf("after the refused choice the plan reads mode %q (%v), want none", now.Mode, err)
	}
}

// A REVISION HOLDS WHAT IT CHANGED ON A PLAN PROCEEDED MEANWHILE (ADR-0186):
// the hold is decided on the plan as stored, once the revision's card is
// recorded, so a Proceed on the revision before, landing after the revision
// was read, still sees the steps it added wait for the person's press, and a
// Proceed on the revision itself holds nothing. Mutation: decide the hold on
// the plan the revision read first, or hold whatever revision the person
// proceeded on, and this fails.
func TestARevisionHoldsWhatItChangedOnAPlanProceededMeanwhile(t *testing.T) {
	t.Parallel()
	for name, seen := range map[string]int{"on the revision before": 1, "on this revision": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := "none"
			admin := evals.Person("ada", "ada", iam.GrantAdmin)
			revised := map[string]any{"reason": "Check the key too.", "steps": append(
				slices.Clone(keyPlan["steps"].([]any)),
				map[string]any{"id": "tell", "title": "Tell the team", "kind": "outside",
					"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
					"verify": "The team says so."})}
			f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(false, &status, nil),
				Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
					assistanttest.Tool(t, catalog.RevisePlanTool)},
				Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
					evals.Call("v1", catalog.RevisePlanTool, revised), evals.Say("Revised.")}})
			f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
			accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			// THE PERSON'S PROCEED LANDS as the revision is about to be recorded
			// on the plan, its card already drawn.
			raceOn(t, f, "", func(st *assistantdomain.PlanState) error {
				st.Mode, st.Proceeded = wire.PlanAuto, seen
				return nil
			})
			again, err := f.Ask("revise", "also have the team told", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(again.TurnID, 0)
			if answer, found := lastToolAnswer(f, "v1"); !found || answer.Failed {
				t.Fatalf("the revision was refused: %q", answer.Content)
			}
			read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if read.Mode != wire.PlanAuto || read.Proceeded != seen {
				t.Fatalf("the plan reads mode %q proceeded at %d, want the Proceed on %d", read.Mode,
					read.Proceeded, seen)
			}
			for _, s := range read.Steps {
				if want := s.ID == "tell" && seen < read.Revision; s.AwaitsPress != want {
					t.Errorf("after the revision %s awaits a press %v, want %v", s.ID, s.AwaitsPress, want)
				}
			}
		})
	}
}

// A CHANGE STEP HELD FOR THE PERSON'S PRESS IS NOT THE MODEL'S TO PREPARE
// (ADR-0186): do_plan_step refuses it and names the person's Prepare, and
// once their press lifts the hold it prepares the change. Mutation: prepare a
// held step, and this fails.
func TestDoPlanStepRefusesAStepHeldForThePersonsPress(t *testing.T) {
	t.Parallel()
	comment := assistanttest.Tool(t, "comment_on_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	steps := map[string]any{"title": "Note the payroll rule", "steps": []any{
		map[string]any{"id": "note", "title": "Note it on ENG-99", "kind": "change",
			"tool": "comment_on_task", "args": map[string]any{"item": "ENG-99", "body": "Noted."}},
	}}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool), comment},
		Acts: []string{comment.Act}, Person: &admin, Handler: assistanttest.Routes(pageRoutes()),
		Rounds: []evals.Round{
			evals.Call("p1", catalog.StartPlanTool, steps), evals.Say("Planned."),
			evals.Call("d1", catalog.DoPlanStepTool, map[string]any{"step": "note"}), evals.Say("Held."),
			evals.Call("d2", catalog.DoPlanStepTool, map[string]any{"step": "note"}), evals.Say("Prepared.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Note the rule")
	ask := func(name, text string) {
		t.Helper()
		accepted, err := f.Ask(name, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
	}
	ask("plan", "Plan a note of the payroll rule on ENG-99")
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "held"},
		f.Conversation, id, func(st *assistantdomain.PlanState) error {
			st.AwaitPress = []string{"note"}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	ask("held", "prepare the note")
	answer, _ := lastToolAnswer(f, "d1")
	if !answer.Failed || !strings.Contains(answer.Content, "“"+wire.PlanLabelPrepare+"”") {
		t.Errorf("do_plan_step on a held step answered %q (failed %v), want it refused naming Prepare",
			answer.Content, answer.Failed)
	}
	if _, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, "note", ""); err != nil {
		t.Fatal(err)
	}
	ask("pressed", "prepare the note")
	if answer, _ := lastToolAnswer(f, "d2"); answer.Failed {
		t.Errorf("do_plan_step after the person's press answered %q, want the change prepared", answer.Content)
	}
}

// EACH REVISION IS RECORDED UNDER ITS OWN OPERATION: two revisions of a plan
// in one turn are two records, so the state log never takes the second for
// the first sent again and drops what it holds. Mutation: record every
// revision of a turn under one operation, and this fails.
func TestEachRevisionOfAPlanIsRecordedUnderItsOwnOperation(t *testing.T) {
	t.Parallel()
	status := "none"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	tell := map[string]any{"id": "tell", "title": "Tell the team", "kind": "outside",
		"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"verify": "The team says so."}
	ask := map[string]any{"id": "ask", "title": "Ask the team", "kind": "outside",
		"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"verify": "The team answers."}
	steps := keyPlan["steps"].([]any)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(false, &status, nil),
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.RevisePlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("v1", catalog.RevisePlanTool, map[string]any{"reason": "Tell the team.",
				"steps": append(slices.Clone(steps), tell)}),
			evals.Call("v2", catalog.RevisePlanTool, map[string]any{"reason": "Ask the team too.",
				"steps": append(slices.Clone(steps), tell, ask)}),
			evals.Say("Revised twice.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	for i, q := range []string{"Give the SRE agent its App Store Connect key", "tell and ask the team"} {
		accepted, err := f.Ask(fmt.Sprintf("q%d", i), q, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
	}
	for _, id := range []string{"v1", "v2"} {
		if answer, found := lastToolAnswer(f, id); !found || answer.Failed {
			t.Fatalf("revision %s was refused: %q", id, answer.Content)
		}
	}
	ops := map[string]bool{}
	for _, raw := range f.Store.Records() {
		var rec struct {
			Record string          `json:"record"`
			Write  assistant.Write `json:"write"`
		}
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Record == "conversation_planned" && slices.Contains(rec.Write.Steps, "revise") {
			op, err := json.Marshal(rec.Write)
			if err != nil {
				t.Fatal(err)
			}
			ops[string(op)] = true
		}
	}
	if len(ops) != 2 {
		t.Errorf("two revisions in one turn were recorded under %d operations, want 2: %v", len(ops), ops)
	}
}

// A REVISION THE TRANSCRIPT NEVER RECORDED IS NOT THE PLAN'S: its card drawn
// live but not recorded, the plan keeps the revision a reload reads, so a
// choice of mode made on that one is still taken. Mutation: record the
// revision on the plan whether or not its card landed, and every choice on
// the plan a reload shows is refused.
func TestARevisionWhoseCardWasNotRecordedLeavesThePlanAsAReloadReadsIt(t *testing.T) {
	t.Parallel()
	status := "none"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	revised := map[string]any{"reason": "Check the key too.", "steps": append(
		slices.Clone(keyPlan["steps"].([]any)),
		map[string]any{"id": "tell", "title": "Tell the team", "kind": "outside",
			"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
			"verify": "The team says so."})}
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(false, &status, nil),
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.RevisePlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("v1", catalog.RevisePlanTool, revised), evals.Say("Revised.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	f.Store.FailCards(1)
	again, err := f.Ask("revise", "also have the team told", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(again.TurnID, 0)
	read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if read.Revision != 1 {
		t.Fatalf("a reload reads revision %d, want the recorded 1", read.Revision)
	}
	chosen, err := f.MovePlan(t.Context(), "proceed", assistant.PlanChooseMode, "", wire.PlanAuto)
	if err != nil || chosen.Mode != wire.PlanAuto {
		t.Errorf("a choice on the revision a reload reads answered %q, %v; want it taken", chosen.Mode, err)
	}
}

// A STEP HELD FOR THE PERSON'S PRESS BINDS NO BROWSER RUN UNTIL THEIR CONTINUE
// (ADR-0186): the engine holds it as the dashboard does, so no request starts
// it before the person's own press lifts the hold. Mutation: bind a held
// step, and this fails.
func TestAStepHeldForThePersonsPressBindsNoBrowserRunUntilTheirContinue(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Call("b1", catalog.BrowserReadTool, map[string]any{}))
	if err := proceeded(t.Context(), f, "proceed", card); err != nil {
		t.Fatal(err)
	}
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "held"},
		f.Conversation, id, func(st *assistantdomain.PlanState) error {
			st.AwaitPress = []string{keyStep}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := inBrowser(f, "held", card, keyStep); !errors.Is(err, assistant.ErrBrowserStep) ||
		!strings.Contains(err.Error(), "“"+wire.PlanLabelContinue+"”") {
		t.Errorf("a held step's browser request answered %v, want it refused naming Continue", err)
	}
	if _, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := inBrowser(f, "pressed", card, keyStep); err != nil {
		t.Errorf("the step's browser request after the person's Continue answered %v", err)
	}
}

// A MOVE READ ON AN OLDER REVISION KEEPS A NEWER REVISION'S HOLD (ADR-0186): a
// revision recorded between a move's read and its record is not undone by
// the move's tidying of marks against the card it read. A step move made on
// the older revision is refused, to be made again on the plan as it stands,
// and a Stop still lands. Mutation: prune against the card the move read, or
// take a step move judged on an older revision, and this fails.
func TestAMoveReadOnAnOlderRevisionKeepsANewerRevisionsHold(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]assistant.PlanMove{"check": assistant.PlanCheckStep,
		"stop": assistant.PlanStop} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := "none"
			admin := evals.Person("ada", "ada", iam.GrantAdmin)
			f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin,
				Handler: identityRig(false, &status, nil),
				Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
				Rounds:  []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned.")}})
			f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
			accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			raceOn(t, f, evals.Key(name), func(st *assistantdomain.PlanState) error {
				st.Revision = 2
				st.AwaitPress = append(st.AwaitPress, "tell")
				return nil
			})
			step := ""
			if move != assistant.PlanStop {
				step = "make-key"
			}
			_, err = f.MovePlan(t.Context(), name, move, step, "")
			if move == assistant.PlanStop && err != nil {
				t.Fatalf("a Stop landing after a revision answered %v", err)
			}
			if move != assistant.PlanStop && (!errors.Is(err, assistant.ErrPlanStep) ||
				!strings.Contains(err.Error(), "read it again")) {
				t.Errorf("a check read on the older revision answered %v, want it refused", err)
			}
			id, err := f.ActivePlan(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
			if err != nil {
				t.Fatal(err)
			}
			if held := got.Plans[id].AwaitPress; !slices.Contains(held, "tell") {
				t.Errorf("after the %s the stored holds read %v, want the newer revision's kept", name, held)
			}
		})
	}
}
