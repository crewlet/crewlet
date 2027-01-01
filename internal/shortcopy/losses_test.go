package shortcopy

import (
	"maps"
	"slices"
	"testing"
	"time"
)

// kept is what a whole copy of a stream holds, and how that changes: entry by entry of its log, which every member follows.
type kept struct {
	kind  string
	last  uint64
	index uint64
	holds map[uint64]bool
	// shrinks is that more goes than comes: a mailbox is read empty, old marks are swept from a bucket, a log is purged.
	shrinks bool
}

// goesOn has one more message come, and what that ends go: a mailbox's oldest letter is read, and a bucket's key had an older value.
func (k *kept) goesOn() {
	k.last++
	k.index++
	k.holds[k.last] = true
	drops := func() { delete(k.holds, slices.Min(slices.Collect(maps.Keys(k.holds)))) }
	switch k.kind {
	case "mailbox":
		drops()
		k.index++
	case "bucket":
		if delete(k.holds, k.last-100+k.last%7); len(k.holds) > 100 {
			drops()
		}
	}
	if k.shrinks {
		for range map[string]int{"mailbox": 1, "bucket": 2, "event log": 2}[k.kind] {
			drops()
			k.index++
		}
	}
}

// counts is member's copy of it, which lost some, read behind this entry of the log.
func (k *kept) counts(member string, lost map[uint64]bool) streamCopy {
	has := slices.DeleteFunc(slices.Sorted(maps.Keys(k.holds)), func(seq uint64) bool { return lost[seq] })
	c := held(member, uint64(len(has)), k.last+1, k.last)
	if len(has) > 0 {
		c.first = has[0]
	}
	if lost[k.last] {
		c.last = has[len(has)-1]
	}
	c.dropsOnAcks, c.least, c.most = k.kind == "mailbox", k.index, k.index
	return c
}

