package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/embeddings"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// The memory tools: what an agent can do with what it has already learned.
//
// All four read or write THIS seat's own memory, and none of them takes a
// handle. That is the point: an agent recalling another's episodes or writing
// into another's diary would make the per-seat memory a shared one, and the
// whole design of the learning subsystem rests on the boundary holding.
//
// The seat is named by its IDENTITY: the diary and the onboarding marker by the
// agent id derived from its handle (ADR-0013), and the episodes and skills by
// the handle itself ([turnctx.Turn.Handle]).

// The tool wire names.
const (
	UseSkillTool          = "use_skill"
	QueryEpisodesTool     = toolname.QueryEpisodes
	RefreshMemoryTool     = toolname.RefreshMemory
	ReflectAndPersistTool = toolname.ReflectAndPersist
	MarkOnboardedTool     = toolname.MarkOnboarded
)

// Memory is what the memory tools need from the learning subsystem: interfaces,
// so a tool runs without a database and this package does not become a second
// place that knows how a skill is loaded.
type (
	// SkillStore is the synthesized-skill half.
	SkillStore interface {
		Get(ctx context.Context, handle, name string) (learning.Skill, bool, error)
		List(ctx context.Context, handle string, opts learning.ListOptions) ([]learning.Skill, error)
		MarkLoaded(ctx context.Context, skillID string, at time.Time) learning.Use
	}

	// EpisodeStore is the per-turn memory half.
	EpisodeStore interface {
		Recent(ctx context.Context, handle string, limit int) ([]learning.Episode, error)
		ForConversation(ctx context.Context, handle, conversation string, limit int) ([]learning.Episode, error)
		Get(ctx context.Context, handle, id string) (learning.Episode, bool, error)
	}

	// DiaryStore is the durable-notes half: a seat's read of its newest notes
	// is RecentHeldTo, which keeps from a turn the preference notes about
	// none of its senders.
	DiaryStore interface {
		Write(ctx context.Context, e learning.DiaryEntry) error
		RecentHeldTo(ctx context.Context, agentID string, c learning.Currency, fleet fleettime.Clock,
			limit int) ([]learning.DiaryEntry, error)
	}

	// OnboardingStore records that a seat has finished its first-run pass.
	OnboardingStore interface {
		Mark(ctx context.Context, m learning.Marker, at time.Time) error
	}
)

// noteLimit caps what refresh_memory shows when the model names no limit.
//
// EIGHT, the most the turn-start memory block shows, so a default call reads
// as much as the block did. Not learning.episodic.retrieval_limit: a diary is
// not an episode history.
const noteLimit = 8

// maxEpisodeLimit bounds what a model may ask for. A tool that honoured
// "limit: 500" would let one call spend a phase's whole context on history.
const maxEpisodeLimit = 25

// diaryNoteMax bounds one written note: the store's own rule,
// [learning.MaxContentChars], which the post-turn PersistDecider writing the
// same table holds too, so the two writers cannot disagree.
const diaryNoteMax = learning.MaxContentChars

// --- use_skill ------------------------------------------------------------ //

type useSkill struct {
	skills SkillStore
	events Telemetry
}

var _ tools.SeatCallable = (*useSkill)(nil)

func (t *useSkill) Name() string { return UseSkillTool }

func (t *useSkill) Description() string {
	return "Load one of your own synthesized skills — the ones listed in " +
		"the `Synthesized skills you've learned` block of your prompt. " +
		"Returns the skill's full procedure. For a procedure the TEAM " +
		"published, search the knowledge base instead: those are shared " +
		"docs, not skills you distilled from your own turns."
}

func (t *useSkill) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"skill_name": map[string]any{
				"type":        "string",
				"description": "Exact name of one of your synthesized skills",
			},
		},
		"required": []any{"skill_name"},
	}
}

