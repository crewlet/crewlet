package executor_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// inBox runs shell in box's working directory, the one the read runs in.
func inBox(t *testing.T, box sandbox.Sandbox, shell string) {
	t.Helper()
	res, err := box.Exec(t.Context(), shell, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%s: %v (exit %d) %s", shell, err, res.ExitCode, res.Stderr)
	}
}

// qwenPointStandIn answers the point's question as Qwen Code does over ACP: the
// release, the session and the usage from its directory's files, each a
// result or, opening with `refused `, an error's details; none where it holds
// none. It keeps its arguments, its environment and what it was asked, and
// exits before any answer as an `exit` file says.
const qwenPointStandIn = `#!/bin/sh
dir=DIR
printf '%s\n' "$*" > "$dir/args"
env > "$dir/env"
[ ! -f "$dir/exit" ] || { printf 'a warning\nno such model\n' >&2; exit "$(cat "$dir/exit")"; }
say() {
	[ -f "$dir/$2" ] || return 0
	said=$(cat "$dir/$2")
	case "$said" in
	'refused '*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Internal error","data":{"details":"%s"}}}\n' "$1" "${said#refused }" ;;
	*) printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$1" "$said" ;;
	esac
}
while read -r line; do
	printf '%s\n' "$line" >> "$dir/asked"
	case "$line" in
	*'"initialize"'*) say 1 release ;;
	*'"session/new"'*) echo 'a line that is no message'; say 2 session ;;
	*context_usage*) say 3 usage ;;
	esac
done
`

// realNodeIn puts this machine's node on box's own PATH, which a login shell
// there may reset.
func realNodeIn(t *testing.T, box sandbox.Sandbox) {
	t.Helper()
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/node",
		"#!/bin/sh\nexec "+shellword.Quote(nodeForQwen(t))+` "$@"`+"\n")
}

// qwenPointBox is a box whose Qwen Code says it is release and answers
// usage, on the box's node.
func qwenPointBox(t *testing.T, release, usage string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	runner, box := qwenBox(t, "exit 0")
	bin := executor.PathsFor(box).BinDir()
	realNodeIn(t, box)
	writeBoxStandIn(t, box, bin+"/qwen", strings.ReplaceAll(qwenPointStandIn, "DIR", shellword.Quote(box.Home())))
	for name, body := range map[string]string{
		"release": `{"protocolVersion":1,"agentInfo":{"name":"qwen-code","version":"` + release + `"}}`,
		"session": `{"sessionId":"s-1"}`, "usage": usage} {
		if body == "" {
			continue
		}
		if err := box.WriteFile(t.Context(), box.Home()+"/"+name, []byte(body)); err != nil {
			t.Fatalf("writing the %s answer: %v", name, err)
		}
	}
	return runner, box
}

// qwenUsage is a context_usage answer whose threshold is auto.
func qwenUsage(auto string) string {
	return `{"usage":{"modelName":"m","contextWindowSize":1000000,"breakdown":{"thresholds":{"auto":` + auto + `}}}}`
}

