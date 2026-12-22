package types

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events"
)

// Auxiliary spend: what a model call cost for work that is not a phase of a
// turn: wake triage and a seat's intake (`llm_triage`), the provider park's
// probe, the Advisor's model pass (`advisor.model`) and a person's Dashboard
// Assistant (`assistant.model`). Those calls reached no event, so spend figures
// understated them. Not an `agent_phase_completed` with `phase: auxiliary`:
// that type DRIVES the live seat state, so a late call would reopen an ended
// turn and clear a held provider stop; this type is read by no state machine.
//
// COALESCED: one record per key (stage, seat or person, turn, purpose, model,
// provider entry, company day) per ledger flush (internal/auxspend). ACCOUNTING,
// NOT A TRANSCRIPT: no prompt or response. No `failed` key (the store promotes
// it to the whole-turn-failed tag): failures are COUNTED (FailedCalls).

func init() {
	events.Register[AuxiliarySpend]()
}

// AuxStage is which part of the work an auxiliary call served: whose cost it
// is, and when it was spent.
//
// A NAMED STRING with a Valid method, so a stage a newer build publishes is a
// value rather than a panic.
type AuxStage string

const (
	// AuxStageTurn is spent for a turn's work: a busy seat's wake triage,
	// while the turn's run is parked. It is part of the turn's cost as the
	// history reads it, filed under the run and its unit of work, and never
	// charged to the work item the turn is on: no segment is open to pay it
	// (ADR-0022).
	AuxStageTurn AuxStage = "turn"

	// AuxStageBackground is spent on no turn: the provider park's probe, a
	// seat's intake and the Advisor's model pass.
	AuxStageBackground AuxStage = "background"

	// AuxStageOperator is spent for a PERSON: every round of their Dashboard
	// Assistant. A person has no seat budget, so it is charged to
	// the company's windows alone.
	AuxStageOperator AuxStage = "operator"
)

// AuxStages is every stage this build publishes.
var AuxStages = []AuxStage{AuxStageTurn, AuxStageBackground, AuxStageOperator}

// Valid reports whether this build knows the stage.
func (s AuxStage) Valid() bool { return slices.Contains(AuxStages, s) }

// AuxPurpose is what one auxiliary call was FOR — one value per caller, so a
// reader can say which piece of machinery spent the tokens.
//
// A NAMED STRING with a Valid method, for [AuxStage]'s reason.
type AuxPurpose string

// The callers. Each is the one site that makes the call, so a purpose names a
// line of code a reader can find.
const (
	// AuxProviderProbe asks a limited chain whether its usage limit has
	// lifted: one short call when the first of its entries is tried again,
	// outside any delivery, for every seat parked on it
	// (internal/engine/providerpark.go).
	AuxProviderProbe AuxPurpose = "provider_probe"

	// AuxAssistantTurn is a round of a person's Dashboard Assistant turn:
	// recorded here on the operator stage, and charged to the company's
	// windows by the turn's own meter (internal/assistant).
	AuxAssistantTurn AuxPurpose = "assistant_turn"
	// AuxAssistantTitle names a person's assistant conversation after its
	// first answer.
	AuxAssistantTitle AuxPurpose = "assistant_title"
	// AuxAssistantSummary folds a long conversation's earlier messages into its summary.
	AuxAssistantSummary AuxPurpose = "assistant_summary"
	// AuxAssistantSearch is a web search a person's assistant turn made: the
	// model's search-only run, charged to the turn's meter.
	AuxAssistantSearch AuxPurpose = "assistant_search"
	// AuxAssistantBrief is a round of a person's brief turn (a Dashboard
	// Assistant turn in brief mode): recorded apart from their questions,
	// so what briefs cost is read on its own, and charged to the company's
	// windows by the turn's own meter like any turn's.
	AuxAssistantBrief AuxPurpose = "assistant_brief"
	// AuxAdvisorModel is a round of the Advisor's model pass: company
	// background spend on no seat, charged to the company's windows (ADR-0164).
	AuxAdvisorModel AuxPurpose = "advisor_model"
	// AuxWakeTriage describes one wake that reached a seat while its executor
	// ran, for the engine's gate (ADR-0168): spent for the running turn and
	// charged to its seat's meter.
	AuxWakeTriage AuxPurpose = "wake_triage"
	// AuxIntake decides whether a working seat takes a new piece of work on now
	// or finishes first (ADR-0169): spent before that work has a turn, and
	// charged to the seat's and the company's windows as it returns.
	AuxIntake AuxPurpose = "intake"
)

// auxPurposes is every purpose this build publishes.
var auxPurposes = []AuxPurpose{
	AuxProviderProbe, AuxAssistantTurn, AuxAssistantTitle, AuxAssistantBrief,
	AuxAssistantSummary, AuxAssistantSearch, AuxAdvisorModel, AuxWakeTriage, AuxIntake,
}

