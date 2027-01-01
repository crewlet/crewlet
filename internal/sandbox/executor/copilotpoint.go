package executor

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHERE A COPILOT BOX COMPACTS A CONTINUED SESSION, asked of Copilot itself in
// the box the launch gets, on the launch's model, sign-in and environment, as
// the run starts a moment later: a session opened as an editor opens one
// (`copilot --acp`) and sent no prompt, whose one extension reads the point
// Copilot states for it (copilot_point.mjs). So the engine keeps no window of
// any model. IN A HOME OF ITS OWN ([Paths.CopilotPoint]): the person's sign-in
// and settings are in it, and none of their hooks, plugins, extensions or MCP
// servers starts for a question. Measured on 1.0.129: the point a run compacts
// at, in 0.7 to 2.2 s, no model asked. NOT COVERED: a catalogue read for the
// question and not for the run a moment later, which Copilot then holds to a
// limit it assumes.

// copilotPointWait bounds the question, in the box as well ([sandbox.BoundedInBox]):
// one start of the harness, on the ground [harnessVersionWait] gives one.
const copilotPointWait = harnessVersionWait

// copilotPointAnswerWait is how long of [copilotPointWait] the answer may take,
// ten times the longest measured: past it none is coming, as where a person's
// settings or an organization's policy keep extensions from loading.
const copilotPointAnswerWait = 20 * time.Second

// copilotBoxBytes is what Copilot adds to a resumed run's brief before the
// first request: the date, and the state of its to-do list and its own context,
// 71 bytes and at most 466 of the texts 1.0.129 holds for it (measured), the
// rest room for a later release's. A test holds every recorded prompt to it.
const copilotBoxBytes = 1 << 10

// copilotPointQuestion is copilot_point.mjs, the extension that reads the point.
//
//go:embed copilot_point.mjs
var copilotPointQuestion string

// copilotPointAnswer is the placeholder copilot_point.mjs holds once, the file
// its answer goes to put in its place.
const copilotPointAnswer = "__CREWLET_POINT_ANSWER__"

// copilotPointExtension is the name Copilot gives the question's extension, by
// its directory.
const copilotPointExtension = "crewlet-point"

// copilotPointStartID and copilotPointOpenID are the ids the question starts
// the server and opens its session by, which their answers name.
const (
	copilotPointStartID = "1"
	copilotPointOpenID  = "2"
)

// copilotAnchor is what a Copilot session's count was made under, and must be
// for the count to bound a run ([sandbox.BoxPoint.Anchor]): the context size
// its model is held to, "" for none chosen, and the model; "" where there is no
// model, or none a record carries ([sandbox.ValidCountAnchor]).
func copilotAnchor(tier, model string) string {
	anchor := tier + "/" + model
	if model == "" || strings.Contains(tier, "/") || !sandbox.ValidCountAnchor(anchor) {
		return ""
	}
	return anchor
}

// copilotAnchorTier is the context size anchor names, "" for none.
func copilotAnchorTier(anchor string) string {
	tier, _, _ := strings.Cut(anchor, "/")
	return tier
}

// readBoxPoint implements [boxPointHarness]: the point at which box's Copilot
// compacts on the launch's model, a mark where it states none this build can
// use, and an error where the box could not be asked.
func (Copilot) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk, _ []sandbox.HarnessMemoryFile) (sandbox.BoxPoint, error) {

	return copilotPointWithin(ctx, box, ask, copilotPointWait, copilotPointAnswerWait)
}

// copilotPointWithin is [Copilot.readBoxPoint], the question ending in the box
// at wait and its answer waited for within answer.
func copilotPointWithin(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
	wait, answer time.Duration) (sandbox.BoxPoint, error) {

	if ask.Model == "" {
		return pointMarked(sandbox.PointNoModel, "the launch names no model, and Copilot then continues a session on "+
			"the one it was last run on, which the box is not asked about"), nil
	}
	paths := PathsFor(box)
	script, err := copilotPointScript(ctx, paths, ask, answer)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(script), wait),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: copilotPointWait.Seconds()})
	defer clearPointAnswers(ctx, box, paths.CopilotPoint())
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: asking the box's Copilot where it compacts: %w", err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's Copilot did not say where it compacts: "+
			"the question exited %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))), nil
	}
	said, err := pointAnswer(ctx, box, paths.CopilotPoint()+"/said")
	if err != nil {
		return pointMarked(sandbox.PointUnread, "what the box's Copilot said could not be read: "+err.Error()), nil
	}
	// NONE where it never answered, which said says why.
	point, _ := pointAnswer(ctx, box, paths.CopilotPoint()+"/answer")
	return copilotPointOf(ask, said, point, answer), nil
}

