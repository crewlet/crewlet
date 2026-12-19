package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HOME, A REPOSITORY OR A MACHINE'S POLICY CANNOT SWITCH A CLAUDE CODE RUN'S
// HOOKS OFF UNSEEN, AND THE RUN NEVER SWITCHES THEM BACK ON. Claude Code
// 2.1.310 (2.1.330 too) runs no hook at all where the settings it merges leave
// `disableAllHooks` true, a later file's value winning, and only managed hooks
// where a managed file sets `allowManagedHooksOnly`, and no `--settings` hook,
// the notes' and the bridge guard's ride, where it sets
// `strictPluginOnlyCustomization` locking them; the run's notes and skill
// loads then go unread, and its bridge guard unrun, with no error (measured). A
// `false` in the run's own settings would run the home's and the repository's
// hooks too, where a person's session runs none. So a run that starts a hook
// of its own is refused before the harness starts, naming the file and the key
// ([claudeHooksOff], [claudeHooksOffGate]).

// claudeHooksOffWait bounds the one exec reading the settings files: a few
// small files, read in a box that must answer as fast to start the run.
const claudeHooksOffWait = 30 * time.Second

// claudeHooksOffFiles is every settings file Claude Code 2.1.310 merges for a
// run, lowest first: the home's (the run's pinned configuration directory),
// the start directory's shared and local files, then the managed ones. It
// reads no `settings.local.json` in the home, skips a file it cannot read (a
// directory, mode 000, a broken link: all measured), and the run's own
// `--settings`, between the local and the managed files, sets neither key.
func claudeHooksOffFiles(paths Paths, start string) []string {
	return append([]string{paths.ClaudeConfigDir() + "/settings.json", start + "/.claude/settings.json",
		start + "/.claude/settings.local.json"}, claudeManagedSettings...)
}

// claudeHooksOffVerdict is why Claude Code would run none of the run's hooks
// given files: any file holding `disableAllHooks` true, any managed one
// holding `allowManagedHooksOnly` true, and, for a run whose notes or bridge
// guard ride the `--settings` hooks (ridden), a managed
// `strictPluginOnlyCustomization` locking hooks ([claudeStrictLocksHooks]); "" where none says so. FAIL CLOSED: Claude
// drops a whole file over any invalid value and offers no way to print the
// settings it kept (2.1.310: no such command; its debug log names files, not
// values), so a later file's false never clears an earlier true, which may be
// the one it keeps. A file that is no JSON object, or holds the key as
// anything but a boolean, it ignores whole (measured), so it decides nothing.
func claudeHooksOffVerdict(files []boxFileRead, ridden bool, skills []sandbox.Skill) string {
	said := claudeHooksSwitchedOff(files, ridden)
	var parts []string
	if len(said) > 0 {
		parts = append(parts, fmt.Sprintf("Claude Code would run none of the run's hooks, which its notes, "+
			"skill loads and bridge guard go through: %s, and no setting of the run's may switch hooks back on, "+
			"since that would also run the home's and the repository's hooks where a person's session runs none",
			strings.Join(said, "; ")))
	}
	if off := claudeSkillsOff(files, skills); len(off) > 0 {
		parts = append(parts, fmt.Sprintf("Claude Code would go without the run's own skills: %s, and the run "+
			"never switches back on what a person's settings switch off", strings.Join(off, "; ")))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ". ") + ". Remove that key or entry from that file"
}

// claudeHooksSwitchedOff is each file and key of files that has Claude Code
// run none of the run's hooks ([claudeHooksOffVerdict]), a strict lock of
// the settings' hooks counted only where they are ridden.
func claudeHooksSwitchedOff(files []boxFileRead, ridden bool) []string {
	var off, strict []string
	for _, f := range files {
		var settings map[string]json.RawMessage
		if json.Unmarshal(f.raw, &settings) != nil {
			continue
		}
		all, allSet := claudeBool(settings, "disableAllHooks")
		only, onlySet := claudeBool(settings, "allowManagedHooksOnly")
		if !allSet || !onlySet {
			continue
		}
		if all != nil && *all {
			off = append(off, f.path+" sets disableAllHooks to true")
		}
		if !claudeManagedFile(f.path) {
			continue
		}
		if only != nil && *only {
			off = append(off, f.path+" sets allowManagedHooksOnly to true, which runs the machine's managed "+
				"hooks alone")
		}
		if raw, ok := settings["strictPluginOnlyCustomization"]; ok && ridden && claudeStrictLocksHooks(raw) {
			strict = append(strict, f.path+" sets strictPluginOnlyCustomization to "+codexShown(raw)+
				", which locks the settings' hooks the run's notes and bridge guard ride")
		}
	}
	return slices.Concat(off, strict)
}

// claudeSkillsPluginKey is how Claude Code 2.1.310 names the run's skills'
// plugin in `enabledPlugins`: the plugin's name and `inline`, the marketplace
// of a `--plugin-dir` plugin (measured: `crewlet` alone does nothing).
const claudeSkillsPluginKey = "crewlet@inline"

