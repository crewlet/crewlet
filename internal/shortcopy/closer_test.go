package shortcopy

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// mail is member's copy of a mailbox that got a thousand letters and holds msgs of them.
func mail(member string, msgs uint64) streamCopy {
	return with(held(member, msgs, 1, 1000), func(c *streamCopy) { c.dropsOnAcks, c.leader = true, idOf("b") })
}

// looksLong has r look at mine and another's copy for as long as one look at a mailbox's takes, from at on.
func looksLong(r *record, mine, other streamCopy, at time.Time) {
	for d := time.Duration(0); d <= closeFor; d += closeEvery {
		r.before = copies(mine, false)
		r.hears(other.member, string(other.member)+"1", copies(other, false), at.Add(d))
		r.look(copies(mine, false), copies(other, false), at.Add(d))
	}
}

// ONE ASKING TELLS NOTHING OF A MAILBOX'S COPY, so a look at one in doubt goes on for ten seconds, and it lacks
// letters where fewer than one in four of those that could tell showed it whole. A HANDFUL CALLS NO COPY WHOLE, as slow
// answers are, unless all but one or two did. One that breaks off begins anew.
//
// Mutation: decide by the first asking or the last; let one whole one do, or one in ten, or two of four, or ask for all; count those that
// can't tell; or go on with one that broke off.
func TestALookAtAMailboxGoesOnForTenSeconds(t *testing.T) {
	t.Parallel()
	whole, short, untell := verdict{compared: true}, verdict{compared: true, missing: 6, settles: true}, verdict{compared: true, hides: true}
	open := verdict{compared: true, open: true}
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	outOf := func(answers, wholes, shorts int) []verdict {
		return slices.Concat(slices.Repeat([]verdict{whole}, wholes), slices.Repeat([]verdict{short}, shorts), slices.Repeat([]verdict{untell}, answers-wholes-shorts))
	}
	for name, tc := range map[string]struct {
		looks []verdict
		every time.Duration
		gap   int
		want  verdict
		over  bool
	}{
		"whole":                           {looks: outOf(40, 40, 0), want: whole, over: true},
		"short":                           {looks: outOf(40, 0, 40), want: short, over: true},
		"whole at ten of forty":           {looks: outOf(40, 10, 30), want: open, over: true},
		"whole at twelve of forty":        {looks: outOf(40, 12, 28), want: whole, over: true},
		"whole at three of thirteen":      {looks: outOf(40, 3, 10), want: short, over: true},
		"whole at three of 24":            {looks: outOf(40, 3, 21), want: short, over: true},
		"short once, and never whole":     {looks: outOf(40, 0, 1), want: short, over: true},
		"whole once, and never short":     {looks: outOf(40, 1, 0), want: open, over: true},
		"whole at two of four":            {looks: outOf(40, 2, 2), want: open, over: true},
		"whole at three of six":           {looks: outOf(40, 3, 3), want: whole, over: true},
		"none could tell":                 {looks: outOf(40, 0, 0), want: open, over: true},
		"it broke off after half of it":   {looks: outOf(40, 0, 40), gap: 20},
		"slow, and whole at one of four":  {looks: outOf(10, 1, 3), every: time.Second, want: open, over: true},
		"slow, and whole at one of five":  {looks: outOf(10, 1, 4), every: time.Second, want: short, over: true},
		"slow, and whole at two of four":  {looks: outOf(10, 2, 2), every: time.Second, want: open, over: true},
		"slow, and whole at four of five": {looks: outOf(10, 4, 1), every: time.Second, want: whole, over: true},
		"slow, and whole at both":         {looks: outOf(10, 2, 0), every: time.Second, want: whole, over: true},
	} {
		r, now, every := recordOf("a"), time.Now(), cmp.Or(tc.every, closeEvery)
		for i, v := range tc.looks {
			if i > 0 && i == tc.gap {
				now = now.Add(closeGap)
			}
			if got, over := r.looksCloser(of, v, now); over {
				t.Errorf("%s: over after %d askings: %+v", name, i+1, got)
			}
			now = now.Add(every)
		}
		if got, over := r.looksCloser(of, untell, now); over != tc.over || got != tc.want {
			t.Errorf("%s: %+v, over: %t; want %+v, %t", name, got, over, tc.want, tc.over)
		}
	}
}