func (t *useSkill) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *useSkill) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	seat := turn.Handle()
	if seat == "" {
		return refused(tools.RefusalForbidden, UseSkillTool+" can only be called during a turn, on behalf of a seat."), nil
	}
	if t.skills == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), "Skill synthesis is not configured on this deployment."), nil
	}
	name := strings.TrimSpace(argString(args, "skill_name"))
	if name == "" {
		return failed(UseSkillTool + " needs a `skill_name`."), nil
	}

	// Keyed on THIS seat, so a model naming another agent's skill gets
	// "you have no skill called that" rather than that agent's skill.
	sk, found, err := t.skills.Get(ctx, seat, name)
	if err != nil {
		return nodeFailure(ctx, UseSkillTool, err, fmt.Sprintf("Could not load %q", clip(name)), ""), nil
	}
	if !found {
		return refused(tools.RefusalNotFound,
			provenance.Neutralise(turn.FenceBoundary(), t.suggest(ctx, seat, name))), nil
	}

	// Recorded BEFORE the content goes out, its failure ignored: it answers
	// whether agents load the skills the synthesizer drafts, and a failed
	// write must not cost the agent the skill it asked for.
	t.skills.MarkLoaded(ctx, sk.ID, time.Now().UTC())
	// ONE EVENT PER LOAD, the measurement skill induction must pass to be
	// worth its cost. Not the per-OFFER stamp internal/learning keeps
	// silent, which fires for every skill the prompt merely listed.
	note(ctx, t.events, turn, skillUsed(turn, sk.Name, sk.ID,
		types.SkillSourceSynthesized, types.KnowledgeReadPage{}))

	// NEUTRALISED under the turn's token (ADR-0040): a model wrote the skill
	// from turns that read other people's words, and the seat follows it as
	// its own procedure, so nothing in it may open or close a fence.
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", sk.Name)
	if sk.Description != "" {
		fmt.Fprintf(&b, "%s\n\n", sk.Description)
	}
	b.WriteString(sk.Content)
	return tools.Result{Output: provenance.Neutralise(turn.FenceBoundary(), b.String())}, nil
}

// suggest turns "not found" into something the model can act on.
func (t *useSkill) suggest(ctx context.Context, seat, name string) string {
	have, err := t.skills.List(ctx, seat, learning.ListOptions{ExcludeStale: true})
	if err != nil || len(have) == 0 {
		return fmt.Sprintf("You have no synthesized skill called %q, and none at all yet. "+
			"Skills are distilled from your own completed turns.", clip(name))
	}
	// EVERY skill, uncapped: the model retries with a name from this list,
	// and the one it wants may sort past any cap.
	names := make([]string, 0, len(have))
	for _, s := range have {
		names = append(names, s.Name)
	}
	return fmt.Sprintf("You have no synthesized skill called %q. Yours are: %s.",
		clip(name), strings.Join(names, ", "))
}

// --- query_episodes ------------------------------------------------------- //

type queryEpisodes struct {
	episodes EpisodeStore

	// recall is the turn-start prefetch's own similarity search, re-run on
	// demand. Nil leaves the tool on the recency and conversation paths.
	recall Recaller

	// limit is the company's default hit count, bounded by maxEpisodeLimit
	// whatever it says: the ceiling is what fits in a prompt.
	limit int
}

var _ tools.SeatCallable = (*queryEpisodes)(nil)

func (t *queryEpisodes) Name() string { return QueryEpisodesTool }

func (t *queryEpisodes) Description() string {
	return "Recall your own past turns — what woke each one, what you were " +
		"asked, how it ended and what you did. Pass `query` to search by MEANING once you know " +
		"what this task actually involves; that is the one to use after " +
		"recon on a thin trigger, when the block at the top of your prompt " +
		"said it found nothing. Pass `conversation` to narrow to one thread, " +
		"issue or pull request instead. With neither, you get your most " +
		"recent turns. A long turn shows its two ends; its `id` reads it whole."
}

func (t *queryEpisodes) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type": "string",
				"description": "Optional: what this task is about, in your " +
					"own words. Searches by meaning rather than by recency",
			},
			"id": map[string]any{
				"type": "string",
				"description": "Optional: a shortened turn's id, to read it " +
					"whole; overrides the other arguments",
			},
			"conversation": map[string]any{
				"type": "string",
				"description": "Optional: narrow to one conversation " +
					"(a thread, issue or PR key)",
			},
			"outcome_filter": map[string]any{
				"type": "string",
				"description": "Optional: keep only turns that ended this " +
					"way — done or failed. Those are the only two a turn " +
					"is remembered for: a turn that looped back on itself " +
					"is remembered as its own reattempt, and one where " +
					"nobody was asking writes no episode at all",
			},
			"limit": map[string]any{
				"type": "integer",
				"description": fmt.Sprintf("How many turns to recall (default %d, max %d)",
					t.defaultLimit(), maxEpisodeLimit),
			},
		},
	}
}

