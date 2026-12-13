package assistantdomain

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// Reader answers questions about a person's conversations from this node's own
// applied rows, opening every sealed value on this node's keyring.
//
// Every method takes the owner and answers [ErrNotFound] for anything not
// theirs (package doc, "A conversation belongs to its owner"), except
// [Reader.AuditTranscript], which opens another's conversation only for a
// compliance read already recorded beside it ([Writer.RecordAuditRead]).
//
// Every read goes through [statelog.Reader], so the refusal ladder holds and an
// undecodable record is reported, not answered around. Reads are served at
// `stale`: every write here waits for this node's applier, and a person reads
// through the node their own writes waited on.
type Reader struct {
	db      store.ReplicatedReader
	log     *statelog.Reader
	sealer  *Sealer
	logger  *slog.Logger
	metrics Metrics
}

// Metrics is what the reader counts into: the cards it reads back as a
// notice ([UnshownCardNotice]).
type Metrics interface {
	Add(name string, n uint64, attrs metrics.Attrs)
}

// ReaderOptions configure a reader.
type ReaderOptions struct {
	DB store.ReplicatedReader

	// Log is this domain's read authority. REQUIRED: without it every read
	// level is a label rather than a guarantee.
	Log *statelog.Reader

	// Sealer opens every stored value. REQUIRED.
	Sealer *Sealer

	// Logger says which stored card was read back as a notice, and why.
	// Nil is the assistant's own component logger.
	Logger *slog.Logger

	// Metrics counts the cards read back as a notice. Nil counts nothing.
	Metrics Metrics
}

// NewReader builds the assistant read side.
func NewReader(opts ReaderOptions) (*Reader, error) {
	switch {
	case opts.DB.IsZero():
		return nil, errors.New("assistantdomain: a reader needs the replicated estate")
	case opts.Log == nil:
		return nil, errors.New("assistantdomain: a reader needs its domain's read " +
			"authority: without it every read level is a label rather than a guarantee")
	case opts.Sealer == nil:
		return nil, errors.New("assistantdomain: a reader needs the keyring every " +
			"stored value is sealed under")
	}
	logger := opts.Logger
	if logger == nil {
		logger = logging.Get("assistant")
	}
	return &Reader{db: opts.DB, log: opts.Log, sealer: opts.Sealer, logger: logger,
		metrics: opts.Metrics}, nil
}

// readLevel is the level every read here is served at.
var readLevel = statelog.Freshness{Level: statelog.ReadStale}

// read runs fn in one transaction of the read authority, over scope.
func (r *Reader) read(ctx context.Context, scope statelog.ScopeSet, set bool,
	fn func(*sql.Tx) error) error {

	_, err := r.log.Read(ctx, readLevel.Query(scope, set), fn)
	return err
}

// readChild runs fn in one transaction of the read authority, over the scope
// of the conversation the row of id in table belongs to, resolved inside the
// transaction since only the row names it. A row this node does not hold reads
// over the whole domain: a create it could not decode is exactly such a row.
func (r *Reader) readChild(ctx context.Context, table string, id uuid.UUID,
	fn func(*sql.Tx) error) error {

	resolve := func(ctx context.Context, tx *sql.Tx) (statelog.ScopeSet, error) {
		var conversation string
		err := tx.QueryRowContext(ctx,
			`SELECT conversation_id FROM `+table+` WHERE `+childKey[table]+` = ?`,
			id.String()).Scan(&conversation)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return DomainScope(), nil
		case err != nil:
			return statelog.ScopeSet{}, err
		}
		return ConversationScope(conversation), nil
	}
	q := readLevel.Query(statelog.ScopeSet{}, false)
	q.Resolve = resolve
	_, err := r.log.Read(ctx, q, fn)
	return err
}

// childKey is the key column of each table a point read resolves through.
var childKey = map[string]string{
	"assistant_turns": "id", "assistant_cards": "id", "assistant_proposals": "id",
	"assistant_parked": "turn_id",
}

// Conversation is one conversation as its owner reads it.
type Conversation struct {
	ID    uuid.UUID
	Owner uuid.UUID
	Title string
	// TitleSetBy is who wrote Title, empty before it has one.
	TitleSetBy     wire.TitleSource
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastActivityAt time.Time

	// Turns is how many turns it has had, and OpenTurn the one running or
	// parked, uuid.Nil for none.
	Turns    int
	OpenTurn uuid.UUID

	// LastTurnState is the newest turn's state, empty before the first.
	LastTurnState wire.TurnState
	// LastTurnBrowsing is whether the newest turn is a plan step's browser
	// run under way (ADR-0186) with no change of its own waiting on the
	// person: parked on a browser call or running, which a listing says as
	// one state rather than as the approval wait its parks are recorded as.
	LastTurnBrowsing bool
	// LastTurnNeedsInput is whether that browser run's newest call waits on
	// the person: a page handed to them, or the desktop app asking them to
	// allow a site.
	LastTurnNeedsInput bool
}

// Summary is the conversation as a listing shows it.
func (c Conversation) Summary() wire.ConversationSummary {
	s := wire.ConversationSummary{ID: c.ID, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		LastActivityAt: c.LastActivityAt}
	if c.Title != "" {
		title, by := c.Title, c.TitleSetBy
		if !by.Valid() {
			by = wire.TitleByModel
		}
		s.Title, s.TitleSetBy = &title, &by
	}
	if c.LastTurnState != "" {
		state := c.LastTurnState
		s.LastTurnState = &state
	}
	s.LastTurnBrowsing, s.LastTurnNeedsInput = c.LastTurnBrowsing, c.LastTurnNeedsInput
	if c.OpenTurn != uuid.Nil {
		open := c.OpenTurn
		s.OpenTurnID = &open
	}
	return s
}

