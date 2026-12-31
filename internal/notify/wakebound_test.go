package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// cutHere is how the note that stands for what was left out begins.
const cutHere = "(The engine left out the middle of this text here."

// cutWeight is what a cut text may weigh in its turn, whose state then has half a MiB
// for all else.
const cutWeight = notify.MaxWakeText - 1<<19

// saysItsBody is an app whose delivery is the text itself.
type saysItsBody struct{}

func (saysItsBody) Source() string { return "tracker" }

func (saysItsBody) Parse(_ context.Context, w types.RawWebhook, _ *notify.Registry) ([]notify.Routed, error) {
	text, _ := w.Body["text"].(string)
	return []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, text)}, nil
}

// saying is the delivery of text as an app sends it: `<` as itself in the bytes that
// are signed, which the event carries beside the body.
func saying(text string) *events.Event {
	ev := events.New(types.RawWebhook{Body: map[string]any{"text": text},
		BodyRaw: []byte(`{"text":"` + text + `"}`), Headers: map[string]string{}}, events.NewTrace())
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
		for _, want := range []string{"Why does this page not load? <", "< That was all of it.", cutHere,
			"The whole is 1.0 MiB long.", "Read it in tracker, where it was written."} {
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

// turnHolds is what a turn's state takes for a wake of prompt and text: the first once
// and the second twice, counted here by the encoder that writes it.
func turnHolds(t *testing.T, prompt, text string) int {
	t.Helper()
	held := 0
	for _, s := range []string{prompt, text, text} {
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
	empty := weighs(0)
	n.Body = strings.Repeat(part, (weight-empty)/(weighs(1)-empty))
	pad = strings.Repeat(".", weight-turnHolds(t, render(n), n.Body))
	if got := turnHolds(t, render(n), n.Body); got != weight {
		t.Fatalf("the case weighs %d, want %d", got, weight)
	}
	return n, render
}

// A TEXT IS WHOLE UP TO THE BOUND AND CUT ONE BYTE PAST IT, counted as JSON writes it
// and with what a fence adds. What is cut keeps its start and its end, at whole words
// where it has words, and leaves the turn the room it was cut for. It keeps nearly all
// it may, since what is left out for nothing is read by nobody.
//
// Mutations: count the text's own bytes, or one copy of it, and a text past the bound is
// whole; cut to the bound, and the turn has no room left; cut once and not again, and
// what a fence makes longer is past it; cut at a byte, and a sign is broken in two.
func TestATextIsWholeUpToTheBoundAndCutOneByteOver(t *testing.T) {
	for name, part := range texts {
		t.Run(name, func(t *testing.T) {
			n, render := weighing(t, part, notify.MaxWakeText)
			if text, prompt := notify.BoundText(n, render); text != n.Body || prompt != render(n) {
				t.Errorf("a text at the bound was cut to %d of its %d bytes", len(text), len(n.Body))
			}

			n, render = weighing(t, part, notify.MaxWakeText+1)
			text, prompt := notify.BoundText(n, render)
			start, end, cut := strings.Cut(text, "\n"+cutHere)
			if !cut {
				t.Fatalf("a text one byte past the bound is carried whole")
			}
			_, end, _ = strings.Cut(end, ")\n")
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
			if weight > cutWeight {
				t.Errorf("the cut text weighs %d, want at most %d", weight, cutWeight)
			}
			if least := cutWeight / 10 * 9; weight < least {
				t.Errorf("the cut text weighs %d, want at least %d", weight, least)
			}
			if len(start) == 0 || len(end) < 2*len(start) {
				t.Errorf("%d bytes of the start and %d of the end are kept, want most from the end", len(start), len(end))
			}
			if !strings.Contains(prompt, strings.TrimSpace(cutHere)) {
				t.Errorf("the prompt does not say that the text was cut")
			}
		})
	}
}

// A TEXT IS CUT IN A FEW TRIES, however long its words are. A try that ends one byte over
// is followed by one that leaves out a word more, since one byte less falls back to the
// same space: a wake would be rendered once for every letter of that word.
//
// Mutation: make the next try shorter by what is over alone, and there are two hundred.
func TestATextOfLongWordsIsCutInAFewTries(t *testing.T) {
	b := provenance.NewBoundary()
	pad, tries := "", []string(nil)
	prompt := func(text string) string { return provenance.Label{}.Fence(b, text) + pad }
	render := func(n notify.Inbound) string {
		tries = append(tries, n.Body)
		return prompt(n.Body)
	}
	n := notify.Inbound{Source: "tracker", Body: strings.Repeat(strings.Repeat("x", 240)+" ", 8<<10)}
	notify.BoundText(n, render)
	first := tries[1] // After the whole text, and the same whatever stands around it.
	left := cutWeight - turnHolds(t, prompt(first), first)
	if left < 0 {
		t.Fatalf("the first try is %d bytes over by itself, so the case can't make it one", -left)
	}
	pad, tries = strings.Repeat(".", left+1), nil
	if notify.BoundText(n, render); len(tries) > 3 {
		t.Errorf("the wake was rendered %d times, want the whole, the first try and one more", len(tries))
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
// Mutation: look for the space before a word however far back it is, and nothing of the
// paste is left.
func TestALineAsLongAsTheTextIsCutInside(t *testing.T) {
	n := notify.Inbound{Source: "tracker",
		Body: "What is wrong here?\n" + strings.Repeat(`{"id":1},`, 1<<17) + "\nThanks!"}
	text, _ := notify.BoundText(n, func(n notify.Inbound) string { return n.Body })
	if got, least := kept.Len(text), cutWeight/3/10*9; got < least {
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
		"an event with a link":   {notify.Inbound{Happened: &types.NotificationEvent{Facts: link}}, "Read it at https://example.com/i/7."},
		"a comment with a link":  {notify.Inbound{Beside: &types.NotificationEvent{Facts: link}}, "Read it at https://example.com/i/7."},
		"a page of the engine's": {notify.Inbound{Metadata: map[string]string{"url": "https://example.com/p"}}, "Read it at https://example.com/p."},
		"a message in a thread": {notify.Inbound{Metadata: message},
			"Read it in tracker, where it was written: message m-7 in channel c-1, thread m-1."},
		"nothing but its app": {notify.Inbound{}, "Read it in tracker, where it was written."},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Source, tc.in.Body = "tracker", strings.Repeat("some words ", 1<<17)
			text, _ := notify.BoundText(tc.in, func(n notify.Inbound) string { return n.Body })
			if want := "\n" + cutHere + " The whole is 1.4 MiB long. " + tc.want + ")\n"; !strings.Contains(text, want) {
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
