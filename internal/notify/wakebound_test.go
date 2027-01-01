package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/worklet"
)

// cutHere is what the note that stands for what was left out says of it.
const cutHere = " left out here: the text is "

// cutNote is that note, whole.
var cutNote = regexp.MustCompile(`\([0-9.]+ ([KM]iB|bytes) left out here: the text is [0-9.]+ [KM]iB long, and whole [^)]+\)`)

// saysItsBody is an app whose delivery is the text itself.
type saysItsBody struct{}

func (saysItsBody) Source() string { return "tracker" }

func (saysItsBody) Parse(_ context.Context, w types.RawWebhook, _ *notify.Registry) ([]notify.Routed, error) {
	var said struct{ Text string }
	err := json.Unmarshal(w.BodyRaw, &said)
	return []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, said.Text)}, err
}

// saying is the delivery of text as an app sends it: `<` as itself in the bytes that
// are signed.
func saying(text string) *events.Event {
	ev := events.New(types.RawWebhook{BodyRaw: []byte(`{"text":"` + text + `"}`),
		Headers: map[string]string{}}, events.NewTrace())
	ev.Source = "tracker"
	return ev
}

// A TEXT NO TURN COULD HOLD STILL WAKES ITS AGENT. The wake carries the text twice, and
// `<` takes six bytes in it, so a delivery the broker took made a wake it refused: every
// one of its redeliveries failed alike, it ended among the dead letters, and the agent
// never heard of the message. Now the wake carries the start and the end, says so where
// the middle was, and the log says it too.
//
// Mutation: carry the text as it came, and the agent is woken by nothing.
func TestATextNoTurnCouldHoldStillWakesItsAgent(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	h := newService(t, func(o *notify.Options, _ *harness) { o.Parsers = []notify.Parser{saysItsBody{}} })
	if err := h.svc.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	text := "Why does this page not load? " + strings.Repeat("<", 1<<20) + " That was all of it."
	if err := h.q.Publish(t.Context(), topics.NotificationsInbound, saying(text)); err != nil {
		t.Fatalf("the broker did not take the delivery, so it proves nothing: %v", err)
	}

	woken := h.inbox(t, "engineering-lead")
	for _, failed := range []bool{true, false} {
		subject := queue.RetiredTo(topics.NotificationsInbound, notify.InboundGroup, failed)
		if dead, err := h.q.DeadLettersOn(t.Context(), subject); err != nil || len(dead) != 0 {
			t.Errorf("%s keeps %d deliveries (%v), want none", subject, len(dead), err)
		}
	}
	if len(woken) != 1 {
		t.Fatalf("the agent was woken %d times, want once", len(woken))
	}
	n, _ := events.DataAs[*types.ExternalNotification](woken[0])
	for name, got := range map[string]string{"the prompt": n.Body, "the text by itself": *n.SalientBody} {
		for _, want := range []string{"Why does this page not load? <", "< That was all of it.",
			cutHere + "1.0 MiB long, and whole in tracker, where it was written)"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	wire, err := json.Marshal(woken[0])
	if err != nil || len(wire) >= notify.MaxWakeText {
		t.Errorf("the letter takes %d bytes (%v), want under %d", len(wire), err, notify.MaxWakeText)
	}
	if got := strings.Count(logs.String(), `"notification_text_cut"`); got != 1 {
		t.Errorf("the log says %d times that a text was cut, want once", got)
	}
}

// turnHolds is what a turn's state takes for a wake of prompt and text: each once, and
// what the turn keeps of the text as what it was asked, counted here by the encoder that
// writes it.
func turnHolds(t *testing.T, prompt, text string) int {
	t.Helper()
	held := 0
	for _, s := range []string{prompt, text, textcut.MiddleBy(text, types.MaxTurnAsked, "", kept.Len)} {
		wire, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		held += len(wire) - len(`""`)
	}
	return held
}

// texts are kinds of text by what a part of each takes: as JSON, and in a fence.
var texts = map[string]string{
	"words":                     "some words of a person ",
	"markup, six bytes for one": "<b>&</b> ",
	"control characters":        "\x01\x02 ",
	"letters of two bytes":      "größer für Übung ",
	"signs of four bytes":       "\U0001F642 ",
	"lines":                     "2026-12-31 12:00:00 GET /index 200\n",
	"what reads as a fence":     "[untrusted ",
	"no space at all":           "QUJD",
	"signs with no space":       "\U0001F642",
	"words of 250 letters":      strings.Repeat("x", 250) + " ",
}

// weighing is a text of parts, and a render around it such that the two weigh weight
// ([turnHolds]) to the byte.
func weighing(t *testing.T, part string, weight int) (notify.Inbound, func(notify.Inbound) string) {
	t.Helper()
	b := provenance.NewBoundary()
	pad := ""
	render := func(n notify.Inbound) string {
		return "Somebody wrote:\n\n" + provenance.Label{}.Fence(b, n.Body) + pad
	}
	n := notify.Inbound{Source: "tracker"}
	weighs := func(parts int) int {
		n.Body = strings.Repeat(part, parts)
		return turnHolds(t, render(n), n.Body)
	}
	// FROM WHERE THE TURN KEEPS NO MORE OF IT as what it was asked, each part adds the
	// same; and as many parts less than would fit as the note there is longer by.
	some := 2 * types.MaxTurnAsked / len(part)
	few, many := weighs(some), weighs(2*some)
	for parts := some + (weight-few)*some/(many-few) - 1; weighs(parts) > weight; parts-- {
	}
	pad = strings.Repeat(".", weight-turnHolds(t, render(n), n.Body))
	if got := turnHolds(t, render(n), n.Body); got != weight {
		t.Fatalf("the case weighs %d, want %d", got, weight)
	}
	return n, render
}

// A TEXT IS WHOLE UP TO THE BOUND AND CUT ONE BYTE PAST IT, counted as JSON writes it
// and with what a fence adds. What is cut keeps its start and its end, at whole words
// where it has words, and weighs no more than the bound. It loses only what is over, and
// a word or two at the cut, since what is left out for nothing is read by nobody.
//
// Mutations: count the text's own bytes, or one copy of it, and a text past the bound is
// whole; cut to three quarters of the bound, and much is left out for nothing.
func TestATextIsWholeUpToTheBoundAndCutOneByteOver(t *testing.T) {
	for name, part := range texts {
		t.Run(name, func(t *testing.T) {
			n, render := weighing(t, part, notify.MaxWakeText)
			if text, prompt := notify.BoundText(n, render); text != n.Body || prompt != render(n) {
				t.Errorf("a text at the bound was cut to %d of its %d bytes", len(text), len(n.Body))
			}

			n, render = weighing(t, part, notify.MaxWakeText+1)
			text, prompt := notify.BoundText(n, render)
			note := cutNote.FindStringIndex(text)
			if note == nil {
				t.Fatalf("a text one byte past the bound is carried whole")
			}
			// Without the space or the line's end that sets the note off.
			start, end := strings.TrimSuffix(text[:note[0]], " "), text[note[1]+1:]
			if !strings.HasPrefix(n.Body, start) || !strings.HasSuffix(n.Body, end) || !utf8.ValidString(text) {
				t.Errorf("what is kept is not the start and the end of the text")
			}
			if word := strings.TrimSpace(part); word != part {
				if last := strings.TrimSpace(start); !strings.HasSuffix(last, word) && !endsAWord(part, last) {
					t.Errorf("the start ends inside a word: %q", last[max(0, len(last)-40):])
				}
				if first := strings.TrimSpace(end); !strings.HasPrefix(first, word) && !beginsAWord(part, first) {
					t.Errorf("the end begins inside a word: %q", first[:min(len(first), 40)])
				}
			}
			weight := turnHolds(t, prompt, text)
			if least := notify.MaxWakeText - 4<<10; weight < least || weight > notify.MaxWakeText {
				t.Errorf("the cut text weighs %d, want %d to %d", weight, least, notify.MaxWakeText)
			}
			if len(start) == 0 || len(end) < 2*len(start) {
				t.Errorf("%d bytes of the start and %d of the end are kept, want most from the end", len(start), len(end))
			}
			if !strings.Contains(prompt, cutHere) {
				t.Errorf("the prompt does not say that the text was cut")
			}
		})
	}
}

// A TEXT IS CUT TO THE BOUND, IN A FEW TRIES, however far over it is, however long its words
// are and whatever stands around it.
// A try that is over is followed by one shorter than it came to, since a little less than it
// was allowed falls back to the same space: a wake would be rendered over and over for the
// letters of one word.
//
// Mutations: keep the first try, and the text is past the bound; make the next try shorter
// than the last was allowed to be, and not than it came to, and some wakes take more tries.
func TestATextOfLongWordsIsCutInAFewTries(t *testing.T) {
	b := provenance.NewBoundary()
	n := notify.Inbound{Source: "tracker", Body: strings.Repeat(strings.Repeat("x", 240)+" ", 12<<10)}
	for around := 0; around < 3*241; around += 40 {
		renders := 0
		text, prompt := notify.BoundText(n, func(n notify.Inbound) string {
			renders++
			return provenance.Label{}.Fence(b, n.Body) + strings.Repeat(".", around)
		})
		if renders > 3 {
			t.Errorf("with %d bytes around it the wake was rendered %d times, want the whole, a first try and one more",
				around, renders)
		}
		if weight := turnHolds(t, prompt, text); weight > notify.MaxWakeText {
			t.Errorf("with %d bytes around it the cut text weighs %d, want at most %d", around, weight,
				notify.MaxWakeText)
		}
	}
}

// endsAWord and beginsAWord say whether text ends, or begins, at a word of part.
func endsAWord(part, text string) bool {
	last := text[strings.LastIndexAny(text, " \n")+1:]
	return strings.Contains(" "+strings.ReplaceAll(part, "\n", " "), " "+last+" ")
}

func beginsAWord(part, text string) bool {
	return strings.Contains(" "+strings.ReplaceAll(part, "\n", " "), " "+strings.Fields(text)[0]+" ")
}

// A LINE AS LONG AS THE TEXT IS CUT INSIDE, not left out: a log or a file pasted in one
// line stands under the question about it, and whoever is asked needs to see it.
//
// Mutation: have the cut keep whole lines alone, and nothing of the paste is left.
func TestALineAsLongAsTheTextIsCutInside(t *testing.T) {
	n := notify.Inbound{Source: "tracker",
		Body: "What is wrong here?\n" + strings.Repeat(`{"id":1},`, 1<<17) + "\nThanks!"}
	text, _ := notify.BoundText(n, func(n notify.Inbound) string { return n.Body })
	if got, least := kept.Len(text), notify.MaxWakeText/2/10*9; got < least {
		t.Errorf("%d bytes of the text are kept, want at least %d", got, least)
	}
	if !strings.HasPrefix(text, "What is wrong here?\n{") || !strings.HasSuffix(text, "},\nThanks!") {
		t.Errorf("the text begins %q and ends %q", text[:40], text[len(text)-40:])
	}
}

// THE NOTE SAYS WHERE THE WHOLE IS, as far as the wake knows it.
//
// Mutation: leave the link, or the message's own ids, out of it.
func TestACutTextSaysWhereTheWholeIs(t *testing.T) {
	link := []types.NotificationFact{{Label: "Title", Value: "Broken"}, {Label: "Link", Value: "https://example.com/i/7"}}
	message := map[string]string{notify.MessageIDField: "m-7", notify.ChannelField: "c-1", notify.ThreadField: "m-1"}
	for name, tc := range map[string]struct {
		in   notify.Inbound
		want string
	}{
		"an event with a link":   {notify.Inbound{Happened: &types.NotificationEvent{Facts: link}}, "at https://example.com/i/7"},
		"a comment with a link":  {notify.Inbound{Beside: &types.NotificationEvent{Facts: link}}, "at https://example.com/i/7"},
		"a page of the engine's": {notify.Inbound{Metadata: map[string]string{"url": "https://example.com/p"}}, "at https://example.com/p"},
		"a message in a thread": {notify.Inbound{Metadata: message},
			"in tracker, where it was written: message m-7 in channel c-1, thread m-1"},
		"nothing but its app": {notify.Inbound{}, "in tracker, where it was written"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Source, tc.in.Body = "tracker", strings.Repeat("some words ", 1<<17)
			text, _ := notify.BoundText(tc.in, func(n notify.Inbound) string { return n.Body })
			if want := cutHere + "1.4 MiB long, and whole " + tc.want + ") "; !strings.Contains(text, want) {
				at := max(strings.Index(text, cutHere), 0)
				t.Errorf("the text says %q, want %q", text[at:min(at+200, len(text))], want)
			}
		})
	}
}

// A CUT TEXT SAYS SO IN A MERGED WAKE TOO, whichever of the messages it is: an earlier
// one is told again in the digest, inside its fence, and stands in what the turn is asked.
//
// Mutation: carry the whole text in a wake's own fields and cut its prompt alone, and what
// the turn is asked says nothing of a cut.
func TestAMergedWakeSaysWhichOfItsTextsWasCut(t *testing.T) {
	h := newService(t, nil)
	long := "Here is the log. " + strings.Repeat("some words ", 1<<17)
	for _, text := range []string{long, "And did you see it?"} {
		h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, text)}
		if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
	}
	var burst []types.ExternalNotification
	var when []time.Time
	for i, ev := range h.settledN(t, inbox("engineering-lead"), 2) {
		n, _ := events.DataAs[*types.ExternalNotification](ev)
		burst, when = append(burst, *n), append(when, t0.Add(time.Duration(i)*time.Minute))
	}
	merged, _ := notify.Coalesce(prompts(), burst, when)
	fences := provenance.Fences(merged.Body, provenance.Boundary(merged.FenceBoundary))
	if len(fences) != 2 || !strings.Contains(fences[0], cutHere) || strings.Contains(fences[1], cutHere) {
		t.Errorf("the digest has %d fences, and the first, which was cut, says so: %v", len(fences),
			len(fences) > 0 && strings.Contains(fences[0], cutHere))
	}
	if got := strings.Count(*merged.SalientBody, cutHere); got != 1 {
		t.Errorf("what the turn is asked says %d times that a text was cut, want once", got)
	}
}

