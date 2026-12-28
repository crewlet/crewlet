package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlassian"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/slack"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The inbound edge, wired.
//
// The party registry is derived from one org, so an apply builds a new one
// and every reader reaches it through a function rather than holding it. The
// transports hold live sockets and resolved third-party identities, so they
// are reconciled rather than rebuilt: rebuilding would drop every connection
// whenever an unrelated field changed.

// notifications is this node's inbound machinery.
type notifications struct {
	mu       sync.Mutex
	registry *notify.Registry

	// registryFor is the company [notifications.registry] was built from.
	//
	// IT IS THE RACE'S ONLY WITNESS: a seat identity resolved from one revision
	// is written into the live registry both by [Engine.refreshParties] and by
	// the reconcile loop's identity retry (routing.go), and nothing orders the
	// two. A retry begun before an apply would register the previous revision's
	// account over the new one, routing a rotated credential to nobody with no
	// error. An apply publishes the *Company and *Registry together under mu, so
	// comparing the pointer is exact. [Engine.installEpoch] runs the same test
	// the other way, which keeps [Engine.Registry] non-nil for every reader that
	// found a company through [Engine.Company].
	registryFor *Company

	// rebuilding serialises every whole rebuild of the registry, and every write
	// into a live one, against each other (directory.go). The registry has two
	// rebuild triggers, a published company and a moved directory, and the
	// second rebuilds for the same company, which registryFor cannot tell apart:
	// interleaved, the last to finish wins, possibly the one that read the
	// directory first. Its own mutex because a rebuild reads the store and mu is
	// on the inbound hot path. Always taken BEFORE mu, never while holding it.
	rebuilding sync.Mutex

	// directory is the identity directory the registry reads: on a data node
	// this node's own rows, or another's while its copy is out of service
	// ([seatDirectory]); on a node without `data` a data
	// node's rows through the estate router ([routedIdentity],
	// [Engine.startRoutedDirectory]), with the chart and this node's Tier A
	// tokens applied on the asking side; nil only under `crewlet validate` and
	// in tests. Set once, at boot, under mu.
	directory notify.Directory

	// directoryAt is the identity applier's committed position and readAt its
	// value at the last reading, so the periodic net can tell "nothing applied
	// since" from "rows moved with no committed hook" (an adoption). NIL ON A
	// NODE WITHOUT `data`, which runs no applier, and ZERO WHILE ANOTHER NODE'S
	// ROWS ARE READ ([PeopleRows.ownAt]), so the net reads every tick there. directoryFailed makes the net retry a failed reading whatever the
	// position. All three are guarded by [notifications.rebuilding].
	directoryAt     func() statelog.Position
	readAt          statelog.Position
	directoryFailed bool

	// accounts is who each agent is at the apps the company connected, nil
	// until the ledger was read ([Engine.watchModuleAccounts]). Guarded by
	// [notifications.rebuilding].
	accounts notify.Accounts

	admits notify.Admitter

	service *notify.Service

	// modules are the connections whose deliveries this node routes, by name
	// ([Engine.reconcileModules]).
	modules map[string]bool

	// slack is the vendor chat surface.
	slack *slack.Transport

	// chatStatus is the working-indicator driver of a chat that no transport
	// carries, and chatStatusOf what it was built of: the engine's own, over
	// the attached live hub ([Engine.SetChatLive]), or connectedChat, the
	// connection that the company talks with people on. Each is nil where the
	// company is on another chat. See [Engine.applyChatStatus].
	chatStatus    *notify.StatusDriver
	chatStatusOf  chatStatusOf
	connectedChat *connection.Chat

	// confluence is the knowledge base's parser, searcher and skills-space
	// reader. No lifecycle: it is inbound-only, so an unreachable instance
	// degrades a turn's enrichment without taking a surface down.
	confluence confluenceParts

	// jira remembers which account each seat credential authenticates as,
	// outside mu and outliving an epoch, as gitlab's does below.
	jira jiraIdentities

	// gitlab remembers which account each seat credential authenticates as.
	// Outside mu (it has its own lock), and it OUTLIVES an epoch: identity is a
	// function of the credential, so an unrelated revision must not re-spend a
	// request per seat to re-learn it.
	gitlab gitlabIdentities

	// github is the hosted code host's, on identical terms; a company may run
	// both code hosts.
	github githubIdentities
}

