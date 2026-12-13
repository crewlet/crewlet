package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// Store is the assistant's own domain in memory, both sides, keyed on the
// owner as the real one is: a conversation, turn or card somebody else owns is
// assistantdomain.ErrNotFound, one turn runs or parks per conversation, and a
// closed turn cannot close twice. Every record it was handed is kept, raw, so
// a suite can assert what never reached one.
type Store struct {
	now func() time.Time

	mu            sync.Mutex
	conversations map[uuid.UUID]*storedConversation
	turns         map[uuid.UUID]*storedTurn
	parked        map[uuid.UUID][]byte
	proposals     map[uuid.UUID]assistantdomain.Proposal
	records       []string
	ops           map[string]bool
	// closes counts the closes that ended each turn: one, or the store let
	// a turn end twice.
	closes map[uuid.UUID]int
	// failCloses and failConversations are how many of the next closes and
	// conversation reads fail as a store that could not confirm them.
	failCloses, failConversations int
	// failCards is how many of the next card records fail as a store that
	// could not take them.
	failCards int
	// failMoves, when set, fails each plan move whose write it reports, as a
	// store that could not take it.
	failMoves func(assistant.Write) bool
	// afterOpen, when set, is called once a turn's opening has landed,
	// outside the lock, so a suite can act in the moment after the row says
	// the turn runs.
	afterOpen func()
	onSummary func()
	// beforeMove, when set, is called with each plan move's write before the
	// move is decided, outside the lock, so a suite can land another move
	// between a move's read and its decision.
	beforeMove func(assistant.Write)
}

type storedConversation struct {
	assistantdomain.Conversation
	messages []assistantdomain.Message
	steps    []wire.StepEvent
	cards    []assistantdomain.Card
	turns    []uuid.UUID
	// summary and summaryThrough are the conversation's summary record.
	summary        string
	summaryThrough int
	// plans are where the person took each setup plan.
	plans assistantdomain.Plans
}

type storedTurn struct{ assistantdomain.Turn }

var (
	_ assistant.Transcripts = (*Store)(nil)
	_ assistant.Records     = (*Store)(nil)
)

// NewStore is an empty store on clock now.
func NewStore(now func() time.Time) *Store {
	return &Store{now: now, conversations: map[uuid.UUID]*storedConversation{},
		turns: map[uuid.UUID]*storedTurn{}, parked: map[uuid.UUID][]byte{},
		proposals: map[uuid.UUID]assistantdomain.Proposal{},
		ops:       map[string]bool{}, closes: map[uuid.UUID]int{}}
}

// Records is every record the store was handed, each as JSON.
func (s *Store) Records() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records)
}

// Seed makes a conversation for owner directly, the way a create would.
func (s *Store) Seed(owner, id uuid.UUID, title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.now().UTC()
	s.conversations[id] = &storedConversation{Conversation: assistantdomain.Conversation{
		ID: id, Owner: owner, Title: title, CreatedAt: at, UpdatedAt: at, LastActivityAt: at}}
}

// SeedHistory gives a seeded conversation earlier messages, alternating the
// person's and the assistant's, each read through apps.
func (s *Store) SeedHistory(owner, id uuid.UUID, apps []string, texts ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.conversations[id]
	for i, text := range texts {
		role := wire.RoleUser
		if i%2 == 1 {
			role = wire.RoleAssistant
		}
		c.messages = append(c.messages, assistantdomain.Message{
			ID: ID(fmt.Sprintf("seeded/%s/%d", id, i)), Role: role, Text: text,
			CreatedAt: s.now().UTC(), Apps: slices.Clone(apps)})
	}
}

// keep records one write, refusing a write that names no operation.
func (s *Store) keep(w assistant.Write, what string, v any) error {
	if w.Key == "" && w.Derived == nil {
		return fmt.Errorf("evals: the %s record names no operation", what)
	}
	raw, err := json.Marshal(map[string]any{"record": what, "write": w, "value": v})
	if err != nil {
		return err
	}
	s.records = append(s.records, string(raw))
	return nil
}

// owned is a conversation the owner holds, under s.mu.
func (s *Store) owned(owner, id uuid.UUID) (*storedConversation, error) {
	c, ok := s.conversations[id]
	if !ok || c.Owner != owner {
		return nil, fmt.Errorf("%w: conversation %s", assistantdomain.ErrNotFound, id)
	}
	return c, nil
}

