package executor

import (
	"fmt"
	"testing"
)

// THE REPORTED WINDOW IS THE MAIN THREAD'S MODEL'S, as the newest result states
// it: never a sub-agent's or a side call's, whose smaller model holds nothing of
// the session, and the newer model's where the thread moved to one. A result that
// states no window for that model, or no result, reports none.
//
// Mutation: keep the least window or the largest, read a sub-agent's line as the
// thread's, match the names unread, or keep the first result's, and a case goes red.
func TestTheReportedWindowIsTheMainThreadsModels(t *testing.T) {
	t.Parallel()
	line := func(parent, model string) string {
		return `{"type":"assistant","parent_tool_use_id":` + parent + `,"message":{"id":"m1","model":"` + model +
			`","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`
	}
	main := func(model string) string { return line("null", model) }
	result := func(models string) string {
		return `{"type":"result","subtype":"success","is_error":false,"result":"done",` +
			`"session_id":"0b9e8f1c-2d3a-4b5c-8d7e-6f5a4b3c2d1e","model_usage_since_last_result":{` + models + `}}`
	}
	model := func(name string, window int) string {
		return fmt.Sprintf(`"%s":{"inputTokens":1,"outputTokens":1,"contextWindow":%d}`, name, window)
	}
	both := model("claude-haiku-4-5", 200_000) + "," + model("claude-opus-5-5", 1_000_000)
	for name, tc := range map[string]struct {
		lines []string
		want  int64
	}{
		"a side call's smaller model": {[]string{main("claude-opus-5-5"), result(both)}, 1_000_000},
		"a thread on the smaller":     {[]string{main("claude-haiku-4-5"), result(both)}, 200_000},
		"an answer's dated id":        {[]string{main("claude-haiku-4-5-20251001"), result(both)}, 200_000},
		"a sub-agent's reply last": {[]string{main("claude-opus-5-5"), line(`"toolu_1"`, "claude-haiku-4-5"),
			result(both)}, 1_000_000},
		"a thread that moved": {[]string{main("claude-opus-5-5"), main("claude-haiku-4-5"), result(both)}, 200_000},
		"the newest result's": {[]string{main("claude-opus-5-5"), result(model("claude-opus-5-5", 1_000_000)),
			main("claude-opus-5-5"), result(model("claude-opus-5-5", 400_000))}, 400_000},
		"a model stated with no window": {[]string{main("claude-opus-5-5"),
			result(`"claude-opus-5-5":{"inputTokens":1}`)}, 0},
		"a model the result does not name": {[]string{main("claude-opus-5-5"),
			result(model("claude-haiku-4-5", 200_000))}, 0},
		"no result": {[]string{main("claude-opus-5-5")}, 0},
	} {
		d := ClaudeCode{}.Events().(*claudeEvents)
		for _, l := range tc.lines {
			d.Line([]byte(l))
		}
		if got := d.reportedWindow(); got != tc.want {
			t.Errorf("%s: the run reported %d, want %d", name, got, tc.want)
		}
	}
}

// ONE VERSION IS ONE MODEL HOWEVER IT IS SPELLED, AND TWO ARE NEVER ONE: a date,
// a `[1m]`, a platform's prefix and suffix are spelling; a version number is not.
//
// Mutation: drop a version's number, or leave a spelling in the name, and a pair
// goes red.
func TestAModelsVersionIsItsFamilyAndNumbers(t *testing.T) {
	t.Parallel()
	for _, same := range [][]string{
		{"claude-sonnet-4-5", "claude-sonnet-4-5-20250929", "claude-sonnet-4-5[1m]", "claude-sonnet-4-5@20250929",
			"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "anthropic.claude-sonnet-4-5", "Claude-Sonnet-4-5 ",
			"anthropic/claude-sonnet-4-5"},
		{"claude-opus-4", "claude-opus-4-0", "claude-opus-4-20250514", "claude-opus-4@20250514", "claude-opus-4-0[1m]"},
		{"claude-3-7-sonnet-latest", "claude-3-7-sonnet-20250219", "claude-3-7-sonnet", "claude-3-7-sonnet-v1@20250219"},
		{"claude-quartz-9", "claude-quartz-9-20300102[1m]"},
		{"My-Gateway-Model", "my-gateway-model[1m]"},
	} {
		for _, other := range same[1:] {
			if a, b := claudeVersionOf(same[0]), claudeVersionOf(other); a != b {
				t.Errorf("%q is %q and %q is %q; want one model", same[0], a, other, b)
			}
		}
	}
	named := map[string]string{}
	for _, id := range []string{"claude-sonnet-5", "claude-sonnet-5-1", "claude-sonnet-5-5", "claude-sonnet-5-15", "claude-sonnet-4-5",
		"claude-sonnet-4", "claude-opus-5", "claude-opus-5-5", "claude-opus-4-1", "claude-opus-4", "claude-haiku-5-5",
		"claude-3-5-sonnet", "claude-3-7-sonnet", "claude-3-sonnet", "claude-3-opus", "claude-fable-5", "claude-fable-5-1",
		"claude-fable-5-2", "claude-sonnet-5-preview", "my-model-1", "my-model-2", ""} {
		v := claudeVersionOf(id)
		if other, taken := named[v]; taken {
			t.Errorf("%q and %q are both %q; want two models", id, other, v)
		}
		named[v] = id
	}
}