// Turn is one turn.
type Turn struct {
	ID           uuid.UUID
	Conversation uuid.UUID
	Owner        uuid.UUID
	Seq          int
	State        wire.TurnState
	Node         string
	// Incarnation is the process on Node running the turn
	// ([NewTurn.Incarnation]), empty on a row an older build wrote.
	Incarnation string
	StartedAt   time.Time
	// EndedAt is zero for a turn still running or parked.
	EndedAt       time.Time
	PromptVersion string
	Model         string
	ProviderKey   string
	Steps         int
	InputTokens   int64
	OutputTokens  int64
	CacheRead     int64
	ErrorCode     string
	TraceID       string
	Page          *wire.PageChip
	// Browser is the plan step the turn worked in the person's desktop
	// browser, nil for any other turn.
	Browser *wire.TurnBrowser
	// Asked is the plan step the turn's question asked about in the engine's
	// words, nil for a question the person wrote.
	Asked *wire.TurnAsked
}

// Message is one message, opened.
type Message struct {
	ID        uuid.UUID
	Turn      uuid.UUID
	Role      wire.MessageRole
	Text      string
	CreatedAt time.Time
	Page      *wire.PageChip
	// Apps are the apps a reader must hold to be shown the message rather
	// than a notice.
	Apps []string
	// Attachments are the files a user message was sent with.
	Attachments []wire.FileRef
	// Outside is the source of the text from outside the company an answer
	// was written after ([NewMessage.Outside]), empty for none.
	Outside provenance.Source
}

// Wire is the message as a transcript carries it.
func (m Message) Wire() wire.Message {
	return wire.Message{ID: m.ID, TurnID: m.Turn, Role: m.Role, Text: m.Text,
		CreatedAt: m.CreatedAt, Page: m.Page, Attachments: m.Attachments}
}

// Card is one card, opened, with the apps a reader must hold for it to be
// shown and exported rather than replaced by a notice.
type Card struct {
	ID           uuid.UUID
	Conversation uuid.UUID
	Turn         uuid.UUID
	Message      uuid.UUID
	Type         wire.CardKind
	Apps         []string
	Card         wire.Card
}

// Event is the card as a transcript carries it.
func (c Card) Event() wire.CardEvent {
	return wire.CardEvent{CardID: c.ID, MessageID: c.Message, Card: c.Card}
}

// Proposal is one proposal, opened, at its state now.
type Proposal struct {
	ID             uuid.UUID
	Conversation   uuid.UUID
	Turn           uuid.UUID
	Owner          uuid.UUID
	Tool           string
	Act            string
	Scope          wire.ProposalScope
	Method         string
	Path           string
	Query          url.Values
	Body           []byte
	RequestDigest  string
	Digest         string
	OpKey          string
	SourceRevision string
	StepUp         bool
	Card           wire.Card
	State          wire.ProposalState
	ExpiresAt      fleettime.Lapse
	CreatedAt      time.Time
	// DecidedAt is the last move's instant, SettledAt the settlement's;
	// each zero until it happens.
	DecidedAt   time.Time
	SettledAt   time.Time
	Outcome     string
	Position    string
	Receipt     *wire.Receipt
	Failure     *wire.Failure
	RefusalCode string
}

// AuditRead is one compliance read of a conversation, as its owner is shown
// it.
type AuditRead struct {
	Reader iam.Actor
	Reason string
	At     time.Time
}

// Wire is the read as a transcript carries it.
func (a AuditRead) Wire() wire.AuditRead {
	return wire.AuditRead{Reader: a.Reader.Name, Reason: a.Reason, At: a.At}
}

// Transcript is a conversation and everything in it, in log order.
type Transcript struct {
	Conversation Conversation
	Turns        []Turn
	Messages     []Message
	Steps        []wire.StepEvent
	Cards        []Card
	Proposals    []Proposal
	AuditReads   []AuditRead
	// Summary is the summary of the conversation's first SummaryThrough
	// messages, empty with 0 before one is written.
	Summary        string
	SummaryThrough int
	// Plans are where the person took each setup plan the conversation shows.
	Plans Plans
}

// TurnTranscript is what one turn wrote, in a [Transcript]'s order.
type TurnTranscript struct {
	Messages []Message
	Steps    []wire.StepEvent
	Cards    []Card
}

// ---- listings ----------------------------------------------------------- //

// Conversations is one page of the owner's conversations, the most recently
// used first, and only those whose title holds q where q is set. cursor is a
// page's NextCursor, empty for the first; limit is at most [MaxListLimit], zero
// for [DefaultListLimit].
//
// A SEARCH IS MATCHED AFTER UNSEALING: titles are sealed, so the owner's rows
// are read in order until a page of matches is found, which the retention
// bounds to what thirty days of one person's conversations hold.
func (r *Reader) Conversations(ctx context.Context, owner uuid.UUID, cursor string,
	limit int, q string) (wire.ConversationList, error) {

	switch {
	case limit == 0:
		limit = DefaultListLimit
	case limit < 0 || limit > MaxListLimit:
		return wire.ConversationList{}, invalid("a listing takes 1 to %d conversations",
			MaxListLimit)
	}
	q = strings.ToLower(strings.TrimSpace(q))
	if utf8.RuneCountInString(q) > wire.SearchMaxRunes {
		return wire.ConversationList{}, invalid("a search is at most %d characters",
			wire.SearchMaxRunes)
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return wire.ConversationList{}, err
	}
	list := wire.ConversationList{Conversations: []wire.ConversationSummary{}}
	err = r.read(ctx, DomainScope(), true, func(tx *sql.Tx) (err error) {
		args := []any{owner.String()}
		where := `c.owner_id = ?`
		if after != nil {
			where += ` AND (c.last_activity_at < ? OR (c.last_activity_at = ? AND c.id < ?))`
			args = append(args, after.at, after.at, after.id)
		}
		query := `SELECT ` + conversationColumns + `
			FROM assistant_conversations c WHERE ` + where + `
			ORDER BY c.last_activity_at DESC, c.id DESC`
		if q == "" {
			query += ` LIMIT ?`
			args = append(args, limit+1)
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		var page []Conversation
		var lastAt int64
		for rows.Next() {
			c, at, err := r.scanConversation(rows)
			if err != nil {
				return err
			}
			if q != "" && !strings.Contains(strings.ToLower(c.Title), q) {
				continue
			}
			if len(page) == limit {
				next := encodeCursor(lastAt, page[limit-1].ID)
				list.NextCursor = &next
				break
			}
			page, lastAt = append(page, c), at
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range page {
			list.Conversations = append(list.Conversations, c.Summary())
		}
		return nil
	})
	if err != nil {
		return wire.ConversationList{}, fmt.Errorf("assistantdomain: list %s's "+
			"conversations: %w", owner, err)
	}
	return list, nil
}

// cursorAt is where a listing page ended.
type cursorAt struct {
	at int64
	id string
}

// encodeCursor is a page's continuation: the last row's activity and id,
// opaque to the caller.
func encodeCursor(at int64, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(strconv.FormatInt(at, 10) + ":" + id.String()))
}

// decodeCursor reads a continuation back, nil for the first page.
func decodeCursor(cursor string) (*cursorAt, error) {
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, invalid("the cursor is not one a listing handed out")
	}
	at, id, ok := strings.Cut(string(raw), ":")
	n, perr := strconv.ParseInt(at, 10, 64)
	if _, uerr := uuid.Parse(id); !ok || perr != nil || uerr != nil {
		return nil, invalid("the cursor is not one a listing handed out")
	}
	return &cursorAt{at: n, id: id}, nil
}

