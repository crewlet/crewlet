package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHERE A QWEN CODE BOX COMPRESSES A CONTINUED SESSION, read in the box the
// launch gets (chatcount.go has what is compared with it): the threshold of
// the window its release states for the run's model, unless a source the
// box's harness loads can move either, or what the first request masks or
// clears. Runs have full access, so a box's own settings, `.env` files,
// environment and sign-in are its harness's: each is searched for the knobs'
// names in its raw bytes, never parsed (a comment or a `$VAR` names one as
// surely), and a find is [sandbox.PointSettings], which only tells more.

// chatPointWait bounds the read: one shell, a version and a few greps, on a
// contended disk; past it the point is unread and the continuation told as a
// summary.
const chatPointWait = 60 * time.Second

// Qwen Code 0.28.4's point (measured): autoCompactThreshold 0.85 of the
// window, held at least the summary's reserve and a buffer (33,000) below it.
const (
	qwenThresholdPercent = 85
	qwenReserve          = 33_000
)

// qwenReminderBytes is the dated reminder 0.28.4 adds to the brief, 174
// characters at most in its en-US form, at a byte a token far above the 44
// tokens it counts.
const qwenReminderBytes = 174

// qwenPointKeys are the settings names that move Qwen Code 0.28.4's point,
// window or image compaction (Q4, measured); a box-side source naming
// `"model"` at all may name the model, which overrides the run's pin, so it is
// searched for that too, the run's own settings (which name a model block of
// their own) not.
var (
	qwenPointKeys = []string{"autoCompactThreshold", "contextWindowSize", "chatCompression", "sessionTokenLimit",
		"modelProviders", "QWEN_COMPACT_SCREENSHOT"}
	qwenEnvKeys = []string{"QWEN_COMPACT_SCREENSHOT"}
)

// chatPointSource is one file a box's harness loads, searched for keys.
type chatPointSource struct {
	file string
	keys []string
}

// chatPointRead is what a box's point read asks: its harness's release read
// ([releaseAsk]) where the launch has no release, the sources, the `.env`
// names and the chain's file names, and the environment names.
type chatPointRead struct {
	version  string
	sources  []chatPointSource
	envFiles []string
	envKeys  []string
	envNames []string
}

