package textindex_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/alloctest"
	"github.com/crewlet/crewlet/internal/textindex"
)

// finderHeldBytes is what a Finder of two terms allocates, from its construction to the end of any text:
// its struct, the two terms and what each one's words begin with, and its record of them seen. Measured at
// 576 bytes under both readings on Go 1.27.2 (linux/amd64): an allocation's size class is the runtime's.
const finderHeldBytes = 576

// A FINDER HOLDS ITS TERMS AND NOTHING IT READS: over 16 MiB handed over in writes of 32 KiB, words short
// and past MaxTermLength, escapes, characters past ASCII and a run marked and rewound every MiB, a Finder
// of two terms the text never holds allocates finderHeldBytes from its construction, and nothing while it
// reads, under either reading: what it carries along a text is its own fixed state. Measured as the bytes
// the package's code allocates, which a held word cannot pass under.
//
// Mutation: hold a word whole until it ends, or a held escape on the heap, and this fails naming the reading.
func TestAFinderHoldsItsTermsAndNothingItReads(t *testing.T) {
	t.Parallel()
	pkg := alloctest.Package[textindex.Finder]()
	backslash := `\`
	pattern := "deploy the pipeline " + strings.Repeat("w", 3*textindex.MaxTermLength) + " café " +
		backslash + "n" + backslash + "u00e9" + backslash + "ud83d" + backslash + "ude00ab " + backslash + "q "
	chunk := []byte(strings.Repeat(pattern, (32<<10)/len(pattern)))
	const total = 16 << 20
	for _, r := range textindex.Readings {
		var f *textindex.Finder
		_, built := alloctest.In(func() { f = r.Finder([]string{"absent", "nowhere"}) }, pkg)
		_, read := alloctest.In(func() {
			for written, i := 0, 0; written < total; written, i = written+len(chunk), i+1 {
				if i%32 == 0 {
					f.Mark()
				}
				_, _ = f.Write(chunk)
				if i%32 == 31 {
					f.Rewind()
				}
			}
			if first, all := f.Found(); first != -1 || all {
				t.Errorf("%s reading: the finder finds (%d, %v) of terms the text never holds", r, first, all)
			}
		}, pkg)
		t.Logf("%s reading: allocated %d bytes made, %d reading %d bytes", r, built, read, total)
		if built > finderHeldBytes || read != 0 {
			t.Fatalf("%s reading: the finder allocated %d bytes made and %d reading, past the %d it states", r,
				built, read, finderHeldBytes)
		}
	}
}