// Registry is the live party registry.
//
// NEVER NIL WHILE AN EPOCH IS CURRENT, structurally: [Engine.installEpoch],
// the one function that makes a company current, indexes it first. A reader
// that found a company through [Engine.Company] always finds a registry, so a
// check here would suggest a window that does not exist.
func (e *Engine) Registry() *notify.Registry {
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	return e.notify.registry
}

// registryOf is the live registry, but only if it was built from c
// ([notifications.registryFor]). A caller that resolved against a company an
// apply has since replaced gets nil and writes nothing.
//
// NIL IS NOT A FAILURE, hence one value rather than a three-valued shape: the
// work was superseded, and the apply that replaced it has already registered
// its own revision's identities.
func (e *Engine) registryOf(c *Company) *notify.Registry {
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	if c == nil || e.notify.registryFor != c {
		return nil
	}
	return e.notify.registry
}

// RoutedSources lists the integrations whose deliveries can actually wake a
// seat on this node, sorted.
//
// NOT the configured ones: a webhook route verifies and stores deliveries as
// soon as its block is present, but reaching an agent needs a parser, and
// several apps have the first without the second. Without this they render
// on every operator surface exactly like one that works.
//
// Nil when notifications have not started ("cannot say"), distinct from an
// empty slice ("nothing routes").
func (e *Engine) RoutedSources() []string {
	e.notify.mu.Lock()
	svc := e.notify.service
	e.notify.mu.Unlock()
	if svc == nil {
		return nil
	}
	return svc.Sources()
}

// Status is the working-indicator driver set for chat-triggered turns.
//
// A SET because a driver refuses a trigger whose transport is not its own:
// the set hands each turn to the driver of the surface that triggered it, a
// vendor's or the engine's own chat's, whichever the company runs.
//
// NEVER NIL: with no chat backend it is an empty set whose Begin reports no
// session and whose nil session's methods are no-ops, so a turn never asks
// about this node's wiring.
func (e *Engine) Status() *notify.Statuses {
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	var drivers []*notify.StatusDriver
	if e.notify.slack != nil {
		drivers = append(drivers, e.notify.slack.Status())
	}
	if e.notify.chatStatus != nil {
		drivers = append(drivers, e.notify.chatStatus)
	}
	return notify.NewStatuses(drivers...)
}

// chatStatusOf is what a working-indicator driver is built of. The zero value
// is none.
type chatStatusOf struct {
	// hub is the engine's own chat's, and app what a connected one shows: the
	// connection, and the version of its module.
	hub *ChatLive
	app struct {
		connection string
		module     *module.Definition
	}

	mode    notify.StatusMode
	phrases config.StatusPhrases
}

// same reports whether the driver built of one is the other's too. The words
// alone by what they hold: a hub is itself, not its state.
func (o chatStatusOf) same(as chatStatusOf) bool {
	return o.hub == as.hub && o.app == as.app && o.mode == as.mode && reflect.DeepEqual(o.phrases, as.phrases)
}

// statusPhrases is what the company has its working indicator say, by the phase
// the turn engine reports. Config names the phases as fields, so a misspelt one
// is refused where a map would silently ignore it.
func statusPhrases(p config.StatusPhrases) notify.Phrases {
	return notify.NewPhrases(map[string][]string{
		"execute":           p.Execute,
		"review":            p.Review,
		notify.DefaultPhase: p.Default,
	})
}

