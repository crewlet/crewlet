package shortcopy

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// ownCopyNow is the server of member a, as one whose copy of stream S is asked for at each
// read, and an error where there is none.
type ownCopyNow func() *streamCopy

func (ownCopyNow) Name() string { return "a" }

func (now ownCopyNow) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) {
	c := now()
	if c == nil {
		return nil, errors.New("no answer")
	}
	return ownCopy{c}.Jsz(opts)
}

// answering is member a's watch over its copy of stream S, whose others b and c say what
// theirs hold each time they are asked: says is called with how long after the first
// question that is, and leaves out who gives no answer.
//
//fixedwait:bubble
func answering(t *testing.T, mine func(after time.Duration) streamCopy, says func(after time.Duration) map[string]report) *Watch {
	t.Helper()
	began := time.Now()
	r := newRecord("a")
	for _, member := range mine(0).members {
		if member != r.self {
			r.said[member] = report{at: began.Add(-time.Second)}
		}
	}
	w := &Watch{record: r, wake: make(chan struct{}, 1), ns: ownCopyNow(func() *streamCopy {
		c := mine(time.Since(began))
		return &c
	})}
	go func() {
		for {
			select {
			case <-t.Context().Done():
				return
			case <-w.wake:
			}
			own := mine(time.Since(began))
			w.mu.Lock()
			for member, said := range says(time.Since(began)) {
				if said.off {
					r.hearsOff(idOf(member), "", nil, time.Now())
					continue
				}
				r.hears(idOf(member), "", said.copies, time.Now())
				r.look(map[string]streamCopy{"S": own}, said.copies, time.Now())
			}
			w.mu.Unlock()
		}
	}()
	return w
}

