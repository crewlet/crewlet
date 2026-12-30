package kept_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A RECORD OF A COMMAND FOR A SERVER SAYS WHERE IT RAN AND NOT WHAT IT WAS. The
// arguments kept are the ones the table names, so one a model misnames is left
// out with the command; the call's own arguments are not changed; what stands in
// place of a value reads as left out to whoever compares two calls; and a call to
// any other tool is recorded as it came.
//
// Mutation: list the arguments left out in place of the ones kept, and `cmd` is
// recorded.
func TestARecordOfACommandForAServerLeavesTheCommandOut(t *testing.T) {
	t.Parallel()
	given := map[string]any{"host": "api-1", "command": "mysql -pw", "cmd": "mysql -pw", "stdin": "pw",
		"reason": "disk", "item": "OPS-4", "ask": "ops-lead"}
	for tool, keeps := range map[string][]string{
		toolname.SSHRead:      {"host"},
		toolname.SSHOperate:   {"host", "reason"},
		toolname.AskToOperate: {"item", "ask", "host", "reason"},
	} {
		got := kept.Arguments(tool, given)
		if len(got) != len(given) || !kept.LeavesOut(tool) {
			t.Fatalf("a record of %s holds %v, want each argument named", tool, got)
		}
		for name, value := range got {
			if keep := slices.Contains(keeps, name); keep && value != given[name] ||
				!keep && (value != kept.Unrecorded || !kept.IsLeftOut(value)) {
				t.Errorf("a record of %s holds its `%s` as %v, want it kept: %v", tool, name, value, keep)
			}
		}
	}
	if given["command"] != "mysql -pw" {
		t.Error("the call's own arguments were changed by recording them")
	}
	if got := kept.Arguments("get_page", given); kept.LeavesOut("get_page") || !reflect.DeepEqual(got, given) {
		t.Errorf("a record of any other call holds %v, want it as it came", got)
	}
	if kept.Arguments(toolname.SSHRead, nil) != nil {
		t.Error("a call whose arguments are not known is recorded as one with some")
	}
}

// AN INPUT A HARNESS WROTE IS RECORDED BY THE SAME RULE: whole, or cut short, when
// it still says the server it shows whole. One that does not read is left out
// whole.
//
// Mutation: keep a text that is no JSON object, or the value a cut fell in.
func TestAnInputIsRecordedAsFarAsItReads(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"whole":                  `{"command":"mysql -pw","host":"api-1"}`,
		"cut in its command":     `{"host":"api-1","command":"mysql -p`,
		"cut after its command":  `{"command":"mysql -pw","host":"api-1","stdin":`,
		"cut in a word misnamed": `{"host":"api-1","command":{"line":"mysql -pw`,
	} {
		var got map[string]any
		recorded := kept.ArgumentsText(toolname.SSHRead, text)
		if err := json.Unmarshal([]byte(recorded), &got); err != nil || got["host"] != "api-1" ||
			got["command"] != kept.Unrecorded {
			t.Errorf("an input %s is recorded as %s (%v), want its server alone", name, recorded, err)
		}
	}
	for name, text := range map[string]string{"with a tail": `{"host":"api-1"} mysql -pw`, "no object": `"mysql -pw"`,
		"cut in its server": `{"host":"mysql -p`, "cut in a name": `{"mysql -p`} {
		if got := kept.ArgumentsText(toolname.SSHRead, text); strings.Contains(got, "mysql") ||
			!strings.Contains(got, kept.Unrecorded) {
			t.Errorf("an input %s is recorded as %q, want nothing of it", name, got)
		}
	}
	if got := kept.ArgumentsText(toolname.SSHRead, ""); got != "" {
		t.Errorf("an input nobody told is recorded as %q", got)
	}
	if got := kept.ArgumentsText("Bash", `{"command":"ls`); got != `{"command":"ls` {
		t.Errorf("another tool's input is recorded as %q, want it as it came", got)
	}
}