// applyChatStatus brings the working indicator of a chat that no transport
// carries in line with c, as `chat.typing_status` and `chat.status_phrases`
// have it: a driver over the attached hub wherever the company runs Chatlet —
// on every node, not only data nodes, since a node holding no data runs
// Chatlet seats too (remote.go) — or over the connection it is on.
//
// Called at boot from [Engine.startNotifications], on every apply, and when a
// hub is attached ([New] starts notifications before one can be). Replacing
// a driver takes its running turns' indicators down, so it is rebuilt only
// when one of what it is built of changed ([chatStatusOf]).
func (e *Engine) applyChatStatus(ctx context.Context, c *Company) {
	var (
		want   chatStatusOf
		poster notify.StatusPoster
	)
	chat := e.chatConnection(ctx, c)
	e.notify.mu.Lock()
	// Read under the lock, so of an apply and an attachment racing, the last
	// to take it decides and sees the latest hub.
	hub := e.chatLive.Load()
	switch {
	case chat != nil && chat.Shows():
		poster, want.app.connection, want.app.module = chat, chat.Of().Name, chat.Of().Module
	case hub != nil && *hub != nil && c != nil && c.Config != nil && c.Config.ChatBackendFor() == config.ChatChatlet:
		poster, want.hub = *hub, hub
	}
	if poster != nil {
		want.mode, want.phrases = notify.StatusMode(c.Config.Chat.Status()), c.Config.Chat.StatusPhrases
	}
	e.notify.connectedChat = chat
	old := e.notify.chatStatus
	if want.same(e.notify.chatStatusOf) {
		e.notify.mu.Unlock()
		return
	}
	var next *notify.StatusDriver
	if poster != nil {
		next = notify.NewStatusDriver(notify.StatusOptions{
			Poster: poster, Mode: want.mode, Phrases: statusPhrases(want.phrases),
		})
	}
	e.notify.chatStatus, e.notify.chatStatusOf = next, want
	e.notify.mu.Unlock()
	// Outside the lock: a stop is a request per live session, and
	// [Engine.Status] takes this lock on every turn's raise.
	if old != nil {
		old.Stop(ctx)
	}
}

// chatConnection is the connection that c talks with people on, and nil where c does so
// elsewhere, or this node cannot reach the app.
func (e *Engine) chatConnection(ctx context.Context, c *Company) *connection.Chat {
	if c == nil || c.Config == nil {
		return nil
	}
	on, _ := c.Config.VendorChat()
	for _, conn := range connectionsTo(c.Config, func(d *module.Definition) bool { return d.Jobs.Chat != nil }) {
		if conn.Name != on.Name {
			continue
		}
		by, err := e.moduleSender(conn)
		if err != nil {
			log.ErrorContext(ctx, "module_chat_unwired", "connection", conn.Name, "error", err,
				"detail", "the company is running, and nothing there shows that an agent works")
			return nil
		}
		return connection.NewChat(conn, connection.ChatOptions{Sender: by.caller, Asker: by.asker, Agents: e.agentsOn(conn.Name)})
	}
	return nil
}

// ChatThreads is the read half of every chat surface this node runs, as one.
//
// A set and never nil, on [Engine.Status]'s argument: a turn is read from the
// surface that woke it, and with none (a maintenance-mode node, or an
// instance unreachable at boot) the empty set reports "nothing could be read".
//
// The engine's own chat has no transport, so its reader reads through the
// estate's router as the woken seat ([Engine.chatletThreads]), giving a node
// that holds no data the same thread as a data node. It is the only thread
// context a Chatlet wake gets: the record carries none ([chatlet.ThreadReader]).
func (e *Engine) ChatThreads() *notify.ThreadReaders {
	chatletReader := e.chatletThreads()
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	var readers []notify.ThreadReader
	if e.notify.slack != nil {
		readers = append(readers, e.notify.slack)
	}
	if chatletReader != nil {
		readers = append(readers, chatletReader)
	}
	if chat := e.notify.connectedChat; chat != nil && chat.Reads() {
		readers = append(readers, chat)
	}
	return notify.NewThreadReaders(readers...)
}

// chatletThreads is the engine's own chat's thread reader, or nil where this
// company's chat is not the engine's own here — [OperatorChat]'s rule: it is
// a read, so a maintenance-mode data node, which hands its seats no chat
// writer, still gets one.
//
// OVER THE TURN-START READ ([estate.TurnThreads]), never the [estate.Chat]
// facade: only the turn's read hands over whom each message was written for,
// which a turn works its waiting messages by and no reader of a room may see.
// This is the one place the engine builds that facade.
func (e *Engine) chatletThreads() notify.ThreadReader {
	if _, ok := OperatorChat(e); !ok {
		return nil
	}
	return chatlet.NewThreadReader(e.router.TurnThreads(), e.liveParties)
}

// liveParties is the party registry current when a read renders, as
// [notify.Parties] — nil rather than a typed nil, so a reader checking for
// none gets the answer it asked for.
func (e *Engine) liveParties() notify.Parties {
	if reg := e.Registry(); reg != nil {
		return reg
	}
	return nil
}

