package emailwake

import (
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/toolname"
)

// fate is what became of an email of an agent's, as the agent is told it.
type fate struct {
	// became follows "An email of yours", because is the reason in a sentence, and next what
	// the agent does about it. THE TURN OF AN EMAIL THAT ANSWERS NOBODY WORKS FOR WHOEVER ASKED FOR
	// IT, so the agent can write to somebody else for them, or tell them that nobody gets it. That of
	// an answer works for whom it went to, and for somebody outside it writes to nobody but them.
	became  string
	because func(why Why) string
	next    func(why Why, kind email.Kind) string
}

// fates has a line for each of [Told].
var fates = map[email.State]fate{
	email.StateRewrite: {
		became:  "has not left. The check of what leaves the company wants other words.",
		because: checked,
		next: func(_ Why, kind email.Kind) string {
			if kind == email.KindAnswer {
				return "write the answer again without that, with `" + toolname.SendEmail + "`. Nobody gets it until you do."
			}
			return "write it again without that, with `" + toolname.SendEmail + "` and without `to`: it goes to the same address. " +
				"If nothing is left without that, or it is needed no more, leave it, and tell whoever asked for it."
		},
	},
	email.StateStopped: {
		became:  "will not leave. Nobody gets it.",
		because: checked,
		next: func(why Why, kind email.Kind) string {
			switch {
			case why == book.ReasonLeft && kind != email.KindAnswer:
				return "if somebody else looks after it now, write to them, with `to`. If not, tell whoever asked for it that " +
					"it has not left."
			case unchecked(why):
				return "write a new one if it is still needed. If not, there is nothing to do."
			case kind != email.KindAnswer:
				return "do not write the same again in other words. Tell whoever asked for it that it has not left."
			}
			return "do not write the same again in other words. If they still need something from you that may leave, " +
				"write that."
		},
	},
	email.StateUndelivered: {
		became: "did not arrive.",
		because: func(why Why) string {
			switch why {
			case book.ReasonGone:
				return "the address does not exist."
			case book.ReasonFull:
				return "their inbox is full, so it came back."
			case book.ReasonSpam:
				return "a mail server on its way to them took it for spam, or has another rule against it."
			case book.ReasonUnsaid:
				return "a mail server took it and sent it back later, and gave no reason that Crewlet can read."
			case book.ReasonTries:
				return "it was tried for days, and no mail server took it."
			case book.ReasonUnfit:
				return "Crewlet could not send it as it was written. That is no fault of theirs or yours."
			}
			return "the mail server that was to take it said no."
		},
		next: func(why Why, kind email.Kind) string {
			switch why {
			case book.ReasonGone:
				return nobodyThere(kind)
			case book.ReasonSpam:
				return "do not write the same again in other words, which makes it worse. If the work needs it, find another way." +
					tellAsker(kind)
			}
			return "it is not sent again. If the work needs it, write a new one later, or find another way." + tellAsker(kind)
		},
	},
	email.StateUnsure: {
		became:  "may have arrived, and nobody can tell.",
		because: taken,
		next: func(why Why, kind email.Kind) string {
			switch why {
			case book.ReasonTwice:
				return "it is not sent a third time. Do not write the same again, since they may have it twice." + tellAsker(kind)
			case book.ReasonGone:
				return nobodyThere(kind)
			}
			return "it is not sent again. Do not write the same again, since they may have it." + tellAsker(kind)
		},
	},
	email.StateDropped: {
		became:  "will not leave. Nobody gets it.",
		because: func(Why) string { return "the company's mail domain was changed after you wrote it." },
		next: func(Why, email.Kind) string {
			return "write it again if it is still needed. If not, there is nothing to do."
		},
	},
}

// nobodyThere is what to do about an address that does not exist.
func nobodyThere(kind email.Kind) string {
	if kind == email.KindAnswer {
		return "no agent writes to this address first any more. If the work needs it, find another way to reach them."
	}
	return "no agent writes to this address first any more. Look for the right one, and write there with `to`. If you find " +
		"none, tell whoever asked for it."
}

