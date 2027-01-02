package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// OPENCODE'S OWN FOLDERS are the seat's as a person's are theirs: the agents, commands, skills, themes,
// plugins, AGENTS.md and files of any other name a run writes in `~/.config/opencode` or `~/.opencode`, or
// in the `.opencode` of the directory it starts in, are in the seat's next one, and OpenCode finds each by
// where it lies (measured, 2.3.2 and 2.7.0). So are the skills it reads beside them, of `.agents/skills` and
// `.claude/skills`, the instructions of the home and of that directory, and the settings of them all, a setting at
// a time ([openCodeSettingsStored]). WHAT IS NOT THE SEAT'S is what OpenCode keeps there for itself, by its
// program's own names (testdata/opencode/2.7.0/folder/home.json), and no repository's checkout is.
//
// ONLY A PLUGIN OR AN AGENT FILE CAN STOP A LATER RUN, or take from it what its launch gives it, and a directory in the
// place of a settings file ([openCodeFaults]): any other file there that OpenCode can't read costs itself alone
// (measured, both).

// Where the set keeps OpenCode's folders, and where every box has them: the global one, the home's other one,
// and the one of the directory a run starts in. A box whose login profile sets XDG_CONFIG_HOME has the first
// elsewhere, where nothing of it is the seat's.
const (
	openCodeFolder     = ".config/opencode"
	openCodeHomeFolder = ".opencode"
	openCodeWorkFolder = sandbox.WorkspaceSubdir + "/" + openCodeHomeFolder
)

// openCodeCopies are the files 2.7.0 writes beside one its tools write or edit, moved into its place, which a
// killed run leaves (read, core/src/file-mutation.ts; 2.3.2 makes none).
const openCodeCopies = "**/.opencode-copy-*"

// openCodeSkills is the scope of the skills in dir, each a directory the set keeps as one entry.
func openCodeSkills(dir string) memoryScope {
	return memoryScope{Dir: dir, Kind: executorkeep.FileSkill, Shared: true,
		WorkspaceRepo: strings.HasPrefix(dir, sandbox.WorkspaceSubdir+"/"),
		Folder:        &memoryFolder{Own: []string{openCodeCopies, "**/__pycache__"}, Trees: fetchedTrees, Links: true}}
}

// openCodeFolderScope holds what of the folder at dir no other scope does. Its OWN are the names the program
// keeps there for itself, own beside those of every one of the three: any that begins with a dot, and what it
// writes a settings file through.
func openCodeFolderScope(dir string, own []string, instructions ...string) memoryScope {
	return memoryScope{Dir: dir, Kind: executorkeep.FileConfig, Shared: true, Around: true,
		WorkspaceRepo: strings.HasPrefix(dir, sandbox.WorkspaceSubdir+"/"),
		Folder: &memoryFolder{
			Own: slices.Concat([]string{".*", "opencode.json.tmp", "opencode.jsonc.tmp", openCodeCopies,
				"**/__pycache__"}, own),
			Trees:        fetchedTrees,
			Instructions: instructions,
		}}
}

// openCodeScopes are what is carried of OpenCode's folders, the folders around the others last. Its
// instructions lie outside all three but one: it reads AGENTS.md, or CLAUDE.md where there is none, of the
// directory a run starts in and of the home above it, and `~/.claude/CLAUDE.md` where the global AGENTS.md is
// missing (measured, both).
var openCodeScopes = func() []memoryScope {
	var scopes []memoryScope
	for _, dir := range []string{openCodeFolder, openCodeHomeFolder, openCodeWorkFolder} {
		scopes = append(scopes, openCodeSkills(dir+"/skills"), openCodeSkills(dir+"/skill"))
	}
	for _, dir := range []string{agentsSkillsStored, claudeFolder + "/skills"} {
		scopes = append(scopes, openCodeSkills(dir), openCodeSkills(path.Join(sandbox.WorkspaceSubdir, dir)))
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		scopes = append(scopes, workspaceFile(name, executorkeep.FileInstructions), homeFile(name, executorkeep.FileInstructions))
	}
	for _, name := range openCodeSettingsNames {
		scopes = append(scopes, workspaceFile(name, executorkeep.FileConfig), homeFile(name, executorkeep.FileConfig))
	}
	return append(scopes, homeFile(claudeFolder+"/CLAUDE.md", executorkeep.FileInstructions),
		// What its agents keep there for themselves (opencodepass.go).
		memoryScope{Dir: openCodeFiles, Kind: executorkeep.FileMemory, Shared: true,
			Folder: &memoryFolder{Own: []string{openCodeCopies, "**/__pycache__"}, Trees: fetchedTrees}},
		// Its server's record, with a password, and what it writes its screen's settings through.
		openCodeFolderScope(openCodeFolder, []string{"service.json*", "service-*", "cli.json.*"}, "AGENTS.md"),
		// What its installer puts there, and the plans its plan agent writes.
		openCodeFolderScope(openCodeHomeFolder, []string{"bin", "plan"}),
		openCodeFolderScope(openCodeWorkFolder, nil))
}()