// WHAT ANOTHER MEMBER LACKS IS FOUND NOW, by whoever wants to stop this one: within seconds,
// never the minute after which that member says it itself. Only what lasts counts: two
// whole copies differ for a moment while a message is dropped. This member's own copy
// proves nothing where it is the shorter one, or is behind and holds what the stream has
// dropped since. One known by its peer id alone is called by that. Where no look can tell, a
// copy seen lacking before still is, for as long as the alarm has this member left alone: until
// it has made up for what it lacked, which an earlier look here tells.
//
// Mutation: count the first look; count a copy here that is behind; forget what was seen
// before, or never forget it; let an open count end what was found; look the other way round;
// or begin a look past the three seconds.
func TestWhatTheOthersLackIsFoundAtOnce(t *testing.T) {
	t.Parallel()
	whole := func(member string) streamCopy { return held(member, 266, 1, 266) }
	short := func(member string) streamCopy { return held(member, 197, 70, 266) }
	shortOnce := func(after time.Duration) streamCopy {
		if after > 0 {
			return held("c", 200, 1, 200)
		}
		return short("c")
	}
	said := func(c streamCopy) report { return report{copies: copies(c, false)} }
	withStranger := func(c streamCopy) streamCopy {
		c.members = ids("a", "b", "stranger")
		return c
	}
	always := func(b, c report) func(time.Duration) map[string]report {
		return func(time.Duration) map[string]report { return map[string]report{"b": b, "c": c} }
	}
	for name, tc := range map[string]struct {
		mine func(after time.Duration) streamCopy
		says func(after time.Duration) map[string]report
		// before is how c's copy compared at the last look that could tell, and short that
		// this member's own was short then.
		// It lacked as many, and asked is this member's copy as the others were asked.
		before fullness
		lacked lack
		asked  streamCopy
		short  bool
		lacks  []string
		silent []string
		// within is how long it takes at most.
		within time.Duration
	}{
		"nobody": {says: always(said(whole("b")), said(whole("c")))},
		"one that lost a block": {says: always(said(whole("b")), said(short("c"))),
			lacks: []string{"c"}, within: lacksFor + lacksEvery + askSpacing},
		"one nobody can name": {mine: func(time.Duration) streamCopy { return withStranger(whole("a")) },
			says: func(time.Duration) map[string]report {
				return map[string]report{"b": said(whole("b")), "stranger": said(short("stranger"))}
			}, lacks: []string{string(idOf("stranger"))}, within: lacksFor + lacksEvery + askSpacing},
		"one nobody can name that gives no answer": {mine: func(time.Duration) streamCopy { return withStranger(whole("a")) },
			says:   func(time.Duration) map[string]report { return map[string]report{"b": said(whole("b"))} },
			silent: []string{string(idOf("stranger"))}, within: hearWait + askSpacing},
		"both": {says: always(said(short("b")), said(short("c"))),
			lacks: []string{"b", "c"}, within: lacksFor + lacksEvery + askSpacing},
		"this one lacks it": {mine: func(time.Duration) streamCopy { return short("a") },
			says: always(said(whole("b")), said(short("c")))},
		"one drops a message sooner than this one": {
			mine: func(after time.Duration) streamCopy {
				if after < 250*time.Millisecond {
					return whole("a")
				}
				return short("a")
			},
			says: always(said(short("b")), said(short("c"))), within: 250*time.Millisecond + lacksEvery + askSpacing},
		"one still catching up": {says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that lacked some, and no look can tell now": {before: copyLacking,
			says: always(said(whole("b")), said(held("c", 200, 1, 200))), lacks: []string{"c"}, within: 3 * time.Second},
		"one that lacked some, and is seen whole at last": {before: copyLacking,
			says: func(after time.Duration) map[string]report {
				c := held("c", 200, 1, 200)
				if after > lacksFor {
					c = whole("c")
				}
				return map[string]report{"b": said(whole("b")), "c": said(c)}
			}, within: lacksFor + 2*lacksEvery},
		"one that lacked some, seen whole before no look can tell": {before: copyLacking,
			says: func(after time.Duration) map[string]report {
				b, c := held("b", 200, 1, 200), held("c", 200, 1, 200)
				if after == 0 {
					b, c = short("b"), whole("c")
				}
				return map[string]report{"b": said(b), "c": said(c)}
			}, within: 3 * time.Second},
		"one filled again, of a stream that is always written": {before: copyLacking, lacked: lack{69, 266, 266}, asked: whole("a"),
			mine: func(time.Duration) streamCopy { return held("a", 290, 1, 290) },
			says: always(said(held("b", 278, 1, 278)), said(held("c", 278, 1, 278)))},
		// It took on the twelve since it was asked, and still lacks the five.
		"one that lacks fewer than are written meanwhile": {before: copyLacking, lacked: lack{5, 266, 266}, asked: whole("a"),
			mine: func(time.Duration) streamCopy { return held("a", 278, 1, 286) },
			says: always(said(held("b", 278, 1, 278)), said(held("c", 273, 6, 278))), lacks: []string{"c"}, within: 3 * time.Second},
		"one that was whole, and no look can tell now": {before: copyWhole,
			says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that lacked what this one lacked too": {before: copyLacking, short: true,
			says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that lacked some, its streams off now": {before: copyLacking,
			says: always(said(whole("b")), report{off: true}), lacks: []string{"c"}, within: 3 * time.Second},
		"this one still catching up": {mine: func(time.Duration) streamCopy { return held("a", 266, 1, 266) },
			says: always(said(held("b", 100, 201, 300)), said(held("c", 100, 201, 300)))},
		"written and dropped at once": {
			says: func(after time.Duration) map[string]report {
				c := short("c")
				if after > 0 && after < lacksFor {
					c = held("c", 200, 1, 200)
				}
				return map[string]report{"b": said(whole("b")), "c": said(c)}
			}, lacks: []string{"c"}, within: lacksFor + 2*lacksEvery},
		"short once, and then never told": {
			says: func(after time.Duration) map[string]report {
				return map[string]report{"b": said(whole("b")), "c": said(shortOnce(after))}
			}, within: 3 * time.Second},
		// Four seconds is what a restart's judgement has for it (internal/engine).
		"never told, and another that falls silent": {
			says: func(after time.Duration) map[string]report {
				answers := map[string]report{"b": said(whole("b")), "c": said(shortOnce(after))}
				if after >= lacksWithin-lacksEvery {
					delete(answers, "b")
				}
				return answers
			}, silent: []string{"b"}, within: 4 * time.Second},
		"one that gives no answer": {says: func(time.Duration) map[string]report {
			return map[string]report{"b": said(whole("b"))}
		}, silent: []string{"c"}, within: hearWait + askSpacing},
		"one with its streams off": {says: always(said(whole("b")), report{off: true})},
		"one that shows no copy":   {says: always(said(whole("b")), report{})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				if tc.mine == nil {
					tc.mine = func(time.Duration) streamCopy { return whole("a") }
				}
				w, began := answering(t, tc.mine, tc.says), time.Now()
				w.record.weighed(pair{"S", idOf("c")}, tc.before, tc.lacked)
				w.record.before = map[string]streamCopy{"S": tc.asked}
				if tc.short {
					w.record.differs[pair{"S", idOf("b")}] = difference{missing: 1}
				}
				lacking, silent, err := w.OthersLack(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				want := map[string][]string{}
				if len(tc.lacks) > 0 {
					want["S"] = tc.lacks
				}
				if !maps.EqualFunc(lacking, want, slices.Equal[[]string]) || !slices.Equal(silent, tc.silent) {
					t.Errorf("lacking %v with %q silent, want %v and %q", lacking, silent, want, tc.silent)
				}
				if took := time.Since(began); took > max(tc.within, askSpacing) {
					t.Errorf("told after %v, want it within %v", took, max(tc.within, askSpacing))
				}
			})
		})
	}
}

// NO ANSWER IS NO YES: one who asked and is gone, or a server that doesn't say what this
// member holds, ends in an error. A member with no others has nobody that lacks anything.
//
// Mutation: answer what was found so far where the asker's context ends.
func TestAComparisonThatEndsEarlySaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := answering(t, func(time.Duration) streamCopy { return held("a", 266, 1, 266) },
			func(time.Duration) map[string]report {
				return map[string]report{"b": {copies: copies(held("b", 197, 70, 266), false)}}
			})
		ctx, cancel := context.WithTimeout(t.Context(), lacksFor/2)
		defer cancel()
		if lacking, _, err := w.OthersLack(ctx); !errors.Is(err, context.DeadlineExceeded) || lacking != nil {
			t.Errorf("cut off: %v, %v", lacking, err)
		}
		w.ns = ownCopyNow(func() *streamCopy { return nil })
		if lacking, _, err := w.OthersLack(t.Context()); err == nil {
			t.Errorf("with its own copies unread: %v", lacking)
		}
	})
	if lacking, silent, err := (*Watch)(nil).OthersLack(t.Context()); len(lacking) > 0 || len(silent) > 0 || err != nil {
		t.Errorf("a member with no others: %v, %q, %v", lacking, silent, err)
	}
}
