package engine

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailout"
)

// THE KEY THAT AGENTS' EMAILS ARE SIGNED WITH ([mailout.Sign]): one for the company, which
// every node reads, as it reads every company key (companykeys.go).
//
// MADE AS SOON AS THE SETTINGS NAME A MAIL DOMAIN, whatever the switch says. The domain has
// to publish the key's other half before an email goes out, so an administrator needs it
// before email is turned on. Nothing but the worker below makes it: whoever asks for it
// finds it, or finds none.

// emailKeyName is its name among the company's keys ([Engine.companyKey]). The number at the
// end is not the DNS's: that name is made of the key ([mailout.Selector]).
const emailKeyName = "email/dkim/1"

// emailSigning is this node's copy of the key, nil until it has read one. IT IS READ ONCE:
// nothing changes a company key while the company runs.
type emailSigning struct {
	mu  sync.Mutex
	key crypto.Signer
}

// emailKey is the key this node signs the company's emails with, nil where it has read none.
func (e *Engine) emailKey() crypto.Signer {
	e.email.signing.mu.Lock()
	defer e.email.signing.mu.Unlock()
	return e.email.signing.key
}

// emailKeeper is the worker that has this node hold the key, and the company have one. It has the
// company have the two keys as well that its emails are sealed and found by.
func (e *Engine) emailKeeper() emailWorker {
	return emailWorker{name: "keys", need: emailNeedsNothing, run: func(ctx, _ context.Context) error {
		return errors.Join(e.keepEmailKey(ctx), e.keepEmailKeys(ctx))
	}}
}

// keepEmailKeys makes the company's two keys for email ([Engine.makeEmailKeys]) once its settings
// have email on, so that no email waits until they are made, and where they list a system or a
// site. ANY NODE GIVES OUT THEIR ADDRESSES, a system's before email is on, and only one with the
// emails can make the keys: no other can tell whether there were some before.
func (e *Engine) keepEmailKeys(ctx context.Context) error {
	c := e.Company()
	if c == nil || c.Config == nil || c.Config.Email.Domain == "" || !e.profile.HoldsData() ||
		!c.Config.EmailOn() && len(c.Config.Email.Systems)+len(c.Config.Email.Signups) == 0 {
		return nil
	}
	_, err := e.makeEmailKeys(ctx)
	return err
}

// keepEmailKey reads the key once the settings name a mail domain, and makes it if no node
// ever has.
func (e *Engine) keepEmailKey(ctx context.Context) error {
	c := e.Company()
	if c == nil || c.Config == nil || c.Config.Email.Domain == "" || e.emailKey() != nil {
		return nil
	}
	// MADE WHEREVER IT IS MISSING, a lost one too: nothing the company keeps was made with
	// it, and its successor has another name in the DNS, where no entry stands yet. That is
	// what the tests of a mail server find, and no email goes out signed wrongly.
	text, err := e.companyKey(ctx, emailKeyName, mailout.NewKey, func(context.Context) error { return nil })
	if err != nil {
		return err
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		return fmt.Errorf("engine: no email can be signed with the company's %s, which comes back with "+
			"the coordination store it lies in (docs/guides/backup.md, Restoring): %w", emailKeyName, err)
	}
	e.email.signing.mu.Lock()
	defer e.email.signing.mu.Unlock()
	e.email.signing.key = key
	return nil
}