// A MAILBOX'S COPY THAT WAS FOUND SHORT STAYS THAT until two such looks half a minute apart found it whole, however
// long that takes and however its member's last run ended. ONCE PROVEN IT IS AS ANY OTHER: a single look that finds
// it short is no more than an acknowledgement on its way.
//
// WHERE ITS MEMBER DIDN'T CRASH AND ONLY A SECOND OF LOOKS FOUND IT SHORT, for somebody who asked, one that finds it
// whole ends that.
//
// Mutation: let one look end it, or two minutes; let a look between that finds it short end no proof; doubt a
// proven copy again by one asking; or ask for two where a second of looks was all, or for one after a crash.
func TestAMailboxCopyFoundShortStaysThatUntilProven(t *testing.T) {
	t.Parallel()
	type look struct {
		at   time.Duration
		msgs uint64
		want fullness
	}
	const whole, short = 990, 980
	for name, tc := range map[string]struct {
		crashed, lacking bool
		looks            []look
	}{
		"whole after a crash":                     {true, false, []look{{0, whole, copyUnseen}, {staysFor, whole, copyWhole}}},
		"short after a crash":                     {true, false, []look{{0, short, copyLacking}, {settledFor, short, copyLacking}, {time.Hour, short, copyLacking}}},
		"short, then whole":                       {true, false, []look{{0, short, copyLacking}, {time.Hour, whole, copyLacking}, {time.Hour + staysFor, whole, copyWhole}}},
		"short between":                           {true, false, []look{{0, whole, copyUnseen}, {staysFor, short, copyLacking}, {2 * staysFor, whole, copyLacking}, {3 * staysFor, whole, copyWhole}}},
		"never crashed, whole":                    {false, false, []look{{0, whole, copyWhole}}},
		"never crashed, lacking":                  {false, true, []look{{0, whole, copyLacking}, {15 * time.Second, whole, copyLacking}, {staysFor, whole, copyWhole}}},
		"never crashed, short":                    {false, true, []look{{0, short, copyLacking}, {time.Hour, short, copyLacking}, {2 * time.Hour, whole, copyLacking}}},
		"called short in a second, whole":         {false, true, []look{{0, whole, copyWhole}}},
		"called short in a second, short":         {false, true, []look{{0, short, copyLacking}, {time.Hour, whole, copyLacking}, {time.Hour + staysFor, whole, copyWhole}}},
		"after a crash, called short in a second": {true, true, []look{{0, whole, copyLacking}, {staysFor, whole, copyWhole}}},
	} {
		r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
		r.runs[c.member] = run{crashed: tc.crashed}
		if tc.lacking {
			r.weighed(c, copyLacking, lack{Missing: 10, Messages: 990, Last: 1000})
			r.glimpsed[c] = strings.Contains(name, "in a second")
		}
		for _, l := range tc.looks {
			if looksLong(r, mail("a", whole), mail("c", l.msgs), began.Add(l.at)); r.told(c) != l.want {
				t.Errorf("%s: after %v it is %q, want %q", name, l.at, r.told(c), l.want)
			}
		}
		if r.told(c) != copyWhole {
			continue
		}
		at := began.Add(2 * time.Hour)
		for i, msgs := range []uint64{short, whole} {
			r.hears(c.member, string(c.member)+"1", copies(mail("c", msgs), false), at)
			r.look(copies(mail("a", whole), false), copies(mail("c", msgs), false), at)
			if want := []fullness{copyUnseen, copyWhole}[i]; r.told(c) != want || len(r.closer) > 0 {
				t.Errorf("%s: proven, and at one look with %d letters: %q, looked at more closely: %t; want %q", name, msgs, r.told(c), len(r.closer) > 0, want)
			}
		}
	}
}