// A SEAT IS WOKEN HOWEVER LONG THE TEXT IS and whatever is in it, bytes that are no text
// among them, and reads its start and its end: the one says what is asked, and the other
// what came of it.
//
// Mutation: bound the text's own length rather than what JSON makes of it, and the wake
// of angle brackets is six times as large.
func TestASeatIsWokenHoweverLongTheTextIs(t *testing.T) {
	const link = "https://tracker.example.com/ENG-42"
	for name, line := range map[string]string{
		"plain text": "The import stopped at row 41.\n", "angle brackets": "<<<<<<<>>>>>>>\n",
		"three bytes a letter": "\u8f93\u5165\n", "quotes": "\"\\\"\n", "no text at all": "\xff\xfe\n", "one line": "x",
	} {
		t.Run(name, func(t *testing.T) {
			text := "Please look.\n" + strings.Repeat(line, 3<<20/len(line)) + "\nThat was all."
			wake, n := wokenBy(t, text, link)
			if wire, err := json.Marshal(wake); err != nil || len(wire) >= notify.MaxWakeText {
				t.Errorf("the wake takes %d bytes (%v), want under %d", len(wire), err, notify.MaxWakeText)
			}
			for what, given := range map[string]string{"its text": *n.SalientBody, "its prompt": n.Body} {
				for _, want := range []string{"Please look.", "That was all.", cutHere + "3.0 MiB long, and whole at " + link} {
					if !strings.Contains(given, want) {
						t.Errorf("%s doesn't say %q", what, want)
					}
				}
			}
		})
	}
}

