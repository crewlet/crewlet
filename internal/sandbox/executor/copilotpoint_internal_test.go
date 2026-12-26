package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotPointStandIn answers the point's question as Copilot 1.0.129 does over
// its editor protocol: its release, the session, and its one extension run on
// the box's node, at once or, where the home holds `approves`, once its launch
// is approved. It refuses the session as `refuses` says, and is gone at once
// where `leaves` is; ends as `dies` says; and runs no extension where `locked`
// is. It keeps how it was started, what its home held and what it was asked.
const copilotPointStandIn = `#!/bin/sh
printf '%s\n' "$*|$COPILOT_HOME|$(ls -A)|$COPILOT_GITHUB_TOKEN|$COPILOT_PROVIDER_BASE_URL|$COPILOT_AUTO_UPDATE" >> "$HOME/starts"
(cd "$COPILOT_HOME" && find . -type f | sort | tr '\n' ' ' && cat settings.json config.json providers.json 2> /dev/null) > "$HOME/held"
ls -ld "$COPILOT_HOME" | cut -c1-10 > "$HOME/mode"
[ ! -f "$HOME/dies" ] || { cat "$HOME/dies" >&2; exit 1; }
extension() { [ -f "$HOME/locked" ] || NODE "$COPILOT_HOME"/extensions/*/extension.mjs < /dev/null 2>> "$HOME/failed" & }
while read -r line; do
	case "$line" in
	*'"method":"initialize"'*)
		printf '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"Copilot","version":"%s"}}}\n' "$(cat "$HOME/release")" ;;
	*'"method":"session/new"'*)
		printf '%s\n' "$line" > "$HOME/asked"
		if [ -f "$HOME/refuses" ]; then
			printf '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"%s"}}\n' "$(cat "$HOME/refuses")"
			[ ! -f "$HOME/leaves" ] || exit 0
			continue
		fi
		echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s-1"}}'
		if [ -f "$HOME/approves" ]; then
			echo '{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"s-1","toolCall":{"toolCallId":"c-1","title":"Launch extension","rawInput":{"extensionName":"user:crewlet-point"}},"options":[{"optionId":"allow_once","kind":"allow_once","name":"Allow once"}]}}'
		else
			extension
		fi ;;
	*'"id":7,"result":'*'"optionId":"allow_once"'*) extension ;;
	esac
done
`

// copilotPointBox is a box whose Copilot is of release and answers with files,
// by the names its stand-in and its SDK's read them by.
func copilotPointBox(t *testing.T, release string, files map[string]string) sandbox.Sandbox {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(t.Context()) })
	if err = NewCopilot().Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	node := prereqtest.OnPath(t, "node", "the extension Copilot's point is read by runs under it", "install any current node")
	WriteHostProgram(t, PathsFor(box).BinDir()+"/copilot", strings.Replace(copilotPointStandIn, "NODE", shellword.Quote(node), 1))
	sdk, err := os.ReadFile("copilot_point_probe.mjs")
	if err != nil {
		t.Fatal(err)
	}
	const module = "/node_modules/@microsoft/copilot-sdk/"
	putAt(t, box.Home()+module+"extension.mjs", string(sdk))
	putAt(t, box.Home()+module+"package.json",
		`{"name":"@microsoft/copilot-sdk","type":"module","exports":{"./extension":"./extension.mjs"}}`)
	putAt(t, box.Home()+"/release", release)
	for name, body := range files {
		putAt(t, box.Home()+"/"+name, body)
	}
	return box
}

// copilotPointSession is what a session of the stand-in's SDK says: a point,
// the model it is on, its context size as current has it, and what Copilot
// lists.
func copilotPointSession(point, current, models string) string {
	return `{"context":{"modelName":"A Model","compactionThreshold":` + point + `},"current":{` + current + `},"models":[` +
		models + `]}`
}

