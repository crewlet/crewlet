package executor

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// lexTokens reads unit through a [rawTokens] in pieces of the sizes cut
// draws, returning every event it told and whether the unit ended inside a
// token.
func lexTokens(t *testing.T, unit string, cut func() int) ([]tokenEvent, bool) {
	t.Helper()
	var r rawTokens
	var events []tokenEvent
	for b := []byte(unit); len(b) > 0; {
		n := min(len(b), max(1, cut()))
		if err := r.read(b[:n], func(e tokenEvent) error { events = append(events, e); return nil }); err != nil {
			t.Fatal(err)
		}
		b = b[n:]
	}
	return events, r.torn()
}

// A UNIT'S TOKENS ARE READ AS A BOX'S COUNT READS THEM, HOWEVER IT IS CUT: a
// quote opens a token and closes it unless an odd run of backslashes escapes
// it; a run of a payload's alphabet reaches its least a head past its text's
// start and breaks at its first other byte, an escape's backslash included;
// a token is a payload only once closed whole; and a unit ending inside a
// token is torn. Every event is told at the same place, in the same order,
// read whole, a byte at a time, or in pieces of any size.
//
// Mutation: close a token at an escaped quote, tell a reach a byte off, miss
// a break at a backslash, or class a piece's bytes past a break, and a case
// goes red.
func TestAUnitsTokensAreReadAsABoxsCountReadsThemHoweverItIsCut(t *testing.T) {
	t.Parallel()
	payload := mediaPayload(100, mediaMinBytes+8)
	uri := "data:image/png;base64,"
	at := func(s string) int64 { return int64(len(s)) }
	for name, tc := range map[string]struct {
		unit string
		want []tokenEvent
		torn bool
	}{
		"an escaped quote, then a payload": {
			unit: `{"type\"":"` + payload + `"}`,
			want: []tokenEvent{
				{kind: tokenOpened, at: at(`{"`)},
				{kind: tokenBroke, at: at(`{"type`)},
				{kind: tokenClosed, at: at(`{"type\"`)},
				{kind: tokenOpened, at: at(`{"type\"":"`)},
				{kind: tokenReached, at: at(`{"type\"":"`) + mediaMinBytes},
				{kind: tokenClosed, at: at(`{"type\"":"` + payload), payload: true},
			},
		},
		"a data URI's payload": {
			unit: `"` + uri + payload + `"`,
			want: []tokenEvent{
				{kind: tokenOpened, at: 1},
				{kind: tokenReached, at: 1 + at(uri) + mediaMinBytes, head: len(uri)},
				{kind: tokenClosed, at: 1 + at(uri+payload), payload: true},
			},
		},
		"an escaped backslash breaks a run, and its quote closes": {
			unit: `"` + payload + `\\"`,
			want: []tokenEvent{
				{kind: tokenOpened, at: 1},
				{kind: tokenReached, at: 1 + mediaMinBytes},
				{kind: tokenBroke, at: 1 + at(payload)},
				{kind: tokenClosed, at: 3 + at(payload)},
			},
		},
		"a torn token": {
			unit: `"` + payload + `\"`,
			want: []tokenEvent{
				{kind: tokenOpened, at: 1},
				{kind: tokenReached, at: 1 + mediaMinBytes},
				{kind: tokenBroke, at: 1 + at(payload)},
			},
			torn: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(uint64(len(tc.unit)), 7))
			for cut, size := range map[string]func() int{
				"whole":            func() int { return len(tc.unit) },
				"a byte at a time": func() int { return 1 },
				"in random pieces": func() int { return rng.IntN(64 << 10) },
			} {
				got, torn := lexTokens(t, tc.unit, size)
				if !slices.Equal(got, tc.want) || torn != tc.torn {
					t.Errorf("read %s: told %+v, torn %t; want %+v, torn %t", cut, got, torn, tc.want, tc.torn)
				}
			}
		})
	}
}
