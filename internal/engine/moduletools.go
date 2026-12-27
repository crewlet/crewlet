package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/tools"
)

// The tools of the company's connections (package builtin's ModuleTool): filed
// once into the epoch's registry, and taken off the copy of each agent that a
// connection is not turned on for ([takeOffModules]).

// moduleTools answers a connection's tools as this node's company is now.
type moduleTools struct{ engine *Engine }

var _ builtin.ModuleConnections = moduleTools{}

// Uses says what connection is to, and whether agent is turned on there.
func (m moduleTools) Uses(name, agent string) (*module.Definition, bool, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return nil, false, err
	}
	return c.Module, c.On(agent), nil
}

// Send sends r through the one caller the connection has.
func (m moduleTools) Send(ctx context.Context, name string, r *module.Request, to call.For) (*call.Answer, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return nil, err
	}
	by, err := m.engine.moduleSender(c)
	if err != nil {
		return nil, err
	}
	return by.caller.Send(ctx, r, to)
}

// Ask has the program of the connection's module answer agent's call of t.
func (m moduleTools) Ask(
	ctx context.Context, name, agent string, t *module.Tool, args map[string]any,
) (*ask.ToolAnswer, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return nil, err
	}
	by, err := m.engine.moduleSender(c)
	switch {
	case err != nil:
		return nil, err
	case by.asker == nil:
		return nil, fmt.Errorf("the module of %s brings no program", name)
	}
	return by.asker.Tool(ctx, agent, t, args)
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
		for _, t := range builtin.ModuleTools(moduleTools{e}, name, conn.Module) {
			if err := c.Tools.RegisterWith(t, tools.Origin(name), t.Annotations(), tools.HeldToSchema); err != nil {
				log.WarnContext(ctx, "module_tool_unfiled", "connection", name, "tool", t.Name(), "error", err)
			}
		}
	}
	return nil
}

// takeOffModules takes the tools of each connection seat is not turned on for,
// or that a limit turns off for it, off reg.
func takeOffModules(reg *tools.Registry, c *Company, seat *org.Role) {
	for name, conn := range c.connections {
		if seat == nil || !conn.On(seat.Handle()) || seat.LimitOn(name).Off {
			reg.UnregisterOrigin(tools.Origin(name))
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
