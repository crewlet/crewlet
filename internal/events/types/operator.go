package types

import (
	"strconv"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/named"
)

// The runtime audit: what a PERSON did to the company through a running node,
// on the surfaces that keep no record of their own.
//
// A tracker commit or page revision records a CHANGE: a refused call or one
// whose answer never came back leaves nothing there, and a verb that is no
// tracker or wiki write (a backup, seat controls) leaves nothing anywhere.
// Configuration and credential surfaces keep their own history. These two
// events are the fifth source the Audit log reads: every CALL, whatever became
// of it. Nobody but the node the call reached has to agree on it: the event
// store's publish listener writes the row on the publishing node, so a fleet's
// audit is the union of its nodes' logs, with no fleet-wide ordering.

func init() {
	events.Register[OperatorActed]()
	events.Register[OwnRecordMarked]()
	events.Register[BackupRequested]()
}

// OperatorSource is the envelope source every runtime audit event carries —
// what `events?source=operator` selects. Not a node id and not a handle: the
// actor is whoever the call acted AS (see [OperatorActed.Actor]), and the
// source says which kind of writer this was, so the log can be narrowed to
// people without knowing who they are.
const OperatorSource = "operator"

// RuntimeAuditTypes is every event type the runtime audit writes — each
// published through the operator surface's one Audit, with [OperatorSource] on
// its envelope. The Audit log reads exactly these as its "runtime" source, so a
// third record added here without the dashboard learning to draw it fails
// `TestTheAuditLogReadsEveryRuntimeAuditType` rather than arriving as rows the
// screen labels as nothing.
var RuntimeAuditTypes = []string{
	OperatorActed{}.EventType(),
	OwnRecordMarked{}.EventType(),
	BackupRequested{}.EventType(),
	CodeRepairRequested{}.EventType(),
	NodeOrdered{}.EventType(),
	NodeJoinActed{}.EventType(),
	FleetSettingsChanged{}.EventType(),
	ObjectStoreGivenUp{}.EventType(),
	FleetKeyActed{}.EventType(),
	ModelActed{}.EventType(),
	MCPServerActed{}.EventType(),
	AssistantConversationRead{}.EventType(),
	AssistantTurnCompleted{}.EventType(),
	ExecutorBrowserWatched{}.EventType(),
	ExecutorBrowserControlled{}.EventType(),
	RepoConfigTrustActed{}.EventType(),
}

// AuditOutcome is what became of an audited call.
//
// The first three are the state log's own write outcomes, spelled as it spells
// them so a reader holds ONE vocabulary: `applied` landed, `pending` was
// accepted and is not yet applied everywhere, `unknown` may or may not have
// landed — which is also what an interrupted call is, since the context ending
// says nothing about whether the write before it happened. The last two are
// the call's own: `refused` was turned down by the tool for a stated reason,
// and `failed` broke without one.
type AuditOutcome string

// The five outcomes an audited call can have.
const (
	AuditApplied AuditOutcome = "applied"
	AuditPending AuditOutcome = "pending"
	AuditUnknown AuditOutcome = "unknown"
	AuditRefused AuditOutcome = "refused"
	AuditFailed  AuditOutcome = "failed"
)

// Valid reports whether o is one of the five outcomes.
func (o AuditOutcome) Valid() bool {
	switch o {
	case AuditApplied, AuditPending, AuditUnknown, AuditRefused, AuditFailed:
		return true
	}
	return false
}

// failed reports whether the outcome says nothing was written — the two
// outcomes that are failures of the call rather than states of a write.
func (o AuditOutcome) failed() bool { return o == AuditRefused || o == AuditFailed }

// The five transports a person's call arrives on. Four are operator tool
// calls (the Dashboard Assistant's is the act route reached in process), and
// each reaches the catalogue through one dispatch (internal/api/operator),
// which is what records the call — so the transport is the ONLY thing about
// the record that depends on which surface a person used. The fifth is a
// person's own git client, whose every push Gitlet records
// (internal/gitlet/host). The sixth is no person's: the operate grant's.
const (
	// TransportAct is the dashboard's write surface, `/operator/act`.
	TransportAct = "act"
	// TransportMCP is an operator's own assistant, `/operator/mcp`.
	TransportMCP = "mcp"
	// TransportWork is the human write surface's routes, `/worklet/…`,
	// `/doclet/pages/…` and `/chatlet/…` (internal/api/workapi): the scriptable
	// resource REST a harness or a script writes through, which calls the
	// same dispatch rather than the tools directly, and whose verbs with
	// no tool are recorded under it too, as the stop of agents' email and
	// an erase of it are (`/email/stop`, `/email/erase`, internal/api/emailapi).
	TransportWork = "work"
	// TransportGit is a person's git client, smart HTTP at `/git/`: every
	// push it makes is one record, whatever became of it.
	TransportGit = "git"
	// TransportAssistant is the Dashboard Assistant carrying out a write the
	// person approved: the act route reached in process under an exec grant
	// derived from the approving request (ADR-0051). The record names the
	// person, as every record the write left does; its [AssistantRef] says
	// which conversation, turn, grant, session and proposal carried it.
	TransportAssistant = "assistant"
	// TransportOperate is whatever runs the engine, through its operate
	// grant at `/operate/`: a drain or a stop of every box, under the
	// actor `operate`.
	TransportOperate = "operate"
)

