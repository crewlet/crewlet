package jsonobject_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/jsonobject"
)

// ONE MEMBER CHANGES AND THE REST IS AS IT WAS WRITTEN: a number past what a float holds, one
// written as no program here writes it, a value laid out over lines, a name given twice. What
// takes the place of a member stands where it did, and a new one comes last.
//
// Mutations, each red: decode the values; change the first of two of one name; put a changed member
// last.
func TestTheRestOfAnObjectKeepsItsBytesAndItsPlace(t *testing.T) {
	t.Parallel()
	const raw = `{"n":12345678901234567890, "f" : 1.50,"o":{"b":{"x":1},"a":[1,
 2]},"o":{"b":{"y":"\u00e9<&"},"c":null},"last":"é"}`
	top, err := jsonobject.Members([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	o, at, err := jsonobject.Object(top, "o")
	if err != nil || at != 3 {
		t.Fatalf("the object read is at %d (%v), want the later of the two, at 3", at, err)
	}
	b, in, err := jsonobject.Object(o, "b")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, jsonobject.Member{Key: "z", Value: []byte("true")})
	o = jsonobject.Set(o, in, "b", b)
	o = jsonobject.Set(o, -1, "new", nil)
	const want = `{"n":12345678901234567890,"f":1.50,"o":{"b":{"x":1},"a":[1,
 2]},"o":{"b":{"y":"\u00e9<&","z":true},"c":null,"new":{}},"last":"é"}`
	if got := string(jsonobject.Join(jsonobject.Set(top, at, "o", o))); got != want {
		t.Errorf("the object is now\n%s\nwant\n%s", got, want)
	}
}

// WHAT IS NO ONE OBJECT IS REFUSED, never read in part: a change to what was read would put the
// rest of the file away.
//
// Mutations, each red: stop where the object ends; take a list, or a null, for an empty object.
func TestWhatIsNoOneObjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", " ", "null", "[]", `"text"`, `{"a":1`, `{"a":1}{"b":2}`, `{"a":1} x`, `{"a"}`, `{"a":}`, "// said\n{}"} {
		if got, err := jsonobject.Members([]byte(raw)); err == nil {
			t.Errorf("%q reads as the members %v", raw, got)
		}
	}
	members, err := jsonobject.Members([]byte(`{"list":[],"none":null,"of":{"a":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"list", "none"} {
		if held, at, err := jsonobject.Object(members, key); err == nil {
			t.Errorf("%s, at %d, reads as the members %v", key, at, held)
		}
	}
	if held, at, err := jsonobject.Object(members, "missing"); err != nil || at != -1 || held != nil {
		t.Errorf("a member that is not there reads as %v at %d (%v), want none", held, at, err)
	}
	if held, _, err := jsonobject.Object(members, "of"); err != nil || !slices.EqualFunc(held, []string{"a"},
		func(m jsonobject.Member, key string) bool { return m.Key == key && string(m.Value) == "1" }) {
		t.Errorf("the object reads as %v (%v)", held, err)
	}
}
