package executor

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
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
// since, none where mem holds no such memory.
func codexLearned(ctx context.Context, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom,
	since time.Time) (map[string]time.Time, error) {
	if mem == nil || room == nil {
		return nil, nil
	}
	for _, f := range mem.Files {
		if f.Path != codexMemoryDatabase || f.Store == nil {
			continue
		}
		rows, err := readStore(ctx, f, room, codexLearnedQuery(since))
		if err != nil {
			return nil, err
		}
		learned := make(map[string]time.Time, len(rows))
		for _, t := range codexRememberedThreads(rows) {
			learned[t.id] = t.last
		}
		return learned, nil
	}
	return nil, nil
}