// THE NEXT LOOK AT A COPY WAITS once one is over: for a minute after one that found it short or couldn't tell, for a copy may
// stay so for days, and after one that found it whole until the two are half a minute apart. Not where a member of the
// two has just come back from a crash, whose copy may seem short for its first seconds.
//
// THIS MEMBER'S OWN COPY IS LOOKED AT UNTIL IT IS PROVEN, however long after its crash.
//
// Mutation: go on at once whatever the last one said; or wait a minute beside one that just crashed, or for half of a proof; or give
// this member's own copy up after two minutes.
func TestTheNextLookAtACopyWaits(t *testing.T) {
	t.Parallel()
	const whole, short = 990, 980
	for name, tc := range map[string]struct {
		msgs          uint64
		theirs, mine  bool // Who has just come back from a crash.
		lasts, settle time.Duration
	}{
		"short":                          {msgs: short, lasts: lookEvery},
		"whole":                          {msgs: whole, lasts: staysFor - closeFor},
		"none could tell":                {msgs: 0, lasts: lookEvery},
		"short, just after its crash":    {msgs: short, theirs: true},
		"short, just after ours":         {msgs: short, mine: true},
		"whole, just after its crash":    {msgs: whole, theirs: true, lasts: staysFor - closeFor},
		"short, two minutes after those": {msgs: short, theirs: true, settle: settledFor, lasts: lookEvery},
		"whole beside it, and ours unproven since a crash": {msgs: short, mine: true, settle: settledFor, lasts: staysFor - closeFor},
	} {
		r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
		r.groups["S"] = ids("a", "b", "c")
		r.runs[c.member], r.runs[r.self] = run{crashed: tc.theirs}, run{crashed: tc.mine, began: began}
		r.weighed(c, copyLacking, lack{Missing: 10, Messages: 990, Last: 1000})
		other := mail("c", tc.msgs)
		if tc.msgs == 0 {
			other = with(mail("c", 900), func(c *streamCopy) { c.last = 910 })
		}
		r.hears(c.member, string(c.member)+"1", copies(other, false), began)
		over := began.Add(tc.settle + closeFor)
		looksLong(r, mail("a", whole), other, over.Add(-closeFor))
		if len(r.closer) > 0 {
			t.Fatalf("%s: the look isn't over: %+v", name, r.closer)
		}
		if tc.lasts > 0 && r.proving(c.member, over.Add(tc.lasts-time.Second)) || !r.proving(c.member, over.Add(tc.lasts)) {
			t.Errorf("%s: the next look comes a second before %v: %t, and then: %t", name, tc.lasts,
				r.proving(c.member, over.Add(tc.lasts-time.Second)), r.proving(c.member, over.Add(tc.lasts)))
		}
		if _, over := r.looksCloser(versus{c, r.self}, verdict{}, over.Add(tc.lasts-time.Second)); over || tc.lasts > 0 && len(r.closer) > 0 {
			t.Errorf("%s: a regular look begins the next one sooner: %+v", name, r.closer)
		}
	}
}

// AN ANSWER THAT IS LONG ON ITS WAY BREAKS NO LOOK OFF, or a mailbox's copy once found short would stay that as long as the
// way is slow.
//
// Mutation: give a look up after a second without an answer.
func TestALookGoesOnWhereAnswersAreSlow(t *testing.T) {
	t.Parallel()
	r, now, of := recordOf("a"), time.Now(), versus{pair{"S", idOf("c")}, idOf("a")}
	for d := time.Duration(0); d < closeFor; d += 2 * time.Second {
		if _, over := r.looksCloser(of, verdict{compared: true}, now.Add(d)); over {
			t.Fatalf("over after %v", d)
		}
	}
	if got, over := r.looksCloser(of, verdict{compared: true}, now.Add(closeFor)); !over || !got.whole() {
		t.Errorf("with an answer every two seconds it is over after ten: %t, and says %+v; want it whole", over, got)
	}
}