// A QWEN CODE POINT IS THE BOX'S OWN WORD: the threshold its Qwen Code states
// for the launch's model, whatever the model, with the reminder it hands over;
// no point where it states none, refuses or dies, its own words the why; none
// for another release, asked nothing past its release, or another's session,
// nor for a launch that names no model.
//
// Mutation: read a missing threshold as a point, round one down, ask another
// release for its threshold, or drop what it said as it failed, and a row goes
// red.
func TestAQwenPointIsTheBoxsOwnWord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		box, known      string
		writer          string
		usage           string
		setup           string
		noModel         bool
		tokens          int64
		mark            sandbox.PointMark
		why             string
		asked, answered int
	}{
		{name: "a stated threshold", usage: qwenUsage("850000"), tokens: 850_000, asked: 3},
		{name: "one the launch knew the release of", known: "0.28.4", usage: qwenUsage("850000"), tokens: 850_000, asked: 3},
		{name: "a threshold between two tokens", usage: qwenUsage("222822.4"), tokens: 222_823, asked: 3},
		{name: "no threshold", usage: `{"usage":{"breakdown":{"thresholds":{}}}}`, asked: 3,
			mark: sandbox.PointUnread, why: "did not say where it compacts"},
		{name: "a threshold of nothing", usage: qwenUsage("0"), asked: 3,
			mark: sandbox.PointUnread, why: "did not say where it compacts"},
		{name: "a usage refused", usage: "refused no such method", asked: 3,
			mark: sandbox.PointUnread, why: "qwen/status/session/context_usage: no such method"},
		{name: "a session refused", setup: `echo 'refused The selected model is no longer available.' > session`, asked: 2,
			mark: sandbox.PointUnread, why: "session/new: The selected model is no longer available."},
		{name: "a harness that dies", setup: "echo 3 > exit",
			mark: sandbox.PointUnread, why: "it exited 3: a warning no such model"},
		{name: "another release", box: "0.28.5", asked: 1, mark: sandbox.PointRelease, why: `the box runs Qwen Code "0.28.5"`},
		{name: "another release, known", known: "0.28.5", mark: sandbox.PointRelease, why: `the box runs Qwen Code "0.28.5"`},
		{name: "another writer", writer: "0.28.3", usage: qwenUsage("850000"), asked: 3, mark: sandbox.PointPair,
			why: `written by "0.28.3"`},
		{name: "another writer, known", known: "0.28.4", writer: "0.28.3", mark: sandbox.PointPair, why: `written by "0.28.3"`},
		{name: "no model", noModel: true, mark: sandbox.PointNoModel, why: "names no model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			or := func(s, other string) string {
				if s == "" {
					return other
				}
				return s
			}
			runner, box := qwenPointBox(t, or(tc.box, "0.28.4"), tc.usage)
			if tc.setup != "" {
				inBox(t, box, `cd "$HOME" && `+tc.setup)
			}
			ask := sandbox.PointAsk{Model: "a-model-of-next-year-1", Release: tc.known, Writer: or(tc.writer, "0.28.4"),
				Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"}}
			if tc.noModel {
				ask.Model = ""
			}
			point, err := runner.ReadBoxPoint(t.Context(), box, ask)
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if point.Mark != tc.mark || point.Tokens != tc.tokens || !strings.Contains(point.Why, tc.why) {
				t.Fatalf("the point reads %+v, want %d tokens, or the mark %q saying %q", point, tc.tokens, tc.mark, tc.why)
			}
			if tc.mark == "" && (point.BoxBytes != executor.QwenReminderBytes || point.Charge != 1 || point.Anchor != "" ||
				point.Release != "0.28.4") {
				t.Errorf("the point reads %+v, want the reminder's bytes at a token a byte, unanchored, on 0.28.4", point)
			}
			var asked int
			if raw, err := box.ReadFile(t.Context(), box.Home()+"/asked"); err == nil {
				asked = strings.Count(string(raw), "\n")
			}
			if asked != tc.asked {
				t.Errorf("the box's Qwen Code was asked %d times, want %d", asked, tc.asked)
			}
		})
	}
}

