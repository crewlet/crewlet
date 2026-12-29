package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

// connections is what this node holds of the company's connections to installed
// modules: each as the applied revision has it, and how its vendor is reached, which
// outlives the revision.
type connections struct {
	mu   sync.Mutex
	of   *Company
	made map[string]*connection.Connection

	// senders hold the tokens their vendors issued, the waits they asked for and
	// what programs had remembered, so one is kept from request to request for as
	// long as its connection is to the same package. A definition is read once for
	// a package, so another value is another package's.
	senders map[string]sender

	// code is each connection whose module is one of the company's code hosts here
	// ([Engine.wireModuleCode]).
	code map[string]bool

	// wiki is the one that is the company's knowledge base ([Engine.wireModuleWiki]), and
	// nil where none is.
	wiki *connection.Wiki

	// http is how their vendors are reached, nil in production ([call.Options.HTTP]).
	http *http.Client
}

// seenFor is how long what the ledger says of an agent serves the requests that are
// signed as it: a read for the atlas sends thousands, each filled with it, and a pass that
// finds a change there comes minutes apart.
const seenFor = 5 * time.Second

// lastSeen is the ledger's record of each agent at one connection ([connection.Seen]).
type lastSeen struct {
	read connection.Seen

	mu   sync.Mutex
	held map[string]seenRecord
}

type seenRecord struct {
	rec seataccess.Record
	at  time.Time
}

func (e *Engine) lastSeenAt(name string) *lastSeen {
	return &lastSeen{held: map[string]seenRecord{}, read: func(ctx context.Context, agent string) (seataccess.Record, error) {
		return e.moduleRecord(ctx, name, agent)
	}}
}

// of is agent's. The ledger is read outside the lock, so an agent whose record is slow to
// come holds up no other's request.
func (l *lastSeen) of(ctx context.Context, agent string) (seataccess.Record, error) {
	l.mu.Lock()
	held, ok := l.held[agent]
	l.mu.Unlock()
	if ok && time.Since(held.at) < seenFor {
		return held.rec, nil
	}
	rec, err := l.read(ctx, agent)
	if err != nil {
		return seataccess.Record{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[agent] = seenRecord{rec: rec, at: time.Now()}
	return rec, nil
}

type sender struct {
	of     *module.Definition
	base   *call.Caller // of the connection a product's rests on, nil for a module's own
	caller *call.Caller
	asker  *ask.Asker // nil for a module without a program
}

// connection is the company's connection of that name, and [connection.ErrNone]
// where it has none.
func (e *Engine) connection(name string) (*connection.Connection, error) {
	company := e.Company()
	if company == nil {
		return nil, connection.ErrNone
	}
	e.connections.mu.Lock()
	defer e.connections.mu.Unlock()
	if e.connections.of != company {
		e.connections.of, e.connections.made = company, map[string]*connection.Connection{}
		maps.DeleteFunc(e.connections.senders, func(name string, _ sender) bool {
			_, made := company.Config.Integrations.Connections[name]
			return !made
		})
	}
	if c, ok := e.connections.made[name]; ok {
		return c, nil
	}
	c, err := connection.Of(company.Config, name)
	if err != nil {
		return nil, err
	}
	if !c.Made {
		return nil, fmt.Errorf("%w: %q is installed, and nobody connected it", connection.ErrNone, name)
	}
	e.connections.made[name] = c
	return c, nil
}

// moduleSender is how this node reaches c's vendor: what sends its requests, and
// what asks its module's program, both with what the company has stored when each is
// sent.
func (e *Engine) moduleSender(c *connection.Connection) (sender, error) {
	e.connections.mu.Lock()
	defer e.connections.mu.Unlock()
	return e.senderOf(c)
}

// senderOf is [Engine.moduleSender], for whoever holds the lock.
func (e *Engine) senderOf(c *connection.Connection) (sender, error) {
	made := sender{of: c.Module}
	if c.Base != nil {
		base, err := e.senderOf(c.Base)
		if err != nil {
			return sender{}, err
		}
		made.base = base.caller
	}
	if held, ok := e.connections.senders[c.Name]; ok && held.of == made.of && held.base == made.base {
		return held, nil
	}
	seen := e.lastSeenAt(c.Name)
	stored := func(ctx context.Context, agent, place string) (any, bool, error) {
		now, err := e.connection(c.Name)
		if err != nil {
			return nil, false, err
		}
		return now.StoredWithin(e.LookupSecret, seen.of)(ctx, agent, place)
	}
	var err error
	made.caller, err = call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, Base: made.base,
		NotYet: e.notYetAt(c.Name, c.Module), Keeper: moduleRenewals{engine: e, space: c.Space(c.Name)},
		SignIn: func(ctx context.Context) (*call.SignIn, error) { return e.ModuleSignIn(ctx, c.Name) },
		HTTP:   e.connections.http})
	if err != nil {
		return sender{}, fmt.Errorf("engine: %s: %w", c.Name, err)
	}
	if c.Module.Program != nil {
		if made.asker, err = e.ModuleAsker(c, made.caller, stored); err != nil {
			return sender{}, fmt.Errorf("engine: %s: %w", c.Name, err)
		}
	}
	if e.connections.senders == nil {
		e.connections.senders = map[string]sender{}
	}
	e.connections.senders[c.Name] = made
	return made, nil
}

