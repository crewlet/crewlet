package executor

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// COPILOT'S OWN FOLDER, `~/.copilot`, is the seat's as a person's is theirs: the instructions, agents, skills,
// hooks, extensions and files of any other name a run writes there are in the seat's next one, and Copilot finds
// each by where it lies (measured, 1.0.129). So is what it reads beside it: the skills of `.agents/skills`, and the
// agents, skills, instructions and commands of `.github`, `.claude` and the directory a run starts in. WHAT IS NOT
// THE SEAT'S is what Copilot keeps in its folder for itself, by its program's own names
// (testdata/copilot/1.0.129/folder/home.json): its sign-ins, sessions, plugins and logs. Nor is what it loads of that
// directory only once a person trusts it, which a launch never has it do: hooks, servers and settings.

// Where the set keeps Copilot's folder, and where every box has it ([Paths.CopilotHome]), and the one Copilot reads
// beside it in a directory a run starts in, and in the home above that.
const (
	copilotFolder       = ".copilot"
	copilotSkillsStored = copilotFolder + "/skills"
	copilotRepoFolder   = ".github"
)

// copilotFolderScope holds what of the folder no other scope of Copilot's does.
var copilotFolderScope = memoryScope{Dir: copilotFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	Folder: &memoryFolder{
		Own: []string{
			// Any name that begins with a dot. Each name below with a star at its end is a file's, and what Copilot
			// writes it through: `<name>.tmp.<id>`.
			".*",
			// Its sign-in and those of its servers, the folders it trusts and what a person allowed it.
			"config.json*", "mcp-oauth-config", "mcp-secrets", "permissions-config.json*",
			// Sessions, and what its screen keeps of them.
			"command-history-state.json*", "open-sessions-state.json*", "session-mention-history-state*", "session-state",
			"session-store.db*", "sidebar-sessions-state*", "sidebar-sort-mode-state.json*",
			// What it fetched of plugins and servers, with what these keep.
			"catalogue-installed-icons.json*", "installed-plugins*", "mcp-activations.json*", "mcp-config",
			"mcp-installations.json*", "mcp-remote-installation-transactions", "plugin-data", "servers",
			// The editors it is open in, its logs and its own releases.
			"ide", "logs", "pkg",
			// What holds an extension while one of its tools writes it, and the one of each box's runs
			// ([Paths.CopilotExtension]).
			"**/.source-write.lock", "extensions/" + copilotExtensionName + "-*",
			// A setting, a server or a provider a run adds lasts as long as its box.
			"lsp-config.json*", "mcp-config.json*", "providers.json*", "settings.json*",
			"**/__pycache__", "skills" + heldShared + "*",
			// A settings text kept beside its file is for whoever looks at it, and nothing Copilot wrote.
			"**/*" + heldAside + "*",
		},
		Trees:        fetchedTrees,
		Instructions: []string{"copilot-instructions.md", "instructions/**"},
	}}

// copilotSkills is the scope of the skills in dir, each a directory the set keeps as one entry. NONE UNDER A NAME THAT
// BEGINS WITH A DOT: Copilot reads no skill there, and installs one under such a name before it moves it into its place.
//
// SHARED WITH THE RUN'S REPOSITORIES, whose skills its script copies into the home's as `<repository>:<skill>` and
// takes out again: known by their lists (checkoutcopies.go), they are nobody's here.
func copilotSkills(dir string) memoryScope {
	return memoryScope{Dir: dir, Kind: executorkeep.FileSkill, Shared: true, WorkspaceRepo: inWorkspace(dir),
		Folder: &memoryFolder{Own: []string{".*", "**/__pycache__"}, Trees: fetchedTrees, Links: true}}
}

// copilotBeside is the scope of dir, a folder beside Copilot's own that it reads files of one kind of.
func copilotBeside(dir string, kind executorkeep.FileKind) memoryScope {
	return memoryScope{Dir: dir, Kind: kind, Shared: true, WorkspaceRepo: inWorkspace(dir),
		Folder: &memoryFolder{Own: []string{"**/__pycache__"}, Trees: fetchedTrees}}
}

// inWorkspace reports whether dir, a stored directory, is in the workspace.
func inWorkspace(dir string) bool { return strings.HasPrefix(dir, sandbox.WorkspaceSubdir+"/") }

// copilotScopes are what is carried of what Copilot loads, its own folder around the others last. OF THE DIRECTORY A RUN
// STARTS IN what it loads untrusted, where that is the workspace: a run that starts in a repository's checkout loads that
// repository's, and the home's own folder and `.agents/skills`. The home's `.github` it reads on its way up from a
// workspace that is no checkout (all measured, 1.0.129).
var copilotScopes = func() []memoryScope {
	scopes := []memoryScope{copilotSkills(copilotSkillsStored)}
	for _, dir := range []string{agentsSkillsStored, copilotRepoFolder + "/skills"} {
		scopes = append(scopes, copilotSkills(dir), copilotSkills(path.Join(sandbox.WorkspaceSubdir, dir)))
	}
	work := func(name string) string { return path.Join(sandbox.WorkspaceSubdir, name) }
	scopes = append(scopes, copilotSkills(work(claudeFolder+"/skills")))
	for _, dir := range []string{copilotRepoFolder + "/agents", work(copilotRepoFolder + "/agents"),
		work(claudeFolder + "/agents"), work(claudeFolder + "/commands")} {
		scopes = append(scopes, copilotBeside(dir, executorkeep.FileConfig))
	}
	for _, dir := range []string{copilotRepoFolder + "/instructions", claudeFolder + "/rules"} {
		scopes = append(scopes, copilotBeside(work(dir), executorkeep.FileInstructions))
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", copilotRepoFolder + "/copilot-instructions.md",
		claudeFolder + "/CLAUDE.md"} {
		scopes = append(scopes, workspaceFile(name, executorkeep.FileInstructions))
	}
	return append(scopes, copilotFolderScope)
}()

// copilotSkillName is the name Copilot knows a skill by (measured, 1.0.129): its header's, or the directory's where that
// names none, each run of spaces one hyphen; IN LOWER CASE, since of two whose names differ in case alone it lists one.
func copilotSkillName(content, dir string) string {
	return strings.ToLower(strings.Join(strings.Fields(frontmatterSkillName(content, dir)), "-"))
}

// copilotOneSkill is the file that makes the whole folder of skills ONE, and every other in it none, those of the run's
// repositories that a launch copies there among them (measured, 1.0.129).
const copilotOneSkill = copilotSkillsStored + "/" + executorkeep.SkillFile

// copilotFaults is which of files a take leaves out ([memoryStore.Faults]): [copilotOneSkill]. WHAT ELSE A RUN LEFT
// BROKEN COSTS ITSELF ALONE: Copilot starts without an instruction file, an agent, a skill, a hooks file or an extension
// it can't read, and one that refuses or holds a run is a person's to keep or to delete (measured, 1.0.129).
func copilotFaults(_ context.Context, _ sandbox.Sandbox, _ Paths, files []string) (map[string]executorkeep.LeftOutReason, error) {
	if !slices.Contains(files, copilotOneSkill) {
		return nil, nil
	}
	return map[string]executorkeep.LeftOutReason{copilotOneSkill: executorkeep.LeftOverrules}, nil
}
