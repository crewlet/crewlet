package learning

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// DiaryKind is how long an observation is meant to live.
type DiaryKind string

const (
	// DiaryLong is a durable observation with no expiry.
	DiaryLong DiaryKind = "diary_long"
	// DiaryShort is an observation with a deadline — something true for
	// this sprint, this incident, this quarter.
	DiaryShort DiaryKind = "diary_short"
)

// MaxContentChars bounds one written diary note, for EVERY writer.
//
// A note is re-read in later turns' prompts, so its cost is paid on every turn
// that recalls it.
// Two thousand characters is a long paragraph; past that the model is writing
// a document, which belongs in the knowledge base where colleagues can read it.
//
// Here rather than beside a writer: one store, one rule, stated where the
// store is. A writer holding the text can tighten it and retry, so the
// reflect_and_persist tool refuses a longer note.
const MaxContentChars = 2000

const (
	// ShortTTLDefaultDays is what a SHORT note gets when its writer proposes
	// no usable duration. A month outlives the operational context the tier
	// is for — a sprint, an incident, someone's leave — without pinning a
	// fact into the prompt for a quarter.
	ShortTTLDefaultDays = 30

	// ShortTTLMaxDays caps what a writer may propose. Beyond half a year a
	// fact is not "short-lived with a known expiry", it is a LONG note
	// mislabelled, and an uncapped proposal turns one misclassification
	// into a row that sits in the prompt effectively for ever.
	ShortTTLMaxDays = 180
)

// CoerceTTLDays clamps a proposed duration into the supported band of a SHORT
// note. A JSON number arrives as a float64 and a model that answers "45"
// arrives as a string; both are honoured, because refusing the string form
// would demote a SHORT note to the default month for a formatting choice.
// Anything else — null, a word, a negative — takes the default: the tier was
// chosen, only its duration was not.
func CoerceTTLDays(v any) int {
	var days int
	switch n := v.(type) {
	case float64:
		days = int(n)
	case int:
		days = n
	case json.Number:
		parsed, err := n.Int64()
		if err != nil {
			return ShortTTLDefaultDays
		}
		days = int(parsed)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return ShortTTLDefaultDays
		}
		days = parsed
	default:
		return ShortTTLDefaultDays
	}
	if days < 1 {
		return ShortTTLDefaultDays
	}
	return min(days, ShortTTLMaxDays)
}

// DiaryEntry is one private observation a seat made about its own work.
//
// PRIVATE is the operative word, and the reason the table is called a diary
// rather than a memory: it is the seat's own log, not knowledge other seats
// can query. Every read is scoped to one agent id, and there is no cross-agent
// surface at all.
type DiaryEntry struct {
	ID string

	// AgentID is the DERIVED uuid over (org name, handle) — see ADR-0013.
	AgentID string

	Kind    DiaryKind
	Content string

	// About is what the note is about, [AboutCompany] where its writer named
	// nothing, and EngineBuild the build that wrote it ([DiaryEntry.HeldBack]).
	About       About
	EngineBuild string

	// Person is who a preference note is about, and nobody on any other
	// note: it is shown only to a turn that person speaks in
	// ([DiaryEntry.ShownTo]).
	Person Subject

	// TTLUntil is when a short entry lapses, zero for a long one: minted at
	// the writer's earliest edge and passed at a reader's latest, so no node
	// shows a short note past its time ([fleettime.Lapse]).
	TTLUntil fleettime.Lapse

	Source   string
	TurnID   string
	Metadata map[string]any

	// RetrievalCount and LastRetrievedAt are how often the entry has been
	// recalled: what tells a memory that keeps proving useful from one
	// written once and never read.
	RetrievalCount  int
	LastRetrievedAt fleettime.Started

	// Embedding is the note's vector, and EmbeddingModel the model whose
	// space it is in — both set or neither, see [Episode.EmbeddingModel].
	Embedding      []float32
	EmbeddingModel string

	// CreatedAt is when the writer kept the note, at its latest edge. It
	// orders and dates notes and decides nothing: a note is ordered against
	// an access change by ToldThrough.
	CreatedAt fleettime.Started

	// ToldThrough is where on the access log the writing turn was told
	// through: its own told record, else what its dispatch read. Zero, which
	// orders nothing, where unknown.
	ToldThrough types.ToldPosition
}

