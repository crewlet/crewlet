package wire

import (
	"time"

	"github.com/google/uuid"
)

// The request and answer bodies of the `/assistant/` routes. Every POST and
// PUT body names the [ProtocolVersion] it was written against, and a version
// the server does not speak is `409 assistant_protocol_mismatch`.

// Versioned is a body that carries nothing but the version: creating a
// conversation, stopping a turn.
type Versioned struct {
	ProtocolVersion int `json:"protocol_version"`
}

// TurnRequest asks a question: `POST /assistant/conversations/{id}/turns`.
type TurnRequest struct {
	ProtocolVersion int       `json:"protocol_version"`
	Input           TurnInput `json:"input"`
	// PageContext is null when the person removed the page chip.
	PageContext *PageContext `json:"page_context"`
	// Mode is what the question asks for; absent is [TurnAsk]. A
	// [TurnBrief] needs the page context, which says what it covers.
	Mode TurnMode `json:"mode,omitempty"`
	// Attachments are files the person uploaded to the conversation for
	// this question, at most [AttachmentsPerTurn].
	Attachments []uuid.UUID `json:"attachments,omitempty"`
	// Browser works one outside plan step in the person's desktop browser,
	// under the scope their click started; its input is empty, because the
	// engine words the question from the step.
	Browser *BrowserRequest `json:"browser,omitempty"`
	// PlanStep asks about one step of a plan the person let Ask Crewlet do,
	// in the engine's words; its input is empty, as Browser's is.
	PlanStep *PlanStepRequest `json:"plan_step,omitempty"`
	// DesktopBrowser says the person asks from the Crewlet desktop app,
	// whose browser can work a plan's outside step from that step's own
	// button. It changes the words the model is given, never its tools: a
	// browser tool is offered only on a turn bound by [Browser].
	DesktopBrowser bool `json:"desktop_browser,omitempty"`
	// HeldFiles are where the files the conversation's plan steps downloaded
	// are now, as the desktop app says it, so the model can tell the person.
	HeldFiles []HeldFile `json:"held_files,omitempty"`
	// DesktopOpen says the desktop app's browser takes a site Ask Crewlet asks
	// to use outside a plan step (`browser.request`, ADR-0187): browser_open
	// is offered.
	DesktopOpen bool `json:"desktop_open,omitempty"`
	// DesktopUseTab says the desktop app's browser lets Ask Crewlet ask to
	// work in the page the person has in front (`browser.useTab`):
	// browser_use_tab is offered beside browser_open.
	DesktopUseTab bool `json:"desktop_use_tab,omitempty"`
	// DesktopTabs says the app lists its tabs (`browser.tabs`) and takes a
	// tab on each call, so a turn working in the browser is offered
	// browser_tabs and may name a tab.
	DesktopTabs bool `json:"desktop_tabs,omitempty"`
	// BrowserContext is the app's browser as the question found it: the site
	// in front by default, its page only behind the person's browser chip.
	BrowserContext *BrowserContext `json:"browser_context,omitempty"`
}

// TurnInput is the person's question.
type TurnInput struct {
	Text string `json:"text"`
}

// TurnAccepted answers a question with the turn it started and where to read
// it. A retry under the same Idempotency-Key answers the same turn.
type TurnAccepted struct {
	TurnID    uuid.UUID `json:"turn_id"`
	StreamURL string    `json:"stream_url"`
	AfterSeq  uint64    `json:"after_seq"`
}

// ProposalDecision approves or declines a proposal, echoing the digest the
// card showed: `POST /assistant/proposals/{id}/approve` and `/decline`.
type ProposalDecision struct {
	ProtocolVersion int    `json:"protocol_version"`
	Digest          string `json:"digest"`
	// PageContext is the screen the person decided from, as it is now: the
	// turn the decision resumes runs on it, so it reads the draft an
	// applied change left and offers the actions the screen accepts. Null
	// when the person removed the page chip.
	PageContext *PageContext `json:"page_context,omitempty"`
}

// ProposalAnswer is what a decision answers: the proposal's state now and,
// for an approval, where the resumed turn streams from.
type ProposalAnswer struct {
	Proposal  ProposalRef `json:"proposal"`
	TurnID    uuid.UUID   `json:"turn_id"`
	StreamURL string      `json:"stream_url,omitempty"`
	AfterSeq  uint64      `json:"after_seq,omitempty"`
}

// ProposalRef is a proposal by id and state.
type ProposalRef struct {
	ID    uuid.UUID     `json:"id"`
	State ProposalState `json:"state"`
}

