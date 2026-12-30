package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/atlaswake"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/codesearch"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	gitletcompact "github.com/crewlet/crewlet/internal/gitlet/compact"
	gitlethome "github.com/crewlet/crewlet/internal/gitlet/home"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/gitlet/mirror"
	"github.com/crewlet/crewlet/internal/gitlet/readaudit"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iamdomain"
	personinbox "github.com/crewlet/crewlet/internal/inbox" // a PERSON'S, apart from the seat's (internal/agent/inbox)
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/keylock"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/origin"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/selfprofile"
	"github.com/crewlet/crewlet/internal/setup"
	sshint "github.com/crewlet/crewlet/internal/ssh"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Engine is one process running a company.
//
// It owns the epoch, the backends and the node, and the wiring between them;
// the guard order, the turn's rules and the seat math belong to the inbox,
// turn and placement packages.
type Engine struct {
	// epoch is the company this engine is running, replaced whole by an
	// apply and never mutated, except its tool registry's shared MCP tools,
	// which the bridge's supervision refiles (mcpsupervise.go). See epoch.go.
	epoch epoch

	// directoryNudge carries the identity applier's post-commit signal to
	// the party registry's rebuild loop. One slot is the coalescing window
	// ([Engine.nudgeDirectory]).
	directoryNudge chan struct{}

	backends *Backends
	node     *node.Node

	// issuers replaces the integrations that issue seat credentials, for a
	// test of their shared contract; nil is the build's ([Engine.seatIssuers]).
	issuers []seatIssuer
	// boxSupply replaces what the vendors put in a seat's box, for a test;
	// nil is theirs ([Engine.boxDefaults]).
	boxSupply func(c *config.Company, handle string) []seataccess.BoxDefault
	// codeHosts are the company's code hosts, each wired with the agents'
	// accounts there as its integration is, and gone with it.
	codeHosts codehost.Hosts
	// changePoll is where the poll of open changes stopped (ADR-0121).
	changePoll changePoll
	// tokenWaits is what this node's polls have said of running jobs whose
	// seat's issued tokens could not be issued, so each wait is said once per
	// job. See issued.go.
	tokenWaits tokenWaits

	// authEvents is this node's authentication audit trail, and
	// stopAuthTrail ends its loop. See authevents.go.
	authEvents    *authevents.Trail
	stopAuthTrail func()

	// externalBase is where a PERSON reaches this deployment:
	// `api.external_url` without its trailing slash, the base of every link
	// somebody clicks ([Engine.publicBase]). webhookBase is where a VENDOR
	// reaches it ([config.API.WebhookBase]): the public listener once
	// `api.public` is set (webhook routes are served only there), else
	// `api.external_url`; every vendor registration, manifest and teardown
	// uses it, no person's link does. webhookBaseKey is the Tier A key it is
	// read from ([config.API.WebhookBaseKey]), from the same block so the two
	// cannot name different listeners; a pass with no address names it. On the
	// engine, not an epoch: process facts, fixed at boot.
	externalBase   string
	webhookBase    string
	webhookBaseKey string

	// adminPosture is this node's own `api.auth.admin`, published on every
	// heartbeat, empty on a node serving no API. Tier A, read once at boot: a
	// fleet compares these to catch a rolling restart that left them
	// different, which a value changing in-process would defeat. See
	// [coord.NodeStatus.AdminPosture].
	adminPosture iam.AdminPosture

	// tierATokens are the ids `api.auth.tokens` declares, the holders of every
	// `token:<id>` login this node can authenticate, with each one's grants:
	// for [Engine.HolderRecord] (a login no entry declares is nobody's) and
	// for a turn such a token woke, whose every call is bounded by the apps it
	// holds HERE (turnRequesters.Credential, ADR-0109). Read once at boot.
	tierATokens map[string][]iam.Grant

	// identity is the identity duties' loops, nil on a node arming none. See
	// identityduties.go. Atomic: `/health` reads the roster from the socket's
	// tick while a stop clears it.
	identity atomic.Pointer[identityDuties]

	// configWriter is how a disconnect removes a block, installed by the
	// config surface's wiring. Atomic: the loop reads it while the API
	// installs it.
	configWriter atomic.Pointer[ConfigWriter]

	// grantSaver saves a chosen request's grant ([Engine.UseGrantSaver]);
	// atomic, as the API installs it while requests read it.
	grantSaver atomic.Pointer[GrantSaver]

	// postures are the seats' live facts an item's flow reads
	// ([Engine.UsePostures]); atomic, like grantSaver.
	postures atomic.Pointer[worklet.Postures]

	// offers is each integration's per-seat offer, read live from its vendor
	// and reused per revision ([Engine.seatOffers]).
	offers offerCache

	// setupRunner is the provisioning runner this node serves, built once.
	// ONE INSTANCE: [setup.Runner.Hold] guards a surface with an in-process
	// claim as well as a fleet lease, so separate runners' claim maps guard
	// nothing against each other. The operator's pass, the reconcile tick and
	// a disconnect's teardown all take it from here.
	setupRunner func() *setup.Runner
	// metrics is the process's one recorder, from [Options.Metrics].
	metrics *metrics.Recorder
	// answerBudget is the node's answer budget, which every payload answerer
	// it registers and every box collection it makes acquires from
	// ([queue.AnswerBudget]; answermeter.go). Built once, in [New].
	answerBudget *queue.AnswerBudget

	// deadLetterLedger is the queue's dead-letter verbs as this node's wake
	// feeds and operator surface call them, accounting for every entry a
	// replay or discard drops so the alarm reading never counts it as a wake
	// the retention lost (feeddeadletters.go). One per process, built in
	// [New]. Nil on an engine literal a case builds without a queue.
	deadLetterLedger *deadLetterLedger

	// objectives is the node's service objective meter, which every artifacts
	// recording site counts into and the alarm table reads burn rates from.
	// One per process, so a burn is judged over every event this node
	// measured. Never nil on an engine [New] built.
	objectives *objectives.Meter

	// searching is how many knowledge scans this node runs now, the gauge
	// behind `crewlet.tracker.search.concurrency`. On the engine, not the
	// searcher: that is rebuilt per epoch, and a rebuilt counter under an
	// in-flight scan would decrement a fresh zero to minus one.
	searching atomic.Int64

	// mode is what this node started for, and incarnation is this PROCESS's
	// identity: what its admission is written by (maintenance_mode.go).
	mode        statelog.MaintenanceMode
	incarnation string

	// leftAdmission is whether this node's boot may have left the admission of a
	// process before it, and superseding what looks for one again ([Engine.supersede]).
	leftAdmission bool
	superseding   *loop

	// id is this node's stable identity, resolved once at construction. A
	// placement, not a process: what registers under it survives a restart.
	id string

	// boxesLeft says the boxes on this host that nothing removes (leftboxes.go).
	boxesLeft sandbox.LeftBoxes

	// boxOwner.fleet is the name this node makes kubernetes boxes under
	// ([fleetBoxOwner]): its id, prefixed by the fleet's own.
	// boxOwner.host is this engine on its host ([boxOwners]).
	boxOwner boxOwners

	// duties names every fleet duty this engine claims, so a graceful stop
	// can give each back. See [Engine.releaseDuties].
	duties claimedDuties

	// keyMint keeps two goroutines from minting one company key at once, by its
	// name, and personBlinds is the identity estate's blinder once resolved. See
	// companykeys.go.
	keyMint      keylock.Lock[string]
	personBlinds personBlinds

	// emailKeysHeld are the company's keys for email once they were read, emailMoves what the
	// email applier tells of every commit, emailBooks the one book of this process and
	// emailSpace the room its files have. See emailregister.go and emailfiles.go.
	emailKeysHeld atomic.Pointer[emaildomain.Keys]
	emailMoves    emaildomain.Moves
	emailBooks    emailBooks
	emailSpace    emailSpace

	// startedAt is when THIS engine was built, i.e. the node started; the API
	// reports the same instant. Carried on the presence heartbeat so a peer
	// can tell a week-old node from one restarted a minute ago.
	startedAt time.Time

	// posture reports this node's config lag, from whoever owns the control
	// plane. Nil publishes none ([Engine.SetPosture]).
	posture atomic.Pointer[func(context.Context) (string, error)]

	// onPublished is run after each published company is converged on, for
	// surfaces derived from it. Nil runs nothing ([Engine.SetOnCompanyPublished]).
	onPublished atomic.Pointer[func(context.Context)]

	// onCatalogue is run after the shared bridge's supervision refiled the
	// current epoch's catalogue. Nil runs nothing ([Engine.SetOnCatalogueChanged]).
	onCatalogue atomic.Pointer[func(context.Context)]

	// onInbox is told whose inbox each committed batch of a domain's applier
	// moved here. Nil tells nobody ([Engine.SetOnInboxMoved]).
	onInbox atomic.Pointer[func([]personinbox.Movement)]

	// onInboxGap is told that the movements of one source onInbox hears have
	// a gap. Nil tells nobody ([Engine.SetOnInboxGap]).
	onInboxGap atomic.Pointer[func(string)]

	// chatLive is the chat live half the process attached, where a committed
	// chat batch is announced to this node's sockets. Nil announces to
	// nobody ([Engine.SetChatLive]).
	chatLive atomic.Pointer[ChatLive]

	// liveRelay is this data node's live relay: the batches its appliers
	// announced, for a peer whose copy is out of service, and the follower
	// hearing a peer's while this node's own copy is. stopLiveRelayFn ends
	// both. Nil without `data`. See liverelay.go.
	liveRelay       atomic.Pointer[liveRelay]
	stopLiveRelayFn func(context.Context)
	// relayWire signs every ask and answer of that relay and verifies its
	// peers', built in [New] from the fleet keyring on every node; the relay
	// exists only on a data node and is refused rather than armed unsigned
	// ([newRelayWire]).
	relayWire *relayWire

	// onIdentity is told whose credentials each committed identity batch
	// moved here. Nil tells nobody ([Engine.SetOnIdentityMoved]).
	onIdentity atomic.Pointer[func(iamdomain.Moved)]

	// artifactsListeners is told what each committed artifacts batch moved
	// here ([Engine.OnArtifactsMoved]).
	artifactsListeners moveFanout[artifactsdomain.Moved]

	// artifactDataListeners is told what each committed datastore batch moved
	// here ([Engine.OnArtifactDataMoved]).
	artifactDataListeners moveFanout[artifactdata.Moved]

	// dataFootprint signals the datastore footprint sampler that a batch
	// committed ([Engine.runDataFootprint]). Made by [Engine.startCore] before
	// any applier runs; nil without the estate, where nothing sends.
	dataFootprint chan struct{}

	// assistantErasure signals the assistant's erasure loop that the identity
	// applier removed somebody ([Engine.runAssistantErasure]). Made by
	// [Engine.startCore].
	assistantErasure chan struct{}

	// ownsBackends says whether Stop closes them. Separate from use: a
	// borrowed Backends is still what this engine requeues and pauses through,
	// and one nilable field for both made the park path reach for a nil queue
	// on lent engines.
	ownsBackends bool

	// dispatch turns one inbox partition into one turn. Held so a test can
	// substitute its own without a broker.
	dispatch *Dispatcher

	// modelHolds is every seat inbox this node paused because its company had
	// no model, which the apply that brings one releases. See nomodels.go.
	modelHolds modelHolds

	// inboxes is the attachment of each seat's inbox this node holds, which
	// every hold on one names. See seatinbox.go.
	inboxes seatInboxes

	// budgetParks is every seat inbox held because a capped token window is
	// refusing, each with the alarm that releases it when the window turns
	// over. See budgetpark.go.
	budgetParks budgetParks

	// runsUsed is what each seat's last runs used, as this node last read it
	// (boxroom.go).
	runsUsed runsUsed

	// floorWaits is every delivery whose launch parked its seat for below its
	// floor, by seat and the ids of the delivery's events, with the window the
	// park waited on, for the next launch to read. See budgetpark.go.
	floorWaits floorWaits

	// sealedWaits is every conversation whose messages wait for its sealed box
	// (sealedwait.go).
	sealedWaits sealedWaits

	// providerParks is every seat inbox held because every model of the
	// seat's chain is limited, each with the alarm that lifts it for a probe
	// when the first is tried again. See providerpark.go.
	providerParks providerParks
	// failures is each seat's latest failure a retry cannot cure: its second
	// in a row pauses the seat (failurehold.go).
	failures lastFailures
	// conversations is each held seat's held conversations as this node read
	// them, and which conversations' last run ran out of context.
	conversations heldConversations

	// limitProbes is one probe per limited chain, which settles every seat
	// parked on it. See providerpark.go.
	limitProbes limitProbes

	// parkNotices is every seat's provider park notice not yet published: one
	// per change, retried while the broker refuses. See parknotice.go.
	parkNotices parkNotices

	// clock is this engine's clock, every token-budget window cut on its
	// fleet time; nil is the wall clock, which every engine [New] builds runs
	// on. See [Engine.now].
	clock func() time.Time

	// pauses is this node's watched copy of every seat a person paused, and
	// the inbox holds taken for them. See seatpause.go.
	pauses seatPauses

	// hold is this node's watched copy of the company's hold, and the inbox
	// holds taken for it. See companyhold.go.
	hold companyHold

	// withheld is this node's watched copy of the features whatever runs
	// the company withholds, off the same watch. See withheld.go.
	withheld withheldFeatures

	// email is this node's part in agents' email. See email.go.
	email emailPart

	// runners is this node's executor-cell readiness and its loop
	// ([runnerProbe]), published on the node's status record.
	runners runnerProbe

	// hostLogins is what each model entry's harness says of its login on this
	// node's disk, and its loop ([hostLogins]).
	hostLogins hostLogins
	// verified is each model's last answer heard by a test of its credential
	// rather than by its own calls ([Engine.Verified]).
	verified verifiedAnswers

	// retries is this node's watched copy of the fleet's model retries
	// ([modelRetries]).
	retries modelRetries

	// planReads reads every model sign-in's plan with no model call.
	planReads planReads

	// restarts is this node's watched copy of the fleet's MCP restarts
	// ([mcpRestarts]).
	restarts mcpRestarts

	// accounts is this node's watch of who each agent is at the apps the
	// company connected ([moduleAccounts]).
	accounts moduleAccounts

	// oauth is this node's part in its MCP servers' OAuth sign-ins: the state
	// signer and each server's access token source ([oauthState]).
	oauth oauthState

	// listings is this node's published MCP listings and its watched copy of
	// every node's ([mcpListings]).
	listings mcpListings

	// mintFindings holds the findings the credential judgement reads off the
	// path of every caller ([Engine.mintingStates]).
	mintFindings mintFindings

	// statusRecords is this node's status record writer: its MCP, model and
	// runner rows and infra summary, beside its presence (nodestatusrecord.go).
	statusRecords statusRecords

	// machine is this node's meter of the machine it runs on (machine.go),
	// published on its status record.
	machine machineMeter

	// runningHere is what runs on that machine, for everybody who asks at once ([Engine.ownPrograms]).
	runningHere shared[machine.Programs]
	// profiling is what this engine is busy with, likewise ([Engine.ownProfile]).
	profiling shared[selfprofile.Profile]

	// errorCounts is what this node logged at error, by name, over the last hour
	// (errorcounts.go), published on its status record.
	errorCounts errorCounts

	// reviews is this node's watched copy of the definitions the fleet's MCP
	// tools' levels were decided on ([mcpReviews]).
	reviews mcpReviews

	// signIns is the device sign-ins this node runs, and the watch that hears
	// their cancels ([deviceSignIns]).
	signIns deviceSignIns
	// modelChecks is the model checks this node runs on its own time
	// (modelcheckrun.go).
	modelChecks modelChecks

	// harnessNames is what each harness installed on this node calls its
	// models ([Engine.HarnessNames]).
	harnessNames harnessNames

	// testNode is the node id an engine built with no node answers for
	// itself, for a case standing up several engines on one coordination store.
	testNode string

	// checkHomes is where a candidate credential's test makes its throwaway
	// home ([Engine.CheckModel]); empty is the temporary directory.
	checkHomes string

	// entryInputs is the last good read of the per-entry alarms' fleet-wide
	// inputs ([Engine.entriesReading]).
	entryInputs entryInputs

	// blockedSaid is the last word of each live node on its seats' runs
	// waiting for an operator ([Engine.executorReading]).
	blockedSaid blockedSaid

	// applying serialises [Engine.Apply] against [Engine.Drain]; stopped,
	// which it guards, refuses an apply once a drain has begun.
	applying sync.Mutex
	stopped  bool
	// followPending is the follow steps a refusal for now keeps pending, in
	// the pass's order, which applying also guards ([pendingStep]).
	followPending []*pendingStep

	// watchdog ends this process when the seat host's heartbeat stops turning
	// past the lease TTL. On the engine, not the seat host, for
	// [seat.Watchdog.Stop]'s reason: disarming must happen BEFORE the drain,
	// because teardown legitimately blocks long (reaping MCP trees, joining
	// goroutines, tearing sandboxes down) and an armed watchdog would shoot a
	// node mid-release.
	watchdog *seat.Watchdog

	// shuttingDown is set at the first moment of [Engine.Drain], never cleared
	// ([Engine.ShuttingDown]).
	shuttingDown atomic.Bool

	// edge is what this node owes its vendors while its edge serves
	// ([Engine.StartWebhookEdge]), ended as the drain begins.
	edge webhookEdge

	// mediaInline is why takes last kept their media inline, a node below or
	// readers unread, logged once each time it changes
	// ([Engine.executorMediaRead]).
	mediaInline atomic.Pointer[string]

	// keptAtText is why takes last kept sessions at the text bound, a stamp
	// reader below the kept bound's version, logged once each time it changes
	// ([Engine.executorMediaRead]).
	keptAtText atomic.Pointer[string]

	// companyWork is what the node's first company has it run beside the engine,
	// fixed for the process as the lines sized from it are
	// ([Engine.holdCompanyWork]).
	companyWork atomic.Pointer[companyWork]

	// boxMemory is the room the node has for its boxes and what it sized it by
	// ([Engine.limitMemory]), nil until its first company's lines are sized.
	boxMemory atomic.Pointer[boxMemory]
	// filesSigned is what [Engine.signedUntil] stamped last.
	filesSigned atomic.Pointer[signedStamp]
	// questionOnLine is whether a box that Ask Crewlet answers from has the memory that
	// the node keeps for one ([Engine.roomForQuestion]).
	questionOnLine atomic.Bool
	// readingsBudget is the most bytes the readings of its runs hold at
	// once, sized with its lines ([Engine.limitMemory]); zero until they are.
	readingsBudget atomic.Int64

	// drainOnce makes the drain one operation however many callers ask:
	// [Engine.Stop] drains for a caller that did not, and a second run would
	// announce a second stop.
	drainOnce sync.Once

	// stopBudget is the allowance every lease this node's stop gives back
	// shares ([seat.StopBudget]), built by whichever of drain and teardown
	// reaches it first ([Engine.stopping]). Written once inside
	// stopBudgetOnce, read only through it.
	stopBudget     *seat.StopBudget
	stopBudgetOnce sync.Once

	// teardownBegun is done from the moment the TEARDOWN begins
	// ([Engine.tearingDown]), never the drain (whose wait for running turns
	// the integration loop runs straight through), its cause the instant it
	// began ([teardownAt]). Made on first use under teardownOnce, so the zero
	// engine a failed boot tears down has one.
	teardownOnce  sync.Once
	teardownBegun context.Context
	beginTeardown context.CancelCauseFunc

	// giveBacks are the give-backs no stop's context reaches, made steps of
	// the stop by the teardown's start itself ([Engine.stepOnceTornDown]).
	giveBacks tornDownGiveBacks

	// stopOnce makes the teardown [Engine.Stop] runs after the drain run once:
	// every step runs against what the first closed, so a repeat warned that
	// the admission could not be withdrawn and announced `engine_stopped` twice.
	stopOnce sync.Once

	// sshRunner runs the SSH tools' commands, holding each turn's read
	// certificate in memory until it ends ([Engine.sshRun]).
	sshRunnerOnce sync.Once
	sshRunner     *sshint.Runner

	// batch is the inbox coalescing window and cap, shared with every seat
	// attachment here. ONE VALUE on the engine, mutated in place:
	// [queue.BatchOptions] guards its own fields so a hot reload takes effect
	// on the next batch without re-subscribing, where a fresh value per attach
	// would leave an earlier-claimed seat on the old window. It carries
	// notification_coalesce_window_seconds and notification_coalesce_max_batch.
	batch *queue.BatchOptions

	// sandbox is this node's code-work machinery: the coordinator holding the
	// busy set and the durable row store behind it. On the engine, not an
	// epoch: rebuilding on an apply would forget which seats are mid-run.
	//
	// An atomic pointer, published whole at most once (nil until the first
	// company reaching a sandbox cell, never cleared), for [Engine.native]'s
	// reason: a node booted with no sandbox has a seat host, dispatcher and
	// tool loop reading it before an apply brings it up. Every reader loads it
	// once. See [Engine.startSandbox].
	sandbox atomic.Pointer[sandboxRuntime]
	// sandboxStart serializes the build and publish of sandbox, so no
	// coordinator is built to lose the race: each holds this process's taker
	// lease from its build ([Engine.publishSandbox]).
	sandboxStart sync.Mutex

	// issuerChecked is the duty that asks the issuer again whether its sign-ins stand
	// ([Engine.IssuerChecks]), nil on a node with no issuer.
	issuerChecked atomic.Pointer[issuerChecked]

	// issuerWatch is this node's view of whether any node still does
	// ([Engine.IssuerWatch]), nil on one that serves no API.
	issuerWatch atomic.Pointer[issuercheck.Watch]

	// sandboxWaiter is this node's completion poll, for the boxes it launched,
	// which also claims the launch-node watch ([sandbox.Waiter]). It starts
	// once, on a node that publishes, when a runtime and the node exist.
	sandboxWaiter atomic.Pointer[sandbox.Waiter]

	// sandboxPollInterval is Options.SandboxPollInterval, kept because an
	// apply can start the poll.
	sandboxPollInterval time.Duration

	// directoryRefresh is Options.DirectoryRefresh: the net's interval when
	// set, [DirectoryRefresh] otherwise.
	directoryRefresh time.Duration

	// gitHookArgv is Options.GitHook, kept because an apply can build Gitlet
	// ([Engine.gitHook]).
	gitHookArgv []string

	// cacheDisk is Options.cacheDisk, kept likewise: nil (every engine built
	// outside this package's tests) reads the node's disk ([Engine.cacheVolume]).
	cacheDisk *cacheVolume

	// gitCores is Options.gitCores, kept likewise: 0 (every engine built
	// outside this package's tests) sizes an unset gitlet.max_processes by
	// runtime.GOMAXPROCS (gitproc.Options.Cores).
	gitCores int

	// sizedByTheMachine is the reason [SizedByTheMachine] put on the context
	// New was given, kept likewise: "" holds Gitlet in a test to declared
	// figures ([Engine.undeclaredCodeCache]).
	sizedByTheMachine string

	// gitMemory is how nodememory.Declare, on the context New was given, has
	// this node read its memory, kept likewise: its lines are sized by it
	// ([Engine.readMemory]), and so are the git pool's lanes and the code
	// cache's background work ([Engine.buildGitletHost]); nil reads the node's
	// own, which a test binary refuses for Gitlet
	// ([Engine.undeclaredCodeCache]).
	gitMemory nodememory.Reader

	// setMemoryLimit is Options.setMemoryLimit, kept likewise ([Engine.limitMemory]).
	setMemoryLimit func(int64) int64

	// compactorEstate is Options.compactorEstate, kept likewise: nil hands the
	// compactor the router's code seam as it is ([Engine.buildGitletHost]).
	compactorEstate func(gitletcompact.Estate) gitletcompact.Estate

	// homeSeams is Options.homeSeams, kept likewise: nil hands the home's
	// change work the router's code seam and Gitlet's chain builder as they
	// are ([Engine.buildGitletHost]).
	homeSeams func(gitlethome.Estate, gitlethome.Chains) (gitlethome.Estate, gitlethome.Chains)

	// committerPublisher is Options.committerPublisher, kept because the first
	// apply that hosts code builds its committer: nil hands it the code log's
	// write authority as it is ([Engine.startNative]).
	committerPublisher func(gitlet.Publisher) gitlet.Publisher
	// plans is the node's registry of harness sign-ins ([harness.Plans]),
	// made once at boot under a key derived from the keyring and handed to
	// every revision's build, so a sit-out outlives every apply and a
	// sign-in's id is the same on every node.
	plans *harness.Plans
	// ledger is the node's LLM fleet balancer memory ([fleet.Ledger]): each
	// seat job's home and each member's last serve, kept across applies.
	ledger *fleet.Ledger
	// readings is what this node kept of each sign-in's windows in its own
	// file, read back at each apply ([Engine.recallReadings]).
	readings keptReadings
	// mcpDown is when each MCP instance this node holds stopped serving, kept
	// in its own file across a restart ([Engine.keepMCPDown]).
	mcpDown mcpDown
	// harnessSeen is held over one run's word on its harness's release, so two runs
	// ending together say a new one once (nodechanges.go).
	harnessSeen sync.Mutex

	// fake is the double a `providers.sandbox.fake` company's catalogue is
	// built over: Options.fakePlay's runs, in boxes every apply's catalogue
	// shares ([fakeCell]). Kept because every apply rebuilds the catalogue.
	fake fakeCell

	// mirrorSeams is Options.mirrorSeams, kept likewise: nil builds a Gitlet
	// node's mirrors with the one outbound dial and the wall clock
	// ([Engine.buildMirrors]).
	mirrorSeams func(mirror.Options) mirror.Options

	// sandboxSeats are the seats whose sandbox control topic this node has
	// attached, so a seat is attached once however it was prepared (its own
	// acquisition, or the apply that brought the runtime up while it was
	// held). See [Engine.prepareHeldSeats].
	sandboxSeatsMu sync.Mutex
	sandboxSeats   map[string]bool

	// leaseTTL is the seat lease TTL, also the seat lease bucket's age,
	// resolved once from Tier A. It is a CEILING for every SEAT claim this
	// engine makes outside the seat host: the KV's expiry is bucket-wide, so
	// it refuses a seat lease asked to outlive it, and the mailbox retirement
	// claims a removed seat's lease with exactly this TTL. Only a seat or
	// presence lease is bounded by it (coord.HeldToSeatTTL); duty and walk
	// claims live in a bucket ceilinged by coord.MaxDutyTTL, and a duty
	// clamped to this value lapsed between its own ticks.
	leaseTTL time.Duration

	// sandboxOtel mints each launch's telemetry endpoint. Nil exports nothing
	// from inside a box, the ordinary configuration. Held here and handed OUT
	// to the API this process serves, not built twice: that API verifies the
	// tokens this engine minted, and one object cannot drift from its twin. A
	// peer verifies with its own receiver, so the key derives from the fleet's
	// keyring.
	sandboxOtel *sandbox.OtelReceiver

	// bridge serves a running seat's tool surface to its executor's harness
	// over MCP. Nil where no bridge URL is configured and this node serves no
	// bridge route, which refuses every executor launch here, naming the
	// variable. leaveBridgeFleet withdraws it from the fleet (bridgefleet.go).
	bridge           *mcpbridge.Bridge
	leaveBridgeFleet queue.Unsubscribe

	// sessions is where every phase the engine drives serves its tools to its
	// harness on this host: the PROCESS's one [toolsession.Host], a directory
	// only the engine's user can open, one socket per harness run, dialled by
	// `crewlet mcp-relay` ([RunnerInput.Sessions]). The executor's run, in a
	// box, uses the bridge above instead. On the engine, made once by [New]
	// and removed by the teardown after every turn has ended, so it has an
	// owner. Never nil on an engine [New] built. It binds no port.
	sessions *toolsession.Host

	// boxTokens mints and verifies a coding box's git credential. Built on
	// EVERY node: the node that launches a run mints and whichever Gitlet node
	// its box dials verifies, so each derives its key from the fleet keyring.
	// Gitlet admits boxes by it ([host.Options.Boxes]).
	boxTokens *host.BoxTokens
	// checkTokens does the same for a check's box, on every node for the same
	// reason: the runner claiming a check mints, a Gitlet node verifies.
	checkTokens *host.CheckTokens

	// boxGitURL is Gitlet's base a coding box clones and pushes through, read
	// by [ReadBoxURLs] from [sandbox.BoxGitURLVar]. "" refuses every run this
	// node launches, naming the variable, rather than handing out clone
	// commands that dial nowhere. Read once at boot.
	boxGitURL string

	// core is this node's always-on runtime: the state log for every
	// registered domain, the node gate, and the identity estate's two sides.
	// See core.go. Published once by [New] on EVERY data node and never
	// cleared, not even by the teardown; nil for the life of a node without
	// `data`, which reaches the estate through [Engine.router]. On the engine
	// because the runtime follows the fleet's logs, which a company revision
	// does not change. Atomic and monotonic nil-to-runtime, so lock-free
	// readers may rely on a later read.
	core atomic.Pointer[core]

	// storeCopies is every loop that copies this node's databases, which the teardown
	// joins last ([Engine.waitCopies]): the snapshot loop ([Engine.startSnapshots]),
	// ended by the state log's stop, and the backup schedule's two. On the engine, not
	// the core, so a boot that failed before publishing its core joins them too.
	storeCopies sync.WaitGroup

	// awaitsCopy is whether the teardown is in that join, and stopGuard ends the process
	// where the rest of the stop hangs ([Engine.Closing]).
	awaitsCopy atomic.Bool
	stopGuard  stopGuard

	// backups is this node's backup service, ownBackups the schedule it backs
	// itself up on and backupLoop that schedule's, both nil on a node that runs
	// none ([Engine.Backups]).
	backups    *backup.Service
	ownBackups atomic.Pointer[backupschedule.Schedule]
	backupLoop *loop

	// ownCopies is what copies those backups to a bucket and copyLoop its loop, nil on
	// a node told of none (backupcopies.go).
	ownCopies atomic.Pointer[backupschedule.Copier]
	copyLoop  *loop

	// native is the half of this node's durable state only a company can say
	// anything about: the tracker's and knowledge base's read and write sides
	// over the core's logs, the lexical index and the change feeds. Nil before
	// a company, and on a node without `data`, which runs [Engine.remote]
	// instead (native.go). Atomic, written at most once, by the node's first
	// company ([Engine.startNativeFor], at boot or apply), never cleared: a
	// later plain write would race the seat host, API and tools already
	// reading. Monotonic like core.
	native atomic.Pointer[native]

	// remote is native on a node holding no data, whose seats' tools reach every
	// service through the router. At most one of the two is set, on the
	// same terms (remote.go).
	remote atomic.Pointer[remoteNative]

	// router is how every seat tool on this node reaches the estate: its own
	// copy while in service, another data node's otherwise. Built in [New] on
	// EVERY node before anything publishes (router.go). local is this data
	// node's own copy, nil without data.
	router *estate.Router
	local  *localEstate

	// openRounds is what connections held open are decided on while this
	// node's identity copy is out of service (openchecks.go).
	openRounds openRounds

	// endedThrough is what was ended here while this node's identity copy was
	// out of service (callerends.go).
	endedThrough endedThrough

	// peopleShown is what the last people page read through another node held
	// ([PeopleRows]).
	peopleShown peopleShown

	// signInLookups is how many sign-ins are being looked up on another node
	// now, held to [maxSignInLookups].
	signInLookups atomic.Int64

	// executorLog is the executor log's writes the sandbox runtime records
	// every capture of a launch's session and every turn's end through: the
	// router's (estate.ExecutorWrites), set in [New]; nil records neither. A
	// field, not a router read per launch, so the coordinator is built over
	// one answer.
	executorLog executorLogWrites

	// executorHeads is the read a turn's dispatch makes of its conversation's
	// head ([Engine.readConversation]): the router's (estate.ExecutorReads),
	// set in [New]; nil means turns read no conversation.
	executorHeads headReader

	// executorSessions is the reads a meet finds a called seat's session by
	// (meettopic.go): the router's, set in [New]; nil means a seat is met in the
	// session a run of its keeps, or in the meet's own conversation.
	executorSessions sessionReader

	// abandonedLaunches are the turns whose executor launch was abandoned
	// AFTER writing its run's record (refused by the turn's fence, or failed
	// on its way to its box), by run id: the launch abandoned that record, so
	// no ending of the run owes the turn's end and the frame ending the turn
	// records it ([Engine.runTurn], [Engine.resumeTurn], each taking its own
	// off). Set by [agentLauncher.launch].
	abandonedLaunches sync.Map

	// resumedSegments are the turns with a resumed segment running here, by
	// run id, each with the company the segment was admitted under
	// ([resumeInput.Company]): the revision a relaunch runs on, which answers
	// whether a relaunch would continue the session ([Engine.relaunchCompany]).
	// Set by [Engine.resumeTurn] while it runs.
	resumedSegments sync.Map

	// envelopes sign every estate request this node sends and reply it
	// answers, and verify both directions; one value for router and server
	// ([estateEnvelopes]).
	envelopes *estate.Envelopes

	// routedDirectory is the party registry's directory trigger on a node
	// without `data`, which reads the identity directory through a data node;
	// nil on a data node, whose core runs its own ([Engine.startRoutedDirectory]).
	routedDirectory *directoryWatch

	// custody publishes a stateless node's events for a data node to keep; nil
	// on a data node. keeper is a data node's half, writing them into its own
	// log; nil elsewhere.
	custody *observe.Custody

	// issueReports finds the engine's own defects (ADR-0101); nil on an engine
	// with no broker, which has nothing to detect.
	issueReports *issuereport.Reporter
	// endIssueSender stops the sender [Engine.startIssueSender] started.
	endIssueSender func()
	keeper         *observe.Keeper

	// platformMail is the outbox the engine's own mail goes through
	// (ADR-0189); nil where Tier A sets no `platform_mail`.
	platformMail *platformmail.Outbox
	// endPlatformMail stops the sender [Engine.startPlatformMail] started.
	endPlatformMail func()

	// nextStart is [Options.NextStart].
	nextStart *issuereport.NextStart
	// hasParent is [Options.HasParent], goesDown [Options.GoesDown], and closes [Options.Closes].
	hasParent bool
	goesDown  func(stays *engineparent.Stopped)
	closes    func(watched func() bool)
	// settingsFile is [Options.SettingsFile], and askedMode [Options.AskedMode].
	settingsFile *SettingsFile
	askedMode    statelog.MaintenanceMode
	// nodeLog is [Options.Log].
	nodeLog *nodelog.Log

	// stopEstate withdraws this data node as an estate server, nil where it
	// serves none ([Engine.serveEstate]).
	stopEstate queue.Unsubscribe

	// stopFleetBroker withdraws this member's broker-membership subject, nil
	// where it serves none ([Engine.serveFleetBroker]).
	stopFleetBroker queue.Unsubscribe

	// brokerWire signs every broker-membership request this node sends and
	// reply it answers, and verifies both; built in [New] on EVERY node, since
	// any node asks ([newBrokerWire]).
	brokerWire *brokerWire

	// orders is what this node was told to do with itself (nodeorder.go), nodeWire the
	// envelopes such orders cross the fleet in, and stopNodeOrders withdraws the
	// subject it takes them on.
	orders         *nodeOrders
	goingBack      atomic.Pointer[goesBackLater] // nil while nothing holds it ([Engine.GoBack])
	nodeWire       *nodeOrderWire
	stopNodeOrders queue.Unsubscribe

	// away keeps this node's entry among the nodes away (away.go), nil on a boot that
	// failed before New reached it.
	away *awayKept

	// starts is what this start leaves for the node's next one.
	starts nodestart.Files

	// brokerTwins is the last pair of boots logged answering as each member
	// at once ([FleetBroker.twinBoots]).
	brokerTwins twinsLog

	// dataView watches the fleet's presence leases and answers every
	// per-request question about data nodes: which one a stateless node's tool
	// call goes to, and which divide a search. Nil without coordination. Built
	// in [New], run from [Engine.startDataView], stopped by [Engine.teardown]
	// (remote.go).
	dataView     *coord.LeaseView
	stopDataView func()

	// claims is the seat-claim gate as the seat host asks it, plus the watch
	// that asks the host for a pass when the gate opens after refusing one;
	// stopAdmission ends it, nil while none runs. Built in [New]
	// (admission.go).
	claims        *gateWatch
	stopAdmission func()

	// objects is this node's object store and, on a data node, the
	// collector's duty (objects.go).
	objects *objectStore

	// modules is the packages of the company's modules ([Engine.Modules]), programs
	// the host that runs the programs in them, made as it is first needed, and
	// preparing what readies the company's next questions ahead of them: those
	// programs, compiled (moduleprograms.go), and Ask Crewlet's box: its image, and in the
	// cluster the box itself (questionpods.go).
	modules   *modulekeep.Packages
	programs  func() programHost
	preparing sync.WaitGroup
	// questionPods keeps a box in the cluster ready for the next question to Ask Crewlet.
	questionPods *questionPods

	// uploads is this node's artifact upload and publish pipeline, built on
	// first use (artifactupload.go).
	uploads artifactUploads

	// boot is the Tier A configuration this engine was built from. Immutable;
	// kept because duties an apply or later loop arms read it (the trim's
	// retention policy, the identity horizons, the backup owner).
	boot *config.Bootstrap

	// env is this node's ${VAR} resolver and the store snapshot it answers
	// from: the secret store in front of the process environment, refreshed on
	// every apply and after a provisioning pass seals a credential (secrets.go).
	// One pointer to both, so a reader never pairs a resolver from one
	// snapshot with another's values.
	env atomic.Pointer[secretView]

	// secretsMu serialises every writer of env (an apply's refresh and a
	// provisioning pass's), so the store is read under the lock the snapshot
	// is installed under and neither installs a snapshot older than the
	// other's.
	secretsMu sync.Mutex

	// environ is the environment every resolver ends in: [Options.Environment],
	// the process's when nil. Read through [Engine.environment].
	environ config.Source

	// republish coalesces the re-activations a provisioning pass asks for when
	// it seals a credential (republish.go).
	republish republisher

	// cipher is the keyring this node seals and opens secret rows with.
	// [New] refuses a node without one, so it is nil only on a hand-built
	// Engine in a test. ONE per process keeps a row this node wrote readable.
	cipher secrets.Cipher

	// profile is what this node declared it does: claims seats, serves inbound
	// traffic, runs the fleet's singleton duties. The duty gate reads it on
	// every claim (duty.go).
	profile placement.NodeProfile

	// notify is this node's inbound edge: the party registry, the notification
	// service and the third-party app transports. On the engine, not an epoch:
	// a transport holds live sockets and resolved identities, so rebuilding on
	// every apply would drop every connection. Only the registry inside is
	// swapped per epoch (notifications.go).
	notify notifications

	// skills is this node's tool-skill registry, built once, OUTLIVING every
	// epoch: its content comes from the knowledge base, not config, and a
	// per-epoch rebuild would empty it on every apply and leave seats without
	// their company's guidance until the next sync walk, possibly never on a
	// webhook-driven sync.
	skills *skills.Registry

	// skillSync is the one loop that keeps [Engine.skills] current: the source
	// each apply names, page changes this node and its peers heard, a periodic
	// walk and a bounded retry (skillsync.go). On the engine for the
	// registry's reason.
	skillSync *skillsync.Syncer

	// mcp supervises every MCP child this NODE runs: the shared servers and
	// the per-role children of its seats. One per engine: the children are
	// processes, and an apply replacing the bridge would orphan every one.
	mcp *mcp.Bridge

	// mcpFileMu serialises filing the shared bridge's catalogue into an
	// epoch's registry outside an apply's own build: what supervision changed
	// (a retried start that came up, a restart with different tools) into the
	// current epoch, and the bridge as it stands into an epoch being published
	// (mcpsupervise.go). Its own lock, not applying: the supervisor calls the
	// refile, and an apply's Stop waits for it.
	//
	// mcpRetryBase is the restart schedule's first wait for every bridge and
	// seat runner, zero for [mcp.RestartBase]; [Options.mcpRetryBase].
	// mcpRelistBase is the soonest a running MCP session is listed again, zero
	// for [mcp.RelistFloor]; [Options.mcpRelistBase].
	mcpFileMu     sync.Mutex
	mcpRetryBase  time.Duration
	mcpRelistBase time.Duration

	// seatMCP is one bridge per held seat, for its per-role children
	// (seatservers.go). Separate from the shared bridge because a catalogue is
	// keyed by tool name, and two seats' children of one template publish the
	// same names. seatTools is that seat's registry (the epoch's surface
	// cloned, the bridge's catalogue filed in). Both live here, per seat
	// lease, not on the per-epoch [Company], are guarded by mcpMu and must
	// never disagree: a registry naming a gone bridge's tools offers entries
	// that only fail. mcpShared and mcpSeats are each server start's outcome
	// for [coord.NodeStatusRecord.MCP], under mcpMu, forgotten with the seat's
	// bridge.
	mcpMu     sync.Mutex
	seatMCP   map[string]*seatChildren
	seatTools map[string]*tools.Registry
	mcpShared []mcpOutcome
	mcpSeats  map[string][]mcpOutcome

	// maintenance is the retention sweep for the short-horizon tables. On the
	// engine like the sandbox machinery: a loop this process runs, which an
	// apply would churn for nothing new to sweep.
	//
	// Rebuilt once more on a node's FIRST company, the one time its job list
	// changes after boot (an unconfigured boot has no native halves and sweeps
	// no inbox). Horizons need no rebuild; each is asked per sweep. The old
	// worker is stopped, its in-flight tick waited out, before the new one
	// starts, so there is never a second loop. Atomic because that write
	// happens while running ([Engine.rebuildMaintenance]).
	maintenance  atomic.Pointer[maintenance.Worker]
	integrations *integration.Worker
	connections  connections

	// atlasCollect reads each connected integration's vendor whole for the
	// atlas, a fleet singleton on a data node that publishes
	// ([Engine.startAtlasCollect]).
	atlasCollect *collect.Worker
	// atlasWake wakes the agent seat that owns a drifting atlas entry
	// ([Engine.startAtlasWake]).
	atlasWake *atlaswake.Worker

	// mailboxes registers each seat's mailbox with the fleet and retires a
	// departed seat's, swept by the maintenance duty. Built BEFORE the node,
	// which registers through it. Nil with no fleet store.
	mailboxes *maintenance.Mailboxes

	// following is held by a reconciler tick from its read of the pointer to
	// its record of what this node now serves ([Reconciler.Tick]), so one
	// engine follows the pointer one tick at a time. On the engine, not the
	// reconciler, because it orders the engine's apply: interleaved ticks let
	// the one that read the OLDER epoch apply last and walk the boot row back.
	// A second reconciler ([Engine.NewReconciler] does not refuse one) is held
	// to the same order.
	following sync.Mutex

	// reconciler is the loop converging this engine on the activation
	// pointer, recorded by [Engine.NewReconciler]. Read by what answers for
	// the epoch the fleet activated rather than the one this node applied:
	// [Engine.CodeUnserved] (a revision hosting code still being applied vs
	// one hosting none) and [Engine.servedFleetRevision] (the mailbox sweep's
	// roster, every irreversible judgement against the active revision, and
	// this node's lag). An apply is handed a document, not an epoch.
	reconciler atomic.Pointer[Reconciler]

	// retention is the state log's trim: the fleet singleton that decides how
	// far each domain's log may be purged and publishes what it concluded. On
	// the engine like maintenance: a rebuild on an apply would leave two loops
	// publishing one floor. Atomic: armed after the node exists, from the
	// boot's publishing tail, while the API may already read it for `crewlet
	// retention status`; cleared by the teardown.
	retention atomic.Pointer[retention]

	// alarms is this node's alarm tracker, the retention loop's on a data
	// node and the local loop's on a node without `data` (localalarms.go),
	// published for the API's health envelope ([Engine.Alarms]). Atomic and
	// never cleared: read from every health request and push tick on
	// goroutines this engine does not own while the writing loop starts and
	// stops, so a plain field would race the loop's start, and nil-ing on
	// stop would turn a draining node's last reading into "no evaluation has
	// ever run".
	alarms atomic.Pointer[statelog.Tracker]

	// localAlarms is the alarm loop of a node without `data`, nil on a data
	// node and once stopped ([Engine.startLocalAlarms]).
	localAlarms atomic.Pointer[localAlarms]

	// fleetTime is this node's clock against the fleet's, every node's
	// whatever its roles, written by the beat the node runs (fleetclock.go).
	fleetTime *fleetClock

	// mint is the one mint of every event instant this node makes, on
	// fleetTime ([newEventMint]): the queue's, and each producer's that seals
	// one to publish again.
	mint func() fleettime.Started

	// accessReviews is this node's debounce of its seats' access reviews
	// (accessreview.go). Atomic: armed by Start while an apply may already
	// kick it, stopped by the drain.
	accessReviews atomic.Pointer[accessReviews]

	// waitingWatch stops this node listening on the seats' waiting channel
	// (queued.go); nil when not listening.
	waitingWatch queue.Unsubscribe

	// budgetReports is the live token-meter loop. Every node runs one: the
	// counters are shared, so it is a frame, not a duty.
	budgetReports *budgetReporter

	// inboxReports is this node's waiting-mail loop over its seats
	// (inboxreport.go); nil until Start arms it.
	inboxReports *inboxReporter

	// refusals is how this node's gates tell that loop a window has started
	// refusing ([refusalLatch]). Built with the engine, not the loop: the
	// gates charge through it from the first apply.
	refusals *refusalLatch

	// trashReaper is the trash reaper's duty loop (trashreap.go). On the
	// engine like the trim: rebuilt on an apply, it would be two loops holding
	// one duty.
	trashReaper trashReaper

	// usage is this node's usage publisher: the loop that republishes the days
	// this node's own event log holds. On the engine for the trash reaper's
	// reason (a second loop would be two writers on this node's subjects); it
	// reads the epoch's clock and chart per tick.
	usage *usageLoop

	// codeRetention is the code-retention duty's loop: the fleet singleton
	// that purges repositories deleted past their retention. On the engine for
	// the trash reaper's reason; armed only where the runtime hosts code and
	// the node publishes; reads the epoch's retention per pass.
	codeRetention *codeRetentionDuty

	// harnessFiling is held while a take files harness memory to wait
	// ([harnessPending.file]).
	harnessFiling keylock.Lock[struct{}]

	// harnessSwept is when a sweep last came to each set of what waits
	// ([harnessPending.sweep]).
	harnessSwept harnessSweepTurn

	// harnessOrphans is which waiting captures no live node opens, as this
	// node's own turns find ([harnessPending.turn]), and harnessTurns their loop.
	// harnessTurned is when they last came to each set.
	harnessOrphans harnessOrphans
	harnessTurned  harnessSweepTurn
	harnessTurns   harnessTurns

	// harnessWaiting is this node's last sample of the harness memory that
	// waits, nil where it takes none ([Engine.harnessPendingWaits]).
	harnessWaiting atomic.Pointer[harnessPendingSample]

	// machineHistory keeps what every node's machine did, where this node holds that
	// duty ([Engine.startMachineHistory]): nil on a node that may not.
	machineHistory *machineHistory

	// fleetSettings has the streams come to what the whole fleet is to have, where this node
	// holds that duty ([Engine.startFleetSettings]), and fleetSettingsRaised is what the
	// alarms go by of it, there from the start.
	fleetSettings       *fleetSettingsDuty
	fleetSettingsRaised fleetSettingsRaises

	// nodeRemovals sees to the nodes that somebody removes, or has back, where this node holds that
	// duty ([Engine.startNodeRemovals]).
	nodeRemovals *nodeRemovalsDuty

	// boxMeter is the box meter's loop ([Engine.startBoxMeter]), nil until
	// a node that runs the sandbox arms it.
	boxMeter atomic.Pointer[boxMeter]
	// boxPods is what its last pass read of the boxes on Kubernetes, nil on a
	// node that reads none ([Engine.sayBoxPods]).
	boxPods atomic.Pointer[coord.BoxPods]

	// codeRepos runs this node's reconciles of code.repos beside the applies
	// that ask for them ([codeReconciler]): never nil, idle on a node hosting
	// no code.
	codeRepos *codeReconciler
	// chatPrune is the chat domain's retention duty: the fleet singleton that
	// publishes the cutoff every node deletes below. On the engine for the
	// trim's reason; reads the epoch's horizon per tick, so a retention change
	// lands without a restart.
	chatPrune *chatPrune
	// delegatedSweep puts a delegated request to people once its delegates ran
	// out of time or delegated decisions were turned off: a fleet singleton
	// reading the company per pass, so no apply re-arms it.
	delegatedSweep *delegatedSweep

	// flowDuty records items' flow and tells who must know (ADR-0162).
	flowDuty *flowDutyLoop
	// watchDuty runs the items' watches, held where the flow duty is.
	watchDuty *watchDutyLoop

	// usageEvery is Options.usageEvery, and usageSettled Options.usageSettled.
	usageEvery   time.Duration
	usageSettled func()
	// collectorWait is Options.collectorWait.
	collectorWait func(context.Context, time.Duration)
	// resumeGate is Options.resumeGate.
	resumeGate func(sandbox.TurnGate) sandbox.TurnGate
	// controlHandler is Options.controlHandler.
	controlHandler func(queue.Handler) queue.Handler
	// turns is how many turns this node runs at once, node.max_concurrent
	// as its gate resolves it, read at boot since the coordinator is built
	// before the node: the reads of its runs' boxes it makes at once
	// ([sandbox.CoordinatorOptions.Collections]).
	turns int
	// cores is GOMAXPROCS, which follows the container's CPU limit, read once
	// at boot: what bounds the sets of stage buffers and the restores its
	// memory lines may keep, and where store.max_open_conns is unset the
	// connections they count its page cache shared by ([Engine.budgetNode]). So a
	// later change of the runtime's leaves all three where the budget counted
	// them, as it leaves the connections the store opened at boot.
	cores int
	// stageSets are the sets its live readings redact through, made once
	// with its memory lines and as many as they count
	// ([Engine.keepLiveAdvances]); nil until then.
	stageSets atomic.Pointer[stageSets]
	// boxRestores is how many sealed boxes the node restores at once, its
	// memory lines' figure, zero until they are sized ([Engine.keepRestores]).
	boxRestores atomic.Int64

	// history is the fleet's turn-level history reader, and stopHistoryServe
	// withdraws this node as an answerer (history.go).
	history          *eventfan.Fleet
	stopHistoryServe queue.Unsubscribe
	// stopMCPInstanceServe withdraws this node as an answerer of reads of its
	// MCP instances ([Engine.startMCPInstances]).
	stopMCPInstanceServe queue.Unsubscribe

	// steers is this node's running turns' note boxes, and stopSteerServe
	// withdraws the node as their answerer (steer.go).
	steers         *steerDesk
	stopSteerServe queue.Unsubscribe

	// connectMarks is this node's writes of a harness's bridge connection under
	// way, which a collection waits for (connectmarks.go).
	connectMarks *connectMarks

	// screenLimits are this node's limits on what its jobs' browser screens
	// take, built once a node and handed to every hub here (browserscreen.go).
	screenLimits screen.Limits
	// screenWires seal what a seat's browser screen sends between nodes, and
	// screenPublisher sends what this node's watched hubs broadcast, handed to
	// every hub here like the limits; stopViewServe withdraws the node as the
	// answerer of its seats' browsers, browserReader answers a person reading
	// one's state here, browserFollowers feed their streams of one, and
	// browserControls follows who controls each, nil where the store offers
	// no control class; inputWires sign a person's hand-back of one, which
	// browserInputs asks a seat's holder for, and stopInputServe withdraws
	// the node as the answerer of (browserscreen.go).
	screenWires      *screen.Wires
	screenPublisher  *screen.Publisher
	stopViewServe    queue.Unsubscribe
	browserReader    *screen.Reader
	browserFollowers *screen.Followers
	browserControls  *control.Controls
	inputWires       *control.Wires
	browserInputs    *control.Inputs
	stopInputServe   queue.Unsubscribe

	// runSteers is this node's half of the notes a turn's executor holds on
	// its record, from launch to the turn's end (runsteer.go, ADR-0067).
	runSteers *runSteers
	// wakeRouters is this node's routers of its busy seats' held inboxes
	// (wakerouter.go, ADR-3065).
	wakeRouters seatRouters
	// runWaits is this node's watches over its seats' runs parked by
	// `wait_for_run` (runwaits.go, ADR-0176).
	runWaits runWaits
	// meetListens is this node's held waits in meets, by seat and meet: each
	// handed the next message for its job's run (meetlisten.go).
	meetListens meetListens

	// wakeTasks is the tracker a state notice is judged moot on ([Engine.moot],
	// [Engine.dropStaleWakes]); nil is the router's, and a case hands its own.
	wakeTasks taskReader

	// waitsTold is what each wake waiting behind a busy seat was told of why
	// it waits, so a person is told each reason once (waittold.go).
	waitsTold waitsTold
	// intakes is what waits by each seat's own choice of what it takes on
	// (intakememo.go, ADR-0169).
	intakes intakeMemo
	// receipts is where a running turn's take of a message is recorded on
	// its receipt (wakereceipt.go); nil records through this node's chat
	// writer ([Engine.chatUsedOrNot]).
	receipts receiptTaker
	// codeSearchWire is this node's code search scatter envelopes, both
	// halves, and codeSearchLocal the answerer its own searches go to where it
	// has no broker (codesearch.go).
	codeSearchWire  *codesearch.Wire
	codeSearchLocal atomic.Pointer[codesearch.Server]
	// codeRepairWire is this node's envelopes of the ask that has the fleet's
	// Gitlet nodes repair their damaged copies, both halves (coderepair.go).
	codeRepairWire *codeRepairWireT

	// presenceWire seals this node's presence frames and opens its peers', and
	// presence is the hub holding its rooms; peopleWire and people are the same
	// two for who is using the dashboard (presence.go).
	presenceWire *presence.Wire
	presence     *presence.Hub
	peopleWire   *presence.PeopleWire
	people       *presence.People

	// answers seals a person's answer onto the parked run it answers and opens
	// it before a resume reads it: the coordinator's, over the fleet keyring
	// like every instruction channel ([sandbox.CoordinatorOptions.Answers]).
	answers *sandbox.AnswerSeal

	// leads seals what carried each session of a run on into the run's leads,
	// kept beside its record, and opens it for a resume that tells it again:
	// the coordinator's and the resume's ([sandbox.CoordinatorOptions.Leads],
	// [runnerResume]).
	leads *sandbox.LeadSeal

	// dataTurns is this node's tally of each turn segment's datastore ops,
	// shared by every registry it builds ([builtin.DataTurns]).
	dataTurns *builtin.DataTurns

	// folderTurns is this node's tally of the folder records each agent turn
	// segment writes, shared by every registry ([builtin.FolderTurns]).
	folderTurns *builtin.FolderTurns

	// renderState is render_artifact's renderer, built at first use, and this
	// node's tally of each segment's renders (artifactrender.go).
	renderState

	// turnHolds is what this process's running turns hold from Gitlet's
	// expiry, and stopCodeHoldsServe withdraws the node as their answerer
	// (codeholds.go).
	turnHolds          runningTurns
	stopCodeHoldsServe queue.Unsubscribe

	// busy is the turn segments this process runs now, whose busy time the
	// usage publisher counts while they run (busysegments.go).
	busy busySegments

	// executorTails answers a running executor's live output from the node
	// that owns it, sandboxFeeds is this node's readings of the runs it owns
	// ([Engine.buildRunReadings]), and stopTailServe withdraws this node as an
	// answerer (executortail.go).
	executorTails *sandbox.TailReader
	sandboxFeeds  *sandbox.LiveFeeds
	stopTailServe queue.Unsubscribe

	// stopRelaunchServe withdraws this node as an answerer of what a relaunch
	// of a seat it holds would be launched on (relaunchtarget.go).
	stopRelaunchServe queue.Unsubscribe

	// stopHeldParkServe withdraws this node as an answerer of whether one of
	// its parks holds the inbox of a seat it holds (parkheld.go).
	stopHeldParkServe queue.Unsubscribe

	// boxReads asks a box's host to read it back and answers for boxes on this
	// node's host; stopBoxReadServe and stopNudgeListen withdraw this node as
	// answerer of those reads and listener for the nudges its waiter acts on.
	// Nil without a broker (sandboxhost.go).
	boxReads         *boxReads
	stopBoxReadServe queue.Unsubscribe
	// stopBoxReadChecks withdraws it as the answerer of whether it still has a
	// box read in hand.
	stopBoxReadChecks queue.Unsubscribe
	stopNudgeListen   queue.Unsubscribe

	// archiveAsks answers the asks to seal the boxes this node keeps, and
	// stopArchiveAskServe withdraws this process as their answerer. Nil
	// without a broker (boxarchiveask.go).
	archiveAsks         *archiveAsks
	stopArchiveAskServe queue.Unsubscribe

	// evictions is whom the executor log has evicted, as last asked for on a node that
	// holds none of its rows (evictedkeeper.go).
	evictions evictionsHeard

	// mcpChecks asks the fleet to test an MCP server and answers the tests of
	// the servers this node runs. Nil without a broker, which is the whole
	// fleet and tests everything itself (mcpcheck.go).
	mcpChecks *mcpChecks

	// meets is the fleet's meet records (internal/meet), and meetClaims this
	// node's half of a meet's call to the seats it holds: nil without a
	// broker, which is the fleet and decides every seat itself (meetclaim.go).
	meets      *meet.Store
	meetClaims *meetClaims
	// meetHolds takes a seat an inbox hold lands on out of its open meets
	// (meethold.go): nil until the node is armed.
	meetHolds *meetHolds
	// mcpTesting is the tests running here, by [mcpTestKey]: one at a time per
	// entry and seat.
	mcpTesting sync.Map

	// scheduler is the role/unit cron tick. On the engine like maintenance: a
	// rebuild on an apply would leave two loops racing for one company's
	// fires. reconcileScheduler arms and disarms it.
	scheduler schedulerLoop

	// pickup is the work pickup's loop over the agent seats this node holds
	// (ADR-0112), and which of them its last pass found idle.
	pickup pickupLoop

	// auxSpend is this node's auxiliary-spend ledger: every auxiliary
	// completion the seam sees, coalesced and published as `auxiliary_spend`
	// (auxiliary.go, internal/auxspend). On the engine for the cache's reason,
	// more strongly: a bucket is spend already made, and a ledger replaced
	// with an epoch would drop what the previous one had not flushed.
	auxSpend *auxspend.Ledger

	// codeReads is this node's reads ledger: every read of a `visibility:
	// unit` repository that Gitlet's git surface and git reads answer,
	// coalesced per reader and published as `code_fetched`
	// ([Engine.recordCodeRead], internal/gitlet/readaudit). On the engine for
	// auxSpend's reason: Gitlet is built at an apply after boot as often as at
	// boot, and a ledger tied to the runtime would drop what a rebuilt one had
	// not flushed.
	codeReads *readaudit.Ledger
}