// ownedTurn is a turn the owner holds, under s.mu.
func (s *Store) ownedTurn(owner, id uuid.UUID) (*storedTurn, error) {
	t, ok := s.turns[id]
	if !ok || t.Owner != owner {
		return nil, fmt.Errorf("%w: turn %s", assistantdomain.ErrNotFound, id)
	}
	return t, nil
}

// Conversations implements [assistant.Transcripts].
func (s *Store) Conversations(_ context.Context, owner uuid.UUID, _ string, _ int,
	q string) (wire.ConversationList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := wire.ConversationList{Conversations: []wire.ConversationSummary{}}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, c := range s.conversations {
		if c.Owner == owner && strings.Contains(strings.ToLower(c.Title), q) {
			out.Conversations = append(out.Conversations, c.Summary())
		}
	}
	slices.SortFunc(out.Conversations, func(a, b wire.ConversationSummary) int {
		return b.LastActivityAt.Compare(a.LastActivityAt)
	})
	return out, nil
}

// Conversation implements [assistant.Transcripts].
func (s *Store) Conversation(_ context.Context, owner, id uuid.UUID) (assistantdomain.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failConversations > 0 {
		s.failConversations--
		return assistantdomain.Conversation{}, errors.New("assistanttest: the store is away")
	}
	c, err := s.owned(owner, id)
	if err != nil {
		return assistantdomain.Conversation{}, err
	}
	return c.Conversation, nil
}

// Transcript implements [assistant.Transcripts].
func (s *Store) Transcript(_ context.Context, owner, id uuid.UUID) (assistantdomain.Transcript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failConversations > 0 {
		s.failConversations--
		return assistantdomain.Transcript{}, errors.New("assistanttest: the store is away")
	}
	c, err := s.owned(owner, id)
	if err != nil {
		return assistantdomain.Transcript{}, err
	}
	t := assistantdomain.Transcript{Conversation: c.Conversation,
		Messages: slices.Clone(c.messages), Steps: slices.Clone(c.steps),
		Cards: slices.Clone(c.cards), Summary: c.summary, SummaryThrough: c.summaryThrough,
		Plans: maps.Clone(c.plans)}
	for _, turn := range c.turns {
		t.Turns = append(t.Turns, s.turns[turn].Turn)
	}
	for _, p := range s.proposals {
		if p.Conversation == id {
			t.Proposals = append(t.Proposals, p)
		}
	}
	return t, nil
}

// TurnTranscript implements [assistant.Transcripts].
func (s *Store) TurnTranscript(_ context.Context, owner, turn uuid.UUID) (assistantdomain.TurnTranscript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _, err := s.child(owner, turn)
	if err != nil {
		return assistantdomain.TurnTranscript{}, err
	}
	out := assistantdomain.TurnTranscript{Messages: []assistantdomain.Message{},
		Steps: []wire.StepEvent{}, Cards: []assistantdomain.Card{}}
	for _, m := range c.messages {
		if m.Turn == turn {
			out.Messages = append(out.Messages, m)
		}
	}
	for _, st := range c.steps {
		if assistantdomain.StepID(turn, st.Index) == st.StepID {
			out.Steps = append(out.Steps, st)
		}
	}
	for _, card := range c.cards {
		if card.Turn == turn {
			out.Cards = append(out.Cards, card)
		}
	}
	return out, nil
}

// Turn implements [assistant.Transcripts].
func (s *Store) Turn(_ context.Context, owner, id uuid.UUID) (assistantdomain.Turn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.ownedTurn(owner, id)
	if err != nil {
		return assistantdomain.Turn{}, err
	}
	return t.Turn, nil
}

// Parked implements [assistant.Transcripts].
func (s *Store) Parked(_ context.Context, owner, turn uuid.UUID) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.ownedTurn(owner, turn); err != nil {
		return nil, err
	}
	raw, ok := s.parked[turn]
	if !ok {
		return nil, fmt.Errorf("%w: parked turn %s", assistantdomain.ErrNotFound, turn)
	}
	return slices.Clone(raw), nil
}

