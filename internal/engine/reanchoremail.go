package engine

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// reanchorStopsAs is whom a reanchor's stop of email names.
const reanchorStopsAs = "crewlet retention reanchor"

// Reanchored is what a reanchor did.
type Reanchored struct {
	statelog.ReanchorPlan

	// EmailStopped is that the agents' email is stopped, since the reanchor gave up records of its log. IT CAN STAND BESIDE
	// AN ERROR: the stop comes first, and stays where the reanchor fails after it.
	EmailStopped bool

	// EmailStoppedAlready is that a stop stood before it. Whoever looked for that one has to look anew.
	EmailStoppedAlready bool

	// StillEvicted is which logs this node is still evicted from, nil for none.
	StillEvicted *StillEvicted
}

// StillEvicted is the logs that refuse what a node writes though it just re-anchored one: it was evicted after the others went on
// in that one, whose new generation counts it again, and that alone.
type StillEvicted struct {
	// Logs is each of them, and Unread those of which it couldn't be read.
	Logs   []string `json:"logs,omitempty"`
	Unread []string `json:"unread,omitempty"`

	// Back is what ends it, as the readmission is judged now ([statelog.ReadmissionSaid]).
	Back string `json:"back,omitempty"`
}

// stillEvicted is that of this node, asked once its new place is published. BEFORE THAT its readmission is judged by where it stood.
func (s *stateLog) stillEvicted(ctx context.Context) *StillEvicted {
	var out StillEvicted
	for _, on := range s.running() {
		evicted, err := s.evictedOn(ctx, on.domain, on.spec, on.standing(), []string{s.nodeID})
		if err != nil {
			log.WarnContext(ctx, "retention_still_evicted_unread", "node", s.nodeID, "domain", on.domain.Name(), "error", err.Error())
			out.Unread = append(out.Unread, on.domain.Name())
		} else if evicted[s.nodeID] {
			out.Logs = append(out.Logs, on.domain.Name())
		}
	}
	if len(out.Logs)+len(out.Unread) == 0 {
		return nil
	}
	var judged map[string]error
	if rows, unread, err := s.fleet.ReadablePositions(ctx); err == nil {
		judged = s.readmitsOf(ctx, []string{s.nodeID}, rows, unread)
	}
	out.Back = statelog.ReadmissionSaid(s.nodeID, judged)
	return &out
}

// reanchoredEmailReason is why a reanchor at at stops email, and what to do.
func reanchoredEmailReason(at time.Time, stood coord.EmailStop) string {
	return "The agents' email log was re-anchored without some records on " + at.UTC().Format("2 January 2006, 15:04 UTC") +
		". " + mayGoOutAgain + thenResume(stood)
}

// mayGoOutAgain is what follows where the log of emails goes on without records that a node had.
const mayGoOutAgain = "What went out may go out again, and whoever got an answer may hear there is none. An email may be missing, " +
	"an erased one back. Look with `crewlet email list` first. "

// lookAnew opens what the engine's own standing stop gains by a later loss of records. ONE SENTENCE FOR ALL OF THEM, with
// each cause in it and when the newest was noticed, since a reason has a bound: whoever looked before that looks again.
const lookAnew = " Look anew: "

// What loses records under a stop that stands, as that sentence names it.
const (
	byReanchor words.Said = "a reanchor"
	byBroker   words.Said = "the broker"
)

// lostAgain is the engine's own stop that stands, with what by lost, noticed at at, beside its own reason and date.
func lostAgain(stood coord.EmailStop, by words.Said, at time.Time) coord.EmailStop {
	reason, since, _ := strings.Cut(stood.Reason, lookAnew)
	var all []words.Said
	for _, cause := range []words.Said{byReanchor, byBroker} {
		if cause == by || strings.Contains(since, string(cause)) {
			all = append(all, cause)
		}
	}
	stood.Reason = reason + lookAnew + words.And(all) + " lost more records by " + at.UTC().Format("2 January 2006, 15:04 UTC") + "."
	return stood
}

// emailHeld is whether this node's rows, or a record of log that they may lack, hold anything of the book of emails.
func (s *stateLog) emailHeld(ctx context.Context, log *jetstream.DomainLog) (held bool, err error) {
	err = s.estate().Reader().Read(ctx, func(tx *sql.Tx) (err error) {
		held, err = emaildomain.HeldIn(ctx, tx)
		return err
	})
	if err == nil && !held {
		_, held, err = log.LastSeq(ctx, emaildomain.BookSubject().Wire())
	}
	return held, err
}

// stopReanchoredEmail stops the company's email before its log goes on without records that it had, where the rows or the
// log hold anything of the book. A lost claim or "sent" would have an answer sent once more, by whichever node comes to it
// first, and nobody takes an email back.
//
// THE ENGINE'S OWN STOP GAINS THIS, a restore's or an earlier reanchor's: it keeps its reason, and whoever has looked for
// it and is about to lift it is refused, since it isn't the stop they read any more. A person's gives way, or whoever
// lifts it, once its own reason is gone, would hear nothing of this.
func (e *Engine) stopReanchoredEmail(ctx context.Context, running *runningLog) (stopped, already bool, err error) {
	holds, err := e.core.Load().log.emailHeld(ctx, running.log)
	if err == nil && holds {
		already, err = stopEmailAnew(ctx, e.backends.Fleet, func(stood coord.EmailStop) coord.EmailStop {
			if stood.ByKind == iam.ActorSystem {
				return lostAgain(stood, byReanchor, time.Now())
			}
			return coord.EmailStop{By: reanchorStopsAs, ByKind: iam.ActorSystem, Reason: reanchoredEmailReason(time.Now(), stood)}
		})
	}
	if err != nil {
		return false, false, &statelog.Telling{Say: "This reanchor gives up records of the agents' emails, so it stops their email " +
			"first, and that failed. Nothing was committed. Re-run it once this node reaches the coordination store", Err: err}
	}
	return holds, already, nil
}
