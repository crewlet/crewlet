package redacttest_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// EVERY SHAPE IN THE CORPUS IS ONE THE PASS RECOGNISES, so a canary test that
// plants it proves something: a shape the pass stops knowing fails here
// before it passes anywhere else by accident.
func TestEveryShapeIsAKnownCredential(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, s := range redacttest.Shapes() {
		if seen[s.Name] {
			t.Errorf("the shape %s is listed twice", s.Name)
		}
		seen[s.Name] = true
		if !redact.Contains(s.Sample) {
			t.Errorf("the pass does not recognise the %s shape: %q", s.Name, s.Sample)
		}
		if redact.Secrets(s.Sample) == s.Sample {
			t.Errorf("the pass leaves the %s shape as it is", s.Name)
		}
	}
	if len(seen) < 15 {
		t.Fatalf("%d shapes: the corpus is too small to prove anything", len(seen))
	}
}

// A CUT MADE BEFORE THE REDACTION IS SEEN, whatever the shape: the head it leaves
// is a piece of the sample, and what the pass writes for a sample is none.
//
// Mutations, each red: look for the whole sample alone; take a key's name for a
// piece; put the bound past the sample.
func TestAHeadCutOffASampleIsAPieceOfIt(t *testing.T) {
	t.Parallel()
	for _, s := range redacttest.Shapes() {
		line := s.Across(160)
		if len(line) <= 160 || !s.In(line[:160-len("…")]) {
			t.Errorf("%s: the head a cut leaves is not seen as a piece of it", s.Name)
		}
		if strings.Contains(line[:160], s.Sample) {
			t.Errorf("%s: the bound falls past the sample", s.Name)
		}
		if s.In(redact.Secrets(line)) {
			t.Errorf("%s: its redaction is seen as a piece of it: %q", s.Name, redact.Secrets(line))
		}
	}
}
