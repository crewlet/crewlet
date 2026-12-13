package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/platformmail"
)

// buildPlatformMail builds this node's outbox where Tier A sets
// `platform_mail` (ADR-0189): the queue in the fleet's store, sealed under
// the keyring, sent to the hook the block names. Nil where the block is unset,
// which is platform mail off. A node that runs workers sweeps the fleet's
// queue; any other sends only what it queued.
func (e *Engine) buildPlatformMail(boot *config.Bootstrap, backends *Backends) error {
	if boot == nil || !boot.PlatformMail.On() {
		return nil
	}
	if backends == nil || backends.Fleet == nil || e.cipher == nil {
		return fmt.Errorf("engine: platform_mail needs the fleet's coordination store and a keyring " +
			"(`secrets.keys`) to queue mail in")
	}
	key, err := boot.PlatformMail.SigningKey()
	if err != nil {
		return fmt.Errorf("engine: platform_mail.key: %w", err)
	}
	outbox, err := platformmail.New(platformmail.Options{
		Store:   backends.Fleet,
		Clock:   e.FleetTime(),
		Cipher:  e.cipher,
		Hook:    platformmail.NewHook(boot.PlatformMail.URL, boot.PlatformMail.KeyID, key, nil),
		Sweep:   e.profile.RunsWorkers(),
		Metrics: e.metrics,
	})
	if err != nil {
		return fmt.Errorf("engine: platform_mail: %w", err)
	}
	e.platformMail = outbox
	return nil
}

// PlatformMail is this node's outbox, nil where platform mail is off.
func (e *Engine) PlatformMail() *platformmail.Outbox {
	if e == nil {
		return nil
	}
	return e.platformMail
}

// startPlatformMail runs the outbox's sender: its first pass resumes what a
// restart left queued.
func (e *Engine) startPlatformMail(ctx context.Context) {
	if e.platformMail == nil {
		return
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.platformMail.Run(runCtx)
	}()
	e.endPlatformMail = func() {
		cancel()
		<-done
	}
}

// stopPlatformMail ends the sender, waiting for an attempt under way, which
// settles on its own bound. Safe where none started.
func (e *Engine) stopPlatformMail() {
	if e.endPlatformMail != nil {
		e.endPlatformMail()
	}
}

// MailInvitation queues an issued invitation's mail: the company by its
// name, and the inviter by their seat's name in the chart, as the
// invitation's own page names them; an inviter acting as no seat (a Tier A
// token, a service account) is the company itself. It refuses what the hook
// would (platformmail.ErrRefused) and a full queue (platformmail.ErrFull).
func (e *Engine) MailInvitation(ctx context.Context, inv platformmail.Invitation, inviter iam.Principal) error {
	outbox := e.PlatformMail()
	if outbox == nil {
		return errors.New("engine: platform mail is off on this node")
	}
	company := e.Company()
	if company == nil || company.Config == nil || company.Org == nil {
		return errNoOrg
	}
	inv.CompanyName, inv.InviterName = company.Config.Name, company.Config.Name
	if inviter.Seat != "" {
		if role := company.Org.Role(inviter.Seat); role != nil && role.Name != "" {
			inv.InviterName = role.Name
		}
	}
	return outbox.QueueInvitation(ctx, inv)
}

// WithdrawInvitation takes a cancelled invitation's mail off the fleet's queue.
func (e *Engine) WithdrawInvitation(ctx context.Context, id string) error {
	outbox := e.PlatformMail()
	if outbox == nil {
		return errors.New("engine: platform mail is off on this node")
	}
	return outbox.Withdraw(ctx, platformmail.InvitationKey(id))
}