// WHERE NO LOOK CAN TELL OF A COPY NOBODY WAITS FOR IT PAST TWO MINUTES, though each shows it whole at a single asking: it is
// one that can't be compared then, as any other. One that was found short stays that, and is no more than likely to be,
// so whoever is refused for it is offered a way past.
//
// Mutation: go by the one asking that could tell; or have a look that can't tell end what one found.
func TestACopyThatNoLookCanTellOfIsNotWaitedForLong(t *testing.T) {
	t.Parallel()
	for name, short := range map[string]bool{"after a crash": false, "found short by then": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, c := time.Now(), pair{"S", idOf("c")}
				untell := with(mail("c", 985), func(c *streamCopy) { c.last = 1010 }) // It is ahead, and may lack some or not.
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(time.Duration) map[string]report {
					return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(untell, false)}}
				})
				w.record.runs[c.member], w.record.said[c.member] = run{crashed: true, began: began}, report{at: began, came: began}
				if short {
					w.record.weighed(c, copyLacking, lack{Missing: 10, Messages: 990, Last: 1000})
				}
				for _, at := range []time.Duration{0, staysFor, settledFor - closeFor, settledFor, time.Hour} {
					time.Sleep(at - time.Since(began))
					for d := time.Duration(0); d <= closeFor; d += closeEvery {
						theirs := untell
						if d == 0 {
							theirs = mail("c", 990)
						}
						w.record.before = copies(mail("a", 990), false)
						w.record.hears(c.member, "", copies(theirs, false), time.Now())
						w.record.look(copies(mail("a", 990), false), copies(theirs, false), time.Now())
						time.Sleep(closeEvery)
					}
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					waited, lacks := len(got.Settling) > 0, slices.Equal(got.Lacking["S"], []string{"c"})
					if waited != (!short && at < settledFor-closeFor) || lacks != short || slices.Equal(got.Likely, []string{"S"}) != short || slices.Equal(got.Uncompared["S"], []string{"c"}) == short {
						t.Errorf("after a look that began at %v: %+v; want c waited for: %t, and said to lack messages: %t", at, got, !short && at < settledFor-closeFor, short)
					}
				}
			})
		})
	}
}

// AN ANSWER TO A CLOSER LOOK JUDGES THE COPY THAT IS IN QUESTION AND NO OTHER: this member's own, where it alone came back from
// a crash. By one asking the other's whole copy of a mailbox would seem short, and count as whole no more.
//
// Mutation: weigh every copy that such an answer tells of.
func TestACloserAnswerJudgesOnlyWhatIsInQuestion(t *testing.T) {
	t.Parallel()
	w, now, c := &Watch{record: recordOf("a"), closer: make(chan struct{}, 1)}, time.Now(), pair{"S", idOf("c")}
	in := func(c *streamCopy) { c.group, c.members = "S-1", ids("a", "c") }
	r, mine, theirs := w.record, copies(with(mail("a", 990), in), false), copies(with(mail("c", 980), in), false)
	r.own, r.runs[r.self] = mine, run{crashed: true, began: now}
	r.weighed(c, copyWhole, lack{})
	r.hears(c.member, "C1", theirs, now)
	r.closerAsked[c.member] = question{at: now, own: mine}
	w.answeredCloser(c.member, mine, theirs, now)
	if l := r.closer[versus{pair{"S", r.self}, c.member}]; l.whole != 1 {
		t.Errorf("the look at this member's own copy is %+v, want one that showed it whole", l)
	}
	if r.told(c) != copyWhole {
		t.Errorf("by that answer the other's copy, which is in no question, counts as %q", r.told(c))
	}
}

