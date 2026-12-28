package coordtest

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the chat thread-follows -------------------------------------------- //

// follow records reason whatever is held: the store ranks nothing, so the
// cases here are about what it does with a choice, not about which is right.
func (h *fleetHarness) follow(backend, handle, channel, thread, reason string) {
	h.t.Helper()
	got, err := h.f.Follow(h.ctx, backend, handle, channel, thread, h.now(), time.Time{}, overwrite(reason))
	if err != nil {
		h.t.Fatalf("Follow(%s/%s/%s): %v", backend, handle, thread, err)
	}
	if got != reason {
		h.t.Fatalf("Follow(%s/%s/%s) answered %q, want the %q it wrote", backend, handle, thread, got, reason)
	}
}

// overwrite is the choice that writes reason whatever the record holds.
func overwrite(reason string) func(string, bool) string {
	return func(string, bool) string { return reason }
}

func (h *fleetHarness) following(backend, handle, channel, thread string) (string, bool) {
	h.t.Helper()
	reason, ok, err := h.f.Following(h.ctx, backend, handle, channel, thread, h.now())
	if err != nil {
		h.t.Fatalf("Following(%s/%s/%s): %v", backend, handle, thread, err)
	}
	return reason, ok
}

var followCases = []fleetCase{{
	// THE REASON THIS IS COMPANY-WIDE. An inbound chat message is claimed
	// and parsed by ONE node of the fleet, and the next reply in the same
	// thread by whichever node wins that time — so a follow only one node
	// can see is a thread reply that reaches its seat by chance.
	name: "a follow one caller records is visible to every other",
	fn: func(h *fleetHarness) {
		h.follow("slack", "agent-swe", "C0GENERAL", "root-1", "mention")
		reason, ok := h.following("slack", "agent-swe", "C0GENERAL", "root-1")
		if !ok {
			h.t.Fatal("the follow is not readable, so a reply on another node is dropped")
		}
		if reason != "mention" {
			h.t.Fatalf("reason = %q, want the one that was recorded", reason)
		}
	},
}, {
	// A re-assert writes what the CALLER chooses, and the caller chooses
	// against what is held: a seat first pulled into a thread by a
	// collective shout and later named personally follows for the mention,
	// and one named and then shouted at keeps the mention — a ranking the
	// store does not know and must not need to.
	name: "a re-assert writes the reason the caller chose against the record",
	fn: func(h *fleetHarness) {
		var shown []string
		record := func(reason string) func(string, bool) string {
			return func(held string, following bool) string {
				shown = append(shown, fmt.Sprintf("%s/%v", held, following))
				return reason
			}
		}
		at := h.now()
		for _, reason := range []string{"collective", "mention"} {
			got, err := h.f.Follow(h.ctx, "slack", "agent-pm", "C1", "1700.1", at, time.Time{}, record(reason))
			if err != nil {
				h.t.Fatalf("Follow: %v", err)
			}
			if got != reason {
				h.t.Fatalf("Follow answered %q, want the %q chosen", got, reason)
			}
		}
		if want := []string{"/false", "collective/true"}; !slices.Equal(shown, want) {
			h.t.Fatalf("the choice was shown %v, want %v: a fresh thread holds nothing and "+
				"a re-assert is shown what the first wrote", shown, want)
		}
		if reason, _ := h.following("slack", "agent-pm", "C1", "1700.1"); reason != "mention" {
			h.t.Fatalf("reason = %q, want the chosen one", reason)
		}
	},
}, {
	// THE CHOICE IS MADE AGAINST THE RECORD THE WRITE LANDS ON. A choice
	// formed from an earlier read and written blind lands over whatever
	// another node wrote in between, so the reason ends up being the last
	// writer's rather than the one the caller would have kept — and the
	// reason decides whether a reply obliges an answer. Here one node
	// names the seat while seven others shout in the same thread, every
	// one of them keeping a mention it is shown; the mention must survive.
	name: "concurrent re-asserts never write over a reason their choice would keep",
	fn: func(h *fleetHarness) {
		keep := func(asserted string) func(string, bool) string {
			return func(held string, following bool) string {
				if following && held == "mention" {
					return held
				}
				return asserted
			}
		}
		at := h.now()
		var (
			wg    sync.WaitGroup
			once  sync.Once
			named = make(chan struct{})
		)
		name := func() { once.Do(func() { close(named) }) }
		for i, node := range h.nodes(8) {
			wg.Go(func() {
				if i == 0 {
					<-named
					if _, err := node.Follow(h.ctx, "slack", "agent-swe", "C1", "busy", at, time.Time{}, keep("mention")); err != nil {
						h.t.Errorf("Follow(mention): %v", err)
					}
					return
				}
				// The mention goes in while the shouting is under way,
				// and goes in whatever happens to this writer.
				defer name()
				for n := range 10 {
					if i == 1 && n == 2 {
						name()
					}
					if _, err := node.Follow(h.ctx, "slack", "agent-swe", "C1", "busy", at, time.Time{}, keep("collective")); err != nil {
						h.t.Errorf("Follow(collective): %v", err)
						return
					}
				}
			})
		}
		wg.Wait()
		if reason, _ := h.following("slack", "agent-swe", "C1", "busy"); reason != "mention" {
			h.t.Fatalf("reason = %q after a mention raced seven broadcasts, want the mention: "+
				"a broadcast decided before the mention was written over it", reason)
		}
	},
}, {
	// Every segment is part of the identity. Two backends' thread ids come
	// from different namespaces and are not comparable; two seats follow
	// for themselves; and one thread id under two channels is two threads.
	name: "the backend, the seat and the channel are all part of the identity",
	fn: func(h *fleetHarness) {
		h.follow("slack", "agent-swe", "C1", "t-1", "mention")

		if _, ok := h.following("chatlet", "agent-swe", "C1", "t-1"); ok {
			h.t.Error("another backend's thread id read as the same thread")
		}
		if _, ok := h.following("slack", "agent-pm", "C1", "t-1"); ok {
			h.t.Error("one seat's follow answered for another seat")
		}
		if _, ok := h.following("slack", "agent-swe", "C2", "t-1"); ok {
			h.t.Error("the same thread id under another channel read as the same thread")
		}
	},
}, {
	// A KEY IS A SUBJECT TOKEN PATH, and a chat backend's ids are not this
	// engine's to promise about. A separator inside a segment must not be
	// able to compose the key some other segmentation would.
	name: "a separator inside a segment does not collide with another key",
	fn: func(h *fleetHarness) {
		h.follow("slack", "agent-swe", "C1.C2", "t-1", "mention")
		if _, ok := h.following("slack", "agent-swe", "C1", "C2.t-1"); ok {
			h.t.Fatal("two different (channel, thread) pairs composed one key, " +
				"so one seat's follow answers for a thread it never joined")
		}
	},
}, {
	// AN INCOMPLETE IDENTITY IS REFUSED rather than written under a key
	// missing a segment, which would be a record no read could ever find.
	name: "an incomplete identity is refused",
	fn: func(h *fleetHarness) {
		at := h.now()
		for _, missing := range []struct{ backend, handle, thread string }{
			{"", "agent-swe", "t-1"},
			{"slack", "", "t-1"},
			{"slack", "agent-swe", ""},
		} {
			_, err := h.f.Follow(h.ctx, missing.backend, missing.handle, "C1", missing.thread, at, time.Time{}, overwrite("mention"))
			if err == nil {
				h.t.Errorf("a follow with backend=%q handle=%q thread=%q was accepted",
					missing.backend, missing.handle, missing.thread)
			}
		}
	},
}, {
	// A read with an incomplete identity is NOT an error: it is the
	// ordinary shape of a top-level message, where there is no thread.
	name: "reading with no thread reports not following rather than failing",
	fn: func(h *fleetHarness) {
		reason, ok, err := h.f.Following(h.ctx, "slack", "agent-swe", "C1", "", h.now())
		if err != nil {
			h.t.Fatalf("Following with no thread: %v", err)
		}
		if ok || reason != "" {
			h.t.Fatal("a message with no thread read as a followed thread")
		}
	},
}, {
	// A MODULE'S EVENT REACHES THE COMPANY ONCE, so one read answers for every
	// seat: all of them, each with its own reason, and nobody of another
	// thread, channel or backend, whatever bytes the thread's id is written in.
	name: "the followers of a thread are exactly the seats that follow it",
	fn: func(h *fleetHarness) {
		const thread = "https://tracker.example.com/i/7?a=*.b"
		h.follow("tracker", "agent-swe", "item", thread, "mention")
		h.follow("tracker", "agent.pm", "item", thread, "participated")
		h.follow("tracker", "agent-qa", "item", "another", "mention")
		h.follow("tracker", "agent-qa", "other", thread, "mention")
		h.follow("tracker2", "agent-qa", "item", thread, "mention")

		read := func(backend, channel, thread string) map[string]string {
			h.t.Helper()
			got, err := h.f.Followers(h.ctx, backend, channel, thread, h.now())
			if err != nil {
				h.t.Fatalf("Followers(%q, %q, %q): %v", backend, channel, thread, err)
			}
			return got
		}
		want := map[string]string{"agent-swe": "mention", "agent.pm": "participated"}
		if got := read("tracker", "item", thread); !maps.Equal(got, want) {
			h.t.Errorf("the thread's followers are %v, want %v", got, want)
		}
		for _, none := range [][3]string{
			{"tracker", "item", "nobody's"}, {"tracker", "item", "*"}, {"tracker", "*", thread},
			{"", "item", thread}, {"tracker", "", thread}, {"tracker", "item", ""},
		} {
			if got := read(none[0], none[1], none[2]); len(got) != 0 {
				h.t.Errorf("the followers of %q are %v, want nobody", none, got)
			}
		}
	},
}, {
	// A FOLLOW CAN SAY WHEN IT ENDS, for one that is shorter than the bucket keeps anybody.
	// Its record outlives it, so every read and the choice of the next write are held to it.
	name: "a follow that says when it ends is over then, and a longer one is never cut short",
	fn: func(h *fleetHarness) {
		start := h.now()
		day := func(n int) time.Time { return start.Add(time.Duration(n) * 24 * time.Hour) }
		var shown []string
		follow := func(seat string, at, until time.Time) {
			h.t.Helper()
			_, err := h.f.Follow(h.ctx, "tracker", seat, "item", "7", at, until, func(held string, following bool) string {
				shown = append(shown, fmt.Sprintf("%s/%v", held, following))
				return "participated"
			})
			if err != nil {
				h.t.Fatalf("Follow: %v", err)
			}
		}
		wantAt := func(at time.Time, want ...string) {
			h.t.Helper()
			all, err := h.f.Followers(h.ctx, "tracker", "item", "7", at)
			if err != nil {
				h.t.Fatalf("Followers: %v", err)
			}
			if got := slices.Sorted(maps.Keys(all)); !slices.Equal(got, want) {
				h.t.Errorf("on day %v the followers are %v, want %v", at.Sub(start).Hours()/24, got, want)
			}
			for _, seat := range []string{"always", "later", "week"} {
				_, ok, err := h.f.Following(h.ctx, "tracker", seat, "item", "7", at)
				if err != nil || ok != slices.Contains(want, seat) {
					h.t.Errorf("on day %v %s follows: %v, %v", at.Sub(start).Hours()/24, seat, ok, err)
				}
			}
		}
		follow("week", day(0), day(7))
		follow("later", day(0), day(30))
		follow("later", day(1), day(8)) // An end before the one it has.
		follow("always", day(0), time.Time{})
		follow("always", day(1), day(8))
		wantAt(day(7).Add(-time.Second), "always", "later", "week")
		wantAt(day(7), "always", "later")
		wantAt(day(8), "always", "later")
		wantAt(day(30), "always")

		shown = nil
		follow("week", day(8), day(9))
		if want := []string{"/false"}; !slices.Equal(shown, want) {
			h.t.Errorf("the choice over a follow that ended was shown %v, want %v", shown, want)
		}
		wantAt(day(8), "always", "later", "week")
		if got := coord.FollowUntil(day(1), day(2)); !got.Equal(day(2)) {
			h.t.Errorf("a follow until day 1 asserted until day 2 ends at %v", got)
		}
	},
}}