// claudeSkillsOff is what of files, read in merge order, switches the run's
// skills off, a sentence a file and entry: `enabledPlugins` holding the
// plugin false in any file, a later true clearing nothing (fail closed, as
// for disableAllHooks), which drops the plugin and every skill in it; and a `permissions.deny` entry `Skill`, which takes
// the skill tool away, or `Skill(<name>)` naming one of skills by its listed
// name, `*` ending a prefix (each measured on 2.1.310 and 2.1.330 but the
// prefix, which is read), which blocks its load. Deny entries add up across files.
func claudeSkillsOff(files []boxFileRead, skills []sandbox.Skill) []string {
	if len(skills) == 0 {
		return nil
	}
	var said []string
	for _, f := range files {
		// EXACT KEYS, as Claude Code reads them: encoding/json would match
		// `EnabledPlugins` or `Permissions.Deny`, which it ignores.
		var settings, plugins, permissions map[string]json.RawMessage
		var deny []string
		if json.Unmarshal(f.raw, &settings) != nil {
			continue
		}
		_ = json.Unmarshal(settings["enabledPlugins"], &plugins)
		_ = json.Unmarshal(settings["permissions"], &permissions)
		_ = json.Unmarshal(permissions["deny"], &deny)
		if string(plugins[claudeSkillsPluginKey]) == "false" {
			said = append(said, fmt.Sprintf("%s sets enabledPlugins[%q] to false, the plugin the run's skills are in",
				f.path, claudeSkillsPluginKey))
		}
		for _, d := range deny {
			if d == "Skill" {
				said = append(said, fmt.Sprintf("%s's permissions.deny holds %q, which takes the skill tool away", f.path, d))
				continue
			}
			inner, ok := strings.CutPrefix(d, "Skill(")
			name, closed := strings.CutSuffix(inner, ")")
			if !ok || !closed {
				continue
			}
			for _, s := range skills {
				prefix, glob := strings.CutSuffix(name, "*")
				if name == s.Listed() || glob && strings.HasPrefix(s.Listed(), prefix) {
					said = append(said, fmt.Sprintf("%s's permissions.deny holds %q, the seat skill %s", f.path, d, s.Listed()))
				}
			}
		}
	}
	return said
}

// claudeStrictLocksHooks reports whether a managed strictPluginOnlyCustomization
// value locks the hooks surface: `true`, a list naming "hooks", or anything else
// but `false` and a list, which Claude Code 2.1.330 reads as true ("was present
// but invalid; treating it as true"; measured).
func claudeStrictLocksHooks(raw json.RawMessage) bool {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		return on
	}
	var surfaces []string
	if json.Unmarshal(raw, &surfaces) == nil {
		return slices.Contains(surfaces, "hooks")
	}
	return true
}

// claudeBool is settings' key as a boolean: nil where the key is missing or
// null, and false as its second answer where it holds anything else.
func claudeBool(settings map[string]json.RawMessage, key string) (*bool, bool) {
	raw, ok := settings[key]
	if !ok || string(raw) == "null" {
		return nil, true
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	return &v, true
}

// claudeManagedFile reports whether file is one of [claudeManagedSettings].
func claudeManagedFile(file string) bool {
	for _, pattern := range claudeManagedSettings {
		if ok, _ := path.Match(pattern, file); ok {
			return true
		}
	}
	return false
}

// claudeHooksOff is why Claude Code in box would run none of a run's hooks
// ([claudeHooksOffVerdict]), ridden saying whether they include the notes' or
// the bridge guard's, read from the box as its user reads them (managed files
// outside the box home too, which ReadFile does not reach), "" where nothing
// switches them off; and the files and keys that switch a plugin's hook off
// ([claudeHooksSwitchedOff], the checkouts' hook's, for [claudeCheckoutsGate]).
func claudeHooksOff(ctx context.Context, box sandbox.Sandbox, paths Paths, ridden bool,
	skills []sandbox.Skill) (string, []string, error) {
	start := path.Join(box.Home(), sandbox.WorkspaceSubdir)
	nonce := boxFilesNonce()
	res, err := box.Exec(ctx, boxFilesCommand(claudeHooksOffFiles(paths, start), nonce),
		sandbox.ExecOptions{TimeoutSec: claudeHooksOffWait.Seconds()})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", nil, fmt.Errorf("executor: reading the Claude Code settings that can switch the run's hooks off: %w", err)
	}
	files, whole := boxFilesParse(res.Stdout, nonce)
	if !whole {
		// READ AS SWITCHED OFF, as a file saying so is: the gates refuse a run
		// for it, or start it without the checkouts' hook, and a release with
		// none of the engine's hooks starts. Never a launch error, which would
		// stop every run of a box whose drop-ins are past the bound, nor read
		// as on, which would hand a run hooks a file it never read turned off.
		return claudeHooksCut + ". Keep those files smaller", []string{claudeHooksCut}, nil
	}
	return claudeHooksOffVerdict(files, ridden, skills), claudeHooksSwitchedOff(files, false), nil
}

// claudeHooksCut is why a run's hooks count as switched off where the box's
// answer naming its settings files was cut at the box's output bound.
const claudeHooksCut = "the box's Claude Code settings files run past what one read of them may hold, " +
	"so any of them may switch the run's hooks off"

// claudeHooksOffGate is the part of a run's script that, once its gates have
// started a hook of the engine's (hk), refuses the run where its settings
// switch hooks off ([Paths.ClaudeHooksOff], [claudeHooksOff]), saying why. A
// run whose gates start none, on a release older than every hook's floor, is
// not refused for it.
func claudeHooksOffGate(paths Paths) string {
	f := shellword.Quote(paths.ClaudeHooksOff())
	return `if [ -n "$hk" ] && [ -s ` + f + ` ]; then printf 'crewlet: %s. The run was refused before Claude Code ` +
		`started.\n' "$(cat ` + f + `)" >&2; exit 1; fi` + "\n"
}
