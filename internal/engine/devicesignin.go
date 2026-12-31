package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/tracing"
)

// A device sign-in signs a harness in from the Models page with no terminal on the
// node: the node taking the request runs the harness's device-code login
// ([harness.DeviceLogin]), relays its address and code through a coordination record
// ([coord.DeviceSignIn]), and the person approves in their browser; nothing is pasted
// back. One session runs per entry fleet-wide ([ErrSignInInProgress]). On approval the
// login is sealed as the entry's bundle ([secrets.SourceModels]) and the revision
// re-activated so every node restores it, the newest login winning; a failed
// re-activation is said on the record and the next apply carries it. One whose asker's
// session had ended by then is not kept ([Engine.CredentialStands]). A cancel reaches the
// running node through the record; a stopping node fails its sessions, and every node's
// sweep fails a session whose node is gone and removes a lapsed record. An apply that
// removes the model ends its sessions and deletes their records.

// deviceCodeWait is how long a start waits for the harness's address and code
// before answering the sign-in unavailable: past a harness's cold start and its
// first round trip to the vendor, and the bound the API promises the dialog.
const deviceCodeWait = 20 * time.Second

// deviceCodeLifetime holds a session until the harness says how long its code
// lives: OpenAI's documented fifteen minutes, plus the thirty-second grace
// harness's device login allows past it.
const deviceCodeLifetime = 15*time.Minute + 30*time.Second

// deviceSweepInterval is the coordination heartbeat, the cadence a dead node
// stops renewing its presence at, so its sessions fail within a beat of its
// lease lapsing.
const deviceSweepInterval = coord.ReconcileInterval

// deviceFinalWriteBudget bounds the write recording how a session ended, made
// after its context may be gone: a few store round trips. A fresh budget, never
// the approval's leftover, so a re-activation that took its whole budget still
// leaves the session saying how it ended.
const deviceFinalWriteBudget = 10 * time.Second

// deviceApproveBudget bounds an approval's export, seal and re-activation: the
// budget a sealed credential's re-activation already runs under
// ([Engine.rebuildForSealedSecrets]), since the apply rebuilding every entry
// dwarfs the export and the seal.
const deviceApproveBudget = setup.RecordDeadline

// deviceAskBudget bounds one question of whether an approved login may be kept
// ([Engine.awaitStarter]): this node's wait for its rows ([requestReadBudget]),
// and as long for the broker to say how far they must be.
const deviceAskBudget = 2 * requestReadBudget

// deviceAskPause is between two of them where this node can't tell: a replay or
// a broker's election takes seconds, and a node without rows answers at once.
const deviceAskPause = time.Second

var (
	// ErrSignInInProgress is a start for an entry whose session is running.
	ErrSignInInProgress = errors.New("engine: a device sign-in is already running for this model")
	// ErrNoDeviceSignIn is an entry whose harness has no device sign-in.
	ErrNoDeviceSignIn = errors.New("engine: this model's harness has no device sign-in")
	// ErrSignsInWithoutLogin is an entry whose auth mode reads no login, so
	// a device sign-in would store one none of its calls reads.
	ErrSignsInWithoutLogin = errors.New("engine: this model does not sign in with a harness login")
	// ErrDeviceSignInUnavailable is a harness that did not print its code in time,
	// or exited before it did.
	ErrDeviceSignInUnavailable = errors.New("engine: the harness did not start a device sign-in")
	// ErrNoSuchSignIn is a session id no live record names.
	ErrNoSuchSignIn = errors.New("engine: no such device sign-in")
)

// SignInInProgressError is [ErrSignInInProgress] with the running session.
type SignInInProgressError struct{ Running coord.DeviceSignIn }

func (e *SignInInProgressError) Error() string {
	return fmt.Sprintf("%s: session %s on node %s, %s", ErrSignInInProgress,
		e.Running.ID, e.Running.Node, e.Running.Status)
}

func (e *SignInInProgressError) Unwrap() error { return ErrSignInInProgress }

