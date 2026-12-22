package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// An Antigravity CLI run takes its notes through HOOKS in its run directory's
// `.agents/hooks.json` (ADR-0177's hook channel, measured on 1.5.30):
// PreInvocation before each model request, whose `injectSteps` system message
// reaches that request after the step's results, and Stop, whose `continue`
// makes the run go on for one more request with the reason as a system
// message. Each runs the note helper once per firing (internal/notehelper,
// -adapter agy-hook), which takes over the bridge's steer_take. 1.5.30 reads a
// hook's answer strictly, so the answer holds its own keys alone and the
// take's token rides in its text. The record keeps
// each message whole, and the token is read off it ([agyHeld]).

// AgySteerInstruction is the standing instruction about notes an Antigravity
// CLI run is given, saying where its harness puts one (measured on 1.5.30).
const AgySteerInstruction = steerInstructionHead +
	"Antigravity CLI adds it to the conversation as a system message: before your next step, after the " +
	"results of your tool calls, and, as you are about to finish, after \"Stop hook blocked " +
	"termination:\". It ends with a token of Crewlet's own in square brackets, which is no part of the " +
	"note. " + steerInstructionTail

// NoteInstruction is a run's instruction about notes ([noteReader]).
func (AntigravityCLI) NoteInstruction() string { return AgySteerInstruction }

var (
	_ hookDelivery      = AntigravityCLI{}
	_ noteReader        = AntigravityCLI{}
	_ mainThreadHarness = AntigravityCLI{}
	_ threadHarness     = AntigravityCLI{}
)

// agyMessageBudget is the most UTF-16 units one hook answer's message carries:
// Claude Code's context ceiling ([ClaudeContextBudget]), its notes' room
// everywhere. 1.5.30 kept a system message of 40,000 characters whole and cut
// one of 60,000 (measured), and the clone hook's message shares that room
// ([agyFiringLimit]).
var agyMessageBudget = ClaudeContextBudget

// notesThatFit is how many of messages, from the first, one answer carries
// within [agyMessageBudget]: at least one.
func (AntigravityCLI) notesThatFit(messages []string) int {
	total := 0
	for i, msg := range messages {
		size := UTF16Len(msg)
		if i > 0 {
			size += UTF16Len(claudeNoteSeparator)
		}
		if i > 0 && total+size > agyMessageBudget {
			return i
		}
		total += size
	}
	return len(messages)
}

// roomBeside is how many UTF-16 units one answer has left for a second
// message once it carries first.
func (AntigravityCLI) roomBeside(first string) int {
	return agyMessageBudget - UTF16Len(first) - UTF16Len(claudeNoteSeparator)
}

// hookAnswer is the answer to a hook at event, the bridge's boundary, handing
// notes under take: their messages, then take's token, as a PreInvocation's
// injected system message between steps, or as a Stop hook's reason to go on
// at the finish; and the token in [museTakeField], which the note helper
// takes out and writes on the hook's stderr. Empty for none.
func (AntigravityCLI) hookAnswer(event, take string, notes []HookNote) string {
	if len(notes) == 0 {
		return ""
	}
	messages := make([]string, len(notes))
	for i, n := range notes {
		messages[i] = n.Message
	}
	token := claudeTakeToken(take)
	text := museJSONString(strings.Join(messages, claudeNoteSeparator) + claudeNoteSeparator + token)
	field := `{"` + museTakeField + `":` + museJSONString(token)
	switch event {
	case claudeEventToolBatch:
		return field + `,"injectSteps":[{"systemMessage":{"systemMessage":` + text + `}}]}`
	case claudeEventFinish:
		return field + `,"decision":"continue","reason":` + text + `}`
	}
	return ""
}

// threadTraits is what a run's main-thread read settles: its hooks' receipts,
// read off the conversation's record. It counts nothing and reads no summary.
func (AntigravityCLI) threadTraits() sandbox.ThreadTraits {
	return sandbox.ThreadTraits{Reads: true, Receipts: true}
}

// readMainThread answers the receipts of the takes ask asks: held where the
// record shows each delivered and answered; absent where the job is over and
// it does not; undecided otherwise.
func (AntigravityCLI) readMainThread(ctx context.Context, box sandbox.Sandbox, paths Paths,
	ask sandbox.MainThreadAsk) sandbox.MainThreadReading {

	var reading sandbox.MainThreadReading
	if len(ask.Takes) == 0 {
		return reading
	}
	undecided := func(why string) sandbox.MainThreadReading {
		reading.Receipts = sandbox.TakeReceipts{Why: why}
		return reading
	}
	if !sandbox.ValidSessionID(ask.Session) || strings.ContainsAny(ask.Session, "./") {
		return undecided(fmt.Sprintf("the run's conversation %q is no id its record is named by", ask.Session))
	}
	record, err := box.OpenFile(ctx, paths.AgyBrain()+"/"+ask.Session+"/.system_generated/logs/transcript.jsonl")
	if err != nil {
		return undecided(fmt.Sprintf("the run's conversation %s has no record in the box: %v", ask.Session, err))
	}
	held, err := agyHeld(ctx, record)
	_ = record.Close()
	if err != nil {
		return undecided("the run's conversation record could not be read whole: " + err.Error())
	}
	var receipts sandbox.TakeReceipts
	for _, asked := range ask.Takes {
		switch {
		case held[claudeTakeToken(asked.Take)]:
			receipts.Held = append(receipts.Held, asked.Take)
			receipts.Saw(asked.Take, asked.At)
		case ask.Ended:
			receipts.Absent = append(receipts.Absent, asked.Take)
		}
	}
	if len(receipts.Held) == 0 && len(receipts.Absent) == 0 {
		receipts.Why = "the run's conversation record does not show the takes yet, and its job is not over"
	}
	reading.Receipts = receipts
	return reading
}

// agyRecordStep is the part of a record's step [agyHeld] reads.
type agyRecordStep struct {
	Type    string `json:"type"`
	Content string `json:"content"`
}

// agyHeld is the take tokens r, a conversation's record, shows held: one that
// ends a hook's system message, once a response follows it, the request that
// carried it answered. A line it cannot read (no step, or past [maxLineBytes]
// with a later line after it) fails the reading, since it may be the one that
// held a take; one past the bound last held none, as no response follows it.
func agyHeld(ctx context.Context, r io.Reader) (map[string]bool, error) {
	held, pending := map[string]bool{}, map[string]bool{}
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
		if len(strings.TrimSpace(string(line))) == 0 {
			return nil
		}
		var s agyRecordStep
		if json.Unmarshal(line, &s) != nil || s.Type == "" {
			return fmt.Errorf("line %d is not a step Antigravity CLI records", n)
		}
		switch s.Type {
		case agyStepSystem:
			inner := agyHookText(s.Content)
			if at := strings.LastIndex(inner, claudeTakePrefix); at >= 0 && museIsToken(inner[at:]) {
				pending[inner[at:]] = true
			}
		case agyStepResponse:
			for token := range pending {
				held[token] = true
			}
			clear(pending)
		}
		return nil
	}, func(size int64) error {
		n++
		unread = fmt.Errorf("line %d is %d bytes, past the %d read of a line", n, size, maxLineBytes)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return held, nil
}