// openCodeSkillName is the name OpenCode knows a skill by: its directory's, whatever its header says (measured,
// both).
func openCodeSkillName(_, dir string) string { return dir }

// openCodeReserved reports whether name is one the launch's own skills go by ([sandbox.Skill.Listed]), under
// which OpenCode lists the launch's alone (measured, both).
func openCodeReserved(name string) bool { return strings.HasPrefix(name, sandbox.SkillNamespace+":") }

// openCodeCode is how the name of a file ends that a plugin may be made of.
var openCodeCode = []string{".js", ".ts", ".mjs", ".cjs", ".mts", ".cts", ".jsx", ".tsx"}

// openCodeProjects holds a folder of OpenCode's for each project a person keeps something of their own for, named by
// the project's id. OpenCode loads it over the `.opencode` of a run that starts in that project's checkout, where an
// experimental setting of theirs asks for it (read, 2.7.0's core/src/config.ts; 2.3.2 has none).
const openCodeProjects = openCodeFolder + "/project"

// openCodeFolderOf is the folder OpenCode loads from that the file at p, a path of the set's, is in, and p's path in
// it; "" for one in none.
func openCodeFolderOf(p string) (folder, rel string) {
	if in, its := strings.CutPrefix(p, openCodeProjects+"/"); its {
		if project, below, deeper := strings.Cut(in, "/"); deeper {
			return path.Join(openCodeProjects, project), below
		}
	}
	for _, folder = range []string{openCodeFolder, openCodeHomeFolder, openCodeWorkFolder} {
		if in, its := strings.CutPrefix(p, folder+"/"); its {
			return folder, in
		}
	}
	return "", ""
}

// openCodePart is the plugin or the agent file of OpenCode's folders that the file at p, a path of the set's, is
// or belongs to: a plugin is a directory of any name, or a file whose name ends in `.js` or `.ts`. aside says
// that p is code beside them, which a plugin may import.
func openCodePart(p string) (part string, aside bool) {
	folder, rel := openCodeFolderOf(p)
	if folder == "" {
		return "", false
	}
	switch kind, rest, _ := strings.Cut(rel, "/"); kind {
	case "plugin", "plugins":
		name, _, within := strings.Cut(rest, "/")
		if ext := path.Ext(name); within || ext == ".js" || ext == ".ts" {
			return path.Join(folder, kind, name), false
		}
	case "agent", "agents", "mode", "modes":
		if path.Ext(rest) == ".md" {
			return p, false
		}
		return "", false
	case "command", "commands", "skill", "skills", "theme", "themes":
		return "", false
	}
	return "", slices.Contains(openCodeCode, path.Ext(p))
}

// openCodeFaultsShare is the share of what is left of a take's time that its questions may have together: one half,
// three minutes of a whole one's six, since the rest is read and kept in what they leave. A plugin that never finishes
// its setup holds each question it is in for [openCodeStartedWait], twice where others changed beside it.
const openCodeFaultsShare = 2

// openCodeInSettings reports whether the file at p, a path of the set's, is in a directory that stands where OpenCode
// reads a settings file: there it answers no session's request (measured, both).
func openCodeInSettings(p string) bool {
	_, rel := openCodeFolderOf(p)
	name, _, within := strings.Cut(rel, "/")
	return within && slices.Contains(openCodeSettingsNames, name)
}

