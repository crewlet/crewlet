package jetstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

const (
	// answersTerm bounds how long a stop waits, once for all its consumers, for
	// the broker to have taken what this client answered ([Queue.awaitAnswers]),
	// and a fetch for what was handed back before it. A broker that is there takes
	// about a millisecond, a starved one tens of them; what runs into the bound is
	// one that has gone, which must not hold a drain.
	answersTerm = 2 * time.Second

	// answerUnheard is how long an answer waits for the broker's word before it
	// counts as unheard. Moving every consumer's leader under a hundred seats, a
	// reply took a second at the slowest.
	answerUnheard = 2 * time.Second

	// An answer nobody was there to take is sent again after answerPauseFirst, and
	// after twice as long each time up to answerPauseMost: a lead handed over is
	// back within the first few, an election takes five seconds, eleven at most.
	answerPauseFirst = 250 * time.Millisecond
	answerPauseMost  = 2 * time.Second

	// repeatRoom is how long before a hand-back's message is due it is last repeated.
	// A repeat that a stall holds up longer than the first arrives with the message
	// out again, and takes it from its turn. The latest a message came back past its
	// due moment was 0.82 s, with eight busy loops on two cores; this is that, rounded
	// up. It leaves a first failure, which waits about a second, no repeat: a seat's
	// is found by lostreturn.go.
	repeatRoom = time.Second
)

// answers is every answer this client sent a delivery's consumer ([inboxMail],
// [DomainGroup]) and the broker has not confirmed yet. AN ANSWER IS A REQUEST: one
// merely published is lost where the consumer has no leader, or a new one that does
// not know the delivery yet, and its message waits out the ack window. Nobody waits
// on it but a stop and the fetch behind a hand-back.
//
// SENT AGAIN UNTIL CONFIRMED, if it settles the delivery: a second one changes
// nothing. A HAND-BACK ONLY WHILE NOBODY CAN HAVE THE MESSAGE, since the broker knows
// one by its message, not its delivery, and a second takes it from whoever has it by
// then: where nobody was there to take the first, and until [repeatRoom] before the
// wait it asked for is over. Past that it is the attachment's to find missing
// (lostreturn.go), or left to the ack window.
type answers struct {
	nc  *nats.Conn
	log *slog.Logger
	// gone is whether the consumer is no more, an error where nobody could say.
	gone func(context.Context, pullKey) (bool, error)

	// inbox is the prefix every reply comes in on, one token past it naming the
	// answer, the round and the message of it.
	inbox string

	mu   sync.Mutex
	sent uint64
	open map[uint64]*openAnswer
	// settled is closed as open empties, for a stop waiting on it.
	settled chan struct{}
	stopped bool
}

// openAnswer is one answer not confirmed yet.
type openAnswer struct {
	key    pullKey
	reply  string    // the delivery's own reply subject
	bodies [][]byte  // what it is told, in order
	back   bool      // a hand-back
	until  time.Time // when the broker gives the delivery to somebody else
	// due is when a hand-back that waits lets the message go, zero for any other
	// answer, and word how long the broker's is waited for before a repeat.
	due   time.Time
	word  time.Duration
	timer *time.Timer

	round   int       // how many times it was sent, less one
	last    time.Time // when that was
	silent  bool      // a round before this one was never replied to, so it may have been taken
	unheard int       // the messages of this round nobody replied to yet
	taken   bool      // the broker replied to one of them
	pausing bool      // nobody was there for this round, and timer ends the wait for the next

	// done is closed once it is confirmed or given up, and awaited is one a fetch
	// has waited for ([answers.awaitReturned]).
	done    chan struct{}
	awaited bool
}

// answered is whether one delivery has been answered, and orders what is said of
// it: a progress report behind an answer would restart the window of whoever has
// the message by then, and a second answer could take it from them.
type answered struct {
	window time.Duration // how long the broker leaves a delivery to this client

	mu    sync.Mutex
	once  bool
	until time.Time // when that ends, as of the delivery or its last progress report
}

