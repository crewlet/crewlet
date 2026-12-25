package statelog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A STOP IS WRITTEN ONCE, AND THE LINE SAYS WHAT RESUMES IT.
//
// The runner's `statelog_applier_stopped` is a stop's only line, and it says
// what the stop costs and what ends it beside the stream and the position it
// froze at. The engine's half of the invariant is its own test, since only a
// booted engine shows which lines it adds.
func TestAStopIsWrittenOnceSayingWhatResumesIt(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, gatingDomain{})
	logs := &lockedBuffer{}
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: gatingDomain{}, Spec: specOf(gatingDomain{}),
		Verifier:   testVerifier(t, gatingDomain{}),
		Applier:    h.applier,
		Fetch:      h.fetch,
		Log:        h.fetch,
		Node:       h.db,
		DB:         h.estate,
		Checkpoint: statelog.Position{Generation: 1},
		Metrics:    h.metrics,
		Logger:     slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	h.fetch.offer(2, env(2, "eviction", "node-b", "op-2", needsLater)) // a gate, unreadable

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := runner.Run(ctx); !errors.Is(err, statelog.ErrStopped) {
		t.Fatalf("Run over a gate this build cannot read returned %v, want a stop", err)
	}

	stops := logRecords(t, logs.Bytes(), "statelog_applier_stopped")
	if len(stops) != 1 {
		t.Fatalf("%d statelog_applier_stopped lines for one stop, want one — "+
			"anything counting the event counts two stops", len(stops))
	}
	line := stops[0]
	for key, want := range map[string]any{
		"level":  "ERROR",
		"domain": gatingDomain{}.Name(),
		"stream": probeStream,
	} {
		if line[key] != want {
			t.Errorf("statelog_applier_stopped %s = %v, want %v", key, line[key], want)
		}
	}
	if position, _ := line["position"].(string); position == "" {
		t.Error("statelog_applier_stopped does not say where the rows froze")
	}
	if cause, _ := line["error"].(string); !strings.Contains(cause, "eviction") {
		t.Errorf("statelog_applier_stopped does not name the record it stopped on: %q", cause)
	}
	detail, _ := line["detail"].(string)
	for _, says := range []string{"refuses", "seats", "reanchor"} {
		if !strings.Contains(detail, says) {
			t.Errorf("statelog_applier_stopped's detail does not say %q — what "+
				"the stop costs and what resumes it was the engine's line's to "+
				"say, and that line is gone: %q", says, detail)
		}
	}
}

// gatedLine is [recordLine] of the one record a gate drops.
func gatedLine(t *testing.T, offer func(h *applyHarness)) map[string]any {
	t.Helper()
	return recordLine(t, "statelog_record_gated", offer)
}

// malformedLine is [recordLine] of the one record its applier says is malformed,
// for each of why.
func malformedLine(t *testing.T, why ...string) map[string]any {
	t.Helper()
	return recordLine(t, "statelog_record_malformed", func(h *applyHarness) {
		h.applier.malformed = map[uint64][]string{1: why}
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	})
}

// recordLine runs a REAL runner over the probe domain on the records offer puts
// on its log and returns the one line named msg it wrote about the first.
func recordLine(t *testing.T, msg string, offer func(h *applyHarness)) map[string]any {
	t.Helper()
	domain := probeDomain{}
	h := newApplyHarness(t, domain)
	logs := &lockedBuffer{}
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: domain, Spec: specOf(domain),
		Verifier:   testVerifier(t, domain),
		Applier:    h.applier,
		Fetch:      h.fetch,
		Log:        h.fetch,
		Node:       h.db,
		DB:         h.estate,
		Checkpoint: statelog.Position{Generation: 1},
		Metrics:    h.metrics,
		Logger:     slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	h.runner = runner
	offer(h)
	if err := h.run(1); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := logRecords(t, logs.Bytes(), msg)
	if len(lines) != 1 {
		t.Fatalf("%d %s lines for one record, want one", len(lines), msg)
	}
	return lines[0]
}