// browsingTurn is whether turn t (of conversation c) is a browser run under
// way, a plan step's or one that asked to use a site, that waits on no change
// of its own ([Conversation.LastTurnBrowsing]).
const browsingTurn = `(t.browser_plan != '' OR EXISTS (SELECT 1 FROM assistant_proposals b
			WHERE b.conversation_id = c.id AND b.turn_id = t.id AND b.scope = 'browser'))
		AND t.state IN ('running', 'waiting_for_approval')
		AND NOT EXISTS (SELECT 1 FROM assistant_proposals p WHERE p.conversation_id = c.id
			AND p.turn_id = t.id AND p.state = 'proposed' AND p.scope != 'browser')`

// askingTurn is whether browsing turn t's newest browser call waits on the
// person, in the page or in the app's own question
// ([Conversation.LastTurnNeedsInput]).
var askingTurn = `EXISTS (SELECT 1 FROM (SELECT n.path, n.state FROM assistant_proposals n
			WHERE n.conversation_id = c.id AND n.turn_id = t.id AND n.scope = 'browser'
			ORDER BY n.created_at DESC, n.id DESC LIMIT 1) w
		WHERE w.path IN ('` + wire.BrowserActionPath + string(wire.BrowserHandoff) + `', '` +
	wire.BrowserActionPath + string(wire.BrowserOpen) + `', '` +
	wire.BrowserActionPath + string(wire.BrowserUseTab) + `')
			AND w.state IN ('approved', 'applying'))`

// conversationColumns is every column a Conversation is read from, in
// [Reader.scanConversation]'s order: the newest turn's state, whether it is a
// browser run under way, and whether that run waits on the person.
var conversationColumns = `c.id, c.owner_id, c.title_sealed, c.title_set_by, c.created_at, c.updated_at,
	c.last_activity_at, c.turns, c.open_turn_id,
	COALESCE((SELECT t.state FROM assistant_turns t WHERE t.conversation_id = c.id
		ORDER BY t.seq DESC LIMIT 1), ''),
	COALESCE((SELECT ` + browsingTurn + `
		FROM assistant_turns t WHERE t.conversation_id = c.id ORDER BY t.seq DESC LIMIT 1), 0),
	COALESCE((SELECT (` + browsingTurn + `) AND ` + askingTurn + `
		FROM assistant_turns t WHERE t.conversation_id = c.id ORDER BY t.seq DESC LIMIT 1), 0)`

// rowScanner is a row or a cursor over rows.
type rowScanner interface{ Scan(dest ...any) error }

// scanConversation reads one conversation and its raw activity instant.
func (r *Reader) scanConversation(row rowScanner) (Conversation, int64, error) {
	var (
		c                          Conversation
		id, owner, title, open     string
		by                         string
		created, updated, activity int64
		last                       string
		browsing, asking           int64
	)
	if err := row.Scan(&id, &owner, &title, &by, &created, &updated, &activity, &c.Turns,
		&open, &last, &browsing, &asking); err != nil {
		return Conversation{}, 0, err
	}
	var err error
	if c.ID, err = uuid.Parse(id); err != nil {
		return Conversation{}, 0, fmt.Errorf("assistantdomain: conversation id %q: %w", id, err)
	}
	if c.Owner, err = uuid.Parse(owner); err != nil {
		return Conversation{}, 0, fmt.Errorf("assistantdomain: conversation %s's owner: %w", id, err)
	}
	if open != "" {
		if c.OpenTurn, err = uuid.Parse(open); err != nil {
			return Conversation{}, 0, fmt.Errorf("assistantdomain: conversation %s's open turn: %w", id, err)
		}
	}
	if c.Title, err = r.sealer.openString(title, AAD(c.ID, RecordConversation, c.ID, ColumnTitle)); err != nil {
		return Conversation{}, 0, fmt.Errorf("conversation %s's title: %w", id, err)
	}
	c.TitleSetBy = wire.TitleSource(by)
	c.CreatedAt, c.UpdatedAt = store.DecodeTime(created), store.DecodeTime(updated)
	c.LastActivityAt = store.DecodeTime(activity)
	c.LastTurnState = wire.TurnState(last)
	c.LastTurnBrowsing = browsing != 0
	c.LastTurnNeedsInput = asking != 0
	return c, activity, nil
}

// ---- point reads -------------------------------------------------------- //

// Conversation is one of the owner's conversations.
func (r *Reader) Conversation(ctx context.Context, owner, id uuid.UUID) (Conversation, error) {
	var c Conversation
	err := r.read(ctx, ConversationScope(id.String()), false, func(tx *sql.Tx) error {
		var err error
		c, err = r.conversationIn(ctx, tx, id, &owner)
		return err
	})
	return c, err
}