// ActionReportLineMaxBytes is the longest revision, reason or receipt an
// [ActionReport] carries, in bytes: each is one short line, and a report
// carrying a longer one is refused `400 invalid_body`.
//
// THE DASHBOARD HOLDS WHAT IT REPORTS TO IT (`contract/assistant.ts`, held equal
// by the client gate), because a report the engine refuses is one nobody hears:
// the page has already drawn its outcome, and the turn waits on the action
// until the proposal's own expiry, never told why the screen refused it.
const ActionReportLineMaxBytes = 256

// ActionReport is the page's claim on, then its outcome of, a page action it
// was sent: `PUT /assistant/actions/{id}`. A claim ([ActionApplying]) another
// tab already made is `409 action_already_claimed`.
type ActionReport struct {
	ProtocolVersion int         `json:"protocol_version"`
	State           ActionState `json:"state"`
	// Revision is the page's revision when it reported. It, Reason and
	// Receipt are each at most [ActionReportLineMaxBytes].
	Revision string `json:"revision"`
	Reason   string `json:"reason,omitempty"`
	Receipt  string `json:"receipt,omitempty"`
	// PageContext is the screen as it is after the action, on the report
	// that settles it ([ProposalDecision.PageContext]).
	PageContext *PageContext `json:"page_context,omitempty"`
	// Browser is what the desktop browser answered a browser action, on the
	// report that settles one.
	Browser *BrowserReport `json:"browser,omitempty"`
}

// ActionAnswer is the action's state after a report.
type ActionAnswer struct {
	ActionID uuid.UUID   `json:"action_id"`
	State    ActionState `json:"state"`
}

// StopAnswer is a stopped turn's state.
type StopAnswer struct {
	State TurnState `json:"state"`
}

// PurgeAnswer is a conversation's purge: the state log's own outcome and the
// position the purge record landed at.
type PurgeAnswer struct {
	Outcome  string  `json:"outcome"`
	Position *string `json:"position"`
}

// AuditReadRequest is an administrator's compliance read of somebody else's
// conversation (D06): `POST /assistant/audit/conversations/{id}/read`, with the
// reason they give, which is recorded beside their name and shown to the
// owner.
type AuditReadRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	Reason          string `json:"reason"`
}

// ConversationList is the person's conversations, newest first: every one, or
// those whose title holds the listing's search words.
type ConversationList struct {
	Conversations []ConversationSummary `json:"conversations"`
	// NextCursor continues the listing, null on its last page.
	NextCursor *string `json:"next_cursor"`
}

// ConversationRename names a conversation as a person wants it called:
// `PATCH /assistant/conversations/{id}`. Title is 1 to [TitleMaxRunes] runes
// with something besides spaces.
type ConversationRename struct {
	ProtocolVersion int    `json:"protocol_version"`
	Title           string `json:"title"`
}

// ConversationCreated answers a create.
type ConversationCreated struct {
	Conversation ConversationSummary `json:"conversation"`
}

