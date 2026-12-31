package shortcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// mail is member's copy of a mailbox that got a thousand letters and holds msgs of them, counted at rest: it meets any
// that holds as many.
func mail(member string, msgs uint64) streamCopy {
	return with(held(member, msgs, 1, 1000), func(c *streamCopy) {
		c.dropsOnAcks, c.leader, c.place, c.readers = true, idOf("b"), place{1, 2000}, "r"
	})
}

// atWork is c counted while its member still had drops to apply, so that it meets no other.
func atWork(c streamCopy) streamCopy { c.place = place{}; return c }

// staysHeard has r hear member until at as it does one that it isn't cut off from ([record.apart]): once a minute, saying what it said.
func staysHeard(r *record, member peerID, at time.Time) {
	for said, heard := r.said[member]; heard && at.Sub(said.at) > lookEvery; said = r.said[member] { //fixedwait:stated the instants its callers have r hear and look at
		r.hears(member, said.server, said.copies, said.at.Add(lookEvery))
	}
}

// looksLong has r look at mine and another's copy for as long as one look at a mailbox's takes, from at on.
func looksLong(r *record, mine, other streamCopy, at time.Time) {
	staysHeard(r, other.member, at)
	for d := time.Duration(0); d <= closeFor; d += closeEvery {
		r.before = copies(mine, false)
		r.hears(other.member, string(other.member)+"1", copies(other, false), at.Add(d))
		r.look(copies(mine, false), copies(other, false), at.Add(d))
	}
}

// ONE ASKING SHOWS NO LOSS OF A MAILBOX'S COPY, so a look at one in doubt goes on for ten seconds, and it lacks letters
// where fewer than one in four of those that could tell showed nothing missing. HOWEVER MANY SHOWED THAT, IT IS WHOLE BY
// ONE ALONE THAT MET THE OTHER, and the look is over with that. One that breaks off begins anew.
//
// Mutation: decide by the first asking or the last; call it short at one in four, or whole by any share; go on past a
// meeting; count those that can't tell; or go on with one that broke off.
func TestALookAtAMailboxGoesOnForTenSeconds(t *testing.T) {
	t.Parallel()
	level, short := verdict{compared: true, hides: true, level: true}, verdict{compared: true, missing: 6, settles: true, hides: true}
	untell, open := verdict{compared: true, hides: true}, verdict{compared: true, open: true}
	met := verdict{compared: true, level: true, readers: "r"}
	whole := verdict{compared: true, readers: "r"}
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	outOf := func(levels, shorts int) []verdict {
		return slices.Concat(slices.Repeat([]verdict{level}, levels), slices.Repeat([]verdict{short}, shorts), slices.Repeat([]verdict{untell}, 40-levels-shorts))
	}
	for name, tc := range map[string]struct {
		looks []verdict
		gap   int
		want  verdict
		over  bool
	}{
		"nothing missing at any":        {looks: outOf(40, 0), want: open, over: true},
		"short":                         {looks: outOf(0, 40), want: short, over: true},
		"level at ten of forty":         {looks: outOf(10, 30), want: open, over: true},
		"level at nine of forty":        {looks: outOf(9, 31), want: short, over: true},
		"level at three of thirteen":    {looks: outOf(3, 10), want: short, over: true},
		"short once, and never level":   {looks: outOf(0, 1), want: short, over: true},
		"level once, and never short":   {looks: outOf(1, 0), want: open, over: true},
		"none could tell":               {looks: outOf(0, 0), want: open, over: true},
		"it broke off after half of it": {looks: outOf(0, 40), gap: 20},
	} {
		r, now := recordOf("a"), time.Now()
		for i, v := range tc.looks {
			if i > 0 && i == tc.gap {
				now = now.Add(closeGap)
			}
			if got, _, over := r.looksCloser(of, v, now); over {
				t.Errorf("%s: over after %d askings: %+v", name, i+1, got)
			}
			now = now.Add(closeEvery)
		}
		tc.want.hides = false
		if got, _, over := r.looksCloser(of, untell, now); over != tc.over || got != tc.want {
			t.Errorf("%s: %+v, over: %t; want %+v, %t", name, got, over, tc.want, tc.over)
		}
	}
	for name, before := range map[string][]verdict{"at once": nil, "after nine that showed it short": slices.Repeat([]verdict{short}, 9)} {
		r, now := recordOf("a"), time.Now()
		for _, v := range before {
			r.looksCloser(of, v, now)
			now = now.Add(closeEvery)
		}
		if got, _, over := r.looksCloser(of, met, now); !over || got != whole || len(r.closer) > 0 {
			t.Errorf("they meet %s: %+v, over: %t, looking on: %t; want it whole and over", name, got, over, len(r.closer) > 0)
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
		staysHeard(r, c.member, at)
		for i, msgs := range []uint64{short, whole} {
			r.hears(c.member, string(c.member)+"1", copies(mail("c", msgs), false), at)
			r.look(copies(mail("a", whole), false), copies(mail("c", msgs), false), at)
			_, doubted := r.closer[versus{c, r.self}]
			if want := []fullness{copyUnseen, copyWhole}[i]; r.told(c) != want || doubted {
				t.Errorf("%s: proven, and at one look with %d letters: %q, looked at more closely: %t; want %q", name, msgs, r.told(c), doubted, want)
			}
		}
	}
}

// THE NEXT LOOK AT A COPY WAITS once one is over: for a minute after one that found it short or couldn't tell, for a copy may
// stay so for days, and after one that found it whole until the two are half a minute apart. Not where a member of the
// two has just come back from a crash, whose copy may seem short for its first seconds.
//
// Mutation: go on at once whatever the last one said; or wait a minute beside one that just crashed, or for half of a proof.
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
		"short, two minutes after those": {msgs: short, theirs: true, mine: true, settle: settledFor, lasts: lookEvery},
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
		if _, _, over := r.looksCloser(versus{c, r.self}, verdict{}, over.Add(tc.lasts-time.Second)); over || tc.lasts > 0 && len(r.closer) > 0 {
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
		if _, _, over := r.looksCloser(of, verdict{compared: true, missing: 1, hides: true}, now.Add(d)); over {
			t.Fatalf("over after %v", d)
		}
	}
	if got, _, over := r.looksCloser(of, verdict{compared: true, missing: 1, hides: true}, now.Add(closeFor)); !over || got.missing != 1 {
		t.Errorf("with an answer every two seconds it is over after ten: %t, and says %+v; want it short", over, got)
	}
}

