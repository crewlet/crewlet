package types

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events"
)

// What a turn was handed to start from and what it loaded on the way. Each
// fires inside the turn that caused it, inheriting its trace context, so a
// trace-grouped view shows them under the same card as their parent.

func init() {
	events.Register[SkillUsed]()
	events.Register[PrefetchSummary]()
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

// PrefetchSummary fires once per turn, after the context blocks the executor's
// prompt is built from resolve, recording hit and rendered size for each of
// them.
//
// IT IS THE ONLY VISIBILITY THIS PIPELINE HAS. The open-asks block degrades
// silently on failure by design, so without this event a turn handed nothing
// looks like one whose sources had nothing to say. The chat-thread and systems
// blocks say in words when their source could not be read. A block stuck at
// zero hit rate is a configuration or data problem, not a turn problem.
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
	// reads a thread, the open asks and the atlas — and without its own
	// measurement a turn's timeline had a gap there nothing
	// on the record could explain.
	StartedAt          time.Time `json:"started_at,omitzero"`
	DurationMS         int       `json:"duration_ms"`
	ThreadContextHit   bool      `json:"thread_context_hit"`
	ThreadContextBytes int       `json:"thread_context_bytes"`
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
}

// EventType is the "prefetch_summary" wire type.
func (PrefetchSummary) EventType() string { return "prefetch_summary" }

// Role is the seat whose turn the prefetches ran for; per-block hit rate is
// plotted per role.
func (e PrefetchSummary) Role() string { return e.RoleName }

// AgentID is the instance the prefetches ran for.
func (e PrefetchSummary) AgentID() string { return e.Agent }

// SummaryFor counts hits out of every block.
//
// THE DENOMINATOR IS THE SLICE'S OWN LENGTH. It was a literal, and a literal
// beside a hand-written list is a number that goes on saying one count after
// a block lands or leaves — which reads to an operator as a turn that hit
// everything, or as one that hit more blocks than exist.
func (e PrefetchSummary) SummaryFor(actor string) string {
	blocks := []bool{e.ThreadContextHit, e.OpenAsksHit, e.SystemsHit}
	hits := 0
	for _, hit := range blocks {
		if hit {
			hits++
		}
	}
	return lead(actor, fmt.Sprintf("prefetch: %d/%d hits", hits, len(blocks)))
}
