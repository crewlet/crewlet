package engine

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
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
}

// reanchoredEmailReason is why a reanchor at at stops email, and what to do.
func reanchoredEmailReason(at time.Time, stood coord.EmailStop) string {
	return "The agents' email log was re-anchored without some of its records on " +
		at.UTC().Format("2 January 2006, 15:04 UTC") + ". What went out may go out again, and whoever got an answer may hear " +
		"there is none. An email may be missing, an erased one back. Look with `crewlet email list` first. " + thenResume(stood)
}

// reanchoredToo opens what the engine's own standing stop gains by a reanchor. ONE SENTENCE FOR ALL OF THEM, the newest's
// date in it, since a reason has a bound.
const reanchoredToo = " A reanchor lost records too, last on "

// gainsReanchor is the engine's own stop that stands, with a reanchor at at beside its own reason and date.
func gainsReanchor(stood coord.EmailStop, at time.Time) coord.EmailStop {
	reason, _, _ := strings.Cut(stood.Reason, reanchoredToo)
	stood.Reason = reason + reanchoredToo + at.UTC().Format("2 January 2006, 15:04 UTC") + ": look anew."
	return stood
}

// stopReanchoredEmail stops the company's email before its log goes on without records that it had, where the rows or the
// log hold anything of the book. A lost claim or "sent" would have an answer sent once more, by whichever node comes to it
// first, and nobody takes an email back.
//
// THE ENGINE'S OWN STOP GAINS THIS, a restore's or an earlier reanchor's: it keeps its reason, and whoever has looked for
// it and is about to lift it is refused, since it isn't the stop they read any more. A person's gives way, or whoever
// lifts it, once its own reason is gone, would hear nothing of this.
func (e *Engine) stopReanchoredEmail(ctx context.Context, running *runningLog) (stopped, already bool, err error) {
	holds := false
	err = e.core.Load().log.estate().Reader().Read(ctx, func(tx *sql.Tx) (err error) {
		holds, err = emaildomain.HeldIn(ctx, tx)
		return err
	})
	if err == nil && !holds {
		_, holds, err = running.log.LastSeq(ctx, emaildomain.BookSubject().Wire())
	}
	if err == nil && holds {
		already, err = stopEmailAnew(ctx, e.backends.Fleet, func(stood coord.EmailStop) coord.EmailStop {
			if stood.ByKind == iam.ActorSystem {
				return gainsReanchor(stood, time.Now())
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
