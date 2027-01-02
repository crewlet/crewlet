package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/api/assistantapi"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/dictation"
	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/repoconfigapi"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/pushduty"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/speech"
	"github.com/crewlet/crewlet/internal/worklet"
	"github.com/crewlet/crewlet/static"

	"github.com/crewlet/crewlet/internal/insights"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/version"
)

// App is the HTTP surface: the dashboard, the live socket and the REST routes.
type App struct {
	guard *auth.Guard
	cors  *auth.CORS

	// csrf refuses a state change a cross-site page could have caused.
	// Separate from cors because the two answer different questions: CORS
	// decides whether an attacker's page may READ the answer, and on a
	// write that is the part they do not need.
	csrf *auth.CSRF

	state  *livestate.LiveState
	stream *stream.Service

	// stopRooms unregisters the socket's rooms from the appliers they hear,
	// before the service stops.
	stopRooms []func()

	// insights shares the company's operating insights under its consent
	// (ADR-0119), nil where the fleet keeps no record of them; stopInsights
	// ends its run.
	insights     *insights.Sharer
	stopInsights func()

	// advisor is the advisor log's two sides and the duty over them
	// (ADR-0164), nil on a node that reaches no copy; advisorFinding reads
	// one finding as a person sees it.
	advisor        AdvisorLog
	advisorDuty    *duty.Duty
	advisorFinding func(ctx context.Context, id string) (queries.AdvisorFinding, error)
	advisorConfig  AdvisorConfig
	// advisorActs is what the Advisor does by itself, through this app's own
	// routes; nil where it serves no company configuration.
	advisorActs *advisorActs
	// advisorWork is the work items a reassignment's re-check reads, nil
	// where this node reads none.
	advisorWork AdvisorWork

	// push tells people what is new on their devices, nil on a node that can
	// send no push message.
	push *pushduty.Duty

	// issuerChecks is [Options.IssuerChecks].
	issuerChecks *issuercheck.Duty

	// issuerWatch is [Options.IssuerWatch].
	issuerWatch *issuercheck.Watch

	// stopDuties ends the loop of each duty this node serves ([App.serve]).
	stopDuties []func()

	// dictation is the recognizer /ws/dictation serves.
	dictation speech.Streamer

	// chatLive is the process's chat hub, which the socket carries chat
	// through. The App's to mount and never to start or stop.
	chatLive *stream.ChatHub

	// runtime is the engine this process runs beside. See NodeRuntime.
	runtime NodeRuntime

	// git counts the git requests the drain gate let through and has not
	// seen answered, for [App.DrainGit]; gitGap is how long that wait goes
	// on listening after the last one ([gitExchangeGap], scaled by a test).
	git    gitServing
	gitGap time.Duration

	nodeID       string
	queueBackend string

	// now is the clock, shared with the stream service so a hydration
	// window and a health tick cannot disagree about what time it is.
	now func() time.Time

	// fleet is the fleet's time every route of this app is decided on
	// ([Options.FleetTime]).
	fleet fleettime.Clock

	// queries is the read surface both transports answer from.
	queries *queries.Registry

	// backup takes a copy of this node's durable state.
	backup backupTaker

	// sources are the read surface's sources, for the operate reads that
	// narrow its answers (operate.go).
	sources queries.Sources

	// operate and operateStaging are the operate surface's, set where Tier A
	// serves the grant (operate.go).
	operate            OperateSources
	operateStaging     string
	operateBackupLimit int

	// audit publishes the runtime audit record every backup leaves; see
	// [operator.Audit].
	audit operator.AuditPublisher

	// retention is the fleet's own record of what the log may delete, for
	// the one gesture that WRITES to it: an operator's backup
	// acknowledgement.
	retention retentionWriter

	// nodes installs and lifts the eviction gate. A RECORD on every
	// identity-claiming log rather than a coordination write, which is why
	// it is a different seam from the one above. Never nil: see
	// [Options.Nodes].
	nodes NodeGate

	// code is Gitlet and its reads, ASKED ON EVERY REQUEST —
	// see [CodeSurface] — and servesGit whether this node's Tier A roles
	// name git: a fact known at [New], which decides whether the git routes
	// are mounted at all (code.go).
	code      CodeSurface
	servesGit bool

	// listens tells every MCP client listening on the operator surface that
	// its tools changed ([OperatorListens]); nil where the app serves no
	// operator surface.
	listens *OperatorListens

	// browser streams a seat's browser to a person who may watch it
	// (internal/api/browserapi); nil where the engine built no followers.
	browser *browserapi.Service

	// stateLogs re-anchors a log. See retention.go.
	stateLogs stateLogs

	// fleetBroker reads and changes the fleet broker's membership. See
	// fleetbroker.go.
	fleetBroker FleetBrokerControl

	// fleetNodes gives the fleet's nodes an administrator's orders. See
	// fleetnodes.go.
	fleetNodes FleetNodeControl

	// nodeRemovals removes nodes for good and has them back. See fleetremovals.go.
	nodeRemovals NodeRemovalControl
	fleetGrowth  FleetGrowthControl

	// nodeJoins is how servers join the fleet. See fleetjoins.go.
	nodeJoins NodeJoinControl

	// fleetSettings is what the whole fleet has one value of. See fleetsettings.go.
	fleetSettings FleetSettingsControl

	// deadLetters lists and discards the wake feeds' dead letters. See
	// feeddeadletters.go. Never nil: see [Options.DeadLetters].
	deadLetters FeedDeadLetters

	// company reads the engine's CURRENT epoch, which is what
	// [App.Configured] asks.
	company func() (*config.Company, *org.Organization)

	// estateFloor answers whether the replicated estate can be read at the
	// log's floor, for /ready. See [EstateFloor].
	//
	// Named for its type and never `estate`: internal/store's applier
	// gate matches a call by METHOD NAME across the tree (it parses, it
	// does not type-check), and `estate()` is the engine's accessor for
	// the replicated estate's write handle — so a call through a field of
	// that name reads to the gate as a write to the estate.
	estateFloor EstateFloor

	// identity answers whether anybody is enrolled, for /health. See
	// [Identity].
	identity Identity

	handler http.Handler

	// public is the handler of the dedicated public listener, or nil when
	// there is none and every route is [App.ServeHTTP]'s. See [App.Public].
	public http.Handler

	// routes is every pattern mounted, in mount order, and handlers what each
	// was mounted with. See [routeTable].
	routes   []string
	handlers map[string]http.Handler
	// policies are the guarded routes' policies. See [routeTable].
	policies map[string]authz.Policy
}

// routeTable is the one mux every surface mounts on, keeping the pattern of
// each route it is handed.
//
// The listeners split ONE table by a predicate over paths ([auth.Public]),
// which cannot say which paths exist: a route mounted under a public prefix is
// published and unguarded whatever it was meant to be, and one an outside
// party calls mounted outside them is unreachable once a deployment sets
// api.public. Only a walkable table catches either; [net/http.ServeMux] lists
// nothing.
//
// Every mount signature is its ([authz.Mux], [auth.Mux], [httpjson.Router]),
// so a route mounted through any of them is in the table.
type routeTable struct {
	mux      *http.ServeMux
	patterns []string
	// handlers is what each pattern was mounted with, so a walk can say whose
	// code serves a route.
	handlers map[string]http.Handler
	// policies are the guarded routes' verbs, each reported by the
	// [authz.Router] that mounted it ([authz.PolicyMux]), so a walk can
	// classify a guarded route by the verb it is decided by.
	policies map[string]authz.Policy
}

// MountedWith keeps the policy a guarded route was mounted with.
func (t *routeTable) MountedWith(pattern string, p authz.Policy) {
	if t.policies == nil {
		t.policies = map[string]authz.Policy{}
	}
	t.policies[pattern] = p
}

func (t *routeTable) Handle(pattern string, handler http.Handler) {
	t.patterns = append(t.patterns, pattern)
	if t.handlers == nil {
		t.handlers = map[string]http.Handler{}
	}
	t.handlers[pattern] = handler
	t.mux.Handle(pattern, handler)
}

func (t *routeTable) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	t.Handle(pattern, http.HandlerFunc(handler))
}

// EstateFloor reports whether this node can answer from the company's
// replicated estate at all, and names the term that says it cannot (/ready).
//
// A copy whose position falls below the trimmed log's first sequence is
// clamped UPWARD with no error and reports itself caught up over a hole. Such
// a copy goes OUT OF SERVICE and its traffic routes to a sound data node; what
// nothing covers is a node that can no longer name WHERE to route, the
// question behind `engine.Engine.SeatsServiceable`, which `crewlet run` hands
// this seam so the node giving its seats back stops being sent work.
// A context, because it is read live: a cached answer reports ready past the
// moment the node stopped being so. The refusal is named: "below the floor"
// and "broker unreachable" call for opposite responses.
type EstateFloor func(ctx context.Context) (ok bool, refusal string)

// Identity reports whether anybody is enrolled in this company's identity
// directory yet: what /health says as `identity`.
//
// A fresh install has nobody, and /health is the one surface it can reach (a
// probe exempt from the guard) to tell an operator and a dashboard that
// sign-in is empty rather than failing; the first person arrives by an
// invitation or administrator create onto a human seat (ADR-0032). It says
// somebody EXISTS, not that somebody can sign in. A context and a live read,
// as [EstateFloor]: a cached answer keeps inviting somebody already signed in.
// Three-valued: an error (estate unreadable, identity log not fully applied)
// is `unknown`, never `unclaimed`, which would offer an empty company's
// guidance to a started one.
type Identity func(ctx context.Context) (enrolled bool, err error)

// authMounter is the /auth surface's own mount, over a mux it can NAME.
//
// The API's [routeTable] satisfies it, as [http.ServeMux] does. The narrower
// type lets internal/api/authapi's gate walk what the surface registered and
// hold it against internal/api/auth's exemption list; drift between the two is
// a credential surface behind no credential.
type authMounter interface {
	Routes(mux auth.Mux)
}

// guardedMounter is what the API needs of a surface it mounts and never calls
// otherwise: its routes, each mounted through [authz.Router] with the verb it
// is decided by, and an error where one is not.
//
// The guard in front of a plain `Routes(*http.ServeMux)` answers only whether
// somebody resolved, so a surface unable to state its policy where it mounts
// has no type to be mounted as. A route with no policy, or a verb the
// authority table has no rule for, ships looking correct; refusing at mount
// makes it a boot failure. Declared by the consumer so a test can mount an
// inert one.
type guardedMounter interface {
	Routes(mux authz.Mux) error
}

