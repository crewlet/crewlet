package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN ASKS FROM ITS STOP HOOK what to do with the work its main
// agent leaves running, as the runs of hookhold.go do: a plugin of the run's own
// runs the note helper's claude-hook at each Stop, whose words say what is this
// harness's alone (internal/notehelper's claudehook.go). It reads the run's
// stream, where `--include-hook-events` has Claude Code write what each hook
// answered. Once the engine ends the run, the script ends the harness inside that
// hook ([claudeEnds]).

// claudeHoldPluginName is that plugin's name, one of the run's own
// ([sandbox.SkillNamespace]).
const claudeHoldPluginName = sandbox.SkillNamespace + "-hold"

// claudeHoldFloor is the oldest release a run asks on: 2.1.310, the oldest its
// hook was measured on (2.1.358 likewise): it held a command hook for 13 minutes
// past the default limit, listed background work while the hook waited, kept the
// result of a run ended inside it, and wrote each hook's answer on its stream.
const claudeHoldFloor = "2.1.310"

// claudeShellMost is the longest `timeout` a run lets its agent give a shell, in
// place of Claude Code's own ten minutes, which ends a background shell too,
// whoever waits for it: a day, twelve times a hold's longest check, so a job the
// agent keeps the run open for is ended by its own bound and never by this. The
// DEFAULT stays the harness's: raised as well, a command that hangs in the
// foreground would hold its turn as long.
const claudeShellMost = 24 * time.Hour

// claudeBlockCap is how many blocks in a row Claude Code lets a turn's Stop hooks
// make in a run that asks, in place of its own eight: every note of a hold is one.
// A THOUSAND is past what a hold reaches, a note per piece of work and one a
// check; the note helper holds every hook but the run's own to the eight.
const claudeBlockCap = 1000

// claudeBlockCapVar is the variable Claude Code reads that number from.
const claudeBlockCapVar = "CLAUDE_CODE_STOP_HOOK_BLOCK_CAP"

// ClaudeHoldPlugin is the plugin holding the hook that asks.
func (p Paths) ClaudeHoldPlugin() string { return p.WorkDir() + "/claude-hold" }

// ClaudeTakeConfig is what that hook takes a held run's note with.
func (p Paths) ClaudeTakeConfig() string { return p.WorkDir() + "/claude-take.json" }

// ClaudeTakeConfigFresh is ClaudeTakeConfig for a fresh session ([freshRoute]).
func (p Paths) ClaudeTakeConfigFresh() string { return p.WorkDir() + "/claude-take-fresh.json" }

// ClaudeSaid holds the last words of the turn that hook last fired at, a JSON
// string.
func (p Paths) ClaudeSaid() string { return p.WorkDir() + "/claude-said" }

// asksHold implements [holdAsker]: its plugin's Stop hook asks, where the run has
// a hold route.
func (ClaudeCode) asksHold() {}

// shellLimit implements [shellLimiter].
func (ClaudeCode) shellLimit() string {
	return "Claude Code stops a background shell 10 minutes after its start, even while the run is kept open for " +
		"it, unless the call that started it asked for a longer `timeout`. That cannot be changed later, so start " +
		"one that may take longer with a `timeout` as long as it may need: up to " +
		strconv.FormatInt(claudeShellMost.Milliseconds(), 10) + " ms (24 hours), unless this box sets less."
}

