package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A CODEX RUN READS NO OTHER SESSION'S ROLLOUT: two homes may lead to one
// ~/.codex, so another run's rollout, or the person's, is written there while
// this one works. One with a request out, a line torn mid-write and a shell at
// work marks nothing of this run's, adds none of its text and is named to the
// live count by no line, as the run's own sub-agent's beside it is; one whose
// first line does not say whose it is leaves the run's record unread; and one
// that holds no whole line yet, no request, says nothing.
//
// Mutation: list every rollout for any one of the readers, or pass over one
// that does not say whose, and a row goes red.
func TestACodexRunReadsNoOtherSessionsRollout(t *testing.T) {
	t.Parallel()
	const other, sub = "01a280f0-6660-7a52-a95a-ee551a624445", "019a1f62-0000-7000-8000-0000000000a1"
	shells := string(bytes.Join(codexShellsFixture(t, "shalone.rollout.jsonl.gz"), nil)) // other's, its shell left at work
	const out = `{"timestamp":"t","ordinal":90,"type":"turn_context","payload":{"turn_id":"t"}}` + "\n"
	const torn = `{"timestamp":"t","ordinal":91,"type":"token_usage_record","payload":{"note":"ANOTHERS`
	own := strings.ReplaceAll(shells, other, codexThread)
	for _, c := range []struct {
		name, rollout                 string
		unanswered, shell, unread, on bool
	}{
		{"another session's", shells + out + torn, false, false, false, false},
		{"its own sub-agent's", own + out, true, true, false, true},
		{"one that does not say whose", `{"timestamp":"t","ordinal":0,"type":"session_meta","payload":{}}` + "\n" + out, false, false, true, true},
		{"one just begun", `{"timestamp":"t"`, false, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := codexBox(t, codexRolloutFixture(t))
			if err := os.WriteFile(p.SessionRecord(), []byte("id "+codexThread+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p.SessionRecord(), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
			at := filepath.Join(filepath.Dir(codexDated(p)), "rollout-2026-11-21T18-34-00-"+sub+".jsonl")
			if err := os.WriteFile(at, []byte(c.rollout), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "sid=" + codexThread + " tid=" + codexThread + " before=0 packed= r=\n" + codexFinish(p) + codexSpawnedPointer(p) + "finish; spawned\n"
			added, said, code := codexShell(t, p.Home, script)
			if code != 0 {
				t.Fatalf("the script exited %d: %s", code, said)
			}
			for what, want := range map[string]bool{unansweredMark: c.unanswered, codexShellsEvent: c.shell, unreadRecordMark: c.unread} {
				if strings.Contains(added, what) != want {
					t.Errorf("the stream holds %s: %v, want %v", what, !want, want)
				}
			}
			if strings.Contains(added, "ANOTHERS") {
				t.Error("the stream holds the other session's text")
			}
			names, err := os.ReadFile(p.CodexSpawnedRecords())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(names), at) != c.on {
				t.Errorf("the live count is named %q, want the rollout among them: %v", names, c.on)
			}
		})
	}
}
