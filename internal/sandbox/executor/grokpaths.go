package executor

// GrokHome is Grok Build's own directory in the box home, which it reads its
// settings from and keeps its sessions under. GROK_HOME is unset for the
// harness ([grokSwitchesOff]), so this is the one place it looks.
func (p Paths) GrokHome() string { return p.Home + "/.grok" }

// GrokConfig is the run's settings file, the box's own with the run's tables
// laid in by every run ([grokMergeConfig]); GrokConfigFresh is a fresh
// session's, wired to the job's other token, which the script lays over it
// where it starts one.
func (p Paths) GrokConfig() string { return p.GrokHome() + "/config.toml" }

// GrokConfigBox is the box's own ~/.grok/config.toml as it stood before a Grok
// Build run wrote it, held ([holdHomeAt]) and the run's settings started from
// until the run, or the next run's clear, puts it back ([grokPutBackConfig]).
func (p Paths) GrokConfigBox() string { return p.WorkDir() + "/grok-config-box.toml" }

// GrokConfigOurs is the names the run's servers stand under in
// [Paths.GrokConfig], one a line, then its rules directory, which the guard
// holds Grok to ([grokGuard]).
func (p Paths) GrokConfigOurs() string { return p.WorkDir() + "/grok-config-ours" }

// GrokConfigFresh is [Paths.GrokConfig] for a session a continuing run's script
// starts of its own ([grokSessionGate]).
func (p Paths) GrokConfigFresh() string { return p.WorkDir() + "/grok-config-fresh.toml" }

// GrokMemoryTemp is where a launch records that Grok Build starts in a
// temporary directory, where it keeps its memory off ([grokTempStart]):
// "temp" where it is, empty where not.
func (p Paths) GrokMemoryTemp() string { return p.WorkDir() + "/grok-memory-temp" }

// GrokSessions is the directory Grok Build keeps every session under, one
// directory each, a subagent's beside its parent's: whatever directory the run
// started in, a session resumes from here (measured on 2.0.15).
func (p Paths) GrokSessions() string { return p.GrokHome() + "/agent-host/sessions" }

// GrokProjects is the directory Grok Build files its transcripts under, one
// directory per working directory: `<slug>/agent-transcripts/<session>/
// subagents/<child>.jsonl` names each subagent a session started
// ([grokPackAt]).
func (p Paths) GrokProjects() string { return p.GrokHome() + "/agent-host/projects" }

// GrokDaemonLogs is where Grok Build's agent host writes a log per process,
// each answered request's usage among its lines ([grokUsagePrefix]).
func (p Paths) GrokDaemonLogs() string { return p.GrokHome() + "/agent-host/daemon-logs" }

// GrokDaemonStart is each daemon log's size and name as a Grok Build run
// began, a line each ([grokRunStart]), for its spend and count, and
// [Paths.GrokLog]'s, for its Stop hook.
func (p Paths) GrokDaemonStart() string { return p.WorkDir() + "/grok-daemon-start" }

// GrokLog is Grok's own log, a line an event, each naming its session: its
// `agent-host live turn` lines say how the main agent's turns went, and others
// which end of its background work Grok has told it of (internal/notehelper's
// grokNotices).
func (p Paths) GrokLog() string { return p.GrokHome() + "/logs/unified.jsonl" }

// GrokSkills is where a Grok Build run's own skills are written, one directory
// each, named as listed (`crewlet:<name>`): the box home's `.grok/skills`,
// which Grok lists by each file's absolute path (measured on 2.0.15).
func (p Paths) GrokSkills() string { return p.GrokHome() + "/skills" }

// GrokRules is the directory holding the run's standing instructions, one
// rule file ([grokRuleFile]), which the run's settings name as an extra rule
// directory ([grokConfig]); GrokRulesFresh is a fresh session's, naming that
// session's servers, which the script moves over it where it starts one.
func (p Paths) GrokRules() string { return p.WorkDir() + "/grok-rules" }

// GrokRulesFresh is [Paths.GrokRules] for a session a continuing run's script
// starts of its own ([grokSessionGate]).
func (p Paths) GrokRulesFresh() string { return p.WorkDir() + "/grok-rules-fresh" }

// GrokHelper is grok_helper.mjs, which a run's script runs on the node Grok
// Build's runtime ships ([grokNode]).
func (p Paths) GrokHelper() string { return p.WorkDir() + "/grok_helper.mjs" }

// GrokRecord is the main session's record as the helper exports it, one
// message a line, which the script adds to the stream ([grokMainRecord]) and
// a receipt reading reads ([Grok.readMainThread]).
func (p Paths) GrokRecord() string { return p.WorkDir() + "/grok-record.jsonl" }

// GrokTakeConfig is the note helper's take config ([grokTake]), which every
// hook of the run reads; GrokTakeConfigFresh is a fresh session's.
func (p Paths) GrokTakeConfig() string { return p.WorkDir() + "/grok-take.json" }

// GrokTakeConfigFresh is [Paths.GrokTakeConfig] for a session a continuing run's
// script starts of its own.
func (p Paths) GrokTakeConfigFresh() string { return p.WorkDir() + "/grok-take-fresh.json" }

// GrokThread is the file a run's script writes its main session's id to once
// its gate has named it, which a note hook reads so that a subagent's firing
// takes nothing ([grokHooks]).
func (p Paths) GrokThread() string { return p.WorkDir() + "/grok-thread" }

// GrokSaid holds the last words of the main agent's latest turn before the engine ended
// the run, a JSON string, kept by its Stop hook ([grokSaidLine]).
func (p Paths) GrokSaid() string { return p.WorkDir() + "/grok-said" }

// GrokHookIDs is the ids Grok Build gives the run's contract hooks (notes,
// skill loads), one a line, as `~/.grok/disabled-hooks` names them
// ([grokMergeConfig]), which the guard reads ([grokGuard]).
func (p Paths) GrokHookIDs() string { return p.WorkDir() + "/grok-hook-ids" }

// GrokNestedHookID is the id Grok Build gives the run's nested hook
// ([grokNestedHook]), whose being switched off refuses nothing ([grokGuard]).
func (p Paths) GrokNestedHookID() string { return p.WorkDir() + "/grok-nested-hook-id" }

// GrokDisabledHooks is the box home's list of the hooks Grok Build skips, one
// id a line ([grokGuard]).
func (p Paths) GrokDisabledHooks() string { return p.GrokHome() + "/disabled-hooks" }

// GrokNoteHelper is the note helper's build for the box (internal/notehelper),
// written at each launch of a run wired to its notes or skills.
func (p Paths) GrokNoteHelper() string { return p.WorkDir() + "/grok-notehelper" }
