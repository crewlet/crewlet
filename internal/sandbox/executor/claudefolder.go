package executor

import "github.com/crewlet/crewlet/internal/executorkeep"

// CLAUDE CODE'S OWN FOLDER, `~/.claude`, is the seat's as a person's is theirs: the CLAUDE.md,
// rules, subagents, commands, output styles, workflows, hooks' scripts and files of any other
// name a run writes there are in the seat's next one. WHAT IS NOT THE SEAT'S is what Claude
// Code's own cloud runner leaves out of the folder it seeds each of its sessions with
// (testdata/claude/2.1.358/folder/seeded.json): sign-ins, sessions, caches, logs and the
// state of the machine. So a box starts from what a cloud session of that seat's would.

// claudeFolder is where the set keeps Claude Code's folder, and where every box has it
// ([Paths.ClaudeConfigDir]).
const claudeFolder = ".claude"

// claudeFolderScope holds what of the folder no other scope of Claude Code's does.
var claudeFolderScope = memoryScope{Dir: claudeFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	Folder: &memoryFolder{
		Own: []string{
			// Any name that begins with a dot: `.credentials.json`, `.claude.json`, a cache, a lock.
			".*",
			// Accounts, and what is set for them.
			"antproto.json", "config.json", "hfi-auth.json", "mcp-needs-auth-cache.json", "policy-limits.json",
			"policy-limits.json.signature-iat.json", "policy-limits.json.signature.json", "policy-limits.json.stamp.json",
			"project-settings", "remote-settings-consent.json", "remote-settings.json",
			"remote-settings.json.signature-iat.json", "remote-settings.json.signature.json", "seed-admin",
			// Sessions, and what one keeps beside its record; the memories are scopes of their own.
			"agent-memory*", "backups", "bridge-spawn", "ccr-home-seed.json", "child-logs", "chrome", "computer-use.lock",
			"daemon*", "file-history", "history.jsonl", "ide", "image-cache", "jobs", "loop.md", "paste-cache", "plans",
			"projects", "remote", "remote-control", "server-sessions.json", "server.lock", "session-env", "sessions",
			"shell-snapshots", "state", "storage-v2", "tasks", "teams", "todos", "uploads",
			// Caches, logs and counts.
			"active-time.json", "api-dumps", "cache", "debug", "downloads", "feedback-bundles", "feedback/drafts",
			"gh-pr-status-cache.json", "local", "logs", "mcp-discovery-cache", "mcp-skill-archives", "startup-perf",
			"stats-cache.json", "statsig", "telemetry", "traces", "usage-data",
			// The cloud runner copies these. The first four are no files kept whole; every session
			// writes a rm-guard of its own; and Python makes the last again beside a script.
			"settings.json", "settings.local.json", "plugins", "skills", "rm-guard", "**/__pycache__",
			// What the engine keeps beside the skills it copies there of the run's repositories
			// (checkoutcopies.go), which a killed run leaves.
			"skills" + heldShared + "*",
		},
		Trees:        []string{".git", "node_modules", ".venv", "venv", "site-packages"},
		Instructions: []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "rules/**"},
	}}