// Expired reports whether a short entry has lapsed at fleet time c.
func (d DiaryEntry) Expired(c fleettime.Clock) bool {
	return !d.TTLUntil.IsZero() && d.TTLUntil.Passed(c)
}

// liveAt is the bound a live note's ttl_until is past at fleet time c: the
// edge [fleettime.Lapse.Passed] judges at, so a query keeps exactly the notes
// Expired would.
func liveAt(c fleettime.Clock) int64 { return store.EncodeTime(c.LapsesPassedBy()) }

// Diary is a seat's private observation log.
type Diary struct {
	db *store.DB

	// embed is what a note is embedded with as it is written, or nil for
	// a handle that only reads — see [WithEmbed].
	embed Embed
}

// DiaryOption configures a [Diary].
type DiaryOption func(*Diary)

// WithEmbed makes [Diary.Write] embed each note as it is written.
//
// A WRITER'S OPTION, and only a writer's: the turn-start prefetch, the memory
// screen and the retention sweep read the diary and embed nothing, and a
// handle built for them that embedded on Write would be a second writer
// nobody declared. The one writer, reflect_and_persist, is built with it.
func WithEmbed(embed Embed) DiaryOption {
	return func(d *Diary) { d.embed = embed }
}

// NewDiary wraps a database handle.
func NewDiary(db *store.DB, opts ...DiaryOption) *Diary {
	d := &Diary{db: db}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// Write records one observation.
//
// EMBEDDED IN THE INSERT, when the handle was built [WithEmbed] and the entry
// carries no vector: vector and model are written in the row's statement, so
// the memory changelog carries them and the next holder recalls by meaning. A
// vector not had inside [DiaryEmbedBudget] costs the vector, never the note;
// the holder's fill adds it later ([Diary.Unfilled]).
//
// THERE IS NO DUPLICATE GUARD HERE; a note is stored verbatim. The writer is
// the seat itself, whose turn-start prompt shows its recent notes, and a
// byte-exact guard here would catch only the copies that prompt already
// makes visible.
func (d *Diary) Write(ctx context.Context, e DiaryEntry) error {
	switch {
	case e.ID == "" || e.AgentID == "":
		return fmt.Errorf("learning: a diary entry needs an id and an agent")
	case e.Kind != DiaryLong && e.Kind != DiaryShort:
		// The column has a CHECK constraint, so an unknown kind would fail
		// at the driver with a message naming the constraint and not the
		// caller. Refusing here says which field and which values.
		return fmt.Errorf("learning: diary kind must be %q or %q, got %q",
			DiaryLong, DiaryShort, e.Kind)
	case e.Kind == DiaryShort && e.TTLUntil.IsZero():
		// A short entry with no deadline never expires, which makes it a
		// long entry wearing the wrong label — and one the expiry sweep
		// will never look at, because that scan is indexed on a non-NULL
		// ttl.
		return fmt.Errorf("learning: a %q entry needs a deadline", DiaryShort)
	case e.Kind == DiaryLong && !e.TTLUntil.IsZero():
		return fmt.Errorf("learning: a %q entry must not carry a deadline", DiaryLong)
	case e.About != "" && !e.About.Valid():
		return fmt.Errorf("learning: a diary entry is about %s, not %q", words.Or(Abouts), e.About)
	case e.About == AboutPreference && !e.Person.Valid():
		// No read would ever show it ([DiaryEntry.ShownTo]): refused here, so
		// the writer learns it rather than keeping a note nobody reads.
		return fmt.Errorf("learning: a %q diary entry needs the person it is about", AboutPreference)
	case e.About != AboutPreference && e.Person != (Subject{}):
		return fmt.Errorf("learning: only a %q diary entry names a person, not a %q one",
			AboutPreference, cmp.Or(e.About, AboutCompany))
	}
	if e.About == "" {
		e.About = AboutCompany
	}
	if e.EngineBuild == "" {
		e.EngineBuild = version.String()
	}

	if len(e.Embedding) == 0 {
		vector := d.embedNote(ctx, e)
		e.Embedding, e.EmbeddingModel = vector.Values, vector.Model
	}

	// Same policy as an episode's embedding, and for the same reason — see
	// Episodes.encodeEmbedding. A wrong width fails the write; a non-finite
	// component, a vector of zeros, or a vector naming no model, costs the
	// vector and not the observation.
	blob, model, err := encodeVectorColumns(d.db, e.Embedding, e.EmbeddingModel,
		"diary_embedding_discarded")
	if err != nil {
		return fmt.Errorf("learning: diary entry %s: %w", e.ID, err)
	}
	if _, err := d.db.SQL().ExecContext(ctx, `
		INSERT INTO agent_diary (id, agent_id, kind, content, ttl_until, source,
			turn_id, metadata, retrieval_count, last_retrieved_at, embedding,
			embedding_model, created_at, provenance, engine_build, told_stream,
			told_through, told_keyed_to, person_handle, person_external_id,
			person_platform, person_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`,
		e.ID, e.AgentID, string(e.Kind), e.Content, store.NullTime(e.TTLUntil.Shown()),
		e.Source, e.TurnID, jsonObject(e.Metadata), blob, model,
		store.EncodeTime(e.CreatedAt.Shown()), string(e.About), e.EngineBuild,
		e.ToldThrough.Stream, e.ToldThrough.Packed, encodeKeyedTo(e.ToldThrough.KeyedTo),
		e.Person.Handle, e.Person.ExternalID, e.Person.Platform, e.Person.Name,
	); err != nil {
		return fmt.Errorf("learning: write diary entry %s: %w", e.ID, err)
	}
	return nil
}

const diaryColumns = `id, agent_id, kind, content, ttl_until, source, turn_id,
	metadata, retrieval_count, last_retrieved_at, embedding, embedding_model,
	created_at, provenance, engine_build, told_stream, told_through, told_keyed_to,
	person_handle, person_external_id, person_platform, person_name`

// encodeKeyedTo is a told stream's identity as its column holds it: 0 for
// none, which no stream's is.
func encodeKeyedTo(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return store.EncodeTime(t)
}

// scanDiary reads one note, its stamps rebuilt from their own columns.
//
//fleettime:decode
func scanDiary(rows interface{ Scan(...any) error }) (DiaryEntry, error) {
	var (
		e                  DiaryEntry
		kind, metadata     string
		about              string
		created, keyedTo   int64
		ttl, lastRetrieved sql.NullInt64
		embedding          []byte
		embeddingModel     sql.NullString
	)
	if err := rows.Scan(&e.ID, &e.AgentID, &kind, &e.Content, &ttl, &e.Source,
		&e.TurnID, &metadata, &e.RetrievalCount, &lastRetrieved, &embedding,
		&embeddingModel, &created, &about, &e.EngineBuild,
		&e.ToldThrough.Stream, &e.ToldThrough.Packed, &keyedTo,
		&e.Person.Handle, &e.Person.ExternalID, &e.Person.Platform, &e.Person.Name,
	); err != nil {
		return DiaryEntry{}, err
	}
	e.Kind, e.About = DiaryKind(kind), About(about)
	if ttl.Valid {
		e.TTLUntil = fleettime.StoredLapse(store.DecodeTime(ttl.Int64))
	}
	if lastRetrieved.Valid {
		e.LastRetrievedAt = fleettime.StoredStarted(store.DecodeTime(lastRetrieved.Int64))
	}
	e.CreatedAt = fleettime.StoredStarted(store.DecodeTime(created))
	if keyedTo != 0 {
		e.ToldThrough.KeyedTo = store.DecodeTime(keyedTo)
	}
	if err := json.Unmarshal([]byte(metadata), &e.Metadata); err != nil {
		// The observation itself is what the seat needs; its metadata is
		// provenance. Losing the second must not cost the first.
		log.Warn("diary_metadata_undecodable", "entry", e.ID, "error", err)
	}
	if len(embedding) > 0 {
		if vec, err := store.DecodeVector(embedding); err == nil {
			e.Embedding = vec
			e.EmbeddingModel = store.Text(embeddingModel)
		} else {
			log.Warn("diary_embedding_undecodable", "entry", e.ID, "error", err)
		}
	}
	return e, nil
}

// defaultDiaryListing is how many entries [Diary.Recent] returns for a caller
// that names no limit.
//
// A FLOOR, NOT A POLICY. Every production caller passes an explicit limit —
// the turn-start prefetch its own recency budget, the dashboard its page size,
// the memory tool a clamped tool argument — so this answers only a caller that
// asked for nothing, and it answers with a screenful rather than a page: the
// value of an unbounded default here is a seat's entire diary rendered into a
// prompt, which is the failure the limit exists for.
const defaultDiaryListing = 10

// Recent returns a seat's most recent LIVE entries, newest first, every one of
// them: the operator's read of a diary, never a seat's, which
// [Diary.RecentHeldTo] is.
//
// Live means unexpired. An expired short entry is filtered on READ as well as
// swept in the background, because the sweep runs on a timer and a memory that
// has just passed its deadline is exactly as wrong as one that passed it a
// week ago.
func (d *Diary) Recent(ctx context.Context, agentID string, fleet fleettime.Clock, limit int) ([]DiaryEntry, error) {
	return d.recent(ctx, agentID, "1", nil, fleet, limit)
}

// RecentHeldTo is [Diary.Recent] as a seat reads it at c: leaving out every note
// c holds back and every preference note about none of c's senders, in the
// query, so neither takes the place of a note the seat may read.
func (d *Diary) RecentHeldTo(ctx context.Context, agentID string, c Currency, fleet fleettime.Clock,
	limit int) ([]DiaryEntry, error) {

	where, args := seatWhere(c)
	return d.recent(ctx, agentID, where, args, fleet, limit)
}

// recent is a seat's newest live notes that also satisfy where.
func (d *Diary) recent(ctx context.Context, agentID, where string, whereArgs []any,
	fleet fleettime.Clock, limit int) ([]DiaryEntry, error) {

	if limit <= 0 {
		limit = defaultDiaryListing
	}
	args := append([]any{agentID, liveAt(fleet)}, whereArgs...)
	rows, err := d.db.SQL().QueryContext(ctx,
		`SELECT `+diaryColumns+` FROM agent_diary
		 WHERE agent_id = ? AND (ttl_until IS NULL OR ttl_until > ?) AND `+where+`
		 ORDER BY created_at DESC, id DESC LIMIT ?`,
		append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("learning: recent diary for %s: %w", agentID, err)
	}
	return collectDiary(rows)
}

// seatWhere is what a seat's read at c keeps: a note c neither holds back nor
// keeps from c's senders, with its arguments.
func seatWhere(c Currency) (string, []any) {
	held, heldArgs := heldWhere(c)
	shown, shownArgs := shownWhere(c.Senders)
	return `NOT ` + held + ` AND ` + shown, append(heldArgs, shownArgs...)
}

// CountHeldTo is how many live notes a seat may read at c: the set
// [Diary.RecentHeldTo] pages through, under the same predicates, so a turn can
// say how many it was not shown.
func (d *Diary) CountHeldTo(ctx context.Context, agentID string, c Currency, fleet fleettime.Clock) (int, error) {
	where, whereArgs := seatWhere(c)
	var n int
	if err := d.db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_diary
		 WHERE agent_id = ? AND (ttl_until IS NULL OR ttl_until > ?) AND `+where,
		append([]any{agentID, liveAt(fleet)}, whereArgs...)...).Scan(&n); err != nil {
		return 0, fmt.Errorf("learning: count %s's notes: %w", agentID, err)
	}
	return n, nil
}

// Hold marks the seat's notes live at fleet time c holds back that no read
// marked before, from now, and answers how many it holds: what a turn says it
// held back. now is this node's own clock: held_since is never carried
// (node/0064).
func (d *Diary) Hold(ctx context.Context, agentID string, c Currency, fleet fleettime.Clock,
	now time.Time, //fleettime:local held_since is this node's own bookkeeping, never carried
) (int, error) {
	held, heldArgs := heldWhere(c)
	live := `agent_id = ? AND (ttl_until IS NULL OR ttl_until > ?) AND ` + held
	args := append([]any{agentID, liveAt(fleet)}, heldArgs...)
	if _, err := d.db.SQL().ExecContext(ctx,
		`UPDATE agent_diary SET held_since = ? WHERE held_since IS NULL AND `+live,
		append([]any{store.EncodeTime(now)}, args...)...); err != nil {
		return 0, fmt.Errorf("learning: mark %s's held notes: %w", agentID, err)
	}
	var n int
	if err := d.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_diary WHERE `+live,
		args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("learning: count %s's held notes: %w", agentID, err)
	}
	return n, nil
}