// ConversationSummary is one conversation in a list.
type ConversationSummary struct {
	ID uuid.UUID `json:"id"`
	// Title is null before the first question names the conversation.
	Title *string `json:"title"`
	// TitleSetBy is who named it, null while it has no title: a person's
	// title is never replaced by one the engine writes.
	TitleSetBy *TitleSource `json:"title_set_by"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
	// LastActivityAt is when the conversation was last used (a turn opened,
	// a message, a step, a card or a proposal recorded), the moment a listing
	// is ordered by and so the one it shows. UpdatedAt also moves on a change
	// that is not activity (a new title), so a list showing it disagrees with
	// its own order.
	LastActivityAt time.Time `json:"last_activity_at"`
	// LastTurnState is the newest turn's state, null before the first.
	LastTurnState *TurnState `json:"last_turn_state"`
	// OpenTurnID is the turn still running or parked, null for none.
	OpenTurnID *uuid.UUID `json:"open_turn_id"`
	// LastTurnBrowsing is whether the newest turn is a plan step's browser
	// run under way waiting on no change of its own (ADR-0186): one state
	// for a listing, whichever of its browser calls it is parked on.
	LastTurnBrowsing bool `json:"last_turn_browsing"`
	// LastTurnNeedsInput is whether that browser run waits on the person: a
	// page handed to them, or the desktop app asking them to allow a site.
	LastTurnNeedsInput bool `json:"last_turn_needs_input"`
}

// Transcript is a conversation as its owner reads it after a reload, and as
// an administrator's audited read returns it.
//
// THE CARDS ARE RE-CHECKED ON EVERY READ: a card whose app the reader no
// longer holds is replaced by a notice, and a proposal card carries its state
// now rather than when it was drawn.
type Transcript struct {
	Conversation ConversationSummary `json:"conversation"`
	Messages     []Message           `json:"messages"`
	Steps        []StepEvent         `json:"steps"`
	Cards        []CardEvent         `json:"cards"`
	// OpenTurn is the turn still running or parked, and where to read it.
	OpenTurn *OpenTurn `json:"open_turn"`
	// AuditReads are the compliance reads of this conversation, so its
	// owner sees who read it and why (D06).
	AuditReads []AuditRead `json:"audit_reads"`
	// Turns are how each of its turns stands, oldest first: what a reload
	// draws each turn's outcome line from ("Stopped. Nothing changed.", a
	// failure's sentence), as the live stream drew it from the done and
	// error frames. Without them a reloaded turn that was stopped or failed
	// before it wrote a word read as completed and drew nothing at all.
	Turns []TurnOutcome `json:"turns"`
}

// TurnOutcome is how one turn of a transcript stands.
type TurnOutcome struct {
	TurnID uuid.UUID `json:"turn_id"`
	State  TurnState `json:"state"`
	// Error is the turn-level failure it ended with, in its code's sentence
	// ([ErrorCode.Sentence]); absent for a turn that did not fail.
	Error *ErrorEvent `json:"error,omitempty"`
	// Browser is the plan step the turn worked in the person's desktop
	// browser, absent for any other turn: the drawer draws it in that step.
	Browser *TurnBrowser `json:"browser,omitempty"`
	// Asked is the plan step the turn's question asked about in the engine's
	// words, absent for a question the person wrote: the drawer draws that
	// question as the plan's, never as the person's.
	Asked *TurnAsked `json:"asked,omitempty"`
}

// Message is one message in a transcript.
type Message struct {
	ID        uuid.UUID   `json:"id"`
	TurnID    uuid.UUID   `json:"turn_id"`
	Role      MessageRole `json:"role"`
	Text      string      `json:"text"`
	CreatedAt time.Time   `json:"created_at"`
	// Page is the chip a user message was sent with, absent when the
	// person sent it without the page.
	Page *PageChip `json:"page,omitempty"`
	// Attachments are the files a user message was sent with.
	Attachments []FileRef `json:"attachments,omitempty"`
}

// OpenTurn is a turn a client re-attaches to after a reload.
type OpenTurn struct {
	TurnID    uuid.UUID `json:"turn_id"`
	State     TurnState `json:"state"`
	StreamURL string    `json:"stream_url"`
	AfterSeq  uint64    `json:"after_seq"`
}

// AuditRead is one administrator's compliance read of a conversation.
type AuditRead struct {
	// Reader is the administrator as the audit trail names an author.
	Reader string    `json:"reader"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// ViewerAssistant is the `assistant` member of the `/viewer` answer, so the
// Ask pill and the page decide without a second request.
type ViewerAssistant struct {
	Available bool         `json:"available"`
	Reason    ViewerReason `json:"reason,omitempty"`
	// Model is the model Ask Crewlet runs on, null where none is assigned.
	Model *ViewerModel `json:"model"`
	// Notice is what a [ViewerModelNotReady] reason means for this person,
	// null for every other reason.
	Notice *ModelNotice `json:"notice"`
	// CanAssign is whether this person may assign Ask Crewlet's model: they
	// hold the company document's write, through which it is assigned.
	CanAssign bool `json:"can_assign"`
	// ReadsImages is whether a question's images are handed to the model:
	// false where the assigned model's harness cannot take an image, and
	// the composer does not take them then.
	ReadsImages bool `json:"reads_images"`
}

// ViewerModel is a helper's model as anybody is shown it: its providers.llm
// key and the model it names.
type ViewerModel struct {
	Key   string `json:"key" untrusted:"name"`
	Label string `json:"label" untrusted:"name"`
}

// ModelNotice is the model problem a person is told before they ask: the
// error code a turn would fail with, and the same sentence and hint.
type ModelNotice struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Hint    string    `json:"hint,omitempty"`
	// RetryAt is when the model is tried again, for a spent plan whose
	// reset is known.
	RetryAt *time.Time `json:"retry_at,omitempty"`
}
