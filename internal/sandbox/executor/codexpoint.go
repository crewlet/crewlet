package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// WHERE A CODEX BOX COMPACTS A CONTINUED SESSION, asked of Codex itself in the
// box the launch gets, on the box's own Codex home and under the launch's
// posture and environment, as the run starts a moment later: the configuration
// it settles on for the start directory ([codexConfigAsk]; a person's, a
// trusted repository's and an organization's managed one among it), the settings
// that start brings the home put in their place ([codexPointKept]), and the
// model catalogue it runs on (`codex debug models`), which it fetches where the
// sign-in has one and leaves cached for the run. So the engine keeps no window
// of any model. Measured on 0.171.0 and 0.179.0: 0.1 to 0.35 s in all, no model
// asked and no thread written. NOT COVERED: a catalogue that could not be
// fetched for the question, which Codex answers from its bundled one without a
// word, and could for the run a moment later.

// codexPointWait bounds the question, in the box as well ([sandbox.BoundedInBox]): two
// starts of the harness, on the ground [harnessVersionWait] gives one.
const codexPointWait = harnessVersionWait

// codexPointConfigWait is how much of [codexPointWait] the configuration may
// take, which leaves the catalogue its fetch, given up after 5 s (measured).
// An answer takes under 0.35 s, and a managed one that could not be fetched
// ended the question's Codex after 9 s (measured), so past it none is coming.
const codexPointConfigWait = 45 * time.Second

// codexCatalogueFile is the file of [Paths.CodexPoint] the question leaves the
// catalogue in, beside the configuration's ([codexConfigFile]).
const codexCatalogueFile = "models"

// codexPointRelease opens the line the question prints of the box's release,
// where the launch had none.
const codexPointRelease = "release "

// codexCompactTenths is how much of a model's window Codex fills at most before
// it compacts, whatever limit is set (measured on both releases).
const codexCompactTenths = 9

// codexUsableHundredths is the part of a model's window Codex takes for usable
// where the catalogue names none, and compacts at whatever limit is set. Read in
// 0.171.0's source, not measured: every model of both releases says 95, above
// the nine tenths.
const codexUsableHundredths = 95

// readBoxPoint implements [boxPointHarness]: the point at which box's Codex
// compacts on the launch's model, a mark where it states none this build can
// use, and an error where the box could not be asked.
func (Codex) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk, come []sandbox.HarnessMemoryFile) (sandbox.BoxPoint, error) {

	return codexPointWithin(ctx, box, ask, come, codexPointWait)
}

// codexPointWithin is [Codex.readBoxPoint], the question ending in the box at
// wait.
func codexPointWithin(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
	come []sandbox.HarnessMemoryFile, wait time.Duration) (sandbox.BoxPoint, error) {

	if ask.Release != "" {
		if point, marked := codexReleaseMarked(ask.Release, ask.Writer); marked {
			return point, nil
		}
	}
	kept, catalogue := codexPointKept(come)
	if catalogue {
		return pointMarked(sandbox.PointSettings, "the seat keeps a model catalogue of its own, which the box has once the run "+
			"starts"), nil
	}
	paths := PathsFor(box)
	script, err := codexPointScript(ctx, paths, ask)
	if err != nil {
		return sandbox.BoxPoint{}, err
	}
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(script), wait),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: codexPointWait.Seconds()})
	defer clearPointAnswers(ctx, box, paths.CodexPoint())
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: asking the box's Codex where it compacts: %w", err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's Codex did not say where it compacts: "+
			"it exited %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))), nil
	}
	release := ask.Release
	if release == "" {
		answer, _ := shellword.LoginSaid(res.Stdout)
		for l := range strings.Lines(answer) {
			if said, ok := strings.CutPrefix(l, codexPointRelease); ok {
				release = releaseOf(said)
				break
			}
		}
		if point, marked := codexReleaseMarked(release, ask.Writer); marked {
			return point, nil
		}
	}
	var answers [2][]byte
	for i, file := range []string{codexConfigFile, codexCatalogueFile} {
		if answers[i], err = pointAnswer(ctx, box, paths.CodexPoint()+"/"+file); err != nil {
			return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's Codex answer in %s could not be read: %v",
				file, err)), nil
		}
	}
	point := codexPointOf(answers[0], answers[1], kept)
	point.Release = release
	return point, nil
}

// codexMovesPoint reports whether the setting of key is one [codexPointConfig] reads, or names the catalogue.
func codexMovesPoint(key string) bool {
	return slices.Contains([]string{"model", "model_context_window", "model_auto_compact_token_limit",
		"model_auto_compact_token_limit_scope", "features.token_budget", "model_catalog_json"}, key)
}