// Options configure an engine.
type Options struct {
	Bootstrap *config.Bootstrap
	Company   *config.Company

	// ActivatedAt is when Company was activated: the instant of the activation
	// this node last applied it from, which its store keeps on the revision it
	// boots on. Zero for a company no activation has named (one built in code,
	// or an offline offer ([store.Offer]) the fleet has not taken): an offline
	// instant would put into the replicated estate a document the fleet may
	// never run, dated later than the fleet's, and refuse the fleet's own
	// stamps; the first apply of the activation that publishes it stamps it.
	// Never the boot's clock: the chart apply stamps every project with it so
	// an older configuration cannot walk a newer one back, and a stale
	// revision stamped NOW would ([Engine.applyChart]).
	ActivatedAt time.Time

	// Mode is what this node starts for: normal, or maintenance, which moving the
	// company's files restarts the fleet into. A run's property, never
	// read from Tier A: a file carrying it would leave a node that came back
	// after an unrelated restart still refusing to publish. Empty is normal.
	Mode statelog.MaintenanceMode

	// AskedMode is Mode where a restart asked for it ([nodestart.Files.AskMode]), and empty where the command line
	// gives it. A mode is for one start alone, so whatever restarts the node for a reason of its own asks for it again.
	AskedMode statelog.MaintenanceMode

	// HasParent is whether a parent process stays beside this engine, as under
	// `crewlet run` (internal/engineparent): what it holds is the node's memory
	// too.
	HasParent bool

	// Process is this process as the fleet knows it ([incarnation.New]), given by a caller
	// that says of an engine that couldn't start which one it was. Empty mints it.
	Process string

	// GoesDown is told what is to become of the node each time it takes an order to go down:
	// nil where it is to be started again, and who stopped it where it is to stay down until
	// somebody has it started. AS THE ORDER IS TAKEN, before [Engine.DownAsked] is closed or
	// though it was long ago: however this process ends from there, that is what somebody asked.
	GoesDown func(stays *engineparent.Stopped)

	// Closes is told as the engine begins to hold its stop to a limit ([Engine.Closing]), that of
	// a boot that failed included, and is given what says whether it still does: whoever holds
	// this process to a limit too leaves the stop to the engine for as long. Nil is told nothing.
	Closes func(watched func() bool)

	// SettingsFile is the file the node was started with, which whoever runs the node is told of, and by which its next
	// start is judged. Nil for an engine that was started with none, as a test's is.
	SettingsFile *SettingsFile

	// Log is the copy this node keeps of its log, for whoever asks what it logged ([FleetNodes.Log]). Nil keeps none.
	Log *nodelog.Log

	// Recovered is called once from New between the two halves of a boot, on
	// every boot that gets that far. Nil calls nothing.
	//
	// Before it is the node's own (store, broker, streams, the replicated
	// estate, state logs, a join's snapshot); it takes as long as the data is
	// large, so the deployment bounds it with a startup probe. Applying the
	// logs is not part of it: a seat's acquisition waits for that
	// ([Engine.StateLogHydrated]). After it is the company's (secrets, epoch,
	// sandboxes, tools, logins), which may not hold a probe sized for a store,
	// so a caller answering probes (internal/api's Boot) treats this call as
	// the moment the node is alive.
	Recovered func()

	// NextStart is what this node keeps on its disk between processes for its
	// issue reports, a crash's output and a migration that failed, opened once
	// by the process before the engine ([issuereport.OpenNextStart]). Nil keeps
	// nothing.
	NextStart *issuereport.NextStart

	// Metrics is where this node's measurements are written. ONE recorder for
	// the process, shared with [tracing.Configure], whose MeterProvider READS
	// it: two recorders would make a collector's dashboard and `crewlet
	// retention status` disagree about one event. Nil records nothing, a legal
	// deployment (a test, an embedded engine) but not the normal one:
	// instruments in [metrics.Catalogue] are declared either way.
	Metrics *metrics.Recorder

	// OtelReceiver mints the per-run OTLP endpoints a sandbox exports to. Nil
	// builds one from the environment and BoxHostURL ([sandbox.BuildOtelReceiver]).
	OtelReceiver *sandbox.OtelReceiver

	// Bridge serves a seat's tools to a harness. Nil builds one from the
	// environment and BoxHostURL: [mcpbridge.BaseURLVar] as [ReadBoxURLs]
	// reads it, then [mcpbridge.Build].
	Bridge *mcpbridge.Bridge

	// BoxHostURL is where a box that shares this node's loopback (the `direct`
	// cell) reaches the tool bridge and the telemetry receiver: the node's own
	// listener serving them, on loopback ([mcpbridge.Options.HostURL],
	// [sandbox.OtelReceiverOptions.HostURL]). The caller that bound the
	// listener derives it on a node that runs seats: an ingress node serves
	// the routes to anyone, a node without the role serves them on api.port to
	// this host's loopback alone (internal/api's probe surface). Empty where
	// the node binds no such listener; its boxes then dial
	// [mcpbridge.BaseURLVar] and [sandbox.OtelReceiverURLVar].
	BoxHostURL string

	// Backends may be supplied by a caller that already opened them and keeps
	// their lifetime. Nil opens them from the bootstrap config, and the engine
	// owns them. `crewlet run` leaves it nil (the API reads them back through
	// [Engine.Backends]); suppliers need the estate before or after the engine
	// (a peer's record written before this node exists, a failed boot's
	// leftovers). A supplied set must be complete ([Backends.Complete]).
	Backends *Backends

	// Dispatch overrides the default dispatcher. Fields left nil are FILLED IN
	// from this engine, so a test pinning ownership answers supplies Conditions
	// and still gets the real completion ledger, and one observing parks
	// supplies Park and still gets the real screening.
	Dispatch *Dispatcher

	// SandboxRuns reports what a seat's detached runs mean for its inbox:
	// whether one HOLDS the seat (a job outlasting any broker ack window, so
	// its mail is parked) and whether one awaits a person's answer, which any
	// delivery might be. Nil reads this engine's own coordinator live: no to
	// both until one exists, correct for a node that never ran code. One seam
	// for both because they move together: a run parking on a question stops
	// holding its seat the moment it starts awaiting an answer, and two seams
	// could be read either side of that.
	SandboxRuns func(handle string) (held, awaitsAnswer bool)

	// SandboxPollInterval overrides the completion poll's cadence. Zero takes
	// the production value, sized against jobs that run for minutes.
	SandboxPollInterval time.Duration

	// DirectoryRefresh overrides the interval of the party registry's net
	// behind the directory's own signal ([DirectoryRefresh]). Zero takes the
	// production value. A node without `data` has no signal and reads through
	// a data node every tick, so a test shrinks it.
	DirectoryRefresh time.Duration

	// GitHook is the argv the code cache's proc-receive hook execs on a node
	// serving git. Nil (production) is THIS binary as host.HookCommand names
	// it (`crewlet gitlet hook proc-receive`), resolved through os.Executable.
	// A test binary is not crewlet, so a suite that pushes for real names one
	// (gitlettest.HookCommand).
	GitHook []string

	// Mail is an internet for the agents' email, in place of the one that this machine is on: the DNS,
	// the other mail servers, and the way to this node. Nil (production) is the real one, and in a test
	// binary nobody, so a suite whose fleet takes and sends email names one.
	Mail *MailWorld

	// Environment is what a company's `${VAR}` references fall back to behind
	// the secret store, and what the per-run endpoints' settings are read from
	// ([ReadBoxURLs], whose refusals refuse the boot even when a receiver or
	// bridge is supplied, and [sandbox.BuildOtelReceiver]). Nil is the process
	// environment. A source rather than the process's own, for
	// [org.HumanContact.ResolvedIdentities]'s reason: ambient input serialises
	// every test that sets it (t.Setenv is forbidden beside t.Parallel). Tier A
	// is not resolved through it: the bootstrap is the root of trust, resolved
	// by the loader and [OpenBackends] from the loading process.
	Environment config.Source

	// The unexported fields below are test seams, settable only from this
	// package's tests (export_test.go): each is the domain's or the node's
	// decision, not a deployment's, and exists so a case can watch what a
	// production value would make it wait for.

	// usageEvery is the usage publisher's cadence ([usage.PublisherDeps.Every]),
	// zero for [usage.FlushInterval], and usageSettled what it tells of each
	// settled tick ([usage.PublisherDeps.Settled]), nil outside a test.
	usageEvery   time.Duration
	usageSettled func()

	// mcpRetryBase is the first wait of the MCP restart schedule
	// ([mcp.RestartWait]) before a failed start is retried (a shared server's
	// by its bridge, a seat's per-role child's by the seat's runner) and before
	// a child that died soon after starting is restarted; zero for
	// [mcp.RestartBase]. The rest of the schedule scales with it.
	mcpRetryBase time.Duration

	// mcpRelistBase is the soonest a running MCP session is listed again
	// ([mcp.RelistFloor]), zero for it; the rest of that schedule scales.
	mcpRelistBase time.Duration

	// fakePlay scripts what a `providers.sandbox.fake` company's runs do
	// ([sandbox.FakeRunner.Player]); nil plays the double's own demonstration
	// ([demoRun]).
	fakePlay fakePlayer

	// sweepEvery is the seat host's placement cadence
	// ([node.Config.SweepInterval]), zero for [seat.SweepInterval].
	sweepEvery time.Duration

	// collectorWait is how the object collector's loop waits between two of its
	// turns ([collectorPoll]), nil for [sleep], so a case can see each turn end
	// and ask for the next.
	collectorWait func(context.Context, time.Duration)

	// email has a case put stand-ins into the node's part in the company's email
	// ([emailPart]), right before the first of it runs. Nil puts none there.
	email func(*Engine)

	// cacheDisk is what sizing the code cache reads of this node's disk in
	// place of the disk itself ([Engine.cacheVolume]), nil for the disk, so a
	// case about the budget a disk derives is not decided by the machine's
	// free space.
	cacheDisk *cacheVolume

	// gitCores is the cores an unset gitlet.max_processes is sized by in
	// place of runtime.GOMAXPROCS, 0 for those, so a case about a node of
	// many cores is not decided by the machine's.
	gitCores int

	// setMemoryLimit is what sets the runtime's memory limit in place of
	// debug.SetMemoryLimit, so a case reads the limit its node would set; nil
	// sets it, but in a test binary, which no case's figure may limit.
	setMemoryLimit func(int64) int64

	// programs is what runs the programs of the company's modules in place of
	// this node's own host, nil for that, so a case reads which ones an engine
	// compiles and ends.
	programs func() programHost

	// compactorEstate stands between the Gitlet compactor and the router's
	// code seam it lists and proposes through ([gitletcompact.Options.Estate]),
	// nil for none, so a case about the compaction-behind alarm can show a
	// repository at the pack bound without pushing two thousand packs.
	compactorEstate func(gitletcompact.Estate) gitletcompact.Estate

	// homeSeams stands between a Gitlet node's home change work and the
	// router's code seam and Gitlet's chain builder
	// ([gitlethome.Options.Estate], [gitlethome.Options.Chains]), nil for none,
	// so a case about the merge-rate alarm can show a queue asked past its
	// capacity without an hour of rounds.
	homeSeams func(gitlethome.Estate, gitlethome.Chains) (gitlethome.Estate, gitlethome.Chains)

	// committerPublisher stands between a data node's committer and the code
	// log's write authority ([gitlet.CommitterOptions.Publisher]), nil for
	// none, so a case about the busy alarm can hold the first batch at its
	// publish and fill a repository's queue.
	committerPublisher func(gitlet.Publisher) gitlet.Publisher
	// resumeGate wraps the gate the sandbox coordinator resumes through
	// ([Engine.turnGate]), nil for the node's admission as it stands, so a case
	// can refuse a resume on a condition it cannot produce on demand.
	resumeGate func(sandbox.TurnGate) sandbox.TurnGate
	// controlHandler wraps each seat's sandbox control handler
	// ([Engine.prepareSeatSandbox]), nil for none, so a case can wait on that
	// handler returning, never on the queue's whole in-flight count, which
	// every other attachment's handlers move too.
	controlHandler func(queue.Handler) queue.Handler
	// wrapQueue stands between the engine and the queue it opened, nil for none,
	// so a case can refuse or hold a publish. Before anything reads the queue:
	// put in place of a running engine's, it races with the engine's loops. What
	// it answers must keep every method of the queue it is handed, since the
	// engine asks for more than [queue.EventQueue] holds ([domainHost]).
	wrapQueue func(queue.EventQueue) queue.EventQueue

	// mirrorSeams stands between a Gitlet node's mirrors and the options they
	// are built with ([mirror.Options]), nil for none, so a case about the
	// mirror alarm can show a target refusing every dial and a clock it moves.
	mirrorSeams func(mirror.Options) mirror.Options
}