// Options configure the app.
//
// Runtime, Inbox, Credentials, Sources.Company, Sources.Chart, Sources.Holders,
// Sources.WithheldContacts, Sources.Events, Sources.NodeID, Sources.Coord, the
// Inbound edge's Publisher, Claims and Secrets, Config, Secrets, Setup, Retention,
// StateLogs, Code, FleetBroker, FleetNodes, NodeRemovals, NodeJoins, FleetGrowth, FleetSettings,
// DeadLetters, Backup, Nodes, AuthEvents and Audit are REQUIRED; [New] refuses a missing one by name. The
// engine beside the API holds each, so a nil is a wiring mistake a narrower
// answer (a 503, an unregistered /config) would hide. What a node can lack is
// the Gitlet BACKEND ([CodeSurface] answers per request), Worklet, an operator
// MCP surface, a telemetry receiver or tool bridge, and test defaults.
type Options struct {
	// SeatBindings is where a Tier A token's seat binding is read (the identity
	// directory's row for its login), through the SAME chart seam a signed-in
	// person's binding is. See [auth.SeatBindings].
	//
	// It makes somebody acting through a token act as THEMSELVES; without it
	// every "do you lead this" rule falls through to the admin grant. Bound by
	// one record on the directory subject so two holders cannot hold one seat.
	// The zero value binds nothing: every credential acts as itself.
	SeatBindings auth.SeatBindings

	// Sessions turns a browser's cookie into the person holding it.
	//
	// OPTIONAL, and nil is what a suite about something else has: Tier A
	// tokens are then the whole of authentication. `crewlet run` always
	// wires it, beside [Options.Auth], on every node serving the API —
	// each holds the estate, since ingress requires the `data` role
	// (ADR-0025), and the identity estate is the core every data node
	// starts at boot, company or none — so a node with no company serves
	// the session a Tier A token exchanges for, which is how its company
	// is created, and signs its people in once that company has any.
	Sessions *auth.Sessions

	// Tokens turns a machine token — a person's own access token or a
	// service account's, minted at `/iam/credentials` — into its owner.
	// See [auth.Tokens].
	//
	// NIL IS AN API THAT RESOLVES NO MACHINE TOKEN, which is what a suite
	// has. `crewlet run` ALWAYS builds one over its engine's directory,
	// which every node serving the API holds from boot — ingress requires
	// the `data` role (ADR-0025).
	Tokens *auth.Tokens

	// --- the Dashboard Assistant's grants (WP1) ---

	// Delegations mints and checks the assistant's grants, and Dispatcher
	// sends the assistant's tool calls through this API's own handler with
	// them (ADR-0050). The two are ONE PAIR (the dispatcher sends what the
	// delegations mint), and New binds the delegations to this API's guard
	// and the dispatcher to this API's handler, so a grant is accepted only
	// by the chain it was minted for.
	//
	// NIL IS AN API WITH NO ASSISTANT: every grant-shaped bearer is refused,
	// over the wire and in process alike.
	Delegations *auth.Delegations
	Dispatcher  *auth.Dispatcher

	// --- the Dashboard Assistant's routes (WP8) ---

	// Assistant is the Dashboard Assistant's routes under /assistant/ and
	// the `assistant` member of `viewer` (internal/api/assistantapi). It
	// needs the grant pair above: a turn's every call carries a grant the
	// delegations mint and the dispatcher sends, so an Assistant without
	// them is refused at New.
	//
	// NIL IS AN API WITH NO ASSISTANT: no route under /assistant/, and the
	// viewer answers it `disabled`.
	Assistant *assistantapi.Surface

	// AuthEvents is where the guard counts a refused credential.
	// REQUIRED: the engine
	// running beside this API holds the node's audit trail, and a guard
	// built without it would refuse a spray of wrong tokens and leave no
	// count of it anywhere.
	AuthEvents auth.Audit

	// DevPrincipal is the identity an unauthenticated request resolves to
	// on a development run, or nil.
	//
	// BUILT BY THE CALLER, not from the bootstrap here, because it is a
	// FLAG rather than a config field and its refusals are boot-time: a
	// released binary and a bind other machines can reach are both refused
	// by [auth.NewDevPrincipal], which `crewlet run` calls before it ever
	// builds this. A field would be copied into an image, which is exactly
	// how `api.auth.disabled` reached production.
	DevPrincipal *auth.DevPrincipal

	// Bootstrap supplies the auth posture, and whether the public routes
	// have a listener of their own (api.public — see [App.Public]). Nil is
	// permitted and is not the same as absent config: the guard then
	// refuses every write, because nobody has said who may make one, and
	// every route is served on the one listener.
	//
	// It does NOT supply the node's name. The raw `node.id` is empty on a
	// node named through CREWLET_NODE_ID and may itself be a ${VAR}; the
	// name every surface reports is [queries.Sources.NodeID], the one
	// config.ResolveNodeID answered.
	Bootstrap *config.Bootstrap

	// Dictation is the recognizer /ws/dictation serves, under
	// Bootstrap.Dictation's limits; nil is dictation switched off. The app
	// closes it on Stop when it can be closed.
	Dictation speech.Streamer

	// Runtime is the engine this process runs beside.
	Runtime NodeRuntime

	// Inbox is where this node hears whose inbox a committed batch of a
	// domain's applier moved, which [New] turns into `inbox_changed` frames
	// for the sockets watching each seat — see [InboxFeed].
	//
	// REQUIRED, like Runtime: every node that serves the API applies every
	// domain's log — and relays a peer's movements of a domain while its
	// own copy of it is out of service — so a node that heard nothing
	// would be a wiring mistake rather than a narrower node, and the
	// dashboard would go back to learning about somebody's work a poll
	// interval late.
	Inbox InboxFeed

	// Credentials is where this node hears whose credentials a committed
	// identity batch moved, which [New] turns into a fresh decision of
	// every open socket opened with one — see [CredentialFeed].
	//
	// REQUIRED, for Inbox's reason: every node that serves the API holds
	// the estate and applies the identity log, and a socket authenticated
	// at its handshake is
	// ended by the record that ends its credential — a node that heard
	// nothing would leave every revoked session's open tab receiving the
	// company's state until it closed on its own.
	Credentials CredentialFeed

	// ChatLive is the company's own chat on this node's sockets: the
	// process's chat hub ([NewEngineChatLive]), whose committed frames, presence
	// and read-state pushes the socket carries for each viewer the room
	// admits. [New] mounts the socket over it and says so to it
	// ([stream.ChatHub.AttachSockets]), which makes it follow a peer's batches
	// while this node's copy is out of service and starts its read-state push;
	// it neither starts nor stops it: the hub is the PROCESS's, on every node.
	//
	// REQUIRED, for Inbox's reason: a nil is a wiring mistake whose cost, a room
	// that never updates, looks exactly like a quiet company.
	ChatLive *stream.ChatHub

	// State is the projection to serve. Nil builds an empty one on
	// [Options.Now].
	//
	// The projection ages and labels the live spend window on a clock of
	// its own ([livestate.WithClock]), and the live `tokens` answer's
	// window is that clock's rather than Now's — so an embedder that
	// supplies a projection and pins Now pins the projection to the same
	// clock, or the one surface answers on two.
	State *livestate.LiveState

	// Sources are what the read surface answers from. Company, Events,
	// NodeID, Chart, Holders, WithheldContacts and Coord are required. NodeID
	// is the RESOLVED id, naming this node on the health body and in the fleet
	// answer so the two agree. Chart is who leads whom, which every personal
	// question about a report is decided by (nil is a 503 that never clears).
	// Holders is whose record a login names (nil: the same 503 for ever).
	// WithheldContacts is whose contact identities the directory withholds
	// from a lead and `colleague` (nil leaks a suspended person's chat ids).
	// Coord is the fleet's lease table, read by the placement push and the
	// fleet answer. Any other nil source makes its questions UNREGISTERED, the
	// honest answer for a node without that surface, distinct from an empty one.
	Sources queries.Sources

	// QueueBackend names the broker, for the health body.
	QueueBackend string

	// Now is injectable so a test can pin the timestamps. It is the
	// questions' clock too unless [queries.Sources.Now] pins one of its own,
	// and the clock of the projection a nil [Options.State] builds.
	Now func() time.Time

	// LeaseTTL is the fleet's seat lease TTL in force, which bounds how late a
	// takeover announces a run's ending again: the projection a nil
	// [Options.State] builds holds each ending for it ([livestate.WithLeaseTTL]).
	// Zero keeps the shipped TTL.
	LeaseTTL time.Duration

	// FleetTime is the fleet's time a step-up proof is stamped and judged on
	// (ADR-0203): every route's one reading ([authz.DecidedAt]), the guard's
	// proof of a credential presented here, and the questions'
	// ([queries.Sources.FleetTime]). REQUIRED: the engine's FleetTime().
	FleetTime fleettime.Clock

	// HealthInterval overrides the shared tick's cadence.
	HealthInterval time.Duration

	// Inbound wires the webhook edge. See [Inbound].
	Inbound Inbound

	// Config serves /config, normally a configapi.Service.
	Config guardedMounter

	// Setup serves /setup, normally a setupapi.Service: collecting what
	// an integration still needs and writing it, half into the sealed store
	// and half into the company document.
	Setup guardedMounter

	// Auth serves /auth, normally an authapi.Service: how a person
	// BECOMES a principal. Not all its routes are guarded: those a credential
	// is obtained through cannot require one, and which are which is named in
	// internal/api/auth's exemption list, held against the registration by a
	// gate in authapi (hence [authMounter], a mux it can NAME).
	//
	// OPTIONAL, for a suite about something else: `crewlet run` mounts one on
	// every node serving the API, company or none (ADR-0025), since the first
	// person signs in on a node that has met no company. An API with none
	// serves no /auth rather than a 503. ABSENT MEANS A NIL INTERFACE, never a
	// nil *authapi.Service inside one, which [New] cannot tell from a surface
	// that is there; [HumanSurfaces.Mount] is the one place that converts.
	Auth authMounter

	// IAM serves /iam, normally an iamapi.Service: the company's identity
	// directory.
	//
	// OPTIONAL, and nil — the routes ABSENT — is what a suite about
	// something else has. `crewlet run` always mounts it: every node
	// serving the API holds the directory from boot (ingress requires the
	// `data` role, ADR-0025), and a node with nobody in its company is
	// exactly where the first person is invited.
	IAM guardedMounter

	// Work serves the human write surface over Worklet
	// and knowledge base, normally a workapi.Service: the same tools a seat
	// and the operator's assistant hold, as routes a person reaches from a
	// browser or a script.
	//
	// OPTIONAL: nil leaves the routes ABSENT, as in a suite about something
	// else. `crewlet run` always mounts it, and the surface reads the halves
	// it serves PER REQUEST: a node's tracker and knowledge base come up with
	// its first company, possibly long after the API started, and a route of
	// a half the company does not run answers as its absence would. It also
	// holds the one operation nothing undoes, destroying a work item, decided
	// by the authority table like every other.
	Work guardedMounter

	// Artifacts serves /artifacts on this listener, normally an
	// artifactsapi.Service: uploads, publishes, shares, trash and purge,
	// view tickets and the raw bytes of a version's files, each route
	// stating its authority where it is mounted. Nil serves none, which is
	// what a node built without the artifacts domain has. The artifact
	// BYTES are never rendered here: they are served by the separate
	// api.artifacts listener, inside a sandboxed frame.
	Artifacts guardedMounter

	// ArtifactData serves an artifact's datastore under
	// /artifacts/{id}/data, normally an artifactdataapi.Service. Nil serves
	// none.
	ArtifactData guardedMounter

	// Datasets is what a dashboard artifact's datasets are read from: the
	// artifacts surface's board reads and the datastore. The surface itself
	// (internal/api/datasetsapi) is built here, because an engine dataset
	// is answered by THIS app's question registry and its agents overview,
	// on the viewer's own request (adr/0043). Nil serves none.
	Datasets *DatasetsSource

	// Rooms decides and feeds the socket's artifact rooms: who may join one
	// (the datastore's own admission, asked with the read verb), where an
	// artifact's datastore stands, this node's presence hub, and what its
	// appliers commit. Nil serves no room, which is what a node built
	// without the artifacts domain has and what a suite about something
	// else leaves out; `crewlet run` always wires it.
	Rooms *Rooms

	// People is told whom this node's sockets say is using the dashboard
	// ([presence.People]). Nil tells nobody, which is a node with no broker.
	People stream.People

	// Push is what the duty that tells people what is new on their devices
	// takes of the engine ([Push]). Nil runs none.
	Push *Push

	// IssuerChecks is the duty that asks the OpenID Connect issuer again whether each
	// sign-in through it stands. Nil runs none.
	IssuerChecks *issuercheck.Duty

	// IssuerWatch is this node's view of whether any node still asks. Nil runs none.
	IssuerWatch *issuercheck.Watch

	// Objectives is the node's service objective meter, which every
	// committed change the socket pushes is timed into (change visibility,
	// [stream.Objectives]). Nil records nothing; `crewlet run` always wires
	// the engine's.
	Objectives stream.Objectives

	// Models serves the model routes under /llm/providers/ and
	// /llm/device-sign-ins/, normally an llmapi.Service: a model's
	// credential tested before it is stored, its checks, a retry of a
	// sit-out, a host login's status and a device sign-in. The reads beside
	// them are questions ([queries.Sources.Models]).
	Models guardedMounter

	// Modules serves /modules, normally a modulesapi.Service: the
	// integrations the company installed, and a look at one before it is.
	Modules guardedMounter

	// Knowledge serves /knowledge, normally a knowledgeapi.Service: an
	// administrator's folder on its way into the company's knowledge base, a
	// page a request.
	Knowledge guardedMounter

	// Secrets serves /secrets, normally a secretsapi.Service: the fleet's
	// credential store.
	Secrets guardedMounter

	// OtelReceiver serves the sandbox telemetry edge. Nil serves none, and
	// the route is then ABSENT rather than refusing — an endpoint that
	// exists and answers 503 to everything reads as broken, while one that
	// is not there matches what the config says.
	//
	// It belongs to the API rather than to the engine because the route is
	// served by whichever node the box can reach, which need not be the
	// node whose engine minted the endpoint. That is why the token is
	// signed rather than stored. A node without the ingress role serves it
	// beside its probes, to its own host's boxes alone ([Probes]).
	OtelReceiver *sandbox.OtelReceiver

	// Bridge serves a running seat's tool surface to a harness over
	// MCP. Nil serves none, and the route is then ABSENT for the same
	// reason OtelReceiver's is.
	//
	// Unlike OtelReceiver it is the ENGINE's own: a session is a live tool
	// surface in the process holding the run's seat, and this bridge holds
	// this process's sessions and relays a call for any other seat to its
	// holder (internal/api/mcpbridge). A node without the ingress role
	// serves it beside its probes, to its own host's boxes alone
	// ([Probes]).
	Bridge *mcpbridge.Bridge

	// FleetLinks takes the links that other nodes of the company ask this
	// node's broker for over its API. Nil where the company's nodes share an
	// external NATS, which the route then says.
	FleetLinks *fleetlink.Server

	// Operator is Worklet and Doclet as ONE tool
	// catalogue, served to the people who run it — over MCP for an
	// operator's own AI assistant, and over the act route for a person at
	// the dashboard (ADR-0024) — and the one dispatch the human write
	// surface's tool-backed routes call. Nil serves none and both routes are
	// ABSENT.
	//
	// Built once, with the catalogue read PER CALL: the native halves arrive at
	// a node's first company, and an earlier request answers `503
	// no_active_revision`. [HumanSurfaces.Mount] hands it over. GUARDED: the
	// principal lands on each record as author.
	Operator *operator.Server

	// OperatorListens tells every MCP client listening on Operator's
	// transport that its tools changed ([OperatorListens]): it joins the
	// fleet's announcements at [App.Start], is told of this node's moves
	// through [App.OperatorToolsMoved], ends every stream at
	// [App.EndStreams] and leaves the fleet at [App.Stop].
	// [HumanSurfaces.Mount] is what hands it over, beside Operator. Nil
	// tells nobody, which is what a suite about something else has.
	OperatorListens *OperatorListens

	// Retention is the fleet's record of what the log may delete, for the
	// operator's backup acknowledgement.
	Retention retentionWriter

	// Nodes installs and lifts the eviction gate.
	//
	// REQUIRED. It was optional, and nil answered `503 no_state_log`, for
	// a node that had met no company and so ran no state log. There is no
	// such node here: the state log is the engine's core, started at boot
	// on every node that holds the estate, company or none, and the API is
	// served only on such a node — ingress requires the `data` role
	// (ADR-0025) — so every engine this API runs beside holds a gate, and a
	// nil is a wiring mistake, not a narrower node.
	Nodes NodeGate

	// Code is Gitlet — smart HTTP under /git/ on a node
	// whose roles name gitlet, and a coding box's under /box/git/ — and the
	// code domain's reads under /gitlet/ on every node, asked of the engine on
	// every request, with the box tokens a box route on a node not serving
	// Gitlet verifies by before it says why: see [CodeSurface]. /git/
	// and /gitlet/ are never on api.public (ADR-0085); /box/git/ is, admitted
	// by the run. REQUIRED, for [Options]' reason.
	Code CodeSurface

	// StateLogs re-anchors a log.
	StateLogs stateLogs

	// FleetBroker reads and changes the fleet broker's membership — see
	// [FleetBrokerControl].
	FleetBroker FleetBrokerControl

	// FleetNodes gives the fleet's nodes an administrator's orders, and says which
	// take no work — see [FleetNodeControl].
	FleetNodes FleetNodeControl

	// NodeRemovals removes nodes for good and has them back — see [NodeRemovalControl].
	NodeRemovals NodeRemovalControl

	// NodeJoins is how servers join the fleet — see [NodeJoinControl].
	NodeJoins NodeJoinControl

	// FleetGrowth is how the company's data comes to be kept on three nodes in place of one — see [engine.FleetGrowing]. Every engine has one, so
	// it is required like [NodeRemovalControl].
	FleetGrowth FleetGrowthControl

	// FleetSettings is what the whole fleet has one value of — see [FleetSettingsControl].
	FleetSettings FleetSettingsControl

	// DeadLetters lists and discards the wake feeds' dead letters — see
	// [FeedDeadLetters].
	//
	// REQUIRED, for [Options]' reason: every engine [engine.New] builds
	// keeps its feeds' dead letters through one ledger over its queue, and
	// the entries are the broker's, so a node serving the API answers for
	// every feed whether or not its own logs are running.
	DeadLetters FeedDeadLetters

	// Backup copies this node's durable state to a path an operator
	// names.
	Backup backupTaker

	// Identity says whether anybody is enrolled, for /health. See
	// [Identity].
	//
	// Optional, and nil is what a suite about something else has: with
	// nothing to ask about who is in the company, the health body leaves
	// the field out rather than calling the company unclaimed. `crewlet
	// run` always wires it, over the identity estate every data node runs
	// from boot — and only a data node serves the API (ingress requires
	// `data`, ADR-0025).
	Identity Identity

	// Estate answers whether this node can answer from the replicated
	// estate at all, for /ready. See [EstateFloor].
	//
	// Optional, and nil is what a suite about something else has: an API
	// with no estate to judge is ready on its other terms. `crewlet run`
	// always wires it ([engine.Engine.SeatsServiceable]), which itself
	// answers ready for a company whose tracker and knowledge base are
	// both a vendor's — there is nothing of theirs to route. What nil must
	// NOT be read as is "assume the worst": a node with nothing to judge
	// would then never be ready.
	Estate EstateFloor

	// Audit is where a backup, an MCP server's restart and a watch of a seat's
	// browser publish their runtime audit records: this node's own queue,
	// whose publish listener writes the event store. The operator surface is
	// handed the same one by whoever builds it ([operator.Options.Audit]).
	// REQUIRED: copying every credential the company holds to a directory
	// somebody named is the one call an audit is most often opened to find.
	Audit operator.AuditPublisher

	// Operate is what the operate surface reads and writes beyond the App's
	// own. Required where Tier A sets the operate grant (operate.go).
	Operate OperateSources

	// Assets overrides the embedded dashboard tree. Nil serves the one
	// compiled into the binary, which is what every deployment does; a
	// test supplies its own to assert about serving rather than about the
	// dashboard's current contents.
	Assets fs.FS
}

