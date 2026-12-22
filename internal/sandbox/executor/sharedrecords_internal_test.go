package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// siblingBoxes is two boxes of one engine host, each ~/.qwen, ~/.grok and
// ~/.codex a link to one directory outside both homes where shared.
func siblingBoxes(t *testing.T, shared bool) [2]sandbox.Sandbox {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var boxes [2]sandbox.Sandbox
	theirs := t.TempDir()
	for i := range boxes {
		box, err := local.Create(t.Context(), sandbox.Spec{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { box.Close(t.Context()) })
		boxes[i] = box
		for _, dir := range []string{".qwen", ".grok", ".codex"} {
			if shared {
				put(t, theirs, dir+"/theirs", "")
				link(t, filepath.Join(theirs, dir), filepath.Join(PathsFor(box).Home, dir))
			}
		}
	}
	return boxes
}

// A QWEN RUN IS CHARGED THE USAGE LINES THAT NAME ITS BOX'S HOME: where another
// box's home leads to the same ~/.qwen, the lines of a Qwen Code that worked in
// this home are the run's, its own shell's among them, however many another
// box's stand beside them; another box's are not, and alone they are the run's
// line missing. One that names neither leaves no total. In a ~/.qwen of the
// box's own every line is the run's.
//
// Mutations, each red: count every line; count another box's as unnamed; pass
// one that names neither over; hold others' lines to the run's bound; tell the
// lines of a ~/.qwen in the home apart.
func TestAQwenRunIsChargedTheUsageLinesThatNameItsHome(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{true, false} {
		boxes := siblingBoxes(t, shared)
		paths := PathsFor(boxes[0])
		line := func(project string) string {
			return `{"sessionId":"s","project":"` + project + `","models":{"m":{"requests":1,"inputTokens":10,"outputTokens":5,"cachedTokens":0}}}` + "\n"
		}
		own, nested := line(paths.Home+"/workspace"), line(paths.Home+"/workspace/repo/sub")
		others, elsewhere := line(PathsFor(boxes[1]).Home+"/workspace"), line("/tmp")
		for _, c := range []struct {
			name, file      string
			requests, alone int // with the directory shared, and in the home
			unwritten       bool
		}{
			{"its own", own, 1, 1, false},
			{"one its shell started", own + nested, 2, 2, false},
			{"another box's beside it", others + own + others, 1, 3, false},
			{"more of another box's than a run writes", strings.Repeat(others, qwenUsageMaxLines) + own, 1, 0, false},
			{"another box's alone", others, 0, 1, true},
			{"one started elsewhere", own + elsewhere, 0, 2, false},
			{"one that names no directory", own + line(""), 0, 2, false},
			{"another box's name, longer", own + line(PathsFor(boxes[1]).Home+"2/workspace"), 0, 2, false},
		} {
			t.Run(c.name+map[bool]string{true: "/shared", false: "/in the home"}[shared], func(t *testing.T) {
				put(t, paths.WorkDir(), filepath.Base(paths.QwenUsageBefore()), "0\n")
				put(t, paths.QwenDir(), "usage_record.jsonl", c.file)
				total, err := QwenCode{}.usageTotal(t.Context(), boxes[0], paths, &recordSpend{})
				want, unwritten := c.requests, c.unwritten
				if !shared {
					want, unwritten = c.alone, false
				}
				if err != nil || total.requests != want || total.unwritten != unwritten || (total.why == "") != (want > 0) {
					t.Errorf("the total reads %+v (%v), want %d requests, unwritten %v", total, err, want, unwritten)
				}
			})
		}
	}
}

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
