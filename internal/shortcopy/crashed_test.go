package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// aLook is one look at c's copy, at so long after the first.
type aLook struct {
	at   time.Duration
	c    streamCopy
	want fullness
}

// A COPY THAT CAME BACK AFTER A CRASH IS WHOLE ONCE IT STAYS WHOLE: by two looks half a minute apart,
// with none between them that found it short, were it for a moment. A look that can't tell is neither.
// After a clean stop one look does, as ever.
//
// Mutation: believe the first look; take one that can't tell for a short one, or for a whole one; go on
// counting through a look that found it short; or never believe a copy of a member that crashed.
func TestACopyIsWholeAfterACrashOnceItStaysWhole(t *testing.T) {
	t.Parallel()
	whole, short, untell := held("c", 990, 1, 1000), held("c", 980, 11, 1000), held("c", 950, 1, 950)
	for name, tc := range map[string]struct {
		clean bool
		looks []aLook
	}{
		"after a clean stop": {clean: true, looks: []aLook{{0, whole, copyWhole}}},
		"after a crash": {looks: []aLook{{0, whole, copyUnseen}, {5 * time.Second, whole, copyUnseen},
			{staysFor - time.Second, whole, copyUnseen}, {staysFor, whole, copyWhole}, {staysFor + time.Second, untell, copyWhole}}},
		"short in between": {looks: []aLook{{0, whole, copyUnseen}, {10 * time.Second, short, copyLacking}, {20 * time.Second, whole, copyLacking},
			{staysFor + 5*time.Second, whole, copyLacking}, {20*time.Second + staysFor, whole, copyWhole}}},
		"not told in between": {looks: []aLook{{0, whole, copyUnseen}, {10 * time.Second, untell, copyUnseen}, {staysFor, whole, copyWhole}}},
		"never told":          {looks: []aLook{{0, untell, copyUnseen}, {staysFor, untell, copyUnseen}, {2 * staysFor, whole, copyUnseen}}},
		"whole for as long as that, and told at the end": {looks: []aLook{{0, whole, copyUnseen}, {staysFor, untell, copyUnseen}, {2 * staysFor, whole, copyWhole}}},
		"short, then further than this one's, which shows nothing": {looks: []aLook{{0, short, copyLacking}, {10 * time.Second, held("c", 990, 1, 1010), copyLacking},
			{10*time.Second + staysFor, whole, copyLacking}, {10*time.Second + 2*staysFor, whole, copyWhole}}},
	} {
		r, began := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: !tc.clean}
		mine := held("a", 990, 1, 1000)
		for _, l := range tc.looks {
			now := began.Add(l.at)
			r.before = copies(mine, false)
			r.hears(idOf("c"), "C1", copies(l.c, false), now)
			r.look(copies(mine, false), copies(l.c, false), now)
			if got := r.full["S"][idOf("c")]; got != l.want {
				t.Errorf("%s: after %v it is %q, want %q", name, l.at, got, l.want)
			}
		}
	}
}

// WHAT WAS SEEN OF A COPY BEFORE ITS MEMBER CRASHED SAYS NOTHING OF THE ONE THAT CAME BACK, unless it was
// short. After a clean stop it stands, as it does while the member only falls silent.
//
// Mutation: forget nothing as another server answers; forget it after a clean stop too; or forget that it
// lacked messages.
func TestWhatWasSeenBeforeACrashIsForgotten(t *testing.T) {
	t.Parallel()
	untell := copies(held("c", 950, 1, 950), false)
	for name, tc := range map[string]struct {
		was     fullness
		server  string
		crashed bool
		want    fullness
	}{
		"whole, after a crash":             {copyWhole, "C2", true, copyUnseen},
		"whole, after a clean stop":        {copyWhole, "C2", false, copyWhole},
		"whole, the same server":           {copyWhole, "C1", true, copyWhole},
		"short, after a crash":             {copyLacking, "C2", true, copyLacking},
		"no longer written, after a crash": {copyStopped, "C2", true, copyUnseen},
	} {
		r, now := recordOf("a"), time.Now()
		mine := copies(held("a", 990, 1, 1000), false)
		r.hears(idOf("c"), "C1", untell, now)
		r.weighed(pair{"S", idOf("c")}, tc.was, lack{})
		r.runs[idOf("c")] = run{crashed: tc.crashed}
		later := now.Add(time.Second)
		r.hears(idOf("c"), tc.server, untell, later)
		r.look(mine, untell, later)
		if got := r.full["S"][idOf("c")]; got != tc.want {
			t.Errorf("%s: it is %q, want %q", name, got, tc.want)
		}
	}
}

