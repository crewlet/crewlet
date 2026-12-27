package cards

import (
	"strings"
	"testing"
)

// A RECORD LINK NAMED BY NOTHING IS NAMED BY WHAT IT OPENS, never by the raw
// value its address carries: a seat's handle ("pm", which a two-letter handle
// made a near-empty button), a room's or a page's UUID is how the address
// spells the record, and "the seat" is what a person reads. A task, a project
// or a space keeps its key, which people know.
//
// DERIVED FROM THE TABLE: a screen taking an opaque value ({id}, {turn_id},
// {handle}) is named by its noun unless its {id} is also a key (a task's), one
// taking a key ({KEY}, {CONTAINER}, {node}, {setting}) by the key, or by its
// own title with the key in it, and one taking an integration ({kind}) by its
// name. Mutation: drop the chat screen's noun, or fall back to the first path
// value, and this fails.
func TestARecordLinkIsNamedByWhatItOpens(t *testing.T) {
	t.Parallel()
	const uuid = "5f0c5c8e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"
	opaque := map[string]string{"{id}": uuid, "{turn_id}": uuid, "{handle}": "pm"}
	keys := map[string]string{"{KEY}": "FAIR", "{CONTAINER}": "HOME", "{node}": "node-b", "{setting}": "store.max_open_conns"}
	walked := 0
	for name, s := range links() {
		params, key, takesOpaque, named := map[string]string{}, "", false, false
		placed := strings.Split(s.address, "/")
		for _, pair := range queryPairs(s.query) {
			if pair.placeholder != "" {
				placed = append(placed, pair.placeholder)
			}
		}
		for _, segment := range placed {
			p, ok := placeholders()[segment]
			if !ok {
				continue
			}
			switch v, keyed := keys[segment]; {
			case segment == "{kind}":
				params[p.param], key, named = "google_cloud", "Google Cloud", true
			case segment == "{connection}":
				params[p.param], key, named = "stripe", "stripe", true
			case segment == "{action}":
				params[p.param] = "identity"
			case segment == "{direction}":
				params[p.param] = "up"
			case segment == "{id}" && s.id != nil:
				// A KEY AS WELL AS AN ID, as a task's {id} is: named by the
				// key a person reads.
				params[p.param], key = "FAIR-10", "FAIR-10"
			case keyed:
				params[p.param], key, named = v, v, s.title != nil
			default:
				params[p.param], takesOpaque = opaque[segment], true
			}
		}
		if len(params) == 0 {
			continue
		}
		walked++
		link, err := Link(name, params, "")
		switch {
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case named:
			if !strings.Contains(link.Label, key) {
				t.Errorf("a %s link reads %q, want it to name %q", name, link.Label, key)
			}
		case takesOpaque && s.label != "":
			if link.Label != s.label {
				t.Errorf("a %s link with no name reads %q, want the screen's own %q", name, link.Label,
					s.label)
			}
		case takesOpaque && (s.noun == "" || link.Label != "the "+s.noun):
			t.Errorf("a %s link with no name reads %q: its address takes a value nobody "+
				"reads, so the screen names its record by a noun", name, link.Label)
		case !takesOpaque && link.Label != key:
			t.Errorf("a %s link with no name reads %q, want its key %q", name, link.Label, key)
		}
	}
	if walked < 8 {
		t.Fatalf("walked %d record screens; the link table is not being read", walked)
	}
}
