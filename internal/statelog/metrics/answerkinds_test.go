package metrics_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE ANSWER WAIT NAMES EVERY KIND THE NODE'S ANSWER BUDGET HOLDS FOR, each
// once, and no other word as one. Its `answer` attribute takes
// queue.AnswerKinds' values, and docs/reference/metrics.md, generated from this
// entry, is where an operator reads what each series is: a kind the entry
// leaves out is a series the page cannot explain, and a word that is no kind
// is a series that never comes.
//
// Mutations, each red: drop `estate` from the entry's list; add a word that
// is no kind.
func TestTheAnswerWaitNamesEveryAnswerKind(t *testing.T) {
	t.Parallel()
	const opens = "`answer` ("
	shows := answerWait(t).Shows
	at := strings.Index(shows, opens)
	if at < 0 {
		t.Fatalf("%s's Shows has no %q list of the kinds its answer attribute takes; "+
			"name them there (internal/statelog/metrics/catalogue_services.go)",
			metrics.QueueAnswerWait, opens+"…)")
	}
	list, _, closed := strings.Cut(shows[at+len(opens):], ")")
	if !closed {
		t.Fatalf("%s's Shows opens its list of kinds with %q and never closes it",
			metrics.QueueAnswerWait, opens)
	}

	named := map[queue.AnswerKind]int{}
	for item := range strings.SplitSeq(list, ",") {
		word := strings.TrimSpace(item)
		kind := queue.AnswerKind(strings.TrimSuffix(strings.TrimPrefix(word, "`"), "`"))
		if word != "`"+string(kind)+"`" || !kind.Valid() {
			t.Errorf("%s's list of kinds holds %q, which is not one of queue.AnswerKinds "+
				"in backquotes: take it out, or quote the kind it means",
				metrics.QueueAnswerWait, word)
			continue
		}
		named[kind]++
	}
	for _, kind := range queue.AnswerKinds {
		switch n := named[kind]; n {
		case 1:
		case 0:
			t.Errorf("%s's list of kinds never names %q, a kind the node's answer budget "+
				"holds for: name it, quoted, then run `make metrics-doc`",
				metrics.QueueAnswerWait, kind)
		default:
			t.Errorf("%s's list of kinds names %q %d times: name it once",
				metrics.QueueAnswerWait, kind, n)
		}
	}
}

// answerWait is the catalogue's entry for the answer budget's wait.
func answerWait(t *testing.T) metrics.Instrument {
	t.Helper()
	for _, instrument := range metrics.Catalogue() {
		if instrument.Name == metrics.QueueAnswerWait {
			return instrument
		}
	}
	t.Fatalf("the catalogue has no %s", metrics.QueueAnswerWait)
	return metrics.Instrument{}
}
