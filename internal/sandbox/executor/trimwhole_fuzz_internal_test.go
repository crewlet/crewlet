package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// fuzzPlanted and fuzzStraddle are the values a fuzzed take scrubs by value:
// one a session may hold anywhere, and one holding a quote, which a session
// holds across a string's edge.
const (
	fuzzPlanted  = "FuzzPlantedValue0123456789abcdef"
	fuzzStraddle = `Straddle"Value98`
)

// fuzzSession is the transcript a recipe makes: a unit for each of its first
// eight bytes, the byte's low bits its kind and its high bits its payload's
// length past [mediaMinBytes], every payload a well-formed base64 run the
// take classes as one.
func fuzzSession(recipe []byte) string {
	var b strings.Builder
	b.WriteString(`{"type":"user","sessionId":"s"}` + "\n")
	for i, c := range recipe[:min(len(recipe), 8)] {
		p := mediaPayload(byte(i)+c, mediaMinBytes+4*int(c>>4))
		half := len(p) / 2
		switch c % 10 {
		case 0:
			b.WriteString(`{"type":"read","data":"` + p + `"}`)
		case 1:
			b.WriteString(`{"n":NaN,"data":"` + p + `"}`)
		case 2:
			b.WriteString(`{"a":"x" "data":"` + p + `"}`)
		case 3:
			b.WriteString(`{"data":"` + p)
		case 4:
			b.WriteString(`{"` + p + `":1}`)
		case 5:
			b.WriteString(`{"api_key":"` + p + `","auth":{"x":["` + p + `"]}}`)
		case 6:
			b.WriteString(`{"token_` + fuzzPlanted + `":"` + p + `"}`)
		case 7:
			b.WriteString(`{"k":"-----BEGIN PRIVATE KEY-----","data":"` + p + `","e":"-----END PRIVATE KEY-----"}`)
		case 8:
			b.WriteString(`{"a":"x` + fuzzStraddle + p + `"}`)
		default:
			b.WriteString(`{"data":"` + p[:half] + fuzzPlanted + p[half+len(fuzzPlanted):] + `","b":"` +
				fuzzPlanted + `"}`)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// A TAKE KEEPS INLINE NO MORE TEXT THAN THE BOX ESTIMATES, whatever a session
// holds: valid lines and invalid ones (a NaN, a missing comma), a torn line,
// a payload as a key, under a credential's key or a key naming a configured
// value, beside a key's armour across strings, and a configured value inside
// a payload or straddling a string's edge. The box's estimate is the scrub's
// growth of the plaintext less what it counts as media, plus a marker for
// each counted token ([wholeCheck]), under every awk a box may carry; its
// seeds are in testdata.
//
// Mutation: count a key, or any token the take keeps inline and unredacted,
// and a seed goes red.
func FuzzATakeKeepsInlineNoMoreThanTheBoxEstimates(f *testing.F) {
	f.Fuzz(func(t *testing.T, recipe []byte) {
		if len(recipe) == 0 {
			return
		}
		files := map[string]string{"projects/p/s.jsonl": fuzzSession(recipe)}
		plain, counts, inline := boxAndTake(t, files, newScrubber([]string{fuzzPlanted, fuzzStraddle}))
		g := scrubGrowth()
		for awk, counted := range counts {
			if est := (plain-counted)*g.num + wholeMarkerRoom()*g.den; int64(len(inline))*g.den > est {
				t.Errorf("the take keeps %d bytes inline of %d, the box counting %d as media under %s: past its "+
					"estimate %d/%d", len(inline), plain, counted, awk, est, g.den)
			}
		}
	})
}

// A TAKE'S SCRUB GROWS A TEXT BY NO MORE THAN ITS BOUND ([scrubGrowth]),
// whatever the text repeats: a piece written over at least 16 KiB, as a
// transcript's JSON string, as its raw line and as a file of its own, each
// way the take scrubs a text, with values configured; the text the take keeps
// inline is within the plaintext times the bound. Its seeds are the shapes
// that grow most: a password's value read on across escaped breaks of either
// spelling, a key's shortest value, a token whole and cut at a key, a JSON
// credential's member and a configured value.
//
// Mutation: leave a value's pieces out of redact.GrowthBound, and the
// escaped-break seeds go red.
func FuzzTheScrubGrowsATextNoMoreThanItsBound(f *testing.F) {
	token := "gh" + "p_" + strings.Repeat("A1", 17)
	for _, seed := range []string{
		"pwd=a" + strings.Repeat(`\na`, 80),
		"pwd=a" + strings.Repeat(`\r\na`, 50),
		"pwd=x ",
		"password: x\n",
		token + "A1 ",
		token + "pwd=x ",
		`{"api_key":"x"} `,
		fuzzPlanted + " ",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, piece string) {
		if piece == "" || len(piece) > 256 {
			return
		}
		text := strings.Repeat(piece, (16<<10)/len(piece)+1)
		quoted, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		archive := tarOf(t, map[string]string{
			"projects/p/s.jsonl": `{"type":"user","text":` + string(quoted) + "}\n" + text + "\n",
			"notes.md":           text,
		})
		whole, body := mediaTake(t, archiveTar, archive, newScrubber([]string{fuzzPlanted, fuzzStraddle}),
			executorkeep.SessionMaxBytes)
		_, _, apart := keptApart(t, body)
		var inline int64
		for _, member := range gzipMembers(t, whole) {
			digest := sha256.Sum256(member)
			if _, ok := apart[hex.EncodeToString(digest[:])]; !ok {
				inline += int64(len(mediaPlain(t, member)))
			}
		}
		plain, g := plainOf(t, archive), scrubGrowth()
		if inline*g.den > plain*g.num {
			t.Errorf("%.40q: the take keeps %d bytes inline of %d, past %d/%d", piece, inline, plain, g.num, g.den)
		}
	})
}
