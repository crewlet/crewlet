package jsprovision

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

// ReadWith asks one metadata READ (a stream's, consumer's or bucket's info, a
// message by sequence or subject) until something answers, for as long as ctx
// allows: a request presumed lost after t.ReadTerm, another sent t.ReAsk later,
// WITH EVERY REQUEST STILL OUTSTANDING ([hedge]). The first answer wins;
// [Unanswered] and [Leaderless] are the conditions that are not one. again,
// when non-nil, is called per request presumed lost with the number sent. When
// ctx ends first the last leaderless answer returns, else the silence's error
// ([nats.ErrNoResponders] or [nats.ErrTimeout]), else ctx's.
//
// A WRITE IS NEVER ASKED THIS WAY when its reply is held or its repeat is a
// second fact: a create asks through [Timing.Ask] ([AskTerm]).
func ReadWith[T any](ctx context.Context, t Timing, one func(context.Context) (T, error),
	again func(asks int)) (T, error) {

	// Never past t.Lookup, whatever the caller set: past it a group in any
	// state answers a read (a leader, or JSClusterNotAvailError;
	// [LookupBudget]), so a read still unanswered asks a broker it cannot
	// reach. A deadline-less read would hold the trim tick's loop, the one that
	// evaluates the node's alarms. A shorter caller deadline is kept. Across a
	// link the timing follows ([Timing.Following]) the ceiling holds past it by
	// Beyond at most, asking nothing more and waiting for requests out
	// ([Timing.Ceiling]). Its ending is SILENCE, never the caller's ending.
	// A read that was ONE request until hedged keeps that request's bound
	// instead ([ReadBoundedWith]).
	return ReadBoundedWith(ctx, t, t.Lookup, one, again)
}

// Read is [ReadWith] at the production cadences, which no topology changes.
func Read[T any](ctx context.Context, one func(context.Context) (T, error), again func(asks int)) (T, error) {
	return ReadWith(ctx, Clustered(false).Timing(), one, again)
}

// ReadBoundedWith is [ReadWith] for a read that was ONE request until hedged: a
// caller with no deadline of its own is held to bound, that request's client
// DefaultTimeout (jetstream.JetStreamOptions), before the read begins and never
// past it ([hedge]); a caller's own deadline is kept, under the ceiling. Held
// to the t.Lookup ceiling instead, a deadline-less duty tick, boot step or
// heartbeat sized at five seconds would wait six times as long for nothing.
// Inside five seconds a read is asked at 0, 2 and 4 s, so a request dropped
// across an election is re-asked at 2 s, where the new leader answers (2.0 to
// 2.2 s measured); an election past about 4 s is not ridden out. The bound
// ending is SILENCE ([Unanswered]); a bound of zero or less, a deadline already
// past, is refused by name.
func ReadBoundedWith[T any](ctx context.Context, t Timing, bound time.Duration,
	one func(context.Context) (T, error), again func(asks int)) (T, error) {

	// Across a link the timing follows ([Timing.Following]), bound and ceiling
	// hold past their spans by Beyond at most while the link moves: a reply
	// queued behind megabytes is the broker having answered. NOTHING MORE IS
	// ASKED past the span, only waited for: past the ceiling every request sent
	// inside it is answered or was dropped past recovering, and another would
	// queue behind the bytes the first waits on. No link: time alone.
	if err := t.Unset(); err != nil {
		var zero T
		return zero, err
	}
	if bound <= 0 {
		var zero T
		return zero, fmt.Errorf("jsprovision: a read's bound is %v — it is its client's "+
			"DefaultTimeout, which every JetStream client holds", bound)
	}
	asking := t.Lookup
	if _, set := ctx.Deadline(); !set {
		var cancel context.CancelFunc
		ctx, cancel = t.Ceiling(ctx, bound)
		defer cancel()
		asking = min(asking, bound)
	}
	ctx, cancel := t.Ceiling(ctx, t.Lookup)
	defer cancel()
	return hedge(ctx, t, asking, one, again)
}

// ReadBounded is [ReadBoundedWith] at the production cadences, which no
// topology changes.
func ReadBounded[T any](ctx context.Context, bound time.Duration, one func(context.Context) (T, error),
	again func(asks int)) (T, error) {

	return ReadBoundedWith(ctx, Clustered(false).Timing(), bound, one, again)
}

