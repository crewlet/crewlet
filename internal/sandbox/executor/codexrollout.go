package executor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX SESSION IS ITS ROLLOUT: one append-only JSONL file per thread,
// `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-<ts>-<thread id>.jsonl`, each line
// `{"timestamp","ordinal","type","payload"}` (measured on 0.171.0). A resume
// needs nothing else in CODEX_HOME and appends to it in place, so the file
// alone is the sealed session. It opens the path Codex's state database holds
// for the thread, and looks for the name anywhere under `sessions/` only where
// that database has no row of it or holds it as no paginated thread. Its
// readers take a line at a time to [codexRolloutLineMaxBytes], the live run's
// holding it ([readCodexRollout]) and a person's, the receipts' and the count's
// on the line walk, holding none ([codexReading]); a kind they do not name is
// skipped, and a torn last line, with no newline, is never read as whole.

// codexRolloutLineMaxBytes bounds what a reader keeps of one rollout line: its
// bytes but its images', which every reader passes ([lineWalk.pass]). The
// longest text Codex writes is a steered note: turn/steer refuses more than
// 1,048,576 code points ([codexSteerMaxCodePoints]), at most 4 bytes each in
// UTF-8 or 6 as a JSON escape, so 6 MiB, plus the line's envelope and
// metadata; tool output Codex cuts far below. A longer line is not a shape
// this build read, so it is said or refused rather than read without it.
const codexRolloutLineMaxBytes = 8 << 20

// codexSteerMaxCodePoints is turn/steer's input bound, which Codex 0.171.0
// enforces at the call (`input_too_large`, `max_chars` 1048576) and counts in
// Unicode code points, not bytes or UTF-16 units (measured with ASCII, CJK and
// emoji). [codexRolloutLineMaxBytes] is derived from it.
const codexSteerMaxCodePoints = 1 << 20

// errCodexRolloutLine is a rollout line past [codexRolloutLineMaxBytes].
var errCodexRolloutLine = errors.New("executor: codex rollout line past its bound")

// CodexHome is the directory a Codex run keeps its state in, pinned as
// CODEX_HOME: the box home's `.codex`, where Codex keeps it by default, named
// by the box's own home as every path the runner hands the box is. Every Codex
// path is derived from it.
func (p Paths) CodexHome() string { return p.Home + "/.codex" }

// CodexSessions is the directory under [Paths.CodexHome] Codex keeps its
// rollouts in, and the only one a resume searches.
func (p Paths) CodexSessions() string { return p.CodexHome() + "/sessions" }

// codexRolloutPath is the shell that prints the path of thread's rollout in
// the box, or nothing where the box holds none: the first file, in name order,
// under [Paths.CodexSessions] named `rollout-*-<thread>.jsonl`, the name a
// resume itself looks for. "" for a thread that is no session id
// ([sandbox.ValidSessionID]), whose characters a pattern could misread.
func codexRolloutPath(p Paths, threadID string) string {
	if !sandbox.ValidSessionID(threadID) {
		return ""
	}
	return `find ` + shellword.Quote(p.CodexSessions()) + ` -type f -name ` +
		shellword.Quote("rollout-*-"+threadID+".jsonl") + ` 2>/dev/null | LC_ALL=C sort | head -n 1`
}

// codexCompressedRollout is the shell that prints the path of a rollout of
// thread a person's Codex compressed (`<rollout>.zst`, its
// local_thread_store_compression), or nothing where the box holds none, as
// [codexRolloutPath] does for a plain one; the note helper's
// codex-materialize writes it plain ([codexMaterialize]).
func codexCompressedRollout(p Paths, threadID string) string {
	if !sandbox.ValidSessionID(threadID) {
		return ""
	}
	return `find ` + shellword.Quote(p.CodexSessions()) + ` -type f -name ` +
		shellword.Quote("rollout-*-"+threadID+".jsonl.zst") + ` 2>/dev/null | LC_ALL=C sort | head -n 1`
}

// codexMaterialize is the shell that runs the note helper's
// codex-materialize on the thread in the shell word thread: every compressed
// rollout of it under [Paths.CodexSessions] written plain, as Codex writes
// one before it appends to it (the helper's package doc says why first).
func codexMaterialize(p Paths, thread string) string {
	h := shellword.Quote(p.CodexNoteHelper())
	return "chmod 700 " + h + " && " + h + " -adapter codex-materialize -sessions " +
		shellword.Quote(p.CodexSessions()) + " -thread " + thread + " < /dev/null"
}

