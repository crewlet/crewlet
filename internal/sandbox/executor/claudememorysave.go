package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN'S NOTES ARE SAVED WHILE IT WORKS by the note helper
// (internal/notehelper's claude-memory), which a plugin of the run's own runs as a
// command after each batch of tool calls and as the run finishes: it reads the
// memory directory, which no call over the bridge could.

// claudeMemoryPluginName is that plugin's name, one of the run's own
// ([sandbox.SkillNamespace]).
const claudeMemoryPluginName = sandbox.SkillNamespace + "-memory"

// memorySaves is where the helper keeps a run's saves: its config, the texts the
// launch hands it, its state and the texts the agent merges.
func (p Paths) memorySaves() string      { return p.WorkDir() + "/memory-saves" }
func (p Paths) memorySavesState() string { return p.memorySaves() + "/state.json" }
func (p Paths) memoryMerge() string      { return p.memorySaves() + "/merge" }

// memorySavesURL is the file holding the job's memory route, and its Fresh the one
// under the job's other bridge token, as [Paths.HoldURL]'s are.
func (p Paths) memorySavesURL() string      { return p.WorkDir() + "/memory-saves-url" }
func (p Paths) memorySavesURLFresh() string { return p.memorySavesURL() + "-fresh" }

// memorySavesDir is the file naming the directory the notes are saved from, a line:
// written by the launch that restored them there, and by none that left it alone.
func (p Paths) memorySavesDir() string { return p.WorkDir() + "/memory-saves-dir" }

func (p Paths) claudeMemoryPlugin() string { return p.WorkDir() + "/claude-memory-saves" }

// memorySavesConfig is the helper's -config, as internal/notehelper's memoryConfig
// reads it.
type memorySavesConfig struct {
	Route string `json:"route"`
	Dir   string `json:"dir"`
	State string `json:"state"`
	Merge string `json:"merge"`

	// Capped is a run held to a number of rounds: a merge asked at its finish could
	// take the last of them.
	Capped bool `json:"capped,omitempty"`
}

// memorySavesText is one text the agent merges, as internal/notehelper's memoryText
// is written: what a launch hands it, and what a take reads back.
type memorySavesText struct {
	Path   string   `json:"path"`
	Digest string   `json:"digest,omitempty"`
	File   string   `json:"file,omitempty"`
	Wrote  string   `json:"wrote,omitempty"`
	Before []string `json:"before,omitempty"`
	Kept   bool     `json:"kept,omitempty"`
	Told   bool     `json:"told,omitempty"`
	Lines  bool     `json:"lines,omitempty"`
	Merged bool     `json:"merged,omitempty"`

	Deleted int64 `json:"deleted,omitempty"`
	Knows   bool  `json:"knows,omitempty"`
}

// savesClaudeMemory reports whether req's run saves its notes as it works: its launch
// restored them, and gave it a route.
func savesClaudeMemory(req sandbox.RunRequest) bool {
	return req.MemorySaves != "" && req.Memory != nil
}

// writeClaudeMemorySaves writes what the run saves its notes with: the route, the
// helper's config, each text an earlier run left, and the plugin with its two hooks.
func writeClaudeMemorySaves(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
	paths Paths) error {

	if !savesClaudeMemory(req) {
		return nil
	}
	dir, _ := NewClaudeCode().SavedMemoryDir()
	files := map[string]any{paths.memorySaves() + "/config.json": memorySavesConfig{Route: paths.memorySavesURL(),
		Dir: paths.memorySavesDir(), State: paths.memorySaves(), Merge: paths.memoryMerge(), Capped: req.Limits.MaxTurns > 0}}
	texts := []memorySavesText{}
	for i, t := range req.Memory.Open {
		rel, in := strings.CutPrefix(t.Path, dir+"/")
		if !in {
			continue // a file no save covers: its end takes it
		}
		// NAMED BY ITS PLACE, never by its path alone, which another text may share.
		file := fmt.Sprintf("%s/%d-%s", paths.memoryMerge(), i+1, path.Base(rel))
		if err := box.WriteFile(ctx, file, []byte(paths.laid(t.Content))); err != nil {
			return fmt.Errorf("executor: writing the text of %q the run is to merge: %w", t.Path, err)
		}
		texts = append(texts, memorySavesText{Path: rel, Digest: t.Digest, File: file, Kept: true, Lines: t.Lines})
	}
	files[paths.memorySaves()+"/open.json"] = texts
	hooks := map[string]any{}
	for _, event := range []string{claudeEventToolBatch, claudeEventFinish} {
		hooks[event] = []any{map[string]any{"hooks": []claudeCommandHook{
			claudeExecHook(ClaudeHookTimeout, paths.ClaudeNoteHelper(), append(claudeMemoryArgs(paths), "-event", event)...)}}}
	}
	files[paths.claudeMemoryPlugin()+"/hooks/hooks.json"] = map[string]any{"hooks": hooks}
	files[paths.claudeMemoryPlugin()+"/.claude-plugin/plugin.json"] = claudeSkillsManifest{Name: claudeMemoryPluginName,
		Description: "Saves this run's notes while it works."}
	for file, content := range files {
		raw, err := json.MarshalIndent(content, "", "  ")
		if err != nil {
			return err
		}
		if err = box.WriteFile(ctx, file, raw); err != nil {
			return fmt.Errorf("executor: writing what saves the run's notes as it works: %w", err)
		}
	}
	if err := box.WriteFile(ctx, paths.memorySavesURL(), []byte(req.MemorySaves)); err != nil {
		return fmt.Errorf("executor: writing the run's memory route: %w", err)
	}
	f := req.FreshWiring
	if !session.Continues || f == nil {
		return nil
	}
	if f.MemorySaves == "" {
		return errors.New("executor: the run's two wirings, for the session it continues and for one of its own, " +
			"do not both save its notes, so the run cannot be wired to whichever session its box starts")
	}
	if err := box.WriteFile(ctx, paths.memorySavesURLFresh(), []byte(f.MemorySaves)); err != nil {
		return fmt.Errorf("executor: writing the run's memory route for a new session: %w", err)
	}
	return nil
}