// New assembles the app, or refuses a missing required dependency by name.
// See [Options] for which are required and why.
//
// The auth guard is mounted UNCONDITIONALLY. Tier A supplies the posture, never
// the existence of a check — see the auth package for what the alternative
// costs.
func New(opts Options) (*App, error) {
	if err := opts.missing(); err != nil {
		return nil, err
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	state := opts.State
	if state == nil {
		// ON THE APP'S CLOCK: the live spend window is labelled by the
		// projection's, and one on the wall clock beside a pinned Now
		// would answer the surface's questions on two clocks.
		state = livestate.New(livestate.WithClock(now), livestate.WithLeaseTTL(opts.LeaseTTL))
	}

	a := &App{
		guard: auth.New(opts.Bootstrap, opts.FleetTime).BindSeats(opts.SeatBindings).
			WithSignIn(signInPolicyOf(opts.Bootstrap, companyOf(opts.Sources.Company))).
			WithDevPrincipal(opts.DevPrincipal).WithSessions(opts.Sessions).
			WithTokens(opts.Tokens).
			WithAudit(opts.AuthEvents),
		csrf:         auth.NewCSRF(opts.Bootstrap),
		state:        state,
		runtime:      opts.Runtime,
		gitGap:       gitExchangeGap,
		nodeID:       opts.Sources.NodeID,
		queueBackend: opts.QueueBackend,
		now:          now,
		fleet:        opts.FleetTime,
		// DERIVED FROM THE SOURCE THAT ALREADY EXISTS, rather than a
		// second field an embedder could set inconsistently with it:
		// Sources.Company reads the CURRENT epoch, and "is there one" is
		// the whole question [App.Configured] asks.
		company:     opts.Sources.Company,
		estateFloor: opts.Estate,
		identity:    opts.Identity,
	}
	var err error
	// --- the Dashboard Assistant's grants (WP1) ---
	if opts.Dispatcher != nil && opts.Dispatcher.Delegations() != opts.Delegations {
		return nil, errors.New("api: Options.Dispatcher sends grants that " +
			"Options.Delegations did not mint; build it with auth.NewDispatcher " +
			"over the same delegations")
	}
	if err = a.guard.BindDelegations(opts.Delegations); err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	a.stream, err = stream.NewService(state, stream.Options{
		Health: a.streamHealth,
		// The SAME set /ready refuses on, read from the one place it is
		// declared — see [framePosture].
		Posture: framePosture,
		// Read through the SOURCES rather than captured, for the same
		// reason every other read here is: a config apply replaces the
		// company, and a directory captured at boot would keep linking a
		// removed seat and miss every seat added since.
		Seats: opts.Sources.Seats,
		// The fleet's time a watch and an audience are decided on.
		Fleet: opts.FleetTime,
		// The three config-derived surfaces, read live for the same
		// reason Seats is: an apply replaces the company. The roster is
		// the CONFIGURATION alone: what each seat is doing comes from the
		// live projection over the placement below.
		Roster: func() []map[string]any { return roster(opts.Sources.Company) },
		Org:    func() any { return orgProjection(opts.Sources.Company, opts.Sources.AwaitingRestart) },
		Tools:  func() any { return toolRows(opts.Runtime) },
		// The CONFIGURED rows only. The dispatch ledger is a store read
		// and the snapshot makes none; the screen fetches that half
		// itself through the `schedules` question.
		Schedules: func() any { return opts.Sources.ConfiguredSchedules() },
		// WHICH SEATS SOME NODE HOLDS, from the fleet's lease table, for
		// the seat-state vocabulary's `unplaced`.
		Placement: func() (map[string]bool, error) {
			return placementTick(opts.Sources.Company, opts.Sources.Coord, opts.Runtime)
		},

		// WHO LEADS WHOM, which a `watch` frame is decided by — the SAME
		// seam the `work_inbox` question about the same seat asks.
		Chart: opts.Sources.Chart,
		// AND WHOSE RECORD A LOGIN NAMES, which a `watch` frame naming
		// one is resolved through — the SAME seam that question resolves
		// the same name through, so a watch is installed on the record
		// the frames are pushed to.
		Holders: opts.Sources.Holders,

		// THE ARTIFACT ROOMS, every half or none ([Rooms]).
		Rooms:   opts.Rooms.streamRooms(),
		People:  opts.People,
		Metrics: opts.Rooms.metrics(),
		// THE NODE'S OBJECTIVE METER, whatever the company keeps: every
		// committed change the socket pushes is timed into it, an inbox
		// movement as much as a room's, and a meter carried by the rooms
		// left the inbox untimed on every node that serves none.
		Objectives: opts.Objectives,

		Now:            now,
		HealthInterval: opts.HealthInterval,
	})
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	// AND WHAT EACH ARTIFACT'S APPLIERS COMMITTED, pushed to the sockets in
	// its room: this node's own appliers while its copy serves and a sound
	// peer's, relayed, while it does not, with every room told to re-read at
	// each switch (the engine's live relay).
	if r := opts.Rooms; r != nil && r.Feed != nil {
		a.stopRooms = append(a.stopRooms,
			r.Feed.OnArtifactsMoved(a.stream.ArtifactsMoved),
			r.Feed.OnArtifactDataMoved(a.stream.ArtifactDataMoved))
	}
	// AND WHOSE INBOX MOVED, pushed to the sockets watching each seat —
	// and when what this node hears has a gap, every watched inbox read
	// again.
	opts.Inbox.SetOnInboxMoved(a.pushInboxMoved)
	opts.Inbox.SetOnInboxGap(a.pushInboxGap)
	// AND WHOSE CREDENTIALS MOVED, deciding the sockets opened with them
	// again.
	opts.Credentials.SetOnIdentityMoved(a.pushIdentityMoved)
	// AND THE COMPANY'S OWN CHAT, on the socket mounted below — told so
	// once this app is built, not before: a build that failed past here
	// serves no socket, and a hub told otherwise would follow a peer's
	// batches for nobody.
	a.chatLive = opts.ChatLive

	tree := opts.Assets
	if tree == nil {
		tree = static.FS()
	}
	policy, err := dashboardPolicy(opts.Bootstrap)
	if err != nil {
		return nil, err
	}
	files := newAssets(tree, policy)

	// ONE registry, and both transports go through it. Two surfaces
	// answering one question from two implementations is how they end up
	// disagreeing with nobody noticing.
	sources := opts.Sources
	sources.FleetTime = opts.FleetTime
	if sources.State == nil {
		sources.State = state
	}
	// THE BROKER'S MEMBERSHIP IS READ THROUGH THE SAME SEAM ITS REMOVAL IS
	// MADE THROUGH, so one wiring serves the question and the gesture.
	if sources.FleetBroker == nil {
		sources.FleetBroker = opts.FleetBroker
	}
	// WHO IS AWAY, likewise, through the seam a node is told to go through, who was removed, who joins, and what goes on inside each.
	if sources.FleetNodes == nil {
		sources.FleetNodes = opts.FleetNodes
	}
	if sources.NodeRemovals == nil {
		sources.NodeRemovals = opts.NodeRemovals
	}
	if sources.NodeJoins == nil {
		sources.NodeJoins = opts.NodeJoins
	}
	if sources.FleetGrowth == nil {
		sources.FleetGrowth = opts.FleetGrowth
	}
	if sources.NodeLooks == nil && opts.FleetNodes != nil {
		sources.NodeLooks = nodeLooks{opts.FleetNodes}
	}
	// ONE CLOCK PER APP. The questions read [queries.Sources.Now] while the
	// stream service and the webhook edge read [Options.Now], so a caller
	// that pinned the app's clock and not the sources' had its pushes and
	// deliveries at the pinned instant and its answers on the wall clock — a
	// question stamping "now" on its answer answered a REST call and a socket
	// call a second apart with two different instants, and a test that pinned
	// the app to compare one question across both transports compared two
	// wall-clock readings instead. A caller that pinned the sources' own clock
	// keeps it. (The live spend window is labelled by the projection, on the
	// clock it was aged on — which a nil State builds on this one: see
	// [Options.State].)
	if sources.Now == nil {
		sources.Now = now
	}
	// Which built-ins a seat is offered: the registry the engine applied,
	// the pair its runner adds, which only the engine holds, and what that
	// registry withholds from each agent, which only the engine decides.
	sources.Builtins = opts.Runtime.Builtins
	// And what every node's MCP servers list, which only the engine
	// watches.
	sources.MCPListings = opts.Runtime.Listings()
	// And how each server's instances are, which only the engine can ask
	// the nodes holding them.
	sources.MCPInstances = opts.Runtime.MCPInstances()
	// And the node's latest alarm evaluation, which the Models and the MCP
	// servers answers carry their kinds from.
	sources.Alarms = opts.Runtime.LatestAlarms
	sources.AlarmsEvaluated = opts.Runtime.AlarmsEvaluated
	// And what the fleet's answers say of this node's alarms, whether or not its
	// heartbeat still gets out.
	sources.AlarmMarks = opts.Runtime.AlarmMarks
	// And what it judges of the company.
	sources.AlarmRuns = opts.Runtime.AlarmRuns
	// And every seat's pause, which the advisor reads for a failure's.
	sources.Pauses = opts.Runtime.SeatPauses()
	// And what each agent may do, for the go-live check's review.
	sources.AgentAccess = opts.Runtime.AgentAccess()
	// And what delegates decided, where the runtime keeps an access log
	// (ADR-0125).
	if d, ok := opts.Runtime.(delegatedRuntime); ok {
		sources.Delegated = d.DelegatedReads()
		sources.DelegatedCode = d.DelegatedCode()
	}
	// And how its modules' apps, and links to them, are drawn.
	if l, ok := opts.Runtime.(linkRuntime); ok {
		sources.ModuleLinks, sources.ModuleApps = l.ModuleLinks, l.ModuleApps
	}
	// And what agents asked for at a module's app (ADR-0171).
	if g, ok := opts.Runtime.(growthRuntime); ok {
		sources.Growth = g.GrowthReads()
	}
	// And the company's atlas, where the runtime reads one (ADR-0126).
	if a, ok := opts.Runtime.(atlasRuntime); ok {
		sources.Atlas = a.AtlasReads()
	}
	// And each server's latest test, which every node reads from the
	// coordination store.
	sources.MCPChecks = opts.Runtime.MCPChecks()
	sources.IssueReports = opts.Runtime.IssueReports()
	// And whether the company has email, as this node judges it.
	sources.Email = opts.Runtime.Email()
	// And what its agents got and sent, for the people who may read it.
	emails := opts.Runtime.EmailBook()
	sources.EmailBook = emails
	// And a running executor's live output, which only the engine reads,
	// from the node hosting the run's box.
	sources.ExecutorTail = opts.Runtime.ExecutorTails()
	// And what state a seat's browser is in, which only the engine reads,
	// from the run's record and the node holding the seat.
	sources.ExecutorBrowser = opts.Runtime.ExecutorBrowsers()
	// THE OPERATING INSIGHTS, over the fleet's record, sending only from a
	// public build (ADR-0101's origin rule) to the relay's constant address.
	if sources.Insights != nil {
		origin := issuereport.OriginOf(version.String())
		// A BUILD THAT SENDS NOTHING HAS NO SENDER AT ALL.
		var send func(context.Context, []byte) (int, error)
		if origin.InertReason() == "" {
			send = insights.NewSender(issuereport.NewClient(), insights.RelayURL)
		}
		a.insights = sources.InsightSharer(origin, send)
	}
	// THE ADVISOR, where this node reaches its log: its questions read it,
	// its routes write a person's decisions to it, and its duty runs here
	// while this node holds the duty's lease (built below, once every
	// source the duty reads is set).
	advisorRT, _ := opts.Runtime.(advisorRuntime)
	if advisorRT != nil {
		if reads, writes, ok := advisorRT.AdvisorLog(); ok {
			sources.Advisor, sources.Machines, a.advisor = reads, reads, advisorLog{reads, writes}
		}
	}
	// And each server's OAuth grant, which every node reads from the
	// coordination store, with the addresses a vendor is given.
	sources.MCPGrants = opts.Runtime.MCPGrants()
	// And the OAuth clients a person registered, for the redirect notice.
	sources.OAuthClients = opts.Runtime.OAuthClients()
	// And the store a server's values are sealed in, whose rows (never a
	// value) its detail reads them against: the one the routes write.
	sources.Secrets = opts.Runtime.MCPValues()
	// SETTINGS › MCP & TOOLS' OWN ROUTES (internal/api/mcpapi), over the
	// company this node applied, the community registry it names and, for
	// one server's detail, the sources as they stand here, every field the
	// detail reads set above: built here rather than handed in, because the
	// app already holds the one company reader every answer takes it from.
	// A DRAFT IS HELD TO THE CONFIGURATION'S OWN DRY RUN, where this app
	// serves one: a nil service leaves the draft test answered unavailable,
	// never a nil pointer behind an interface.
	var drafts mcpapi.DraftChecker
	var documents mcpapi.ValueDocuments
	var toolDocuments mcpapi.ToolDocuments
	if sources.Config != nil {
		drafts, documents, toolDocuments = sources.Config, sources.Config, sources.Config
	}
	mcpSurface, err := mcpapi.New(mcpapi.Options{Company: func() *config.Company {
		if sources.Company == nil {
			return nil
		}
		company, _ := sources.Company()
		return company
	}, Detail: sources.MCPServer, Restarter: opts.Runtime.MCPRestarter(), Checker: opts.Runtime.MCPChecker(),
		Drafts: drafts, Documents: documents, Tools: toolDocuments, Values: opts.Runtime.MCPValues(), Now: now,
		SignIns: opts.Runtime.MCPSignIns(), Approvals: opts.Runtime.MCPApprovals(), HeldCalls: sources.HeldCalls,
		Cards:   opts.Runtime.GrowthCards(),
		Reviews: reviewDesk(sources, opts.Runtime.MCPAccepted()), Audit: opts.Audit,
		// OVER THE CHART, which an approval asks: whether the caller leads
		// the seat whose run made the held call.
		Guard: authz.ContextGuard(sources.Chart, opts.FleetTime), Clock: opts.FleetTime})
	if err != nil {
		return nil, err
	}
	// SETTINGS › ACCESS'S TRUSTED REPOSITORY CONFIGS, each seat's handle read
	// off the chart the node runs, and each revoke audited.
	trustSurface, err := repoconfigapi.New(repoconfigapi.Options{Store: opts.Runtime.RepoConfigTrusts(),
		Org: func() *org.Organization {
			if sources.Company == nil {
				return nil
			}
			_, o := sources.Company()
			return o
		}, Audit: opts.Audit, Clock: opts.FleetTime})
	if err != nil {
		return nil, err
	}
	// THE STOP OF AGENTS' EMAIL, beside the switch the configuration holds,
	// and what an administrator erases of it. The original of an email is
	// handed out on the very decision, and refused in the very words, of the
	// question about that email.
	emailSurface, err := emailapi.New(emailapi.Options{Store: opts.Runtime.EmailStops(), Audit: opts.Audit,
		Book: emails, Off: opts.Runtime.EmailIsOff, Readable: sources.ReadableEmail, Failed: writeQueryError,
		Clock: opts.FleetTime, Now: now})
	if err != nil {
		return nil, err
	}
	// A SEAT'S BROWSER, streamed to a person who may watch it, where the
	// engine built followers: decided as `executor_browser` is, by the same
	// decision over the same record, and held to its credential as the
	// socket is (internal/api/browserapi).
	// TAKEN by a person who may steer the seat, where the engine's store
	// offers the control class: decided on the run's record and the holder's
	// view, and handed back through the seat's holder, which a node with
	// followers always reads and asks, so browserapi.New refuses a control
	// missing any of them rather than mounting none. Whether the person
	// asking may take it is offered on `executor_browser` too, its reader
	// asked with the take's own admission (browserapi.Service.Offering).
	if watches := opts.Runtime.BrowserWatches(); watches != nil {
		o := browserapi.Options{Watches: watches, Decide: sources.MayWatchBrowser,
			Recheck: sources.WatchDecision, Holds: a.stream, Credentials: a.guard,
			Chart: sources.Chart, Clock: opts.FleetTime, CrossSite: a.csrf, Audit: opts.Audit, Now: now}
		if controls := opts.Runtime.BrowserControls(); controls != nil {
			o.Controls, o.Runs, o.Views = controls, sources.Sandbox, opts.Runtime.BrowserViews()
			// A TAKE ON A DRAINING NODE is served only as the caller's own take
			// asked again, any other refused with the drain gate's own
			// refusal: the gate serves its route for a hold's renewal.
			o.Inputs, o.Drain = opts.Runtime.BrowserInputs(), takeDrain{a}
			o.Company = func() *org.Organization {
				if sources.Company == nil {
					return nil
				}
				_, company := sources.Company()
				return company
			}
		}
		a.browser, err = browserapi.New(o)
		if err != nil {
			return nil, fmt.Errorf("api: %w", err)
		}
		sources.ExecutorBrowser = a.browser.Offering(sources.ExecutorBrowser)
	}
	// Only the engine knows which parsers registered and what its ${VAR}s
	// resolved to, so both are read off the runtime rather than taken from
	// the caller: one source for each, and the one that actually knows.
	sources.Routed = func(ctx context.Context) []string {
		return opts.Runtime.Snapshot(ctx).RoutedSources
	}
	sources.Verifiable = func(ctx context.Context) []string {
		return opts.Runtime.Snapshot(ctx).VerifiableSources
	}
	// WHAT THIS PRINCIPAL MAY DO, from the SAME catalogue the act route
	// serves and the same authority every one of its tools is decided by:
	// a list computed anywhere else would be a second opinion about which
	// buttons work. A caller that supplied its own keeps it.
	if sources.Acts == nil && opts.Operator != nil {
		sources.Acts = opts.Operator.Acts
	}
	// --- the Dashboard Assistant's routes (WP8) ---
	// WHETHER THE ASK PILL IS LIT, from the surface whose routes the pill
	// opens, so the viewer and a refused question cannot disagree.
	if sources.Assistant == nil && opts.Assistant != nil {
		sources.Assistant = opts.Assistant.Viewer
	}
	// WHO MAY CHANGE THE COMPANY DOCUMENT, from the same Tier A the config
	// surface enforces it from, so the viewer offers exactly the edits that
	// surface admits (ADR-0030). A caller that supplied its own keeps it.
	if sources.CompanyWriters == nil && opts.Bootstrap != nil {
		sources.CompanyWriters = slices.Clone(opts.Bootstrap.API.Auth.CompanyWriters)
	}
	if opts.Bootstrap != nil && opts.Bootstrap.API.Artifacts.ExternalBase() != "" {
		sources.ArtifactPages = true
	}
	// WHETHER DICTATION IS OFFERED, from the recognizer the socket serves.
	if sources.Dictation == nil && opts.Dictation != nil {
		sources.Dictation = opts.Dictation.Availability
	}
	// HOW A PERSON SIGNS IN HERE: the company's policy within this node's
	// limits. A caller that supplied its own keeps it.
	if sources.SignIn == nil && opts.Bootstrap != nil {
		sources.SignIn = &opts.Bootstrap.API.Auth
	}
	// GITLET'S ROWS, AS QUESTIONS, read from the one code surface
	// this app is handed and asked on every question, with why this node
	// serves none in the read surface's vocabulary — the reason the git
	// routes answer from that same surface (code.go). Never a caller's own
	// source beside it: one surface, so a clone and a listing asked of one
	// node cannot disagree about whether it hosts code.
	sources.Code = codeQuestions{surface: opts.Code}
	// THE ADVISOR'S DUTY AND ITS FINDING READS take sources by value, so
	// they are built from the sources as complete as the questions are.
	if a.advisor != nil {
		// WHAT IT DOES BY ITSELF goes to this app's own routes, once they are
		// mounted (below). A nil source leaves it nothing to do, never a nil
		// pointer behind an interface.
		var acts modelpass.Acts
		if sources.Config != nil {
			if a.advisorActs, err = newAdvisorActs(sources.Config.FleetCompany); err != nil {
				return nil, err
			}
			acts = a.advisorActs
		}
		// ITS DEEP RUN ASKS THE REGISTRY built below, at the time it asks.
		a.advisorDuty = sources.AdvisorDuty(duty.LogOf(a.advisor, a.advisor, time.Now), advisorRT.AdvisorClaim(),
			func(ctx context.Context, what string, p queries.Params) (any, error) {
				return a.queries.AnswerWith(ctx, what, p)
			}, acts)
		a.advisorFinding = sources.AdvisorFindingOf
		if sources.Config != nil {
			a.advisorConfig = sources.Config
		}
		if sources.Work != nil {
			a.advisorWork = sources.Work
		}
	}
	if a.push, err = a.pushDuty(opts.Push, sources); err != nil {
		return nil, err
	}
	a.issuerChecks, a.issuerWatch = opts.IssuerChecks, opts.IssuerWatch
	a.queries = queries.NewRegistry()
	queries.Register(a.queries, sources)
	a.sources = sources
	a.backup, a.audit = opts.Backup, opts.Audit
	a.retention, a.nodes = opts.Retention, opts.Nodes
	// WHETHER THIS NODE SERVES GIT is its Tier A roles' answer, never the
	// company's: a node that lists its roles serves git only if it names
	// it, and an undeclared node has every role. Which company it serves is
	// asked per request (code.go).
	a.code = opts.Code
	a.servesGit = servesGit(opts.Bootstrap)
	a.listens = opts.OperatorListens
	a.stateLogs = opts.StateLogs
	a.fleetBroker = opts.FleetBroker
	a.fleetNodes = opts.FleetNodes
	a.nodeRemovals = opts.NodeRemovals
	a.fleetGrowth = opts.FleetGrowth
	a.nodeJoins = opts.NodeJoins
	a.fleetSettings = opts.FleetSettings
	a.deadLetters = opts.DeadLetters

	// ONE TABLE, keeping every pattern it is handed: see [routeTable].
	mux := &routeTable{mux: http.NewServeMux()}
	mux.Handle("GET /health", http.HandlerFunc(a.serveHealth))
	mux.Handle("GET /ready", http.HandlerFunc(a.serveReady))
	mux.Handle("GET /query/{what}", http.HandlerFunc(a.serveQuery))
	// The NAMED read routes — the public REST API. Adapters over the same
	// registry the generic form above reaches; see rest.go.
	a.mountReads(mux)
	// THE DEPLOYMENT'S OWN CONTROLS — the backup, the retention gestures,
	// the fleet broker's membership and the wake feeds' dead letters — each
	// mounted with the grant it takes, and failing the boot where a policy
	// is missing.
	if err := a.mountDeployment(mux); err != nil {
		return nil, fmt.Errorf("api: mount the deployment's controls: %w", err)
	}
	// The Advisor: a run now and a person's decision on a finding (ADR-0164).
	if err := a.mountAdvisor(mux); err != nil {
		return nil, err
	}
	// Gitlet and its reads: git on a node with the gitlet
	// role — a person's routes each on the verb it is decided by, failing
	// the boot where a policy is missing, and a coding box's on the table
	// itself, admitted by its run — and the reads on every node. See code.go.
	if err := a.mountCode(mux); err != nil {
		return nil, fmt.Errorf("api: mount Gitlet's routes: %w", err)
	}
	// The repair of every damaged copy, on every node too. See coderepair.go.
	if err := a.mountCodeRepair(mux); err != nil {
		return nil, fmt.Errorf("api: mount the repair of Gitlet's damaged copies: %w", err)
	}
	mux.Handle(auth.SocketPath, stream.Handler(a.guard, a.csrf, a.stream, a.answer, a.chatLive))
	// DICTATION, admitted and kept decided by the live socket's own rules.
	a.dictation = opts.Dictation
	if a.dictation == nil {
		a.dictation = speech.Disabled{}
	}
	var dictationLimits config.Dictation
	if opts.Bootstrap != nil {
		dictationLimits = opts.Bootstrap.Dictation
	}
	mux.Handle(dictation.Path, dictation.New(a.guard, a.csrf, a.stream, a.dictation,
		dictation.Limits{Session: dictationLimits.Session(), Idle: dictationLimits.Idle()}))
	// The OPERATOR surface: the same tracker and knowledge tools a seat
	// holds, offered to a person's own assistant over MCP and to the person
	// themself over the act route. Under its own
	// prefix rather than under /mcp/, which is exempt from the guard
	// wholesale for the sandbox bridge — see operator.MCPPath.
	a.mountOperator(mux, opts.Operator)
	// THE OPERATE SURFACE, under its own grant and exempt from the guard,
	// where Tier A sets one (operate.go).
	a.mountOperate(mux, opts.Bootstrap.Operate, opts.Operate)
	// --- the Dashboard Assistant's routes (WP8) ---
	// THE ASSISTANT, every route on one of its two verbs. Its grants are
	// refused under this prefix whatever they carry (auth.AssistantPrefix),
	// so it can never be reached through itself.
	if opts.Assistant != nil {
		if opts.Delegations == nil || opts.Dispatcher == nil {
			return nil, errors.New("api: Options.Assistant needs Options.Delegations and " +
				"Options.Dispatcher: every call a turn makes carries a grant they mint " +
				"and send")
		}
		if err := opts.Assistant.Routes(mux, func(r *http.Request) (context.Context, func()) {
			return a.stream.While(a.guard, r)
		}); err != nil {
			return nil, fmt.Errorf("api: mount the assistant surface: %w", err)
		}
	}
	// The dashboard shell and its assets. All five paths are exempt from
	// the guard: the page that prompts for a token cannot itself require
	// one, and it ships no data — every byte it renders comes from an
	// authenticated fetch.
	mux.Handle("GET /{$}", http.RedirectHandler(auth.PathDashboard, http.StatusFound))
	mux.Handle("GET "+auth.PathDashboard, http.HandlerFunc(files.serveIndex))
	// THE SLASH FORM IS THE SAME PLACE, and the one people type and tools
	// append. An exact pattern matches one spelling, so `/dashboard/` was the
	// mux's own JSON 404 on the address of the product. Redirected rather than
	// served twice: the shell's links and its invitations are built on one
	// spelling, and a browser carries the fragment (the screen) across.
	mux.Handle("GET "+auth.PathDashboardSlash+"{$}", http.RedirectHandler(auth.PathDashboard, http.StatusFound))
	mux.Handle("GET /favicon.ico", http.HandlerFunc(files.serveFavicon))
	mux.Handle("GET /static/", http.HandlerFunc(files.serveStatic))
	// AN ARTIFACT'S LINK, exempt as the shell is: it opens the artifact's
	// page and decides nothing (artifactlink.go, ADR-0200).
	link := artifactLink{}
	if opts.Bootstrap != nil {
		link.base = opts.Bootstrap.API.ExternalBase()
	}
	mux.Handle(artifactLinkPattern, http.HandlerFunc(link.serve))
	// The inbound edge. Exempt from the guard by prefix (see the auth
	// package) because each route authenticates by provider credential,
	// which is why every one of them verifies before it does anything.
	if err := a.mountWebhooks(mux, opts.Inbound, opts.Runtime.OAuthLanding(), link.base, now); err != nil {
		return nil, err
	}
	// The SANDBOX TELEMETRY edge, exempt by the same prefix rule and for
	// the same reason: the exporter inside a box holds no API token, and
	// giving it one would hand a sandbox the credential that reads the
	// whole company. Its per-run token is in the path instead. So is the
	// tool bridge's; and a coding box's git, the third edge, is mounted with
	// Gitlet's routes above, its run's token its Basic password.
	mountOTLP(mux, opts.OtelReceiver)
	mountBridge(mux, opts.Bridge)
	mountFleetLink(mux, opts.FleetLinks)
	a.mountNodeJoin(mux)
	// The config surface, every route on a grant, reads included:
	// reading it exposes the whole company document and writing it
	// changes the company.
	//
	// These three, like the chart below, fail the boot on a route mounted
	// with no policy — see [guardedMounter] for what they decided before.
	//
	// A REFUSED WRITE to the config, the secrets or a model logs one line
	// ([refusalMux]), under the surface's own logger; setup is the
	// first-run wizard's and logs its own outcomes.
	for _, surface := range []struct {
		name string
		m    guardedMounter
		log  *slog.Logger
	}{
		{"config", opts.Config, logging.Get("api.config")},
		// /secrets is how a rotation reaches a fleet at all — the
		// coordination broker is inside the engine's process on the
		// default topology, so no second process can write the store —
		// and its listing alone says which credentials a company holds.
		{"secrets", opts.Secrets, logging.Get("api.secrets")},
		// Connecting an integration without a shell, reads included —
		// the list of which credentials a company has NOT configured is
		// worth as much to an attacker as the ones it has.
		{"setup", opts.Setup, nil},
		// A MODEL'S CREDENTIAL, CHECKS AND SIGN-INS, each route on its
		// own verb (internal/api/llmapi).
		{"models", opts.Models, logging.Get("api.llm")},
		// WHAT AN INTEGRATION FROM OUTSIDE ASKS FOR, before `/config`
		// installs it (internal/api/modulesapi).
		{"modules", opts.Modules, logging.Get("api.modules")},
		// THE COMPANY'S OWN PAGES, written with its own account in the app
		// that they are in (internal/api/knowledgeapi).
		{"knowledge", opts.Knowledge, logging.Get("api.knowledge")},
		// SETTINGS › MCP & TOOLS' OWN ROUTES: its reads, and gestures
		// that record every call of theirs, refused ones included, as an
		// `mcp_server_acted`, so no refused write logs a line here.
		{"mcp", mcpSurface, nil},
		// A REVOKE RECORDS EVERY CALL OF ITS OWN, refused ones included,
		// as a `repo_config_trust_acted`.
		{"repository config trusts", trustSurface, nil},
		// EVERY CALL OF IT IS RECORDED, refused ones included, as an
		// `operator_acted`.
		{"email", emailSurface, nil},
	} {
		var mounted authz.Mux = mux
		if surface.log != nil {
			mounted = refusalMux{Mux: mux, log: surface.log}
		}
		if err := surface.m.Routes(mounted); err != nil {
			return nil, fmt.Errorf("api: mount the %s surface: %w", surface.name, err)
		}
	}
	// A SEAT'S BROWSER: its stream, a read, and a person's hold on it (a
	// take, a renewal, a release, a hand-back, a batch of input). Mounted
	// unwrapped, so no refusal logs `write_refused` ([refusalMux]): a refused
	// read changes nothing, and a refused gesture nothing but a hold it
	// revokes or a take it lets go, which the surface records itself
	// (`executor_browser_controlled`).
	if a.browser != nil {
		if err := a.browser.Routes(mux); err != nil {
			return nil, fmt.Errorf("api: mount the browser surface: %w", err)
		}
	}
	// AND THE WAY IN. Mounted after the guarded surfaces and before the
	// chart's, which is a matter of reading order rather than routing:
	// Go's mux prefers the more specific pattern whichever way round they
	// are declared.
	if opts.Auth != nil {
		opts.Auth.Routes(mux)
	}
	// THE IDENTITY DIRECTORY, a mount that can fail: its routes carry their
	// authority with their registration, so a policy that is missing or
	// names a verb the table has no rule for is refused now rather than
	// serving an ungated route for the life of the process.
	if opts.IAM != nil {
		if err := opts.IAM.Routes(mux); err != nil {
			return nil, fmt.Errorf("api: mount the identity surface: %w", err)
		}
	}
	// AND THE HUMAN WRITE SURFACE, which fails the same way for the same
	// reason: every route states its authority where it is mounted.
	if opts.Work != nil {
		if err := opts.Work.Routes(mux); err != nil {
			return nil, fmt.Errorf("api: mount the work surface: %w", err)
		}
	}
	// AND THE ARTIFACTS SURFACES, for the same reason.
	if opts.Artifacts != nil {
		if err := opts.Artifacts.Routes(mux); err != nil {
			return nil, fmt.Errorf("api: mount the artifacts surface: %w", err)
		}
	}
	if opts.ArtifactData != nil {
		if err := opts.ArtifactData.Routes(mux); err != nil {
			return nil, fmt.Errorf("api: mount the artifact datastore surface: %w", err)
		}
	}
	if opts.Datasets != nil {
		if err := a.mountDatasets(mux, opts.Datasets, opts.Sources.Chart); err != nil {
			return nil, fmt.Errorf("api: mount the dashboard datasets surface: %w", err)
		}
	}
	// The browser posture wraps the credential one: a preflight carries no
	// credential, so inside the guard every preflight to a guarded route
	// answers 401 and the real request is never sent ([auth.CORS.Middleware]).
	//
	// The security headers go outside both, before routing, so a refusal, a
	// preflight and the responses no handler writes deliberately (the mux's
	// own 404 and 405, the redirect from `/`) carry them. A handler serving a
	// page replaces the policy with its own. The drain gate sits inside all
	// three, next to the routes it refuses: see [App.drainGate].
	a.cors = auth.NewCORS(opts.Bootstrap)
	// THE ORDER IS THE ARGUMENT. Outermost is the page policy. Then the
	// CANONICAL-PATH refusal, before anything reads the path: the partition and
	// guard decide from `r.URL.Path`, and `/webhooks/../config` reads to them as
	// a public prefix and to ServeMux as another route. Then the PARTITION
	// ([partition]). Then CORS, which must answer a preflight before the guard
	// (no credential on one). Then the guard, then CSRF INSIDE it, because the
	// credential's SHAPE decides whether a missing Origin is a refusal. Innermost,
	// the mux's own 404 and 405 are answered in the engine's envelope
	// ([httpjson.Mux]): a code-less refusal reads as something in front of the
	// node. One chain whatever the listeners: with api.public both sockets serve
	// it behind a partition, so a route is mounted, guarded and drained once.
	a.routes, a.handlers = mux.patterns, mux.handlers
	a.policies = mux.policies
	chain := a.cors.Middleware(a.guard.Middleware(a.csrf.Middleware(
		a.drainGate(httpjson.Mux(mux.mux)))))
	// Each socket says whether it is HTTPS by its OWN address
	// ([servedOverHTTPS]): the sides are published apart (private http beside
	// public TLS), and the public side serves browser pages (a trip's
	// return, a sign-in's landing) that need Strict-Transport-Security.
	if opts.Bootstrap == nil || !opts.Bootstrap.API.Public.Enabled() {
		a.handler = servedOn(opts.Bootstrap, false, chain)
	} else {
		a.handler = servedOn(opts.Bootstrap, false, partition(false, chain))
		a.public = servedOn(opts.Bootstrap, true, partition(true, chain))
	}
	// --- the Dashboard Assistant's dispatcher (WP1) ---
	if err := bindDispatcher(opts.Dispatcher, a.handler); err != nil {
		return nil, err
	}
	if a.advisorActs != nil {
		if err := a.advisorActs.open(a.AssistantRoutes(), a.handler); err != nil {
			return nil, err
		}
	}
	a.chatLive.AttachSockets()
	return a, nil
}

// --- the Dashboard Assistant's dispatcher (WP1) ---

// bindDispatcher binds the assistant's dispatcher, when there is one, to the
// handler api.port serves: the whole chain a click meets, and never the public
// listener's, which serves none of the routes a grant may reach.
func bindDispatcher(d *auth.Dispatcher, h http.Handler) error {
	if d == nil {
		return nil
	}
	if err := d.Bind(h); err != nil {
		return fmt.Errorf("api: %w", err)
	}
	return nil
}

// servedOn is the outermost wrapping of everything one of a node's sockets
// serves: the security headers, judged by that socket's own scheme
// ([servedOverHTTPS]), the canonical-path refusal before anything reads the
// path, and the call's audit records held until its answer is sent
// ([operator.AnswerFirst]). See [New] for why each sits where it does.
//
// ONE WRAPPING for the full surface and the boot surface api.port and
// api.public serve before it ([Boot]), so a request a node refuses while it
// starts carries the headers the same request carries once it serves. Among
// them [httpjson.EngineHeader], set first, so every answer says it is the
// engine's, a refusal no handler thought about included.
func servedOn(bootstrap *config.Bootstrap, public bool, h http.Handler) http.Handler {
	return observingPanics(operator.AnswerFirst(pagepolicy.Apply(markedAsEngine(authz.CanonicalPath(h)),
		servedOverHTTPS(bootstrap, public))))
}

// observingPanics tells [panics] of a handler's panic and raises it again, so
// net/http's own recovery answers the request as it always has. A request to an
// unguarded path served input nobody had authenticated, and is read as such.
func observingPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			// A HANDLER THAT ABORTS ITS RESPONSE ON PURPOSE is no defect.
			if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				if auth.Unguarded(r.URL.Path) {
					panics.RecoveredBeforeAuthentication(panics.ScopeAPI, v)
				} else {
					panics.Recovered(panics.ScopeAPI, v)
				}
			}
			panic(v)
		}()
		next.ServeHTTP(w, r)
	})
}

