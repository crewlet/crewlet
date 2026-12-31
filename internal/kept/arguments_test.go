package kept_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A RECORD OF A COMMAND FOR A SERVER SAYS WHERE IT RAN AND NOT WHAT IT WAS. The
// arguments kept are the ones the table names, so one a model misnames is left
// out with the command, its name too; the call's own arguments are not changed;
// what stands in place of a value reads as left out to whoever compares two calls;
// and a call to any other tool is recorded as it came.
//
// Mutation: list the arguments left out in place of the ones kept, and `cmd` is
// recorded; keep the name of one the tool does not take, and it is named.
func TestARecordOfACommandForAServerLeavesTheCommandOut(t *testing.T) {
	t.Parallel()
	given := map[string]any{"host": "api-1", "command": "mysql -pw", "cmd": "mysql -pw", "stdin": "pw",
		"reason": "disk", "item": "OPS-4", "ask": "ops-lead"}
	for tool, takes := range map[string]map[string]bool{ // whether each is kept
		toolname.SSHRead:    {"host": true, "command": false},
		toolname.SSHOperate: {"host": true, "reason": true, "command": false, "stdin": false},
		toolname.AskToOperate: {"item": true, "ask": true, "host": true, "reason": true, "command": false,
			"stdin": false},
	} {
		want := map[string]any{kept.OtherArgument: kept.Unrecorded}
		for name, keep := range takes {
			if want[name] = kept.Unrecorded; keep {
				want[name] = given[name]
			}
		}
		if got := kept.Arguments(tool, given); !kept.LeavesOut(tool) || !reflect.DeepEqual(got, want) {
			t.Errorf("a record of %s holds %v, want %v", tool, got, want)
		}
		if again := kept.Arguments(tool, want); !reflect.DeepEqual(again, want) {
			t.Errorf("a record of a record of %s holds %v, want what the first does", tool, again)
		}
	}
	if !kept.IsLeftOut(kept.Unrecorded) {
		t.Error("a value no record keeps does not read as one left out")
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

// AN ARGUMENT IS KEPT ONLY WHERE IT IS WHAT THE TOOL TAKES THERE: a server's id, an item
// and a person as one short word, a reason as one line of text. A call a model wrote
// badly puts its command in any of them, and the record of it holds none of those.
//
// Mutation: keep a listed argument whatever its value.
func TestAnArgumentIsRecordedOnlyAsWhatTheToolTakes(t *testing.T) {
	t.Parallel()
	const command = "mysql -popen-sesame-7"
	swallowed := "</parameter>\n<parameter name=\"command\">" + command
	for name, args := range map[string]map[string]any{
		"a word that swallowed the call":   {"host": "api-1" + swallowed, "item": "OPS-4" + swallowed, "ask": "ops" + swallowed},
		"the command behind the word":      {"host": "api-1 " + command, "item": "OPS-4 " + command, "ask": "ops " + command},
		"a list":                           {"host": []any{"api-1", command}, "reason": []any{command}},
		"an object":                        {"host": map[string]any{"command": command}, "reason": map[string]any{"command": command}},
		"a reason that swallowed the call": {"host": "api-1", "reason": "disk" + swallowed},
		"a word longer than any":           {"host": strings.Repeat("open-sesame-7", 5)},
		"no word":                          {"host": ""},
	} {
		for argument, value := range kept.Arguments(toolname.AskToOperate, args) {
			if value != kept.Unrecorded && value != "api-1" {
				t.Errorf("%s: `%s` is recorded as %v, want nothing of it", name, argument, value)
			}
		}
	}
	for argument, value := range map[string]string{"host": "db-1", "item": "0190f3a8-0000-7000-8000-0000000000d1",
		"ask": "ops_lead.2", "reason": "the disk is full: sweep it"} {
		if got := kept.Arguments(toolname.AskToOperate, map[string]any{argument: value}); got[argument] != value {
			t.Errorf("`%s` is recorded as %v, want %q", argument, got[argument], value)
		}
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
