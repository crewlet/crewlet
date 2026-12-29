package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// THE PROGRAMS OF THE COMPANY'S MODULES run on whichever node has something to ask
// them, each in a process of its own (internal/module/host). A node has one host for
// all of them, which starts nothing until the first is compiled: a company whose
// modules bring none pays nothing for it.

// programHost runs the programs of modules ([host.Host]).
type programHost interface {
	ask.Runner

	// PrepareAhead compiles p on this node before anybody waits for it.
	PrepareAhead(ctx context.Context, p host.Program) error

	// Holds is what its processes may take of the node's memory now.
	Holds() int64

	// Close ends what runs, and refuses what comes after.
	Close()
}

// newProgramHost is this node's. What its processes may hold is the line for them
// (internal/nodebudget), whether or not the node was sized with one.
func newProgramHost() programHost {
	var line int64 // none said is the most there is
	if m, err := nodememory.Read(); err == nil {
		line = host.MemoryOf(m.Bytes)
	}
	return host.New(host.Config{Memory: line})
}

// programOf is the program of the module installed as name, whose package is m and
// whose definition is d.
func (e *Engine) programOf(name string, m config.Module, d *module.Definition) host.Program {
	return host.Program{Module: name, SHA256: d.Program.SHA256, Protocol: d.Program.Protocol,
		Open: func(ctx context.Context) (io.ReadCloser, error) { return e.modules.Program(ctx, m) }}
}

// ModuleAsker makes what asks the program of c's module. sender sends its requests, and
// stored is what it is told of the settings: what is typed, for the form's Test
// ([connection.Means]).
func (e *Engine) ModuleAsker(c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
	return ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Program: e.programOf(c.Installed, c.Package, c.Module),
		Runner: e.programs(), Sender: sender, Stored: stored, Addresses: e.agentAddresses(c),
		Agents: func() ([]string, bool, error) {
			now, err := e.connection(c.Name) // An asker outlives a change of who is on.
			if err != nil {
				return nil, false, err
			}
			return now.Able(e.agentsOn(c.Name), e.LookupSecret)
		},
		Access: func(handle string) (ask.As, ask.Access, error) {
			now, err := e.connection(c.Name)
			if err != nil {
				return "", ask.Access{}, err
			}
			as, may := now.Access(handle, e.FleetTime())
			return as, may, nil
		},
		Files: e.moduleFile})
}

// moduleFile finds the file that an agent named for a module's tool to send, and reads it
// once a request with it leaves.
func (e *Engine) moduleFile(ctx context.Context, handle, named string) (*ask.File, error) {
	files, err := e.agentFiles()
	if err != nil {
		return nil, err
	}
	f, err := files.find(ctx, handle, named, call.MaxFileBytes)
	if err != nil {
		return nil, err
	}
	return &ask.File{
		File: call.File{Name: path.Base(f.Path), Size: f.Object.Size, Type: f.ContentType, SHA256: string(f.Object.Hash),
			Open: func(ctx context.Context) (io.ReadCloser, error) { return files.objects.Open(ctx, f.Object) }},
		Artifact: f.artifact.String(), Path: f.Path, Version: f.version,
	}, nil
}

// agentAddresses are this deployment's for an agent of c's, nil where its module sends
// nobody anywhere and no agent is sent events of its own.
func (e *Engine) agentAddresses(c *connection.Connection) func(agent string) ask.Addresses {
	trips := len(c.Module.Trips()) > 0
	if !trips && !c.Module.Webhook.Has(module.AddressAgent) {
		return nil
	}
	return func(agent string) ask.Addresses {
		out := ask.Addresses{Webhook: cmp.Or(e.inboundAddress(c, agent), e.inboundAddress(c, ""))}
		if trips && e.externalBase != "" {
			out.Back = e.externalBase + auth.TripLanding(c.Name)
		}
		return out
	}
}

// agentsOn is who each agent of the company's is at the connection of that name, and false
// until this node has read it ([notify.Registry.AgentsOn]).
func (e *Engine) agentsOn(name string) func() ([]deliver.Agent, bool) {
	return func() ([]deliver.Agent, bool) {
		if registry := e.Registry(); registry != nil {
			return registry.AgentsOn(name)
		}
		return nil, false
	}
}

// prepareModules compiles the programs of c's modules in the background, for the first
// question to one not to wait for that.
func (e *Engine) prepareModules(c *config.Company) {
	ctx := e.teardownSignal()
	for name, m := range c.Modules {
		d, read := c.Module(name)
		if !read || d.Program == nil {
			continue
		}
		e.preparing.Go(func() {
			err := e.programs().PrepareAhead(ctx, e.programOf(name, m, d))
			// One that never runs is the host's to say, and its module's to show.
			if _, never := errors.AsType[*host.RunError](err); err != nil && !never {
				log.WarnContext(ctx, "module_program_not_prepared", "module", name, "error", err,
					"detail", "it is tried again when the program is asked something")
			}
		})
	}
}

// unreserved is what this node's company may take now past the lines that were kept for it:
// the programs of its modules what they hold, and its agents' email all that it may take, for
// as long as the node takes any, since whoever writes to an agent chooses the moment.
func (e *Engine) unreserved(kept *boxMemory) (bytes int64) {
	c := e.Company()
	if c == nil {
		return 0
	}
	if kept.programs == 0 && e.programs != nil && c.Config.RunsPrograms() {
		bytes = e.programs().Holds()
	}
	if e.emailDoorOpen() {
		bytes += max(0, e.emailLine(c.Config)-kept.email)
	}
	return bytes
}

// stopPrograms ends every program, once nothing of this node asks one any more.
func (e *Engine) stopPrograms() {
	if e.programs == nil {
		return // an engine that [New] did not finish
	}
	e.programs().Close()
	e.preparing.Wait()
}

// Installs is the packages of the company's modules, as a change of its settings reads
// and keeps them.
type Installs struct {
	*modulekeep.Packages
	engine *Engine
}

// Installs is what the settings' write path installs modules through.
func (e *Engine) Installs() Installs { return Installs{Packages: e.modules, engine: e} }

// programWait is how long an install waits for a program to compile, which takes some
// five seconds for a large one (internal/module/host). One that takes longer is
// installed, and said on its module's card if it turns out to be none.
const programWait = 30 * time.Second

// Keep has the company keep every package modules names. The program of one that it does
// not run yet is compiled first, since a module whose program can never run here is not
// worth installing.
func (i Installs) Keep(ctx context.Context, modules map[string]config.Module) error {
	var runs map[string]config.Module
	if company := i.engine.Company(); company != nil {
		runs = company.Config.Modules
	}
	for _, name := range slices.Sorted(maps.Keys(modules)) {
		m := modules[name]
		if runs[name].Digest == m.Digest {
			continue
		}
		d, err := i.Definition(ctx, name, m)
		if err != nil {
			return config.ModuleUnavailable(name, err)
		}
		if d.Program == nil {
			continue
		}
		bounded, cancel := context.WithTimeout(ctx, programWait)
		err = i.engine.programs().Prepare(bounded, i.engine.programOf(name, m, d))
		cancel()
		if never, ok := errors.AsType[*host.RunError](err); ok && !host.Unready(err) {
			return config.ModuleUnavailable(name, fmt.Errorf("its program can't run on this node, so nothing was changed: %s", ask.Said(never.Why)))
		}
	}
	return i.Packages.Keep(ctx, modules)
}
