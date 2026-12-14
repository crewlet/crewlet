package types

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/named"
)

// The agent-learning lifecycle. Each fires from a post-turn worker or a tool
// after one outcome, inheriting the trace context of the turn that caused it,
// so a trace-grouped view shows them under the same card as their parent
// rather than as free-floating background work.

func init() {
	events.Register[EpisodeWritten]()
	events.Register[SkillUsed]()
	events.Register[PrefetchSummary]()
	events.Register[ReflectionCompleted]()
	events.Register[ReflectionDue]()
}

// ReflectionDue is the wake that puts a finished turn in front of post-turn
// reflection ON THE SEAT'S HOLDER — published by the node that ran the turn
// onto the seat's own reflection subject ([topics.AgentReflect]), which only
// the node holding the seat attaches.
//
// A WAKE, NOT A RECORD: the turn is already a row (turn_completed), so this
// carries it whole and is kept out of the event store, as a2a_request is. Not
// reflected off turn_completed itself: reflection writes the seat's memory
// into the running node's store, and only the holder carries it to the next
// holder, so a fleet-wide group wrote memory nobody read.
type ReflectionDue struct {
	Turn TurnCompleted `json:"turn"`
}

// EventType is the "reflection_due" wire type.
func (ReflectionDue) EventType() string { return "reflection_due" }

// PhraseFor names the seat and the turn the reflection is for.
func (e ReflectionDue) PhraseFor(string) named.Line {
	return named.Words("Reflection due on ").Name(named.SeatRef(e.Turn.AgentHandle, e.Turn.AgentHandle)).
		Words("'s turn ").Name(named.TurnRef(e.Turn.TurnID))
}

// EpisodeWritten fires after one episode row lands in the episode store,
// synchronously at turn end from inside the parent turn's span. Skipped
// entirely when no episode store is wired.
type EpisodeWritten struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey       string `json:"work_key,omitempty"`
	ReviewOutcome string `json:"review_outcome"`
	DurationMS    int    `json:"duration_ms"`
	ToolCount     int    `json:"tool_count"`
}

// EventType is the "episode_written" wire type.
func (EpisodeWritten) EventType() string { return "episode_written" }

// Role is the seat whose episode was written.
func (e EpisodeWritten) Role() string { return e.RoleName }

// AgentID is the instance the episode row is keyed by.
func (e EpisodeWritten) AgentID() string { return e.Agent }

// SummaryFor names the review outcome the episode captured — the one field
// that says whether there is anything worth recalling in it.
func (e EpisodeWritten) SummaryFor(actor string) string {
	return lead(actor, "wrote episode ("+e.ReviewOutcome+")")
}

// SkillUsed fires when an agent loads a tool skill from the knowledge base
// (load_tool_skill): without it, nothing says whether a tool skill an author
// wrote is ever read.
type SkillUsed struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey   string `json:"work_key,omitempty"`
	SkillName string `json:"skill_name"`

	// SourcePageID and SourceContainer name the knowledge-base page the
	// skill was read from, so a load is attributable to the page an author
	// edits rather than only to a key — a key is inside the page and moves
	// when the page is edited, and two pages can declare one.
	SourcePageID    string `json:"source_page_id,omitempty"`
	SourceContainer string `json:"source_container,omitempty"`
}

// EventType is the "skill_used" wire type.
func (SkillUsed) EventType() string { return "skill_used" }

// Role is the seat that loaded the skill.
func (e SkillUsed) Role() string { return e.RoleName }

// AgentID is the instance that loaded it.
func (e SkillUsed) AgentID() string { return e.Agent }

// SummaryFor names the skill loaded.
func (e SkillUsed) SummaryFor(actor string) string {
	return lead(actor, "used tool skill '"+e.SkillName+"'")
}

// EmbedOutcome is what became of the one vector a turn's similarity searches
// rank by — the personal-memory candidates' similarity half and episode
// recall ([PrefetchSummary.TurnEmbedding]).
//
// A named string so a value from a newer peer is a value rather than a
// panic; [EmbedOutcome.Valid] says whether this build knows it.
type EmbedOutcome string