// deviceSignIns is this node's running sessions and the watch that hears
// cancels and sweeps.
type deviceSignIns struct {
	mu      sync.Mutex
	running map[string]*deviceSession

	// base is the node's lifetime context every session runs under, and
	// sessions counts them so a stopping node waits for their last write.
	base     context.Context
	sessions sync.WaitGroup

	cancel context.CancelFunc
	done   chan struct{}

	// stopping refuses new sessions once the node has begun ending them:
	// set under mu before [Engine.stopDeviceSignIns] waits on sessions, and
	// read under mu where a start adds to it, so no session is added to a
	// wait that has begun.
	stopping bool

	// login is harness.DeviceLogin outside a test, and asks
	// [Engine.starterStands].
	login deviceLogin
	asks  func(ctx context.Context, name string) error

	// approveBudget and finalBudget are [deviceApproveBudget] and
	// [deviceFinalWriteBudget] outside a test.
	approveBudget, finalBudget time.Duration
}

// deviceLogin is [harness.DeviceLogin].
type deviceLogin func(ctx context.Context, p *harness.Provider, stamp harness.Stamper, out func(harness.DeviceCode),
	keep func(context.Context) error) error

// deviceSession is one session this node runs: reserved under the entry's key
// before its record is claimed, so neither a second start on this node nor
// this node's own sweep reads the session as nobody's while its record is
// being written ([Engine.sessionOver]).
type deviceSession struct {
	id     uuid.UUID
	record coord.DeviceSignIn
	cancel context.CancelCauseFunc
	// done is closed once the session's last write is made.
	done chan struct{}
}

// errSessionCancelled, errNodeStopping and errModelRemoved are why a session's
// context ended.
var (
	errSessionCancelled = errors.New("a person cancelled the sign-in")
	errNodeStopping     = errors.New("the node signing in stopped; start again")
	errModelRemoved     = errors.New("the model was removed")
)

// startDeviceSignIns opens the watch and the sweep.
func (e *Engine) startDeviceSignIns(ctx context.Context) {
	d := &e.signIns
	base, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d.mu.Lock()
	d.base, d.cancel, d.done = base, cancel, make(chan struct{})
	d.mu.Unlock()
	if e.backends == nil || e.backends.Fleet == nil {
		close(d.done)
		return
	}
	go func() {
		defer close(d.done)
		var watching sync.WaitGroup
		watching.Go(func() {
			watchRecords(base, "device_sign_in", e.backends.Fleet.WatchDeviceSignIns,
				func(u coord.DeviceSignInUpdate) bool { return u.Current },
				func(ctx context.Context, u coord.DeviceSignInUpdate) {
					if u.SignIn != nil {
						e.heardDeviceSignIn(ctx, *u.SignIn)
					}
				})
		})
		ticker := time.NewTicker(deviceSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-base.Done():
				watching.Wait()
				return
			case <-ticker.C:
				e.sweepDeviceSignIns(base)
			}
		}
	}()
}

// stopDeviceSignIns ends every session this node runs as failed, waits for
// their last writes, and ends the watch.
func (e *Engine) stopDeviceSignIns() {
	d := &e.signIns
	d.mu.Lock()
	d.stopping = true
	cancel, done := d.cancel, d.done
	for _, s := range d.running {
		s.cancel(errNodeStopping)
	}
	d.mu.Unlock()
	d.sessions.Wait()
	if cancel != nil {
		cancel()
		<-done
	}
}

