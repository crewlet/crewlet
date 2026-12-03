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

var mailQueuedAt = time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)

func platformMail(key string) coord.PlatformMail {
	return coord.PlatformMail{Key: key, Template: "invitation", Sealed: "enc:v1:k:sealed",
		QueuedAt: mailQueuedAt, Deadline: mailQueuedAt.Add(7 * 24 * time.Hour), NextAt: mailQueuedAt}
}

var platformMailCases = []fleetCase{{
	// THE PROMISE THE RECORD EXISTS FOR: every node that finds one mail due
	// claims its attempt at once, and exactly one of them sends it.
	name: "of any number of updates at one mail's version, one wins",
	fn: func(h *fleetHarness) {
		queued, won, err := h.f.QueuePlatformMail(h.ctx, platformMail("inv-a"))
		if err != nil || !won {
			h.t.Fatalf("queue = %+v, won %v, %v", queued, won, err)
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				attempt := queued
				attempt.Attempts++
				attempt.NextAt = mailQueuedAt.Add(time.Minute)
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
		first, _, err := h.f.QueuePlatformMail(h.ctx, platformMail("inv-a"))
		if err != nil {
			h.t.Fatalf("queue: %v", err)
		}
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
		if !all[0].Deadline.Equal(mailQueuedAt.Add(7*24*time.Hour)) || all[0].Version == 0 {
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
			"a deadline passed":    mutate(func(m *coord.PlatformMail) { m.Deadline = m.QueuedAt }),
			"no next instant":      mutate(func(m *coord.PlatformMail) { m.NextAt = time.Time{} }),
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
}}