// claudeMemoryArgs are the helper's arguments, without what it fires at, and
// claudeMemoryHelper is its command line with them.
func claudeMemoryArgs(paths Paths) []string {
	return []string{"-adapter", "claude-memory", "-config", paths.memorySaves() + "/config.json"}
}

func claudeMemoryHelper(paths Paths) string {
	line := shellword.Quote(paths.ClaudeNoteHelper())
	for _, arg := range claudeMemoryArgs(paths) {
		line += " " + shellword.Quote(arg)
	}
	return line
}

// claudeMemorySavesGate is the part of a run's script, after the checkouts' gate,
// that has the helper look at the notes as the run finds them and starts the plugin.
// WHERE IT CAN'T, THE RUN STARTS WITHOUT IT and its end keeps every note: a release
// older than the plugin's hooks were measured on, a box with no helper or whose
// settings run no plugin's hook ([Paths.ClaudeHooksOffBy]), or notes in a directory the
// launch could not name or left alone ([Paths.memorySavesDir]), a checkout's say, or
// outside the box's home: those are not the seat's.
func claudeMemorySavesGate(req sandbox.RunRequest, paths Paths) string {
	if !savesClaudeMemory(req) {
		return ""
	}
	q := shellword.Quote
	return homeInsideShell(paths.Home) + "if at " + floorArgs(claudeCheckoutsFloor) + " && [ -x " + q(paths.ClaudeNoteHelper()) +
		" ] && [ ! -s " + q(paths.ClaudeHooksOffBy()) + " ] && [ -s " + q(paths.memorySavesDir()) + " ] && IFS= read -r cmsd < " +
		q(paths.memorySavesDir()) + ` && crinhome "${cmsd%/*}" && ` + claudeMemoryHelper(paths) + ` -left < /dev/null; then set -- "$@" --plugin-dir ` + q(paths.claudeMemoryPlugin()) +
		"; fi\n"
}

// claudeMemorySavesRoute is the part of it, once the session is decided, that hands a
// session the script started of its own the route under its token.
func claudeMemorySavesRoute(req sandbox.RunRequest, session Session, paths Paths) string {
	if !savesClaudeMemory(req) || !session.Continues || req.FreshWiring == nil {
		return ""
	}
	return freshRoute(paths.memorySavesURL(), paths.memorySavesURLFresh())
}

// takeTexts adds to take what the run's agent did with each text it was handed, as the
// helper's state and the texts' files say: one whose file is gone was merged, where the
// directory they are in reads at all. Of a note a run deleted meanwhile there is no
// file, and only one that is no longer as the save sent it was written again: the box
// still holds it, and said to be, it would undo the delete. Of one a person deleted
// the helper says whether it was (Knows). What it merged before it names again (Over): the
// set may have kept one for a note a person deleted, which no save knew. A state that does not read says nothing, and
// each text waits for the seat's next run.
func (r *Runner) takeTexts(ctx context.Context, box sandbox.Sandbox, paths Paths, dir string,
	take *sandbox.MemoryTake) error {

	raw, err := readIfAny(ctx, box, paths, paths.memorySavesState())
	if err != nil || len(raw) == 0 {
		return err
	}
	var state struct {
		Texts []memorySavesText `json:"texts"`
		Known map[string]int64  `json:"known"`
		Over  []memorySavesText `json:"over"`
	}
	if err = json.Unmarshal(raw, &state); err != nil {
		return fmt.Errorf("executor: the run's saves left a state that does not read: %w", err)
	}
	left, err := box.Exec(ctx, "ls -A -- "+shellword.Quote(paths.memoryMerge())+" 2> /dev/null",
		sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: listing the texts the run was to merge: %w", err)
	}
	names := strings.Split(left.Stdout, "\n")
	for p, at := range state.Known {
		if take.Deleted == nil {
			take.Deleted = map[string]int64{}
		}
		take.Deleted[dir+"/"+p] = at
	}
	for _, t := range state.Over {
		take.Past = append(take.Past, sandbox.MemoryText{Path: dir + "/" + t.Path, Digest: t.Digest})
	}
	for _, t := range state.Texts {
		at := dir + "/" + t.Path
		merged := t.Merged || t.File != "" && left.ExitCode == 0 && !slices.Contains(names, path.Base(t.File))
		switch {
		case t.Deleted != 0:
			merged = t.Knows
		case t.File == "" && !t.Merged:
			merged = slices.ContainsFunc(take.Changes, func(f executorkeep.FileChange) bool {
				return f.Path == at && !f.Removed() && f.Digest != t.Wrote
			})
		}
		switch {
		case !t.Told:
		case t.Kept && merged:
			take.Past = append(take.Past, sandbox.MemoryText{Path: at, Digest: t.Digest})
		case t.Kept:
			take.Shown = append(take.Shown, sandbox.MemoryText{Path: at, Digest: t.Digest})
		case merged:
			if take.Handed == nil {
				take.Handed = map[string]sandbox.MemoryHanded{}
			}
			take.Handed[at] = sandbox.MemoryHanded{Digest: t.Digest, Merged: true}
			if t.Wrote != "" && t.Deleted == 0 {
				for _, digest := range append(t.Before, t.Wrote) {
					take.Past = append(take.Past, sandbox.MemoryText{Path: at, Digest: digest})
				}
			}
		}
	}
	return nil
}