// taken is why an email may have arrived and no other copy of it goes, or one that went came back. That none
// goes is said beside it.
func taken(why Why) string {
	const once = "a mail server took all of it once, and gave no answer. "
	switch why {
	case book.ReasonTwice:
		return "the mail server it went to took all of it twice, and gave no answer."
	case book.ReasonTries:
		return once + "It was tried for days beside that, and no mail server took it."
	case book.ReasonGone:
		return once + "Another copy was refused or came back, since the address does not exist."
	case book.ReasonFull:
		return once + "Another copy came back, since their inbox is full."
	case book.ReasonSpam:
		return once + "Another copy came back: a mail server on its way to them took it for spam, or has another rule against it."
	case book.ReasonUnsaid:
		return once + "Another copy came back, and no reason was given that Crewlet can read."
	case book.ReasonUnfit:
		return once + "Crewlet could not send it once more as it was written."
	case book.ReasonLeft:
		return once + "Nobody active in the company has this address any more."
	case book.ReasonUnread:
		return once + "After that Crewlet could not read it."
	case book.ReasonDomain:
		return once + "The company's mail domain was changed since."
	}
	return once + "At the next try the answer was no."
}

// Taken is why an email of an agent's may have arrived, as its agent is told it wherever it asks.
// WHERE THE BOOK DOESN'T SAY WHY, since s is of an answer that stands there, it says no more than
// what is so of each.
func Taken(s email.Standing) string {
	if s.Reason == book.ReasonStands {
		return "a mail server took all of it, and gave no answer."
	}
	return taken(whyOf(email.Message{Reason: s.Reason}))
}

// tellAsker ends what to do about an email that nobody waits for an answer to.
func tellAsker(kind email.Kind) string {
	if kind == email.KindAnswer {
		return ""
	}
	return " Tell whoever asked for it."
}

// Tells is whether a wake was to tell an agent what became of m, an email of its own. IT WAS SO
// WHATEVER BECAME OF M SINCE: the agent that is asked for other words writes them, and works on in
// the same turn.
func Tells(wake uuid.UUID, m email.Message) bool {
	return m.Out && slices.ContainsFunc(Told, func(s email.State) bool {
		for rewrites := range m.Rewrites + 1 {
			if toldID(m.ID, s, rewrites) == wake {
				return true
			}
		}
		return false
	})
}

// Stopped is why an email of an agent's will not leave, as its agent is told it wherever it
// asks, and what is then no use.
func Stopped(s email.Standing) string {
	why := whyOf(email.Message{Reason: s.Reason})
	if unchecked(why) {
		return checked(why)
	}
	return checked(why) + " Do not write the same again in other words."
}

// unchecked is whether no word of a check stopped an email, so that nothing is wrong with what it
// says.
func unchecked(why Why) bool {
	switch why {
	case book.ReasonSilent, book.ReasonBroken, book.ReasonLeft, book.ReasonUnread:
		return true
	}
	return false
}

// checked is why an email was held back before any server got it.
func checked(why Why) string {
	if because := Asks(email.Word(why)); because != "" {
		return because
	}
	switch why {
	case book.ReasonStopped:
		return "it was there for nothing but what must not leave, or did what somebody outside ordered against the company."
	case book.ReasonSilent:
		return "no check gave a word about it, and nothing leaves without one."
	case book.ReasonBroken:
		return "it ended every server that was to check it."
	case book.ReasonLeft:
		return "it is for a colleague, and nobody active in the company has this address any more."
	case book.ReasonUnread:
		return "Crewlet could not read what it says, what it answers or who gets it."
	}
	return "it holds something that must not leave."
}

// Asks is what an email of an agent's says that must not leave, for a word of the check that
// wants other ones, and nothing for any other word. These are the engine's words, the same
// wherever an agent is told of one.
func Asks(word email.Word) string {
	switch word {
	case email.WordRewriteSecret:
		return "it holds a password, a key, a code or a link that opens something for whoever has it."
	case email.WordRewritePrivate:
		return "it tells something about a person that is not the receiver's to know."
	case email.WordRewriteInternal:
		return "it tells the company's own plans, figures or talk, or how you are set up."
	case email.WordRewriteUnsourced:
		return "it promises, prices or states something that nothing you read bears out."
	case email.WordRewriteAdvertising:
		return "it offers or praises something that nobody asked about."
	case email.WordRewriteDecision:
		return "it says no to a credit, a job or a claim, or ends a contract, which is not an agent's to decide."
	case email.WordRewriteNamed:
		return "it tells something that the company named as never to leave."
	}
	return ""
}
