package executor_test

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// claudePointStandIn answers the point's question as Claude Code does: a line a
// control request, from the file its home holds for that request, the usage's one of
// the model it was started on first (`usage-<model>`), none where the home holds none;
// and its release from the home's `version`. It keeps the arguments it was started
// with, a line in `asked` for each model it was asked on, and exits as the home's
// `exit` file says.
const claudePointStandIn = `#!/bin/sh
[ "$*" != --version ] || { cat "$HOME/version"; exit; }
printf '%s\n' "$*" > "$HOME/args"
args=$*; model=${args##*--tools  --system-prompt crewlet}; model=${model# --model }
echo "$model" >> "$HOME/asked"
usage=$HOME/usage; [ ! -f "$HOME/usage-$model" ] || usage=$HOME/usage-$model
while read -r line; do
	case "$line" in
	*get_context_usage*) [ ! -f "$usage" ] || cat "$usage" ;;
	*get_settings*) [ ! -f "$HOME/settings" ] || cat "$HOME/settings" ;;
	esac
done
[ ! -f "$HOME/exit" ] || { echo "no such model" >&2; exit "$(cat "$HOME/exit")"; }
`

// claudePointBox is a box whose Claude Code answers usage and settings, each the
// body of its answer to that request, "" for no answer.
func claudePointBox(t *testing.T, usage, settings string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	runner := executor.NewClaudeCode()
	if err = runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude", claudePointStandIn)
	for name, body := range map[string]string{"usage": usage, "settings": settings} {
		if body != "" {
			claudePointAnswer(t, box, name, name, body)
		}
	}
	return runner, box
}

// claudePointAnswer has the box's Claude Code answer request with body, from its home's file.
func claudePointAnswer(t *testing.T, box sandbox.Sandbox, file, request, body string) {
	t.Helper()
	answer := `{"type":"control_response","response":{"subtype":"success","request_id":"` + request + `","response":` +
		body + "}}\n"
	if strings.HasPrefix(body, "refused ") {
		answer = `{"type":"control_response","response":{"subtype":"error","request_id":"` + request + `","error":"` +
			strings.TrimPrefix(body, "refused ") + "\"}}\n"
	}
	if err := box.WriteFile(t.Context(), box.Home()+"/"+file, []byte(answer)); err != nil {
		t.Fatalf("writing the %s answer: %v", file, err)
	}
}

