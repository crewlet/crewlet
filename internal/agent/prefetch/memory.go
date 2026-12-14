package prefetch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// Personal memory, ranked in code with no model: the seat's notes most similar
// to what the turn was asked, then its newest ones. Similarity finds what the
// task is about, recency the standing rules that match no task. The block
// shows the first [memoryShown] and says how many more the seat may read, so a
// note past the cut is one refresh_memory call away rather than lost. A
// preference note is shown only on a turn its person speaks in, in the store's
// query and again here ([learning.DiaryEntry.ShownTo]).

const (
	// memoryVectorLimit and memoryRecencyLimit are the two halves of the
	// candidate pool, UNIONED, and their sum bounds it. Fifty each leaves
	// the ranking a pool far past what it shows, so the similarity half
	// fills the block on a turn that asks about something the seat knows.
	memoryVectorLimit  = 50
	memoryRecencyLimit = 50

	// memoryShown caps what the block shows. Eight memories is already a
	// paragraph of standing instructions in front of the task; the rest are
	// counted and left to refresh_memory.
	memoryShown = 8

	// memoryMarkBudget bounds the detached write that records which notes a
	// similarity search surfaced.
	//
	// ONE indexed UPDATE over at most memoryShown ids against a local file,
	// so the work is sub-millisecond and this is a guard against a wedged
	// store rather than a real allowance. It has to be finite because the
	// write deliberately outlives the turn's context: an unbounded detached
	// write on a store that never answers would park a goroutine per turn
	// for the life of the process.
	memoryMarkBudget = 5 * time.Second
)

// personalMemory renders the block: the ranked notes, how many more there are,
// and how many an upgrade or an access change held back.
func (f *Fetcher) personalMemory(ctx context.Context, r Request, vector turnVector) string {
	if f.src.Diary == nil || r.AgentID == "" || strings.TrimSpace(r.Task) == "" {
		return ""
	}
	held := f.heldBack(ctx, r)
	pool, similar := f.memoryCandidates(ctx, r, vector)
	shown := pool[:min(len(pool), memoryShown)]
	if len(shown) == 0 {
		return heldBackLine(held)
	}
	// A USE IS A SIMILARITY HIT SHOWN: the trim evicts by retrieval count,
	// and counting the recency fill would move the newest notes' counters
	// every turn whatever they are about.
	ids := make([]string, 0, min(similar, len(shown)))
	bullets := make([]string, 0, len(shown))
	for i, entry := range shown {
		if i < similar {
			ids = append(ids, entry.ID)
		}
		bullets = append(bullets, renderMemory(r.Boundary, entry, r.Told))
	}
	f.markRetrieved(ctx, ids)
	return joinLines(joinBullets(bullets), f.moreLine(ctx, r, len(shown)), heldBackLine(held))
}

// moreLine says how many of the notes r may read the block did not show, and
// where they are read; "" for none, or a store that cannot count them.
func (f *Fetcher) moreLine(ctx context.Context, r Request, shown int) string {
	total, err := f.src.Diary.CountHeldTo(ctx, r.AgentID, f.currency(r), f.src.Fleet)
	if err != nil {
		log.WarnContext(ctx, "memory_uncounted", "agent_id", r.AgentID, "error", err.Error())
		return ""
	}
	more := total - shown
	if more <= 0 {
		return ""
	}
	notes := "notes"
	if more == 1 {
		notes = "note"
	}
	return fmt.Sprintf("(%d more %s not shown here. %s reads them: with `context_hint` "+
		"by meaning, without it newest first.)", more, notes, toolname.RefreshMemory)
}

// heldBackLine says how many notes a turn was not offered because an upgrade
// or an access change may have made them false; "" for none.
func heldBackLine(held int) string {
	if held == 0 {
		return ""
	}
	notes := "notes"
	if held == 1 {
		notes = "note"
	}
	return fmt.Sprintf("(%d %s about the platform or your access held back: written before the "+
		"engine was upgraded or your access last changed. Where one is still true, keep it again "+
		"with %s.)", held, notes, toolname.ReflectAndPersist)
}

// joinLines is the non-empty parts, one per line.
func joinLines(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "\n")
}

// memoryCandidates is the ranked pool, and how many of its head are similarity
// hits.
//
// SIMILARITY HITS FIRST, by score, then the newest notes, each note once. The
// similarity half ranks against the turn's ONE vector, the embedding of what it
// was asked, shared with episode recall; a turn with no vector (a thin trigger,
// no embedder) has the recency half alone. Every note passes
// [learning.DiaryEntry.ShownTo] here as well as in the store's query: a row
// carried in from a peer is held to the rule whoever wrote it.
func (f *Fetcher) memoryCandidates(ctx context.Context, r Request, vector turnVector) ([]learning.DiaryEntry, int) {
	if f.src.Fleet.IsZero() {
		log.WarnContext(ctx, "memory_unread", "agent_id", r.AgentID,
			"detail", "the prefetch has no fleet clock (Sources.Fleet) to judge a short note's lapse at")
		return nil, 0
	}
	fleet := f.src.Fleet
	var (
		out  []learning.DiaryEntry
		seen = map[string]bool{}
	)
	add := func(entry learning.DiaryEntry) {
		if entry.ID == "" || seen[entry.ID] || entry.Expired(fleet) || !entry.ShownTo(r.Senders) {
			return
		}
		seen[entry.ID] = true
		out = append(out, entry)
	}

	if v, ok := vector(); ok {
		// HELD BACK IN THE READ: a note an upgrade or an access change may
		// have made false is never offered, nor takes a current note's place.
		hits, err := f.src.Diary.Recall(ctx, r.AgentID, learning.RecallQuery{
			Handle: r.AgentID, Embedding: v.Values, Model: v.Model,
			Limit: memoryVectorLimit, Held: f.currency(r),
		}, fleet)
		if err != nil {
			log.WarnContext(ctx, "memory_recall_failed", "agent_id", r.AgentID, "error", err.Error())
		}
		for _, hit := range hits {
			add(hit.Entry)
		}
	}
	similar := len(out)
	for _, entry := range f.recentMemories(ctx, r) {
		add(entry)
	}
	return out, similar
}