// copilotPointScript is the question: Copilot started as an editor's server
// under the run's environment and flags ([copilotAskEnv], [copilotPosture]) on
// ask's model and the context size its session keeps ([copilotAnchorTier]), a
// session opened in an empty directory, the launch of its one extension
// approved where Copilot asks, and Copilot ended once the answer is there.
func copilotPointScript(ctx context.Context, paths Paths, ask sandbox.PointAsk, answer time.Duration) (string, error) {
	env, err := copilotAskEnv(ctx, sandbox.RunRequest{Model: ask.Model, Env: ask.Env}, paths)
	if err != nil {
		return "", fmt.Errorf("executor: asking the box's Copilot where it compacts: %w", err)
	}
	q := shellword.Quote
	flags := append([]string{"--acp"}, copilotPosture...)
	flags = append(flags, "--model", q(ask.Model))
	if tier := copilotAnchorTier(ask.Anchor); tier != "" {
		flags = append(flags, "--context", q(tier))
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(env + saidShell)
	line(`command -v copilot > /dev/null || { echo 'the box has no copilot' >&2; exit 127; }`)
	// ITS SIGN-IN IS IN IT, so the directory is the owner's alone.
	line(`umask 077; gt=%s; ( %s ) && mkdir -p "$gt/home/extensions/%s" "$gt/cwd" && mkfifo "$gt/in" || exit 70`,
		q(paths.CopilotPoint()), clearLaunchFiles(paths.WorkDir(), paths.CopilotPoint()), copilotPointExtension)
	// THE PERSON'S OWN SETTINGS, or none where they keep none: as held where a run
	// before left them held, or while another box's run holds the file they share
	// ([holdHome]); beside their sign-in and the providers they named.
	line(`gs=%[1]s; if [ ! -e "$gs" ] && [ ! -e "$gs%[2]s" ]; then %[3]s; gs=%[4]s; `+
		`if [ -n "$gq" ] && { { [ -f "$gq%[5]s" ] && [ ! -L "$gq%[5]s" ]; } || [ -e "$gq%[5]s%[2]s" ]; }; then gs="$gq%[5]s"; fi; fi`,
		q(paths.CopilotHeldSettings()), heldNone, homeTarget(q(paths.CopilotSettings()), "gq"), q(paths.CopilotSettings()), heldShared)
	line(`gk() { [ ! -e "$1" ] || cp -- "$1" "$gt/home/$2"; }`)
	line(`gf=%s; gk "$gs" settings.json && gk %s config.json && gk "${%s:-$gf}" providers.json || exit 70; unset %[3]s`,
		q(paths.CopilotHome()+"/providers.json"), q(paths.CopilotConfig()), copilotProvidersFile)
	line(`printf '%%s' %s > "$gt/home/extensions/%s/extension.mjs" || exit 70`,
		q(strings.Replace(copilotPointQuestion, copilotPointAnswer, paths.CopilotPoint()+"/answer", 1)), copilotPointExtension)
	line(`cd "$gt/cwd" || exit 70; gc=$(pwd -P | sed 's/[\\"]/\\&/g')`)
	// MADE BEFORE IT STARTS: its own shell makes the file only once the fifo is
	// open at both ends, as the loop below starts to read it, and a complaint of a
	// missing one would be the reason a person reads in place of Copilot's.
	line(`: > "$gt/said" || exit 70`)
	line(`COPILOT_HOME="$gt/home" copilot %s < "$gt/in" > "$gt/said" 2> "$gt/err" &`, strings.Join(flags, " "))
	line(`gp=$!; trap '' PIPE; exec 3> "$gt/in"`)
	line(`printf '%%s\n' %s "{\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":\"session/new\",\"params\":{\"cwd\":\"$gc\",\"mcpServers\":[]}}" >&3`,
		q(`{"jsonrpc":"2.0","id":`+copilotPointStartID+`,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`),
		copilotPointOpenID)
	line(`gn=0; ga=0; while [ ! -s "$gt/answer" ] && [ "$gn" -lt %d ] && kill -0 "$gp" 2> /dev/null && ! grep -q '"id":%s,"error"' "$gt/said"; do`,
		int(answer/(100*time.Millisecond)), copilotPointOpenID)
	line(`  gi=$(sed -n '/"session\/request_permission"/{ /%s/s/.*"id":\([^,}]*\)[,}].*/\1/p; }' "$gt/said" | sed -n "$((ga + 1))p")`,
		copilotPointExtension)
	line(`  [ -z "$gi" ] || { ga=$((ga + 1)); printf '{"jsonrpc":"2.0","id":%%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}\n' "$gi" >&3; }`)
	line(`  gn=$((gn + 1)); sleep 0.1`)
	line(`done`)
	// ONE THAT ENDED ON ITS OWN, having said nothing over the wire, says why on
	// its error stream. Judged before its stdin is closed, which ends any.
	line(`gone=; [ -s "$gt/answer" ] || grep -q '"id":%s,"error"' "$gt/said" || kill -0 "$gp" 2> /dev/null || gone=1; exec 3>&-`,
		copilotPointOpenID)
	line(`if [ -n "$gone" ]; then wait "$gp"; printf 'copilot ended with %%s: ' "$?" >&2; %s < "$gt/err" >&2; exit 3; fi`,
		saidStart(transcriptDetailLimit))
	line(`kill "$gp" 2> /dev/null; wait "$gp" 2> /dev/null; exit 0`)
	return b.String(), nil
}

// copilotPointSaid is a line of the server's this build reads: how it started,
// or how it opened the session or would not.
type copilotPointSaid struct {
	ID     json.RawMessage `json:"id"`
	Result struct {
		Agent struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// copilotPointAnswered is what the question's extension answers
// (copilot_point.mjs).
type copilotPointAnswered struct {
	Point  int64  `json:"point"`
	Model  string `json:"model"`
	Tier   string `json:"tier"`
	Window int64  `json:"window"`
	Prompt int64  `json:"prompt"`
	Hosted bool   `json:"hosted"`
	Own    int64  `json:"own"`
	Why    string `json:"why"`
}

// stated reports whether the limit the point is off is one somebody stated: a
// window or GitHub's own, or the one the run's environment or the person's
// providers file gives. COPILOT LISTS THE LIMIT IT ASSUMES for a provider of
// one's own as it lists a stated one, 128,000 tokens of a prompt and no window
// (measured on 1.0.129), so a prompt's alone is held to where it was stated.
func (p copilotPointAnswered) stated(env map[string]string) bool {
	given, _ := strconv.ParseInt(strings.TrimSpace(env[copilotProviderPrompt]), 10, 64)
	return p.Window > 0 || p.Prompt > 0 && (p.Hosted || p.Prompt == p.Own || p.Prompt == given)
}

// copilotPointOf is the point the question brought back, for ask: said is what
// the server said, and answer the extension's, nil for none within wait. NO
// POINT where the release that answered is not the one that wrote the session,
// since a release brings its own prompt and tools, which the session's count
// has as the writer's; for a model Copilot picks itself, a request at a time;
// and for one whose limit nobody stated ([copilotPointAnswered.stated]).
func copilotPointOf(ask sandbox.PointAsk, said, answer []byte, wait time.Duration) sandbox.BoxPoint {
	release, refused := ask.Release, ""
	for l := range bytes.Lines(said) {
		var line copilotPointSaid
		if json.Unmarshal(l, &line) != nil {
			continue
		}
		switch string(line.ID) {
		case copilotPointStartID:
			if v := releaseOf(line.Result.Agent.Version); v != "" {
				release = v
			}
		case copilotPointOpenID:
			if line.Error != nil {
				refused = line.Error.Message
			}
		}
	}
	unread := func(why string) sandbox.BoxPoint {
		return pointMarked(sandbox.PointUnread, "the box's Copilot did not say where it compacts: "+why)
	}
	var point copilotPointAnswered
	switch err := json.Unmarshal(answer, &point); {
	case refused != "":
		return unread(refused)
	case len(answer) == 0:
		return unread(fmt.Sprintf("no answer within %s, as where extensions are kept from loading", wait))
	case err != nil:
		return unread("its answer did not read: " + err.Error())
	case point.Why != "":
		return unread(point.Why)
	}
	kept := copilotAnchorTier(ask.Anchor)
	switch {
	case release != ask.Writer:
		return pointMarked(sandbox.PointPair, fmt.Sprintf("the box runs Copilot %q and the session was written by "+
			"%q, whose prompt and tools its count has", release, ask.Writer))
	case point.Model == "" || point.Model == copilotAuto:
		return pointMarked(sandbox.PointNoModel, "Copilot picks the model of each request itself")
	case !point.stated(ask.Env):
		return pointMarked(sandbox.PointDefaulted, fmt.Sprintf("nothing states how much %s takes, so the box's Copilot "+
			"assumes a limit: for a provider of your own, state it in %s, or as the model's maxPromptTokens in its "+
			"providers file", point.Model, copilotProviderPrompt))
	case kept != "" && point.Tier != kept:
		return pointMarked(sandbox.PointSettings, fmt.Sprintf("the box's Copilot holds %s to the context size %q, and "+
			"the session keeps %q", point.Model, point.Tier, kept))
	case point.Point <= 0:
		return unread("it names no point")
	}
	return sandbox.BoxPoint{Release: release, Tokens: point.Point, Anchor: copilotAnchor(kept, point.Model),
		BoxBytes: copilotBoxBytes}
}

// copilotAuto is the model whose name has Copilot pick one for each request.
const copilotAuto = "auto"

// copilotProviderPrompt states how much the model of the run's own provider
// takes, and copilotProvidersFile names the file of a person's own providers,
// `providers.json` of Copilot's home where it is unset (`copilot help
// environment`).
const (
	copilotProviderPrompt = "COPILOT_PROVIDER_MAX_PROMPT_TOKENS"
	copilotProvidersFile  = "COPILOT_PROVIDERS_CONFIG"
)