// EACH CRASH BEGINS THE HALF MINUTE ANEW: the look before it was at a copy that the next start may cut.
//
// Mutation: keep what was proven so far as another server answers.
func TestAProofBeginsAnewWithEachCrash(t *testing.T) {
	t.Parallel()
	r, began := recordOf("a"), time.Now()
	r.runs[idOf("c")] = run{crashed: true}
	mine, theirs := copies(held("a", 990, 1, 1000), false), copies(held("c", 990, 1, 1000), false)
	for _, l := range []struct {
		at     time.Duration
		server string
		want   fullness
	}{{0, "C1", copyUnseen}, {10 * time.Second, "C2", copyUnseen}, {staysFor, "C2", copyUnseen}, {10*time.Second + staysFor, "C2", copyWhole}} {
		now := began.Add(l.at)
		r.hears(idOf("c"), l.server, theirs, now)
		r.look(mine, theirs, now)
		if got := r.full["S"][idOf("c")]; got != l.want {
			t.Errorf("after %v it is %q, want %q", l.at, got, l.want)
		}
	}
}

// A START ENDS THE LOOKS THAT GO ON, and the wait for the next ones: the first half of one is of what was there
// before. That goes for the looks at the member's copies, and for those at others' beside its own.
//
// Mutation: keep either as another server answers, of the member's copies or beside them.
func TestALookBeginsAnewWithEachStart(t *testing.T) {
	t.Parallel()
	r, now := recordOf("a"), time.Now()
	r.hears(idOf("c"), "C1", nil, now)
	theirs, beside, others := versus{pair{"S", idOf("c")}, idOf("a")}, versus{pair{"S", idOf("a")}, idOf("c")}, versus{pair{"S", idOf("b")}, idOf("a")}
	for _, of := range []versus{theirs, beside, others} {
		r.closer[of], r.rest[of] = closeLook{began: now, latest: now}, now.Add(lookEvery)
	}
	r.hears(idOf("c"), "C2", nil, now.Add(time.Second))
	for _, of := range []versus{theirs, beside, others} {
		_, goesOn := r.closer[of]
		if _, waits := r.rest[of]; goesOn != (of == others) || waits != (of == others) {
			t.Errorf("of %v, once c has started: the look goes on: %t, the next one waits: %t; want both only for b's", of, goesOn, waits)
		}
	}
}

// AND SO DOES EACH STREAM: one made anew under the name of another has nothing of that one's looks, nor has one
// that was gone meanwhile. But a copy refilled here leaves for that long, and the others' looks stand.
//
// Mutation: keep the looks of a stream that is gone or made anew; or drop them while a copy here is refilled.
func TestAProofGoesWithItsStream(t *testing.T) {
	t.Parallel()
	of := func(member, group string) map[string]streamCopy {
		return copies(with(held(member, 990, 1, 1000), func(c *streamCopy) { c.group = group }), false)
	}
	for name, tc := range map[string]struct {
		meanwhile func(r *record) map[string]streamCopy
		later     string
		want      fullness
	}{
		"nothing happens": {func(*record) map[string]streamCopy { return of("a", "g") }, "g", copyWhole},
		"it is removed":   {func(*record) map[string]streamCopy { return nil }, "g", copyUnseen},
		"it is made anew": {func(*record) map[string]streamCopy { return of("a", "g2") }, "g2", copyUnseen},
		"this member's copy is refilled": {func(r *record) map[string]streamCopy {
			r.filling["S"] = Short{Stream: "S", member: idOf("b")}
			return nil
		}, "g", copyWhole},
	} {
		r, began := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: true}
		looks := func(after time.Duration, own map[string]streamCopy, group string) {
			now := began.Add(after)
			r.hears(idOf("b"), "B1", of("b", group), now)
			r.look(own, of("b", group), now)
			r.hears(idOf("c"), "C1", of("c", group), now)
			r.look(own, of("c", group), now)
		}
		looks(0, of("a", "g"), "g")
		looks(10*time.Second, tc.meanwhile(r), tc.later)
		clear(r.filling)
		looks(staysFor, of("a", tc.later), tc.later)
		if got := r.full["S"][idOf("c")]; got != tc.want {
			t.Errorf("%s: it is %q, want %q", name, got, tc.want)
		}
	}
}

// NOR IS A COPY WHOLE BY THE ONE LOOK that is taken again as this member's own turns out to be short.
//
// Mutation: believe that look.
func TestALookTakenAgainProvesNoMore(t *testing.T) {
	t.Parallel()
	for crashed, want := range map[bool]fullness{true: copyUnseen, false: copyWhole} {
		r, now := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: crashed}
		for _, member := range []string{"b", "c"} {
			r.hears(idOf(member), member+"1", copies(held(member, 990, 1, 1000), false), now)
		}
		r.full["S"] = map[peerID]fullness{}
		r.differs[pair{"S", idOf("b")}] = difference{since: now, last: now, missing: 10}
		r.weighAnew("S")
		if got := r.full["S"][idOf("c")]; got != want {
			t.Errorf("crashed %t: it is %q, want %q", crashed, got, want)
		}
	}
}

