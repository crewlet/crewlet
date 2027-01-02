package executor

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeStoppedEvent is the type of the line a run's script adds after its
// sessions ([openCodeUsageEvent]) for each of them that was stopped at work:
// the session's id and the page of its message list holding its newest
// request ([openCodeStoppedPages]). Never printed by OpenCode, as
// [openCodeUsageEvent].
const openCodeStoppedEvent = "crewlet.stopped"

// openCodeInterrupted is a session's outcome where its work was interrupted.
const openCodeInterrupted = "interrupted"

// stopped reports whether the session was stopped at work: interrupted, or
// begun again and not settled since, as a client killed before its sessions
// settled leaves it. The client an end tells to go leaves only once every
// session of the run has settled, a subagent's too (measured on 2.3.2, each of
// nine ended runs), so its exit is the script's signal to read them.
func (t openCodeTotals) stopped() bool {
	return t.Outcome == openCodeInterrupted || t.Time.Busy > t.Time.Idle
}

// openCodeStoppedIDs reads, from a `session.list` answer on stdin, the ids of
// the run's sessions ($sid and every one under it) that were stopped
// ([openCodeTotals.stopped]), one a line. As text, since a box may have no
// JSON parser: broken at each `{`, a session's own keys stand at a line's
// start or after a comma, and a quote inside a title is escaped, so no title
// is read as a key. One it misses has no page, and so marks the run
// ([openCodeEvents.cutShort]).
const openCodeStoppedIDs = `{ LC_ALL=C tr '{' '\n' | LC_ALL=C awk -v run="$sid" '` +
	`function at(k, i, v) { i = index($0, k); if (!i) return ""; v = substr($0, i + length(k)); sub(/[",}].*/, "", v); return v } ` +
	`/^"id":"ses_/ { n++; id[n] = at("\"id\":\"") } ` +
	`n { p = at("\"parentID\":\""); if (p != "") up[n] = p; ` +
	`if (index($0, "\"outcome\":\"` + openCodeInterrupted + `\"") || at("\"busy\":") + 0 > at("\"idle\":") + 0) halted[n] = 1 } ` +
	`END { tree[run] = 1; do { more = 0; for (i = 1; i <= n; i++) if (!(id[i] in tree) && (up[i] in tree)) { tree[id[i]] = 1; more = 1 } } while (more); ` +
	`for (i = 1; i <= n; i++) if (halted[i] && (id[i] in tree)) print id[i] }'; }`

// openCodeStoppedPages is the script's read of WHAT A STOPPED SESSION'S NEWEST
// REQUEST STATED, from the sessions' list in ans, over which it writes its own
// answers: one page a session, its newest assistant message, printed as a line
// ([openCodeStoppedEvent]). A request in flight when its session is stopped
// reaches no total, and its message holds no tokens, though the provider may
// bill it; a session stopped in a tool call has all its requests' tokens
// (measured on 2.3.2, testdata/opencode/2.3.2/ended).
//
// THE PAGES SHARE THE LIST CALL'S BOUND, read from ud, so the end's path is no
// longer for them ([openCodeEndPath]), and one that fails ends the asking. Held
// in all to [openCodeContextBytes], as the context's pages are. A session with
// no page is the engine's to mark.
func openCodeStoppedPages(ans string, times openCodeTimes) string {
	return fmt.Sprintf(`uleft=%[3]d; for us in $(%[4]s < %[1]s); do `+
		`crewlet_since ud; ur=$(( %[2]d - ce )); [ "$ur" -ge 1 ] || break; `+
		`bounded report "$ur" - opencode api --server "$url" session.message.list --param sessionID="$us" --param type=assistant --param limit=1 > %[1]s 2> /dev/null || break; `+
		`un=$(wc -c < %[1]s | tr -d ' '); if %[5]s && [ "$un" -le "$uleft" ]; then uleft=$((uleft - un)); `+
		`printf '{"type":"%[6]s","session":"%%s","page":' "$us"; tr -d '\n' < %[1]s; printf '}\n'; fi; done`,
		ans, secs(times.call), openCodeContextBytes, openCodeStoppedIDs, sizeWithin("un", openCodeContextBytes),
		openCodeStoppedEvent)
}

// openCodeReported defines the script's `reported`, which adds WHAT THE RUN'S SESSIONS SPENT to
// its stream, from the sessions and not the stream: `run --format json` drops the final step's
// counts, and shows no subagent's ([openCodeUsageEvent]). Before it what the list will not say
// ([openCodeSpentEvent]), read after the list, so that a session deleted since is in one of
// them. After it the newest request of each session of its that was stopped, whose tokens no
// total holds ([openCodeStoppedPages]), within the call's bound. A pass's lines are not among
// them ([openCodePass]): still at work, it would have an answer go out with its spend short.
func openCodeReported(paths Paths, ans string, times openCodeTimes) string {
	return fmt.Sprintf(`reported() { ud=$(%[2]s)
if bounded report %[3]d - opencode api --server "$url" session.list --param order=desc --param limit=%[4]d > %[5]s 2> /dev/null; then report=$(cat %[5]s) && case "$report" in '{'*) cat %[1]s 2> /dev/null; printf '{"type":"%[6]s","session":"%%s","sessions":%%s}\n' "$sid" "$report"; %[7]s;; esac; fi; rm -f %[5]s; }
`, shellword.Quote(paths.OpenCodeSpent()), times.clock, secs(times.call), openCodeTreeSessions, ans, openCodeUsageEvent,
		openCodeStoppedPages(ans, times))
}