// Card implements [assistant.Transcripts].
func (s *Store) Card(_ context.Context, owner, id uuid.UUID) (assistantdomain.Card, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conversations {
		if c.Owner != owner {
			continue
		}
		for _, card := range c.cards {
			if card.ID == id {
				return card, nil
			}
		}
	}
	return assistantdomain.Card{}, fmt.Errorf("%w: card %s", assistantdomain.ErrNotFound, id)
}

// CreateConversation implements [assistant.Records].
func (s *Store) CreateConversation(_ context.Context, w assistant.Write, id uuid.UUID, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "conversation_created", title); err != nil {
		return err
	}
	if c, ok := s.conversations[id]; ok {
		if c.Owner != w.Owner {
			return fmt.Errorf("%w: conversation %s", assistantdomain.ErrNotFound, id)
		}
		return nil
	}
	at := s.now().UTC()
	s.conversations[id] = &storedConversation{Conversation: assistantdomain.Conversation{
		ID: id, Owner: w.Owner, Title: title, CreatedAt: at, UpdatedAt: at, LastActivityAt: at}}
	return nil
}

// TitleConversation implements [assistant.Records].
func (s *Store) TitleConversation(_ context.Context, w assistant.Write, id uuid.UUID, title string,
	by wire.TitleSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "conversation_titled", title); err != nil {
		return err
	}
	c, err := s.owned(w.Owner, id)
	if err != nil {
		return err
	}
	if c.TitleSetBy == wire.TitleByPerson && by != wire.TitleByPerson {
		return nil
	}
	c.Title, c.TitleSetBy = title, by
	return nil
}

// SummarizeConversation implements [assistant.Records].
func (s *Store) SummarizeConversation(_ context.Context, w assistant.Write, id uuid.UUID,
	summary string, through int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "conversation_summarized", summary); err != nil {
		return err
	}
	c, err := s.owned(w.Owner, id)
	if err != nil {
		return err
	}
	c.summary, c.summaryThrough = summary, through
	if s.onSummary != nil {
		s.onSummary()
	}
	return nil
}

// MovePlan implements [assistant.Records].
func (s *Store) MovePlan(_ context.Context, w assistant.Write, conversation, id uuid.UUID,
	move func(*assistantdomain.PlanState) error) error {
	s.mu.Lock()
	before := s.beforeMove
	s.mu.Unlock()
	if before != nil {
		before(w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failMoves != nil && s.failMoves(w) {
		return fmt.Errorf("evals: the move of plan %s was not recorded", id)
	}
	c, err := s.owned(w.Owner, conversation)
	if err != nil {
		return err
	}
	// A MOVE DECIDES ON A COPY, as the engine's decides on the plans it
	// decoded, so one that refuses leaves the stored plan as it was.
	moved, err := assistantdomain.Moved(plan.CloneState(c.plans[id]), move)
	if err != nil {
		return err
	}
	if err := s.keep(w, "conversation_planned", id); err != nil {
		return err
	}
	if c.plans == nil {
		c.plans = assistantdomain.Plans{}
	}
	c.plans[id] = moved
	return nil
}

// ClearConversation implements [assistant.Records].
func (s *Store) ClearConversation(_ context.Context, w assistant.Write, id uuid.UUID) (assistant.Written, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "conversation_purged", id); err != nil {
		return assistant.Written{}, err
	}
	c, err := s.owned(w.Owner, id)
	if err != nil {
		return assistant.Written{}, err
	}
	for _, turn := range c.turns {
		delete(s.turns, turn)
		delete(s.parked, turn)
	}
	delete(s.conversations, id)
	return assistant.Written{Outcome: "applied", Position: "CREWLET_ASSISTANT_LOG@1:1"}, nil
}

// FailMoves makes every plan move whose write fn reports fail unrecorded; nil
// records them all again.
func (s *Store) FailMoves(fn func(assistant.Write) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failMoves = fn
}

// BeforeMove makes every plan move call fn with its write before it is decided.
func (s *Store) BeforeMove(fn func(assistant.Write)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeMove = fn
}

// OnSummary makes every recorded summary call fn once it is stored.
func (s *Store) OnSummary(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSummary = fn
}

// AfterOpen makes every landed turn opening call fn before it answers.
func (s *Store) AfterOpen(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.afterOpen = fn
}

// OpenTurn implements [assistant.Records].
func (s *Store) OpenTurn(ctx context.Context, w assistant.Write, t assistantdomain.NewTurn) (int, error) {
	seq, err := s.openTurn(w, t)
	s.mu.Lock()
	after := s.afterOpen
	s.mu.Unlock()
	if err == nil && after != nil {
		after()
	}
	return seq, err
}

// openTurn is [Store.OpenTurn]'s record, under s.mu.
func (s *Store) openTurn(w assistant.Write, t assistantdomain.NewTurn) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "turn_opened", t); err != nil {
		return 0, err
	}
	c, err := s.owned(w.Owner, t.Conversation)
	if err != nil {
		return 0, err
	}
	switch c.OpenTurn {
	case t.Turn:
		return c.Turns, fmt.Errorf("%w: turn %s", assistantdomain.ErrTurnOpen, t.Turn)
	case uuid.Nil:
	default:
		return 0, fmt.Errorf("%w: turn %s", assistantdomain.ErrTurnRunning, c.OpenTurn)
	}
	c.Turns++
	c.OpenTurn = t.Turn
	c.turns = append(c.turns, t.Turn)
	c.LastTurnState = wire.TurnRunning
	s.turns[t.Turn] = &storedTurn{Turn: assistantdomain.Turn{ID: t.Turn,
		Conversation: t.Conversation, Owner: w.Owner, Seq: c.Turns, State: wire.TurnRunning,
		Node: t.Node, Incarnation: t.Incarnation, StartedAt: s.now().UTC(), PromptVersion: t.PromptVersion, Model: t.Model,
		ProviderKey: t.ProviderKey, TraceID: t.TraceID, Page: t.Page, Browser: t.Browser}}
	return c.Turns, nil
}

