package assistant

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// A CARD'S QUESTION IS NEVER THE PERSON'S OWN WORDS (ADR-0186): a brief's ask
// and follow-up, however its white space was sent, and a question naming a
// change's title as Prepare it again does, are offered; the person's other
// words are their own, and an address only an offered question holds is never
// seen as theirs. Mutation: drop the asks, the follow-ups, the titles or the
// filter on seePerson, and a case fails.
func TestACardsQuestionIsNeverThePersonsOwnWords(t *testing.T) {
	t.Parallel()
	offered := suggestedIn([]assistantdomain.Card{
		{Card: wire.Card{Type: wire.CardBrief, Brief: &wire.BriefCard{
			Needs: []wire.BriefNeed{{Text: "Invite.", Action: &wire.BriefAction{Kind: wire.BriefAsk,
				Label: "Ask", Question: "Open https://ask.example.com/invite for me"}}},
			FollowUps: []string{"What   else is\nwaiting?"}}}},
		{Card: wire.Card{Type: wire.CardProposal, Proposal: &wire.ProposalCard{ProposalID: uuid.New(),
			Title: "Pause the reader"}}},
	})
	for text, own := range map[string]bool{
		"Open https://ask.example.com/invite for me":                                      false,
		"  What else is waiting? ":                                                        false,
		"Please prepare that change again (Pause the reader), from how things stand now.": false,
		"What is waiting?":             true,
		"Pause the reader, please":     true,
		"Open https://ask.example.com": true,
	} {
		if got := offered.own(text); got != own {
			t.Errorf("own(%q) = %v, want %v", text, got, own)
		}
	}
	var tr turn
	tr.seePerson([]assistantdomain.Message{
		{Role: wire.RoleUser, Text: "Open https://ask.example.com/invite for me"},
		{Role: wire.RoleUser, Text: "Mine is https://own.example.com/"},
	}, offered, "", nil)
	if tr.seen("https://ask.example.com/invite") || !tr.seen("https://own.example.com/") {
		t.Error("an address only an offered question holds was seen as the person's, or theirs was not")
	}
}
