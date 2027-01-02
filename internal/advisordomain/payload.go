package advisordomain

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE TYPED PAYLOADS, one per (kind, op), each the caller's input and the
// record's payload alike. A record carries its complete values, judged by the
// writer, so a replay from zero writes the rows the first apply did; a body is
// opaque JSON here (package doc, "The applier judges no text").

// episodeNamespace is the name space an episode's id is derived in, fixed for
// good as [keyNamespace] is.
var episodeNamespace = uuid.MustParse("2e7b94c1-5f3a-4d08-8c6e-b1a07d53f2e6")

// EpisodeID is the id of the episode of key first observed at observed: so a
// duty that observes the same condition twice derives the same episode.
func EpisodeID(key string, observed time.Time) string {
	return uuid.NewSHA1(episodeNamespace, []byte(key+"@"+observed.UTC().Format(time.RFC3339Nano))).String()
}

// Opening opens a new episode of Key (op `open`).
type Opening struct {
	// Episode is the new episode's id ([EpisodeID]).
	Episode string `json:"episode"`

	// Key is the class, `:` and the subject key; Class is the class alone.
	Key   string `json:"key"`
	Class string `json:"class"`

	Source      Source   `json:"source"`
	Actor       Actor    `json:"actor"`
	Area        string   `json:"area"`
	Severity    Severity `json:"severity"`
	SubjectKind string   `json:"subject_kind"`
	// SubjectID is the subject's id within its kind, empty for a subject
	// that is the only one of its kind (the company, its atlas).
	SubjectID string `json:"subject_id"`

	// Revision is 1: an episode opens at its first revision.
	Revision int `json:"revision"`

	// VerdictDigest and FixDigest are lowercase hex SHA-256 digests.
	VerdictDigest string `json:"verdict_digest"`
	FixDigest     string `json:"fix_digest"`

	// ImpactMinutes and ImpactTokens are per week; nil where the class cannot
	// measure them.
	ImpactMinutes *int64 `json:"impact_minutes,omitempty"`
	ImpactTokens  *int64 `json:"impact_tokens,omitempty"`

	// Body is the advisor's finding as a JSON object (title, why, evidence,
	// fix ...), opaque here.
	Body json.RawMessage `json:"body"`
}

// Revision records a moved verdict or fix (op `revise`): Revision is the
// stored revision plus one.
type Revision struct {
	Episode       string          `json:"episode"`
	Revision      int             `json:"revision"`
	Severity      Severity        `json:"severity"`
	VerdictDigest string          `json:"verdict_digest"`
	FixDigest     string          `json:"fix_digest"`
	ImpactMinutes *int64          `json:"impact_minutes,omitempty"`
	ImpactTokens  *int64          `json:"impact_tokens,omitempty"`
	Body          json.RawMessage `json:"body"`

	// Moved is what moved, `[{key,label,was,now}]`, kept in the history.
	Moved json.RawMessage `json:"moved,omitempty"`
}

// Refresh records facts that moved under the same verdict and fix (op
// `refresh`): no revision bump and no history row. Revision is the revision
// it refreshes; a newer stored one makes it write nothing.
type Refresh struct {
	Episode       string          `json:"episode"`
	Revision      int             `json:"revision"`
	ImpactMinutes *int64          `json:"impact_minutes,omitempty"`
	ImpactTokens  *int64          `json:"impact_tokens,omitempty"`
	Body          json.RawMessage `json:"body"`
}

// Move is one state transition of an episode (op `move`), legal as the package
// doc's "Legal moves" says.
type Move struct {
	Episode string `json:"episode"`

	// Event is one of [MoveEvents], and State the state after it.
	Event Event `json:"event"`
	State State `json:"state"`

	// Reason is the close reason where State is closed, else empty.
	Reason CloseReason `json:"reason,omitempty"`

	// FixDigest is the fix an `applied` or `ineffective` move is about.
	FixDigest string `json:"fix_digest,omitempty"`

	// EffectDueAt is when an `applied` episode's effect is checked: on the
	// fleet's time, so a fix is never found ineffective early on whichever
	// node runs the check (ADR-0203).
	EffectDueAt fleettime.Deadline `json:"effect_due_at,omitzero"`

	// SnoozedUntil is when a `snoozed` episode is listed again.
	SnoozedUntil time.Time `json:"snoozed_until,omitzero"` //fleettime:local it only shapes what a person is shown

	// Hold holds the key quiet past a `dismissed` close.
	Hold *Hold `json:"hold,omitempty"`

	// Moved is the facts that show why, `[{key,label,was,now}]`.
	Moved json.RawMessage `json:"moved,omitempty"`
}