// child is the conversation a turn of the owner's belongs to, under s.mu.
func (s *Store) child(owner, turn uuid.UUID) (*storedConversation, *storedTurn, error) {
	t, err := s.ownedTurn(owner, turn)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.owned(owner, t.Conversation)
	return c, t, err
}

// RecordMessage implements [assistant.Records].
func (s *Store) RecordMessage(_ context.Context, w assistant.Write, turn uuid.UUID, m assistantdomain.NewMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "message_recorded", m); err != nil {
		return err
	}
	c, _, err := s.child(w.Owner, turn)
	if err != nil {
		return err
	}
	c.messages = slices.DeleteFunc(c.messages, func(x assistantdomain.Message) bool { return x.ID == m.ID })
	c.messages = append(c.messages, assistantdomain.Message{ID: m.ID, Turn: turn, Role: m.Role,
		Text: m.Text, CreatedAt: s.now().UTC(), Page: m.Page, Apps: slices.Clone(m.Apps),
		Attachments: slices.Clone(m.Attachments), Outside: m.Outside})
	return nil
}

// RecordStep implements [assistant.Records].
func (s *Store) RecordStep(_ context.Context, w assistant.Write, turn uuid.UUID, step wire.StepEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "step_recorded", step); err != nil {
		return err
	}
	c, _, err := s.child(w.Owner, turn)
	if err != nil {
		return err
	}
	c.steps = slices.DeleteFunc(c.steps, func(x wire.StepEvent) bool { return x.StepID == step.StepID })
	c.steps = append(c.steps, step)
	return nil
}

// RecordCard implements [assistant.Records].
func (s *Store) RecordCard(_ context.Context, w assistant.Write, turn uuid.UUID, card wire.CardEvent, apps []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failCards > 0 {
		s.failCards--
		return fmt.Errorf("evals: the card %s was not recorded", card.CardID)
	}
	if err := s.keep(w, "card_recorded", card); err != nil {
		return err
	}
	c, _, err := s.child(w.Owner, turn)
	if err != nil {
		return err
	}
	c.cards = append(c.cards, assistantdomain.Card{ID: card.CardID, Conversation: c.ID,
		Turn: turn, Message: card.MessageID, Type: card.Card.Type, Apps: slices.Clone(apps),
		Card: card.Card})
	return nil
}

