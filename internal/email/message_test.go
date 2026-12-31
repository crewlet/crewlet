package email_test

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
)

// NO ANSWER IS NEVER A YES, and neither is a word nobody defined: whatever a newer server
// or a model says that this build does not know is not taken for one it does.
func TestAnUnknownWordIsNone(t *testing.T) {
	t.Parallel()
	for name, valid := range map[string]func(string) bool{
		"who":   func(s string) bool { return email.Who(s).Valid() },
		"kind":  func(s string) bool { return email.Kind(s).Valid() },
		"state": func(s string) bool { return email.State(s).Valid() },
		"word":  func(s string) bool { return email.Word(s).Valid() || email.Word(s).Rewrite() },
		"may":   func(s string) bool { return email.May(s).Valid() },
		"way":   func(s string) bool { return email.Encryption(s).Valid() },
	} {
		for _, said := range []string{"", "YES", "ok", "rewrite_"} {
			if valid(said) {
				t.Errorf("%q is taken for a known %s", said, name)
			}
		}
	}
	if w := email.Word("rewrite"); w.Valid() || w.Rewrite() {
		t.Error("a rewrite without a reason is taken for a word")
	}
}

// A word says one thing, in one direction.
func TestEveryWordHasOneDirection(t *testing.T) {
	t.Parallel()
	seen := map[email.Word]bool{}
	for _, w := range append(append([]email.Word{}, email.WordsIn...), email.WordsOut...) {
		if seen[w] {
			t.Errorf("%q stands in the lists twice", w)
		}
		seen[w] = true
		if !w.Valid() {
			t.Errorf("%q is in a list and not valid", w)
		}
	}
	for _, w := range email.Rewrites {
		if !seen[w] || !w.Rewrite() {
			t.Errorf("the rewrite %q is no word of an email that goes out", w)
		}
	}
	for _, w := range []email.Word{email.WordFine, email.WordSpam, email.WordAttack, email.WordSend, email.WordStop} {
		if w.Rewrite() {
			t.Errorf("%q hands an email back to its agent", w)
		}
	}
}

// A refusal's signs are the same each time, tell two emails apart, and hold no letter that
// is taken for a digit when somebody reads them out.
func TestARefusalsSignsCanBeReadOut(t *testing.T) {
	t.Parallel()
	shape := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`)
	refs := map[string]uuid.UUID{}
	for range 1000 {
		id := uuid.Must(uuid.NewV7())
		ref := email.Ref(id)
		if !shape.MatchString(ref) {
			t.Fatalf("%q is not two groups of four plain signs", ref)
		}
		if ref != email.Ref(id) {
			t.Fatalf("one id has the signs %q and %q", ref, email.Ref(id))
		}
		if other, taken := refs[ref]; taken {
			t.Fatalf("%s and %s have the same signs", id, other)
		}
		refs[ref] = id
	}
}

// WHOEVER HEARD A NO READS ITS SIGNS TO SOMEBODY ON THE PHONE, who types them as he hears them. So
// they are found in small letters, in one word or in pieces, and with the letters that look
// like a digit. What is no refusal's is told so, or it would find nothing and look like one
// that was never there.
func TestARefusalIsFoundByItsSignsHoweverTheyAreTyped(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]string{
		"7K2F-9XQ1": "7K2F-9XQ1", "7k2f-9xq1": "7K2F-9XQ1", " 7K2F9XQ1\n": "7K2F-9XQ1", "7k 2f 9x q1": "7K2F-9XQ1",
		"7K2F-9XQI": "7K2F-9XQ1", "7k2f-9xql": "7K2F-9XQ1", "OOOO-oooo": "0000-0000",
		"": "", "7K2F": "", "7K2F-9XQ": "", "7K2F-9XQ1-7": "", "7K2F-9XQ1-7K2F-9XQ1": "", "7K2F-9XQU": "", "7K2F-9XQ!": "",
	} {
		if got, ok := email.ParseRef(said); got != want || ok != (want != "") {
			t.Errorf("%q is read as %q, %v, want %q", said, got, ok, want)
		}
	}
	for range 100 {
		ref := email.Ref(uuid.Must(uuid.NewV7()))
		if got, ok := email.ParseRef(strings.ToLower(ref)); !ok || got != ref {
			t.Errorf("the signs %s are read as %q, %v", ref, got, ok)
		}
	}
}

// AN ANSWER FINDS ITS THREAD BY THE ID IT NAMES, so the same email has the same one each
// time it is composed, and it is one that a header line takes as it stands.
func TestAnEmailOfOursHasOneMessageID(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("019b5f7e-6c00-7abc-8def-0123456789ab")
	got := email.MessageID(id, "agents.example.com")
	if got != "019b5f7e-6c00-7abc-8def-0123456789ab@agents.example.com" || got != email.MessageID(id, "agents.example.com") {
		t.Errorf("the id is %q", got)
	}
	if other := email.MessageID(uuid.MustParse("019b5f7e-6c00-7abc-8def-0123456789ac"), "agents.example.com"); other == got {
		t.Error("two emails have one id")
	}
}

// ALL THAT IS KEPT OF WHAT AN EMAIL SAYS TAKES ROOM. What counts for nothing fills the space that a
// company gives its emails, and no limit sees it.
//
// Mutation: leave a field out of the size, or add one that nobody counts.
func TestAllThatAnEmailSaysTakesRoom(t *testing.T) {
	t.Parallel()
	const word = "seven b"
	body, kept := email.Body{Sources: make([]email.Source, 2)}, int64(0)
	var fill func(v reflect.Value)
	fill = func(v reflect.Value) {
		switch k := v.Kind(); {
		case k == reflect.Struct:
			for i := range v.NumField() {
				fill(v.Field(i))
			}
		case k == reflect.String:
			v.SetString(word)
			kept += int64(len(word))
		case k == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8:
			v.SetBytes([]byte(word))
			kept += int64(len(word))
		case k == reflect.Slice:
			for i := range v.Len() {
				fill(v.Index(i))
			}
		case k != reflect.Bool:
			t.Fatalf("this case doesn't know how many bytes a %s has", v.Type())
		}
	}
	fill(reflect.ValueOf(&body).Elem())
	if got := body.Size(); got != kept {
		t.Errorf("an email that says %d bytes takes room for %d: %+v", kept, got, body)
	}
}