// WHAT CAN'T BE TOLD YET HOLDS UP NO REAL LOSS: whichever part of whichever stream a copy lost, its readers go at the first look that any
// rule could go by, or at the closer one that begins with it, also while messages come and go before the other's counts or after them. The
// lead of a stream that is no mailbox goes then too, or at the next one. A whole copy gives up neither. ONE MESSAGE ALONE IS HIDDEN BY ONE
// WRITE between the two counts, so here, where one always comes, it shows only where more goes than comes.
//
// THE LAST ONES SHOW ONCE THE STREAM GOES ON: until then the copy may as well be behind. That is no gap: where a member starts with a lower
// end than its raft snapshot names, its server asks the leader for the rest, and where the store still knows its end, the copy lacks a block
// in the middle (nats-server 2.15.4: calculateSyncRequest, newFileStoreWithCreatedAndMode). One that catches up may lack what the log says
// only later to be read, and gives its readers up for that too.
//
// Mutation: wait with any of them for a second look; take what can't be told for whole; or go by the later reading of a mailbox.
func TestEachKindOfLossIsFoundAtOnce(t *testing.T) {
	t.Parallel()
	between := func(from, to uint64) (lost map[uint64]bool) {
		lost = map[uint64]bool{}
		for seq := from; seq <= to; seq++ {
			lost[seq] = true
		}
		return lost
	}
	uses := []struct {
		name          string
		before, after int // What comes before the other member counts, and between that and this one's next reading.
		shrinks       bool
	}{{"at rest", 0, 0, false}, {"in use", 8, 1, false}, {"asked late", 30, 1, false}, {"answered late", 2, 30, false}, {"shrinking, answered late", 2, 30, true}, {"shrinking in use", 8, 1, true}}
	losses := map[string]map[uint64]bool{"nothing": nil, "the first block": between(1, 20), "a block in the middle": between(40, 59),
		"the last ones": between(96, 100), "three single ones": {45: true, 55: true, 80: true}, "a single one": {80: true}, "read already": between(40, 42)}
	never, once := slices.Repeat([]string{"- -"}, len(uses)), "read already" // That one lacks them at the first look alone.
	for kind, found := range map[string]map[string][]string{                 // When the readers go, and when the lead, in each of these uses.
		"mailbox": {
			"nothing":               never,
			"the first block":       {"0s 1m0s", "0s -", "- -", "0s -", "0s -", "0s -"}, // Read before the other one counts, it is lost to nobody.
			"a block in the middle": {"0s 1m0s", "0s -", "250ms -", "0s -", "0s -", "0s -"},
			"the last ones":         {"- -", "250ms -", "250ms -", "1m0s -", "250ms -", "250ms -"},
			"three single ones":     {"0s 1m0s", "250ms -", "250ms -", "0s -", "1s -", "250ms -"},
			"a single one":          {"0s 1m0s", "- -", "- -", "- -", "1s -", "1s -"},
			once:                    {"0s -", "250ms -", "250ms -", "0s -", "- -", "250ms -"},
		},
		"bucket": {
			"nothing":               never,
			"the first block":       {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "0s 0s", "- -"}, // Swept before the other one counts.
			"a block in the middle": {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "0s 0s", "0s 0s"},
			"the last ones":         {"- -", "0s 0s", "0s 0s", "1m0s 1m5s", "250ms 250ms", "250ms 250ms"},
			"three single ones":     {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "1s 1s", "250ms 250ms"},
			"a single one":          {"0s 0s", "- -", "- -", "- -", "1s 1s", "1s 1s"},
		},
		"event log": {
			"nothing":               never,
			"the first block":       {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "0s -", "0s 0s"},
			"a block in the middle": {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "0s -", "0s 0s"},
			"the last ones":         {"- -", "0s 0s", "0s 0s", "1m0s 1m5s", "250ms 250ms", "250ms 250ms"},
			"three single ones":     {"0s 0s", "0s 0s", "0s 0s", "0s 5s", "1s 1s", "250ms 250ms"},
			"a single one":          {"0s 0s", "0s 5s", "0s 5s", "0s 5s", "1s 1s", "1s 1s"},
		},
	} {
		for loss, want := range found {
			for n, use := range uses {
				readers, lead := "-", "-"
				goes := func(what *string, at time.Duration, now bool) {
					if now && *what == "-" {
						*what = at.String()
					}
				}
				k, lost := &kept{kind: kind, last: 100, index: 500, holds: between(1, 100), shrinks: use.shrinks}, losses[loss]
				goesOn := func(times int) {
					for range times {
						if k.goesOn(); len(k.holds) < 30 { // A burst comes, and the copies hold it alike.
							for range 100 {
								k.last++
								k.index++
								k.holds[k.last] = true
							}
						}
					}
				}
				r, p := recordOf("a"), pair{"S", idOf("b")}
				for at := time.Duration(0); at < 5*lookEvery; {
					now := noon.Add(at)
					r.before = copies(k.counts("a", lost), true)
					goesOn(use.before)
					theirs := copies(k.counts("b", nil), false)
					goesOn(use.after)
					hand, _ := r.look(copies(k.counts("a", lost), true), theirs, now)
					goes(&readers, at, len(r.giveUp(now)) > 0)
					goes(&lead, at, len(hand) > 0)
					if _, undecided := r.undecided[p]; undecided {
						for n, after := 1, closeEvery; after < closeFor && readers == "-"; n, after = n+1, after+closeEvery {
							before := k.counts("a", lost)
							if n%4 != 0 { // Now and then nothing moves while one is asked.
								goesOn(1)
							}
							theirs := k.counts("b", nil)
							hand, lacks := r.lacksCloser(p, copies(k.counts("a", lost), true)["S"], before, theirs, now.Add(after))
							goes(&readers, at+after, lacks)
							goes(&lead, at+after, len(hand) > 0)
						}
					}
					if loss == once {
						lost = nil
					}
					if r.unsettled(now.Add(relookEvery)) {
						at += relookEvery
					} else {
						at += lookEvery
					}
				}
				if got := readers + " " + lead; got != want[n] {
					t.Errorf("a %s that lost %s, %s: readers and lead go after %q, want %q", kind, loss, use.name, got, want[n])
				}
			}
		}
	}
}
