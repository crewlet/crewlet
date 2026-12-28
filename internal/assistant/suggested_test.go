package assistant_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
)

// seedOffer records a finished turn in the rig's conversation whose answer
// drew card, as a brief or a prepared change draws its card.
func seedOffer(t *testing.T, f *assistanttest.Rig, name string, card wire.Card) {
	t.Helper()
	ctx := t.Context()
	turn := evals.ID("offer/" + name)
	w := assistant.Write{Owner: f.Person.ID, By: iam.ActorFor(f.Person), Key: "seed-" + name}
	if _, err := f.Store.OpenTurn(ctx, w, assistantdomain.NewTurn{Conversation: f.Conversation,
		Turn: turn}); err != nil {
		t.Fatal(err)
	}
	answer := assistantdomain.MessageID(turn, 1)
	if err := f.Store.RecordMessage(ctx, w, turn, assistantdomain.NewMessage{ID: answer,
		Role: wire.RoleAssistant, Text: "Here is where things stand."}); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.RecordCard(ctx, w, turn, wire.CardEvent{CardID: uuid.New(), MessageID: answer,
		Card: card}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.CloseTurn(ctx, w, turn, assistantdomain.TurnEnd{State: wire.TurnCompleted}); err != nil {
		t.Fatal(err)
	}
}

// briefOffering is a brief whose row asks ask and whose follow-up is follow.
func briefOffering(ask, follow string) wire.Card {
	return wire.Card{Type: wire.CardBrief, Brief: &wire.BriefCard{About: "One thing needs you.",
		Needs: []wire.BriefNeed{{Text: "Invite the account.",
			Action: &wire.BriefAction{Kind: wire.BriefAsk, Label: "Ask", Question: ask}}},
		FollowUps: []string{follow}}}
}

// staleChange is a change card titled title, which Prepare it again asks about.
func staleChange(title string) wire.Card {
	return wire.Card{Type: wire.CardProposal, Proposal: &wire.ProposalCard{ProposalID: uuid.New(),
		Title: title, State: wire.ProposalExpired}}
}

// A QUESTION A CARD OFFERED NEVER STARTS A PLAN (ADR-0186): a brief row's Ask,
// a brief's follow-up and Prepare it again send words Ask Crewlet wrote, so
// the plan they lead to waits for the person's press. The person's own typed
// question still starts it. Mutation: drop the card's offer from typed, and
// each pressed case starts the plan.
func TestAQuestionACardOfferedNeverStartsAPlan(t *testing.T) {
	t.Parallel()
	const ask = "Please invite the account at Google Cloud for me"
	for name, c := range map[string]struct {
		offer wire.Card
		input string
		start bool
	}{
		"a brief row's Ask":   {offer: briefOffering(ask, "What else is waiting?"), input: ask},
		"a brief's follow-up": {offer: briefOffering("What is waiting?", ask), input: "  " + ask + " "},
		"Prepare it again": {offer: staleChange("Invite the account at Google Cloud"),
			input: "Please prepare that change again (Invite the account at Google Cloud), from how " +
				"things stand now."},
		"the person's own words": {offer: briefOffering("What is waiting?", "What else?"), input: ask,
			start: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := runRig(t, evals.Call("p1", catalog.StartPlanTool, cloudPlan(true)),
				evals.Say("The card shows it."))
			seedOffer(t, f, "offer", c.offer)
			accepted, err := askFrom(f, "do", c.input, true)
			if err != nil {
				t.Fatal(err)
			}
			drawn, _ := drawnPlan(t, f.Follow(accepted.TurnID, 0))
			answer, _ := lastToolAnswer(f, "p1")
			waited := strings.Contains(answer.Content, "not to the person's own typed question")
			if started := drawn.Mode == wire.PlanAuto; started != c.start || waited == c.start {
				t.Errorf("the plan was drawn in mode %q and its tool answered %q, want started %v",
					drawn.Mode, answer.Content, c.start)
			}
		})
	}
}

// A SITE ONLY A CARD'S QUESTION NAMED IS NEVER ONE THE PERSON NAMED (ADR-0187):
// pressed as this turn's question or earlier in the conversation, a question
// Ask Crewlet offered names no site a site step may bind. Mutation: count the
// offered question as the person's, here or in personSaid, and a case binds.
func TestASiteOnlyACardsQuestionNamedIsNeverOneThePersonNamed(t *testing.T) {
	t.Parallel()
	const offered = "Read my open orders at shop.example.com for me"
	for name, c := range map[string]struct {
		earlier []string
		input   string
	}{
		"pressed now":     {input: offered},
		"pressed earlier": {earlier: []string{offered}, input: "Yes, please read them for me"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var rounds []evals.Round
			for range c.earlier {
				rounds = append(rounds, evals.Say("Shall I?"))
			}
			f := runRig(t, append(rounds,
				evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/orders")),
				evals.Say("Not planned."))...)
			seedOffer(t, f, "offer", briefOffering("What is waiting?", offered))
			for i, q := range c.earlier {
				accepted, err := askFrom(f, "earlier"+string(rune('a'+i)), q, true)
				if err != nil {
					t.Fatal(err)
				}
				f.Follow(accepted.TurnID, 0)
			}
			accepted, err := askFrom(f, "do", c.input, true)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			if answer, _ := lastToolAnswer(f, "p1"); !answer.Failed ||
				!strings.Contains(answer.Content, "never name shop.example.com") {
				t.Errorf("start_plan answered %q, want the site refused as never named", answer.Content)
			}
		})
	}
}

// A RESUMED SEGMENT HOLDS A CARD'S QUESTION AS ITS FIRST SEGMENT DID
// (ADR-0187): the segment an approval resumes reads its turn's question again,
// and a question a card offered still names no site. Mutation: read the
// resumed question without the cards' offers, and the site step binds.
func TestAResumedSegmentNeverTakesACardsQuestionAsThePersons(t *testing.T) {
	t.Parallel()
	const offered = "File a follow-up, then read my open orders at shop.example.com"
	f := runRig(t, evals.Call("t1", catalog.CreateTaskTool, map[string]any{"title": "Follow it up"}),
		evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/orders")),
		evals.Say("Not planned."))
	seedOffer(t, f, "offer", briefOffering("What is waiting?", offered))
	accepted, err := askFrom(f, "task", offered, true)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	proposed := f.Store.Proposals()
	if len(proposed) == 0 {
		t.Fatal("no task was proposed")
	}
	p := proposed[len(proposed)-1]
	ctx := iam.WithPrincipal(context.Background(), f.Person)
	resumed, err := f.Svc.Resume(ctx, approval.Resumption{Owner: f.Person.ID,
		Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID,
		Read: f.Grant("approve"), State: wire.ProposalApplied,
		Receipt: &wire.Receipt{Summary: wire.Plain("Done.")}, Answer: []byte(`{"key":"ENG-7"}`),
		Card: cardAt(p, wire.ProposalApplied)})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, resumed.AfterSeq)
	if answer, _ := lastToolAnswer(f, "p1"); !answer.Failed ||
		!strings.Contains(answer.Content, "never name shop.example.com") {
		t.Errorf("start_plan answered %q, want the site refused as never named", answer.Content)
	}
}