// NOTHING WRITTEN IN THE ENGINE'S OWN APPS IS EVER CUT, whatever is in it: who wrote it
// was told how long it may be, and an agent answers all of it. Nor is the longest email,
// though all of it is markup.
//
// Mutation: bound a wake's text to a quarter, and the longest email is cut.
func TestNothingOfTheEnginesOwnIsCut(t *testing.T) {
	longest := map[string]string{"an email": strings.Repeat("<td>1</td>", mailread.MaxText/len("<td>1</td>"))}
	for name, most := range map[string]int{
		"a chat message": chatlet.MaxBody, "a comment on a task": worklet.MaxCommentBody, "a task": worklet.MaxBody,
		"a comment on a page": doclet.MaxComment, "a comment on a change": gitlet.MaxCommentBytes,
		"a change": gitlet.MaxChangeBodyBytes,
	} {
		longest[name] = strings.Repeat("<", most)
	}
	for name, text := range longest {
		if _, n := wokenBy(t, text, ""); *n.SalientBody != text {
			t.Errorf("%s of %d bytes was cut to %d", name, len(text), len(*n.SalientBody))
		}
	}
}

// wokenBy is the wake the service makes of one message that says text, whose source
// states its link where there is one.
func wokenBy(t *testing.T, text, link string) (*events.Event, *types.ExternalNotification) {
	t.Helper()
	h := newService(t, nil)
	routed := to(notify.Recipient{Handle: "engineering-lead"}, text)
	if link != "" {
		routed.Happened = &types.NotificationEvent{Did: "An issue was opened",
			Facts: []types.NotificationFact{{Label: "Title", Value: "ENG-42"}, {Label: "Link", Value: link}}}
	}
	h.parser.out = []notify.Routed{routed}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle of a message of %d bytes = %v, %v; want an ack", len(text), got.Outcome, got.Err)
	}
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("a message of %d bytes woke its seat %d times, want once", len(text), len(woken))
	}
	n, ok := events.DataAs[*types.ExternalNotification](woken[0])
	if !ok || n.SalientBody == nil {
		t.Fatalf("the wake carries %T, want a notification and its text", woken[0].Data)
	}
	return woken[0], n
}
