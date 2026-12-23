package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// CodexHomeConfig is the home's own `config.toml`, held in the run's work
// directory while a run's configuration stands in its place
// ([codexHomeConfig], [codexRestoreHome], [holdHome]).
func (p Paths) CodexHomeConfig() string { return p.WorkDir() + "/codex-home-config.toml" }

// CodexHomeInstructions is the home's own CODEX_HOME/AGENTS.md, held in the
// run's work directory while the run's, the home's with its repositories'
// after it, stands in its place ([Codex.checkoutHome], [codexRestoreHome],
// [holdHome]).
func (p Paths) CodexHomeInstructions() string { return p.WorkDir() + "/codex-home-AGENTS.md" }

// codexHomeConfig holds the home's own configuration once an earlier run's
// leftovers are gone and returns it, "" for none: the person's own however
// another run holding the file left it ([holdHomeAt]). A RUN KILLED BEFORE ITS
// SCRIPT PUT THE HOME'S FILES BACK left its own configuration, its bridge
// token in it, and instructions installed, the home's held beside them, so
// the next run's start puts the held copies back ([codexRestoreHome]) before
// anything else: no home file keeps an earlier run's entries. The caller puts
// it back where the run does not start.
func codexHomeConfig(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, error) {
	read := "set -e; " + codexRestoreHome(paths) + "; " + holdHomeShell(paths.CodexLiveConfig(), paths.CodexHomeConfig(), paths.Box)
	res, err := box.Exec(ctx, read, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", fmt.Errorf("executor: putting back the box home's own Codex configuration an earlier run "+
			"left held, and holding it: %w", err)
	}
	logHoldSaid(ctx, "file", paths.CodexLiveConfig(), res.Stderr)
	home, held := strings.CutPrefix(res.Stdout, "h")
	if !held {
		return "", nil
	}
	return home, nil
}

// codexConfigOver is the configuration a run installs: the home's own with
// the run's over it ([codexConfigTOML]), as a person's session loads the home's
// MCP servers, profiles and hook trust. The run's servers replace any of the
// home's by the same name; the run's standing instructions follow the home's
// own, both kept; its shell policy goes into the home's, with handed set
// ([codexShellPolicyOver]); and what Crewlet only prefers fills in below what
// the home and layers say ([codexDefaults]). A home with none is the run's as
// written, with those two after it.
func codexConfigOver(home, run string, layers codexLayers, handed map[string]string) (string, error) {
	base, own := map[string]any{}, map[string]any{}
	if _, err := toml.Decode(home, &base); err != nil {
		return "", fmt.Errorf("executor: the box home's ~/.codex/config.toml does not read as TOML%s, so the "+
			"run's configuration cannot be added to it; Codex itself would refuse it", harnessprofile.TOMLFault(err))
	}
	if _, err := toml.Decode(run, &own); err != nil {
		return "", fmt.Errorf("executor: reading back the run's Codex configuration: %w", err)
	}
	policy, ok := base[codexShellPolicyKey].(map[string]any)
	if !ok && base[codexShellPolicyKey] != nil {
		return "", codexHomeHolds(codexShellPolicyKey, base[codexShellPolicyKey], "a table", "the run's shell policy")
	}
	base[codexShellPolicyKey] = codexShellPolicyOver(policy, layers, handed)
	for key, value := range codexDefaults(layers.remembers) {
		codexDefault(base, key, value, layers.below)
	}
	if strings.TrimSpace(home) == "" {
		rest, err := codexEncoded(base)
		if err != nil {
			return "", err
		}
		return run + "\n" + rest, nil
	}
	for key, value := range own {
		switch key {
		case "mcp_servers":
			servers, ok := base[key].(map[string]any)
			if !ok && base[key] != nil {
				return "", codexHomeHolds(key, base[key], "a table", "the run's servers")
			}
			if servers == nil {
				servers = map[string]any{}
			}
			for name, s := range value.(map[string]any) {
				servers[name] = s
			}
			base[key] = servers
		case "developer_instructions":
			mine, ok := base[key].(string)
			if !ok && base[key] != nil {
				return "", codexHomeHolds(key, base[key], "text", "the run's instructions")
			}
			if strings.TrimSpace(mine) != "" {
				value = mine + "\n\n" + value.(string)
			}
			base[key] = value
		default:
			codexDefault(base, key, value, layers.below)
		}
	}
	return codexEncoded(base)
}

