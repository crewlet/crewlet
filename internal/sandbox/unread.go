package sandbox

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/backoff"
)

// MAIL WAITS FOR THE COORDINATION STORE TO ANSWER, aside under a key of its own and spending
// nothing. Deferred or NAKed instead, each try would spend a delivery, and a few minutes of
// silence retire a message with nothing wrong in it. THE NODE ASKS ITSELF, one question of a
// wait at a time, so a silent store is asked once a look whatever the seat has waiting, and
// WHAT ENDS A WAIT IS THE TIMER ALONE, never new mail: a full list takes none
// ([queue.MaxAside]), and a wait that needed some would never end.
//
// A seat may have one wait of each [unreadKind], apart from each other: the runs' holds its
// inbox, which a meet's must not, and an answer to one says nothing of the other.

// unreadKind is what a wait's questions are about.
type unreadKind string

const (
	// unreadRuns is for the seat's runs to be read. Its inbox is HELD: any delivery may be work
	// one of them is on, so none starts beside them until the store says.
	unreadRuns unreadKind = "runs"
	// unreadMeets is for the records of the meets whose messages wait, the inbox flowing: a
	// meet's silence is nobody else's.
	unreadMeets unreadKind = "meets"
)

// lines names the log lines a wait begins and ends with.
func (w unreadKind) lines() (begins, ends string) {
	if w == unreadMeets {
		return "sandbox_seat_meets_unread", "sandbox_seat_meets_read"
	}
	return "sandbox_seat_runs_unread", "sandbox_seat_runs_read"
}

// UnreadKey is the key a delivery waits aside under until its seat's runs can be read
// ([Coordinator.AwaitRuns]). It is no run's and no conversation's, as [EmailKey] is.
const UnreadKey = "node/runs-unread"

// unreadMeetPrefix begins [UnreadMeetKey].
const unreadMeetPrefix = "node/meet-unread/"

// UnreadMeetKey is the key the messages of meet wait aside under until what decides them can
// be read ([Coordinator.AwaitMeet]): one a meet, so that one which answers has its own handed
// back and leaves the others'.
func UnreadMeetKey(meet uuid.UUID) string { return unreadMeetPrefix + meet.String() }

// IsUnreadKey reports whether what waits under key waits for the store to answer, so that it
// was not decided.
func IsUnreadKey(key string) bool {
	return key == UnreadKey || strings.HasPrefix(key, unreadMeetPrefix)
}

// IsMeetKey reports whether what waits under key may be a meet's messages: until what decides
// them can be read ([UnreadMeetKey]), or for their run ([MeetWordKey]).
func IsMeetKey(key string) bool {
	return strings.HasPrefix(key, unreadMeetPrefix) || strings.HasPrefix(key, meetWordPrefix)
}

// unreadWait names one seat's wait.
type unreadWait struct {
	handle string
	of     unreadKind
}

// unread is one seat's wait. It is kept once the store answered until a delivery was decided
// ([Coordinator.decided]): what that reads besides, or has to write, may go unanswered still,
// and the next look then comes later than the last. Mail handed back may decide nothing for it
// too, its run ended or its seat's router ahead of it: the wait is over then all the same, once
// its answer is older than a look ever waits ([answerRetryCeiling]).
type unread struct {
	since time.Time
	// answered is when a question of it last was.
	answered time.Time
	tries    int
	// about is its questions, the one a look asks first at the front.
	about []*question
	// asking says that a look is out at the store: it arms the next itself.
	asking bool
	stop   func() bool
}

// question is what the mail under key waits to have answered: ask's error is the silence.
type question struct {
	key string
	ask func(context.Context) error
	// waiting says that mail waits for it, false from its answer on.
	waiting bool
}

// of is u's question under key, nil for none.
func (u *unread) of(key string) *question {
	if i := slices.IndexFunc(u.about, func(q *question) bool { return q.key == key }); i >= 0 {
		return u.about[i]
	}
	return nil
}

// last puts q behind u's other questions: the next look begins with the one after it.
func (u *unread) last(q *question) {
	if i := slices.Index(u.about, q); i >= 0 {
		u.about = append(slices.Delete(u.about, i, i+1), q)
	}
}

// waits reports whether any mail of u's waits.
func (u *unread) waits() bool {
	return slices.ContainsFunc(u.about, func(q *question) bool { return q.waiting })
}

// AwaitRuns begins handle's wait for its runs to be read, why saying what was not, or joins
// the one under way. False is a node that hands nothing back, as it stops or no longer has
// the seat: the caller defers.
func (c *Coordinator) AwaitRuns(ctx context.Context, handle string, why error) bool {
	return c.await(ctx, unreadWait{handle, unreadRuns}, UnreadKey, func(ctx context.Context) error {
		_, silent := c.pending.ListActiveForSeat(ctx, handle)
		if count := c.SeatCount(handle); count.Holding == 0 && count.Waiting == 0 {
			return nil // No run left to ask about.
		}
		return silent
	}, why)
}

