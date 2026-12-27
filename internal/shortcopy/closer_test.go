package shortcopy

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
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
// letters where fewer than one in ten of those that could tell showed it whole. One that breaks off begins anew.
//
// Mutation: decide by the first asking or the last; let one whole one do, or ask for all; count those that can't
// tell; or go on with one that broke off.
func TestALookAtAMailboxGoesOnForTenSeconds(t *testing.T) {
	t.Parallel()
	whole, short, untell := verdict{compared: true}, verdict{compared: true, missing: 6, settles: true}, verdict{compared: true, hides: true}
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	of40 := func(wholes, shorts int) []verdict {
		return slices.Concat(slices.Repeat([]verdict{whole}, wholes), slices.Repeat([]verdict{short}, shorts), slices.Repeat([]verdict{untell}, 40-wholes-shorts))
	}
	for name, tc := range map[string]struct {
		looks []verdict
		gap   int
		want  verdict
		over  bool
	}{
		"whole":                         {looks: of40(40, 0), want: whole, over: true},
		"short":                         {looks: of40(0, 40), want: short, over: true},
		"whole at three of thirty":      {looks: of40(3, 27), want: whole, over: true},
		"whole at two of thirty":        {looks: of40(2, 28), want: short, over: true},
		"short once, and never whole":   {looks: of40(0, 1), want: short, over: true},
		"whole once, and never short":   {looks: of40(1, 0), want: whole, over: true},
		"none could tell":               {looks: of40(0, 0), want: verdict{compared: true, open: true}, over: true},
		"it broke off after half of it": {looks: of40(0, 40), gap: 20},
	} {
		r, now := recordOf("a"), time.Now()
		for i, v := range tc.looks {
			if i > 0 && i == tc.gap {
				now = now.Add(closeGap)
			}
			if got, over := r.looksCloser(of, v, now); over {
				t.Errorf("%s: over after %d askings: %+v", name, i+1, got)
			}
			now = now.Add(closeEvery)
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
// Mutation: let one look end it, or two minutes; let a look between that finds it short end no proof; or doubt a
// proven copy again by one asking.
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
		"whole after a crash":    {true, false, []look{{0, whole, copyUnseen}, {staysFor, whole, copyWhole}}},
		"short after a crash":    {true, false, []look{{0, short, copyLacking}, {settledFor, short, copyLacking}, {time.Hour, short, copyLacking}}},
		"short, then whole":      {true, false, []look{{0, short, copyLacking}, {time.Hour, whole, copyLacking}, {time.Hour + staysFor, whole, copyWhole}}},
		"short between":          {true, false, []look{{0, whole, copyUnseen}, {15 * time.Second, short, copyLacking}, {staysFor, whole, copyLacking}, {2 * staysFor, whole, copyWhole}}},
		"never crashed, whole":   {false, false, []look{{0, whole, copyWhole}}},
		"never crashed, lacking": {false, true, []look{{0, whole, copyLacking}, {15 * time.Second, whole, copyLacking}, {staysFor, whole, copyWhole}}},
		"never crashed, short":   {false, true, []look{{0, short, copyLacking}, {time.Hour, short, copyLacking}}},
	} {
		r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
		r.runs[c.member] = run{crashed: tc.crashed}
		if tc.lacking {
			r.weighed(c, copyLacking, lack{Missing: 10, Messages: 990, Last: 1000})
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
// that one shows no loss just then.
//
// Mutation: forget what an asking found.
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

// SUCH A LOOK GOES ON BY ITSELF where nobody asks: the member puts the question again until it is over, and takes
// the answers for that alone. They are no answers to whoever asks just then, and move no lead and no alarm.
//
// Mutation: put it once; ask for no word on whether the copy is written and count none; count what its next start
// answers; or judge by them as by the regular ones.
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
		counted.ID, s.Config.Storage = "C1", server.FileStorage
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
	for i := range 3 {
		for len(asked()) == 0 { // Until it asks, which it does of its own accord.
			if waits.Err() != nil {
				t.Fatalf("after %d answers it asks no more", i)
			}
		}
		answers(closerSaid)
		l, at := found()
		if l.whole != 2+i || !at.Equal(heard) {
			t.Errorf("after %d answers more the look is %+v, and the member was last heard from anew: %t", i+1, l, !at.Equal(heard))
		}
	}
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