// Hold keeps a key from opening again for For from the dismissal's own stamp on
// the log's clock, or for good where ForGood is set, unless the new episode's
// severity ranks above Severity. It carries a span, never an instant: the
// applier sets its lapse on the stamp, so no writer's clock enters it
// (ADR-0210).
type Hold struct {
	For      time.Duration `json:"for,omitzero"`
	ForGood  bool          `json:"for_good,omitzero"`
	Reason   string        `json:"reason"`
	Severity Severity      `json:"severity"`
}

// Explanation is the model's words for one verdict (op `explain`), written only
// while the stored verdict digest is VerdictDigest.
type Explanation struct {
	Episode       string `json:"episode"`
	VerdictDigest string `json:"verdict_digest"`
	Text          string `json:"text"`
}

// Look is what the Advisor's model found when it looked into an episode by
// itself (op `look`). An episode keeps its last.
type Look struct {
	// Episode is the episode looked into, closed since or not, and Run the run
	// that did ([RunKindLook]).
	Episode string `json:"episode"`
	Run     string `json:"run"`

	// Severity and VerdictDigest are the episode's as it was looked into.
	Severity      Severity `json:"severity"`
	VerdictDigest string   `json:"verdict_digest"`

	// Outcome is what it comes to; Cause what causes the finding, and Advice
	// what to do about it, in the model's words: each empty where it gave none
	// the engine keeps.
	Outcome LookOutcome `json:"outcome"`
	Cause   string      `json:"cause,omitempty"`
	Advice  string      `json:"advice,omitempty"`

	// Read is what it read to say so, in the engine's words.
	Read []string `json:"read,omitempty"`

	// For is how long from this record's stamp an episode of the key opens with
	// this look, so a condition that comes and goes is not looked into each
	// time. A span, as [Hold]'s is: the applier sets its end on the log's clock.
	For time.Duration `json:"for,omitzero"`

	// THE THREE OF A LOOK THAT SAYS IT ENDED THE EPISODE ([LookFixed]), and of no
	// other: FixDigest is the fix an open episode is then applied with
	// ([FixByLook]), EffectDueAt when that is checked, as a [Move]'s is, and Fixes
	// how many looks in a row said so, this one the last.
	FixDigest   string             `json:"fix_digest,omitempty"`
	EffectDueAt fleettime.Deadline `json:"effect_due_at,omitzero"`
	Fixes       int                `json:"fixes,omitempty"`
}

// FixByLook is the fix, by its digest, that a look which ended an episode by itself applied:
// one for every such look, since what each did is on the episode's history ([Act]) and none is
// a change anybody is offered. So a key's list of what did not help names it once.
const FixByLook = "d6bcfa37a9daa978090b1e6a5667afa331bc300fa507ace00570eaef9e2615fd"

// Act is one request the Advisor sends by itself for an episode it looks into (op `act`,
// ADR-3361): written before it is sent, so nothing it does goes untold whatever becomes of the
// node that sends it, and again once it was answered. The episode's history keeps the two as
// one line ([HistoryRow.Act]).
type Act struct {
	// Episode is the episode it is for, closed since or not, Run the look that sends it, and N
	// which of that look's it is, from 1: the two that join its records.
	Episode string `json:"episode"`
	Run     string `json:"run"`
	N       int    `json:"n"`

	// Did is what it does, in the engine's words, and Method and Path the request.
	Did    string `json:"did"`
	Method string `json:"method"`
	Path   string `json:"path"`

	// Status is the answer's, and Code the error's own name where it was refused. Both are
	// empty until it is answered; a Code alone is one nothing answered.
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
}

// Release lifts a key's hold (op `release`): a person's reopen. It carries
// nothing: the key is its subject.
type Release struct{}

// RunRequest is a person's press of Run (op `request` on the run).
type RunRequest struct {
	Run string `json:"run"`

	// By is the person's handle.
	By string `json:"by"`

	// RunKind is what the run does: [RunKindRules] (the empty kind) or
	// [RunKindDeep], an investigation.
	RunKind RunKind `json:"run_kind,omitempty"`
}

