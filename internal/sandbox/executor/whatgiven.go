package executor

import (
	"bytes"
	"encoding/json"
	"slices"
)

// shellTools is the tools the harnesses run a command with, as their streams
// name them.
var shellTools = []string{"Bash", "Monitor", "bash", "run_shell_command", "monitor", "run_terminal_command", "shell",
	hermesTerminal, agyRunCommand}

// shellRunFields is the fields of a shell's input that say what it runs and where.
// Every other is how: what the model calls the command, how long it waits for
// it, whether it waits at all. A model words those anew each time it runs one
// command again, which would make every try another call.
var shellRunFields = []string{"command", "CommandLine", "cwd", "Cwd", "workdir", "directory", "dir_path"}

// whatGiven is what tells a call of tool from another ([runstep.Tally.Call]): the
// whole of input, as the stream states it, its fields in one order; a shell's by
// [shellRunFields] alone. Nothing where the stream states none.
func whatGiven(tool string, input []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		// No object: a command by itself, or a patch or a server's arguments as text.
		return bytes.TrimSpace(input)
	}
	if fields == nil {
		return nil
	}
	if slices.Contains(shellTools, tool) {
		runs := map[string]json.RawMessage{}
		for _, name := range shellRunFields {
			if value, ok := fields[name]; ok {
				runs[name] = value
			}
		}
		if len(runs) > 0 {
			fields = runs
		}
	}
	// What was just read as JSON: it always encodes.
	what, _ := json.Marshal(fields)
	return what
}
