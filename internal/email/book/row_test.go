package book_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// A COLUMN WITHOUT A KEY FINDS NOTHING, and nobody would be told. Each one has the key of its
// own field, and a row that has nothing in that field is found by none.
func TestEveryColumnFindsItsRow(t *testing.T) {
	t.Parallel()
	r := book.Row{Message: email.Message{ID: uuid.UUID{1}, Thread: uuid.UUID{2}, Answers: uuid.UUID{3}},
		Keys: book.Keys{Agent: "maya", Same: "same", Word: "word", Message: "message", Return: "return", Address: "address",
			Writer: "writer", Domain: "domain", Ref: "ref"}}
	of := map[string]book.Column{}
	for _, c := range book.Columns {
		key := r.Key(c)
		if key == "" || of[key] != "" {
			t.Errorf("column %q has the key %q, which is that of %q", c, key, of[key])
		}
		of[key] = c
		if key := (book.Row{}).Key(c); key != "" {
			t.Errorf("an empty row is found in column %q by %q", c, key)
		}
	}
	if key := r.Key("subject"); key != "" {
		t.Errorf("a column that there is not has the key %q", key)
	}
}

// What a store reads back from its own disk may be another build's. A value that this one
// doesn't know is told apart from those it does.
func TestAnUnknownValueIsNone(t *testing.T) {
	t.Parallel()
	for _, a := range book.Arrows() {
		if !a.By.Valid() {
			t.Errorf("a step is taken by %q", a.By)
		}
	}
	for _, c := range book.Columns {
		if !c.Valid() {
			t.Errorf("column %q is none", c)
		}
	}
	for _, s := range []book.Shut{book.ShutsNobody, book.ShutsWriter, book.ShutsDomain} {
		if !s.Valid() {
			t.Errorf("what shuts %q out is none", s)
		}
	}
	if book.Verb("").Valid() || book.Verb("move").Valid() || book.Column("").Valid() || book.Shut("everybody").Valid() {
		t.Error("a value that nobody knows is taken for one")
	}
}