// A COPY THAT LACKS ONLY WHAT WAS WRITTEN SINCE IT WAS ASKED IS WHOLE. Where messages are always written few
// answers end at the same one, and it would seldom be seen whole. Not one that didn't even go as far as this
// member's did then, which may be a long way behind, nor one with gaps, which may be as many losses.
//
// Mutation: judge by the later counts alone; let it have gaps, or begin later than this one; or don't look
// how far it goes.
func TestACopyThatLacksOnlyWhatWasWrittenSinceIsWhole(t *testing.T) {
	t.Parallel()
	before, now := held("a", 1000, 1, 1000), held("a", 1020, 1, 1020)
	overwrote := held("a", 1015, 1, 1020)
	for name, tc := range map[string]struct {
		c, mine, before streamCopy
		want            verdict
	}{
		"written since":                       {held("c", 1012, 1, 1012), now, before, verdict{compared: true}},
		"nothing written since":               {held("c", 1000, 1, 1000), before, before, verdict{compared: true}},
		"written since, and one is missing":   {held("c", 1011, 2, 1012), now, before, verdict{compared: true, missing: 1}},
		"written since, over others":          {held("c", 1012, 1, 1012), overwrote, before, verdict{compared: true}},
		"the oldest were dropped since":       {held("c", 1012, 1, 1012), held("a", 1015, 6, 1020), before, verdict{compared: true}},
		"as many gaps as this one":            {held("c", 1007, 1, 1012), overwrote, before, verdict{compared: true, open: true}},
		"it begins later, by as many":         {held("c", 1007, 6, 1012), overwrote, before, verdict{compared: true, open: true}},
		"not as far as when it was asked":     {held("c", 900, 1, 900), now, before, verdict{compared: true, open: true}},
		"nobody looked before":                {held("c", 1012, 1, 1012), now, streamCopy{}, verdict{compared: true, open: true}},
		"the stream was made anew since":      {held("c", 1012, 1, 1012), now, with(before, func(c *streamCopy) { c.group = "S-R3F-old" }), verdict{compared: true, open: true}},
		"it may no longer be written":         {untold(held("c", 1012, 1, 1012)), now, before, verdict{compared: true, unsure: true}},
		"it is no longer written":             {stopped(held("c", 1012, 1, 1012)), now, before, verdict{}},
		"further than this one, and fuller":   {held("c", 1025, 1, 1025), now, before, verdict{compared: true}},
		"further than this one, and one less": {held("c", 1019, 7, 1025), now, before, verdict{compared: true, open: true}},
	} {
		if got := beside(tc.c, tc.mine, tc.before); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// WHO WANTS TO STOP THIS MEMBER IS TOLD WHICH COPIES CAN'T BE TOLD OF YET, for how long their members have
// been up, and half a minute later that they are whole. That ends after two minutes, whatever the looks could
// tell: then such a copy is one that can't be compared, as any other. One that is seen short is that at once.
//
// Mutation: take a copy for whole at the first asking; wait for one for ever; wait for one that is short,
// or for a member whose streams are off; or say how long it has been up by another clock.
func TestWhoCrashedIsWaitedForUntilItsCopyStaysWhole(t *testing.T) {
	t.Parallel()
	whole, untell := held("c", 260, 1, 266), held("c", 200, 1, 200)
	said := func(c streamCopy) report { return report{copies: copies(c, false)} }
	settles := []Settling{{Member: "c", Up: 12 * time.Second, Starts: 1}}
	for name, tc := range map[string]struct {
		c      report
		silent bool
		run    run
		// asked is what each asking finds, by when it is.
		asked      []time.Duration
		settling   [][]Settling
		uncompared []bool
		lacks      bool
	}{
		"whole": {c: said(whole), run: run{crashed: true}, asked: []time.Duration{0, staysFor - time.Second, staysFor + time.Second},
			settling: [][]Settling{settles, {{Member: "c", Up: 12*time.Second + staysFor - time.Second, Starts: 1}}, nil}, uncompared: []bool{true, true, false}},
		"after a clean stop": {c: said(whole), asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}},
		"never told": {c: said(untell), run: run{crashed: true}, asked: []time.Duration{0, settledFor + time.Second},
			settling: [][]Settling{settles, nil}, uncompared: []bool{true, true}},
		"short":                 {c: said(held("c", 197, 70, 266)), run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}, lacks: true},
		"no longer written":     {c: said(stopped(whole)), run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}},
		"that gives no answer":  {c: said(whole), silent: true, run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{true}},
		"with its streams off":  {c: report{off: true}, run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{true}},
		"that crashed long ago": {c: said(whole), run: run{crashed: true, began: time.Unix(1, 0)}, asked: []time.Duration{0}, settling: [][]Settling{{{Member: "c", Starts: 1}}}, uncompared: []bool{true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				w := answering(t, func(time.Duration) streamCopy { return held("a", 260, 1, 266) }, func(time.Duration) map[string]report {
					if tc.silent {
						return map[string]report{"b": said(held("b", 260, 1, 266))}
					}
					return map[string]report{"b": said(held("b", 260, 1, 266)), "c": tc.c}
				})
				if tc.run.began.IsZero() {
					tc.run.began = began.Add(-12 * time.Second)
				}
				w.record.runs[idOf("c")], w.record.said[idOf("c")] = tc.run, report{server: "before", at: began, came: began.Add(-settledFor)}
				for i, at := range tc.asked {
					time.Sleep(at - time.Since(began))
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					for j := range got.Settling {
						if until := got.Settling[j].Until; !until.Equal(began.Add(settledFor)) {
							t.Errorf("it is waited for until %v at the latest, want %v after it was heard first", until.Sub(began), settledFor)
						}
						got.Settling[j].Up, got.Settling[j].Until = got.Settling[j].Up.Truncate(time.Second), time.Time{}
					}
					if !slices.Equal(got.Settling, tc.settling[i]) || slices.Equal(got.Uncompared["S"], []string{"c"}) != tc.uncompared[i] ||
						slices.Equal(got.Lacking["S"], []string{"c"}) != tc.lacks {
						t.Errorf("after %v: %+v is waited for, %q can't be compared and %q lacks messages; want %+v, %t and %t", at,
							got.Settling, got.Uncompared["S"], got.Lacking["S"], tc.settling[i], tc.uncompared[i], tc.lacks)
					}
				}
			})
		})
	}
}

