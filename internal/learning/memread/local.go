package memread

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/queue"
)

// PageLimit bounds each collection of a memory answer, and is the page a
// caller that names none is given.
//
// FIFTY, and every collection asks its own store for that many rather than
// reading everything and cutting: the diary and the episodes are a recency
// feed, where "the most recent fifty" IS the question. Each travels with its
// TOTAL, counted in the
// store, because a panel that counted the rows it was given reported fifty for
// exactly the seats whose memory had grown past the page.
const PageLimit = 50

// pageBytes bounds the rows of one memory answer by the text they hold.
//
// HALF OF [queue.MaxPayloadBytes], as a chat page and eventfan's AnswerBytes
// are: the answer is one reply, and the other half is for the envelope, the
// counts and the encoding. Fifty rows bound nothing here, since an episode's
// lists are unbounded.
const pageBytes = queue.MaxPayloadBytes / 2

// answerWeight is what a memory answer holds of the node's answer budget
// ([queue.AnswerBudget]) from its read until its reply is written: [pageBytes]
// five times. Its encode is a history answer's (the rows, their encoding, the
// reply's around it), measured at 4.7 times its rows' bound
// (internal/eventfan's answerWeight).
const answerWeight = 5 * pageBytes

// episodeBytes is the share of [pageBytes] the episodes are read to, in the
// store ([learning.Episodes.Listing]). A quarter: fifty rows of two openings
// at [ListedTextBytes] fill a fraction of it, so it binds only rows whose lists
// run long, and the rest of the reply holds the diary, its counts and the
// encoding. The diary takes no bound: a note is bounded where it is written
// (learning.MaxContentChars bytes), so fifty are about a hundred kilobytes.
const episodeBytes = pageBytes / 4

// Page clamps a memory page size a caller asked for: an absent or nonsensical
// one takes [PageLimit], and one past it is served [PageLimit].
func Page(asked int) int {
	if asked <= 0 || asked > PageLimit {
		return PageLimit
	}
	return asked
}

// Stores is this node's own copy of seats' memory. A nil store answers its
// half empty, which is how a node that keeps no such half says so.
//
// KEYED AS EACH HALF IS WRITTEN: the diary and the onboarding marker on the
// seat's id, and the episodes on its handle — both off the [Seat] the asker
// resolved.
type Stores struct {
	Diary      *learning.Diary
	Episodes   *learning.Episodes
	Onboarding *learning.Onboarding
	// Fleet is the fleet's time a short note's lapse is judged at, which
	// another node minted; required with a Diary.
	Fleet fleettime.Clock
}

// agentID is the key a seat's diary and onboarding marker are written under,
// or "" for a seat with no id — which keeps neither.
func agentID(seat Seat) string {
	if seat.ID == uuid.Nil {
		return ""
	}
	return seat.ID.String()
}

// Memory is one seat's memory, as the `agent_memory` answer sends it.
//
// EVERY KEY ON EVERY ANSWER, as an empty list or a zero rather than an absent
// one: a client cannot tell "this seat has learned nothing" from "this answer
// does not carry that half" if the key is simply not there, and both are
// ordinary states.
//
// A PAGE MAY END SHORT of the size asked for, at its collection's share of the
// reply ([episodeBytes]), and its total still counts every row.
type Memory struct {
	// ID is the seat's handle.
	ID string `json:"id"`

	// Diary is the newest LIVE entries, newest first; DiaryTotal how many
	// live entries the seat holds.
	Diary      []DiaryRow `json:"diary"`
	DiaryTotal int        `json:"diary_total"`

	// Episodes is the newest episode rows; EpisodesTotal how many there are.
	Episodes      []EpisodeRow `json:"episodes"`
	EpisodesTotal int          `json:"episodes_total"`

	// LatestReflection is the newest live diary entry — what the seat most
	// recently concluded about its own work — whatever page was asked for;
	// null when the diary holds none. A profile's summary reads this rather
	// than asking for a page to take the first row of.
	LatestReflection *DiaryRow `json:"latest_reflection"`

	// OnboardedAt is when the seat first finished onboarding, or "" when it
	// has not (a pass claimed and not finished is not an onboarding).
	OnboardedAt string `json:"onboarded_at"`

	// HeldBy names the node whose store answered — the seat's holder — or
	// [HolderNone] for a seat no node holds.
	HeldBy string `json:"held_by"`
}

