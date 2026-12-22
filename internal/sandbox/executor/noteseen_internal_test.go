package executor

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY RECORD THAT DATES A NOTE DATES IT BETWEEN THE STEP BEFORE IT AND THE REPLY
// THAT READ IT, off a recorded session of each harness: past the last call of that
// step, so an answer the step posted never counts for the note, and no later than
// the reply, so the reply's own answer does.
//
// Mutations: date a Hermes note by its row, stamped as it is stored after the
// reply; a Kimi one by its line, or a Muse one by its hook's end, which other calls
// of the batch may follow; a Copilot one by the usage record's line, written once
// the reply is in.
func TestARecordDatesANoteBetweenItsStepAndTheReplyThatReadIt(t *testing.T) {
	t.Parallel()
	at := func(stamp string) time.Time {
		t.Helper()
		out, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	one := func(held []heldNote, err error) (time.Time, error) {
		if err != nil || len(held) != 1 {
			t.Errorf("held %v (%v), want one note", held, err)
			return time.Time{}, err
		}
		return held[0].seen, nil
	}
	ctx := t.Context()
	for name, tc := range map[string]struct {
		read              func() (time.Time, error)
		step, seen, reply time.Time
	}{
		QwenCodeName: {func() (time.Time, error) {
			return one(qwenNotesHeld(ctx, bytes.NewReader(recordedQwenChat(t, "chat-note.jsonl")),
				qwenTakes("MARK-R6-START drained note MARK-R6-END"), nil, 0, qwenTestBound, nil))
		}, at("2026-11-22T16:44:06.493Z"), at("2026-11-22T16:44:09.583Z"), at("2026-11-22T16:44:09.664Z")},
		CodexName: {func() (time.Time, error) {
			return one(codexNotesHeld(ctx, bytes.NewReader(codexFixture(t, "steered/note-in-a-tool.rollout.jsonl")),
				[]ServedTake{{InboxID: "one", Digest: ItemDigest("NOTE-ONE please also check X")}}, 0, nil))
		}, at("2026-12-17T05:26:48.99Z"), at("2026-12-17T05:26:57.096Z"), at("2026-12-17T05:26:57.156Z")},
		CopilotName: {func() (time.Time, error) {
			return one(copilotNotesHeld(ctx, bytes.NewReader(copilotFixture(t, "steered.events.jsonl")),
				served("msg_inbox1"), nil))
		}, at("2026-12-19T22:12:39.006Z"), at("2026-12-19T22:12:43.114Z"), at("2026-12-19T22:12:43.132Z")},
		KimiName: {func() (time.Time, error) {
			return one(kimiNotesHeld(ctx, bytes.NewReader(kimiFixture(t, "2.7.2", "steered.wire.jsonl")),
				kimiServed(kimiSteeredInbox), nil))
		}, time.UnixMilli(1795325835271), time.UnixMilli(1795325840336), time.UnixMilli(1795325840350)},
		HermesName: {func() (time.Time, error) {
			return one(hermesNotesHeld(ctx, bytes.NewReader(hermesNoteRows(t, func(int64, map[string]any) {})),
				[]ServedTake{{InboxID: "n-1", Digest: ItemDigest(hermesSteeredNote)}}, 0, nil))
		}, time.UnixMicro(1795392105783230), time.UnixMicro(1795392116365741), time.UnixMicro(1795392116365742)},
		PiName: {func() (time.Time, error) {
			return one(piNotesHeld(ctx, bytes.NewReader(piFixture(t, "steered.session.jsonl")),
				[]ServedTake{{InboxID: "inbox-steer-1"}}, nil))
		}, at("2026-11-22T08:45:43.855Z"), at("2026-11-22T08:45:45.939Z"), at("2026-11-22T08:45:45.963Z")},
		MuseName: {func() (time.Time, error) {
			held, err := museHeld(ctx, bytes.NewReader(bytes.Join(museLines(t, "hooks.session.jsonl"), nil)),
				museHooksDigest, map[string]bool{museToken("1"): true}, nil)
			return held[museToken("1")], err
		}, time.UnixMicro(1795340353035821), time.UnixMicro(1795340358669056), time.UnixMicro(1795340358685082)},
	} {
		got, err := tc.read()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// TO THE MICROSECOND, which a time written in seconds keeps.
		if !got.Round(time.Microsecond).Equal(tc.seen) {
			t.Errorf("%s: the note was seen at %s, want %s", name, got, tc.seen)
		}
		if !tc.step.Before(tc.seen) || tc.reply.Before(tc.seen) { //fixedwait:stated a recording's own instants
			t.Errorf("%s: %s is not between the step's last call %s and the reply %s", name, tc.seen, tc.step, tc.reply)
		}
	}
}

// recordedQwenChat is a 0.28.4 chat file of testdata.
func recordedQwenChat(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A NOTE WHOSE REQUEST THE RECORD DOES NOT DATE IS HELD ALL THE SAME, AT NO TIME: a
// time guessed would count an answer of the step in flight.
//
// Mutation: fall back on the note's own line.
func TestANoteItsRecordDoesNotDateIsHeldAtNoTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	kimi := `{"type":"context.append_message","time":1795325840311,"message":{"role":"user","content":[],"id":"` +
		KimiNoteID("one") + `"}}` + "\n" + `{"type":"usage.record","time":1795325840352,"usageScope":"turn"}` + "\n"
	held, err := kimiNotesHeld(ctx, strings.NewReader(kimi), kimiServed("one"), nil)
	if err != nil || len(held) != 1 || !held[0].seen.IsZero() {
		t.Errorf("a Kimi note no step began after = %v (%v), want it held at no time", held, err)
	}
	// ITS BLOCK LANDED WITH THE REPLY UNDER WAY: no response opened after it.
	muse := museNoteRun("c1", museToken("1")) + "\n" + museEventLine(`{"kind":"model_completed"}`) + "\n"
	seen, err := museHeld(ctx, strings.NewReader(muse), museHooksDigest, map[string]bool{museToken("1"): true}, nil)
	if at, ok := seen[museToken("1")]; err != nil || !ok || !at.IsZero() {
		t.Errorf("a Muse take no response opened after = %v (%v), want it held at no time", seen, err)
	}
}

// A GROK TAKE COUNTS THE CALLS THAT SURELY REACHED THE BRIDGE SINCE IT, its record
// holding no time: one answered, a refusal among them, the bridge logging both; not
// one Grok Build failed itself, one of another server or its own tool, one with no
// answer yet, nor one of the reply before.
//
// Mutations: count every call, and one the bridge never logged moves the instant
// back into the step before; count the reply the take's hook followed.
func TestAGrokTakeCountsTheCallsThatReachedTheBridgeSinceIt(t *testing.T) {
	t.Parallel()
	line := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	text := func(s string) []any { return []any{map[string]any{"text": map[string]any{"text": s}}} }
	call := func(id, tool string) string {
		return line(map[string]any{"assistant": map[string]any{"content": []any{map[string]any{
			"toolCall": map[string]any{"toolCallId": id, "toolName": tool, "argsJson": "{}"}}}}})
	}
	result := func(id, says string) string {
		return line(map[string]any{"tool": map[string]any{"toolCallId": id, "content": text(says)}})
	}
	token := claudeTakeToken(grokNotesTake)
	note := line(map[string]any{"user": map[string]any{"content": text("## A note from ada\n\nstop")},
		"hook": "PostToolUse", "take": token})
	before := call("c0", "crewlet_ab12cd__post") + result("c0", "posted") + note
	for name, tc := range map[string]struct {
		record string
		want   int
	}{
		"no call since": {before + line(map[string]any{"assistant": map[string]any{"content": text("done")}}), 0},
		"one answered":  {before + call("c1", "crewlet_ab12cd__post") + result("c1", "posted"), 1},
		"one refused by the bridge": {before + call("c1", "crewlet_ab12cd__post") +
			result("c1", "refused: this seat may not post here"), 1},
		"one it failed itself, one answered": {before + call("c1", "crewlet_ab12cd__slow") +
			result("c1", "Error: MCP error -32001: Request timed out") + call("c2", "crewlet_ab12cd__post") +
			result("c2", "posted"), 1},
		"one unanswered": {before + call("c1", "crewlet_ab12cd__post"), 0},
		"its own tool, and other servers'": {before + call("c1", "Shell") + result("c1", "exit: 0") +
			call("c2", "github__issue") + result("c2", "ok") + call("c3", "crewlet_docs_1__read") + result("c3", "ok"), 0},
	} {
		held, err := grokHeld(t.Context(), strings.NewReader(tc.record), nil)
		if err != nil || !maps.Equal(held, map[string]int{token: tc.want}) {
			t.Errorf("%s: held %v (%v), want the take with %d calls since", name, held, err, tc.want)
		}
	}
	var receipts sandbox.TakeReceipts
	receipts.Saw("one", time.Time{})
	if receipts.Seen != nil {
		t.Errorf("a take of no known time is dated %v", receipts.Seen)
	}
}
