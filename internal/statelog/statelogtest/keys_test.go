package statelogtest_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

type (
	keyedKind    string
	keyedOp      string
	keyedMood    string
	keyedSubject struct {
		Kind keyedKind `json:"k"`
	}
	keyedEnvelope struct {
		Op      keyedOp      `json:"op"`
		Subject keyedSubject `json:"subject"`
	}
	keyedRecord struct {
		keyedEnvelope
		For   *keyedFor         `json:"for,omitempty"`
		Extra map[string]string `json:"-"`
	}
	keyedFor struct {
		Seat   string    `json:"seat"`
		Mood   keyedMood `json:"mood"`
		Grants []string  `json:"grants,omitempty"`
		At     time.Time `json:"at"`
	}
	keyedPatch struct {
		Title string              `json:"title"`
		For   map[string]keyedFor `json:"for,omitempty"`
		Under []keyedPatch        `json:"under,omitempty"`
		Moods []keyedMood         `json:"moods,omitempty"`
	}
)

// keyedRoster is the keys of keyed's records that need no row.
var keyedRoster = []string{"kind page", "op patch",
	"statelogtest_test.keyedEnvelope.op", "statelogtest_test.keyedEnvelope.subject",
	"statelogtest_test.keyedFor.at", "statelogtest_test.keyedFor.mood", "statelogtest_test.keyedFor.seat",
	"statelogtest_test.keyedMood calm",
	"statelogtest_test.keyedPatch.for", "statelogtest_test.keyedPatch.moods", "statelogtest_test.keyedPatch.title",
	"statelogtest_test.keyedPatch.under", "statelogtest_test.keyedRecord.for",
	"statelogtest_test.keyedSubject.k"}

// keyedValues is the constants each named string of keyed's records declares.
func keyedValues(ops, kinds, moods []string) func(reflect.Type) []string {
	return func(rt reflect.Type) []string {
		switch rt {
		case reflect.TypeFor[keyedOp]():
			return ops
		case reflect.TypeFor[keyedKind]():
			return kinds
		case reflect.TypeFor[keyedMood]():
			return moods
		}
		return nil
	}
}

// keyed is a domain whose records hold one type in two places, the table given
// a row at each for the field it gained.
func keyed() statelogtest.Candidate {
	return statelogtest.Candidate{
		Domain: tabled{fields: statelog.RecordFields{
			{Name: "Record.For.Grants", Path: []string{"for", "grants"}},
			{Name: "Patch.For.Grants", Op: "patch", Path: []string{"mutation", "for", "*", "grants"}},
			{Name: "Op begin", Path: []string{"op"}, Equals: "begin"},
			{Name: "Kind file", Path: []string{"subject", "k"}, Equals: "file"},
			{Name: "For.Mood glad", Path: []string{"for", "mood"}, Equals: "glad"},
			{Name: "Patch.For.Mood glad", Op: "patch", Path: []string{"mutation", "for", "*", "mood"}, Equals: "glad"},
			{Name: "Patch.Moods glad", Path: []string{"mutation", "moods"}, Equals: "glad"},
		}},
		Record: keyedRecord{},
		Payload: func(kind, op string) (any, error) {
			switch {
			case kind == "page" && op == "patch":
				return keyedPatch{}, nil
			case op == "begin":
				return nil, nil
			}
			return nil, errors.New("no such record")
		},
	}
}

