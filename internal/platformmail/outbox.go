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
)

// ErrFull is a mail not queued because [MaxQueued] are waiting.
var ErrFull = errors.New("platformmail: the queue is full")

// Options builds an [Outbox].
type Options struct {
	// Store is the fleet's queue (the coordination store). Required.
	Store coord.PlatformMails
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
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Outbox queues mail in the fleet's store and sends it to the hook until
// the hook takes or refuses it, or its deadline passes.
type Outbox struct {
	store   coord.PlatformMails
	cipher  secrets.Cipher
	hook    *Hook
	sweep   bool
	metrics *metrics.Recorder
	now     func() time.Time
	wake    chan struct{}

	mu    sync.Mutex
	fresh map[string]coord.PlatformMail
}

// New builds an outbox.
func New(o Options) (*Outbox, error) {
	if o.Store == nil || o.Cipher == nil || o.Hook == nil {
		return nil, errors.New("platformmail: an outbox needs its store, cipher and hook")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Outbox{store: o.Store, cipher: o.Cipher, hook: o.Hook, sweep: o.Sweep, metrics: o.Metrics,
		now: o.Now, wake: make(chan struct{}, 1), fresh: map[string]coord.PlatformMail{}}, nil
}

// Queue writes m to the fleet's queue, sealed, to be sent until deadline,
// and wakes this node's loop for its first attempt. A mail already queued
// under its key stays as it is, as the hook keeps the first of a key. It
// refuses (ErrRefused) a mail the hook would refuse, and [ErrFull].
func (o *Outbox) Queue(ctx context.Context, m Mail, deadline time.Time) error {
	now := o.now()
	if err := m.Check(now); err != nil {
		return err
	}
	if !deadline.After(now) || deadline.Sub(now) > MaxExpiryAhead {
		return fmt.Errorf("%w: its deadline must be in the future and at most %s ahead", ErrRefused, MaxExpiryAhead)
	}
	queued, err := o.store.ListPlatformMail(ctx)
	if err != nil {
		return fmt.Errorf("platformmail: read the queue: %w", err)
	}
	if len(queued) >= MaxQueued {
		return ErrFull
	}
	sealed, err := o.seal(m)
	if err != nil {
		return err
	}
	stored, wrote, err := o.store.QueuePlatformMail(ctx, coord.PlatformMail{Key: m.IdempotencyKey,
		Template: string(m.Template), Sealed: sealed, QueuedAt: now, Deadline: deadline, NextAt: now})
	if err != nil {
		return fmt.Errorf("platformmail: queue the mail: %w", err)
	}
	if !wrote {
		return nil
	}
	log.InfoContext(ctx, "platform_mail_queued", "key", stored.Key, "template", stored.Template)
	o.mu.Lock()
	o.fresh[stored.Key] = stored
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return nil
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
		timer.Reset(max(o.Pass(ctx).Sub(o.now()), 0))
	}
}

// Pass attempts every mail due and drops every mail past its deadline, and
// returns when the next one falls due. A node that does not sweep attempts
// only what it queued; the sweepers take what it could not send.
func (o *Outbox) Pass(ctx context.Context) time.Time {
	now := o.now()
	next := now.Add(pollInterval)
	o.mu.Lock()
	fresh := o.fresh
	o.fresh = map[string]coord.PlatformMail{}
	o.mu.Unlock()

	var due []coord.PlatformMail
	if !o.sweep {
		for _, m := range fresh {
			due = append(due, m)
		}
	} else {
		all, err := o.store.ListPlatformMail(ctx)
		if err != nil {
			log.WarnContext(ctx, "platform_mail_unread", "error", err.Error())
			return next
		}
		waiting := 0
		for _, m := range all {
			switch {
			case !now.Before(m.Deadline):
				o.expire(ctx, m)
				continue
			case !now.Before(m.NextAt):
				due = append(due, m)
			default:
				next = earliest(next, m.NextAt)
			}
			waiting++
		}
		o.metrics.Set(metrics.PlatformMailQueued, float64(waiting), nil)
	}
	for _, m := range due {
		if ctx.Err() != nil {
			break
		}
		if at, again := o.attempt(ctx, m); again {
			next = earliest(next, at)
		}
	}
	return next
}

// attempt claims one attempt at m, sends it and records the outcome. It
// reports when m is next due, false where it left the queue or is a peer's.
func (o *Outbox) attempt(ctx context.Context, m coord.PlatformMail) (time.Time, bool) {
	if !o.now().Before(m.Deadline) {
		o.expire(ctx, m)
		return time.Time{}, false
	}
	claim := m
	claim.Attempts++
	claim.NextAt = o.now().Add(claimHold)
	claimed, won, err := o.store.UpdatePlatformMail(ctx, claim)
	switch {
	case err != nil:
		log.WarnContext(ctx, "platform_mail_unclaimed", "key", m.Key, "error", err.Error())
		return o.now().Add(backoffBase), true
	case !won:
		// A PEER CLAIMED OR SETTLED IT since it was read: the next read
		// says what became of it.
		return time.Time{}, false
	}
	mail, err := o.open(claimed)
	if err != nil {
		// A SEAL THIS NODE CANNOT OPEN is a keyring that differs from the
		// node that queued it; a peer holding that key may still send it.
		log.ErrorContext(ctx, "platform_mail_unopened", "key", claimed.Key, "error", err.Error())
		return o.reschedule(ctx, claimed, Answer{Outcome: Retry, Reason: "the sealed mail did not open here"})
	}
	body, err := mail.Body()
	if err != nil {
		o.settle(ctx, claimed, Answer{Outcome: Refused, Reason: err.Error()})
		return time.Time{}, false
	}
	answer := o.hook.Send(ctx, body)
	if answer.Outcome == Retry {
		return o.reschedule(ctx, claimed, answer)
	}
	o.settle(ctx, claimed, answer)
	return time.Time{}, false
}

// settle removes a mail the hook took or refused.
func (o *Outbox) settle(ctx context.Context, m coord.PlatformMail, a Answer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if _, err := o.store.DeletePlatformMail(ctx, m); err != nil {
		// LEFT QUEUED, its claim lapses and it is sent again: the hook
		// answers the repeat as a duplicate.
		log.WarnContext(ctx, "platform_mail_unsettled", "key", m.Key, "error", err.Error())
	}
	if a.Outcome == Delivered {
		o.metrics.Add(metrics.PlatformMailAttempts, 1, metrics.Attrs{"outcome": "sent"})
		log.InfoContext(ctx, "platform_mail_sent", "key", m.Key, "template", m.Template,
			"attempts", m.Attempts, "status", a.Status, "answer", a.Reason)
		return
	}
	o.metrics.Add(metrics.PlatformMailAttempts, 1, metrics.Attrs{"outcome": "refused"})
	log.ErrorContext(ctx, "platform_mail_refused", "key", m.Key, "template", m.Template,
		"attempts", m.Attempts, "status", a.Status, "answer", a.Reason)
}

// reschedule records a failed attempt and when the next is due: the backoff
// for its attempt count, or the hook's Retry-After where that is longer.
func (o *Outbox) reschedule(ctx context.Context, m coord.PlatformMail, a Answer) (time.Time, bool) {
	o.metrics.Add(metrics.PlatformMailAttempts, 1, metrics.Attrs{"outcome": "retried"})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	wait := max(backoff.Jitter(backoff.Doubling(m.Attempts, backoffBase, backoffCeiling), backoffJitter), a.After)
	next := m
	next.NextAt, next.Answer = o.now().Add(wait), a.Status
	stored, won, err := o.store.UpdatePlatformMail(ctx, next)
	switch {
	case err != nil:
		// UNRECORDED, the claim's hold is the backoff: a peer tries again
		// once it lapses.
		log.WarnContext(ctx, "platform_mail_unsettled", "key", m.Key, "error", err.Error())
		return m.NextAt, true
	case !won:
		return time.Time{}, false
	}
	log.WarnContext(ctx, "platform_mail_retry", "key", m.Key, "template", m.Template, "attempts", m.Attempts,
		"status", a.Status, "answer", a.Reason, "next_at", stored.NextAt)
	return stored.NextAt, true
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
			"attempts", m.Attempts, "status", m.Answer, "queued_at", m.QueuedAt)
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

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