// modulePass keeps one connection to an installed module working, as a built-in
// integration's pass keeps that. What to do is in the module's definition.
type modulePass struct {
	engine       *Engine
	name, module string
}

func (p *modulePass) Kind() integration.Kind { return integration.Kind(p.name) }

// Module is the installed module it is a connection to ([setup.Runner.Module]).
func (p *modulePass) Module() string { return p.module }

// RestsOn is the connection to its module that one to a product rests on
// ([setup.Runner.Hold]).
func (p *modulePass) RestsOn() integration.Kind {
	if company := p.engine.Company(); company != nil {
		return integration.Kind(company.Config.Integrations.Connections[p.name].Base)
	}
	return ""
}

// Ingress is who keeps the address its events arrive at ([setup.Runner.Ingress]).
func (p *modulePass) Ingress() integration.Ingress {
	c, err := p.engine.connection(p.name)
	if err != nil {
		return "" // it can't be read now, or is gone and its row with it
	}
	return c.Ingress()
}

// Needs is nil: what a module signs in with is among its settings.
func (*modulePass) Needs() *setup.Requirement { return nil }

func (p *modulePass) Run(ctx context.Context, in setup.PassInput) ([]integration.Finding, error) {
	return p.engine.withSeatAccessReads(ctx, p.Kind(), in, p.run)
}

// run is the company's half, before its agents'.
func (p *modulePass) run(
	ctx context.Context, in setup.PassInput,
) ([]integration.Finding, seataccess.PassReads, error) {
	c, err := p.engine.connection(p.name)
	switch {
	case errors.Is(err, connection.ErrNone):
		return nil, nil, integration.ErrNotConfigured
	case err != nil:
		return nil, nil, err
	}
	reads, err := p.engine.moduleReads(c)
	if err != nil {
		return nil, nil, err
	}
	pass := connection.Pass{
		Read: reads.Read, Sender: reads.Sender, Asker: reads.Asker,
		PublicURL: in.WebhookBase, PublicURLKey: in.WebhookBaseKey, Now: time.Now().UTC(),
	}
	if company := p.engine.Company(); company != nil {
		if tracker, named := company.Config.TrackerConnection(); named && tracker == p.name {
			pass.Projects = company.Org.Declares(org.ProjectScope)
		}
		if wiki, named := company.Config.KnowledgeConnection(); named && wiki == p.name {
			pass.Spaces = namedSpaces(company)
		}
	}
	if in.Sink != nil {
		seal, ok := in.Sink.(connection.Sealer)
		if !ok {
			return nil, nil, fmt.Errorf("engine: %s: %T cannot keep what a module makes", p.name, in.Sink)
		}
		pass.Seal = seal
	}
	findings, err := c.Converge(ctx, pass)
	if err != nil {
		return findings, reads, err
	}
	gaveUp, err := c.GaveUp(ctx, reads.Read, p.engine.backends.Fleet)
	if err != nil {
		// Advisory, so a memory that cannot be read reports nothing this pass.
		log.WarnContext(ctx, "module_quiet_addresses_unreadable", "connection", c.Name, "error", err)
	}
	findings = append(findings, gaveUp...)
	findings = append(findings, p.engine.unfiledTools(p.name, c.Module)...)
	return append(findings, p.engine.moduleServerFindings(ctx, c)...), reads, nil
}

