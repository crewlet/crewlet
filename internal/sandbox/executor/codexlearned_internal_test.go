package executor

import (
	"maps"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// CODEX IS NOT HANDED A SESSION IT HAS LEARNED FROM: its stored database names
// each thread it summarised, or found nothing to keep in, and the time of the
// thread it read, the later of the two where both name one. A summary that
// failed or still ran is none, nor is a thread past what Codex would take.
//
// Mutations, each red: read the summaries alone, or the jobs alone; take a job
// of another kind; take a failed one's; take the earlier time; or read every
// thread there ever was.
func TestCodexsStoredMemorySaysWhichSessionsItLearnedFrom(t *testing.T) {
	t.Parallel()
	const (
		summarised = "01a29ca5-0000-7000-8000-000000000001"
		empty      = "01a29ca5-0000-7000-8000-000000000002"
		both       = "01a29ca5-0000-7000-8000-000000000003"
		failed     = "01a29ca5-0000-7000-8000-000000000004"
		old        = "01a29ca5-0000-7000-8000-000000000005"
		other      = "01a29ca5-0000-7000-8000-000000000006"
	)
	body := madeStore(t, codexOutputsTable, codexJobsTable,
		`INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at) VALUES
			('`+summarised+`', 5000, 'words', '', 1), ('`+both+`', 5100, 'words', '', 1), ('`+old+`', 10, 'words', '', 1)`,
		`INSERT INTO jobs (kind, job_key, status, last_success_watermark) VALUES ('memory_stage1', '`+empty+`', 'done', 5200), ('memory_stage1', '`+both+`', 'done', 5300),
			('memory_stage1', '`+failed+`', 'error', NULL), ('memory_consolidate_global', '`+other+`', 'done', 5400)`)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{storedStore(body)}}
	got, err := codexLearned(t.Context(), mem, (&storeRoom{}).memoryRoom(t.TempDir()), time.Unix(1000, 0))
	want := map[string]time.Time{summarised: time.Unix(5000, 0).UTC(), empty: time.Unix(5200, 0).UTC(),
		both: time.Unix(5300, 0).UTC()}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("Codex learned from %v (%v), want %v", got, err, want)
	}
	if got, err = codexLearned(t.Context(), nil, nil, time.Time{}); err != nil || len(got) != 0 {
		t.Errorf("a seat with no memory has Codex learned from %v (%v)", got, err)
	}
}

// CODEX LEARNS FROM A SESSION IDLE FOR SIX HOURS AND AT MOST TEN DAYS OLD, so a
// launch hands it none its start would pass over.
//
// Mutation: widen either bound.
func TestCodexLearnsFromSessionsIdleForSixHoursToTenDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for ago, want := range map[time.Duration]bool{
		time.Hour: false, 6*time.Hour - time.Second: false, 6 * time.Hour: true,
		10*24*time.Hour - time.Second: true, 10*24*time.Hour + time.Second: false,
	} {
		// CAPTURED LONG BEFORE: a session is dated by the end of its turn.
		if got := codexLearnsFrom(now).Holds(now.Add(-ago-time.Hour), now.Add(-ago)); got != want {
			t.Errorf("a session kept %v ago is one Codex learns from: %t, want %t", ago, got, want)
		}
	}
}
