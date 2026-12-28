package ask

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
)

// webhookWithin bounds the question: a look at what the vendor has, and a change or
// two.
const webhookWithin = time.Minute

// Want is how a webhook is to be once the program has answered.
type Want string

const (
	// WantKept has the vendor send its events to the address, each proven as the
	// definition says.
	WantKept Want = "kept"

	// WantGone has it send none there.
	WantGone Want = "gone"
)

// Wants are both.
var Wants = []Want{WantKept, WantGone}

// Valid is whether w is one of them.
func (w Want) Valid() bool { return slices.Contains(Wants, w) }

// WebhookQuestion asks for the webhook that brings the connection's events to one address.
type WebhookQuestion struct {
	Question
	Want Want `json:"want"`

	// Agent is whose address it is, left out for the company's. One that has left the
	// company has of its settings only what is sealed for it.
	Agent *Agent `json:"agent,omitempty"`

	// Address is where this deployment takes them, and empty where it has no public
	// address any more, which only a webhook that is to go is asked for with.
	Address string `json:"address"`

	// Test says that this only looks ([CompanyQuestion.Test]): what is not as it
	// should be is found, and left.
	Test bool `json:"test"`

	// Fingerprint changes with the secret that the engine made to prove what comes to the
	// address ([Asker.fingerprint]).
	Fingerprint string `json:"fingerprint,omitempty"`
}

// WebhookAnswer is how the webhook stands. An empty one says that it is as wanted.
type WebhookAnswer struct {
	// Refused is why it can't be.
	Refused *Refused `json:"refused,omitempty"`

	// Keep are the ids and names it has there, as [CompanyAnswer.Keep], and the agent's own
	// at an agent's address.
	Keep map[string]string `json:"keep,omitempty"`

	// Found is what somebody has to see to although events arrive. At an agent's address it
	// is about that agent, and names no setting of the company's.
	Found []Found `json:"found,omitempty"`

	// of is whose address it was.
	of module.Address
}

// webhookKinds are the kinds of finding this answer may name.
var webhookKinds = []integration.FindingKind{
	integration.FindingIngressBlocked, integration.FindingIngressPending, integration.FindingApprovalRequired,
	integration.FindingRegistrationOrphaned, integration.FindingCoveragePartial, integration.FindingDeliveriesMissed,
}

// KeepWebhook has the program see to it that the vendor sends its events to address, which
// is agent's own or the company's where none is named. An agent's is asked with its own
// credentials beside the company's. keep seals what it finds, and is nil for a look that
// may change nothing.
func (a *Asker) KeepWebhook(ctx context.Context, agent, address string, keep Keeper) (*WebhookAnswer, error) {
	may := allowed{records: true, within: webhookWithin}
	if keep != nil {
		may.writes, may.keep, may.tells = true, keep, a.made(agent)
	}
	answer, err := a.webhook(ctx, WantKept, Agent{Handle: agent}, address, may)
	if err != nil || keep == nil {
		return answer, err
	}
	return answer, a.seal(ctx, keep, agent, answer.Keep)
}

// RemoveWebhook has the program take the webhook away again that it registered at address:
// the company's, or that of the agent who is given by handle and name, since it may have left
// the company. Only a refusal says anything in the answer.
func (a *Asker) RemoveWebhook(ctx context.Context, agent Agent, address string) (*WebhookAnswer, error) {
	return a.webhook(ctx, WantGone, agent, address, allowed{writes: true, within: webhookWithin})
}

func (a *Asker) webhook(ctx context.Context, want Want, agent Agent, address string, may allowed) (*WebhookAnswer, error) {
	asked, err := a.question(ctx, DoWebhook, may.within)
	if err != nil {
		return nil, err
	}
	question := WebhookQuestion{Question: asked, Want: want, Address: address, Test: !may.writes}
	if agent.Handle != "" {
		var who Member
		if who, err = a.member(ctx, Member{Agent: agent}); err != nil {
			return nil, err
		}
		question.Agent, may.agents = &who.Agent, []string{agent.Handle}
	}
	if want == WantKept {
		if question.Fingerprint, err = a.fingerprint(ctx, a.made(agent.Handle)); err != nil {
			return nil, err
		}
	}
	answer := &WebhookAnswer{of: module.AddressOf(agent.Handle)}
	if err := a.ask(ctx, DoWebhook, may, question, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// proving is where the secret stands that proves what comes to an address: its place, and
// the agent whose it is, none for the company's.
type proving struct{ agent, place string }

// made is that of agent's address, or of the company's where none is named, where the
// engine made it: the vendor has to be told that one. Where the vendor or a person brought
// it, there is nothing to tell, and it is empty.
func (a *Asker) made(agent string) proving {
	place := a.Definition.Webhook.Proof.Secret[module.AddressOf(agent)]
	if _, kept := a.Definition.Find(place); kept == nil || kept.Make == "" {
		return proving{}
	}
	return proving{agent: agent, place: place}
}

// secret is what stands there now, and empty where nothing does.
func (a *Asker) secret(ctx context.Context, of proving) (string, error) {
	v, _, err := a.Stored(ctx, of.agent, of.place)
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", a.Connection, of.place, err)
	}
	secret, _ := v.(string)
	return secret, nil
}

// fingerprint tells a secret of [Asker.made] from an earlier one, and is empty where there
// is none.
//
// A VENDOR MAY SHOW THAT A WEBHOOK HAS A SECRET AND NEVER WHICH (GitHub and GitLab do), so
// a program that keeps this beside the webhook sees that the vendor still signs with an
// older one. ONLY OF A SECRET THE ENGINE MADE, which is random: one that a person chose
// could be guessed from it.
func (a *Asker) fingerprint(ctx context.Context, of proving) (string, error) {
	if of.place == "" {
		return "", nil
	}
	secret, err := a.secret(ctx, of)
	if err != nil || secret == "" {
		return "", err
	}
	sum := hmac.New(sha256.New, []byte(secret))
	sum.Write([]byte("crewlet webhook fingerprint"))
	return hex.EncodeToString(sum.Sum(nil)[:6]), nil
}

func (w *WebhookAnswer) judge(d *module.Definition) error {
	if err := judgeKept(d, w.of, w.Keep); err != nil {
		return err
	}
	if w.Refused != nil {
		if err := w.Refused.judge(); err != nil {
			return err
		}
	}
	if w.of == module.AddressAgent && slices.ContainsFunc(w.Found, func(f Found) bool { return f.About != "" }) {
		return errors.New("finds something about a setting of the company's, and was asked about an agent's address: leave about out")
	}
	return judgeFound(d, w.Found, webhookKinds)
}