const (
	// EmbedEmbedded is a vector had, so the searches ranked by it — an
	// empty block is then "nothing similar".
	EmbedEmbedded EmbedOutcome = "embedded"
	// EmbedFailed is an embedder that was asked and did not answer with a
	// vector inside the turn's budget, or refused: the similarity halves
	// did not run, so an empty episode block says nothing about the seat's
	// past work.
	EmbedFailed EmbedOutcome = "failed"
	// EmbedUnconfigured is a company that configures no embeddings.
	EmbedUnconfigured EmbedOutcome = "unconfigured"
)

// Valid reports whether this build knows the outcome.
func (o EmbedOutcome) Valid() bool {
	switch o {
	case EmbedEmbedded, EmbedFailed, EmbedUnconfigured:
		return true
	}
	return false
}

// PrefetchSummary fires once per turn, after the context blocks the executor's
// prompt is built from resolve, recording hit and rendered size for each of
// them.
//
// IT IS THE ONLY VISIBILITY THIS PIPELINE HAS. Every block but two degrades
// silently on failure by design (an unreachable store, a failing embedder, a
// seat with nothing kept), so without this event a seat with no memory looks
// like one whose stores had nothing to say. The two are the chat-thread and
// systems blocks, which say in words when their source could not be read. A
// block stuck at zero hit rate is a configuration or data problem, not a turn
// problem.
type PrefetchSummary struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey string `json:"work_key,omitempty"`
	// StartedAt is when the context assembly began, UTC, and DurationMS how
	// long it took, measured where it ran. The prefetch is the stretch
	// between a turn announcing itself and its first phase opening — it
	// reads a diary, a thread and the atlas, and embeds the ask — and
	// without its own measurement a turn's timeline had a gap there nothing
	// on the record could explain.
	StartedAt           time.Time `json:"started_at,omitzero"`
	DurationMS          int       `json:"duration_ms"`
	EpisodeRecallHit    bool      `json:"episode_recall_hit"`
	EpisodeRecallBytes  int       `json:"episode_recall_bytes"`
	PersonalMemoryHit   bool      `json:"personal_memory_hit"`
	PersonalMemoryBytes int       `json:"personal_memory_bytes"`
	ThreadContextHit    bool      `json:"thread_context_hit"`
	ThreadContextBytes  int       `json:"thread_context_bytes"`
	// ThreadContextPosts is how many messages of the chat thread the turn
	// was woken in were handed to the seat. It answers HOW MUCH, and
	// nothing else: a zero is produced by a thread that could not be read
	// AND by one that was read and had nothing in it, which is what
	// ThreadContextRead is for.
	ThreadContextPosts int `json:"thread_context_posts"`
	// ThreadContextRead says a chat backend ANSWERED the read.
	//
	// THE THIRD STATE, and the one the count alone got wrong. Both of the
	// block's zero-message paths render non-empty prose — "there is nothing
	// earlier" and "it could not be read from this node" — so hit and bytes
	// cannot separate them either, and the count was read as "unreadable"
	// for every successfully-read empty thread in the company. An explicit
	// field rather than a sentinel count, because a sentinel is a magic
	// value every reader of this event has to know.
	//
	// false with hit=false is the ordinary case: the trigger was not a
	// thread reply, so there was no thread and nothing read one.
	ThreadContextRead bool `json:"thread_context_read"`
	// ThreadContextStoppedShort says the backend could not reach the end of
	// the thread, so what the seat was handed stops short of the NEWEST
	// messages — the one that woke the turn included.
	//
	// Its own field for the same reason: the count reads the same on a
	// complete thread and on a truncated one, and this is precisely the
	// turn an operator is looking at when a seat answers something nobody
	// asked it. Only a PAGED backend can set it; see
	// internal/notify.Transcript.
	ThreadContextStoppedShort bool `json:"thread_context_stopped_short"`
	// OpenAsksHit says the turn was handed the seat's own open questions to
	// the people who triggered it, and OpenAsksBytes how large that block was.
	OpenAsksHit   bool `json:"open_asks_hit"`
	OpenAsksBytes int  `json:"open_asks_bytes"`
	// SystemsHit says the turn was handed the entries of the company's atlas
	// its ask names, SystemsNamed how many and SystemsBytes how large that
	// block was: bounded, and measured on every turn.
	SystemsHit   bool `json:"systems_hit"`
	SystemsNamed int  `json:"systems_named"`
	SystemsBytes int  `json:"systems_bytes"`
	// TriggerRequiresRecon says the trigger was a bare pointer, so the
	// personal-memory and episode-recall prefetches skipped their similarity
	// search: the memory block holds the newest notes alone, and the recall
	// block's hit reflects the GATE, not a search that ran and found nothing.
	// Such a turn searches later instead, with the executor's own
	// refresh_memory and query_episodes calls.
	TriggerRequiresRecon bool `json:"trigger_requires_recon"`
	// TurnEmbedding is what became of the vector the personal-memory and
	// episode-recall searches rank by — see [EmbedOutcome]. It is the field
	// that tells "the embedder failed, so nothing was searched" from
	// "searched, and nothing was similar": both leave the episode block
	// empty. Absent where no search asked for a vector — a thin trigger,
	// an empty ask, a seat with neither store.
	TurnEmbedding EmbedOutcome `json:"turn_embedding,omitempty"`
}