// A CLAUDE CODE POINT IS THE BOX'S OWN WORD: the threshold its Claude Code
// states for the launch's model, whatever the model, or the one of a smaller window
// it says its session goes by from the first message on; no compaction where it says
// compaction is off; and no point where it states none, does not answer, exits
// refused, is of a release that says nothing of its smaller window, or runs under a
// variable that moves the point without moving what it states. A mark's words quote
// nothing of the settings, which hold credentials.
//
// Mutation: read a missing threshold as a point, pass over the window ahead, or
// take a larger one for the lower, pass over either answer missing, such a release
// (told or asked for) or an override in either place, read a blank one as set, or
// quote a setting, and its row goes red.
func TestAClaudeCodePointIsTheBoxsOwnWord(t *testing.T) {
	t.Parallel()
	const (
		on     = `{"totalTokens":47,"maxTokens":1000000,"autoCompactThreshold":967000,"isAutoCompactEnabled":true}`
		off    = `{"totalTokens":47,"maxTokens":1000000,"isAutoCompactEnabled":false}`
		secret = "a-credential-of-the-box"
		plain  = `{"effective":{"env":{"API_TOKEN":"` + secret + `"}}}`
	)
	ahead := func(window, later int) string {
		return fmt.Sprintf(`{"maxTokens":%d,"autoWindowAhead":%d,"autoCompactThreshold":%d,"isAutoCompactEnabled":true}`,
			window, later, window-33_000)
	}
	for _, tc := range []struct {
		name            string
		usage, settings string
		env             map[string]string
		release, says   string // the box's, as the launch read it (2.1.354 for "") or as only the box says it
		exit            string
		tokens          int64
		never           bool
		mark            sandbox.PointMark
		why             string
	}{
		{name: "a stated threshold", usage: on, settings: plain, tokens: 967_000},
		{name: "settings that set no variable", usage: on, settings: `{"effective":{}}`, tokens: 967_000},
		{name: "a smaller window ahead", usage: ahead(1_000_000, 400_000), settings: plain, tokens: 367_000},
		{name: "a larger one ahead", usage: ahead(400_000, 1_000_000), settings: plain, tokens: 367_000},
		{name: "one ahead with no room for a session", usage: ahead(1_000_000, 33_000), settings: plain,
			mark: sandbox.PointUnread, why: "did not say where"},
		{name: "one ahead of no more than the reserve", usage: ahead(1_000_000, 20_000), settings: plain,
			mark: sandbox.PointUnread, why: "did not say where"},
		{name: "one ahead of a window it does not state", settings: plain,
			usage: `{"autoCompactThreshold":967000,"autoWindowAhead":400000,"isAutoCompactEnabled":true}`,
			mark:  sandbox.PointUnread, why: "did not say where"},
		{name: "the last release before the smaller window", usage: on, settings: plain, release: "2.1.333", tokens: 967_000},
		{name: "the first that goes by it, unsaid", usage: on, settings: plain, release: "2.1.334",
			mark: sandbox.PointRelease, why: "Claude Code 2.1.334"},
		{name: "the last that does", usage: on, settings: plain, release: "2.1.337",
			mark: sandbox.PointRelease, why: "Claude Code 2.1.337"},
		{name: "the first that says so", usage: on, settings: plain, release: "2.1.339", tokens: 967_000},
		{name: "a release only the box says", usage: on, settings: plain, says: "2.1.336 (Claude Code)",
			mark: sandbox.PointRelease, why: "Claude Code 2.1.336"},
		{name: "compaction off on one that leaves it unsaid", usage: off, settings: plain, release: "2.1.336", never: true},
		{name: "compaction off", usage: off, settings: plain, never: true},
		{name: "on, with no threshold", usage: `{"isAutoCompactEnabled":true}`, settings: plain,
			mark: sandbox.PointUnread, why: "did not say where"},
		{name: "on, at zero", usage: `{"isAutoCompactEnabled":true,"autoCompactThreshold":0}`, settings: plain,
			mark: sandbox.PointUnread, why: "did not say where"},
		{name: "a usage answer of another shape", usage: `{}`, settings: plain,
			mark: sandbox.PointUnread, why: "did not answer where it compacts"},
		{name: "a usage request refused", usage: "refused Unsupported control request subtype", settings: plain,
			mark: sandbox.PointUnread, why: "did not answer where it compacts"},
		{name: "no usage answer", settings: plain,
			mark: sandbox.PointUnread, why: "did not answer where it compacts"},
		{name: "no settings answer", usage: on, mark: sandbox.PointUnread, why: "which settings it runs under"},
		{name: "a share in the environment", usage: on, settings: plain,
			env:  map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "50"},
			mark: sandbox.PointSettings, why: "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE is set in the run's environment"},
		{name: "a blocking limit in a settings file", usage: on,
			settings: `{"effective":{"env":{"CLAUDE_CODE_BLOCKING_LIMIT_OVERRIDE":"120000","API_TOKEN":"` + secret + `"}}}`,
			mark:     sandbox.PointSettings, why: "CLAUDE_CODE_BLOCKING_LIMIT_OVERRIDE is set in a settings file"},
		{name: "a share left blank in both", usage: on, env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": ""},
			settings: `{"effective":{"env":{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE":""}}}`, tokens: 967_000},
		{name: "a harness that exits refused", usage: on, settings: plain, exit: "3",
			mark: sandbox.PointUnread, why: "it exited 3: no such model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, box := claudePointBox(t, tc.usage, tc.settings)
			if tc.exit != "" {
				inBox(t, box, `echo `+tc.exit+` > "$HOME/exit"`)
			}
			release := cmp.Or(tc.release, "2.1.354")
			if tc.says != "" {
				inBox(t, box, `echo '`+tc.says+`' > "$HOME/version"`)
				release = ""
			}
			point, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "claude-of-next-year-1",
				Release: release, Writer: "2.1.330", Env: tc.env})
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if named, _, _ := strings.Cut(tc.says, " "); tc.says != "" && point.Release != named {
				t.Errorf("the point names the release %q, want the box's own, %q", point.Release, named)
			}
			if point.Mark != tc.mark || point.Tokens != tc.tokens || point.Never != tc.never {
				t.Fatalf("the point reads %+v, want %d tokens, never %v, mark %q", point, tc.tokens, tc.never, tc.mark)
			}
			if !strings.Contains(point.Why, tc.why) || strings.Contains(point.Why, secret) {
				t.Errorf("the mark says %q, want it to say %q and quote nothing of the settings", point.Why, tc.why)
			}
			if tc.mark == "" && (point.BoxBytes != executor.ClaudeBoxBytes || point.Charge != 2 || point.Anchor != "") {
				t.Errorf("the point reads %+v, want %d bytes beside the brief at two a token, unanchored", point,
					executor.ClaudeBoxBytes)
			}
		})
	}
}

