package assistant

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A RUN'S LINE IS ONE PLAIN LINE (ADR-0186). A model that ends a step with a
// Markdown paragraph (emphasis, a bullet, a numbered item, a link, blank
// lines) is recorded as one plain sentence under the step, cut at a word
// within the wire's bound and marked as cut, while what only looks like a mark
// (a power, a name in capitals or underscores) stays. Mutation: keep a mark,
// a line break or the whole length, or strip every asterisk and underscore,
// and this fails.
func TestARunsLineIsRecordedAsOnePlainLine(t *testing.T) {
	t.Parallel()
	// A MODEL'S END AS IT WAS SEEN LIVE, in generic words.
	live := "I made the new key and downloaded it.\n\n**What's left:** “Hand in the key” is " +
		"the next step, where the dashboard saves the key to the agent's identity.\n\n" +
		"- The old keys stay active until the plan's last step revokes them at the vendor.\n" +
		"- Nothing else changed."
	got := plainLine(live, wire.PlanRunSaidMaxRunes)
	switch {
	case strings.ContainsAny(got, "\n\r*`"):
		t.Errorf("the line keeps a mark or a break: %q", got)
	case strings.Contains(got, "  ") || strings.Contains(got, " - "):
		t.Errorf("the line keeps a bullet or a double space: %q", got)
	case utf8.RuneCountInString(got) > wire.PlanRunSaidMaxRunes:
		t.Errorf("the line is %d runes, over %d: %q", utf8.RuneCountInString(got),
			wire.PlanRunSaidMaxRunes, got)
	case !strings.HasPrefix(got, "I made the new key and downloaded it. What's left: “Hand in the key”"):
		t.Errorf("the line lost its words: %q", got)
	case !strings.HasSuffix(got, "…") || strings.HasSuffix(got, " …"):
		t.Errorf("a cut line is not marked at a word: %q", got)
	}
	if err := (&wire.PlanRun{TurnID: [16]byte{1}, Outcome: wire.PlanRunDone, Said: got}).Validate(); err != nil {
		t.Errorf("the recorded line is not a valid run's line: %v", err)
	}

	for _, c := range []struct{ in, want string }{
		{"Key ABC123 made and downloaded.", "Key ABC123 made and downloaded."},
		{"## Done\nKey `ABC123` made.", "Done Key ABC123 made."},
		{"__Already revoked__:\n* key one\n+ key two", "Already revoked: key one key two"},
		{"  -  Nothing to revoke. ", "Nothing to revoke."},
		{"1. Made the key\n2) Downloaded it", "Made the key Downloaded it"},
		{"*Note:* **two** and **three** keys", "Note: two and three keys"},
		{"See [the key's page](https://example.com/keys) there.", "See the key's page there."},
		// WHAT IS NOT MARKDOWN STAYS: a power, names and a product.
		{"2**10 keys, APP__DB__HOST, __init__, a*b, 2*3*4, _private",
			"2**10 keys, APP__DB__HOST, __init__, a*b, 2*3*4, _private"},
		{"-5 degrees, #123 is fixed", "-5 degrees, #123 is fixed"},
		{strings.Repeat("x", 300), strings.Repeat("x", wire.PlanRunSaidMaxRunes-1) + "…"},
	} {
		if got := plainLine(c.in, wire.PlanRunSaidMaxRunes); got != c.want {
			t.Errorf("plainLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
