package redact

import (
	"fmt"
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
// no real break and over logged strings dense in values, [Secrets], a
// [Stream] and [Contains], and [promptAt] over a prompt's line, look back
// for real line starts ([lineStartIn]) and read logged strings ([jsonReads])
// over at most a few times the text's bytes each, at two bounds. Asked anew at
// each value, each read its reach: some eight thousand times the text for line
// starts, forty or more for a string.
//
// COUNTED, NOT TIMED. Not parallel: it sets lineScanned and jsonScanned.
// Mutation: scan a stretch past a record from the query's floor, or keep no
// record in a loop over keys, and a count passes the bound.
func TestAReadScansEachOfItsBytesBackOnce(t *testing.T) {
	var lines, strs int
	lineScanned = func(n int) { lines += n }
	jsonScanned = func(n int) { strs += n }
	defer func() { lineScanned, jsonScanned = nil, nil }()
	check := func(read string, n int) {
		for what, scanned := range map[string]int{"line starts": lines, "logged strings": strs} {
			t.Logf("%s of %d bytes scanned back %.2f times the text for %s", read, n, float64(scanned)/float64(n), what)
			if scanned > lookbackScansMost*n {
				t.Errorf("%s of %d bytes scanned back %d bytes for %s, %.1f times the text, past %d", read, n,
					scanned, what, float64(scanned)/float64(n), lookbackScansMost)
			}
		}
	}
	logged := `{"m":"` + strings.Repeat(`pwd=x\\n `, 110) + "\"}\n"
	n := 2 * MaxKeyBlockBytes
	for _, text := range []string{strings.Repeat(`pwd=\n`, n/6), strings.Repeat(logged, n/len(logged))} {
		readsOnce(t, text, check, &lines, &strs)
	}
	prompt := strings.Repeat(`pwd=x\n `, n/8) + "password:"
	lines, strs = 0, 0
	if promptAt(prompt) < 0 {
		t.Fatalf("a line of %d bytes ending in `password:` reads as no prompt", len(prompt))
	}
	check("a prompt's line", len(prompt))
}

// readsOnce has check count text's reads by Secrets, by a stream and by
// [Contains], which reads on past every key that names nothing.
func readsOnce(t *testing.T, text string, check func(string, int), lines, strs *int) {
	t.Helper()
	*lines, *strs = 0, 0
	_ = Secrets(text)
	check("Secrets", len(text))
	*lines, *strs = 0, 0
	s := NewStream(io.Discard)
	for at := 0; at < len(text); at += 32 << 10 {
		if _, err := io.WriteString(s, text[at:min(len(text), at+32<<10)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check("a stream", len(text))
	*lines, *strs = 0, 0
	_ = Contains(text)
	check("Contains", len(text))
}

// loggedTexts are texts of logged strings dense in keys: strings opened after
// a `{` near or past a reach, layered in every escape, closed, cut by a line,
// or ending in a quote whose spaces run past a read's bound; and the same
// pieces at random.
func loggedTexts(r *rand.Rand) map[string]string {
	var dense, spaced, pieces strings.Builder
	for dense.Len() < 8*jsonReach {
		dense.WriteString("{" + strings.Repeat(`"a":1, `, r.IntN(12)) + `"m": "`)
		for range 20 + r.IntN(140) {
			dense.WriteString([]string{`pwd=x\\n `, `pwd=\"y\" `, `pwd=\u003e `, `ok pwd=z `}[r.IntN(4)])
		}
		dense.WriteString([]string{"\"}\n", "\" ,\n", "\n", "\"" + strings.Repeat(" ", r.IntN(1500)) + "}\n"}[r.IntN(4)])
	}
	for spaced.Len() < 8*jsonReach {
		spaced.WriteString(`{"m":"pwd=a\\n pwd=b\\n` + `"` + strings.Repeat(" ", 900+r.IntN(400)) +
			[]string{",", "x", "\n"}[r.IntN(3)] + "\n")
	}
	tokens := []string{`{"m":"`, `pwd=`, `\\n`, `\"`, `\u003e`, `"`, `"}`, " ", "   ", ",", "[", "\n", "x", `\`, `\q`, ":"}
	for pieces.Len() < 8*jsonReach {
		pieces.WriteString(tokens[r.IntN(len(tokens))])
	}
	return map[string]string{"keys dense in logged strings": dense.String(),
		"quotes whose spaces run past a bound": spaced.String(), "the pieces at random": pieces.String()}
}

// A LOGGED STRING READ OFF THE TEXT'S RECORD READS AS A FRESH READ DOES: at
// every key of texts dense in logged strings ([loggedTexts]), asked in order,
// each twice and at random, [loggedString] and [decodedReading] with one
// record for the text ([jsonReads]) answer what each does with none, of a
// string and of bytes.
//
// Mutation: go on with a string another quote opened, decide for good a quote
// whose spaces run to the bound, keep a decode past a lower bound, keep the
// look back's brace past a higher floor, or keep the next break past a later
// key, and an answer differs.
func TestALoggedStringReadOffTheTextsRecordReadsAsAFreshReadDoes(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 9))
	for name, s := range loggedTexts(r) {
		var keys []int
		for at := strings.Index(s, "pwd="); at >= 0; {
			keys = append(keys, at)
			next := strings.Index(s[at+1:], "pwd=")
			if next < 0 {
				break
			}
			at += 1 + next
		}
		again, random := []int{}, []int{}
		for _, k := range keys {
			again = append(again, k, k)
			random = append(random, keys[r.IntN(len(keys))])
		}
		for order, queries := range map[string][]int{"in order": keys, "each twice": again, "at random": random} {
			var str, byt, dstr jsonReads
			b := []byte(s)
			for _, k := range queries {
				want, wantOK := loggedString(s, k, k+4, nil)
				for kind, got := range map[string]func() (jsonString, bool){
					"string": func() (jsonString, bool) { return loggedString(s, k, k+4, &str) },
					"bytes":  func() (jsonString, bool) { return loggedString(b, k, k+4, &byt) },
				} {
					j, ok := got()
					if ok != wantOK || fmt.Sprintf("%+v", j) != fmt.Sprintf("%+v", want) {
						t.Fatalf("%s, asked %s: the %s's record read the string at %d as %v %+v; afresh, %v %+v",
							name, order, kind, k, ok, j, wantOK, want)
					}
				}
				wantV, wantFound := decodedReading(s, k, k+4, nil, nil)
				if v, found := decodedReading(s, k, k+4, nil, &dstr); found != wantFound ||
					fmt.Sprintf("%+v", v) != fmt.Sprintf("%+v", wantV) {
					t.Fatalf("%s, asked %s: the record's decoded reading at %d is %v %+v; afresh, %v %+v",
						name, order, k, found, v, wantFound, wantV)
				}
			}
		}
	}
}

// quoteTexts are texts of a few reaches with quotes after runs of backslashes
// of every parity and length, runs across a reach's floor, line breaks, and
// none of either.
func quoteTexts(r *rand.Rand) map[string]string {
	random := func(n int, alphabet string) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	var runs strings.Builder
	for k := 0; runs.Len() < 6*jsonReach; k = (k*7 + 3) % (2 * jsonReach) {
		runs.WriteString(strings.Repeat(`\`, k) + `"` + strings.Repeat("x", r.IntN(64)))
	}
	return map[string]string{
		"no quote":                           random(5*jsonReach, `\nx=`),
		"quotes and backslashes at random":   random(5*jsonReach, `"\\\xx`),
		"line breaks among them":             random(5*jsonReach, "\"\\\\xx\n"),
		"runs of every length before quotes": runs.String(),
		"a wall of backslashes, then keys":   strings.Repeat(`\`, 3*jsonReach/2) + strings.Repeat(`"pwd=\n`, jsonReach/2),
		"escaped quotes among keys":          strings.Repeat(`pwd=\"x\n`, jsonReach),
	}
}

// A LOGGED STRING'S QUOTE IS THE ONE A BACKWARD SCAN FINDS: [openQuoteIn],
// asked in order, again, at random and with its floor at every byte about a
// run of backslashes, over texts with quotes after runs of every parity and
// length, runs a floor falls in, line breaks and none, answers what
// [openQuoteAbove] does, of a string and of bytes, with one record for the
// text or none.
//
// Mutation: count a quote's backslashes from the record's start rather than
// the query's floor, or answer from a record a query falls below, and an
// answer differs.
func TestALoggedStringsQuoteIsTheOneABackwardScanFinds(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 5))
	for name, s := range quoteTexts(r) {
		ordered, again, random, edges := []int{}, []int{}, []int{}, []int{}
		for i := 0; i <= len(s); i += 1 + r.IntN(64) {
			ordered = append(ordered, i)
			again = append(again, i, i)
		}
		for range 2000 {
			random = append(random, r.IntN(len(s)+1))
		}
		for i := 1; i < len(s) && len(edges) < 6000; i++ {
			if (s[i] == '\\') != (s[i-1] == '\\') {
				for _, q := range []int{i - 1, i, i + 1} {
					if q+jsonReach <= len(s) && q >= 0 {
						edges = append(edges, q+jsonReach)
					}
				}
			}
		}
		for order, queries := range map[string][]int{"in order": ordered, "each asked again": again,
			"at random": random, "with floors about runs": edges} {
			var str, byt quoteStops
			b := []byte(s)
			for _, i := range queries {
				floor := max(0, i-jsonReach)
				want := openQuoteAbove(s, i, floor)
				if got := openQuoteIn(&str, s, i, floor); got != want {
					t.Fatalf("%s, asked %s: at %d the string's record answered %d, the scan %d", name, order, i, got, want)
				}
				if got := openQuoteIn(&byt, b, i, floor); got != want {
					t.Fatalf("%s, asked %s: at %d the bytes' record answered %d, the scan %d", name, order, i, got, want)
				}
				if got := openQuoteIn(nil, s, i, floor); got != want {
					t.Fatalf("%s, asked %s: at %d no record answered %d, the scan %d", name, order, i, got, want)
				}
			}
		}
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
	wrong, asked, fresh := 0, 0, 0
	lineStartAsked = func(got int, scan func() int) {
		// THE FIRST AFTER EACH WRITE, where a window's reads begin, AND EVERY
		// 64TH, each a scan back to the bound: all of them cost the test
		// minutes under the race detector.
		if asked++; fresh > 0 || asked%64 == 0 {
			fresh = max(0, fresh-1)
			if got != scan() {
				wrong++
			}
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
				fresh = 32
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