// A LAUNCH THAT NAMES NO MODEL IS ASKED FOR ON THE SESSION'S OWN TOO, where a new session in the box would start on
// another: Claude Code goes on with the one the session ran on, whatever the box's settings say by then. The lower of
// the two points is the box's, and no answer for the session's own is none. A model the launch names is the run's, and
// one that is the session's already is asked for once.
//
// Mutation: go by the box's answer alone, by the session's alone, or by the higher; take no answer for the session's
// for the box's; ask for it though the launch names one, where it is the same, or where nothing compacts; and a row
// goes red.
func TestASessionsOwnModelIsAskedForWhereTheLaunchNamesNone(t *testing.T) {
	t.Parallel()
	const own, boxs = "claude-of-last-year-1", "claude-of-next-year-1"
	usage := func(model string, point int) string {
		return fmt.Sprintf(`{"model":%q,"autoCompactThreshold":%d,"isAutoCompactEnabled":true}`, model, point)
	}
	for _, tc := range []struct {
		name          string
		launch, ran   string // the model the launch names, and the session's
		box, sessions string // what Claude Code answers on the model of its own choice, and on the session's
		tokens        int64
		never         bool
		mark          sandbox.PointMark
		asked         []string
	}{
		{name: "the session's compacts sooner", ran: own, box: usage(boxs, 967_000), sessions: usage(own, 167_000),
			tokens: 167_000, asked: []string{"", own}},
		{name: "the box's does", ran: own, box: usage(boxs, 167_000), sessions: usage(own, 967_000),
			tokens: 167_000, asked: []string{"", own}},
		{name: "nothing is said of the session's", ran: own, box: usage(boxs, 967_000), sessions: `{}`,
			mark: sandbox.PointUnread, asked: []string{"", own}},
		{name: "the session's is the box's", ran: boxs, box: usage(boxs, 967_000), sessions: usage(boxs, 1),
			tokens: 967_000, asked: []string{""}},
		{name: "in its larger window", ran: boxs, box: usage(boxs+"[1m]", 967_000), sessions: usage(boxs, 1),
			tokens: 967_000, asked: []string{""}},
		{name: "the session names none", box: usage(boxs, 967_000), tokens: 967_000, asked: []string{""}},
		{name: "the launch names one", launch: boxs, ran: own, box: usage(boxs, 967_000), sessions: usage(own, 167_000),
			tokens: 967_000, asked: []string{boxs}},
		{name: "nothing compacts", ran: own, box: `{"model":"` + boxs + `","isAutoCompactEnabled":false}`,
			sessions: usage(own, 167_000), never: true, asked: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, box := claudePointBox(t, tc.box, `{"effective":{}}`)
			if tc.sessions != "" {
				claudePointAnswer(t, box, "usage-"+tc.ran, "usage", tc.sessions)
			}
			point, err := runner.ReadBoxPoint(t.Context(), box,
				sandbox.PointAsk{Model: tc.launch, Release: "2.1.358", Anchor: tc.ran})
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if point.Mark != tc.mark || point.Tokens != tc.tokens || point.Never != tc.never || point.Anchor != "" ||
				point.Release != "2.1.358" {
				t.Errorf("the point reads %+v, want %d tokens, never %v, mark %q, unanchored, on 2.1.358", point, tc.tokens,
					tc.never, tc.mark)
			}
			if asked := strings.Split(strings.TrimSuffix(boxFile(t, box, box.Home()+"/asked"), "\n"), "\n"); !slices.Equal(
				asked, tc.asked) {
				t.Errorf("Claude Code was asked on the models %q, want %q", asked, tc.asked)
			}
		})
	}
}