// AwaitsRuns reports whether handle's mail waits so: a delivery that reaches the seat all the
// same waits with it and asks nothing. It asks again for a hold the queue refused.
func (c *Coordinator) AwaitsRuns(ctx context.Context, handle string) bool {
	c.mu.Lock()
	waits := c.awaitsRunsLocked(handle)
	c.mu.Unlock()
	if waits {
		c.reconcileHold(ctx, handle)
	}
	return waits
}

// awaitsRunsLocked is [Coordinator.AwaitsRuns] under mu.
func (c *Coordinator) awaitsRunsLocked(handle string) bool {
	u := c.unread[unreadWait{handle, unreadRuns}]
	return u != nil && u.waits()
}

// RunsRead says a delivery of handle's was decided, whatever on: a later wait for its runs
// begins anew.
func (c *Coordinator) RunsRead(ctx context.Context, handle string) {
	c.decided(ctx, unreadWait{handle, unreadRuns}, UnreadKey)
}

// AwaitMeet has a message of meet's to handle wait under [UnreadMeetKey] until ask, which
// reads what decides it, is answered, as [Coordinator.AwaitRuns] does for its runs.
func (c *Coordinator) AwaitMeet(ctx context.Context, handle string, meet uuid.UUID,
	ask func(context.Context) error, why error) bool {

	return c.await(ctx, unreadWait{handle, unreadMeets}, UnreadMeetKey(meet), ask, why)
}

// AwaitsMeet reports whether messages of meet's to handle wait so: a later one waits behind
// them, in the meet's order, and asks nothing.
func (c *Coordinator) AwaitsMeet(handle string, meet uuid.UUID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.unread[unreadWait{handle, unreadMeets}]
	if u == nil {
		return false
	}
	q := u.of(UnreadMeetKey(meet))
	return q != nil && q.waiting
}

// WaitingMeets is the keys ([UnreadMeetKey]) of the meets with messages to handle that wait so, or
// that are on their way back to its inbox: what a reader of the inbox can't see there, and so
// must not decide a later message of theirs ahead of.
func (c *Coordinator) WaitingMeets(handle string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var keys []string
	at := unreadWait{handle, unreadMeets}
	if u := c.unread[at]; u != nil {
		for _, q := range u.about {
			if q.waiting {
				keys = append(keys, q.key)
			}
		}
	}
	return append(keys, c.returning[at]...)
}

// returned says the mail under key, which c.returning names, is on its inbox or waits again.
func (c *Coordinator) returned(at unreadWait, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := c.returning[at]
	if i := slices.Index(keys, key); i >= 0 {
		keys = slices.Delete(keys, i, i+1)
	}
	if c.returning[at] = keys; len(keys) == 0 {
		delete(c.returning, at)
	}
}

// MeetRead says a message of meet's to handle was decided: a later silence of its begins anew.
func (c *Coordinator) MeetRead(ctx context.Context, handle string, meet uuid.UUID) {
	c.decided(ctx, unreadWait{handle, unreadMeets}, UnreadMeetKey(meet))
}

// await has the mail under key wait for ask's answer in the wait at, begun here where there is
// none.
func (c *Coordinator) await(ctx context.Context, at unreadWait, key string,
	ask func(context.Context) error, why error) bool {

	if _, held := c.leaseOf(at.handle); !held || c.hold == nil {
		return false
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false
	}
	u := c.unread[at]
	if u != nil && !u.waits() && !u.asking && c.now().Sub(u.answered) > answerRetryCeiling {
		c.dropWaitLocked(at)
		u = nil
	}
	first := u == nil
	if first {
		u = &unread{since: c.now()}
		c.unread[at] = u
	}
	q := u.of(key)
	if q == nil {
		q = &question{key: key}
		u.about = append(u.about, q)
	}
	if !q.waiting {
		q.waiting, q.ask = true, ask
		c.askLaterLocked(at, u)
	}
	c.mu.Unlock()
	if first {
		begins, _ := at.of.lines()
		log.WarnContext(ctx, begins, "agent", at.handle, "key", key,
			"error", why.Error(), "detail", "its mail waits, spending no delivery, until what decides it can be read")
	}
	if at.of == unreadRuns {
		c.reconcileHold(ctx, at.handle)
	}
	return true
}

// decided says a delivery that had the question under key answered was decided. Its wait is
// over with the last of its questions.
func (c *Coordinator) decided(ctx context.Context, at unreadWait, key string) {
	c.mu.Lock()
	u := c.unread[at]
	over := false
	if u != nil {
		u.about = slices.DeleteFunc(u.about, func(q *question) bool { return q.key == key && !q.waiting })
		if over = len(u.about) == 0; over {
			c.dropWaitLocked(at)
		}
	}
	c.mu.Unlock()
	if over {
		_, ends := at.of.lines()
		log.InfoContext(ctx, ends, "agent", at.handle,
			"waited_s", u.answered.Sub(u.since).Seconds())
	}
}