// copilotPointOwn is a session on the model of a provider of one's own, which
// Copilot lists as it does every such model: a limit of a prompt, stated or
// assumed, no window, and nobody serving it.
func copilotPointOwn(model, limit string) string {
	return copilotPointSession("72000", `"modelId":"`+model+`"`,
		`{"id":"`+model+`","capabilities":{"limits":{"max_prompt_tokens":`+limit+`}}}`)
}

// copilotPointProviders is a person's providers file, the second of its models
// given a limit as limit says.
func copilotPointProviders(limit string) string {
	return `{"providers":[{"name":"mine","type":"openai","baseUrl":"http://127.0.0.1:1/v1"}],` +
		`"models":[{"id":"one","provider":"mine"},{"id":"a/model","provider":"mine"` + limit + `}]}`
}

// A COPILOT POINT IS THE BOX'S OWN WORD: the one its Copilot states for the
// launch's model, whatever the model, anchored on it and on the context size the
// session keeps. And none where the box states none this build can use: a session
// it would not open, or no answer, its own words the why; a release that did not
// write the session; no model, or one Copilot picks; a limit nobody stated, which
// Copilot lists as it does a stated one on a person's own provider; or another
// context size than the session's.
//
// Mutation: approve no launch of the extension that reads it, ask at the box's
// context size, take a limit Copilot assumed or the point of another size, read
// another providers file than the run's, pair another release, drop its words, or
// judge whether it ended once its stdin is closed.
func TestACopilotPointIsTheBoxsOwnWord(t *testing.T) {
	t.Parallel()
	const (
		current = `"modelId":"model-of-next-year"`
		listed  = `{"id":"model-of-next-year","provider":{"kind":"copilot"},"capabilities":{"limits":{"max_prompt_tokens":936000}}}`
		other   = `{"id":"another","provider":{"kind":"copilot"},"capabilities":{"limits":{"max_prompt_tokens":64000}}}`
		unsaid  = "nothing states how much "
	)
	stated := copilotPointSession("748800", current, other+","+listed)
	for _, tc := range []struct {
		name, session, model, anchor, writer string
		files, env                           map[string]string
		tokens                               int64
		anchored                             string
		mark                                 sandbox.PointMark
		why                                  string
	}{
		{name: "a stated point", session: stated, tokens: 748_800, anchored: "/model-of-next-year"},
		{name: "a launch Copilot asks to approve", session: stated, files: map[string]string{"approves": ""},
			tokens: 748_800, anchored: "/model-of-next-year"},
		{name: "a limit of the window alone", session: copilotPointSession("112000", current,
			`{"id":"model-of-next-year","capabilities":{"limits":{"max_context_window_tokens":176000}}}`),
			tokens: 112_000, anchored: "/model-of-next-year"},
		{name: "a limit the environment states", session: copilotPointOwn("model-of-next-year", "90000"),
			env: map[string]string{"COPILOT_PROVIDER_MAX_PROMPT_TOKENS": "90000"}, tokens: 72_000, anchored: "/model-of-next-year"},
		{name: "a limit the providers file states", session: copilotPointOwn("mine/a/model", "90000"),
			files:  map[string]string{".copilot/providers.json": copilotPointProviders(`,"maxPromptTokens":90000`)},
			tokens: 72_000, anchored: "/mine/a/model"},
		{name: "a limit it states as a capability", session: copilotPointOwn("mine/a/model", "90000"), files: map[string]string{
			".copilot/providers.json": copilotPointProviders(`,"capabilities":{"limits":{"max_prompt_tokens":90000}}`)},
			tokens: 72_000, anchored: "/mine/a/model"},
		{name: "a providers file the run names", session: copilotPointOwn("mine/a/model", "90000"),
			env: map[string]string{"COPILOT_PROVIDERS_CONFIG": "HOME/elsewhere.json"}, files: map[string]string{
				".copilot/providers.json": copilotPointProviders(""), "elsewhere.json": copilotPointProviders(`,"maxPromptTokens":90000`)},
			tokens: 72_000, anchored: "/mine/a/model"},
		{name: "the size the session keeps", anchor: "long_context/model-of-next-year",
			session: copilotPointSession("748800", current+`,"contextTier":"long_context"`, listed),
			tokens:  748_800, anchored: "long_context/model-of-next-year"},
		{name: "a size the settings chose for a session of none", anchor: "/model-of-next-year",
			session: copilotPointSession("748800", current+`,"contextTier":"long_context"`, listed),
			tokens:  748_800, anchored: "/model-of-next-year"},

		{name: "another size than the session's", anchor: "default/model-of-next-year",
			session: copilotPointSession("748800", current+`,"contextTier":"long_context"`, listed),
			mark:    sandbox.PointSettings, why: `the session keeps "default"`},
		{name: "a model it does not list", session: copilotPointSession("102400", current, other),
			mark: sandbox.PointDefaulted, why: unsaid + "model-of-next-year"},
		{name: "one listed with no limit", session: copilotPointSession("102400", current,
			`{"id":"model-of-next-year","provider":{"kind":"copilot"},"capabilities":{"limits":{}}}`),
			mark: sandbox.PointDefaulted, why: unsaid + "model-of-next-year"},
		{name: "a limit assumed for a provider of one's own", session: copilotPointOwn("mine/a/model", "128000"),
			files: map[string]string{".copilot/providers.json": copilotPointProviders("")},
			mark:  sandbox.PointDefaulted, why: unsaid + "mine/a/model"},
		{name: "one assumed whatever the environment states", session: copilotPointOwn("mine/a/model", "128000"),
			env:  map[string]string{"COPILOT_PROVIDER_MAX_PROMPT_TOKENS": "90000"},
			mark: sandbox.PointDefaulted, why: unsaid + "mine/a/model"},
		{name: "a model Copilot picks", session: copilotPointSession("102400", `"modelId":"auto"`, `{"id":"auto",`+
			`"capabilities":{"limits":{"max_prompt_tokens":128000}}}`), mark: sandbox.PointNoModel, why: "picks the model"},
		{name: "no model named", model: "-", session: stated, mark: sandbox.PointNoModel, why: "the launch names no model"},
		{name: "another writer", session: stated, writer: "1.0.128", mark: sandbox.PointPair,
			why: `runs Copilot "1.0.129" and the session was written by "1.0.128"`},
		{name: "no point", session: copilotPointSession("null", current, listed), mark: sandbox.PointUnread, why: "names no point"},
		{name: "a question refused", session: `{"refuses":"no such method"}`, mark: sandbox.PointUnread, why: "no such method"},
		{name: "a session refused", session: stated, files: map[string]string{"refuses": "Authentication required"},
			mark: sandbox.PointUnread, why: "Authentication required"},
		{name: "a session refused by one that then goes", session: stated,
			files: map[string]string{"refuses": "Authentication required", "leaves": ""},
			mark:  sandbox.PointUnread, why: "Authentication required"},
		{name: "a Copilot that ends", session: stated, files: map[string]string{"dies": "Error: no such model\n"},
			mark: sandbox.PointUnread, why: "copilot ended with 1: Error: no such model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"session": tc.session}
			maps.Copy(files, tc.files)
			box := copilotPointBox(t, "1.0.129", files)
			ask := sandbox.PointAsk{Model: "model-of-next-year", Writer: "1.0.129", Anchor: tc.anchor, Env: map[string]string{}}
			for name, value := range tc.env {
				ask.Env[name] = strings.Replace(value, "HOME", box.Home(), 1)
			}
			if tc.model == "-" {
				ask.Model = ""
			}
			if tc.writer != "" {
				ask.Writer = tc.writer
			}
			point, err := NewCopilot().ReadBoxPoint(t.Context(), box, ask)
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if point.Mark != tc.mark || point.Tokens != tc.tokens || point.Anchor != tc.anchored || point.Never ||
				point.Charge != copilotChargeBytes || !strings.Contains(point.Why, tc.why) {
				t.Fatalf("the point reads %+v, want %d tokens on anchor %q, mark %q saying %q (the extension: %s)", point,
					tc.tokens, tc.anchored, tc.mark, tc.why, readAt(box.Home()+"/failed"))
			}
			if tc.mark == "" && (point.Release != "1.0.129" || point.BoxBytes != copilotBoxBytes) {
				t.Errorf("the point is %+v, want it of the box's release with what the box hands over", point)
			}
		})
	}
}