// StartDeviceSignIn starts a device sign-in for an entry on this node and
// answers its record once the harness has printed its address and code.
//
// Refused with [ErrNoModel], [ErrNoDeviceSignIn], [ErrSignsInWithoutLogin], a
// [SignInInProgressError] naming the running session, or
// [ErrDeviceSignInUnavailable] when the harness did not print its code within
// [deviceCodeWait] (its first line said why).
//
//nolint:contextcheck // the session runs on the node's lifetime (signIns.base), never the request's: the person approves minutes after the request returns
func (e *Engine) StartDeviceSignIn(ctx context.Context, key string, by iam.Actor) (coord.DeviceSignIn, error) {
	agent, err := e.deviceEntry(key)
	if err != nil {
		return coord.DeviceSignIn{}, err
	}
	if e.backends == nil || e.backends.Fleet == nil {
		return coord.DeviceSignIn{}, errors.New("engine: this node has no coordination store to hold the session")
	}
	// ON THE FLEET'S TIME: a status read or a sweep on another node judges it.
	started := e.FleetTime().Started()
	record := coord.DeviceSignIn{
		ID: uuid.New(), Entry: key, Node: e.selfNode(), Status: coord.DeviceStarting,
		StartedAt: started, ExpiresAt: started.Deadline(deviceCodeWait + deviceCodeLifetime),
		By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID,
	}
	session, login, err := e.reserveDeviceSession(record)
	if err != nil {
		return coord.DeviceSignIn{}, err
	}
	stored, err := e.claimDeviceSignIn(ctx, record)
	if err != nil {
		e.unreserveDeviceSession(session.deviceSession, false)
		return coord.DeviceSignIn{}, err
	}

	type coded struct {
		record coord.DeviceSignIn
		err    error
	}
	codes := make(chan coded, 1)
	ended := make(chan coord.DeviceSignIn, 1)
	sessionCtx, cancel := session.ctx, session.cancel
	through := auth.BegunThrough(ctx, by)
	go func() {
		defer cancel(nil)
		// STAMPED ON THE FLEET'S TIME, under the session's own context: a
		// sign-in on a node not yet measured waits for its beat, and fails
		// with the session if it ends first.
		loginErr := login(sessionCtx, agent, e.FleetTime(), func(code harness.DeviceCode) {
			pending, werr := e.updateDeviceSignIn(sessionCtx, key, stored.ID, func(s *coord.DeviceSignIn) bool {
				if s.Status.Ended() {
					return false
				}
				s.URL, s.Code = code.URL, code.Code
				if code.Lifetime > 0 {
					s.ExpiresAt = e.FleetTime().DeadlineIn(code.Lifetime)
				}
				if s.Status == coord.DeviceStarting {
					s.Status = coord.DevicePending
				}
				return true
			})
			if werr != nil {
				// A CODE NOBODY CAN READ IS NO SIGN-IN: the person
				// sees nothing to approve, so the session ends here
				// rather than waiting out an unrecorded code.
				werr = fmt.Errorf("the device code could not be recorded for the person to read: %w", werr)
				log.WarnContext(sessionCtx, "device_sign_in_not_recorded", "provider", key, "error", werr)
				cancel(werr)
			}
			select {
			case codes <- coded{record: pending, err: werr}:
			default:
			}
		}, func(ctx context.Context) error { return e.awaitStarter(ctx, through) })
		final := e.endDeviceSignIn(sessionCtx, key, stored.ID, agent, by, loginErr)
		e.unreserveDeviceSession(session.deviceSession, true)
		ended <- final
	}()

	// endOf is the session's end, once it is cancelled: what its record
	// says, or, where the person's request ends first, the session as it
	// was claimed. A harness slow to exit holds the session, never the request.
	endOf := func() (coord.DeviceSignIn, bool) {
		select {
		case final := <-ended:
			return final, true
		case <-ctx.Done():
			return stored, false
		}
	}
	wait := time.NewTimer(deviceCodeWait)
	defer wait.Stop()
	select {
	case got := <-codes:
		if got.err != nil {
			final, _ := endOf()
			return final, fmt.Errorf("%w: %w", ErrDeviceSignInUnavailable, got.err)
		}
		return got.record, nil
	case final := <-ended:
		if final.Status == coord.DeviceApproved {
			return final, nil
		}
		return final, fmt.Errorf("%w: %s", ErrDeviceSignInUnavailable, final.Detail)
	case <-wait.C:
		why := fmt.Errorf("the harness printed no device code within %s", deviceCodeWait)
		cancel(why)
		final, ok := endOf()
		if !ok {
			return final, fmt.Errorf("%w: %w", ErrDeviceSignInUnavailable, why)
		}
		return final, fmt.Errorf("%w: %s", ErrDeviceSignInUnavailable, final.Detail)
	case <-ctx.Done():
		// The person's request ended; the session goes on, and its record
		// says how it is doing.
		return stored, ctx.Err()
	}
}

// reservedSession is a session reserved on this node and the context it runs
// under.
type reservedSession struct {
	*deviceSession
	ctx context.Context
}