// THE QUESTION IS ASKED AS THE RUN WILL START AND CHANGES NOTHING: on the
// launch's model, or on none where the launch names none, with no session kept, no
// tool, no hook, no server and no sweep of old sessions, in a config directory
// whose state is the home's own.
//
// Mutation: drop a flag, name no model, name an empty one, or leave the link out,
// and it goes red.
func TestTheClaudeCodePointIsAskedAsTheRunStarts(t *testing.T) {
	t.Parallel()
	const settings = `{"effective":{}}`
	usage := `{"autoCompactThreshold":167000,"isAutoCompactEnabled":true}`
	for model, want := range map[string]string{"claude-of-next-year-1": " --model claude-of-next-year-1", "": ""} {
		runner, box := claudePointBox(t, usage, settings)
		if point, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: model}); err != nil ||
			point.Tokens != 167_000 {
			t.Fatalf("model %q: the point reads %+v, %v", model, point, err)
		}
		raw, err := box.ReadFile(t.Context(), box.Home()+"/args")
		if err != nil {
			t.Fatal(err)
		}
		args := strings.TrimSpace(string(raw))
		for _, flag := range []string{"-p ", "--input-format stream-json", "--output-format stream-json", "--strict-mcp-config",
			"--no-session-persistence", "--tools  ", `"disableAllHooks":true`, `"cleanupPeriodDays":36500`,
			`"env":{"DISABLE_TELEMETRY":"1"}`} {
			if !strings.Contains(args, flag) {
				t.Errorf("model %q: the question was asked as %q, without %q", model, args, flag)
			}
		}
		if want != "" && !strings.HasSuffix(args, want) || want == "" && strings.Contains(args, "--model") {
			t.Errorf("model %q: the question was asked as %q, want it to end in %q", model, args, want)
		}
		inBox(t, box, `[ "$(readlink `+executor.PathsFor(box).ClaudeConfigDir()+`/.claude.json)" = `+
			executor.PathsFor(box).ClaudeState()+` ]`)
	}
}

// OVER A `.claude` LINKED OUT OF THE HOME THE QUESTION IS ASKED IN THE BOX'S OWN
// DIRECTORY, as the run will start: its state the home's, the sign-in named where
// the link leads, and no state left there.
//
// Mutations, each red: ask it in the linked directory; name no sign-in directory.
func TestTheClaudeCodePointOverALinkedDirectoryIsAskedInTheBoxsOwn(t *testing.T) {
	t.Parallel()
	runner, box := claudePointBox(t, `{"autoCompactThreshold":167000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
	p, linked := executor.PathsFor(box), t.TempDir()
	stand := boxFile(t, box, p.BinDir()+"/claude")
	writeBoxStandIn(t, box, p.BinDir()+"/claude", strings.Replace(stand, "#!/bin/sh\n",
		"#!/bin/sh\necho \"$CLAUDE_CONFIG_DIR $CLAUDE_SECURESTORAGE_CONFIG_DIR\" > \"$HOME/asked-in\"\n", 1))
	if err := os.Symlink(linked, p.ClaudeConfigDir()); err != nil {
		t.Fatal(err)
	}
	if point, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{}); err != nil || point.Tokens != 167_000 {
		t.Fatalf("the point reads %+v, %v", point, err)
	}
	if got, want := boxFile(t, box, box.Home()+"/asked-in"), p.ClaudeRunConfig()+" "+p.ClaudeConfigDir()+"\n"; got != want {
		t.Errorf("the question was asked in %q, want %q", got, want)
	}
	if to, err := os.Readlink(p.ClaudeRunConfig() + "/.claude.json"); err != nil || to != p.ClaudeState() {
		t.Errorf("its state leads to %q (%v), want %s", to, err, p.ClaudeState())
	}
	if _, err := os.Lstat(linked + "/.claude.json"); !os.IsNotExist(err) {
		t.Errorf("the question left a state file in the linked directory (%v)", err)
	}
}
