package executor

import (
	"path"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT A RUN WRITES FOR ITSELF IN THE DIRECTORY IT STARTS IN is the seat's too: Claude Code keeps an
// agent, a skill or a hook there by default, where a person's project lasts and a box's workspace goes
// with the box. So its `.claude`, `.mcp.json` and instructions there are carried as those of its home are
// (claudefolder.go, claudekeptsettings.go, claudeservers.go).
//
// NOT WHERE THE WORKSPACE IS A REPOSITORY'S CHECKOUT: they are that repository's then, as in a session of
// Claude Code's own cloud ([memoryScope.WorkspaceRepo]). A run that starts in a checkout below the
// workspace has the instructions, rules and servers of these alone (measured, 2.1.358).

// claudeWorkFolder is where the set keeps that directory's `.claude`, and where every box has it.
const claudeWorkFolder = sandbox.WorkspaceSubdir + "/" + claudeFolder

// Where the set keeps the settings and the servers of that directory.
const (
	claudeWorkSettingsStored      = claudeWorkFolder + "/settings.json"
	claudeWorkLocalSettingsStored = claudeWorkFolder + "/settings.local.json"
	claudeWorkServersStored       = sandbox.WorkspaceSubdir + "/.mcp.json"
)

// claudeWorkFolderScope holds what of that `.claude` no other scope does. Its OWN are the names Claude
// Code has git ignore in a project, which it keeps there for itself (its program's list, 2.1.358:
// testdata/claude/2.1.358/folder/project.json), a schedule among them that no later run is to fire
// unasked; and what Python makes again beside a script.
var claudeWorkFolderScope = memoryScope{Dir: claudeWorkFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	WorkspaceRepo: true,
	Folder: &memoryFolder{
		Own: []string{"agent-memory*", "agent-registry.json", "checkpoints", "first-run", "mailbox", "routines/.state",
			"scheduled_tasks.json", "scheduled_tasks.lock", "worktrees", "**/__pycache__"},
		Trees:        fetchedTrees,
		Instructions: claudeFolderScope.Folder.Instructions,
	}}

// claudeWorkScopes are the scopes of that directory but the one around others: its skills, as the home's
// are kept, and the files beside its `.claude`.
var claudeWorkScopes = []memoryScope{
	{Dir: claudeWorkFolder + "/skills", Kind: executorkeep.FileSkill, Shared: true, WorkspaceRepo: true, Folder: claudeSkillsScope.Folder},
	claudeWorkFile("CLAUDE.md", executorkeep.FileInstructions),
	claudeWorkFile("CLAUDE.local.md", executorkeep.FileInstructions),
	claudeWorkFile("AGENTS.md", executorkeep.FileInstructions),
	claudeWorkFile(path.Base(claudeWorkServersStored), executorkeep.FileConfig),
}

// claudeWorkFile is the scope of the one file name of that directory.
func claudeWorkFile(name string, kind executorkeep.FileKind) memoryScope {
	return memoryScope{Dir: path.Join(sandbox.WorkspaceSubdir, name), Kind: kind, File: true, Shared: true, WorkspaceRepo: true}
}
