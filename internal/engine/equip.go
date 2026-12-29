package engine

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Equipping an epoch: putting this NODE's tools into it.
//
// NewCompany builds an epoch without them so `crewlet validate` needs no
// database; the engine fills the empty registry here with what its own
// backends serve. This runs on EVERY apply, not once at boot: an epoch is
// never mutated, so each new one has a new registry, and equipping only the
// first would silently strip every builtin at the first config change. (The
// shared MCP tools alone are refiled after publication, by the shared
// bridge's supervision: mcpsupervise.go.)

// equip registers the node-backed builtins into an epoch.
//
// A failure fails the APPLY: serving the epoch anyway publishes agents that
// cannot look up a colleague or search the company's knowledge, which reads as
// a model that stopped trying rather than a node missing half its tool surface.
func (e *Engine) equip(ctx context.Context, c *Company) error {
	if c == nil {
		return fmt.Errorf("engine: cannot equip a nil epoch")
	}
	e.tuneBatching(c)
	// THE COMPANY'S OWN NUMBERS, not the builtins' defaults.
	deps := builtin.Deps{
		// THIS NODE'S CHAIN for the chart's `${VAR}` contacts, as notification
		// routing reads them — never the process environment, which an engine
		// handed an environment of its own reads nowhere else.
		Env:       e.LookupSecret,
		Knowledge: knowledgeSearch(e, c),
		GrantHeld: e.grantHeld,
		Events:    e.telemetry(),
	}
	// THE REGISTRY, NOT ITS CONTENT: load_tool_skill is registered whenever
	// a node HAS a registry, empty or not. Published skills change without an
	// apply, and a tool that came and went with the sync would leave the
	// required-skill guard unarmable when the first skill lands.
	if e.skills != nil {
		deps.ToolSkills = e.skills
	}
	// THE AUTHORITY DECISION, over the chart READ PER CALL: a seat's tools
	// are cloned into its lease and an apply does not rebuild the clone, so a
	// decision holding this epoch's chart would refuse a seat its own work
	// after a reorganisation. [ChartAuthorityOf] asks the engine each time.
	deps.Authorize = builtin.Decide(ChartAuthorityOf(e), e.FleetTime())
	// AND WHO EACH TURN ACTS FOR, bound by the gate to every call in a turn
	// somebody woke: each app verb is held to the apps that somebody uses
	// (ADR-0109). Left out, a seat would use every app for anybody.
	deps.Requesters = turnRequesters{engine: e}
	// AND WHICH EMAILS EACH TURN SEES IN ITS AGENT'S PAST, whether the company has email now
	// or not: a session holds what was read while it had (emailpast.go).
	deps.Emails = e.emailPast()
	deps.Work = e.workDeps(c)
	deps.Pages = e.pageDeps(c)
	// AND WITHDRAWING A SEAT'S OWN QUESTION (ADR-0111): resolved as its
	// author through the tracker's writer, and a run's answered through the
	// desk every answer by turn is delivered by.
	deps.Withdraw = e.withdrawDeps()
	// THE ARTIFACTS TOOLS, over the operator catalogue's deps: every data
	// node runs the artifacts domain, so they depend on the node taking
	// uploads, not on the company's native halves.
	deps.Artifacts = ArtifactToolDeps(e)
	// AND THE DATASTORE'S: the artifacts half plus the datastore, the turn
	// guardrail and the presence hub.
	deps.ArtifactData = ArtifactDataToolDeps(e)
	// AND THE RENDER, a seat's alone: the page as a viewer sees it, in the
	// browser Tier A names, its screenshots into the run's own box.
	deps.Render = RenderToolDeps(e)
	// AND THE CODE TOOLS, read after the runtime this apply starts, over the
	// router, so a seat on a node without the code log or the `gitlet` role
	// reaches the repositories through the nodes that hold them. Registered
	// for every seat; the writes are offered only to a seat whose code tier
	// writes ([Company.withheldFrom]).
	deps.Code = CodeToolDeps(e)
	// AND THE HEALTH TOOLS: registered for every seat, offered only to one
	// whose role carries the health grant ([Company.withheldFrom]).
	deps.Health = HealthToolDeps(e)
	// AND THE SSH TOOLS, the same way: registered for every seat, offered
	// only to a seat whose SSH access grants them ([Company.withheldFrom]).
	deps.SSH = SSHToolDeps(e)
	// AND THE ATLAS TOOLS, on the same deps the operator catalogue builds
	// per call: a seat reads the atlas within whoever woke its turn.
	deps.Atlas = AtlasToolDeps(e)
	// AND WHAT AN AGENT RECORDS IN IT, from a call of its own turn: written
	// through the router, counted against the seat's day on the fleet's
	// counter (ADR-0132).
	deps.AtlasRecord = AtlasRecordToolDeps(e)
	deps.Delegated = DelegatedToolDeps(e)
	// AND THE RELEASE REQUESTS' CHANGES ON A CODE HOST, where the company has
	// one: read and merged as the requesting seat's own account there.
	if c.Config.HasCodeHost() {
		deps.CodeHosts = &e.codeHosts
	}
	// AND THE ROOMS: a zero [builtin.ChatDeps] gates every chat tool off,
	// leaving a `chat.backend: chatlet` company's seats woken about messages
	// they have no tool to answer.
	deps.Chat = e.chatDeps(c)
	// AND THE SEAT'S OWN SESSIONS, which its executor lists and reads back,
	// where this epoch keeps them — see [Engine.sessionDeps].
	deps.Sessions = e.sessionDeps(c)
	// AND WHAT WAS WRITTEN TO A RUN SINCE IT BEGAN, off its record.
	deps.SaidSince = func(ctx context.Context, turn string) ([]builtin.Said, error) {
		return e.runSteers.said(ctx, turn, e.leads)
	}
	// AND ITS OWN FOLLOW-UPS, on the company's clock (ADR-0212).
	deps.FollowUps = FollowUpToolDeps(e)
	// AND ITS OWN EMAIL, where this epoch has email on: see [Engine.emailToolDeps].
	deps.Email = e.emailToolDeps(c)
	if _, err := builtin.Register(c.Tools, deps); err != nil {
		return err
	}
	if err := e.fileModuleTools(ctx, c); err != nil {
		return err
	}
	// THE EXECUTOR RUN'S ASK, over the same tracker and knowledge base
	// the builtins check a decision's evidence against, and the run's row
	// through whatever sandbox runtime this node holds when it is called.
	if tool := builtin.NewAskAndWait(builtin.RunAskDeps{
		Desk: runAsks{engine: e}, Work: deps.Work, Pages: deps.Pages.Reader,
	}); tool != nil {
		c.AskTool = tool
	}
	c.FinishTool = builtin.NewFinishRun(runAsks{engine: e})
	// AND ITS HAND-BACK of a message it was given, through the run steers.
	c.HandBackTool = builtin.NewHandBack(runHandBacks{engine: e})
	// AND THE RUNS IN FLIGHT AROUND IT, which it lists, messages and waits
	// for through the same rows (ADR-0176).
	if desk := newRunsDesk(e); desk != nil {
		c.RunsAround = desk
	}
	// AND THE MEETS IT CALLS OR IS CALLED TO (docs/concepts/meets.md).
	if desk := newMeetDesk(e); desk != nil {
		c.Meets = desk
	}
	// AND ITS CALLS THAT NEED APPROVAL, on the same row, their arguments
	// sealed under the fleet keyring.
	if hold := builtin.NewCallHold(runAsks{engine: e}, sandbox.NewCallSeal(e.cipher), heldActs{engine: e},
		delegatedRules{engine: e}, e.FleetTime).OnIncarnation(e.incarnation); hold != nil {
		c.HoldTool = hold
	}
	// THE EXECUTOR RUN'S CHECKOUT, where the code tools serve on this
	// epoch: it resolves through the same seams they read through, and
	// grants on the run's row through whatever sandbox runtime this node
	// holds when it is called.
	if deps.Code.Code != nil {
		if tool := builtin.NewCodeCheckout(runCheckouts{engine: e}); tool != nil {
			c.CheckoutTool = tool
		}
	}
	// AND ITS TRUST IN A REPOSITORY'S OWN HARNESS CONFIG, kept in the
	// coordination store whatever hosts the repository, so not gated on the
	// code tools: a remote's config is trusted by its URL.
	if tool := builtin.NewTrustRepositoryConfig(runTrusts{engine: e}); tool != nil {
		c.TrustTool = tool
	}
	// AND ITS WAIT FOR A PERSON TO HAND ITS BROWSER BACK, on the job's control
	// in this node's bridge when it is called; a browser seat's run's alone
	// ([Company.RunnerFor]).
	if tool := builtin.NewWaitForBrowser(runBrowserWaits{engine: e}); tool != nil {
		c.BrowserWaitTool = tool
	}
	// THE SHARED MCP SERVERS, straight after the builtins, since every
	// seat's surface is cloned from this one. Per-role children belong to a
	// seat's lease and this node holds only some seats, so they are
	// reconciled seat by seat once this epoch is current (seatservers.go). A
	// server that will not start costs its own tools, not the apply: one
	// missing vendor binary must not take a working company down.
	e.startSharedServers(ctx, c)
	// The operator's ${var} map is CONFIG, refreshed per epoch, unlike the
	// skills, which outlive one: a removed variable surfaces here, not on the
	// skill's next edit. The trigger audit reads the current epoch, so it
	// runs once this one is ([Engine.installEpoch]).
	e.refreshSkillVariables(c)
	return nil
}