// markedAsEngine sets [httpjson.EngineHeader] on the answer before anything
// beneath it writes one: a header set after the status line is dropped.
func markedAsEngine(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
		next.ServeHTTP(w, r)
	})
}

// partition serves the requests on one side of [auth.Public] and answers every
// other with a 404.
//
// BEFORE THE GUARD: a route the public listener does not serve is absent
// before any credential is asked for, so the published socket cannot tell a
// valid operator token from an invalid one. Its 404 is the mux's own, byte for
// byte ([httpjson.NoRoute]); a hint naming api.port would tell a scanner a
// private admin port exists. The admin side's 404 NAMES the right listener,
// for the reverse reason: its caller is likeliest a vendor configured with the
// wrong port, who must learn it from the first delivery.
// Inside the security headers, so the 404 carries them.
func partition(public bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch serves := auth.Public(r.URL.Path); {
		case serves == public:
			next.ServeHTTP(w, r)
		case public:
			httpjson.NoRoute(w, r)
		default:
			servedOnThePublicListener(w, r)
		}
	})
}

// servedOnThePublicListener is api.port's answer for a route outside parties
// call, on a node whose public listener serves it: the 404 that names the right
// listener, for the reason [partition] gives.
//
// ITS OWN FUNCTION because two surfaces answer it: the partition, and the boot
// surface api.port serves before the node hands it this one ([Boot]) — so a
// vendor configured with the wrong port learns it from its first delivery
// whichever of the two that delivery meets.
func servedOnThePublicListener(w http.ResponseWriter, r *http.Request) {
	httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNoRoute, map[string]string{
		"detail": fmt.Sprintf("this listener serves nothing at %s %s",
			r.Method, r.URL.Path),
		"hint": "This node has a public listener (api.public): the " +
			"webhooks, the vendor app landings and the sandbox " +
			"endpoints are served there and only there. Point the " +
			"sender at that address.",
	})
}

