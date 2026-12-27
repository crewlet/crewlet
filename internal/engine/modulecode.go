package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

// wireModuleCode makes each of c's connections whose module hosts code one of the company's
// code hosts, and takes away those this node wired before that c no longer has.
//
// EVERY REVISION WIRES THEM ANEW: whose code is the company's there, and which agents are
// on, stands in it.
func (e *Engine) wireModuleCode(ctx context.Context, c *Company) {
	wired := map[string]bool{}
	for _, conn := range connectionsTo(c.Config, func(d *module.Definition) bool { return d.Jobs.CodeHost != nil }) {
		by, err := e.moduleSender(conn)
		if err != nil {
			log.ErrorContext(ctx, "module_code_unwired", "connection", conn.Name, "error", err,
				"detail", "the company is running, and nothing of its code there is read")
			continue
		}
		e.codeHosts.Wire(connection.NewCodeHost(conn, connection.CodeHostOptions{
			Asker: by.asker, Read: e.LookupSecret,
			Agents: func() ([]deliver.Agent, bool) {
				if registry := e.Registry(); registry != nil {
					return registry.AgentsOn(conn.Name)
				}
				return nil, false
			},
		}))
		wired[conn.Name] = true
	}
	e.connections.mu.Lock()
	before := e.connections.code
	e.connections.code = wired
	e.connections.mu.Unlock()
	for name := range before {
		if !wired[name] {
			e.codeHosts.Retire(name)
		}
	}
}
