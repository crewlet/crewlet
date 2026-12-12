package redact_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// piecesOf is text written to a match stream in pieces of 1 to most bytes,
// drawn from r: the pieces it handed, in order, each with its match.
func piecesOf(t *testing.T, r *rand.Rand, text string, most int) []piece {
	t.Helper()
	var log pieceLog
	s := redact.NewMatchStream(&log)
	for at := 0; at < len(text); {
		n := min(len(text)-at, 1+r.IntN(most))
		if _, err := s.Write([]byte(text[at : at+n])); err != nil {
			t.Fatal(err)
		}
		at += n
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return log.pieces
}

type piece struct {
	text            string
	from, to, match int
	marker          bool
}

type pieceLog struct{ pieces []piece }

func (l *pieceLog) WriteMatch(text []byte, from, to, match int, marker bool) error {
	l.pieces = append(l.pieces, piece{string(text), from, to, match, marker})
	return nil
}

// A PIECE STREAM WRITES WHAT SECRETS DOES, AND NAMES WHAT EACH PIECE STANDS
// FOR: its pieces, put together, are [redact.Secrets] of the text however it
// is cut, over the package's keys in every wrapping, the stages' shapes, and
// texts too short for the stages to hold whole; and they stand for the text
// as written end to end in order, each that is no marker the written bytes it
// names, each marker one, so a reader can place every byte it writes; and each
// names its match at or before where it stands, a piece that is no marker
// where it stands (NewMatchStream, which NewPieceStream is but for the match).
//
// Mutation: hand no edit for a key block's marker, name a marker's stretch
// short, or a match past where its marker stands, and a case goes red.
func TestAPieceStreamWritesWhatSecretsDoesAndNamesWhatEachPieceStandsFor(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1029, 5))
	texts := streamCorpus(r)
	for i := range 3 {
		texts[fmt.Sprintf("shapes %d", i)] = redact.StreamText(r, 3*redact.MaxReach+r.IntN(8*redact.MaxReach))
	}
	texts["empty"] = ""
	texts["a password"] = "pwd=x and on"
	texts["a short text"] = redact.StreamText(r, 900)
	texts["a token alone"] = "ghp_" + strings.Repeat("Ab3", 12) + "A"
	for name, text := range texts {
		want := redact.Secrets(text)
		for _, most := range []int{1 << 10, 64 << 10, len(text) + 1} {
			pieces := piecesOf(t, r, text, most)
			var got strings.Builder
			at := 0
			for k, p := range pieces {
				got.WriteString(p.text)
				switch {
				case p.from != at || p.to < p.from:
					t.Fatalf("%s, piece %d stands for %d..%d, want it to begin at %d", name, k, p.from, p.to, at)
				case p.marker && !strings.Contains(p.text, redact.Marker):
					t.Fatalf("%s, piece %d is a marker without one: %.60q", name, k, p.text)
				case p.match > p.from || !p.marker && p.match != p.from:
					t.Fatalf("%s, piece %d stands for %d..%d and names its match at %d", name, k, p.from, p.to,
						p.match)
				case !p.marker && p.text != text[p.from:p.to]:
					t.Fatalf("%s, piece %d is %.60q, not the written bytes %d..%d it names", name, k, p.text,
						p.from, p.to)
				}
				at = p.to
			}
			if at != len(text) {
				t.Fatalf("%s: the pieces stand for %d of the text's %d bytes", name, at, len(text))
			}
			if got.String() != want {
				t.Fatalf("%s, written in pieces of at most %d bytes: %s", name, most, streamParted(got.String(), want))
			}
		}
	}
}