// defaultLimit is the company's retrieval_limit, clamped to what a prompt can
// carry; unset, the shipped default, since zero would return nothing.
func (t *queryEpisodes) defaultLimit() int {
	return clampInt(orDefault(t.limit, DefaultEpisodeLimit), 1, maxEpisodeLimit)
}

// similar runs the turn-start prefetch's own vector recall, or says why it
// cannot rather than answering empty: "nothing resembles this" and "this
// deployment cannot search by meaning" send a model to opposite places. It also
// reports how many of the seat's turns it could not search
// ([learning.EpisodeSearch.Unsearched]); why is [similarityFailure]'s to say.
func (t *queryEpisodes) similar(ctx context.Context, turn *turnctx.Turn, query string, limit int) ([]learning.Episode, int, error) {
	if t.recall == nil {
		return nil, 0, errNoRecall
	}
	search, err := t.recall.RecallEpisodes(ctx, turn.Seat, query, limit)
	if err != nil {
		return nil, 0, err
	}
	out := make([]learning.Episode, 0, len(search.Hits))
	for _, hit := range search.Hits {
		out = append(out, hit.Episode)
	}
	return out, search.Unsearched, nil
}

func (t *queryEpisodes) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *queryEpisodes) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	seat := turn.Handle()
	if seat == "" {
		return refused(tools.RefusalForbidden, QueryEpisodesTool+" can only be called during a turn, on behalf of a seat."), nil
	}
	if t.episodes == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), "Episode memory is not configured on this deployment."), nil
	}
	if id := strings.TrimSpace(argString(args, "id")); id != "" {
		return t.whole(ctx, turn, id), nil
	}
	limit := clampInt(argInt(args, "limit", t.defaultLimit()), 1, maxEpisodeLimit)
	outcome := strings.TrimSpace(argString(args, "outcome_filter"))

	var (
		found []learning.Episode
		err   error
		scope string
		// ranked is the answer's order, for its header: a similarity
		// search headed "most recent" reads as the seat's latest work.
		ranked = "most recent"
		// unsearched is how many of the seat's turns a similarity search
		// could not reach: no vector of the current model yet.
		unsearched int
	)
	switch query := strings.TrimSpace(argString(args, "query")); {
	case query != "":
		// OVER-FETCHED when an outcome filter is set ([outcomeOverfetch]).
		want := limit
		if outcome != "" {
			want = clampInt(limit*outcomeOverfetch, 1, maxEpisodeLimit)
		}
		found, unsearched, err = t.similar(ctx, turn, query, want)
		if err != nil {
			return similarityFailure(ctx, QueryEpisodesTool, "turns", "Pass `conversation` to "+
				"read one thread's turns, or neither argument for your most recent ones — "+
				"neither needs it.", err), nil
		}
		scope, ranked = fmt.Sprintf(" like %s", clip(query)), "most similar"
	case argString(args, "conversation") != "":
		conversation := strings.TrimSpace(argString(args, "conversation"))
		found, err = t.episodes.ForConversation(ctx, seat, conversation, limit)
		scope = fmt.Sprintf(" in %s", clip(conversation))
	default:
		found, err = t.episodes.Recent(ctx, seat, limit)
	}
	if err != nil {
		return nodeFailure(ctx, QueryEpisodesTool, err, "Could not recall your turns", ""), nil
	}
	if outcome != "" {
		found = keepOutcome(found, outcome, limit)
		scope += fmt.Sprintf(" that ended %s", clip(outcome))
	}
	// THE SCOPE ECHOES THE SEAT'S OWN WORDS, so it is neutralised, not
	// fenced, beside the fences of the turns below.
	scope = provenance.Neutralise(turn.FenceBoundary(), scope)
	if len(found) == 0 {
		if unsearched > 0 {
			// NOT SEARCHED, so never "new work": recall compares only
			// turns with a vector of the query's model, and after a
			// model change most of a seat's history is outside the
			// search until it is embedded again.
			return tools.Result{Output: fmt.Sprintf(
				"No earlier turns of yours that could be searched by meaning are%s. %s",
				scope, unsearchedNote(unsearched))}, nil
		}
		return tools.Result{Output: fmt.Sprintf(
			"No earlier turns of yours%s. This is new work.", scope)}, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Your %d %s turns%s:\n\n", len(found), ranked, scope)
	for _, entry := range t.render(turn, found, learning.EpisodeAccountBytes) {
		b.WriteString(entry)
	}
	if unsearched > 0 {
		b.WriteString("\n" + unsearchedNote(unsearched))
	}
	return tools.Result{Output: strings.TrimRight(b.String(), "\n")}, nil
}