// missing names every required dependency these options leave nil, or reports
// nil when there is none. See [Options] for why each is required.
func (o Options) missing() error {
	var names []string
	for _, field := range []struct {
		name   string
		absent bool
	}{
		{"Runtime", o.Runtime == nil},
		{"Inbox", o.Inbox == nil},
		{"Credentials", o.Credentials == nil},
		{"ChatLive", o.ChatLive == nil},
		{"Sources.Company", o.Sources.Company == nil},
		{"Sources.Events", o.Sources.Events == nil},
		{"Sources.NodeID", strings.TrimSpace(o.Sources.NodeID) == ""},
		{"Sources.Chart", o.Sources.Chart == nil},
		{"Sources.Holders", o.Sources.Holders == nil},
		{"Sources.WithheldContacts", o.Sources.WithheldContacts == nil},
		{"Sources.Coord", o.Sources.Coord == nil},
		{"Inbound.Publisher", o.Inbound.Publisher == nil},
		{"Inbound.Claims", o.Inbound.Claims == nil},
		{"Inbound.SettingsAt", o.Inbound.SettingsAt == nil},
		{"Config", o.Config == nil},
		{"Secrets", o.Secrets == nil},
		{"Setup", o.Setup == nil},
		{"Models", o.Models == nil},
		{"Modules", o.Modules == nil},
		{"Knowledge", o.Knowledge == nil},
		{"Retention", o.Retention == nil},
		{"Code", o.Code == nil},
		{"StateLogs", o.StateLogs == nil},
		{"FleetBroker", o.FleetBroker == nil},
		{"FleetNodes", o.FleetNodes == nil},
		{"NodeRemovals", o.NodeRemovals == nil},
		{"NodeJoins", o.NodeJoins == nil},
		{"FleetGrowth", o.FleetGrowth == nil},
		{"FleetSettings", o.FleetSettings == nil},
		{"DeadLetters", o.DeadLetters == nil},
		{"Backup", o.Backup == nil},
		{"Nodes", o.Nodes == nil},
		{"AuthEvents", o.AuthEvents == nil},
		{"FleetTime", o.FleetTime.IsZero()},
		{"Audit", o.Audit == nil},
	} {
		if field.absent {
			names = append(names, "Options."+field.name)
		}
	}
	if o.Bootstrap != nil && o.Bootstrap.Operate.Serves() {
		names = append(names, o.Operate.missing()...)
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("api: %s required: every process that serves the API "+
		"runs the engine that supplies them, so a missing one is a wiring "+
		"mistake rather than a narrower node", strings.Join(names, ", "))
}

// mountDeployment registers the routes that operate the DEPLOYMENT rather
// than the company. Every one is admin's ([iam.GrantAdmin]), through
// [authz.ActionFleetOperate] for a write and [authz.ActionFleetRead] for a
// read. The guard only asks whether there is a principal, so without a policy
// here a person holding only the company's overview could clear a spend
// ceiling, copy the durable state anywhere and evict a machine; a route
// mounted without one is a boot failure. The reads are admin's too: they show
// which machine holds what, the value a reanchor must echo, and dead letters
// keyed by tracker, page, chat or code records, never their frames. A write asks for a recent
// proof of identity (the step-up window) and a read does not, so a status is
// never one an operator stops checking. The METHOD picks the verb, the one
// read/write line this surface already keys on.
func (a *App) mountDeployment(mux authz.Mux) error {
	router := authz.NewRouter(mux, authz.ContextGuard(authz.NoChart{}, a.fleet), a.fleet)
	var failures []error
	a.deploymentRoutes(func(pattern string, does authz.Effect, h http.HandlerFunc) {
		policy := deploymentPolicy(pattern)
		policy.Effect = does
		if err := router.Handle(pattern, policy, h); err != nil {
			failures = append(failures, err)
		}
	})
	return errors.Join(failures...)
}

// deploymentRoutes names every route [App.mountDeployment] mounts, through the
// mount it is handed: separate from the router, so a walk can read the whole
// list without standing the deployment up. A POST says what it does
// ([authz.Effect]); every other route passes none.
func (a *App) deploymentRoutes(mount func(string, authz.Effect, http.HandlerFunc)) {
	// A POST, never opened by a read posture: copying every credential to a
	// caller-named path is not a read. No budget reset sits beside it: a
	// window's turnover IS the reset (ADR-0019).
	mount("POST /backup", authz.EffectCreates, a.serveBackup)
	// A store that the company's files were in and that is gone for good. See objectsgiveup.go.
	mount(giveUpStore, authz.EffectDestroys, a.giveUpObjectStore)
	// The three retention gestures that write. See retention.go.
	a.mountRetention(mount)
	// A log's reanchor. See retention.go.
	a.mountStateLogs(mount)
	// The removal of a member the fleet broker's metadata group still counts,
	// a change to the quorum every election runs on. See fleetbroker.go.
	a.mountFleetBroker(mount)
	// A node told to restart, to drain or to start, and its settings. See fleetnodes.go.
	a.mountFleetNodes(mount)
	// A node removed for good, and one had back. See fleetremovals.go.
	a.mountNodeRemovals(mount)
	// A code for a server to join with, and who is let in. See fleetjoins.go.
	a.mountNodeJoins(mount)
	// The company's data kept on three nodes in place of one. See fleetgrowth.go.
	a.mountFleetGrowth(mount)
	// The wake feeds' dead letters: the listing, and an operator's discard
	// of an entry whose wake they have decided to lose. See
	// feeddeadletters.go.
	a.mountFeedDeadLetters(mount)
	// An administrator's answer to a queued insight record. See insights.go.
	a.mountInsights(mount)
	// An instant on the fleet's time, for the CLI to stamp a login it
	// installs beside a running node. See fleettime.go.
	mount("GET /fleet/time", "", a.serveFleetTime)
}

// deploymentPolicy is the verb one deployment route is decided under: a read
// is [authz.ActionFleetRead], who joins the fleet [authz.ActionFleetTrust],
// since whoever is let in has the company's keys, and everything else
// [authz.ActionFleetOperate]. See [App.mountDeployment] for why the method is
// what picks it.
func deploymentPolicy(pattern string) authz.Policy {
	switch method, _, _ := strings.Cut(pattern, " "); {
	case method == http.MethodGet:
		return authz.Policy{Action: authz.ActionFleetRead}
	case pattern == startJoin, pattern == approveJoin, pattern == endJoin:
		return authz.Policy{Action: authz.ActionFleetTrust}
	case method == http.MethodPatch, pattern == removeNode, pattern == giveUpStore: // Each answers `dry_run=true` as a check.
		return authz.Policy{Action: authz.ActionFleetOperate}.Checked()
	}
	return authz.Policy{Action: authz.ActionFleetOperate}
}

// Inbound is what the webhook edge needs that only the surrounding process
// has: somewhere to republish a delivery, and the cross-process dedupe.
//
// The rest (whether a revision is active, the clock) comes from the app, so it
// cannot be wired differently here than elsewhere on this node. It needs no event
// log or live stream: a delivery's row and live envelope both come from the
// record it PUBLISHES, through the publish listener and every node's projection.
// Publisher, Claims and SettingsAt are required; see [Options]. Mounted on every
// node serving the API, each of which runs the queue a delivery is republished
// onto.
type Inbound struct {
	Publisher queue.Publisher
	Claims    coord.Claims

	// SettingsAt is when the settings this node runs were activated. See
	// [webhooks.Options.SettingsAt].
	SettingsAt func() time.Time

	// Deliveries remembers the deliveries the edge took of an app that can be
	// asked for one again, for as long as it can. See [webhooks.Options.Deliveries].
	Deliveries webhooks.DeliveryMemory

	// Modules answers for the company's modules. See [webhooks.Options.Modules].
	Modules webhooks.Modules
}

// mountWebhooks registers the inbound edge.
func (a *App) mountWebhooks(mux httpjson.Router, in Inbound, signIns webhooks.OAuthSignIns,
	dashboard string, now func() time.Time) error {

	receiver, err := webhooks.New(webhooks.Options{
		Publisher:  in.Publisher,
		Claims:     in.Claims,
		Deliveries: in.Deliveries,
		Configured: a.Configured,
		SettingsAt: in.SettingsAt,
		Now:        now,

		OAuthSignIns: signIns,
		Dashboard:    dashboard,
		Modules:      in.Modules,
	})
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	receiver.Routes(mux)
	return nil
}

// ServeHTTP makes the app the handler of api.port: every route, or every route
// but the public ones when the node has a public listener.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.handler.ServeHTTP(w, r) }

// Public is the handler of the dedicated public listener (Tier A api.public):
// the routes outside parties call — see [auth.PublicPrefixes] — and nothing
// else. Nil when the node has none, and every route is then [App.ServeHTTP]'s.
func (a *App) Public() http.Handler { return a.public }

// InboxFeed is where this node hears whose inbox moved: the engine, whose
// appliers say so after every committed batch of each domain that keeps a
// person's inbox — and, while this node's own copy of such a domain is out of
// service, a sound peer's applier of it relayed.
//
// CONSUMER-DEFINED and two methods wide: the movements, and the GAPS between
// them — the engine switching where one source's movements come from, after
// which what moved in between is not replayed. The engine satisfies it with
// [engine.Engine.SetOnInboxMoved] and [engine.Engine.SetOnInboxGap]; a test
// hands in a feed it fires by hand.
type InboxFeed interface {
	SetOnInboxMoved(func([]inbox.Movement))
	SetOnInboxGap(func(source string))
}

// pushInboxMoved turns one committed batch's inbox movements into
// `inbox_changed` frames, each reaching only the sockets watching that seat and
// naming the domain whose inbox moved.
//
// FROM ONE SOURCE OF EACH DOMAIN AT A TIME, which the engine chooses: every
// node that serves this API holds the estate — ingress requires the `data`
// role (ADR-0025) — and applies every record, so while its copy of a domain
// serves it hears every movement of it from its own applier. A copy out of
// service keeps the node in rotation and its applier announces nothing it can
// trust, so for as long as it is out the engine relays a sound peer's
// movements of that domain instead, and says when it switched
// ([App.pushInboxGap]).
func (a *App) pushInboxMoved(moved []inbox.Movement) {
	for _, m := range moved {
		app, relational := inboxHalf(m.Source)
		a.stream.InboxChanged(stream.InboxChange{
			Source: m.Source, Handle: m.Handle, UnreadDelta: m.UnreadDelta,
			Subject: m.Subject, Reason: m.Reason, Stored: m.At, App: app, Relational: relational,
		})
	}
}

// pushInboxGap tells every watched inbox to read itself again: the engine
// switched where this node's movements of source come from, and what moved in
// the gap is not replayed — see [stream.Service.InboxReread].
func (a *App) pushInboxGap(source string) {
	app, relational := inboxHalf(source)
	a.stream.InboxReread(source, app, relational)
}

// inboxHalf is who hears a domain's half of a person's inbox: the tracker's or
// the code log's app, or for the artifacts' comments no app and every watcher
// ([stream.InboxChange.Relational]); "" and false for a domain keeping none.
func inboxHalf(source string) (iam.Grant, bool) {
	switch source {
	case worklet.Domain{}.Name():
		return iam.GrantWorklet, false
	case gitlet.Domain{}.Name():
		return iam.GrantGitlet, false
	case artifactsdomain.Domain{}.Name():
		return "", true
	}
	return "", false
}

// Stream exposes the live channel, for the engine to feed.
func (a *App) Stream() *stream.Service { return a.stream }

// State exposes the projection.
func (a *App) State() *livestate.LiveState { return a.state }

// Guard exposes the auth posture, for the startup line that states it.
func (a *App) Guard() *auth.Guard { return a.guard }

// CORS returns the browser-origin posture, for the startup line that states
// it beside the anonymous-read one.
func (a *App) CORS() *auth.CORS { return a.cors }

// Configured reports whether a company revision is active.
//
// READ THROUGH THE ENGINE'S LIVE EPOCH on every call, so it cannot go stale. A
// flag pushed at startup said "yes" from the first boot and was never
// corrected, which left the unconfigured posture below unreachable in the
// shipped binary. Load-bearing on readiness: an unconfigured node cannot
// verify a webhook signature, so it must leave rotation rather than answer
// deliveries it would only reject.
func (a *App) Configured() bool {
	settings, _ := a.company()
	return settings != nil
}

// Start brings up the shared health tick.
//
// IT DOES NOT SEED THE PROJECTION. The seed reads the node's event store for
// both halves — the feed and the spend window — and it has to run AFTER the
// broadcast subscription is attached, or an event published between the read
// and the subscribe falls into the gap. This runs before it, so the seed is
// the caller's (see observe.Seed, wired in cmd/crewlet).
//
// IT ALSO JOINS THE FLEET'S ANNOUNCEMENTS of operator tool changes
// ([OperatorListens.Join]), and takes the first reading of the tools a call is
// served, so the first move this node is told of is compared with what it
// served before it.
func (a *App) Start(ctx context.Context) {
	a.stream.StartHealthTicks(ctx)
	a.listens.Join(ctx)
	a.startInsights(ctx)
	if a.advisorDuty != nil {
		a.serve(ctx, a.advisorDuty.Serve)
	}
	if a.push != nil {
		a.serve(ctx, a.push.Serve)
	}
	if a.issuerChecks != nil {
		a.serve(ctx, a.issuerChecks.Serve)
	}
	if a.issuerWatch != nil {
		a.serve(ctx, a.issuerWatch.Serve)
	}
}

// serve runs a duty's loop until Stop, on every node that serves the API: its
// lease makes one of them do the work.
func (a *App) serve(ctx context.Context, duty func(context.Context)) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty(ctx)
	}()
	a.stopDuties = append(a.stopDuties, func() {
		cancel()
		<-done
	})
}