// New assembles an engine.
//
// Config errors surface HERE, before anything is dialled or claimed: a node
// booting on a bad config and discovering it at the first turn has already
// told its peers it owns seats. The error is named for the one deferred
// failure path below, which adds a lost broker connection's cause to
// whatever step failed.
func New(ctx context.Context, opts Options) (_ *Engine, err error) {
	if opts.Bootstrap == nil {
		return nil, fmt.Errorf("engine: no bootstrap config")
	}
	// Tier A's own rules, held here and not only at the loader, which
	// validates only a file: a bootstrap built in code or edited after loading
	// (`crewlet run`'s flag overrides) arrives unchecked, and a broken rule
	// fails later as another problem (`coordination.type: local` over a
	// clustered stream runs every member as a fleet of one). It NORMALIZES in
	// place, deliberately: what the rules check is what this engine runs.
	if err = opts.Bootstrap.Validate(); err != nil {
		return nil, fmt.Errorf("engine: the bootstrap config (Tier A) is invalid: %w", err)
	}
	// The keyring first: everything below derives from it (per-run token
	// issuers, the state logs' signatures, the secret store, the company
	// document a peer fetches), and building it opens nothing, so a node
	// without a usable one is refused with nothing to unwind.
	cipher, err := openCipher(opts.Bootstrap)
	if err != nil {
		return nil, err
	}
	// The sign-in and entry keys, from the keyring [config.Secrets.Keyring]
	// decodes (openCipher has just proved it): what makes a model's sign-in id
	// and entry id the same on every node and across restarts.
	ring, err := opts.Bootstrap.Secrets.Keyring()
	if err != nil {
		return nil, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	plans := harness.FleetPlans(ring.Derive)
	// The estate's envelopes: every request this node's router sends is signed
	// and every reply verified, and a data node answers its peers under the
	// same ones ([estateEnvelopes]).
	envelopes, err := estateEnvelopes(opts.Bootstrap)
	if err != nil {
		return nil, err
	}
	// Two more instruction channels the engine serves: the broker's
	// membership, which a member changes through its own system account, and
	// a note to a running turn, which the running node offers as the person
	// who sent it (internal/signedask). The steer desk is built below, once
	// the node is named, since its answer to an unverifiable note names it.
	records, err := recordKeyring(opts.Bootstrap)
	if err != nil {
		return nil, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	wire, err := newBrokerWire(records)
	if err != nil {
		return nil, err
	}
	nodeWire, err := newNodeOrderWire(records)
	if err != nil {
		return nil, err
	}
	// A note waiting on an executor's record, which any node files and reads:
	// sealed in domains of its own, like the scatter's (runsteer.go).
	steerSeals, err := newSteerSeals(records)
	if err != nil {
		return nil, err
	}
	// A code search, which every Gitlet node carries out as the asker it
	// names (codesearch.go).
	codeSearchWire, err := newCodeSearchWire(records)
	if err != nil {
		return nil, err
	}
	// The repair of the damaged repository copies, which every Gitlet node
	// carries out on its own (coderepair.go).
	codeRepairWire, err := newCodeRepairWire(records)
	if err != nil {
		return nil, err
	}
	// The presence channels, a room's and who is using the dashboard: no
	// instruction, sealed all the same because a frame names people (presence.go).
	presenceWire, err := newPresenceWire(records)
	if err != nil {
		return nil, err
	}
	peopleWire, err := newPeopleWire(records)
	if err != nil {
		return nil, err
	}
	// The live relay's: no instruction either, signed because its answers are
	// pushed to a peer's sockets as this node's appliers' work (liverelay.go).
	relayWire, err := newRelayWire(records)
	if err != nil {
		return nil, err
	}
	// A seat's browser screen's: sealed because what it carries is shown to a
	// person as the box's browser (browserscreen.go).
	screenWires, err := screen.NewWires(records)
	if err != nil {
		return nil, err
	}
	// A person's hand-back of a seat's browser: an instruction, which ends
	// their control and puts their note in front of the agent
	// (internal/browser/control).
	inputWires, err := control.NewWires(records)
	if err != nil {
		return nil, err
	}
	// A person's answer to a parked run waits on the run's row in the
	// coordination store and reaches the resumed run as their words: sealed
	// like every instruction (internal/sandbox, answerseal.go).
	answers, err := sandbox.NewAnswerSeal(records)
	if err != nil {
		return nil, err
	}
	// What carried each session of a run on, kept in the run's leads beside its
	// record for a later brief to a session that may lack its own to tell
	// again. An answer's words are among it, told as that person's, so it is
	// sealed like the answer, in a domain of its own (internal/sandbox,
	// leadseal.go).
	leads, err := sandbox.NewLeadSeal(records)
	if err != nil {
		return nil, err
	}
	// The completion poll's cadence, checked whether or not this node ever runs
	// a sandbox: an apply can bring it its first ([checkSandboxPollInterval]).
	if err = checkSandboxPollInterval(opts.SandboxPollInterval); err != nil {
		return nil, err
	}

	// Everything that can fail with nothing open comes first: the telemetry
	// receiver, the bridge and this node's identity resolve above the backends,
	// as [Engine.startCore] does with its node-id read. Below them each failure
	// would return past an already open store and broker, and the store is
	// exclusive to one process, so the next attempt would contend with the
	// corpse. The receiver is built before the sandbox runtime, which takes it:
	// one built after the first apply leaves every run launched in between
	// exporting nowhere, silently.
	environ := opts.Environment
	if environ == nil {
		environ = config.EnvSource{}
	}
	// Every URL a box dials back to the engine, read once and refused together
	// ([ReadBoxURLs], which `crewlet llm doctor` reports too). One set and
	// unusable is a deployment that asked for the feature and would get none,
	// silently inside a box the engine never hears from again: a receiver
	// endpoint the exporter could not use, a bridge whose minted endpoints all
	// failed (every executor run's tool calls failing, the run rescued as
	// incomplete), a Gitlet base handing every checkout a clone that dials
	// nowhere.
	boxURLs := ReadBoxURLs(getenv(environ))
	if err = boxURLs.Refusal(); err != nil {
		return nil, fmt.Errorf("engine: a URL a box dials back to the engine: %w", err)
	}
	// The bridge: a fleet mints on one node and may verify on another, so every
	// node derives its key from the fleet's keyring. Its base is the bridge URL
	// [ReadBoxURLs] read.
	material, err := tokenMaterial(opts.Bootstrap)
	if err != nil {
		return nil, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	// Every token below is on the fleet's time, the engine's FleetTime()
	// before the engine is built: its offset is the clock's the beat measures.
	fleetTime := newFleetClock()
	onFleetTime := fleetTime.clock(time.Now)
	mint := newEventMint(fleetTime, opts.Metrics, time.Now)
	bridge := opts.Bridge
	if bridge == nil {
		if bridge, err = mcpbridge.Build(boxURLs.Bridge.URL, material,
			opts.BoxHostURL, onFleetTime); err != nil {
			return nil, fmt.Errorf("engine: tool bridge: %w", err)
		}
	}
	// Same key material, different domain, built here for the bridge's reason.
	otel := opts.OtelReceiver
	if otel == nil {
		otel, err = sandbox.BuildOtelReceiver(getenv(environ),
			material, opts.BoxHostURL, onFleetTime)
		if err != nil {
			return nil, fmt.Errorf("engine: sandbox telemetry: %w", err)
		}
	}
	// A coding box's git credential, the third per-run token beside the
	// receiver's and the bridge's, in a domain of its own and built here for
	// their reason: the launching node mints it and whichever Gitlet node its
	// box dials verifies it. Built on every node whatever its roles.
	boxTokens, err := host.NewBoxTokens(material, onFleetTime)
	if err != nil {
		return nil, fmt.Errorf("engine: box tokens: %w", err)
	}
	// A check's box's, likewise. EVERY node verifies it, Gitlet built or not:
	// a box route on a node serving none of it tells a box why only once its
	// token verifies (api.CodeSurface.VerifyBox).
	checkTokens, err := host.NewCheckTokens(material, onFleetTime)
	if err != nil {
		return nil, fmt.Errorf("engine: check tokens: %w", err)
	}

	// The mode and the incarnation, resolved once. An unset mode is normal. The
	// incarnation is minted here, not at the lease, because the node's
	// admission carries it and a second mint would be a second identity for one
	// process; it owns every lease this process holds for itself (the seat
	// host's presence, seats and duties). The node id is resolved once too, so
	// two copies cannot disagree about what this node is called.
	mode := opts.Mode
	if mode == "" {
		mode = statelog.ModeNormal
	}
	nodeID, err := config.ResolveNodeID(opts.Bootstrap, nil)
	if err != nil {
		return nil, err
	}
	process := opts.Process
	if process == "" {
		process = incarnation.New(nodeID)
	}
	if node, _, ok := incarnation.Split(process); !ok || node != nodeID {
		return nil, fmt.Errorf("engine: %q is no process of node %q, whose leases it would hold", process, nodeID)
	}
	steers, err := newSteerDesk(nodeID, records, idsHeld(opts.Metrics))
	if err != nil {
		return nil, err
	}

	// This process's tool sessions, the last thing that can fail with nothing
	// open: every phase offering tools serves them to its harness through a
	// socket in this directory, and a TMPDIR long enough to put the socket past
	// the platform's unix socket path bound is refused HERE, naming TMPDIR,
	// rather than at every seat's first phase as a bind error naming no
	// setting. It is a directory, so the one thing above with something to
	// remove: this guard removes it until the engine's own failure path,
	// armed below, takes over.
	var sessions *toolsession.Host
	if sessions, err = toolsession.NewHost(); err != nil {
		return nil, fmt.Errorf("engine: the directory every seat's tools are served "+
			"to its harness from: %w", err)
	}
	sessionsHanded := false
	defer func() {
		if !sessionsHanded {
			_ = sessions.Close()
		}
	}()

	// Only what this engine OPENED does it close. A caller-supplied set keeps
	// its lifetime and must be complete ([Backends.Complete]).
	backends := opts.Backends
	ownsBackends := false
	if backends != nil {
		if err = backends.Complete(); err != nil {
			return nil, err
		}
	} else {
		// Assigned, not `opened, err :=`, which would shadow the err above, the
		// one shape govet cannot tell from the bug its check is on for.
		backends, err = OpenBackends(ctx, opts.Bootstrap, opts.Metrics, queue.WithMint(mint), queue.WithProcess(process))
		if err != nil {
			return nil, err
		}
		ownsBackends = true
		if opts.wrapQueue != nil {
			backends.Queue = opts.wrapQueue(backends.Queue)
		}
	}
	// The replicated estate this node holds, opened before anything can read or
	// copy it, lent backends included: holding is a fact about the node, not
	// about whoever opened its store.
	if err = holdEstate(ctx, backends.Store, opts.Bootstrap); err != nil {
		if ownsBackends {
			backends.Close(ctx)
		}
		return nil, err
	}
	// Which start writes this node's rows, before the first of them: custody, below,
	// writes before the core starts.
	if HoldsEstate(opts.Bootstrap) {
		if err = backends.Store.TakeUsageStart(ctx, nodeID, time.Now()); err != nil { //fleettime:local a row carries its node's clock
			if ownsBackends {
				backends.Close(ctx)
			}
			return nil, err
		}
	}
	// What this node's watched browser screens broadcast, on its own queue.
	screenPublisher, err := screen.NewPublisher(screen.PublisherOptions{Broker: backends.Queue, Wires: screenWires})
	if err != nil {
		if ownsBackends {
			backends.Close(ctx)
		}
		return nil, err
	}

	if backends.measured != nil {
		backends.measured.Store(fleetTime)
	}
	e := &Engine{
		fleetTime: fleetTime,
		mint:      mint,
		boot:      opts.Bootstrap,
		environ:   environ,
		refusals:  newRefusalLatch(),
		// Set once, before anything reads it: the admission handshake asks it
		// whether this node publishes and whether its broker is a member, and the
		// node is handed this exact value. The bootstrap's accessor parses roles
		// with the validator that refused unknown ones at load and is what the
		// fleet view reads a peer's presence row back through.
		profile:  opts.Bootstrap.Profile(nodeID),
		backends: backends, ownsBackends: ownsBackends, cipher: cipher,
		// A held park notice seals its instant on the mint ([parkNotices.seal]).
		envelopes: envelopes, brokerWire: wire, parkNotices: parkNotices{mint: mint},
		skills: skills.NewRegistry(),
		// On the node's own queue, which without `data` is the publish its
		// custody hands to a data node, so a stateless node's auxiliary spend
		// reaches the history like its phases do.
		auxSpend: auxspend.NewLedger(backends.Queue, mint),
		// Unit-repository reads, on the same queue: every Gitlet node holds data,
		// so its own event store writes them.
		codeReads:           readaudit.New(backends.Queue, mint),
		steers:              steers,
		connectMarks:        newConnectMarks(),
		screenLimits:        screen.NewLimits(nil),
		screenWires:         screenWires,
		screenPublisher:     screenPublisher,
		inputWires:          inputWires,
		codeSearchWire:      codeSearchWire,
		codeRepairWire:      codeRepairWire,
		presenceWire:        presenceWire,
		peopleWire:          peopleWire,
		relayWire:           relayWire,
		answers:             answers,
		leads:               leads,
		dataTurns:           builtin.NewDataTurns(nil),
		folderTurns:         builtin.NewFolderTurns(nil),
		renderState:         renderState{renderTurns: builtin.NewRenderTurns(nil)},
		mcpRetryBase:        opts.mcpRetryBase,
		mcpRelistBase:       opts.mcpRelistBase,
		sandboxOtel:         otel,
		sandboxPollInterval: opts.SandboxPollInterval,
		directoryRefresh:    opts.DirectoryRefresh,
		gitHookArgv:         slices.Clone(opts.GitHook),
		cacheDisk:           opts.cacheDisk,
		gitCores:            opts.gitCores,
		sizedByTheMachine:   sizedByTheMachine(ctx),
		gitMemory:           nodememory.Declared(ctx),
		setMemoryLimit:      opts.setMemoryLimit,
		compactorEstate:     opts.compactorEstate,
		homeSeams:           opts.homeSeams,
		committerPublisher:  opts.committerPublisher,
		fake:                newFakeCell(opts.fakePlay),
		plans:               plans,
		mirrorSeams:         opts.mirrorSeams,
		usageEvery:          opts.usageEvery,
		usageSettled:        opts.usageSettled,
		collectorWait:       opts.collectorWait,
		resumeGate:          opts.resumeGate,
		controlHandler:      opts.controlHandler,
		turns:               node.TurnsAtOnce(opts.Bootstrap.Node.MaxConcurrent),
		cores:               runtime.GOMAXPROCS(0),
		sandboxSeats:        map[string]bool{},
		bridge:              bridge,
		boxTokens:           boxTokens,
		boxGitURL:           boxURLs.Git.URL,
		checkTokens:         checkTokens,
		sessions:            sessions,
		metrics:             opts.Metrics,
		answerBudget:        queue.NewAnswerBudget(answerMeter{metrics: opts.Metrics}),
		deadLetterLedger:    newDeadLetterLedger(backends.Queue, backends.Fleet),
		meets:               meet.NewStore(backends.Fleet),
		objectives:          newObjectives(opts.Metrics),
		mode:                mode,
		incarnation:         process,
		id:                  nodeID,
		orders:              newNodeOrders(),
		nodeWire:            nodeWire,
		starts:              nodestart.Beside(opts.Bootstrap.Store.Path),
		boxOwner: boxOwners{fleet: fleetBoxOwner(ring.Derive(fleetBoxOwnerInfo), nodeID),
			host: &hostEngine{node: nodestart.Beside(opts.Bootstrap.Store.Path)}},
		startedAt: time.Now().UTC(),
		// Before equip, which writes the company's numbers into it, and before
		// node.New, which hands the same value to every seat attachment.
		batch: queue.DefaultBatchOptions(),
		// Before startCore, which threads the nudge into the identity applier: a
		// nil channel would block every send forever on the apply loop.
		directoryNudge: make(chan struct{}, 1),
	}
	e.questionPods = newQuestionPods(e)
	e.boxOwner.admit = e.admitEmailPod
	e.nextStart, e.hasParent = opts.NextStart, opts.HasParent
	e.goesDown, e.closes = opts.GoesDown, opts.Closes
	e.settingsFile, e.askedMode, e.nodeLog = opts.SettingsFile, opts.AskedMode, opts.Log
	// On the engine's clock, which a test may pin after New.
	e.ledger = fleet.NewLedger(e.now)
	e.ledger.OnRunning(e.statusRowsMoved)
	// The claim gate's watch: every log whose health gates admission tells it
	// from its apply loop from boot, and the seat host is built over its gate.
	e.claims = newGateWatch(e.seatsAdmitted)
	// Over the fleet's run records, built here, not with the sandbox runtime:
	// an ingress-only node with no runtime still files a person's note on a
	// run another node launched. Its claims judge a row's hold on the fleet's
	// time, so it is built once the engine reads it.
	e.runSteers = newRunSteers(steerSeals, e.noteRuns(backends.Fleet), backends.Queue).
		claimingIn(ledgerstore.NewFleetCompletions(backends.Fleet)).
		seeingThrough(ledgerstore.NewSeenThrough(backends.Fleet))
	// The desk files on the same records: a turn's box, handed over in the
	// write its launch makes to create the run's record (before any box or
	// harness exists), and every late offer after it (steer.go).
	steers.runs = e.runSteers
	// A wake a run reads takes its message's queued line down (queued.go).
	e.runSteers.telling(e.tookOver)
	e.runSteers.giving(e.gaveOver)
	e.runSteers.weighedIn(&e.intakes)
	// The settles those records take off the path that took end with the node:
	// each asks its store until it answers, no longer than this node's
	// teardown, which is when its store goes. Every take is asked once more as
	// teardown begins, in a window beside the give-backs, never on the stop's
	// allowance (runsteer.go, steerSettleStopBudget).
	e.runSteers.stopWith(e)
	// The Tier A facts the process holds, read once before anything below reads
	// them (the address people and vendors reach this deployment at, this
	// node's admin posture, its Tier A tokens): each is fixed at boot, and the
	// first epoch already composes links on the first and resolves logins on
	// the last.
	e.externalBase = opts.Bootstrap.API.ExternalBase()
	e.webhookBase = opts.Bootstrap.API.WebhookBase()
	e.webhookBaseKey = opts.Bootstrap.API.WebhookBaseKey()
	if opts.Bootstrap.ServesAPI() {
		e.adminPosture = opts.Bootstrap.API.Auth.Admin
	}
	e.tierATokens = make(map[string][]iam.Grant, len(opts.Bootstrap.API.Auth.Tokens))
	for _, token := range opts.Bootstrap.API.Auth.Tokens {
		e.tierATokens[token.ID] = slices.Clone(token.Grants)
	}
	// The event log files an event under every agent it involves, by the agent
	// id the org chart derives for each seat a participant tag names. Only a
	// process holding the chart can say it, so it is the engine's, off the live
	// epoch when each event is written. Installed before anything can publish;
	// an event with no company active is filed under its own agent alone
	// ([store.DB.SetEventSeats]).
	backends.Store.SetEventSeats(func(handle string) (string, bool) {
		return seatAgentID(e.Company(), handle)
	})

	// One runner per engine: its in-process guard is half of what keeps two
	// writers off one third-party app ([setup.Runner.Hold]).
	e.setupRunner = sync.OnceValue(e.newSetupRunner)
	// Built before the first apply that asks it (the boot's); starts nothing
	// until one does.
	e.codeRepos = newCodeReconciler(e.decideCodeRepos)
	// After the engine exists, because the bridge's supervision refiles this
	// engine's registries when a catalogue changes; before equip, which starts
	// the company's shared servers on it.
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())

	// The view of the fleet's data nodes, built before the router that asks it
	// on every request. Building lists nothing: it runs once the boot's failure
	// path is armed below and answers unknown until its first listing
	// (remote.go).
	if e.dataView, err = newDataView(opts.Bootstrap, backends.Coord); err != nil {
		if ownsBackends {
			backends.Close(ctx)
		}
		return nil, err
	}

	// Every node routes the estate: a data node answers from its own copy and
	// asks a peer only while that cannot, a node without `data` asks for
	// everything (router.go). Built before anything publishes, since a tool is
	// handed its facades as soon as a seat is.
	if HoldsEstate(opts.Bootstrap) {
		e.local = newLocalEstate(e)
	}
	if e.router, err = e.newRouter(backends.Queue, nodeID, envelopes); err != nil {
		if ownsBackends {
			backends.Close(ctx)
		}
		return nil, err
	}
	// The executor log's writes the sandbox runtime records through are the
	// router's, so a seat's capture and its turn's end reach the log from a node
	// without `data` too (executorsession.go).
	e.executorLog = e.router.ExecutorWrites()
	// A turn's dispatch reads its conversation through the same router at
	// `linearizable`, so an end another node published is in the copy that
	// answers (conversation.go).
	e.executorHeads = e.router.ExecutorReads()
	// So does a meet, the sessions of the seats it calls (meettopic.go).
	e.executorSessions = e.router.ExecutorReads()
	// A read of a box on another node's host is carried out by that node (it
	// pauses the box a collection reads), so it is signed like every such
	// channel (sandboxhost.go). None without a broker: that node is the whole
	// fleet and every box is its own.
	if backends.Queue != nil {
		if e.boxReads, err = newBoxReads(records, nodeID, backends.Queue,
			e.sandboxCoordinator, idsHeld(e.metrics)); err != nil {
			if ownsBackends {
				backends.Close(ctx)
			}
			return nil, err
		}
		// An ask to seal a kept box deletes the box here, so it is signed too
		// (boxarchiveask.go).
		if e.archiveAsks, err = newArchiveAsks(records, nodeID, e.incarnation, e.archiveSealer,
			e.seatHolder, idsHeld(e.metrics)); err != nil {
			if ownsBackends {
				backends.Close(ctx)
			}
			return nil, err
		}
		// A test of an MCP server where it runs starts a process or dials as the
		// company, so it is signed too (mcpcheck.go).
		if e.mcpChecks, err = newMCPChecks(records, idsHeld(e.metrics)); err != nil {
			if ownsBackends {
				backends.Close(ctx)
			}
			return nil, err
		}
		// A meet's claim takes a seat's slot on its holder, so it is signed
		// too (meetclaim.go).
		if e.meetClaims, err = newMeetClaims(records, e.incarnation, e.decideMeetClaim, e.releaseMeetClaims,
			idsHeld(e.metrics)); err != nil {
			if ownsBackends {
				backends.Close(ctx)
			}
			return nil, err
		}
	}

	// The issue reporter, off until a revision turns it on. Its listener goes on
	// before anything publishes, like the custody listener below.
	e.startIssueReports(opts.Bootstrap, backends)
	if err = e.buildPlatformMail(opts.Bootstrap, backends); err != nil {
		if ownsBackends {
			backends.Close(ctx)
		}
		return nil, err
	}
	if backends != nil && backends.Queue != nil {
		// Every run this node collects, for conversations whose context does not
		// fit (conversationhold.go).
		backends.Queue.AddPublishListener(e.noteConversationRun)
	}

	// A node without `data` hands the data nodes the record of what it did. The
	// custody listener must be in place before anything publishes, as the first
	// turn a restarted node picks off its durable inbox would otherwise escape.
	if !HoldsEstate(opts.Bootstrap) {
		e.custody = observe.NewCustody(backends.Queue)
		backends.Queue.AddPublishListener(e.custody.Listen())
		e.custody.Start(ctx)
	}

	// One failure path for everything below, armed before the first thing that
	// outlives this call and stood down once the engine is the caller's: a
	// discarded engine cannot be asked to stop what it started, and closing only
	// the store and broker beneath it is the mid-batch write [Engine.Stop]
	// avoids. It takes [context.WithoutCancel]: the failure is often the
	// caller's cancellation.
	//
	// The error names a lost broker connection: a step failing because NATS
	// closed a connection for good says only "connection closed", the cause
	// sitting on the queue ([lostDuring]). Read BEFORE the teardown: the closed
	// handler runs on its own goroutine, and after the backends close every
	// connection reads as closed.
	booted := false
	defer func() {
		if booted {
			return
		}
		err = refusedDuring(ctx, backends.Queue, lostDuring(backends.Queue, err))
		// A boot that is cancelled was stopped by what runs the node, so nobody is to wait
		// for it. Said here: the caller has no engine yet to say it to.
		if ctx.Err() != nil && e.away != nil {
			e.StopInstead()
		}
		e.teardown(context.WithoutCancel(ctx))
		log.InfoContext(ctx, "engine_boot_abandoned", "node", nodeID,
			"detail", "this boot left nothing running: the state log, the "+
				"shared MCP children, every duty loop and this node's "+
				"admission are stopped, and any backends this engine opened "+
				"itself are closed")
	}()
	// The sessions are the engine's from here: the failure path removes them.
	sessionsHanded = true
	// What this node logs at error from here on is counted, whatever fails next.
	e.startErrorCount()

	// The first thing that outlives this call, so the failure path stops it if
	// the boot goes no further.
	e.startDataView(ctx)

	// The audit trail before the native backends, whose identity writer and
	// appliers announce through it.
	if err = e.startAuthEvents(ctx); err != nil {
		return nil, err
	}

	// The skill sync is built before the native backends, whose pages applier
	// nudges it post-commit: a nudge with nothing to land on would be lost.
	// Building starts nothing.
	if err = e.newSkillSync(nodeID); err != nil {
		return nil, fmt.Errorf("engine: tool skills: %w", err)
	}

	// This node answers for its own history from the moment it has a store and
	// a broker, in every node and mode (history.go): answering is not publishing.
	if err = e.armHistory(ctx); err != nil {
		return nil, fmt.Errorf("engine: serve the fleet's history: %w", err)
	}
	// And for the notes a person sends its turns, which only this node can hand
	// to them (steer.go).
	if err = e.armSteer(ctx); err != nil {
		return nil, fmt.Errorf("engine: serve notes to running turns: %w", err)
	}
	// And for what its appliers announce (whose inbox moved, what landed in a
	// room, what moved on an artifact and its datastore): relayed to a peer's
	// dashboards while the peer's own copy is out of service, with the follower
	// doing the same for this node's (liverelay.go).
	if err = e.armLiveRelay(ctx); err != nil {
		return nil, err
	}
	// And for who is in each artifact's room, and who is using the dashboard:
	// held for its own sockets and agents and told to its peers (presence.go).
	if err = e.armPresence(ctx); err != nil {
		return nil, err
	}

	// The node's admission, before any publisher; the earliest it can be
	// written, needing only the coordination backend. A node in maintenance mode
	// writes none and withdraws the one a previous process left (maintenance_mode.go).
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.handshake(ctx); err != nil {
		return nil, err
	}

	// Serving before any seat, in every mode: a node restarted into
	// maintenance mode still answers reads; its writers are what
	// [Engine.estateBackend] withholds.
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.serveEstate(ctx); err != nil {
		return nil, err
	}
	// And keeping the stateless nodes' events, in every mode: it writes this
	// node's own event log, which no mode holds still.
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.takeCustody(ctx); err != nil {
		return nil, err
	}
	// And the broker's membership, on a member, in every mode: any member may
	// answer a leaf's read of the metadata group or carry an operator's removal
	// of a gone member, and a fleet restarted into maintenance mode is when an
	// operator looks at who its broker still counts.
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.serveFleetBroker(ctx); err != nil {
		return nil, err
	}
	// The lease TTL in force, before anything claims a lease on the seat
	// heartbeat (presence, seats, the mailbox retirement).
	e.leaseTTL = effectiveLeaseTTL(opts.Bootstrap, backends.Coord)
	// Which is as long as the handshake's look for an earlier process's admission can
	// have found that one still present.
	e.goOnSuperseding(ctx)
	// And this node's entry among the nodes away, before anything of the boot that
	// takes long: from here this process answers for the return the one before it owed,
	// and takes orders of its own, in every mode.
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.answerForNode(ctx); err != nil {
		return nil, err
	}
	// And the object store, over the opened backend: every node reads and
	// writes files through it from boot, in any mode.
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.startObjects(ctx, opts.Bootstrap.Store.Path); err != nil {
		return nil, err
	}
	if opts.programs != nil {
		e.programs = opts.programs
	}

	// The core runtime, on every data node and before anything derived from a
	// company: the state log for every registered domain, the node gate and the
	// identity estate. A node with no company still signs people in; only its
	// first PERSON waits for one, since every person holds a human seat
	// (ADR-0032; core.go). It does NOT wait for hydration, which would serve no
	// dashboard and hold the startup probe at the recovery's 503
	// ([Options.Recovered] is called below); seat acquisition waits
	// ([Engine.StateLogHydrated]). A node without `data` starts none of it (no
	// estate for a log, ADR-0025; no sign-in) and reads the directory from a
	// data node ([Engine.startRoutedDirectory]).
	if HoldsEstate(opts.Bootstrap) {
		if err = e.startCore(ctx, opts.Bootstrap); err != nil {
			return nil, err
		}
	} else {
		e.startRoutedDirectory(ctx)
	}
	// The boundary: above is what this node holds, recovered; below is what its
	// company configures ([Options.Recovered]). Logged because a deployment
	// sizes its startup probe by the time from the process's first line to this
	// one.
	log.InfoContext(ctx, "engine_recovered", "node", nodeID,
		"detail", "what this node holds is open and recovered; what its company "+
			"configures (its secret snapshot, sandboxes, Worklet, Doclet and Chatlet, tool "+
			"servers, harness logins) starts next")
	if opts.Recovered != nil {
		opts.Recovered()
	}
	// The secret snapshot before the first epoch, which resolves every ${VAR} as
	// it is built: loaded afterwards, the first epoch would resolve from the
	// environment alone and later ones from the store, so a rotated secret would
	// work on the second apply and not on boot. Below the boundary: it is the
	// company's credentials, its cost grows with how many it keeps, and the
	// startup probe is sized for the store. On every node, one with no company
	// included, because the first apply bringing one builds from it when its own
	// refresh cannot read the store ([Engine.bootSecrets]).
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := e.bootSecrets(ctx); err != nil {
		return nil, err
	}
	// A nil company is the unconfigured node, not a caller's mistake: the store
	// is authoritative at runtime and a fleet's first revision may arrive over
	// the API, so a node runs with no company, serving HTTP, reporting itself
	// unconfigured and holding no seats until the control plane hands it an
	// epoch. A nil epoch means nothing to equip or place, never a panic.
	//
	// Built below the boundary with the rest of what the company configures. A
	// revision that cannot be built exits the boot here, past the probe.
	// THIS NODE'S READINGS OF ITS RUNS, before the sandbox runtime that
	// advances and takes them and the answerer that shows them
	// (executortail.go).
	e.buildRunReadings(ctx)
	var company *Company
	if opts.Company != nil {
		// On the node's registry of sign-ins, as every apply's revision is
		// ([Engine.Apply]): built on none, the boot's entries kept sit-outs in
		// registries the first apply's entries never found.
		company, err = newCompany(opts.Company, e.resolver(), e.plans, e.ledger)
		if err != nil {
			return nil, err
		}
		// Stamped once with the activation the caller says this company came
		// from, zero for none ([stampActivation]).
		stampActivation(company, opts.ActivatedAt)
	}
	// The rest is skipped with no epoch: it is all derived from a company, and
	// the apply bringing the first revision builds it then (the native halves,
	// [Engine.startNativeFor], and the sandbox runtime, [Engine.startSandbox],
	// each before that apply equips).
	if company != nil {
		// Before equip, which hands the artifact tools the boxes of a turn's runs
		// only on a node with the runtime ([ArtifactToolDeps]): an absent
		// dependency is omitted, not registered broken, so equipping first would
		// build a company whose seats could never publish what their executors'
		// runs built.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := e.startSandboxFor(ctx, company); err != nil {
			return nil, fmt.Errorf("engine: sandbox: %w", err)
		}
		// And the boxes a cell this company no longer runs left here before the
		// restart, before the poll, which would settle a job still running in one.
		e.takeUpLeftBoxes(ctx, company.Config)
		// Before equip too, likewise: the Worklet, Doclet and Chatlet tools are
		// registered only where their halves exist.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := e.startNative(ctx, opts.Bootstrap, company); err != nil {
			return nil, err
		}
		// Not the projects, containers or declared repositories here: they follow
		// the published company through [Engine.followCompany], which the end of
		// this constructor runs, stamped with the activation the company was
		// applied from.
		// Equipped before published: a turn can start the instant the epoch is
		// current, and one finding an empty registry would run a seat with no
		// tools at all.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := e.equip(ctx, company); err != nil {
			return nil, err
		}
		// The configured credential bundles last, on Apply's rule: every step
		// above can still fail the boot, and a failed boot must leave no login in
		// a state directory the next epoch's seats share. Before the epoch is
		// current, so its first model call finds the login
		// ([Company.restoreBundles]). Below the boundary: a restore can wait on
		// the shared login's lock, which a startup probe sized for the store
		// knows nothing of.
		company.restoreBundles(ctx)
		company.warnAncestorFiles(ctx)
	}
	e.installEpoch(ctx, company)

	// Before the node, which registers every seat's mailbox through it on its
	// first walk, and after the lease TTL, which a retirement claims a seat for.
	if e.mailboxes, err = e.buildMailboxes(backends, nodeID); err != nil {
		return nil, fmt.Errorf("engine: seat mailboxes: %w", err)
	}
	n, err := node.New(node.Config{
		Queue:     backends.Queue,
		Coord:     backends.Coord,
		Mailboxes: e.mailboxRegistry(),
		// The node ID is stable across restarts; the owner is this INCARNATION,
		// minted once above: a restarted process reusing its owner id would be
		// indistinguishable from the one that died and inherit leases it never
		// renewed, and two owners under one node id look like a second process.
		// Every lease this process holds for itself is under e.incarnation; the
		// one exception is the mailbox retirement's, which claims a seat lease
		// as a separate party and must lose to this host ([Engine.buildMailboxes]).
		NodeID: nodeID,
		Owner:  e.incarnation,
		// Read fresh through the epoch, never bound to the starting company: an
		// apply replaces the seat set, and a captured method value would keep
		// claiming seats a deleted role no longer has and never claim a new one.
		Seats: func() []placement.Seat { return e.Company().Seats() },
		// A seat attached before its tools' copy of the records caught up would
		// answer "there is no such item", which a seat ACTS on (files the
		// duplicate, tells a person their link is dead). So a node that is behind
		// keeps its seats and claims nothing new until caught up
		// ([Engine.StateLogHydrated]): on a data node every log whose health
		// gates admission, and for each natively run half a copy the estate's
		// router says serves it. Never in a maintenance mode, where this host
		// still runs for the presence it renews ([Engine.seatsAdmitted]). Asked
		// through the claim gate's watch, which records a refusal so the gate's
		// opening asks the host for a pass instead of waiting a tick
		// (admission.go).
		SeatsAdmitted: e.claims.gate,
		// The other direction: admission withholds new work from a node merely
		// behind; this gives back work held by a node that can no longer ROUTE
		// its seats' calls (no sound copy of its own, a presence view unknown
		// and stale past [statelog.FloorCacheStale]). A WRONG copy is no reason
		// to shed: it goes out of service ([localEstate.For]) and the seats stay,
		// answered by a sound data node. Two gates because the remedies differ
		// ([Engine.SeatsServiceable]).
		SeatsServiceable: e.SeatsServiceable,
		BrokerLink:       e.BrokerLink,
		Profile:          e.profile,
		// What this node is doing, advertised on every heartbeat: only the node
		// running a seat knows its in-flight count and drain state, and /health
		// answers for whichever node served the request, so behind a load
		// balancer a refresh would tell a different story each time.
		Status: e.nodeStatus,
		// On a Gitlet node, what its git cache gives its background work, beside
		// the status and never in it: what every Gitlet node places a
		// repository's maintenance by ([estate.Router.Maintainer]), so a beat
		// whose status read overran must still say it ([Engine.gitBackground]).
		GitBackground: e.gitBackground(),
		// What the seats are spread over the nodes by: what each one's runs use of a
		// machine on average, and what this one has room for.
		Loads: e.seatLoads,
		Room:  e.seatsRoom,
		// Which roles the company needs, off the current epoch: git only where it
		// hosts code, so a fleet declaring roles without git is not told nobody
		// serves it until it matters.
		RoleNeeded: e.roleNeeded,
		// Each new epoch its presence is claimed at, on which this node's status
		// record is written at once rather than on the writer's next tick: until
		// then every reader counts nothing of this node's
		// ([Engine.statusRecordClaimed]). And one that has started takes work from
		// here on, so it is no node away any more ([awayKept.joined]).
		PresenceClaimed: e.presenceClaimed,
		Turn:            e.mailboxTurn,
		// The agents that work in boxes here and that nobody else would take.
		Keeps: e.seatsKept,
		// Before the mailbox opens and after it closes (node.Config). A seat
		// mid-detached-run has its runs recovered and mail parked before anything
		// can deliver to it, and a seat a person PAUSED is held before its inbox
		// is attached, so placement moving it here does not deliver the mail it
		// holds: the release on the node it left dropped that node's hold with the
		// attachment (seatpause.go).
		SeatReady: func(ctx context.Context, s placement.Seat, lease coord.Lease, inbox queue.Attachment) error {
			return e.prepareSeat(ctx, s, lease.Epoch, lease.Owner, inbox)
		},
		SeatDone: e.releaseSeat,
		// WHICH NODE HELD THE SEAT WHEN (seatplacement.go).
		SeatPlaced: func(ctx context.Context, s placement.Seat, lease coord.Lease) {
			e.publishSeatPlacement(ctx, s, seatPlaced(nodeID, lease))
		},
		SeatReleased: func(ctx context.Context, s placement.Seat, lease coord.Lease, reason seat.ReleaseReason) {
			e.publishSeatPlacement(ctx, s, seatReleased(nodeID, lease, reason))
		},
		// A seat that starts admitting turns re-checks at once what was refused
		// for want of one: an answer whose resume the preparation inherited waits
		// on this, not the next renew ([Engine.mayResumeAnswer]). By handle,
		// because an owed answer is filed under it ([sandbox.Coordinator.Readmit])
		// and the hook gets the whole seat ([node.Config.SeatAdmitted]).
		SeatAdmitted: func(_ context.Context, s placement.Seat) {
			e.readmitResumes(waitOwnership, s.Handle)
			// A seat now held here is measured for a review after the quiet
			// window: its previous holder may not have lived to ask.
			e.kickAccessReviews(s.Handle)
		},
		// A SEAT RUNS UP TO ITS CAP OF TURNS, one per conversation, read
		// fresh so an apply that changes the cap moves the next admission.
		SeatTurns: e.seatRunCap,
		// A seat whose turn has ended re-checks what was refused for the turns
		// running ([node.ErrSeatFull], [node.ErrConversationBusy]): an answer by
		// turn that arrived mid-turn is the seat's next turn ([Engine.admitResume]).
		SeatTurnEnded: func(handle string) {
			e.readmitResumes(waitSeatTurns, handle)
		},
		LeaseTTL:      e.leaseTTL,
		SweepInterval: opts.sweepEvery,
		// The host's ceiling, from Tier A, per NODE (a fleet's is N times this).
		// Passed unresolved: zero is an absent key and node.New turns it into the
		// default, so the number lives in one place (node.DefaultMaxConcurrent).
		MaxConcurrent: opts.Bootstrap.Node.MaxConcurrent,
		// The company's coalescing knobs, live: an apply writes through this and
		// every seat attachment reads it.
		BatchOptions: e.batch,
	})
	if err != nil {
		return nil, fmt.Errorf("engine: node: %w", err)
	}
	// Armed here, started in Start. The watchdog stands down permanently the
	// first time no watched duty is live, and the host is not live until
	// node.Start runs it, so building it here and starting it there is the only
	// ordering that watches anything. At the host's own TTL, the lease its seats
	// are held under ([seat.Watchdog] argues the two are one number): asked of
	// the host, which resolved it, not e.leaseTTL.
	e.watchSeats(n.Host())
	// And the broker, whose death ends the process through the same exit as soon
	// as there is a watchdog to end it ([Engine.watchBroker]).
	e.watchBroker(ctx, backends.death)
	e.node = n
	e.dispatch = e.buildDispatcher(opts, backends)
	// And what its running turns hold from Gitlet's expiry: the expiry asks
	// every seat holder, so this node must answer before its host claims its
	// first seat (codeholds.go).
	if err = e.armCodeHolds(ctx); err != nil {
		return nil, err
	}
	// And the live output of the executors' boxes it launched, likewise
	// (executortail.go).
	if err = e.armExecutorTails(ctx); err != nil {
		return nil, fmt.Errorf("engine: serve executors' live output: %w", err)
	}
	// And the browsers of the seats it holds, which only it can show
	// (browserscreen.go).
	if err = e.armBrowserScreens(ctx); err != nil {
		return nil, fmt.Errorf("engine: serve seats' browsers: %w", err)
	}
	// And what a relaunch of its seats' turns would be launched on, which its
	// own bench decides (relaunchtarget.go).
	if err = e.armRelaunchTargets(ctx); err != nil {
		return nil, err
	}
	// And whether one of its parks holds the inbox of a seat it holds, which
	// only its process knows (parkheld.go).
	if err = e.armHeldParks(ctx); err != nil {
		return nil, err
	}
	// And a meet's call to the seats it holds, whose room and claims are its
	// own (meetclaim.go).
	if err = e.armMeetClaims(ctx); err != nil {
		return nil, err
	}
	// And what a hold on one of them does to its meets (meethold.go).
	e.startMeetHolds(ctx)
	// And the boxes on its host, which no other node can reach (sandboxhost.go),
	// and the asks to seal the ones it keeps (boxarchiveask.go).
	if err = e.armSandboxHost(ctx); err != nil {
		return nil, err
	}
	if err = e.armArchiveAsks(ctx); err != nil {
		return nil, err
	}
	// And the tool bridge of the executor runs its seats launch, wherever a
	// box's call lands (bridgefleet.go).
	if err = e.joinBridgeFleet(ctx, opts.Bootstrap); err != nil {
		return nil, fmt.Errorf("engine: serve the tool bridge to the fleet: %w", err)
	}

	// THE LIMITS RECORD'S WATCH, in every mode: it publishes nothing, and a
	// maintenance node's API still refuses what the company is withheld
	// (withheld.go), which an unread record would answer 503 for the whole
	// window. Its first answer is awaited below, beside the pauses'.
	holdRead := e.startCompanyHold(ctx)
	// AND THE STOP OF EMAIL'S, likewise in every mode, so that whoever asks this node why
	// the company has no email is told.
	e.watchEmailStop(ctx)
	// And the backup service, for whoever asks this node for one.
	if err = e.buildBackups(); err != nil {
		return nil, fmt.Errorf("engine: backups: %w", err)
	}

	// Everything below this line publishes, and a maintenance-mode node starts
	// none of it (duties, scheduler, change feeds, notifications, retention).
	// The node above is not one: [Engine.Start] starts it in every
	// mode, its seat host renewing PRESENCE (membership, not work), and what
	// would publish through it is withheld where decided: the host claims no
	// seat unless the mode publishes ([Engine.seatsAdmitted]) and no surface
	// gets a writer ([Engine.writers]). One gate rather than a condition per
	// loop, as a forgotten publisher breaks the exclusion; it is the LAST thing
	// in the constructor, so a later loop cannot start by accident.
	if !e.mode.Publishes() {
		// WHAT IT IS, IT SAYS IN EVERY MODE, beside its presence: whoever takes a
		// server out, keeps fewer copies of the logs or moves the files waits for
		// each node that runs to say so.
		e.startStatusRecords(ctx)
		log.InfoContext(ctx, "maintenance_mode_started",
			"mode", e.mode, "node", nodeID, "incarnation", e.incarnation,
			"detail", "the broker and the coordination estate are up and no "+
				"publisher is: no seats, no duties, no scheduler, no change "+
				"feed, no object repair or collection and no write routes")
		// The engine is the caller's from here, so the guard stands down and
		// [Engine.Stop] ends it. This return is a success: a maintenance node
		// unwinding itself would take down what the files' move is made from.
		booted = true
		return e, nil
	}

	// Every mailbox a wake travels through, before anything below can send one:
	// each seat's inbox and priority lane, and the inbound edge's durable. Both
	// streams drop what is published to a subject no consumer covers, and the
	// scheduler, change feeds and notification router publish the moment they
	// start, so mailboxes made after them lost a boot's first wakes (a feed
	// replaying a person's message). The wake queue ([Engine.wakes]) backstops a
	// seat whose create the broker refused, not the boot path. Best effort per
	// seat as everywhere; the inbound edge's is fatal, like the router's own
	// subscribe ([Engine.ensureInboundMailbox]).
	if e.node != nil {
		e.node.EnsureMailboxes(ctx)
	}
	if e.Company() != nil {
		if err := e.ensureInboundMailbox(ctx); err != nil {
			return nil, fmt.Errorf("engine: %w", err)
		}
	}
	// Which seats a person paused, read before the seat host claims anything
	// ([Engine.Start] runs it), so the first mail this node is handed meets a
	// node that knows. Bounded: past its budget the watch keeps trying and the
	// screening defers until it answers.
	// And whether the company is on hold, within the same one wait.
	budget, endBudget := primeBudget()
	e.startSeatPauses(ctx, budget)
	e.awaitCompanyHold(ctx, holdRead, budget)
	endBudget()
	// Where this node can start a box, probed now and kept: what its status
	// record tells the Models page.
	e.startRunnerProbe(ctx)
	// What this node does of the company's email, which is nothing while it has none.
	if opts.Mail != nil {
		e.email.world = opts.Mail.asked(e)
	}
	if opts.email != nil {
		opts.email(e)
	}
	e.startEmail(ctx)
	e.tryKeptLogins(ctx)
	e.startHostLogins(ctx)
	// Every sign-in's plan, read with no model call, so no call is a probe.
	e.startPlanReads(ctx)
	// The retries people asked for, applied as every node hears them.
	e.startModelRetries(ctx)
	e.startDeviceSignIns(ctx)
	// The model checks people ask for, each run on this node's time.
	e.startModelChecks(ctx)
	// What this node's MCP servers list, published, and every node's, watched:
	// the catalogue a per-agent server's tools reach.
	e.startMCPListings(ctx)
	// What the machine under this node is doing, measured from now on.
	e.startMachineMeter(ctx)
	// What this node says of its servers, models, runners, machine and host: its
	// status record beside its presence.
	e.startStatusRecords(ctx)
	// What this node raises of itself where it runs no state log: the alarm
	// table a data node evaluates on its retention heartbeat.
	e.startLocalAlarms(ctx)
	// How each server is, answered to a server's page on any node, and the
	// restarts people asked for, applied as every node hears them.
	e.startMCPInstances(ctx)
	e.startMCPRestarts(ctx)
	// The tests people ask for, of the servers this node runs.
	e.startMCPChecks(ctx)
	// Who each agent is at the apps the company connected, for the events of
	// those apps that this node takes.
	e.startModuleAccounts(ctx)
	// Last, because its fleet-singleton duty is claimed under the node's own
	// incarnation.
	if err := e.startSandboxWaiter(ctx); err != nil {
		return nil, fmt.Errorf("engine: sandbox waiter: %w", err)
	}
	e.startBoxMeter(ctx)
	e.startMaintenance(ctx)
	// And this node's own turns at the harness memory that waits, whichever node
	// holds that duty.
	e.startHarnessTurns(ctx)
	// The core's duties (the log's own trim, the identity estate's) and this
	// node's usage publisher, on every publishing data node, company or not: a
	// fleet nobody configured still writes its identity log, and without the
	// trim a domain's log grows to its ceiling, where appends are refused. A
	// node without `data` runs no core. After the node exists: each duty is
	// claimed under its incarnation, and one run before the lease existed would
	// run on every node at once.
	e.startCoreDuties(ctx)
	// And its own backups, of all of the above.
	if err := e.startBackupSchedule(ctx); err != nil {
		return nil, fmt.Errorf("engine: backup schedule: %w", err)
	}
	// And the native half's (the trash reaper, chat's horizon) where native
	// halves exist; an unconfigured node has none, and the apply bringing its
	// first company arms them ([Engine.startNativeFor]). The live token meters
	// are [Engine.Start]'s, after the host runs ([Engine.startBudgetReports]).
	e.startNativeDuties(ctx)
	// And the object store's collector, behind the same gate: each pass pins the
	// estate with a barrier, and deletes files a move may be copying.
	e.startNativeCollector(ctx)
	// And the refill of a broker copy that lost messages, behind it too.
	e.startCopyRefills(ctx)
	// And what the whole fleet has one value of, whose holder writes its record.
	e.startFleetSettings(ctx)
	// And whoever is to go from the fleet for good, whose holder has the state logs count it no more.
	e.startNodeRemovals(ctx)
	// A fleet singleton too: two nodes reconciling one third-party app at once
	// can each create an identity for one seat, and no later pass can detect or
	// repair that.
	e.startIntegrations(ctx)
	// And the atlas's read of those integrations' vendors, a singleton on its
	// own cadence (ADR-0129).
	e.startAtlasCollect(ctx)
	e.startAtlasWake(ctx)
	e.startScheduler(ctx)
	// Beside the scheduler, the other producer of a seat's own work; it reads
	// the company every pass, so no apply re-arms it.
	e.startPickups(ctx)
	// And the sweep that hands delegated requests back to people.
	e.startDelegatedSweep(ctx)
	// And the flow duty, held where the live projection is (ADR-0162).
	e.startFlowDuty(ctx)
	// And the watch duty, held where the flow duty is.
	e.startWatchDuty(ctx)
	// And what every node's machine did, kept by one of them.
	e.startMachineHistory(ctx)
	// Before notifications, because a feed publishes onto the inbound edge the
	// service consumes: started after, changes committed in between would reach
	// the record and wake nobody.
	e.startNativeFeeds(ctx)
	// Before notifications too, which hand it every page change they hear
	// ([Engine.startSkillSync]).
	e.startSkillSync(ctx)
	if err := e.startNotifications(ctx, e.Company()); err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	// The source after them, because a connected knowledge base's source is read
	// off the wiring startNotifications just built. This is the boot walk; an apply
	// calls the same for every later epoch.
	e.reconcileSkills(e.Company())

	// What follows a published company, last: the same list an apply runs,
	// through [Engine.followCompany], so the two paths publishing a company
	// cannot disagree about what follows one. Boot brings most of it up by its
	// own route, so this is mostly a safety net, but the tracker's projects and
	// the knowledge containers have no other route at boot: here a company
	// booted on an activated revision is charted.
	e.followCompany(ctx, e.Company())
	booted = true
	return e, nil
}