// MakeOwn makes a consumer ITS MAKER ALONE READS (a listing's, a watch's, one read's of a log or an
// object), asked for as a read is ([ReadBoundedWith]), never as a create is ([Timing.Ask]): one
// unanswered for t.OwnTerm went with a member that left, so another is asked for beside it, and the
// first answered is the caller's. A caller with no deadline waits t.AskTerm.
//
// EACH ASK HAS AN ID OF ITS OWN, which one names its consumer by: under one name for all it would
// stay with the member it was placed on, away or not (server/jetstream_cluster.go,
// jsClusteredConsumerRequest). one's context ends with the asking, which what it made outlives.
// EVERY ASK BUT THE CALLER'S GOES TO drop, with nothing made where nobody answered, since its member
// makes that consumer once it is back, and where the answer was [Leaderless]: a member that can't
// write its list of streams says so while the leader makes it. Any other refusal made none.
func MakeOwn[T any](ctx context.Context, t Timing, one func(ctx context.Context, id string) (T, error),
	drop func(id string, made T)) (T, error) {

	var none T
	if err := t.Unset(); err != nil {
		return none, err
	}
	// asked is one consumer the broker was asked for and may hold.
	type asked struct {
		id   string
		made T
	}
	var mu sync.Mutex
	var all []asked
	t.ReadTerm = t.OwnTerm
	first, err := ReadBoundedWith(ctx, t, t.AskTerm, func(ctx context.Context) (asked, error) {
		a := asked{id: nuid.Next()}
		var err error
		if a.made, err = one(ctx, a.id); err != nil {
			a.made = none
			if answered(err) && !Leaderless(err) {
				return asked{}, err
			}
		}
		mu.Lock()
		defer mu.Unlock()
		all = append(all, a)
		return a, err
	}, nil)
	// EVERY ASK HAS ENDED ([hedge] hears each out), so all holds every one there was.
	for _, a := range all {
		if err != nil || a.id != first.id {
			drop(a.id, a.made)
		}
	}
	if err != nil {
		return none, err
	}
	return first.made, nil
}

// StillAsked is a request refused for want of a leader ([Leaderless]) that isn't over: Err is the
// refusal, and Next asks on for what else answers it, until the context it was asked on ends. A
// member can refuse in error, before the leader answers (internal/jsapi's ServeEveryAnswer), so
// [hedge] asks again as after any refusal and listens to this one too.
type StillAsked[T any] struct {
	Err  error
	Next func() (T, error)
}

func (s *StillAsked[T]) Error() string { return s.Err.Error() }
func (s *StillAsked[T]) Unwrap() error { return s.Err }

