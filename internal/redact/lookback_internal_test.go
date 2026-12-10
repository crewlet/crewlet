package redact

import (
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

// backwardLineStart is the line start a plain backward scan finds: what
// [lineStartAbove] has always answered, the oracle [lineStartIn] is held to.
func backwardLineStart(s string, i int) int {
	floor := max(0, i-MaxKeyBlockBytes)
	return floor + strings.LastIndexByte(s[floor:i], '\n') + 1
}

// lookbackTexts are texts of up to five bounds with real breaks nowhere, at
// random densities, and at the bound's edges from each other.
func lookbackTexts(r *rand.Rand) map[string]string {
	random := func(n int, breaks float64) string {
		b := make([]byte, n)
		for i := range b {
			switch {
			case r.Float64() < breaks:
				b[i] = '\n'
			case r.IntN(3) == 0:
				b[i] = '\\'
			default:
				b[i] = 'n'
			}
		}
		return string(b)
	}
	edges := func(gap int) string {
		var b strings.Builder
		for b.Len() < 5*MaxKeyBlockBytes {
			b.WriteString(strings.Repeat("x", gap-1))
			b.WriteByte('\n')
		}
		return b.String()
	}
	return map[string]string{
		"no break":                     random(5*MaxKeyBlockBytes, 0),
		"a break a bound or so apart":  random(5*MaxKeyBlockBytes, 1.0/MaxKeyBlockBytes),
		"breaks a kibibyte apart":      random(5*MaxKeyBlockBytes, 1.0/1024),
		"breaks dense":                 random(256<<10, 0.05),
		"breaks exactly a bound apart": edges(MaxKeyBlockBytes),
		"breaks a byte past the bound": edges(MaxKeyBlockBytes + 1),
		"breaks a byte short of it":    edges(MaxKeyBlockBytes - 1),
		"a value-dense unbroken line":  strings.Repeat(`pwd=\n`, 5*MaxKeyBlockBytes/6),
	}
}

// lookbackQueries are the places a text's reads ask at: in order, in order
// with each asked again, at random (a read asked below one before it), and at
// each break, a bound past it and a byte either side of both.
func lookbackQueries(r *rand.Rand, s string) map[string][]int {
	ordered, again, random := []int{}, []int{}, []int{}
	for i := 0; i <= len(s); i += 1 + r.IntN(4096) {
		ordered = append(ordered, i)
		again = append(again, i, i, i)
	}
	for range 2000 {
		random = append(random, r.IntN(len(s)+1))
	}
	var edges []int
	for at := strings.IndexByte(s, '\n'); at >= 0 && len(edges) < 4000; {
		for _, q := range []int{at - 1, at, at + 1, at + 2, at + MaxKeyBlockBytes, at + MaxKeyBlockBytes + 1,
			at + MaxKeyBlockBytes + 2} {
			if q >= 0 && q <= len(s) {
				edges = append(edges, q)
			}
		}
		next := strings.IndexByte(s[at+1:], '\n')
		if next < 0 {
			break
		}
		at += 1 + next
	}
	return map[string][]int{"in order": ordered, "each asked again": again, "at random": random,
		"at the breaks' edges": edges}
}

// A READ'S LINE START IS THE ONE A BACKWARD SCAN FINDS: [lineStartIn], asked
// in order, again, at random and at every break's edges, over texts with no
// real break, breaks at the bound's edges and breaks at random, answers what
// a plain backward scan to [MaxKeyBlockBytes] does, of a string and of bytes,
// whether one record serves the whole text or the record is a nil one.
//
// Mutation: answer from the record where a query falls below what it scanned
// or below a break it holds past the query, or scan the stretch past it from
// the query's floor rather than from where the record ends, and a text's
// answers differ or its scan count passes its bound
// ([TestAReadScansEachOfItsBytesBackOnce]).
func TestAReadsLineStartIsTheOneABackwardScanFinds(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 3))
	for name, s := range lookbackTexts(r) {
		for order, queries := range lookbackQueries(r, s) {
			var str, byt lineStarts
			b := []byte(s)
			for _, i := range queries {
				want := backwardLineStart(s, i)
				if got := lineStartIn(&str, s, i); got != want {
					t.Fatalf("%s, asked %s: at %d the string's record answered %d, the scan %d", name, order, i, got, want)
				}
				if got := lineStartIn(&byt, b, i); got != want {
					t.Fatalf("%s, asked %s: at %d the bytes' record answered %d, the scan %d", name, order, i, got, want)
				}
				if got := lineStartIn(nil, s, i); got != want {
					t.Fatalf("%s, asked %s: at %d no record answered %d, the scan %d", name, order, i, got, want)
				}
			}
		}
	}
}

