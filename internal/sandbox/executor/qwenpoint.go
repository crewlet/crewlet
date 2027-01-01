package executor

import (
	"context"
	_ "embed"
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

// WHERE A QWEN CODE BOX COMPRESSES A CONTINUED SESSION, asked of Qwen Code
// itself in the box the launch gets, on the launch's model, sign-in and
// environment, as the run starts a moment later, under the seat's settings that
// start brings ([qwenPointKept]; qwen_point.mjs; chatcount.go has what is
// compared with it). So the engine keeps no window of any model,
// and one released after this build is answered like any other. Measured on
// 0.28.4, 0.30.9 and 0.31.0: the threshold a run states, in 2.2 to 4.8 s on two
// CPUs, no model asked, no session written, no hook or MCP server started; on
// the paid sign-in it reads the plan's models, and renews a token past its
// time, as every start does. On 0.28.4 a session counted just under it went out
// whole and one just over it was compressed first.

// qwenPointWait bounds the question, in the box as well ([sandbox.BoundedInBox]): one
// start of the harness, on the ground [harnessVersionWait] gives one.
const qwenPointWait = harnessVersionWait

// qwenReminderBytes is the dated reminder 0.28.4 adds to the brief, 174
// characters at most in its en-US form, at a byte a token far above the 44
// tokens it counts.
const qwenReminderBytes = 174

// qwenPointQuestion is qwen_point.mjs, which asks the question on the box's
// node.
//
//go:embed qwen_point.mjs
var qwenPointQuestion string

// readBoxPoint implements [boxPointHarness]: the threshold box's Qwen Code
// states for the launch's model, with the dated reminder beside the brief as
// BoxBytes; a mark where it states none this build can use, and an error where
// the box could not be asked.
func (QwenCode) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk, come []sandbox.HarnessMemoryFile) (sandbox.BoxPoint, error) {

	return qwenPointWithin(ctx, box, ask, come, qwenPointWait)
}

// qwenPointWithin is [QwenCode.readBoxPoint], the question ending in the box at
// wait.
func qwenPointWithin(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
	come []sandbox.HarnessMemoryFile, wait time.Duration) (sandbox.BoxPoint, error) {

	if ask.Model == "" {
		return pointMarked(sandbox.PointNoModel, "the launch names no model, and Qwen Code then loads a session on "+
			"the one it was last run on, which the box is not asked about"), nil
	}
	if ask.Release != "" {
		if point, marked := chatReleaseMarked("Qwen Code", qwenRelease(), ask.Release, ask.Writer); marked {
			return point, nil
		}
	}
	paths := PathsFor(box)
	settings, unsaid, err := qwenPointKept(ctx, box, paths, come)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	if unsaid != "" {
		return pointMarked(sandbox.PointSettings, "the seat's settings, which the run's start brings, no longer say what "+
			"the box's now do of "+unsaid), nil
	}
	if err = writeJSON(ctx, box, paths.qwenPointSettings(), settings); err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: writing the settings Qwen Code is asked under where it compacts: %w", err)
	}
	script, err := qwenPointScript(ctx, paths, ask)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(script), wait),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: qwenPointWait.Seconds()})
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: asking the box's Qwen Code where it compacts: %w", err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's Qwen Code did not say where it compacts: "+
			"the question exited %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))), nil
	}
	said, _ := shellword.LoginSaid(res.Stdout)
	return qwenPointOf(said, ask.Writer), nil
}

