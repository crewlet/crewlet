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
// question that is, and leaves out who gives no answer. Both were heard before.
//
//fixedwait:bubble
func answering(t *testing.T, mine func(after time.Duration) streamCopy, says func(after time.Duration) map[string]report) *Watch {
	t.Helper()
	w := justStarted(t, 0, mine, says)
	for _, member := range []string{"b", "c"} {
		w.record.said[member] = report{at: time.Now().Add(-time.Second)}
	}
	return w
}

// justStarted is [answering] of a member that has heard nobody yet, whose others take that
// long to answer.
//
//fixedwait:bubble
func justStarted(t *testing.T, takes time.Duration, mine func(after time.Duration) streamCopy, says func(after time.Duration) map[string]report) *Watch {
	t.Helper()
	began := time.Now()
	r := newRecord("a")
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
			select {
			case <-t.Context().Done():
				return
			case <-time.After(takes):
			}
			w.mu.Lock()
			for member, said := range says(time.Since(began)) {
				if said.off {
					r.hearsOff(member, "", nil, time.Now())
					continue
				}
				r.hears(member, "", said.copies, time.Now())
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
// dropped since.
//
// Mutation: count the first look; count a copy here that is behind; let an open count end
// what was found; look the other way round; or begin a look past the three seconds.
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
	always := func(b, c report) func(time.Duration) map[string]report {
		return func(time.Duration) map[string]report { return map[string]report{"b": b, "c": c} }
	}
	for name, tc := range map[string]struct {
		mine   func(after time.Duration) streamCopy
		says   func(after time.Duration) map[string]report
		lacks  []string
		silent []string
		// within is how long it takes at most.
		within time.Duration
	}{
		"nobody": {says: always(said(whole("b")), said(whole("c")))},
		"one that lost a block": {says: always(said(whole("b")), said(short("c"))),
			lacks: []string{"c"}, within: lacksFor + lacksEvery + askSpacing},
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

// A MEMBER THAT HAS JUST STARTED WAITS FOR THE OTHERS, though it has heard none of them yet:
// for their answers, and for one that is gone no longer than for one it knows.
//
// Mutation: wait only for who answered before, and both others are silent after 2 ms.
func TestAMemberNeverHeardIsWaitedFor(t *testing.T) {
	t.Parallel()
	whole, short := held("b", 266, 1, 266), held("c", 197, 70, 266)
	const takes = 10 * time.Millisecond
	for name, tc := range map[string]struct {
		others []streamCopy
		lacks  map[string][]string
		silent []string
		within time.Duration
	}{
		"both answer": {others: []streamCopy{whole, held("c", 266, 1, 266)}, within: takes + askSpacing},
		"both answer, and one lacks a block": {others: []streamCopy{whole, short}, lacks: map[string][]string{"S": {"c"}},
			within: lacksFor + lacksEvery + 2*(takes+askSpacing)},
		"one is gone": {others: []streamCopy{whole}, silent: []string{"c"}, within: hearWait + askSpacing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, began := justStarted(t, takes, func(time.Duration) streamCopy { return held("a", 266, 1, 266) },
					func(time.Duration) map[string]report {
						answers := map[string]report{}
						for _, c := range tc.others {
							answers[c.member] = report{copies: copies(c, false)}
						}
						return answers
					}), time.Now()
				lacking, silent, err := w.OthersLack(t.Context())
				if err != nil || !maps.EqualFunc(lacking, tc.lacks, slices.Equal[[]string]) || !slices.Equal(silent, tc.silent) {
					t.Errorf("lacking %v with %q silent (%v), want %v and %q", lacking, silent, err, tc.lacks, tc.silent)
				}
				if took := time.Since(began); took > tc.within {
					t.Errorf("told after %v, want it within %v", took, tc.within)
				}
			})
		})
	}
}

// noCopies is the server of member a, which holds no stream.
type noCopies struct{}

func (noCopies) Name() string                                   { return "a" }
func (noCopies) Jsz(*server.JSzOptions) (*server.JSInfo, error) { return &server.JSInfo{}, nil }

// A member that has just let its only copy go still waits for the others it knows, or it
// can't tell whether theirs went with it.
//
// Mutation: wait only for the members of the streams held here, and nobody's copy is seen.
func TestWhoAnsweredBeforeIsWaitedForWithoutACopyHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		answers := map[string]report{"b": {copies: copies(held("b", 266, 1, 266), false)}, "c": {copies: copies(held("c", 266, 1, 266), false)}}
		w := justStarted(t, 10*time.Millisecond, nil, func(time.Duration) map[string]report { return answers })
		w.ns = noCopies{}
		for member := range answers {
			w.record.said[member] = report{at: time.Now().Add(-time.Second)}
		}
		if got := w.others(t.Context(), "S"); len(got) != len(answers) {
			t.Errorf("the others' copies are %v, want b's and c's", got)
		}
	})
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