// sessionDeps is the session tools' deps for the epoch c: the executor log's
// reads through the estate router (a node without `data` reads through one
// that holds them), the store a sealed session opens from, and the switch as
// the revision this node runs states it at each call
// ([Engine.keepsSessionsNow]). None, omitting both tools:
//
//   - where c keeps no session (`turn_engine.conversation_session.enabled:
//     false`), which an operator turns off over a leak expecting every
//     model's reads to stop; each call asks the switch again, so a launch
//     running when a revision turns it off is refused at its next call;
//   - with no router, or no object store;
//   - when the keyring cannot open a sealed stream, which is logged.
func (e *Engine) sessionDeps(c *Company) builtin.SessionDeps {
	if !keepsSessions(c) || e.router == nil {
		return builtin.SessionDeps{}
	}
	store, err := e.ExecutorSessions()
	switch {
	case err != nil:
		log.Warn("executor_session_tools_off", "error", err.Error(), "detail", "this node's keyring "+
			"cannot open a session's sealed stream, so no seat it holds is offered its sessions; the "+
			"keyring's own error names what to fix")
		return builtin.SessionDeps{}
	case store == nil:
		return builtin.SessionDeps{}
	}
	return builtin.SessionDeps{Rows: e.router.ExecutorReads(), Objects: store, Keeps: e.keepsSessionsNow}
}