// A BOX WHOSE COPILOT LOADS NO EXTENSION says no point, once the time an answer
// is given has passed, and its Copilot is ended.
//
// Mutation: read no answer as a point, or wait on the harness instead, and this
// goes red.
func TestACopilotThatLoadsNoExtensionSaysNoPoint(t *testing.T) {
	t.Parallel()
	box := copilotPointBox(t, "1.0.129", map[string]string{"locked": ""})
	point, err := copilotPointWithin(t.Context(), box, sandbox.PointAsk{Model: "m", Writer: "1.0.129"}, copilotPointWait,
		time.Second)
	if err != nil || point.Mark != sandbox.PointUnread || !strings.Contains(point.Why, "no answer within 1s") {
		t.Fatalf("the point reads %+v, %v, want it unread for want of an answer", point, err)
	}
}

// THE COPILOT QUESTION IS ASKED AS THE RUN WILL START, IN A HOME OF ITS OWN, AND
// LEAVES NOTHING BEHIND: under the launch's environment and flags, on its model
// and the context size the session keeps, a provider the entry never named
// unset; from an empty directory, on a home the owner alone reads, holding the
// person's sign-in, providers and settings (as held, where a run left them
// held) and none of their hooks or extensions; its scratch removed as it ends,
// whatever a run left there before it.
//
// Mutation: ask on the box's own home, copy the whole of it, read the settings
// the run before wrote, drop a flag of the run's, name no context size, start
// with a plain `rm -rf`, or leave the scratch, and this goes red.
func TestTheCopilotPointIsAskedAsTheRunStarts(t *testing.T) {
	t.Parallel()
	box := copilotPointBox(t, "1.0.129", map[string]string{"session": copilotPointSession("80000",
		`"modelId":"mine/a model","contextTier":"long_context"`, `{"id":"mine/a model","capabilities":{"limits":{"max_prompt_tokens":100000}}}`)})
	paths := PathsFor(box)
	for name, body := range map[string]string{"/settings.json": `{"experimental":true}`, "/config.json": `{"copilotTokens":{}}`,
		"/providers.json": `{"models":[{"id":"a model","provider":"mine","maxPromptTokens":100000}]}`, "/hooks/start.json": `{}`, "/extensions/theirs/extension.mjs": "0",
		"/mcp-config.json": `{}`, "/plugins/one": "0"} {
		putAt(t, paths.CopilotHome()+name, body)
	}
	putAt(t, paths.CopilotHeldSettings(), `{"contextTier":"default"}`)
	leftDir(t, paths.CopilotPoint())
	env := map[string]string{"GH_TOKEN": "the launch's", "COPILOT_AUTO_UPDATE": "true"}
	point, err := NewCopilot().ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "mine/a model", Writer: "1.0.129",
		Anchor: "long_context/mine/a model", Env: env})
	if err != nil || point.Tokens != 80_000 || point.Anchor != "long_context/mine/a model" {
		t.Fatalf("the point reads %+v, %v (the extension: %s)", point, err, readAt(box.Home()+"/failed"))
	}
	want := strings.Join(slices.Concat([]string{"--acp"}, copilotPosture, []string{"--model", "mine/a model", "--context",
		"long_context"}), " ") + "|" + paths.CopilotPoint() + "/home||the launch's||false\n"
	if started := readAt(box.Home() + "/starts"); started != want {
		t.Errorf("Copilot was started as\n%s\nwant\n%s", started, want)
	}
	if held := readAt(box.Home() + "/held"); held != "./config.json ./extensions/crewlet-point/extension.mjs ./providers.json "+
		`./settings.json {"contextTier":"default"}{"copilotTokens":{}}{"models":[{"id":"a model","provider":"mine","maxPromptTokens":100000}]}` {
		t.Errorf("the question's home held\n%s", held)
	}
	if mode := readAt(box.Home() + "/mode"); mode != "drwx------\n" {
		t.Errorf("the question's home, which holds the sign-in, is %s", mode)
	}
	if asked := readAt(box.Home() + "/asked"); !strings.Contains(asked, `"cwd":"`+paths.CopilotPoint()+`/cwd","mcpServers":[]`) {
		t.Errorf("the session was asked for as %s", asked)
	}
	if _, err := os.Lstat(paths.CopilotPoint()); !os.IsNotExist(err) {
		t.Errorf("the question left its scratch (%v)", err)
	}
}