// WHICH COPY IS THE FULLEST CHANGES FROM LOOK TO LOOK where mail is dropped as it is acknowledged. So another's is
// held against this member's until that is known to be short itself: held against itself, any copy is whole.
//
// Mutation: go by a difference that doesn't stand yet, or by none.
func TestAMomentsDifferenceMakesNoOtherCopyTheFullest(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct {
		mailbox bool
		since   time.Duration
		want    string
	}{
		"a mailbox, for a moment":  {true, 0, "a"},
		"a mailbox, and it stands": {true, lookEvery, "b"},
		"a log, at one look":       {false, 0, "b"},
	} {
		r := recordOf("a")
		r.own = copies(with(held("a", 980, 21, 1000), func(c *streamCopy) { c.dropsOnAcks = tc.mailbox }), false)
		r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-tc.since), last: now, missing: 10}
		if got, short := r.fullest("S"); got != idOf(tc.want) || short != (tc.want != "a") {
			t.Errorf("%s: the fullest is %q, and this one's short: %t; want %s's", name, got, short, tc.want)
		}
	}
}

// NOBODY WAITS FOR A WHOLE COPY PAST TWO MINUTES, also where one asking in five calls it short, and A SHORT ONE HOLDS
// as long as it is short, also where some call it whole: by the shares that three real members showed at 87 to 474
// letters a second. One found short by an answer is no exception.
//
// Mutation: judge by single askings; ask for more whole ones than a busy mailbox shows; or for fewer than a short
// copy does.
func TestTheSharesOfWrongAskingsDecideNothing(t *testing.T) {
	t.Parallel()
	const runs = 200
	for name, tc := range map[string]struct {
		sure, short      float64 // Of all askings.
		crashed, lacking bool
		whole            bool
	}{
		"whole, after a crash, at 87 a second":  {0.55, 0.06, true, false, true},
		"whole, after a crash, at 474 a second": {0.27, 0.18, true, false, true},
		"whole, called short, never crashed":    {0.29, 0.18, false, true, true},
		"whole, called short, after a crash":    {0.27, 0.18, true, true, true},
		"16 letters short":                      {0.0064, 0.90, true, false, false},
		"6 letters short":                       {0.0245, 0.80, true, false, false},
		"6 letters short, never crashed":        {0.0245, 0.80, false, true, false},
		"4 letters short":                       {0.032, 0.515, true, false, false},
		"4 letters short, never crashed":        {0.032, 0.515, false, true, false},
	} {
		rng, wrong, longest := rand.New(rand.NewPCG(1, 2)), 0, time.Duration(0)
		for range runs {
			r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
			r.runs[c.member] = run{crashed: tc.crashed}
			if tc.lacking {
				r.weighed(c, copyLacking, lack{Missing: 1, Messages: 990, Last: 1000})
			}
			for d := time.Duration(0); d <= settledFor && r.told(c) != copyWhole; d += closeEvery {
				msgs, before := uint64(990), mail("a", 990)
				switch x := rng.Float64(); {
				case x < tc.short:
					msgs = 980
				case x < 1-tc.sure:
					before = mail("a", 995) // Five letters were dropped here meanwhile, which may hide a loss.
				}
				r.before = copies(before, false)
				r.hears(c.member, "c1", copies(mail("c", msgs), false), began.Add(d))
				r.look(copies(mail("a", 990), false), copies(mail("c", msgs), false), began.Add(d))
				longest = max(longest, d)
			}
			if (r.told(c) == copyWhole) != tc.whole || !tc.whole && r.told(c) != copyLacking {
				wrong++
			}
		}
		if wrong > 0 {
			t.Errorf("%s: wrong after two minutes in %d of %d runs", name, wrong, runs)
		}
		t.Logf("%s: decided within %v", name, longest)
	}
}