// RunBegun is a run the engine begins for some findings (op `begin` on the run),
// written before it spends anything: a run its holder never ended is still
// counted, and still says what it was looking into.
type RunBegun struct {
	Run     string  `json:"run"`
	Trigger Trigger `json:"trigger"`
	RunKind RunKind `json:"run_kind"`

	// Findings are the episodes it looks into.
	Findings []string `json:"findings"`
}

// RunProgress is one line of a deep run's progress (op `progress` on the run),
// readable from any node while the run is in flight, or its checkpoint, or
// both.
type RunProgress struct {
	Run  string    `json:"run"`
	At   time.Time `json:"at"` //fleettime:local the running node's own reading, shown; a cut reads the log's stamp
	Text string    `json:"text"`
	// Step is what the line is, one of [ProgressSteps]; Failed marks a step
	// that failed, Why its reason in the engine's words, and Detail what it
	// asked (a read's call, a verdict's item and question). Absent from a
	// checkpoint alone.
	Step   ProgressStep `json:"step,omitempty"`
	Failed bool         `json:"failed,omitempty"`
	Detail string       `json:"detail,omitempty"`
	Why    string       `json:"why,omitempty"`
	// Checkpoint is where the run stands, as the deep run keeps it (its
	// agenda with each verdict and the reads it asked), so a holder that
	// takes the run over resumes from it rather than starting over; the
	// newest one a run wrote stands (ADR-0166). Absent from a line alone.
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	// Started is when the run began on the fleet's time, minted once before it
	// ran: a holder closing the run after its writer stopped records that
	// start, whatever its own clock reads. Absent from a checkpoint alone.
	Started fleettime.Started `json:"started,omitzero"`
}

// MaxProgressBytes bounds one progress line's text, its detail and its why
// each, and MaxCheckpointBytes one checkpoint: an agenda of a few dozen items
// with their verdicts, and the reads asked, with room.
const (
	MaxProgressBytes   = 512
	MaxCheckpointBytes = 64 << 10
)

// RunRecord is a run's end (op `record` on the run).
type RunRecord struct {
	Run     string  `json:"run"`
	Trigger Trigger `json:"trigger"`

	// By is the person who pressed Run, empty for another trigger.
	By string `json:"by,omitempty"`

	// StartedAt and EndedAt are the run's start and end on the fleet's time,
	// at the latest each can be: a group's last run is never aged early by
	// the node that holds the duty next (ADR-0203).
	StartedAt fleettime.Started `json:"started_at"`
	EndedAt   fleettime.Started `json:"ended_at"`
	Status    RunStatus         `json:"status"`

	// Classes is `[{class,status,observed,opened,resolved,revised}]`, each
	// status one of [ClassStatuses].
	Classes json.RawMessage `json:"classes"`

	// Model is the model pass's summary as a JSON object, or null.
	Model json.RawMessage `json:"model,omitempty"`

	// RunKind is what the run did, as its request named it.
	RunKind RunKind `json:"run_kind,omitempty"`
}

// Report writes one week's report, once (op `write`): the ISO week, the period
// it covers and its body as a JSON object.
type Report struct {
	Week string          `json:"week"`
	From time.Time       `json:"from"`
	To   time.Time       `json:"to"`
	Body json.RawMessage `json:"body"`
}

// AlarmRaise opens an episode of the series (op `raise`) unless one is open.
type AlarmRaise struct {
	Node     string    `json:"node"`
	Kind     string    `json:"kind"`
	Instance string    `json:"instance"`
	RaisedAt time.Time `json:"raised_at"` //fleettime:local the tracker's own reading; a window cuts on the log's stamp
}

// AlarmClear closes the series' open episode (op `clear`), else writes nothing.
// StoodFor is how long the episode stood, measured by the one tracker that saw
// its raise and its clear; zero where its clock could not measure it, which
// never reads as a quick clear.
type AlarmClear struct {
	ClearedAt time.Time     `json:"cleared_at"` //fleettime:local the tracker's own reading, as RaisedAt
	StoodFor  time.Duration `json:"stood_for,omitzero"`
}