// RetireHeld deletes every note held back for longer than [HeldNoteLife] at
// now, reporting how many went.
func (d *Diary) RetireHeld(ctx context.Context,
	now time.Time, //fleettime:local held_since is this node's own bookkeeping, never carried
) (int64, error) {
	res, err := d.db.SQL().ExecContext(ctx,
		`DELETE FROM agent_diary WHERE held_since IS NOT NULL AND held_since <= ?`,
		store.EncodeTime(now.Add(-HeldNoteLife)))
	if err != nil {
		return 0, fmt.Errorf("learning: retire held notes: %w", err)
	}
	return res.RowsAffected()
}

// Count is how many LIVE entries a seat's diary holds — the set [Diary.Recent]
// pages through, under the same liveness predicate, so a page and its total
// describe one set.
//
// COUNTED, never measured off a page: a screen that drew the length of the
// fifty entries it was sent reported fifty for every seat that had written
// more, which is exactly the seat whose memory a reader is trying to size.
func (d *Diary) Count(ctx context.Context, agentID string, fleet fleettime.Clock) (int, error) {
	var n int
	err := d.db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_diary
		 WHERE agent_id = ? AND (ttl_until IS NULL OR ttl_until > ?)`,
		agentID, liveAt(fleet)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("learning: count diary for %s: %w", agentID, err)
	}
	return n, nil
}

// Recall returns a seat's most similar live entries.
//
// Same shape as episode recall and for the same reasons — a scan the database
// ranks, a relevance floor, a total order, a Go re-score over the rows that
// survive — but scoped to one agent id, which is what makes the diary private.
// See [Episodes.Recall] for why each of those is the way it is; it adds the
// liveness predicate and a seat's read at q.Held ([Diary.RecentHeldTo]).
//
// Live means unexpired, applied here as well as by the background sweep,
// because the sweep runs on a timer and a memory that has just passed its
// deadline is exactly as wrong as one that passed it a week ago.
func (d *Diary) Recall(ctx context.Context, agentID string, q RecallQuery, fleet fleettime.Clock) ([]DiaryHit, error) {
	if agentID == "" {
		return nil, fmt.Errorf("learning: diary recall needs an agent")
	}
	if len(q.Embedding) == 0 || q.Model == "" {
		return nil, ErrNoEmbedding
	}
	limit, floor := q.Limit, q.MinSimilarity
	if limit <= 0 {
		limit = defaultRecallLimit
	}
	if floor == 0 {
		floor = defaultMinSimilarity
	}
	probe, width, err := vectorProbe(d.db, q.Embedding)
	if err != nil {
		return nil, fmt.Errorf("learning: diary recall for %s: %w", agentID, err)
	}
	where, whereArgs := seatWhere(q.Held)
	rows, err := d.db.SQL().QueryContext(ctx,
		`SELECT `+diaryColumns+` FROM agent_diary WHERE id IN (
		    SELECT id FROM (
		        SELECT id, created_at,
		               vector_distance_cos(embedding, ?) AS distance
		        FROM agent_diary
		        WHERE agent_id = ?
		          AND embedding IS NOT NULL
		          AND embedding_model = ?
		          AND length(embedding) = ?
		          AND (ttl_until IS NULL OR ttl_until > ?)
		          AND `+where+`
		    )
		    WHERE distance <= ?
		    ORDER BY distance ASC, created_at DESC, id DESC
		    LIMIT ?
		 )`,
		append(append([]any{probe, agentID, q.Model, width, liveAt(fleet)}, whereArgs...),
			1-floor, limit)...)
	if err != nil {
		return nil, fmt.Errorf("learning: diary recall for %s: %w", agentID, err)
	}
	entries, err := collectDiary(rows)
	if err != nil {
		return nil, err
	}
	var hits []DiaryHit
	for _, e := range entries {
		sim, ok := cosine(q.Embedding, e.Embedding)
		if !ok || sim < floor {
			continue
		}
		hits = append(hits, DiaryHit{Entry: e, Similarity: sim})
	}
	rankDiary(hits)
	return hits, nil
}

// DiaryHit is one recalled observation with its similarity.
type DiaryHit struct {
	Entry      DiaryEntry
	Similarity float64
}

// rankDiary orders hits most-similar first, then newest, then by id — the
// same total order episode recall uses, for the same reason. Newest is by
// each writer's clock: two notes within the fleet's skew may swap, and
// nothing is decided on the order.
func rankDiary(hits []DiaryHit) {
	slices.SortFunc(hits, func(a, b DiaryHit) int {
		return cmp.Or(
			cmp.Compare(b.Similarity, a.Similarity),
			b.Entry.CreatedAt.Shown().Compare(a.Entry.CreatedAt.Shown()),
			cmp.Compare(b.Entry.ID, a.Entry.ID),
		)
	})
}

// MarkRetrieved records that entries were recalled, at the recall's
// [fleettime.Clock.Started], since memsync carries the column to the node that
// next trims the seat's notes by it.
//
// Best effort and not part of Recall's return path: a seat that recalled a
// memory had the benefit whether or not the counter moved. ONE STATEMENT over
// the whole set, so one failure abandons no id after it.
func (d *Diary) MarkRetrieved(ctx context.Context, ids []string, at fleettime.Started) {
	if len(ids) == 0 {
		return
	}
	// DEDUPED, because the count is "how many times this entry was
	// selected", and one filter pass selecting an id twice is one use.
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return
	}
	args := make([]any, 0, len(unique)+1)
	args = append(args, store.EncodeTime(at.Shown()))
	for _, id := range unique {
		args = append(args, id)
	}
	query := `UPDATE agent_diary SET retrieval_count = retrieval_count + 1,
		 last_retrieved_at = ? WHERE id IN (?` +
		strings.Repeat(",?", len(unique)-1) + `)`
	if _, err := d.db.SQL().ExecContext(ctx, query, args...); err != nil {
		log.WarnContext(ctx, "diary_retrieval_not_recorded",
			"entries", len(unique), "error", err)
	}
}

// DiaryLongCap is how many durable entries one seat keeps.
//
// A CAP RATHER THAN A HORIZON: a diary_long row is a fact the agent marked
// durable ("the release train is Thursdays"), which does not stop being true
// after a quarter, so expiring by age would delete what the kind protects.
//
// But not unbounded: recall scans every embedded row a seat owns, once per
// turn, at 7.5 µs a row (the measurement the episode threshold is set from,
// re-measured at the pin). Five hundred is that threshold's budget, about
// 3.9 ms at the start of every turn, and already far past what a person would
// hold. The bound is on WORTH, not age: see [Diary.TrimLong].
const DiaryLongCap = 500

// TrimLong drops a seat's least-useful durable entries once it holds more
// than cap of them, and reports how many went.
//
// EVICTED BY USE, NOT BY AGE. The order is retrieval count, then how recently
// it was retrieved, then age — so what goes is what has never once been
// recalled and has been sitting there longest, and a fact the seat reaches
// for every week survives being old. An entry that has never been retrieved
// is not necessarily worthless, but among five hundred it is the best
// available guess at which one is.
//
// One statement per agent partition via a window function, so a fleet of
// seats is trimmed without a query per seat.
func (d *Diary) TrimLong(ctx context.Context, cap int) (int64, error) {
	if cap <= 0 {
		cap = DiaryLongCap
	}
	// COUNTED SEPARATELY, then deleted. RowsAffected is not usable on this
	// statement: measured against the pinned driver, a delete whose
	// subquery visits 12 rows and removes 6 reports 30. The count is what
	// the sweep logs and what an operator reads, so it has to be the real
	// number rather than whatever the driver totalled.
	var over int64
	if err := d.db.SQL().QueryRowContext(ctx, trimLongCountSQL, cap).Scan(&over); err != nil {
		return 0, fmt.Errorf("learning: count trimmable diary entries: %w", err)
	}
	if over == 0 {
		return 0, nil
	}
	if _, err := d.db.SQL().ExecContext(ctx, trimLongDeleteSQL, cap); err != nil {
		return 0, fmt.Errorf("learning: trim diary: %w", err)
	}
	return over, nil
}

// rankedLongEntries ranks each seat's durable entries by worth, best first.
// Shared by the count and the delete so the two can never disagree about
// which rows are over the cap.
const rankedLongEntries = `
	SELECT id, ROW_NUMBER() OVER (
		PARTITION BY agent_id
		ORDER BY retrieval_count DESC, last_retrieved_at DESC, created_at DESC
	) AS rank
	FROM agent_diary WHERE kind = 'diary_long'`

const trimLongCountSQL = `SELECT count(*) FROM (` + rankedLongEntries + `) WHERE rank > ?`

const trimLongDeleteSQL = `DELETE FROM agent_diary WHERE id IN (
	SELECT id FROM (` + rankedLongEntries + `) WHERE rank > ?)`

// Expire deletes short entries that have lapsed at fleet time c.
func (d *Diary) Expire(ctx context.Context, fleet fleettime.Clock) (int64, error) {
	res, err := d.db.SQL().ExecContext(ctx,
		`DELETE FROM agent_diary WHERE ttl_until IS NOT NULL AND ttl_until <= ?`,
		liveAt(fleet))
	if err != nil {
		return 0, fmt.Errorf("learning: expire diary: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("learning: expire diary: %w", err)
	}
	return n, nil
}

func collectDiary(rows *sql.Rows) ([]DiaryEntry, error) {
	defer rows.Close()
	var out []DiaryEntry
	for rows.Next() {
		e, err := scanDiary(rows)
		if err != nil {
			return nil, fmt.Errorf("learning: scan diary entry: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("learning: read diary: %w", err)
	}
	return out, nil
}

// jsonObject renders a map as a JSON object, never as null.
//
// Same reason as jsonList: the column is NOT NULL with a '{}' default, and a
// nil map marshals to "null", which then fails every JSON query against it.
func jsonObject(v map[string]any) string {
	if len(v) == 0 {
		return "{}"
	}
	blob, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(blob)
}