// refreshParties rebuilds the registry for a newly applied epoch.
//
// On EVERY apply, because an epoch is published rather than mutated: indexing
// only the first company would leave a seat added later unreachable with
// nothing failing. Third-party identities a transport resolved against a live
// server are re-registered, since they are facts about the server, not the
// config.
//
// Every rebuild also takes a fresh reading of the identity directory, since
// whether a human seat's contacts register depends on whether its holder may
// still be reached; the other trigger, a suspension, lives in directory.go.
func (e *Engine) refreshParties(ctx context.Context, c *Company) {
	e.notify.rebuilding.Lock()
	defer e.notify.rebuilding.Unlock()
	e.rebuildPartiesLocked(c, e.readStandingLocked(ctx))
}

// firstPartySources are the notification sources this engine hosts itself
// (tracker, knowledge base, chat, Gitlet, artifacts), whose senders ARE seat
// handles, declared to every party registry ([partyRegistry]).
//
// EVERY ONE, whether or not the company runs it natively: a source kept on a
// vendor publishes no wake under this name, so declaring it costs nothing,
// and following the company's backends would be a second reading of the
// revision that can disagree with [Engine.nativeParsers]. A native source
// missing here reads every sender as an outside party, so a person's comment
// wakes a seat that will not act for them; a test holds every native
// parser's source to this list. AN EMAIL'S IS NONE OF THEM: its senders are
// addresses out in the world, and a colleague's names their seat as its writer.
var firstPartySources = []string{worklet.Source, doclet.Source, chatlet.Source, gitlet.Source,
	artifactsdomain.Source}

// partyRegistry is the ONE construction of a party registry on this node: the
// org's seats, with the engine's own surfaces declared as the namespaces whose
// ids are handles ([firstPartySources]).
func partyRegistry(o *org.Organization, lookup org.EnvLookup) *notify.Registry {
	return notify.NewRegistry(o, lookup, firstPartySources...)
}

// rebuildPartiesLocked builds a WHOLE registry for c under one directory
// reading and swaps it in. The caller holds [notifications.rebuilding].
//
// Never a diff: a patch to a fresh registry drops every identity it did not
// touch, and a patch to the live one mutates a value a running turn may be
// reading.
func (e *Engine) rebuildPartiesLocked(c *Company, standing notify.Standing) {
	// ONE SNAPSHOT for both halves: a seat's address and its contact ids may
	// both be `${VAR}` references, and two reads could straddle a refresh.
	lookup := e.resolver().LookupOK
	reg := partyRegistry(c.Org, lookup)
	rec := reg.ReconcileHumanContacts(c.Org, lookup, standing)

	// The code hosts' seat identities are config-derived, so they are rebuilt
	// here, before the publish, leaving no window where a webhook resolves to
	// nobody.
	if gl := c.Config.Integrations.GitLab; gl != nil && gl.Enabled {
		e.notify.gitlab.register(reg, c, e.resolver())
	}
	if gh := c.Config.Integrations.GitHub; gh != nil && gh.Enabled {
		e.notify.github.register(reg, c, e.resolver())
	}
	// The tracker's too: a Jira account id is what a webhook names a seat by,
	// derived from the seat's own credential.
	if j := c.Config.Integrations.Jira; j != nil {
		e.notify.jira.register(reg, c, e.resolver())
	}

	e.notify.mu.Lock()
	hosted := e.notify.slack
	e.notify.mu.Unlock()

	// The chat identities are CARRIED ACROSS, not rebuilt: they are facts about
	// a live server the transport resolved at connect, and losing them would
	// annotate every agent's own message as a stranger's. BEFORE THE SWAP, so the
	// published registry never answers an agent's bot as a stranger; a seat
	// connecting meanwhile registers into the registry about to be published.
	if hosted != nil {
		hosted.Reregister(reg)
	}
	// And who each agent is at the apps the company connected, for the same
	// reason: a fact of the ledger, not of this revision.
	if e.notify.accounts != nil {
		reg.SetAccounts(e.notify.accounts)
	}

	e.notify.mu.Lock()
	e.notify.registry, e.notify.registryFor = reg, c
	e.notify.mu.Unlock()
	log.Info("parties_indexed", "company", c.Config.Name, "parties", reg.Len(),
		"human_contacts", rec.Registered, "unresolved", rec.Unresolved,
		"withheld_seats", len(reg.Withheld()), "directory", standing.Consulted(),
		"conflicts", len(rec.Conflicts))
}