// buildDispatcher wires the dispatcher once, at construction, never per
// delivery. The node runs one consume loop per seat, so every attached seat can
// be inside Dispatch at once; assigning the shared dispatcher's fields on the
// way in is a data race whatever the values, and survives testing because they
// are the same on every call.
func (e *Engine) buildDispatcher(opts Options, backends *Backends) *Dispatcher {
	d := opts.Dispatch
	if d == nil {
		d = &Dispatcher{}
	}
	if d.Conditions == nil {
		runs := opts.SandboxRuns
		if runs == nil {
			// Read live, never bound here: this runs once in New, and where the
			// first sandbox company arrives by apply there is no coordinator yet,
			// so deliveries would be screened as though no run could exist and a
			// seat with a job running would take new turns beside it.
			runs = e.sandboxSeatRuns
		}
		d.Conditions = e.conditionsFor(runs)
	}
	if d.Ledgered == nil {
		d.Ledgered = inbox.Ledgered
	}
	if d.Turn == nil {
		d.Turn = e.runTurn
	}
	if d.Prompts == nil {
		// Read off the live epoch per dispatch: buildDispatcher runs before
		// startNotifications, so a captured registry would be the empty boot one
		// and every merge would supersede nothing for the process's life.
		d.Prompts = e.notifyPrompts
	}
	if d.Parties == nil {
		// Live registry, likewise: a reply offered to a parked run is labelled by
		// who wrote it, as its trigger was.
		d.Parties = e.liveParties
	}
	if d.Park == nil {
		d.Park = e.park
	}
	if d.Pause == nil {
		d.Pause = e.holdInbox
	}
	if d.HoldSandbox == nil {
		// Live, as Answer below: the coordinator may arrive by apply.
		d.HoldSandbox = e.holdSandboxSeat
	}
	if d.Beside == nil {
		d.Beside = e.beside
	}
	if d.Room == nil {
		d.Room = e.takeRoom
	}
	if d.SealedWaits == nil {
		d.SealedWaits, d.SealedBehind, d.SealedOver = e.waitForSealed, e.behindSealed, e.sealedOver
	}
	if d.Intake == nil {
		d.Intake = e.intake
	}
	if d.Started == nil {
		d.Started = e.noteStarted
	}
	if d.Meet == nil {
		d.Meet = e.dispatchMeet
	}
	if d.SetAside == nil {
		d.SetAside = e.setAside
	}
	if d.HoldAside == nil {
		d.HoldAside = e.holdAside
	}
	if d.Budget == nil {
		d.Budget = e.budgetPark
	}
	if d.Provider == nil {
		d.Provider = e.providerPark
	}
	if d.FleetEmpty == nil {
		d.FleetEmpty = e.fleetEmptyPark
	}
	if d.Failure == nil {
		d.Failure = e.failureHold
	}
	if d.FailureCleared == nil {
		d.FailureCleared = e.failureCleared
	}
	if d.Held == nil {
		d.Held = e.conversationHeld
	}
	if d.Answer == nil {
		// Live, as the conditions above: bound here, a node whose sandbox arrived
		// by apply would offer no reply to any parked run for the process's life.
		d.Answer = e.answerParkedRun
	}
	if d.ReviewSettled == nil {
		d.ReviewSettled = e.AccessReviewSettled
	}
	if d.DelegatedRequests == nil {
		d.DelegatedRequests = e.readDelegatedRequests
	}
	if d.StandingEmails == nil {
		d.StandingEmails = e.standingEmails
	}
	if d.StaleWakes == nil {
		d.StaleWakes = e.dropStaleWakes
	}
	if d.Observe == nil {
		d.Observe = e.observe
	}
	if d.Settled == nil {
		d.Settled = e.settleWaiting
	}
	if d.Idle == nil {
		d.Idle = e.nudgeRouter
	}
	if d.DeadLettered == nil {
		d.DeadLettered = e.reportDeadLetter
	}
	if d.Gone == nil {
		d.Gone = e.deliveryGone
	}
	if d.Identify == nil {
		// Live epoch at the moment of the panic: an apply can remove the seat
		// after the dispatcher is built.
		d.Identify = func(handle string) (string, string) {
			return seatIdentity(e.Company(), handle)
		}
	}
	// The completion ledger is the fleet's: a redelivery landing on a peer must
	// find the record or the turn runs twice, so it lives on the coordination
	// store. What a conversation's next turn is told of earlier ones is the
	// fleet's too: the executor log, replicated to every data node and read by
	// the turn's dispatch (conversation.go). Not nil-checked: [New] refuses
	// Backends without a fleet.
	if d.Completions == nil {
		d.Completions = ledgerstore.NewFleetCompletions(backends.Fleet)
	}
	if d.SeenThrough == nil {
		d.SeenThrough = ledgerstore.NewSeenThrough(backends.Fleet)
	}
	if d.Dropped == nil && e.runSteers != nil {
		d.Dropped = e.runSteers
	}
	return d
}

