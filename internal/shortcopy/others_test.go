package shortcopy

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// ownCopyNow is the server of member a, as one whose copy of stream S is asked for at each
// read, and an error where there is none.
type ownCopyNow func() *streamCopy

func (ownCopyNow) Name() string { return "a" }

func (now ownCopyNow) Raftz(opts *server.RaftzOptions) *server.RaftzStatus {
	return ownCopy{now()}.Raftz(opts)
}

func (now ownCopyNow) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) {
	c := now()
	if c == nil {
		return nil, errors.New("no answer")
	}
	return ownCopy{c}.Jsz(opts)
}

// answering is member a's watch over its copy of stream S, whose others b and c say what
// theirs hold each time they are asked: says is called with how long after the first
// question that is, and leaves out who gives no answer. Both were heard before. The lists of
// streams of those called unlisted stopped.
//
//fixedwait:bubble
func answering(t *testing.T, mine func(after time.Duration) streamCopy, says func(after time.Duration) map[string]report, unlisted ...string) *Watch {
	t.Helper()
	w := justStarted(t, 0, mine, says, unlisted...)
	for _, member := range mine(0).members {
		if member != w.record.self {
			w.record.said[member] = report{at: time.Now().Add(-time.Second)}
		}
	}
	return w
}

// justStarted is [answering] of a member that has heard nobody yet, whose others take that
// long to answer.
//
//fixedwait:bubble
func justStarted(t *testing.T, takes time.Duration, mine func(after time.Duration) streamCopy, says func(after time.Duration) map[string]report, unlisted ...string) *Watch {
	t.Helper()
	began := time.Now()
	r := newRecord("a")
	r.met["S"] = true
	w := &Watch{record: r, wake: make(chan struct{}, 1), ns: ownCopyNow(func() *streamCopy {
		c := mine(time.Since(began))
		return &c
	}), stopped: func() ([]stoppedwrites.Stop, error) {
		if slices.Contains(unlisted, "a") {
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}, stoppedwrites.ErrUnread
		}
		if mine(time.Since(began)).writes == writingStopped {
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}, nil
		}
		return nil, nil
	}}
	go func() {
		for noted := false; ; {
			select {
			case <-t.Context().Done():
				return
			case <-w.wake:
			}
			if mine != nil {
				asked := copies(mine(time.Since(began)), false)
				w.mu.Lock()
				if noted = noted || r.before == nil; noted { // A test may state what it held then.
					r.asksNow([]string{everyServer}, asked, time.Now())
					r.before = asked
				}
				w.mu.Unlock()
			}
			select {
			case <-t.Context().Done():
				return
			case <-time.After(takes):
			}
			var own map[string]streamCopy
			if mine != nil {
				own = copies(mine(time.Since(began)), false)
			}
			w.mu.Lock()
			for member, said := range says(time.Since(began)) {
				is := r.runs[idOf(member)]
				is.process = processOf(idOf(member))
				r.runs[idOf(member)] = is
				r.healths[idOf(member)] = health{list: slices.Contains(unlisted, member)}
				if said.off {
					r.hearsOff(idOf(member), "", nil, time.Now())
					continue
				}
				r.hears(idOf(member), "", said.copies, time.Now())
				r.look(own, said.copies, time.Now())
			}
			w.mu.Unlock()
		}
	}()
	return w
}

// processOf is the process that runs one of the tests' other members.
func processOf(member peerID) string { return string(member) + ":1" }

// silentOf is who of mine's other members isn't among heard, which says of each that is what
// process runs it.
func silentOf(t *testing.T, mine streamCopy, heard map[string]string) (silent []string) {
	t.Helper()
	for _, member := range mine.members {
		switch process, answered := heard[string(member)]; {
		case member == mine.member:
		case !answered:
			silent = append(silent, cmp.Or(nameOf(member), string(member)))
		case process != processOf(member):
			t.Errorf("%s is said to be run by %q, want %q", member, process, processOf(member))
		}
	}
	return silent
}