// A QWEN CODE POINT IS MARKED WHERE A BOX SETTING MOVES IT: a setting or a
// variable that has the first request drop images or not go out, which the
// stated threshold says nothing of, in the workspace's settings, the home's, a
// defaults file the environment names, a `.env` of the workspace, above it or of
// the home, or the environment itself. The mark names where it stands and quotes
// nothing. What the threshold is made of (a window, a share, a provider's
// entry, a model) marks nothing: the box's own word holds it.
//
// Mutation: skip any one source or name, let a hit pass, quote what one holds,
// or search for what the threshold states, and a row goes red.
func TestAQwenPointIsMarkedWhereABoxSettingMovesIt(t *testing.T) {
	t.Parallel()
	const secret = "a-credential-of-the-box"
	elsewhere := map[string]string{"HOME": "elsewhere"}
	for _, tc := range []struct {
		name, setup string
		env         map[string]string
		found       string
	}{
		{name: "a plain box"},
		{name: "what the threshold is made of", setup: `mkdir -p .qwen "$HOME/.qwen" && ` +
			`echo '{"context":{"autoCompactThreshold":0.1},"model":{"name":"m","generationConfig":{"contextWindowSize":9}}}' ` +
			`| tee .qwen/settings.json > "$HOME/.qwen/settings.json" && echo 'OPENAI_MODEL=m' > .env`},
		{name: "the workspace's settings", found: "/.qwen/settings.json",
			setup: `mkdir -p .qwen && echo '{"chatCompression":"` + secret + `"}' > .qwen/settings.json`},
		{name: "the home's settings", found: "/elsewhere/.qwen/settings.json", env: elsewhere,
			setup: `mkdir -p "$HOME/elsewhere/.qwen" && echo '{"model":{"sessionTokenLimit":1}}' > "$HOME/elsewhere/.qwen/settings.json"`},
		{name: "a settings file's own variables", found: "/.qwen/settings.json",
			setup: `mkdir -p .qwen && echo '{"env":{"QWEN_IMAGE_TOKEN_ESTIMATE":"1"}}' > .qwen/settings.json`},
		{name: "a defaults file the environment names", found: "/sys.json",
			setup: `echo '{"model":{"chatCompression":{}}}' > "$HOME/sys.json"`,
			env:   map[string]string{"QWEN_CODE_SYSTEM_DEFAULTS_PATH": "sys.json"}},
		{name: "the workspace's .qwen/.env", found: "/.qwen/.env",
			setup: `mkdir -p .qwen && echo 'QWEN_COMPACT_SCREENSHOT_TRIGGER=0' > .qwen/.env`},
		{name: "the workspace's .env", found: "/.env",
			setup: `echo 'QWEN_IMAGE_PAYLOAD_THRESHOLD=1 # ` + secret + `' > .env`},
		// ELSEWHERE, so the walk up from the workspace passes the home's files.
		{name: "a .env above the workspace", found: "/.env", env: elsewhere,
			setup: `echo 'QWEN_COMPACT_SCREENSHOT_THRESHOLD=1' > ../.env`},
		{name: "the home's .qwen/.env", found: "/elsewhere/.qwen/.env", env: elsewhere,
			setup: `mkdir -p "$HOME/elsewhere/.qwen" && echo 'QWEN_COMPACT_SCREENSHOT_THRESHOLD=1' > "$HOME/elsewhere/.qwen/.env"`},
		{name: "the home's .env", found: "/elsewhere/.env", env: elsewhere,
			setup: `mkdir -p "$HOME/elsewhere" && echo 'QWEN_COMPACT_SCREENSHOT_THRESHOLD=1' > "$HOME/elsewhere/.env"`},
		{name: "a screenshot variable", found: "QWEN_COMPACT_SCREENSHOT_THRESHOLD",
			env: map[string]string{"QWEN_COMPACT_SCREENSHOT_THRESHOLD": secret}},
		{name: "an image variable", found: "QWEN_IMAGE_PAYLOAD_THRESHOLD",
			env: map[string]string{"QWEN_IMAGE_PAYLOAD_THRESHOLD": secret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, box := qwenPointBox(t, "0.28.4", qwenUsage("850000"))
			if tc.setup != "" {
				inBox(t, box, tc.setup)
			}
			env := map[string]string{"OPENAI_API_KEY": "key-placeholder"}
			for k, v := range tc.env {
				if k == "HOME" || k == "QWEN_CODE_SYSTEM_DEFAULTS_PATH" {
					v = box.Home() + "/" + v
				}
				env[k] = v
			}
			point, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "m", Writer: "0.28.4", Env: env})
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if tc.found == "" {
				if point.Mark != "" || point.Tokens != 850_000 {
					t.Errorf("the point reads %+v, want the 850000 its Qwen Code states", point)
				}
				return
			}
			if point.Mark != sandbox.PointSettings || !strings.HasSuffix(point.Why, tc.found) {
				t.Errorf("the point reads %+v, want a setting's mark, its why ending in %s alone", point, tc.found)
			}
			if strings.Contains(point.Why, secret) || strings.Contains(point.Why, ";") {
				t.Errorf("the mark says %q, want the one place it stands in and nothing it holds", point.Why)
			}
		})
	}
}