// moduleReads is what a sync of the agents of c's shares with the rest of the
// engine.
func (e *Engine) moduleReads(c *connection.Connection) (connection.Reads, error) {
	by, err := e.moduleSender(c)
	return connection.Reads{Connection: c.Name, Sender: by.caller, Asker: by.asker, Read: e.LookupSecret, Records: e.recordsAt}, err
}

// recordsAt is what the fleet's ledger has of the agents' accounts at the connection of
// that name.
func (e *Engine) recordsAt(ctx context.Context, name string) (map[string]seataccess.Record, error) {
	ledger, err := e.seatAccessReads()
	if err != nil {
		return nil, err
	}
	return ledger.Records(ctx, integration.Kind(name))
}

// readsOf is [Engine.moduleReads] of the connection of that name in company, which may be
// a change nobody saved yet.
//
// A CONNECTION THAT CHANGE ALTERS IS READ AS IT WILL BE, by a sender and an asker of its
// own: what another version of the module offers, or another account of the company's,
// says nothing of what this one would. The one that runs keeps what it signed in with, and
// nothing that works once is used up for it ([call.Options.Keeper]).
func (e *Engine) readsOf(name string, company *config.Company) (connection.Reads, error) {
	c, err := connection.Of(company, name)
	if err != nil {
		return connection.Reads{}, err
	}
	if runs, ferr := e.connection(name); ferr == nil && runs.Same(c) {
		return e.moduleReads(runs)
	}
	stored := c.StoredWithin(e.LookupSecret, e.lastSeenAt(name).of)
	out := connection.Reads{Connection: c.Name, Read: e.LookupSecret, Records: e.recordsAt}
	var base connection.Reads
	if c.Base != nil {
		if base, err = e.readsOf(c.Base.Name, company); err != nil {
			return connection.Reads{}, err
		}
	}
	if out.Sender, err = call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, Base: base.Sender,
		SignIn: func(ctx context.Context) (*call.SignIn, error) { return e.signInAt(ctx, c) },
		HTTP:   e.connections.http}); err != nil {
		return connection.Reads{}, err
	}
	if c.Module.Program != nil {
		out.Asker, err = e.ModuleAsker(c, out.Sender, stored)
	}
	return out, err
}