// ensureInboundMailbox makes the inbound edge's mailbox, the router's fleet
// group on [topics.NotificationsInbound], before anything on this node
// publishes onto it.
//
// The stream keeps only what a consumer covers: a delivery published before
// the group's durable exists is discarded yet reported as sent. The router's
// attachment ([notify.Service.Start]) starts last on the edge, after the
// change feeds, so each path that starts a publisher makes the mailbox first: boot, [Engine.startNativeFor] and
// [Engine.startNotifications]. An error is the caller's to refuse on: a node
// that cannot hold its inbound mail routes nothing while looking healthy.
func (e *Engine) ensureInboundMailbox(ctx context.Context) error {
	if _, err := e.backends.Queue.EnsureSubscription(ctx,
		topics.NotificationsInbound, notify.InboundGroup); err != nil {
		return fmt.Errorf("ensure the inbound edge's mailbox: %w", err)
	}
	return nil
}

// startNotifications brings up the inbound edge for the applied company. It
// runs after the node: the service subscribes to a fleet-wide group and a
// transport publishes onto this node's queue. The party registry was built
// when the company was published ([Engine.Registry]).
//
// A node with no company starts nothing: the group is fleet-wide, so a
// service with no parsers would take peers' deliveries and acknowledge each
// as unparsed. Its first company starts it through [Engine.startInbound].
func (e *Engine) startNotifications(ctx context.Context, c *Company) error {
	if c == nil {
		return nil
	}
	// THE MAILBOX FIRST, as on every path that can start a publisher
	// ([Engine.ensureInboundMailbox]).
	if err := e.ensureInboundMailbox(ctx); err != nil {
		return fmt.Errorf("engine: %w", err)
	}

	var (
		parsers []notify.Parser
		prompts []notify.Prompt
	)
	if c.Config.Integrations.Slack != nil {
		transport, err := e.startSlack(ctx, c)
		if err != nil {
			// The company runs WITHOUT that surface rather than not at all: a
			// revoked token or an uninstalled app is an ordinary state, and
			// refusing would take every seat's scheduled and tracker work down too.
			log.ErrorContext(ctx, "slack_unavailable", "error", err.Error(),
				"detail", "the company is running without its hosted chat surface")
		}
		if transport != nil {
			parsers = append(parsers, transport.Parser())
			prompts = append(prompts, transport.Prompt())
		}
	}
	if gl := c.Config.Integrations.GitLab; gl != nil && gl.Enabled {
		parser, err := e.startGitLab(ctx, c, gl)
		if err != nil {
			// Same posture: the company runs without its code host.
			log.ErrorContext(ctx, "gitlab_unavailable", "error", err.Error(),
				"detail", "the company is running without its code host")
		}
		if parser != nil {
			parsers = append(parsers, parser)
			prompts = append(prompts, gitlabPrompt())
		}
	}
	if gh := c.Config.Integrations.GitHub; gh != nil && gh.Enabled {
		parser, err := e.startGitHub(ctx, c, gh)
		if err != nil {
			// Same posture: the company runs without its hosted code host.
			log.ErrorContext(ctx, "github_unavailable", "error", err.Error(),
				"detail", "the company is running without its hosted code host")
		}
		if parser != nil {
			parsers = append(parsers, parser)
			prompts = append(prompts, githubPrompt())
		}
	}
	if j := c.Config.Integrations.Jira; j != nil {
		parser, err := e.startJira(ctx, c, j)
		if err != nil {
			// Same posture: the company runs without its Atlassian tracker.
			log.ErrorContext(ctx, "jira_unavailable", "error", err.Error(),
				"detail", "the company is running without its Atlassian tracker")
		}
		if parser != nil {
			parsers = append(parsers, parser)
			prompts = append(prompts, jiraPrompt())
		}
	}
	if cf := c.Config.Integrations.Confluence; cf != nil {
		parts, err := e.startConfluence(c, cf)
		if err != nil {
			// Same posture: the company runs without its knowledge base.
			log.ErrorContext(ctx, "confluence_unavailable", "error", err.Error(),
				"detail", "the company is running without its knowledge base, "+
					"so no seat can search it")
		}
		if parts.parser != nil {
			e.notify.mu.Lock()
			e.notify.confluence = parts
			e.notify.mu.Unlock()
			parsers = append(parsers, parts.parser)
			prompts = append(prompts, confluencePrompt())
		}
	}

	e.wireModuleCode(ctx, c)
	moduleParsers, modulePrompts := e.moduleParsers(ctx, c)
	parsers, prompts = append(parsers, moduleParsers...), append(prompts, modulePrompts...)
	e.routeModules(moduleParsers)

	// And the working indicator of a chat that no transport carries
	// ([Engine.applyChatStatus]).
	e.applyChatStatus(ctx, c)

	// The native backends' edge last, so a vendor parser stays first. The order
	// is cosmetic (each answers its own source) but stable, so two boots of one
	// config log the same thing.
	nativeParsers, nativePrompts := e.nativeParsers(c)
	parsers = append(parsers, nativeParsers...)
	prompts = append(prompts, nativePrompts...)

	// THROUGH THE ONE DOOR every fleet-wide group passes ([Engine.joins]).
	if !e.joins(ctx, notify.InboundGroup) {
		return nil
	}
	svc, err := e.inboundService(c, parsers, prompts)
	if err != nil {
		return fmt.Errorf("engine: notifications: %w", err)
	}
	if err := svc.Start(ctx); err != nil {
		return fmt.Errorf("engine: notifications: %w", err)
	}

	e.notify.mu.Lock()
	e.notify.service = svc
	e.notify.mu.Unlock()
	return nil
}

