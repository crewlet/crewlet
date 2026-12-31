package executor

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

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
// request the app-server logged: accepted, with no tokens; answered, with them;
// or answered and ended incomplete, whose tokens Codex states in the rollout
// alone.
const codexRequestEvent = "crewlet.codex_request"

// codexRequestsEvent opens what a run's script reads of its replies, off the
// rollouts and the log: A READING CUT BY AN END IS MADE AGAIN, from the start, and
// this one takes the place of what the cut one had counted.
const codexRequestsEvent = "crewlet.codex_requests"

// codexRequestsOpen writes it, on a line of its own whatever stands before.
func codexRequestsOpen() string { return `printf '\n{"type":"` + codexRequestsEvent + `"}\n'` + "\n" }

// codexLoggedEvent opens what it reads of the log, which is read whole each time:
// the new reading takes the place of the last one, the rollouts' standing. A log
// that is not there to read again leaves the last one.
const codexLoggedEvent = "crewlet.codex_logged"

// codexRequestLines prints a [codexRequestEvent] for each line of the server's
// log that is one, by its place among the line's own keys, and nothing else of it.
func codexRequestLines() string {
	const (
		head = `s/` + codexRecordOpens + `"event\.name":"`
		asks = `.*"conversation\.id":"\([^"]*\)".*"model":"\([^"]*\)","slug":.*"target":"codex_otel\.trace_safe".*/`
		line = `{"type":"` + codexRequestEvent + `","thread_id":"%s","model":"%s"%s}/p`
	)
	return head + `codex\.sse_event","event\.kind":"response\.completed","input_token_count":"\([0-9]*\)",` +
		`"output_token_count":"\([0-9]*\)","cached_token_count":\([0-9]*\),"cache_write_token_count":\([0-9]*\),` +
		asks + fmt.Sprintf(line, `\5`, `\6`, `,"tokens":{"input_tokens":\1,"output_tokens":\2,`+
		`"cached_input_tokens":\3,"cache_write_input_tokens":\4}`) + "\n" +
		head + `codex\.sse_event","event\.kind":"response\.completed","error\.message":"Incomplete response returned, reason: ` +
		asks + fmt.Sprintf(line, `\1`, `\2`, `,"incomplete":true`) + "\n" +
		head + `codex\.api_request",.*"http\.response\.status_code":2[0-9][0-9],.*"endpoint":"\/responses"` +
		asks + fmt.Sprintf(line, `\1`, `\2`, "") + "\n" +
		head + `codex\.websocket_request",.*"success":"true"` + asks + fmt.Sprintf(line, `\1`, `\2`, "")
}

// codexAskedRead is the part of `finish` that writes them.
func codexAskedRead(paths Paths) string {
	log := shellword.Quote(paths.CodexServerLog())
	return `! crplain ` + log + ` || { printf '\n{"type":"` + codexLoggedEvent + `"}\n'; sed -n ` +
		shellword.Quote(codexRequestLines()) + ` ` + log + " 2> /dev/null; }\n"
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
	// answered is the logged replies of each kind, and kept the recorded ones.
	answered, kept map[codexLoggedReply]int
	// open is each asker's accepted requests less its replies, and recorded the
	// threads a rollout records a reply of.
	open     map[codexAsker]int
	recorded map[string]bool
	// incomplete is each thread's replies the log states no tokens of: one
	// explains a recorded reply the log seems to lack, and one no rollout
	// records stays open.
	incomplete map[string]int
}

// relogged forgets what the log said, which is about to be read again.
func (a *codexAsked) relogged() { a.answered, a.open, a.incomplete = nil, nil, nil }

// replies is the logged replies of each kind less the recorded ones.
func (a *codexAsked) replies() map[codexLoggedReply]int {
	less := map[codexLoggedReply]int{}
	maps.Copy(less, a.answered)
	for reply, n := range a.kept {
		less[reply] -= n
	}
	return less
}

// logged takes one [codexRequestEvent].
func (a *codexAsked) logged(ev codexEvent) {
	asker := codexAsker{ev.ThreadID, ev.Model}
	if a.open == nil {
		a.open = map[codexAsker]int{}
	}
	if ev.Incomplete {
		if a.incomplete == nil {
			a.incomplete = map[string]int{}
		}
		a.incomplete[ev.ThreadID]++
		return
	}
	if ev.Tokens == nil {
		a.open[asker]++
		return
	}
	a.open[asker]--
	countReply(&a.answered, ev.ThreadID, *ev.Tokens)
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
	countReply(&a.kept, ev.Payload.ThreadID, *ev.Payload.Usage)
}

// countReply adds to replies one of thread that spent tokens.
func countReply(replies *map[codexLoggedReply]int, thread string, tokens codexTokens) {
	if *replies == nil {
		*replies = map[codexLoggedReply]int{}
	}
	(*replies)[codexLoggedReply{thread, codexTokens{Input: tokens.Input, CachedInput: tokens.CachedInput,
		CacheWriteInput: tokens.CacheWriteInput, Output: tokens.Output}}]++
}

// doubted reports whether a rollout records a reply the server's log has none
// of, nor says ended incomplete, so that the two do not state replies alike, and
// whether the log holds one on such a reply's own thread that no rollout has:
// then a reply may be there twice, in two forms.
func (a *codexAsked) doubted() (unlogged, twice bool) {
	missing, replies := map[string]int{}, a.replies()
	for reply, n := range replies {
		missing[reply.thread] += max(-n, 0)
	}
	for reply, n := range replies {
		doubt := missing[reply.thread] > a.incomplete[reply.thread]
		unlogged, twice = unlogged || doubt, twice || doubt && n > 0
	}
	return unlogged, twice
}

// unrecorded is what the replies no rollout records spent, and false for none,
// or where one may be the run's own, recorded in another form: IN DOUBT THE
// ROLLOUTS ALONE ARE CHARGED, never a reply twice.
func (a *codexAsked) unrecorded() (codexTokens, bool) {
	var sum codexTokens
	if unlogged, _ := a.doubted(); unlogged {
		return sum, false
	}
	any := false
	for reply, n := range a.replies() {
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

// uncounted reports whether something the memory asked for may be charged to
// nobody, memory whether the run kept one: a request left unanswered, or a log
// that does not state replies as the rollouts do. THE RUN'S OWN REPLIES TELL
// THAT, being in both wherever Codex's log still reads. A run without a memory
// is marked only where its log holds a reply it may owe.
func (a *codexAsked) uncounted(thread, model string, memory bool) bool {
	unlogged, twice := a.doubted()
	return twice || memory && (unlogged || a.unanswered(thread, model))
}

// codexKeepsMemory reports whether this build has Codex keep its own memory: whether its launch
// leaves the feature on, whatever else of the harness's is the seat's.
func codexKeepsMemory() bool {
	return !slices.ContainsFunc(harnessMemory[CodexName].Pins, func(p memoryPin) bool { return p.Off })
}