// unsearchedNote says how many turns a search by meaning did not reach, and
// where they can be read instead.
func unsearchedNote(n int) string {
	if n == 1 {
		return "1 earlier turn has no vector of the current embedding model yet and " +
			"was not searched — it is being embedded again; read it with " +
			"`conversation`, or with neither argument for your most recent turns."
	}
	return fmt.Sprintf("%d earlier turns have no vector of the current embedding "+
		"model yet and were not searched — they are being embedded again; read them "+
		"with `conversation`, or with neither argument for your most recent turns.", n)
}

// render renders each recalled turn, its asks and accounts within bytes
// through [learning.PastTurns], the turn-start block's own rendering: past
// them, each keeps its two ends with a note naming the turn's id.
//
// EACH TURN IS [learning.RenderPastTurn]'S, under the turn's own token: what a
// past turn was asked is usually somebody else's words, fenced under the label
// it was asked with as the turn-start block fences it (ADR-0040), and the rest
// of the line neutralised.
func (t *queryEpisodes) render(turn *turnctx.Turn, found []learning.Episode, bytes int) []string {
	turns := learning.PastTurns(found, bytes)
	fence := turn.FenceBoundary()
	out := make([]string, 0, len(found))
	for i, ep := range found {
		if entry := learning.RenderPastTurn(fence, ep, turns[i]); entry != "" {
			out = append(out, entry+"\n")
		}
	}
	return out
}

// whole is one of the seat's own turns read WHOLE by its id: the read a
// shortened turn's note points at, so no recalled turn's words are out of a
// model's reach. A seat reads only its own turns: the id is looked up under its
// handle.
func (t *queryEpisodes) whole(ctx context.Context, turn *turnctx.Turn, id string) tools.Result {
	ep, ok, err := t.episodes.Get(ctx, turn.Handle(), id)
	switch {
	case err != nil:
		return nodeFailure(ctx, QueryEpisodesTool, err, "Could not read that turn", "")
	case !ok:
		return failed(fmt.Sprintf("You have no turn with the id %q.", clip(id)))
	}
	shown := t.render(turn, []learning.Episode{ep}, 0)
	if len(shown) == 0 {
		return tools.Result{Output: "That turn recorded nothing it was asked or did."}
	}
	return tools.Result{Output: strings.TrimRight(shown[0], "\n")}
}

// --- refresh_memory ------------------------------------------------------- //

type refreshMemory struct {
	diary  DiaryStore
	recall Recaller
	fleet  fleettime.Clock
}

var _ tools.SeatCallable = (*refreshMemory)(nil)

func (t *refreshMemory) Name() string { return RefreshMemoryTool }

func (t *refreshMemory) Description() string {
	return "Re-read your own durable notes — the facts you chose to keep " +
		"across turns. Pass `context_hint` describing what this task is " +
		"actually about to search them by meaning; that is the one to use " +
		"after recon, or when the block at the top of your prompt said it " +
		"showed only some of your notes. Without a hint you get your most " +
		"recent notes."
}

func (t *refreshMemory) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"context_hint": map[string]any{
				"type": "string",
				"description": "Optional: what this task is about, in your " +
					"own words. Searches your notes by meaning",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("How many notes (default %d, max %d)", noteLimit, maxEpisodeLimit),
			},
		},
	}
}

