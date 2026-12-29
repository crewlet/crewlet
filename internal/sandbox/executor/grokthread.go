package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A Grok Build take's RECEIPT (ADR-0177's hook receipts, measured on 2.0.15):
// the session's record (its store, as the helper exports it) keeps each hook
// answer Grok handed its model whole: a PostToolUse or PostToolUseFailure
// answer at the end of the call's result, as a system reminder naming the
// run's hook, and a Stop block as a prompt of the stop hook's feedback. A take
// is held where its token ends such an answer and a model's answer follows
// it: the request that carried it completed. A hook Grok killed, or cut past
// its 10,000 characters ([grokContextChars]), hands its token to no one.

var (
	_ mainThreadHarness = Grok{}
	_ threadHarness     = Grok{}
)

// threadTraits is what a Grok Build run's main-thread read settles: its hooks'
// receipts and its newest summary, read off the session's record. It counts
// nothing.
func (Grok) threadTraits() sandbox.ThreadTraits {
	return sandbox.ThreadTraits{Reads: true, Receipts: true, Summaries: true}
}

// readMainThread answers the receipts of the takes ask asks: held where the
// record shows each delivered and sent; absent where the job is over and it
// does not; undecided otherwise. The same walk reads its newest summary.
func (Grok) readMainThread(ctx context.Context, box sandbox.Sandbox, paths Paths,
	ask sandbox.MainThreadAsk) sandbox.MainThreadReading {

	var reading sandbox.MainThreadReading
	var large passBudget
	defer large.release()
	var summary *summaryRead
	if ask.Summary {
		if why := summaryReleaseWhy(ask.Release, grokSupported()); why != "" {
			reading.Summary = summaryUnread(why)
		} else {
			summary = &summaryRead{claim: newSummaryClaim(ctx, &large)}
		}
	}
	if len(ask.Takes) == 0 && summary == nil {
		return reading
	}
	undecided := func(why string) sandbox.MainThreadReading {
		if len(ask.Takes) > 0 {
			reading.Receipts = sandbox.TakeReceipts{Why: why}
		}
		if summary != nil {
			reading.Summary = summaryUnread(why)
		}
		return reading
	}
	if !sandbox.ValidSessionID(ask.Session) {
		return undecided(fmt.Sprintf("the run's Grok Build session %q is no session id its record is named by",
			ask.Session))
	}
	out := paths.GrokRecord() + ".read"
	if err := execOK(ctx, box, grokNode(paths)+fmt.Sprintf(`[ -n "$gn" ] || { echo "this box holds no node of Grok Build's runtime" >&2; exit 1; }; "$gn" --no-warnings %s export %s %s`,
		shellword.Quote(paths.GrokHelper()), shellword.Quote(paths.GrokSessions()+"/"+ask.Session+"/session.sqlite"),
		shellword.Quote(out)), "exporting the run's Grok Build session"); err != nil {
		return undecided("the run's Grok Build session could not be read: " + err.Error())
	}
	record, err := box.OpenFile(ctx, out)
	if err != nil {
		return undecided(fmt.Sprintf("the run's Grok Build session %s has no record in the box: %v", ask.Session, err))
	}
	held, err := grokHeld(ctx, record, sessionNonce(ask.Session), summary)
	_ = record.Close()
	if err != nil {
		return undecided("the run's session record could not be read whole: " + err.Error())
	}
	if summary != nil {
		reading.Summary = summary.reading()
	}
	if len(ask.Takes) == 0 {
		return reading
	}
	var receipts sandbox.TakeReceipts
	for _, asked := range ask.Takes {
		calls, isHeld := held[claudeTakeToken(asked.Take)]
		switch {
		case isHeld:
			receipts.Held = append(receipts.Held, asked.Take)
			if calls > 0 {
				if receipts.CallsSince == nil {
					receipts.CallsSince = map[string]int{}
				}
				receipts.CallsSince[asked.Take] = calls
			}
		case ask.Ended:
			receipts.Absent = append(receipts.Absent, asked.Take)
		}
	}
	if len(receipts.Held) == 0 && len(receipts.Absent) == 0 {
		receipts.Why = "the run's session record does not show the takes yet, and its job is not over"
	}
	reading.Receipts = receipts
	return reading
}

// grokRecordLine is one message of a session's record as the helper exports
// it (grok_helper.mjs): Cursor's ConversationHistory shape, the transcript's
// ([Grok.transcript]), one of its three members set; Hook names the event of
// a hook's answer the helper took out of the message that carried it, and
// Take the take token that ended it; Own says Grok wrote the prompt itself.
type grokRecordLine struct {
	Hook      string       `json:"hook"`
	Take      string       `json:"take"`
	Own       bool         `json:"own"`
	User      *grokMessage `json:"user"`
	Assistant *grokMessage `json:"assistant"`
	Tool      *grokMessage `json:"tool"`
}

// grokMessage is a message's content, its parts.
type grokMessage struct {
	Content []grokPart `json:"content"`
	// ToolCallID is the call a tool's message answers.
	ToolCallID string `json:"toolCallId"`
	// IsError says the call was answered as an error: refused by its server, or
	// failed by Grok Build itself.
	IsError bool `json:"isError"`
}