// codexHomeHolds refuses a home whose key is of another shape than Codex reads,
// which what, added to it, would write over.
func codexHomeHolds(key string, value any, shape, what string) error {
	held := "a value"
	switch value.(type) {
	case string:
		held = "text"
	case bool:
		held = "true or false"
	case int64, float64:
		held = "a number"
	case []any, []map[string]any:
		held = "a list"
	case map[string]any:
		held = "a table"
	}
	return fmt.Errorf("executor: the box home's ~/.codex/config.toml holds %s as %s, not %s, so %s cannot be "+
		"added to it; Codex itself would refuse it", key, held, shape, what)
}

// The tables of Codex's configuration Crewlet has a default in: whether it
// reports to its vendor, and its features.
const (
	codexAnalyticsKey = "analytics"
	codexFeaturesKey  = "features"
)

// codexDefaults are the settings Crewlet prefers and a run can do without, so
// that a person's own answer, home's or a layer's below it, holds: no analytics
// to the vendor, which Codex sends where nobody says, and its memory on, which
// it keeps off. A person's answer by the feature's old name, memory_tool, holds
// with this beside it: Codex takes the names in order, so that one last. THE
// MEMORY'S FORMAT IS CODEX'S TO CHOOSE, as in a person's session: the older one
// where the home holds a directory of it or a person says so.
func codexDefaults(remembers bool) map[string]any {
	out := map[string]any{codexAnalyticsKey: map[string]any{"enabled": false}}
	if remembers {
		out[codexFeaturesKey] = map[string]any{"memories": true}
	}
	return out
}

// codexRemembers reports whether Crewlet turns Codex's memory on in box where
// nobody answers: not where a layer could not be read, which may answer, nor
// where ~/.codex really lies outside the box's home, a directory that may be a
// person's and another box's, whose memory no launch restores or takes.
func codexRemembers(ctx context.Context, box sandbox.Sandbox, paths Paths, layers codexLayers) (bool, error) {
	if !layers.read {
		return false, nil
	}
	outside, err := harnessMemory[CodexName].scopesOutside(ctx, box, paths, nil)
	if err != nil {
		return false, fmt.Errorf("executor: telling whether Codex's home lies in the box's: %w", err)
	}
	return len(outside) == 0, nil
}

// codexDefault writes value for key into base, the home's own, where neither
// it nor a layer below it answers, a table key by key.
func codexDefault(base map[string]any, key string, value any, below map[string]any) {
	own, set := base[key]
	table, nested := value.(map[string]any)
	if !nested {
		if !set && below[key] == nil {
			base[key] = value
		}
		return
	}
	mine, ok := own.(map[string]any)
	if set && !ok {
		return
	}
	if mine == nil {
		mine = map[string]any{}
	}
	under, _ := below[key].(map[string]any)
	for name, v := range table {
		codexDefault(mine, name, v, under)
	}
	if len(mine) > 0 {
		base[key] = mine
	}
}

func codexEncoded(config map[string]any) (string, error) {
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(config); err != nil {
		return "", fmt.Errorf("executor: rendering the run's Codex configuration over the home's: %w", err)
	}
	return b.String(), nil
}

var _ homeKeeper = Codex{}

// homeRestore is [codexRestoreHome], run by the clear before every run
// whichever harness it runs, so a killed Codex run's configuration, its bridge
// token in it, is in no home file once the next run starts.
func (Codex) homeRestore(p Paths) string { return codexRestoreHome(p) }

// codexRestoreHome is the shell putting the home's own configuration and
// instructions back once Codex has stopped ([putBackHome]): each held copy
// written over the run's through a link as the home keeps it, or the run's
// removed where the home had none; nothing where none is held, so it runs any
// number of times, and fails, naming the file, where a copy will not go back,
// the other files put back all the same ([everyStep]); and the skip log no
// script printed dropped ([checkoutHome.dropSkipped]).
func codexRestoreHome(paths Paths) string {
	h := Codex{}.checkoutHome(paths)
	return everyStep(putBackHome(paths.CodexLiveConfig(), paths.CodexHomeConfig(), paths.Box, sandbox.HomeLeftSettings), h.restore(), h.dropSkipped())
}
