package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT SOMEBODY BEGINS ENDS WITH THE SESSION THEY BEGAN IT IN, also where nobody shows
// that session as it is finished: a sign-in at a vendor ([Engine.CompleteSignIn]), a
// model's by a code ([Engine.StartDeviceSignIn]), an app made for an agent
// (internal/api/trips). Each keeps the credential's name ([auth.BegunThrough]) and asks
// here before anything that comes of it is kept. Otherwise whoever had got into an
// account goes on with it once they were signed out.

// errStarterOut and errStarterUnknown are why nothing is kept of it, in the words that
// its page and its record say.
var (
	errStarterOut     = errors.New("the Crewlet session that this was started in has ended")
	errStarterUnknown = errors.New("this node could not tell whether the Crewlet session that this was started in still stands")
)

// starterAskBudget bounds one question of whether what somebody began may be kept
// ([Engine.awaitStarter]): this node's wait for its rows ([requestReadBudget]), and once
// more where their file was replaced meanwhile ([statelog.OnOneFile]).
const starterAskBudget = 2 * requestReadBudget

// starterAskPause is between two of them where this node can't tell: a replay or
// a broker's election takes seconds, and a node without rows answers at once.
const starterAskPause = time.Second

// CredentialStands reports whether the session or the machine token called name still
// lets its holder in, ON ROWS THAT HOLD ALL THE IDENTITY LOG DID as this was asked. A
// request is judged on the rows as they are, since one too many ends with the next;
// what is asked here stays.
//
// A TOKEN OF A NODE'S FILE, AND THE DEVELOPMENT PRINCIPAL, end with that file, which may
// be another node's: they stand.
func (e *Engine) CredentialStands(ctx context.Context, name string) (bool, error) {
	switch {
	case iam.ValidSessionName(name), iam.ValidMachineTokenName(name):
	case strings.HasPrefix(name, iam.TokenLoginPrefix), strings.HasPrefix(name, auth.DevPrincipalLoginPrefix):
		return true, nil
	default:
		return false, fmt.Errorf("engine: %q is no credential whose end this node can tell", name)
	}
	return e.standsInFile(ctx, e.domainEstate(), name)
}

// standsInFile is [Engine.CredentialStands] once the rows of file hold all that, and READ FROM
// THAT FILE: a snapshot put in place after the wait can end before it.
func (e *Engine) standsInFile(ctx context.Context, file statelog.Opened, name string) (stands bool, err error) {
	err = statelog.WholeOnOneFile(file, func() (err error) {
		rows, end, err := e.provenRows(ctx)
		if err == nil {
			stands, err = e.standsOnRows(ctx, rows, end, name)
		}
		return err
	})
	return err == nil && stands, err
}

// standsOnRows is whether the session or the machine token called name stands on rows, which
// hold all that the log did up to end.
func (e *Engine) standsOnRows(ctx context.Context, rows callerRows, end uint64, name string) (bool, error) {
	clock := e.FleetTime().WithinAtMost(fleettime.WindowClockErr)
	if lineage, isSession := strings.CutPrefix(name, iam.SessionPrefix); isSession {
		held, err := rows.standing(ctx, lineage, end)
		if err == nil {
			err = vouched(name, held.Vouch.Lag, held.Vouch.Deferred)
		}
		return err == nil && held.Live(clock), err
	}
	row, err := rows.machineToken(ctx, credential.Token{ID: strings.TrimPrefix(name, iam.MachineTokenPrefix)})
	if err == nil {
		err = vouched(name, row.Lag, row.Deferred)
	}
	// ONE THAT HAS NO ROW IS GONE, which CheckHeld can't tell: these rows hold every one there was.
	return err == nil && credential.CheckHeld(row, clock, statelog.StallGrace).Answer == credential.TokenValid, err
}

// vouched is nil where rows that are so far behind, and hold a record that can't be read
// or none, can say whether the credential called name stands.
func vouched(name string, lag time.Duration, deferred bool) error {
	if lag > statelog.StallGrace || deferred {
		return cannotJudge("this node's rows can't say whether " + name + " still stands")
	}
	return nil
}

// provenRows is the rows that this node checks people on once they hold all that the
// identity log did as this was asked, and where that ended: waited for, for
// [requestReadBudget] at most.
//
// A BARRIER PROVES WHERE THAT ENDS, where [Engine.IdentityLogEnd] is the broker's word: a
// former leader's is from before what the others have written since. A COPY OUT OF SERVICE
// PROVES NOTHING, even of what it holds: another data node says it, or nobody can tell.
func (e *Engine) provenRows(ctx context.Context) (rows callerRows, end uint64, err error) {
	rows, ok := e.callerRows(ctx)
	if !ok || rows.own == nil {
		return rows, 0, errNoCoreRuntime
	}
	s, err := e.stateLogOf()
	if err != nil {
		return rows, 0, err
	}
	running := s.Domain(iamdomain.Domain{}.Name())
	if running == nil || running.reader == nil {
		return rows, 0, errors.New("engine: the identity log is not running on this node")
	}
	ctx, cancel := context.WithTimeout(ctx, requestReadBudget)
	defer cancel()
	at, err := running.reader.End(ctx)
	if err != nil {
		return rows, 0, fmt.Errorf("%w: learn where the identity log ends: %w", statelog.ErrUnavailable, err)
	}
	end, rows.proof = uint64(at.Packed()), true
	if err = rows.awaitApplied(ctx, end); err != nil {
		return rows, 0, fmt.Errorf("engine: wait for the rows to hold all that the identity log does: %w", err)
	}
	return rows, end, nil
}

// starterStands is nil while what was begun through the credential called name may be
// kept, and otherwise why not: [errStarterOut], or [errStarterUnknown] with what kept this
// node from telling.
func (e *Engine) starterStands(ctx context.Context, name string) error {
	stands, err := e.CredentialStands(ctx, name)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errStarterUnknown, err)
	case !stands:
		return errStarterOut
	}
	return nil
}

// awaitLanded is [Engine.awaitStarter] for whoever set out for a vendor and is back with what
// that hands out once. THEIR BROWSER WAITS, so for no longer than [oauthStoreBudget], and for
// that long whatever becomes of it: they would have to approve it all again.
func (e *Engine) awaitLanded(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.signIns.budget(e.landingWait, oauthStoreBudget))
	defer cancel()
	return e.awaitStarter(ctx, name)
}

// awaitStarter is [Engine.starterStands] for what somebody approved at its vendor, and
// would have to approve again: asked until this node can tell, for as long as a node may
// be behind before that is anybody's concern ([statelog.StallGrace]), and ONCE where run
// is over, since a person's cancel or the node's stop waits for it.
func (e *Engine) awaitStarter(run context.Context, name string) error {
	asks := e.starterAsks
	if asks == nil {
		asks = e.starterStands
	}
	long := time.NewTimer(statelog.StallGrace)
	defer long.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(run), starterAskBudget)
		err := asks(ctx, name)
		cancel()
		if errors.Is(err, errStarterUnknown) {
			select {
			case <-time.After(starterAskPause):
				continue
			case <-long.C:
			case <-run.Done():
			}
		}
		return err
	}
}