// conversationIn reads conversation id in tx, keyed on owner unless owner is
// nil (the audited read alone passes nil).
func (r *Reader) conversationIn(ctx context.Context, tx *sql.Tx, id uuid.UUID,
	owner *uuid.UUID) (Conversation, error) {

	args := []any{id.String()}
	where := `c.id = ?`
	if owner != nil {
		where += ` AND c.owner_id = ?`
		args = append(args, owner.String())
	}
	c, _, err := r.scanConversation(tx.QueryRowContext(ctx,
		`SELECT `+conversationColumns+` FROM assistant_conversations c WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, fmt.Errorf("%w: conversation %s", ErrNotFound, id)
	}
	return c, err
}

// Transcript is one of the owner's conversations and everything in it.
func (r *Reader) Transcript(ctx context.Context, owner, id uuid.UUID) (Transcript, error) {
	var t Transcript
	err := r.read(ctx, ConversationScope(id.String()), false, func(tx *sql.Tx) error {
		var err error
		t, err = r.transcriptIn(ctx, tx, id, &owner)
		return err
	})
	return t, err
}

// AuditTranscript is a conversation read for compliance (decision D06), for
// the receipt [Writer.RecordAuditRead] returned: a receipt whose record has not
// applied on this node opens nothing, so the conversation is never read here
// before its owner can see who read it.
func (r *Reader) AuditTranscript(ctx context.Context, receipt AuditReceipt) (Transcript, error) {
	if receipt.conversation == uuid.Nil || receipt.opID == "" {
		return Transcript{}, invalid("a compliance read opens a conversation only for " +
			"the receipt its recorded read answered")
	}
	var t Transcript
	err := r.read(ctx, ConversationScope(receipt.conversation.String()), false,
		func(tx *sql.Tx) error {
			if err := auditRecorded(ctx, tx, receipt); err != nil {
				return err
			}
			var err error
			t, err = r.transcriptIn(ctx, tx, receipt.conversation, nil)
			return err
		})
	return t, err
}

// auditRecorded refuses a receipt whose compliance read has not applied on
// this node as [ErrAuditPending], checked in the transaction the read then
// reads in.
func auditRecorded(ctx context.Context, tx *sql.Tx, receipt AuditReceipt) error {
	var recorded int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM assistant_audit_reads
		WHERE conversation_id = ? AND record_id = ?`,
		receipt.conversation.String(), receipt.opID).Scan(&recorded); err != nil {
		return err
	}
	if recorded == 0 {
		return fmt.Errorf("%w: %w: the compliance read of %s has not applied on "+
			"this node, so its owner could not yet see it", ErrAuditPending, ErrNotFound,
			receipt.conversation)
	}
	return nil
}

// transcriptIn reads a whole conversation in tx.
func (r *Reader) transcriptIn(ctx context.Context, tx *sql.Tx, id uuid.UUID,
	owner *uuid.UUID) (Transcript, error) {

	c, err := r.conversationIn(ctx, tx, id, owner)
	if err != nil {
		return Transcript{}, err
	}
	t := Transcript{Conversation: c, Turns: []Turn{}, Messages: []Message{},
		Steps: []wire.StepEvent{}, Cards: []Card{}, Proposals: []Proposal{},
		AuditReads: []AuditRead{}}
	conversation := id.String()
	var summary string
	if err = tx.QueryRowContext(ctx, `SELECT summary_sealed, summary_through
		FROM assistant_conversations WHERE id = ?`, conversation).Scan(&summary,
		&t.SummaryThrough); err != nil {
		return Transcript{}, fmt.Errorf("assistantdomain: conversation %s's summary: %w", id, err)
	}
	if t.Summary, err = r.sealer.openString(summary, AAD(id, RecordConversation, id,
		ColumnSummary)); err != nil {
		return Transcript{}, fmt.Errorf("conversation %s's summary: %w", id, err)
	}
	if t.Plans, err = readPlans(ctx, tx, r.sealer, id); err != nil {
		return Transcript{}, err
	}
	written, err := r.recordsIn(ctx, tx, id, uuid.Nil)
	if err != nil {
		return Transcript{}, err
	}
	t.Messages, t.Steps, t.Cards = written.Messages, written.Steps, written.Cards
	if err := eachRow(ctx, tx, `SELECT `+turnColumns+` FROM assistant_turns
		WHERE conversation_id = ? ORDER BY seq`, []any{conversation}, func(row rowScanner) error {
		turn, err := r.scanTurn(row)
		t.Turns = append(t.Turns, turn)
		return err
	}); err != nil {
		return Transcript{}, err
	}
	if err := eachRow(ctx, tx, `SELECT `+proposalColumns+` FROM assistant_proposals
		WHERE conversation_id = ? ORDER BY version, id`, []any{conversation},
		func(row rowScanner) error {
			p, err := r.scanProposal(row)
			t.Proposals = append(t.Proposals, p)
			return err
		}); err != nil {
		return Transcript{}, err
	}
	if err := eachRow(ctx, tx, `SELECT reader, reader_kind, operator_id, reason_sealed,
		record_id, at FROM assistant_audit_reads WHERE conversation_id = ?
		ORDER BY at, reader`, []any{conversation}, func(row rowScanner) error {
		a, err := r.scanAuditRead(row, id)
		t.AuditReads = append(t.AuditReads, a)
		return err
	}); err != nil {
		return Transcript{}, err
	}
	return t, nil
}

// TurnTranscript is what one of the owner's turns wrote, read by the turn's
// own index entries: a stream's snapshot is of one turn, and a read of its
// whole conversation grows with every turn before it.
func (r *Reader) TurnTranscript(ctx context.Context, owner, turn uuid.UUID) (TurnTranscript, error) {
	var out TurnTranscript
	err := r.readChild(ctx, "assistant_turns", turn, func(tx *sql.Tx) error {
		var conversation string
		err := tx.QueryRowContext(ctx, `SELECT conversation_id FROM assistant_turns
			WHERE id = ? AND owner_id = ?`, turn.String(), owner.String()).Scan(&conversation)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: turn %s", ErrNotFound, turn)
		}
		if err != nil {
			return err
		}
		id, err := uuid.Parse(conversation)
		if err != nil {
			return fmt.Errorf("assistantdomain: turn %s's conversation %q: %w", turn, conversation, err)
		}
		out, err = r.recordsIn(ctx, tx, id, turn)
		return err
	})
	return out, err
}