// codexPointKept is the settings of come, those [codexMovesPoint] names of the home's file, as [codexPointConfig]
// reads them, nil for none; and whether they name a catalogue.
func codexPointKept(come []sandbox.HarnessMemoryFile) (kept []byte, catalogue bool) {
	if len(come) == 0 {
		return nil, false
	}
	var settings map[string]any
	if err := tomltext.Decode(come[0].Content, &settings); err != nil {
		return nil, false // none is joined so
	}
	kept, _ = json.Marshal(settings) // what JSON has no number for, no run is given
	return kept, settings["model_catalog_json"] != nil
}

// codexReleaseMarked is no point where box is no release this build reads, or one
// that does not continue writer's session ([Codex.releases]). FROM 0.180.0 A BOX
// COMPACTS FOR A BRIEF that would pass the point, where 0.171.0 looked at the session
// alone (measured on both): [sandbox.BoxPoint.SendsWhole] adds the brief for either.
func codexReleaseMarked(box, writer string) (sandbox.BoxPoint, bool) {
	rule := Codex{}.releases()
	if ok, why := rule.inPlace(box); !ok {
		return pointMarked(sandbox.PointRelease, why), true
	}
	if ok, why := rule.continues(box, writer); !ok {
		return pointMarked(sandbox.PointPair, why), true
	}
	return sandbox.BoxPoint{}, false
}