// keepsSessionsNow reports whether the revision this node runs now keeps
// executor sessions: the company of its current epoch, which the next apply
// replaces, read with no round trip — what a session tool's call asks, so the
// switch reaches a launch that pinned an earlier revision.
func (e *Engine) keepsSessionsNow() bool { return keepsSessions(e.Company()) }

// telemetry is where a builtin's own lifecycle events go, or nil.
//
// Nil on a node with no queue — `crewlet validate` builds a registry to check
// a config and publishes nothing — which the builtins read as "do not publish"
// rather than as a reason to fail a tool call.
func (e *Engine) telemetry() builtin.Telemetry {
	if e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	return e.backends.Queue
}

// tuneBatching writes the company's inbox coalescing knobs into the value
// every seat attachment on this node already holds.
//
// IN PLACE rather than rebuilt: [queue.BatchOptions] guards its own fields so
// an apply lands on the next batch with no re-subscription. A fresh value
// would leave every seat claimed before the apply on the old window for as
// long as it held its seat.
func (e *Engine) tuneBatching(c *Company) {
	if e.batch == nil || c == nil || c.Config == nil {
		return
	}
	e.batch.Set(c.Config.NotificationCoalesceWindowSeconds,
		c.Config.NotificationCoalesceMaxBatch)
}

// knowledgeSearch wires search_knowledge, or nil where the company has no
// knowledge base at all.
//
// The GATE reads the company's config; the SEARCHER is resolved per call.
// This runs before an apply reconciles the knowledge base
// ([Engine.reconcileConfluence]), so a searcher captured here is the PREVIOUS
// epoch's — old lead map, pre-rotation credential — and a stale-credential
// search returns an empty result exactly like a real one.
func knowledgeSearch(e *Engine, c *Company) builtin.KnowledgeSearcher {
	if c.Config.KnowledgeBackendFor() == config.KnowledgeNone {
		// A NIL INTERFACE, not a live adapter over a nil searcher: a seat is
		// never offered a search its company cannot serve. Gated on THE
		// BACKEND, not an `integrations.confluence` block, which a company
		// on Doclet does not have.
		return nil
	}
	return liveKnowledge{engine: e}
}

// liveKnowledge resolves the node's current knowledge searcher per call.
type liveKnowledge struct{ engine *Engine }

// CanSearch answers false while nothing is wired, which the tool reports to
// the model: a configured backend that failed to start is a state the seat
// can act on.
func (k liveKnowledge) CanSearch(seat *org.Role, o *org.Organization) bool {
	s := k.engine.Knowledge()
	return s != nil && s.CanSearch(seat, o)
}

func (k liveKnowledge) Search(ctx context.Context, q knowledge.Query) knowledge.Result {
	s := k.engine.Knowledge()
	if s == nil {
		return knowledge.Result{}
	}
	return s.Search(ctx, q)
}