// reserveDeviceSession reserves record's entry for a session on this node:
// refused while the node is stopping or has not started, and with a
// [SignInInProgressError] where this node already runs one for the entry. The
// session counts in the node's wait from here, so a stop that begins after
// this waits for it.
func (e *Engine) reserveDeviceSession(record coord.DeviceSignIn) (reservedSession, deviceLogin, error) {

	d := &e.signIns
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.base == nil:
		return reservedSession{}, nil, errors.New("engine: this node runs no device sign-ins: it has not started")
	case d.stopping:
		return reservedSession{}, nil, fmt.Errorf("%w: %w", ErrDeviceSignInUnavailable, errNodeStopping)
	}
	if running := d.running[record.Entry]; running != nil {
		return reservedSession{}, nil, &SignInInProgressError{Running: running.record}
	}
	// THE NODE'S LIFETIME, NOT THE REQUEST'S: the person approves minutes
	// after the request; the node's stop fails it ([Engine.stopDeviceSignIns]).
	ctx, cancel := context.WithCancelCause(d.base)
	session := &deviceSession{id: record.ID, record: record, cancel: cancel, done: make(chan struct{})}
	if d.running == nil {
		d.running = map[string]*deviceSession{}
	}
	d.running[record.Entry] = session
	d.sessions.Add(1)
	login := d.login
	if login == nil {
		login = harness.DeviceLogin
	}
	return reservedSession{deviceSession: session, ctx: ctx}, login, nil
}

// awaitStarter is [Engine.starterStands] for a login that somebody approved at its
// vendor, and would have to approve again: asked until this node can tell, for as
// long as a node may be behind before that is anybody's concern ([statelog.StallGrace]),
// and ONCE where run is over, since a person's cancel or the node's stop waits for it.
func (e *Engine) awaitStarter(run context.Context, name string) error {
	asks := e.signIns.asks
	if asks == nil {
		asks = e.starterStands
	}
	long := time.NewTimer(statelog.StallGrace)
	defer long.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(run), deviceAskBudget)
		err := asks(ctx, name)
		cancel()
		if errors.Is(err, errStarterUnknown) {
			select {
			case <-time.After(deviceAskPause):
				continue
			case <-long.C:
			case <-run.Done():
			}
		}
		if err != nil {
			return fmt.Errorf("%w; start it again", err)
		}
		return nil
	}
}

// budget is a test's budget where it set one, else the constant.
func (d *deviceSignIns) budget(set, constant time.Duration) time.Duration {
	if set > 0 {
		return set
	}
	return constant
}

// unreserveDeviceSession takes a session off this node's entries once it is
// over (ran) or was never started (its claim refused), says it is done, and
// takes it out of the node's wait.
func (e *Engine) unreserveDeviceSession(s *deviceSession, ran bool) {
	d := &e.signIns
	d.mu.Lock()
	if running := d.running[s.record.Entry]; running == s {
		delete(d.running, s.record.Entry)
	}
	d.mu.Unlock()
	if !ran {
		s.cancel(nil)
	}
	close(s.done)
	d.sessions.Done()
}

// deviceEntry is an entry a device sign-in can sign in, with its config.
func (e *Engine) deviceEntry(key string) (*harness.Provider, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoModel, key)
	}
	spec, declared := c.Config.Providers.LLM[key]
	agent, ok := e.harnessEntry(key)
	if !declared || !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoModel, key)
	}
	profile := agent.Profile()
	if !profile.HasDeviceLogin() {
		return nil, fmt.Errorf("%w: %s", ErrNoDeviceSignIn, agent.Harness())
	}
	if mode := spec.ResolvedAuthMode(); mode != config.AuthSubscription {
		return nil, fmt.Errorf("%w: %s signs in with auth.mode %s; change "+
			"how it signs in first", ErrSignsInWithoutLogin, key, mode)
	}
	return agent, nil
}

// claimDeviceSignIn writes a new session's record: a create, or a replacement
// of a record whose session is over. A running session refuses it.
func (e *Engine) claimDeviceSignIn(ctx context.Context, record coord.DeviceSignIn) (coord.DeviceSignIn, error) {
	fleet := e.backends.Fleet
	for range 4 {
		stored, created, err := fleet.CreateDeviceSignIn(ctx, record)
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if created {
			return stored, nil
		}
		held, found, err := fleet.DeviceSignIn(ctx, record.Entry)
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if !found {
			continue
		}
		live, err := e.liveNodeSet(ctx)
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if !e.sessionOver(held, live) {
			return coord.DeviceSignIn{}, &SignInInProgressError{Running: held}
		}
		record.Version = held.Version
		stored, replaced, err := fleet.UpdateDeviceSignIn(ctx, record)
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if replaced {
			return stored, nil
		}
	}
	return coord.DeviceSignIn{}, fmt.Errorf("%w: the session record of %s kept moving", coord.ErrUnavailable, record.Entry)
}