// WHAT ANOTHER MEMBER LACKS IS FOUND NOW, by whoever wants to stop this one: within seconds,
// never the minute after which that member says it itself. Only what lasts counts: whole copies
// differ for a moment while a message is dropped. This member's own proves nothing where it is
// short, behind or no longer written; theirs is told of as that then. Where no look can tell, a
// copy seen lacking still is, until it has made up for it. One nobody can name goes by its id.
// Whoever answered the last question is told of, by the process that runs it, and nobody else.
//
// Mutation: compare a copy that is no longer written, or take one that can't be told for whole;
// count the first look, or a copy here that is behind; forget what was seen before, or never
// forget it; let an open count end what was found; look the other way round; begin a look
// past the three seconds; tell of everyone that ever answered; not say whose streams are off, or
// have one of those refuse everybody's requests still.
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
		// before is how c's copy compared at the last look that could tell, short whose copy this
		// member's own was short of then, and compared that it was held against both.
		// It lacked as many, and asked is this member's copy as the others were asked.
		before fullness
		lacked lack
		// crashed is whether c came back after a crash.
		crashed bool
		asked   streamCopy
		short   string

		compared bool
		lacks    []string
		stops    []string
		// silent gave no answer, and untold one that doesn't say whether the copy is written.
		silent, untold []string
		// unlisted is who no longer writes its list of streams, fuller who holds what this member's
		// copy lacks meanwhile, and first who may hold the only whole copy that stands still.
		unlisted []string
		fuller   []string
		first    []string
		// aside is whether c has its streams switched off.
		aside bool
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
		"one that lacked some, seen whole once after a crash before no look can tell": {before: copyLacking, crashed: true,
			says: func(after time.Duration) map[string]report {
				b, c := held("b", 200, 1, 200), held("c", 200, 1, 200)
				if after == 0 {
					b, c = short("b"), whole("c")
				}
				return map[string]report{"b": said(b), "c": said(c)}
			}, lacks: []string{"c"}, within: 3 * time.Second},
		"one filled again, of a stream that is always written": {before: copyLacking, lacked: lack{Missing: 69, Messages: 266, Last: 266}, asked: whole("a"),
			mine: func(time.Duration) streamCopy { return held("a", 290, 1, 290) },
			says: always(said(held("b", 278, 1, 278)), said(held("c", 278, 1, 278)))},
		// It took on the twelve since it was asked, and still lacks the five.
		"one that lacks fewer than are written meanwhile": {before: copyLacking, lacked: lack{Missing: 5, Messages: 266, Last: 266}, asked: whole("a"),
			mine: func(time.Duration) streamCopy { return held("a", 278, 1, 286) },
			says: always(said(held("b", 278, 1, 278)), said(held("c", 273, 6, 278))), lacks: []string{"c"}, within: 3 * time.Second},
		// Five were dropped here meanwhile, as many as it lacks.
		"one that lacked some, and seems to lack only what was written since": {before: copyLacking, lacked: lack{Missing: 5, Messages: 266, Last: 266}, asked: whole("a"),
			mine: func(time.Duration) streamCopy { return held("a", 281, 1, 286) },
			says: always(said(held("b", 281, 1, 286)), said(held("c", 273, 6, 278))), lacks: []string{"c"}, within: 3 * time.Second},
		"one that was whole, and no look can tell now": {before: copyWhole,
			says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that lacked what this one lacked too": {before: copyLacking, short: "b",
			says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that lacked some, its streams off now": {before: copyLacking,
			says: always(said(whole("b")), report{off: true}), lacks: []string{"c"}, aside: true, within: 3 * time.Second},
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
		"one no longer written": {says: always(said(whole("b")), said(stopped(held("c", 200, 1, 200)))), stops: []string{"c"}},
		"one no longer written that lacked some": {before: copyLacking,
			says: always(said(whole("b")), said(stopped(held("c", 200, 1, 200)))), stops: []string{"c"}},
		// Its copy goes on, and is held against the others as any is.
		"one whose list of streams stopped": {says: always(said(whole("b")), said(whole("c"))), unlisted: []string{"c"}},
		"one whose list of streams stopped, and that lacks some": {says: always(said(whole("b")), said(short("c"))), unlisted: []string{"c"},
			lacks: []string{"c"}, within: lacksFor + lacksEvery + askSpacing},
		"one whose list and whose copy stopped": {says: always(said(whole("b")), said(stopped(whole("c")))),
			stops: []string{"c"}, unlisted: []string{"c"}},
		"one whose list of streams stopped, and that holds more than this one": {unlisted: []string{"c"}, fuller: []string{"c"},
			short: "c", mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(short("b")), said(whole("c")))},
		"one whose list of streams stopped, beside a third that holds more": {unlisted: []string{"c"}, fuller: []string{"b"},
			short: "b", mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(whole("b")), said(short("c")))},
		"one whose list of streams stopped, beside a third that holds more at this look": {unlisted: []string{"c"},
			mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(whole("b")), said(short("c")))},
		"one whose list of streams stopped, and that switched them off since": {unlisted: []string{"c"}, aside: true, short: "b",
			mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(whole("b")), report{off: true})},
		"one whose list of streams stopped, and its fuller copy": {unlisted: []string{"c"}, compared: true, first: []string{"c"},
			short: "c", mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(short("b")), said(stopped(whole("c")))), stops: []string{"c"}},
		"one that holds more, and every list is written": {short: "b",
			mine: func(time.Duration) streamCopy { return short("a") }, says: always(said(whole("b")), said(short("c")))},
		"both, each its copy": {says: always(said(stopped(whole("b"))), said(stopped(whole("c")))),
			stops: []string{"b", "c"}, first: []string{"b", "c"}},
		"both, which held no more than this one before": {compared: true, says: always(said(stopped(whole("b"))), said(stopped(whole("c")))),
			stops: []string{"b", "c"}},
		// Nobody that writes on is known to be whole.
		"one no longer written, beside a short one here": {short: "c", compared: true, mine: func(time.Duration) streamCopy { return short("a") },
			says: always(said(short("b")), said(stopped(whole("c")))), stops: []string{"c"}, first: []string{"c"}},
		"one that lacked some, written again since it stood still": {before: copyStopped, lacked: lack{Missing: 69, Messages: 266, Last: 266},
			says: always(said(whole("b")), said(held("c", 200, 1, 200))), lacks: []string{"c"}, within: 3 * time.Second},
		"one that lacked some, written again while it is compared": {before: copyLacking, lacked: lack{Missing: 69, Messages: 266, Last: 266},
			says: func(after time.Duration) map[string]report {
				b, c := held("b", 266, 1, 266), held("c", 200, 1, 200)
				if after < lacksFor {
					b, c = untold(b), stopped(c)
				}
				return map[string]report{"b": said(b), "c": said(c)}
			}, lacks: []string{"c"}, within: 3 * time.Second},
		"one that was whole, written again since it stood still": {before: copyStopped,
			says: always(said(whole("b")), said(held("c", 200, 1, 200)))},
		"one that stops being written while it is compared": {
			says: func(after time.Duration) map[string]report {
				c := short("c")
				if after > 0 {
					c = stopped(c)
				}
				return map[string]report{"b": said(whole("b")), "c": said(c)}
			}, stops: []string{"c"}, within: lacksEvery + 2*askSpacing},
		// It holds what the others have dropped since.
		"this one no longer written": {mine: func(time.Duration) streamCopy { return stopped(whole("a")) },
			says: always(said(short("b")), said(short("c")))},
		// It holds the only whole copy, and writes it: nobody else may do without it.
		"this one's list of streams stopped": {unlisted: []string{"a"}, says: always(said(short("b")), said(short("c"))),
			lacks: []string{"b", "c"}, within: lacksFor + lacksEvery + askSpacing},
		"this one's list of streams stopped, and its copy": {unlisted: []string{"a"}, mine: func(time.Duration) streamCopy { return stopped(whole("a")) },
			compared: true, says: always(said(short("b")), said(stopped(whole("c")))), stops: []string{"c"}},
		"this one no longer written while they are compared": {
			mine: func(after time.Duration) streamCopy {
				if after > lacksFor/2 {
					return stopped(whole("a"))
				}
				return whole("a")
			},
			says: always(said(short("b")), said(short("c"))), within: lacksFor + lacksEvery},
		"one that can't say whether it is written": {says: always(said(whole("b")), said(untold(whole("c")))),
			untold: []string{"c"}, within: 3 * time.Second},
		"one that can say at last": {
			says: func(after time.Duration) map[string]report {
				c := whole("c")
				if after < lacksFor {
					c = untold(c)
				}
				return map[string]report{"b": said(whole("b")), "c": said(c)}
			}, within: lacksFor + lacksEvery},
		"one that says at last, and can't be told apart then": {
			says: func(after time.Duration) map[string]report {
				c := held("c", 200, 1, 200)
				if after < lacksFor {
					c = untold(whole("c"))
				}
				return map[string]report{"b": said(whole("b")), "c": said(c)}
			}, within: lacksFor + lacksEvery},
		"one that lacks some, and can't say whether it is written": {says: always(said(whole("b")), said(untold(short("c")))),
			lacks: []string{"c"}, within: lacksFor + lacksEvery + askSpacing},
		"one that gives no answer": {says: func(time.Duration) map[string]report {
			return map[string]report{"b": said(whole("b"))}
		}, silent: []string{"c"}, within: hearWait + askSpacing},
		"one with its streams off": {says: always(said(whole("b")), report{off: true}), aside: true},
		"one that shows no copy":   {says: always(said(whole("b")), report{})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				if tc.mine == nil {
					tc.mine = func(time.Duration) streamCopy { return whole("a") }
				}
				w, began := answering(t, tc.mine, tc.says, tc.unlisted...), time.Now()
				w.record.weighed(pair{"S", idOf("c")}, tc.before, tc.lacked)
				w.record.before = map[string]streamCopy{"S": tc.asked}
				w.record.runs[idOf("c")] = run{crashed: tc.crashed}
				if tc.short != "" {
					w.record.differs[pair{"S", idOf(tc.short)}] = difference{missing: 1, since: time.Now().Add(-lookEvery), last: time.Now()}
				}
				w.record.judged[pair{"S", idOf("b")}], w.record.judged[pair{"S", idOf("c")}] = tc.compared, tc.compared
				got, err := w.OthersLack(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				of := func(members []string) map[string][]string {
					if len(members) == 0 {
						return nil
					}
					return map[string][]string{"S": members}
				}
				silent := silentOf(t, tc.mine(0), got.Heard)
				if !maps.EqualFunc(got.Lacking, of(tc.lacks), slices.Equal[[]string]) || !maps.EqualFunc(got.Stopped, of(tc.stops), slices.Equal[[]string]) ||
					!slices.Equal(silent, tc.silent) || !slices.Equal(got.Untold, tc.untold) {
					t.Errorf("found %+v with %q silent, want %q lacking, %q stopped, %q silent and %q untold", got, silent,
						tc.lacks, tc.stops, tc.silent, tc.untold)
				}
				var aside []string
				if tc.aside {
					aside = []string{string(idOf("c"))}
				}
				if !slices.Equal(got.Aside, aside) {
					t.Errorf("%v have their streams switched off, want %v", got.Aside, aside)
				}
				others := slices.DeleteFunc(slices.Clone(tc.unlisted), func(member string) bool { return member == "a" || tc.aside && member == "c" })
				if !slices.Equal(got.Unlisted, others) || !slices.Equal(got.Fuller, tc.fuller) || !slices.Equal(got.CopyFirst, tc.first) {
					t.Errorf("found %+v, want %q without a list, %q of them fuller, and the stores of %q copied first", got, others, tc.fuller, tc.first)
				}
				if took := time.Since(began); took > max(tc.within, askSpacing) {
					t.Errorf("told after %v, want it within %v", took, max(tc.within, askSpacing))
				}
			})
		})
	}
}

