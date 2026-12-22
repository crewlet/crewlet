package executor

import (
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT CODEX'S MEMORY SPENDS IS IN NO ROLLOUT: its two passes summarise earlier
// threads and write the memory beside the run, one under the run's own thread
// and one in a thread that keeps no session. The app-server logs every request
// it makes, theirs too, with its tokens (measured on 0.171.0), so what it logged
// and no rollout records is theirs.

// codexRequestLog is the server's log filter for those lines, at the one of
// Codex's two telemetry targets that names no account, prompt or output. A
// failed request's line holds the provider's error there, which may quote the
// request, so no line is ever handed on: [codexRequestLines] takes numbers, an
// id and a model's name out of the ones that succeeded.
const codexRequestLog = "codex_otel.trace_safe=info"

// codexRequestEvent is the type of the line a run's script writes for each
// request the app-server logged: accepted, with no tokens, or answered, with them.
const codexRequestEvent = "crewlet.codex_request"

// codexRequestLines prints a [codexRequestEvent] for each line of the server's
// log that is one, by its place among the line's own keys, and nothing else of it.
var codexRequestLines = func() string {
	const (
		head = `s/` + codexRecordOpens + `"event\.name":"`
		asks = `.*"conversation\.id":"\([^"]*\)".*"model":"\([^"]*\)","slug":.*"target":"codex_otel\.trace_safe".*/`
		line = `{"type":"` + codexRequestEvent + `","thread_id":"%s","model":"%s"%s}/p`
	)
	return head + `codex\.sse_event","event\.kind":"response\.completed","input_token_count":"\([0-9]*\)",` +
		`"output_token_count":"\([0-9]*\)","cached_token_count":\([0-9]*\),"cache_write_token_count":\([0-9]*\),` +
		asks + fmt.Sprintf(line, `\5`, `\6`, `,"tokens":{"input_tokens":\1,"output_tokens":\2,`+
		`"cached_input_tokens":\3,"cache_write_input_tokens":\4}`) + "\n" +
		head + `codex\.api_request",.*"http\.response\.status_code":2[0-9][0-9],.*"endpoint":"\/responses"` +
		asks + fmt.Sprintf(line, `\1`, `\2`, "") + "\n" +
		head + `codex\.websocket_request",.*"success":"true"` + asks + fmt.Sprintf(line, `\1`, `\2`, "")
}()

// codexAskedRead is the part of `finish` that writes them.
func codexAskedRead(paths Paths) string {
	log := shellword.Quote(paths.CodexServerLog())
	return `! crplain ` + log + ` || sed -n ` + shellword.Quote(codexRequestLines) + ` ` + log + " 2> /dev/null\n"
}

// codexLoggedReply is a reply by its thread and what it spent, all that the server's
// line and the rollout's record of one share.
type codexLoggedReply struct {
	thread string
	tokens codexTokens
}

// codexAsker is a thread and the model it asked.
type codexAsker struct{ thread, model string }

// codexAsked is the requests the app-server logged, less those a rollout
// records.
type codexAsked struct {
	// replies is the logged replies of each kind less the recorded ones, in
	// whichever order the two came.
	replies map[codexLoggedReply]int
	// open is each asker's accepted requests less its replies, and recorded the
	// threads a rollout records a reply of.
	open     map[codexAsker]int
	recorded map[string]bool
}

// logged takes one [codexRequestEvent].
func (a *codexAsked) logged(ev codexEvent) {
	asker := codexAsker{ev.ThreadID, ev.Model}
	if a.open == nil {
		a.open = map[codexAsker]int{}
	}
	if ev.Tokens == nil {
		a.open[asker]++
		return
	}
	a.open[asker]--
	a.count(ev.ThreadID, *ev.Tokens, 1)
}

// record takes one rollout line, of the run's thread or a sub-agent's.
func (a *codexAsked) record(line []byte) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			ThreadID   string       `json:"thread_id"`
			ResponseID string       `json:"response_id"`
			Usage      *codexTokens `json:"usage"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "token_usage_record" || ev.Payload.ResponseID == "" ||
		ev.Payload.Usage == nil {
		return
	}
	if a.recorded == nil {
		a.recorded = map[string]bool{}
	}
	a.recorded[ev.Payload.ThreadID] = true
	a.count(ev.Payload.ThreadID, *ev.Payload.Usage, -1)
}

// count adds n replies of thread that spent tokens.
func (a *codexAsked) count(thread string, tokens codexTokens, n int) {
	if a.replies == nil {
		a.replies = map[codexLoggedReply]int{}
	}
	a.replies[codexLoggedReply{thread, codexTokens{Input: tokens.Input, CachedInput: tokens.CachedInput,
		CacheWriteInput: tokens.CacheWriteInput, Output: tokens.Output}}] += n
}

// unrecorded is what the replies no rollout records spent, and false for none.
func (a *codexAsked) unrecorded() (codexTokens, bool) {
	var sum codexTokens
	any := false
	for reply, n := range a.replies {
		for ; n > 0; n-- {
			sum, any = sum.plus(reply.tokens), true
		}
	}
	return sum, any
}

// unanswered reports whether a request of the memory's was accepted and its
// reply never came: one of another thread than the run's own and its
// sub-agents', or of another model than the run's. ONE OF THE RUN'S MODEL ON ITS
// OWN THREAD IS NOT TOLD from the warm-up request Codex sends there over a
// WebSocket, which it logs no reply of and nobody bills.
func (a *codexAsked) unanswered(thread, model string) bool {
	for asker, n := range a.open {
		own := asker.thread == thread && asker.model == model || asker.thread != thread && a.recorded[asker.thread]
		if n > 0 && !own {
			return true
		}
	}
	return false
}
