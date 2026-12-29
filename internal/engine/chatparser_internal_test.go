package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
)

// EVERY SOURCE HAS A PROMPT OF ITS OWN BESIDE ITS PARSER, and chat's is the constructed one.
// Each is silent when missing: with no prompt, or with a zero `chatlet.Prompt{}`
// ([notify.NewPrompts] skips an empty Source), a wake renders through the generic fallback,
// which names none of the tools a turn discharges its obligation with. And a zero
// [notify.ChatPrompt.Address] reads a DM as a room, so a person's consecutive messages land
// in as many turns.
func TestEveryNativeSourceHasItsPromptBesideItsParser(t *testing.T) {
	t.Parallel()
	parsers, prompts := (&Engine{}).nativeParsers(&Company{})
	if len(prompts) != len(parsers) {
		t.Fatalf("%d parsers and %d prompts", len(parsers), len(prompts))
	}
	chats := 0
	for i, prompt := range prompts {
		if got, want := prompt.Source(), parsers[i].Source(); got != want {
			t.Errorf("the parser of %q is beside the prompt of %q", want, got)
		}
		built, ok := prompt.(chatlet.Prompt)
		if !ok {
			continue
		}
		chats++
		if got, want := len(built.Address.DirectKinds), len(chatlet.AddressRule().DirectKinds); got != want {
			t.Errorf("chat's prompt takes %d kinds of room as direct, want %d", got, want)
		}
	}
	if chats != 1 {
		t.Errorf("%d prompts are chat's, want one", chats)
	}
}