// The names Codex gives a rollout under sessions/, as shell patterns before the
// thread's id: `YYYY/MM/DD/rollout-YYYY-MM-DDThh-mm-ss-<thread>.jsonl`, the day
// in both the same (Codex's own unarchive reads the directories off the name:
// rollout_date_parts, 0.171.0 and 0.179.0). It resumes from no other file name
// (measured on 0.171.0: `rollout-carried-<id>.jsonl` was refused as no canonical
// rollout filename).
const (
	codexRolloutDays = "[0-9][0-9][0-9][0-9]/[0-9][0-9]/[0-9][0-9]/"
	codexRolloutHead = "rollout-[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]-[0-9][0-9]-[0-9][0-9]-"
)

// codexMemberName is a Codex archive's member name, as Go reads it: the
// rollout's path under sessions/ ([codexArchiveFormat]).
var codexMemberName = regexp.MustCompile(
	`^[0-9]{4}/[0-9]{2}/[0-9]{2}/rollout-[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}-[A-Za-z0-9_-]+\.jsonl$`)

// codexIsMember reports whether name is a Codex archive's member, whatever
// thread it names.
func codexIsMember(name string) bool { return codexMemberName.MatchString(name) }

// codexMemberOf is the shell that sets pm to the archive member the rollout in
// pf is packed as: the path under [Paths.CodexSessions] Codex made it at, read
// off its name, wherever under it a person has since moved the file; "" where
// Codex would not resume it by its name. The thread's id is in sid.
func codexMemberOf() string {
	return `pm=${pf##*/}; case "$pm" in ` + codexRolloutHead + `"$sid".jsonl) pd=${pm#rollout-}; pd=${pd%%T*}; ` +
		`pe=${pd#*-}; pm=${pd%%-*}/${pe%-*}/${pe#*-}/$pm;; *) pm=;; esac`
}

// codexRollout is what [readCodexRollout] read of one rollout.
type codexRollout struct {
	threadID, cliVersion, model string
	contextWindow               int64
	limits                      codexLimits
	hasLimits                   bool
	turns                       []codexTurnUsage
	// spawned is each turn of a sub-agent's thread its records name, in
	// the order they began ([codexRollout.Usage]).
	spawned []codexSpawnedUsage
	torn    bool
	// outOfRoom says the newest turn that failed did so because the session no
	// longer fits its model ([codexOutOfRoom]).
	outOfRoom bool
}

// codexOutOfRoom is the kind Codex gives the error of a turn whose session no
// longer fits its model, whether the provider refused the turn's own request or
// the summary's before it: a later launch of the session meets the same refusal
// (measured on 0.171.0).
const codexOutOfRoom = `"context_window_exceeded"`

// codexSpawnedUsage is what one turn of a sub-agent's thread spent, and the
// turn of the root thread it ran under (`root_turn_id`).
type codexSpawnedUsage struct {
	RootTurnID string
	Tokens     codexTokens
}

// codexTokens is one of Codex's token counts, as its rollout writes it. Input
// is the whole prompt, its cached share and cache writes INCLUDED (total_tokens
// is input plus output); Output includes the reasoning.
type codexTokens struct {
	Input           int64 `json:"input_tokens"`
	CachedInput     int64 `json:"cached_input_tokens"`
	CacheWriteInput int64 `json:"cache_write_input_tokens"`
	Output          int64 `json:"output_tokens"`
	ReasoningOutput int64 `json:"reasoning_output_tokens"`
	Total           int64 `json:"total_tokens"`
}

// plus is t and o added field by field.
func (t codexTokens) plus(o codexTokens) codexTokens {
	return codexTokens{
		Input:           t.Input + o.Input,
		CachedInput:     t.CachedInput + o.CachedInput,
		CacheWriteInput: t.CacheWriteInput + o.CacheWriteInput,
		Output:          t.Output + o.Output,
		ReasoningOutput: t.ReasoningOutput + o.ReasoningOutput,
		Total:           t.Total + o.Total,
	}
}

// spend is t as a [runSpend]: the prompt not served from the cache, the
// cache's reads and writes, and the reply. Codex states no price.
func (t codexTokens) spend() runSpend {
	return runSpend{
		input:      int(t.Input - t.CachedInput - t.CacheWriteInput),
		cacheRead:  int(t.CachedInput),
		cacheWrite: int(t.CacheWriteInput),
		output:     int(t.Output),
	}
}

// codexTurnUsage is what one turn of the session spent: the last
// token_usage_record's turn_token_usage for that turn, which Codex keeps as
// the turn's running total across its requests.
type codexTurnUsage struct {
	TurnID string
	Tokens codexTokens
}

// codexLimitWindow is one plan window of token_count.rate_limits.
type codexLimitWindow struct {
	UsedPercent float64
	Window      time.Duration
	ResetsAt    time.Time
}

