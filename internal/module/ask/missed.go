package ask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/redeliver"
)

const (
	// missedWithin bounds a look through a vendor's log, which has it by the page and may
	// have one for each of many webhooks. resendWithin bounds one delivery sent again: a
	// vendor may answer only once it was taken here, or was not.
	missedWithin = 2 * time.Minute
	resendWithin = time.Minute

	// maxTries is how much of a log one answer has. A round has a hundred deliveries sent
	// again ([redeliver.MaxAsksPerRound]), each tried a few times by then, and the next one
	// reads the log anew.
	maxTries = 1000
)

// DeliveriesQuestion is what both questions about the deliveries to one address have.
type DeliveriesQuestion struct {
	Question

	// Agent is whose address it is, left out for the company's.
	Agent *Agent `json:"agent,omitempty"`

	// Address is where this deployment takes them. A webhook that leads elsewhere by now
	// has none for it, and would send one again to wherever it leads.
	Address string `json:"address"`
}

// MissedQuestion asks what the vendor tried to deliver there since then, and what came of
// each try.
type MissedQuestion struct {
	DeliveriesQuestion
	Since time.Time `json:"since"`
}

// MissedAnswer is what the vendor's log has.
type MissedAnswer struct {
	// Refused is why the program can't read it.
	Refused *Refused `json:"refused,omitempty"`

	// Tries are in any order, and the newest [maxTries] of a log that has more. Those of a
	// delivery may be left out where the last of them was taken, but then every one: what is
	// left would say that it never was.
	Tries []Try `json:"tries"`
}

// Try is one time that the vendor sent a delivery, or could not.
type Try struct {
	// Delivery is the delivery's id, as the definition's `webhook.id` reads it: the same at
	// every try.
	Delivery string `json:"delivery"`

	// ID is what has the vendor send it again.
	ID string `json:"id"`

	// Hook is which webhook made the try, where several lead to the address. One whose
	// delivery fails again is asked for nothing more, and the others are.
	Hook string `json:"hook,omitempty"`

	At time.Time `json:"at"`

	// Status is what this deployment answered, and 0 where it did not. It is never left
	// out: a try that says nothing of its end would be taken for one that failed.
	Status *int `json:"status"`

	// Again is that this one was asked for, and is not the vendor's first. Of a vendor that
	// marks none, it is every try but a delivery's oldest here, so it holds no longer than
	// the vendor's log does.
	Again bool `json:"again,omitempty"`
}

// ResendQuestion has the vendor send a delivery once more. ID and Hook are what its last
// [Try] had.
type ResendQuestion struct {
	DeliveriesQuestion
	ID   string `json:"id"`
	Hook string `json:"hook,omitempty"`
}

// ResendAnswer is that the vendor has it to send.
type ResendAnswer struct {
	// Refused is why it won't.
	Refused *Refused `json:"refused,omitempty"`

	// Status is what this deployment answered to it, from a vendor that waits for that and
	// says it. One that sends it later leaves it out.
	Status *int `json:"status,omitempty"`

	// Keep are the ids and names that this changed, as [CompanyAnswer.Keep], and the
	// agent's own at an agent's address. A webhook that the vendor had stopped calling is
	// switched on first, and no log has what was not sent meanwhile: only a program that
	// keeps when it did can say so at the next pass, which asks about each address that the
	// program registers ([WebhookAnswer.Found]).
	Keep map[string]string `json:"keep,omitempty"`

	// of is whose address it was.
	of module.Address
}