// writeClaudeHold writes what a run asks with: its route, the config its hook
// takes a note with, and the plugin. Nothing for a run that asks nothing.
func writeClaudeHold(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
	paths Paths) error {

	if req.Hold == "" {
		return nil
	}
	if err := writeHookHold(ctx, box, req, session, paths); err != nil {
		return err
	}
	take, err := hookTakeConfig(req.MCPServers, req.Steer, sandbox.SkillWiring{}, "")
	if err != nil {
		return err
	}
	stream := ClaudeCode{}.Output(paths).Stdout
	words := append([]string{paths.ClaudeNoteHelper(), "-adapter", "claude-hook", "-config", paths.ClaudeTakeConfig(),
		"-stream", stream, "-report", stream, "-out", paths.ClaudeSaid()}, hookHoldArgs(paths)...)
	words = append(words, hookCapArgs(req.Limits.MaxTurns)...)
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellword.Quote(w)
	}
	files := map[string]any{
		paths.ClaudeTakeConfig(): json.RawMessage(take),
		paths.ClaudeHoldPlugin() + "/.claude-plugin/plugin.json": claudeSkillsManifest{Name: claudeHoldPluginName,
			Description: "Asks what to do with work this run leaves running."},
		paths.ClaudeHoldPlugin() + "/hooks/hooks.json": map[string]any{"hooks": map[string]any{claudeEventFinish: []any{
			map[string]any{"hooks": []claudeCommandHook{{Type: "command", Command: strings.Join(quoted, " "),
				Timeout: hookHoldSeconds}}}}}},
	}
	if f := freshSessionWiring(req, session); f != nil {
		fresh, ferr := hookTakeConfig(f.MCPServers, f.Steer, sandbox.SkillWiring{}, "")
		if ferr != nil {
			return ferr
		}
		files[paths.ClaudeTakeConfigFresh()] = json.RawMessage(fresh)
	}
	for file, content := range files {
		raw, merr := json.MarshalIndent(content, "", "  ")
		if merr != nil {
			return merr
		}
		if err = box.WriteFile(ctx, file, raw); err != nil {
			return fmt.Errorf("executor: writing what a Claude Code run asks with: %w", err)
		}
	}
	return nil
}

// claudeHoldGate is the part of a run's script, after the checkouts' gate, which
// readies the helper, that starts the plugin. WHERE IT CAN'T, THE RUN STARTS
// WITHOUT IT, says so and ends by the default policy, whose sub-agents it waits
// for: a release older than [claudeHoldFloor], a box with no helper, or one whose
// settings run no plugin's hook ([Paths.ClaudeHooksOffBy]), which refuses no run
// for this alone. The shells' bound is raised with the plugin or without
// ([claudeShellMost]), since the agent is told of it before its box is known; a
// value the box sets stands, as does a larger cap of its own on blocks.
func claudeHoldGate(req sandbox.RunRequest, paths Paths) string {
	if req.Hold == "" {
		return ""
	}
	q := shellword.Quote
	return fmt.Sprintf(`[ -n "${BASH_MAX_TIMEOUT_MS+set}" ] || export BASH_MAX_TIMEOUT_MS=%[1]d
if ! at %[2]s; then heldwhy="this box runs Claude Code $n, older than %[3]s, the oldest that asks"
elif [ ! -x %[4]s ]; then heldwhy='this box has no build of the program that asks'
elif [ -s %[5]s ]; then heldwhy=$(cat %[5]s)
else heldwhy=; set -- "$@" --plugin-dir %[6]s --include-hook-events
  %[8]s || export %[9]s=%[7]d
fi
[ -z "$heldwhy" ] || printf 'crewlet: the run does not ask what to do with work it leaves running: %%s. Its sub-agents are waited for and its shells end with it\n' "$heldwhy" >&2
`, claudeShellMost.Milliseconds(), floorArgs(claudeHoldFloor), claudeHoldFloor, q(paths.ClaudeNoteHelper()),
		q(paths.ClaudeHooksOffBy()), q(paths.ClaudeHoldPlugin()), claudeBlockCap,
		sizePast(claudeBlockCapVar, claudeBlockCap-1), claudeBlockCapVar)
}

// claudeHoldRoute is the part of it, once the session is decided, that hands a
// session the script started of its own the route and the take under its token.
func claudeHoldRoute(req sandbox.RunRequest, session Session, paths Paths) string {
	gate := hookHoldGate(req, session, paths)
	if gate == "" {
		return ""
	}
	return gate + freshRoute(paths.ClaudeTakeConfig(), paths.ClaudeTakeConfigFresh())
}