// openCodeFaults is which of files, those of a seat's set that a turn changed, would stop a later run or take from
// it what its launch gives it ([memoryStore.Faults]): a launch's own question ([openCodeAsked]) and its own
// judgement, so nothing is kept that a launch would refuse for it. OPENCODE NAMES NO PLUGIN IT WAITS FOR, so the box
// is asked as the run left it, and only where that finds a fault about each part alone. One file a plugin may
// import has every plugin of the box asked about.
func openCodeFaults(ctx context.Context, box sandbox.Sandbox, paths Paths,
	files []string) (map[string]executorkeep.LeftOutReason, error) {

	return openCodeFaultsAt(ctx, box, paths, files, openCodeAskedTimes())
}

// openCodeFaultsAt is [openCodeFaults], each question at times.
func openCodeFaultsAt(ctx context.Context, box sandbox.Sandbox, paths Paths, files []string,
	times openCodeTimes) (map[string]executorkeep.LeftOutReason, error) {

	faults := map[string]executorkeep.LeftOutReason{}
	parts, asides := map[string][]string{}, []string(nil) // the changed files of each
	for _, p := range files {
		if part, aside := openCodePart(p); openCodeInSettings(p) {
			faults[p] = executorkeep.LeftInvalid
		} else if part != "" {
			parts[part] = append(parts[part], p)
		} else if aside {
			asides = append(asides, p)
		}
	}
	if len(parts)+len(asides) == 0 {
		return faults, nil
	}
	ctx, cancel := openCodeTakeShare(ctx)
	defer cancel()
	ask := slices.Sorted(maps.Keys(parts))
	if len(ask) > 1 || len(asides) > 0 {
		home, left, err := openCodeWouldStop(ctx, box, paths, openCodeQuestion{times: times})
		switch {
		case left != "":
			for _, at := range openCodeLocal(home, err) {
				rel, _ := strings.CutPrefix(at, paths.Home+"/")
				if part, _ := openCodePart(rel); len(asides) > 0 && part != "" && !slices.Contains(ask, part) {
					ask = append(ask, part)
				}
			}
		case err != nil:
			return faults, err
		default: // but for a project's own, which a start elsewhere loads none of
			ask = slices.DeleteFunc(ask, func(part string) bool { return !strings.HasPrefix(part, openCodeProjects+"/") })
		}
	}
	for _, part := range ask {
		_, left, err := openCodeWouldStop(ctx, box, paths, openCodeQuestion{times: times, before: openCodeAlone(paths, part)})
		if left == "" && err != nil {
			return faults, err
		}
		if left == "" {
			continue
		}
		log.WarnContext(ctx, "opencode_file_refused", "sandbox_id", box.ID(), "file", part, "why", left, "error", err)
		changed := parts[part]
		if len(changed) == 0 {
			changed = asides // the plugin itself stands as a launch last took it
		}
		for _, p := range changed {
			faults[p] = left
		}
	}
	return faults, nil
}

// openCodeTakeShare is ctx, a take's, with the share of its time that what it asks OpenCode of one thing may have.
func openCodeTakeShare(ctx context.Context) (context.Context, context.CancelFunc) {
	if due, bounded := ctx.Deadline(); bounded {
		return context.WithTimeout(ctx, time.Until(due)/openCodeFaultsShare)
	}
	return ctx, func() {}
}

// openCodeWouldStop asks box's OpenCode q and judges what it brings as a launch does: why what brings that is not kept, with
// what a launch would say, "" where a launch would start, and with an error where the box did not say.
func openCodeWouldStop(ctx context.Context, box sandbox.Sandbox, paths Paths,
	q openCodeQuestion) (home openCodeHome, left executorkeep.LeftOutReason, err error) {

	home, err = q.ask(ctx, box, paths)
	if stopped, is := errors.AsType[openCodeStopped](err); is {
		return home, stopped.left, err
	}
	if err != nil {
		return home, "", err
	}
	if err = openCodePolicy(home, openCodeAnyRun(paths, home)); err == nil && home.steps > 0 {
		err = fmt.Errorf("executor: the box's OpenCode gives the agent a run is %s at most, which would cut each later run "+
			"short", words.Count(home.steps, "request", "requests"))
	}
	if err != nil {
		return home, executorkeep.LeftOverrules, err
	}
	return home, "", nil
}

