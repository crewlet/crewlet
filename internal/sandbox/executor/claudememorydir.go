package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// Claude Code's memory directories, as 2.1.330 places them (read, the binary;
// measured, testdata/claudememorydir/measured.jsonl): the auto memory, moved by
// autoMemoryDirectory or CLAUDE_COWORK_MEMORY_PATH_OVERRIDE; the user's agent
// memory, under CLAUDE_CODE_REMOTE_MEMORY_DIR where set; and the start
// directory's project and local agent memory, the local one under the remote
// directory where set. Each is stored at the directory
// a box holds it in by default, so a seat's memory follows it into a box that
// places it anywhere else.
const (
	claudeAutoMemoryStored   = ".claude/projects/" + claudeProjectDir + "/memory"
	claudeUserAgentStored    = ".claude/" + claudeAgentMemory
	claudeProjectAgentStored = sandbox.WorkspaceSubdir + "/.claude/" + claudeAgentMemory
	claudeLocalAgentStored   = sandbox.WorkspaceSubdir + "/.claude/" + claudeLocalAgentMemory
)

// The names Claude Code gives its agent memory's directories, the user's and
// project's and the local one, in a configuration directory, a start
// directory's `.claude` or a remote memory directory's project.
const (
	claudeAgentMemory      = "agent-memory"
	claudeLocalAgentMemory = "agent-memory-local"
)

// The variables Claude Code places its memory by, as the run's environment
// and its settings' `env` set them.
const (
	claudeMemoryOverride = "CLAUDE_COWORK_MEMORY_PATH_OVERRIDE"
	claudeRemoteMemory   = "CLAUDE_CODE_REMOTE_MEMORY_DIR"
	claudeProjectDirName = "CLAUDE_CODE_PROJECT_DIR_NAME"
	claudeConfigDirName  = "CLAUDE_CONFIG_DIR"
	claudeMemorySetting  = "autoMemoryDirectory" // a settings file's
)

// claudeMovedMemory is where a launch has Claude Code keep its auto memory, under
// the box's home, where the default directory really lies outside it
// ([memoryStore.Move]).
const claudeMovedMemory = ".crewlet-claude-memory"

// claudeProjectDirNameFloor is the oldest release that reads
// CLAUDE_CODE_PROJECT_DIR_NAME ([claudeProjectDir]); below it the auto memory's
// project directory is the start directory's key ([claudeProjectKey]).
const claudeProjectDirNameFloor = "2.1.234"

// claudeMemoryReads is what a Claude Code launch reads to place its memory:
// its release, the variables above and HOME, and every settings file that may
// set autoMemoryDirectory or an `env` moving one, lowest first: the home's, the
// start directory's shared and local files, then the managed ones. The run's
// own `--settings` sets neither.
var claudeMemoryReads = memoryReads{
	Version: ClaudeCode{}.VersionCommand(),
	Env:     []string{"HOME", claudeConfigDirName, claudeMemoryOverride, claudeRemoteMemory, claudeProjectDirName},
	Settings: func(p Paths) []memorySettingsFile {
		files := []memorySettingsFile{{Path: p.ClaudeConfigDir() + "/settings.json"},
			{Path: ".claude/settings.json", InStart: true}, {Path: ".claude/settings.local.json", InStart: true}}
		for _, m := range claudeManagedSettings {
			files = append(files, memorySettingsFile{Path: m})
		}
		return files
	},
}

// claudeMemorySources is the settings Claude Code reads autoMemoryDirectory
// from, highest first, as facts holds them: the managed ones (each drop-in
// over the base file, in name order), then the start directory's local and
// shared files, then the home's. The first that sets it decides, valid or not.
func claudeMemorySources(f memoryFacts) [][]byte {
	managed := claudeManagedFiles(f)
	slices.Reverse(managed)
	return append(managed, f.Settings[f.Realpath+"/.claude/settings.local.json"],
		f.Settings[f.Realpath+"/.claude/settings.json"], f.Settings[f.Paths.ClaudeConfigDir()+"/settings.json"])
}