func (t *refreshMemory) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *refreshMemory) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	agentID, why := seatAgentID(turn)
	if why != "" {
		return refused(tools.RefusalForbidden, RefreshMemoryTool+" "+why), nil
	}
	if t.diary == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), "Durable memory is not configured on this deployment."), nil
	}
	limit := clampInt(argInt(args, "limit", noteLimit), 1, maxEpisodeLimit)
	// WHO WROTE TO THE TURN: a preference note is shown only to a turn its
	// person speaks in, on both paths.
	senders := turnSubjects(turn)
	if hint := strings.TrimSpace(argString(args, "context_hint")); hint != "" {
		return t.similar(ctx, turn, agentID, hint, senders, limit), nil
	}
	entries, err := t.diary.RecentHeldTo(ctx, agentID, learning.Currency{Senders: senders}, t.fleet, limit)
	if err != nil {
		return nodeFailure(ctx, RefreshMemoryTool, err, "Could not read your notes", ""), nil
	}
	// AND AGAIN HERE, as the turn-start block does: a row carried in from a
	// peer is held to the rule whatever the store's query let through.
	entries = slices.DeleteFunc(entries, func(e learning.DiaryEntry) bool { return !e.ShownTo(senders) })
	if len(entries) == 0 {
		return tools.Result{Output: "You have no durable notes yet."}, nil
	}
	return tools.Result{Output: renderNotes(turn,
		fmt.Sprintf("Your %d most recent notes:", len(entries)), entries)}, nil
}

// similar searches the seat's notes by meaning: the turn-start block's own
// similarity search, never a second implementation, so the block and this
// tool agree on what resembles a task. With no embeddings, or no search wired,
// it is refused with the call that still answers.
func (t *refreshMemory) similar(ctx context.Context, turn *turnctx.Turn, agentID, hint string,
	senders []learning.Subject, limit int,
) tools.Result {
	const fallback = "Call " + RefreshMemoryTool + " without `context_hint` for your " +
		"most recent notes — that needs no search by meaning."
	if t.recall == nil {
		return similarityFailure(ctx, RefreshMemoryTool, "notes", fallback, errNoRecall)
	}
	entries, err := t.recall.SearchMemories(ctx, turn.Seat, agentID, hint, senders, limit)
	if err != nil {
		return similarityFailure(ctx, RefreshMemoryTool, "notes", fallback, err)
	}
	// THE HINT ECHOES THE SEAT'S OWN WORDS, so it is neutralised with the
	// notes, never fenced.
	if len(entries) == 0 {
		return tools.Result{Output: noteText(turn, fmt.Sprintf(
			"None of your notes resembles %s.", clip(hint)))}
	}
	return tools.Result{Output: renderNotes(turn,
		fmt.Sprintf("Your %d notes most like %s:", len(entries), clip(hint)), entries)}
}

// renderNotes is a heading over the seat's notes, one bullet each, its class
// and its kind beside it.
func renderNotes(turn *turnctx.Turn, heading string, entries []learning.DiaryEntry) string {
	var b strings.Builder
	b.WriteString(heading + "\n\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "- [%s] %s\n", e.Kind, e.Content)
	}
	return noteText(turn, b.String())
}

// turnSubjects is the turn's senders as the diary names a person.
func turnSubjects(turn *turnctx.Turn) []learning.Subject {
	if turn == nil {
		return nil
	}
	out := make([]learning.Subject, 0, len(turn.Senders))
	for _, sender := range turn.Senders {
		out = append(out, learning.SubjectOf(sender))
	}
	return out
}

// noteText is an answer of the seat's notes, neutralised under the turn's token
// (ADR-0040): a note is what a model concluded from other people's words or
// the seat wrote mid-turn, so nothing in it may open or close a fence.
func noteText(turn *turnctx.Turn, text string) string {
	return provenance.Neutralise(turn.FenceBoundary(), strings.TrimRight(text, "\n"))
}

// --- reflect_and_persist -------------------------------------------------- //

type reflectAndPersist struct {
	diary DiaryStore
	fleet fleettime.Clock
}

var _ tools.SeatCallable = (*reflectAndPersist)(nil)

func (t *reflectAndPersist) Name() string { return ReflectAndPersistTool }

func (t *reflectAndPersist) Description() string {
	return "Keep something you learned, so a later turn of yours can read " +
		"it. Use it for a durable FACT about how this company works — a " +
		"convention, a person's preference, where a thing lives — not for " +
		"what you did this turn, which is recorded for you. Keep it short: " +
		"you pay for it in every turn that recalls it."
}

