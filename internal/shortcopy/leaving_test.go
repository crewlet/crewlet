package shortcopy

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/brokerleave/brokerleavetest"
)

// A MEMBER WHOSE LIST OF STREAMS STOPPED STAYS WHILE IT CAN'T BE TOLD WHETHER ANOTHER COPY IS WHOLE, and says
// that this is why, for however long it lasts; it goes once the copy was compared. A copy of a stream that is
// written all the time may be told at no look, and goes by the last one that could tell.
//
// Mutation: count a copy that couldn't be compared as whole, or as one that lacks messages; or leave out what an
// earlier look found.
func TestAMemberStaysWhileACopyCantBeCompared(t *testing.T) {
	t.Parallel()
	whole := func(member string) streamCopy { return held(member, 266, 1, 266) }
	short, behind := held("b", 197, 70, 266), held("b", 200, 1, 200)
	always := func(c streamCopy) func(time.Duration) streamCopy { return func(time.Duration) streamCopy { return c } }
	const uncompared = "too few copies of 1 stream are known to be whole, since they couldn't be compared"
	for name, tc := range map[string]struct {
		// b is that member's copy at each asking, before what the regular looks found of it, and goes how
		// long this member stays, for the reason why: negative is for good.
		b      func(after time.Duration) streamCopy
		before fullness
		goes   time.Duration
		why    string
	}{
		"it is whole": {b: always(whole("b"))},
		"it can't be told whether it is written, for a minute": {goes: time.Minute, why: uncompared,
			b: func(after time.Duration) streamCopy {
				if after < time.Minute {
					return untold(whole("b"))
				}
				return whole("b")
			}},
		"it can't be told whether it is written":                       {b: always(untold(whole("b"))), goes: -1, why: uncompared},
		"it is behind at every look":                                   {b: always(behind), goes: -1, why: uncompared},
		"it is behind at every look, and was whole at one before them": {b: always(behind), before: copyWhole},
		"it lacks messages":                                            {b: always(short), goes: -1, why: "1 stream would have too few whole copies left"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return whole("a") }, func(after time.Duration) map[string]report {
					return map[string]report{"b": {copies: copies(tc.b(after), false)}, "c": {copies: copies(whole("c"), false)}}
				}, "a")
				w.record.weighed(pair{"S", idOf("b")}, tc.before, lack{})
				var hub brokerleavetest.Hub
				members, voters := map[string]*brokerleave.Member{}, map[string]string{}
				for name, list := range map[string]brokerleave.List{"a": brokerleave.ListStopped, "b": brokerleave.ListLevel, "c": brokerleave.ListLevel} {
					m, err := brokerleave.Join(hub.Wire(name), name, string(idOf(name)), func() brokerleave.Own { return brokerleave.Own{Voters: 3, List: list} })
					if err != nil {
						t.Fatal(err)
					}
					members[name], voters[string(idOf(name))] = m, name
				}
				delete(voters, string(idOf("a")))
				began, stayed := time.Now(), time.Duration(-1)
				for stayed < 0 && time.Since(began) < time.Hour {
					streams, err := w.Held(t.Context(), nil, true)
					if err != nil || len(streams) != 1 {
						t.Fatalf("it holds %+v (%v), want the one stream", streams, err)
					}
					_, err = members["a"].Ask(t.Context(), brokerleave.Need{Broken: true, Voters: voters, Streams: streams})
					switch no, stays := errors.AsType[*brokerleave.NotSpared](err); {
					case err == nil:
						stayed = time.Since(began)
					case !stays:
						t.Fatal(err)
					case no.Why() != tc.why:
						t.Fatalf("it stays because %s, want %s", no.Why(), tc.why)
					}
					time.Sleep(5 * time.Second)
				}
				if tc.goes < 0 && stayed >= 0 || tc.goes >= 0 && (stayed < tc.goes || stayed > tc.goes+10*time.Second) {
					t.Errorf("it went after %s, want %s; negative is never", stayed, tc.goes)
				}
			})
		})
	}
}