// A MAILBOX'S COPY THAT WAS FOUND ALIKE AT ONE LOOK ISN'T KNOWN TO HOLD WHAT ANOTHER LACKS: the short one may have made it, or have cut
// it down since. So this member, which may be the last that has everything, isn't told that it can go for that.
//
// Mutation: go by the one look; or by a copy that counted as whole before it may have been cut down, or before a leader that isn't
// judged yet; or don't say that it waits for c.
func TestWhatAMailboxCopyLacksIsHeldElsewhereOnlyByAProvenOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(r *record, c pair)
		want   []string
	}{
		"found alike just now": {before: func(*record, pair) {}},
		"proven before":        {before: func(r *record, c pair) { r.weighed(c, copyWhole, lack{}) }, want: []string{"S"}},
		"proven before, and maybe cut down since": {before: func(r *record, c pair) {
			r.weighed(c, copyWhole, lack{})
			r.puts(c, streamCopy{})
		}},
		"proven before, and who leads now isn't judged yet": {before: func(r *record, c pair) {
			r.weighed(c, copyWhole, lack{})
			r.led["S"] = &led{open: true, since: time.Now(), heard: time.Now(), then: map[peerID]stood{}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(time.Duration) map[string]report {
					return map[string]report{"b": {copies: copies(mail("b", 980), false)}, "c": {copies: copies(mail("c", 990), false)}}
				})
				delete(w.record.met, "S") // b's copy is short, so c's has to meet this one.
				w.record.mustMeet["S"] = true
				tc.before(w.record, pair{"S", idOf("c")})
				got, err := w.OthersLack(t.Context())
				if err != nil || !slices.Equal(got.Lacking["S"], []string{"b"}) || !slices.Equal(got.Elsewhere, tc.want) || len(got.Uncompared) > 0 {
					t.Errorf("%+v, %v; want b alone to lack messages, and them held elsewhere: %q", got, err, tc.want)
				}
				if waits := slices.Equal(got.Unproven["S"], []string{"c"}); waits == (tc.want != nil) {
					t.Errorf("still to be proven: %q; want c where the messages aren't known to be held elsewhere", got.Unproven)
				}
			})
		})
	}
}