// sessionOver reports whether a record's session is over: ended, lapsed, or
// held by a node that is gone (or, for this node, one it does not run). With
// no lease view (live nil) another node's session is never judged gone:
// UNKNOWN IS NOT DEAD, and judged so, a start would replace a session a person
// is typing the code of.
func (e *Engine) sessionOver(s coord.DeviceSignIn, live map[string]bool) bool {
	if s.Status.Ended() || s.Lapsed(e.FleetTime()) {
		return true
	}
	if s.Node == e.selfNode() {
		e.signIns.mu.Lock()
		defer e.signIns.mu.Unlock()
		running := e.signIns.running[s.Entry]
		return running == nil || running.id != s.ID
	}
	return live != nil && !live[s.Node]
}

// updateDeviceSignIn applies change to the entry's record while it still names
// session id, at the version read, retrying a lost race. change reports
// whether there is anything to write.
func (e *Engine) updateDeviceSignIn(ctx context.Context, key string, id uuid.UUID,
	change func(*coord.DeviceSignIn) bool) (coord.DeviceSignIn, error) {

	fleet := e.backends.Fleet
	for range 8 {
		held, found, err := fleet.DeviceSignIn(ctx, key)
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if !found || held.ID != id {
			return coord.DeviceSignIn{}, fmt.Errorf("%w: session %s of %s", ErrNoSuchSignIn, id, key)
		}
		next := held
		if !change(&next) {
			return held, nil
		}
		stored, ok, err := fleet.UpdateDeviceSignIn(ctx, signInWithin(next))
		if err != nil {
			return coord.DeviceSignIn{}, err
		}
		if ok {
			return stored, nil
		}
	}
	return coord.DeviceSignIn{}, fmt.Errorf("%w: the session record of %s kept moving", coord.ErrUnavailable, key)
}

// signInWithin is s with its Detail cut to half as many bytes again, marked,
// until the record fits [coord.SmallValueBytes]: a harness's failure line is
// useful at its head, and a record past the bound is refused. One whose
// address or code alone is past it stays past it, and is refused.
func signInWithin(s coord.DeviceSignIn) coord.DeviceSignIn {
	out := s
	for detail := len(s.Detail); out.EncodedSize() > coord.SmallValueBytes && detail > 0; {
		detail /= 2
		out.Detail = textcut.Within(s.Detail, detail)
	}
	return out
}

// endDeviceSignIn records how a session ended: approved (its login sealed and
// the revision re-activated), expired, cancelled or failed; a session whose
// model was removed deletes its record instead.
func (e *Engine) endDeviceSignIn(sessionCtx context.Context, key string, id uuid.UUID,
	agent *harness.Provider, by iam.Actor, loginErr error) coord.DeviceSignIn {

	status, detail := coord.DeviceApproved, ""
	var revision string
	var epoch uint64
	cause := context.Cause(sessionCtx)
	switch {
	case loginErr == nil:
		approving, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx),
			e.signIns.budget(e.signIns.approveBudget, deviceApproveBudget))
		var err error
		revision, epoch, err = e.sealDeviceLogin(approving, key, agent, by)
		cancel()
		switch {
		case errors.Is(err, errModelRemoved):
			status, detail, cause = coord.DeviceCancelled, err.Error(), err
		case err != nil:
			// THE HARNESS SIGNED IN, so the session is approved; where the
			// login could not be stored or carried to the fleet, the
			// record says what is left to do.
			detail = err.Error()
		}
	case errors.Is(loginErr, harness.ErrDeviceCodeExpired):
		status, detail = coord.DeviceExpired, "the code expired before it was approved"
	case errors.Is(cause, errSessionCancelled):
		status = coord.DeviceCancelled
	case errors.Is(cause, errModelRemoved):
		status, detail = coord.DeviceCancelled, cause.Error()
	case cause != nil:
		status, detail = coord.DeviceFailed, cause.Error()
	default:
		status, detail = coord.DeviceFailed, loginErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx),
		e.signIns.budget(e.signIns.finalBudget, deviceFinalWriteBudget))
	defer cancel()
	if errors.Is(cause, errModelRemoved) {
		// THE RECORD GOES WITH ITS MODEL, deleted by the session that held it.
		e.dropDeviceSignIn(ctx, key, id)
		log.InfoContext(ctx, "device_sign_in_ended", "provider", key, "session", id.String(),
			"status", string(status), "detail", detail)
		e.publishSignInEnded(ctx, key, status, false, by.Name, string(by.Kind), by.OperatorID)
		return coord.DeviceSignIn{ID: id, Entry: key, Status: status, Detail: detail}
	}
	final, err := e.updateDeviceSignIn(ctx, key, id, func(s *coord.DeviceSignIn) bool {
		s.Status, s.Detail, s.RevisionID, s.Epoch = status, detail, revision, epoch
		return true
	})
	if err != nil {
		log.WarnContext(ctx, "device_sign_in_end_not_recorded", "provider", key,
			"status", string(status), "error", err,
			"detail", "every node's sweep marks the session failed once its record lapses")
		final = coord.DeviceSignIn{ID: id, Entry: key, Status: status, Detail: detail}
	}
	log.InfoContext(ctx, "device_sign_in_ended", "provider", key, "session", id.String(),
		"status", string(status), "detail", detail)
	e.publishSignInEnded(ctx, key, status, detail != "", by.Name, string(by.Kind), by.OperatorID)
	return final
}