// THE REPLICATION GUIDE SAYS WHAT THE RECORD-GATED LINE CARRIES, UNDER EVERY
// GATE.
//
// The line is a dropped record's only witness, and the guide's row (where the
// `statelog_write_gated` row and the records-gated alarm send an operator) is
// how it is read. So the row is held to every key a gate puts on the line, and
// to every reason that is a gate's ([reasonDecisions]), since the line is
// logged under whichever one dropped the record.
func TestTheReplicationGuideSaysWhatTheRecordGatedLineCarries(t *testing.T) {
	t.Parallel()
	line := gatedLine(t, func(h *applyHarness) {
		h.applier.gate, h.applier.gated[1] = statelog.ReasonEvicted, true
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	})
	row := guideRow(t, "statelog_record_gated")
	for key := range line {
		switch key {
		case slog.TimeKey, slog.LevelKey, slog.MessageKey:
			continue
		}
		if !strings.Contains(row, "`"+key+"`") {
			t.Errorf("the guide's statelog_record_gated row never names `%s`, a "+
				"key the line carries under the gate %v: %s", key, line["gate"], row)
		}
	}
	for _, reason := range statelog.Reasons() {
		if reasonDecisions[reason].gate && !strings.Contains(row, "`"+string(reason)+"`") {
			t.Errorf("the guide's statelog_record_gated row never names `%s`, a gate "+
				"the line is logged under: %s", reason, row)
		}
	}
	if !strings.Contains(row, "`"+metrics.StatelogRecordsGated+"`") {
		t.Errorf("the guide's statelog_record_gated row never names `%s`, which "+
			"counts the lines: %s", metrics.StatelogRecordsGated, row)
	}
}

// guideRow is the replication guide's table row for one log line.
func guideRow(t *testing.T, line string) string {
	t.Helper()
	guide, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "guides", "replication.md"))
	if err != nil {
		t.Fatalf("read the replication guide: %v", err)
	}
	for row := range strings.SplitSeq(string(guide), "\n") {
		if strings.HasPrefix(row, "| `"+line+"` |") {
			return row
		}
	}
	t.Fatalf("the replication guide's table of state-log lines has no %s row", line)
	return ""
}

// lockedBuffer is a log destination safe to write from the loop's goroutine
// while a test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// Bytes is a copy of everything written so far.
func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// logRecords decodes every JSON line with this message.
func logRecords(t *testing.T, written []byte, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(string(written)), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line is not JSON: %q: %v", line, err)
		}
		if record["msg"] == msg {
			out = append(out, record)
		}
	}
	return out
}

// THE RECORDS-GATED ALARM POINTS AT FIELDS ITS LOG LINE CARRIES.
//
// The alarm's remedy sends an operator to a dropped record's one witness, the
// applier's `statelog_record_gated` line, for the node that wrote the record
// (its `writer`). So every name the remedy puts in backticks is held to the
// line: the first is its message, every other a key on it.
func TestTheRecordsGatedRemedyNamesWhatItsLineCarries(t *testing.T) {
	t.Parallel()
	line := gatedLine(t, func(h *applyHarness) {
		h.applier.gate, h.applier.gated[1] = statelog.ReasonEvicted, true
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	})

	alarm, found := find(statelog.Evaluate(statelog.Reading{RecordsGated: 1}),
		statelog.KindRecordsGated)
	if !found {
		t.Fatalf("%s did not fire on one dropped record", statelog.KindRecordsGated)
	}
	// EVERY OTHER SPAN between two backticks is a name.
	parts := strings.Split(alarm.Remedy, "`")
	var named []string
	for i := 1; i < len(parts); i += 2 {
		named = append(named, parts[i])
	}
	if len(named) < 2 || named[0] != "statelog_record_gated" {
		t.Fatalf("the %s remedy %q does not name the statelog_record_gated line "+
			"and a field on it — the line is the only witness a dropped record has",
			statelog.KindRecordsGated, alarm.Remedy)
	}
	for _, key := range named[1:] {
		if _, carried := line[key]; !carried {
			t.Errorf("the %s remedy sends an operator to the line's %q, which the "+
				"line does not carry: %v", statelog.KindRecordsGated, key, line)
		}
	}
	if !strings.Contains(alarm.Remedy, "`writer`") {
		t.Errorf("the %s remedy %q does not name the `writer` — which node wrote "+
			"the record is what an operator reads the line for",
			statelog.KindRecordsGated, alarm.Remedy)
	}
}

