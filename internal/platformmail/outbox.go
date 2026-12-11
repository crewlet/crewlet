package platformmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

var log = logging.Get("platform_mail")

const (
	// MaxQueued bounds the mail the fleet holds unsent. Each is an
	// invitation somebody issued, so a thousand is a hook out of reach for
	// days; past it a mail is not queued, and its link is shown to whoever
	// made it.
	MaxQueued = 1000

	// backoffBase and backoffCeiling are the wait between attempts: five
	// seconds doubling to five minutes, so a hook that restarts is reached
	// again within seconds and one down for hours is asked once every five
	// minutes per mail.
	backoffBase    = 5 * time.Second
	backoffCeiling = 5 * time.Minute
	backoffJitter  = 0.2

	// claimHold is how long a claimed attempt keeps peers off a mail: twice
	// an attempt's bound, so a slow attempt is never sent twice at once and
	// a node that died holding one hands it on within seconds.
	claimHold = 2 * attemptTimeout

	// pollInterval is how often a sweeping node reads the queue when nothing
	// in it is due sooner: mail a peer queued and could not send, and
	// claims that lapsed. One small read a minute.
	pollInterval = time.Minute

	// settleTimeout bounds recording an attempt's outcome, which outlives
	// the attempt's context: a mail the hook took must leave the queue.
	settleTimeout = 10 * time.Second

	// withdrawTries bounds a withdrawal's reads: a mail moves under it only
	// by an attempt's claim and that attempt's settle, so a third read finds
	// it still or gone.
	withdrawTries = 3
)

// ErrFull is a mail not queued because [MaxQueued] are waiting.
var ErrFull = errors.New("platformmail: the queue is full")

// The reasons `crewlet.platform_mail.not_queued` counts a mail under.
const (
	notQueuedFull        = "full"
	notQueuedRefused     = "refused"
	notQueuedUnavailable = "unavailable"
)

// Store is the fleet's queue and the register's clock every mail in it is
// judged on (ADR-0210): coord.Fleet is the implementation.
type Store interface {
	coord.PlatformMails
	coord.StoreClocks
}

// Options builds an [Outbox].
type Options struct {
	// Store is the fleet's queue (the coordination store). Required.
	Store Store
	// Clock is the fleet's time an invitation's link deadline is read on,
	// once, as the mail is queued. Required: the engine's FleetTime().
	Clock fleettime.Clock
	// Cipher seals each mail under the fleet keyring. Required.
	Cipher secrets.Cipher
	// Hook is where mail goes. Required.
	Hook *Hook
	// Sweep makes this node retry the fleet's whole queue, not only the mail
	// it queued: a node that runs workers.
	Sweep bool
	// Metrics records the queue's depth and each attempt's outcome; nil
	// records nothing.
	Metrics *metrics.Recorder
	// Now is this node's clock, for what only this node holds: the hook's
	// hold and a mail's field checks. Nil is time.Now.
	Now func() time.Time
}

// Outbox queues mail in the fleet's store and sends it to the hook until
// the hook takes or refuses it, or its deadline passes.
type Outbox struct {
	store   Store
	clock   fleettime.Clock
	cipher  secrets.Cipher
	hook    *Hook
	sweep   bool
	metrics *metrics.Recorder
	now     func() time.Time
	wake    chan struct{}

	// fresh is the keys this node queued since its last pass.
	mu    sync.Mutex
	fresh map[string]struct{}
}