// inboundService is the notification service this node routes c's inbound
// deliveries with, through parsers and prompts: everything [Engine.startNotifications]
// starts but the start.
func (e *Engine) inboundService(c *Company, parsers []notify.Parser,
	prompts []notify.Prompt) (*notify.Service, error) {

	// The replay's drops go through the ledger the alarm reads, so a copy the
	// replay delivered is never counted as a lost wake (feeddeadletters.go).
	// Nil leaves the service on its queue's own verbs.
	var letters notify.DeadLetters
	if e.deadLetterLedger != nil {
		letters = e.deadLetterLedger
	}
	return notify.New(notify.Options{
		// The node's wake queue, so a delivery to a seat whose mailbox is not
		// complete is NAKed and redelivered, not discarded ([Engine.wakes]).
		Queue:     e.wakes(),
		Registry:  e.Registry,
		Prompts:   notify.NewPrompts(prompts...),
		Parsers:   parsers,
		Valve:     e.notifyValve(),
		RateLimit: e.notificationRateLimit(c),
		// The config posture: a shedding node PARKS inbound deliveries rather
		// than routing against a company it is unsure of. Nil admits everything
		// (a single node, or no control plane yet).
		Admits: e.admits,
		// AND A LINKED CHANGE'S SETTLE, which no wake carries (ADR-0121).
		Observe: e.observeInbound,
		// Every source this build's producers write, run here or not, so a
		// first-party delivery from any other (a newer build's) passes to a peer.
		FirstParty:  declaredInboundSources(),
		Behind:      e.behindSettings,
		DeadLetters: letters,
	})
}

// notificationRateLimit is the per-seat notification cap the inbound edge
// started for c enforces, read live off the epoch so an apply takes effect on
// the next notification. c answers until an epoch is current: a node's first
// company starts the edge before publishing its epoch ([Engine.startInbound]),
// and a peer's delivery can arrive in between.
func (e *Engine) notificationRateLimit(c *Company) func() int {
	return func() int {
		if live := e.Company(); live != nil {
			return live.Config.NotificationRateLimit
		}
		return c.Config.NotificationRateLimit
	}
}

// inboundStarted reports whether this node's inbound edge is running.
func (e *Engine) inboundStarted() bool {
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	return e.notify.service != nil
}

