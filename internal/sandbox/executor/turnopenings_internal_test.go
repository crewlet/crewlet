package executor

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// playNode runs script, a module of node's beside the package's own scripts, on args,
// and decodes the JSON it prints.
func playNode(t *testing.T, into any, script string, args ...string) {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "a box's own scripts run under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	cmd := exec.CommandContext(t.Context(), node, append([]string{"--no-warnings", "--input-type=module", "-e", script}, args...)...) //nolint:gosec // the test's own script
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := json.Unmarshal(out, into); err != nil {
		t.Fatalf("the script printed %s: %v", out, err)
	}
}

// A TURN'S OPENING IS A WHOLE MILLISECOND, whatever a harness's record has: the report
// that names it goes to the note helper with the rest of it. What is no number says no
// opening.
//
// Mutation: keep the instant as the harness wrote it.
func TestATurnsOpeningIsAWholeMillisecond(t *testing.T) {
	t.Parallel()
	var got []any
	playNode(t, &got, `import { turnOpenings } from "./hold_client.mjs"
const turns = turnOpenings()
for (const at of [1000.25, 2000, "3000.5x", NaN, Infinity]) turns.opened(at)
console.log(JSON.stringify([500, 1000.25, 1999, 2000.75, 9000].map((at) => turns.of(at) ?? null)))`)
	if want := []any{nil, 1000.0, 1000.0, 2000.0, 2000.0}; !reflect.DeepEqual(got, want) {
		t.Errorf("work begun at 500, 1000.25, 1999, 2000.75 and 9000 is of the turns %v, want %v", got, want)
	}
}

// A COPILOT TURN THAT FAILED ENDS WITHOUT ITS STOP HOOK, in idle alone, and the request
// after it opens a turn all the same.
//
// Mutation: let a stop alone end a turn.
func TestTheTurnAfterAFailedCopilotTurnIsItsOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var got [][]map[string]any
	playNode(t, &got, `import childProcess from "node:child_process"
import { EventEmitter } from "node:events"
import { syncBuiltinESMExports } from "node:module"
import { PassThrough } from "node:stream"
const reports = []
childProcess.spawn = () => {
  const child = new EventEmitter()
  child.stdout = new PassThrough()
  child.stdin = { write: (line) => { const { report } = JSON.parse(line); if (report) reports.push(report.work); return true }, end() {}, on() {} }
  return child
}
syncBuiltinESMExports()
const { holding } = await import("./copilot_hold.mjs")
const dir = process.argv[1]
const tasks = []
const shell = (id, at) => tasks.push({ id, type: "shell", status: "running", command: "make " + id, startedAt: new Date(at).toISOString(), executionMode: "detached" })
const held = holding({ hold: { helper: "helper", url: "https://engine.example.com/hold", tries: dir + "/tries", asking: dir + "/asking", stopped: dir + "/stopped", unheardMs: 60000 },
  session: () => ({ rpc: { tasks: { list: async () => ({ tasks }), register: async () => ({ task: { id: "client-1", sequence: 1 } }) } } }),
  stepsLeft: () => undefined, warn: (line) => console.error(line), ending() {} })
held.turn(1000)
shell("a", 1100)
await held.stopping()
held.idle()
held.turn(2000)
held.idle() // it failed: no stop comes
held.turn(3000)
shell("b", 3500)
held.turn(4000) // a further request of the same turn
await held.stopping()
held.idle()
process.stdout.write(JSON.stringify(reports.slice(-1)), () => process.exit(0))`, dir)
	want := map[string]any{"shell-a-1100": 1000.0, "shell-b-3500": 3000.0}
	dated := map[string]any{}
	for _, work := range got {
		for _, w := range work {
			dated[w["id"].(string)] = w["turn_opened_ms"]
		}
	}
	if !reflect.DeepEqual(dated, want) {
		t.Errorf("the run dates its shells %v, want %v", dated, want)
	}
}