// THE QUESTION READS THE PERSON'S OWN SETTINGS WHILE ANOTHER BOX'S RUN HOLDS THEM:
// the file both boxes lead to holds that run's then, its hooks among them. Where the
// person keeps none, the question has none; where a put-back was cut short with
// their own back, it has that.
//
// Mutations, each red: read the file as it stands; go by the hold's entries alone.
func TestTheCopilotPointReadsThePersonsSettingsWhileAnotherRunHoldsThem(t *testing.T) {
	t.Parallel()
	const own = `{"contextTier":"default"}`
	for name, cut := range map[string]bool{"settings of their own": false, "none": false, "a put-back cut short": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// THE DIRECTORY IS THE LINK: of a file's that leads nowhere the link itself is held.
			target, want := filepath.Join(t.TempDir(), "settings.json"), "./providers.json "
			if name != "none" {
				putAt(t, target, own)
				want = "./settings.json " + own
			}
			boxes, held := linkedBoxes(t, 1, target, true)
			s := &sharedBoxes{t: t, target: target, boxes: boxes, paths: held, bin: make([]string, 1)}
			s.hold(0)
			putAt(t, s.target, `{"hooks":{}}`)
			if cut {
				if err := os.Rename(s.target+heldShared, s.target); err != nil {
					t.Fatal(err)
				}
			}
			box := copilotPointBox(t, "1.0.129", map[string]string{"session": copilotPointSession("80000", `"modelId":"m"`,
				`{"id":"m","capabilities":{"limits":{"max_prompt_tokens":100000}}}`)})
			paths := PathsFor(box)
			putAt(t, filepath.Dir(target)+"/providers.json", "")
			if err := errors.Join(os.RemoveAll(paths.CopilotHome()), os.Symlink(filepath.Dir(target), paths.CopilotHome())); err != nil {
				t.Fatal(err)
			}
			point, err := NewCopilot().ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "m", Writer: "1.0.129"})
			if err != nil {
				t.Fatalf("the point reads %+v, %v", point, err)
			}
			if held := readAt(box.Home() + "/held"); !strings.HasSuffix(held, want) {
				t.Errorf("the question's home held\n%s\nwant it to end in\n%s", held, want)
			}
		})
	}
}

