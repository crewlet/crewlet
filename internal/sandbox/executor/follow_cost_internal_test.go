package executor

import (
	"io"
	"strings"
	"testing"
)

// writeCounter is a redaction stream that writes what it is fed as it is and
// counts the writes and flushes.
type writeCounter struct {
	w               io.Writer
	written         int64
	writes, flushes int
	parksAsAStream
}

func (c *writeCounter) Write(p []byte) (int, error) {
	c.writes++
	c.written += int64(len(p))
	return c.w.Write(p)
}

func (c *writeCounter) Flush() (int64, int, error) {
	c.flushes++
	return c.written, 0, nil
}

func (c *writeCounter) Close() error { return nil }

// A TRANSCRIPT WRITES ITS ENTRIES TO ITS REDACTION A CHUNK AT A TIME: tens of
// thousands of short entries cost a write per [lineChunkBytes] of them, not
// one each, since each write of a live redaction asks what it settled; and the
// record holds every entry, in order.
//
// Mutation: write each entry to the redaction on its own, and the transcript
// costs a write per entry.
func TestATranscriptWritesItsEntriesToItsRedactionAChunkAtATime(t *testing.T) {
	t.Parallel()
	const many = 20000
	var counter *writeCounter
	// Held to a byte, so it streams from its first entry.
	tr := transcriptLines{hold: 1, newStream: func(w io.Writer) liveRedaction {
		counter = &writeCounter{w: w}
		return counter
	}}
	entries := make([]string, many)
	for i := range entries {
		entries[i] = "a step " + string(rune('a'+i%26))
		tr.add(entries[i])
	}
	text, lines, bytes := tr.result()
	join := strings.Join(entries, "\n")
	if text != join || lines != 0 || bytes != 0 {
		t.Fatalf("the record holds %d bytes, counting %d lines and %d bytes left out; want the %d bytes of "+
			"every entry, in order", len(text), lines, bytes, len(join))
	}
	if most := len(join)/lineChunkBytes + 2; counter.writes > most {
		t.Errorf("%d entries, %d bytes, took %d writes to the redaction; want at most %d", many, len(join),
			counter.writes, most)
	}
}