func deliveredFor(window time.Duration) *answered {
	return &answered{window: window, until: time.Now().Add(window)}
}

// first runs send as the delivery's one answer, which it is not if send fails.
func (a *answered) first(send func(until time.Time) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.once {
		return nats.ErrMsgAlreadyAckd
	}
	err := send(a.until)
	a.once = err == nil
	return err
}

// progress runs report unless the delivery has been answered.
func (a *answered) progress(report func() error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.once {
		return nats.ErrMsgAlreadyAckd
	}
	err := report()
	if err == nil {
		a.until = time.Now().Add(a.window)
	}
	return err
}

// nakAfter is the message that hands a delivery back for delay from now.
func nakAfter(delay time.Duration) []byte {
	return fmt.Appendf(nil, `%s {"delay": %d}`, server.AckNak, delay.Nanoseconds())
}

// hearAnswers opens the inbox the broker confirms q's answers on, before a consumer
// is read whose deliveries they are. One for the connection, whose close ends it.
func (q *Queue) hearAnswers() error {
	a := &q.answers
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inbox != "" {
		return nil
	}
	inbox := q.nc.NewInbox()
	if _, err := q.nc.Subscribe(inbox+".*", a.heard); err != nil {
		return fmt.Errorf("jetstream: subscribe the broker's replies to answers: %w", err)
	}
	a.nc, a.log, a.gone, a.inbox = q.nc, q.log, q.consumerGone, inbox
	return nil
}

// settle tells the consumer key that the delivery reply names, this client's until
// then, is dealt with.
func (a *answers) settle(key pullKey, until time.Time, reply string, body []byte) error {
	return a.send(&openAnswer{key: key, reply: reply, until: until, word: answerUnheard, bodies: [][]byte{body}})
}

// handBack returns the delivery reply names to the consumer key.
func (a *answers) handBack(key pullKey, until time.Time, reply string, bodies ...[]byte) error {
	return a.send(&openAnswer{key: key, reply: reply, until: until, word: answerUnheard, bodies: bodies, back: true})
}

// handBackAfter is handBack for a message nobody is to have for delay from now. The
// broker's word on it is waited for a quarter of that and never longer than on any
// other answer, so that a wait of a few seconds has room for a repeat or two.
func (a *answers) handBackAfter(key pullKey, until time.Time, reply string, delay time.Duration) error {
	return a.send(&openAnswer{key: key, reply: reply, until: until, due: time.Now().Add(delay),
		word: min(answerUnheard, delay/4), bodies: [][]byte{nakAfter(delay)}, back: true})
}

// superseded ends what is still open of the hand-backs of the delivery reply names: the
// message came again, or is handed back anew, and one sent after that would take it
// from the turn that has it.
func (a *answers) superseded(reply string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, ans := range a.open {
		if ans.back && ans.reply == reply {
			a.closeLocked(id, ans)
		}
	}
}

func (a *answers) send(ans *openAnswer) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent++
	id := a.sent
	ans.done = make(chan struct{})
	if err := a.publishLocked(id, ans); err != nil {
		return err
	}
	if a.open == nil {
		a.open = map[uint64]*openAnswer{}
	}
	if len(a.open) == 0 {
		a.settled = make(chan struct{})
	}
	a.open[id] = ans
	a.armLocked(id, ans, ans.word)
	return nil
}

// publishLocked sends ans once more.
func (a *answers) publishLocked(id uint64, ans *openAnswer) error {
	ans.unheard, ans.pausing, ans.last = len(ans.bodies), false, time.Now()
	if !ans.due.IsZero() && ans.round > 0 {
		// WHAT IS LEFT OF THE WAIT, so the message is due when it was; never
		// nothing, which is a return with no delay.
		ans.bodies = [][]byte{nakAfter(max(time.Until(ans.due), time.Millisecond))}
	}
	for i, body := range ans.bodies {
		if err := a.nc.PublishRequest(ans.reply, fmt.Sprintf("%s.%d-%d-%d", a.inbox, id, ans.round, i), body); err != nil {
			return err
		}
	}
	return nil
}