// THE QUESTION FINDS THE PERSON'S OWN SETTINGS WHERE THEIR LINK ENDS, the file there gone as it
// asks, whatever `readlink -f` names then ([homeTarget]).
//
// Mutation: ask `readlink -f` for an end that is missing.
func TestTheCopilotPointFindsHeldSettingsWhereALinkLeadingNowhereEnds(t *testing.T) {
	t.Parallel()
	for by, named := range endsNamed {
		t.Run("a link"+by, func(t *testing.T) {
			t.Parallel()
			const own = `{"contextTier":"default"}`
			box := copilotPointBox(t, "1.0.129", map[string]string{"session": copilotPointSession("80000", `"modelId":"m"`,
				`{"id":"m","capabilities":{"limits":{"max_prompt_tokens":100000}}}`)})
			paths := PathsFor(box)
			linkTo(t, "../dotfiles/tool.json", paths.CopilotSettings())
			putAt(t, box.Home()+"/dotfiles/tool.json"+heldShared, own)
			if named != "" {
				WriteHostProgram(t, paths.BinDir()+"/readlink", "#!/bin/sh\nPATH=${PATH#*:}; "+named+"readlink \"$@\"\n")
			}
			if point, err := NewCopilot().ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "m", Writer: "1.0.129"}); err != nil {
				t.Fatalf("the point reads %+v, %v", point, err)
			}
			if held, want := readAt(box.Home()+"/held"), "./settings.json "+own; !strings.HasSuffix(held, want) {
				t.Errorf("the question's home held\n%s\nwant it to end in\n%s", held, want)
			}
		})
	}
}