// claudeManagedFiles is the managed settings facts holds, lowest first: the
// base file, then each drop-in in name order.
func claudeManagedFiles(f memoryFacts) [][]byte {
	base, dropins := claudeManagedSettings[0], path.Dir(claudeManagedSettings[1])
	out := [][]byte{f.Settings[base]}
	var names []string
	for p := range f.Settings {
		if path.Dir(p) == dropins && strings.HasSuffix(p, ".json") {
			names = append(names, p)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		out = append(out, f.Settings[n])
	}
	return out
}

// claudeMemoryEnv is the run's environment as Claude Code places its memory
// by: the launch's, with the `env` of the home's settings and then the managed
// ones over it for the two variables a settings `env` moves. Measured: the
// start directory's files move nothing by `env`, nor does any file move
// CLAUDE_CODE_PROJECT_DIR_NAME; the managed files' `env` is over the home's,
// and a later drop-in's over an earlier one's.
func claudeMemoryEnv(f memoryFacts) map[string]string {
	set := settingsEnv(map[string]string{},
		append([][]byte{f.Settings[f.Paths.ClaudeConfigDir()+"/settings.json"]}, claudeManagedFiles(f)...)...)
	env := maps.Clone(f.Env)
	for _, name := range []string{claudeMemoryOverride, claudeRemoteMemory} {
		if v, ok := set[name]; ok {
			env[name] = v
		}
	}
	return env
}

// claudeAutoMemoryDir is where Claude Code keeps a box's auto memory, an
// absolute path: the override where it is a valid one; else the first settings
// source setting autoMemoryDirectory, where that is valid; else the default
// under the remote memory directory or the configuration directory. by is the
// setting that named it, the remote directory's among them.
func claudeAutoMemoryDir(f memoryFacts) (dir, by string) {
	env := claudeMemoryEnv(f)
	if dir, ok := claudeMemoryPath(env[claudeMemoryOverride], false, env["HOME"]); ok {
		return dir, claudeMemoryOverride
	}
	for _, raw := range claudeMemorySources(f) {
		var s struct {
			Dir json.RawMessage `json:"autoMemoryDirectory"`
		}
		if raw == nil || json.Unmarshal(raw, &s) != nil || s.Dir == nil || string(s.Dir) == "null" {
			continue
		}
		var dir string
		if json.Unmarshal(s.Dir, &dir) != nil {
			continue // a value of another type sets nothing (measured)
		}
		if at, ok := claudeMemoryPath(dir, true, env["HOME"]); ok {
			return at, claudeMemorySetting
		}
		break
	}
	base := cmp.Or(env[claudeRemoteMemory], claudeConfigDir(f, env))
	key := cmp.Or(f.GitRoot, f.Realpath)
	project := claudeProjectKey(key)
	if base == claudeConfigDir(f, env) && releaseAtLeast(f.Release, claudeProjectDirNameFloor) && env[claudeConfigDirName] != "" {
		if name := env[claudeProjectDirName]; claudeValidProjectName(name) {
			project = name
		}
	}
	return path.Join(base, "projects", project, "memory"), claudeRemoteBy(env)
}

// claudeRemoteBy is the variable that names the remote memory directory where env sets
// it, "" where it does not.
func claudeRemoteBy(env map[string]string) string {
	if env[claudeRemoteMemory] == "" {
		return ""
	}
	return claudeRemoteMemory
}

// claudeConfigDir is the configuration directory Claude Code reads: the
// variable's, else the home's `.claude`.
func claudeConfigDir(f memoryFacts, env map[string]string) string {
	if d := env[claudeConfigDirName]; d != "" {
		return path.Clean(d)
	}
	return path.Join(cmp.Or(env["HOME"], f.Paths.Home), ".claude")
}

// claudeMemoryPath is v as Claude Code takes a memory directory (vc): with
// tilde, a `~/` naming a directory under home; then a clean absolute path of
// three bytes or more holding no NUL. False is no directory, and the default's.
func claudeMemoryPath(v string, tilde bool, home string) (string, bool) {
	if v == "" {
		return "", false
	}
	if rest, ok := strings.CutPrefix(v, "~/"); tilde && ok {
		rest = path.Clean(rest)
		if rest == "." || rest == ".." || strings.HasPrefix(rest, "../") {
			return "", false
		}
		v = path.Join(home, rest)
	}
	g := path.Clean(v)
	if !strings.HasPrefix(g, "/") || len(g) < 3 || strings.ContainsRune(g, 0) {
		return "", false
	}
	return g, true
}

// claudeProjectNameRule is the name CLAUDE_CODE_PROJECT_DIR_NAME must be.
var claudeProjectNameRule = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
})