func (t *reflectAndPersist) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"content": map[string]any{
				"type":        "string",
				"description": "The fact to keep, in one or two sentences",
			},
			"kind": map[string]any{
				"type": "string",
				"enum": []any{noteLong, noteShort},
				"description": "`long` for something durable, `short` for " +
					"something that expires. Defaults to long.",
			},
			"ttl_days": map[string]any{
				"type": "integer",
				"description": fmt.Sprintf("For a `short` note, how many days it lasts: "+
					"1 to %d, %d when not given. Refused on a `long` note, which has no expiry.",
					learning.ShortTTLMaxDays, learning.ShortTTLDefaultDays),
			},
			"about": map[string]any{
				"type": "string",
				"enum": aboutValues(),
				"description": "What the fact is about: `company` (how the company works), " +
					"`preference` (how a person likes to work), `capability` (what you can " +
					"reach or run) or `platform` (how the engine itself works). Defaults to " +
					"company. A capability or platform fact is held back after your access " +
					"changes or the engine is upgraded, until you keep it again.",
			},
			"person": map[string]any{
				"type": "string",
				"description": "Required for a `preference`, refused otherwise: whose it " +
					"is, one of the people who wrote to you this turn (a colleague's " +
					"handle, else `platform:id`). It is shown only on their turns.",
			},
		},
		"required": []any{"content"},
	}
}

func (t *reflectAndPersist) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *reflectAndPersist) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	agentID, why := seatAgentID(turn)
	if why != "" {
		return refused(tools.RefusalForbidden, ReflectAndPersistTool+" "+why), nil
	}
	if t.diary == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), "Durable memory is not configured on this deployment."), nil
	}
	content := strings.TrimSpace(argString(args, "content"))
	switch {
	case content == "":
		return failed(ReflectAndPersistTool + " needs `content`: the fact to keep."), nil
	case len(content) > diaryNoteMax:
		return failed(fmt.Sprintf(
			"That note is %d characters and the limit is %d. A note is re-read "+
				"in later prompts, so its cost is paid every time — keep the "+
				"fact and drop the narrative, or publish the long version to "+
				"the knowledge base where colleagues can read it too.",
			len(content), diaryNoteMax)), nil
	}

	var kind learning.DiaryKind
	switch named := strings.TrimSpace(argString(args, "kind")); named {
	case "", noteLong:
		kind = learning.DiaryLong
	case noteShort:
		kind = learning.DiaryShort
	default:
		// NEVER KEPT AS THE OTHER KIND: a short note kept as long sits in
		// every later prompt, a long one kept as short expires.
		return failed(fmt.Sprintf("%s takes `kind` as %q or %q, not %q.",
			ReflectAndPersistTool, noteLong, noteShort, named)), nil
	}
	if ttl, given := args["ttl_days"]; given && ttl != nil && kind != learning.DiaryShort {
		// NOR A LONG NOTE FOR A SHORT ONE: `ttl_days` with no kind is what
		// a seat that meant a short note writes, and a long note never expires.
		return failed(fmt.Sprintf("%s: ttl_days is for a short note: pass kind %q "+
			"with it, or drop it for a long one.", ReflectAndPersistTool, noteShort)), nil
	}
	about := learning.About(strings.TrimSpace(argString(args, "about")))
	if about == "" {
		about = learning.AboutCompany
	}
	if !about.Valid() {
		return failed(fmt.Sprintf("%s takes `about` as one of %s, not %q.",
			ReflectAndPersistTool, words.Or(learning.Abouts), about)), nil
	}
	person, refusal := notePerson(turn, about, strings.TrimSpace(argString(args, "person")))
	if refusal != "" {
		return failed(refusal), nil
	}
	entry := learning.DiaryEntry{
		ID: uuid.NewString(), AgentID: agentID, Kind: kind, Content: content, About: about,
		Person: person,
		// Attributed to the tool, so an operator can tell what the agent
		// chose to keep from what the reflection worker decided for it.
		Source: "tool:" + ReflectAndPersistTool,
		TurnID: turn.RunID, CreatedAt: t.fleet.Started(),
		// WHERE THE TURN WAS TOLD THROUGH, settling its told record first
		// where this is the turn's first note: the note is ordered against
		// the seat's access changes by it ([turnctx.Told]).
		ToldThrough: turn.Told.Through(ctx),
	}
	kept := "Kept. You will see it in later turns."
	if kind == learning.DiaryShort {
		// THE DECIDER'S BAND, so a short note lasts as long whichever writer
		// kept it; the diary refuses a short note with no deadline.
		days := learning.CoerceTTLDays(args["ttl_days"])
		entry.TTLUntil = t.fleet.LapseIn(time.Duration(days) * 24 * time.Hour)
		kept = fmt.Sprintf("Kept until %s. You will see it in later turns until then.",
			entry.TTLUntil.Shown().Format(time.DateOnly))
	}
	if err := t.diary.Write(ctx, entry); err != nil {
		return nodeFailure(ctx, ReflectAndPersistTool, err, "Could not keep that note", ""), nil
	}
	return tools.Result{Output: kept}, nil
}

