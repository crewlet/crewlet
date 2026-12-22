package executor

import (
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX MEMORY IS KEPT ONLY OF THREADS THE BOX HAS A SESSION FILE FOR: Codex
// 0.171.0's consolidation drops a thread its own state database has no row
// for, and makes the row from the session's file. A box holds none of the
// seat's earlier sessions, so a launch that restores the memory writes, for
// each thread it is of, a file of one line, the session's opening one: it holds no
// message, so Codex finds nothing in it to summarise or to list. The note
// helper then has Codex read each (codex-remember).

// codexRememberedThread is one thread a memory is of ([codexRememberedQuery]):
// its id, its own last time, when Codex last consolidated them all, in seconds,
// 0 where the row does not say, and the time Codex tells its age by, in seconds.
type codexRememberedThread struct {
	id           string
	last         time.Time
	consolidated int64
	used         int64
}

// codexRememberedThreads is rows as threads, one whose id or time is none left
// out: the database is a box's words, and an id becomes part of a path.
func codexRememberedThreads(rows [][]string) []codexRememberedThread {
	threads := make([]codexRememberedThread, 0, len(rows))
	for _, row := range rows {
		if len(row) < 2 {
			continue
		}
		id, err := uuid.Parse(row[0])
		last, terr := strconv.ParseInt(row[1], 10, 64)
		if err != nil || id.String() != row[0] || terr != nil || last <= 0 || last > codexLastSecond {
			continue
		}
		t := codexRememberedThread{id: row[0], last: time.Unix(last, 0).UTC(), used: last}
		if len(row) > 2 {
			t.consolidated, _ = strconv.ParseInt(row[2], 10, 64) // one that is none is no time
		}
		if len(row) > 3 {
			if used, uerr := strconv.ParseInt(row[3], 10, 64); uerr == nil {
				t.used = used
			}
		}
		threads = append(threads, t)
	}
	return threads
}

// codexLastSecond is the last second of the year 9999, past which a time has
// no four-digit year for a session file's name.
const codexLastSecond = 253402300799

// codexSummaryHead is what the head of a summary file Codex wrote of a thread
// names it by (write_rollout_summary_for_thread): from the thread's row, so
// from its session file. Another path, directory or branch there would have
// Codex rewrite every summary, and consolidate again, at every launch.
type codexSummaryHead struct{ thread, rollout, cwd, branch string }

// readCodexSummaryHead reads content's head, which a blank line ends.
func readCodexSummaryHead(content string) codexSummaryHead {
	var h codexSummaryHead
	for line := range strings.Lines(content) {
		name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
		if !ok {
			break
		}
		switch name {
		case "thread_id":
			h.thread = value
		case "rollout_path":
			h.rollout = value
		case "cwd":
			h.cwd = value
		case "git_branch":
			h.branch = value
		}
	}
	return h
}

// codexRememberedLine is the opening line of thread t's session as Codex
// 0.171.0 writes it, with the working directory and branch its summary names.
// ITS HISTORY IS SAID TO BE PAGINATED, as Codex makes every thread's: a row read
// from a line that does not say so is a legacy one, for good, and Codex then
// refuses to continue the thread's own session there, where a paginated row
// takes a legacy session too (both measured on 0.171.0 and 0.179.0).
func codexRememberedLine(t codexRememberedThread, h codexSummaryHead, home string) string {
	type git struct {
		Branch string `json:"branch"`
	}
	stamp := t.last.Format("2006-01-02T15:04:05.000Z")
	meta := struct {
		SessionID  string `json:"session_id"`
		ID         string `json:"id"`
		Timestamp  string `json:"timestamp"`
		Cwd        string `json:"cwd"`
		Originator string `json:"originator"`
		CLIVersion string `json:"cli_version"`
		Source     string `json:"source"`
		History    string `json:"history_mode"`
		Git        *git   `json:"git,omitempty"`
	}{SessionID: t.id, ID: t.id, Timestamp: stamp, Cwd: h.cwd, Originator: "codex_exec", CLIVersion: codexFloor(),
		Source: "exec", History: "paginated"}
	if meta.Cwd == "" {
		meta.Cwd = home
	}
	if h.branch != "" {
		meta.Git = &git{Branch: h.branch}
	}
	raw, _ := json.Marshal(struct { // strings alone cannot fail to encode
		Timestamp string `json:"timestamp"`
		Ordinal   int    `json:"ordinal"`
		Type      string `json:"type"`
		Payload   any    `json:"payload"`
	}{stamp, 0, "session_meta", meta})
	return string(raw)
}

// codexRememberedPath is where thread t's file goes, under the sessions
// directory: THE PATH CODEX GAVE ITS SESSION, in whatever home its summary names
// it, held to a rollout's name of that very thread, since a summary is a box's
// words. A thread no summary names goes where Codex would have made its session,
// by the time its id holds. A home that was given another path before keeps that
// one ([codexRememberedPlaced]).
func codexRememberedPath(t codexRememberedThread, h codexSummaryHead) string {
	name := path.Base(h.rollout)
	if !strings.HasSuffix(name, "-"+t.id+".jsonl") || !codexIsMember(codexDayOf(name)+name) {
		began := time.Unix(uuid.MustParse(t.id).Time().UnixTime()).UTC()
		name = "rollout-" + began.Format("2006-01-02T15-04-05") + "-" + t.id + ".jsonl"
	}
	return codexDayOf(name) + name
}

// codexDayOf is the directories Codex keeps the rollout called name in, read off
// the day in it, "" for a name that has none.
func codexDayOf(name string) string {
	day, _, _ := strings.Cut(strings.TrimPrefix(name, "rollout-"), "T")
	if len(day) != len("2006-01-02") {
		return ""
	}
	return strings.ReplaceAll(day, "-", "/") + "/"
}

// CodexRemembered is what a launch hands its box of the threads the restored
// memory is of: a line each, its id, its last time as `touch -t` takes one,
// its file under the sessions directory and that file's one line, tabs between.
func (p Paths) CodexRemembered() string { return p.WorkDir() + "/codex-remembered" }

// codexRememberedPlaced names, under the sessions directory, each file a launch
// placed there, a line each: for the next launch in the same home to remove,
// and KEPT PAST THAT, since the home's own database goes on naming the path it
// read a thread at, for good: Codex refuses a thread whose file is at another
// ("no rollout found", 0.171.0 and 0.179.0). So the thread is placed there
// again. A line is written before its file, whole or, cut short, passed over.
const codexRememberedPlaced = ".crewlet-remembered"

// codexRemembered is [Paths.CodexRemembered]'s content for threads, each
// told by its summary among summaries where one names it.
func codexRemembered(paths Paths, threads []codexRememberedThread, summaries []string) string {
	heads := map[string]codexSummaryHead{}
	for _, s := range summaries {
		if h := readCodexSummaryHead(s); h.thread != "" {
			heads[h.thread] = h
		}
	}
	var b strings.Builder
	for _, t := range threads {
		h := heads[t.id]
		b.WriteString(t.id + "\t" + t.last.Format("200601021504.05") + "\t" + codexRememberedPath(t, h) + "\t" +
			codexRememberedLine(t, h, paths.Home) + "\n")
	}
	return b.String()
}

// codexForget is the shell that removes what an earlier launch placed in this
// home ([codexRemember]), a link there that leads nowhere among it, but no file
// that has more than its one line, since a person's session went on in it. One
// Codex has compressed since is written plain first, to tell which it is
// ([codexMaterialize]).
func codexForget(paths Paths) string {
	return `( cd ` + shellword.Quote(paths.CodexSessions()) + ` 2> /dev/null && [ -f ` + codexRememberedPlaced + ` ] || exit 0
while IFS= read -r p; do
  case "$p" in /* | ../* | */../* | '') continue ;; esac
  if [ -f "$p.zst" ]; then id=${p##*/}; id=${id#rollout-????-??-??T??-??-??-}; id=${id%.jsonl}; { ` +
		codexMaterialize(paths, `"$id"`) + `; } 2> /dev/null || :; fi
  if [ -L "$p" ]; then [ -e "$p" ] || rm -f -- "$p"; continue; fi
  [ ! -f "$p" ] || sed -n '2{p;q;}' < "$p" | grep -q '' || rm -f -- "$p"
done < ` + codexRememberedPlaced + ` )
`
}

// codexRemember is the shell that places each file [Paths.CodexRemembered]
// names, with its thread's own last time as the file's, so that no reader of
// this run's sessions, which look past the run's start, takes it for one, and
// Codex does not take the thread for changed. A THREAD WHOSE SESSION THE HOME
// HOLDS KEEPS IT, the one the run continues among them, restored before this:
// that file makes the row as well. So does one that stands where the file would
// go, which the search misses behind a linked directory. A thread this home was
// given before goes to its path then ([codexRememberedPlaced]), and its session,
// restored at another, is linked from there ([codexSessionGate]). It leaves each
// thread's id in [Paths.codexRememberIDs], placed or held.
func codexRemember(paths Paths) string {
	return `( cd ` + shellword.Quote(paths.CodexSessions()) + ` || exit 1
ids=` + shellword.Quote(paths.codexRememberIDs()) + `; : > "$ids" && : >> ` + codexRememberedPlaced + ` || exit 1
[ -z "$(tail -c 1 ` + codexRememberedPlaced + `)" ] || echo >> ` + codexRememberedPlaced + ` || exit 1
LC_ALL=C awk -F'\t' -v OFS='\t' 'placed { if ($0 ~ /^` + strings.ReplaceAll(codexRolloutDays, "/", `\/`) + codexRolloutHead + `[^\/]*\.jsonl$/) at[substr($0, length($0) - 41, 36)] = $0; next }
  { was = "new"; if ($1 in at) { was = "known"; $3 = at[$1] } print was, $0 }' placed=1 ` + codexRememberedPlaced + ` placed= ` + shellword.Quote(paths.CodexRemembered()) + ` > "$ids.at" || exit 1
have=$(find . -name 'rollout-*' 2> /dev/null); tab=$(printf '\t')
while IFS="$tab" read -r was id at p line; do
  as=placed; case "$have" in *"-$id.jsonl"*) as=held ;; esac
  if [ -e "$p" ] || [ -L "$p" ]; then as=held; fi
  printf '%s\t%s\n' "$id" "$as" >> "$ids" || exit 1; [ "$as" = placed ] || continue
  [ "$was" = known ] || printf '%s\n' "$p" >> ` + codexRememberedPlaced + ` || exit 1
  mkdir -p -- "${p%/*}" && printf '%s\n' "$line" > "$p" && TZ=UTC0 touch -t "$at" -- "$p" || exit 1
done < "$ids.at" )
`
}
