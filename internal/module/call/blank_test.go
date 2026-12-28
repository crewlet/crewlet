package call

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// chained is a request that needs the id of an edit, written of pieces: one that begins with
// an @ names what brings an id, and any other stands as it is.
func chained(url, body []string) Passed {
	r := Passed{Method: "POST", As: "company"}
	put := func(pieces []string) (text []byte, blanks []Blank) {
		for _, p := range pieces {
			if of, is := strings.CutPrefix(p, "@"); is {
				text, blanks = Append(text, blanks, of)
			} else {
				text = append(text, p...)
			}
		}
		return text, blanks
	}
	address, inURL := put(url)
	r.URL, r.InURL = string(address), inURL
	r.Body, r.InBody = put(body)
	return r
}

// AN ID GOES WHERE ITS NAME STOOD AND NOWHERE ELSE, in the address and in the body, and every
// file stays between what it stood between, however long the id is.
//
// Mutation: leave the files where they were, or fill in words that only look like a name.
func TestAnIDGoesWhereItsNameStood(t *testing.T) {
	k := &shelf{}
	png := []byte("PNG")
	for name, id := range map[string]string{"longer than its name": "17_a.b:c/d-e", "shorter": "7", "as long": "123456789"} {
		b := newBench(t)
		r := chained([]string{tickets + "/", "@edit.id", "/tracks/", "@track.id", "?of=", "@edit.id"},
			[]string{`{"edit.id":"`, "@edit.id", `","said":"{edit.id}"}`})
		r.Files = []Placed{{At: len(`{"edit.id":"`)}, {At: len(`{"edit.id":"{edit.id}`)}, {At: len(r.Body)}}
		for i := range r.Files {
			r.Files[i].File = k.file("shot.png", "image/png", png)
		}
		if got := r.Wants(); !slices.Equal(got, []string{"edit.id", "track.id"}) {
			t.Errorf("it wants %v", got)
		}
		ids := map[string]string{"edit.id": id, "track.id": "beta"}
		if _, err := b.Make(t.Context(), r.Filled(func(of string) string { return ids[of] })); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := b.vendor.requests()[0]
		if want := tickets + "/" + id + "/tracks/beta?of=" + id; got.url != want {
			t.Errorf("%s: it goes to %s, want %s", name, got.url, want)
		}
		if want := `{"edit.id":"PNG` + id + `PNG","said":"{edit.id}"}PNG`; got.body != want {
			t.Errorf("%s: it says %s, want %s", name, got.body, want)
		}
		if r.Files[1].At != len(`{"edit.id":"{edit.id}`) || len(r.InURL) != 3 {
			t.Errorf("%s: filling it changed the plan's own: %+v", name, r)
		}
	}
}

// WHOEVER ALLOWS A REQUEST READS WHICH ID GOES WHERE, in an address that is otherwise
// written as it goes out. An agent's words that look the same are told from it.
//
// Mutation: write the address with the names in it, and they read %7Bedit.id%7D.
func TestARequestIsShownWithTheNamesOfItsIDs(t *testing.T) {
	b := newBench(t)
	r := chained([]string{tickets + "/Q0Z/", "@edit.id", "/a b/", "@track.id", "/{edit.id}"}, []string{"id=", "@edit.id"})
	d, err := b.Show(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if want := tickets + "/Q0Z/{edit.id}/a%20b/{track.id}/%7Bedit.id%7D"; d.Address != want || d.Body != "id={edit.id}" {
		t.Errorf("it is shown as %s with %s, want %s", d.Address, d.Body, want)
	}
	words := r
	words.InBody = nil
	if other, err := b.Show(t.Context(), words); err != nil || other.Body != d.Body || slices.Equal(other.Blanks, d.Blanks) {
		t.Errorf("one with only the words of it is %+v, %v", other, err)
	}

	// AN AUTH THAT ADDS TO A JSON OBJECT takes one whose id is a bare number there.
	number := chained([]string{tickets}, []string{`{"edit":`, "@edit.id", `}`})
	number.As = "told"
	if _, err := b.Show(t.Context(), number); err != nil {
		t.Errorf("a number in a JSON object is refused: %v", err)
	}
	if n := len(b.vendor.requests()); n != 0 {
		t.Errorf("%d requests went out", n)
	}
}

// WHAT AN ID MAKES OF A REQUEST IS JUDGED AGAIN, and one that nobody knows sends nothing.
func TestAFilledRequestIsJudgedAgain(t *testing.T) {
	b := newBench(t)
	r := chained([]string{tickets + "/", "@edit.id", "/tracks"}, nil)
	for id, says := range map[string]string{"a/../../v2": "only dots", "a/..": "only dots"} {
		var no *Unsent
		if _, err := b.Make(t.Context(), r.Filled(func(string) string { return id })); !errors.As(err, &no) || !strings.Contains(err.Error(), says) {
			t.Errorf("with the id %q it says %v", id, err)
		}
	}
	var no *Unsent
	if _, err := b.Make(t.Context(), r); !errors.As(err, &no) || !strings.Contains(err.Error(), "needs {edit.id}, which nobody knows") {
		t.Errorf("without an id it says %v", err)
	}
	if n := len(b.vendor.requests()); n != 0 {
		t.Errorf("%d requests went out", n)
	}
}