// New builds an outbox.
func New(o Options) (*Outbox, error) {
	switch {
	case o.Store == nil || o.Cipher == nil || o.Hook == nil:
		return nil, errors.New("platformmail: an outbox needs its store, cipher and hook")
	case o.Clock.IsZero():
		return nil, errors.New("platformmail: Options.Clock is unset; pass the engine's FleetTime()")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// CAPPED AS THE INVITATION'S OWN DEADLINE IS MINTED (iamapi), so one
	// measure is never trusted two ways.
	return &Outbox{store: o.Store, clock: o.Clock.WithinAtMost(iam.WindowClockErr), cipher: o.Cipher,
		hook: o.Hook, sweep: o.Sweep, metrics: o.Metrics, now: o.Now, wake: make(chan struct{}, 1),
		fresh: map[string]struct{}{}}, nil
}

// QueueInvitation queues an invitation's mail, until its link expires: the
// link's deadline is read once, as the least time it has left
// ([fleettime.Deadline.Until], the earliest edge), and is then counted on the
// register's clock. So the mail is never dropped while the link is honoured,
// and is attempted at most twice the clock's bound, and a failover's
// disagreement between register leaders, past its end: a dead link sent then
// answers "expired", while one dropped early is an invitation nobody resends.
func (o *Outbox) QueueInvitation(ctx context.Context, inv Invitation) error {
	m, err := inv.Mail(o.now())
	if err != nil {
		o.notQueued(err)
		return err
	}
	return o.Queue(ctx, m, inv.ExpiresAt.Until(o.clock))
}

// Queue writes m to the fleet's queue, sealed, to be sent for deadlineAfter
// from the instant the register takes it, and wakes this node's loop for its
// first attempt. A mail already queued under its key stays as it is, as the
// hook keeps the first of a key. It refuses (ErrRefused) a mail the hook would
// refuse, and [ErrFull]; every mail it does not queue is counted by why.
func (o *Outbox) Queue(ctx context.Context, m Mail, deadlineAfter time.Duration) error {
	err := o.queue(ctx, m, deadlineAfter)
	o.notQueued(err)
	return err
}

func (o *Outbox) queue(ctx context.Context, m Mail, deadlineAfter time.Duration) error {
	if err := m.Check(o.now()); err != nil {
		return err
	}
	if deadlineAfter <= 0 || deadlineAfter > MaxExpiryAhead {
		return fmt.Errorf("%w: its deadline must be in the future and at most %s ahead", ErrRefused, MaxExpiryAhead)
	}
	sealed, err := o.seal(m)
	if err != nil {
		return err
	}
	stored, wrote, err := o.store.QueuePlatformMail(ctx, coord.PlatformMail{Key: m.IdempotencyKey,
		Template: string(m.Template), Sealed: sealed, DeadlineAfter: deadlineAfter})
	if err != nil {
		return fmt.Errorf("platformmail: queue the mail: %w", err)
	}
	if !wrote {
		return nil
	}
	// THE BOUND IS COUNTED AFTER THE WRITE, keys only, and a mail that finds
	// the queue past it takes itself back: two racing writers can both be
	// refused at the boundary, never both kept past it.
	n, err := o.store.CountPlatformMail(ctx)
	if err != nil || n > MaxQueued {
		if _, undo := o.store.DeletePlatformMail(context.WithoutCancel(ctx), stored); undo != nil {
			log.WarnContext(ctx, "platform_mail_unsettled", "key", stored.Key, "error", undo.Error())
		}
		if err != nil {
			return fmt.Errorf("platformmail: count the queue: %w", err)
		}
		return ErrFull
	}
	log.InfoContext(ctx, "platform_mail_queued", "key", stored.Key, "template", stored.Template)
	o.mu.Lock()
	o.fresh[stored.Key] = struct{}{}
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return nil
}

// notQueued counts a mail Queue did not queue, by why.
func (o *Outbox) notQueued(err error) {
	reason := notQueuedUnavailable
	switch {
	case err == nil:
		return
	case errors.Is(err, ErrRefused):
		reason = notQueuedRefused
	case errors.Is(err, ErrFull):
		reason = notQueuedFull
	}
	o.metrics.Add(metrics.PlatformMailNotQueued, 1, metrics.Attrs{"reason": reason})
}

// Withdraw removes the mail queued under key, so a mail whose purpose is
// gone (a cancelled invitation) is not sent; one the hook already took is past
// recall, and one an attempt has under way may still reach it.
func (o *Outbox) Withdraw(ctx context.Context, key string) error {
	for range withdrawTries {
		m, found, err := o.store.PlatformMail(ctx, key)
		if err != nil {
			return fmt.Errorf("platformmail: read the mail %s: %w", key, err)
		}
		if !found {
			return nil
		}
		gone, err := o.store.DeletePlatformMail(ctx, m)
		if err != nil {
			return fmt.Errorf("platformmail: withdraw the mail %s: %w", key, err)
		}
		if gone {
			log.InfoContext(ctx, "platform_mail_withdrawn", "key", key, "template", m.Template)
			return nil
		}
	}
	return fmt.Errorf("platformmail: the mail %s kept moving under its withdrawal", key)
}

// Run sends until ctx ends: at start (a restart resumes the queue), on every
// mail this node queues, and when the next mail falls due.
func (o *Outbox) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-o.wake:
		case <-timer.C:
		}
		timer.Reset(o.Pass(ctx))
	}
}