// codexLimits is the plan's limits as the session's newest token_count line
// stated them. A window the plan does not have is nil (a ChatGPT plan measured
// with one weekly window and no secondary).
type codexLimits struct {
	LimitID   string
	PlanType  string
	Primary   *codexLimitWindow
	Secondary *codexLimitWindow
}

// ThreadID is the session's id, the first session_meta's `id`: the thread id
// `exec --json` reports and a resume takes. "" where no session_meta was read.
func (r codexRollout) ThreadID() string { return r.threadID }

// CLIVersion is the release that began the session, the first session_meta's
// `cli_version`, as Codex wrote it; "" where none was read.
func (r codexRollout) CLIVersion() string { return r.cliVersion }

// Model is the model the session's newest turn ran on (turn_context.model).
func (r codexRollout) Model() string { return r.model }

// ContextWindow is the newest context window Codex reported holding the model
// to (token_count.info.model_context_window), 0 where none was.
func (r codexRollout) ContextWindow() int64 { return r.contextWindow }

// Limits is the plan's newest limits, and false where no token_count line
// carried any (an API key's run carries none).
func (r codexRollout) Limits() (codexLimits, bool) { return r.limits, r.hasLimits }

// Turns is every turn's spend, in the order the turns began.
func (r codexRollout) Turns() []codexTurnUsage { return r.turns }

// Usage is the whole session's spend: every turn's, summed, and every turn of
// a sub-agent's thread that ran under one of them. A sub-agent is a thread of
// its own whose records are in its own rollout, never its parent's (measured
// from 0.171.0's source, [codexSpawned]); one under an earlier run's turn is
// that run's. A continued run's own is this less what the rollout it was
// carried held, which holds no sub-agent's records.
func (r codexRollout) Usage() codexTokens {
	var sum codexTokens
	own := make(map[string]bool, len(r.turns))
	for _, t := range r.turns {
		sum = sum.plus(t.Tokens)
		own[t.TurnID] = true
	}
	for _, s := range r.spawned {
		if own[s.RootTurnID] {
			sum = sum.plus(s.Tokens)
		}
	}
	return sum
}

// Torn reports that the rollout's last line had no newline: a line Codex was
// still writing, left unread.
func (r codexRollout) Torn() bool { return r.torn }

// codexLine is one rollout line's envelope, its payload undecoded.
type codexLine struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// The payloads the readers decode, each to the fields they read.
type (
	codexSessionMetaWire struct {
		ID         string `json:"id"`
		CLIVersion string `json:"cli_version"`
	}
	codexTurnContextWire struct {
		Model string `json:"model"`
	}
	codexUsageRecordWire struct {
		ThreadID   string       `json:"thread_id"`
		TurnID     string       `json:"turn_id"`
		RootTurnID string       `json:"root_turn_id"`
		Turn       *codexTokens `json:"turn_token_usage"`
	}
	codexEventWire struct {
		Type string `json:"type"`
		Info *struct {
			ModelContextWindow int64 `json:"model_context_window"`
		} `json:"info"`
		RateLimits *codexRateLimitsWire `json:"rate_limits"`
		Error      *codexErrorWire      `json:"error"`
	}
	// codexErrorWire is how a turn failed, by its kind: a word, or an object
	// named by one.
	codexErrorWire struct {
		Kind json.RawMessage `json:"codex_error_info"`
	}
	codexRateLimitsWire struct {
		LimitID   string           `json:"limit_id"`
		PlanType  *string          `json:"plan_type"`
		Primary   *codexWindowWire `json:"primary"`
		Secondary *codexWindowWire `json:"secondary"`
	}
	codexWindowWire struct {
		UsedPercent   float64 `json:"used_percent"`
		WindowMinutes int64   `json:"window_minutes"`
		ResetsAt      int64   `json:"resets_at"`
	}
)

// window is w as a [codexLimitWindow], nil for none.
func (w *codexWindowWire) window() *codexLimitWindow {
	if w == nil {
		return nil
	}
	out := &codexLimitWindow{UsedPercent: w.UsedPercent, Window: time.Duration(w.WindowMinutes) * time.Minute}
	if w.ResetsAt > 0 {
		out.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
	}
	return out
}

// codexLines hands each whole line of the rollout r to each, in order, by its
// number, trimmed and valid until the next line (a blank line is passed over);
// and a line past [codexRolloutLineMaxBytes], read past and never held, to
// long. It reports whether the last line was torn (no newline), which neither
// is handed. An error from either ends the scan with it.
func codexLines(r io.Reader, each func(n int, body []byte) error, long func(n int) error) (torn bool, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	for n := 1; ; n++ {
		line, past, err := codexRolloutLine(br)
		switch {
		case errors.Is(err, io.EOF):
			return past || len(line) > 0, nil
		case err != nil:
			return false, fmt.Errorf("executor: reading codex rollout line %d: %w", n, err)
		case past:
			err = long(n)
		default:
			if body := bytes.TrimSpace(line); len(body) > 0 {
				err = each(n, body)
			}
		}
		if err != nil {
			return false, err
		}
	}
}