func (a *answers) armLocked(id uint64, ans *openAnswer, wait time.Duration) {
	round := ans.round
	ans.timer = time.AfterFunc(wait, func() { a.due(id, round) })
}

// heard is the broker's word on one message of an answer: its reply, or that
// nobody was there.
func (a *answers) heard(msg *nats.Msg) {
	id, round, nth, ok := a.named(msg.Subject)
	if !ok {
		return
	}
	absent := len(msg.Data) == 0 && msg.Header.Get("Status") == "503"
	a.mu.Lock()
	defer a.mu.Unlock()
	ans := a.open[id]
	switch {
	case ans == nil, absent && round != ans.round, ans.pausing && absent:
		return
	case !absent && nth == len(ans.bodies)-1:
		// THE LAST ONE TAKEN, whichever round it was of: a consumer takes a
		// client's messages in order, so all before it are.
		a.closeLocked(id, ans)
		return
	}
	ans.taken = ans.taken || !absent
	if ans.unheard--; ans.unheard > 0 {
		return
	}
	if ans.taken {
		a.closeLocked(id, ans)
		return
	}
	// NOBODY WAS THERE, for any of it, so it may be sent again whatever it is.
	// Not by every seat at once: a leader that is back meets them all.
	ans.timer.Stop()
	ans.pausing = true
	pause := min(answerPauseFirst<<min(ans.round, 8), answerPauseMost)
	a.armLocked(id, ans, pause/2+rand.N(pause/2))
	if ans.round%8 == 4 && !a.stopped {
		go a.look(ans.key) // about four seconds in: is there anybody to wait for?
	}
}

// named is the answer, its round and the message of it a reply subject names.
func (a *answers) named(subject string) (id uint64, round, nth int, ok bool) {
	parts := strings.Split(subject[strings.LastIndexByte(subject, '.')+1:], "-")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	id, badID := strconv.ParseUint(parts[0], 10, 64)
	round, badRound := strconv.Atoi(parts[1])
	nth, badNth := strconv.Atoi(parts[2])
	return id, round, nth, errors.Join(badID, badRound, badNth) == nil
}

// due is the end of a wait of an answer's round: for the broker's word, or for the
// next round.
func (a *answers) due(id uint64, round int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ans := a.open[id]
	switch {
	case ans == nil || ans.round != round || a.stopped:
		return
	case ans.back && (!ans.pausing || ans.silent) && time.Until(ans.due) <= repeatRoom:
		// NOT ONE THAT WOULD ARRIVE AS THE WAIT ENDS: the message may be somebody's.
		// The word on the last one sent is waited for as long as any other's.
		if rest := answerUnheard - time.Since(ans.last); rest > 0 {
			a.armLocked(id, ans, rest)
			return
		}
		if !ans.taken {
			a.log.Warn("return_unconfirmed", "stream", ans.key.stream, "consumer", ans.key.consumer,
				"detail", "the broker did not say in time that it took mail this node handed back; if it did "+
					"not, a seat's node hands it back again once a read finds it missing, and any other mail "+
					"is delivered again once its ack window passes, behind newer mail")
		}
		a.closeLocked(id, ans)
		return
	case time.Now().After(ans.until):
		a.log.Warn("answer_unconfirmed", "stream", ans.key.stream, "consumer", ans.key.consumer,
			"handed_back", ans.back, "times_sent", ans.round+1,
			"detail", "the broker never confirmed this node's answer within the message's ack window, "+
				"so the message may be delivered again")
		a.closeLocked(id, ans)
		return
	case !a.nc.IsConnected():
		// What is sent now would wait on the connection, one more each round.
		a.armLocked(id, ans, answerPauseMost)
		return
	}
	ans.silent = ans.silent || !ans.pausing
	ans.round++
	if err := a.publishLocked(id, ans); err != nil {
		a.log.Warn("answer_not_sent_again", "stream", ans.key.stream, "consumer", ans.key.consumer, "error", err.Error())
	}
	a.armLocked(id, ans, ans.word)
}

