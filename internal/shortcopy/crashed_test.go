package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	mailbox := func(c streamCopy) streamCopy { c.dropsOnAcks = true; return c }
	acked := mailbox(held("c", 989, 2, 1000))
	for name, tc := range map[string]struct {
		clean   bool
		mailbox bool
		looks   []aLook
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
		"a mailbox's, for a moment short": {mailbox: true, looks: []aLook{{0, mailbox(whole), copyUnseen}, {10 * time.Second, acked, copyUnseen},
			{20 * time.Second, mailbox(whole), copyUnseen}, {staysFor, mailbox(whole), copyUnseen}, {20*time.Second + staysFor, mailbox(whole), copyWhole}}},
	} {
		r, began := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: !tc.clean}
		mine := held("a", 990, 1, 1000)
		mine.dropsOnAcks = tc.mailbox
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

// A LOOK THAT FINDS A COPY SHORT ENDS EVERY PROOF OF IT, whoever the others held it against: which copy is the
// fullest changes from look to look where mail is dropped as it is acknowledged, and one that lost some is it for
// a moment where it has dropped fewer. The fullest is held against itself, and whole where nothing says otherwise.
//
// Mutation: end only the proof against the member that this look held it against; count none against itself; or
// doubt a whole copy once it is the fullest, or none once another is fuller.
func TestAShortLookEndsEveryProofOfACopy(t *testing.T) {
	t.Parallel()
	mail := func(member string, msgs uint64) streamCopy {
		return with(held(member, msgs, 1, 1000), func(c *streamCopy) { c.dropsOnAcks = true })
	}
	type look struct {
		at               time.Duration
		mine, other, its uint64
	}
	for name, tc := range map[string]struct {
		looks []look
		want  fullness
	}{
		"held against itself, twice":           {[]look{{0, 980, 980, 990}, {staysFor, 980, 980, 990}}, copyWhole},
		"against itself, and short meanwhile":  {[]look{{0, 980, 980, 990}, {10 * time.Second, 990, 990, 980}, {staysFor, 980, 980, 990}}, copyUnseen},
		"against another, short beside this":   {[]look{{0, 980, 990, 990}, {10 * time.Second, 990, 980, 980}, {staysFor, 980, 990, 990}}, copyUnseen},
		"against another, and never short":     {[]look{{0, 980, 990, 990}, {staysFor, 980, 990, 990}}, copyWhole},
		"whole by both, against itself after":  {[]look{{0, 990, 990, 990}, {staysFor, 990, 990, 990}, {staysFor + time.Second, 980, 980, 990}}, copyWhole},
		"whole by this one, then by a fuller":  {[]look{{0, 990, 980, 990}, {staysFor, 990, 980, 990}, {staysFor + time.Second, 980, 995, 995}}, copyUnseen},
		"itself, short, and whole by this one": {[]look{{0, 980, 980, 990}, {10 * time.Second, 990, 990, 980}, {staysFor, 990, 990, 990}}, copyUnseen},
	} {
		r, began := recordOf("a"), time.Now()
		r.runs[idOf("c")] = run{crashed: true}
		for _, l := range tc.looks {
			now, mine := began.Add(l.at), copies(mail("a", l.mine), false)
			r.before = mine
			for member, msgs := range map[string]uint64{"b": l.other, "c": l.its} {
				r.hears(idOf(member), member+"1", copies(mail(member, msgs), false), now)
			}
			for _, member := range []string{"b", "c", "b", "c"} { // As they answer: whom this one is short of is known by the second.
				r.look(mine, r.said[idOf(member)].copies, now)
			}
		}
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
	settles := []Settling{{Member: "c", Up: 12 * time.Second}}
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
			settling: [][]Settling{settles, {{Member: "c", Up: 12*time.Second + staysFor - time.Second}}, nil}, uncompared: []bool{true, true, false}},
		"after a clean stop": {c: said(whole), asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}},
		"never told": {c: said(untell), run: run{crashed: true}, asked: []time.Duration{0, settledFor + time.Second},
			settling: [][]Settling{settles, nil}, uncompared: []bool{true, true}},
		"short":                 {c: said(held("c", 197, 70, 266)), run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}, lacks: true},
		"no longer written":     {c: said(stopped(whole)), run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{false}},
		"that gives no answer":  {c: said(whole), silent: true, run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{true}},
		"with its streams off":  {c: report{off: true}, run: run{crashed: true}, asked: []time.Duration{0}, settling: [][]Settling{nil}, uncompared: []bool{true}},
		"that crashed long ago": {c: said(whole), run: run{crashed: true, began: time.Unix(1, 0)}, asked: []time.Duration{0}, settling: [][]Settling{{{Member: "c"}}}, uncompared: []bool{true}},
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
				w.record.runs[idOf("c")], w.record.said[idOf("c")] = tc.run, report{server: "before", at: began, came: began.Add(-settledFor), first: began.Add(-settledFor)}
				for i, at := range tc.asked {
					time.Sleep(at - time.Since(began))
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					for j := range got.Settling {
						got.Settling[j].Up = got.Settling[j].Up.Truncate(time.Second)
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
// Mutation: look at it once a minute; or go on once it is known, or for a member that stopped cleanly.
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
		if got := r.unsettled(now.Add(tc.after)); got != tc.want {
			t.Errorf("%s: the next look comes at once: %t, want %t", name, got, tc.want)
		}
	}
	r, now := recordOf("a"), time.Now()
	r.runs[idOf("c")] = run{crashed: true}
	mine, never := copies(held("a", 260, 1, 266), false), copies(held("c", 200, 1, 200), false)
	r.hears(idOf("c"), "C1", never, now)
	r.look(mine, never, now)
	if before, after := r.unsettled(now.Add(settledFor-time.Second)), r.unsettled(now.Add(settledFor)); !before || after {
		t.Errorf("where no look can tell, the next one comes at once within two minutes: %t, and after them: %t", before, after)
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
// Mutation: take one that says nothing for one that stopped cleanly; or read its start by this member's clock.
func TestAMembersAnswerTellsHowItsLastRunEnded(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	told, now := began.Add(12*time.Second), began.Add(-3*time.Hour)
	for name, tc := range map[string]struct {
		clean, says bool
		want        run
	}{
		"a clean stop":  {clean: true, says: true, want: run{process: "b:1", began: now.Add(-12 * time.Second)}},
		"a crash":       {says: true, want: run{process: "b:1", crashed: true, began: now.Add(-12 * time.Second)}},
		"it says none":  {want: run{process: "b:1", crashed: true}},
		"started later": {clean: true, says: true, want: run{process: "b:1"}},
	} {
		metadata, at := RunBy("b:1"), began
		if name == "started later" {
			at = told.Add(time.Second)
		}
		if tc.says {
			Begun(metadata, tc.clean, at)
		}
		if got := runOf(metadata, told, now); got != tc.want {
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
		Begun(metadata, clean, time.Now())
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
// one; or a stop that left a copy unwritten, or unsettled, for a clean one.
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
		"a clean stop too soon after a crash":       {streams: true, list: list(false, map[string]stoppedCopy{"S": {}})},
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
		if got := BeforeStart(t.Context(), storeDir, "a", refused); got != tc.want {
			t.Errorf("%s: it ended cleanly: %t, want %t", name, got, tc.want)
		}
		if tc.streams && BeforeStart(t.Context(), storeDir, "a", refused) {
			t.Errorf("%s: the start after the next one takes that list for its own", name)
		}
	}
}

// A CLEAN STOP ENDS A CRASH ONLY ONCE NOTHING CUTS A COPY ANY MORE: each has had a leader for half a minute
// without a break, by when its server has played its log again. The next start plays that where it stops
// before, and shows the copy whole for as long. A server lists no copy at first.
//
// Mutation: go by the crash alone, or by the time alone that the server is up; count from the first leader
// through a time without one, or begin anew at each later one; take no copy listed for none held; or wait for
// a leader of the only copy there is.
func TestACleanStopSoonAfterACrashEndsNoCrash(t *testing.T) {
	t.Parallel()
	led, unled, none, alone := idOf("b"), peerID(""), peerID("nothing listed"), peerID("the only copy")
	type at struct {
		after  time.Duration
		leader peerID
	}
	for name, tc := range map[string]struct {
		clean bool
		looks []at
		want  bool
	}{
		"after a clean stop":                {clean: true, looks: []at{{0, led}}, want: true},
		"at once":                           {looks: []at{{0, led}}},
		"before half a minute is over":      {looks: []at{{0, led}, {staysFor - time.Second, led}}},
		"after half a minute":               {looks: []at{{0, led}, {staysFor, led}}, want: true},
		"no copy listed yet":                {looks: []at{{0, none}}},
		"no copy listed, up for long":       {looks: []at{{0, none}, {staysFor, none}}, want: true},
		"the only copy, up for long":        {looks: []at{{0, alone}, {staysFor, alone}}, want: true},
		"up for long, with a leader lately": {looks: []at{{0, unled}, {10 * staysFor, led}, {11*staysFor - time.Second, led}}},
		"up for long, with none":            {looks: []at{{0, unled}, {10 * staysFor, unled}}},
		"the leader was gone meanwhile":     {looks: []at{{0, led}, {10 * time.Second, unled}, {20 * time.Second, led}, {staysFor, led}}},
		"the leader is gone since":          {looks: []at{{0, led}, {staysFor, led}, {staysFor + time.Second, unled}}, want: true},
	} {
		synctest.Test(t, func(t *testing.T) {
			storeDir, began := t.TempDir(), time.Now()
			if err := os.MkdirAll(filepath.Join(streamDir(storeDir, "S"), blocksDir), 0o700); err != nil {
				t.Fatal(err)
			}
			w := &Watch{storeDir: storeDir, record: recordOf("a"), stopped: writesAll}
			w.record.runs[w.record.self] = run{crashed: !tc.clean, began: began}
			for _, l := range tc.looks {
				time.Sleep(l.after - time.Since(began))
				if w.ns = (ownCopy{}); l.leader != none {
					c := with(held("a", 266, 1, 266), func(c *streamCopy) { c.leader = l.leader })
					if l.leader == alone {
						c.leader, c.members = "", []peerID{idOf("a")}
					}
					w.ns = ownCopy{&c}
				}
				if _, err := w.ownCopies(); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.LeaveList()(); err != nil {
				t.Fatal(err)
			}
			left, err := readList(storeDir)
			if got := endedCleanly(storeDir, left); err != nil || got != tc.want {
				t.Errorf("%s: the next start takes the stop for the end of it: %t (%v), want %t", name, got, err, tc.want)
			}
		})
	}
}

// WHO CRASHES AGAIN AND AGAIN IS WAITED FOR ONCE, for two minutes in all, or nobody would be told of anything
// but to wait. One that stayed up for that long before it crashed is waited for anew, and what it was down for
// isn't time that it was waited for.
//
// Mutation: begin the time anew with each start, or never; or count the time that it was down, or up after a
// clean stop.
func TestWhoKeepsCrashingIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	mine, untell := copies(held("a", 990, 1, 1000), false), copies(held("c", 950, 1, 950), false)
	for name, tc := range map[string]struct {
		// crashes is after how long each run ends, down how long it is gone after the last of them, and waits
		// whether it is waited for a quarter of a minute into the run after that. clean has them begin after a
		// clean stop.
		crashes []time.Duration
		down    time.Duration
		clean   bool
		waits   bool
	}{
		"its first start":                  {waits: true},
		"the second within two minutes":    {crashes: []time.Duration{time.Minute}, waits: true},
		"every minute":                     {crashes: []time.Duration{time.Minute, time.Minute}},
		"every minute, for an hour":        {crashes: slices.Repeat([]time.Duration{time.Minute}, 60)},
		"every hundred seconds":            {crashes: slices.Repeat([]time.Duration{100 * time.Second}, 3)},
		"down for an hour after a minute":  {crashes: []time.Duration{time.Minute}, down: time.Hour, waits: true},
		"down for an hour after two":       {crashes: []time.Duration{time.Minute, time.Minute}, down: time.Hour},
		"the first crash after two stops":  {crashes: []time.Duration{time.Minute, time.Minute}, clean: true, waits: true},
		"once it was up for two minutes":   {crashes: []time.Duration{settledFor}, waits: true},
		"the same after it kept crashing":  {crashes: []time.Duration{time.Minute, time.Minute, settledFor}, waits: true},
		"it kept crashing, for a day once": {crashes: []time.Duration{time.Minute, 24 * time.Hour, time.Minute, time.Minute}},
	} {
		r, now := recordOf("a"), time.Now()
		looks := func(server int, lasts time.Duration) {
			for end := now.Add(lasts); now.Before(end); now = now.Add(relookEvery) { //fixedwait:stated the instants the test looks at
				r.hears(idOf("c"), strconv.Itoa(server), untell, now)
				r.look(mine, untell, now)
			}
		}
		r.runs[idOf("c")] = run{crashed: !tc.clean}
		for i, lasts := range tc.crashes {
			looks(i, lasts)
		}
		r.runs[idOf("c")], now = run{crashed: true}, now.Add(tc.down)
		looks(len(tc.crashes), 15*time.Second)
		if got := r.settling(idOf("c"), now); got != tc.waits {
			t.Errorf("%s: it is waited for: %t, want %t", name, got, tc.waits)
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
		clean := BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("nobody there") })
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
