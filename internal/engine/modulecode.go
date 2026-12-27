package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

func hostsCode(d *module.Definition) bool { return d.Jobs.CodeHost != nil }

// wireModuleCode makes each of c's connections whose module hosts code one of the company's
// code hosts, and takes away those this node wired before that c no longer has.
//
// EVERY REVISION WIRES THEM ANEW: whose code is the company's there, and which agents are
// on, stands in it.
func (e *Engine) wireModuleCode(ctx context.Context, c *Company) {
	wired := map[string]bool{}
	for _, conn := range connectionsTo(c.Config, hostsCode) {
		by, err := e.moduleSender(conn)
		if err != nil {
			log.ErrorContext(ctx, "module_code_unwired", "connection", conn.Name, "error", err,
				"detail", "the company is running, and nothing of its code there is read")
			continue
		}
		e.codeHosts.Wire(e.moduleCodeHost(conn, by))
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

// moduleCodeHost is the code host that conn is a connection to, read as the company's
// agents there.
func (e *Engine) moduleCodeHost(conn *connection.Connection, by sender) *connection.CodeHost {
	return connection.NewCodeHost(conn, connection.CodeHostOptions{
		Asker: by.asker, Read: e.LookupSecret,
		Agents: func() ([]deliver.Agent, bool) {
			if registry := e.Registry(); registry != nil {
				return registry.AgentsOn(conn.Name)
			}
			return nil, false
		},
	})
}

// ModuleLinks is how links to the pages of one connection's app are drawn.
type ModuleLinks struct {
	Title string

	// Logo is its module's, an SVG file and somebody else's.
	Logo string

	// Owners are whose repositories there are the company's.
	Owners []string

	// Forms are the pages, and Base what all their addresses begin with.
	Base  string
	Forms []module.Form
}

// ModuleLinks are the company's, for each connection whose module says how its addresses
// are written, by name. One whose settings have no answers yet has none.
func (e *Engine) ModuleLinks(ctx context.Context) []ModuleLinks {
	c := e.Company()
	if c == nil {
		return nil
	}
	var out []ModuleLinks
	for _, conn := range connectionsTo(c.Config, hostsCode) {
		h := connection.NewCodeHost(conn, connection.CodeHostOptions{Read: e.LookupSecret})
		links := ModuleLinks{Title: conn.Module.Title, Owners: h.Owners()}
		if links.Base, links.Forms = h.Forms(); len(links.Forms) == 0 {
			continue
		}
		page, err := e.modules.Page(ctx, conn.Package)
		if err != nil {
			log.DebugContext(ctx, "module_logo_unread", "module", conn.Installed, "error", err)
		}
		links.Logo = page.Logo
		out = append(out, links)
	}
	return out
}