// WHAT AN ASKING FINDS IS A LOOK LIKE ANY OTHER, against this member's copy as it is read for just that: a copy
// it finds short isn't whole half a minute after the first look, and one that lacks only what was written
// since is. Nor is one that it finds short while this member's own isn't as far yet, which decides nothing else.
//
// Mutation: leave the short one out, or the one ahead of this member's; or hold the copy against this member's by
// their counts alone.
func TestAnAskingsLooksCountToo(t *testing.T) {
	t.Parallel()
	r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
	r.runs[c.member] = run{crashed: true}
	r.before = copies(held("a", 266, 1, 266), false)
	mine, whole := copies(held("a", 290, 1, 290), false), held("c", 278, 1, 278)
	for _, l := range []struct {
		at   time.Duration
		c    streamCopy
		want bool
	}{{0, whole, false}, {10 * time.Second, held("c", 209, 70, 278), false}, {20 * time.Second, whole, false}, {staysFor, whole, false}, {20*time.Second + staysFor, whole, true},
		{60 * time.Second, held("c", 250, 71, 320), false}, {61 * time.Second, whole, false}} {
		now, asking := began.Add(l.at), comparison{found: map[pair]difference{}, seen: map[pair]bool{}, whole: map[pair]bool{}}
		r.hears(c.member, "C1", copies(l.c, false), now)
		r.lookAtOthers(&asking, mine, now, now)
		if asking.whole[c] != l.want {
			t.Errorf("after %v it is whole: %t, want %t", l.at, asking.whole[c], l.want)
		}
	}
}

// IT IS LOOKED AT EVERY FEW SECONDS UNTIL THEN, or half a minute would be the wait for the next regular look.
//
// Mutation: look at it once a minute; or go on once it is known, or for a member that stopped cleanly; the same
// of this member's own; or look at a mailbox's that was found short no sooner, whose proof takes several looks.
func TestACopyIsLookedAtUntilItStaysWhole(t *testing.T) {
	t.Parallel()
	own, whole := copies(held("a", 266, 1, 266), false), copies(held("c", 266, 1, 266), false)
	for name, tc := range map[string]struct {
		crashed bool
		after   time.Duration
		want    bool
	}{
		"after a crash":                     {true, 5 * time.Second, true},
		"after a crash, once it is whole":   {true, staysFor, false},
		"after a clean stop, looked at too": {false, 5 * time.Second, false},
	} {
		r, now := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: tc.crashed}
		for _, at := range []time.Time{now, now.Add(tc.after)} {
			r.hears(idOf("c"), "C1", whole, at)
			r.look(own, whole, at)
		}
		if got := r.proving(idOf("c"), now.Add(tc.after)); got != tc.want {
			t.Errorf("%s: the next look comes at once: %t, want %t", name, got, tc.want)
		}
		r = recordOf("a")
		r.runs[r.self] = run{crashed: tc.crashed, began: now}
		two := map[string]streamCopy{"S": with(own["S"], func(c *streamCopy) { c.members = ids("a", "c") })}
		for _, at := range []time.Time{now, now.Add(tc.after)} {
			r.hears(idOf("c"), "C1", whole, at)
			r.look(two, whole, at)
		}
		if got := r.proving(idOf("c"), now.Add(tc.after)); got != tc.want {
			t.Errorf("this member's own, %s: the next look comes at once: %t, want %t", name, got, tc.want)
		}
	}
	r, now := recordOf("a"), time.Now()
	r.runs[idOf("c")] = run{crashed: true}
	mine, never := copies(held("a", 260, 1, 266), false), copies(held("c", 200, 1, 200), false)
	r.hears(idOf("c"), "C1", never, now)
	r.look(mine, never, now)
	if before, after := r.proving(idOf("c"), now.Add(settledFor-time.Second)), r.proving(idOf("c"), now.Add(settledFor)); !before || after {
		t.Errorf("where no look can tell, the next one comes at once within two minutes: %t, and after them: %t", before, after)
	}
	for _, mailbox := range []bool{true, false} {
		r = recordOf("a")
		r.groups["S"], r.own = ids("a", "b", "c"), copies(with(held("a", 990, 1, 1000), func(c *streamCopy) { c.dropsOnAcks = mailbox }), false)
		r.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 1})
		r.hears(idOf("c"), "C1", nil, now)
		if r.proving(idOf("c"), now.Add(2*lookEvery+time.Second)) {
			t.Errorf("one that has answered nothing for two minutes is asked all the same")
		}
		if got := r.proving(idOf("c"), now); got != mailbox {
			t.Errorf("found short, of a mailbox: %t: the next look comes at once: %t", mailbox, got)
		}
	}
}