// Stop ends the tick, disconnects every client and leaves the fleet's
// announcements of operator tool changes, waiting for this node's own nudges
// still in flight — before the engine closes the queue they ride — for at most
// [fleetTellBudget] and never past ctx, the caller's shutdown grace.
func (a *App) Stop(ctx context.Context) {
	if a.stopInsights != nil {
		a.stopInsights()
	}
	for _, stop := range a.stopDuties {
		stop()
	}
	for _, stop := range a.stopRooms {
		stop()
	}
	a.stream.Stop()
	if closer, ok := a.dictation.(interface{ Close() }); ok {
		closer.Close()
	}
	ctx, cancel := context.WithTimeout(ctx, fleetTellBudget)
	defer cancel()
	a.listens.Close(ctx)
}

// OperatorToolsMoved tells every MCP client listening on this node's operator
// surface, and every other node, that its tools changed — where they did
// ([OperatorListens.Moved]). The node runs it after every company it publishes
// and every catalogue change a shared tool server makes, which is where each
// fact the catalogue is built from moves. Nil-safe: an app serving no operator
// surface tells nobody.
func (a *App) OperatorToolsMoved(ctx context.Context) { a.listens.Moved(ctx) }

// EndStreams ends every request this node holds open as a stream: each MCP
// client listening on the operator surface ([OperatorListens.End]) and each
// person watching a seat's browser ([browserapi.Service.End]). The node
// registers it on api.port's listener, to run as its graceful shutdown begins:
// a stream is one request held open, and the shutdown would otherwise wait for
// each until its grace ran out and then cut them, logging api_shutdown_failed,
// a warning meant for a request that was stuck. Only api.port: neither surface
// is ever public.
func (a *App) EndStreams() {
	a.listens.End()
	if a.browser != nil {
		a.browser.End()
	}
}

