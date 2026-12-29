package executor_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyCountStep is one done step of an agy job's stream, at index.
func agyCountStep(index, typ string) string {
	return `{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
		`"step_index":` + index + `,"state":"DONE","step_type":"` + typ + `","usage":{"input_tokens":1,"output_tokens":1}}}`
}

// AN AGY RUN IS COUNTED LIVE BY THE REQUESTS IT SENT, its sub-agents' among
// them: while a background command runs, agy's stream stops at the command's
// `tool ACTIVE` step (measured on 1.5.30), so the live count is the larger of
// the stream's steps and the PreInvocation firings its box recorded, never
// lowered, a checkpoint counted by neither, under a cap or none.
//
// Mutations: the stream alone; the firings alone; the checkpoints counted
// beside the firings; a smaller record lowering the count; an uncapped run
// counted off its stream.
func TestAnAgyRunIsCountedLiveByTheRequestsItSent(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.AntigravityCLI{})
	frozen := []string{`{"event":"init","conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
		`"init":{"cwd":"/tmp/r","tools":[]}}`, agyCountStep("1", "checkpoint"), agyCountStep("2", "agent_response"),
		`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001",` +
			`"step_index":3,"state":"ACTIVE","step_type":"tool"}}`}
	for _, tc := range []struct {
		name    string
		stream  []string
		fired   []string // the record as each read finds it
		turnCap int
		want    int
	}{
		{name: "three sent, the stream frozen", stream: frozen, fired: []string{"\n\n\n"}, turnCap: 30, want: 3},
		{name: "fewer recorded than the stream shows", turnCap: 30, want: 2, fired: []string{"\n"},
			stream: append(append([]string{}, frozen...), agyCountStep("4", "agent_response"))},
		{name: "a smaller record later", stream: frozen, fired: []string{"\n\n\n", "\n"}, turnCap: 30, want: 3},
		{name: "uncapped", stream: frozen, fired: []string{"\n\n\n"}, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := box(t, runner)
			p := paths(b)
			b.Put(executor.AntigravityCLI{}.Output(p).Stdout, strings.Join(tc.stream, "\n")+"\n")
			c := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: tc.turnCap}))
			var got sandbox.RequestCount
			for _, fired := range tc.fired {
				b.Put(p.AgyFired(), fired)
				var err error
				if got, err = c.Read(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			if got.Requests != tc.want {
				t.Errorf("the live count reads %+v, want %d requests", got, tc.want)
			}
		})
	}
}

// AN AGY RUN IS COLLECTED BY THE REQUESTS IT SENT, as its live count and its
// hook count them: a request agy's server answered with a 500 ends the turn
// unretried and writes no step, while its PreInvocation fired (measured on
// 1.5.30), so a run whose firings stand one above its stream's main-loop
// requests made that many more, held to its cap by them. Such a request states
// no spend: the run is charged its stream's, unmarked, whatever it fired. One
// whose box refuses the record says so, and fails by it only under a cap.
//
// Mutations: the collection off the stream alone (the cap judged one short);
// the spend judged off the firings (a run whose one request failed marked
// unknown); an uncapped run's record left unread, or failing the run.
func TestAnAgyRunIsCollectedByTheRequestsItSent(t *testing.T) {
	t.Parallel()
	const conv = `"conversation_id":"0b5e0000-0000-4000-8000-000000000001"`
	start := `{"event":"init",` + conv + `,"init":{"cwd":"/tmp/r","tools":[]}}`
	done := `{"event":"result","result":{` + conv + `,"status":"SUCCESS","response":"done"}}`
	// TWO MAIN-LOOP RESPONSES AND A CHECKPOINT: two steps off the stream, the
	// checkpoint's summary spend alone.
	answered := streamOf(start, agyCountStep("1", "agent_response"), agyCountStep("2", "checkpoint"),
		agyCountStep("3", "agent_response"), done)
	failed := streamOf(start, `{"event":"result","result":{`+conv+`,"status":"ERROR","response":""}}`)
	for _, tc := range []struct {
		name    string
		stream  string
		fired   string
		turnCap int
		within  bool
		refused bool
	}{
		{name: "a 500 past the stream's two, under a cap of two", stream: answered, fired: "\n\n\n", turnCap: 2},
		{name: "as many fired as the stream shows", stream: answered, fired: "\n\n", turnCap: 2, within: true},
		{name: "none recorded", stream: answered, turnCap: 2, within: true},
		{name: "uncapped", stream: answered, fired: "\n\n\n\n\n", within: true, refused: true},
		{name: "its one request a 500", stream: failed, fired: "\n", turnCap: 1, within: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, b := reportedRun(t, executor.AntigravityCLI{}, tc.stream)
			fired := paths(b).AgyFired()
			if tc.fired != "" {
				b.Put(fired, tc.fired)
			}
			if tc.refused {
				b.ReadErr = func(p string) error {
					if p == fired {
						return &sandbox.FileTooLargeError{Path: p, Limit: 1}
					}
					return nil
				}
			}
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: tc.turnCap}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if tc.within == res.TurnCapExceeded {
				t.Errorf("collected exceeded %v under a cap of %d, want %v: %q", res.TurnCapExceeded, tc.turnCap,
					!tc.within, res.Error)
			}
			if !tc.within && !strings.Contains(res.Error, "the run took 3 agent steps") {
				t.Errorf("the verdict says %q, want the 3 requests sent", res.Error)
			}
			held := []sandbox.Withholding{{Piece: sandbox.WithheldRequestRecord, Reason: sandbox.WithheldTooLarge}}
			if tc.refused && (!slices.Equal(res.Withheld, held) || !res.Success) {
				t.Errorf("an uncapped run beside a refused record withheld %v, success %v (%q); want the record "+
					"named and the run standing", res.Withheld, res.Success, res.Error)
			}
			want := strings.Count(tc.stream, `"usage"`)
			if res.InputTokens != want || res.SpendGap != "" {
				t.Errorf("charged %d input tokens, gap %q; want the stream's %d, unmarked", res.InputTokens,
					res.SpendGap, want)
			}
		})
	}
}
