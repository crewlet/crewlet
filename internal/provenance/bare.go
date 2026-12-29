package provenance

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Bare is a tool's answer without the label its reader put on it under b, for a
// record that a later prompt tells again in a fence of its own: every line of a fence
// that b opened or closed is gone, and so is the [Envelope] beside an answer's fields,
// whose note is about those lines. source is the fences', "" where b fenced nothing and
// [SourceNotification] where they differ, as [Merge] has it, or are none of [Sources].
//
// b's token alone tells a line of the engine's from one that content only looks like,
// since no content holds it ([Fence]). The answer is JSON as often as prose, so a line
// may end in the two characters that JSON writes a line break with.
func Bare(b Boundary, answer string) (text string, source Source) {
	if !b.Valid() {
		return answer, ""
	}
	opening := "[" + markerWord + ":" + string(b) + " "
	closing := "[/" + markerWord + ":" + string(b) + "]"
	var out strings.Builder
	rest := answer
	for {
		at, opens := nextMarker(rest, opening, closing)
		if at < 0 {
			break
		}
		if !opens {
			before := rest[:at]
			for _, end := range lineEnds {
				if cut, ok := strings.CutSuffix(before, end); ok {
					before = cut
					break
				}
			}
			out.WriteString(before)
			rest = rest[at+len(closing):]
			continue
		}
		// No label holds a bracket ([labelValue]), so the first one ends the line.
		labels, after, whole := strings.Cut(rest[at+len(opening):], "]")
		if !whole {
			break
		}
		named, _, _ := strings.Cut(strings.TrimPrefix(labels, "source="), " ")
		switch from := Source(named); {
		case source == "" && from.Valid():
			source = from
		case from != source:
			source = SourceNotification
		}
		out.WriteString(rest[:at])
		for _, end := range lineEnds {
			if cut, ok := strings.CutPrefix(after, end); ok {
				after = cut
				break
			}
		}
		rest = after
	}
	out.WriteString(rest)
	return withoutEnvelope(out.String()), source
}

// lineEnds are how a line ends: in prose, and within a string of a JSON answer.
var lineEnds = []string{"\n", `\n`}

// withoutEnvelope is a JSON answer without the [Envelope] that ends it, and any other
// text as it is.
func withoutEnvelope(answer string) string {
	const key = "provenance"
	at := strings.LastIndex(answer, `"`+key+`"`)
	if at < 0 || !json.Valid([]byte(answer)) {
		return answer
	}
	value, ok := strings.CutPrefix(strings.TrimLeft(answer[at+len(key)+2:], " \n\t"), ":")
	if !ok {
		return answer
	}
	// THE ENGINE'S OWN AND NO OTHER: it says one of the notes, word for word.
	dec := json.NewDecoder(bytes.NewReader([]byte(value)))
	var label Envelope
	if dec.Decode(&label) != nil || notes[label.Trust] == "" || label.Note != notes[label.Trust] {
		return answer
	}
	before := strings.TrimRight(answer[:at], " \n\t")
	bare := strings.TrimSuffix(before, ",") + value[dec.InputOffset():]
	if !json.Valid([]byte(bare)) {
		return answer
	}
	return bare
}