// AuxPurposes is every purpose this build publishes.
func AuxPurposes() []AuxPurpose { return slices.Clone(auxPurposes) }

// Valid reports whether this build knows the purpose.
func (p AuxPurpose) Valid() bool { return slices.Contains(auxPurposes, p) }

// AuxiliarySpend is what one key's auxiliary calls cost over one flush of a
// node's ledger: one stage, one seat or person, one turn where there is one,
// one purpose, one model, one provider entry, one company day.
//
// THE DAY IS ON THE RECORD, and the envelope's timestamp is the bucket's LAST
// CALL rather than the flush: the counters charged each call in the windows
// current when it returned, so a bucket closes at midnight rather than
// straddling it, and the row lands in the company day it was charged in
// however late its flush ran.
type AuxiliarySpend struct {
	// Agent, AgentHandle and RoleName are the AGENT seat the calls were
	// made for — set on every record but a person's.
	Agent       string `json:"agent_id,omitempty"`
	AgentHandle string `json:"agent_handle,omitempty"`
	RoleName    string `json:"role,omitempty"`

	// ActorSeat and ActorRole are the PERSON the calls were made for,
	// set instead of the three above: on [AuxStageOperator], the human seat
	// the asking principal acts as (iam.RecordOwner; a principal bound to none
	// charges the company and names nobody). A SEAT HANDLE, never an identity
	// estate person id. NOT `agent_id` and `role`: a person has no agent id,
	// and `role` fills the store's `agent_role` column, which every per-seat
	// read prints as an AGENT seat's name. The live projection (keyed by
	// `agent_id` alone) and the spend read take ActorSeat as the person.
	ActorSeat string `json:"actor_seat,omitempty"`
	ActorRole string `json:"actor_role,omitempty"`

	Stage   AuxStage   `json:"stage"`
	Purpose AuxPurpose `json:"purpose"`

	// TurnID is the RUN the calls were made in or for, and WorkKey the
	// unit of work behind it (ADR-0017). Set on [AuxStageTurn]; empty on
	// the other two, which serve no turn.
	TurnID  string `json:"turn_id,omitempty"`
	WorkKey string `json:"work_key,omitempty"`

	// Model is the model the calls reported, and ProviderKey the
	// configured entry that served them (`providers.llm.<key>`).
	Model       string `json:"model"`
	ProviderKey string `json:"provider_key"`

	// SpendDays is the record's spend in the one company day its calls
	// were charged in ([SpendDay]): a call charged across midnight is
	// split, each day's share on that day's record.
	SpendDays []SpendDay `json:"spend_days"`

	// Calls is how many provider calls this record covers, and
	// FailedCalls how many of them failed. A failed call is still a call:
	// it may have been billed, and a figure that dropped it would hide a
	// model that times out.
	Calls       int `json:"calls"`
	FailedCalls int `json:"failed_calls"`

	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
	// CacheReadTokens and CacheWriteTokens are a BREAKDOWN of InputTokens,
	// never an addition to it — see [AgentPhaseCompleted.CacheReadTokens].
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`

	// StartedAt is when the first call began and EndedAt when the last one
	// returned; DurationMS is the calls' own time, summed — less than the
	// span between the two wherever the calls did not run back to back.
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	DurationMS int       `json:"duration_ms"`
}

// EventType is the "auxiliary_spend" wire type.
func (AuxiliarySpend) EventType() string { return "auxiliary_spend" }

// Role is the seat the spend belongs to; empty for a person's.
func (e AuxiliarySpend) Role() string { return e.RoleName }

// AgentID is the seat's derived id.
func (e AuxiliarySpend) AgentID() string { return e.Agent }

// Actor is the person the calls were made for, and empty on an agent seat's
// record — which hands the envelope on to the seat's role.
func (e AuxiliarySpend) Actor() string { return e.ActorSeat }

// SummaryFor says what was spent, on what, in how many calls.
func (e AuxiliarySpend) SummaryFor(actor string) string {
	calls := fmt.Sprintf("%d calls", e.Calls)
	if e.Calls == 1 {
		calls = "1 call"
	}
	if e.FailedCalls > 0 {
		calls += fmt.Sprintf(", %d failed", e.FailedCalls)
	}
	model := e.Model
	if model == "" {
		model = e.ProviderKey
	}
	purpose := strings.ReplaceAll(string(e.Purpose), "_", " ")
	if purpose == "" {
		purpose = "auxiliary work"
	}
	return lead(actor, fmt.Sprintf("spent %d tokens on %s (%s, %s)",
		e.TotalTokens, purpose, calls, model))
}