// publishSignInEnded audits how a device sign-in ended, as a `model_acted` of
// the person who started it: its route answered with a pending code, and the
// outcome is decided minutes later on the node that ran it. faulted is an
// approved session whose login could not be stored or carried to the fleet.
func (e *Engine) publishSignInEnded(ctx context.Context, key string,
	status coord.DeviceSignInStatus, faulted bool, actorName, actorKind, operatorID string) {

	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	outcome := types.AuditApplied
	if status == coord.DeviceFailed || (status == coord.DeviceApproved && faulted) {
		outcome = types.AuditFailed
	}
	ev := events.NewFrom(types.NewModelActed(types.ModelActed{ActorName: actorName,
		ActorKind: actorKind, OperatorID: operatorID, Action: types.ModelDeviceSignInEnded,
		ProviderKey: key, Status: string(status), Outcome: outcome}), tracing.TraceOf(ctx))
	ev.Source = types.OperatorSource
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deviceFinalWriteBudget)
	defer cancel()
	if err := e.backends.Queue.Publish(publishCtx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "device_sign_in_end_not_audited", "provider", key,
			"status", string(status), "error", err,
			"detail", "the session's record and the log line say how it ended")
	}
}

// sealDeviceLogin exports the login a device sign-in made as the entry's
// bundle, seals it, and re-activates the revision so every node restores it,
// answering the activation it produced.
func (e *Engine) sealDeviceLogin(ctx context.Context, key string, agent *harness.Provider,
	by iam.Actor) (string, uint64, error) {

	// A MODEL REMOVED WHILE IT SIGNED IN stores nothing: nothing would read the login.
	if c := e.Company(); c == nil || c.Config == nil || !declaresModel(c.Config, key) {
		return "", 0, fmt.Errorf("%w while it signed in; its login was not stored", errModelRemoved)
	}
	blob, err := agent.ExportBundle(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("the harness signed in, and its login could not be exported: %w", err)
	}
	name := e.bundleVariable(key)
	store := fleetsecrets.New(e.backends.Fleet, e.cipher)
	if err = store.Set(ctx, name, blob, secrets.Author{Name: by.Name, Kind: string(by.Kind),
		OperatorID: by.OperatorID}, secrets.SourceModels, e.now()); err != nil {
		return "", 0, fmt.Errorf("the harness signed in on %s, and its login could not be stored as %s: %w",
			e.selfNode(), name, err)
	}
	writer := e.configWriterOrNil()
	if writer == nil {
		return "", 0, fmt.Errorf("the login is stored as %s, and this node cannot re-activate "+
			"the revision; other nodes take it at the next apply", name)
	}
	if err = writer.Reload(ctx, deviceSignInSummary(key), by); err != nil {
		return "", 0, fmt.Errorf("the login is stored as %s, and the re-activation that carries "+
			"it to every node failed: %w", name, err)
	}
	target, found, err := e.backends.Fleet.Target(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("the login is stored as %s and the revision re-activated, and "+
			"the activation could not be read back: %w", name, err)
	}
	if !found {
		return "", 0, nil
	}
	return target.RevisionID, uint64(max(target.Epoch, 0)), nil
}

// deviceSignInSummary is the summary of the re-activation a device sign-in
// makes, its key cut to [deviceSignInKeyBytes] so that even escaped whole it
// fits the activation pointer's coord.MaxSummaryBytes.
func deviceSignInSummary(key string) string {
	return "reload: device sign-in for " + textcut.Within(key, deviceSignInKeyBytes)
}