// WHETHER WHAT ONE COPY LACKS IS HELD ELSEWHERE is told only by a member that answered this very time, writes
// its copy and was seen to hold as much; and who couldn't be compared is named, one that shows no copy among
// them. A copy whose stream is written all the time goes by the last look that could tell.
//
// Mutation: take a copy for whole that is no longer written, or by a look before its member fell silent, or
// by an earlier asking; leave out who gave no answer, or whose streams are off; or name a copy that is behind
// though the last look that could tell found it whole.
func TestWhatAnotherCopyLacksMayBeHeldElsewhere(t *testing.T) {
	t.Parallel()
	whole := func(member string) streamCopy { return held(member, 266, 1, 266) }
	short := func(member string) streamCopy { return held(member, 197, 70, 266) }
	said := func(c streamCopy) report { return report{copies: copies(c, false)} }
	behind := held("b", 200, 1, 200)
	for name, tc := range map[string]struct {
		// b is what that one says at each asking, false for no answer; before is what the regular looks
		// found of it, and c lacks messages unless well.
		b          func(after time.Duration) (report, bool)
		before     fullness
		well       bool
		elsewhere  bool
		uncompared []string
	}{
		"one that holds as much": {elsewhere: true,
			b: func(time.Duration) (report, bool) { return said(whole("b")), true }},
		"one that holds as much, and nobody lacks any": {well: true,
			b: func(time.Duration) (report, bool) { return said(whole("b")), true }},
		"one that lacks as much": {b: func(time.Duration) (report, bool) { return said(short("b")), true }},
		"one that is behind":     {uncompared: []string{"b"}, b: func(time.Duration) (report, bool) { return said(behind), true }},
		"one that is behind, and was whole when a look could tell": {before: copyWhole,
			b: func(time.Duration) (report, bool) { return said(behind), true }},
		"one that no longer writes it": {b: func(time.Duration) (report, bool) { return said(stopped(whole("b"))), true }},
		"one that can't say whether it does": {uncompared: []string{"b"},
			b: func(time.Duration) (report, bool) { return said(untold(whole("b"))), true }},
		"one with its streams off": {before: copyWhole, uncompared: []string{"b"},
			b: func(time.Duration) (report, bool) { return report{off: true}, true }},
		"one that gives no answer": {before: copyWhole, uncompared: []string{"b"},
			b: func(time.Duration) (report, bool) { return report{}, false }},
		"one that falls silent": {before: copyWhole, uncompared: []string{"b"},
			b: func(after time.Duration) (report, bool) { return said(whole("b")), after == 0 }},
		"one that stops writing it meanwhile": {b: func(after time.Duration) (report, bool) {
			if after == 0 {
				return said(whole("b")), true
			}
			return said(stopped(whole("b"))), true
		}},
		"one that loses some meanwhile": {b: func(after time.Duration) (report, bool) {
			if after == 0 {
				return said(whole("b")), true
			}
			return said(short("b")), true
		}},
		"one that can't say any more whether it writes it": {uncompared: []string{"b"}, b: func(after time.Duration) (report, bool) {
			if after == 0 {
				return said(whole("b")), true
			}
			return said(untold(whole("b"))), true
		}},
		"one that switches its streams off meanwhile": {uncompared: []string{"b"}, b: func(after time.Duration) (report, bool) {
			if after == 0 {
				return said(whole("b")), true
			}
			return report{off: true}, true
		}},
		"one that is behind at the last look alone": {elsewhere: true, b: func(after time.Duration) (report, bool) {
			if after == 0 {
				return said(whole("b")), true
			}
			return said(behind), true
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := answering(t, func(time.Duration) streamCopy { return whole("a") }, func(after time.Duration) map[string]report {
					answers := map[string]report{"c": said(short("c"))}
					if tc.well {
						answers["c"] = said(whole("c"))
					}
					if b, answered := tc.b(after); answered {
						answers["b"] = b
					}
					return answers
				})
				w.record.weighed(pair{"S", idOf("b")}, tc.before, lack{})
				got, err := w.OthersLack(t.Context())
				var elsewhere []string
				if tc.elsewhere {
					elsewhere = []string{"S"}
				}
				if err != nil || !slices.Equal(got.Elsewhere, elsewhere) || !slices.Equal(got.Uncompared["S"], tc.uncompared) {
					t.Errorf("held elsewhere: %q, not compared: %q (%v); want %q and %q", got.Elsewhere, got.Uncompared, err, elsewhere, tc.uncompared)
				}
				if lacks := len(got.Lacking["S"]) > 0; lacks == tc.well {
					t.Errorf("lacking: %v", got.Lacking)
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
	mine := func(time.Duration) streamCopy { return held("a", 266, 1, 266) }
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
				w, began := justStarted(t, takes, mine, func(time.Duration) map[string]report {
					answers := map[string]report{}
					for _, c := range tc.others {
						answers[nameOf(c.member)] = report{copies: copies(c, false)}
					}
					return answers
				}), time.Now()
				got, err := w.OthersLack(t.Context())
				silent := silentOf(t, mine(0), got.Heard)
				if err != nil || !maps.EqualFunc(got.Lacking, tc.lacks, slices.Equal[[]string]) || len(got.Stopped)+len(got.Untold) > 0 ||
					!slices.Equal(silent, tc.silent) {
					t.Errorf("found %+v with %q silent (%v), want %v lacking and %q silent", got, silent, err, tc.lacks, tc.silent)
				}
				if took := time.Since(began); took > tc.within {
					t.Errorf("told after %v, want it within %v", took, tc.within)
				}
			})
		})
	}
}