// WHAT WAS ANSWERED ONCE HOLDS: a member that is told of a short copy isn't told a moment later that it can go, since
// that one shows no loss just then. Where its member never crashed one longer look that finds it whole ends that.
//
// Mutation: forget what an asking found; or have it end as one that a longer look found, or that crashed.
func TestAnAnswerThatACopyIsShortHolds(t *testing.T) {
	t.Parallel()
	for name, crashed := range map[string]bool{"after a crash": true, "after a clean stop": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(after time.Duration) map[string]report {
					c := mail("c", 990)
					if after < 5*time.Second {
						c = mail("c", 980)
					}
					return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(c, false)}}
				})
				w.record.runs[idOf("c")] = run{crashed: crashed, began: time.Now()}
				for _, at := range []time.Duration{0, 6 * time.Second, settledFor + time.Second} {
					time.Sleep(at)
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got.Lacking["S"], []string{"c"}) || !slices.Equal(got.Likely, []string{"S"}) || !slices.Equal(got.Elsewhere, []string{"S"}) || len(got.Settling)+len(got.Uncompared) > 0 {
						t.Errorf("after %v more: %+v, want c to lack messages of S that b holds too", at, got)
					}
				}
				looksLong(w.record, mail("a", 990), mail("c", 990), time.Now())
				if c := (pair{"S", idOf("c")}); (w.record.told(c) == copyWhole) == crashed {
					t.Errorf("after one look of ten seconds that finds it whole it counts as %q", w.record.told(c))
				}
			})
		})
	}
}

// ONE THAT WAS PROVEN WHOLE IS WAITED FOR NO MORE, though a look may still be wrong about it: it is as after a clean
// stop then, though its server came back from a crash less than two minutes ago.
//
// Mutation: wait for whoever crashed, whatever was proven of its copies since.
func TestAMailboxCopyProvenWholeIsWaitedForNoMore(t *testing.T) {
	t.Parallel()
	for name, proven := range map[string]bool{"proven": true, "not proven yet": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(after time.Duration) map[string]report {
					c := mail("c", 980) // Letters the others still have were dropped there already,
					if after > 0 {
						c.last, c.msgs = 1010, 985 // and then it is ahead of them, which tells nothing.
					}
					return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(c, false)}}
				})
				c, now := pair{"S", idOf("c")}, time.Now()
				w.record.runs[c.member] = run{crashed: true, began: now.Add(-45 * time.Second)}
				w.record.said[c.member] = report{at: now, came: now.Add(-45 * time.Second)}
				if proven {
					w.record.full["S"] = map[peerID]fullness{c.member: copyWhole}
					w.record.proofs[versus{c, w.record.self}] = proof{since: now.Add(-staysFor), last: now}
				}
				got, err := w.OthersLack(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if waited := len(got.Settling) > 0; waited == proven || !slices.Equal(got.Uncompared["S"], []string{"c"}) || len(got.Lacking) > 0 {
					t.Errorf("%+v, want c to be waited for: %t, and its copy one that can't be compared just now", got, !proven)
				}
			})
		})
	}
}

// ONE QUESTION AT A TIME IS ON ITS WAY TO A MEMBER, or an answer would be held against this member's copies as they were after
// it was asked, which shows a whole copy short. One that is lost holds the next ones up for no longer than a look lasts
// without an answer.
//
// Mutation: ask whatever is on its way; or never again where no answer came.
func TestTheNextQuestionWaitsForTheLastOnesAnswer(t *testing.T) {
	t.Parallel()
	mine, now, c := mail("a", 990), time.Now(), idOf("c")
	asks, asked := systemOf(t)
	w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in"}
	w.record.hears(c, "C1", nil, now)
	w.record.closer[versus{pair{"S", c}, idOf("a")}] = closeLook{began: now, latest: now}
	for i, want := range []int{1, 0, 1} {
		if i == 2 {
			q := w.record.closerAsked[c]
			q.at = q.at.Add(-closeGap - time.Second)
			w.record.closerAsked[c] = q
		}
		w.asksCloser((*record).looksAt)
		if got := asked(); len(got) != want {
			t.Errorf("the %dth time it asks %q, want %d questions", i+1, got, want)
		}
	}
}