// Machines is what some of the fleet's machines did in one minute (op `measure`):
// what the readings one node took of each in it come to.
type Machines struct {
	// Minute is the minute's start, and Part which of its records this is, from 0:
	// a fleet's machines may be more than one holds ([MachinesOf]).
	Minute time.Time `json:"minute"` //fleettime:local it names the minute to a reader; a cut reads the log's stamp
	Part   int       `json:"part,omitzero"`

	// Kept is each span of time a machine has rows of, the widest first and the
	// minute last, and Nodes each machine, in the order of their nodes' ids. THE
	// RECORD SAYS WHAT IS KEPT, as an expiry says what is not, so that every node
	// keeps the same rows of it whichever build it runs.
	Kept  []Kept        `json:"kept"`
	Nodes []NodeMachine `json:"nodes"`
}

// Kept is a span each row covers, and how long a row of it is kept: until the
// expiry takes it, where Keep is zero, as the widest's is.
type Kept struct {
	Span time.Duration `json:"span"`
	Keep time.Duration `json:"keep,omitzero"`
}

// NodeMachine is what one node's machine did. A FIGURE machine.Summary GAINS takes a
// row in [versionedFields]: a build that dropped it would add up other rows.
type NodeMachine struct {
	Node string          `json:"node"`
	Did  machine.Summary `json:"did"`
}

// MachinesOf is what each node's machine did in minute as the records that keep it,
// as many machines to one as come to [MaxMachinesBytes].
func MachinesOf(minute time.Time, did map[string]machine.Summary) []Machines {
	var out []Machines
	size := 0
	for _, node := range slices.Sorted(maps.Keys(did)) {
		n := NodeMachine{Node: node, Did: did[node]}
		raw, _ := json.Marshal(n) // words and whole numbers always encode
		if size += len(raw) + 1; len(out) == 0 || size > MaxMachinesBytes {
			out = append(out, Machines{Minute: minute, Part: len(out), Kept: slices.Clone(MachinesKept)})
			size = len(raw) + 1
		}
		last := &out[len(out)-1]
		last.Nodes = append(last.Nodes, n)
	}
	return out
}

// Expiry removes what is past each retention (op `expire`), once a day, each a
// span back from the record's broker instant, so the cut is on the log's
// clock: closed episodes closed, runs recorded, reports written, alarm
// episodes cleared and machines' rows begun longer ago than ClosedFor, RunsFor,
// ReportsFor, AlarmsFor and MachinesFor. A zero span removes nothing.
type Expiry struct {
	ClosedFor   time.Duration `json:"closed_for,omitzero"`
	RunsFor     time.Duration `json:"runs_for,omitzero"`
	ReportsFor  time.Duration `json:"reports_for,omitzero"`
	AlarmsFor   time.Duration `json:"alarms_for,omitzero"`
	MachinesFor time.Duration `json:"machines_for,omitzero"`
}

// ExpiryFor is the UTC day now falls in, which only names the day's one sweep,
// and the expiry each retention gives.
func ExpiryFor(now time.Time) (time.Time, Expiry) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return day, Expiry{ClosedFor: ClosedRetention, RunsFor: RunRetention, ReportsFor: ReportRetention,
		AlarmsFor: AlarmRetention, MachinesFor: MachineRetention}
}

// Eviction is a node's eviction from this log, or its readmission. Every
// build must read it, so it carries no versioned field.
type Eviction struct {
	NodeID string `json:"node_id"`

	EvictedBy string    `json:"evicted_by,omitempty"`
	EvictedAt time.Time `json:"evicted_at"`

	// Readmitted makes this the inverse commit rather than a delete.
	Readmitted bool `json:"readmitted,omitempty"`

	// Stands is where the evicted node stood as this was written ([statelog.Standings.Gone]).
	// An older build applies the record without it.
	Stands *statelog.PeerStands `json:"stands,omitempty"`

	// Past is what the gate was decided without, for whoever reads it: no applier goes by it ([statelog.GatePast]).
	Past *statelog.GatePast `json:"past,omitempty"`
}

// Generation is a reanchor's record.
type Generation struct {
	Generation  uint32    `json:"generation"`
	By          string    `json:"by,omitempty"`
	PrevHighest uint64    `json:"prev_highest,omitempty"`
	StreamAt    time.Time `json:"stream_created_at"`

	// From is the generations of this log the re-anchored rows went through, nil from a
	// build that doesn't say, and GivenUp whose rows the operator accepted losing ([statelog.Decided]).
	From    []uint32           `json:"from,omitempty"`
	GivenUp []statelog.GivenUp `json:"given_up,omitempty"`

	// Gates is what it says of the node gates on its log ([statelog.Decided]).
	Gates statelog.DecidedGates `json:"gates,omitzero"`

	// Rows is every reanchor those rows stand after, this one first ([statelog.Decided]).
	Rows []statelog.ReanchoredRows `json:"rows,omitempty"`
}