// Start brings the engine up.
//
// The long-lived loops run on a DETACHED context: the seat host derives its
// heartbeat and sweep loops from it, so on a signal context leases stop
// renewing at SIGTERM, before the drain, and peers claim seats this node still
// runs turns on. STOP ends an engine; ctx's end counts only while the node
// starts. The first placement pass runs acquire hooks inline with no total,
// and the caller's shutdown begins only once Start returns, so ctx ending
// during the start begins the host's drain at once ([node.Node.BeginDrain],
// on [Engine.stopping]'s allowance): the pass claims nothing more. The start
// begins with the capture stamp's write, so ctx ending there is a stop too,
// with no presence claimed, and no node started where the stamp is unwritten.
func (e *Engine) Start(ctx context.Context) error {
	cutDone := make(chan struct{})
	stopCut := context.AfterFunc(ctx, func() {
		defer close(cutDone)
		e.node.BeginDrain(seat.WithStopBudget(context.WithoutCancel(ctx), e.stopping()))
	})
	err := e.recordCaptureStamp(ctx)
	unrecorded := err != nil
	if !unrecorded {
		err = e.node.Start(context.WithoutCancel(ctx))
	}
	// A drain already begun is waited for, so a Start returning after its context
	// ended returns with the host draining, and the goroutine Start began ends
	// inside Start: left running, its presence give-back could still ask the
	// store the caller's teardown is closing.
	if !stopCut() {
		<-cutDone
	}
	if unrecorded && ctx.Err() != nil {
		log.InfoContext(ctx, "engine_start_stopped", "node", e.selfNode(), "error", err.Error(),
			"detail", "stopped while recording this node's capture stamp version, before it "+
				"claimed presence")
		//nolint:nilerr // A stop, not a failure: it ended the wait for the store, and
		// a node that never started has claimed nothing to give back.
		return nil
	}
	if err != nil {
		return fmt.Errorf("engine: start: %w", err)
	}
	// The issue reporter's sender, on every node: no singleton, each sends what
	// it detected and the fleet's record decides who may.
	e.startIssueSender(ctx)
	// The platform mail sender, on every node that sets it (platformmail.go).
	e.startPlatformMail(ctx)
	// The claim gate's watch, after the host's first pass: it asks the host to
	// sweep again once a refused pass can be answered, and before the host runs
	// there is none to have been refused. Detached like the host (admission.go).
	e.startAdmissionWatch(ctx)
	// The live token meters, which the dashboard's header pushes from. After the
	// host is running: the first frame is published at once onto the queue
	// node.Start starts, and a backend requiring Start refuses a publish before
	// it, which would lose that frame and leave every dashboard ignorant of the
	// budget for a whole interval. Detached like everything here
	// ([Engine.startBudgetReports]).
	e.startBudgetReports(ctx)
	// And what waits in the inboxes of the seats this node holds, after the host:
	// it reads the seats the host claimed (inboxreport.go).
	e.startInboxReports(ctx)
	// A person's message queued behind a busy seat, shown as queued (queued.go).
	// After the host: it answers whether this node runs the seat.
	e.startWaitingWatch(ctx)
	// The access reviews, armed with every seat this node holds: a review a node
	// did not live to ask for is asked for by whoever holds the seat now.
	reviews := newAccessReviews(context.WithoutCancel(ctx), e.checkAccessReviews)
	e.accessReviews.Store(reviews)
	reviews.kick()
	// The auxiliary-spend ledger's timer, detached on the meters' cadence
	// (coalesce.FlushInterval). Calls before it wait in their buckets for its
	// first tick, and [Engine.teardown] flushes what is left.
	e.auxSpend.Run(context.WithoutCancel(ctx))
	// And the reads ledger's, likewise.
	e.codeReads.Run(context.WithoutCancel(ctx))
	// After the host is running, detached like the host. Before it every watched
	// duty reads as not live and the watchdog stands down for the process's
	// life, looking exactly like a healthy armed one. The precondition is
	// CHECKED, because the failure is silent: a stood-down watchdog is
	// indistinguishable from outside until a node wedges and is never
	// restarted. [Engine.Stop] disarms it.
	if e.watchdog != nil {
		if _, live := e.node.Host().Beat(); !live {
			log.WarnContext(ctx, "watchdog_not_armed",
				"detail", "the seat host is not running yet, so the watchdog would "+
					"stand down permanently; this node will not end itself if it wedges",
				"hint", "start the watchdog after node.Start, not before")
		} else {
			e.watchdog.Start(context.WithoutCancel(ctx))
		}
	}
	// Printable before a company exists: an unconfigured node did start, and a
	// log saying so only once a revision lands would make the state an operator
	// most needs to recognise look like a boot that hung.
	company := e.Company()
	name := "(unconfigured)"
	if company != nil {
		name = company.Config.Name
	}
	log.InfoContext(ctx, "engine_started", "company", name,
		"seats", len(company.Seats()), "configured", company != nil)
	// And into the audit log, which an operator reads days later. Not on an
	// unconfigured node: the event names the company, and "(unconfigured)" would
	// be a company by that name in every listing grouping on it.
	if company != nil {
		e.publishLifecycle(ctx, events.New(
			types.OrgStarted{OrgName: company.Config.Name}, tracing.TraceOf(ctx)))
	}
	// And what of this node is not what its last start found, for whoever reads why
	// something broke (nodechanges.go).
	e.sayWhatChanged(ctx)
	e.takeOrders(ctx)
	return nil
}