// chatPointScript is the one exec the read runs: every line it prints is the
// read's, `release`, `hit` and `done`.
func chatPointScript(paths Paths, read chatPointRead) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH`, q(paths.BinDir()))
	if read.version != "" {
		// A SPACE after `$(`, since the read opens a subshell and `$((` is
		// arithmetic.
		line(`printf 'release %%s\n' "$( %s 2> /dev/null | tr '\n' ' ')"`, read.version)
	}
	grep := func(keys []string) string {
		args := make([]string, len(keys))
		for i, k := range keys {
			args[i] = q(k)
		}
		return strings.Join(args, " ")
	}
	// A SOURCE IS A HIT where it holds any key, raw: `chk <file> <key>...`.
	line(`chk() { f=$1; shift; if [ -n "$f" ] && [ -f "$f" ]; then for k; do ` +
		`if grep -qF -e "$k" "$f" 2> /dev/null; then echo "hit $f"; return 0; fi; done; fi; return 0; }`)
	for _, s := range read.sources {
		line(`chk %s %s`, s.file, grep(s.keys))
	}
	if len(read.envFiles) > 0 {
		var files []string
		for _, f := range read.envFiles {
			files = append(files, `"$w"/`+q(f))
		}
		line(`w=$PWD; while :; do for f in %s; do chk "$f" %s; done; [ "$w" = / ] && break; w=$(dirname "$w"); done`,
			strings.Join(files, " "), grep(read.envKeys))
		for _, f := range read.envFiles {
			line(`chk "$HOME"/%s %s`, q(f), grep(read.envKeys))
		}
	}
	for _, name := range read.envNames {
		line(`if env | grep -q %s; then echo %s; fi`, q("^"+name), q("hit the environment's "+name))
	}
	line(`echo done`)
	return b.String()
}

// chatPointAnswer is what the read's lines said.
type chatPointAnswer struct {
	release string
	hits    []string
	done    bool
}

// readChatPointAnswer reads the read's lines; an error for a line it does not
// read.
func readChatPointAnswer(out string) (chatPointAnswer, error) {
	var a chatPointAnswer
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		key, value, _ := strings.Cut(l, " ")
		switch key {
		case "release":
			a.release = releaseOf(value)
		case "hit":
			a.hits = append(a.hits, value)
		case "done":
			a.done = true
		default:
			return a, fmt.Errorf("its line %q is none the read writes", l)
		}
	}
	if !a.done {
		return a, fmt.Errorf("it ended before its last line")
	}
	return a, nil
}

// readChatPoint runs read in box for ask and decides the point of harness (h,
// named for a person) at release by point, the point where nothing marked it.
func readChatPoint(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk, h carryingHarness, harness,
	release string, read chatPointRead, point func() sandbox.BoxPoint) (sandbox.BoxPoint, error) {

	if ask.Release != "" {
		if p, marked := chatReleaseMarked(harness, release, ask.Release, ask.Writer); marked {
			return p, nil
		}
	} else {
		version, err := releaseAsk(ctx, h, PathsFor(box), h.VersionCommand())
		if err != nil {
			return sandbox.BoxPoint{}, err
		}
		read.version = version
	}
	res, err := box.Exec(ctx, "sh -lc "+shellword.Quote(chatPointScript(PathsFor(box), read)),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: chatPointWait.Seconds()})
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: reading the box's %s point: %w", harness, err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the read of the box's %s point exited %d", harness,
			res.ExitCode)), nil
	}
	a, err := readChatPointAnswer(res.Stdout)
	if err != nil {
		//nolint:nilerr // An answer that does not read is an unread point, never held: the point is the answer.
		return pointMarked(sandbox.PointUnread, "the read's own lines did not read: "+err.Error()), nil
	}
	boxRelease := ask.Release
	if boxRelease == "" {
		boxRelease = a.release
	}
	if p, marked := chatReleaseMarked(harness, release, boxRelease, ask.Writer); marked {
		return p, nil
	}
	p := point()
	p.Release = boxRelease
	if p.Mark == "" && len(a.hits) > 0 {
		return pointMarked(sandbox.PointSettings, fmt.Sprintf("the box can move %s's point, its window or "+
			"what its first request masks or clears: %s", harness, strings.Join(a.hits, "; "))), nil
	}
	return p, nil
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

// readBoxPoint reads, in box, where Qwen Code compresses a continued session's
// first request ([Runner.ReadBoxPoint]): its threshold of the window of the
// launch's model ([qwenPoint]), with the dated reminder beside the brief as
// BoxBytes; marked where a source moves it, or where the run signs in by its
// paid login ([qwenSignIn]), which was never measured: its model list may set
// the model and the window (MEASURE-P2 Q3's first rule).
func (QwenCode) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk) (sandbox.BoxPoint, error) {

	paths := PathsFor(box)
	boxSide := append(append([]string(nil), qwenPointKeys...), `"model"`)
	envKeys := qwenEnvKeys
	if ask.Model == "" {
		envKeys = append(append([]string(nil), envKeys...), "OPENAI_MODEL")
	}
	read := chatPointRead{
		sources: []chatPointSource{{file: `"$PWD/.qwen/settings.json"`, keys: boxSide},
			{file: shellword.Quote(paths.QwenDir() + "/settings.json"), keys: boxSide},
			{file: `/etc/qwen-code/settings.json`, keys: boxSide},
			{file: `/etc/qwen-code/system-defaults.json`, keys: boxSide},
			{file: `"${QWEN_CODE_SYSTEM_SETTINGS_PATH:-}"`, keys: boxSide},
			{file: `"${QWEN_CODE_SYSTEM_DEFAULTS_PATH:-}"`, keys: boxSide},
			{file: shellword.Quote(paths.QwenSettings()), keys: qwenPointKeys}},
		envFiles: []string{".qwen/.env", ".env"}, envKeys: envKeys,
		envNames: []string{"QWEN_COMPACT_SCREENSHOT"},
	}
	return readChatPoint(ctx, box, ask, QwenCode{}, "Qwen Code", qwenRelease(), read, func() sandbox.BoxPoint {
		if qwenSignIn(ask.Env) != qwenAuthOpenAI {
			return pointMarked(sandbox.PointSettings, "the run signs Qwen Code in by its paid login, whose "+
				"model list may set the model and its window, and which was not measured")
		}
		return sandbox.BoxPoint{Tokens: qwenPoint(ask.Model), BoxBytes: qwenReminderBytes}
	})
}

// qwenPoint is where 0.28.4 compresses a run on model: 85% of its window,
// rounded up, at most the window less [qwenReserve] where the window is larger.
func qwenPoint(model string) int64 {
	w := qwenWindow(model)
	point := (w*qwenThresholdPercent + 99) / 100
	if w > qwenReserve {
		point = min(point, w-qwenReserve)
	}
	return point
}
