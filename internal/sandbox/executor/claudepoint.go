package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHERE A CLAUDE CODE BOX COMPACTS A CONTINUED SESSION, asked of the harness
// itself in the box the launch gets, under the environment, settings and model
// its run has, those its start brings among them ([claudePointSettings]). So the
// engine keeps no window of any model, and one released after this build is
// answered like any other. Two control requests on
// stream-json's stdin, in one start that sends no message: `get_context_usage`
// states the point, `get_settings` the merged settings. Measured on 2.1.310,
// 2.1.322, 2.1.330 and 2.1.354: 0.3 to 0.6 s, nothing paid, no session written,
// no hook or MCP server started. A run whose compaction is off never compacts,
// refused or not: it ends itself as out of context (the same releases).

// claudePointWait bounds the question, in the box as well ([sandbox.BoundedInBox]): it
// is one start of the harness, as the read [harnessVersionWait] bounds is. A
// token count its API never answers holds it that long, and leaves no point.
const claudePointWait = harnessVersionWait

// claudePointMoves is every variable that moves where Claude Code compacts
// without moving the point it states (measured on the four releases), so a run
// with one set, in its environment or in a settings file's `env`, has no point.
var claudePointMoves = []string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE", "CLAUDE_CODE_BLOCKING_LIMIT_OVERRIDE"}

// claudePointMoved starts the line the question's script prints for each of
// [claudePointMoves] the run's environment sets, the name after it.
const claudePointMoved = "moved "

// claudeBoxBytes is the most a resumed run adds to its session beside its brief
// before its first request: the records a resume writes that the session's
// thread does not hold yet, and its turn's attachments.
//
// FORTY THOUSAND, measured on 2.1.310 and 2.1.322: a resume's records came to
// at most 2,597 bytes, its turn's attachments to 2,232, and a whole first
// turn's set to 39,064. NOT COVERED: a box whose skills changed lists them
// again, up to 40,000 characters at a 1,000,000-token window, or 100,000 where
// a listing budget is served.
const claudeBoxBytes = 40_000

// The question's two requests, by the ids their answers name.
const (
	claudeUsageAsk    = "usage"
	claudeSettingsAsk = "settings"
)

// readBoxPoint implements [boxPointHarness]: the point box's Claude Code states
// for the launch's model, a mark where it states none this build can use, and
// an error where the box could not be asked.
func (ClaudeCode) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk, come []sandbox.HarnessMemoryFile) (sandbox.BoxPoint, error) {

	return claudePointWithin(ctx, box, ask, come, claudePointWait)
}

// claudePointWithin is [ClaudeCode.readBoxPoint], the question ending in the box
// at wait.
func claudePointWithin(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
	come []sandbox.HarnessMemoryFile, wait time.Duration) (sandbox.BoxPoint, error) {

	paths := PathsFor(box)
	start, err := claudePointSettings(ctx, box, paths, come)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(start)) {
		if err = writeJSON(ctx, box, paths.ClaudePointStart()+"/.claude/"+name, start[name]); err != nil {
			return sandbox.BoxPoint{}, fmt.Errorf("executor: writing the settings to ask the box's Claude Code under: %w", err)
		}
	}
	apart := start != nil
	script, err := claudePointScript(ctx, paths, ask, apart)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(script), wait),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: claudePointWait.Seconds()})
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: asking the box's Claude Code where it compacts: %w", err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's Claude Code did not say where it compacts: "+
			"it exited %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))), nil
	}
	said, _ := shellword.LoginSaid(res.Stdout)
	// AN AGENT'S DEFINITION THE QUESTION MAY NOT HAVE FOUND: the seat's, which the box has once the run starts, and,
	// for one asked apart, the workspace's. It says where the session compacts only where the launch names no model.
	point := claudePointOf(said, ask.Model == "" && (apart || claudeKeepsAnAgent(ask.Memory)))
	point.Release = ask.Release
	return point, nil
}

// claudeMovesPoint is every setting but those that hold rules, hooks and plugins: WHICH ONES MOVE THE POINT IS
// CLAUDE CODE'S TO SAY, and it is asked.
func claudeMovesPoint(key string) bool {
	in, _, _ := strings.Cut(key, ".")
	return in == "env" || !executorkeep.HoldsClaudeSettings(in)
}