// deviceSignInKeyBytes bounds the provider key in [deviceSignInSummary]: six
// bytes a byte escaped is under coord.MaxSummaryBytes with room for the words.
const deviceSignInKeyBytes = 512

// bundleVariable is the secret an entry's credential bundle is read from: the
// ${VAR} its auth.credential_bundle names, else the convention
// ([harnessprofile.BundleVarName]).
func (e *Engine) bundleVariable(key string) string {
	if c := e.Company(); c != nil && c.Config != nil {
		if spec, ok := c.Config.Providers.LLM[key]; ok {
			source := spec.CredentialSources(key).Bundle
			if name, whole := envref.Whole(source.Value); whole {
				return name
			}
			if source.Fallback != "" {
				return source.Fallback
			}
		}
	}
	return harnessprofile.BundleVarName(key)
}

// CancelDeviceSignIn cancels a running session by id: at once where this node
// runs it, and through the record where another does. An ended session
// answers as it ended; [ErrNoSuchSignIn] for an id no live record names.
func (e *Engine) CancelDeviceSignIn(ctx context.Context, id uuid.UUID, by iam.Actor) (coord.DeviceSignIn, error) {
	held, err := e.DeviceSignIn(ctx, id)
	if err != nil {
		return coord.DeviceSignIn{}, err
	}
	if held.Status.Ended() {
		return held, nil
	}
	d := &e.signIns
	d.mu.Lock()
	running := d.running[held.Entry]
	d.mu.Unlock()
	if running != nil && running.id == id {
		running.cancel(errSessionCancelled)
		log.InfoContext(ctx, "device_sign_in_cancelled", "provider", held.Entry,
			"session", id.String(), "by", by.Name)
		// THE SESSION'S OWN END, which its last write precedes: answered
		// as it ended, or as it stands where the caller stops waiting.
		select {
		case <-running.done:
		case <-ctx.Done():
			return coord.DeviceSignIn{}, ctx.Err()
		}
		return e.DeviceSignIn(ctx, id)
	}
	return e.updateDeviceSignIn(ctx, held.Entry, id, func(s *coord.DeviceSignIn) bool {
		if s.Status.Ended() || s.Status == coord.DeviceCancelRequested {
			return false
		}
		s.Status = coord.DeviceCancelRequested
		return true
	})
}

// DeviceSignIn reads a session by id, [ErrNoSuchSignIn] where no live record
// names it.
func (e *Engine) DeviceSignIn(ctx context.Context, id uuid.UUID) (coord.DeviceSignIn, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return coord.DeviceSignIn{}, fmt.Errorf("%w: %s", ErrNoSuchSignIn, id)
	}
	all, err := e.backends.Fleet.ListDeviceSignIns(ctx)
	if err != nil {
		return coord.DeviceSignIn{}, err
	}
	for _, s := range all {
		if s.ID == id && !s.Lapsed(e.FleetTime()) {
			return s, nil
		}
	}
	return coord.DeviceSignIn{}, fmt.Errorf("%w: %s", ErrNoSuchSignIn, id)
}

// heardDeviceSignIn acts on a record this node heard: a cancel asked of a
// session it runs.
func (e *Engine) heardDeviceSignIn(_ context.Context, s coord.DeviceSignIn) {
	if s.Status != coord.DeviceCancelRequested || s.Node != e.selfNode() {
		return
	}
	d := &e.signIns
	d.mu.Lock()
	defer d.mu.Unlock()
	if running := d.running[s.Entry]; running != nil && running.id == s.ID {
		running.cancel(errSessionCancelled)
	}
}

