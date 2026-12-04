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
// seen as theirs, nor is a question the plan asked. Mutation: drop the asks,
// the follow-ups, the titles or either filter of personsOwn, and a case
// fails.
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
		"Open https://ask.example.com/invite for me": false,
		"  What else is waiting? ":                   false,
		"Please prepare that change again (Pause the reader), from how things stand now.": false,
		"What is waiting?":             true,
		"Pause the reader, please":     true,
		"Open https://ask.example.com": true,
	} {
		if got := offered.own(text); got != own {
			t.Errorf("own(%q) = %v, want %v", text, got, own)
		}
	}
	asked := uuid.New()
	history := assistantdomain.Transcript{
		Turns: []assistantdomain.Turn{{ID: asked, Asked: &wire.TurnAsked{}}},
		Messages: []assistantdomain.Message{
			{Role: wire.RoleUser, Text: "Open https://ask.example.com/invite for me"},
			{Turn: asked, Role: wire.RoleUser, Text: "Is https://plan.example.com/ done?"},
			{Role: wire.RoleAssistant, Text: "See https://answer.example.com/"},
			{Role: wire.RoleUser, Text: "Mine is https://own.example.com/"},
		}}
	var tr turn
	tr.seePerson(personsOwn(history, offered), "", nil)
	for address, theirs := range map[string]bool{"https://ask.example.com/invite": false,
		"https://plan.example.com/": false, "https://answer.example.com/": false,
		"https://own.example.com/": true} {
		if tr.seen(address) != theirs {
			t.Errorf("%s seen as the person's = %v, want %v", address, tr.seen(address), theirs)
		}
	}
}