// move changes a turn's state from one of from, under s.mu.
func (s *Store) move(owner, turn uuid.UUID, to wire.TurnState, from ...wire.TurnState) (*storedConversation, *storedTurn, error) {
	c, t, err := s.child(owner, turn)
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(from, t.State) {
		return nil, nil, &assistantdomain.TurnMoved{State: t.State}
	}
	t.State = to
	c.LastTurnState = to
	return c, t, nil
}

// ParkTurn implements [assistant.Records].
func (s *Store) ParkTurn(_ context.Context, w assistant.Write, turn uuid.UUID, parked []byte,
	steps int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "turn_parked", string(parked)); err != nil {
		return err
	}
	_, t, err := s.move(w.Owner, turn, wire.TurnWaitingForApproval, wire.TurnRunning)
	if err != nil {
		return err
	}
	t.Steps = steps
	s.parked[turn] = slices.Clone(parked)
	return nil
}

// ResumeTurn implements [assistant.Records].
func (s *Store) ResumeTurn(_ context.Context, w assistant.Write, turn uuid.UUID, node, incarnation string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "turn_resumed", node); err != nil {
		return err
	}
	_, t, err := s.move(w.Owner, turn, wire.TurnRunning, wire.TurnWaitingForApproval)
	if err == nil {
		t.Node, t.Incarnation = node, incarnation
	}
	return err
}

// CloseTurn implements [assistant.Records].
func (s *Store) CloseTurn(_ context.Context, w assistant.Write, turn uuid.UUID, end assistantdomain.TurnEnd) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failCloses > 0 {
		s.failCloses--
		return fmt.Errorf("%w: the close of turn %s", assistant.ErrOutcomeUnknown, turn)
	}
	if err := s.keep(w, "turn_closed", end); err != nil {
		return err
	}
	c, t, err := s.move(w.Owner, turn, end.State, assistantdomain.ClosableFrom(end.State)...)
	if err != nil {
		return err
	}
	t.Steps, t.ErrorCode, t.EndedAt = end.Steps, end.ErrorCode, s.now().UTC()
	c.OpenTurn = uuid.Nil
	delete(s.parked, turn)
	s.closes[turn]++
	return nil
}

// ParkedPast implements [assistant.Transcripts]: the parked turns none of
// whose proposals holds them, a proposal expired at or before expiredBy,
// oldest first.
func (s *Store) ParkedPast(_ context.Context, expiredBy time.Time, browser assistantdomain.BrowserCutoffs,
	limit int) ([]assistantdomain.TurnRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []*storedTurn
	for id := range s.parked {
		t := s.turns[id]
		if t == nil || t.State != wire.TurnWaitingForApproval {
			continue
		}
		live := false
		for _, p := range s.proposals {
			if p.Turn == id && holds(p, expiredBy, browser) {
				live = true
			}
		}
		if !live {
			due = append(due, t)
		}
	}
	slices.SortFunc(due, func(a, b *storedTurn) int { return a.StartedAt.Compare(b.StartedAt) })
	out := []assistantdomain.TurnRef{}
	for _, t := range due[:min(limit, len(due))] {
		out = append(out, assistantdomain.TurnRef{Owner: t.Owner, Conversation: t.Conversation,
			Turn: t.ID})
	}
	return out, nil
}

// holds reports whether p holds its parked turn, as the domain's nomination
// decides it: proposal.Lapsed's rule, an expiry at or before expiredBy
// (proposal.ExpiredBy, the domain's `expires_at <= ?`) passed, the browser
// windows as browser says. A settled proposal never holds its turn.
func holds(p assistantdomain.Proposal, expiredBy time.Time, browser assistantdomain.BrowserCutoffs) bool {
	expired := !p.ExpiresAt.Shown().After(expiredBy)
	claimed := p.DecidedAt
	if claimed.IsZero() {
		claimed = p.CreatedAt
	}
	switch {
	case p.State.Settled():
		return false
	case p.State == wire.ProposalProposed:
		return !expired
	case p.Scope == wire.ScopePage &&
		(p.State == wire.ProposalApproved || p.State == wire.ProposalApplying):
		return !expired
	case p.Scope == wire.ScopeBrowser && p.State == wire.ProposalApproved:
		return !storedBefore(p.CreatedAt, browser.Unclaimed)
	case p.Scope == wire.ScopeBrowser && p.State == wire.ProposalApplying && p.Path == browser.HandoffPath:
		return !storedBefore(claimed, browser.Handoff)
	case p.Scope == wire.ScopeBrowser && p.State == wire.ProposalApplying:
		return !storedBefore(claimed, browser.Step)
	}
	return true
}