// THE QUESTION IS ASKED AS THE RUN WILL START AND CHANGES NOTHING: on the
// launch's model and sign-in, under the variables the run is started with, its
// endpoint the entry's; in safe mode, unrecorded, unscheduled and with no
// statistics sent, naming no identity file and not the run's settings, which the
// run writes only later, but settings of its own; in a new session of the working
// directory; and no message is sent.
//
// Mutation: drop a flag or a variable, ask on a model or an endpoint of the
// engine's own, under the settings a job before left, or send a prompt, and it
// goes red.
func TestTheQwenPointIsAskedAsTheRunStarts(t *testing.T) {
	t.Parallel()
	for signIn, env := range map[string]map[string]string{
		"openai": {"OPENAI_API_KEY": "key-placeholder", "OPENAI_BASE_URL": "https://example.com/v1", "QWEN_HOME": "/elsewhere",
			"QWEN_CODE_SAFE_MODE": "0"},
		"qwen-subscription": {},
	} {
		runner, box := qwenPointBox(t, "0.28.4", qwenUsage("850000"))
		if point, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "a model", Writer: "0.28.4",
			Env: env}); err != nil || point.Tokens != 850_000 {
			t.Fatalf("%s: the point reads %+v, %v", signIn, point, err)
		}
		left := func(name string) string { return strings.TrimSpace(boxFile(t, box, box.Home()+"/"+name)) }
		if args, want := left("args"), "--acp --auth-type "+signIn+" --model a model --approval-mode yolo --safe-mode "+
			"--chat-recording false"; args != want {
			t.Errorf("%s: the question started Qwen Code as %q, want %q", signIn, args, want)
		}
		started := strings.Split(left("env"), "\n")
		endpoint := env["OPENAI_BASE_URL"]
		if endpoint == "" {
			endpoint = "https://dashscope.aliyuncs.com/compatible-mode/v1"
		}
		for _, want := range []string{"QWEN_USAGE_STATISTICS_ENABLED=false", "QWEN_CODE_DISABLE_CRON=1",
			"QWEN_SYSTEM_IDENTITY_MD=false", "OPENAI_MODEL=a model", "OPENAI_BASE_URL=" + endpoint} {
			if !slices.Contains(started, want) {
				t.Errorf("%s: the question's Qwen Code was started without %s", signIn, want)
			}
		}
		const settings = "QWEN_CODE_SYSTEM_SETTINGS_PATH="
		at := slices.IndexFunc(started, func(kv string) bool { return strings.HasPrefix(kv, settings) })
		if at < 0 || started[at] == settings+executor.PathsFor(box).QwenSettings() {
			t.Errorf("%s: the question's Qwen Code was started under no settings of its own", signIn)
		} else if own := boxFile(t, box, strings.TrimPrefix(started[at], settings)); !strings.Contains(own, "folderTrust") {
			t.Errorf("%s: the question's settings are\n%s\nwant them to leave trust off", signIn, own)
		}
		for _, name := range []string{"QWEN_HOME=", "QWEN_CODE_SAFE_MODE=", "QWEN_CODE_MODELS_DEV="} {
			if slices.ContainsFunc(started, func(kv string) bool { return strings.HasPrefix(kv, name) }) {
				t.Errorf("%s: the question's Qwen Code was started with %s, which no run is", signIn, name)
			}
		}
		asked := left("asked")
		if strings.Contains(asked, "session/prompt") || !strings.Contains(asked, `"method":"session/new","params":{"cwd":"`+
			strings.TrimSpace(boxOut(t, box, "pwd -P"))+`","mcpServers":[]}`) {
			t.Errorf("%s: the question asked\n%s\nwant one new session of the working directory and no message", signIn, asked)
		}
	}
}

// boxOut is what shell prints in box's working directory.
func boxOut(t *testing.T, box sandbox.Sandbox, shell string) string {
	t.Helper()
	res, err := box.Exec(t.Context(), shell, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%s: %v (exit %d) %s", shell, err, res.ExitCode, res.Stderr)
	}
	return res.Stdout
}