// currency is what r's notes are held to, and who they may be shown to.
func (f *Fetcher) currency(r Request) learning.Currency {
	return learning.Currency{Build: f.src.Build, AccessChanged: r.AccessChanged, Senders: r.Senders}
}

// heldBack marks the notes r holds back and counts them, 0 where the store
// cannot say: the line it renders is the seat's only word of them.
func (f *Fetcher) heldBack(ctx context.Context, r Request) int {
	if f.src.Fleet.IsZero() {
		return 0
	}
	n, err := f.src.Diary.Hold(ctx, r.AgentID, f.currency(r), f.src.Fleet, f.now())
	if err != nil {
		log.WarnContext(ctx, "memory_held_uncounted", "agent_id", r.AgentID, "error", err.Error())
	}
	return n
}

// recentMemories is the recency half of the pool: the seat's newest live
// notes, a database read with no embedding and no model call.
func (f *Fetcher) recentMemories(ctx context.Context, r Request) []learning.DiaryEntry {
	recent, err := f.src.Diary.RecentHeldTo(ctx, r.AgentID, f.currency(r), f.src.Fleet, memoryRecencyLimit)
	if err != nil {
		log.WarnContext(ctx, "memory_recent_failed", "agent_id", r.AgentID, "error", err.Error())
	}
	return recent
}

// markRetrieved records that a similarity search surfaced these entries to the
// seat: the turn-start block's hits it showed, and refresh_memory's search.
//
// Only those: counting the pool, or the recency fill, would move counters on
// what nobody looked for, making the trim's ordering meaningless. That trim
// orders by retrieval count, then last retrieval, then age; with no use marked
// it would evict the oldest facts, not the least worthy.
//
// Detached and bounded: the turn's context is often cancelled as the phase
// ends, and inheriting that would drop the count on the longest turns.
func (f *Fetcher) markRetrieved(ctx context.Context, ids []string) {
	if f.src.Diary == nil || len(ids) == 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), memoryMarkBudget)
	defer cancel()
	f.src.Diary.MarkRetrieved(writeCtx, ids, f.src.Fleet.Started())
}

// renderMemory renders one selected memory as a bullet, neutralised under b,
// the turn's token (ADR-0040): a memory is what a post-turn model concluded
// from other people's words, or what the seat noted mid-turn, and it is
// shown beside the turn's fences, which nothing in it may open or close.
//
// A note older than an access change it names is marked as such
// ([WrittenBefore]): the seat reads it beside "Your access", which wins.
func renderMemory(b provenance.Boundary, entry learning.DiaryEntry, told []ToldChange) string {
	content := provenance.Neutralise(b, collapse(entry.Content))
	if content == "" {
		return ""
	}
	content += WrittenBefore(entry, told)
	if entry.Kind == learning.DiaryShort && !entry.TTLUntil.IsZero() {
		// The EXPIRY, rendered. A short memory read as permanent is
		// worse than not having it: an agent that keeps honouring last
		// quarter's freeze window is confidently wrong.
		return "- " + content + " _(short-lived; expires " +
			entry.TTLUntil.Shown().Format(time.DateOnly) + ")_"
	}
	return "- " + content
}

// embed turns text into a vector, or says why it cannot — and the two reasons
// are different answers: an error wrapping [learning.ErrNoEmbeddings] is a
// company with none (a nil seam, or the engine's current epoch configuring
// none), which is how that company is set up and is not logged; any other is
// an embedder that was asked and did not give a usable vector, which is.
func (f *Fetcher) embed(ctx context.Context, text string) (learning.Vector, error) {
	if f.src.Embed == nil {
		return learning.Vector{}, learning.ErrNoEmbeddings
	}
	vector, err := f.src.Embed(ctx, text)
	switch {
	case errors.Is(err, learning.ErrNoEmbeddings):
		return learning.Vector{}, err
	case err == nil && (len(vector.Values) == 0 || vector.Model == ""):
		// A vector with no model is one no recall can compare: it names no
		// space, and every stored vector is filtered on its space.
		err = errors.New("prefetch: the embedder answered without a vector or the model it came from")
	}
	if err != nil {
		log.WarnContext(ctx, "prefetch_embedding_failed", "error", err.Error())
		return learning.Vector{}, err
	}
	return vector, nil
}

// collapse folds a memory's internal newlines so one entry stays one bullet.
func collapse(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}