// publishLifecycle puts what this node did into the audit event log (its start,
// its stop, a backup of its own schedule's), best effort and unattributed to any
// seat: the envelope's source is this node, which tells one member's from
// another's. On a bound of its own ([lifecycleContext]), never a step of the
// stop's allowance.
func (e *Engine) publishLifecycle(ctx context.Context, ev *events.Event) {
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	if err := e.publishOwn(ctx, ev); err != nil {
		log.WarnContext(ctx, "lifecycle_event_not_published", "type", ev.Type,
			"error", err.Error(),
			"detail", "the audit log has no line for it; the engine log does")
	}
}

// publishOwn is [Engine.publishLifecycle] for a caller that acts on whether it landed.
func (e *Engine) publishOwn(ctx context.Context, ev *events.Event) error {
	if e.node != nil {
		ev.Source = e.node.ID()
	}
	publishCtx, cancel := lifecycleContext(ctx)
	defer cancel()
	return e.backends.Queue.Publish(publishCtx, topics.Event(ev.Type), ev)
}

// lifecyclePublishBudget bounds the publish of one lifecycle event: a node's
// start or stop, a seat's spawn or release. Five seconds, the JetStream client's
// request timeout for a publish with no deadline: a stream silent that long
// will not acknowledge in any stop grace, and the loss is an audit-log line.
//
// Never a step of the stop's allowance ([seat.StopBudget]), the coordination
// store's: the event stream is replicated apart and can lose quorum alone, and
// an unacknowledged publish waits out any deadline it is handed (which switches
// the client's five seconds off), so it would spend the time every lease
// give-back needs.
const lifecyclePublishBudget = 5 * time.Second

// lifecycleContext is what a lifecycle event is published on: ctx without its
// cancellation, bounded by [lifecyclePublishBudget] and nothing else.
//
// Free of ctx's cancellation because the event records something already
// happened (the node started or was told to stop, the seat was taken or let
// go): a caller that gave up on what follows has not taken that back, and a
// release's context is routinely one a shutdown has already ended.
func lifecycleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), lifecyclePublishBudget)
}

// Drain is the first half of a graceful stop: this node stops taking work, lets the turns
// already running finish, and hands its seats back, some once a run in a box here is over
// ([Engine.keepSeats]). Every backend stays open; [Engine.Stop] is the half that closes them.
//
// Split from Stop for the HTTP surface, which comes down between the halves: /health and
// /ready are what an orchestrator reads while turns finish, and both read the broker and
// coordination store the teardown closes. Once: later calls wait for the first. Bounded by
// ctx ([node.Node.Drain]), whichever call's ends first, and by a word not to wait
// ([NodeOrder.Now]), and past them by [lifecyclePublishBudget] for the stop's announcement
// ([lifecycleContext]). Its seats given back, it waits for the tool calls their executor runs
// still had running ([mcpbridge.Bridge.AwaitCalls]), which write through what the teardown closes.
func (e *Engine) Drain(ctx context.Context) {
	// One allowance for every lease the stop gives back, from its first
	// ([Engine.stopping]).
	ctx = seat.WithStopBudget(ctx, e.stopping())
	// A DRAIN THAT WAS ORDERED has no bound of its own: whoever stops the node while
	// it runs waits for it here, for as long as they let it.
	defer context.AfterFunc(ctx, e.orders.hurry.say)()
	e.drainOnce.Do(func() {
		// Before anything that can block, so every surface refuses new work from
		// the moment the drain was decided, not whenever the seat host reaches it
		// (the announcement below is a broker round trip).
		e.shuttingDown.Store(true)
		// On the fleet's record for as long as it takes no work, beside the drain. A node
		// that stops because it can't go on is to be started again, and what runs it stops
		// one that isn't.
		reason := coord.AwayStop
		if e.FatalCause() != nil {
			reason = coord.AwayRestart
		}
		e.away.drains(reason, e.now().UTC())
		// First of what does block. The drain and teardown reap MCP trees, join
		// goroutines and wait on turns indefinitely, which an armed watchdog
		// would take for the wedge it exists to end; exiting mid-drain abandons
		// the seat release that makes it graceful and costs every peer a full TTL
		// of dark seats.
		if e.watchdog != nil {
			e.watchdog.Stop()
		}
		// Before the edge answers draining: a redelivery asked into a draining
		// edge fails, and a vendor may count it toward switching the hook off.
		e.stopWebhookEdge()
		// NO NEW EMAIL AND NO NEW STEP OF ONE, from the drain's first moment too: another
		// node takes them. A step in hand has its time beside the wait for turns below,
		// since the teardown has none for it ([StopLimit]).
		emailLeft := e.leaveEmail()
		// No apply runs on a stopping node: one past this point would restart
		// what the drain and teardown end (the scheduler and its duty, passes
		// handed to loops that are gone, the inbound edge). The drain waits out
		// an apply already running (quick, on the cancelled context) and refuses
		// later ones. Here because it is the one gate that sees an apply arriving
		// over the STREAM from a peer, which the API's drain gate never does.
		// Before the announcement below, so the company it names is the one this
		// node stops on.
		e.applying.Lock()
		e.stopped = true
		e.applying.Unlock()
		// A draining node asks no review: its seats are about to be held
		// elsewhere, whose admission checks them.
		e.accessReviews.Load().stop()
		// Announced where the stop is decided, not completed: the drain's far end
		// would not survive a second interrupt or the supervisor's kill grace
		// running out, and the audit log must not lose that this node was told to
		// stop. Beside the drain, not in front, joined before it returns: a
		// stream that will not acknowledge holds the announcement for its whole
		// bound ([lifecyclePublishBudget]), time the presence give-back the drain
		// begins with need not wait out.
		var announced sync.WaitGroup
		if company := e.Company(); company != nil {
			ev := events.New(types.OrgStopped{OrgName: company.Config.Name},
				tracing.TraceOf(ctx))
			announced.Go(func() { e.publishLifecycle(ctx, ev) })
		}
		if rt := e.sandbox.Load(); rt != nil {
			// A collection waiting on another node's host is one of the turns the
			// drain waits for.
			rt.coordinator.LeavePeerReads()
		}
		// The sessions of the direct jobs this node launched are saved beside the
		// wait for turns, not after: the stop usually takes such a job with its
		// container, unit or host, its relaunch continues its newest save, and the
		// wait for turns is time already spent. Joined before the drain returns,
		// so the teardown closes nothing a save writes through; bounded by its own
		// wait (the sandbox package doc's "A save as its node drains"), which a word
		// not to wait leaves it: a turn cut short goes on from what is saved here.
		saved := make(chan struct{})
		go func() {
			defer close(saved)
			if rt := e.sandbox.Load(); rt != nil {
				rt.coordinator.SaveHosted(ctx)
			}
		}()
		wait, waited := e.UntilHurried(ctx)
		defer waited()
		e.node.Drain(wait)
		// The calls its seats' runs still had running, once every seat is given
		// back: each to its record before the teardown closes what it records
		// through.
		e.bridge.AwaitCalls(wait)
		announced.Wait()
		awaitDrainSaves(ctx, saved)
		awaitEmail(wait, emailLeft)
		e.away.at(coord.AwayDrained, "")
	})
}

// awaitDrainSaves waits for the drain's saves ([Engine.Drain]) to end, saying
// so first where they have not, as the bridge's wait for its calls does: a
// drain that holds a node's stop says what it waits on.
func awaitDrainSaves(ctx context.Context, saved <-chan struct{}) {
	select {
	case <-saved:
		return
	default:
	}
	log.InfoContext(ctx, "executor_session_saves_draining",
		"detail", "the sessions of this node's direct jobs are still being saved as it drains; "+
			"waiting for each to pass its spool, for at most the drain save's wait")
	<-saved
}

// ShuttingDown reports whether a drain has begun: true from the first moment of
// [Engine.Drain], never false again. The HTTP surface refuses new work on it
// and /health and /ready report it; deliberately not the seat host's own
// draining flag, which is set once the drain reaches the host.
func (e *Engine) ShuttingDown() bool { return e.shuttingDown.Load() }

// Stop drains, unless [Engine.Drain] already has, and shuts down. The drain
// first is the difference between a restart that resumes cleanly and one that
// redelivers half-finished turns: it stops claiming, hands back every seat and
// waits for in-flight handlers before anything closes. Once, like the drain: a
// second call (a failed start's cleanup after the ordinary one) waits for the
// first and does nothing more ([Engine.stopOnce]). One that hangs once the drain
// is over ends the process ([Engine.Closing]).
func (e *Engine) Stop(ctx context.Context) {
	e.Drain(ctx)
	e.stopOnce.Do(func() {
		e.teardown(ctx)
		log.InfoContext(ctx, "engine_stopped")
	})
}

// stopping is the allowance this node's stop gives its leases back on
// (presence, seats, the sandbox taker lease, duties, loop holds, MCP listings
// and status record), built once by the drain or a failed boot's teardown,
// whichever comes first ([seat.StopBudget] says why one allowance). Its size is
// [seat.StopAllowance] of the lease TTL less the share reserved for withdrawing
// the admission ([Engine.admissionShare]).
//
// Not the lifecycle events, custody flush, last auxiliary spend or usage flush:
// they carry records on a stream, what they cannot publish is lost or waits for
// the next start, and a stream that will not acknowledge must not spend the
// time the coordination store is owed ([lifecyclePublishBudget]), so each keeps
// its own bound. Nor the admission, which has no lapse.
func (e *Engine) stopping() *seat.StopBudget {
	e.stopBudgetOnce.Do(func() {
		e.stopBudget = seat.NewStopBudget(
			seat.StopAllowance(e.LeaseTTL()) - e.admissionShare())
	})
	return e.stopBudget
}

// tearingDown is the stop's allowance ([Engine.stopping]), and the moment the
// teardown begins: every give-back no stop's context reaches still in flight
// becomes a step of the stop at this instant ([Engine.stepOnceTornDown]), and
// the signal is said with the instant as its cause ([teardownAt]).
//
// The teardown and not the drain, because the drain's wait for running turns
// has no bound and nothing ends the loops that hold until the teardown does: a
// pass finishing during that wait is ordinary, its time its own, not the
// seats' the drain gives back at the end. A failed boot reaches the teardown
// too and begins it the same way.
func (e *Engine) tearingDown(ctx context.Context) *seat.StopBudget {
	b := e.stopping()
	at := time.Now()
	e.giveBacks.begin(ctx, b)
	e.teardownSignal()
	e.beginTeardown(teardownBegan{at: at})
	return b
}

// teardownSignal is done once the teardown has begun ([Engine.tearingDown]).
func (e *Engine) teardownSignal() context.Context {
	e.teardownOnce.Do(func() {
		e.teardownBegun, e.beginTeardown = context.WithCancelCause(context.Background())
	})
	return e.teardownBegun
}

// tornDown is why the engine is going down once its teardown has begun, and nil
// until then.
func (e *Engine) tornDown() error { return context.Cause(e.teardownSignal()) }

// teardownBegan is the teardown signal's cause: the instant the teardown
// began, which a bound counted from it reads ([teardownAt]) rather than the
// moment its watcher was scheduled, later on a loaded node.
type teardownBegan struct{ at time.Time }

func (teardownBegan) Error() string { return "engine: the teardown has begun" }

// teardownAt is the instant the teardown signalled by begun began, and false
// where begun has not ended or ended without saying when: the zero instant,
// which a bound counted from it has long passed.
func teardownAt(begun context.Context) (time.Time, bool) {
	var b teardownBegan
	if !errors.As(context.Cause(begun), &b) {
		return time.Time{}, false
	}
	return b.at, true
}

// stepOnceTornDown is ctx for a give-back no stop's context reaches — a
// hold's, given back on the context it was taken on ([holdLeases]) — and the
// call that ends it, which the caller defers until the give-back returns.
//
// The give-back is a step of the stop's allowance from the moment the teardown
// begins (at once if it has) and is cut when the allowance runs out, its cause
// a [stopAllowanceSpent]; before that it keeps ctx's own bound. Counted from
// the teardown's start, not the give-back's, because the teardown waits for
// it: one still running then is time the stop spends (against a vanished
// store, a client's whole request timeout), while one finished during the
// drain's wait spent nothing the stop is owed.
func (e *Engine) stepOnceTornDown(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	g := e.giveBacks.add(ctx, cancel)
	return ctx, func() {
		e.giveBacks.end(g)
		cancel(nil)
	}
}

// tornDownGiveBacks are the give-backs [Engine.stepOnceTornDown] holds. The
// teardown makes each one in flight a step of the stop IN ITS OWN CALL
// ([tornDownGiveBacks.begin]): a watcher woken by the signal began the step
// when it was scheduled, so on a loaded node the cut came that much past the
// allowance, every give-back's wake latency spent on the stop's clock.
type tornDownGiveBacks struct {
	mu       sync.Mutex
	begun    *seat.StopBudget
	inFlight map[*tornDownGiveBack]struct{}
}

// tornDownGiveBack is one give-back: what cuts it, and once it is a step of
// the stop, what ends the step and stops the cut.
type tornDownGiveBack struct {
	cancel context.CancelCauseFunc
	stop   func() bool
	end    context.CancelFunc
}

// stopAllowanceSpent is the cause a give-back is cut with when the stop's
// allowance runs out, naming the deadline its step was given.
type stopAllowanceSpent struct{ deadline time.Time }

func (s *stopAllowanceSpent) Error() string {
	return "engine: the stop's allowance ran out at " + s.deadline.UTC().Format(time.RFC3339Nano)
}

// add holds a give-back made on ctx and cut by cancel, a step of the stop at
// once where the teardown has begun.
func (t *tornDownGiveBacks) add(ctx context.Context, cancel context.CancelCauseFunc) *tornDownGiveBack {
	g := &tornDownGiveBack{cancel: cancel}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.begun != nil {
		g.arm(ctx, t.begun)
		return g
	}
	if t.inFlight == nil {
		t.inFlight = map[*tornDownGiveBack]struct{}{}
	}
	t.inFlight[g] = struct{}{}
	return g
}

// begin makes every give-back in flight a step of b, from now, on the
// teardown's ctx.
func (t *tornDownGiveBacks) begin(ctx context.Context, b *seat.StopBudget) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.begun != nil {
		return
	}
	t.begun = b
	for g := range t.inFlight {
		g.arm(ctx, b)
	}
}

// end lets g go: its step, where it was one, ends with it.
func (t *tornDownGiveBacks) end(g *tornDownGiveBack) {
	t.mu.Lock()
	delete(t.inFlight, g)
	stop, end := g.stop, g.end
	t.mu.Unlock()
	if stop != nil {
		stop()
	}
	if end != nil {
		end()
	}
}

