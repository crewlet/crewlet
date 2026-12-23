package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT CODEX'S MEMORY LEARNS FROM is the box's own earlier sessions, so a
// launch hands it the seat's ([sandbox.RunRequest.Searched]). As a run starts,
// Codex 0.171.0 summarises the newest that have been idle for six hours and
// are at most ten days old, but those it summarised already
// (claim_stage1_jobs_for_startup).

// codexLearnsIdle and codexLearnsWithin are Codex's own defaults of
// memories.min_rollout_idle_hours and memories.max_rollout_age_days. A person
// who sets less idle time has a session learned from once it is six hours old
// rather than sooner; one who sets more has it handed before Codex takes it.
const (
	codexLearnsIdle   = 6 * time.Hour
	codexLearnsWithin = 10 * 24 * time.Hour
)

// codexLearnsFrom is when a session must have been kept for Codex to learn from
// it at now.
func codexLearnsFrom(now time.Time) executorkeep.SearchedKept {
	return executorkeep.SearchedKept{After: now.Add(-codexLearnsWithin), Before: now.Add(-codexLearnsIdle)}
}

// codexLearnedQuery is each thread Codex's memory database says it summarised,
// or found nothing to keep in, and the last time of the thread it read then:
// what Codex itself compares a session with (try_claim_stage1_job). Only those
// a launch could still hand, so the answer is bounded by the seat's sessions
// of [codexLearnsWithin], not by the memory's age.
func codexLearnedQuery(since time.Time) string {
	return fmt.Sprintf(`SELECT id, MAX(at) FROM (
	SELECT thread_id AS id, source_updated_at AS at FROM stage1_outputs
	UNION ALL SELECT job_key, last_success_watermark FROM jobs WHERE kind = 'memory_stage1')
WHERE at >= %d GROUP BY id ORDER BY MAX(at) DESC LIMIT %d`, since.Unix(), codexLearnedMax)
}

// codexLearnedMax bounds that answer, at under 60 bytes each within
// [storeReadAnswerBytes]. A thread past it is handed again, and Codex skips it.
const codexLearnedMax = 4096

// codexLearned is the last time of each thread mem's Codex learned from since
// since, none where mem holds no such memory. OF TWO FORMATS IT IS THE ONE THAT
// LEARNED LAST: which one the next box uses is not known before it stands, and
// what the other learned is new to the one in use.
func codexLearned(ctx context.Context, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom,
	since time.Time) (map[string]time.Time, error) {
	if mem == nil || room == nil {
		return nil, nil
	}
	var newest time.Time
	var out map[string]time.Time
	for _, f := range mem.Files {
		if (f.Path != codexMemoryDatabase && f.Path != codexFirstDatabase) || f.Store == nil {
			continue
		}
		rows, err := readStore(ctx, f, room, codexLearnedQuery(since))
		if err != nil {
			return nil, err
		}
		learned, last := make(map[string]time.Time, len(rows)), time.Time{}
		for _, t := range codexRememberedThreads(rows) {
			if learned[t.id] = t.last; t.last.After(last) {
				last = t.last
			}
		}
		if out == nil || last.After(newest) {
			newest, out = last, learned
		}
	}
	return out, nil
}

var (
	_ sessionSearcher = Codex{}
	_ sessionLearner  = Codex{}
)

// sessionSearch is the sessions Codex's memory may learn from now, and none
// where the seat's memory was not read, which alone says which it has used.
func (Codex) sessionSearch(memory *sandbox.HarnessMemory, _ map[string]string, _ string,
	now time.Time) sandbox.SessionSearch {
	if memory == nil {
		return sandbox.SessionSearch{None: "the seat's memory was not read, so which sessions Codex has learned from is not known"}
	}
	return sandbox.SessionSearch{Kept: codexLearnsFrom(now)}
}

// searchesWriter is true of every release: Codex reads a session it learns from
// as it reads the ones of its own home, whatever release began or last ran them,
// where a continued one is bound to [codexCarryRelease].
func (Codex) searchesWriter(string) bool { return true }

// learnedSessions implements [sessionLearner].
func (Codex) learnedSessions(ctx context.Context, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom,
	since time.Time) (map[string]time.Time, error) {
	return codexLearned(ctx, mem, room, since)
}

// codexLearnIDs names the threads of the sessions a launch handed the box, as
// [Paths.codexRememberIDs] does those of the memory, and codexLearnedAnswer is
// what codex-remember said of them.
func (p Paths) codexLearnIDs() string      { return p.WorkDir() + "/codex-learn-ids" }
func (p Paths) codexLearnedAnswer() string { return p.WorkDir() + "/codex-learned-answer" }

