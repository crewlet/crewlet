package coordtest

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- platform mail ------------------------------------------------------- //

const mailDeadlineAfter = 7 * 24 * time.Hour

func platformMail(key string) coord.PlatformMail {
	return coord.PlatformMail{Key: key, Template: "invitation", Sealed: "enc:v1:k:sealed",
		DeadlineAfter: mailDeadlineAfter}
}

// queueRead queues m and reads it back, as a node reads a mail before its
// update: a write's answer carries no stamp of the register's to carry forward.
func queueRead(h *fleetHarness, m coord.PlatformMail) coord.PlatformMail {
	h.t.Helper()
	if _, won, err := h.f.QueuePlatformMail(h.ctx, m); err != nil || !won {
		h.t.Fatalf("queue %s: won %v, %v", m.Key, won, err)
	}
	read, found, err := h.f.PlatformMail(h.ctx, m.Key)
	if err != nil || !found {
		h.t.Fatalf("read %s back: found %v, %v", m.Key, found, err)
	}
	return read
}

var platformMailCases = []fleetCase{{
	// THE PROMISE THE RECORD EXISTS FOR: every node that finds one mail due
	// claims its attempt at once, and exactly one of them sends it.
	name: "of any number of updates at one mail's version, one wins",
	fn: func(h *fleetHarness) {
		queued := queueRead(h, platformMail("inv-a"))
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				attempt := queued
				attempt.Attempts++
				attempt.NextAfter = time.Minute
				_, won, err := h.f.UpdatePlatformMail(h.ctx, attempt)
				if err != nil {
					h.t.Errorf("UpdatePlatformMail: %v", err)
				}
				if won {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			h.t.Errorf("%d updates won, want exactly one", wins.Load())
		}
	},
}, {
	// A QUEUED MAIL IS NEVER REPLACED by queueing its key again: the first
	// one holds, as the hook's own dedupe does.
	name: "queueing a key again hands back the mail already queued",
	fn: func(h *fleetHarness) {
		first, won, err := h.f.QueuePlatformMail(h.ctx, platformMail("inv-a"))
		if err != nil || !won || first.Version == 0 {
			h.t.Fatalf("first = %+v, won %v, %v", first, won, err)
		}
		again := platformMail("inv-a")
		again.Sealed = "enc:v1:k:other"
		held, won, err := h.f.QueuePlatformMail(h.ctx, again)
		if err != nil || won || held.Sealed != first.Sealed || held.Version != first.Version {
			h.t.Errorf("queueing again = %+v, won %v, %v; want the first mail", held, won, err)
		}
	},
}, {
	// A MAIL THAT LEFT THE QUEUE IS NEVER WRITTEN BACK by a node that read it
	// before: an update or a delete holds only at the version read.
	name: "an update and a delete hold only at the version read",
	fn: func(h *fleetHarness) {
		first := queueRead(h, platformMail("inv-a"))
		next := first
		next.Attempts, next.Answer = 1, 503
		moved, won, err := h.f.UpdatePlatformMail(h.ctx, next)
		if err != nil || !won || moved.Attempts != 1 || moved.Answer != 503 || moved.Version == first.Version {
			h.t.Fatalf("an update at the version read = %+v, won %v, %v", moved, won, err)
		}
		if _, won, err := h.f.UpdatePlatformMail(h.ctx, next); err != nil || won {
			h.t.Errorf("an update at a stale version = %v, %v; want it refused", won, err)
		}
		if gone, err := h.f.DeletePlatformMail(h.ctx, first); err != nil || gone {
			h.t.Errorf("a delete at a stale version = %v, %v; want it refused", gone, err)
		}
		if gone, err := h.f.DeletePlatformMail(h.ctx, moved); err != nil || !gone {
			h.t.Errorf("a delete at the version read = %v, %v; want it taken", gone, err)
		}
		if _, won, err := h.f.UpdatePlatformMail(h.ctx, moved); err != nil || won {
			h.t.Errorf("an update of a removed mail = %v, %v; want it refused, not written back", won, err)
		}
		if all, err := h.f.ListPlatformMail(h.ctx); err != nil || len(all) != 0 {
			h.t.Errorf("a removed mail still lists: %+v, %v", all, err)
		}
		if _, won, err := h.f.QueuePlatformMail(h.ctx, platformMail("inv-a")); err != nil || !won {
			h.t.Errorf("queueing a removed key again = %v, %v; want it queued", won, err)
		}
	},
}, {
	// A READ AND A COUNT ARE OF THE LIVE QUEUE: a removed mail is neither read
	// nor counted, so a cap held by the count frees its place at once.
	name: "one mail reads by its key and the queue counts its live mail",
	fn: func(h *fleetHarness) {
		if n, err := h.f.CountPlatformMail(h.ctx); err != nil || n != 0 {
			h.t.Fatalf("an empty queue counts %d, %v", n, err)
		}
		var queued []coord.PlatformMail
		for _, key := range []string{"inv-a", "inv-b", "inv-c"} {
			m, _, err := h.f.QueuePlatformMail(h.ctx, platformMail(key))
			if err != nil {
				h.t.Fatalf("queue %s: %v", key, err)
			}
			queued = append(queued, m)
		}
		if gone, err := h.f.DeletePlatformMail(h.ctx, queued[1]); err != nil || !gone {
			h.t.Fatalf("delete inv-b: %v %v", gone, err)
		}
		if n, err := h.f.CountPlatformMail(h.ctx); err != nil || n != 2 {
			h.t.Errorf("the queue counts %d (%v), want the two live mails", n, err)
		}
		read, found, err := h.f.PlatformMail(h.ctx, "inv-c")
		if err != nil || !found || read.Key != "inv-c" || read.Version != queued[2].Version {
			h.t.Errorf("PlatformMail(inv-c) = %+v (found %v, %v)", read, found, err)
		}
		if _, found, err := h.f.PlatformMail(h.ctx, "inv-b"); err != nil || found {
			h.t.Errorf("a removed mail still reads (found %v, %v)", found, err)
		}
	},
}, {
	name: "every mail is its own record, listed by key",
	fn: func(h *fleetHarness) {
		for _, key := range []string{"inv-b", "inv-a:1"} {
			if _, _, err := h.f.QueuePlatformMail(h.ctx, platformMail(key)); err != nil {
				h.t.Fatalf("queue %s: %v", key, err)
			}
		}
		all, err := h.f.ListPlatformMail(h.ctx)
		if err != nil || len(all) != 2 || all[0].Key != "inv-a:1" || all[1].Key != "inv-b" {
			h.t.Fatalf("ListPlatformMail = %+v, %v; want inv-a:1 then inv-b", all, err)
		}
		if all[0].DeadlineAfter != mailDeadlineAfter || all[0].QueuedAt.IsZero() || all[0].Version == 0 {
			h.t.Errorf("a listed mail lost its fields: %+v", all[0])
		}
	},
}, {
	// THE SHAPES ARE THE GUARD: no sentence reaches the fleet's store through a
	// field that was meant to hold a key or a template's name.
	name: "a platform mail that is not the promised shape is refused and leaves nothing",
	fn: func(h *fleetHarness) {
		mutate := func(change func(*coord.PlatformMail)) coord.PlatformMail {
			m := platformMail("inv-a")
			change(&m)
			return m
		}
		for name, bad := range map[string]coord.PlatformMail{
			"words as a key":      mutate(func(m *coord.PlatformMail) { m.Key = "an invitation" }),
			"a long key":          mutate(func(m *coord.PlatformMail) { m.Key = strings.Repeat("k", 129) }),
			"words as a template": mutate(func(m *coord.PlatformMail) { m.Template = "Invitation mail" }),
			"no sealed body":      mutate(func(m *coord.PlatformMail) { m.Sealed = "" }),
			"a long sealed body": mutate(func(m *coord.PlatformMail) {
				m.Sealed = strings.Repeat("s", coord.MaxPlatformMailSealedBytes+1)
			}),
			"no deadline":          mutate(func(m *coord.PlatformMail) { m.DeadlineAfter = 0 }),
			"a next attempt past":  mutate(func(m *coord.PlatformMail) { m.NextAfter = -time.Second }),
			"a queued instant":     mutate(func(m *coord.PlatformMail) { m.QueuedAt = coord.StoredOn[coord.InPositions](time.Now()) }),
			"negative attempts":    mutate(func(m *coord.PlatformMail) { m.Attempts = -1 }),
			"an answer not a code": mutate(func(m *coord.PlatformMail) { m.Answer = 42 }),
		} {
			if _, _, err := h.f.QueuePlatformMail(h.ctx, bad); err == nil {
				h.t.Errorf("QueuePlatformMail with %s was accepted", name)
			}
		}
		if all, _ := h.f.ListPlatformMail(context.WithoutCancel(h.ctx)); len(all) != 0 {
			h.t.Errorf("a refused mail left %+v behind", all)
		}
	},
}, {
	// THE QUEUED INSTANT IS THE REGISTER'S, ONCE (ADR-0208): read as the
	// first revision's stamp, carried forward unchanged by every update after
	// a jump of the register's clock, and an update that drops it is refused.
	//
	// Mutation: resolve a zero QueuedAt to each revision's stamp instead of
	// the first's (drop the copy-forward), and the carried instant moves.
	name: "a mail's queued instant is its first revision's stamp, carried forward",
	fn: func(h *fleetHarness) {
		first := queueRead(h, platformMail("inv-a"))
		if first.QueuedAt.IsZero() || !first.QueuedAt.Equal(first.StoredAt) {
			h.t.Fatalf("a queued mail reads queued %v, stamped %v; want its first stamp for both",
				first.QueuedAt, first.StoredAt)
		}
		h.jump(time.Hour)
		next := first
		next.Attempts = 1
		if _, won, err := h.f.UpdatePlatformMail(h.ctx, next); err != nil || !won {
			h.t.Fatalf("update: won %v, %v", won, err)
		}
		read, _, err := h.f.PlatformMail(h.ctx, "inv-a")
		if err != nil || !read.QueuedAt.Equal(first.QueuedAt) || read.StoredAt.Before(first.StoredAt) {
			h.t.Errorf("after an update: queued %v stamped %v (%v); want queued %v carried and a later stamp",
				read.QueuedAt, read.StoredAt, err, first.QueuedAt)
		}
		dropped := read
		dropped.QueuedAt = coord.Stored[coord.InPositions]{}
		if _, won, err := h.f.UpdatePlatformMail(h.ctx, dropped); err == nil || won {
			h.t.Errorf("an update without its queued instant: won %v, %v; want it refused", won, err)
		}
	},
}, {
	// A MAIL FALLS DUE AND EXPIRES ON THE REGISTER'S CLOCK: its next attempt
	// and its deadline each count from the register's stamp, against the
	// register's clock now, each at its whole duration and not before.
	//
	// Mutation: judge StoodFor by `>` rather than `>=`, or read either against
	// a clock other than the register's, and a step is red.
	name: "a mail falls due and expires on the register's clock",
	fn: func(h *fleetHarness) {
		m := platformMail("inv-a")
		m.DeadlineAfter, m.NextAfter = time.Hour, 30*time.Minute
		read := queueRead(h, m)
		for _, step := range []struct {
			jump         time.Duration
			due, expired bool
		}{{0, false, false}, {30 * time.Minute, true, false}, {30 * time.Minute, true, true}} {
			h.jump(step.jump)
			now, err := coord.ReadStoreNow[coord.InPositions](h.ctx, h.f)
			if err != nil {
				h.t.Fatalf("read the register's clock: %v", err)
			}
			if read.Due(now) != step.due || read.Expired(now) != step.expired {
				h.t.Errorf("after %s more: due %v (in %s), expired %v; want %v, %v", step.jump,
					read.Due(now), read.DueIn(now), read.Expired(now), step.due, step.expired)
			}
		}
	},
}}
