package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PIECE REFUSED THROUGH A LINK NAMES THE PATH ASKED AND WHERE IT LEADS: out
// of the home the box's refusal is of the link's target, so a refusal naming
// that alone names a file nobody asked the collection for, and one naming the
// path asked alone hides why it was refused.
//
// Mutation: name the refusal's own path alone, or the path asked alone, and
// this goes red.
func TestAPieceRefusedThroughALinkNamesThePathAskedAndItsTarget(t *testing.T) {
	t.Parallel()
	const target = "/srv/agent/events.jsonl"
	box := sandbox.NewFakeSandbox("b")
	asked := box.Home() + "/.agent/events.jsonl"
	box.PipeInPlace(target)
	box.LinkInPlace(asked, target)
	_, refusal, err := readWholeBytes(t.Context(), homeFiles(box), asked, "the event stream")
	if err != nil || refusal == "" {
		t.Fatalf("the read through the link answered %v and refusal %q, want a refusal", err, refusal)
	}
	for _, want := range []string{asked, target} {
		if !strings.Contains(refusal, want) {
			t.Errorf("the refusal %q does not name %s", refusal, want)
		}
	}
	if got, want := refusedAt(asked, asked), asked; got != want {
		t.Errorf("a refusal of the path asked itself names %q, want %q", got, want)
	}
}
