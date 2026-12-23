package executor

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// WHAT A RUN HEARD AND SAID IN A MEET IS IN ITS TRANSCRIPT, the one thing a call
// answered that is: without it the run answers people nobody reading it can hear. Words
// come to a run in three ways: its job's brief, which no stream shows, so they are
// written beside it and open the transcript ([transcriptLines.opens]); and, read off
// what the harness's own stream shows, the answer of a call that waited
// ([transcriptLines.answeredInMeet]) and a message handed to the run as it worked
// ([transcriptLines.handed]). The live view and the record read all three alike. What
// the run says leads the call it says it with ([saidInMeet]).

// meetTool is one of the engine's tools for a meet, as a transcript shows its call
// (internal/agent/builtin).
type meetTool struct {
	name string
	// says is the argument that holds the run's own words, "" where it has none.
	says string
	// hears is whether it answers with what others said since the run last heard them.
	// [toolname.ReadMeet] tells it again, so it is none of these.
	hears bool
}

var meetTools = []meetTool{
	{name: toolname.CallMeet, says: "message"},
	{name: toolname.SpeakInMeet, says: "text", hears: true},
	{name: toolname.WaitInMeet, hears: true},
	{name: toolname.CloseMeet, says: "meet_outcome", hears: true},
	{name: toolname.LeaveMeet, says: "why"},
	{name: toolname.AnswerMeetOutcome, says: "reason"},
}

// meetToolOf is which of [meetTools] tool is, as a harness names it, the zero one for
// any other: each harness joins the name of its server ([config.ToolServerName], some
// with a word of the run's own after it) and the tool's in its own way.
func meetToolOf(tool string) meetTool {
	if strings.Contains(tool, config.ToolServerName) {
		for _, t := range meetTools {
			if strings.HasSuffix(tool, t.name) {
				return t
			}
		}
	}
	return meetTool{}
}

// saidInMeet is what a call of tool says in a meet, over the rest of its input as JSON:
// its words are what the call is about, as a command is a shell call's. "" for any
// other call, and for one with nothing to say.
func saidInMeet(tool string, input []byte) string {
	says := meetToolOf(tool).says
	if says == "" {
		return ""
	}
	var written string
	if json.Unmarshal(input, &written) == nil {
		input = []byte(written) // one harness hands over the text its model wrote
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return ""
	}
	words := strings.TrimSpace(looseString(fields[says]))
	delete(fields, says)
	if words == "" || len(fields) == 0 {
		return words
	}
	var rest bytes.Buffer
	enc := json.NewEncoder(&rest)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(fields) // what was just read as JSON: it always encodes
	return words + "\n" + strings.TrimSpace(rest.String())
}

// meetHeard is the part of such a call's answer a transcript shows
// (internal/agent/builtin's meetAnswer): the messages heard, from "" being Crewlet's
// own word, and each seat's answer to the outcome the run closed the meet with. Every
// text is one whole fence.
type meetHeard struct {
	Meet     string `json:"meet_id"`
	Messages []struct {
		From string `json:"from"`
		Text string `json:"text"`
	} `json:"messages"`
	Answers []struct {
		Seat    string       `json:"seat"`
		Verdict meet.Verdict `json:"verdict"`
		Reason  string       `json:"reason"`
	} `json:"answers"`
}

// answeredInMeet adds what answer, a call's that hears, says the run heard. Read
// from its first brace on, whatever the harness writes around it.
func (t *transcriptLines) answeredInMeet(answer string) {
	at := strings.IndexByte(answer, '{')
	if at < 0 {
		return
	}
	var said meetHeard
	if json.NewDecoder(strings.NewReader(answer[at:])).Decode(&said) != nil || said.Meet == "" {
		return
	}
	for _, m := range said.Messages {
		t.heard(m.From, unfenced(m.Text))
	}
	for _, a := range said.Answers {
		switch a.Verdict {
		case meet.VerdictConfirm:
			t.heard(a.Seat, "confirmed the outcome")
		case meet.VerdictObject:
			t.heard(a.Seat, "objected to the outcome: "+unfenced(a.Reason))
		}
	}
}

// unfenced is the words of text, one fence of a meet's words, or text itself where it
// is none.
func unfenced(text string) string {
	if in := provenance.Passages(text, provenance.SourceMeetMessage); len(in) == 1 {
		return in[0].Words
	}
	return text
}

// handed adds what a harness shows as it hands the run a note, a message or a late
// call: said's first line, which names whose it is, and under it what said holds of a
// meet's words, whole.
func (t *transcriptLines) handed(said string) {
	said = strings.TrimSpace(said)
	head, _, _ := strings.Cut(string(activityline.Redact(said)), "\n")
	if head == "" {
		return
	}
	t.add(activityline.Words(activityline.TagSteer, activityline.Redacted(head).First(transcriptDetailLimit)))
	if strings.HasPrefix(said, noteHeadOpen) {
		return // a person's note holds no meet's words, whatever its writer typed in it
	}
	t.told(said)
}

// told adds each message of a meet that text fences.
func (t *transcriptLines) told(text string) {
	for _, p := range provenance.Passages(text, provenance.SourceMeetMessage) {
		t.heard(p.Seat, p.Words)
	}
}

// meetTold is each fence of a meet's words in a brief, a line apart, "" where it holds
// none. Nobody else's words in one hold a fence ([provenance.Neutralise]).
func meetTold(brief string) string {
	var told []string
	for _, p := range provenance.Passages(brief, provenance.SourceMeetMessage) {
		told = append(told, p.Fence)
	}
	return strings.Join(told, "\n")
}

// opens has the transcript open with told, what the job's brief told its run of a meet
// ([meetTold]): added with the first entry, so a harness that said nothing still reads
// as one, and its error stream is shown for it.
func (t *transcriptLines) opens(told string) { t.opening = told }

// open adds what the transcript opens with, once.
func (t *transcriptLines) open() {
	if told := t.opening; told != "" {
		t.opening = ""
		t.told(told)
	}
}

// openingOf is a transcript of told alone, for a harness that said nothing for it to
// come before.
func openingOf(told string) (text string, elidedLines, elidedBytes int) {
	var t transcriptLines
	t.told(told)
	return t.result()
}

// heard adds the next message the run heard, by its writer's key.
func (t *transcriptLines) heard(who, words string) {
	t.open() // its messages are the first
	said := activityline.Redact(words)
	if said == "" {
		return
	}
	t.messages++
	for _, l := range activityline.Heard(t.messages, who, said) {
		t.add(l)
	}
}