// openCodeNewest is what a stopped session's newest request says of itself:
// when it began, in Unix ms, and whether it states its tokens.
type openCodeNewest struct {
	created int64
	stated  bool
}

// stoppedLine reads one line of [openCodeStoppedPages]. A session that made no
// request has a page with no message, and nothing unstated; a line that does
// not decode reads nothing, which leaves its session unread
// ([openCodeEvents.cutShort]). Kept only for a session the list named stopped,
// so the list bounds what a box's lines can put here, and never in a live
// reading, which answers no result.
func (d *openCodeEvents) stoppedLine(line []byte) {
	if d.following {
		return
	}
	var read struct {
		Session string `json:"session"`
		Page    struct {
			Data *[]struct {
				Time struct {
					Created int64 `json:"created"`
				} `json:"time"`
				Tokens *struct{} `json:"tokens"`
			} `json:"data"`
		} `json:"page"`
	}
	if err := json.Unmarshal(line, &read); err != nil || read.Page.Data == nil ||
		!slices.Contains(d.stopped, read.Session) {
		return
	}
	newest := openCodeNewest{stated: true}
	if page := *read.Page.Data; len(page) > 0 {
		newest = openCodeNewest{created: page[0].Time.Created, stated: page[0].Tokens != nil}
	}
	if d.newest == nil {
		d.newest = map[string]openCodeNewest{}
	}
	d.newest[read.Session] = newest
}

// cutShort reports whether a request of the run's was, or may have been, in
// flight as its session was stopped, its tokens in no total: one whose message
// states none, or a stopped session whose newest request was not read. Never
// one older than the run: a session it continued may hold an earlier run's
// last request, stopped the same way, and the report before the run says when
// that session last changed ([openCodeUsageBefore]). A session's line says it too
// ([openCodeSpent]), and alone of one beside the run, of a summary, of one stopped
// before its answer began, and of one whose session went on.
func (d *openCodeEvents) cutShort() bool {
	if slices.ContainsFunc(d.spent, func(s openCodeSpent) bool { return s.Unsaid }) {
		return true
	}
	var before int64
	if d.usageBefore != nil {
		before = d.usageBefore.Data.Time.Updated
	}
	for _, id := range d.stopped {
		newest, read := d.newest[id]
		older := newest.created > 0 && newest.created <= before
		if !read || !newest.stated && !older {
			return true
		}
	}
	return false
}

// ownSpend is what every session its server worked in spent on the run: those the list
// holds under the run's, off their totals, any other off its line ([openCodeSpentEvent]),
// and each off its line where no list was read.
//
// AS REPORTED, a negative price included, like the counts: a provider OpenCode
// cannot price reports zero, which a result's zero already means, and a
// negative one is the coordinator's to floor and SAY ([sandbox.Result]'s
// floor, and its sandbox_usage_negative warning). For a run that continued a
// session the totals are the session's lifetime, so what it said before the
// run took it up is taken off ([openCodeUsageBefore]), and NOTHING OF THEM IS A
// FIGURE WITHOUT THAT REPORT: charged whole, they would charge every earlier job's
// again ([openCodeEvents.spendGap]), so there too the lines say it.
func (d *openCodeEvents) ownSpend() runSpend {
	var all openCodeTotals
	known := d.usage != nil && !d.beforeUnread
	if known {
		all = d.usage.Data
	}
	for _, s := range d.spent {
		if !known || !slices.Contains(d.listed, s.ID) {
			all.add(s.openCodeTotals)
		}
	}
	spent := all.spend()
	if known && d.usageBefore != nil {
		was := d.usageBefore.Data.spend()
		spent.input -= was.input
		spent.cacheRead -= was.cacheRead
		spent.cacheWrite -= was.cacheWrite
		spent.output -= was.output
		spent.costUSD -= was.costUSD
	}
	return spent
}

// charged is result charged [openCodeEvents.ownSpend], with how much of its output was
// written beside the run.
func (d *openCodeEvents) charged(result sandbox.Result) sandbox.Result {
	result = d.ownSpend().on(result)
	for _, s := range d.spent {
		if s.Beside {
			result.OutputBeside += s.spend().output
		}
	}
	return result
}

// spend is the totals as a run's spend, the reasoning billed as output.
func (t openCodeTotals) spend() runSpend {
	return runSpend{input: t.Tokens.Input, cacheRead: t.Tokens.Cache.Read, cacheWrite: t.Tokens.Cache.Write,
		output: t.Tokens.Output + t.Tokens.Reasoning, costUSD: t.Cost}
}