func (a *answers) closeLocked(id uint64, ans *openAnswer) {
	ans.timer.Stop()
	close(ans.done)
	if delete(a.open, id); len(a.open) == 0 {
		close(a.settled)
	}
}

// look drops what is open to a consumer that is no more, deleted by another client:
// nobody would ever take it.
func (a *answers) look(key pullKey) {
	ctx, cancel := context.WithTimeout(context.Background(), answersTerm)
	defer cancel()
	if gone, err := a.gone(ctx, key); err == nil && gone {
		a.dropped(key)
	}
}

// dropped forgets what is open to a consumer that was deleted.
func (a *answers) dropped(key pullKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, ans := range a.open {
		if ans.key == key {
			a.closeLocked(id, ans)
		}
	}
}

// waiting is how many answers are open, to how many consumers, and what closes
// once none is.
func (a *answers) waiting() (open, consumers int, settled <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	keys := map[pullKey]struct{}{}
	for _, ans := range a.open {
		keys[ans.key] = struct{}{}
	}
	return len(a.open), len(keys), a.settled
}

// stop sends nothing more: the connection is about to close.
func (a *answers) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	for _, ans := range a.open {
		ans.timer.Stop()
	}
}

// awaitAnswers waits until each consumer's leader has TAKEN every answer this
// client sent, for a stop about to close the connection and perhaps the broker
// with it: one still in the broker's memory as it stops is dropped, its message
// then outstanding for the rest of its ack window.
//
// TAKEN BY THE LEADER, NOT AGREED, for a hand-back: a replicated consumer has only
// proposed it to its group when it replies, and a leader stopping right then can
// still lose it. An acknowledgement's reply waits for the group.
func (q *Queue) awaitAnswers(ctx context.Context) {
	defer q.answers.stop()
	open, _, settled := q.answers.waiting()
	if open == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, answersTerm)
	defer cancel()
	q.waitsFor(waitForAnswers)
	// A connection that is down brings no reply.
	why := nats.ErrDisconnected
	if q.nc.IsConnected() {
		select {
		case <-settled:
			return
		case <-ctx.Done():
			why = ctx.Err()
		}
	}
	if open, consumers, _ := q.answers.waiting(); open > 0 {
		q.log.WarnContext(ctx, "answers_unconfirmed", "answers", open, "consumers", consumers,
			"error", why.Error(),
			"detail", "the broker did not say in time that it took this node's last answers, so mail "+
				"handed back or finished just now may be delivered again once its ack window passes")
	}
}

// awaitReturned waits, before a consumer is asked for more, until its leader has
// TAKEN what this client handed back: a deferral, or mail a hold met. The leader
// takes answers and pulls apart, so a pull sent right behind a hand-back could be
// served first, with mail nobody had been given yet, and a seat read its messages
// out of order (#1259).
//
// NO LONGER THAN A STOP WAITS, AND ONCE for each: unanswered, the fetch goes ahead
// as if it had been, its order the only thing at stake. With the connection down it
// waits for nothing, and the next fetch does instead.
func (q *Queue) awaitReturned(ctx context.Context, key pullKey) {
	if !q.nc.IsConnected() {
		return
	}
	var bound <-chan time.Time
	for _, done := range q.answers.returned(key) {
		if bound == nil {
			timer := time.NewTimer(answersTerm)
			defer timer.Stop()
			bound = timer.C
		}
		select {
		case <-done:
		case <-bound:
			return
		case <-ctx.Done():
			return
		}
	}
}

// returned is what closes as each hand-back to key is taken, those no fetch has
// waited for yet.
func (a *answers) returned(key pullKey) []<-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []<-chan struct{}
	for _, ans := range a.open {
		if ans.back && ans.key == key && !ans.awaited {
			ans.awaited = true
			out = append(out, ans.done)
		}
	}
	return out
}
