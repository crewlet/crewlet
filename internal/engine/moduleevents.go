package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/notify"
)

// connectionsTo are the connections c has made to a module that is one of these,
// sorted. A company a node runs has every module read ([NewCompanyWith]), so one
// that could not be is a company not run here.
func connectionsTo(c *config.Company, these func(*module.Definition) bool) []*connection.Connection {
	var out []*connection.Connection
	for _, name := range connection.Names(c) {
		if conn, err := connection.Of(c, name); err == nil && conn.Made && these(conn.Module) {
			out = append(out, conn)
		}
	}
	return out
}

// eventConnections are the connections c has made whose module takes
// deliveries, sorted.
func eventConnections(c *config.Company) []*connection.Connection {
	return connectionsTo(c, func(d *module.Definition) bool { return d.Webhook != nil })
}

// moduleParsers is what the company's connections contribute to the inbound
// edge: one parser and one prompt for each whose module takes deliveries.
//
// A SETTING IS READ WHEN A DELIVERY ASKS FOR IT, of the company then running,
// so one changed is followed with no parser rebuilt. A connection that cannot
// be routed is left out and said so, as a vendor's is.
func (e *Engine) moduleParsers(ctx context.Context, c *Company) ([]notify.Parser, []notify.Prompt) {
	var (
		parsers []notify.Parser
		prompts []notify.Prompt
	)
	for _, conn := range eventConnections(c.Config) {
		o := notify.ModuleOptions{Connection: conn.Name, Definition: conn.Module, Org: c.Org,
			Setting: func(ctx context.Context, place string) (string, bool, error) {
				return e.ConnectionValue(ctx, conn.Name, "", place)
			}}
		if wiki, on := c.Config.KnowledgeConnection(); on && wiki == conn.Name {
			o.Skills = e.SkillsContainer(c)
		}
		// Assigned only where there is one: a nil store inside an interface is
		// not nil, and would be refused by nobody.
		if fleet := e.backends.Fleet; fleet != nil {
			o.Follows, o.Counter, o.Claims = fleet, fleet, fleet
		}
		if conn.Module.Webhook.Fetches() {
			o.Fetch = e.fetches(conn)
		}
		parser, prompt, err := notify.NewModule(o)
		if err != nil {
			log.ErrorContext(ctx, "module_unrouted", "connection", conn.Name, "error", err,
				"detail", "the company is running, and no event of this connection wakes an agent")
			continue
		}
		parsers, prompts = append(parsers, parser), append(prompts, prompt)
	}
	return parsers, prompts
}

// fetches has the program of conn's module look up what an event of its leaves out, as the
// company is connected when the event is routed.
func (e *Engine) fetches(conn *connection.Connection) func(context.Context, int, deliver.Delivery) (any, string, error) {
	return func(ctx context.Context, event int, d deliver.Delivery) (any, string, error) {
		now, err := e.connection(conn.Name)
		if err != nil {
			return nil, "", err
		}
		if now.Module != conn.Module {
			// ITS PLACE IN THE FILE IS THE EVENT'S NAME, and this file is not the one that
			// the parser reads. The one that reads it is on its way.
			return nil, "", fmt.Errorf("engine: %s: its module was changed just now", conn.Name)
		}
		by, err := e.moduleSender(now)
		if err != nil {
			return nil, "", err
		}
		fetched, err := by.asker.Fetch(ctx, event, d)
		if no, refused := errors.AsType[*ask.Refused](err); refused {
			return nil, no.Said, nil
		}
		return fetched, "", err
	}
}

// reconcileModules routes the deliveries of c's connections and stops routing
// those of a connection it no longer has, and does the same with the code hosts
// among them.
//
// WHAT TO STOP IS WHAT THIS NODE STARTED, never the difference from the
// company before: a revision refused after this ran leaves its connections
// routed, and no company this node ran names them.
func (e *Engine) reconcileModules(ctx context.Context, c *Company) {
	e.notify.mu.Lock()
	svc := e.notify.service
	e.notify.mu.Unlock()
	if svc == nil {
		return
	}
	e.wireModuleCode(ctx, c)
	e.wireModuleWiki(ctx, c)
	parsers, prompts := e.moduleParsers(ctx, c)
	for i, parser := range parsers {
		if err := svc.Replace(parser, prompts[i]); err != nil {
			log.ErrorContext(ctx, "module_reconcile_failed", "connection", parser.Source(), "error", err,
				"detail", "its previous routing is still current")
		}
	}
	for _, name := range e.routeModules(parsers) {
		if svc.Unregister(name) {
			log.InfoContext(ctx, "module_retired", "connection", name,
				"detail", "the revision has no such connection; its deliveries are refused at the webhook "+
					"route and route to no agent")
		}
	}
}

// routeModules notes the connections parsers route, and answers those routed
// before and no longer.
func (e *Engine) routeModules(parsers []notify.Parser) []string {
	now := map[string]bool{}
	for _, parser := range parsers {
		now[parser.Source()] = true
	}
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	gone := slices.DeleteFunc(slices.Sorted(maps.Keys(e.notify.modules)), func(name string) bool { return now[name] })
	e.notify.modules = now
	return gone
}

// verifiableConnections are c's connections a delivery could be proven for on
// this node right now, sorted. One with an address per agent is among them once
// a single agent's secret is there, as Slack is.
func (e *Engine) verifiableConnections(c *Company) []string {
	var out []string
	for _, conn := range eventConnections(c.Config) {
		if len(conn.Proven(e.LookupSecret)) > 0 {
			out = append(out, conn.Name)
		}
	}
	return out
}

// WebhookModules is what the webhook route asks about the company's
// connections. One place answers it, for `crewlet run` and every test that
// serves the route.
func (e *Engine) WebhookModules() webhooks.Modules {
	return webhooks.Modules{Definition: e.ConnectionModule, Place: e.ConnectionValue,
		Keep: e.ConnectionKeep, Address: e.ConnectionAddress}
}