// Pass attempts every mail due and drops every mail past its deadline, each
// judged on the register's clock read after the mail (ADR-0210), and returns
// how long until the next one falls due. A node that does not sweep attempts
// only what it queued; the sweepers take what it could not send. An attempt
// the hook could not take holds the rest off it ([Hook.hold]): after an
// outage, the first refusal of a backlog is the only one.
func (o *Outbox) Pass(ctx context.Context) time.Duration {
	o.mu.Lock()
	fresh := o.fresh
	o.fresh = map[string]struct{}{}
	o.mu.Unlock()

	queued, err := o.read(ctx, fresh)
	var now coord.StoreNow[coord.InPositions]
	if err == nil {
		now, err = coord.ReadStoreNow[coord.InPositions](ctx, o.store)
	}
	if err != nil {
		// UNREAD, this node's own mail waits for its next pass; a sweeper's
		// listing reads it anyway.
		log.WarnContext(ctx, "platform_mail_unread", "error", err.Error())
		o.mu.Lock()
		for key := range fresh {
			o.fresh[key] = struct{}{}
		}
		o.mu.Unlock()
		return backoffBase
	}
	next := pollInterval
	var due []coord.PlatformMail
	waiting := 0
	for _, m := range queued {
		switch {
		case m.Expired(now):
			o.expire(ctx, m)
			continue
		case m.Due(now):
			due = append(due, m)
		default:
			next = min(next, m.DueIn(now))
		}
		waiting++
	}
	if o.sweep {
		o.metrics.Set(metrics.PlatformMailQueued, float64(waiting), nil)
	}
	for _, m := range due {
		if ctx.Err() != nil || o.now().Before(o.hook.held()) {
			break
		}
		if wait, again := o.attempt(ctx, m); again {
			next = min(next, wait)
		}
	}
	// HELD, NOTHING IS DUE before the hold ends, and a wake before it would
	// only read the queue again. The hold is this node's own memory, so its
	// own clock counts it.
	return max(next, o.hook.held().Sub(o.now()), 0)
}

// read is the mail a pass judges: the whole queue on a sweeping node, only
// what it queued (fresh) otherwise, read again for the register's stamps.
func (o *Outbox) read(ctx context.Context, fresh map[string]struct{}) ([]coord.PlatformMail, error) {
	if o.sweep {
		return o.store.ListPlatformMail(ctx)
	}
	var queued []coord.PlatformMail
	for key := range fresh {
		m, found, err := o.store.PlatformMail(ctx, key)
		if err != nil {
			return nil, err
		}
		if found {
			queued = append(queued, m)
		}
	}
	return queued, nil
}

// attempt claims one attempt at m, sends it and records the outcome. It
// reports how long until m is next due, false where it left the queue or is
// a peer's. Its deadline is judged again on the register's clock read now: a
// pass's attempts can outlast the read it began with.
func (o *Outbox) attempt(ctx context.Context, m coord.PlatformMail) (time.Duration, bool) {
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, o.store)
	if err != nil {
		log.WarnContext(ctx, "platform_mail_unclaimed", "key", m.Key, "error", err.Error())
		return backoffBase, true
	}
	if m.Expired(now) {
		o.expire(ctx, m)
		return 0, false
	}
	claim := m
	claim.Attempts++
	claim.NextAfter = claimHold
	claimed, won, err := o.store.UpdatePlatformMail(ctx, claim)
	switch {
	case err != nil:
		log.WarnContext(ctx, "platform_mail_unclaimed", "key", m.Key, "error", err.Error())
		return backoffBase, true
	case !won:
		// A PEER CLAIMED OR SETTLED IT since it was read: the next read
		// says what became of it.
		return 0, false
	}
	mail, err := o.open(claimed)
	if err != nil {
		// A SEAL THIS NODE CANNOT OPEN is a keyring that differs from the
		// node that queued it; a peer holding that key may still send it.
		log.ErrorContext(ctx, "platform_mail_unopened", "key", claimed.Key, "error", err.Error())
		return o.reschedule(ctx, claimed, Answer{Outcome: Retry, Reason: "the sealed mail did not open here"}, false)
	}
	body, err := mail.Body()
	if err != nil {
		o.settle(ctx, claimed, Answer{Outcome: Refused, Reason: err.Error()})
		return 0, false
	}
	answer := o.hook.Send(ctx, body)
	if answer.Outcome == Retry {
		return o.reschedule(ctx, claimed, answer, true)
	}
	o.settle(ctx, claimed, answer)
	return 0, false
}