// arm makes g a step of b from now, cut when the allowance runs out. The step
// keeps ctx's values and none of its ending: it is the allowance's to end, and
// a teardown's caller has often given up already. The caller holds the lock.
func (g *tornDownGiveBack) arm(ctx context.Context, b *seat.StopBudget) {
	step, end := seat.StopStep(seat.WithStopBudget(context.WithoutCancel(ctx), b))
	deadline, _ := step.Deadline()
	g.end = end
	g.stop = context.AfterFunc(step, func() { g.cancel(&stopAllowanceSpent{deadline: deadline}) })
}

// LeaseTTL is the seat lease TTL in force on this node (a stop's bounds are
// fractions of it, and the live projection holds a run's ending for it): the
// one resolved at boot, or — for a boot that failed before it was resolved —
// the shipped one, which is what a lease it took would carry.
func (e *Engine) LeaseTTL() time.Duration {
	if e.leaseTTL > 0 {
		return e.leaseTTL
	}
	return seat.SeatLeaseTTL
}

// teardown stops everything a node started, in the one order that is correct.
// One implementation for [Engine.Stop] and [New]'s failure path, for
// [core.shutdown]'s reason: a half-built engine leaks what a built one does
// (apply loops, MCP process trees holding the company's credentials, an
// admission saying "this process may be publishing"). Not here is what only a
// running engine does: disarm the watchdog, announce the stop, drain. Nil-safe
// and never-started-safe: the boot path reaches it with any suffix of this
// list undone, and with no node where the failure preceded [node.New].
func (e *Engine) teardown(ctx context.Context) {
	// Held to its limit from here where nothing before it was ([Engine.Closing]),
	// a boot's that failed included.
	e.Closing(ctx)
	defer e.stopGuard.end()
	// The stop's one allowance, the drain's if there was one
	// ([Engine.stopping]), and from here the one a hold given back by a loop
	// stopped below is charged to ([Engine.tearingDown]).
	ctx = seat.WithStopBudget(ctx, e.tearingDown(ctx))
	// The backup schedule and its copies' loop told at once and joined last
	// ([Engine.waitCopies]), so a copy either is in ends beside the rest of the stop
	// rather than after it.
	for _, l := range []*loop{e.backupLoop, e.copyLoop} {
		if l != nil {
			l.cancel()
		}
	}
	// First, the claim gate's watch, which reads the logs, router and fleet view
	// everything below takes down, and whose one gesture (asking the host for a
	// pass) has nothing left to claim for.
	e.stopAdmissionWatch()
	// Then the trigger that re-derives what a company routes by (the party
	// registry's): a rebuild over vendor wiring already ended would register
	// identities nothing serves.
	e.stopViewTriggers()
	// After the drain: the waiter's keepalive stops a running box being reaped,
	// so stopping it first would start the orphan clock on every in-flight run
	// while turns finish, and the coordinator's taker lease, held through the
	// drain while its keeps upload, is given back on this allowance once the last
	// has ended.
	e.stopSandbox()
	// The routers of busy seats' held inboxes, once the coordinator that starts
	// them has stopped.
	e.stopRouters()
	// And the watches over its seats' waits, which answer through the same
	// coordinator.
	e.stopRunWaits()
	e.stopWaitingWatch(ctx)
	e.stopNotifications(ctx)
	e.stopMaintenance()
	e.stopHarnessTurns()
	// The native half's duties before the core's, in the order the halves come
	// down below: the chat prune publishes into a log the core's trim is
	// deciding how far to purge, as does this node's usage publisher (not a
	// duty, but it writes the usage log the trim counts).
	e.stopChatRetention()
	// The workers of agents' email, cut in whatever the drain didn't wait out: their checks
	// spend, which the ledgers' last flush below has to carry, and they write a log the
	// trim is deciding how far to purge.
	e.stopEmail()
	// Every writer of a row this node's usage day counts, before the usage
	// publisher's last flush, or what they write after it waits for a next start
	// and is dropped from the fleet's history on a node that never restarts: the
	// scheduler (a late fire records a dispatch), Gitlet
	// (files each git read of a `visibility: unit` repository in the reads
	// ledger), the two ledgers' last flush once their producers stopped, and the
	// custody keeper (its settles make a stateless node's rows count).
	e.stopScheduler()
	e.stopPickups()
	e.stopDelegatedSweep()
	e.stopFlowDuty()
	e.stopWatchDuty()
	// Before the trim below, as the native half's duties are: it writes the Advisor's log.
	e.stopMachineHistory()
	e.stopFleetSettings()
	e.stopNodeRemovals()
	// Gitlet's git surface with them, not with the publishers further down (the
	// committer and the estate subject, which it still stops before): its git
	// reads are answered for peers on this node's git lane until its cache
	// stops, and each read of a unit's repository is one this day counts. Its
	// client requests are already finished or cut by the API's listener, closed
	// before this teardown, so what stops here is the cache those reads are
	// answered from; a peer's later read is answered unready and its walk asks
	// the runner-up ([Engine.stopGitletHost]). Before the ledgers' last flush:
	// no read is filed after its cache stops.
	e.stopGitletHost(ctx)
	// Before the custody flush below, which carries a node without `data` its
	// records: the two at once, on one budget ([Engine.stopLedgers]).
	e.stopLedgers(ctx)
	// Leaving the group, not only ending the pass: the attachment would keep
	// taking batches until the queue closes. Before backends.Close, which closes
	// the store the keeper writes and the broker it settles against.
	e.stopKeeper(ctx)
	e.stopUsage()
	e.stopRetention()
	e.stopLocalAlarms()
	e.stopIdentityDuties()
	e.stopBudgetReports()
	e.stopInboxReports()
	// Before the node's stop detaches the inboxes: an alarm firing into a
	// client that is closing would log a release it could not make.
	e.stopBudgetParks()
	e.stopProviderParks()
	e.stopSealedWaits()
	// And the pause watch, for the same reason: a resume landing on a
	// client that is closing would lift a hold on nothing.
	e.stopSeatPauses()
	e.stopCompanyHold()
	e.leaveEmailStop()
	// The code-retention duty, whose every pass publishes purge steps and
	// re-declarations on the code log: a pass running past the withdrawal below
	// would append to a log a capacity coordinator may be sealing. Before
	// [Engine.releaseDuties] too: its loop claims the duty afresh every turn, so
	// one running past the release takes it straight back.
	e.stopCodeRetention()
	// The reconcile of code.repos, which runs beside the applies that ask for it
	// and publishes a record for every changed repository ([codeReconciler]):
	// the one in flight is ended and the next boot reconciles.
	e.stopCodeRepos()
	// The object store's collector, whose every pass pins the estate with a
	// barrier on the log of each domain a declared table names
	// ([Engine.startNativeCollector]), for the code-retention duty's two
	// reasons (an append once the admission is gone; a loop taking its duty
	// straight back past the release). Before the native runtime below, whose
	// tracker reader it reads the references through.
	e.stopObjectCollector()
	// The trash reaper, for the collector's reasons: its passes purge through the
	// domains' own publishers and its loop claims its duty afresh every turn.
	// Before the native runtime below, whose knowledge store they purge through.
	e.stopTrashReaper()
	// What this node publishes for its peers: the committer (a record for every
	// batch of pushes a peer proposes) and the estate subject (writes and
	// linearizable reads routed here). The committer before the subject it is
	// asked on: withdrawing the subject cancels answers in flight, so a queued
	// proposal would be answered with its own cancellation, a final failure for
	// a push that may yet land. Stopped first, the committer answers queued
	// proposals "not serving" (the asker takes them to the runner-up) and
	// finishes the batch in flight ([Engine.stopCommitter]). Gitlet's git
	// surface stops before both, above: its pushes and syncs publish through
	// them.
	e.stopCommitter(ctx)
	e.stopServingEstate(ctx)
	e.stopRunnerProbe()
	e.stopHostLogins()
	e.stopModelRetries()
	e.stopPlanReads()
	// This node's MCP listings' publisher, now its servers are down, and its
	// status record's writer, whose rows describe them (what each wrote is
	// removed once the seats are given back, below), and its instances no longer
	// answered.
	e.stopStatusRecords()
	e.stopMachineMeter()
	e.stopMCPListings()
	e.stopMCPInstances(ctx)
	e.stopMCPChecks(ctx)
	e.stopMCPRestarts()
	e.stopModuleAccounts()
	// A sign-in session this node runs ends as failed, its record saying why, so
	// the person starts again on a node that is up.
	e.stopDeviceSignIns()
	// A check this node runs ends saying the node stopped, likewise.
	e.stopModelChecks()
	// After the drain and every loop that publishes, which is what the admission
	// says: the key means "this process may be publishing" and keeps the files'
	// move from its last pass while this node runs
	// ([Engine.stillStoring]). Every loop above that appends to a log
	// (usage, trim, identity duties, code retention, the code.repos reconcile,
	// the collector's barriers, the trash reaper, Gitlet's syncs and proposals,
	// the committer, routed writes) stops before it is withdrawn;
	// withdrawing while a seat finished a turn or a duty published would tell the
	// move the opposite of the truth.
	e.stopSuperseding()
	if err := e.withdraw(ctx); err != nil {
		log.WarnContext(ctx, "admission_not_withdrawn", "err", err,
			"detail", "until a process of this node starts again, moving the company's files to another "+
				"store takes it for one that may still write, and doesn't finish")
	}
	e.stopIntegrations()
	e.mintFindings.stop()
	e.stopAtlasCollect()
	e.stopAtlasWake()
	// An offer read for a tab asks one too.
	e.offers.stop()
	// Once every tool, pass and collection that asks one has ended.
	e.stopPrograms()
	// After the integration loop, which runs the passes asking for a
	// re-activation: disarming first would let a pass arm one more on a node that
	// is shutting down.
	e.republish.stop()
	// After every duty loop above stopped and waited out its tick, so no tick of
	// this node runs once a peer can take the duty and no turn can claim one once
	// it is given back.
	e.releaseDuties(ctx)
	// Before the native backends, whose pages its walk reads, and before
	// backends.Close, which closes the broker its nudge listens on.
	e.stopSkillSync(ctx)
	e.stopServingFleetBroker(ctx)
	e.stopServingNodeOrders(ctx)
	// Before backends.Close, with more at stake: the apply loops and the indexer
	// write, and an apply landing after the close would fail its transaction
	// mid-batch and leave the cursor ahead of the rows it describes. The native
	// half first (feeds, index, search answerer, all reading what the logs
	// write), then the core, whose logs are the last thing standing; its view
	// triggers ended at the top.
	e.stopNative(ctx)
	// Before backends.Close, which closes the store an answer reads: a peer's
	// question mid-teardown is declined rather than read from a closing file.
	e.stopHistory(ctx)
	// Likewise: a note answered `accepted` by a tearing-down node is one no round
	// will read.
	e.stopSteer(ctx)
	// Presence, whose leaves must reach the fleet while the broker is there.
	e.stopPresence(ctx)
	// The live relay's follower and answerer, on the same broker.
	e.stopLiveRelay(ctx)
	// A run's live output, read from boxes this node is about to stop driving,
	// and a peer's read of a box on its host.
	e.stopExecutorTails(ctx)
	// A watch of a seat's browser, whose hub goes with the seat.
	e.stopBrowserScreens(ctx)
	// What a relaunch of a seat it holds would be launched on, which it is about
	// to stop holding.
	e.stopRelaunchTargets(ctx)
	// Whether one of its parks holds a seat's inbox, likewise.
	e.stopHeldParks(ctx)
	// And a meet's call to them, and what a hold does to their meets.
	e.stopMeetClaims(ctx)
	e.stopMeetHolds()
	e.stopSandboxHost(ctx)
	e.stopArchiveAsks(ctx)
	// The bridge's relay, whose exchanges serve sessions this node is about to
	// stop holding.
	e.stopBridgeFleet(ctx)
	// The settles of takes whose answers were lost, once nothing is left to lose
	// one (the drain ended the turns, the sandbox's resumes and the bridge's
	// relay are stopped) and while the coordination store they write is there.
	// Each loop made its last attempt in the window the teardown opened as it
	// began, over within steerSettleStopBudget of that (the ledgers' flush above
	// covers it where that flush spends its own bound); waited out here, having
	// spent none of the allowance the later give-backs are owed.
	e.runSteers.waitSettles()
	e.stopIssueSender()
	e.stopPlatformMail()
	// Then the core, last thing standing (see stopNative above) but for a
	// snapshot's or backup's copy still running ([Engine.waitCopies], below).
	e.stopCore()
	if e.node != nil {
		e.node.Stop(ctx)
	}
	// After the seats are released, with the broker still there: until a seat
	// lease is given back Gitlet's expiry reads this node among the holders, and
	// a holder that stops answering first costs a pass its expiry (codeholds.go).
	e.stopCodeHolds(ctx)
	// The browser screens' publisher, after the seats' release closed their
	// hubs: each watched hub handed its sender a `closed` to tell its
	// followers, and the close sends every one a sender has not yet sent
	// before it ends them, with the broker still there. None on a boot that
	// failed before New built it.
	if e.screenPublisher != nil {
		e.screenPublisher.Close(context.WithoutCancel(ctx))
	}
	// Beside it, the following of who controls its seats' browsers, the seats'
	// release having closed their hubs and their jobs' controls: it waits for
	// the run's ends they handed it, with the store still there.
	e.stopBrowserControls(ctx)
	// What this node published of itself (MCP listings, status record) is
	// removed together on what the give-backs left of the allowance: nothing
	// counts either since the presence went, and a removal running out of it
	// leaves them to the sweep and the bucket's age ([Engine.removeMCPListings],
	// [Engine.removeStatusRecord]). Together, so the time they overlap is charged
	// once, and with them its last word among the nodes away, now it runs nothing.
	var removals sync.WaitGroup
	removals.Go(func() { e.removeMCPListings(ctx) })
	removals.Go(func() { e.removeStatusRecord(ctx) })
	removals.Go(func() { e.leaveAway(ctx) })
	removals.Wait()
	// After the seats are released, so a per-role child is normally already gone.
	// The backstop for the rest: a stdio server is a process TREE holding a seat's
	// credentials, and one left behind outlives the engine that vouched for it.
	e.stopSharedServers(ctx)
	// After everything that announces through it, before the broker its final
	// flush publishes onto is closed, and before the custody flush below.
	e.stopAuthEvents()
	// After every seat and loop that publishes, so their last events are in the
	// buffer, and before the broker closes under the last batch.
	e.stopCustody(ctx)
	e.stopWatchingDataNodes()
	// The loops that copy the store last, whose copy cannot be cut: everything a
	// kill in that wait would lose has gone by now. Before backends.Close, whose
	// store a copy reads and whose broker a snapshot counts the fleet over and a
	// backup lets its trim hold go on.
	e.waitCopies(ctx)
	// Once nothing reads or writes a file any more, as a backup's copy does.
	e.stopFollowingObjects()
	if e.ownsBackends {
		e.backends.Close(ctx)
	}
	// Last, once nothing can run a phase: a phase still serving from the
	// directory would find its socket removed under its harness.
	e.closeSessions(ctx)
	e.stopErrorCount()
}

// closeSessions removes this process's tool-session directory. Nil-safe: a
// boot that failed before making it has none.
func (e *Engine) closeSessions(ctx context.Context) {
	if e.sessions == nil {
		return
	}
	if err := e.sessions.Close(); err != nil {
		// Nothing to retry: the directory holds sockets no process will dial
		// again. Logged so an operator who finds it knows why.
		log.WarnContext(ctx, "tool_sessions_not_removed", "dir", e.sessions.Dir(), "err", err)
	}
}

// custodyStopBudget is how long an orderly stop waits for the broker to take
// the events this node still holds. Ten seconds: many publishes to a broker
// that is up, short enough that a stop with no member reachable is not held
// long; what could not publish is logged as lost.
const custodyStopBudget = 10 * time.Second

// stopCustody flushes and ends the event custody. Nil-safe.
func (e *Engine) stopCustody(ctx context.Context) {
	if e.custody == nil {
		return
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), custodyStopBudget)
	defer cancel()
	e.custody.Stop(bounded)
}

// StallLag is how far behind the worst live watched duty is: the time since its
// last beat, once it has missed one ([seat.Watchdog.Lag]). The watchdog's
// early warning, climbing towards the lease TTL where it fires. Zero means
// every watched duty is on its beat or nothing is watched, the same reading a
// health surface wants for both.
func (e *Engine) StallLag() time.Duration {
	if e.watchdog == nil {
		return 0
	}
	return e.watchdog.Lag()
}

// Node exposes this process's participation in the fleet, for the operator
// surfaces that report which seats it holds.
func (e *Engine) Node() *node.Node { return e.node }

// Incarnation is this process: the node's id and its boot, the owner of its
// presence lease (incarnation.New).
func (e *Engine) Incarnation() string { return e.incarnation }

// Backends exposes the infrastructure this engine runs on, for the API `crewlet
// run` serves beside it in one process: they share one broker and one store,
// two connections to one broker fail independently, and the store is exclusive
// to one process, so a second open would contend with itself.
func (e *Engine) Backends() *Backends { return e.backends }

// Cipher is this node's keyring: the ONE cipher of the process, exposed like
// [Engine.Backends]. `crewlet run` composes the config, secret and sign-in
// surfaces beside the engine and each seals or opens under the keyring built
// from Tier A (the reconciler authenticates a peer's revision under it, and a
// revision sealed under anything else no node could open). Handing them this
// one makes "one keyring" a fact. Never nil on an engine [New] built.
func (e *Engine) Cipher() secrets.Cipher { return e.cipher }

// Recorder is the process's one metrics recorder, or nil, exposed like
// [Engine.Backends]: a subsystem composed beside the engine (the backup service)
// measures something the catalogue declares, and a second recorder would be a
// second set of series. Nil is legal and records nothing.
func (e *Engine) Recorder() *metrics.Recorder { return e.metrics }

// Objectives is the node's service objective meter: what the API's ready
// reports are counted into beside the engine's own recording sites. Never nil
// on an engine [New] built.
func (e *Engine) Objectives() *objectives.Meter { return e.objectives }

// newObjectives builds the node's objective meter over rec, which may be nil:
// the events are then counted into the meter's own ledger alone, and the burn
// alarm still judges them.
func newObjectives(rec *metrics.Recorder) *objectives.Meter {
	// A nil recorder stays a nil interface; wrapped, the meter would call into it.
	if rec == nil {
		return objectives.NewMeter(nil, nil)
	}
	return objectives.NewMeter(rec, nil)
}

// mailboxTurn delivers one inbox partition to a seat: the node's TurnFunc
// ([node.Config.Turn]), which [New] installs and nothing else calls.
//
// Unexported because it is not an entry point: the node calls it only after
// admitting the delivery's turn ([node.Node.AdmitTurn]), so any other caller
// would start a turn the node never admitted (ADR-0063). A turn not arriving by
// the mailbox (a launch's completion, a person's recorded answer) re-enters
// through the sandbox coordinator's resume, which asks the same admission.
func (e *Engine) mailboxTurn(ctx context.Context, handle string, evs []*events.Event) queue.Result {
	return e.dispatch.Dispatch(ctx, handle, evs)
}

// conditionsFor answers the ownership and posture questions for one seat.
func (e *Engine) conditionsFor(executorRows func(string) (bool, bool)) func(string) inbox.Conditions {
	return func(handle string) inbox.Conditions {
		_, owned := e.node.Host().MayStart(handle)
		company := e.Company()
		// One call for both sandbox answers: a park frees a seat and opens a
		// question at once, and separate reads could see the seat between the
		// halves (free, nothing waiting), the delivery this seam exists to catch.
		var heldBySandbox, sandboxAwaitsAnswer bool
		if executorRows != nil {
			heldBySandbox, sandboxAwaitsAnswer = executorRows(handle)
		}
		paused, known := e.pauseOfHandle(handle)
		hold, holdKnown := e.companyHeld()
		return inbox.Conditions{
			// Freshness, not membership: a renew at t proves exclusivity through
			// t+ttl, and a membership snapshot can be a full TTL stale, the window
			// this check exists to close.
			Owned: owned,
			// Off the epoch, not asserted true: a company with no providers.llm has
			// no model registry and every delivery to its seats is held on the
			// inbox until an apply brings one (nomodels.go).
			TurnEngineReady:     company != nil && company.Models != nil,
			SeatHeldBySandbox:   heldBySandbox,
			SandboxAwaitsAnswer: sandboxAwaitsAnswer,
			// The same gate the inbound edge and scheduler read, so a shedding node
			// refuses at every trigger admission, a seat's own inbox included.
			AdmitsTriggers: e.admits(),
			// A person's pause, off this node's watched copy, and whether that copy
			// has been read at all, which differs from "not paused" (seatpause.go).
			Paused:       paused,
			PauseUnknown: !known || !holdKnown,
			// The company's hold, off this node's watched copy of the limits
			// record (companyhold.go).
			Held: hold != nil,
		}
	}
}

// seatFence is the per-round check a turn on this seat runs under: that this
// process still holds its admission grant, where it holds one, and that nobody
// has asked the turn to stop. The second half of the admission:
// [Engine.conditionsFor] asks [seat.Host.MayStart] once on delivery, and a turn
// then runs for minutes as a seat the placement sweep may have handed to a
// peer. The tool loop checks this fence every round ([seat.Host.Fence] says why
// it is on the epoch). A person's pause closes the same fence with
// [turn.ErrStoppedByPerson], ownership first (a seat this node no longer holds
// is the successor's to stop), read off this node's copy every round. The id is
// resolved once at build, since a pause is kept on it; a handle resolving to no
// agent seat is fenced on ownership alone.
func (e *Engine) seatFence(handle string) func() error {
	var owned func() error
	if e.node != nil {
		owned = e.node.Host().Fence(handle)
	}
	seat, seatErr := e.seatID(handle)
	resolved := seatErr == nil
	return func() error {
		if owned != nil {
			if err := owned(); err != nil {
				return err
			}
		}
		if !resolved {
			// No agent seat answers to the handle: no pause to read.
			return nil
		}
		return e.stopFor(seat, handle)
	}
}

// wakes is the queue every producer of a seat's wake publishes through: the
// node's ([node.Node.Wakes]), which confirms the seat's mailbox, its inbox and
// its priority lane, before a wake is sent to it, so a wake published while
// boot or an apply has not made the mailbox yet is retried rather than
// discarded by the stream. An engine built with no node (`crewlet validate`)
// has no mailboxes to confirm and publishes on its queue as it is.
func (e *Engine) wakes() queue.EventQueue {
	if e.node == nil {
		return e.backends.Queue
	}
	return e.node.Wakes()
}

// mailboxConfirmer is what a producer that spends something before it
// publishes (the scheduler's claim of a fire) asks first:
// the node's [node.Node.ConfirmMailbox], so a refusal leaves nothing half
// done. Nil on an engine with no node, which confirms nothing.
func (e *Engine) mailboxConfirmer() interface {
	ConfirmMailbox(context.Context, uuid.UUID) error
} {
	if e.node == nil {
		return nil
	}
	return e.node
}

// park requeues a partition onto the seat's own inbox, republished one at a
// time. A failure part way is reported: the dispatcher acks only on success, so
// a partial requeue is a NAK and the whole partition is redelivered. Same-id
// copies the landed half left are collapsed by the dedupe at the top of the
// next screening, which is why that stage runs before any parking branch.
func (e *Engine) park(ctx context.Context, handle string, evs []*events.Event) (err error) {
	defer origin.Stamp(&err)
	id, err := e.seatID(handle)
	if err != nil {
		return err
	}
	subject := topics.AgentInbox(id)
	// As one unit: a partition holding a person's message returns to the lane
	// whole, siblings with it, not the marked event alone with the rest on the
	// inbox's tail ([queue.Together]).
	for _, ev := range queue.Together(evs) {
		if err := e.wakes().Publish(ctx, subject, ev); err != nil {
			// The seat by name: the subject is a uuid, which tells a reader nothing
			// of which colleague lost their mail.
			return fmt.Errorf("engine: requeue %s onto seat %q (%s): %w",
				ev.Type, handle, subject, err)
		}
	}
	return nil
}

// turnInputFor renders a dispatched [Request] as the loop's own [turn.Input].
//
// A named mapping, not a literal at the call site: every field is one the loop
// cannot derive and degrades silently without (a missing Depth checks the
// delegation cap against zero, a missing Reply skips every delivery gate, so a
// turn closes `done` having answered nobody). A literal drops a field quietly;
// a function with a test does not.
func turnInputFor(req Request, reply turn.Reply) turn.Input {
	return turn.Input{RunID: req.RunID, Depth: req.Depth, Reply: reply}
}