// recordsIn reads the messages, steps and cards of conversation in tx, those
// of turn alone unless turn is uuid.Nil, in a [Transcript]'s order.
func (r *Reader) recordsIn(ctx context.Context, tx *sql.Tx, conversation,
	turn uuid.UUID) (TurnTranscript, error) {

	out := TurnTranscript{Messages: []Message{}, Steps: []wire.StepEvent{}, Cards: []Card{}}
	q, args := recordQueries(turn != uuid.Nil), []any{conversation.String()}
	if turn != uuid.Nil {
		args = append(args, turn.String())
	}
	if err := eachRow(ctx, tx, q.messages, args, func(row rowScanner) error {
		m, err := r.scanMessage(row, conversation)
		out.Messages = append(out.Messages, m)
		return err
	}); err != nil {
		return TurnTranscript{}, err
	}
	if err := eachRow(ctx, tx, q.steps, args, func(row rowScanner) error {
		s, err := r.scanStep(row, conversation)
		out.Steps = append(out.Steps, s)
		return err
	}); err != nil {
		return TurnTranscript{}, err
	}
	if err := eachRow(ctx, tx, q.cards, args, func(row rowScanner) error {
		card, err := r.scanCard(row)
		out.Cards = append(out.Cards, card)
		return err
	}); err != nil {
		return TurnTranscript{}, err
	}
	return out, nil
}

// recordStatements are the reads of what a conversation's turns wrote.
type recordStatements struct{ messages, steps, cards string }

// recordQueries is a conversation's record reads, bound to its id, and to a
// turn's id after it where oneTurn: then each seeks the table's turn index
// (replicated/0202), never the conversation's rows of every turn.
func recordQueries(oneTurn bool) recordStatements {
	of := func(alias string) string {
		if !oneTurn {
			return alias + `conversation_id = ?`
		}
		return alias + `conversation_id = ? AND ` + alias + `turn_id = ?`
	}
	return recordStatements{
		messages: `SELECT id, turn_id, role, text_sealed, created_at, page_title_sealed,
			page_screen, apps, attachments_sealed, outside FROM assistant_messages
			WHERE ` + of("") + ` ORDER BY version, id`,
		steps: `SELECT id, body_sealed FROM assistant_steps
			WHERE ` + of("") + ` ORDER BY turn_id, idx, id`,
		cards: `SELECT ` + cardColumns + ` FROM assistant_cards k
			WHERE ` + of("k.") + ` ORDER BY k.version, k.id`,
	}
}

// Turn is one of the owner's turns.
func (r *Reader) Turn(ctx context.Context, owner, id uuid.UUID) (Turn, error) {
	var t Turn
	err := r.readChild(ctx, "assistant_turns", id, func(tx *sql.Tx) error {
		var err error
		t, err = r.scanTurn(tx.QueryRowContext(ctx, `SELECT `+turnColumns+`
			FROM assistant_turns WHERE id = ? AND owner_id = ?`, id.String(), owner.String()))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: turn %s", ErrNotFound, id)
		}
		return err
	})
	return t, err
}

// Parked is what one of the owner's parked turns kept of its loop, opened, and
// [ErrNotFound] for a turn that keeps nothing.
func (r *Reader) Parked(ctx context.Context, owner, turn uuid.UUID) ([]byte, error) {
	var out []byte
	err := r.readChild(ctx, "assistant_parked", turn, func(tx *sql.Tx) error {
		var conversation, sealed string
		err := tx.QueryRowContext(ctx, `
			SELECT p.conversation_id, p.messages_sealed FROM assistant_parked p
			JOIN assistant_turns t ON t.id = p.turn_id
			WHERE p.turn_id = ? AND t.owner_id = ?`, turn.String(), owner.String()).Scan(
			&conversation, &sealed)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: parked turn %s", ErrNotFound, turn)
		}
		if err != nil {
			return err
		}
		id, err := uuid.Parse(conversation)
		if err != nil {
			return err
		}
		out, err = r.sealer.Open(sealed, AAD(id, RecordParked, turn, ColumnMessages))
		return err
	})
	return out, err
}

// Card is one of the owner's cards.
func (r *Reader) Card(ctx context.Context, owner, id uuid.UUID) (Card, error) {
	var c Card
	err := r.readChild(ctx, "assistant_cards", id, func(tx *sql.Tx) error {
		var err error
		c, err = r.scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+`
			FROM assistant_cards k JOIN assistant_conversations c ON c.id = k.conversation_id
			WHERE k.id = ? AND c.owner_id = ?`, id.String(), owner.String()))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: card %s", ErrNotFound, id)
		}
		return err
	})
	return c, err
}

// Proposal is one of the owner's proposals, at its state now.
func (r *Reader) Proposal(ctx context.Context, owner, id uuid.UUID) (Proposal, error) {
	var p Proposal
	err := r.readChild(ctx, "assistant_proposals", id, func(tx *sql.Tx) error {
		var err error
		p, err = r.scanProposal(tx.QueryRowContext(ctx, `SELECT `+proposalColumns+`
			FROM assistant_proposals WHERE id = ? AND owner_id = ?`, id.String(), owner.String()))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: proposal %s", ErrNotFound, id)
		}
		return err
	})
	return p, err
}

// ---- the retention reaper's and the erasure's questions ---------------- //

// InactiveBefore nominates conversations untouched since before cutoff, the
// longest untouched first, at most limit of them. It only nominates: each
// purge is decided again in its own snapshot ([Writer.PurgeInactive]).
func (r *Reader) InactiveBefore(ctx context.Context, cutoff time.Time, limit int) ([]uuid.UUID, error) {
	if limit <= 0 {
		return nil, invalid("a retention listing names how many it wants")
	}
	return r.ids(ctx, `SELECT id FROM assistant_conversations WHERE last_activity_at < ?
		ORDER BY last_activity_at, id LIMIT ?`, store.EncodeTime(cutoff), limit)
}

// TurnRef names one turn and whose it is.
type TurnRef struct {
	Owner, Conversation, Turn uuid.UUID
}

// BrowserCutoffs are the instants a browser call stops holding its turn: an
// unclaimed one made strictly before Unclaimed, a claimed one claimed
// strictly before Step, or, for the call at HandoffPath, strictly before
// Handoff, in the store's microseconds, so none is taken early (ADR-0210).
type BrowserCutoffs struct {
	Unclaimed, Step, Handoff time.Time
	HandoffPath              string
}