// DecodeMutation reads the typed payload for one record. The dispatch is on
// (kind, op) alone, so an unknown pair is an error naming both.
func DecodeMutation(rec MutationRecord) (any, error) {
	k, op := rec.Subject.Kind, rec.Op
	switch {
	case k == KindFinding && op == OpOpen:
		return decodePayload[Opening](rec)
	case k == KindFinding && op == OpRevise:
		return decodePayload[Revision](rec)
	case k == KindFinding && op == OpRefresh:
		return decodePayload[Refresh](rec)
	case k == KindFinding && op == OpMove:
		return decodePayload[Move](rec)
	case k == KindFinding && op == OpExplain:
		return decodePayload[Explanation](rec)
	case k == KindFinding && op == OpRelease:
		return decodePayload[Release](rec)
	case k == KindFinding && op == OpLook:
		return decodePayload[Look](rec)
	case k == KindFinding && op == OpAct:
		return decodePayload[Act](rec)
	case k == KindRun && op == OpRequest:
		return decodePayload[RunRequest](rec)
	case k == KindRun && op == OpBegin:
		return decodePayload[RunBegun](rec)
	case k == KindRun && op == OpRecord:
		return decodePayload[RunRecord](rec)
	case k == KindRun && op == OpProgress:
		return decodePayload[RunProgress](rec)
	case k == KindReport && op == OpWrite:
		return decodePayload[Report](rec)
	case k == KindAlarm && op == OpRaise:
		return decodePayload[AlarmRaise](rec)
	case k == KindAlarm && op == OpClear:
		return decodePayload[AlarmClear](rec)
	case k == KindMachines && op == OpMeasure:
		return decodePayload[Machines](rec)
	case k == KindRetention && op == OpExpire:
		return decodePayload[Expiry](rec)
	case k == KindEviction && op == OpEviction:
		return decodePayload[Eviction](rec)
	case k == KindGeneration && op == OpGeneration:
		return decodePayload[Generation](rec)
	case k == KindBarrier && op == OpBarrier, k == KindTrimmed && op == OpTrimmed:
		// The two payload-free records: nil is their value.
		return nil, nil
	}
	return nil, fmt.Errorf("advisordomain: no payload shape for (%s, %s): a pair this build "+
		"does not know is a newer peer's record", k, op)
}

// decodePayload reads one typed payload.
func decodePayload[T any](rec MutationRecord) (T, error) {
	var out T
	if len(rec.Mutation) == 0 {
		return out, fmt.Errorf("advisordomain: the record on %s carries no payload, and "+
			"(%s, %s) needs one", rec.Subject, rec.Subject.Kind, rec.Op)
	}
	if err := json.Unmarshal(rec.Mutation, &out); err != nil {
		return out, fmt.Errorf("advisordomain: decode the %s payload on %s: %w", rec.Op, rec.Subject, err)
	}
	return out, nil
}

// EncodeBarrier renders the read index's payload-free append. An op id is
// refused: a repeat would be answered from the dedupe cache with no quorum.
func EncodeBarrier(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.BarrierKind {
		return nil, fmt.Errorf("advisordomain: %q is not a barrier envelope", env.Kind)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("advisordomain: a barrier carries no op id and this one has one")
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Subject: BarrierSubject(), Op: OpBarrier, Scope: ScopeSet{Subject: true}, Gen: env.Gen,
		},
	})
}

// EncodeTrimmed renders the trim's trimmed record (ADR-0080). The writer
// travels, so the eviction gate can drop an evicted node's; no op id.
func EncodeTrimmed(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.TrimmedKind || env.Subject.Kind != statelog.TrimmedKind {
		return nil, fmt.Errorf("advisordomain: a %q envelope on %q is not a trimmed record",
			env.Kind, env.Subject)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("advisordomain: a trimmed record carries no op id and this one has one")
	}
	floor, err := statelog.TrimmedFloor(Domain{}.Stream().Name, env.Subject)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: %w", err)
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Subject: TrimmedSubject(floor), Op: OpTrimmed,
			Scope: ScopeSet{Subject: true}, Gen: env.Gen, Writer: env.Writer,
		},
	})
}
