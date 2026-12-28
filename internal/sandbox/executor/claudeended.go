package executor

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT A STOPPED CLAUDE CODE RUN SPENT is in its session's own record alone. A
// run stopped at work prints no result, whose figures state its spend, and its
// stream's lines state each answer's usage as it began. But Claude Code saves
// its session's totals as it exits, a stop's signal included (`cost-state`), and
// writes an `api-request` as it sends each request and an `assistant` line once
// it is answered (measured on 2.1.310, 2.1.322 and 2.1.330). WHAT A RUN ASKS ONCE
// ITS RESULT IS PRINTED is in those totals alone too. So a run's script hands the
// decoder the totals the run began and ended with ([claudeTotalsEvent]), marks a
// request left with no answer ([unansweredMark]), and marks a run whose memory
// selector ran ([claudeMemoryEvent]).

// claudeTotalsEvent is the type of the line a run's script adds with the
// `cost-state` its session held as the run began, null for none, and the one the
// run wrote: a continued session's totals go on from the last
// ([claudeTotalsRestored]), so the run's own spend is the second less the first.
const claudeTotalsEvent = "crewlet.claude_totals"

// claudeTotalsRead defines, for a run's script, cstate, the last `cost-state` of
// the session record $1, nothing where it holds none. A RECORD THERE AND UNREAD
// IS NO SESSION WITHOUT TOTALS: cstate then prints a string, which
// [claudeEvents.totals] reads as neither, or a continued run would be charged
// all its session spent before it.
const claudeTotalsRead = unreadRecordShell + `cstate() { if crplain "$1"; then grep -a '^{"type":"cost-state",' "$1" 2> /dev/null | tail -n 1; elif crthere "$1"; then echo '"unread"'; fi; }
`

// claudeTotalsBefore is the part of a run's script that keeps, as cb, the last
// totals of the session it runs in (s), just before its harness starts, and
// what its memory selector's mark starts from ([claudeMemoryBefore]): until it
// has (ct), nothing the record holds is the run's.
func claudeTotalsBefore(paths Paths) string {
	return `cb=$(cstate ` + claudeSessionFile(paths) + "); " + claudeMemoryBefore(paths) + "; ct=1\n"
}

// claudeSessionFile is the path of the run's session record (s), as shell.
func claudeSessionFile(paths Paths) string {
	return shellword.Quote(paths.ClaudeConfigDir()+"/projects/"+claudeProjectDir) + `/"$s".jsonl`
}

// claudeEndedRead is the part of a run's script that reads, once its harness is
// over, the session's record and its subagents', each only where the run wrote it:
// the totals it ended with, and each request left with no answer.
func claudeEndedRead(paths Paths) string {
	main := claudeSessionFile(paths)
	return `[ -n "${ct-}" ] || return 0
ca=$(cstate ` + main + `); [ -z "$ca" ] || [ "$ca" = "$cb" ] && [ "$ca" != '"unread"' ] || printf '\n{"type":"` + claudeTotalsEvent +
		`","before":%s,"after":%s}\n' "${cb:-null}" "$ca"
! cmselected || printf '\n{"type":"` + claudeMemoryEvent + `"}\n'
find ` + main + ` ` + shellword.Quote(paths.ClaudeConfigDir()+"/projects/"+claudeProjectDir) + `/"$s"/subagents -name '*.jsonl' -newer ` +
		shellword.Quote(paths.SessionRecord()) + ` 2> /dev/null | while IFS= read -r cf; do if crplain "$cf"; then ` +
		claudeUnanswered + ` < "$cf"; else printf '\n%s\n' '` + lostUnreadMark + `'; fi; done`
}

// claudeUnanswered reads one agent's session record for a request with no answer
// when it ends ([openRequestRead]). One a status refused is closed by its
// `api_error`, until Claude Code asks again, with an `api-request` of its own.
var claudeUnanswered = openRequestRead(`/^[{]"type":"api-request",/`,
	`/"type":"assistant"/ || /"type":"system","subtype":"api_error"/ && /"status":[45]/`)

// totals reads a [claudeTotalsEvent] line: what the run spent by its session's
// own totals, kept only where both read and no figure went down, and said unread
// otherwise ([claudeEvents.figureGap]).
func (d *claudeEvents) totals(line []byte) {
	d.totalsUnread = true
	var ev struct {
		Before claudeState `json:"before"`
		After  claudeState `json:"after"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.After.ModelUsage == nil {
		return
	}
	before, _, err := claudeResult{SinceLastResult: ev.Before.ModelUsage}.sinceLastResult()
	if err != nil {
		return
	}
	after, _, err := claudeResult{SinceLastResult: ev.After.ModelUsage}.sinceLastResult()
	if err != nil {
		return
	}
	var own runSpend
	for name, was := range before {
		if _, ok := after[name]; !ok && was != (claudeModelUsage{}) {
			return
		}
	}
	for name, m := range after {
		was := before[name]
		spent := runSpend{input: m.InputTokens - was.InputTokens, cacheRead: m.CacheReadInputTokens - was.CacheReadInputTokens,
			cacheWrite: m.CacheCreationInputTokens - was.CacheCreationInputTokens, output: m.OutputTokens - was.OutputTokens}
		if min(spent.input, spent.cacheRead, spent.cacheWrite, spent.output) < 0 {
			return
		}
		own.input += spent.input
		own.cacheRead += spent.cacheRead
		own.cacheWrite += spent.cacheWrite
		own.output += spent.output
	}
	own.costUSD = max(0, ev.After.TotalCostUSD-ev.Before.TotalCostUSD)
	d.saved, d.totalsUnread = &own, false
}

// claudeState is a session record's `cost-state`: the session's spend.
type claudeState struct {
	ModelUsage   json.RawMessage `json:"modelUsage"`
	TotalCostUSD float64         `json:"totalCostUSD"`
}