// claudeReservedNames are the names Claude Code refuses for a project
// directory, any case: the devices Windows reserves.
var claudeReservedNames = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^(?:con|prn|aux|nul|com[0-9]|lpt[0-9])$`)
})

// claudeValidProjectName reports whether Claude Code takes name for a
// project directory.
func claudeValidProjectName(name string) bool {
	return claudeProjectNameRule().MatchString(name) && !claudeReservedNames().MatchString(name)
}

// claudeProjectKeyMax is the length, in UTF-16 units, past which Claude Code
// cuts a project key and appends its hash.
const claudeProjectKeyMax = 200

// claudeProjectKey is the project directory Claude Code names after dir
// (KN): each UTF-16 unit but an ASCII letter or digit a hyphen; past
// [claudeProjectKeyMax] units, the first of them, a hyphen and the absolute
// value of dir's 32-bit string hash in base 36.
func claudeProjectKey(dir string) string {
	units := utf16.Encode([]rune(dir))
	var b strings.Builder
	for i, u := range units {
		if i == claudeProjectKeyMax {
			break
		}
		if u < 0x80 && (u >= 'a' && u <= 'z' || u >= 'A' && u <= 'Z' || u >= '0' && u <= '9') {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	if len(units) <= claudeProjectKeyMax {
		return b.String()
	}
	var h int32
	for _, u := range units {
		h = h*31 + int32(u)
	}
	abs := int64(h)
	if abs < 0 {
		abs = -abs
	}
	return b.String() + "-" + strconv.FormatInt(abs, 36)
}

// claudeHarnessDirs are the directories under the box's home a Claude Code
// memory directory may lie in but neither be nor hold: its configuration
// directory, the sessions under it and the seat's own, and the `.claude` of the
// directory a run starts in.
var claudeHarnessDirs = []string{".claude", ".claude/projects", ".claude/projects/" + claudeProjectDir, claudeWorkFolder}

// claudeHarnessFiles are the paths under the box's home a Claude Code memory
// directory may neither be nor lie in, since its clear empties it: the state
// and credentials, the home's settings and instructions, what Claude Code loads
// from its folder, or from that of the directory it starts in, by where it lies
// (hooks, plugins, agents, commands, output styles, rules, workflows and skills),
// and the executor's own directory. Each lies in a .claude or in the home itself,
// so a directory holding one holds a .claude or is the home, both refused already
// (TestEveryDirectoryHoldingAClaudeHarnessFileIsRefused).
var claudeHarnessFiles = append(claudeLoadedIn(claudeFolder), append(claudeLoadedIn(claudeWorkFolder),
	".claude.json", ".claude/.credentials.json", ".claude/plugins", workDirName)...)

// claudeLoadedIn is what Claude Code loads from folder, its own or a project's, by where it lies.
func claudeLoadedIn(folder string) []string {
	var out []string
	for _, name := range []string{"settings.json", "settings.local.json", "CLAUDE.md", "hooks", "agents", "commands",
		"output-styles", "rules", "workflows", "skills"} {
		out = append(out, folder+"/"+name)
	}
	return out
}

// claudeRefuses is why dir, under the box's home, may not hold a scope of
// Claude Code's memory: it is or holds one of the harness's own directories,
// or is or lies in one of its files ([executorkeep.LeftHoldsHarnessFiles]),
// or holds the workspace and so its checkouts ([executorkeep.LeftInCheckout]).
// One lying in a checkout is found so where it is listed ([memoryScope.inCheckout]).
func claudeRefuses(dir string) executorkeep.LeftOutReason {
	if dir == sandbox.WorkspaceSubdir {
		return executorkeep.LeftInCheckout
	}
	for _, d := range claudeHarnessDirs {
		if within(d, dir) {
			return executorkeep.LeftHoldsHarnessFiles
		}
	}
	for _, f := range claudeHarnessFiles {
		if within(dir, f) {
			return executorkeep.LeftHoldsHarnessFiles
		}
	}
	return ""
}

// claudePlace is abs, a directory of Claude Code's memory, as a place under
// the box's home: outside it, or the home itself, is left out, and so is one
// in a checkout the start directory lies in under the workspace, where
// repositories are cloned; a home that is itself a checkout is the box's.
func claudePlace(f memoryFacts, abs string) memoryPlace {
	at := memoryPlace{Abs: abs}
	rel, under := homeRelative(f.Paths.Home, abs)
	switch {
	case abs == f.Paths.Home:
		at.Left = executorkeep.LeftHoldsHarnessFiles
	case f.GitRoot != "" && within(f.GitRoot, path.Join(f.Paths.Home, sandbox.WorkspaceSubdir)) &&
		within(abs, f.GitRoot):
		at.Left = executorkeep.LeftInCheckout
	case !under:
		at.Left = executorkeep.LeftOutsideHome
	default:
		at.Dir = rel
	}
	return at
}

// claudeMemoryScopes are Claude Code's carried scopes: its memories, its skills, the servers of its state,
// the files of the directory it starts in (claudeworkspace.go), and then the folders around them.
var claudeMemoryScopes = slices.Concat([]memoryScope{
	{Dir: claudeAutoMemoryStored, Kind: executorkeep.FileMemory, Refuses: claudeRefuses,
		Place: func(f memoryFacts) memoryPlace {
			dir, by := claudeAutoMemoryDir(f)
			at := claudePlace(f, dir)
			at.By = by
			return at
		}},
	{Dir: claudeUserAgentStored, Kind: executorkeep.FileMemory, Refuses: claudeRefuses,
		Place: func(f memoryFacts) memoryPlace {
			env := claudeMemoryEnv(f)
			at := claudePlace(f, path.Join(cmp.Or(env[claudeRemoteMemory], claudeConfigDir(f, env)), claudeAgentMemory))
			at.By = claudeRemoteBy(env)
			return at
		}},
	{Dir: claudeProjectAgentStored, Kind: executorkeep.FileMemory, Refuses: claudeRefuses,
		Place: func(f memoryFacts) memoryPlace {
			return claudePlace(f, path.Join(f.Realpath, ".claude", claudeAgentMemory))
		}},
	{Dir: claudeLocalAgentStored, Kind: executorkeep.FileMemory, Refuses: claudeRefuses,
		Place: func(f memoryFacts) memoryPlace {
			// Under the remote directory where one is set, keyed as the auto
			// memory's default there is (measured).
			if remote := claudeMemoryEnv(f)[claudeRemoteMemory]; remote != "" {
				key := claudeProjectKey(cmp.Or(f.GitRoot, f.Realpath))
				at := claudePlace(f, path.Join(remote, "projects", key, claudeLocalAgentMemory))
				at.By = claudeRemoteMemory
				return at
			}
			return claudePlace(f, path.Join(f.Realpath, ".claude", claudeLocalAgentMemory))
		}},
	claudeSkillsScope, claudeServersScope,
}, claudeWorkScopes, []memoryScope{claudeFolderScope, claudeWorkFolderScope})

// claudeInitLine is how the init event of a Claude Code run's stream begins,
// claudeOwnLines a pattern of each line its script writes there, and
// claudeNoStream what [claudeStatedMemory]'s read says of a stream that holds
// nothing else, which no line of one begins with.
const (
	claudeInitLine = `{"type":"system","subtype":"init",`
	claudeOwnLines = `^{"type":"crewlet\.`
	claudeNoStream = "-"
)

// claudeStatedMemory reads where the run's Claude Code said it kept its auto
// memory: the `memory_paths.auto` of its stream's init line, as written (an
// absolute path, or `~/` and one under its home). Unread where the stream
// holds no init line, will not read (grep's failure is the pipe's, so not the
// read's), or holds one that does not read whole within a file's bound; ""
// where the line names no such path, which is memory off, or where the stream
// is absent or holds the script's own lines alone (silent): a harness that wrote
// nothing kept nothing.
func claudeStatedMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, _ memoryStore,
	_ func() (memoryFacts, error)) (string, statedRead, error) {
	stream := shellword.Quote(paths.Stream())
	res, err := box.Exec(ctx, `if [ ! -s `+stream+` ] || { grep -a -q -v -e '^$' -e `+shellword.Quote(claudeOwnLines)+` `+stream+
		`; [ $? = 1 ]; }; then echo `+claudeNoStream+`; else grep -a -m 1 -F -- `+shellword.Quote(claudeInitLine)+` `+stream+
		` | head -c `+strconv.Itoa(executorkeep.HarnessFileMaxBytes)+`; fi`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode > 1 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", statedUnread, fmt.Errorf("executor: reading where Claude Code kept its memory: %w", err)
	}
	line := strings.TrimSuffix(res.Stdout, "\n")
	if line == claudeNoStream {
		return "", statedSilent, nil
	}
	if auto, checked := claudeInitAuto(line); checked {
		return auto, statedSaid, nil
	}
	return "", statedUnread, nil
}

// claudeInitAuto is the auto memory directory an init line names, "" where
// it names none, and false for a line that is no whole init line.
func claudeInitAuto(line string) (string, bool) {
	var init struct {
		Paths *struct {
			Auto *string `json:"auto"`
		} `json:"memory_paths"`
	}
	switch {
	case !strings.HasPrefix(line, claudeInitLine) || json.Unmarshal([]byte(line), &init) != nil:
		return "", false
	case init.Paths == nil || init.Paths.Auto == nil:
		return "", true
	}
	return *init.Paths.Auto, true
}
