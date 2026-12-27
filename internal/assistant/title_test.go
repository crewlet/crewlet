package assistant_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A CONVERSATION IS NAMED BY ITS FIRST QUESTION AT ONCE, whatever its first
// turn does: the measured history listed a conversation whose first turn was
// stopped, and one whose first turn parked on a change, as "Untitled
// conversation", because only a first answer that completed was ever titled.
//
// Mutation: title only a completed first answer again, and the stopped
// conversation stays untitled.
func TestAConversationIsNamedByItsFirstQuestionAtOnce(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{evals.Say("Hi.")}})
	f.Model.Gate = make(chan struct{})
	accepted, err := f.Ask("first", "  please add a new agent role\nfor me  ", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Stop(t.Context(), f.Person.ID, accepted.TurnID, evals.Key("stop")); err != nil {
		t.Fatal(err)
	}
	if done := evals.Last(f.Follow(accepted.TurnID, 0), wire.EventDone); done == nil ||
		done.Done.State != wire.TurnStopped {
		t.Fatalf("the first turn did not end stopped: %+v", done)
	}
	c, err := f.Store.Conversation(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "please add a new agent role for me" {
		t.Errorf("title = %q, want the first question on one line", c.Title)
	}

	// A LATER QUESTION DOES NOT RENAME IT.
	close(f.Model.Gate)
	second, err := f.Ask("second", "and another thing", nil)
	if err != nil {
		t.Fatal(err)
	}
	evals.Last(f.Follow(second.TurnID, 0), wire.EventDone)
	if c, _ = f.Store.Conversation(t.Context(), f.Person.ID, f.Conversation); c.Title !=
		"please add a new agent role for me" {
		t.Errorf("a second question renamed the conversation to %q", c.Title)
	}
}

// A CONVERSATION IS NAMED BY ITS MODEL ONCE A FIRST ANSWER IS GIVEN, in the
// background: the title is asked for beside the turns and is none of their rounds.
func TestTheModelNamesAnAnsweredConversation(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{evals.Say("Hi."), evals.Say("Not a title.")},
		Titles: []evals.Round{{Text: "\"A greeting\"\n", Streamed: asked}}})
	accepted, err := f.Ask("first", "hello there", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	select {
	case <-asked:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("no title was asked for")
	}
	// CLOSING WAITS for the title in flight to be recorded.
	if err := f.Svc.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, err := f.Store.Conversation(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "A greeting" {
		t.Errorf("title = %q, want the model's, on one line and unquoted", c.Title)
	}
	if n := len(f.Model.Requests()); n != 1 {
		t.Errorf("the turn's model was asked %d times for one turn", n)
	}
}

// The first question's title is redacted and bounded like the model's.
func TestAQuestionTitleIsRedactedAndBounded(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{evals.Say("Done.")}})
	f.Model.Gate = make(chan struct{})
	question := "rotate the key sk-ant-api03-" + strings.Repeat("A", 40) +
		" and then explain to me in great detail every single step that the rotation takes"
	accepted, err := f.Ask("long", question, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.Store.Conversation(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	close(f.Model.Gate)
	evals.Last(f.Follow(accepted.TurnID, 0), wire.EventDone)
	if strings.Contains(c.Title, "AAAAAAAA") {
		t.Errorf("the title carries the key: %q", c.Title)
	}
	if n := utf8.RuneCountInString(c.Title); n > assistant.TitleMaxRunes || !strings.HasSuffix(c.Title, "…") {
		t.Errorf("title = %q (%d runes), want at most %d, marked as cut", c.Title, n, assistant.TitleMaxRunes)
	}
}
