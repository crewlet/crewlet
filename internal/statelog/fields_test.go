package statelog_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// stampTable is one field of each kind a rule can narrow.
var stampTable = statelog.RecordFields{
	{Name: "Turn.Workers", Op: "turn", Path: []string{"payload", "workers"}},
	{Name: "subject file", Path: []string{"subject", "kind"}, Equals: "file"},
	{Name: "Part.Size", Path: []string{"parts", "size"}},
	{Name: "Evict.Reason", Path: []string{"reason"}, Gate: true},
}

// A RECORD NAMES EXACTLY THE FIELDS IT CARRIES: one short, an older node
// applies it and drops the value; one over, that node holds back a record it
// could have applied. What it already stated stays beside them, since a newer
// build may have written it.
func TestARecordNamesExactlyTheFieldsItCarries(t *testing.T) {
	for name, c := range map[string]struct {
		op, record   string
		stated, want []string
	}{
		"nothing newer":            {"turn", `{"payload":{"text":"a"}}`, nil, nil},
		"a field of its op":        {"turn", `{"payload":{"workers":2}}`, nil, []string{"Turn.Workers"}},
		"the same key, another op": {"patch", `{"payload":{"workers":2}}`, nil, nil},
		"a written zero":           {"turn", `{"payload":{"workers":0}}`, nil, []string{"Turn.Workers"}},
		"a null":                   {"turn", `{"payload":{"workers":null}}`, nil, nil},
		"the value a row names":    {"set", `{"subject":{"kind":"file"}}`, nil, []string{"subject file"}},
		"another value there":      {"set", `{"subject":{"kind":"page"}}`, nil, nil},
		"one element of a list":    {"set", `{"parts":[{"name":"a"},{"size":3}]}`, nil, []string{"Part.Size"}},
		"what a newer build stated": {"turn", `{"payload":{"workers":2}}`, []string{"Later.Field", "Turn.Workers"},
			[]string{"Later.Field", "Turn.Workers"}},
	} {
		got, err := stampTable.Stamp(c.op, []byte(c.record), c.stated, false)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: the record names %q (%v), want %q", name, got, err, c.want)
		}
	}
}

// A RECORD EVERY BUILD MUST READ NAMES NO ORDINARY FIELD, carried or only
// stated: an older node halts its whole log at a gate it cannot read. One its
// table marks for a gate, or that this table does not know, is named.
func TestARecordEveryBuildReadsNamesNoOrdinaryField(t *testing.T) {
	for name, c := range map[string]struct {
		record  string
		stated  []string
		want    []string
		refused string
	}{
		"nothing newer":     {record: `{}`},
		"a gate's own":      {record: `{"reason":"gone"}`, want: []string{"Evict.Reason"}},
		"one never known":   {record: `{}`, stated: []string{"Later.Field"}, want: []string{"Later.Field"}},
		"an ordinary field": {record: `{"reason":"gone","parts":[{"size":3}]}`, refused: "Part.Size"},
		"one only stated":   {record: `{}`, stated: []string{"Part.Size"}, refused: "Part.Size"},
	} {
		got, err := stampTable.Stamp("evict", []byte(c.record), c.stated, true)
		switch {
		case c.refused != "" && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("it carries %q —", c.refused))):
			t.Errorf("%s: answered %q (%v), want a refusal naming %s alone", name, got, err, c.refused)
		case c.refused == "" && (err != nil || !slices.Equal(got, c.want)):
			t.Errorf("%s: the record names %q (%v), want %q", name, got, err, c.want)
		}
	}
}