// DiaryRow is one diary entry.
type DiaryRow struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	// Retention is `diary_long` or `diary_short` — whether it lapses.
	Retention string `json:"retention"`
	// Source is what wrote it: the seat's own tool, or its onboarding.
	Source    string `json:"source"`
	TurnID    string `json:"turn_id"`
	CreatedAt string `json:"created_at"`
	TTLUntil  string `json:"ttl_until"`
	// Retrievals is how often it has been recalled — the difference between
	// a memory that keeps proving useful and one written once and never read.
	Retrievals int `json:"retrievals"`
}

// EpisodeRow is one episode: a completed turn, summarised.
//
// EACH FIELD UNDER THE NAME OF WHAT IT IS: TaskSummary is the LABEL of the
// event that woke the turn ("Message from Ana: Slack message") and
// PlanSummary what the turn DID; headed "What it did", the label told an
// operator every chat turn had done "Message from Ana".
//
// A LISTED ROW CARRIES ITS TWO UNBOUNDED TEXTS AS OPENINGS (at most
// [ListedTextBytes] each, with each whole size beside it); [Reader.Episode]
// reads one whole. Whole, a page of fifty could exceed the transport.
type EpisodeRow struct {
	ID          string `json:"id"`
	TurnID      string `json:"turn_id"`
	AgentHandle string `json:"agent_handle"`
	// TaskSummary is the label of the event that woke the turn.
	TaskSummary string `json:"task_summary"`
	// Ask is what the turn was asked — "" for a turn that was told nothing —
	// and AskBytes the size of the whole of it:
	// on a listed row Ask is its opening, whole exactly when AskBytes is its
	// length.
	Ask      string `json:"ask"`
	AskBytes int    `json:"ask_bytes"`
	// PlanSummary is what the turn did — the review's account of what
	// landed, or its final answer — and PlanSummaryBytes the size of the
	// whole of it, as Ask's.
	PlanSummary      string   `json:"plan_summary"`
	PlanSummaryBytes int      `json:"plan_summary_bytes"`
	ReviewOutcome    string   `json:"review_outcome"`
	ToolSequence     []string `json:"tool_sequence"`
	ConversationKey  string   `json:"conversation_key"`
	WorkKey          string   `json:"work_key"`
	CreatedAt        string   `json:"created_at"`
	EndedAt          string   `json:"ended_at"`
	// DurationMs is milliseconds: a time.Duration marshals as NANOSECONDS,
	// which renders as a plausible and wildly wrong number.
	DurationMs int64 `json:"duration_ms"`
}

// ListedTextBytes is how much of an episode's ask, and of its account, a listed
// row carries: the opening a listing draws on one line, the rest one read away
// ([Reader.Episode]).
//
// THE PROMPT'S OWN FIGURE, [learning.EpisodeAccountBytes], taken by reference
// because the rule holds only while the two are one number: a text listed
// whole here is one a seat was shown whole. (Not the converse: the prompt
// measures a text with whitespace runs collapsed.) Written twice, a change to
// one would cut what seats read whole, or show whole what they never saw.
const ListedTextBytes = learning.EpisodeAccountBytes

// EpisodeDetail is one episode read whole, as the `agent_episode` answer sends
// it: its ask and its account complete.
type EpisodeDetail struct {
	// Handle is the seat the answer is about.
	Handle string `json:"handle"`
	// Episode is the row, or null when the seat holds no episode of that
	// id — the retention pass dropped it since it was listed, which is an
	// ordinary absence rather than a failure.
	Episode *EpisodeRow `json:"episode"`
	// HeldBy is as [Memory.HeldBy].
	HeldBy string `json:"held_by"`
}

// emptyMemory is the answer about a seat nobody holds, or a node that keeps no
// memory: every key, every list empty.
func emptyMemory(handle, heldBy string) Memory {
	return Memory{
		ID: handle, Diary: []DiaryRow{}, Episodes: []EpisodeRow{}, HeldBy: heldBy,
	}
}

// MemoryQuery is what a memory read asks for beyond the seat: the page every
// collection is cut at. Each collection answers newest first.
type MemoryQuery struct {
	Limit int
}