// codexPlaceSessions is the part of a run's script that files the rollout of
// each session handed ([Paths.SessionSearched]) at the path Codex gave it, before
// the memory's one-line files ([codexPlaceThreads]), which a thread with a session
// here needs none of. Each not filed is in srch, with why, for the run's record.
//
// DATED WHEN IT WAS KEPT, the same at every launch: Codex tells by the file's time
// whether a thread was idle long enough and whether it learned from it since. THE
// HOME'S OWN COPY STAYS unless the archive holds more, the session having gone on
// in another box; its directory may be a link inside the home (`find -H`). NONE IS
// FILED BEHIND A LINK OUT OF IT, a directory that may be a person's, where Crewlet
// leaves the memory as it is ([codexRemembers]).
func codexPlaceSessions(paths Paths, searched []sandbox.SearchedSession) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`srch= cl=`)
	if len(searched) == 0 {
		return b.String()
	}
	q := shellword.Quote
	sessions, in := q(paths.CodexSessions()), q(paths.SessionStaging()+"/learned")
	line(`rm -f %s`, q(paths.codexLearnIDs()))
	b.WriteString(homeInsideShell(paths.Home))
	line(`learn() (
crinhome %[8]s || exit 1
sid=$1; rm -rf %[1]s; { mkdir -p %[1]s && tar -xzf "$3" -C %[1]s; } < /dev/null > /dev/null 2>&1 || exit 1
new=; for pf in %[1]s/%[2]s"$sid".jsonl; do if [ -f "$pf" ] && [ ! -L "$pf" ]; then new=$pf; fi; done
[ -n "$new" ] || exit 1
[ -z "$(find -H %[3]s -type f -name "rollout-*-$sid.jsonl.zst" 2> /dev/null)" ] || { %[4]s; } > /dev/null 2>&1 || :
rf=$(find -H %[3]s -type f -name "rollout-*-$sid.jsonl" 2> /dev/null | LC_ALL=C sort | head -n 1)
rs=; [ -z "$rf" ] || rs=$(wc -c < "$rf" | tr -d ' '); ns=$(wc -c < "$new" | tr -d ' ')
if [ -z "$rf" ] || %[10]s; then
  rf=%[3]s/${new#%[1]s/}
  { TZ=UTC0 touch -t "$2" "$new" && mkdir -p "${rf%%/*}" && to=%[9]s && %[5]s && mv -f "$new" "$rf"; } 2> /dev/null || exit 1
  %[6]s
fi
printf '%%s\theld\n' "$sid" >> %[7]s )`, in, codexRolloutDays+codexRolloutHead, sessions, codexMaterialize(paths, `"$sid"`),
		shellword.OverFound("find -H "+sessions+` \( -type f -o -type l \) \( -name "rollout-*-$sid.jsonl" -o -name "rollout-*-$sid.jsonl.zst" \) -print0`,
			"sh -c "+q(codexReplaced)+` _ "$to"`), codexKnownPaths(paths), q(paths.codexLearnIDs()), sessions, codexReal("rf"), sizeBelow("rs", "ns"))
	for i, s := range searched {
		at := q(paths.SessionSearched(i))
		line(`if learn %s %s %s; then cl=1; else srch="$srch %s:%s"; fi; rm -f %s`, q(s.Archive.SessionID),
			s.Kept.UTC().Format("200601021504.05"), at, s.Archive.SessionID, executorkeep.SearchedNotTaken, at)
	}
	line(`rm -rf %s`, q(paths.SessionStaging()))
	line(`[ -z "$srch" ] || echo "crewlet: not every earlier session of the seat could be handed to Codex's memory" >&2`)
	return b.String()
}

// codexAskSessions is the part that has Codex read each of them once it is
// signed in and before the run's thread starts, as it does the memory's threads
// ([codexAskThreads]): a home kept from an earlier run lists none put there since.
func codexAskSessions(paths Paths) string {
	answer := shellword.Quote(paths.codexLearnedAnswer())
	return `if [ -n "$cl" ]; then
` + codexRememberAsk(paths, paths.codexLearnIDs(), paths.codexLearnedAnswer(), "endbefore") + `grep -q '"refused":0,.*"whole":true' ` + answer + ` || echo "crewlet: Codex did not read every earlier session of the seat handed to its memory: $(head -c 400 ` + answer + `)" >&2
fi
`
}