// storedBefore is the domain's `stamp < cutoff`, compared in the store's
// microseconds as the column holds it.
func storedBefore(stamp, cutoff time.Time) bool {
	return stamp.Truncate(time.Microsecond).Before(cutoff.Truncate(time.Microsecond))
}

// FailCloses makes the next n closes fail with an outcome nobody can confirm.
func (s *Store) FailCloses(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCloses = n
}

// FailCards makes the next n card records fail.
func (s *Store) FailCards(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCards = n
}

// FailConversations makes the next n conversation and transcript reads fail
// as an
// unreachable store would.
func (s *Store) FailConversations(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failConversations = n
}

// Closes is how many closes ended turn: the arbitrated end lets exactly one.
func (s *Store) Closes(turn uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes[turn]
}

// CreateProposal keeps a proposal a turn of the owner's made.
func (s *Store) CreateProposal(_ context.Context, w assistant.Write, p assistantdomain.NewProposal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "proposal_created", p); err != nil {
		return err
	}
	c, _, err := s.child(w.Owner, p.Turn)
	if err != nil {
		return err
	}
	s.proposals[p.Proposal] = assistantdomain.Proposal{ID: p.Proposal, Conversation: c.ID,
		Turn: p.Turn, Owner: w.Owner, Tool: p.Tool, Act: p.Act, Scope: p.Scope,
		Method: p.Method, Path: p.Path, Query: p.Query, Body: p.Body,
		RequestDigest: p.RequestDigest, Digest: p.Digest, OpKey: p.OpKey,
		SourceRevision: p.SourceRevision, StepUp: p.StepUp, Card: p.Card,
		State: wire.ProposalProposed, ExpiresAt: p.ExpiresAt, CreatedAt: s.now().UTC()}
	return nil
}

// ApproveProposal implements [assistant.Records]: a proposal the turn
// approves itself, from proposed alone.
func (s *Store) ApproveProposal(_ context.Context, w assistant.Write, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "proposal_approved", id); err != nil {
		return err
	}
	p, ok := s.proposals[id]
	switch {
	case !ok || p.Owner != w.Owner:
		return fmt.Errorf("%w: proposal %s", assistantdomain.ErrNotFound, id)
	case p.State != wire.ProposalProposed:
		return &assistantdomain.AlreadyDecided{State: p.State}
	}
	p.State, p.DecidedAt = wire.ProposalApproved, s.now().UTC()
	s.proposals[id] = p
	return nil
}

// WithdrawProposal implements [assistant.Records]: a proposal a plan step
// no longer carries, declined from proposed alone.
func (s *Store) WithdrawProposal(_ context.Context, w assistant.Write, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.keep(w, "proposal_withdrawn", id); err != nil {
		return err
	}
	p, ok := s.proposals[id]
	switch {
	case !ok || p.Owner != w.Owner:
		return fmt.Errorf("%w: proposal %s", assistantdomain.ErrNotFound, id)
	case p.State != wire.ProposalProposed:
		return &assistantdomain.AlreadyDecided{State: p.State}
	}
	p.State, p.DecidedAt = wire.ProposalDeclined, s.now().UTC()
	s.proposals[id] = p
	return nil
}

// Settle moves proposal id to state as its approval's execution would, for
// a suite about what a settled proposal means to a later turn.
func (s *Store) Settle(id uuid.UUID, state wire.ProposalState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.proposals[id]; ok {
		p.State, p.SettledAt = state, s.now().UTC()
		s.proposals[id] = p
	}
}

// Repark replaces a parked turn's stored loop, for a suite about a loop this
// build cannot take back up.
func (s *Store) Repark(turn uuid.UUID, raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.parked[turn] = slices.Clone(raw)
}

// Proposals is every proposal the store keeps.
func (s *Store) Proposals() []assistantdomain.Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]assistantdomain.Proposal, 0, len(s.proposals))
	for _, p := range s.proposals {
		out = append(out, p)
	}
	return out
}