// ParkedPast nominates parked turns none of whose proposals still holds them,
// oldest first, at most limit: internal/assistant/proposal.Lapsed in SQL, a
// proposal expired when its expiry is at or before expiredBy (the fleet-time
// bound proposal.ExpiredBy reads), the browser windows as browser says.
// Lapsed decides each one again.
func (r *Reader) ParkedPast(ctx context.Context, expiredBy time.Time, browser BrowserCutoffs,
	limit int) ([]TurnRef, error) {

	if limit <= 0 {
		return nil, invalid("a parked listing names how many it wants")
	}
	settled := []any{}
	for _, s := range wire.ProposalStates {
		if s.Settled() {
			settled = append(settled, string(s))
		}
	}
	at := store.EncodeTime(expiredBy)
	args := slices.Concat([]any{string(wire.TurnWaitingForApproval)}, settled, []any{
		string(wire.ProposalProposed), at,
		string(wire.ScopePage), string(wire.ProposalApproved), string(wire.ProposalApplying), at,
		string(wire.ScopeBrowser), string(wire.ProposalApproved), store.EncodeTime(browser.Unclaimed),
		string(wire.ScopeBrowser), string(wire.ProposalApplying), browser.HandoffPath,
		store.EncodeTime(browser.Step),
		string(wire.ScopeBrowser), string(wire.ProposalApplying), browser.HandoffPath,
		store.EncodeTime(browser.Handoff),
		limit})
	out := []TurnRef{}
	err := r.read(ctx, DomainScope(), true, func(tx *sql.Tx) error {
		out = out[:0]
		return eachRow(ctx, tx, `
			SELECT t.owner_id, t.conversation_id, t.id FROM assistant_parked k
			JOIN assistant_turns t ON t.id = k.turn_id
			WHERE t.state = ? AND NOT EXISTS (
				SELECT 1 FROM assistant_proposals p WHERE p.turn_id = t.id
				AND p.state NOT IN (?`+strings.Repeat(", ?", len(settled)-1)+`)
				AND NOT (p.state = ? AND p.expires_at <= ?)
				AND NOT (p.scope = ? AND p.state IN (?, ?) AND p.expires_at <= ?)
				AND NOT (p.scope = ? AND p.state = ? AND p.created_at < ?)
				AND NOT (p.scope = ? AND p.state = ? AND p.path <> ? AND
					(CASE WHEN p.decided_at > 0 THEN p.decided_at ELSE p.created_at END) < ?)
				AND NOT (p.scope = ? AND p.state = ? AND p.path = ? AND
					(CASE WHEN p.decided_at > 0 THEN p.decided_at ELSE p.created_at END) < ?))
			ORDER BY t.started_at, t.id LIMIT ?`,
			args,
			func(row rowScanner) error {
				var owner, conversation, turn string
				if err := row.Scan(&owner, &conversation, &turn); err != nil {
					return err
				}
				o, c, t, err := parseThree(owner, conversation, turn)
				if err != nil {
					return err
				}
				out = append(out, TurnRef{Owner: o, Conversation: c, Turn: t})
				return nil
			})
	})
	if err != nil {
		return nil, fmt.Errorf("assistantdomain: list the parked turns: %w", err)
	}
	return out, nil
}

// Owners is every person who owns a conversation here, in id order: what the
// erasure's backstop asks the identity estate about.
func (r *Reader) Owners(ctx context.Context) ([]uuid.UUID, error) {
	return r.ids(ctx, `SELECT DISTINCT owner_id FROM assistant_conversations ORDER BY owner_id`)
}