// WHAT A QUESTION READS IS THERE BEFORE ITS HARNESS STARTS. A harness's own shell
// makes the file it answers in only once the fifo between them is open, just as
// the question starts to read it, so a missing file's complaint could be the
// reason a person was given in place of the harness's own. The question runs as
// it is, up to the line that starts the harness.
//
// Mutation: drop either line that makes the file, and its case goes red.
func TestWhatAQuestionReadsIsThereBeforeItsHarnessStarts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		box    func(*testing.T) sandbox.Sandbox
		script func(context.Context, Paths, sandbox.PointAsk) (string, error)
		file   string
	}{
		"codex": {func(t *testing.T) sandbox.Sandbox { return codexPointBox(t, nil) }, codexPointScript, codexConfigFile},
		"copilot": {func(t *testing.T) sandbox.Sandbox { return copilotPointBox(t, "1.0.129", nil) },
			func(ctx context.Context, paths Paths, ask sandbox.PointAsk) (string, error) {
				return copilotPointScript(ctx, paths, ask, time.Second)
			}, "said"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := tc.box(t)
			script, err := tc.script(t.Context(), PathsFor(box), sandbox.PointAsk{Model: "m"})
			starts := strings.Index(script, ` < "$gt/in"`)
			if err != nil || starts < 0 {
				t.Fatalf("the question starts no harness on its fifo (%v):\n%s", err, script)
			}
			before := script[:strings.LastIndex(script[:starts], "\n")+1]
			res, err := box.Exec(t.Context(), "sh -c "+shellword.Quote(before+`ls "$gt"`), sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || !slices.Contains(strings.Fields(res.Stdout), tc.file) {
				t.Errorf("as its harness starts the question holds %q (%v, %d, %s), want %q among them", res.Stdout, err,
					res.ExitCode, res.Stderr, tc.file)
			}
		})
	}
}

// EVERY PROMPT COPILOT RECORDED FITS WHAT THE POINT CHARGES FOR IT beside its
// words ([copilotBoxBytes]).
//
// Mutation: charge 32 bytes, and a recording goes red.
func TestWhatCopilotAddsToAPromptFitsItsCharge(t *testing.T) {
	t.Parallel()
	prompts := 0
	for _, f := range chatFixtures(t, "copilot/1.0.129", "*.events*.jsonl") {
		for _, l := range f.lines {
			var ev struct {
				Type string
				Data struct{ Content, TransformedContent string }
			}
			if json.Unmarshal([]byte(l), &ev) != nil || ev.Type != "user.message" || ev.Data.TransformedContent == "" {
				continue
			}
			prompts++
			if added := len(ev.Data.TransformedContent) - len(ev.Data.Content); added > copilotBoxBytes || added <= 0 {
				t.Errorf("%s: a prompt of %d bytes went out with %d more, charged %d", f.name, len(ev.Data.Content), added,
					copilotBoxBytes)
			}
		}
	}
	if prompts == 0 {
		t.Fatal("no recording holds a prompt as it went out")
	}
}