// qwenPointKept is the system settings of the question, those of [Paths.qwenPointSettings]: what a run's say of trust
// ([qwenSettings]), without which a home's own could leave the start directory's settings out, and, where come is any,
// all that both of the box's files will say of the point once its settings are in them, each over what is there and
// the start directory's over the home's. THE HIGHEST TIER IS WHERE THEY COUNT without a file of the box's being
// touched, but it takes nothing away: unsaid names what a file says today and will not, which no answer can go by, or
// a setting of an older release's name, which counts by the version its own file states.
func qwenPointKept(ctx context.Context, box sandbox.Sandbox, paths Paths,
	come []sandbox.HarnessMemoryFile) (settings map[string]json.RawMessage, unsaid string, err error) {

	settings = map[string]json.RawMessage{"security": json.RawMessage(`{"folderTrust":{"enabled":false}}`)}
	if len(come) == 0 {
		return settings, "", nil
	}
	seats, format := map[string]string{}, executorkeep.QwenSettings
	for _, f := range come {
		seats[f.Path] = f.Content
	}
	var today []map[string]json.RawMessage
	for _, at := range []string{qwenSettingsStored, qwenWorkSettingsStored} { // the lower first
		stands, readErr := box.ReadFile(ctx, path.Join(paths.Home, at))
		if readErr != nil {
			return nil, "", fmt.Errorf("executor: reading the settings a Qwen Code run starts beside: %w", readErr)
		}
		here, _ := format.Split(string(stands)) // none of one Qwen Code can't read, which the start doesn't leave so
		here = slices.DeleteFunc(here, func(e executorkeep.Entry) bool { return !qwenMovesPoint(e.Key) })
		given, _ := format.Split(seats[at])
		today = append(today, claudesettings.Members(json.RawMessage(format.Join(here))))
		settingsOver(settings, claudesettings.Members(json.RawMessage(format.Join(laidOver(here, given)))))
	}
	for _, was := range today {
		if unsaid = settingUnsaid(settings, was); unsaid != "" {
			return nil, unsaid, nil
		}
	}
	if _, older := settings["contentGenerator"]; older {
		return nil, "contentGenerator", nil
	}
	return settings, "", nil
}

// settingUnsaid is the first setting of was, an object's by its members, that settings has nothing in the place of,
// "" for none.
func settingUnsaid(settings, was map[string]json.RawMessage) string {
	for _, name := range slices.Sorted(maps.Keys(was)) {
		is, said := settings[name]
		if !said {
			return name
		}
		if inner := settingUnsaid(claudesettings.Members(is), claudesettings.Members(was[name])); inner != "" {
			return name + "." + inner
		}
	}
	return ""
}

// qwenPointScript is the question, asked under the switches the launch's run
// starts with ([harnessSwitches]), the pins of its own model and endpoint among
// them ([QwenCode.Pins]), but for its system settings ([qwenPointKept]).
func qwenPointScript(ctx context.Context, paths Paths, ask sandbox.PointAsk) (string, error) {
	h := QwenCode{}
	switches, err := harnessSwitches(h.Output(paths),
		h.Pins(ctx, sandbox.RunRequest{Model: ask.Model, Env: ask.Env}, paths))
	if err != nil {
		return "", fmt.Errorf("executor: asking the box's Qwen Code where it compacts: %w", err)
	}
	q := shellword.Quote
	return fmt.Sprintf("PATH=%s:\"$PATH\"; export PATH\n%s\nexport QWEN_CODE_SYSTEM_SETTINGS_PATH=%s\n"+
		"exec node --input-type=module -e %s -- %s %s %s\n", q(paths.BinDir()), switches, q(paths.qwenPointSettings()),
		q(qwenPointQuestion), q(qwenRelease()), q(qwenSignIn(ask.Env)), q(ask.Model)), nil
}

// qwenPointOf is the point the question's answer states, its last line, for a
// session writer wrote.
func qwenPointOf(out, writer string) sandbox.BoxPoint {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var said struct {
		Release string   `json:"release"`
		Point   int64    `json:"point"`
		Moved   []string `json:"moved"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &said); err != nil {
		return pointMarked(sandbox.PointUnread, "the box's Qwen Code's answer did not read: "+err.Error())
	}
	if point, marked := chatReleaseMarked("Qwen Code", qwenRelease(), said.Release, writer); marked {
		return point
	}
	switch {
	case said.Point <= 0:
		return pointMarked(sandbox.PointUnread, "the box's Qwen Code did not say where it compacts")
	case len(said.Moved) > 0:
		return pointMarked(sandbox.PointSettings, "the box can have Qwen Code's first request drop images or not go "+
			"out, whatever the point it states: "+strings.Join(said.Moved, "; "))
	}
	return sandbox.BoxPoint{Release: said.Release, Tokens: said.Point, BoxBytes: qwenReminderBytes}
}

// chatReleaseMarked is no point where box is not release, the one measured,
// or not writer's.
func chatReleaseMarked(harness, release, box, writer string) (sandbox.BoxPoint, bool) {
	box, writer = strings.TrimSpace(box), strings.TrimSpace(writer)
	switch {
	case box != release:
		return pointMarked(sandbox.PointRelease, fmt.Sprintf("the box runs %s %q, and only %s's point was "+
			"measured", harness, box, release)), true
	case box != writer:
		return pointMarked(sandbox.PointPair, fmt.Sprintf("the box runs %s %s and the session was written by "+
			"%q: no pair of differing releases has been measured", harness, box, writer)), true
	}
	return sandbox.BoxPoint{}, false
}
