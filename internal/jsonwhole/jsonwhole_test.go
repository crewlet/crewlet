package jsonwhole_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/jsonwhole"
)

// request is a build's view of a message that makes its reader act: a nested
// object, a list of them, a promoted field, a map and a raw value whose
// insides are data, and a field the encoding never names.
type request struct {
	Promoted
	Name   string            `json:"name"`
	After  after             `json:"after"`
	Items  []item            `json:"items"`
	Labels map[string]string `json:"labels"`
	Raw    json.RawMessage   `json:"raw"`
	Local  string            `json:"-"`
}

// Promoted is a struct whose fields a request declares as its own.
type Promoted struct {
	Kind string `json:"kind"`
}

type after struct {
	N int `json:"n"`
}

type item struct {
	ID string `json:"id"`
}

// A MEMBER NO FIELD DECLARES IS NAMED BY ITS PATH: at the top, inside a nested
// object or inside a list's element, the first a message holds is named by its
// JSON pointer, escaped as RFC 6901 escapes it; a message read whole names
// none, nor does one whose first fault is another (no JSON, a value its field
// cannot hold). The decoder alone says what is declared: a promoted field and a
// name told apart only by case are, as json.Unmarshal reads them, a map's keys
// and a raw value's inside are data, and a member a `-` tag leaves out is not.
// A message read whole decodes under Rule exactly as json.Unmarshal reads it.
//
// Mutations, each red: RejectUnknownMembers(false) in Rule; Rule without
// json.DefaultOptionsV1, or without ReportErrorsWithLegacySemantics(false);
// FirstUndeclared answering the pointer's parent.
func TestAMemberNoFieldDeclaresIsNamedByItsPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, data, want string }{
		{"a message read whole", `{"kind":"k","name":"n","after":{"n":1},"items":[{"id":"a"}],` +
			`"labels":{"any":"x"},"raw":{"any":1}}`, ""},
		{"a member at the top", `{"name":"n","later":1}`, "/later"},
		{"a member inside a nested object", `{"after":{"n":1,"later":1}}`, "/after/later"},
		{"a member inside a list's element", `{"items":[{"id":"a"},{"id":"b","later":1}]}`, "/items/1/later"},
		{"the first of two, as the message holds them", `{"zeta":1,"alpha":2}`, "/zeta"},
		{"a name its pointer escapes", `{"a/b~c":1}`, "/a~1b~0c"},
		{"a member a dash tag leaves out", `{"Local":"x"}`, "/Local"},
		{"a promoted field", `{"kind":"k"}`, ""},
		{"a name told apart only by case", `{"NAME":"n"}`, ""},
		{"a map's keys and a raw value's inside", `{"labels":{"later":"x"},"raw":{"later":1}}`, ""},
		{"no JSON", `{"name":`, ""},
		{"a value its field cannot hold, before the member", `{"name":5,"later":1}`, ""},
	} {
		if got := jsonwhole.FirstUndeclared[request]([]byte(c.data)); got != c.want {
			t.Errorf("%s: %s is named %q, want %q", c.name, c.data, got, c.want)
		}
	}

	whole := []byte(`{"KIND":"k","Name":"n","after":{"N":1},"items":[{"ID":"a"}],"labels":{"any":"x"},` +
		`"raw":{"any":1}}`)
	var under, plain request
	if err := jsonv2.Unmarshal(whole, &under, jsonwhole.Rule); err != nil {
		t.Fatalf("a message read whole was refused under Rule: %v", err)
	}
	if err := json.Unmarshal(whole, &plain); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(under, plain) || under.Kind != "k" || under.Name != "n" || under.After.N != 1 {
		t.Errorf("a message read whole decodes under Rule as %+v and under json.Unmarshal as %+v, want "+
			"both to hold every member", under, plain)
	}
}