// A KEY WITH NO ROW IS NAMED WHEREVER IT STANDS, since the stamping cases walk
// the table and pass over what it lacks: an older build applies that record
// without the field, and no other case sees it.
//
// Mutations: judge a key by its type alone, so a row at one path covers two;
// ignore the op a row is narrowed to; skip an embedded struct's keys, or those
// beneath a map or a list; ask for no value but the op's and the kind's; let a
// key's own row, or a value's at another path, answer for a value; pass a value's
// row at a key whose type has no such constant.
func TestTheSuiteNamesAKeyWithNoRow(t *testing.T) {
	t.Parallel()
	ops, kinds, moods := []string{"begin", "patch"}, []string{"file", "page"}, []string{"calm", "glad"}
	if errs := statelogtest.Keys(keyed(), keyedValues(ops, kinds, moods), keyedRoster); len(errs) != 0 {
		t.Fatalf("a domain with a row or a line for every key is refused: %v", errs)
	}
	row := func(at int, change func(*statelog.VersionedField)) func(*statelogtest.Candidate) {
		return func(c *statelogtest.Candidate) {
			fields := c.Domain.RecordFields()
			change(&fields[at])
			c.Domain = tabled{fields: fields}
		}
	}
	for name, tc := range map[string]struct {
		mutate            func(*statelogtest.Candidate)
		ops, kinds, moods []string
		roster            []string
		names             []string
	}{
		"no row at one of the two places": {
			mutate: row(1, func(f *statelog.VersionedField) { f.Path = []string{"mutation", "grants"} }),
			names:  []string{"keyedFor.grants", "mutation.for.*.grants"},
		},
		"a row narrowed to another op": {
			mutate: row(1, func(f *statelog.VersionedField) { f.Op = "begin" }),
			names:  []string{"keyedFor.grants", "mutation.for.*.grants"},
		},
		"a row retired while a record holds it": {
			mutate: row(0, func(f *statelog.VersionedField) { *f = statelog.VersionedField{Name: f.Name, Retired: true} }),
			names:  []string{"keyedFor.grants", "at for.grants"},
		},
		"an op with neither":  {ops: []string{"begin", "drop", "patch"}, names: []string{`"op drop"`, `op "drop"`}},
		"a kind with neither": {kinds: []string{"file", "page", "tag"}, names: []string{`"kind tag"`}},
		"a value with neither": {
			moods: []string{"calm", "glad", "sad"},
			names: []string{`"statelogtest_test.keyedMood sad"`, "at for.mood", "add that line to " + statelogtest.KeyRoster},
		},
		"no row for a value at one of its places": {
			mutate: row(5, func(f *statelog.VersionedField) { f.Op = "begin" }),
			names:  []string{"keyedMood glad", "mutation.for.*.mood"},
		},
		"no row for a value in a list": {
			mutate: row(6, func(f *statelog.VersionedField) { f.Equals = "" }),
			names:  []string{"keyedMood glad", "mutation.moods"},
		},
		"a row for a value no type declares": {
			mutate: row(4, func(f *statelog.VersionedField) { f.Path = []string{"for", "seat"} }),
			names:  []string{"For.Mood glad", "at for.seat", "keyedMood glad"},
		},
		"a line for a value no type declares": {
			moods: []string{"glad"}, names: []string{"keyedMood calm", "no record"},
		},
		"a key of the envelope's off the list": {
			roster: without(keyedRoster, "statelogtest_test.keyedEnvelope.op"), names: []string{"keyedEnvelope.op"},
		},
		"a key of the list's own type off the list": {
			roster: without(keyedRoster, "statelogtest_test.keyedPatch.under"), names: []string{"keyedPatch.under"},
		},
		"a line for a key no record holds": {
			roster: append(slices.Clone(keyedRoster), "statelogtest_test.keyedZone.gone"),
			names:  []string{"keyedZone.gone", "no record"},
		},
		"a line for a key with a row wherever it stands": {
			roster: slices.Sorted(slices.Values(append(slices.Clone(keyedRoster), "statelogtest_test.keyedFor.grants"))),
			names:  []string{"keyedFor.grants", "take the line out"},
		},
		"a line twice": {
			roster: slices.Sorted(slices.Values(append(slices.Clone(keyedRoster), "op patch"))),
			names:  []string{"not sorted, each line once"},
		},
		"no record stated": {
			mutate: func(c *statelogtest.Candidate) { c.Record = nil }, names: []string{"states no Record"},
		},
	} {
		c := keyed()
		if tc.mutate != nil {
			tc.mutate(&c)
		}
		if tc.ops == nil {
			tc.ops = ops
		}
		if tc.kinds == nil {
			tc.kinds = kinds
		}
		if tc.moods == nil {
			tc.moods = moods
		}
		if tc.roster == nil {
			tc.roster = keyedRoster
		}
		said := errors.Join(statelogtest.Keys(c, keyedValues(tc.ops, tc.kinds, tc.moods), tc.roster)...)
		if said == nil {
			t.Errorf("%s: the suite passes it", name)
			continue
		}
		for _, want := range tc.names {
			if !strings.Contains(said.Error(), want) {
				t.Errorf("%s: the suite says %q, want it to name %s", name, said, want)
			}
		}
	}
}

// without is roster with one line taken out.
func without(roster []string, line string) []string {
	return slices.DeleteFunc(slices.Clone(roster), func(l string) bool { return l == line })
}