// noCopies is the server of member a, which holds no stream, and whose cluster counts voters.
type noCopies struct{ voters []*server.PeerInfo }

func (noCopies) Name() string                                   { return "a" }
func (noCopies) Raftz(*server.RaftzOptions) *server.RaftzStatus { return nil }
func (n noCopies) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	return &server.JSInfo{Meta: &server.MetaClusterInfo{Replicas: n.voters}}, nil
}

// A MEMBER THAT HAS SWITCHED ITS OWN STREAMS OFF STILL TELLS WHO ANSWERED, and whose list stopped: whether
// anybody else's start gets on hangs on that. What the others lack it can't.
//
// Mutation: call its own copies unread.
func TestAMemberWithItsStreamsOffTellsWhoAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := answering(t, func(time.Duration) streamCopy { return held("a", 266, 1, 266) }, func(time.Duration) map[string]report {
			return map[string]report{"b": {copies: copies(held("b", 197, 70, 266), false)}, "c": {copies: copies(held("c", 266, 1, 266), false)}}
		}, "c")
		w.ns, w.record.names[idOf("c")] = ownCopy{switchedOff}, "c"
		got, err := w.OthersLack(t.Context())
		heard := map[string]string{string(idOf("b")): processOf(idOf("b")), string(idOf("c")): processOf(idOf("c"))}
		if err != nil || !maps.Equal(got.Heard, heard) || !slices.Equal(got.Unlisted, []string{"c"}) || len(got.Lacking)+len(got.Elsewhere) > 0 {
			t.Errorf("found %+v (%v), want an answer from both, c without a list and nothing compared", got, err)
		}
	})
}

