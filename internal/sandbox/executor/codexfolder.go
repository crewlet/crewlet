package executor

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// CODEX'S OWN FOLDER, `~/.codex`, is the seat's as a person's is theirs: the AGENTS.md, skills,
// subagents, command rules and files of any other name a run writes there are in the seat's next
// one, and Codex finds each by where it lies (measured, 0.180.0). WHAT IS NOT THE SEAT'S is what
// Codex keeps there for itself, by its program's own names (testdata/codex/0.180.0/folder/home.json):
// sign-ins, databases, sessions, caches and logs. So are its skills of `~/.agents/skills`, where
// an installer keeps one for several harnesses, and what it reads where a run starts.

// codexFolder is where the set keeps Codex's folder, and where every box has it ([Paths.CodexHome]).
const codexFolder = ".codex"

// Where Codex reads skills, of the home and of the directory a run starts in alike.
const (
	codexSkillsStored  = codexFolder + "/skills"
	agentsSkillsStored = ".agents/skills"
)

// codexFolderScope holds what of the folder no other scope of Codex's does.
var codexFolderScope = memoryScope{Dir: codexFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	Folder: &memoryFolder{
		Own: []string{
			// Any name that begins with a dot: `.env`, `.credentials.json`, a lock, what it fetches.
			".*",
			// Accounts and sign-ins, the certificate of its own proxy among them.
			"auth.json", "auth.lock", "mcp-oauth-locks", "proxy", "secrets",
			// Its databases, each under a number its schema moves. A person's `state_machine.md` is none.
			"agent_message_board_[0-9]*", "db-backups", "goals_[0-9]*", "logs_[0-9]*", "memories", "memories_[0-9]*",
			"memories_v[0-9]*", "message_board_*", "queue_[0-9]*", "rollout-images", "state_[0-9]*",
			"thread_history_[0-9]*", "turn_metadata_[0-9]*",
			// Sessions, and what one keeps beside its record.
			"archived_sessions", "attachments", "external_agent_session_imports.json", "generated_images", "history.jsonl",
			"hook_outputs", "rollout-migrations", "session_index.jsonl*", "sessions", "shell_snapshots",
			"thread-writer-locks", "visualization-viewers", "visualizations",
			// Caches, logs, counts and the state of the machine.
			"app-server-control", "app-server-daemon", "cache", "cloud-config-bundle-cache.json", "cloud-pins-*", "feedback",
			"installation_id", "ipc", "log", "managed-config-*", "mention_usage.json", "models_cache.json",
			"organization-message-dismissals*", "packages", "slash_command_usage.json", "tmp",
			"tui-thread-reference-capabilities", "version.json", "worktrees",
			// What its configuration has it fetch.
			"plugins",
			// How a run is started, and where its commands run: one Codex can't read ends every
			// start. The run's script holds the first (homehold.go).
			"config.toml", "config.toml" + heldShared + "*", "environments.toml",
			"**/__pycache__", "skills" + heldShared + "*",
			// A settings text kept beside its file is for whoever looks at it, and nothing Codex wrote.
			"**/*" + heldAside + "*",
		},
		Trees:        fetchedTrees,
		Instructions: codexInstructions,
	}}

// codexDotNames are the ones of the folder's that begin with a dot which are Codex's own.
var codexDotNames = []string{".codex-viewers", ".credentials.json", ".env", ".hook-trust", ".sandbox*", ".tmp"}

// codexInstructions are the names Codex reads one file of a directory's instructions by, the first
// that holds any.
var codexInstructions = []string{"AGENTS.override.md", "AGENTS.md"}

// codexSkills is the scope of the skills in dir, each a directory the set keeps as one entry. Codex
// writes its own again at each start.
//
// SHARED WITH THE RUN'S REPOSITORIES, whose skills its script copies into the home's as
// `<repository>:<skill>` and takes out again: known by their lists (checkoutcopies.go), they are
// nobody's here.
func codexSkills(dir string) memoryScope {
	return memoryScope{Dir: dir, Kind: executorkeep.FileSkill, Shared: true,
		Folder: &memoryFolder{Own: []string{".system", "**/__pycache__"}, Trees: fetchedTrees, Links: true}}
}