// A READ SCANS EACH OF ITS BYTES BACK ONCE: over a line dense in values with
// no real break, [Secrets] and a [Stream] look back for real line starts
// ([lineStartIn]) over at most a few times the text's bytes, at two bounds.
// Asked anew at each value, each looked back the bound, some eight thousand
// times the text.
//
// COUNTED, NOT TIMED ([lineScanned]). Not parallel: it sets lineScanned, which
// parallel tests would race on. Mutation: scan the stretch past the record
// from the query's floor, or keep no record, and the count passes the bound.
func TestAReadScansEachOfItsBytesBackOnce(t *testing.T) {
	scanned := 0
	lineScanned = func(n int) { scanned += n }
	defer func() { lineScanned = nil }()
	text := strings.Repeat(`pwd=\n`, 2*MaxKeyBlockBytes/6)
	_ = Secrets(text)
	t.Logf("Secrets of %d bytes scanned back %.2f times the text", len(text), float64(scanned)/float64(len(text)))
	if scanned > lookbackScansMost*len(text) {
		t.Errorf("Secrets of %d bytes scanned back %d bytes for line starts, %.1f times the text, past %d",
			len(text), scanned, float64(scanned)/float64(len(text)), lookbackScansMost)
	}
	scanned = 0
	s := NewStream(io.Discard)
	for at := 0; at < len(text); at += 32 << 10 {
		if _, err := io.WriteString(s, text[at:min(len(text), at+32<<10)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("a stream of %d bytes scanned back %.2f times the text", len(text), float64(scanned)/float64(len(text)))
	if scanned > lookbackScansMost*len(text) {
		t.Errorf("a stream of %d bytes scanned back %d bytes for line starts, %.1f times the text, past %d",
			len(text), scanned, float64(scanned)/float64(len(text)), lookbackScansMost)
	}
}

// lookbackScansMost is how many times its bytes a read of a text may scan back
// for line starts.
const lookbackScansMost = 8

// A TEXT DENSE IN VALUES STREAMS AS THE WHOLE TEXT REDACTS: a line of keys
// with no real break, the same with a break past the bound, and keys in a
// logged string whose real lines sit at the bound's edges, cut into 32 KiB
// pieces, at random, and written to a stream resumed with one reused set of
// stage buffers before each write and parked after it, write what [Secrets]
// does, and the line starts its reads are answered are the ones a backward
// scan finds. A read's record lives in one decision loop over one text
// ([lineStarts]), so no window, set or park carries it. Not parallel: it sets
// lineStartAsked.
//
// Mutation: answer a line start from a break below the bound's floor, and a
// checked answer is not the backward scan's.
func TestATextDenseInValuesStreamsAsTheWholeTextRedacts(t *testing.T) {
	wrong, asked := 0, 0
	lineStartAsked = func(got int, scan func() int) {
		// EVERY 64TH, each a scan back to the bound: all of them cost the
		// test minutes under the race detector.
		if asked++; asked%64 == 0 && got != scan() {
			wrong++
		}
	}
	defer func() { lineStartAsked = nil }()
	r := rand.New(rand.NewPCG(2511, 4))
	var logged strings.Builder
	for logged.Len() < 2*MaxKeyBlockBytes {
		logged.WriteString(`log: "start pwd=\nhunter2x9\n` + strings.Repeat(`pwd=\nx9hunter2\n`, (MaxKeyBlockBytes-40)/17) + "\"\n")
	}
	texts := map[string]string{
		"a value-dense unbroken line":                      strings.Repeat(`pwd=\n`, 2*MaxKeyBlockBytes/6),
		"the same, a break past the bound":                 strings.Repeat(strings.Repeat(`pwd=\n`, MaxKeyBlockBytes/6+11)+"\n", 2),
		"keys in a logged string, real lines a bound long": logged.String(),
	}
	for name, text := range texts {
		want := Secrets(text)
		var even, random []int
		for at := 32 << 10; at < len(text); at += 32 << 10 {
			even = append(even, at)
		}
		for at := 1 + r.IntN(8<<10); at < len(text); at += 1 + r.IntN(96<<10) {
			random = append(random, at)
		}
		for cut, cuts := range map[string][]int{"32 KiB": even, "at random": random} {
			if got := streamed(text, cuts); got != want {
				t.Fatalf("%s, cut %s: the stream wrote another text than Secrets %s", name, cut, parted(got, want))
			}
			var out strings.Builder
			s, sets := NewStream(&out), NewStageBuffers(1)
			at := 0
			for _, c := range append(cuts, len(text)) {
				set, err := sets.Take(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				s.Resume(set)
				_, _ = s.Write([]byte(text[at:c]))
				s.Park()
				at = c
			}
			set, err := sets.Take(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			s.Resume(set)
			_ = s.Close()
			if got := out.String(); got != want {
				t.Fatalf("%s, cut %s, parked: the stream wrote another text than Secrets %s", name, cut, parted(got, want))
			}
		}
	}
	if wrong > 0 || asked == 0 {
		t.Errorf("of %d line starts the reads were answered, %d of those checked were not the one a backward "+
			"scan finds", asked, wrong)
	}
}
