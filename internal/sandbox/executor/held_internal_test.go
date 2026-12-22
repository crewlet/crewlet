package executor

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// A READING IS CHARGED WHAT IT HOLDS, NOT WHAT IT LOOKS AT: a buffer at the
// capacity it keeps, not the length in use; a value reached twice, once in its
// holder and once by a pointer into it, once; and nothing of what it shares
// rather than holds, the node's runner or a compiled pattern.
//
// Mutations, each red: count a slice's length, not its capacity; count a
// place each time it is reached; follow a pointer to the runner or to a type
// outside this module.
func TestAReadingIsChargedWhatItHoldsNotWhatItLooksAt(t *testing.T) {
	t.Parallel()
	type holder struct {
		buf    []byte
		alias  *[]byte
		runner *Runner
		re     *regexp.Regexp
	}
	h := &holder{buf: make([]byte, 0, 1<<20), runner: &Runner{}, re: regexp.MustCompile(strings.Repeat("a|", 4096))}
	h.alias = &h.buf
	if got, want := heldBytes(h), allocBytes(1<<20, false)+allocBytes(reflect.TypeFor[holder]().Size(), true); got != want {
		t.Errorf("a holder of an empty 1 MiB buffer, a pointer to it, the runner and a pattern is charged %d "+
			"bytes; want the buffer's capacity once and its own, %d", got, want)
	}
}

// A READING'S REDACTION IS CHARGED WHAT ITS STAGES HOLD: a long line not yet
// settled lives in the redaction stream, not in the view's text, so a measure
// that stopped at the stream would charge a reading at its bound a fraction of
// what it holds.
//
// Mutations, each red: charge a redaction stream nothing; charge it its own
// struct alone.
func TestAReadingsRedactionIsChargedWhatItsStagesHold(t *testing.T) {
	t.Parallel()
	text := newLiveText(nil)
	const line = 8 << 20
	if _, err := text.red.Write([]byte(strings.Repeat("word ", line/5))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := text.red.Flush(); err != nil {
		t.Fatal(err)
	}
	// The view keeps at most twice its hold of what is not final, and its
	// shown text as much again: the rest of the charge is the stream's.
	view := int64(4 * text.written.keep)
	if got := heldBytes(&text); got-view < line/2 {
		t.Errorf("a view whose redaction holds an unsettled line of %d bytes is charged %d, of which at "+
			"most %d is the view's own; want at least half the line charged to the stream", line, got, view)
	}
}

// A SET OF IDS IS CHARGED WHAT ITS IDS HOLD, as the walk would charge the map
// it keeps them in: each id once, however often the stream names it, an
// entry's slot and the id's bytes.
//
// Mutations, each red: count an id each time it is added; leave its bytes
// out of the count; walk past the set's count to its map as well.
func TestASetOfIdsIsChargedWhatItsIdsHold(t *testing.T) {
	t.Parallel()
	var s idSet
	plain := map[string]struct{}{}
	for i := range 300 {
		id := fmt.Sprintf("msg_%0*d", i%40, i%120)
		s.add(id)
		plain[id] = struct{}{}
	}
	type kept struct {
		ids  map[string]struct{}
		held int64
	}
	if got, want := heldBytes(&s), heldBytes(&kept{ids: plain, held: s.held}); got != want || s.len() != len(plain) {
		t.Fatalf("a set of %d ids (%d unique) is charged %d B, want %d B, as a map of them is",
			s.len(), len(plain), got, want)
	}
}

// A COUNT HOLDS NOTHING OF ITS RUN'S CALLS, however many it reads: what it
// decodes is dropped after every read ([countOnly]), and the tally of a run's
// calls is for the collection that reads its steps, which a count never is.
//
// Mutation: tally a live reading's calls ([transcriptLines.call]).
func TestACountHoldsNothingOfItsRunsCalls(t *testing.T) {
	t.Parallel()
	held := func(calls int) int64 {
		dec := Codex{}.Events()
		countOnly(dec)
		for i := range calls {
			item := fmt.Sprintf(`"id":"item_%[1]d","type":"command_execution","command":"echo %[1]d"`, i)
			dec.Line([]byte(`{"type":"item.started","item":{` + item + `,"status":"in_progress"}}`))
			dec.Line([]byte(`{"type":"item.completed","item":{` + item + `,"exit_code":1,"status":"failed"}}`))
			if len(dec.Entries(false)) != 2 {
				t.Fatalf("call %d is not two lines of the transcript", i)
			}
		}
		return heldBytes(dec)
	}
	if few, many := held(10), held(1000); many != few {
		t.Errorf("a count holds %d bytes after 10 calls and %d after 1,000, want the same", few, many)
	}
}
