package jetstreamtest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A SERVER THAT MAY STORE LESS THAN ITS STREAMS MAY TAKE REFUSES EVERY CHANGE OF THEM FOR ITSELF, though it needs no room for it: the others
// take it, and that server runs its copy on as it was. Once it restarts it doesn't open that copy again, while the ones that nobody
// changed go on. It takes the same change once more as soon as it has the room, and what it missed once it starts with enough. WHAT THE
// FLEET'S SETTINGS GO BY (internal/engine) is that each server says all of this of itself: of the one that refused and the one that leads
// the stream, which both answer, whoever asked hears whichever is first.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: leave out what a member says of its own copy's age; or count what a server has promised with what it stores.
func TestAServerThatPromisedTooMuchTakesNoChange(t *testing.T) {
	const aged, beside, capped = "CREWLET_AGED", "CREWLET_BESIDE", "CREWLET_CAPPED"
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	asked := leaderOf(t, c) // Which has to have the room itself, or it refuses a change for them all.
	short := (asked + 1) % len(c.Servers)
	broker, name := c.Client(t, asked), c.Configs[short].ServerName
	_, api := memberAPI(t, c, asked)
	for stream, most := range map[string]int64{aged: -1, beside: -1, capped: 2 << 30} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: 3,
			MaxAge: 48 * time.Hour, MaxBytes: most}); err != nil {
			t.Fatal(err)
		}
	}
	say := func(stream string) uint64 {
		t.Helper()
		ack, err := api.Publish(t.Context(), stream, []byte("said"), jetstream.WithRetryAttempts(50))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	// its is what the short server says of itself, and whether every other's copy of aged is kept for age.
	its := func(age time.Duration) (shortcopy.Member, bool) {
		stores, err := c.Servers[asked].Stores(t.Context())
		at := slices.IndexFunc(stores, func(m shortcopy.Member) bool { return m.Node == name })
		if err != nil || at < 0 {
			return shortcopy.Member{}, false
		}
		others := slices.DeleteFunc(slices.Clone(stores), func(m shortcopy.Member) bool { return m.Node == name })
		return stores[at], len(others) == 2 && !slices.ContainsFunc(others, func(m shortcopy.Member) bool { return m.Copies[aged].MaxAge != age })
	}
	// starts has it start with so much room, and waits until it has what was just written beside.
	starts := func(room int64) {
		t.Helper()
		c.StopMember(short)
		c.RestartMemberWith(t, short, func(cfg *js.Config) { cfg.StoreMaxBytes = room })
		last := say(beside)
		eventually(t, time.Minute, "its copy of the other stream going on", func() bool {
			is, _ := its(0)
			return is.Copies[beside].Last >= last
		})
	}
	change := func(age time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := broker.SetStreamAge(ctx, aged, age, false); err != nil && !errors.Is(err, js.ErrInsufficientStorage) {
			t.Fatalf("keeping what it holds for %s ends with %v", age, err)
		}
	}
	kept := func(what string, runs, others time.Duration) {
		t.Helper()
		eventually(t, time.Minute, what, func() bool {
			is, there := its(others)
			own, open := is.Copies[aged]
			return there && open && own.MaxAge == runs
		})
	}

	say(aged)
	kept("three copies kept alike", 48*time.Hour, 48*time.Hour)
	starts(1 << 30)
	if is, _ := its(0); is.Limit != 1<<30 || is.Reserved < 2<<30 || is.Copies[aged].MaxAge != 48*time.Hour {
		t.Fatalf("back with less room it says %+v, want that its streams may take more, and its copy as it was", is)
	}
	change(24 * time.Hour)
	kept("the others alone taking a shorter age", 48*time.Hour, 24*time.Hour)

	starts(1 << 30)
	eventually(t, time.Minute, "its copy closed that it refused the change of, and the other two open", func() bool {
		is, _ := its(0)
		_, open := is.Copies[aged]
		_, beside := is.Copies[beside]
		return !open && beside && is.Copies[capped].MaxAge == 48*time.Hour
	})
	starts(16 << 30)
	kept("its copy open as the others' are once it has the room", 24*time.Hour, 24*time.Hour)

	starts(1 << 30)
	change(12 * time.Hour)
	kept("the others alone taking another age", 24*time.Hour, 12*time.Hour)
	if err := api.DeleteStream(t.Context(), capped); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Minute, "it having the room without a start", func() bool {
		is, _ := its(0)
		return is.Limit == 1<<30 && is.Reserved <= is.Limit
	})
	change(12 * time.Hour)
	kept("it taking the same once it has the room", 12*time.Hour, 12*time.Hour)
}

// A STREAM IS MADE LARGER BY EACH OF ITS SERVERS FOR ITSELF, and one that lacks the room refuses it alone: the others take it, so by its
// leader the stream has the size, while that one's copy goes on with the one that it had. It takes the same size once more as soon as it has
// the room. THE FLEET'S SETTINGS go by what each says that its own copy may take (internal/engine).
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: leave out what a member says that its own copy may take.
func TestALargerStreamIsTakenByEachServerForItself(t *testing.T) {
	const grows, beside, gib = "CREWLET_GROWS", "CREWLET_BESIDE", int64(1 << 30)
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	asked := leaderOf(t, c) // Which has to have the room itself, or it refuses the size for them all.
	small := (asked + 1) % len(c.Servers)
	broker, name := c.Client(t, asked), c.Configs[small].ServerName
	_, api := memberAPI(t, c, asked)
	for _, stream := range []string{grows, beside} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: 3,
			MaxBytes: gib}); err != nil {
			t.Fatal(err)
		}
	}
	// each waits until the small server says that its own copy may take own, and every other that its one may take others.
	each := func(what string, own, others int64) {
		t.Helper()
		eventually(t, time.Minute, what, func() bool {
			stores, err := c.Servers[asked].Stores(t.Context())
			alike := 0
			for _, m := range stores {
				want := others
				if m.Node == name {
					want = own
				}
				if m.Copies[grows].MaxBytes == want {
					alike++
				}
			}
			return err == nil && alike == len(c.Servers)
		})
	}
	size := func(bytes int64) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := broker.SetStreamSize(ctx, grows, uint64(bytes), false); err != nil && !errors.Is(err, js.ErrInsufficientStorage) {
			t.Fatalf("letting it hold %d bytes ends with %v", bytes, err)
		}
	}

	each("three copies made alike", gib, gib)
	c.StopMember(small)
	c.RestartMemberWith(t, small, func(cfg *js.Config) { cfg.StoreMaxBytes = 3 * gib })
	each("its copy open again", gib, gib)
	size(5 * gib / 2)
	each("the others alone taking the larger size", gib, 5*gib/2)
	if err := api.DeleteStream(t.Context(), beside); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Minute, "it having the room", func() bool {
		stores, err := c.Servers[asked].Stores(t.Context())
		at := slices.IndexFunc(stores, func(m shortcopy.Member) bool { return m.Node == name })
		return err == nil && at >= 0 && stores[at].Limit == 3*gib && stores[at].Reserved == gib
	})
	size(5 * gib / 2)
	each("it taking the same once it has the room", 5*gib/2, 5*gib/2)
}