// LimitsChange is an operate limits write: each limit before and after it.
type LimitsChange struct {
	Before OperatorLimitsSet `json:"before"`
	After  OperatorLimitsSet `json:"after"`
}

// OperatorLimitsSet is the operator limits at one moment, each null where none
// was set.
type OperatorLimitsSet struct {
	MaxPeople            *int   `json:"max_people"`
	MaxAgentSeats        *int   `json:"max_agent_seats"`
	MaxStorageBytes      *int64 `json:"max_storage_bytes"`
	StorageCountsBackups bool   `json:"storage_counts_backups"`
	// Notices is the id of each notice the record held.
	Notices []string `json:"notices,omitempty"`
	// Hold is the reason of the company's hold, empty where none was set.
	Hold string `json:"hold,omitempty"`
	// Withheld is each feature the record withheld, and PlanPage the plan
	// page a refusal of one linked to, empty where none was set.
	Withheld []string `json:"withheld,omitempty"`
	PlanPage string   `json:"plan_page,omitempty"`
}

// AssistantRef is what a write the Dashboard Assistant carried out was carried
// by: the conversation and turn that proposed it, the grant it was sent under,
// the browser session that grant was derived from, and the proposal the person
// approved. Identifiers only; the conversation itself is sealed in its own
// domain and never copied into the event log.
type AssistantRef struct {
	ConversationID string `json:"conversation_id"`
	TurnID         string `json:"turn_id"`
	GrantID        string `json:"grant_id"`
	// Session is the credential the grant was derived from,
	// `session:<lineage>`.
	Session    string `json:"session"`
	ProposalID string `json:"proposal_id,omitempty"`
}

// OperatorActed is one call a person made that is not a proven read, on any
// of the five transports: the dashboard's act route, an operator's assistant
// over MCP, the human write surface's tool-backed routes and the Dashboard
// Assistant's approved writes call the same catalogue, and a person's git
// client pushes through Gitlet (ADR-0085), one record a push
// (internal/gitlet/host). An audit depending on which one a person used would
// miss a surface. The operate grant's drain and stop of every box are recorded
// here too, under [TransportOperate].
//
// The ARGUMENTS ARE NEVER HERE, as in the act log line: a page body or comment
// is the company's content and lives in its object's history. Here are who,
// which verb, which request, and what became of it.
type OperatorActed struct {
	// ActorName, ActorKind and OperatorID are the caller exactly as every
	// record the call wrote names it — the three facts iam.ActorFor makes
	// of the principal, so the audit row and the history row it sits
	// beside cannot name two different people. ActorName is the author:
	// the seat for a person the identity directory binds to one, the
	// login for anybody else. ActorKind is iam.ActorKind's vocabulary
	// (agent, human, operator, system) — a string on the wire, so a kind
	// a later build adds is a value here rather than a refused row.
	// OperatorID is the CREDENTIAL the call came through — `pat:<id>`,
	// `session:<lineage>`, or the login where the principal is its own
	// credential — which is what an audit asks of a leaked token and what
	// tells a person's own write from one made through their token.
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Transport string `json:"transport"`
	Tool      string `json:"tool"`
	// Repo is the repository a git push was made to — empty on every other
	// transport. A refused push writes no row in the code domain, so this
	// record is the only one that says where it was refused.
	Repo string `json:"repo,omitempty"`
	// RequestID is the OPERATION the call was made under: the op id
	// internal/api/opkey derived from the caller's key, so every retry of
	// one gesture carries the same value and the audit row joins the
	// ledger entry the write left — or, on the git transport, a push's
	// push id: the one its row and its `code_push` line carry, and a fresh
	// UUIDv7 for a push refused before it had one, so every git record
	// names one. Empty for a tool call that named none.
	RequestID string `json:"request_id,omitempty"`

	Outcome AuditOutcome `json:"outcome"`
	// Position is where the write landed, when the tool stated one.
	Position string `json:"position,omitempty"`
	// Refusal is the refusal class of a `refused` call.
	Refusal string `json:"refusal,omitempty"`
	// Remote is the client address an operate call came from. Count is how
	// many seats an operate stop acted on, or how many emails an erase took.
	Remote string `json:"remote,omitempty"`
	Count  int    `json:"count,omitempty"` //wiregate:absent-is-zero only an operate stop and an erase of email count, and none counted is none stopped or erased
	// Limits is what an operate limits write changed, absent on every
	// other call.
	Limits *LimitsChange `json:"limits,omitempty"`
	// Failed is stamped for `refused` and `failed`, so the event store
	// tags the row and the log's failure filter finds it.
	Failed bool `json:"failed,omitempty"`

	// Assistant is set exactly when the call came through an assistant
	// grant, and ConversationID beside it is its conversation at the top
	// level, where the event store promotes it to a listing tag so the
	// Audit log lists every write one conversation made.
	Assistant      *AssistantRef `json:"assistant,omitempty"`
	ConversationID string        `json:"conversation_id,omitempty"`
}

