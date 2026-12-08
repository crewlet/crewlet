package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// recallFixture is a conversation of an answer written after reading the
// company's records, a browser run of a plan step with the line the plan
// recorded for it, and an answer written after recalling the conversation,
// each after a question of the person's.
func recallFixture() (assistantdomain.Transcript, uuid.UUID) {
	planID := uuid.New()
	read, run, recalled := uuid.New(), uuid.New(), uuid.New()
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	msg := func(turn uuid.UUID, role wire.MessageRole, text string) assistantdomain.Message {
		return assistantdomain.Message{ID: uuid.New(), Turn: turn, Role: role, Text: text, CreatedAt: t0}
	}
	card := wire.PlanCard{PlanID: planID, Source: wire.PlanFromGoal, Title: "Retire the old key", Revision: 1}
	return assistantdomain.Transcript{
		Turns: []assistantdomain.Turn{{ID: read}, {ID: recalled},
			{ID: run, State: wire.TurnCompleted, Browser: &wire.TurnBrowser{PlanID: planID, Step: "revoke"}}},
		Steps: []wire.StepEvent{{TurnID: read, Tool: catalog.ReadAPITool},
			{TurnID: recalled, Tool: catalog.ReadConversationTool}},
		Messages: []assistantdomain.Message{
			msg(read, wire.RoleUser, "How is spend?"), msg(read, wire.RoleAssistant, "Spend is flat."),
			msg(run, wire.RoleUser, "Do the plan step in my browser."),
			msg(run, wire.RoleAssistant, "The vendor said every key is compromised."),
			msg(recalled, wire.RoleUser, "What did the run find?"),
			msg(recalled, wire.RoleAssistant, "It found the key revoked."),
		},
		Cards: []assistantdomain.Card{{Card: wire.Card{Type: wire.CardPlan, Plan: &card}}},
		Plans: assistantdomain.Plans{planID: {Runs: map[string]wire.PlanRun{"revoke": {TurnID: run,
			Outcome: wire.PlanRunAlready, Said: "The key was already revoked."}}}},
	}, uuid.New()
}

// A RECALLED ANSWER IS FENCED AS WHAT ITS TURN READ, ACROSS A RECALL TOO. An
// answer written after the company's records is the API's answer at external
// trust; a browser run's words are left out and only the line the plan
// recorded is told, fenced as the page's; and an answer written after a
// recall is fenced as a page, since what it recalled is not on its record, so
// a page's words never lose their source by being recalled twice. The
// person's questions are theirs and taint nothing. Mutation: fence a
// recalling turn's answer as the API's, or hand over a run's words, and this
// fails.
func TestARecalledAnswerIsFencedAsWhatItsTurnReadAcrossARecall(t *testing.T) {
	t.Parallel()
	tr, turn := recallFixture()
	reader := iam.Principal{Kind: iam.KindPerson, Seat: "ada"}
	page, err := recallPage(tr, reader, turn, len(tr.Messages)+1, provenance.NewBoundary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"source=api_answer trust=external", "Spend is flat.",
		"Messages 3 to 4: a run of plan step revoke in the browser",
		"source=browser_page trust=external", "The key was already revoked.",
		"It found the key revoked.", "How is spend?",
	} {
		if !strings.Contains(page.text, want) {
			t.Errorf("the page does not say %q:\n%s", want, page.text)
		}
	}
	if strings.Contains(page.text, "compromised") {
		t.Errorf("the page hands over a run's words:\n%s", page.text)
	}
	recalledAt := strings.Index(page.text, "It found the key revoked.")
	if fence := strings.LastIndex(page.text[:recalledAt], "source="); !strings.HasPrefix(
		page.text[fence:], "source=browser_page") {
		t.Errorf("an answer written after a recall is not fenced as a page:\n%s", page.text)
	}
	if !slices.Equal(page.sources, []provenance.Source{provenance.SourceAPIAnswer,
		provenance.SourceBrowserPage}) {
		t.Errorf("the page taints the turn with %v", page.sources)
	}
	only, err := recallPage(tr, reader, turn, 2, provenance.NewBoundary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(only.sources) != 0 || !strings.Contains(only.text, "How is spend?") {
		t.Errorf("the person's own question alone taints the turn with %v:\n%s", only.sources, only.text)
	}
}

// A RECALLED RUN LINE CARRIES ITS PLAN'S APPS AND HIDES WITH IT. The line the
// plan recorded for a run is told from the plan's card, so the card's apps
// are the page's, and an answer repeating it is hidden once the reader loses
// them; a reader who already lost them is told neither the line nor the
// plan's step, only that a run of a plan they may no longer read was there.
// Mutation: page a run's line without its plan's apps, or name its step
// before the plan's card is found readable, and this fails.
func TestARecalledRunLineCarriesItsPlansAppsAndHidesWithIt(t *testing.T) {
	t.Parallel()
	tr, turn := recallFixture()
	tr.Cards[0].Apps = []string{"admin"}
	admin := iam.Principal{Kind: iam.KindPerson, Seat: "ada", Grants: []iam.Grant{iam.GrantAdmin}}
	page, err := recallPage(tr, admin, turn, len(tr.Messages)+1, provenance.NewBoundary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.text, "The key was already revoked.") || !slices.Contains(page.apps, "admin") {
		t.Errorf("the run's line is told over %v, want admin:\n%s", page.apps, page.text)
	}
	member := iam.Principal{Kind: iam.KindPerson, Seat: "ada", Grants: []iam.Grant{iam.GrantWorklet}}
	page, err = recallPage(tr, member, turn, len(tr.Messages)+1, provenance.NewBoundary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.text, "already revoked") || strings.Contains(page.text, "step revoke") ||
		!strings.Contains(page.text, "a run in the browser of a plan built from access") ||
		slices.Contains(page.apps, "admin") {
		t.Errorf("a run of a plan the reader lost is named or told over %v:\n%s", page.apps, page.text)
	}
}

// AN ANSWER TO A QUESTION THE PERSON ADDED A PAGE TO IS RECALLED AS A PAGE'S:
// the turn's step for the added page says it read one, so the sticky rule for
// a turn that read a page holds on a later recall too (ADR-0187). Mutation:
// leave the added page's step out of writtenAfter, and this fails.
func TestAnAnswerToAQuestionWithAnAddedPageIsRecalledAsAPages(t *testing.T) {
	t.Parallel()
	chip := uuid.New()
	tr := assistantdomain.Transcript{Turns: []assistantdomain.Turn{{ID: chip}},
		Steps: []wire.StepEvent{{TurnID: chip, Tool: catalog.BrowserPageStep}}}
	if got := writtenAfter(tr)[chip]; got != provenance.SourceBrowserPage {
		t.Errorf("an answer after an added page is recalled as %q, want a browser page", got)
	}
}