// startInbound starts the inbound edge for the first company a node that
// booted with none is handed, through the function boot runs, so the edge
// does not depend on whether the node met the company at boot or at its first
// apply (the reconcilers only rebuild a surface on a running service).
//
// Called at the integrations stage, before the epoch is published, so a
// failed start can refuse the apply; what it brought up is taken down, since
// a leftover chat transport would hold every seat's socket beside the retry's.
//
// Nothing on a node in a maintenance mode: the edge is a fleet-wide consumer
// routing onto seats' mailboxes, and such a node publishes nothing.
func (e *Engine) startInbound(ctx context.Context, c *Company) error {
	if !e.mode.Publishes() {
		return nil
	}
	if err := e.startNotifications(ctx, c); err != nil {
		e.stopNotifications(ctx)
		return fmt.Errorf("start the inbound edge: %w", err)
	}
	log.InfoContext(ctx, "inbound_started", "company", c.Config.Name,
		"sources", e.RoutedSources())
	return nil
}

// RouteInbound adds a third-party app to this node's inbound edge after boot:
// the seam a custom or late transport joins through. Refused rather than
// queued when the service is not running, since a caller told it was routed
// when nothing will reach it is worse off than one told it failed.
func (e *Engine) RouteInbound(_ context.Context, parsers []notify.Parser, prompts []notify.Prompt) error {
	e.notify.mu.Lock()
	svc := e.notify.service
	e.notify.mu.Unlock()
	if svc == nil {
		return fmt.Errorf("engine: no inbound service is running")
	}
	bySource := make(map[string]notify.Prompt, len(prompts))
	for _, p := range prompts {
		if p != nil {
			bySource[p.Source()] = p
		}
	}
	for _, parser := range parsers {
		if parser == nil {
			continue
		}
		if err := svc.Register(parser, bySource[parser.Source()]); err != nil {
			return fmt.Errorf("engine: %w", err)
		}
	}
	log.Info("inbound_sources_routed", "sources", svc.Sources())
	return nil
}

// WebhookSecrets is the verification material the inbound edge checks a
// delivery against, resolved through this node's own chain. Resolving it
// here, not at the call site, keeps the security property in the engine:
// passing the config through unresolved verifies against the literal
// "${GITLAB_SIGNING_SECRET}".
//
// Built once per published company, keyed on its identity as [Engine.indexes]
// is: it walks every seat and resolves each `${VAR}`, on every webhook's path,
// and depends only on the company and the resolver snapshot, which move only
// on a publish (a rotation re-activates). Lazy, so a node serving no webhooks
// never builds it; the returned map is shared, for readers only.
func (e *Engine) WebhookSecrets() webhooks.Secrets {
	company := e.Company()
	if company == nil {
		return webhooks.Secrets{}
	}
	e.hooks.mu.Lock()
	defer e.hooks.mu.Unlock()
	if e.hooks.built == company {
		return e.hooks.material
	}
	e.hooks.material = webhooks.SecretsOf(company.Config, company.Org, e.Resolve)
	e.hooks.built = company
	return e.hooks.material
}

// VerifiableSources lists the integrations whose RESOLVED material can
// actually verify an inbound delivery on this node, sorted: the companion to
// [Engine.RoutedSources], which answers whether a verified delivery would
// reach a seat. Nil when there is no company yet ("cannot say").
func (e *Engine) VerifiableSources() []string {
	company := e.Company()
	if company == nil {
		return nil
	}
	// NEVER NIL from here: collapsing a real empty answer into it would report
	// the most alarming state as unknown.
	sources := append([]string{}, e.WebhookSecrets().Verifiable()...)
	sources = append(sources, e.verifiableConnections(company)...)
	slices.Sort(sources)
	return sources
}

// IngressHolds names, by surface, why a route refuses every delivery of a
// kind although its material resolved ([webhooks.Secrets.IngressHolds]). Nil
// when there is no company yet ("cannot say").
func (e *Engine) IngressHolds() map[string]string {
	if e.Company() == nil {
		return nil
	}
	return e.WebhookSecrets().IngressHolds()
}

// AtlassianCloudIDs is the process's one reader of a url-named Cloud site's
// cloud id, for the Forge route and setup to share with the engine.
func (e *Engine) AtlassianCloudIDs() *atlassian.CloudIDs { return e.cloudIDs }