// codexMemoryScopes are Codex's carried scopes: its skills, what it reads of the directory a run
// starts in though nobody trusted that, where it is no repository's checkout
// ([memoryScope.WorkspaceRepo]), and then the folder around the first.
var codexMemoryScopes = func() []memoryScope {
	scopes := []memoryScope{codexSkills(codexSkillsStored), codexSkills(agentsSkillsStored)}
	for _, dir := range []string{codexSkillsStored, agentsSkillsStored} {
		work := codexSkills(path.Join(sandbox.WorkspaceSubdir, dir))
		work.WorkspaceRepo = true
		scopes = append(scopes, work)
	}
	for _, name := range codexInstructions {
		scopes = append(scopes, memoryScope{Dir: path.Join(sandbox.WorkspaceSubdir, name), Kind: executorkeep.FileInstructions,
			File: true, Shared: true, WorkspaceRepo: true})
	}
	return append(scopes, codexFolderScope)
}()

// codexStartInstructions reports whether files, a seat's stored set, hold instructions Codex reads
// in the directory a run starts in.
func codexStartInstructions(files []sandbox.HarnessMemoryFile) bool {
	return slices.ContainsFunc(files, func(f sandbox.HarnessMemoryFile) bool {
		dir, name := path.Split(f.Path)
		return path.Clean(dir) == sandbox.WorkspaceSubdir && slices.Contains(codexInstructions, name)
	})
}

// codexSkillName is the name Codex lists a skill by (read, skills/src/parser.rs at rust-v0.180.0):
// its header's `name`, each run of white space one space, the directory's where that is empty.
func codexSkillName(content, dir string) string {
	return strings.Join(strings.Fields(frontmatterSkillName(content, dir)), " ")
}

// codexReserved reports whether name is one the launch's own skills go by ([sandbox.Skill.Listed]).
func codexReserved(name string) bool { return strings.HasPrefix(name, sandbox.SkillNamespace+":") }

// codexRulesWait bounds asking Codex about the rules files a run changed, which the seat's next
// turn waits for: it answers of one in a tenth of a second (measured, 0.180.0).
const codexRulesWait = 20 * time.Second

// codexFaults is each of files, by stored path, that box's Codex can't read as command rules
// ([memoryStore.Faults]). ONE COSTS EVERY RULE, the box's setup's too, which only the run's
// stream says (measured, 0.180.0): kept, it would start each later run without a guard its
// company put in the image. Codex says it of a file by itself (`execpolicy check`), running
// nothing.
func codexFaults(ctx context.Context, box sandbox.Sandbox, paths Paths, files []string) ([]string, error) {
	rules := slices.DeleteFunc(slices.Clone(files), func(p string) bool {
		return path.Dir(p) != codexFolder+"/rules" || path.Ext(p) != ".rules"
	})
	if len(rules) == 0 {
		return nil, nil
	}
	ask := "PATH=" + shellword.Quote(paths.BinDir()) + `:"$PATH"; export PATH; for f in ` + shellQuoteAll(under(paths.Home, rules)) +
		`; do codex execpolicy check --rules "$f" -- true < /dev/null > /dev/null 2>&1; echo "$?"; done`
	res, err := box.Exec(ctx, shellword.Login(ask), sandbox.ExecOptions{TimeoutSec: codexRulesWait.Seconds()})
	if err != nil {
		return nil, fmt.Errorf("executor: asking Codex about the seat's command rules: %w", err)
	}
	said, _ := shellword.LoginSaid(res.Stdout)
	codes := strings.Fields(said)
	var faults, unsaid []string
	for i, p := range rules {
		switch {
		case i < len(codes) && codes[i] == "0":
		case i < len(codes) && codes[i] == "1":
			faults = append(faults, p)
		default:
			unsaid = append(unsaid, p)
		}
	}
	if len(unsaid) > 0 {
		return faults, fmt.Errorf("executor: Codex did not say whether it can read the command rules %s: exit %d: %s",
			strings.Join(unsaid, ", "), res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	return faults, nil
}
