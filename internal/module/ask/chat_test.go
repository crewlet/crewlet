package ask

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A THREAD IS ASKED FOR AS THE AGENT that was woken there, and comes back as the program
// says it. What the app writes of a file or a name is one line.
func TestAThreadIsReadAsTheAgent(t *testing.T) {
	b, asked := benchOf(t, []byte(moduletest.Lounge)), ""
	b.answering(DoChatThread, `{"older":3,"short":true,"messages":[
		{"id":"1.0","by":"U-7","text":"The build is red.\nWho looks?"},
		{"id":"1.5","name":" Deploy\nbot ","text":"Deployed.","files":["log.txt"," two\nlines.txt "]}]}`,
		func(q string) { asked = q })
	got, err := b.ChatThread(t.Context(), "ada", "C-1", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	const want = `"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}},"channel":"C-1","thread":"1.0","most":100}`
	if !strings.HasPrefix(asked, `{"do":"chat_thread"`) || !strings.HasSuffix(asked, want) {
		t.Errorf("the question is\n%s\nand should end with\n%s", asked, want)
	}
	if want := (&ChatThreadAnswer{Older: 3, Short: true, Messages: []ChatMessage{
		{ID: "1.0", By: "U-7", Text: "The build is red.\nWho looks?"},
		{ID: "1.5", Name: "Deploy bot", Text: "Deployed.", Files: []string{"log.txt", "two lines.txt"}},
	}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the thread is\n%+v\nwant\n%+v", got, want)
	}

	b.answering(DoChatThread, `{"messages":[]}`, nil)
	if got, err := b.ChatThread(t.Context(), "ada", "C-1", "1.0"); err != nil || len(got.Messages) != 0 {
		t.Errorf("a thread nobody said anything in is %+v, %v", got, err)
	}
	b.answering(DoChatThread, `{"refused":{"said":"You are not in this channel.","remedy":"Ask to be invited."}}`, nil)
	_, err = b.ChatThread(t.Context(), "ada", "C-1", "1.0")
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "You are not in this channel." {
		t.Errorf("an account that may not read it is told apart by %v", err)
	}
}

// TestWhatIsNoThreadIsRefused names one answer for each rule about one.
func TestWhatIsNoThreadIsRefused(t *testing.T) {
	const one = `{"id":"1.0","by":"U-7","text":"Hello"}`
	many := func(n int, one string) string { return strings.TrimSuffix(strings.Repeat(one+",", n), ",") }
	for name, c := range map[string]struct{ said, want string }{
		"more than it was asked for": {`{"messages":[` + many(MostMessages+1, one) + `]}`, "more than the 100 messages it was asked for"},
		"fewer than none left out":   {`{"messages":[` + one + `],"older":-1}`, "fewer than no messages"},
		"a message without an id":    {`{"messages":[{"by":"U-7","text":"Hello"}]}`, "a message without its id"},
		"an id of two lines":         {`{"messages":[{"id":"1\n0","by":"U-7","text":"Hello"}]}`, "a message without its id"},
		"nobody's message":           {`{"messages":[{"id":"1.0","text":"Hello"}]}`, "does not say who wrote it"},
		"an account of two lines":    {`{"messages":[{"id":"1.0","by":"U\n7","text":"Hello"}]}`, "does not say who wrote it"},
		"a message no chat takes":    {`{"messages":[{"id":"1.0","by":"U-7","text":"` + strings.Repeat("a", maxMessage+1) + `"}]}`, "more than 65536 characters"},
		"too many files":             {`{"messages":[{"id":"1.0","by":"U-7","files":[` + many(maxOf+1, `"a"`) + `]}]}`, fmt.Sprintf("more than %d files", maxOf)},
		"when it was said":           {`{"messages":[{"id":"1.0","by":"U-7","at":"2026-12-27T10:00:00Z"}]}`, "not in the shape of one"},
		"a no without a word":        {`{"refused":{"said":""}}`, "refuses without a word"},
	} {
		t.Run(name, func(t *testing.T) {
			b := benchOf(t, []byte(moduletest.Lounge))
			b.answering(DoChatThread, c.said, nil)
			_, err := b.ChatThread(t.Context(), "ada", "C-1", "1.0")
			if no := failed(t, err); no.Reason != host.Broke || !strings.Contains(no.Why, c.want) {
				t.Errorf("it is %s: %s, want %q", no.Reason, no.Why, c.want)
			}
		})
	}
	b := benchOf(t, []byte(moduletest.Lounge))
	b.answering(DoChatThread, `{"messages":[`+many(MostMessages, one)+`]}`, nil)
	if got, err := b.ChatThread(t.Context(), "ada", "C-1", "1.0"); err != nil || len(got.Messages) != MostMessages {
		t.Errorf("as many as it was asked for: %v", err)
	}
}