// WHERE NO LOOK CAN TELL OF A COPY NOBODY WAITS FOR IT PAST TWO MINUTES, though each shows nothing missing at a single asking: it is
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
					staysHeard(w.record, idOf("b"), time.Now())
					for d := time.Duration(0); d <= closeFor; d += closeEvery {
						theirs := untell
						if d == 0 {
							theirs = atWork(mail("c", 990))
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
	if l := r.closer[versus{pair{"S", r.self}, c.member}]; l.level != 1 {
		t.Errorf("the look at this member's own copy is %+v, want one that showed nothing missing", l)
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

// NOBODY WAITS FOR A WHOLE COPY PAST TWO MINUTES, also where one asking in five calls it short and one in ten meets it.
// A SHORT ONE HOLDS as long as it is short, and is never whole, however many askings show nothing missing: as many as show
// a whole one so, by the shares that three real members showed at 87 to 474 letters a second, or nearly all, as while a
// mailbox is read empty.
//
// Mutation: judge by single askings, or by any share; ask for more meetings than a busy mailbox shows.
func TestTheSharesOfWrongAskingsDecideNothing(t *testing.T) {
	t.Parallel()
	const runs = 200
	for name, tc := range map[string]struct {
		meets, level, short float64 // Of all askings.
		crashed, lacking    bool
		want                fullness
	}{
		"whole, after a crash, at 87 a second":  {0.20, 0.35, 0.06, true, false, copyWhole},
		"whole, after a crash, at 474 a second": {0.10, 0.17, 0.18, true, false, copyWhole},
		"whole, called short, never crashed":    {0.10, 0.19, 0.18, false, true, copyWhole},
		"whole, called short, after a crash":    {0.10, 0.17, 0.18, true, true, copyWhole},
		"16 letters short":                      {0, 0.0064, 0.90, true, false, copyLacking},
		"4 letters short":                       {0, 0.032, 0.515, true, false, copyLacking},
		"4 letters short, never crashed":        {0, 0.032, 0.515, false, true, copyLacking},
		"short, and read empty":                 {0, 0.90, 0.05, true, false, copyUnseen},
		"called short, and read empty":          {0, 0.90, 0.05, true, true, copyLacking},
	} {
		rng, wrong, longest := rand.New(rand.NewPCG(1, 2)), 0, time.Duration(0)
		for range runs {
			r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
			r.runs[c.member] = run{crashed: tc.crashed}
			if tc.lacking {
				r.weighed(c, copyLacking, lack{Missing: 1, Messages: 990, Last: 1000})
			}
			for d := time.Duration(0); d <= settledFor && r.told(c) != copyWhole; d += closeEvery {
				theirs, before := atWork(mail("c", 990)), mail("a", 990)
				switch x := rng.Float64(); {
				case x < tc.meets:
					theirs = mail("c", 990)
				case x < tc.meets+tc.level:
				case x < tc.meets+tc.level+tc.short:
					theirs = atWork(mail("c", 980))
				default:
					before = mail("a", 995) // Five letters were dropped here meanwhile, which may hide a loss.
				}
				r.before = copies(before, false)
				r.hears(c.member, "c1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", 990), false), copies(theirs, false), began.Add(d))
				longest = max(longest, d)
			}
			if r.told(c) != tc.want {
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
// that one shows no loss just then. Where its member never crashed one meeting with another copy ends that.
//
// Mutation: forget what an asking found; or have it end as one that a longer look found, or that crashed.
func TestAnAnswerThatACopyIsShortHolds(t *testing.T) {
	t.Parallel()
	for name, crashed := range map[string]bool{"after a crash": true, "after a clean stop": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(after time.Duration) map[string]report {
					c := atWork(mail("c", 990)) // Nothing missing, but it meets none.
					if after < 5*time.Second {
						c = mail("c", 980)
					}
					return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(c, false)}}
				})
				w.record.weighed(pair{"S", idOf("b")}, copyWhole, lack{}) // It was found alike twice.
				w.record.runs[idOf("c")] = run{crashed: crashed, began: time.Now()}
				for _, at := range []time.Duration{0, 6 * time.Second, settledFor + time.Second} {
					time.Sleep(at)
					staysHeard(w.record, idOf("b"), time.Now())
					staysHeard(w.record, idOf("c"), time.Now())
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
					w.record.notes(versus{c, w.record.self}, proof{since: now.Add(-staysFor), last: now})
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

// WHAT A STOP FINDS SHORT IS SHORT BESIDE THE COPY OF THE ONE THAT WANTS TO STOP, so a meeting with that one counts
// ([record.shortBeside]).
//
// Mutation: note it beside nobody.
func TestWhatAStopFindsShortIsShortBesideItsOwnCopy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(time.Duration) map[string]report {
			return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(mail("c", 940), false)}}
		})
		got, err := w.OthersLack(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if is := w.record.lacked[pair{"S", idOf("c")}]; !slices.Equal(got.Lacking["S"], []string{"c"}) || is.Beside != w.record.self {
			t.Errorf("%+v, and c's copy lacks %+v; want it short beside this member's", got, is)
		}
	})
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
	from := &server.ServerInfo{Name: "c", ID: "C1", Time: time.Now()}                                           // It says of no clean stop.
	log := server.RaftzGroup{State: server.Follower.String(), PTerm: 1, PIndex: 70, Committed: 70, Applied: 69} // Never at rest.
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
		place := func() {
			if end == closerSaid {
				hears(placeSaid+"S-1", map[string]any{"server": from, "data": server.RaftzStatus{server.DEFAULT_GLOBAL_ACCOUNT: {"S-1": log}}})
			}
		}
		place()
		hears(end, server.ServerAPIJszResponse{Server: from, Data: counted})
		place()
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
	if first.level != 1 {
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
		want := []string{"$SYS.REQ.SERVER.C1.RAFTZ S-1", "$SYS.REQ.SERVER.C1.JSZ ", "$SYS.REQ.SERVER.C1.RAFTZ S-1"}
		for questions := []string{}; !slices.Equal(questions, want); questions = append(questions, asked()...) { // Of its own accord.
			if !slices.Equal(questions, want[:min(len(questions), len(want))]) || waits.Err() != nil {
				t.Fatalf("after %s it asks %q", after, questions)
			}
		}
	}
	for i := range 3 {
		isAsked(fmt.Sprintf("%d answers", i))
		answers(closerSaid)
		l, at := found()
		if l.level != 2+i || !at.Equal(heard) {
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

// WHILE A MAILBOX IS NEW NO CLOSER LOOK BEGINS, at any of them, for with many made one after another some look would go on all the time. TWO
// MINUTES AT MOST, though new ones keep coming, and NOT AFTER A CRASH, for whose copies the mail waits. A stream whose maker's clock is
// further ahead holds nothing up.
//
// Mutations: look at once; leave alone the new one only; wait for as long as new ones come, or as a clock is ahead; wait after a crash
// too; count another kind of stream; or count the two minutes from the first new one ever.
func TestNoCloserLookBeginsWhileAMailboxIsNew(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ages    []time.Duration // How old the newest mailbox was at each regular look, five seconds apart, the last one now.
		log     bool            // It is no mailbox.
		crashed string
		looks   bool
	}{
		"made this moment":                   {ages: []time.Duration{0}},
		"just before it is old enough":       {ages: []time.Duration{newFor - time.Millisecond}},
		"old enough":                         {ages: []time.Duration{newFor}, looks: true},
		"by a clock some seconds ahead":      {ages: []time.Duration{time.Second - newFor}},
		"by a clock that is an hour ahead":   {ages: []time.Duration{-time.Hour}, looks: true},
		"new ones for almost two minutes":    {ages: make([]time.Duration, 24)},
		"new ones for two minutes":           {ages: make([]time.Duration, 25), looks: true},
		"new ones again after a pause":       {ages: append(append(make([]time.Duration, 24), newFor), 0, 0)},
		"the other member back from a crash": {ages: []time.Duration{0}, crashed: "b", looks: true},
		"this member back from a crash":      {ages: []time.Duration{0}, crashed: "a", looks: true},
		"a third member back from a crash":   {ages: []time.Duration{0}, crashed: "c"},
		"a log was made and no mailbox":      {ages: []time.Duration{0}, log: true, looks: true},
	} {
		r, b := startedRecord("a"), idOf("b")
		r.groups["S"], r.groups["NEW"] = ids("a", "b"), ids("a", "b")
		for i, age := range tc.ages {
			at := noon.Add(-time.Duration(len(tc.ages)-1-i) * relookEvery)
			r.own = copies(mail("a", 990), false)
			r.own["NEW"] = with(mail("a", 990), func(c *streamCopy) { c.created, c.dropsOnAcks = at.Add(-age), !tc.log })
			r.notesNew(r.own, at)
		}
		if tc.crashed != "" {
			r.said[b], r.said[idOf("c")] = report{at: noon, came: noon}, report{at: noon, came: noon}
			r.runs[idOf(tc.crashed)] = run{crashed: true, began: noon.Add(-time.Second)}
		}
		_, asks := r.open("S", b, noon)
		of := versus{pair{"S", r.self}, b}
		_, _, over := r.looksCloser(of, verdict{compared: true, level: true, readers: "one"}, noon)
		_, goesOn := r.closer[of]
		if asks != tc.looks || (goesOn || over) != tc.looks {
			t.Errorf("%s: it asks for a look at an old one: %t, and an answer is taken for one: %t; want both %t", name, asks, goesOn || over, tc.looks)
		}
	}
}

// LOOKS BEGIN TOGETHER, every few seconds. In between a member is asked for those under way alone, and none begins by what it answers:
// else with many mailboxes to be met one is always due, and the asking never ends. After a crash the mail waits, so each begins at once.
//
// Mutations: begin one by any answer; ask for those that haven't begun; or hold them back after a crash too.
func TestLooksBeginTogether(t *testing.T) {
	t.Parallel()
	b, elsewhere := idOf("b"), func(c *streamCopy) { c.place.index++ } // So the two never meet, and each look goes on.
	for name, tc := range map[string]struct {
		underWay, crashed bool
		want              []string
	}{
		"when all may begin":        {want: []string{"S", "T"}},
		"in between":                {underWay: true, want: []string{"S"}},
		"in between, after a crash": {underWay: true, crashed: true, want: []string{"S", "T"}},
	} {
		w := &Watch{record: startedRecord("a"), closer: make(chan struct{}, 1), storeDir: t.TempDir()}
		r, own, theirs := w.record, map[string]streamCopy{}, map[string]streamCopy{}
		if tc.crashed {
			r.runs[b] = run{crashed: true, began: noon.Add(-time.Second)}
		}
		for _, stream := range []string{"S", "T"} {
			in := func(c *streamCopy) { c.group = "G-" + stream }
			own[stream], theirs[stream], r.groups[stream] = with(mail("a", 990), in), with(with(mail("b", 990), in), elsewhere), ids("a", "b")
		}
		r.own = own
		r.hears(b, "1", theirs, noon)
		r.closer[versus{pair{"S", r.self}, b}] = closeLook{began: noon, latest: noon}
		asked := r.asksAbout(b, tc.underWay, noon)
		slices.Sort(asked)
		r.closerAsked[b] = question{at: noon, own: own, underWay: tc.underWay}
		w.answeredCloser(b, own, maps.Clone(theirs), noon.Add(closeEvery))
		goOn := []string{}
		for of := range r.closer {
			if of.member == r.self {
				goOn = append(goOn, of.stream)
			}
		}
		slices.Sort(goOn)
		if !slices.Equal(asked, tc.want) || !slices.Equal(goOn, tc.want) {
			t.Errorf("%s: b is asked for %v, and looks go on at %v after its answer; want both %v", name, asked, goOn, tc.want)
		}
	}
}

// AN ASKING LETS LOOKS BEGIN where none is under way, and else once a few seconds have passed since the last one that did.
//
// Mutations: let each asking do so; or none while a look goes on.
func TestAnAskingLetsLooksBeginEveryFewSeconds(t *testing.T) {
	t.Parallel()
	c := idOf("c")
	for name, tc := range map[string]struct {
		goesOn   bool
		begun    time.Duration // How long ago looks could begin last.
		underWay bool
	}{
		"none under way":                   {begun: time.Second},
		"one under way, a moment after":    {goesOn: true, begun: time.Second, underWay: true},
		"one under way, at the next round": {goesOn: true, begun: relookEvery},
	} {
		mine, now := mail("a", 990), time.Now()
		asks, _ := systemOf(t)
		w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in"}
		w.record.hears(c, "C1", nil, now)
		if tc.goesOn {
			w.record.closer[versus{pair{"S", c}, idOf("a")}] = closeLook{began: now, latest: now}
		}
		last := now.Add(-tc.begun)
		w.record.begun[c] = last
		w.asksCloser(func(*record, peerID, time.Time) bool { return true })
		q, asked := w.record.closerAsked[c]
		if !asked || q.underWay != tc.underWay || w.record.begun[c].After(last) == tc.underWay {
			t.Errorf("%s: it is asked: %t, for the looks under way alone: %t, want %t; noted as a round: %t", name, asked, q.underWay, tc.underWay, w.record.begun[c].After(last))
		}
	}
}

// A LOOK AT THE OWN COPY ENDS ONCE NOTHING IS IN DOUBT ANY MORE, though another look settled that: left under way it would have the
// other member asked four times a second for as long as an answer is waited for.
//
// Mutations: leave it; or end one that is still needed, which begins anew then.
func TestALookEndsWhereNothingIsInDoubtAnyMore(t *testing.T) {
	t.Parallel()
	b := idOf("b")
	for name, tc := range map[string]struct {
		met, crashed, stands, goesOn bool
	}{
		"still to be met":                     {goesOn: true},
		"it met every other one":              {met: true},
		"back from a crash and not proven":    {met: true, crashed: true, goesOn: true},
		"back from a crash and proven beside": {met: true, crashed: true, stands: true},
	} {
		r, mine := startedRecord("a"), mail("a", 990)
		of := versus{pair{"S", r.self}, b}
		r.own, r.groups["S"], r.met["S"] = copies(mine, false), ids("a", "b"), tc.met
		r.closer[of] = closeLook{began: noon, latest: noon, asked: 1}
		if tc.crashed {
			r.runs[r.self] = run{crashed: true, began: noon.Add(-time.Hour)}
		}
		if tc.stands {
			r.proofs[of.pair] = map[peerID]proof{b: {since: noon.Add(-2 * lookEvery), last: noon}}
		}
		r.itself("S", mine, mine, with(mail("b", 990), func(c *streamCopy) { c.place.index++ }), noon.Add(closeEvery))
		if l, goesOn := r.closer[of]; goesOn != tc.goesOn || goesOn && !l.began.Equal(noon) {
			t.Errorf("%s: a look goes on: %t, begun at %s, want %t and the same one since %s", name, goesOn, l.began, tc.goesOn, noon)
		}
	}
}

// EVERY REGULAR LOOK NOTES WHETHER A MAILBOX IS NEW, for by that the closer ones wait.
//
// Mutation: leave it out there.
func TestARegularLookNotesTheNewestMailbox(t *testing.T) {
	t.Parallel()
	r := startedRecord("a")
	r.look(copies(with(mail("a", 990), func(c *streamCopy) { c.created = noon }), false), copies(mail("b", 990), false), noon.Add(time.Second))
	if !r.settingUp(noon.Add(time.Second)) {
		t.Error("a mailbox was made a second before the look, and none counts as new")
	}
	if r.settingUp(noon.Add(newFor)) {
		t.Error("it counts as new for longer than that, though no look saw another one")
	}
}

// A LOOK THAT WAITS FOR TWO COPIES TO BE LEVEL COMES TO ITS END ALSO WHILE THIS MEMBER'S OWN IS IN DOUBT, after a clean start or once it was
// cut off, and none may go on for that: the next one rests, or a mailbox is new. With nobody asking on it would be given up, and the
// stream's set stay in doubt for nothing. The one that lacks something is known then as well.
//
// Mutation: ask on for a copy in no doubt alone; or have the rest or the new mailbox end it.
func TestALookAtTwoThatDifferEndsWhileTheOwnCopyIsInDoubt(t *testing.T) {
	t.Parallel()
	for doubt, begins := range map[string]func() *record{
		"after a clean start": func() *record { return startedRecord("a") },
		"once it was cut off": func() *record {
			r := recordOf("a")
			r.own, r.groups["S"] = copies(mail("a", 990), false), ids("a", "b", "c")
			r.apart(idOf("b"))
			return r
		},
	} {
		for waits, wait := range map[string]func(r *record, of versus){
			"the next look rests": func(r *record, of versus) { r.rest[of] = noon.Add(lookEvery) },
			"a mailbox is new": func(r *record, _ versus) {
				r.own["NEW"] = with(mail("a", 1), func(c *streamCopy) { c.group, c.created = "NEW-1", noon })
			},
			"nothing": func(*record, versus) {},
		} {
			for _, lacks := range []uint64{0, 3} {
				name := fmt.Sprintf("%s, what it waits for: %s, %d letters lost", doubt, waits, lacks)
				r, b, mine := begins(), idOf("b"), mail("a", 990)
				p, of := pair{"S", b}, versus{pair{"S", r.self}, b}
				r.own = copies(mine, false)
				r.hears(b, "b1", copies(mail("b", 987), false), noon)
				wait(r, of)
				own := maps.Clone(r.own)
				r.before = own
				r.look(own, copies(mail("b", 987), false), noon)
				if _, waiting := r.parted[p]; !waiting {
					t.Fatalf("%s: two copies that differ by three letters begin no look", name)
				}
				w := &Watch{record: r, closer: make(chan struct{}, 1)}
				for i, theirs := range []streamCopy{atWork(mail("b", 988)), atWork(mail("b", 989)), mail("b", 990-lacks)} {
					at := noon.Add(time.Duration(i+1) * closeEvery)
					if !r.looksAt(b, at) || !slices.Equal(r.asksAbout(b, true, at), []string{"S"}) {
						t.Errorf("%s: before answer %d nobody asks b on about the mailbox", name, i+1)
					}
					r.closerAsked[b] = question{own: own, underWay: true}
					w.answeredCloser(b, own, copies(theirs, false), at)
				}
				_, waiting := r.parted[p]
				if _, strayed := r.strayed["S"]; waiting || strayed != (lacks > 0) {
					t.Errorf("%s: with both behind one entry it waits still: %t; one is known to lack something: %t", name, waiting, strayed)
				}
			}
		}
	}
}

// SUCH A LOOK SAYS NOTHING OF A COPY IN DOUBT: the one that does begins with an asking of its own, and only where none has to rest, for one
// or two askings at the end of ten seconds would call a whole copy short.
//
// Mutation: take one for the other.
func TestALookThatWaitsForTwoToBeLevelJudgesNone(t *testing.T) {
	t.Parallel()
	r := startedRecord("a")
	of := versus{pair{"S", r.self}, idOf("b")}
	lost, now := verdict{compared: true, missing: 3}, noon.Add(closeFor)
	waits := closeLook{began: noon, latest: now}
	r.closer[of], r.rest[of] = waits, now.Add(time.Second)
	if v, _, over := r.looksCloser(of, lost, now); over || r.closer[of] != waits {
		t.Errorf("while the next one rests it says %+v, over: %t, and is %+v", v, over, r.closer[of])
	}
	delete(r.rest, of)
	if v, l, over := r.looksCloser(of, lost, now); over || l.asked != 1 || !l.began.Equal(now) {
		t.Errorf("the first asking says %+v of a copy in doubt, over: %t, by the look %+v", v, over, l)
	}
}
