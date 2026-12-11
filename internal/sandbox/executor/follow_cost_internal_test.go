package executor

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// presetEntries is a decoder that hands out one entry made in advance for each
// line it is fed, so what a read allocates is the reading's own cost alone.
type presetEntries struct {
	entries     []string
	given, seen int
}

func (d *presetEntries) Line([]byte)            { d.seen++ }
func (d *presetEntries) Skipped(LongLine)       {}
func (d *presetEntries) Undecided() int         { return 0 }
func (d *presetEntries) Result() sandbox.Result { return sandbox.Result{} }
func (d *presetEntries) Ended() bool            { return false }
func (d *presetEntries) Requests() int          { return 0 }
func (d *presetEntries) InFlight() int          { return 0 }
func (d *presetEntries) Entries(bool) []string {
	out := d.entries[d.given:d.seen]
	d.given = d.seen
	return out
}

// chunkEntry is a decoder that makes one entry of all a read's lines make,
// the entries text holds joined (ends[i] is where entry i ends in it): the
// same text, written in the same pieces, as the entries one at a time.
type chunkEntry struct {
	presetEntries
	text string
	ends []int
}

func (d *chunkEntry) Entries(bool) []string {
	if d.seen == d.given {
		return nil
	}
	from := 0
	if d.given > 0 {
		from = d.ends[d.given-1] + 1
	}
	d.given = d.seen
	return []string{d.text[from:d.ends[d.seen-1]]}
}

// A LIVE READ ADDS ITS ENTRIES ONCE: the text a read's entries join is
// written to its redaction in one piece, so a read of a stream of tens of
// thousands of short events costs no more allocations, and no more bytes but a
// few copies of its stream and text, than a read of the same stream whose
// lines each read makes one entry of, and the transcript holds every entry, in
// order. The two make the same writes, so what a write costs, the race
// detector's share included, is on both sides.
//
// Not parallel: the counts are the process's ([allocationsOf]).
//
// Mutation: write each entry to the redaction on its own, and the read costs
// a write and a flush per entry.
func TestALiveReadAddsItsEntriesOnce(t *testing.T) {
	const many = 20000
	b := sandbox.NewFakeSandbox("box-many-entries")
	p := PathsFor(b)
	b.Put(p.Stream(), strings.Repeat("{}\n", many))
	entries := make([]string, many)
	for i := range entries {
		entries[i] = "a step " + string(rune('a'+i%26))
	}
	read := func(dec func() Decoder) (objects, bytes uint64, text string) {
		var s liveStream
		sets := redact.NewStageBuffers(1)
		objects, bytes = allocationsOf(t, func() {
			s = liveStream{account: "transcript", bound: maxLineBytes, newDec: dec, sets: sets}
			if err := s.read(t.Context(), b, p.Stream(), time.Now().Add(time.Hour), false, time.Now); err != nil {
				t.Fatalf("read: %v", err)
			}
		})
		s.text.close()
		text, _ = s.text.take()
		return objects, bytes, text
	}
	objects, bytes, text := read(func() Decoder { return &presetEntries{entries: entries} })
	if lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n"); len(lines) != many ||
		lines[0] != "a step a" || lines[many-1] != "a step "+string(rune('a'+(many-1)%26)) {
		t.Fatalf("the transcript holds %d lines, %.20q first; want all %d entries in order",
			len(lines), lines[0], many)
	}
	joined, ends := strings.Join(entries, "\n"), make([]int, many)
	for i, at := 0, 0; i < many; i++ {
		at += len(entries[i])
		ends[i] = at
		at++
	}
	oneObjects, oneBytes, one := read(func() Decoder { return &chunkEntry{text: joined, ends: ends} })
	if one != text {
		t.Fatalf("the read's own entries read %d bytes; the case needs the many entries' text, %d", len(one),
			len(text))
	}
	if objects > oneObjects+listSlack {
		t.Errorf("a read of %d entries costs %d allocations, and of each read's lines as one entry %d", many,
			objects, oneObjects)
	}
	if limit := oneBytes + listCopies*uint64(3*many+len(text)); bytes > limit {
		t.Errorf("a read of %d entries, %d bytes of text, costs %d bytes allocated, more than a read of "+
			"each read's lines as one entry (%d) and %d copies of its stream and text", many, len(text), bytes, oneBytes, listCopies)
	}
}
