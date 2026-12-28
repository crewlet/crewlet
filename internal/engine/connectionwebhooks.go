package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// The webhook route of the company's connections asks these about one, for the
// company's address where agent is empty and for one agent's where it is not.

// ConnectionModule is the definition a connection's deliveries are read by,
// false where the company has no such connection. There is no third answer: a
// company runs on a node only once it has read every module of it.
func (e *Engine) ConnectionModule(name string) (*module.Definition, bool) {
	c, err := e.connection(name)
	if err != nil {
		return nil, false
	}
	return c.Module, true
}

// ConnectionValue is what stands in one place of a connection's definition.
// False is nothing there, which goes for a connection or an agent nobody has
// too. An error is a store that could not say.
//
// WHAT THIS NODE HAS NOT HEARD OF IS ASKED OF THE STORE: a vendor brings its
// secret to one node, and signs its next delivery to another with it a moment
// later.
func (e *Engine) ConnectionValue(ctx context.Context, name, agent, place string) (string, bool, error) {
	c, err := e.connection(name)
	switch {
	case errors.Is(err, connection.ErrNone):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	var unread error
	v, ok, err := c.Text(func(name string) (string, bool) {
		if v, ok := e.LookupSecret(name); ok && v != "" {
			return v, true
		}
		seal, failed := e.sealer(loopActor())
		if failed != nil {
			unread = errors.Join(unread, failed)
			return "", false
		}
		v, ok, failed := seal.Value(ctx, name)
		unread = errors.Join(unread, failed)
		return v, ok
	}, agent, place)
	if err = errors.Join(err, unread); err != nil {
		return "", false, err
	}
	return v, ok, nil
}

// ConnectionKeep seals a value a vendor brought for a connection, and reports
// whether it did. It does not where one is held, which a delivery nobody has
// proven may not replace, nor for an agent nobody has.
func (e *Engine) ConnectionKeep(ctx context.Context, name, agent, kept, value string) (bool, error) {
	c, err := e.connection(name)
	switch {
	case errors.Is(err, connection.ErrNone), err == nil && agent != "" && !c.HasAgent(agent):
		return false, nil
	case err != nil:
		return false, err
	}
	seal, err := e.sealer(loopActor())
	if err != nil {
		return false, err
	}
	made, err := seal.Create(ctx, c.SecretName(kept, agent), value)
	if err != nil || !made {
		return false, err
	}
	// The value stands from here on, whatever becomes of telling the engine: a
	// vendor told no would bring another, which then is not taken.
	if err := seal.Flush(ctx); err != nil {
		log.WarnContext(ctx, "module_secret_not_republished", "connection", name, "agent", agent, "error", err,
			"detail", "the secret a vendor brought is sealed, and this node hears of it with the next revision")
	}
	return true, nil
}

// ConnectionAddress is the address a vendor was given for a connection's
// events, empty where its module has none of that kind.
func (e *Engine) ConnectionAddress(name, agent string) string {
	c, err := e.connection(name)
	if err != nil {
		return ""
	}
	return e.inboundAddress(c, agent)
}

// inboundAddress is where agent's own events of c's arrive, or the company's where none is
// named, empty where its module has no such address or no vendor could reach it.
func (e *Engine) inboundAddress(c *connection.Connection, agent string) string {
	path := c.Inbound(agent)
	if path == "" || e.webhookBase == "" {
		return ""
	}
	return e.webhookBase + path
}
