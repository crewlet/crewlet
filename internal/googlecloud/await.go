package googlecloud

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// Google's IAM reads are eventually consistent after a write: a new account
// can be ungrantable on another project's policy, and a create, a binding, a
// disable, an enable or a delete can read back stale. The live probe measured
// each settling in seconds to under two minutes; Google documents propagation
// as typically two and up to seven minutes for an effective grant, which no
// read here waits on.
const (
	// observeFirst is the first wait, doubling to observeCap.
	observeFirst = 2 * time.Second
	observeCap   = 30 * time.Second
	// observeBudget bounds one wait: past it the read-back is a fault the
	// next pass retries.
	observeBudget = 3 * time.Minute
)

// readBack is one kind of read that follows the engine's own write, by what
// it waits to see.
type readBack string

const (
	readCreated    readBack = "the new account to read back"
	readGrantable  readBack = "the new account to become grantable on a project"
	readDelegated  readBack = "Crewlet's Token Creator grant on the account to read back"
	readBindings   readBack = "the account's roles to read back as written"
	readDisabled   readBack = "the account to read back as disabled"
	readEnabled    readBack = "the account to read back as enabled"
	readDeleted    readBack = "the deleted account to read back as gone"
	readLastWrites readBack = "the account to read back as the last sync left it"
	readAPIsOn     readBack = "the APIs Crewlet turned on to read back as on"
)

// The sentences a seat's tool waits on while Google settles, which the Agents
// tab draws as "Waiting: <reason>".
const (
	ReasonCreating = "Google is still creating the agent's account"
	ReasonGranting = "Google is still applying the grant"
	ReasonApplying = "Google is still applying the change"
)

// GrantSettle is how long after Crewlet grants a seat's access Google may
// still refuse the token: the live runs' first mint took up to 1 min 36 s,
// and Google documents a grant as typically applied in 2 and up to 7 minutes.
const GrantSettle = 10 * time.Minute

// settleWindow is how long a seat's tool waits after each kind of write, by
// which of two documented Google behaviours it waits on, and nothing for a
// reason this build does not know. A new account becomes visible within the
// read-back bound: Google's "Create service accounts" page says to wait 60
// seconds or more. A grant takes effect within [GrantSettle]: its "Access
// change propagation" page says typically 2 minutes, potentially 7 or longer.
// Any other change reads back within the bound. A token waits on its grant,
// never on a creation alone. A switch rather than a table, which Gitlet's
// push hook would build at init (cmd/crewlet's hookinit_test.go).
func settleWindow(reason string) time.Duration {
	switch reason {
	case ReasonGranting:
		return GrantSettle
	case ReasonCreating, ReasonApplying:
		return observeBudget
	}
	return 0
}

// settleFor is what a seat's tool waits on after a write for reason at at,
// on this node's clock as the write was read: the sync converts it at
// receipt ([seataccess.StepSettling]).
func settleFor(reason string, at time.Time) *seataccess.StepSettling {
	return &seataccess.StepSettling{Reason: reason, Until: at.Add(settleWindow(reason))}
}

// settledBy is span past the write a recorded settling marks, never sooner
// than the settling itself; the zero Deadline, passed, where none is.
//
// NEVER EARLIER THAN span PAST ANY WRITE IT HOLDS: a settling keeps the
// latest-ending of its lane's writes, each ending its window past its write,
// so its end less its own window, plus span, is no earlier than span past any
// other write whose window is no longer than span. A reason this build does
// not know counts as no window, the later mark.
func settledBy(s *seataccess.Settling, span time.Duration) fleettime.Deadline {
	if s == nil {
		return fleettime.Deadline{}
	}
	return s.Until.Plus(max(span-settleWindow(s.Reason), 0))
}

// reason is what a seat waits on while this read settles.
func (r readBack) reason() string {
	if r == readCreated || r == readGrantable || r == readDelegated {
		return ReasonCreating
	}
	return ReasonApplying
}

// Settling is a read-back that had not shown what the engine's write did when
// its bound ran out: Google's delay, never a refusal, so the next pass retries
// it. Reason is the sentence a seat waits on meanwhile.
type Settling struct {
	What   string
	Reason string
	Waited time.Duration
	Last   error
}

func (s *Settling) Error() string {
	msg := fmt.Sprintf("googlecloud: %s: %s did not happen within %s", s.Reason, s.What, s.Waited.Round(time.Second))
	if s.Last != nil {
		msg += ": " + s.Last.Error()
	}
	return msg
}

func (s *Settling) Unwrap() error { return s.Last }

// SettlingReason is the sentence a seat waits on where err is Google still
// settling the engine's write, and false for any other error.
func SettlingReason(err error) (string, bool) {
	if s, ok := errors.AsType[*Settling](err); ok {
		return s.Reason, true
	}
	return "", false
}

// awaitObserved calls check until it reports done, starting after observeFirst
// and doubling to observeCap, and answers how long it took. Done with an error
// is final at once; past observeBudget it answers a [*Settling] naming the last
// thing check saw. A context ended first answers the context's error.
func awaitObserved(
	ctx context.Context, c googleauth.Clock, what readBack, check func() (bool, error),
) (time.Duration, error) {
	start := c.Now()
	wait := observeFirst
	for {
		done, err := check()
		if done {
			return c.Now().Sub(start), err
		}
		if c.Now().Sub(start)+wait > observeBudget {
			waited := c.Now().Sub(start)
			return waited, &Settling{What: string(what), Reason: what.reason(), Waited: waited, Last: err}
		}
		if serr := c.Sleep(ctx, wait); serr != nil {
			return c.Now().Sub(start), serr
		}
		wait = min(wait*2, observeCap)
	}
}