// failed reports whether a tool's message is no answer of a call that surely ran:
// one marked an error, Grok Build's own failure of it ([grokFailedCall]), or the
// bridge's word that it was not run ([grokUnrunCall]), whatever its mark.
func (m *grokMessage) failed() bool {
	return m.IsError || slices.ContainsFunc(m.Content, func(p grokPart) bool {
		return strings.HasPrefix(p.words(), grokFailedCall) || strings.Contains(p.words(), grokUnrunCall)
	})
}

// grokPart is one part of a message's content: its text, or a call.
type grokPart struct {
	Text *struct {
		Text string `json:"text"`
	} `json:"text"`
	ToolCall *struct {
		ID   string `json:"toolCallId"`
		Name string `json:"toolName"`
	} `json:"toolCall"`
}

// words is a part's text, "" for none.
func (p grokPart) words() string {
	if p.Text == nil {
		return ""
	}
	return p.Text.Text
}

// grokSummaryOpen opens the message a compaction leaves in the record in the
// place of what it summarised (measured on 2.0.15).
const grokSummaryOpen = "[Previous conversation summary]: "

// grokFeedbackOpen opens the prompt a Stop hook that blocked leaves in the
// record, as the helper exports one that is no note hook's: no brief, though a
// person's hook wrote it.
const grokFeedbackOpen = "Stop hook feedback:"

// grokBridged reports whether name is a tool the run reached through the bridge, as
// Grok Build names it: `<server>_<nonce>__<tool>` ([grokServerName]). EVERY SERVER
// OF THE RUN'S IS THE BRIDGE'S, the seat's own MCP servers served apart beside
// `crewlet`, so an answer posted through one of those is a call it logged too. Under
// nonce alone, the session's own: a server the home or a checkout brings holds none.
func grokBridged(name, nonce string) bool {
	server, tool, ok := strings.Cut(name, "__")
	return ok && tool != "" && nonce != "" && strings.HasSuffix(server, "_"+nonce)
}

// grokFailedCall opens the result Grok Build records of a call it failed itself
// (`Error: MCP error -32001: Request timed out`, notes.record.jsonl): one that
// may never have reached its server.
const grokFailedCall = "Error: "

// grokUnrunCall is what every answer of the bridge to a call it did not log says
// (internal/api/mcpbridge's TestEveryUnloggedAnswerSaysTheCallWasNotRun). A real
// answer that says it too is not counted, which only dates the note later.
const grokUnrunCall = "was not run"

// grokHeld is the take tokens r, a session's record, shows held, as the receipt
// above says, each with how many calls the replies after it made that the run's
// bridge ([grokBridged]) certainly logged, the record holding no time
// ([sandbox.TakeReceipts.CallsSince]): a call answered, and NEVER ONE REFUSED,
// though the bridge logs most of those: it logs none reaching an opening that ended
// or one it could not record, and one counted that the log does not hold would date
// the note a call too early. It reads its newest compaction summary into summary
// where that is not nil, against its claim on the box read's budget. A line it cannot
// read (no message, or past [maxLineBytes] with a later line after it) makes the
// reading fail, since it may be the one that held or dropped a take, or the
// newest summary; one past the bound last held none, as no answer follows it.
func grokHeld(ctx context.Context, r io.Reader, nonce string, summary *summaryRead) (map[string]int, error) {
	held, pending := map[string]int{}, map[string]bool{}
	// asked is the takes held as each bridged call still unanswered was made.
	asked := map[string][]string{}
	var unread error
	n := 0
	err := readLines(bufio.NewReaderSize(r, lineChunkBytes), maxLineBytes, func(line []byte) error {
		n++
		if err := ctx.Err(); err != nil {
			return err
		}
		if unread != nil {
			return unread
		}
		if len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		var l grokRecordLine
		if json.Unmarshal(line, &l) != nil || l.User == nil && l.Assistant == nil && l.Tool == nil {
			return fmt.Errorf("line %d is not a message Grok Build records", n)
		}
		switch {
		case l.User != nil && l.Hook != "":
			if museIsToken(l.Take) {
				pending[l.Take] = true
			}
		case l.User != nil:
			for _, p := range l.User.Content {
				if s, ok := strings.CutPrefix(p.words(), grokSummaryOpen); ok && summary != nil &&
					!summary.waitFailed(summary.claim) {
					summary.take(s)
				}
			}
		case l.Assistant != nil:
			for token := range pending {
				if _, already := held[token]; !already {
					held[token] = 0
				}
			}
			clear(pending)
			for _, p := range l.Assistant.Content {
				if p.ToolCall != nil && grokBridged(p.ToolCall.Name, nonce) {
					asked[p.ToolCall.ID] = slices.Collect(maps.Keys(held))
				}
			}
		case l.Tool != nil:
			if since, ok := asked[l.Tool.ToolCallID]; ok && !l.Tool.failed() {
				for _, token := range since {
					held[token]++
				}
			}
			delete(asked, l.Tool.ToolCallID)
		}
		return nil
	}, func(size int64) error {
		n++
		unread = fmt.Errorf("line %d is %d bytes, past the %d read of a line", n, size, maxLineBytes)
		return nil
	})
	if err != nil {
		return nil, summary.failedBy(err)
	}
	return held, nil
}