// sweepDeviceSignIns removes every lapsed record and fails every session whose
// node is gone or no longer runs it.
func (e *Engine) sweepDeviceSignIns(ctx context.Context) {
	fleet := e.backends.Fleet
	all, err := fleet.ListDeviceSignIns(ctx)
	if err != nil {
		log.WarnContext(ctx, "device_sign_ins_not_swept", "error", err,
			"detail", "the sessions could not be listed; the next sweep tries again")
		return
	}
	if len(all) == 0 {
		return
	}
	live, err := e.liveNodeSet(ctx)
	if err != nil {
		log.WarnContext(ctx, "device_sign_ins_not_swept", "error", err,
			"detail", "the live nodes could not be listed, so no session is judged orphaned "+
				"on this sweep")
		return
	}
	for _, s := range all {
		switch {
		case s.Lapsed(e.FleetTime()):
			if _, err := fleet.DeleteDeviceSignIn(ctx, s.Entry, s.Version); err != nil {
				log.WarnContext(ctx, "device_sign_in_not_removed", "provider", s.Entry,
					"session", s.ID.String(), "error", err,
					"detail", "a lapsed session reads as absent everywhere; the next sweep removes it")
			}
		case !s.Status.Ended() && e.sessionOver(s, live):
			failed := s
			failed.Status, failed.Detail = coord.DeviceFailed, errNodeStopping.Error()
			_, ok, err := fleet.UpdateDeviceSignIn(ctx, failed)
			switch {
			case err != nil:
				log.WarnContext(ctx, "device_sign_in_orphan_not_failed", "provider", s.Entry,
					"session", s.ID.String(), "node", s.Node, "error", err)
			case ok:
				log.InfoContext(ctx, "device_sign_in_orphaned", "provider", s.Entry,
					"session", s.ID.String(), "node", s.Node,
					"detail", "the node running the sign-in is gone; the session is failed so "+
						"a new one can start")
				// THE NODE THAT RAN IT CANNOT SAY SO, so the sweep that
				// ended it does, once: the update above is conditional.
				e.publishSignInEnded(ctx, s.Entry, coord.DeviceFailed, false, s.By,
					string(s.ByKind), s.OperatorID)
			}
		}
	}
}

// clearRemovedDeviceSignIns ends this node's device sign-ins for every model the
// next revision removed, each deleting its own record, and deletes every such
// record whose session is over, as [Engine.clearRemovedModelChecks] does.
func (e *Engine) clearRemovedDeviceSignIns(ctx context.Context, next *Company) {
	if next == nil || next.Config == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if err := e.fleetCompany(ctx, next); err != nil {
		log.DebugContext(ctx, "device_sign_ins_not_swept", "reason", err.Error(),
			"detail", "a removed model's sign-in is ended by the company the fleet is pointed "+
				"at; this one is not it yet")
		return
	}
	d := &e.signIns
	d.mu.Lock()
	for entry, s := range d.running {
		if !declaresModel(next.Config, entry) {
			s.cancel(errModelRemoved)
		}
	}
	d.mu.Unlock()
	fleet := e.backends.Fleet
	all, err := fleet.ListDeviceSignIns(ctx)
	if err != nil {
		log.WarnContext(ctx, "device_sign_ins_not_swept", "error", err,
			"detail", "a removed model's sign-in record stays until it lapses")
		return
	}
	live, err := e.liveNodeSet(ctx)
	if err != nil {
		log.WarnContext(ctx, "device_sign_ins_not_swept", "error", err,
			"detail", "the live nodes could not be listed; each node ends its own sessions")
		return
	}
	for _, s := range all {
		if declaresModel(next.Config, s.Entry) || !e.sessionOver(s, live) {
			continue
		}
		if _, err := fleet.DeleteDeviceSignIn(ctx, s.Entry, s.Version); err != nil {
			log.WarnContext(ctx, "device_sign_in_not_cleared", "provider", s.Entry, "error", err)
		}
	}
}

// dropDeviceSignIn deletes the entry's record while it still names session id.
func (e *Engine) dropDeviceSignIn(ctx context.Context, key string, id uuid.UUID) {
	fleet := e.backends.Fleet
	held, found, err := fleet.DeviceSignIn(ctx, key)
	if err == nil && found && held.ID == id {
		_, err = fleet.DeleteDeviceSignIn(ctx, key, held.Version)
	}
	if err != nil {
		log.WarnContext(ctx, "device_sign_in_not_cleared", "provider", key, "session", id.String(),
			"error", err, "detail", "the record lapses on its own")
	}
}

// declaresModel reports whether c configures the model key.
func declaresModel(c *config.Company, key string) bool {
	_, ok := c.Providers.LLM[key]
	return ok
}

// liveNodeSet is the nodes holding a presence lease ([Engine.liveNodes]), this
// one always among them; nil for a node with no lease view, which knows of no
// other node and so cannot say one is gone.
func (e *Engine) liveNodeSet(ctx context.Context) (map[string]bool, error) {
	if e.backends == nil || e.backends.Coord == nil {
		return nil, nil
	}
	nodes, err := e.liveNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{e.selfNode(): true}
	for _, node := range nodes {
		out[node] = true
	}
	return out, nil
}
