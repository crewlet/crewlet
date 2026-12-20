package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// kimiCronWire is the main agent's record of a run whose model scheduled a job
// with CronCreate (cron.wire.jsonl, the main agent's lines a probe kept of a
// 2.7.2 run: the brief's turn and the add, then a fire's cursor and the turn
// the fire opened, its origin `cron_job`), then two lines in the bundle's own
// schema (cronOps.ts): a one-off job added and its delete, as Kimi writes once
// one has fired or the model deletes it.
func kimiCronWire(t *testing.T) string {
	t.Helper()
	return string(kimiFixture(t, kimiSupported(), "cron.wire.jsonl")) +
		`{"type":"cron.add","task":{"cron":"30 9 * * *","prompt":"CRONMARK once","id":"0a1b2c3d","createdAt":1797718117960},"time":1797718117960}` + "\n" +
		`{"type":"cron.delete","ids":["0a1b2c3d"],"time":1797718150000}` + "\n"
}

// A CRON JOB STILL PENDING AT A KIMI RUN'S END IS NAMED IN ITS END REPORT, and
// one deleted is not: the script adds each `cron.add` and `cron.delete` of the
// run's own record after its mark, and the decoder names each job added and
// never deleted by its schedule and prompt. KAP lists no job, so the record is
// the one place a job shows; Kimi's scheduler stays on, and a job is the run's
// own, so it marks nothing.
//
// Mutation: leave the cron lines out of the script's awk, read a delete as
// nothing, or name the job without its prompt, and the case reads it.
func TestAPendingKimiCronJobIsNamedInTheEndReport(t *testing.T) {
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	prereqtest.OnPath(t, "awk", "the case runs the box's script", "install awk")
	paths := Paths{Home: t.TempDir()}
	for path, text := range map[string]string{
		paths.KimiSessions() + "/wd_wk_0123456789ab/session_a/agents/main/wire.jsonl": kimiCronWire(t),
		paths.SessionReport(): "session_a\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	added, err := exec.Command(sh, "-c", "s=\n"+kimiLinesBefore(paths)+kimiSessionOf(paths)+kimiUsage(paths)).Output()
	if err != nil {
		t.Fatalf("the usage part of the script failed: %v", err)
	}
	if strings.Contains(string(added), "cron.cursor") {
		t.Errorf("the script added a fire's cursor, which names no job:\n%s", added)
	}
	stream := `{"type":"turn.ended","turn":{"turn_id":"t0","outcome":"completed"}}` + "\n" +
		`{"type":"crewlet.end","asked":false,"code":0}` + "\n" + string(added)
	res := Kimi{}.Parse([]byte(stream))
	if want := []string{"* * * * * (recurring): CRONMARK tick"}; !slices.Equal(res.Scheduled, want) ||
		res.ScheduledMore != 0 {
		t.Errorf("the run names the pending jobs %q and %d more, want %q", res.Scheduled, res.ScheduledMore, want)
	}
	if res.SubagentGap != "" || res.SpendGap != "" {
		t.Errorf("a pending job marked the run: sub-agents %q, spend %q", res.SubagentGap, res.SpendGap)
	}
}

// A TASK KIMI'S OWN TIME LIMIT STOPPED IS NAMED IN THE RUN'S END REPORT: a
// sub-agent past KIMI_SUBAGENT_TIMEOUT_MS by its description, a background
// shell past its call's timeout by its command, each ended `timed_out` in its
// caller's record (2.7.2's bundle); the run sets neither limit, and its agent is
// told, so it is said and not marked. A task that finished is not named.
//
// Mutation: read a timed-out task as nothing, or name a finished one, and the
// case reads it.
func TestAKimiTaskItsOwnTimeLimitStoppedIsNamedInTheEndReport(t *testing.T) {
	t.Parallel()
	res := Kimi{}.Parse([]byte(strings.Join([]string{
		`{"type":"turn.ended","turn":{"turn_id":"t0","outcome":"completed"}}`,
		`{"type":"crewlet.end","asked":false,"code":0}`,
		`{"type":"` + kimiUsageMark + `"}`,
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"agent-l90zd02w","description":"research the flake","status":"timed_out","kind":"agent","agentId":"agent-0"}}`,
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"bash-pjx2t8hn","command":"make soak","status":"timed_out","kind":"process"}}`,
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"bash-aaaaaaaa","command":"make test","status":"completed","kind":"process"}}`,
	}, "\n")))
	if want := []string{"sub-agent: research the flake", "shell: make soak"}; !slices.Equal(res.TimedOut, want) ||
		res.TimedOutMore != 0 {
		t.Errorf("the run names %q and %d more as timed out, want %q", res.TimedOut, res.TimedOutMore, want)
	}
}

// EVERY CRON JOB PAST THE DECODER'S BOUND IS COUNTED: it keeps Kimi's own
// cap of 50 a session, and an add past it is counted in the report's more,
// never dropped, as a record Kimi did not write would otherwise be.
//
// Mutation: drop an add past the bound, or keep none past another bound: red.
func TestAKimiRunCountsEveryCronJobPastItsBound(t *testing.T) {
	stream := `{"type":"turn.ended","turn":{"turn_id":"t0","outcome":"completed"}}` + "\n" +
		`{"type":"crewlet.end","asked":false,"code":0}` + "\n" + `{"type":"` + kimiUsageMark + `"}` + "\n"
	for i := range 52 {
		stream += fmt.Sprintf(`{"type":"cron.add","task":{"cron":"* * * * *","prompt":"job %d","recurring":true,"id":"j%d","createdAt":1},"time":1}`, i, i) + "\n"
	}
	res := Kimi{}.Parse([]byte(stream))
	if len(res.Scheduled)+res.ScheduledMore != 52 || !slices.Contains(res.Scheduled, "* * * * * (recurring): job 0") {
		t.Errorf("the run names the pending jobs %q and %d more, want all 52 counted from job 0", res.Scheduled, res.ScheduledMore)
	}
}
