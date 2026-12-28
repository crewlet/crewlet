package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

// Broken is an email that can't be opened, and never will be: whoever sent it hears a no
// (5.6.0), since the next try would end the same. ANY OTHER ERROR of [Server.Prove] and
// [Server.Read] is no word about the email, which is to come again later.
type Broken struct {
	Job Job
	Why Why
}

func (b *Broken) Error() string {
	return fmt.Sprintf("mailserver: the email can't be opened (%s: %s)", b.Job, b.Why)
}

// Why is what is wrong with an email that can't be opened.
type Why string

// The reasons.
const (
	// WhyCrashed is that its process fell over it.
	WhyCrashed Why = "crashed"
	// WhyOutOfRoom is that its process needed more memory than there is for any email.
	WhyOutOfRoom Why = "out_of_room"
	// WhyOutOfTime is that its process computed for longer than it may over any email.
	WhyOutOfTime Why = "out_of_time"
	// WhyLied is that its process said what it could not have: somebody may have got into it.
	WhyLied Why = "lied"
	// WhyLoops is that it came through more servers than an email does that finds its way.
	// RFC 3463 has a code of its own for that, 5.4.6.
	WhyLoops Why = "loops"
)

// Whys is every [Why].
var Whys = []Why{WhyCrashed, WhyOutOfRoom, WhyOutOfTime, WhyLied, WhyLoops}

// Valid reports one of [Whys].
func (w Why) Valid() bool { return slices.Contains(Whys, w) }

// lie is what a process said that it could not have, by the rule that it breaks. It holds
// nothing of what was said, which can be out of somebody's email.
type lie string

func (l lie) Error() string { return "the process was ended: " + string(l) }

// errNotStarted is an email that no process ever had whole, which is this machine's fault
// alone.
var errNotStarted = errors.New("there is no process for it")

// unread is an email that the engine could not read to its end, which is no fault of the
// process that was to have it.
type unread struct{ why error }

func (u *unread) Error() string { return "reading the email: " + u.why.Error() }
func (u *unread) Unwrap() error { return u.why }

// outcome is how a process ended, for whoever counts them. Where that is its email's own
// fault it is a [Why].
type outcome string

const (
	outcomeDone       outcome = "done"
	outcomeStopped    outcome = "stopped"     // its caller has no more time, or the server closed
	outcomeKilled     outcome = "killed"      // by this machine, or for want of a thread
	outcomeNotStarted outcome = "not_started" // or it fell before it had its email whole
	outcomeNotHeld    outcome = "not_held"    // it got past a wall when it tried
	outcomeFailed     outcome = "failed"      // on the engine's side, as where the email cannot be read
	outcomeUnfit      outcome = "unfit"       // an email of our own that can't be sent as it is written

	// These two are no ends, and nothing counts them. They have a line like the ends have.
	outcomeNoRoom    outcome = "no_room"    // an email was put off for want of a place on the disk
	outcomeNotServed outcome = "not_served" // a connection came to nothing, for no end of a process
)

// judged is how a process ended whose work came to err, and what more there is to say to
// whoever runs this machine. NOTHING OF IT IS THE PROCESS'S OWN WORDS, once it has read a
// stranger's.
func judged(ctx context.Context, err error) (outcome, string) {
	var end *walled.EndError
	var said lie
	var ours *unread
	switch {
	case err == nil:
		return outcomeDone, ""
	case errors.As(err, &ours):
		return outcomeFailed, ""
	case errors.Is(err, smtptalk.ErrUnfit):
		return outcomeUnfit, ""
	case errors.Is(err, walled.ErrNotHeld):
		return outcomeNotHeld, err.Error()
	case errors.Is(err, errNotStarted) && context.Cause(ctx) == nil:
		// Also for one that crashed: it had not looked at the email yet.
		return outcomeNotStarted, err.Error()
	case errors.Is(err, errNotStarted):
		return outcomeStopped, ""
	case errors.As(err, &end):
		// Before its caller's time: one that fell over its email did, whatever happened
		// meanwhile.
		switch end.Reason {
		case walled.Crashed:
			return outcome(WhyCrashed), end.Why
		case walled.OutOfRoom:
			return outcome(WhyOutOfRoom), end.Error()
		case walled.OutOfTime:
			return outcome(WhyOutOfTime), end.Error()
		case walled.BrokeRules:
			return outcome(WhyLied), end.Why
		case walled.Killed, walled.OutOfThreads:
			// Of the second nobody can tell whether it was the email or a machine that has
			// no thread left, and then it is not the email.
		}
		return outcomeKilled, end.Error()
	case errors.As(err, &said):
		return outcome(WhyLied), string(said)
	case context.Cause(ctx) != nil:
		return outcomeStopped, ""
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return outcome(WhyLied), "it left without an answer"
	}
	return outcomeFailed, ""
}

// event is what a line of the log is about: a job, and how its process ended.
type event struct {
	job Job
	how outcome
}

// tell has the log say how a process ended that nobody told to, where it is time for that.
func (s *Server) tell(what event, why string) {
	if untold, now := s.lines.now(what, why, time.Now()); now {
		what.tell(why, untold)
	}
}

// tell writes the line, which stands for as many as were untold beside it.
func (e event) tell(why string, untold int) {
	switch e.how {
	case outcome(WhyLied):
		log.Error("email_worker_lied", "job", e.job, "why", why, "untold", untold)
	case outcome(WhyCrashed), outcomeKilled:
		log.Error("email_worker_lost", "job", e.job, "why", why, "untold", untold)
	case outcome(WhyOutOfRoom), outcome(WhyOutOfTime):
		// Which is what the limits are there for.
		log.Warn("email_worker_ended", "job", e.job, "why", why, "untold", untold)
	case outcomeNotStarted:
		log.Error("email_worker_not_started", "job", e.job, "why", why, "untold", untold)
	case outcomeNotHeld:
		log.Error("email_lock_open", "job", e.job, "why", why, "untold", untold)
	case outcomeNoRoom:
		log.Warn("email_no_room", "why", why, "untold", untold)
	case outcomeNotServed:
		log.Error("email_not_served", "why", why, "untold", untold)
	}
}

// often is how long a line stands for all that are like it, since a stranger can bring one
// about as often as he sends an email. It is a minute, so what goes on has the five lines
// within five minutes that an admin hears of (internal/errorcount).
const often = time.Minute

// lines are the ones that were said.
type lines struct {
	mu   sync.Mutex
	said map[event]line
}

type line struct {
	at     time.Time
	untold int    // how many were not, since then
	why    string // of the last of those
}

// now is whether it is time to say a line, and how many were not said since the last time.
func (l *lines) now(what event, why string, at time.Time) (untold int, say bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	was, before := l.said[what]
	if before && at.Sub(was.at) < often {
		l.said[what] = line{at: was.at, untold: was.untold + 1, why: why}
		return 0, false
	}
	if l.said == nil {
		l.said = map[event]line{}
	}
	l.said[what] = line{at: at}
	return was.untold, true
}

// rest says of each kind what was not said yet, once nothing more can come.
func (l *lines) rest() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for what, was := range l.said {
		if was.untold > 0 {
			what.tell(was.why, was.untold-1)
		}
	}
	l.said = nil
}
