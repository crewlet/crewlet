package notify

import (
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

// MaxWakeText is the most a wake's text may weigh in the turn it starts
// ([wakeWeight]). TWO MIB, all that a parked turn's state may take on its run's
// record (sandbox.ExecuteStateBytes, which an engine test holds this to): a turn
// parks at its first run, so one that can't hold its text ends there with nothing
// done, and no text within this is ever cut. The letter carries two of the copies
// that are weighed, so it stays under two MiB as well, a quarter of what the broker
// takes (queue.MaxPayloadBytes).
const MaxWakeText = 2 << 20

// cutWakeText is what a text past [MaxWakeText] is cut to weigh. THREE QUARTERS OF
// IT, some 500 KiB for the text: cut to the edge, it would leave the turn's state no room
// for the rest of its context, and the turn would end as it does on the whole text.
const cutWakeText = MaxWakeText / 4 * 3

// wakeWeight is what a turn's state holds of the wake that started it, as JSON
// writes it: its prompt once, the text by itself twice, as what the turn is about and
// as what was said to it, and what it keeps of the text as who asked for what
// ([types.MaxTurnAsked]). ENCODED, since `<`, `>`, `&` and a control character take six
// bytes there.
func wakeWeight(prompt, text string) int {
	return kept.Len(prompt) + 2*kept.Len(text) + kept.Len(textcut.Middle(text, types.MaxTurnAsked, ""))
}

// boundText is n's text as its wake carries it, and the prompt that render makes of
// n with it: n's own text where a turn can hold the two ([MaxWakeText]), and else its
// start and its end, with a note between them that says so.
func boundText(n Inbound, render func(Inbound) string) (text, prompt string) {
	text, prompt = n.Body, render(n)
	if wakeWeight(prompt, text) <= MaxWakeText {
		return text, prompt
	}
	whole, note := n.Body, cutNote(n)
	for budget := cutWakeText / 3; ; {
		n.Body = middleOut(whole, budget, note)
		text, prompt = n.Body, render(n)
		over := wakeWeight(prompt, text) - cutWakeText
		if over <= 0 || budget < 2*kept.Len(note) {
			return text, prompt
		}
		// BY WHAT STANDS AROUND IT in the prompt, and by what its fence made longer
		// ([provenance.Neutralise]); and by a word more, or the next cut may fall back to
		// the space this one did, and a wake is rendered once for each byte of that word.
		budget -= over/3 + longestWord
	}
}

// cutNote is what stands where the middle of n's text was: that it was cut and by
// whom, how long the whole is, and where it is read, as far as n knows.
func cutNote(n Inbound) string {
	return "(The engine left out the middle of this text here. The whole is " + kept.Size(len(n.Body)) + " long. " +
		wholeAt(n) + ")"
}

// wholeAt says where n's text is read whole: at its link, else by what its app calls
// the message, else in the app it came from.
func wholeAt(n Inbound) string {
	if link := linkOf(n); link != "" {
		return "Read it at " + link + "."
	}
	at := "Read it in " + n.Source + ", where it was written"
	if fieldOf(n, MessageIDField) == "" {
		return at + "."
	}
	at += ": message " + fieldOf(n, MessageIDField)
	if channel := fieldOf(n, ChannelField); channel != "" {
		at += " in channel " + channel
	}
	if thread := fieldOf(n, ThreadField); thread != "" {
		at += ", thread " + thread
	}
	return at + "."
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

// middleOut is text within budget bytes as JSON writes it, its middle left out and
// note in its place: a quarter of the budget for the start, which says what the text
// is about, and the rest for its end, where it concludes, as internal/textcut's Middle
// shares it. Not that one: it counts bytes as they were sent and keeps whole lines, so
// of a text that is one long line it would keep next to nothing.
func middleOut(text string, budget int, note string) string {
	if kept.Len(text) <= budget {
		return text
	}
	note = "\n" + note + "\n"
	room := max(budget-kept.Len(note), 0)
	head := startWithin(text, room/4)
	return head + note + endWithin(text[len(head):], room-kept.Len(head))
}

// longestWord is how far a cut looks for the space before a word. What runs on for
// longer is no word but data, such as an encoded file, and is cut between two of its
// characters: at its start, the cut would leave out all of it.
const longestWord = 256

// startWithin is the longest start of text within budget bytes as JSON writes it that
// ends between two words.
func startWithin(text string, budget int) string {
	at := 0
	for at < len(text) {
		_, size := utf8.DecodeRuneInString(text[at:])
		if budget -= kept.Len(text[at : at+size]); budget < 0 {
			break
		}
		at += size
	}
	if next, _ := utf8.DecodeRuneInString(text[at:]); at == len(text) || unicode.IsSpace(next) {
		return text[:at]
	}
	for i := at; i > 0 && at-i < longestWord; {
		last, size := utf8.DecodeLastRuneInString(text[:i])
		if unicode.IsSpace(last) {
			return text[:i]
		}
		i -= size
	}
	return text[:at]
}

// endWithin is [startWithin] for the end of text.
func endWithin(text string, budget int) string {
	at := len(text)
	for at > 0 {
		_, size := utf8.DecodeLastRuneInString(text[:at])
		if budget -= kept.Len(text[at-size : at]); budget < 0 {
			break
		}
		at -= size
	}
	if last, _ := utf8.DecodeLastRuneInString(text[:at]); at == 0 || unicode.IsSpace(last) {
		return text[at:]
	}
	for i := at; i < len(text) && i-at < longestWord; {
		next, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(next) {
			return text[i:]
		}
		i += size
	}
	return text[at:]
}
