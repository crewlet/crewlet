package executor

import "testing"

// WHAT TELLS ONE CALL FROM ANOTHER IS ALL IT WAS GIVEN, and of a command what it
// runs and where: its other fields say how, and a model words those anew each time
// it runs one again. Two inputs whose fields come in two orders are one.
//
// Mutations, each red: tell a command by all its fields, or another tool's call by
// a shell's alone; leave out where a command runs; keep the fields' order.
func TestACallIsToldByAllItWasGiven(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tool, one, other string
		same             bool
	}{
		"a command named and timed anew": {"Bash", `{"command":"make","description":"Run it","timeout":1}`,
			`{"timeout":9,"description":"Again","command":"make"}`, true},
		"a command left running":       {"run_shell_command", `{"command":"make"}`, `{"command":"make","is_background":true}`, true},
		"another command":              {"Bash", `{"command":"make"}`, `{"command":"make all"}`, false},
		"a command run elsewhere":      {agyRunCommand, `{"CommandLine":"make","Cwd":"/a"}`, `{"CommandLine":"make","Cwd":"/b"}`, false},
		"a shell's call of no command": {"Bash", `{"restart":true}`, `{"restart":false}`, false},
		"an edit":                      {"Edit", `{"path":"a","old":"x"}`, `{"path":"a","old":"y"}`, false},
		"a server's tool with a field named as a shell's": {"mcp__ci__run", `{"command":"make","description":"x"}`,
			`{"command":"make","description":"y"}`, false},
		"fields in another order": {"Edit", `{"path":"a","old":"x"}`, `{ "old": "x", "path": "a" }`, true},
		"a command by itself":     {"shell", "make", "make all", false},
		"no input":                {"Edit", ``, `null`, true},
	} {
		one, other := whatGiven(tc.tool, []byte(tc.one)), whatGiven(tc.tool, []byte(tc.other))
		if same := string(one) == string(other); same != tc.same {
			t.Errorf("%s: %s and %s are told as %q and %q", name, tc.one, tc.other, one, other)
		}
	}
	if what := whatGiven("Edit", []byte("null")); what != nil {
		t.Errorf("an input the stream does not state is told as %q, want nothing", what)
	}
}