// claudeKeepsAnAgent reports whether memory, a seat's, holds a definition of an agent.
func claudeKeepsAnAgent(memory *sandbox.HarnessMemory) bool {
	return memory != nil && slices.ContainsFunc(memory.Files, func(f sandbox.HarnessMemoryFile) bool {
		return strings.Contains(f.Path, "/agents/") // of a folder or of a skill that is a plugin
	})
}

// ClaudePointStart is the directory the question starts in where the run's start brings settings
// ([claudePointSettings]), removed as it ends and by every clear.
func (p Paths) ClaudePointStart() string { return p.WorkDir() + "/claude-point" }

// claudePointSettings is the settings files of that directory, by name, nil for none of come: what come brings the
// home, which Claude Code ranks over the home's own there, and over it what the workspace, where the run starts, has
// and is brought.
//
// NEVER THE QUESTION'S OWN `--settings`: one value Claude Code can't read costs all of the file it stands in, and
// nothing says so, so the question would run the home's hooks and send the box's sign-in where a settings file says
// (measured on 2.1.358). In a directory's file it costs that file, as it does in a run, and each setting that moves
// the point counts there as in the home's.
func claudePointSettings(ctx context.Context, box sandbox.Sandbox, paths Paths,
	come []sandbox.HarnessMemoryFile) (map[string]map[string]json.RawMessage, error) {

	if len(come) == 0 {
		return nil, nil
	}
	seats := map[string]string{}
	for _, f := range come {
		seats[f.Path] = f.Content
	}
	home, work := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	claudeSettingsOver(home, claudesettings.Members(json.RawMessage(seats[claudeSettingsStored])))
	for _, at := range []string{claudeWorkSettingsStored, claudeWorkLocalSettingsStored} { // the lower first
		stands, err := box.ReadFile(ctx, path.Join(paths.Home, at))
		if err != nil {
			return nil, fmt.Errorf("executor: reading the settings a Claude Code run starts beside: %w", err)
		}
		claudeSettingsOver(work, claudesettings.Members(stands))
		claudeSettingsOver(work, claudesettings.Members(json.RawMessage(seats[at])))
	}
	return map[string]map[string]json.RawMessage{
		path.Base(claudeWorkSettingsStored): home, path.Base(claudeWorkLocalSettingsStored): work}, nil
}

// claudeSettingsOver puts each of over in its place in under, an object's members in the object's.
func claudeSettingsOver(under, over map[string]json.RawMessage) {
	for name, raw := range over {
		if was, is := claudesettings.Members(under[name]), claudesettings.Members(raw); was != nil && is != nil {
			claudeSettingsOver(was, is)
			raw, _ = json.Marshal(was) // of values each of which was read as JSON
		}
		under[name] = raw
	}
}

// claudePointScript is the question: the harness started as a launch starts it
// ([claudeHome], [unrequestedSwitches]) on the launch's model, and asked
// ([claudeToAsk]): where its run starts, in the workspace, or, where apart, in the
// question's own directory ([Paths.ClaudePointStart]).
func claudePointScript(ctx context.Context, paths Paths, ask sandbox.PointAsk, apart bool) (string, error) {
	switches, err := unrequestedSwitches(ctx, ClaudeCode{}, paths)
	if err != nil {
		return "", fmt.Errorf("executor: asking the box's Claude Code where it compacts: %w", err)
	}
	q := shellword.Quote
	request := func(id, subtype string) string {
		return q(`{"type":"control_request","request_id":"` + id + `","request":{"subtype":"` + subtype + `"}}`)
	}
	enter := ""
	if at := q(paths.ClaudePointStart()); apart {
		enter = "trap " + q("rm -rf -- "+at) + " EXIT; cd -- " + at + " || exit 1\n"
	}
	return fmt.Sprintf(`PATH=%s:"$PATH"; export PATH
%s%s%s
%sfor n in %s; do eval "x=\${$n:-}"; [ -z "$x" ] || echo "%s$n"; done
printf '%%s\n' %s %s | %s
`,
		q(paths.BinDir()), claudeAddresses(paths.ClaudeConfigDir(), ask.SeededLogin), switches, claudeHome(paths, false), enter,
		strings.Join(claudePointMoves, " "), claudePointMoved,
		request(claudeUsageAsk, "get_context_usage"), request(claudeSettingsAsk, "get_settings"),
		claudeToAsk(ask.Model)), nil
}

