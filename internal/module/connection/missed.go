package connection

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// Missed are the addresses of c's whose vendor is asked for what was not taken there, each
// a [redeliver.Target]: those where a delivery sent again could be proven now, of the agents
// that are on and have what they sign in with. address is where this deployment takes an
// agent's own, and the company's where none is named. seal is what each time one is sent again
// keeps its values with.
func (c *Connection) Missed(asker *ask.Asker, read Lookup, seal func() (Sealer, error), address func(agent string) string) []redeliver.Target {
	if c.Module.Webhook == nil || c.Module.Webhook.Missed == nil {
		return nil
	}
	var out []redeliver.Target
	for _, agent := range c.Proven(read) {
		if agent == "" || c.On(agent) && (vendor{c}).signsIn(agent, read) {
			out = append(out, &missed{of: c, agent: agent, address: address(agent), asker: asker, seal: seal})
		}
	}
	return out
}

// missed is one of them: the webhooks that lead there, which only the program tells apart.
type missed struct {
	of             *Connection
	agent, address string
	asker          *ask.Asker
	seal           func() (Sealer, error)
}

func (m *missed) Name() string { return m.Credential() + " webhook" }

// Credential is the connection, and for an agent's address the agent there: an app of its
// own is limited by the vendor apart from every other.
func (m *missed) Credential() string {
	if m.agent == "" {
		return "connection " + m.of.Name
	}
	return "connection " + m.of.Name + " agent " + m.agent
}

func (m *missed) Pace() time.Duration { return m.of.Module.Webhook.Missed.Pace }

// Synchronous is false: of a vendor that waits for what it is answered, the program says it.
func (m *missed) Synchronous() bool { return false }

// Wake is the program's to do, which knows what switches a webhook on: at every pass, and
// before it has a delivery sent again.
func (m *missed) Wake(context.Context) (bool, error) { return false, nil }

func (m *missed) Failed(ctx context.Context) ([]redeliver.Failure, error) {
	since := time.Now().Add(-m.of.Module.Webhook.Missed.Horizon)
	tries, err := m.asker.Missed(ctx, m.agent, m.address, since)
	if err != nil {
		return nil, err
	}
	owed := redeliver.Pending(m.of.Name, m.agent, tries)
	// The vendor has none that is older to send, whatever its log still shows.
	return slices.DeleteFunc(owed, func(f redeliver.Failure) bool { return f.At.Before(since) }), nil
}

func (m *missed) Redeliver(ctx context.Context, f redeliver.Failure) error {
	seal, err := m.seal()
	if err != nil {
		return err
	}
	return m.of.keeping(ctx, Pass{Asker: m.asker, Seal: seal}, func(keep ask.Keeper) error {
		return m.asker.Resend(ctx, m.agent, m.address, f.Attempt, f.Hook, keep)
	})
}
