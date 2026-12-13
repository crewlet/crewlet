package types_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A TOLD CHANGE IS SAID AS CHANGES. A turn told changes too many to keep is
// recorded as a baseline and still told them, so the trail says how many it
// was told, and "for the first time" only of a record that told none.
//
// Mutation: decide the words on Baseline and the overflowing turn reads as a
// seat's first.
func TestAToldEventWithChangesIsNotAFirstTime(t *testing.T) {
	t.Parallel()
	overflow := types.AgentCapabilityTold{AgentHandle: "sre", Baseline: true, Changes: 30}
	if got := overflow.SummaryFor(""); strings.Contains(got, "first time") || !strings.Contains(got, "30 changes") {
		t.Errorf("a baseline that told 30 changes reads %q", got)
	}
	first := types.AgentCapabilityTold{AgentHandle: "sre", Baseline: true}
	if got := first.SummaryFor(""); !strings.Contains(got, "first time") {
		t.Errorf("a seat's first told record reads %q", got)
	}
}

// TWO TOLD POSITIONS ORDER ONLY ON ONE KNOWN STREAM: a stream remade from
// scratch counts from 1 again, so a position on another stream, or an unknown
// one, is unordered and never read as "after".
func TestToldPositionsOrderOnlyOnOneKnownStream(t *testing.T) {
	keyed := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	at := func(packed int64) types.ToldPosition {
		return types.ToldPosition{Stream: "access", Packed: packed, KeyedTo: keyed}
	}
	remade := at(9)
	remade.KeyedTo = keyed.Add(time.Hour)
	other := at(9)
	other.Stream = "worklet"
	for _, c := range []struct {
		name   string
		p, q   types.ToldPosition
		before bool
		err    error
	}{
		{"before", at(3), at(9), true, nil},
		{"at", at(9), at(9), false, nil},
		{"after", at(10), at(9), false, nil},
		{"a remade stream", at(3), remade, false, types.ErrUnordered},
		{"another stream", at(3), other, false, types.ErrUnordered},
		{"unknown note", types.ToldPosition{}, at(9), false, types.ErrUnordered},
		{"unknown change", at(3), types.ToldPosition{}, false, types.ErrUnordered},
		{"no stream identity", types.ToldPosition{Stream: "access", Packed: 3}, at(9), false, types.ErrUnordered},
		{"no place on the stream", at(0), at(9), false, types.ErrUnordered},
	} {
		before, err := c.p.Before(c.q)
		if before != c.before || !errors.Is(err, c.err) {
			t.Errorf("%s: Before = %v, %v; want %v, %v", c.name, before, err, c.before, c.err)
		}
	}
}
