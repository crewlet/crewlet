package coord_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/secrets"
)

// WHAT A NODE SAYS IT CAN OPEN DECIDES WHAT ENDS: only a node that says it lacks
// a key, or reads no record of that version, cannot open a capture. One that
// says nothing may.
//
// Mutations, each red: take silence as "cannot"; judge the keys alone; ask for
// any one of a capture's keys.
func TestOnlyANodeThatSaysSoCannotOpenWhatWaits(t *testing.T) {
	t.Parallel()
	head := coord.HarnessPendingHead{V: coord.HarnessPendingVersion, Keys: []string{"k1", "k2"}}
	for name, c := range map[string]struct {
		reads *coord.HarnessReads
		want  bool
	}{
		"says nothing":        {nil, true},
		"holds every key":     {&coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{"k0", "k1", "k2"}}, true},
		"a newer build":       {&coord.HarnessReads{Version: coord.HarnessPendingVersion + 1, Keys: []string{"k1", "k2"}}, true},
		"lacks one of them":   {&coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{"k1"}}, false},
		"has no keyring":      {&coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{}}, false},
		"reads older records": {&coord.HarnessReads{Version: coord.HarnessPendingVersion - 1, Keys: []string{"k1", "k2"}}, false},
	} {
		if got := c.reads.MayOpen(head); got != c.want {
			t.Errorf("a node that %s may open it: %v, want %v", name, got, c.want)
		}
	}
}

// A NODE'S ROW SAYS ALL IT CAN OPEN OR NOTHING: its keys in order, none of them
// as an empty list, and a ring past the row's room not at all, since a key left
// out would read as one the node lacks. A row this build does not read whole
// says nothing either.
//
// Mutations, each red: cut a long ring short; write an empty ring as nothing;
// keep the ids of a list that holds something else.
func TestANodesRowSaysAllItCanOpenOrNothing(t *testing.T) {
	t.Parallel()
	of := func(keys []string) *coord.HarnessReads {
		return recorded(t, coord.NodeStatusRecord{Node: "n1", Epoch: 2,
			HarnessReads: &coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: keys}}).HarnessReads
	}
	if got, want := of([]string{"k2", "k1"}), (&coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{"k1", "k2"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("two keys read back as %+v, want %+v", got, want)
	}
	if got := of(nil); got == nil || len(got.Keys) != 0 {
		t.Errorf("a node with no keyring read back as %+v, want one that says it holds no key", got)
	}
	var long []string
	for i := range widestHarnessKeys + 1 {
		long = append(long, fmt.Sprintf("%0*d", secrets.MaxStreamKeyIDBytes, i))
	}
	if got := of(long); got != nil {
		t.Errorf("a ring past the row's room read back with %d of its %d keys, want nothing said", len(got.Keys), len(long))
	}
	for name, row := range map[string]any{
		"no map":           "k1",
		"no version":       map[string]any{"keys": []any{"k1"}},
		"no keys":          map[string]any{"version": 1},
		"a key of no text": map[string]any{"version": 1, "keys": []any{"k1", 7}},
	} {
		if got := decoded(t, map[string]any{"epoch": 2, "harness_reads": row}).HarnessReads; got != nil {
			t.Errorf("a row of %s read as %+v, want nothing said", name, got)
		}
	}
	if raw := fmt.Sprint(wireOf(t, coord.NodeStatusRecord{Node: "n1", Epoch: 2})); strings.Contains(raw, "harness_reads") {
		t.Errorf("a node not saying wrote %s", raw)
	}
}