// followStore is the durable thread-follow state, or nil with no
// coordination store.
//
// THE FLEET'S, not this node's: the notification group is a competing
// consumer, so the next reply in a thread may land on any node, which must
// see the follow (ADR-0003). Nil turns thread routing OFF rather than holding
// follows in memory, which a restart would silently lose.
func (e *Engine) followStore() notify.FollowStore {
	if e.backends.Fleet == nil {
		return nil
	}
	return e.backends.Fleet
}

// notifyValve is the shared per-seat notification cap, or nil with no
// coordination store.
//
// The counter must be FLEET-WIDE: the loop it catches bounces between nodes,
// so no one process sees enough to trip, and a per-process valve lets N nodes
// emit N times the configured cap. Nil leaves the valve off rather than
// report a limit nobody enforces.
func (e *Engine) notifyValve() notify.Valve {
	if e.backends.Fleet == nil {
		return nil
	}
	return &notifyValve{counter: e.backends.Fleet}
}

// notifyValve adapts the fleet counter to the notification seam.
type notifyValve struct{ counter coord.Counter }

func (v *notifyValve) Allow(ctx context.Context, bucket string, limit int, now time.Time) (bool, error) {
	return v.counter.Allow(ctx, bucket, limit, coord.RateWindow, now)
}

// Reopens implements [notify.Valve]: the end of the fixed window containing
// now, which the counter truncates from the zero time ([coord.Counter]).
func (v *notifyValve) Reopens(now time.Time) time.Time {
	return now.Truncate(coord.RateWindow).Add(coord.RateWindow)
}

// admits reports whether this node may take inbound work, deferring to the
// caller-supplied posture. Nil admits everything.
func (e *Engine) admits() bool {
	e.notify.mu.Lock()
	gate := e.notify.admits
	e.notify.mu.Unlock()
	return gate == nil || gate()
}

// resumeInbound restarts the inbound consumer once the posture admits work
// again.
//
// A deferral returns the delivery to the broker AND quiesces the attachment.
// A seat's mailbox is resumed by its own lease admission
// (seat.Host.admissionProven); the ingress topic has no lease, so without this
// a node that shed one webhook would read nothing for the life of the process.
// A CONVERGENCE, not an edge: the refusal runs on the delivery path and the
// posture on the reconcile loop, so an edge could fire before the last
// in-flight delivery quiesces. Unquiesce on an unquiesced attachment reports
// false and does nothing, so an idle tick costs one local call.
func (e *Engine) resumeInbound(ctx context.Context) {
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	resumed, err := e.backends.Queue.Unquiesce(ctx,
		topics.NotificationsInbound, notify.InboundGroup)
	switch {
	case err != nil && !errors.Is(err, queue.ErrNotLive):
		// Not retried here: the next tick asks again.
		log.WarnContext(ctx, "inbound_resume_failed", "error", err)
	case resumed:
		log.InfoContext(ctx, "inbound_resumed",
			"detail", "the config posture admits work again")
	}
}

// stopNotifications takes the inbound edge down.
func (e *Engine) stopNotifications(ctx context.Context) {
	e.notify.mu.Lock()
	service := e.notify.service
	hosted := e.notify.slack
	chatStatus := e.notify.chatStatus
	e.notify.slack, e.notify.connectedChat = nil, nil
	e.notify.chatStatus, e.notify.chatStatusOf = nil, chatStatusOf{}
	e.notify.mu.Unlock()
	if service != nil {
		// The service's replay goroutine reads the queue this teardown is about
		// to close, so it is ended and waited for first; what it did not reach is
		// kept for the next start.
		if err := service.Stop(ctx); err != nil {
			log.WarnContext(ctx, "inbound_replay_stop_unfinished", "error", err.Error(),
				"detail", "the replay of the inbound group's unhandled deliveries was "+
					"still running when the stop's allowance ran out")
		}
	}
	if chatStatus != nil {
		// Else the chat would show a seat working on a turn this process is
		// about to stop running.
		chatStatus.Stop(ctx)
	}
	if hosted != nil {
		// Nothing to disconnect, but a raised working indicator would outlive
		// the process until Slack expired it.
		hosted.Stop(ctx)
	}
}

// errorText renders a third-party app reconcile failure for a log line,
// including "it built but produced nothing", which carries no error. Shared
// by every integration reconciler so the wording cannot drift.
func errorText(err error) string {
	if err == nil {
		return "the wiring produced no parser"
	}
	return err.Error()
}