// SUCH A LOOK GOES ON BY ITSELF where nobody asks: the member puts the question again until it is over, to the one member
// that it is for, and only once the last one is answered. It takes the answers for that alone: they are no answers to
// whoever asks just then, and move no lead and no alarm.
//
// Mutation: put it once, to everyone, or before the last one is answered; go by an answer alone for what it doesn't tell,
// the stream's settings and whether the copy is written; count what its next start answers; or judge by them as by the
// regular ones.
func TestACloserLookGoesOnByItself(t *testing.T) {
	t.Parallel()
	mine, theirs := with(mail("a", 990), func(c *streamCopy) { c.group = "S-1" }), with(mail("c", 990), func(c *streamCopy) { c.group = "S-1" })
	asks, asked := systemOf(t)
	w := &Watch{ns: ownCopy{&mine}, storeDir: t.TempDir(), system: asks, stopped: writesAll, record: recordOf("a"), answers: "in", closer: make(chan struct{}, 1)}
	from := &server.ServerInfo{Name: "c", ID: "C1", Time: time.Now()} // It says of no clean stop.
	hears := func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.said(&nats.Msg{Subject: w.answers + end, Data: body})
	}
	answers := func(end string) {
		t.Helper()
		counted, err := ownCopy{&theirs}.Jsz(nil)
		if err != nil {
			t.Fatal(err)
		}
		s := &counted.AccountDetails[0].Streams[0]
		if counted.ID, s.Config.Storage = "C1", server.FileStorage; end == closerSaid {
			s.Config = nil // It wasn't asked for.
		}
		s.Cluster.Replicas = append(s.Cluster.Replicas, &server.PeerInfo{Name: "a", Peer: string(idOf("a"))})
		hears(end, server.ServerAPIJszResponse{Server: from, Data: counted})
	}
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	w.record.before = copies(mine, false)
	found := func() (l closeLook, heard time.Time) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.record.closer[of], w.record.said[idOf("c")].at
	}

	hears(writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: &server.HealthStatus{StatusCode: 200, Status: "ok"}})
	answers(countsSaid)
	first, heard := found()
	if first.whole != 1 {
		t.Fatalf("the regular answer of a mailbox that came back from a crash began %+v, want a look with one whole", first)
	}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); w.keepsLooking(ctx) }()
	defer func() { stop(); <-ended }()
	w.mu.Lock()
	w.closely(time.Now())
	w.mu.Unlock()
	waits, giveUp := context.WithTimeout(t.Context(), 20*time.Second)
	defer giveUp()
	isAsked := func(after string) {
		t.Helper()
		for questions := asked(); !slices.Equal(questions, []string{"$SYS.REQ.SERVER.C1.JSZ "}); questions = asked() { // Of its own accord.
			if len(questions) > 0 || waits.Err() != nil {
				t.Fatalf("after %s it asks %q", after, questions)
			}
		}
	}
	for i := range 3 {
		isAsked(fmt.Sprintf("%d answers", i))
		answers(closerSaid)
		l, at := found()
		if l.whole != 2+i || !at.Equal(heard) {
			t.Errorf("after %d answers more the look is %+v, and the member was last heard from anew: %t", i+1, l, !at.Equal(heard))
		}
	}
	isAsked("the last answer")
	was, _ := found()
	from.ID = "C2"
	answers(closerSaid)
	if l, _ := found(); l != was {
		t.Errorf("what its next start holds counts for the one before: %+v, and %+v by then", l, was)
	}
	from.ID, theirs = "C1", with(mail("c", 1000), func(c *streamCopy) { c.group = "S-1" })
	answers(closerSaid)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.record.differs) > 0 {
		t.Errorf("by such an answer this member's copy is short: %+v", w.record.differs)
	}
}