func (a *App) serveHealth(w http.ResponseWriter, r *http.Request) {
	// ALWAYS 200 while the process is alive, INCLUDING through a drain: an
	// orchestrator watching liveness must not SIGKILL a node that is
	// finishing its in-flight turns. /ready is what steers traffic. That
	// only holds because the listener outlives the drain; see drain.go.
	writeJSON(w, http.StatusOK, a.health(r.Context()))
}

// ReasonEstateBehind is what a refused /ready names when the estate seam
// refused it ([EstateFloor]) — on a running node, that this node can no longer
// route the estate's reads and writes to a sound copy.
//
// One code rather than the term that decided it, for the same reason
// [Readiness.Reason] carries a code at all: it is recorded by a load balancer
// on every failed probe, and a reason that changes as a node catches up
// (below_floor, then behind, then ready) makes one outage look like three.
// The term is logged — see [App.serveReady]. It belongs with [ReasonDraining]
// and [ReasonUnconfigured] in health.go and sits here only because the estate
// seam does.
const ReasonEstateBehind = "estate_behind"

// framePosture maps this node's own posture onto the one its sockets are
// served in.
//
// [Health.Status] carries the NODE posture (config lag); [stream.FramePosture]
// is how ONE SOCKET is served. The set is [divergedPostures], read rather than
// restated, being the set /ready refuses on: a node whose copy is wrong leaves
// rotation AND stops pushing that copy at watching tabs. `isolated` and `wait`
// stay LIVE, as in /ready: wait is ordinary rollout propagation, and isolated
// means NO node applied the revision, where degrading would blind operators
// when the fleet most needs watching.
func framePosture(h stream.Health) stream.FramePosture {
	if _, diverged := divergedPostures[h.NodeStatus()]; diverged {
		return stream.FrameDegraded
	}
	return stream.FrameLive
}

func (a *App) serveReady(w http.ResponseWriter, r *http.Request) {
	body, status, refusal := a.verdict(r.Context())
	if body.Reason == ReasonEstateBehind {
		// The refusal reaches the LOG, not the body: /ready is polled every
		// few seconds, so its body stays a stable code for load balancers.
		// DEBUG, because a node hydrating at boot would otherwise write a
		// line per probe.
		log.DebugContext(r.Context(), "ready_withheld_for_the_estate",
			"node", a.nodeID, "refusal", refusal)
	}
	writeJSON(w, status, body)
}

// Ready is this node's own readiness verdict, the one /ready answers.
func (a *App) Ready(ctx context.Context) bool {
	body, _, _ := a.verdict(ctx)
	return body.Ready
}

// verdict is [App.readiness] with the estate term after it, being the
// narrowest: reporting it for a draining or unconfigured node would name a
// consequence over an actionable cause. It answers the estate's refusal.
func (a *App) verdict(ctx context.Context) (Readiness, int, string) {
	body, status := a.readiness(ctx)
	if status != http.StatusOK {
		return body, status, ""
	}
	ok, refusal := a.estateReady(ctx)
	if ok {
		return body, status, ""
	}
	body.Ready = false
	body.Reason = ReasonEstateBehind
	return body, http.StatusServiceUnavailable, refusal
}