// unreadJitter spreads a seat's looks by a fifth, as the engine's router does its reads
// (routeRetryJitter): evenly spaced, a store that answers for a few seconds in every thirty is
// missed each time.
const unreadJitter = 0.2

// unreadDelay is how long a wait's look comes after tries of them: as far apart as a recorded
// answer's tries ([answerRetryDelay]), spread. A store back after a moment costs the seat a
// second, one silent for long is asked as often as it is for an owed recount.
func unreadDelay(tries int) time.Duration {
	return min(answerRetryCeiling, backoff.Jitter(answerRetryDelay(tries), unreadJitter))
}

// askLaterLocked arms the next look of u, the wait at ([unreadDelay]), unless one is armed, or
// out, which arms it as it ends. The caller holds c.mu.
func (c *Coordinator) askLaterLocked(at unreadWait, u *unread) {
	if c.closed || u.stop != nil || u.asking || !u.waits() {
		return
	}
	u.tries++
	c.inflight.Add(1)
	u.stop = c.after(unreadDelay(u.tries), func() {
		defer c.inflight.Done()
		c.look(at, u)
	})
}

// look asks u's questions in turn, hands back what waits for each that is answered, and STOPS
// AT THE FIRST SILENCE, with which the next look does not begin: a store that says nothing is
// asked once a look, and one question never answered holds up no other's mail past the second.
func (c *Coordinator) look(at unreadWait, u *unread) {
	c.mu.Lock()
	if c.unread[at] != u {
		c.mu.Unlock()
		return
	}
	u.stop = nil
	// ONE ANSWERED BEFORE AND NOT ASKED AGAIN SINCE is over, whoever decided its mail.
	u.about = slices.DeleteFunc(u.about, func(q *question) bool { return !q.waiting })
	due := slices.Clone(u.about)
	c.mu.Unlock()
	if _, held := c.leaseOf(at.handle); !held {
		c.mu.Lock()
		if c.unread[at] == u {
			c.dropWaitLocked(at)
		}
		c.mu.Unlock()
		return
	}
	for _, q := range due {
		if !c.asked(at, u, q) {
			return
		}
	}
	// FOR WHAT BEGAN TO WAIT while the look was out: its own alarm was left to this one.
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unread[at] == u {
		c.askLaterLocked(at, u)
	}
}

// asked puts q to the store and hands back what waits for it, false where the look ends: u is
// over or another look is out, or the store or the queue said no, and the next look is armed.
func (c *Coordinator) asked(at unreadWait, u *unread, q *question) bool {
	c.mu.Lock()
	if c.unread[at] != u || u.asking {
		c.mu.Unlock()
		return false
	}
	if !q.waiting {
		c.mu.Unlock()
		return true // Answered by a look beside this one.
	}
	u.asking = true
	c.mu.Unlock()
	silent := q.ask(c.life)
	// ANSWERED BEFORE THE MAIL IS HANDED BACK: a delivery that arrives meanwhile asks for itself,
	// where one that still joined this wait would be left aside by it.
	c.mu.Lock()
	u.asking = false
	over := c.unread[at] != u
	if !over {
		u.last(q)
		if q.waiting = silent != nil; q.waiting {
			c.askLaterLocked(at, u)
		} else {
			u.answered = c.now()
			c.returning[at] = append(c.returning[at], q.key)
		}
	}
	c.mu.Unlock()
	if over || silent != nil {
		return false
	}
	if _, err := c.HandBack(c.life, at.handle, q.key); err != nil {
		log.WarnContext(c.life, "sandbox_unread_wait_kept", "agent", at.handle, "key", q.key, "error", err.Error(),
			"detail", "the mail stays aside and is handed back at the next try")
		// A WAIT OF ITS OWN where a delivery decided meanwhile ended this one ([Coordinator.decided]).
		c.await(c.life, at, q.key, q.ask, err)
		// ONLY NOW THAT IT WAITS AGAIN: a reader between the two would miss it.
		c.returned(at, q.key)
		return false
	}
	c.returned(at, q.key)
	if c.mailBack != nil {
		c.mailBack(at.handle)
	}
	return true
}

// dropUnreadLocked ends handle's waits, their armed looks cancelled: the seat's release, or the
// node's stop, hands its aside mail back. The caller holds c.mu.
func (c *Coordinator) dropUnreadLocked(handle string) {
	for at := range c.unread {
		if at.handle == handle {
			c.dropWaitLocked(at)
		}
	}
}

// dropWaitLocked ends the wait at, its armed look cancelled. The caller holds c.mu.
func (c *Coordinator) dropWaitLocked(at unreadWait) {
	if u := c.unread[at]; u != nil {
		if u.stop != nil && u.stop() {
			c.inflight.Done()
		}
		delete(c.unread, at)
	}
}