// A MEMBER THAT SHARES NO STREAM WITH THIS ONE IS WAITED FOR AS WELL, by a member that has just
// started: it counts toward the cluster's own majority, and what runs it is only its to say. Not
// one that the cluster has lost, which would be waited for to the end each time.
//
// Mutation: wait for nobody but who holds a copy of a stream held here, or for the lost one too.
func TestAVoterWithoutACopyIsWaitedForUnlessItIsLost(t *testing.T) {
	t.Parallel()
	const takes = 10 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		w := justStarted(t, takes, nil, func(time.Duration) map[string]report { return map[string]report{"b": {}} })
		w.ns, w.stopped = noCopies{voters: []*server.PeerInfo{{Name: "b", Peer: string(idOf("b"))},
			{Name: "c", Peer: string(idOf("c")), Offline: true}}}, writesAll
		began := time.Now()
		got, err := w.OthersLack(t.Context())
		took := time.Since(began)
		if want := map[string]string{string(idOf("b")): processOf(idOf("b"))}; err != nil || len(got.Lacking) > 0 || !maps.Equal(got.Heard, want) {
			t.Errorf("found %+v (%v), want an answer from %v and nothing else", got, err, want)
		}
		if took > takes+askSpacing {
			t.Errorf("told after %v, want it within %v", took, takes+askSpacing)
		}
	})
}

