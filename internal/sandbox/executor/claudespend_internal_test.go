package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// claudeSpend is what the run whose stream this is is charged, and its steps.
func claudeSpend(t *testing.T, stream []byte) (spent runSpend, steps int) {
	t.Helper()
	d := &claudeEvents{}
	decodeAll(d, stream)
	spent, ok := d.runSpend()
	if !ok {
		t.Fatal("the stream states no spend of the run's own")
	}
	return spent, d.Requests()
}

// withoutTotals is stream without the lines of its session's saved totals.
func withoutTotals(stream []byte) []byte {
	var out []byte
	for line := range bytes.Lines(stream) {
		if !bytes.HasPrefix(line, []byte(`{"type":"`+claudeTotalsEvent+`"`)) {
			out = append(out, line...)
		}
	}
	return out
}

// A MEMORY EXTRACTION IS CHARGED WHOLE, TO ITS OWN RUN: the recorded runs' results
// count its first request alone, and each is charged what its stand-in was asked
// (testdata/claude/2.1.358/extraction/measured.txt), the second of a session less
// the first, and one with sub-agents each request once. No request of an
// extraction is a step.
//
// Mutation: charge the results' sum of a finished run, or the totals whole, and
// a run goes red.
func TestAClaudeCodeMemoryExtractionIsChargedToItsRun(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct{ in, out, steps int }{
		"first":     {546045, 135, 6},
		"continued": {546126, 216, 6},
		"subagents": {930325, 575, 22},
	} {
		raw := threadsFixture(t, "claude/2.1.358/extraction", name+".stream.jsonl")
		spent, steps := claudeSpend(t, raw)
		if spent.input != want.in || spent.output != want.out || steps != want.steps {
			t.Errorf("%s: charged %d in, %d out for %d steps, want %+v", name, spent.input, spent.output, steps, want)
		}
		if gap, why := gapOf(&claudeEvents{}, string(raw)); gap != "" {
			t.Errorf("%s: marked %q (%q), want its spend whole", name, gap, why)
		}
		if bare, _ := claudeSpend(t, withoutTotals(raw)); bare.input >= want.in {
			t.Errorf("%s: its results alone state %d in, so it shows no extraction left out", name, bare.input)
		}
	}
}

// A RUN'S SUB-AGENTS AND WORKFLOWS ARE CHARGED ONCE: the results' figures and the
// saved totals each hold every agent's requests, so in every recorded run that
// asked nothing after its answer they are one figure, and the totals change
// neither the charge nor the steps.
//
// Mutation: charge the two figures' sum, or count a step for the totals, and
// every stream goes red.
func TestAClaudeCodeRunsSubagentsAreChargedOnce(t *testing.T) {
	t.Parallel()
	streams, err := filepath.Glob("testdata/subagents/claude-code-*/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, path := range streams {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		bare := withoutTotals(raw)
		if len(bare) == len(raw) || !strings.Contains(string(raw), `"model_usage_since_last_result"`) {
			continue
		}
		read++
		spent, steps := claudeSpend(t, raw)
		want, wantSteps := claudeSpend(t, bare)
		spent.costUSD, want.costUSD = 0, 0 // summed in another order
		if spent != want || steps != wantSteps {
			t.Errorf("%s: charged %+v for %d steps, want %+v for %d", path, spent, steps, want, wantSteps)
		}
	}
	if read < 7 {
		t.Fatalf("%d recorded streams hold both figures, want at least the 7 of 2.1.310, 2.1.322 and 2.1.330", read)
	}
}