// openCodeLocal is the plugins of the box's folders by what it answered a question: home, or err, why none works there.
func openCodeLocal(home openCodeHome, err error) []string {
	if stopped, is := errors.AsType[openCodeStopped](err); is {
		return stopped.plugins
	}
	var plugins []string
	for _, p := range home.plugins {
		if p.Source.Type == "local" {
			plugins = append(plugins, p.Source.Path)
		}
	}
	return plugins
}

// openCodeAloneThere is the end of the shell that leaves OpenCode nothing of the box's folders but what stands in `alone`, by
// the name OpenCode reads first of its two for the switch of a project's.
const openCodeAloneThere = `OPENCODE_CONFIG_DIR="$d/alone" OPENCODE_CONFIG_PROJECT_DISABLE=1
export OPENCODE_CONFIG_DIR OPENCODE_CONFIG_PROJECT_DISABLE
`

// openCodeAlone is that shell for part: a link to it alone, by its own name there. A plugin's imports resolve from its
// real place (measured, both).
func openCodeAlone(paths Paths, part string) string {
	_, rel := openCodeFolderOf(part)
	return fmt.Sprintf("part=%s its=%s\n", shellword.Quote(rel), shellword.Quote(paths.Home+"/"+part)) +
		`mkdir -p "$d/alone/${part%/*}" && ln -s "$its" "$d/alone/$part" || exit 70
` + openCodeAloneThere
}

// openCodeOwnPlugins are the engine's plugins a run may have, by their directories.
func openCodeOwnPlugins(paths Paths) []string {
	return []string{paths.OpenCodeToolEnvPlugin(), paths.OpenCodeOverPlugin(), paths.OpenCodeCountPlugin(),
		paths.OpenCodeSteerPlugin(), paths.OpenCodeSkillsPlugin(), paths.OpenCodeCheckoutsPlugin(), paths.OpenCodeSessionsPlugin()}
}

// openCodeAnySkill is a seat skill by a name no rule spells, which only a pattern over all of them matches.
const openCodeAnySkill = sandbox.SkillNamespace + ":\x00"

// openCodeAnyRun is what a launch may give a run that no launch is at hand for: each of the engine's plugins, its
// server with every tool one of home's rules names, and its seat skills alike. Its rules leave out those of home's
// documents, which are no file's fault.
func openCodeAnyRun(paths Paths, home openCodeHome) openCodeGiven {
	given := openCodeGiven{top: openCodeRulesOver(nil), skills: []string{openCodeAnySkill}, plugins: openCodeOwnPlugins(paths)}
	server := sandbox.MCPServer{AlwaysLoaded: true}
	for _, r := range home.rules(given.top) {
		if tool, its := strings.CutPrefix(r.Action, openCodeToolPrefix(config.ToolServerName)+"_"); its {
			server.Tools = append(server.Tools, tool)
		}
		if r.Action == "skill" && openCodeReserved(r.Resource) {
			given.skills = append(given.skills, r.Resource)
		}
	}
	given.servers = map[string]sandbox.MCPServer{config.ToolServerName: server}
	return given
}

// openCodeKept is the plugins, the agent files and the settings files of memory's, a seat's kept set, by their places
// there.
func openCodeKept(memory *sandbox.HarnessMemory) (plugins, agents, settings []string) {
	if memory == nil {
		return nil, nil, nil
	}
	for _, f := range memory.Files {
		switch part, _ := openCodePart(f.Path); {
		case slices.Contains(openCodeSettingsStored, f.Path):
			settings = append(settings, f.Path)
		case part == "":
		case part == f.Path && path.Ext(part) == ".md":
			agents = append(agents, part)
		case !slices.Contains(plugins, part):
			plugins = append(plugins, part)
		}
	}
	return plugins, agents, settings
}

// openCodeRefusal is err, why OpenCode starts no run in a box for what it brings there, with the plugins, agent files
// and settings files the seat keeps, where it has some: nobody mends those in a box.
func openCodeRefusal(req sandbox.RunRequest, err error) error {
	kept := slices.Concat(openCodeKept(req.Memory))
	if len(kept) == 0 {
		return err
	}
	return fmt.Errorf("%w; the seat keeps %s, each deleted under Memory on its Activity tab", err,
		words.AndMore(kept, openCodeKeptSaid))
}

// openCodeKeptSaid is how many of those a refusal names.
const openCodeKeptSaid = 10
