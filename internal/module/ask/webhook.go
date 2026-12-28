package ask

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

// WebhookQuestion asks for the webhook that brings the connection's events.
type WebhookQuestion struct {
	Question
	Want Want `json:"want"`

	// Address is where this deployment takes them, and empty where it has no public
	// address any more, which only a webhook that is to go is asked for with.
	Address string `json:"address"`

	// Test says that this only looks ([CompanyQuestion.Test]): what is not as it
	// should be is found, and left.
	Test bool `json:"test"`

	// Fingerprint changes with the secret that the engine made for the vendor's proof
	// ([Asker.fingerprint]).
	Fingerprint string `json:"fingerprint,omitempty"`
}

// WebhookAnswer is how the webhook stands. An empty one says that it is as wanted.
type WebhookAnswer struct {
	// Refused is why it can't be.
	Refused *Refused `json:"refused,omitempty"`

	// Keep are the ids and names it has there, as [CompanyAnswer.Keep].
	Keep map[string]string `json:"keep,omitempty"`

	// Found is what somebody has to see to although events arrive.
	Found []Found `json:"found,omitempty"`
}

// webhookKinds are the kinds of finding this answer may name.
var webhookKinds = []integration.FindingKind{
	integration.FindingIngressBlocked, integration.FindingIngressPending, integration.FindingApprovalRequired,
	integration.FindingRegistrationOrphaned, integration.FindingCoveragePartial, integration.FindingDeliveriesMissed,
}

// KeepWebhook has the program see to it that the vendor sends its events to address.
// keep seals what it finds, and is nil for a look that may change nothing.
func (a *Asker) KeepWebhook(ctx context.Context, address string, keep Keeper) (*WebhookAnswer, error) {
	may := allowed{within: webhookWithin}
	if keep != nil {
		may = allowed{writes: true, keep: keep, tells: a.made(), within: webhookWithin}
	}
	answer, err := a.webhook(ctx, WantKept, address, may)
	if err != nil || keep == nil {
		return answer, err
	}
	return answer, a.seal(ctx, keep, "", answer.Keep)
}

// RemoveWebhook has the program take it away again. Only a refusal says anything in
// the answer.
func (a *Asker) RemoveWebhook(ctx context.Context, address string) (*WebhookAnswer, error) {
	return a.webhook(ctx, WantGone, address, allowed{writes: true, within: webhookWithin})
}

func (a *Asker) webhook(ctx context.Context, want Want, address string, may allowed) (*WebhookAnswer, error) {
	asked, err := a.question(ctx, DoWebhook, may.within)
	if err != nil {
		return nil, err
	}
	question := WebhookQuestion{Question: asked, Want: want, Address: address, Test: !may.writes}
	if want == WantKept {
		if question.Fingerprint, err = a.fingerprint(ctx); err != nil {
			return nil, err
		}
	}
	answer := &WebhookAnswer{}
	if err := a.ask(ctx, DoWebhook, may, question, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// made is the place of the secret that proves what comes to the company's address, where
// the engine made it: the vendor has to be told that one. Where the vendor or a person
// brought it, there is nothing to tell, and it is empty.
func (a *Asker) made() string {
	place := a.Definition.Webhook.Proof.Secret[module.AddressCompany]
	if _, kept := a.Definition.Find(place); kept == nil || kept.Make == "" {
		return ""
	}
	return place
}

// fingerprint tells the secret of [Asker.made] from an earlier one, and is empty where
// there is none.
//
// A VENDOR MAY SHOW THAT A WEBHOOK HAS A SECRET AND NEVER WHICH (GitHub and GitLab do), so
// a program that keeps this beside the webhook sees that the vendor still signs with an
// older one. ONLY OF A SECRET THE ENGINE MADE, which is random: one that a person chose
// could be guessed from it.
func (a *Asker) fingerprint(ctx context.Context) (string, error) {
	place := a.made()
	if place == "" {
		return "", nil
	}
	v, _, err := a.Stored(ctx, "", place)
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", a.Connection, place, err)
	}
	secret, _ := v.(string)
	if secret == "" {
		return "", nil
	}
	sum := hmac.New(sha256.New, []byte(secret))
	sum.Write([]byte("crewlet webhook fingerprint"))
	return hex.EncodeToString(sum.Sum(nil)[:6]), nil
}

func (w *WebhookAnswer) judge(d *module.Definition) error {
	if err := judgeKept(d, module.AddressCompany, w.Keep); err != nil {
		return err
	}
	if w.Refused != nil {
		if err := w.Refused.judge(); err != nil {
			return err
		}
	}
	return judgeFound(d, w.Found, webhookKinds)
}