// Missed has the program read what the vendor tried to deliver since then to address, which
// is agent's own or the company's where none is named. A vendor that asks to wait is a
// [*redeliver.RateLimited].
func (a *Asker) Missed(ctx context.Context, agent, address string, since time.Time) ([]redeliver.Attempt, error) {
	var answer MissedAnswer
	err := a.deliveries(ctx, DoMissed, agent, address, func(q DeliveriesQuestion) asks { return MissedQuestion{q, since.UTC()} }, &answer, func() error {
		if answer.Refused != nil {
			return answer.Refused
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]redeliver.Attempt, 0, len(answer.Tries))
	for _, t := range answer.Tries {
		out = append(out, redeliver.Attempt{ID: t.Delivery, Attempt: t.ID, Hook: t.Hook, At: t.At, Status: *t.Status, Redelivery: t.Again})
	}
	return out, nil
}

// Resend has the program have a delivery sent again, by the id and the webhook of its last
// try. One that this deployment did not take is a [redeliver.ErrStillFailing], where the
// vendor says so.
//
// keep seals what the program says changed, WHATEVER CAME OF THE DELIVERY, a refusal
// included: a webhook that was switched on for it is on.
func (a *Asker) Resend(ctx context.Context, agent, address, id, hook string, keep Keeper) error {
	answer := ResendAnswer{of: module.AddressOf(agent)}
	return a.deliveries(ctx, DoResend, agent, address, func(q DeliveriesQuestion) asks { return ResendQuestion{q, id, hook} }, &answer, func() error {
		err := a.seal(ctx, keep, agent, answer.Keep)
		switch {
		case answer.Refused != nil:
			return errors.Join(answer.Refused, err)
		case answer.Status != nil && !redeliver.Taken(*answer.Status):
			return errors.Join(fmt.Errorf("it was sent again and answered %d: %w", *answer.Status, redeliver.ErrStillFailing), err)
		}
		return err
	})
}

// deliveries asks one question about the deliveries to an address: with the agent's own
// credentials beside the company's where it is an agent's. What an answer comes to, once
// there is one, is read's to say.
func (a *Asker) deliveries(ctx context.Context, do Do, agent, address string, question func(DeliveriesQuestion) asks,
	answer answers, read func() error) error {

	var busy wait
	may := allowed{within: missedWithin, busy: &busy}
	if do == DoResend {
		may.within, may.writes = resendWithin, true
	}
	asked, err := a.question(ctx, do, may.within)
	if err != nil {
		return err
	}
	about := DeliveriesQuestion{Question: asked, Address: address}
	if agent != "" {
		var who Agent
		if who, err = a.agent(ctx, agent); err != nil {
			return err
		}
		about.Agent, may.agents = &who, []string{agent}
	}
	if err = a.ask(ctx, do, may, question(about), answer); err == nil {
		err = read()
	}
	if long, waits := busy.of(); waits && err != nil {
		return &redeliver.RateLimited{After: long, Err: err}
	}
	return err
}

func (m *MissedAnswer) judge(*module.Definition) error {
	switch {
	case m.Refused != nil:
		return m.Refused.judge()
	case m.Tries == nil:
		return errors.New("needs its tries, and an empty list where there are none")
	case len(m.Tries) > maxTries:
		return fmt.Errorf("has more than %d tries: leave out whatever was taken in the end, and then the oldest", maxTries)
	}
	for _, t := range m.Tries {
		switch {
		case !fit(2, []string{t.Delivery, t.ID}) || len(t.Hook) > maxName:
			return fmt.Errorf("has a try without its delivery or its own id, or with one longer than %d bytes", maxName)
		case t.At.IsZero():
			return errors.New("has a try that does not say when it was")
		case t.Status == nil || !isStatus(*t.Status):
			return errors.New("has a try that does not say what it was answered: write the status, and 0 for no answer")
		}
	}
	return nil
}

func (r *ResendAnswer) judge(d *module.Definition) error {
	if err := judgeKept(d, r.of, r.Keep); err != nil {
		return err
	}
	switch {
	case r.Refused != nil:
		return r.Refused.judge()
	case r.Status != nil && !isStatus(*r.Status):
		return errors.New("has a status that is none: write what it was answered, 0 for no answer, or leave it out")
	}
	return nil
}

// isStatus reports whether n is what an HTTP server answers, or 0 for one that did not.
func isStatus(n int) bool { return n == 0 || n >= 100 && n <= 599 }