// THE MALFORMED LINE NAMES THE RECORD AND EVERY FAULT, and the guide's row every key
// of it: nothing else tells an operator what a malformed record would have said.
//
// Mutation: drop a fault from the line's `why`, its `writer`, or a key from the row,
// and it goes red.
func TestTheReplicationGuideSaysWhatTheMalformedLineCarries(t *testing.T) {
	t.Parallel()
	line := malformedLine(t, "it names no seat", "it names no turn")
	for key, want := range map[string]any{"level": "ERROR", "domain": probeDomain{}.Name(),
		"operation": "probe_edit", "why": "it names no seat; it names no turn"} {
		if line[key] != want {
			t.Errorf("the line's %s is %v, want %v", key, line[key], want)
		}
	}
	for _, key := range []string{"position", "subject", "writer"} {
		if _, carried := line[key]; !carried {
			t.Errorf("the line does not carry `%s`, which says which record it is about: %v", key, line)
		}
	}
	row := guideRow(t, "statelog_record_malformed")
	for key := range line {
		switch key {
		case slog.TimeKey, slog.LevelKey, slog.MessageKey:
			continue
		}
		if !strings.Contains(row, "`"+key+"`") {
			t.Errorf("the guide's row never names `%s`, a key the line carries: %s", key, row)
		}
	}
	if !strings.Contains(row, "`"+metrics.StatelogRecordsMalformed+"`") {
		t.Errorf("the guide's row never names `%s`, which counts the lines: %s",
			metrics.StatelogRecordsMalformed, row)
	}
}

// THE RECORDS-MALFORMED ALARM POINTS AT FIELDS ITS LOG LINE CARRIES, as
// [TestTheRecordsGatedRemedyNamesWhatItsLineCarries] holds the gated one to, and at
// the writer's own refusal beside it.
//
// Mutation: drop the `writer` from the line, or name another key in the remedy.
func TestTheRecordsMalformedRemedyNamesWhatItsLineCarries(t *testing.T) {
	t.Parallel()
	line := malformedLine(t, "it names no seat", "it names no turn")
	alarm, found := find(statelog.Evaluate(statelog.Reading{RecordsMalformed: 1}), statelog.KindRecordsMalformed)
	if !found {
		t.Fatalf("%s did not fire on one malformed record", statelog.KindRecordsMalformed)
	}
	parts, named := strings.Split(alarm.Remedy, "`"), map[string]bool{}
	for i := 1; i < len(parts); i += 2 {
		named[parts[i]] = true
	}
	for _, msg := range []string{"statelog_record_malformed", "executor_turn_end_refused"} {
		if !named[msg] {
			t.Errorf("the remedy names no %s line: %q", msg, alarm.Remedy)
		}
		delete(named, msg)
	}
	for _, key := range []string{"writer", "why"} {
		if !named[key] {
			t.Errorf("the remedy does not name the line's `%s`: %q", key, alarm.Remedy)
		}
	}
	for key := range named {
		if _, carried := line[key]; !carried {
			t.Errorf("the remedy names `%s`, which the line does not carry: %v", key, line)
		}
	}
}

// WHAT IS WRONG WITH A RECORD IS SAID IN AT MOST TWO KIB, whatever the record holds:
// an applier quotes a path or a key as it stands, and one too long is just what may
// be wrong with it. What comes first, naming the object, is kept and the cut marked.
//
// Mutation: write the words as they are given, or cut each instead of them all.
func TestAMalformedLineIsBoundedWhateverTheRecordHolds(t *testing.T) {
	t.Parallel()
	const bound = 2 << 10
	long := strings.Repeat("p", bound-100)
	why, _ := malformedLine(t, `seat "ana": it is at `+long, `seat "ana": it is at `+long)["why"].(string)
	if len(why) > bound || !strings.HasPrefix(why, `seat "ana": it is at ppp`) || !strings.HasSuffix(why, "…") {
		t.Errorf("the line says %d bytes, from %.30q to %q; want at most %d, the seat first and the cut marked",
			len(why), why, why[max(0, len(why)-6):], bound)
	}
}