// hedge asks one metadata read ([ReadWith]) until something answers it,
// keeping every request sent OUTSTANDING while it sends the next. A request is
// never abandoned: an unanswered request is either dropped or answered LATE, and this side
// cannot tell which. The vendored server queues routed API requests for
// workers (server/jetstream_api.go, apiDispatch): a request to a group with no
// leader is DROPPED, one behind a backed-up queue is merely slow. Abandoning at
// [ReadTerm] replaces the dropped one but also queues a duplicate a term behind
// the late one; once the queue answers slower than the term no read is ever
// taken, a cliff rather than a slowdown. Kept outstanding, a late reply is
// taken when it comes and a dropped one costs a term and a [ReAsk]. One case
// never comes: a reply to a connection since dropped ([Renewals]).
func hedge[T any](ctx context.Context, t Timing, asking time.Duration,
	one func(context.Context) (T, error), again func(asks int)) (T, error) {

	type reply struct {
		ask int
		v   T
		err error
	}
	// One request every t.ReadTerm + t.ReAsk while nobody answers. While a
	// leader's queue answers slower, each waiting read adds load at that
	// cadence, bounded by its bound and the ceiling, not by the hedge. The
	// first re-ask recovers a request dropped across an election (the new
	// leader answers at ~2 s); later ones only recover longer elections and
	// are more work for a merely slow leader. NOTHING PAST ctx's DEADLINE: a
	// re-ask due after it is not sent, though ctx cannot say so until the
	// runtime runs its timer ([overdue]), which a stalled process runs late.
	// NOTHING PAST asking when above zero: requests out are waited for under
	// ctx and no re-ask is sent. Zero means as long as ctx allows.
	askedUntil := time.Now().Add(asking)
	// renewed reports that the connection was made anew since it was last asked,
	// which lost every request sent before ([Renewals]): the time for asking
	// begins afresh, or a read past it would wait for what cannot come.
	seen := t.renewals()
	renewed := func() bool {
		now := t.renewals()
		if now == seen {
			return false
		}
		seen, askedUntil = now, time.Now().Add(asking)
		return true
	}
	var watch <-chan time.Time
	if t.Renewals != nil {
		ticker := time.NewTicker(stillPeriod)
		defer ticker.Stop()
		watch = ticker.C
	}
	// owed is that the newest request went with a dropped connection, and sent
	// when it left. The first lost is asked for at once, each later one pause
	// after the request before it, doubling: at the cadence of a read no arrival
	// lengthens at first, so a connection cut in a loop, which large replies
	// themselves cut, is asked no faster than one nobody answers on. NOT AT THE
	// TERM: across a link that is minutes, and a second cut is as silent.
	var owed bool
	var pause time.Duration
	var sent time.Time
	// built is when the newest request's reply could have been, and behind the
	// answer to the question then asked behind it ([Timing.Crossing]), which
	// endBehind gives up as a newer request goes.
	var built <-chan time.Time
	var behind chan error
	endBehind := func() {}
	// Every request runs on one context cancelled as hedge returns, which waits
	// for each and hears every reply: no request outlives the call, so one may
	// run more than once at a time and returns its answer, never writing it.
	// AN ANSWER OUTRANKS THE CALLER'S ENDING: when ctx ends, requests still out
	// are cancelled and heard out, and an answer the object gave (handle,
	// not-found, refusal) returns ahead of the silence or the deadline.
	requests, stop := context.WithCancel(ctx)
	defer stop()
	var running sync.WaitGroup
	// UNBUFFERED, and every request's reply is received — by the loop, or
	// by settled below as hedge returns — so a request never ends without
	// being heard and never blocks once hedge has returned.
	replies := make(chan reply)
	asks := 0
	send := func() {
		sent, owed = time.Now(), false
		asks++
		ask := asks
		running.Go(func() {
			for next := one; next != nil; {
				v, err := next(requests)
				next = nil
				var out *StillAsked[T]
				if errors.As(err, &out) {
					err, next = out.Err, func(context.Context) (T, error) { return out.Next() }
				}
				replies <- reply{ask: ask, v: v, err: err}
			}
		})
		if t.Behind != nil {
			endBehind()
			built, behind = time.After(t.Handled), nil
		}
	}
	// leaderless is the newest answer that the group asked has no leader
	// ([Leaderless]): an election under way, asked again as a request nobody
	// answered is, and reported only once ctx's deadline ends the asking
	// ([ended]). Package doc, "A group with no leader is waited out, not
	// answered".
	var leaderless error
	// settled cancels every request still out and hears each of them end,
	// answering with the first the object answered, if any did.
	settled := func() (reply, bool) {
		stop()
		ended := make(chan struct{})
		go func() {
			running.Wait()
			close(ended)
		}()
		var first reply
		found := false
		for {
			select {
			case r := <-replies:
				switch {
				case Leaderless(r.err):
					leaderless = r.err
				case !found && answered(r.err):
					first, found = r, true
				}
			case <-ended:
				return first, found
			}
		}
	}

	// termOf is how long the request just sent is waited for ([Timing.Easing]).
	termOf := func() time.Duration {
		if asks > 2 {
			return t.ReadTerm + t.Heavy
		}
		return t.ReadTerm
	}

	// silence is what the requests nobody answered said, naming the reason
	// where any of them did ([namedSilence]).
	var silence error
	// ended is what a read whose deadline ended unanswered reports: the
	// election it met where it met one, which says why, else the silence
	// that names something ([namedSilence]). A caller giving up
	// (context.Canceled) is told so.
	ended := func(err error) error {
		if leaderless != nil && errors.Is(err, context.DeadlineExceeded) {
			return leaderless
		}
		return namedSilence(silence, err)
	}
	term := time.NewTimer(t.ReadTerm)
	defer term.Stop()
	// reAsk is armed once the newest request is presumed lost, and sends
	// the next after rest.
	var reAsk <-chan time.Time
	lost := func(rest time.Duration) {
		if again != nil {
			again(asks)
		}
		reAsk = time.After(rest)
	}
	// refused is the rest after a member's refusal, doubling from t.ReAsk up to
	// the term a reply is given. ONE CAN COME BESIDE THE LEADER'S ANSWER
	// ([StillAsked]), so asked again every second a large message would cross
	// once more a second while the first is on its way. An ordinary read's
	// term is no longer than t.ReAsk, so it waits an election out as ever.
	refused := t.ReAsk
	send()
	for {
		select {
		case r := <-replies:
			if Leaderless(r.err) {
				// AN ELECTION, not an answer about the object: the
				// newest request is lost now, as a silent one is, and
				// the next goes after a rest.
				leaderless = r.err
				if r.ask == asks && reAsk == nil {
					term.Stop()
					lost(refused)
					refused = max(t.ReAsk, min(2*refused, termOf()))
				}
				continue
			}
			if !Unanswered(ctx, r.err) {
				// ANY ANSWER, from any request — the object, a
				// not-found, a refusal — or ctx's own ending, which
				// says nothing about the object: then the election
				// or the silence that named something is the honest
				// answer.
				if late, ok := settled(); ok && !answered(r.err) {
					return late.v, late.err
				}
				if answered(r.err) {
					return r.v, r.err
				}
				return r.v, ended(r.err)
			}
			silence = namedSilence(silence, r.err)
			// THE NEWEST REQUEST WAS TOLD NOTHING before its term —
			// `no responders` comes back in microseconds — so it is
			// lost now, not a term from now. An older one's silence
			// changes nothing: the newest is still in its term.
			if r.ask == asks && reAsk == nil {
				term.Stop()
				lost(t.ReAsk)
			}
		case <-built:
			if reAsk != nil {
				continue // presumed lost already
			}
			asked, end := context.WithCancel(requests)
			answer := make(chan error, 1) // never blocks once given up
			behind, endBehind = answer, end
			running.Go(func() { answer <- t.Behind.Ask(asked) })
		case err := <-behind:
			// THE LEADER ANSWERED WHAT CAME AFTER, so it sent no reply to the
			// newest request. One heard and still being decoded is taken in the
			// [ReAsk] before the next goes.
			if err == nil && reAsk == nil {
				term.Stop()
				lost(t.ReAsk)
			}
		case <-term.C:
			lost(t.ReAsk)
		case <-reAsk:
			reAsk = nil
			if overdue(ctx) {
				// THE CALLER LEFT, OR ITS DEADLINE PASSED, during the
				// pause, and ctx cannot say the latter until the
				// runtime runs the timer that ends it: a request sent
				// now is one nobody waits for ([overdue]). Nothing
				// more is asked, and ctx's ending, which is due,
				// ends the read below — or an answer to a request
				// already out comes first, and is taken.
				continue
			}
			// Read here too, so that a drop this request is sent after
			// is not answered with a second one.
			renewed()
			if asking > 0 && !time.Now().Before(askedUntil) {
				// PAST THE SPAN IT IS ASKED FOR, while a moving link
				// holds ctx open ([ReadBoundedWith]): the requests
				// already out are waited for, and none is added.
				continue
			}
			send()
			term.Reset(termOf())
		case <-watch:
			owed = renewed() || owed
			if !owed || overdue(ctx) || time.Since(sent) < pause {
				continue
			}
			// EVERY REQUEST OUT IS LOST, so the next goes with no term to
			// wait out: beside them, since one sent while the connection was
			// down was only buffered, and is answered too.
			pause = max(2*pause, 2*t.ReAsk)
			if again != nil && reAsk == nil {
				again(asks)
			}
			reAsk = nil
			send()
			term.Reset(termOf())
		case <-ctx.Done():
			if late, ok := settled(); ok {
				return late.v, late.err
			}
			var zero T
			return zero, ended(ctx.Err())
		}
	}
}

// answered reports a reply the object gave — a value, a not-found, a refusal —
// rather than a request nobody replied to or one cut off by its context.
func answered(err error) bool {
	return err == nil || (!silent(err) && !errors.Is(err, context.Canceled))
}

// silent reports an error that is no answer from the object: a request
// nobody replied to, or a deadline that ended the asking.
func silent(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, context.DeadlineExceeded)
}
