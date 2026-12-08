package redact

import (
	"io"
	"strings"
	"testing"
)

// mainStages is every stage a stream's text is written out through, from the
// keys' stage's next to the end.
func mainStages(s *Stream) []*ruleStage {
	var all []*ruleStage
	for next := s.p.keys.to; ; {
		st, ok := next.(*ruleStage)
		if !ok {
			return all
		}
		all = append(all, st)
		next = st.to
	}
}

// A PLAIN STREAM BUILDS NOTHING A PIECE STREAM DOES: NewStream's stages keep
// no place in the text as written past the claims they always kept, its keys'
// stage hands no edit, and its end hands no piece, so Secrets and a plain
// stream run the code they ran before piece streams were; a piece stream's
// stages each keep theirs (D1009's first condition).
//
// Mutation: build a plain stream's stages as a piece stream's, and the case
// goes red.
func TestAPlainStreamBuildsNothingAPieceStreamDoes(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a line of words and more of them\n", 2*wholeBytes/32)
	plain := NewStream(io.Discard)
	pieces := NewPieceStream(&discardPieces{})
	for _, s := range []*Stream{plain, pieces} {
		if _, err := s.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if plain.p == nil || pieces.p == nil {
		t.Fatal("the premise: both streams hand their text to stages")
	}
	if plain.p.keys.pieces || plain.end.pieces != nil {
		t.Error("a plain stream's keys' stage or end hands pieces")
	}
	for i, st := range mainStages(plain) {
		if st.raw != nil || st.handed != nil {
			t.Errorf("a plain stream's stage %d keeps where its input stands in the text as written", i)
		}
	}
	stages := mainStages(pieces)
	if len(stages) != len(rules()) || !pieces.p.keys.pieces || pieces.end.pieces == nil {
		t.Fatal("the premise: a piece stream's stages are every rule's, and its keys' stage and end hand pieces")
	}
	for i, st := range stages {
		if st.raw == nil || st.handed == nil {
			t.Errorf("a piece stream's stage %d keeps no place in the text as written", i)
		}
	}
	for _, s := range []*Stream{plain, pieces} {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type discardPieces struct{}

func (discardPieces) WritePiece([]byte, int, int, bool) error { return nil }