// claudeToAsk is the harness started to be asked something of itself by control requests on
// its stdin, on model, none where it is "": its own flags keep it to the question, with no
// hook, no server, no tool and no session kept, the run's own addresses (`claddr`,
// [claudeAddresses]), and the retention sweep held off as every run holds it
// ([claudeRetentionDays]), since it reads the directory the session is in.
func claudeToAsk(model string) string {
	q := shellword.Quote
	named := ""
	if model != "" {
		named = " --model " + q(model)
	}
	return `claude -p --input-format stream-json --output-format stream-json --verbose --settings ` +
		q(fmt.Sprintf(`{"cleanupPeriodDays":%d,"disableAllHooks":true,"env":{`, claudeRetentionDays)) + `"$(claddr '')"` + q("}}") +
		` --strict-mcp-config --no-session-persistence --tools '' --system-prompt crewlet` + named
}

// claudeControlLine is a line of the question's answer: one `control_response`,
// to whichever request its id names, the usage's keys or the settings' in it, and
// neither in a refusal's, which holds its words alone.
type claudeControlLine struct {
	Type     string `json:"type"`
	Response struct {
		RequestID string `json:"request_id"`
		Response  struct {
			Threshold *int64 `json:"autoCompactThreshold"`
			On        *bool  `json:"isAutoCompactEnabled"`
			Effective *struct {
				Env   map[string]json.RawMessage `json:"env"`
				Agent string                     `json:"agent"`
			} `json:"effective"`
		} `json:"response"`
	} `json:"response"`
}

// claudePointOf is the point the question's answer, out, states: none where one
// of [claudePointMoves] is set, where either request went unanswered or its answer
// lacks what is read of it, or where the session runs as an agent whose own model
// decides and whose definition it may not have found (unfound); Never where
// compaction is off; else the threshold. The settings can hold a credential, so
// nothing of them is quoted.
//
// A FLOOR ON TWO OLDER MODELS: where `autocompactSource` is `auto` (2.1.358:
// Sonnet 4.5 and Haiku 4.5 alone) Claude Code goes by no count and compacts once
// its provider refuses the prompt, which the box cannot say. A session past the
// threshold is then told its task again though it goes on whole.
func claudePointOf(out string, unfound bool) sandbox.BoxPoint {
	moved := func(name, where string) sandbox.BoxPoint {
		return pointMarked(sandbox.PointSettings, name+" is set in "+where+", which moves where Claude Code "+
			"compacts and not the point it states")
	}
	answered := map[string]claudeControlLine{}
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, claudePointMoved); ok {
			return moved(name, "the run's environment")
		}
		var said claudeControlLine
		if json.Unmarshal([]byte(line), &said) == nil && said.Type == "control_response" {
			answered[said.Response.RequestID] = said
		}
	}
	usage, settings := answered[claudeUsageAsk].Response.Response, answered[claudeSettingsAsk].Response.Response
	if settings.Effective == nil {
		return pointMarked(sandbox.PointUnread, "the box's Claude Code did not answer which settings it runs under")
	}
	for _, name := range claudePointMoves {
		if value, set := settings.Effective.Env[name]; set && string(value) != `""` {
			return moved(name, "a settings file")
		}
	}
	switch {
	case usage.On == nil:
		return pointMarked(sandbox.PointUnread, "the box's Claude Code did not answer where it compacts")
	case !*usage.On:
		return sandbox.BoxPoint{Never: true, BoxBytes: claudeBoxBytes}
	case settings.Effective.Agent != "" && unfound:
		return pointMarked(sandbox.PointSettings, "the session runs as an agent its settings name, whose own model decides where "+
			"it compacts, and which the box may hold only once the run starts")
	case usage.Threshold == nil || *usage.Threshold <= 0:
		return pointMarked(sandbox.PointUnread, "the box's Claude Code compacts, and did not say where")
	}
	return sandbox.BoxPoint{Tokens: *usage.Threshold, BoxBytes: claudeBoxBytes}
}
