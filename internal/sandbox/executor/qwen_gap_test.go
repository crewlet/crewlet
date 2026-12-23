package executor_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenGapSaid is what the record of a run whose session lost a part says of it.
const qwenGapSaid = "Qwen Code lost part of the session it continues, so the run was also told its history"

// qwenGap is the update Qwen Code replays before record, whose earlier
// conversation it could not read (0.28.4 and 0.31.0).
func qwenGap(record string) map[string]any {
	return map[string]any{"sessionUpdate": "agent_message_chunk",
		"content": map[string]any{"type": "text", "text": "⚠️ History gap: earlier conversation was lost before this " +
			"point (storage interruption) and could not be recovered."},
		"_meta": map[string]any{"source": "history_gap", "qwenTranscript": map[string]any{"sourceRecordIds": []string{record}}}}
}

// qwenChatRecords is the capture named, and the uuid of each of its lines.
func qwenChatRecords(t *testing.T, name string) (held []byte, ids []string) {
	t.Helper()
	held, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", name))
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(held) {
		var record struct {
			UUID string `json:"uuid"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.UUID)
	}
	return held, ids
}

// qwenBriefs is each brief the stand-in was prompted with.
func (r *qwenHelperRun) qwenBriefs(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, saw := range r.standinSaw(t) {
		if brief, ok := saw["brief"].(string); ok {
			out = append(out, brief)
		}
	}
	return out
}

// A QWEN CODE SESSION THAT LOST A PART IS CONTINUED AND ITS AGENT TOLD: of the
// loss, of the work so far as a run without the session would be, and of its own
// brief, whole and last; and the run's session record says so. A gap that a
// compaction follows hides nothing from the model, which is told that
// compaction's summary, and every session kept cut to its newest one replays
// such a gap: that run is prompted with its brief alone.
//
// Mutations, each red: take every gap for a loss, or none; look for a compaction
// anywhere in the file; leave out the history, or the run's own brief.
func TestAQwenSessionThatLostAPartIsToldItsHistory(t *testing.T) {
	t.Parallel()
	const own, history = "Run the probe tools.", "THE WORK SO FAR"
	const record = "id " + qwenCapturedSession + "\ncontinued yes\nwhy \nfrom 1 2 3\nrelease 0.28.4\n"
	note, noteIDs := qwenChatRecords(t, "chat-note.jsonl")
	compacted, ids := qwenChatRecords(t, "chat-compact.jsonl")
	const compaction = 16 // its one chat_compression record
	for name, c := range map[string]struct {
		held  []byte
		gap   string
		fresh string
		lost  bool
	}{
		"no gap":                               {held: note, fresh: history},
		"a gap no compaction follows":          {held: note, gap: noteIDs[12], fresh: history, lost: true},
		"a gap after the compaction":           {held: compacted, gap: ids[compaction+1], fresh: history, lost: true},
		"a gap the compaction ends":            {held: compacted, gap: ids[compaction], fresh: history},
		"a gap before the compaction":          {held: compacted, gap: ids[compaction-3], fresh: history},
		"a gap at a record the file lacks":     {held: compacted, gap: "00000000-dead", fresh: history, lost: true},
		"a run handed no brief for a new one":  {held: note, gap: noteIDs[12], lost: true},
		"a session cut to its newest one only": {held: compacted, gap: ids[compaction], fresh: history},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			recordAt, freshAt := filepath.Join(dir, "session.txt"), filepath.Join(dir, "brief-fresh.md")
			if err := os.WriteFile(recordAt, []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.fresh != "" {
				if err := os.WriteFile(freshAt, []byte(c.fresh+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var replay []map[string]any
			if c.gap != "" {
				replay = append(replay, qwenGap(c.gap))
			}
			if !strings.HasPrefix(name, "a session cut") {
				replay = append(replay, map[string]any{"sessionUpdate": "user_message_chunk",
					"content": map[string]any{"type": "text", "text": "an earlier brief"}})
			}
			run := startQwenHelperAs(t, "load", c.held, "", "acp-note.jsonl",
				map[string]any{"record": recordAt, "freshBrief": freshAt}, "QWEN_FAKE_REPLAY="+string(mustJSON(t, replay)))
			run.finish(t)
			briefs := run.qwenBriefs(t)
			if len(briefs) != 1 {
				t.Fatalf("the run was prompted with %q, want one brief", briefs)
			}
			got, err := os.ReadFile(recordAt)
			if err != nil {
				t.Fatal(err)
			}
			if !c.lost {
				if briefs[0] != own || string(got) != record {
					t.Errorf("a session that lost nothing was prompted with %q, its record %q", briefs[0], got)
				}
				return
			}
			if !strings.HasPrefix(briefs[0], "## Part of this session is missing\n") || !strings.HasSuffix(briefs[0], own) {
				t.Errorf("the prompt does not open with the loss and end with the run's brief: %q", briefs[0])
			}
			if told := strings.Contains(briefs[0], history); told != (c.fresh != "") {
				t.Errorf("the prompt tells the work so far: %v, want %v: %q", told, c.fresh != "", briefs[0])
			}
			want := strings.Replace(record, "why \n", "why \nunchecked "+qwenGapSaid+"\n", 1)
			if string(got) != want {
				t.Errorf("the run's session record is %q, want %q", got, want)
			}
		})
	}
}

// A RUN WHOSE SESSION LOST A PART IS COLLECTED AS ONE THAT CONTINUED IT: the record
// its helper leaves gives no reason for a fresh start, which would count the session
// as lost, and the node's log says what is missing. No record's `why` is read beside
// `continued yes`.
//
// Mutation: write the loss as the record's `why`, or read one beside `continued yes`,
// and this goes red.
func TestAQwenRunWhoseSessionLostAPartIsCollectedAsContinued(t *testing.T) {
	const record = "id " + qwenCapturedSession + "\ncontinued yes\nwhy \nfrom 1 2 3\nrelease 0.28.4\n"
	held, ids := qwenChatRecords(t, "chat-note.jsonl")
	at := filepath.Join(t.TempDir(), "session.txt")
	if err := os.WriteFile(at, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	run := startQwenHelperAs(t, "load", held, "", "acp-note.jsonl", map[string]any{"record": at},
		"QWEN_FAKE_REPLAY="+string(mustJSON(t, []map[string]any{qwenGap(ids[12])})))
	run.finish(t)
	left, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ record, logged string }{
		"the record the helper left":    {string(left), qwenGapSaid},
		"a why beside a continued line": {strings.Replace(record, "why ", "why a reason", 1), ""},
	} {
		var logs bytes.Buffer
		logging.Configure(slog.LevelWarn, logging.FormatText, &logs)
		t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
		res := collectRecorded(t, executor.NewQwenCode(), executor.QwenCode{}.Output, c.record, "", "the harness ended", "1")
		if !res.Continued || res.FellBack != "" || res.SessionID != qwenCapturedSession {
			t.Errorf("%s: collected as continued %v, fallen back %q, in session %q, want its session continued: %q",
				name, res.Continued, res.FellBack, res.SessionID, c.record)
		}
		if got := logs.String(); strings.Contains(got, "harness_launch_unchecked") != (c.logged != "") ||
			!strings.Contains(got, c.logged) {
			t.Errorf("%s: logged %q, want %q", name, got, c.logged)
		}
	}
}

// A QWEN CODE SESSION IT READS NOTHING OF IS NOT CONTINUED: Qwen Code leaves out
// the lines it does not know without a word, and would answer with no memory of
// the conversation. The run ends before its prompt, saying so, and is COLLECTED AS A
// REFUSED RESUME, so its session is retired and its round carried on: the commands
// Qwen Code lists behind that end are no turn begun.
//
// Mutation: prompt it all the same, or begin its turn at any event but the helper's
// session line, and this goes red.
func TestAQwenSessionReadAsEmptyIsNotPrompted(t *testing.T) {
	t.Parallel()
	held, _ := qwenChatRecords(t, "chat-note.jsonl")
	run := startQwenHelperAs(t, "load", held, "", "acp-note.jsonl", nil, "QWEN_FAKE_REPLAY=[]")
	lines, code := run.finish(t)
	if briefs := run.qwenBriefs(t); code != 1 || len(briefs) != 0 {
		t.Errorf("the helper exited %d after the briefs %q, want 1 and none", code, briefs)
	}
	ends := typed(lines, "crewlet_qwen_end")
	want := map[string]any{"message": "session/load: Qwen Code reads nothing of session:" + qwenCapturedSession}
	if len(ends) != 1 || !bytes.Equal(mustJSON(t, ends[0]["error"]), mustJSON(t, want)) {
		t.Errorf("the run ended with %v, want the one error %v", ends, want)
	}
	if slices.ContainsFunc(lines, func(l map[string]any) bool { return l["type"] == "crewlet_qwen_session" }) {
		t.Error("the run says it began in the session")
	}
	var stream strings.Builder
	for _, line := range lines {
		stream.Write(append(mustJSON(t, line), '\n'))
	}
	if !strings.Contains(stream.String(), "available_commands_update") {
		t.Fatalf("the stand-in listed no commands, as Qwen Code does after a load: %s", stream.String())
	}
	res := collectRecorded(t, executor.NewQwenCode(), executor.QwenCode{}.Output,
		"id "+qwenCapturedSession+"\ncontinued yes\nwhy \nfrom 1 2 3\nrelease 0.28.4\n", stream.String(), "", strconv.Itoa(code))
	if !res.ResumeRefused || !res.NotStarted || !res.Continued || res.Success {
		t.Errorf("resume refused %v, not started %v, continued %v, success %v (%q), want a refused resume", res.ResumeRefused,
			res.NotStarted, res.Continued, res.Success, res.Error)
	}
}

// A SESSION OF A COMPACTION ALONE IS NOT EMPTY: Qwen Code replays the compaction
// as a line of its own (0.28.4 and 0.31.0), and the model is told its summary.
//
// Mutation: count only the messages a person or the model wrote, and this goes
// red.
func TestAQwenSessionOfACompactionAloneIsPrompted(t *testing.T) {
	t.Parallel()
	held, _ := qwenChatRecords(t, "chat-note.jsonl")
	replay := mustJSON(t, []any{map[string]any{"sessionUpdate": "agent_message_chunk",
		"content": map[string]any{"type": "text", "text": "Compressing context...  \nContext compressed (13135 -> ~9986)"},
		"_meta":   map[string]any{"source": "slash_command", "contextCompression": map[string]any{"phase": "done"}}}})
	run := startQwenHelperAs(t, "load", held, "", "acp-note.jsonl", nil, "QWEN_FAKE_REPLAY="+string(replay))
	if _, code := run.finish(t); code != 0 || len(run.qwenBriefs(t)) == 0 {
		t.Errorf("the helper exited %d after the briefs %q, want the session taken up", code, run.qwenBriefs(t))
	}
}
