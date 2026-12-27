package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// The tools of the company's connections (package builtin's ModuleTool): filed
// once into the epoch's registry, and taken off the copy of each agent that a
// connection is not turned on for ([takeOffModules]).

// moduleTools answers a connection's tools as this node's company is now.
type moduleTools struct{ engine *Engine }

var _ builtin.ModuleConnections = moduleTools{}

// Uses says what connection is to, and what agent has of it.
func (m moduleTools) Uses(name, agent string) (builtin.ModuleUse, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return builtin.ModuleUse{}, err
	}
	return builtin.ModuleUse{Of: c.Module, On: c.On(agent), Level: c.Level(agent)}, nil
}

// through is the connection of that name, and the one caller it has.
func (m moduleTools) through(name string) (*connection.Connection, sender, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return nil, sender{}, err
	}
	by, err := m.engine.moduleSender(c)
	return c, by, err
}

// Send sends r through the one caller the connection has.
func (m moduleTools) Send(ctx context.Context, name string, r *module.Request, to call.For) (*call.Answer, error) {
	_, by, err := m.through(name)
	if err != nil {
		return nil, err
	}
	return by.caller.Send(ctx, r, to)
}

// Draw adds to p what Send would send of r, and the account it goes to.
func (m moduleTools) Draw(ctx context.Context, p *plan.Plan, r *module.Request, to call.For) error {
	c, by, err := m.through(p.Connection)
	if err != nil {
		return err
	}
	drawn, err := by.caller.Draw(ctx, r, to)
	if err != nil {
		return err
	}
	p.Account, p.Sends = c.AtlasAccount().Name, append(p.Sends, *drawn)
	return nil
}

// Ask has the program of the connection's module answer agent's call of t.
func (m moduleTools) Ask(
	ctx context.Context, name, agent string, t *module.Tool, args map[string]any,
) (*ask.ToolAnswer, error) {
	_, by, err := m.through(name)
	switch {
	case err != nil:
		return nil, err
	case by.asker == nil:
		return nil, fmt.Errorf("the module of %s brings no program", name)
	}
	return by.asker.Tool(ctx, agent, t, args)
}

// moduleCard is what an administrator reads of agent's held call of a connection's
// tool, drawn as it would be sent now, and nil where no connection has that tool or it
// asks nobody any more.
func (e *Engine) moduleCard(ctx context.Context, agent string, held *sandbox.HeldCall, args map[string]any) (*growth.Card, error) {
	if !config.IsConnectionName(held.Server) {
		return nil, nil
	}
	c, err := e.connection(held.Server)
	if err != nil {
		return nil, err
	}
	t, has := c.Module.Tool(held.Raw)
	if !has || t.Asks == nil {
		return nil, nil
	}
	to := call.For{Agent: agent, Args: args}
	p := plan.Of(c.Module, c.Name, t, to)
	if err := (moduleTools{e}).Draw(ctx, p, &t.Request, to); err != nil {
		return nil, err
	}
	card := p.Card(!growth.BindingHolds(held.Binding, p.Binding()))
	return &card, nil
}

// fileModuleTools files the tools of c's connections, after the built-ins,
// whose names they may not take.
func (e *Engine) fileModuleTools(ctx context.Context, c *Company) error {
	c.connections = map[string]*connection.Connection{}
	for _, name := range c.Config.Connections() {
		conn, err := connection.Of(c.Config, name)
		switch {
		case errors.Is(err, connection.ErrNone):
			continue // a newer build's own integration
		case err != nil:
			return fmt.Errorf("engine: the tools of %s: %w", name, err)
		}
		c.connections[name] = conn
		for _, t := range builtin.ModuleTools(moduleTools{e}, e.GrowthAudit(), name, conn.Module) {
			if err := c.Tools.RegisterWith(t, tools.Origin(name), t.Annotations(), t.Filing()...); err != nil {
				log.WarnContext(ctx, "module_tool_unfiled", "connection", name, "tool", t.Name(), "error", err)
			}
		}
	}
	return nil
}

// takeOffModules takes the tools of each connection seat is not turned on for,
// or that a limit turns off for it, off reg, and each tool its level is too low for.
func takeOffModules(reg *tools.Registry, c *Company, seat *org.Role) {
	for name, conn := range c.connections {
		if seat == nil || !conn.On(seat.Handle()) || seat.LimitOn(name).Off {
			reg.UnregisterOrigin(tools.Origin(name))
			continue
		}
		for i := range conn.Module.Tools {
			t := &conn.Module.Tools[i]
			called := module.ToolName(name, t.Name)
			if entry, filed := reg.Lookup(called); filed && entry.Origin == tools.Origin(name) && !conn.Offers(seat.Handle(), t) {
				reg.Unregister(called)
			}
		}
	}
}

// unfiledTools says which tools of the connection called name no agent has,
// because the engine has a tool of that name itself.
func (e *Engine) unfiledTools(name string, d *module.Definition) []integration.Finding {
	reg := e.epochTools()
	if reg == nil {
		return nil
	}
	var taken []string
	for _, t := range d.Tools {
		called := module.ToolName(name, t.Name)
		if entry, filed := reg.Lookup(called); filed && entry.Origin != tools.Origin(name) {
			taken = append(taken, called)
		}
	}
	if len(taken) == 0 {
		return nil
	}
	return []integration.Finding{{
		Kind: integration.FindingCoveragePartial, Subject: "integrations." + name, Subjects: taken,
		Title:  "Some tools are left out",
		Detail: integration.Count(len(taken), "tool") + " of " + d.Title + "'s would have the name of one of Crewlet's own, so no agent has it",
		Remedy: "Connect it under another name",
	}}
}

// served reports whether an MCP server serves entry's tool: no built-in's, nor
// one that a module's file writes down, though that is filed as a server's is.
func served(entry tools.Entry) bool {
	_, fromMCP := entry.FromMCP()
	_, ofModule := entry.Tool.(*builtin.ModuleTool)
	return fromMCP && !ofModule
}