// claudeHeldLooks is how many looks in a row, one a second, a run that only its
// shells hold is left to a Stop hook or a turn's beat whose mark stands. The
// harness opens a turn at once on what that hook answered, so a mark that stands
// longer beside a finished turn is that of a hook or a beat that died.
const claudeHeldLooks = 30

// claudeEnds is [overWatch]'s condition and stop, and what the script reads of
// them after, for a run that asks (hold) and one that does not.
//
// ASKED, TWO ENDS: the engine's, marked by the hook ([Paths.HoldEnded]), is a
// SIGTERM inside that hook, on which Claude Code stops what still runs, prints the
// result and leaves with 143 (2.1.310 and 2.1.358; after the hook, or on SIGINT,
// 2.1.310 may print none); and that of a run whose hook asked nothing, its shells
// alone, which waits while the hook asks or its agent has a turn
// ([claudeHeldLooks]). ONLY THE FIRST WITH ITS RESULT IS A RUN THAT ENDED WELL: a
// 143 with no mark is somebody else's signal, and one with no result after the last
// request lost its answer.
func claudeEnds(paths Paths, hold bool) (watch, after string) {
	over := claudeOver(paths)
	if !hold {
		return overWatch(paths, over, overInterrupt)
	}
	q := shellword.Quote
	ended := "[ -s " + q(paths.HoldEnded()) + " ]"
	watch, _ = overWatch(paths, fmt.Sprintf(`{ %s || { { %s || { heldlooks=0; false; }; } && ! claudeheld; }; }`, ended, over),
		"if "+ended+`; then kill -TERM "$harness"; else kill -INT "$harness"; fi; `+overLeaves)
	watch = fmt.Sprintf(`heldlooks=0; claudeheld() { { [ -s %s ] || [ -s %s ]; } && [ "$heldlooks" -lt %d ] && heldlooks=$((heldlooks + 1)); }
`, q(paths.HoldAsking()), q(paths.HoldBeat()), claudeHeldLooks) + watch
	after = fmt.Sprintf(`[ -z "${opid:-}" ] || { kill "$opid" 2> /dev/null; wait "$opid" 2> /dev/null; }
opid= over=; if [ -e %s ] && [ -z "$endasked" ]; then
  if ! %s || { [ "$code" = 143 ] && %s; }; then over=1 code=0; fi
fi
`, q(paths.Over()), ended, claudeAnswered(paths))
	return watch, after
}

// claudeAnswered is the condition that the stream's last turn has its result: one
// after every request of the main agent's.
func claudeAnswered(paths Paths) string {
	return fmt.Sprintf(`awk '/^\{"type":"system","subtype":"init"/ { asked = NR; next }
    /^\{"type":"user"/ { if ($0 !~ /"parent_tool_use_id":"/) asked = NR; next }
    /^\{"type":"result"/ || /^\{"[^t].*"type":"result"/ { done = NR }
    END { exit !(done > asked) }' %s`, shellword.Quote(ClaudeCode{}.Output(paths).Stdout))
}

// claudePreventedReason is the terminal reason of a turn a Stop hook ended for
// good (`continue: false`), as the run's own does one other hooks keep blocking:
// a success with no text (2.1.310 and 2.1.358).
const claudePreventedReason = "stop_hook_prevented"

// claudeSaid is the shell's word for whether the run's result is one such, whose text
// the hook kept ([Paths.ClaudeSaid]).
func claudeSaid(paths Paths) string {
	return fmt.Sprintf(`[ -s %s ] && %s`, shellword.Quote(paths.ClaudeSaid()),
		claudeResults(paths, `exit !(last ~ /"terminal_reason":"`+claudePreventedReason+`"/)`))
}

// shellLimiter is a harness that ends a background shell on a bound of its own:
// what its agent is told of it ([sandbox.ShellLimiter]). OPTIONAL.
type shellLimiter interface{ shellLimit() string }

// ShellLimit is [sandbox.ShellLimiter].
func (r *Runner) ShellLimit() string {
	if l, ok := r.harness.(shellLimiter); ok {
		return strings.TrimSpace(l.shellLimit())
	}
	return ""
}