// A member that has just let its only copy go still waits for the others it knows, or it
// can't tell whether theirs went with it.
//
// Mutation: wait only for the members of the streams held here, and nobody's copy is seen.
func TestWhoAnsweredBeforeIsWaitedForWithoutACopyHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		answers := map[string]report{"b": {copies: copies(held("b", 266, 1, 266), false)}, "c": {copies: copies(held("c", 266, 1, 266), false)}}
		w := justStarted(t, 10*time.Millisecond, nil, func(time.Duration) map[string]report { return answers })
		w.ns, w.stopped = noCopies{}, writesAll
		for member := range answers {
			w.record.said[idOf(member)] = report{at: time.Now().Add(-time.Second)}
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
		if got, err := w.OthersLack(ctx); !errors.Is(err, context.DeadlineExceeded) || got.Lacking != nil {
			t.Errorf("cut off: %+v, %v", got, err)
		}
		w.ns = ownCopyNow(func() *streamCopy { return nil })
		if got, err := w.OthersLack(t.Context()); err == nil {
			t.Errorf("with its own copies unread: %+v", got)
		}
	})
	if got, err := (*Watch)(nil).OthersLack(t.Context()); len(got.Lacking)+len(got.Stopped)+len(got.Heard) > 0 || err != nil {
		t.Errorf("a member with no others: %+v, %v", got, err)
	}
}