// runTurn is the default turn: build the seat's runner and drive the loop.
func (e *Engine) runTurn(ctx context.Context, req Request) (out turn.Result, err error) {
	defer origin.Stamp(&err)
	// This execution's own identity, settled first so the span, events and tools
	// name the same run. Not the work key (ADR-0017): a trigger that fails
	// without acting is NAK'd and redelivered, so one key runs several times and
	// a run borrowing it would overwrite the attempt it repeats. The dispatch's
	// where there is one ([Dispatcher.Dispatch] mints it so its abandon record
	// names the run this turn publishes under); a Request assembled elsewhere
	// carries none, so one is minted here.
	if req.RunID == "" {
		req.RunID = newRunID()
	}
	// The turn's own span, opened first so every phase, LLM round and tool call
	// is a child and every event carries its id. The dispatcher already restored
	// the trigger's trace onto ctx, so this is a child of the wake.
	ctx, span := tracing.Start(ctx, "engine", "agent.turn",
		attribute.String("crewlet.seat", req.Handle),
		// `turn_id` is the run id, spelled as every event and screen spells it:
		// another name would make a trace query find the dispatch span and neither
		// the resume span nor the box's own.
		attribute.String("crewlet.turn_id", req.RunID),
		attribute.String("crewlet.work_key", req.WorkKey),
		attribute.Bool("crewlet.coalesced", req.Coalesce),
		attribute.Int("crewlet.delegation_depth", req.Depth))
	defer span.End()

	// What woke this turn is what its reads are no older than: every
	// constituent's committing record goes into this node's floors before the
	// first read, so a list read at `session` shows the change the seat was woken
	// for.
	e.observeTriggers(ctx, req.Events)

	// The working indicator, up before anything slow: the prefetch reads a chat
	// thread and searches the knowledge base over the network, work a person
	// already waits through. It raises nothing for a trigger nobody watches a
	// composer for ([chatMetadataOf]), and a nil session's methods are no-ops.
	// Held under the run, not the unit of work: the turn parks on its executor's
	// run, and the resume that rejoins it ([Engine.resumeWorkingStatus]) and the
	// stop that releases it ([Engine.releaseWorkingStatus]) read the row's turn
	// id, this run's (ADR-0017); under the work key neither finds it.
	status := e.beginWorkingStatus(ctx, req.Handle, req.RunID, req.Ask())
	// The messages this turn picked up no longer wait: their queued line has
	// become this turn's working one ([notify.StatusDriver.Begin]), and a wait
	// left behind would bring "queued" back when the turn ends.
	e.settleWaiting(ctx, req.Handle, wakeIDsOf(req.Events))
	// Ended on every path out of this frame, a failed runner build included
	// (it raised an indicator and ran no turn). `working` stays false until a
	// suspension's own ROW says a detached run is coming back, so every other
	// path clears, a redelivered trigger raising a fresh indicator when it runs
	// again ([endWorkingStatus]).
	var working bool
	defer func() { endWorkingStatus(ctx, status, working) }()

	// Pinned once: two epoch reads can straddle an apply, and a turn building its
	// runner from one revision and taking its round caps from the next runs a
	// company that never existed.
	company := e.Company()
	// Before the runner, which needs it: every phase event carries the turn's
	// identity, and a runner without it publishes phases attributed to nobody.
	tel, err := e.describeTurn(ctx, company, req)
	if err != nil {
		// Nothing started, so nothing ended: the dispatcher hands the delivery
		// back rather than recording a turn that never ran.
		return turn.Result{}, err
	}
	// What it came to hold of its seat's emails, which its dispatcher records of
	// its end too, on every path out of this frame.
	defer func() { out.Emails = tel.emailsHeld() }()
	// The turn is on the record before anything slow, the prefetch being the
	// first: it reads a chat thread, and until a phase opened nothing said this
	// run existed. Every
	// returning path closes it ([Engine.publishTurnStarted]).
	abandon := e.publishTurnStarted(ctx, tel, req.Depth, req.DelegationChain, false)
	defer abandon()
	// unrun ends a turn that fails before its first phase, for why. Closed because
	// opened: a start with no end reads as a turn still running or whose process
	// died. The retry loses nothing: the redelivery is a NEW run with its own start
	// and end (ADR-0017). Charged like any ending: a task's turn count is its
	// attempts and its context cost is on the stream ([Engine.endSegment]).
	unrun := func(why error) (turn.Result, error) {
		tel.goesBack = goesBack(ctx, req, turn.Result{}, why)
		e.endSegment(ctx, tel, runner.Spend{}, turn.Result{}, why,
			tel.chargeFor(runner.Spend{}, turn.Result{}, why, time.Now().UTC()))
		return turn.Result{}, why
	}
	// The turn's meter, before its first model call, so a window already full
	// is held before the executor's first round rather than learned from its
	// refusal once the vendor has billed it. Off the pinned epoch, so a
	// ceiling raised mid-turn cannot move the limit a round is judged against.
	tel.budget = e.meterFor(company, req.Handle)
	// The ask, not the partition: a coalesced conversation reaches the model as
	// one merged digest ([Request.Trigger], coalesce.go).
	task := tel.task
	// Rendered before the runner, which freezes it: the runner receives strings
	// with nowhere to re-fetch from, so a self_iterate loop cannot move the
	// system prompt under the executor. The knowledge base is the executor's to
	// search (search_knowledge), on a query it writes once it knows what the
	// task needs. The seat's access and what changed in it since last told,
	// read once and frozen on the turn like the endings below (capability.go).
	told := e.capabilityFor(ctx, company, req.Handle, req.RunID, tel.workKey, tel.workSince,
		types.AsksNobody(req.ConversationKey, tel.workingFor))
	blocks := e.prefetchFor(ctx, company, req, task, tel.askParts, tel.boundary, tel.requester,
		tel.workingFor, e.turnReadsAtlas(ctx, company, req.Handle, tel), tel.workItem)

	reply := ReplyFor(req.Events)
	turnIdentity := tel.runnerTurn(company, req.Depth, req.DelegationChain,
		task, reply, e.WithheldContacts())
	// Who asked, for the check of an email, made here alone and parked with the
	// turn: it needs the thread as it stood when the turn began.
	tel.asked = e.askedOf(req, turnIdentity.Context, blocks.Heard)
	turnIdentity.Context.Asked = tel.asked
	// The meets whose message started it, which name it as the seat's turn in
	// them from here (meetroute.go).
	e.joinMeetTurn(ctx, req.Handle, req.RunID, req.Events)
	// The turn's conversation, read once at dispatch under the turn's token
	// (conversation.go): how its earlier turns ended, told in every brief as the
	// runner freezes it, and the head the first launch continues and freezes for
	// its relaunches. No launch reads it again.
	conversation := e.readConversation(ctx, company, req, turnIdentity.Context, tel.boundary)
	if err = conversation.goesOnFromNothing(req); err != nil {
		return unrun(err)
	}
	conversation.emails = conversation.emails.With(tel.emails)
	// AND WHAT IT BRINGS THE TURN IS IN EVERY PROMPT FROM HERE, so each of its records says so.
	tel.emails = conversation.emails
	turnIdentity.Emails = tel.emailsHeld()
	// The executor's launcher over the pinned company ([Engine.agentRunFor]) and
	// the box a person's note reaches the turn through until it launches its
	// executor, which hands what the box holds to the executor's record
	// (steer.go). With the events the turn was dispatched for, under which a park
	// recorded the window an earlier try of this delivery's launch was refused
	// below its floor in, so this launch alone is held after it ([floorWaits]).
	launcher := e.agentRunFor(company, req.Handle, turnIdentity.Context, conversation, told,
		deliveryOf(req.Events), launchMessagesOf(ctx, req), nil, nil)
	box := steer.New()
	r, err := company.RunnerFor(ctx, req.Handle, e.seatRegistry(company, req.Handle), RunnerInput{
		Task:    task,
		Context: blocks,
		Skills:  e.skills,
		Fleet:   e.FleetTime(),
		Reply:   reply,
		// What joins its run while it works binds its submission too (ADR-3065).
		Joined: e.runSteers.joinedTo(req.RunID),
		// The seat's own writes since the turn began answer a pickup (ADR-0122).
		PickupAnswer: e.pickupAnswerFor(req.Handle, tel.startedAt),
		HandOver:     e.takeOverCheck(req.Handle, req.RunID),
		TaskLeft: e.taskLeftFor(req.Handle, req.RunID, tel.workItem,
			cmp.Or(tel.workSince, tel.startedAt), tel.wakeIDs),
		// Bounded at render: newest endings whole while they fit, the rest
		// counted ([prompts.EndingsMaxBytes]), frozen on every park.
		Endings: conversation.endingsBlock(),
		// The seat's access and what changed in it, frozen beside the endings.
		Access:            told.access,
		CapabilityChanges: told.changes,
		Publisher:         e.backends.Queue,
		Turn:              turnIdentity,
		Sessions:          e.sessions,
		Metrics:           e.metrics,
		Launcher:          launcher,
		Steer:             box,
		// The meter the segment's rounds are charged through.
		Budget: tel.budget.budget(),
		// Built here at turn start: the epoch it closes on is the grant THIS turn
		// was admitted under, and a later fence would compare a re-claim against
		// itself.
		Fence: e.seatFence(req.Handle),
		// The working indicator's phase updates, from the one frame that knows a
		// phase opened, the call that publishes agent_phase_started, so the
		// indicator and the event cannot name different phases.
		OnPhase: func(ph phase.Phase) { status.Phase(ph.String()) },
	})
	if err != nil {
		return unrun(err)
	}

	// A person may now steer it. The box closes as soon as the turn returns,
	// before its completion is published, so the record of a note the turn missed
	// precedes the record that it ended; the defer backstops every other exit.
	// Closing twice records nothing twice, and a box the launch handed to its
	// run's record closes nothing here (steer.go).
	closeSteer := e.openSteer(req.RunID, req.Handle, box, r)
	defer closeSteer(ctx)
	// And what it holds from Gitlet's expiry, answered for by this node while the
	// turn runs; by its return a launched run carries its holds on its row
	// (codeholds.go).
	defer e.turnHolds.running(tel.holds)()

	res, err := turn.Run(ctx, r, company.TurnSettings(tel.deadline, e.FleetTime()),
		turnInputFor(req, reply))
	// What the turn answered without being woken for it: the waiting messages
	// its thread block showed, which the dispatch records as worked through
	// beside its triggers. Off the block this frame assembled, as the loop never
	// knew what a prompt showed (workedthrough.go). An edited message is recorded
	// at the version shown and for whom this turn works (tel.workingFor, the
	// carrier its ceiling is composed from), so the mark drops only that edit's
	// wake made for the same whom.
	res.WorkedThrough = workedThroughKeys(threadOf(req.Ask()), blocks.ThreadContextAnswered,
		tel.workingFor)
	res.ShownThrough = shownThroughKeys(threadOf(req.Ask()), blocks.ThreadContextShown, blocks.ThreadContextAnswered)
	// The box closes the moment the turn returns: no later step reads a note, and
	// one offered from here on is answered `closed`, or filed on the run's record
	// where the turn launched one.
	closeSteer(ctx)
	// The segment's charge is decided first: a segment charged to nothing hands
	// what it spent to the suspension written below.
	spend := r.Spend()
	charge := tel.chargeFor(spend, res, err, time.Now().UTC())
	// Published on both paths: an error means a phase broke, when a dashboard
	// most needs the turn closed (phase events already put the seat into
	// `working`). After what its auxiliary calls cost, and charged to the work
	// item after the record of its end exists ([Engine.endSegment]). Before the
	// park is written: that write opens the run to everything that can END the
	// parked turn (its collection, a loss, a person's stop), and each end must be
	// newer than the park. Published after, a stop landing in between is dated
	// before the park and readers taking the newest record leave the turn parked
	// for good. The runner holds the parked state until the frame unwinds, which
	// this does not.
	tel.goesBack = goesBack(ctx, req, res, err)
	e.endSegment(ctx, tel, spend, res, err, charge)
	stoppedAtPark := false
	if res.Suspended {
		// Its answer is what the indicator follows, not `res.Suspended`: intent
		// to park and a run that can be resumed differ, and this call establishes
		// the second ([stillWorking]).
		parked, parkErr := e.persistSuspension(ctx, r, req.RunID, tel, charge)
		if turn.Stopped(parkErr) {
			// A person stopped the run between its launch and its park: the run is
			// ended and announced, the refused park closed the turn as stopped
			// ([Engine.closeStoppedAtPark]), and this frame ends as a turn stopped
			// at its next round does, the dispatcher's own record of who stopped it
			// and that the trigger is worked ([Dispatcher.stopped]).
			res.Suspended, err, stoppedAtPark = false, parkErr, true
		} else {
			working = stillWorking(parked, parkErr)
			if working {
				e.keepRunStart(ctx, req)
			}
		}
	}
	// The turn's end, where it ended here (a parked turn's is the frame that ends
	// it). Not for a turn whose run a stop ended, between launch and park or
	// while launching ([stoppedByRun]): that stop's ending records the end on the
	// executor log ([sandbox.CoordinatorOptions.CloseStopped]).
	if stoppedAtPark || stoppedByRun(err) {
		e.abandonedLaunches.Delete(req.RunID)
		return res, err
	}
	_, abandoned := e.abandonedLaunches.LoadAndDelete(req.RunID)
	switch {
	case abandoned && turn.Stopped(err):
		// A launch the turn's fence refused once its run's record was written: the
		// launch abandoned the record, so no ending of the run owes the turn's end
		// and this frame records it, stopped, nothing captured since no job ran.
		e.endTurnNow(ctx, telTurnEnd(tel, stoppedEnding(res, reply, err)))
	case abandoned:
		// A first launch that failed on its way to its box once its record was
		// written: abandoned as a stopped one is, and ended here, failed, saying
		// why, so the turn's row on the executor log (whose begin held the base it
		// froze) ends now and releases that base, and the conversation's next turn
		// is told how this one ended, instead of both waiting a day for retention
		// to end it as lost.
		e.endTurnNow(ctx, telTurnEnd(tel, launchAbandonedEnding(res, reply, err)))
	case !res.Suspended && err == nil && req.ConversationKey != "":
		// A turn of a conversation that never launched its executor and ended here
		// without error (refused before its first round, at the delegation cap)
		// still ends on the executor log, so the next turn is told how; with no
		// run, its row names no session or read. Not a turn of no conversation,
		// which no later turn is told of, and not one whose frame failed: its
		// delivery goes back to the dispatcher to be parked or run again as a turn
		// of its own, and an ending recorded for the attempt would tell that turn
		// its work had failed.
		e.endTurnNow(ctx, telTurnEnd(tel, endingOf(res, reply)))
	}
	return res, err
}

// halfOf is ctx with half of the time that it has left, and as it is where it has no deadline.
func halfOf(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, set := ctx.Deadline()
	if !set {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Until(deadline)/2)
}

// nodeStatus is what this node advertises about itself on every heartbeat:
// the live core its presence carries. Its MCP, model and runner rows and what
// it runs on ride its status record instead ([Engine.statusRecordRows]). Read
// live per beat, not cached: a cached in-flight count reports work finished a
// minute ago. An error means it did not answer and the beat publishes nothing
// ([seat.Config].Status); decided here because only this frame knows which of
// its reads a dead context could have cut short.
func (e *Engine) nodeStatus(ctx context.Context) (coord.NodeStatus, error) {
	status := coord.NodeStatus{
		StartedAt: e.startedAt, AdminPosture: e.adminPosture, Build: version.String(),
		ParkedStateVersion: execstate.Version, CaptureStampVersion: sandbox.CaptureStampVersion,
	}
	if b := e.backends; b != nil && b.Queue != nil {
		status.InFlight = b.Queue.InFlightCount()
	}
	if n := e.node; n != nil {
		if host := n.Host(); host != nil {
			status.Draining = host.Draining()
		}
	}
	// The replication loops (every state-log domain's applier, on data nodes
	// only), so an operator asking why a fresh node holds no seats sees the
	// answer in the fleet view. Not a readiness signal
	// ([coord.NodeStatus.AppliersReady]).
	//
	// IN HALF THE BUDGET: a log that has no leader answers nothing until then, and may
	// not take the rest of what this node says of itself with it.
	reading, cancel := halfOf(ctx)
	defer cancel()
	told := false
	for _, loop := range e.StateLogStatus(reading) {
		status.AppliersTotal++
		if loop.Ready {
			status.AppliersReady++
		}
		told = told || !loop.Unread
	}
	// A domain read that was cut short counts as not ready. Beside one that was read,
	// READY OR NOT, that is so: the broker answers, and that log can't tell. With none
	// read it would understate a healthy node, whose broker is slow. Checked once the
	// reads are done: it may refuse a count that finished right at the deadline and
	// never publishes one that did not.
	cut := ctx.Err()
	if cut == nil && !told {
		cut = reading.Err()
	}
	if cut != nil {
		return coord.NodeStatus{}, fmt.Errorf("node status: the beat's budget ended "+
			"while the replication positions were being read: %w", cut)
	}
	// What is firing here, off the tracker the health envelope reads
	// ([Engine.Alarms]): the evaluation the gauge and alarm log lines were fed,
	// never a second, from memory. A node with no tracker or no evaluation yet
	// publishes no alarms, which a peer reads as "not saying", not a quiet node
	// ([coord.NodeStatus.AlarmsEvaluated]).
	status.Alarms, status.AlarmsLapsed, status.AlarmsEvaluated = e.AlarmMarks()
	if fn := e.posture.Load(); fn != nil {
		// A posture read that did not answer says nothing, however it failed. The
		// reporter's fail-open answer is serve, and publishing it would put a
		// confident healthy posture on a node whose control plane is unreadable;
		// only an answered read is carried, while the rest of the status still is
		// (in-flight count, drain state and admin posture stay true). The
		// reporter's error, not this frame's clock, says which: the beat's context
		// caught only a read overrunning the budget, while a plane refusing at
		// once came back fast with serve.
		if posture, err := (*fn)(ctx); err == nil {
			status.Posture = posture
		}
	}
	return status, nil
}

// StartedAt is when this engine was built, which is when the node started: one
// instant for every surface. The API in this process reports it as `started_at`
// and the heartbeat carries it to every peer's fleet view, so the node's health
// and the fleet's picture cannot disagree about its uptime.
func (e *Engine) StartedAt() time.Time { return e.startedAt }

// SetPosture supplies the config-lag reporter the presence heartbeat
// advertises. A setter, not an option: the reconciler owning the posture is
// built after the engine it converges against. Safe to call while running; the
// heartbeat reads it per beat. The context is the beat's, already bounded
// ([seat.Config].Status). An error means the posture was not read and the
// heartbeat publishes none: hand it [Reconciler.ReadPosture], never the
// fail-open [Reconciler.Posture].
func (e *Engine) SetPosture(fn func(context.Context) (string, error)) { e.posture.Store(&fn) }

// SetAdmits supplies the gate deciding whether this node takes new inbound
// work. A setter for SetPosture's reason (an option at [New] could never be
// filled, leaving [notify.Service] admitting everything on a shedding node) but
// a separate wire: the reporter is read per heartbeat and may pay a live
// control-plane read, while this is read per delivery and must not
// ([Reconciler.Admits] says which value it answers from). Nil admits
// everything (single node, or before a control plane). A shedding node DEFERS a
// delivery back to the broker, consumer quiesced, rather than route it against
// a company it is unsure of.
func (e *Engine) SetAdmits(fn func() bool) {
	e.notify.mu.Lock()
	defer e.notify.mu.Unlock()
	e.notify.admits = fn
}

// SetOnCompanyPublished registers a hook run after every published company has
// been converged on, for surfaces rendering the company rather than its
// activity: the dashboard's roster, org tree and tool catalogue derive from it,
// and a seat added, edited or removed produces no event a projection could
// learn from (an overlay merge cannot express a row going away). A company
// publish, not an apply: called last from [Engine.followCompany], at boot and
// on every apply, once everything the payloads are cut from is rebuilt. A
// setter for SetPosture's reason; safe while running, and to leave unset.
func (e *Engine) SetOnCompanyPublished(fn func(context.Context)) { e.onPublished.Store(&fn) }

// notifyCompanyPublished runs the hook, if one is set.
func (e *Engine) notifyCompanyPublished(ctx context.Context) {
	if fn := e.onPublished.Load(); fn != nil && *fn != nil {
		(*fn)(ctx)
	}
}

// SetOnCatalogueChanged registers a hook run after the current epoch's tool
// catalogue changed without a published company: a shared MCP server brought
// back with different tools, or whose failed start a retry brought up, refiled
// into the current epoch (mcpsupervise.go). The dashboard's tool catalogue is
// re-sent on every published company ([Engine.SetOnCompanyPublished]) and
// corrected by no event, so without this it lists tools as at publish while
// agents call the new ones. Its own hook, since the published one also decides
// every open socket again, which a catalogue change gives no reason to do. A
// setter likewise. Run on the supervisor's goroutine after the refile, holding
// no engine lock.
func (e *Engine) SetOnCatalogueChanged(fn func(context.Context)) { e.onCatalogue.Store(&fn) }

// notifyCatalogueChanged runs the hook, if one is set.
func (e *Engine) notifyCatalogueChanged(ctx context.Context) {
	if fn := e.onCatalogue.Load(); fn != nil && *fn != nil {
		(*fn)(ctx)
	}
}

// OtelReceiver is this node's sandbox telemetry receiver, or nil when
// CREWLET_SANDBOX_OTEL_RECEIVER_URL is unset. Handed to the API this process
// serves, so the route verifies with the receiver the engine mints against, not
// a second one built from a key nobody shares.
func (e *Engine) OtelReceiver() *sandbox.OtelReceiver { return e.sandboxOtel }

// Bridge is this node's MCP tool bridge, or nil, exposed like the receiver: the
// API mounts the route with this engine's own, so a session a run opened is the
// one the route resolves.
func (e *Engine) Bridge() *mcpbridge.Bridge { return e.bridge }

// BoxTokens is this node's coding-box git credential (what a box's run token is
// minted and verified by, over the fleet keyring under host.BoxKeyDomain), built
// at New on every node whatever its roles, so never nil. Exposed for the
// receiver's and bridge's reason: the API verifies a box's token with the
// tokens this engine mints and Gitlet admits by, never a second set, and where
// Gitlet is not built, since a box route on a node serving none of it tells a
// box why only once its token verifies (api.CodeSurface.VerifyBox).
func (e *Engine) BoxTokens() *host.BoxTokens { return e.boxTokens }

// CheckTokens is this node's check's-box credential, minted and verified over
// the fleet keyring under host.BoxKeyDomain, built at New on every node so
// never nil, exposed for [Engine.BoxTokens]' reason.
func (e *Engine) CheckTokens() *host.CheckTokens { return e.checkTokens }

// tokenMaterial is the Tier A keyring the per-run token issuers derive from,
// nil-safe for an engine built without one.
func tokenMaterial(boot *config.Bootstrap) (runtoken.Material, error) {
	if boot == nil {
		return runtoken.Material{}, nil
	}
	return boot.Secrets.TokenMaterial()
}

// observe publishes an engine-side observability event, best effort: a failed
// publish is logged and swallowed, as failing real work to keep a feed row is
// the wrong trade in every use.
func (e *Engine) observe(ctx context.Context, ev *events.Event) {
	if e.backends == nil || e.backends.Queue == nil || ev == nil {
		return
	}
	if err := e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "engine_observation_dropped", "event", ev.Type,
			"error", err.Error(),
			"detail", "the work itself is unaffected; the feed will not show it")
	}
}

// observeTriggers hands this node's read-your-writes floors the position of
// every record whose wake is among evs ([notify.TriggerOf]): the position a
// first-party change feed stamped on it. The node's floors, not the turn's:
// every read this node routes carries them ([estate.Session]) to whichever
// holder answers, its own copy included; a floor a turn raises is one every
// seat then reads past, conservative rather than wrong. A token this build
// cannot read (a newer build's) is logged and skipped: the turn runs and reads
// as one woken by a wake no change feed derived, which carries none.
func (e *Engine) observeTriggers(ctx context.Context, evs []*events.Event) {
	if e.router == nil {
		return
	}
	for _, ev := range evs {
		token := notify.TriggerOf(ev)
		if token == "" {
			continue
		}
		at, err := statelog.ParsePosition(token)
		if err != nil {
			log.WarnContext(ctx, "turn_trigger_unreadable", "event", ev.ID.String(),
				"trigger", token, "error", err.Error(),
				"detail", "the turn runs, and its reads are not floored at what woke it")
			continue
		}
		e.router.Observe(at)
	}
}
