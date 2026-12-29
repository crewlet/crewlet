package engine

import (
	"cmp"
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
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/tools"
)

// The tools of the company's connections (package builtin's ModuleTool): filed
// once into the epoch's registry, and taken off the copy of each agent that a
// connection is not turned on for ([takeOffModules]).

// moduleTools answers a connection's tools as this node's company is now.
type moduleTools struct{ engine *Engine }

var _ builtin.ModuleConnections = moduleTools{}

// Uses says what connection is to, and what agent has of it.
func (m moduleTools) Uses(ctx context.Context, name, agent string) (builtin.ModuleUse, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return builtin.ModuleUse{}, err
	}
	use := builtin.ModuleUse{Of: c.Module, On: c.On(agent), Level: c.Level(agent), AsCompany: c.WorksAsCompany(agent)}
	use.NotReady, use.Waits, err = m.engine.moduleWaits(ctx, c, agent)
	if err != nil {
		return builtin.ModuleUse{}, err
	}
	return use, nil
}

// LevelName is the name in the module's file, or, of a level that its program lists, the one
// that the agent's last sync recorded: the app is not asked again.
func (m moduleTools) LevelName(ctx context.Context, name, agent string) (string, error) {
	c, err := m.engine.connection(name)
	if err != nil {
		return "", err
	}
	level := c.Level(agent)
	if !c.Module.ListsLevels() {
		return c.Module.LevelLabel(level), nil
	}
	rec, err := m.engine.moduleRecord(ctx, name, agent)
	if err != nil {
		return "", err
	}
	if said := rec.Lanes[seataccess.Lane(name)].Words; said != nil {
		for _, l := range said.Levels {
			if l.ID == level {
				return l.Name, nil
			}
		}
	}
	return "", nil
}

// moduleWaits reports whether an agent that is to work at c with an account of its own waits
// for that, and for what. ONLY WHERE A COMPANY CHOOSES: elsewhere what the company signs is
// nobody's in place of the agent, and what the agent signs says itself what is missing.
func (e *Engine) moduleWaits(ctx context.Context, c *connection.Connection, agent string) (missing bool, waits string, err error) {
	if c.Module.CompanyOr() == "" || !c.HasOwn(agent) {
		return false, "", nil
	}
	rec, err := e.moduleRecord(ctx, c.Name, agent)
	if err != nil {
		return false, "", err
	}
	missing, waits = connection.NotReady(rec, c.Name)
	return missing, waits, nil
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

// Plan has p be all that the call of t it is of would change, as the file writes it down
// or as the module's program says, and holds what sends it.
func (m moduleTools) Plan(ctx context.Context, p *plan.Plan, t *module.Tool, to call.For) error {
	c, by, err := m.through(p.Connection)
	if err != nil {
		return err
	}
	if t.By != module.ByProgram {
		drawn, unfit := by.caller.Draw(ctx, &t.Request, to)
		if unfit != nil {
			return unfit
		}
		p.Account.Name = c.AtlasAccount().Name
		p.Sends = []plan.Send{{Drawn: *drawn, Reads: t.Answer, Whole: len(t.Answer) == 0,
			Now: func(ctx context.Context, _ map[string]string) (*call.Answer, error) {
				return by.caller.Send(ctx, &t.Request, to)
			}}}
		return nil
	}
	if by.asker == nil {
		return fmt.Errorf("the module of %s brings no program", p.Connection)
	}
	said, err := by.asker.Plan(ctx, to.Agent, t, to.Args)
	if err != nil {
		return err
	}
	p.Take(said)
	if p.Account == (ask.PlanAccount{}) {
		p.Account.Name = c.AtlasAccount().Name
	}
	sends := make([]plan.Send, len(said.Writes))
	for i := range said.Writes {
		if sends[i], err = by.sends(ctx, &said.Writes[i]); err != nil {
			return err
		}
	}
	p.Sends = sends
	if said.Undo != nil {
		undoes, err := by.sends(ctx, said.Undo)
		if err != nil {
			return err
		}
		p.Undoes = &undoes
	}
	// WHAT IT SPENDS IS HELD TO THE CAPS OF THIS MOMENT, whoever has it planned and why: before
	// the question, for its answer, and under the account's lease.
	caps, _ := m.engine.Company().Config.Integrations.GrowthCaps(p.Connection, p.Account.ID)
	return p.Within(ctx, caps)
}

// sends is a request that a program planned, as it is shown and once it is made.
func (s sender) sends(ctx context.Context, w *ask.PlanWrite) (plan.Send, error) {
	drawn, err := s.caller.Show(ctx, w.Sends)
	if err != nil {
		return plan.Send{}, err
	}
	return plan.Send{Drawn: *drawn, Does: w.To, Name: w.Name, Wants: w.Sends.Wants(), Reads: w.Reads,
		Now: func(ctx context.Context, ids map[string]string) (*call.Answer, error) {
			return s.caller.Make(ctx, w.Sends.Filled(func(of string) string { return ids[of] }))
		}}, nil
}

// Hold takes the lease on p's account, by the vendor's id for it where the program named
// it, so that two connections to one account wait for each other.
func (m moduleTools) Hold(ctx context.Context, p *plan.Plan) (func(), error) {
	return growthLeases(m).Hold(ctx, "module/"+p.Module+"/"+cmp.Or(p.Account.ID, "connection/"+p.Connection))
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
// tool, planned as it would be made now, and nil where no connection has that tool or it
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
	to := call.For{Agent: agent, Args: t.Given(args)}
	p := plan.Of(c.Module, c.Name, t, to)
	err = moduleTools{e}.Plan(ctx, p, t, to)
	no, declined := errors.AsType[*ask.Refused](err)
	over, capped := errors.AsType[*plan.Capped](err)
	file, unfound := errors.AsType[*growth.Refusal](err)
	const byNow = "This would be refused by now: "
	moved := true
	switch {
	// ALLOWED, IT WOULD BE REFUSED BY NOW, which is what there is to know of it.
	case declined:
		p.Notes = []string{no.Said}
	case capped:
		p.Notes = append(p.Notes, byNow+over.Error()+".")
	case unfound && file.Kind != growth.RefusedUnavailable:
		p.Notes = []string{byNow + file.Said}
	case err != nil:
		return nil, err
	default:
		moved = !p.Holds(held.Binding)
	}
	card := p.Card(moved)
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
		for _, t := range builtin.ModuleTools(moduleTools{e}, e.GrowthAudit(), turnRequesters{engine: e}, name, conn.RestsOn(), conn.Module) {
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
