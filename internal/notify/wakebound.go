package notify

import (
	"sort"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

// MaxWakeText is the most a wake's text may weigh in the turn it starts
// ([wakeWeight]), and one that weighs more is cut to it. THREE QUARTERS OF WHAT A PARKED
// TURN'S STATE MAY TAKE on its run's record (sandbox.ExecuteStateBytes, which an engine
// test holds this to). The last 512 KiB are for the rest of that state: what the turn
// fetched at its start, how the conversation's earlier turns ended, and its own fields.
// A turn parks at its first run, so one whose state doesn't fit ends there with nothing
// done: a text that is cut is answered, and one that is too long by a byte is lost. The
// letter carries two of the copies that are weighed, so the broker takes it as well
// (queue.MaxPayloadBytes).
const MaxWakeText = 3 << 19

// wakeWeight is what a turn's state holds of the wake that started it, as JSON
// writes it: its prompt once, the text by itself twice, as what the turn is about and
// as what was said to it, and what it keeps of the text as who asked for what
// ([types.MaxTurnAsked]). ENCODED, since `<`, `>`, `&` and a control character take six
// bytes there.
func wakeWeight(prompt, text string) int {
	return kept.Len(prompt) + 2*kept.Len(text) + kept.Len(textcut.Middle(text, types.MaxTurnAsked, ""))
}

// boundText is n's text as its wake carries it, and the prompt that render makes of
// n with it: n's own text where the two weigh no more than [MaxWakeText], and else its
// start and its end, and between them how much was left out, how long the text is and
// where it is whole.
func boundText(n Inbound, render func(Inbound) string) (text, prompt string) {
	text, prompt = n.Body, render(n)
	if wakeWeight(prompt, text) <= MaxWakeText {
		return text, prompt
	}
	whole, where := n.Body, "the text is "+textcut.Size(len(n.Body))+" long, and whole "+wholeAt(n)
	for most := min(MaxWakeText/3, kept.Len(whole)-1); ; {
		n.Body = cutTo(whole, most, where)
		text, prompt = n.Body, render(n)
		over := wakeWeight(prompt, text) - MaxWakeText
		if over <= 0 || most <= 0 {
			return text, prompt
		}
		// SHORTER THAN THIS CUT CAME TO, by what stands around it in the prompt and what
		// its fence made longer ([provenance.Neutralise]). Not than it was allowed: the
		// next would end on the same line, and a wake be rendered once for each of its bytes.
		most = min(most, kept.Len(text)) - over/3 - 1
	}
}

// cutTo is [textcut.Middle] held to most bytes as JSON writes them, its note among
// them. SEARCHED FOR, since what a byte takes there differs from one part of a text to
// the next: a budget that fits, one byte below one that does not.
func cutTo(text string, most int, where string) string {
	past := sort.Search(min(len(text), max(most, 0))+1, func(budget int) bool {
		return kept.Len(textcut.Middle(text, budget, where)) > most
	})
	return textcut.Middle(text, max(past-1, 0), where)
}

// wholeAt says where n's text is whole: at its link, else in the app it came from,
// with what that app calls the message, as far as n knows.
func wholeAt(n Inbound) string {
	if link := linkOf(n); link != "" {
		return "at " + link
	}
	at := "in " + n.Source + ", where it was written"
	if fieldOf(n, MessageIDField) == "" {
		return at
	}
	at += ": message " + fieldOf(n, MessageIDField)
	if channel := fieldOf(n, ChannelField); channel != "" {
		at += " in channel " + channel
	}
	if thread := fieldOf(n, ThreadField); thread != "" {
		at += ", thread " + thread
	}
	return at
}

// fieldOf is what stands in field of n's metadata, as a line of a prompt shows it.
func fieldOf(n Inbound, field string) string { return oneLine(n.Metadata[field], types.MaxFactRunes) }

// linkOf is the link to what n is about, among what it states or in its metadata,
// and "" where it has none.
func linkOf(n Inbound) string {
	for _, stated := range []*types.NotificationEvent{n.Happened, n.Beside} {
		if stated == nil {
			continue
		}
		for _, f := range stated.Facts {
			if f.Label == linkLabel {
				return f.Value
			}
		}
	}
	return fieldOf(n, "url")
}