// notePerson is the turn's sender a note's `person` names, or the sentence that
// refuses it: a preference must name one of the turn's senders, and no other
// note names anybody. The senders' names are their own words, so a refusal
// listing them is neutralised under the turn's token.
func notePerson(turn *turnctx.Turn, about learning.About, named string) (learning.Subject, string) {
	if about != learning.AboutPreference {
		if named == "" {
			return learning.Subject{}, ""
		}
		return learning.Subject{}, fmt.Sprintf("%s takes `person` only for a note about %q: drop "+
			"it, or set `about` to %q if the fact is how that person likes to work.",
			ReflectAndPersistTool, learning.AboutPreference, learning.AboutPreference)
	}
	senders := turnSubjects(turn)
	if person, ok := learning.PersonAmong(named, senders); ok {
		return person, ""
	}
	shown := learning.PersonsShown(senders)
	if len(shown) == 0 {
		return learning.Subject{}, fmt.Sprintf("%s keeps a %q note only about one of the people "+
			"who wrote to you this turn, named in `person`, and nobody did: keep it on a turn "+
			"that person writes to you in.", ReflectAndPersistTool, learning.AboutPreference)
	}
	why := "needs `person`"
	if named != "" {
		why = fmt.Sprintf("cannot tell who `person` %q is", clip(named))
	}
	return learning.Subject{}, provenance.Neutralise(turn.FenceBoundary(), fmt.Sprintf(
		"%s %s: a %q note names one of the people who wrote to you this turn, by id: %s.",
		ReflectAndPersistTool, why, learning.AboutPreference, words.Or(shown)))
}

// The kinds a seat names a note by, as the tool's enum: the words its
// description and docs use, not the diary's stored names.
const (
	noteLong  = "long"
	noteShort = "short"
)

// aboutValues is every class a note may be about, as the tool's enum.
func aboutValues() []any {
	out := make([]any, 0, len(learning.Abouts))
	for _, a := range learning.Abouts {
		out = append(out, string(a))
	}
	return out
}

// --- mark_onboarded ------------------------------------------------------- //

type markOnboarded struct{ onboarding OnboardingStore }

var _ tools.SeatCallable = (*markOnboarded)(nil)

func (t *markOnboarded) Name() string { return MarkOnboardedTool }

func (t *markOnboarded) Description() string {
	return "Record that you have finished orienting yourself — you have " +
		"read what you needed and know how this company works. Call it " +
		"once, when you have read the pages and kept what matters: it " +
		"ends this onboarding pass, which does not run again for this " +
		"team configuration."
}

func (t *markOnboarded) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"notes": map[string]any{
				"type": "string",
				"description": fmt.Sprintf(
					"Optional: what you learned while orienting. At most %d "+
						"characters — longer is refused, not shortened.", diaryNoteMax),
			},
		},
	}
}

func (t *markOnboarded) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *markOnboarded) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	agentID, why := seatAgentID(turn)
	if why != "" {
		return refused(tools.RefusalForbidden, MarkOnboardedTool+" "+why), nil
	}
	if t.onboarding == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), "Onboarding is not configured on this deployment."), nil
	}
	// REFUSED, not clipped: the bound reflect_and_persist holds on the same
	// store ([diaryNoteMax]), so both diary writers treat an over-long note
	// alike.
	notes := strings.TrimSpace(argString(args, "notes"))
	if len(notes) > diaryNoteMax {
		return failed(fmt.Sprintf(
			"Those notes are %d characters and a diary note is capped at %d. "+
				"Tighten them — what you keep is what you will read back.",
			len(notes), diaryNoteMax)), nil
	}
	err := t.onboarding.Mark(ctx, learning.Marker{
		AgentID: agentID, Handle: turn.Handle(), Role: turn.Role(),
		// The chain hash ties the marker to THIS management chain: a
		// changed chain is a new orientation, which a marker ignoring
		// it would never run.
		ChainHash: learning.ChainHash(turn.Org, turn.Seat),
		Summary:   notes,
	}, time.Now().UTC())
	if err != nil {
		return nodeFailure(ctx, MarkOnboardedTool, err, "Could not record that", ""), nil
	}
	return tools.Result{Output: "Recorded. This onboarding pass ends here and will not run " +
		"again for this team configuration."}, nil
}