// THIS MEMBER'S OWN COPY, short before it crashed, is whole once it stays whole too: until then the alarm stands.
//
// Mutation: let the first look that finds it whole end the alarm.
func TestAShortCopyIsReportedAfterACrashUntilItStaysWhole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		crashed bool
		after   time.Duration
		want    int
	}{
		"after a crash":                     {true, staysFor - time.Second, 1},
		"after a crash, and it stays whole": {true, staysFor, 0},
		"after a clean stop":                {false, 0, 0},
	} {
		r, now := recordOf("a"), time.Now()
		r.runs[r.self] = run{crashed: tc.crashed}
		r.recall(map[string]known{"S": {Stream: "S", Member: idOf("b"), Missing: 12, Since: now.Add(-time.Hour)}}, nil)
		mine, theirs := copies(held("a", 266, 1, 266), false), copies(held("b", 266, 1, 266), false)
		for _, at := range []time.Time{now, now.Add(tc.after)} {
			r.before = mine
			r.hears(idOf("b"), "B1", theirs, at)
			r.look(mine, theirs, at)
		}
		if got := r.short(now.Add(tc.after)); len(got) != tc.want {
			t.Errorf("%s: %+v is reported, want %d", name, got, tc.want)
		}
	}
}

// A MEMBER SAYS HOW ITS STORE'S LAST RUN ENDED, and one that doesn't is taken for one that crashed. How long
// it has been up goes by its own clock, which may be far from this one's.
//
// Mutation: take one that says nothing for one that stopped cleanly; read its start by this member's clock; or leave out which
// run that was.
func TestAMembersAnswerTellsHowItsLastRunEnded(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	told, now := began.Add(12*time.Second), began.Add(-3*time.Hour)
	for name, tc := range map[string]struct {
		clean, says bool
		want        run
	}{
		"a clean stop":  {clean: true, says: true, want: run{process: "b:1", server: "b1", after: "b0", differs: "S T", began: now.Add(-12 * time.Second)}},
		"a crash":       {says: true, want: run{process: "b:1", server: "b1", after: "b0", differs: "S T", crashed: true, began: now.Add(-12 * time.Second)}},
		"it says none":  {want: run{process: "b:1", server: "b1", crashed: true}},
		"started later": {clean: true, says: true, want: run{process: "b:1", server: "b1", after: "b0", differs: "S T"}},
	} {
		metadata, at := RunBy("b:1"), began
		if name == "started later" {
			at = told.Add(time.Second)
		}
		if tc.says {
			Begun(metadata, t.TempDir(), Ended{Clean: tc.clean, Run: "b0", Differed: "S T"}, at)
		}
		if got := runOf("b1", metadata, told, now); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// THIS MEMBER GOES BY WHAT ITS OWN SERVER SAYS OF ITSELF TOO, the only one it never hears an answer from.
//
// Mutation: don't read it.
func TestAMemberKnowsHowItsOwnLastRunEnded(t *testing.T) {
	t.Parallel()
	for _, clean := range []bool{true, false} {
		metadata := RunBy("a:1")
		Begun(metadata, t.TempDir(), Ended{Clean: clean}, time.Now())
		ns, err := server.NewServer(&server.Options{ServerName: "a", DontListen: true, NoLog: true, NoSigs: true, Metadata: metadata})
		if err != nil {
			t.Fatal(err)
		}
		ns.Start()
		t.Cleanup(ns.WaitForShutdown)
		t.Cleanup(ns.Shutdown)
		var conns [2]*nats.Conn
		for i := range conns {
			if conns[i], err = nats.Connect("", nats.InProcessServer(ns)); err != nil {
				t.Fatal(err)
			}
		}
		w, err := Start(t.Context(), ns, t.TempDir(), writesAll, conns[0], conns[1])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(w.Close)
		w.mu.Lock()
		got := w.record.runs[idOf("a")]
		w.mu.Unlock()
		if got.crashed == clean || got.process != "a:1" {
			t.Errorf("after a clean stop: %t; the member takes itself for %+v", clean, got)
		}
	}
}

// A START KNOWS WHETHER THE LAST RUN ENDED WITH A CLEAN STOP, by the list that one left, and only the start right
// after it: the list is gone then. A store with no stream has nothing that a crash could have cost. What
// a server could no longer write, its stop didn't write either, and what a crash before it may cost still, it
// didn't end.
//
// Mutation: go by the list's streams, of which a clean stop may leave none; take a new store for a crashed
// one; or a stop that left a copy unwritten, unproven or unlisted for a clean one.
func TestAStartKnowsWhetherTheLastRunEndedCleanly(t *testing.T) {
	t.Parallel()
	refused := func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("nobody there") }
	list := func(settled bool, copies map[string]stoppedCopy) *stopList {
		return &stopList{Settled: settled, Copies: copies}
	}
	for name, tc := range map[string]struct {
		list    *stopList
		streams bool
		want    bool
	}{
		"a new store":  {want: true},
		"a crash":      {streams: true},
		"a clean stop": {streams: true, list: list(true, map[string]stoppedCopy{"S": {}}), want: true},
		"a clean stop with none of several copies":  {streams: true, list: list(true, nil), want: true},
		"a clean stop with one that wasn't written": {streams: true, list: list(true, map[string]stoppedCopy{"S": {Unwritten: true}})},
		"a clean stop with one that wasn't proven":  {streams: true, list: list(true, map[string]stoppedCopy{"S": {}, "T": {Unproven: true}})},
		"a clean stop that didn't list them all":    {streams: true, list: list(false, map[string]stoppedCopy{"S": {}})},
	} {
		storeDir := t.TempDir()
		if tc.streams {
			if err := os.MkdirAll(streamDir(storeDir, "S"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if tc.list != nil {
			if err := writeState(storeDir, listFile, tc.list); err != nil {
				t.Fatal(err)
			}
		}
		if got := BeforeStart(t.Context(), storeDir, "a", refused).Clean; got != tc.want {
			t.Errorf("%s: it ended cleanly: %t, want %t", name, got, tc.want)
		}
		if tc.streams && BeforeStart(t.Context(), storeDir, "a", refused).Clean {
			t.Errorf("%s: the start after the next one takes that list for its own", name)
		}
	}
}

// A LIST THAT CAN'T BE READ IS NO CLEAN STOP'S, and it goes all the same: once it can be read again a later start, after
// a crash, would take it for its own.
//
// Mutation: leave it.
func TestAListThatCannotBeReadIsGoneToo(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	unreadable := filepath.Join(storeDir, listFile)
	for _, dir := range []string{streamDir(storeDir, "S"), unreadable} { // A directory in its place, which nothing reads.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("nobody there") }
	if BeforeStart(t.Context(), storeDir, "a", refused).Clean {
		t.Error("a run that left a list nobody can read ended cleanly")
	}
	if _, err := os.Stat(unreadable); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("that list is still there: %v", err)
	}
}

// A CLEAN STOP ENDS A CRASH ONLY FOR A COPY THAT WAS SHOWN TO BE WHOLE SINCE, by two looks half a minute apart
// beside each other member's, and none between that found it short: a stop mends nothing, and a short copy of a
// mailbox in use looks whole now and then. How long its broker has run by then says nothing of that.
//
// ONE THAT IS KNOWN TO BE SHORT IS THAT AFTER A CLEAN STOP TOO, or a member that has just started would judge it as any
// other, by single looks.
//
// Mutation: go by the time that the server is up; by one look, or by one other member's copy; end no proof as a
// look finds the copy short, or as it is known to be; take no copy listed for none held; or ask for a proof
// after a clean stop too, or of the only copy there is.
func TestACleanStopEndsACrashOnlyForACopyShownWhole(t *testing.T) {
	t.Parallel()
	const whole, short, untell = 990, 980, 0
	type look struct {
		at   time.Duration
		mine uint64 // Beside another's 990 letters.
		by   string
	}
	twice := []look{{0, whole, "bc"}, {staysFor, whole, "bc"}}
	for name, tc := range map[string]struct {
		looks             []look
		clean, alone      bool
		unlisted, alarmed bool
		want              bool
	}{
		"after a clean stop, at once":         {clean: true, want: true},
		"after a clean stop, short":           {clean: true, looks: slices.Repeat([]look{{time.Minute, short, "bc"}}, 7)},
		"after a clean stop, for a moment":    {clean: true, looks: []look{{0, short, "bc"}}, want: true},
		"at once":                             {},
		"whole at one look, a day ago":        {looks: []look{{-24 * time.Hour, whole, "bc"}}},
		"whole for less than half a minute":   {looks: []look{{0, whole, "bc"}, {staysFor - closeFor - time.Second, whole, "bc"}}},
		"whole for half a minute":             {looks: twice, want: true},
		"beside one other alone":              {looks: []look{{0, whole, "b"}, {staysFor, whole, "b"}}},
		"beside one after the other":          {looks: []look{{0, whole, "b"}, {time.Second, whole, "c"}, {staysFor, whole, "b"}, {staysFor + time.Second, whole, "c"}}, want: true},
		"short between, beside one":           {looks: []look{{0, whole, "bc"}, {staysFor, short, "c"}, {2 * staysFor, whole, "bc"}}},
		"short at first":                      {looks: []look{{0, short, "bc"}, {15 * time.Second, whole, "bc"}, {15*time.Second + staysFor, whole, "bc"}}, want: true},
		"short since, for a moment":           {looks: append(slices.Clone(twice), look{time.Minute, short, "b"}), want: true},
		"short since, for a minute":           {looks: append(slices.Clone(twice), slices.Repeat([]look{{time.Minute, short, "b"}}, 7)...)},
		"none could tell between":             {looks: []look{{0, whole, "bc"}, {10 * time.Second, untell, "bc"}, {staysFor, whole, "bc"}}, want: true},
		"none could tell":                     {looks: []look{{0, untell, "bc"}, {staysFor, untell, "bc"}}},
		"whole, and its alarm stands":         {looks: twice, alarmed: true},
		"whole, and another isn't listed":     {looks: twice, unlisted: true},
		"the only copy":                       {alone: true, want: true},
		"the only copy, another isn't listed": {alone: true, unlisted: true},
	} {
		storeDir, began := t.TempDir(), time.Now()
		for stream, there := range map[string]bool{"S": true, "T": tc.unlisted} {
			if !there {
				continue
			}
			if err := os.MkdirAll(filepath.Join(streamDir(storeDir, stream), blocksDir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		mail := func(member string, msgs uint64) streamCopy {
			return with(held(member, msgs, 1, 1000), func(c *streamCopy) {
				c.dropsOnAcks, c.leader, c.place = true, idOf("b"), place{1, 2000}
				c.least, c.most, c.ends = 2000, 2000, 1
			})
		}
		mine := mail("a", whole)
		if tc.alone {
			mine.members, mine.leader = ids("a"), idOf("a")
		}
		w := &Watch{ns: ownCopy{&mine}, storeDir: storeDir, record: startedRecord("a"), stopped: writesAll}
		r := w.record
		r.runs[r.self] = run{crashed: !tc.clean, began: began}
		for i, l := range tc.looks {
			if i > 0 && l == tc.looks[i-1] {
				began = began.Add(closeFor) // It goes on.
			}
			for _, member := range strings.Split(l.by, "") {
				own := mail("a", l.mine)
				if l.mine == untell {
					own = with(mail("a", 900), func(c *streamCopy) { c.last = 910 })
				}
				looksLong(r, own, mail(member, whole), began.Add(l.at))
			}
		}
		if tc.alarmed {
			r.known["S"] = known{Stream: "S", Member: idOf("b"), Missing: 10}
		}
		if err := w.LeaveList()(); err != nil {
			t.Fatal(err)
		}
		left, err := readList(storeDir)
		if got := endedCleanly(storeDir, left); err != nil || got != tc.want {
			t.Errorf("%s: the next start takes the stop for the end of it: %t (%v), want %t", name, got, err, tc.want)
		}
	}
}

// WHO CRASHES AGAIN AND AGAIN IS WAITED FOR ANEW EACH TIME, two minutes at most: every crash may have cost it
// something, however soon it comes after the last one. How many starts those were in a row is said, for whoever
// is told to wait each time.
//
// THAT IS FROM ONE START TO THE NEXT, by its server's own clock: a run is seen to last up to a minute less than it did, and
// one of ten minutes would be called one of many.
//
// Mutation: go on with the time of the start before; count one that comes ten minutes after the last, or after a clean
// stop; or none of them; or count by how long this member had heard the one before, or by its last answer.
func TestWhoKeepsCrashingIsWaitedForAnewEachTime(t *testing.T) {
	t.Parallel()
	mine, untell := copies(held("a", 990, 1, 1000), false), copies(held("c", 950, 1, 950), false)
	for name, tc := range map[string]struct {
		// runs is after how long each run before this one ended, by a crash, down how long it is gone after the last
		// of them, and clean the ones that began after a clean stop.
		runs   []time.Duration
		down   time.Duration
		clean  []int
		starts int
		// unheard is how long the first run had been up before this member heard of it, and mute that no answer
		// says since when its server is.
		unheard time.Duration
		mute    bool
	}{
		"its first start":                  {starts: 1},
		"the second within two minutes":    {runs: []time.Duration{time.Minute}, starts: 2},
		"five of 25 seconds":               {runs: slices.Repeat([]time.Duration{25 * time.Second}, 5), starts: 6},
		"every minute, for an hour":        {runs: slices.Repeat([]time.Duration{time.Minute}, 60), starts: 61},
		"down for an hour after two":       {runs: []time.Duration{time.Minute, time.Minute}, down: time.Hour, starts: 1},
		"down for less than nine minutes":  {runs: []time.Duration{time.Minute, time.Minute}, down: inARow - time.Minute - time.Second, starts: 3},
		"up for two minutes each time":     {runs: []time.Duration{settledFor, settledFor + time.Minute}, starts: 3},
		"up for less than ten minutes":     {runs: []time.Duration{inARow - relookEvery}, starts: 2},
		"one crash, and ten minutes up":    {runs: []time.Duration{inARow}, starts: 1},
		"up for ten minutes after two":     {runs: []time.Duration{time.Minute, time.Minute, inARow}, starts: 1},
		"a clean stop between":             {runs: []time.Duration{time.Minute, time.Minute, time.Minute}, clean: []int{1}, starts: 2},
		"the first crash after two stops":  {runs: []time.Duration{time.Minute, time.Minute}, clean: []int{0, 1}, starts: 1},
		"it kept crashing, for a day once": {runs: []time.Duration{time.Minute, 24 * time.Hour, time.Minute, time.Minute}, starts: 3},
		"this one has just started itself": {runs: []time.Duration{30 * time.Second}, unheard: 240 * time.Hour, starts: 1},
		"it doesn't say since when":        {runs: []time.Duration{time.Minute}, mute: true, starts: 2},
	} {
		r, now := recordOf("a"), time.Now()
		looks := func(server int, lasts time.Duration) {
			is := run{crashed: !slices.Contains(tc.clean, server), began: now}
			if server == 0 {
				is.began = now.Add(-tc.unheard)
			}
			if tc.mute {
				is.began = time.Time{}
			}
			r.runs[idOf("c")] = is
			for end := now.Add(lasts); now.Before(end); now = now.Add(relookEvery) { //fixedwait:stated the instants the test looks at
				r.hears(idOf("c"), strconv.Itoa(server), untell, now)
				r.look(mine, untell, now)
			}
		}
		for i, lasts := range tc.runs {
			looks(i, lasts)
		}
		now = now.Add(tc.down)
		looks(len(tc.runs), settledFor)
		if got := r.said[idOf("c")].starts; got != tc.starts {
			t.Errorf("%s: %d starts in a row, want %d", name, got, tc.starts)
		}
		if until, past := r.settling(idOf("c"), now.Add(-time.Second)), r.settling(idOf("c"), now); !until || past {
			t.Errorf("%s: it is waited for until two minutes after this start: %t, and past them: %t", name, until, past)
		}
	}
}

// A CLEAN STOP SAYS WHICH COPY ITS SERVER NO LONGER WROTE, so the next start knows that this one comes back
// as after a crash.
//
// Mutation: leave that out of the list.
func TestACleanStopSaysWhatWasNoLongerWritten(t *testing.T) {
	t.Parallel()
	for _, writes := range []bool{true, false} {
		mine, storeDir := held("a", 266, 1, 266), t.TempDir()
		if err := os.MkdirAll(filepath.Join(streamDir(storeDir, "S"), blocksDir), 0o700); err != nil {
			t.Fatal(err)
		}
		w := &Watch{ns: ownCopy{&mine}, storeDir: storeDir, record: recordOf("a"), stopped: func() ([]stoppedwrites.Stop, error) {
			if writes {
				return nil, nil
			}
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}, nil
		}}
		if err := w.LeaveList()(); err != nil {
			t.Fatal(err)
		}
		clean := BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("nobody there") }).Clean
		if clean != writes {
			t.Errorf("its copy was written: %t; the next start takes the stop for clean: %t", writes, clean)
		}
	}
}

// A MEMBER WHOSE SERVER STARTED ANEW IS LOOKED AT AS SOON AS IT SAYS SO, though its copies were compared a
// moment ago: they were the ones of the start before.
//
// Mutation: ask only about a member that hasn't been compared since everybody was asked last.
func TestAMemberThatStartedAnewIsAskedAtOnce(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{"B1": false, "B2": true} {
		w := &Watch{record: recordOf("a"), wake: make(chan struct{}, 1)}
		w.record.groups["S"] = ids("a", "b")
		w.record.heard[pair{"S", idOf("b")}] = true
		w.record.hears(idOf("b"), "B1", nil, time.Now())
		body, err := json.Marshal(map[string]any{"server": server.ServerInfo{Name: "b", ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		if w.announced(&nats.Msg{Data: body}); len(w.wake) == 1 != want {
			t.Errorf("server %s says it is there: everybody is asked: %t, want %t", id, !want, want)
		}
	}
}