// EventType is the "operator_acted" wire type.
func (OperatorActed) EventType() string { return "operator_acted" }

// Actor is the author, which is who the records the call wrote name.
func (e OperatorActed) Actor() string { return e.ActorName }

// PhraseFor names the verb, the repository a git push was made to, and what
// became of it.
func (e OperatorActed) PhraseFor(actor string) named.Line {
	verb := named.Words("ran " + e.Tool)
	if e.Repo != "" {
		verb = verb.Words(" on ").Name(named.Repo(e.Repo))
	}
	return leadLine(actor, verb.Words(": "+outcomeWords(e.Outcome, e.Refusal)))
}

// NewOperatorActed builds the audit record for one call, with [Failed]
// derived from the outcome rather than set beside it.
func NewOperatorActed(e OperatorActed) OperatorActed {
	e.Failed = e.Outcome.failed()
	e.ConversationID = ""
	if e.Assistant != nil {
		e.ConversationID = e.Assistant.ConversationID
	}
	return e
}

// OwnRecordMarked is one call a person made to a tool that keeps their OWN
// BOOKKEEPING and nothing else: a room's read cursor, an inbox's read and
// snooze marks, their pins. The same record [OperatorActed] is under a type of
// its own, because a type decides whether the activity feed carries it
// (events.KeptOutOfFeed) and this is not activity: reading rooms filled the
// feed with "ran mark_chat_read: applied". It is still the audit's. Which tools
// keep a person's own bookkeeping is the catalogue's to declare
// (builtin.OwnBookkeeping), never decided here. EMBEDDED, so the wire keys are
// OperatorActed's own and the two cannot drift apart.
type OwnRecordMarked struct {
	OperatorActed
}

// EventType is the "own_record_marked" wire type.
func (OwnRecordMarked) EventType() string { return "own_record_marked" }

// Actor is whose bookkeeping it is: the caller, the one person a tool that
// takes no name can act for.
func (e OwnRecordMarked) Actor() string { return e.ActorName }

// PhraseFor says it was the actor's own bookkeeping, through which tool, and
// what became of it. Its own, shadowing the embedded record's.
func (e OwnRecordMarked) PhraseFor(actor string) named.Line {
	return leadLine(actor, named.Words("kept their own bookkeeping ("+e.Tool+"): "+
		outcomeWords(e.Outcome, e.Refusal)))
}

// NewOwnRecordMarked builds the audit record of one call that kept the
// caller's own bookkeeping, as [NewOperatorActed] builds any other.
func NewOwnRecordMarked(e OwnRecordMarked) OwnRecordMarked {
	e.OperatorActed = NewOperatorActed(e.OperatorActed)
	return e
}

// BackupRequested is one `POST /backup`: a copy of a node's whole durable
// state, credentials included, written to a directory on that node's host.
//
// WHICH HOST is the envelope's `node`, and deliberately not a field here. A
// backup is only findable on the host it was written to, and the route that
// takes it publishes this record from that same node — so the node the queue
// stamps as the event's origin IS the node whose disk holds the copy. A
// payload `node` beside it would have been the one fact stated twice, and the
// envelope owns the key: a payload field under it is dropped on the way out.
type BackupRequested struct {
	// ActorName, ActorKind and OperatorID are who asked, in the three
	// halves of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Dir string `json:"dir"`
	// Remote is the client address the backup was asked from.
	Remote string `json:"remote,omitempty"`
	// Outcome is `applied` for a backup whose manifest was written and
	// `failed` for one that was not — never anything else, since the
	// route is synchronous and finishes the copy even if the caller hangs
	// up.
	Outcome AuditOutcome `json:"outcome"`
	// Streams is how many streams the manifest covers.
	Streams int  `json:"streams,omitempty"`
	Failed  bool `json:"failed,omitempty"`
}

// EventType is the "backup_requested" wire type.
func (BackupRequested) EventType() string { return "backup_requested" }

// Actor is who asked for the backup.
func (e BackupRequested) Actor() string { return e.ActorName }

// SummaryFor says where the copy went, which is the one thing somebody
// reading the log after the fact needs. The host is the row's own node, which
// every surface showing the row shows beside it.
func (e BackupRequested) SummaryFor(actor string) string {
	if e.Outcome.failed() {
		return lead(actor, "backup to "+e.Dir+" failed")
	}
	return lead(actor, "backed up to "+e.Dir+
		" ("+strconv.Itoa(e.Streams)+" streams)")
}

// NewBackupRequested builds the audit record for one backup, with [Failed]
// derived from the outcome.
func NewBackupRequested(e BackupRequested) BackupRequested {
	e.Failed = e.Outcome.failed()
	return e
}

// outcomeWords renders an outcome, with the refusal class when there is one.
func outcomeWords(o AuditOutcome, refusal string) string {
	if o == AuditRefused && refusal != "" {
		return string(o) + " (" + refusal + ")"
	}
	return string(o)
}