// seatAgentID resolves the DERIVED agent id for the acting seat, never the
// handle: the diary keys on it (ADR-0013).
func seatAgentID(turn *turnctx.Turn) (string, string) {
	seat, err := turn.RequireSeat()
	if err != nil {
		return "", "can only be called during a turn, on behalf of a seat."
	}
	if turn.Org == nil {
		return "", "has no organization in scope."
	}
	id, ok := turn.Org.AgentIDFor(seat)
	if !ok {
		return "", fmt.Sprintf("is not available to %s, which is a %s seat.",
			seat.Handle(), org.KindHuman)
	}
	return id.String(), ""
}

// clampInt bounds a model-supplied count into what a prompt can carry.
//
// The floor is 1 at every call site but stays a parameter: the ceiling is about
// prompt weight, the floor about a tool that returns nothing, and folding one
// in hides which a caller means.
func clampInt(v, lo, hi int) int { //nolint:unparam // see the doc comment
	return min(max(v, lo), hi)
}

// outcomeOverfetch widens a similarity search when an outcome filter is set,
// since the filter applies to what the search returned. Four, so a filter
// matching a quarter of a seat's turns still fills the answer, and one matching
// none costs a single wider search rather than a scan.
const outcomeOverfetch = 4

// errNoRecall is a registry built with no similarity search ([Deps.Recall]
// nil): never a company setting, since the engine always wires the prefetch's.
var errNoRecall = errors.New("no similarity search is wired into this registry")

// similarityFailure is the failed result of a search by meaning (tool's over
// the seat's own noun, turns or notes) that could not answer, saying what
// stopped it, since only one cause is worth asking again. No embeddings, no
// search wired, or a refused CONFIGURATION ([embeddings.ErrConfiguration],
// fixed only in providers.embeddings, named so a seat reports the right fix)
// never answer; a refused QUERY ([embeddings.ErrRefused], so
// [tools.RefusalInvalid]) needs a different one; a transient failure
// ([embeddings.ErrTransient]) or deadline may answer if asked again. Anything
// else is this node's own and goes through [nodeFailure], its error (a
// driver's message or a database path no reader can act on) in the node's log,
// never in the sentence. Every arm carries the error beneath its class and ends
// on fallback, the call that still answers without a search by meaning.
func similarityFailure(ctx context.Context, tool, noun, fallback string, err error) tools.Result {
	switch {
	case errors.Is(err, learning.ErrNoEmbeddings):
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("This company configures no "+
			"embeddings, so your %s cannot be searched by meaning. %s", noun, fallback))
	case errors.Is(err, errNoRecall):
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf(
			"Searching your %s by meaning is not available here. %s", noun, fallback))
	case errors.Is(err, embeddings.ErrConfiguration):
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("Searching your "+
			"%s by meaning is misconfigured on this deployment (%v): no query will "+
			"answer until an operator fixes providers.embeddings, so do not search by "+
			"meaning again until then. %s", noun, err, fallback))
	case errors.Is(err, embeddings.ErrRefused):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("The embedder refuses "+
			"this query (%v) and will refuse it again unchanged; a shorter or "+
			"differently worded one may answer. %s", err, fallback))
	case errors.Is(err, embeddings.ErrTransient), errors.Is(err, context.DeadlineExceeded):
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("Searching your "+
			"%s by meaning failed this time (%v); calling again may answer. %s",
			noun, err, fallback))
	}
	return nodeFailure(ctx, tool, err, "Could not search your "+noun+" by meaning", fallback)
}

// keepOutcome filters recalled turns by how they ended, preserving order.
// Case-insensitive, so a model that capitalised an outcome does not silently
// get an empty answer.
func keepOutcome(found []learning.Episode, outcome string, limit int) []learning.Episode {
	want := strings.ToLower(strings.TrimSpace(outcome))
	out := make([]learning.Episode, 0, min(len(found), limit))
	for _, ep := range found {
		if strings.ToLower(ep.ReviewOutcome) != want {
			continue
		}
		out = append(out, ep)
		if len(out) == limit {
			break
		}
	}
	return out
}
