package engine

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// A PERSON WHOSE MESSAGE WAITS behind a seat's running work is told why, once
// per message and reason, on the conversation's queued indicator.

// The lines a waiting person is told ([Engine.tellWaiting]), beside the seat's
// name, as the queued indicator reads.
const runsAfterLine = "is working on other work; this runs after it"

// takesNoMoreLine is why a comment on a run's work waits where the run's record
// took no more ([refusalRule]).
const takesNoMoreLine = "takes no more messages on the work it is doing; this runs after it"

// heldLine is why a message waits on a seat whose mail is held ([Engine.mailHeld]).
const heldLine = "is paused; this waits until its work goes on"

// waitsTold is what each waiting wake was told, by seat and wake, so a person
// is told each reason once however often the seat's inbox is read; forgotten
// once the wake runs or joins ([Engine.settleWaiting]).
type waitsTold struct {
	mu   sync.Mutex
	told map[string]string
}

// tell reports whether why is news for wake of handle, and remembers it.
func (t *waitsTold) tell(handle, wake, why string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := handle + "\x00" + wake
	if t.told[key] == why {
		return false
	}
	if t.told == nil {
		t.told = map[string]string{}
	}
	t.told[key] = why
	return true
}

// forget drops what wakes of handle were told.
func (t *waitsTold) forget(handle string, wakes []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, wake := range wakes {
		delete(t.told, handle+"\x00"+wake)
	}
}

// seats are those with a wake that was told why last.
func (t *waitsTold) seats(why string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var seats []string
	for key, told := range t.told {
		if handle, _, _ := strings.Cut(key, "\x00"); told == why {
			seats = append(seats, handle)
		}
	}
	slices.Sort(seats)
	return slices.Compact(seats)
}

// forgetSeat drops what every wake of handle was told: the node no longer
// runs the seat, and its indicators came down with it.
func (t *waitsTold) forgetSeat(handle string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key := range t.told {
		if strings.HasPrefix(key, handle+"\x00") {
			delete(t.told, key)
		}
	}
}

// first reports whether wake of handle was told no reason yet, and remembers
// why where it was not: a reason already told stands.
func (t *waitsTold) first(handle, wake, why string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := handle + "\x00" + wake
	if _, told := t.told[key]; told {
		return false
	}
	if t.told == nil {
		t.told = map[string]string{}
	}
	t.told[key] = why
	return true
}

// tellWaiting tells the person who wrote ev, wake waiting behind handle's
// running work, that it runs after that work ([runsAfterLine]), once per wake,
// on the conversation's queued indicator ([notify.Statuses.Explain]). Only a
// person's message, the one a queued line is drawn for.
func (e *Engine) tellWaiting(ctx context.Context, handle string, ev *events.Event, wake string, person bool) {
	e.explainWait(ctx, handle, ev, wake, person, runsAfterLine, e.waitsTold.tell)
}

// tellHeld tells the person who wrote ev, waiting on handle's held inbox, that it
// is paused ([heldLine]), once per pause. Not where this node has yet to read
// whether it is, which is over in a moment.
func (e *Engine) tellHeld(ctx context.Context, handle string, ev *events.Event, person bool) {
	_, known := e.pauseOfHandle(handle)
	if _, holdKnown := e.companyHeld(); !known || !holdKnown {
		return
	}
	e.explainWait(ctx, handle, ev, ev.ID.String(), person, heldLine, e.waitsTold.tell)
}

// explainWait is [Engine.tellWaiting] where news says why is news for wake.
func (e *Engine) explainWait(ctx context.Context, handle string, ev *events.Event, wake string, person bool,
	why string, news func(handle, wake, why string) bool) {
	if ev == nil || !person {
		return
	}
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok || n == nil || !news(handle, wake, why) {
		return
	}
	e.Status().Explain(context.WithoutCancel(ctx), handle, wake, n.Metadata, why)
}
