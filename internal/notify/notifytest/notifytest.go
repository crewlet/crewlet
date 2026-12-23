// Package notifytest checks what every notification source owes a run its wakes
// may join, from the source's own test.
package notifytest

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
)

// States fails t unless n states what happened exactly where states says so
// ([types.ExternalNotification.Happened]), and as every source must: never
// beside a declared comment; in a sentence its rendered prompt, fenced under
// n.Fence, says too, outside every fence; and with none of chosen, what
// somebody else chose, in that sentence, nor in anything it states of what the
// body says.
func States(t *testing.T, n notify.Inbound, prompt string, states bool, chosen ...string) {
	t.Helper()
	did := n.Happened
	if (did != nil) != states {
		t.Errorf("it states %+v, want something stated %v", did, states)
	}
	if did == nil {
		return
	}
	if n.Comment != nil {
		t.Errorf("a declared comment states %q too, so a run is told it twice", did.Did)
	}
	outside := prompt
	for _, fence := range provenance.Fences(prompt, n.Fence) {
		outside = strings.Replace(outside, fence, "", 1)
	}
	if did.Did == "" || !strings.Contains(outside, did.Did) {
		t.Errorf("a run is told %q, and the turn's prompt does not say it:\n%s", did.Did, outside)
	}
	for _, words := range chosen {
		if words != "" && strings.Contains(did.Did, words) {
			t.Errorf("the engine's sentence %q holds %q, which somebody else chose", did.Did, words)
		}
	}
	if body := strings.TrimSpace(n.Body); body != "" && slices.ContainsFunc(did.Facts,
		func(f types.NotificationFact) bool { return strings.Contains(f.Value, body) }) {
		t.Errorf("it states the body as a fact, outside the body's fence: %+v", did.Facts)
	}
}