// EventType is the "prefetch_summary" wire type.
func (PrefetchSummary) EventType() string { return "prefetch_summary" }

// Role is the seat whose turn the prefetches ran for; per-block hit rate is
// plotted per role.
func (e PrefetchSummary) Role() string { return e.RoleName }

// AgentID is the instance whose stores were searched.
func (e PrefetchSummary) AgentID() string { return e.Agent }

// SummaryFor counts hits out of every block and flags a gated turn
// separately: without the flag, a thin trigger and a genuinely empty set of
// stores produce the same "0/5" and lead an operator to look in the wrong
// place.
//
// THE DENOMINATOR IS THE SLICE'S OWN LENGTH. It was a literal, and a literal
// beside a hand-written list is a number that goes on saying one count after
// a block lands or leaves — which reads to an operator as a turn that hit
// everything, or as one that hit more blocks than exist.
func (e PrefetchSummary) SummaryFor(actor string) string {
	blocks := []bool{
		e.EpisodeRecallHit, e.PersonalMemoryHit, e.ThreadContextHit, e.OpenAsksHit, e.SystemsHit,
	}
	hits := 0
	for _, hit := range blocks {
		if hit {
			hits++
		}
	}
	gated := ""
	if e.TriggerRequiresRecon {
		gated = " (thin trigger, searches gated)"
	}
	return lead(actor, fmt.Sprintf("prefetch: %d/%d hits%s", hits, len(blocks), gated))
}

// ReflectionCompleted fires at the end of every reflection pass that actually
// dispatched workers. It carries no per-worker outcome — those have their own
// events — because its job is to be the pass's trailing SENTINEL:
// the live view extends the seat's last turn to it, and the Turn screen's
// Reflection lane ends at it. It does not end the turn's work, which
// agent_turn_completed already did; the pass is not published on every path
// (the reflector returns without it on every path where no worker runs), so nothing may wait
// for it to call a seat idle.
type ReflectionCompleted struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey       string `json:"work_key,omitempty"`
	WorkersRun    int    `json:"workers_run"`
	ReviewOutcome string `json:"review_outcome"`
}

// EventType is the "reflection_completed" wire type.
func (ReflectionCompleted) EventType() string { return "reflection_completed" }

// Role is the seat the pass reflected for, whose last turn the projection
// extends to the pass's end — so it needs the role to know whose.
func (e ReflectionCompleted) Role() string { return e.RoleName }

// AgentID is the instance whose post-turn workers have finished.
func (e ReflectionCompleted) AgentID() string { return e.Agent }

// SummaryFor counts the workers that ran and nothing else: each worker's own
// outcome has its own event, and duplicating them here would give two places to
// read the same result from.
func (e ReflectionCompleted) SummaryFor(actor string) string {
	return lead(actor, fmt.Sprintf("finished reflecting (%d worker(s))", e.WorkersRun))
}