// settle removes a mail the hook took or refused.
func (o *Outbox) settle(ctx context.Context, m coord.PlatformMail, a Answer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if _, err := o.store.DeletePlatformMail(ctx, m); err != nil {
		// LEFT QUEUED, its claim lapses and it is sent again, and counted
		// then: the hook answers the repeat as a duplicate.
		log.WarnContext(ctx, "platform_mail_unsettled", "key", m.Key, "error", err.Error())
		return
	}
	outcome := "refused"
	if a.Outcome == Delivered {
		outcome = "sent"
	}
	o.metrics.Add(metrics.PlatformMailAttempts, 1, metrics.Attrs{"outcome": outcome, "status": statusLabel(a.Status)})
	if a.Outcome == Delivered {
		log.InfoContext(ctx, "platform_mail_sent", "key", m.Key, "template", m.Template,
			"attempts", m.Attempts, "status", a.Status, "answer", a.Reason)
		return
	}
	log.ErrorContext(ctx, "platform_mail_refused", "key", m.Key, "template", m.Template,
		"attempts", m.Attempts, "status", a.Status, "answer", a.Reason)
}

// reschedule records a failed attempt and how long until the next is due: the
// backoff for its attempt count, or the hook's Retry-After where that is
// longer, up to the backoff's ceiling. An answer of the hook's (fromHook)
// holds every other attempt off it for as long.
func (o *Outbox) reschedule(ctx context.Context, m coord.PlatformMail, a Answer, fromHook bool) (time.Duration, bool) {
	o.metrics.Add(metrics.PlatformMailAttempts, 1, metrics.Attrs{"outcome": "retried", "status": statusLabel(a.Status)})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	wait := max(backoff.Jitter(backoff.Doubling(m.Attempts, backoffBase, backoffCeiling), backoffJitter),
		min(a.After, backoffCeiling))
	if fromHook {
		o.hook.hold(o.now().Add(wait))
	}
	next := m
	next.NextAfter, next.Answer = wait, a.Status
	_, won, err := o.store.UpdatePlatformMail(ctx, next)
	switch {
	case err != nil:
		// UNRECORDED, the claim's hold is the backoff: a peer tries again
		// once it lapses.
		log.WarnContext(ctx, "platform_mail_unsettled", "key", m.Key, "error", err.Error())
		return claimHold, true
	case !won:
		return 0, false
	}
	log.WarnContext(ctx, "platform_mail_retry", "key", m.Key, "template", m.Template, "attempts", m.Attempts,
		"status", a.Status, "answer", a.Reason, "next_after", wait.String())
	return wait, true
}

// expire drops a mail past its deadline: the link it carries no longer
// works, so sending it late would only mislead.
func (o *Outbox) expire(ctx context.Context, m coord.PlatformMail) {
	gone, err := o.store.DeletePlatformMail(ctx, m)
	switch {
	case err != nil:
		log.WarnContext(ctx, "platform_mail_unsettled", "key", m.Key, "error", err.Error())
	case gone:
		o.metrics.Add(metrics.PlatformMailExpired, 1, nil)
		log.ErrorContext(ctx, "platform_mail_expired", "key", m.Key, "template", m.Template,
			"attempts", m.Attempts, "status", m.Answer, "queued_at", m.QueuedAt.Shown())
	}
}

// sealedFor is the associated data a mail is sealed under: its own key, so a
// sealed body moved onto another mail's record does not open.
func sealedFor(key string) string { return "platform_mail/" + key }

func (o *Outbox) seal(m Mail) (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("platformmail: encode the mail: %w", err)
	}
	sealed, err := o.cipher.Encrypt(string(raw), sealedFor(m.IdempotencyKey))
	if err != nil {
		return "", fmt.Errorf("platformmail: seal the mail: %w", err)
	}
	if len(sealed) > coord.MaxPlatformMailSealedBytes {
		return "", fmt.Errorf("%w: it seals to %d bytes, over %d", ErrRefused, len(sealed),
			coord.MaxPlatformMailSealedBytes)
	}
	return sealed, nil
}

func (o *Outbox) open(r coord.PlatformMail) (Mail, error) {
	raw, err := o.cipher.Decrypt(r.Sealed, sealedFor(r.Key))
	if err != nil {
		return Mail{}, err
	}
	var m Mail
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return Mail{}, fmt.Errorf("platformmail: read the sealed mail: %w", err)
	}
	if m.IdempotencyKey != r.Key {
		return Mail{}, fmt.Errorf("platformmail: the sealed mail is %q's, not %q's", m.IdempotencyKey, r.Key)
	}
	return m, nil
}
