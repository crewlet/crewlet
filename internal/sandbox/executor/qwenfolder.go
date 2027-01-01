package executor

import (
	"path"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// QWEN CODE'S OWN FOLDER, `~/.qwen`, is the seat's as a person's is theirs: the QWEN.md, rules, skills,
// subagents, commands, output styles and files of any other name a run writes there are in the seat's
// next one, and Qwen Code finds each by where it lies (measured, 0.28.4 and 0.35.1). WHAT IS NOT THE
// SEAT'S is what Qwen Code keeps there for itself, by its program's own names
// (testdata/qwen/0.35.1/folder/home.json): sign-ins, sessions, caches, logs and the machine's state. Its
// skills of `~/.agents/skills`, where an installer keeps one for several harnesses, are the seat's too,
// and so is what it reads where a run starts, but in a repository's checkout.
//
// NONE OF IT BUT ITS SETTINGS AND EXTENSIONS CAN END A RUN'S START: a rule, an agent, a command, a style or a
// skill Qwen Code can't read costs a run itself alone (measured, both releases), so no take asks it about one. Its
// two settings.json are kept a setting at a time (qwenkeptsettings.go), its extensions as qwenextensions.go says.

// Where the set keeps Qwen Code's folder of the home, and where every box has it ([Paths.QwenDir]), and
// the one of the directory a run starts in.
const (
	qwenFolder     = ".qwen"
	qwenWorkFolder = sandbox.WorkspaceSubdir + "/" + qwenFolder
)

// qwenWorkSkills is where Qwen Code's skill review writes the skills it makes, each
// `auto-skill-<name>/SKILL.md`: the project skills of the directory it started in, which it lists beside
// the home's own (measured, testdata/qwen/<release>/dream). THE SEAT'S IN A REPOSITORY'S CHECKOUT TOO,
// where the rest of the folder is the repository's, and so is what the review's curator keeps beside
// them: its record of when each was used, and the skills no run used for 90 days, which it moves to an
// archive Qwen Code loads nothing from (measured, 0.28.4 and 0.35.1). It goes by a skill file's time as
// well, so a box whose files are as old as the seat's last write of them archives what a person's would.
const (
	qwenWorkSkills   = qwenWorkFolder + "/skills"
	qwenWorkCurator  = qwenWorkFolder + "/skill-curator.json"
	qwenWorkArchived = qwenWorkFolder + "/archived-skills"
)

// qwenFolderScope holds what of the home's folder no other scope of Qwen Code's does.
var qwenFolderScope = memoryScope{Dir: qwenFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	Folder: &memoryFolder{
		Own: []string{
			// Any name that begins with a dot: `.env`, a lock, a mark of its housekeeping.
			".*",
			// Accounts and sign-ins, and what a person let this machine run.
			"google_accounts.json*", "hookApprovals.json*", "hooks/skill-trust", "mcp-oauth-locks", "mcp-oauth-tokens.json*",
			"mcp-oauth-tokens-v2.json*", "mcpApprovals.json*", "oauth_creds.*", "peer-controllers.json*",
			"personal-worker.json*", "subscription_credentials.json*", "trustedFolders.json*",
			// Sessions and what one keeps beside its record, and the memory, which a run has elsewhere
			// ([qwenMemoryDir]).
			"agent-hosts", "arena", "artifacts", "audits", "autofix-anchors", "backups", "batch", "boards", "conversations",
			"file-history", "imported-project-memory", "inbox-observation-cleanup", "insights", "jobs", "memories",
			"memory-snapshots", "plans", "projects", "resources", "review-state", "scratch-workspaces", "sessions", "tasks",
			"teams", "todos", "user-memory-*", "worktrees",
			// Its services, caches, logs and counts, and the machine's state.
			"bin", "browser-use", "cache", "channels", "chrome-bridge", "cpu-profiles", "daemon", "daemon-links.json*",
			"daemon-model-health-baseline.json*", "debug", "desktop-relay", "ide", "installation_id", "live", "log", "logs",
			"managed-local", "managed-local-team", "managed-runtime", "model-registry.json*", "mods", "omni", "sandbox",
			"serve", "session-start-perf", "source.json", "startup-perf", "tip_history.json*", "tmp", "updates", "usage",
			"usage_record.jsonl*",
			// What it makes again at each start of the language it is set to, and Python beside a script.
			"output-language.md*", "**/__pycache__",
			// Its copies of its settings, and its state of the extensions, those a directory declares among it.
			"settings.json.*", "extension-store", "extension-versions",
			// What the engine keeps beside the skills it copies there of the run's repositories
			// (checkoutcopies.go), which a killed run leaves.
			"skills" + heldShared + "*",
		},
		Trees:        fetchedTrees,
		Instructions: []string{"QWEN.md", "AGENTS.md", "rules/**"},
	}}

// qwenWorkFolderScope holds what no other scope does of the folder where a run starts. Its OWN are the
// names its program keeps there for itself (testdata/qwen/0.35.1/folder/project.json), with what a killed
// run leaves beside the memory's and the curator's state and what it declares, and its copies of its settings.
var qwenWorkFolderScope = memoryScope{Dir: qwenWorkFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	WorkspaceRepo: true,
	Folder: &memoryFolder{
		Own: []string{".*", "batch", "cache", "generated-images", "omni", "pending-skills", "review-cache", "review-leases",
			"reviews", "sandbox.venv", "tmp", "worktrees",
			"consolidation.lock", "dream-baseline.json*", "extract-cursor.json*", "meta.json*", "skill-curator.*",
			"settings.json.*", "extensions.json.*", "**/__pycache__"},
		Trees:        fetchedTrees,
		Instructions: []string{"output-language.md", "rules/**"},
	}}

// qwenSkills is the scope of the skills in dir, each a directory the set keeps as one entry. One whose
// name begins with a dot is a skill like any other (measured, both releases).
//
// THE HOME'S IS SHARED WITH THE RUN'S REPOSITORIES, whose skills its script copies there as
// `<repository>-<skill>` and takes out again: known by their lists (checkoutcopies.go), they are nobody's
// here.
func qwenSkills(dir string) memoryScope {
	return memoryScope{Dir: dir, Kind: executorkeep.FileSkill, Shared: true,
		Folder: &memoryFolder{Own: []string{"**/__pycache__"}, Trees: fetchedTrees, Links: true}}
}

// qwenFolderScopes are what is carried of both folders, of the skills beside the home's and of the
// directory a run starts in, the folders around the others last.
var qwenFolderScopes = func() []memoryScope {
	shared, archived := qwenSkills(path.Join(sandbox.WorkspaceSubdir, agentsSkillsStored)), qwenSkills(qwenWorkArchived)
	shared.WorkspaceRepo = true
	archived.Folder.Links = false // it loads nothing from there
	return []memoryScope{qwenSkills(qwenWorkSkills), archived,
		{Dir: qwenWorkCurator, Kind: executorkeep.FileMemory, File: true, Shared: true},
		qwenSkills(qwenFolder + "/skills"), qwenSkills(agentsSkillsStored), shared, qwenExtensionsScope,
		workspaceFile("QWEN.md", executorkeep.FileInstructions), workspaceFile("AGENTS.md", executorkeep.FileInstructions),
		homeFile("QWEN.md", executorkeep.FileInstructions), homeFile("AGENTS.md", executorkeep.FileInstructions),
		workspaceFile(claudeHomeServersStored, executorkeep.FileConfig), qwenWorkFolderScope, qwenFolderScope}
}()