// codexPointScript is the question: the box's release printed where the launch
// has none, then what [codexConfigAsk] answers and the catalogue, each left in
// a file of [Paths.CodexPoint], since the catalogue alone is past what a
// command's output holds. Codex runs as the launch starts it
// ([unrequestedSwitches]), so on the box's own home, which nothing of the run's
// is in yet, the seat's settings among it ([codexPointKept]); an earlier run's own
// configuration a kill left there sets none of the keys read here.
func codexPointScript(ctx context.Context, paths Paths, ask sandbox.PointAsk) (string, error) {
	switches, err := unrequestedSwitches(ctx, Codex{}, paths)
	if err != nil {
		return "", fmt.Errorf("executor: asking the box's Codex where it compacts: %w", err)
	}
	req := sandbox.RunRequest{Model: ask.Model}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH; %s`, shellword.Quote(paths.BinDir()), switches)
	if ask.Release == "" {
		line(`printf '%s%%s\n' "$(%s 2> /dev/null | tr '\n' ' ')"`, codexPointRelease, Codex{}.VersionCommand())
	}
	line(`command -v codex > /dev/null || exit 127`)
	line(`gt=%s; ( %s ) && mkdir -p "$gt" && mkfifo "$gt/in" || exit 70`, shellword.Quote(paths.CodexPoint()),
		clearLaunchFiles(paths.WorkDir(), paths.CodexPoint()))
	b.WriteString(codexConfigAsk("", req, codexPointConfigWait))
	line(`codex debug models %s < /dev/null > "$gt/%s" 2> /dev/null`, strings.Join(codexPosture(req), " "),
		codexCatalogueFile)
	line(`exit 0`)
	return b.String(), nil
}

// codexPointConfig is the part of Codex's settled configuration that says where
// it compacts ([codexPointOf]).
type codexPointConfig struct {
	Model    *string `json:"model"`
	Window   *int64  `json:"model_context_window"`
	Limit    *int64  `json:"model_auto_compact_token_limit"`
	Scope    *string `json:"model_auto_compact_token_limit_scope"`
	Features struct {
		TokenBudget json.RawMessage `json:"token_budget"`
	} `json:"features"`
}

// codexModel is the part of a catalogue's entry that says where Codex compacts
// on its model: its window, the largest a configuration may raise it to and how
// much of it is usable, a limit of its own, the word its compaction goes by, and
// whether it runs under a token budget.
type codexModel struct {
	Slug     string `json:"slug"`
	Window   int64  `json:"context_window"`
	Max      *int64 `json:"max_context_window"`
	Usable   *int64 `json:"effective_context_window_percent"`
	Limit    *int64 `json:"auto_compact_token_limit"`
	Hash     string `json:"comp_hash"`
	Messages struct {
		TokenBudget struct {
			Enabled bool `json:"enabled"`
		} `json:"token_budget"`
	} `json:"model_messages"`
}

// budgeted reports whether Codex runs m under a token budget: as c's
// `features.token_budget` says, a switch or a table with one, else as the
// catalogue does. Under one Codex asks the model to write notes and open a new
// window itself, and compacted at none of the counts it does without (measured).
func (c codexPointConfig) budgeted(m codexModel) bool {
	raw := c.Features.TokenBudget
	if len(raw) == 0 || string(raw) == "null" {
		return m.Messages.TokenBudget.Enabled
	}
	var table struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &table) == nil && table.Enabled != nil {
		return *table.Enabled
	}
	return string(raw) != "false"
}

// codexPointOf is the point the question's two answers state, as Codex decides
// it before a turn (measured on both releases): its count ([codexCounting])
// against the configuration's limit, else the catalogue's, held to the usable
// part and nine tenths of the model's window, which the configuration may move up
// to the catalogue's maximum. AND WHATEVER THE COUNT, it first summarises a
// session last run on a model of another `comp_hash`: the point's anchor
// ([codexCounting.hash]), none for a model with none, which asks for no such
// summary. NO POINT for a model neither names, or the catalogue does not list by
// that name, and where the limit may count a part of the session or a budget is
// on. A configuration can hold a credential: nothing of it but the model is quoted.
func codexPointOf(settled, listed, kept []byte) sandbox.BoxPoint {
	config, ok := codexPointConfigOf(settled, kept)
	if !ok {
		return pointMarked(sandbox.PointUnread, "the box's Codex did not answer which configuration it runs under")
	}
	if config.Model == nil || *config.Model == "" {
		return pointMarked(sandbox.PointNoModel, "neither the launch nor the box's Codex configuration names a model")
	}
	var catalogue struct {
		Models []codexModel `json:"models"`
	}
	if err := json.Unmarshal(listed, &catalogue); err != nil {
		return pointMarked(sandbox.PointUnread, "the box's Codex catalogue did not read: "+err.Error())
	}
	i := slices.IndexFunc(catalogue.Models, func(m codexModel) bool { return m.Slug == *config.Model })
	if i < 0 {
		return pointMarked(sandbox.PointAbsent, fmt.Sprintf("the box's Codex catalogue lists no %s", *config.Model))
	}
	model := catalogue.Models[i]
	switch {
	case config.budgeted(model):
		return pointMarked(sandbox.PointSettings, "a token budget is on, under which Codex has the model open a "+
			"new window itself")
	case config.Scope != nil:
		return pointMarked(sandbox.PointSettings, "model_auto_compact_token_limit_scope is set, so its limit may "+
			"count a part of the session alone")
	}
	window := model.Window
	if config.Window != nil {
		window = *config.Window
	}
	if model.Max != nil {
		window = min(window, *model.Max)
	}
	if window <= 0 {
		return pointMarked(sandbox.PointDefaulted, fmt.Sprintf("nothing states the window of %s", *config.Model))
	}
	usable := int64(codexUsableHundredths)
	if model.Usable != nil {
		usable = *model.Usable
	}
	point, limit := min(window*codexCompactTenths/10, window*usable/100), model.Limit
	if config.Limit != nil {
		limit = config.Limit
	}
	if limit != nil {
		point = min(point, *limit)
	}
	return sandbox.BoxPoint{Tokens: point, Anchor: model.Hash}
}

// codexPointConfigOf is what answer, an app-server's stdout, settles on
// (`config/read`), and false where it holds no answer that reads. KEPT, what the
// box's home gets as its run starts ([codexPointKept]), stands where Codex ranks the
// home: over what it settled on, and under each layer over the home's, such as the
// launch's own flags.
func codexPointConfigOf(answer, kept []byte) (codexPointConfig, bool) {
	for l := range bytes.Lines(answer) {
		var said struct {
			ID     json.RawMessage `json:"id"`
			Result *struct {
				Config *codexPointConfig `json:"config"`
				Layers []struct {
					Name struct {
						Type string `json:"type"`
					} `json:"name"`
					Config         json.RawMessage `json:"config"`
					DisabledReason string          `json:"disabledReason"`
				} `json:"layers"`
			} `json:"result"`
		}
		if json.Unmarshal(l, &said) != nil || string(said.ID) != codexConfigAskID ||
			said.Result == nil || said.Result.Config == nil {
			continue
		}
		config := *said.Result.Config
		if len(kept) == 0 {
			return config, true
		}
		var over [][]byte
		for _, layer := range said.Result.Layers { // the highest first
			if layer.Name.Type == "user" {
				break
			}
			if layer.DisabledReason == "" {
				over = append(over, layer.Config)
			}
		}
		for _, raw := range slices.Backward(append(over, kept)) {
			_ = json.Unmarshal(raw, &config) // a value of another shape is no setting of Codex's either
		}
		return config, true
	}
	return codexPointConfig{}, false
}
