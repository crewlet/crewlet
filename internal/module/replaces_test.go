package module

import (
	"reflect"
	"testing"
)

// The vendor's own servers that a module stands in the place of are read as written, a
// module's and its product's by the same key, and a file that names none has none.
func TestTheServersAModuleReplacesAreRead(t *testing.T) {
	d, err := Parse(tracker(t, server(`{title: "Acme's own", package: tracker_mcp.v2}`,
		"{title: Its beta, url: mcp.beta.example.com}", "{title: Its remote one, url: mcp.example.com/tracker/}")...))
	if err != nil {
		t.Fatal(err)
	}
	want := []Replaced{{Title: "Acme's own", Package: "tracker_mcp.v2"}, {Title: "Its beta", URL: "mcp.beta.example.com"},
		{Title: "Its remote one", URL: "mcp.example.com/tracker/"}}
	if !reflect.DeepEqual(d.Replaces, want) {
		t.Errorf("it replaces %+v, want %+v", d.Replaces, want)
	}
	if d, err := Parse(tracker(t)); err != nil || d.Replaces != nil {
		t.Errorf("a file that names none replaces %+v, %v", d.Replaces, err)
	}
}
