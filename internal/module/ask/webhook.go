package ask

import (
	"context"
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
	integration.FindingRegistrationOrphaned, integration.FindingCoveragePartial,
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
	return answer, a.seal(ctx, keep, answer.Keep)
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
	answer := &WebhookAnswer{}
	if err := a.ask(ctx, DoWebhook, may, question, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// made is the place of the secret that proves a delivery, where the engine made it: the
// vendor has to be told that one. Where the vendor or a person brought it, there is
// nothing to tell, and it is empty.
func (a *Asker) made() string {
	place, _ := a.Definition.Webhook.Proof.Secret.Only()
	if _, kept := a.Definition.Find(place); kept == nil || kept.Make == "" {
		return ""
	}
	return place
}

func (w *WebhookAnswer) judge(d *module.Definition) error {
	if err := judgeKept(d, w.Keep); err != nil {
		return err
	}
	if w.Refused != nil {
		if err := w.Refused.judge(); err != nil {
			return err
		}
	}
	return judgeFound(d, w.Found, webhookKinds)
}