// Memory reads one seat's memory from THIS node's store.
//
// AN ERROR IS NOT AN EMPTY HALF. Everything in `learning` is best effort for a
// TURN, which must not die because a diary was slow — but a screen reporting
// "this seat remembers nothing" when the store could not be reached is the
// collapse every three-valued answer in this engine exists to prevent.
func (s *Stores) Memory(ctx context.Context, seat Seat, q MemoryQuery) (Memory, error) {
	out := emptyMemory(seat.Handle, "")
	limit := Page(q.Limit)
	if s.Diary != nil {
		if id := agentID(seat); id != "" {
			entries, err := s.Diary.Recent(ctx, id, s.Fleet, limit)
			if err != nil {
				return Memory{}, err
			}
			for _, e := range entries {
				out.Diary = append(out.Diary, diaryRow(e))
			}
			if out.DiaryTotal, err = s.Diary.Count(ctx, id, s.Fleet); err != nil {
				return Memory{}, err
			}
			// THE NEWEST, whatever the page: a page of one is the newest
			// entry already, and a larger page is newest first.
			if len(out.Diary) > 0 {
				latest := out.Diary[0]
				out.LatestReflection = &latest
			}
		}
	}
	if s.Episodes != nil {
		// THE OPENINGS, never the whole texts: see [EpisodeRow].
		episodes, err := s.Episodes.Listing(ctx, seat.Handle, limit, ListedTextBytes, episodeBytes)
		if err != nil {
			return Memory{}, err
		}
		for _, e := range episodes {
			out.Episodes = append(out.Episodes, episodeRow(e))
		}
		if out.EpisodesTotal, err = s.Episodes.Count(ctx, seat.Handle); err != nil {
			return Memory{}, err
		}
	}
	if s.Onboarding != nil {
		if id := agentID(seat); id != "" {
			marker, found, err := s.Onboarding.Get(ctx, id)
			if err != nil {
				return Memory{}, err
			}
			// A ROW WITH NO CHAIN is a pass that was claimed and never
			// finished, which is not an onboarding. Its created_at is when
			// the seat first onboarded: a re-onboarding keeps it.
			if found && marker.ChainHash != "" {
				out.OnboardedAt = iso(marker.CreatedAt)
			}
		}
	}
	return out, nil
}

// Episode reads one of a seat's episodes whole from THIS node's store: its ask
// and its account complete, where a listing carries their openings.
//
// An episode is keyed on the seat's HANDLE (see [Seat]).
func (s *Stores) Episode(ctx context.Context, seat Seat, id string) (EpisodeDetail, error) {
	out := EpisodeDetail{Handle: seat.Handle}
	if s.Episodes == nil || id == "" {
		return out, nil
	}
	e, found, err := s.Episodes.Get(ctx, seat.Handle, id)
	if err != nil || !found {
		return out, err
	}
	row := episodeRow(learning.ListedEpisode{
		Episode: e, AskBytes: len(e.Ask), PlanSummaryBytes: len(e.PlanSummary),
	})
	out.Episode = &row
	return out, nil
}

// iso renders an instant, or "" for the zero one — which would print as 1970
// and read as a real answer.
func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func diaryRow(e learning.DiaryEntry) DiaryRow {
	return DiaryRow{
		ID: e.ID, Content: e.Content, Retention: string(e.Kind), Source: e.Source,
		TurnID: e.TurnID, CreatedAt: iso(e.CreatedAt.Shown()), TTLUntil: iso(e.TTLUntil.Shown()),
		Retrievals: e.RetrievalCount,
	}
}

// episodeRow is one listed episode as the answer sends it: its openings, and
// the size of each text whole.
func episodeRow(listed learning.ListedEpisode) EpisodeRow {
	e := listed.Episode
	return EpisodeRow{
		ID: e.ID, TurnID: e.TurnID, AgentHandle: e.Handle,
		TaskSummary: e.TaskSummary, Ask: e.Ask, AskBytes: listed.AskBytes,
		PlanSummary: e.PlanSummary, PlanSummaryBytes: listed.PlanSummaryBytes,
		ReviewOutcome: e.ReviewOutcome, ToolSequence: e.ToolSequence,
		ConversationKey: e.ConversationKey,
		WorkKey:         e.WorkKey, CreatedAt: iso(e.StartedAt), EndedAt: iso(e.EndedAt),
		DurationMs: e.Duration.Milliseconds(),
	}
}
