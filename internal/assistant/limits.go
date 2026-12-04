package assistant

import (
	"time"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/live"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// THE TURN'S BOUNDS, fixed for every company: nothing about a turn is a
// setting. What is stored is bounded by internal/assistantdomain, whose writer
// refuses past it, and a proposal's lifetime is internal/assistant/proposal's
// TTL; the frame log's bounds are internal/assistant/live's. What is left is
// the turn's own.
const (
	// BrowserCallsPerTurn is the most browser calls one turn makes across its
	// segments (ADR-0186): sixty. Each call resumes the turn with fresh rounds,
	// and reads and ordinary steps need nobody's press, so without it a model
	// could page through a site for ever. A team key at App Store Connect is
	// six guided steps, about twenty calls with a read after each; sixty is
	// three times that, room for a sign-in and a wrong turn.
	BrowserCallsPerTurn = 60

	// MaxRounds is the most model rounds one turn takes before its answer,
	// each calling any number of tools: forty, enough to find a route, read
	// what it touches, correct a refused call and propose. Every result stays
	// in the context the model re-reads, and forty of [ModelResultBytes]
	// (about 160,000 tokens) fit a 200,000 token context where sixty would not.
	MaxRounds = 40

	// TurnTimeout is the longest one turn runs: its read grant's whole life
	// ([exec.ReadLifetime]), which no turn may outlive. Stop ends one sooner.
	TurnTimeout = exec.ReadLifetime

	// TLDRMaxWords is the most words a TL;DR or short answer runs to, the
	// number the standing rules state: about four lines of the drawer, read
	// without scrolling.
	TLDRMaxWords = 60

	// PromptVersion names the system prompt's text, stamped on every turn
	// row and audit record, so a change in behaviour can be read against a
	// change in the prompt. A reworded section is a new version.
	PromptVersion = "assistant.prompt.v28"

	// ModelResultBytes is the most of one tool result the model reads:
	// sixteen kibibytes, a quarter of what a call reads at most
	// ([exec.MaxResponseBytes]), so a turn's [MaxRounds] fit a 200,000 token
	// context beside the prompt. A card keeps up to its own bound
	// separately; the model is handed a summary of it.
	ModelResultBytes = 16 << 10

	// HistoryMessages is how many earlier messages of the conversation a
	// turn reads: twelve, six exchanges, which carry a follow-up chain
	// ("now only engineering", "save that") at a few thousand tokens.
	// Older turns are named by count only.
	HistoryMessages = 12

	// HistoryRunMessages is how many messages of plan steps' browser runs
	// ride along inside that window without counting against it: six, the
	// newest run's question and closing words with room for the two before
	// it, so a follow-up reads what a run just said while a plan of many
	// browser steps never crowds the person's exchanges out.
	HistoryRunMessages = 6

	// RunningTurnsPerPerson is how many turns one person may have running
	// at once across their conversations: two, so one person never holds
	// the model's slots for everybody else. Past it: 429 assistant_busy.
	RunningTurnsPerPerson = 2

	// TurnsPerMinute and TurnBurst are one person's turn rate on this node:
	// twenty a minute with five at once, which nobody typing questions
	// reaches and a script looping on the route does at once.
	TurnsPerMinute = 20
	TurnBurst      = 5

	// StreamsPerPerson is how many turn streams one person may hold open on
	// a node at once: four, so two tabs each following a turn and a
	// reconnect overlapping the stream it replaces fit, while a script
	// opening thousands cannot hold a goroutine and a frame buffer for
	// each. Past it: 429 assistant_busy.
	StreamsPerPerson = 4

	// StreamOpensPerMinute and StreamOpenBurst are one person's stream
	// opens: sixty a minute with ten at once, on this node and across the
	// fleet's counter alike. A drawer opens one per turn and reconnects with
	// backoff; the bound is what keeps a loop on the route from unsealing an
	// ended turn's whole transcript on every request.
	StreamOpensPerMinute = 60
	StreamOpenBurst      = 10

	// NodeStreamOpensPerSecond and NodeStreamOpenBurst are every person's
	// stream opens on this node together.
	NodeStreamOpensPerSecond = 20
	NodeStreamOpenBurst      = 100

	// NodeTurnsPerSecond and NodeTurnBurst are every person's turns on this
	// node together: two a second with twenty at once. The model entry's
	// own slots are the real bound on what runs; this only stops a stampede
	// of starts from queueing more turns than those slots could serve in a
	// turn's lifetime.
	NodeTurnsPerSecond = 2
	NodeTurnBurst      = 20

	// GrantMargin is how long before its read grant expires a turn stops
	// sending requests: thirty seconds, so a call is never sent on a grant
	// that lapses while the route serves it, which would read as a refusal.
	GrantMargin = 30 * time.Second

	// TitleTimeout bounds the one model call that names a new
	// conversation: it is best effort and runs after the answer, so a slow
	// model costs a title, never the turn.
	TitleTimeout = 30 * time.Second

	// LedgerEvents and LedgerBytes bound the ledger a turn is told
	// ([ledger.told]): forty records in six kibibytes, about 1,500 tokens.
	// A goal plan of ten steps records about twenty-five (its card and two
	// revisions, a change's proposal per change step, each browser run's end
	// and each check), so forty hold such a plan whole with the changes
	// around it; a record is one line of about 150 bytes, which the bytes
	// bound holds forty of.
	LedgerEvents = 40
	LedgerBytes  = 6 << 10

	// LedgerStandingLines bounds the undated lines saying where the person
	// took each plan, newest plan first. A line runs to about 250 bytes, so
	// eight take at most a third of [LedgerBytes] and the newest dated
	// records always keep room; a conversation rarely works more plans.
	LedgerStandingLines = 8

	// RecallPageMessages, RecallPageBytes and RecallMessageBytes bound one
	// page of read_conversation: twenty messages, each cut at four
	// kibibytes (about a thousand tokens, room for a long answer), in eleven
	// kibibytes of words. Each message's fence and heading add up to about
	// 250 bytes, so a whole page stays inside the [ModelResultBytes] a tool
	// result is cut to, and its closing line saying where to read on is
	// never the part cut.
	RecallPageMessages = 20
	RecallPageBytes    = 11 << 10
	RecallMessageBytes = 4 << 10

	// SummaryBatch is how many messages past the history window a conversation
	// gathers before they are folded into its summary: a call every few turns.
	SummaryBatch = 8

	// SummaryTimeout bounds the summary call, best effort after the answer as
	// a title is; a longer read than a title's, so twice its time.
	SummaryTimeout = 60 * time.Second

	// summaryTextBytes bounds the summary's text, leaving room in the stored
	// record (assistantdomain.SummaryMaxBytes) for the apps beside it.
	summaryTextBytes = 3 << 10

	// summaryEntryBytes bounds each message the summary call reads.
	summaryEntryBytes = 2000

	// TitleMaxRunes bounds a conversation's title as the model writes it.
	TitleMaxRunes = 60

	// The stored bounds, from internal/assistantdomain.
	MessageMaxBytes = assistantdomain.MessageMaxBytes
	CardMaxBytes    = assistantdomain.CardMaxBytes
	ParkedMaxBytes  = assistantdomain.ParkedMaxBytes

	// CardMaxRows is the most rows one table card carries: a thousand, which
	// a person can still scroll and export, and well inside [CardMaxBytes]
	// for the narrow tables the catalogue builds.
	CardMaxRows = 1000

	// SubscriberFrames is the frame log's: how far a stream may fall behind.
	SubscriberFrames = live.SubscriberFrames

	// PersonBudgetScope is the scope a refusal of a person's OWN ceiling
	// (`assistant.token_budget`) names, beside "org" for the company's: the
	// engine's meter names it, the turn tells the person it is theirs, and
	// `budget_exhausted`'s detail carries it.
	PersonBudgetScope = "person"
)

// assistantHome is the per-person home a harness-backed model runs each of the
// person's rounds in (llm.WithSeat): `assistant:` and the first twelve hex
// digits of their id. A COLON, which no seat handle may carry (a seat handle
// is one segment, internal/iam), so a person's assistant home can never be a
// seat's, whatever a company names its seats; and per person rather than the
// shared home, so nothing one person's rounds leave on disk is in another's.
func assistantHome(person [16]byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, 0, len("assistant:")+12)
	out = append(out, "assistant:"...)
	for _, b := range person[:6] {
		out = append(out, hexdigits[b>>4], hexdigits[b&0x0f])
	}
	return string(out)
}