// ids reads one column of ids over the whole domain.
func (r *Reader) ids(ctx context.Context, query string, args ...any) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	err := r.read(ctx, DomainScope(), true, func(tx *sql.Tx) error {
		out = out[:0]
		return eachRow(ctx, tx, query, args, func(row rowScanner) error {
			var raw string
			if err := row.Scan(&raw); err != nil {
				return err
			}
			id, err := uuid.Parse(raw)
			if err != nil {
				return fmt.Errorf("assistantdomain: a stored id %q: %w", raw, err)
			}
			out = append(out, id)
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("assistantdomain: list the conversations: %w", err)
	}
	return out, nil
}

// ---- scanning ----------------------------------------------------------- //

// eachRow runs query in tx and hands each row to fn.
func eachRow(ctx context.Context, tx *sql.Tx, query string, args []any,
	fn func(rowScanner) error) error {

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := fn(rows); err != nil {
			_ = rows.Close()
			return err
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

// turnColumns is every column a Turn is read from, in [Reader.scanTurn]'s
// order.
const turnColumns = `id, conversation_id, owner_id, seq, state, node, incarnation, started_at,
	ended_at, prompt_version, model, provider_key, steps, input_tokens, output_tokens,
	cache_read, error_code, trace_id, page_title_sealed, page_screen, browser_plan, browser_step,
	asked_plan, asked_step, asked_act`

// scanTurn reads one turn.
func (r *Reader) scanTurn(row rowScanner) (Turn, error) {
	var (
		t                              Turn
		id, conversation, owner, state string
		started, ended                 int64
		pageTitle, pageScreen          string
		browserPlan, browserStep       string
		askedPlan, askedStep, askedAct string
	)
	if err := row.Scan(&id, &conversation, &owner, &t.Seq, &state, &t.Node, &t.Incarnation, &started,
		&ended, &t.PromptVersion, &t.Model, &t.ProviderKey, &t.Steps, &t.InputTokens,
		&t.OutputTokens, &t.CacheRead, &t.ErrorCode, &t.TraceID, &pageTitle,
		&pageScreen, &browserPlan, &browserStep, &askedPlan, &askedStep, &askedAct); err != nil {
		return Turn{}, err
	}
	if browserPlan != "" {
		plan, err := uuid.Parse(browserPlan)
		if err != nil {
			return Turn{}, fmt.Errorf("assistantdomain: turn %s's browser plan: %w", id, err)
		}
		t.Browser = &wire.TurnBrowser{PlanID: plan, Step: browserStep}
	}
	if askedPlan != "" {
		plan, err := uuid.Parse(askedPlan)
		if err != nil {
			return Turn{}, fmt.Errorf("assistantdomain: turn %s's asked plan: %w", id, err)
		}
		t.Asked = &wire.TurnAsked{PlanID: plan, Step: askedStep, Act: wire.PlanAct(askedAct)}
	}
	var err error
	if t.ID, t.Conversation, t.Owner, err = parseThree(id, conversation, owner); err != nil {
		return Turn{}, err
	}
	t.State, t.StartedAt = wire.TurnState(state), store.DecodeTime(started)
	if ended > 0 {
		t.EndedAt = store.DecodeTime(ended)
	}
	t.Page, err = r.openPage(pageTitle, pageScreen, AAD(t.Conversation, RecordTurn, t.ID, ColumnPageTitle))
	return t, err
}

// scanMessage reads one message of conversation.
func (r *Reader) scanMessage(row rowScanner, conversation uuid.UUID) (Message, error) {
	var (
		m                     Message
		id, turn, role, text  string
		created               int64
		pageTitle, pageScreen string
		apps, attachments     string
		outside               string
	)
	if err := row.Scan(&id, &turn, &role, &text, &created, &pageTitle, &pageScreen,
		&apps, &attachments, &outside); err != nil {
		return Message{}, err
	}
	m.Outside = provenance.Source(outside)
	if err := json.Unmarshal([]byte(apps), &m.Apps); err != nil {
		return Message{}, fmt.Errorf("assistantdomain: message %s's apps: %w", id, err)
	}
	var err error
	if m.ID, err = uuid.Parse(id); err != nil {
		return Message{}, err
	}
	if m.Turn, err = uuid.Parse(turn); err != nil {
		return Message{}, err
	}
	m.Role, m.CreatedAt = wire.MessageRole(role), store.DecodeTime(created)
	if m.Text, err = r.sealer.openString(text, AAD(conversation, RecordMessage, m.ID, ColumnText)); err != nil {
		return Message{}, fmt.Errorf("message %s: %w", id, err)
	}
	if m.Page, err = r.openPage(pageTitle, pageScreen,
		AAD(conversation, RecordMessage, m.ID, ColumnPageTitle)); err != nil {
		return Message{}, err
	}
	refs, err := r.sealer.Open(attachments, AAD(conversation, RecordMessage, m.ID, ColumnAttachments))
	if err != nil {
		return Message{}, fmt.Errorf("message %s's attachments: %w", id, err)
	}
	if len(refs) > 0 {
		if err := json.Unmarshal(refs, &m.Attachments); err != nil {
			return Message{}, fmt.Errorf("assistantdomain: message %s's attachments: %w", id, err)
		}
	}
	return m, nil
}

// scanStep reads one step of conversation, its whole wire event opened.
func (r *Reader) scanStep(row rowScanner, conversation uuid.UUID) (wire.StepEvent, error) {
	var id, sealed string
	if err := row.Scan(&id, &sealed); err != nil {
		return wire.StepEvent{}, err
	}
	step, err := uuid.Parse(id)
	if err != nil {
		return wire.StepEvent{}, err
	}
	body, err := r.sealer.Open(sealed, AAD(conversation, RecordStep, step, ColumnBody))
	if err != nil {
		return wire.StepEvent{}, fmt.Errorf("step %s: %w", id, err)
	}
	var out wire.StepEvent
	if err := json.Unmarshal(body, &out); err != nil {
		return wire.StepEvent{}, fmt.Errorf("assistantdomain: step %s: %w", id, err)
	}
	return out, nil
}

// cardColumns is every column a Card is read from, in [Reader.scanCard]'s
// order.
const cardColumns = `k.id, k.conversation_id, k.turn_id, k.message_id, k.type, k.apps,
	k.body_sealed`

// scanCard reads one card, its body opened.
func (r *Reader) scanCard(row rowScanner) (Card, error) {
	var (
		c                                     Card
		id, conversation, turn, message, kind string
		apps, sealed                          string
	)
	if err := row.Scan(&id, &conversation, &turn, &message, &kind, &apps, &sealed); err != nil {
		return Card{}, err
	}
	var err error
	if c.ID, c.Conversation, c.Turn, err = parseThree(id, conversation, turn); err != nil {
		return Card{}, err
	}
	if c.Message, err = uuid.Parse(message); err != nil {
		return Card{}, err
	}
	c.Type = wire.CardKind(kind)
	if err = json.Unmarshal([]byte(apps), &c.Apps); err != nil {
		return Card{}, fmt.Errorf("assistantdomain: card %s's apps: %w", id, err)
	}
	body, err := r.sealer.Open(sealed, AAD(c.Conversation, RecordCard, c.ID, ColumnBody))
	if err != nil {
		return Card{}, fmt.Errorf("card %s: %w", id, err)
	}
	// A BODY THIS CONTRACT CANNOT DECODE was written to another one, as is a
	// body it refuses: both are the notice.
	if err := json.Unmarshal(body, &c.Card); err != nil {
		c.Type, c.Card = wire.CardNotice, r.unshown(c.ID, wire.CardKind(kind), err)
		return c, nil
	}
	if c.Card.Type.Valid() {
		if err := c.Card.Validate(); err != nil {
			c.Type, c.Card = wire.CardNotice, r.unshown(c.ID, c.Card.Type, err)
		}
	}
	return c, nil
}

// unshown logs and counts a stored card of another contract, which is read as
// [UnshownCardNotice]: which card and why, never its body, which is what a
// person was shown, sealed for them alone.
func (r *Reader) unshown(id uuid.UUID, kind wire.CardKind, err error) wire.Card {
	r.logger.Warn("assistant_card_shown_as_notice", "card", id.String(),
		"type", string(kind), "error", err.Error())
	if r.metrics != nil {
		r.metrics.Add(metrics.AssistantCardsShownAsNotice, 1, metrics.Attrs{"type": string(kind)})
	}
	return UnshownCardNotice()
}

// UnshownCardNotice is what a stored card of a kind this build draws, but in
// a shape its contract refuses, is read as: a plain notice in its place,
// never the body.
//
// A CARD IS VALIDATED BEFORE IT IS RECORDED and never rewritten, so a stored
// card [wire.Card.Validate] refuses, or one that does not decode into today's
// shapes, was written to another contract (an earlier one, or a newer node's
// mid-upgrade). It is not migrated or tolerated
// field by field: the transcript, the dashboard and the model's re-read all
// see this notice, and asking again writes the card in this node's shape. A
// kind this build does not know passes through, as the dashboard draws one it
// cannot. Each one is logged (id, kind, reason) and counted.
func UnshownCardNotice() wire.Card {
	return wire.Card{Type: wire.CardNotice, Notice: &wire.NoticeCard{Tone: wire.NoticeInfo,
		Text: "This answer can't be shown here. Ask again to see it now."}}
}

// proposalColumns is every column a Proposal is read from, in
// [Reader.scanProposal]'s order.
const proposalColumns = `id, conversation_id, turn_id, owner_id, tool, act, scope, method,
	path, query_sealed, body_sealed, request_digest, digest, op_key, source_revision,
	step_up, card_sealed, state, expires_at, created_at, decided_at, settled_at,
	outcome, position, receipt_sealed, refusal_code`

// scanProposal reads one proposal, every sealed value opened.
//
//fleettime:decode
func (r *Reader) scanProposal(row rowScanner) (Proposal, error) {
	var (
		p                                           Proposal
		id, conversation, turn, owner, scope, state string
		query, body, card, receipt                  string
		stepUp                                      int
		expires, created, decided, settled          int64
	)
	if err := row.Scan(&id, &conversation, &turn, &owner, &p.Tool, &p.Act, &scope,
		&p.Method, &p.Path, &query, &body, &p.RequestDigest, &p.Digest, &p.OpKey,
		&p.SourceRevision, &stepUp, &card, &state, &expires, &created, &decided, &settled,
		&p.Outcome, &p.Position, &receipt, &p.RefusalCode); err != nil {
		return Proposal{}, err
	}
	var err error
	if p.ID, p.Conversation, p.Turn, err = parseThree(id, conversation, turn); err != nil {
		return Proposal{}, err
	}
	if p.Owner, err = uuid.Parse(owner); err != nil {
		return Proposal{}, err
	}
	open := func(sealed, column string) ([]byte, error) {
		plain, openErr := r.sealer.Open(sealed, AAD(p.Conversation, RecordProposal, p.ID, column))
		if openErr != nil {
			return nil, fmt.Errorf("proposal %s's %s: %w", id, column, openErr)
		}
		return plain, nil
	}
	rawQuery, err := open(query, ColumnQuery)
	if err != nil {
		return Proposal{}, err
	}
	if p.Query, err = url.ParseQuery(string(rawQuery)); err != nil {
		return Proposal{}, fmt.Errorf("assistantdomain: proposal %s's query: %w", id, err)
	}
	if p.Body, err = open(body, ColumnBody); err != nil {
		return Proposal{}, err
	}
	rawCard, err := open(card, ColumnCard)
	if err != nil {
		return Proposal{}, err
	}
	// A CARD OR A RECEIPT OF ANOTHER CONTRACT is read as its card is
	// ([Reader.scanCard]): the notice, and no receipt.
	if err = json.Unmarshal(rawCard, &p.Card); err != nil {
		p.Card = r.unshown(p.ID, wire.CardProposal, err)
	}
	rawReceipt, err := open(receipt, ColumnReceipt)
	if err != nil {
		return Proposal{}, err
	}
	if len(rawReceipt) > 0 {
		var s settlement
		if err := json.Unmarshal(rawReceipt, &s); err != nil {
			p.Card = r.unshown(p.ID, wire.CardProposal, err)
		} else {
			p.Receipt, p.Failure = s.Receipt, s.Failure
		}
	}
	p.Scope, p.State, p.StepUp = wire.ProposalScope(scope), wire.ProposalState(state), stepUp != 0
	p.ExpiresAt = fleettime.StoredLapse(store.DecodeTime(expires))
	p.CreatedAt = store.DecodeTime(created)
	if decided > 0 {
		p.DecidedAt = store.DecodeTime(decided)
	}
	if settled > 0 {
		p.SettledAt = store.DecodeTime(settled)
	}
	return p, nil
}

// scanAuditRead reads one compliance read of conversation.
func (r *Reader) scanAuditRead(row rowScanner, conversation uuid.UUID) (AuditRead, error) {
	var (
		a                    AuditRead
		kind, sealed, record string
		at                   int64
	)
	if err := row.Scan(&a.Reader.Name, &kind, &a.Reader.OperatorID, &sealed, &record, &at); err != nil {
		return AuditRead{}, err
	}
	a.Reader.Kind, a.At = iam.ActorKind(kind), store.DecodeTime(at)
	var err error
	a.Reason, err = r.sealer.openString(sealed,
		AAD(conversation, RecordAuditRead, auditRecordID(record), ColumnReason))
	if err != nil {
		return AuditRead{}, fmt.Errorf("a compliance read of %s: %w", conversation, err)
	}
	return a, nil
}

// openPage opens a page chip, nil for none.
func (r *Reader) openPage(sealedTitle, screen, aad string) (*wire.PageChip, error) {
	if sealedTitle == "" && screen == "" {
		return nil, nil
	}
	title, err := r.sealer.openString(sealedTitle, aad)
	if err != nil {
		return nil, fmt.Errorf("a page chip: %w", err)
	}
	return &wire.PageChip{Title: title, Screen: screen}, nil
}

// parseThree parses three stored ids.
func parseThree(a, b, c string) (uuid.UUID, uuid.UUID, uuid.UUID, error) {
	x, err := uuid.Parse(a)
	if err != nil {
		return uuid.Nil, uuid.Nil, uuid.Nil, fmt.Errorf("assistantdomain: a stored id %q: %w", a, err)
	}
	y, err := uuid.Parse(b)
	if err != nil {
		return uuid.Nil, uuid.Nil, uuid.Nil, fmt.Errorf("assistantdomain: a stored id %q: %w", b, err)
	}
	z, err := uuid.Parse(c)
	if err != nil {
		return uuid.Nil, uuid.Nil, uuid.Nil, fmt.Errorf("assistantdomain: a stored id %q: %w", c, err)
	}
	return x, y, z, nil
}
