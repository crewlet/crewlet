package assistant

import (
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/redact"
)

// A QUESTION ASK CREWLET OFFERED THE PERSON IS NEVER THEIR OWN WORDS
// (ADR-0186): a brief row's Ask, a brief's follow-ups and a stale change's
// Prepare it again send words Ask Crewlet wrote, after whatever it had read,
// as a question in the conversation. The engine knows them from the cards it
// drew, so no client has to say so and an older tab is held the same. A typed
// question that repeats one is held as one: it waits for the person's press.

// suggested is the questions a conversation's cards offered the person: each
// brief's asks and follow-ups, and each change's title, which the dashboard's
// Prepare it again asks about in parentheses.
type suggested struct {
	questions map[string]bool
	titles    []string
}

// suggestedIn is what cards offered the person to send.
func suggestedIn(cards []assistantdomain.Card) suggested {
	out := suggested{questions: map[string]bool{}}
	offer := func(q string) {
		if q = asSent(q); q != "" {
			out.questions[q] = true
		}
	}
	for _, c := range cards {
		switch {
		case c.Card.Type == wire.CardBrief && c.Card.Brief != nil:
			for _, need := range c.Card.Brief.Needs {
				if need.Action != nil && need.Action.Kind == wire.BriefAsk {
					offer(need.Action.Question)
				}
			}
			for _, q := range c.Card.Brief.FollowUps {
				offer(q)
			}
		case c.Card.Type == wire.CardProposal && c.Card.Proposal != nil:
			if title := asSent(c.Card.Proposal.Title); title != "" {
				out.titles = append(out.titles, "("+title+")")
			}
		}
	}
	return out
}

// own reports whether text, a person's message, is their own words rather
// than a question a card offered them.
func (s suggested) own(text string) bool {
	q := asSent(text)
	if s.questions[q] {
		return false
	}
	for _, title := range s.titles {
		if strings.Contains(q, title) {
			return false
		}
	}
	return true
}

// ownQuestion is text where it is the person's own words, else "".
func (s suggested) ownQuestion(text string) string {
	if s.own(text) {
		return text
	}
	return ""
}

// asSent is s as a question carrying it is recorded: trimmed, its secrets
// redacted ([Service.start]), with every run of white space one space.
func asSent(s string) string {
	return oneLine(redact.Secrets(strings.TrimSpace(s)))
}