// codexRolloutLine is br's next line with its newline, valid until the next
// read; at the end, what is left with no newline and io.EOF. A line past
// [codexRolloutLineMaxBytes] is read to its end and dropped, past true.
func codexRolloutLine(br *bufio.Reader) (line []byte, past bool, err error) {
	chunk, err := br.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return chunk, false, err
	}
	long := append([]byte(nil), chunk...)
	for errors.Is(err, bufio.ErrBufferFull) {
		chunk, err = br.ReadSlice('\n')
		switch {
		case past:
		case len(long)+len(chunk) > codexRolloutLineMaxBytes+1:
			past, long = true, nil
		default:
			long = append(long, chunk...)
		}
	}
	return long, past, err
}

// readCodexRollout reads the rollout r ([codexLines]): a line that is no JSON
// object, or a payload of a shape the readers do not read, is skipped as an
// unknown kind is; a line past its bound fails the read ([errCodexRolloutLine]).
func readCodexRollout(r io.Reader) (codexRollout, error) {
	var out codexRollout
	at := codexTurnsAt{own: map[string]int{}, spawned: map[[2]string]int{}}
	torn, err := codexLines(r, func(_ int, body []byte) error {
		var env codexLine
		if wireDecode(body, &env) == nil {
			out.take(env, at)
		}
		return nil
	}, func(n int) error {
		return fmt.Errorf("%w: line %d is over %d bytes", errCodexRolloutLine, n, codexRolloutLineMaxBytes)
	})
	if err != nil {
		return codexRollout{}, err
	}
	out.torn = torn
	return out, nil
}

// codexTurnsAt is each turn's place in a [codexRollout]: the root thread's in
// turns by turn, a sub-agent's in spawned by thread and turn.
type codexTurnsAt struct {
	own     map[string]int
	spawned map[[2]string]int
}

// take reads one line into r, each turn's record replacing its earlier one.
func (r *codexRollout) take(line codexLine, at codexTurnsAt) {
	switch line.Type {
	case "session_meta":
		var meta codexSessionMetaWire
		if r.threadID == "" && wireDecode(line.Payload, &meta) == nil {
			r.threadID, r.cliVersion = meta.ID, meta.CLIVersion
		}
	case "turn_context":
		var tc codexTurnContextWire
		if wireDecode(line.Payload, &tc) == nil && tc.Model != "" {
			r.model = tc.Model
		}
	case "token_usage_record":
		var rec codexUsageRecordWire
		if wireDecode(line.Payload, &rec) != nil || rec.Turn == nil {
			return
		}
		// A ROOT TURN IS ITS OWN ROOT; a sub-agent's turn names the root
		// thread's turn it ran under ([codexSpawned]).
		if rec.RootTurnID != "" && rec.RootTurnID != rec.TurnID {
			key := [2]string{rec.ThreadID, rec.TurnID}
			if i, ok := at.spawned[key]; ok {
				r.spawned[i].Tokens = *rec.Turn
				return
			}
			at.spawned[key] = len(r.spawned)
			r.spawned = append(r.spawned, codexSpawnedUsage{RootTurnID: rec.RootTurnID, Tokens: *rec.Turn})
			return
		}
		if i, ok := at.own[rec.TurnID]; ok {
			r.turns[i].Tokens = *rec.Turn
			return
		}
		at.own[rec.TurnID] = len(r.turns)
		r.turns = append(r.turns, codexTurnUsage{TurnID: rec.TurnID, Tokens: *rec.Turn})
	case "event_msg":
		var ev codexEventWire
		if wireDecode(line.Payload, &ev) != nil {
			return
		}
		switch ev.Type {
		case "token_count":
			r.count(ev)
		case "task_complete":
			r.outOfRoom = ev.Error != nil && string(ev.Error.Kind) == codexOutOfRoom
		}
	}
}

// count reads a token_count: the window Codex held the model to, and the plan's
// limits where it states any.
func (r *codexRollout) count(ev codexEventWire) {
	if ev.Info != nil && ev.Info.ModelContextWindow > 0 {
		r.contextWindow = ev.Info.ModelContextWindow
	}
	if rl := ev.RateLimits; rl != nil {
		r.hasLimits = true
		r.limits = codexLimits{LimitID: rl.LimitID, Primary: rl.Primary.window(), Secondary: rl.Secondary.window()}
		if rl.PlanType != nil {
			r.limits.PlanType = *rl.PlanType
		}
	}
}