// estateReady reports whether this node can answer from the replicated estate,
// and names the term that says it cannot.
//
// A node with no seam declared has nothing to judge — see [Options.Estate].
func (a *App) estateReady(ctx context.Context) (bool, string) {
	if a.estateFloor == nil {
		return true, ""
	}
	return a.estateFloor(ctx)
}

// writeJSON is [httpjson.Write] under this package's own name, kept so the
// route bodies read the same as they always did. The rule it used to state —
// status before body, or the header is already gone — lives with the writer.
func writeJSON(w http.ResponseWriter, status int, body any) {
	httpjson.Write(w, status, body)
}

// Queries exposes the read surface, for a caller that wants to know what this
// node can answer.
func (a *App) Queries() *queries.Registry { return a.queries }

// answer bridges the registry to the socket's error codes.
//
// The codes are the wire protocol's and the errors are the surface's, so the
// mapping lives at exactly one boundary — here. A query surface that returned
// wire codes would be a domain package encoding a transport's vocabulary, and
// a transport that classified errors itself would be a second place for the
// two to disagree about what "unauthorized" means.
func (a *App) answer(ctx context.Context, what string, params map[string]any) (any, error) {
	data, err := a.queries.Answer(ctx, what, params)
	var refusal *queries.Refusal
	var off *queries.Off
	switch {
	case err == nil:
		return data, nil
	case errors.As(err, &off):
		return nil, &stream.OffError{What: what, Detail: off.Detail}
	case errors.Is(err, queries.ErrUnknown):
		return nil, fmt.Errorf("%w: %s", stream.ErrUnknownQuery, what)
	case errors.As(err, &refusal):
		// A refusal on authority says WHY, in the SAME WORDS as REST:
		// [stream.RefusedFor] answers through the authority table's one
		// mapping, so the code, the rule's reason and the grants that would
		// have admitted the caller match the REST twin.
		//
		// A question asked by nobody ([queries.ErrUnauthenticated]) has no arm
		// and is answered as the fault it is: a socket authenticates at its
		// handshake and closes when its credential ends, so an unresolved one
		// means this node lost who the socket is.
		return nil, stream.RefusedFor(what, refusal.Decision)
	case errors.Is(err, queries.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", stream.ErrNotFound, what)
	case errors.Is(err, queries.ErrArtifactTrashed):
		return nil, fmt.Errorf("%w: %s", stream.ErrArtifactTrashed, what)
	case errors.Is(err, queries.ErrUnknownProvider):
		// A REQUEST TO CHANGE, as a refused parameter is: the socket has
		// one code for that, and the detail names the provider.
		return nil, &stream.BadParamsError{What: what, Detail: err.Error()}
	case errors.Is(err, queries.ErrBadParams):
		// Translated rather than left to the default: untranslated, a caller
		// that asked wrong was told the query FAILED and the node warned
		// about its health, while REST answers 400. The two transports must
		// agree on whose fault a request is.
		//
		// The only arm keeping the original error, being the only message
		// written FOR the caller (the missing field, the accepted values),
		// carried as `detail`. The others reduce to the query name: a
		// failure's own text can carry a database path.
		return nil, &stream.BadParamsError{What: what, Detail: queries.RefusalDetail(err)}
	case errors.Is(err, queries.ErrUnavailable):
		// The cause is kept and only its STRUCTURE reaches the frame
		// ([stream.UnavailableOf] reads the state log's refusal and hint, never
		// the text): reduced to the name, a node refusing until an operator
		// acts and one catching up looked alike, and the dashboard polled both.
		return nil, fmt.Errorf("%w: %s: %w", stream.ErrUnavailable, what, err)
	default:
		return nil, err
	}
}

// serveQuery answers a question over HTTP.
//
// The SAME registry the socket uses, reached with the same name — so a
// dashboard in degraded mode (no socket) and one with a socket are looking at
// one implementation, not two that agree today.
func (a *App) serveQuery(w http.ResponseWriter, r *http.Request) {
	what := r.PathValue("what")
	// Params come from the query string, read through the same accessors a
	// socket frame's JSON object goes through — which is what stops a
	// filter being honoured on one transport and ignored on the other.
	data, err := a.queries.AnswerWith(r.Context(), what,
		queries.FromQuery(r.URL.Query()))
	if err != nil {
		writeQueryError(w, r, what, err)
		return
	}
	writeAnswer(w, r, data)
}

// writeQueryError maps one failed question onto a status.
//
// SHARED by the generic /query/{what} form and every named route, because a
// caller must not learn that a seat does not exist from one path and that the
// server broke from the other.
//
// EVERY ARM IS THE ENVELOPE — `error`, and the `message` a person reads — as
// every other refusal on this API is. They were bare `{"error": code}`
// objects, so the one family of routes a dashboard reads most often was the
// one whose refusals carried no sentence, and the code a client branched on
// was the only thing it had to show.
func writeQueryError(w http.ResponseWriter, r *http.Request, what string, err error) {
	var denied *queries.NotPermitted
	var refusal *queries.Refusal
	var revision *stream.RevisionError
	var unserved *stream.Unserved
	var withheld *coord.FeatureWithheldError
	var off *queries.Off
	switch {
	case errors.As(err, &off):
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownQuery,
			map[string]string{"detail": off.Detail})
	case errors.Is(err, queries.ErrUnknown):
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeUnknownQuery)
	case errors.As(err, &withheld):
		// A FEATURE WHATEVER RUNS THE ENGINE WITHHOLDS (ADR-0209): 409, its
		// feature and plan page, as every surface refuses one.
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeFeatureWithheld, withheld.Detail())
	case errors.Is(err, queries.ErrUnauthenticated):
		// 401: nobody is asking, so the remedy IS to present something —
		// and the code is the one the guard gives the same caller, so a
		// client never sees one absence of a credential two ways.
		// Unreachable through the wired guard, which answers this a layer
		// up — stated because the mapping is this function's to get right
		// whatever happens to run in front of it.
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
	case errors.As(err, &denied):
		// 403 UNDER THE DOMAIN'S OWN WORD: a grant the question's own domain
		// derives — a repository's, from the chart — is not the authority
		// table's, carries no decision for [authz.RefusalFields] to map and no
		// permission that would admit the caller, and answers with the
		// domain's sentence: `not_permitted`, the word a refused push prints
		// for the same refusal. Ahead of the table's arm, and never left to
		// the default one: it is [queries.ErrUnauthorized] too, which names
		// no decision.
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeNotPermitted,
			map[string]string{"detail": denied.Detail})
	case errors.As(err, &refusal):
		// 403 AND NOT 401: the guard already identified the caller, this is a
		// GRANT refusal, and 401 means "authenticate", sending a holder of a
		// good credential off for a new one. The 401 case happens one layer up,
		// for an absent or refused credential.
		//
		// It says WHY in the AUTHORITY TABLE'S mapping ([authz.RefusalFields]):
		// code, the rule's reason and the grants that would admit the caller,
		// from the decision the refusal carries whole, as every other surface
		// answers it. A bare [queries.ErrUnauthorized] names no decision and is
		// answered by the default arm as the fault it is.
		status, code, detail := authz.RefusalFields(refusal.Decision)
		httpjson.FailWithFields(w, status, code, detail)
	case errors.Is(err, queries.ErrBadParams):
		// 400 AND ITS OWN CODE. The status was already right; the code
		// said `query_failed`, which names a fault of this node for a
		// request the caller has to change. AND ITS SENTENCE, as the
		// socket's frame carries it: the refusal names the parameter to
		// change, which is the whole of the fix, and the envelope's
		// `message` cannot say which one.
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeBadParams,
			httpjson.Detail{"detail": queries.RefusalDetail(err)})
	case errors.Is(err, queries.ErrUnknownProvider):
		// 422: the parameter is well formed and names nothing the
		// catalogue holds, which the page answers with free text.
		httpjson.FailWithFields(w, http.StatusUnprocessableEntity, httpjson.CodeUnknownProvider,
			httpjson.Detail{"detail": err.Error()})
	case errors.Is(err, queries.ErrNotFound):
		// AND WHICH ABSENCE, where the question says: a repository nobody
		// declared and a company hosting no code are both `not_found`, told
		// apart by the `reason` a client branches on, since a declaration
		// is the remedy of one and changes nothing about the other.
		var missing *queries.NotFound
		if !errors.As(err, &missing) {
			httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
			return
		}
		said := map[string]string{"detail": missing.Detail}
		if missing.Reason != "" {
			said["reason"] = missing.Reason
		}
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound, said)
	case errors.As(err, &revision):
		// A REVISION THIS NODE CANNOT OPEN, under the /config route's own
		// code and words, as the socket's frame carries them: answered by
		// the default arm, a missing key was a 500 nobody could act on.
		httpjson.FailWith(w, http.StatusConflict, revision.Code,
			map[string]string{"detail": revision.Detail})
	case errors.Is(err, queries.ErrArtifactTrashed):
		// THE ARTIFACTS ROUTES' OWN ANSWER for the same artifact, so a
		// question and the route beside it say one thing about it.
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeArtifactTrashed,
			map[string]string{"detail": "the artifact is in the trash; its data is not " +
				"served until it is restored"})
	case errors.As(err, &unserved):
		// A SURFACE THIS NODE SERVES NONE OF NOW, under its own code — a
		// native question on a node with no company yet
		// ([stream.ErrNoCompany]), answered as every surface answers that
		// node, with the reconcile poll as the wait; a code question on a
		// node applying, or failed to apply, the configuration that hosts
		// code — rather than as the state log's `unavailable`, whose hint
		// is the scale of a node catching up. See native.go and code.go.
		//
		// THE HINT AND THE WORDS ARE [stream.UnavailableOf]'s, the one
		// reading the socket's frame is built from too: decided here
		// alone, the REST route said fifteen seconds and why while the
		// socket said five and nothing.
		u := stream.UnavailableOf(err)
		httpjson.UnavailableWith(w, unserved.Code, u.RetryAfter,
			httpjson.Detail{"detail": u.Detail})
	case errors.Is(err, queries.ErrUnavailable):
		// 503: this node could not serve a well-formed question. A 500 would say
		// the server broke, an empty 200 that the company has no work.
		//
		// The hint is the refusal's own where it has one ([statelog.RetryAfter]:
		// lag over drain rate), ZERO (no Retry-After) for a refusal waiting
		// cannot clear, else five seconds: a flat hint is wrong both ways on one
		// fleet. The fallback for an unreachable store, with no drain to derive
		// from, is the health tick ([stream.HealthInterval]), the soonest a
		// client could learn it is back. Code and words come from
		// [stream.UnavailableOf], as the socket's frame; the detail goes to the
		// LOG ([stream.LogUnavailable]), naming positions and settings.
		stream.LogUnavailable(r.Context(), log, "api_query_unavailable", err, "what", what)
		u := stream.UnavailableOf(err)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, u.RetryAfter, u.Fields())
	default:
		// The reason reaches the LOG, not the caller: it can carry a
		// database path or a driver's own message, and nothing about
		// holding a grant makes a caller somebody that path is for.
		stream.LogFailed(r.Context(), log, "api_query_failed", err, "what", what)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeQueryFailed)
	}
}

// servedOverHTTPS reports whether a browser reaches one of this node's
// listeners over TLS, which turns on `Strict-Transport-Security`
// ([pagepolicy.Apply]): the public listener's when public, else api.port's.
// The address that listener is published at, nothing else: the bind address
// and `r.TLS` describe the proxy-to-process hop, plain http over loopback on a
// hardened node, which would withhold the header from the deployments that
// need it. api.port is published at `api.external_url`, the public listener at
// `api.public.external_url` ([config.API.WebhookBase]): two sockets, possibly
// two schemes, so one shared answer is wrong for one.
func servedOverHTTPS(b *config.Bootstrap, public bool) bool {
	switch {
	case b == nil:
		return false
	case public:
		return strings.HasPrefix(b.API.WebhookBase(), "https://")
	default:
		return strings.HasPrefix(b.API.ExternalBase(), "https://")
	}
}

// mcpReviews is the review route's reads and writes: a server's changes as
// the sources read them, and the fleet's accepted definitions.
type mcpReviews struct {
	queries.Sources
	AcceptedStore
}

// reviewDesk is the review route's [mcpapi.Reviews] over sources and store,
// untyped nil without a store, which answers a review unavailable.
func reviewDesk(sources queries.Sources, store AcceptedStore) mcpapi.Reviews {
	if store == nil {
		return nil
	}
	return mcpReviews{Sources: sources, AcceptedStore: store}
}