// Teardown takes back the webhook the module's program registered, and then deletes
// what the engine keeps for the connection: what it made, found and renews, and every
// agent's own secret and record, one that has left the company included, which nothing
// names once the connection is gone. The company's own secrets stay, and so does what a
// person set up at the vendor.
func (p *modulePass) Teardown(ctx context.Context, in setup.TeardownInput) (provision.Removed, error) {
	c, err := p.engine.connection(p.name)
	switch {
	case errors.Is(err, connection.ErrNone):
		return provision.Removed{}, nil
	case err != nil:
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	seal, err := p.engine.sealer(in.By)
	if err != nil {
		return provision.Removed{}, err
	}
	// FIRST, while there is something to sign its requests with.
	by, err := p.engine.moduleSender(c)
	if err != nil {
		return provision.Removed{}, err
	}
	if err = c.Unregister(ctx, by.asker, p.engine.LookupSecret, p.engine.ConnectionAddress(p.name, "")); err != nil {
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	names := c.Sealed("")
	held, err := seal.store.List(ctx)
	if err != nil {
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	for _, secret := range held {
		if module.AgentSecret(p.name, secret.Name) {
			names = append(names, secret.Name)
		}
	}
	if err = seal.Forget(ctx, names...); err != nil {
		return provision.Removed{}, err
	}
	if err = p.engine.dropRenewed(ctx, p.name); err != nil {
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	// LAST, once nothing is sealed for them: an agent's record is all that says
	// there was an account to forget.
	ledger, err := p.engine.SeatAccessLedger()
	if err != nil {
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	records, err := ledger.Records(ctx, p.Kind())
	if err != nil {
		return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
	}
	for handle := range records {
		if err := ledger.Drop(ctx, p.Kind(), handle); err != nil {
			return provision.Removed{}, fmt.Errorf("engine: %s teardown: %w", p.name, err)
		}
	}
	return provision.Removed{}, nil
}

// connectionPass is the pass of the connection kind names, where the company
// has one ([setup.Runner.WithConnections]).
func (e *Engine) connectionPass(kind integration.Kind) (setup.Pass, bool) {
	of, ok := e.connectedModules()[string(kind)]
	return &modulePass{engine: e, name: string(kind), module: of}, ok
}

// connectedModules is the installed module of each of the company's
// connections, by the connection's name.
func (e *Engine) connectedModules() map[string]string {
	out := map[string]string{}
	company := e.Company()
	if company == nil {
		return out
	}
	for name := range company.Config.Integrations.Connections {
		of := company.Config.ConnectionOf(name).Installed
		if _, installed := company.Config.Modules[of]; installed {
			out[name] = of
		}
	}
	return out
}

// connectionPasses is every connection the loop looks at: the company's, and
// one a row is still of although the company has it no longer. A row naming no
// module is of a surface only a newer build knows, and is that build's.
func (e *Engine) connectionPasses(recorded []integration.State) []integration.Registration {
	if e.Company() == nil {
		return nil // cannot say, which is not that there are none
	}
	modules := e.connectedModules()
	for _, state := range recorded {
		if _, connected := modules[string(state.Kind)]; !connected && state.Module != "" {
			modules[string(state.Kind)] = state.Module
		}
	}
	out := make([]integration.Registration, 0, len(modules))
	for _, name := range slices.Sorted(maps.Keys(modules)) {
		pass := &modulePass{engine: e, name: name, module: modules[name]}
		out = append(out, integration.Registration{
			Module:       pass.module,
			Ingress:      pass.Ingress(),
			RestsOn:      pass.RestsOn(),
			Reconciler:   &passConverger{pass: pass, engine: e},
			Disconnector: vendorDisconnect{engine: e, kind: pass.Kind(), pass: pass},
		})
	}
	return out
}

// sealer is the writer of what a pass seals as by's.
func (e *Engine) sealer(by iam.Actor) (*refreshingSink, error) {
	if e.cipher == nil || e.backends == nil || e.backends.Fleet == nil {
		return nil, errors.New("engine: this engine holds no company secret " +
			"store to seal a minted credential into; it was not built by engine.New")
	}
	author := secrets.Author{Name: by.Name, Kind: string(by.Kind), OperatorID: by.OperatorID}
	store := fleetsecrets.New(e.backends.Fleet, e.cipher)
	return &refreshingSink{TokenSink: provision.NewSecretStoreSink(store, author), store: store, author: author,
		engine: e, by: by}, nil
}

// Create seals value where nothing is sealed under name, in one step of the
// store's: of two nodes, or two deliveries, that bring one, a single one's
// stands.
func (s *refreshingSink) Create(ctx context.Context, name, value string) (bool, error) {
	made, err := s.store.Create(ctx, name, value, s.author, secrets.SourceProvision, time.Now().UTC(), "")
	s.changed = s.changed || made
	return made, err
}
