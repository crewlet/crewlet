package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// A HOME OR A MACHINE'S POLICY CANNOT SWITCH CREWLET'S OWN SERVER OR NOTES
// EXTENSION OFF UNSEEN. Copilot CLI ranks nothing of the run's above the home's
// settings.json switching the extension off or `--yolo` off, or the machine's
// managed policy ([copilotPolicyVerdict]), one it rejects whole keeping it
// from starting at all ([copilotPolicyShape]); all measured on 1.0.129. So
// before anything is written, the launch asks the box's Copilot which user
// settings it loads, reads the policy file, and refuses the run naming the
// file, the key and the entry ([copilotGuard]), a `disabledMcpServers` entry
// naming the bridge, the home's or a repository's, among them; a server of
// the bridge's name in any MCP file the run's `--additional-mcp-config`
// replaces (measured). A home settings.json Copilot applies none of, one it
// rejects included, is held aside for the run ([copilotSettingsAside]).

// copilotPolicyFile is where Copilot reads a Linux machine's managed policy;
// no variable names another, COPILOT_TEST_MANAGED_SETTINGS_FILE_PATH included
// (measured on 1.0.129).
const copilotPolicyFile = "/etc/github-copilot/managed-settings.json"

// copilotPolicy is the managed policy file a guard reads and the uid Copilot
// requires to own it. The zero value is the machine's: [copilotPolicyFile],
// owned by root.
type copilotPolicy struct {
	file  string
	owner int
}

// path is the policy file the guard reads.
func (p copilotPolicy) path() string {
	if p.file == "" {
		return copilotPolicyFile
	}
	return p.file
}

// copilotGuardWait bounds each ask of the guard's, at most three starts of the
// box's copilot (the user settings, a repository's two tiers). Measured on the
// build VM's two cores (1.0.129): a start 0.19 s median, 0.50 s at most over
// 41, and the first on a fresh HOME, which unpacks the package the run then
// uses, 2.06 s median, 2.79 s at most over 13; none opened a socket, the
// network cut or not, the updater on or not. 30 s is about eight times the
// slowest ask, a first start and two more: room for a box a quarter as fast.
const copilotGuardWait = 30 * time.Second

// copilotGuardMark opens each section of the guard's answer: what Copilot says
// of the user settings and the repository's, and the policy file.
const copilotGuardMark = "crewlet-guard: "

// copilotRuleFamilies is every rule family a managed `permissions.deny` entry
// may name, in any case (`shell(rm)` and `mcp(other)` are read as Shell's and
// Mcp's); under any other Copilot does not start (measured on 1.0.129).
var copilotRuleFamilies = []string{"Bash", "Shell", "PowerShell", "Read", "Edit", "Write", "Domain", "Mcp",
	"CustomTool"}

// copilotGuarded is what a passed guard hands the launch ([copilotGuard]).
type copilotGuarded struct {
	// off is what switches the extension off for a run that needs it for its
	// checkouts alone, which never refuses the run ([copilotExtensionOff]).
	off []string
	// memoryOff is the settings file that turns Copilot Memory off, so the run
	// starts without --enable-memory; "" where none does.
	memoryOff string
	// aside holds the home's settings.json aside for the run: Copilot answers
	// `{}` for it, so it applies none of it ([copilotSettingsAside]).
	aside bool
	// asideNote is what the run says of that, "" where the file held nothing.
	asideNote string
}

// copilotGuard refuses req's run where something the run cannot undo switches
// off its own servers ([crewletServers]) or, for a run with notes, a cap or a
// question of its end, its extension. The box's Copilot is asked about a copy of the home's
// settings.json in a home of its own, so the verdict is on the settings the
// run starts with. A box with no copilot is the script's to refuse; its policy
// file is still read. A policy Copilot rejects whole refuses every run, one
// with neither servers nor notes included ([copilotPolicyShape]).
func copilotGuard(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths,
	policy copilotPolicy) (copilotGuarded, error) {
	servers := crewletServers(req.MCPServers)
	notes := req.Steer.Set() || req.Limits.MaxTurns > 0 || copilotWiredToHold(req)
	prologue, err := copilotAskPrologue(ctx, req, paths)
	if err != nil {
		return copilotGuarded{}, err
	}
	sections, err := copilotAsk(ctx, box, req, paths, prologue+copilotGuardCommand(paths, policy.path()),
		"what it reads of "+paths.CopilotSettings()+" and the repository's settings")
	if err != nil {
		return copilotGuarded{}, err
	}
	managed, refused := copilotPolicyShape(sections["policy"], policy)
	if refused != "" {
		return copilotGuarded{}, fmt.Errorf("executor: Copilot would not start on this box: %s. Fix that file, or "+
			"run on a box without it", refused)
	}
	read, err := copilotReadAnswers(sections, paths)
	if err != nil {
		return copilotGuarded{}, err
	}
	guarded := copilotGuarded{memoryOff: copilotMemoryOff(read, paths)}
	guarded.aside, guarded.asideNote = copilotSettingsAside(strings.TrimSpace(sections["file"]), read, paths)
	if len(servers) == 0 && !notes {
		return guarded, nil
	}
	said := copilotGuardVerdict(read, req, paths, policy.path(), managed, servers, notes)
	if !notes {
		// THE EXTENSION'S OWN SWITCHES are the lines a run that needs it adds.
		all := copilotGuardVerdict(read, req, paths, policy.path(), managed, servers, true)
		guarded.off = slices.DeleteFunc(all, func(l string) bool { return slices.Contains(said, l) })
	}
	if len(said) == 0 {
		return guarded, nil
	}
	return copilotGuarded{}, fmt.Errorf("executor: Copilot would start without what the run's tools or notes rest "+
		"on, and no setting of the run's undoes it: %s. Change those entries, or run on a box without them",
		strings.Join(said, "; "))
}

// copilotSettingsAside is whether the run holds the home's settings.json
// aside, and what it says of it, from the file's kind (the guard's "file"
// section) and Copilot's answer for it. Copilot answers `{}` for a file it
// rejects, a value under any key dropping the whole file and every extension
// with it even under `--experimental`, and for one holding nothing it applies
// (measured on 1.0.129); either way it applies none of it, so the run starts
// without it, as the person's own session applies none of it, and the notes
// extension loads. No warning Copilot prints decides it. A blank file (empty
// or `{}`) is held aside as well, saying nothing.
func copilotSettingsAside(file string, read copilotRead, paths Paths) (bool, string) {
	if file == "none" || file == "" || read.applied {
		return false, ""
	}
	if file == "blank" {
		return true, ""
	}
	return true, fmt.Sprintf("Copilot applies none of %s (its `config --list --json` answers {}), as in the "+
		"person's own session, so the run starts with it held aside and puts it back as it ends", paths.CopilotSettings())
}

// copilotAskEnv is the shell every ask of the box's Copilot starts with, the
// environment the run starts it in: the box's bin directory first on PATH,
// as the run's wrapper finds its copilot, then the launch's own switches
// ([harnessSwitches]: its unsets, then its pins, the updater off among them),
// what names the box's workspace and Gitlet ([boxExports]),
// then the script's own (the providers its entry names not unset, the sign-in).
func copilotAskEnv(ctx context.Context, req sandbox.RunRequest, paths Paths) (string, error) {
	switches, err := harnessSwitches(Copilot{}.Output(paths), Copilot{}.Pins(ctx, req, paths))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("PATH=%s:\"$PATH\"; export PATH\n%s\n", shellword.Quote(paths.BinDir()),
		switches+boxExports(req.Env, req.Held)) + copilotRunEnv(req), nil
}

// copilotSaidMax is how much of a failed ask's error stream is passed on, from its
// start ([saidShell]).
const copilotSaidMax = 2000

// copilotAskPrologue is the shell every ask of the guard's starts with, in the
// run's environment ([copilotAskEnv]). Its ask prints Copilot's `config --list
// --json`, given arguments and all, for
// the home "$gh" under the run's own flags ([copilotPosture]; measured on
// 1.0.129: taken before the subcommand, refused after it), its stderr in "$ge",
// which no verdict reads, and ends the shell naming the status and what
// Copilot said where it fails.
func copilotAskPrologue(ctx context.Context, req sandbox.RunRequest, paths Paths) (string, error) {
	env, err := copilotAskEnv(ctx, req, paths)
	if err != nil {
		return "", err
	}
	return env + saidShell +
		`ask() { COPILOT_HOME="$gh" copilot ` + strings.Join(copilotPosture, " ") +
		` config --list --json "$@" < /dev/null 2> "$ge" && return` + "\n" +
		`  r=$?; printf 'copilot config --list --json%s exited %s: ' "${*:+ $*}" "$r" >&2; ` + saidStart(copilotSaidMax) + ` < "$ge" >&2` +
		"\n  exit 3\n}\n", nil
}

// copilotAsk runs script, an ask of the box's Copilot about what, in a login
// shell with req's environment, as the run's wrapper starts, within
// [copilotGuardWait], and returns its answer by section
// ([copilotGuardSections]). A Copilot that fails to answer,
// or does not answer in time, refuses the run, saying so: the floor answers
// `config --list --json`, an older one need not. The scratch the script's own
// trap leaves where it was killed is removed here.
func copilotAsk(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths, script,
	what string) (map[string]string, error) {
	opts := sandbox.ExecOptions{Env: req.Env, TimeoutSec: copilotGuardWait.Seconds()}
	res, err := box.Exec(ctx, shellword.Login(script), opts)
	said, ready := shellword.LoginSaid(res.Stdout)
	if err != nil || !ready || res.ExitCode != 0 {
		_, _ = box.Exec(context.WithoutCancel(ctx), "rm -rf "+shellword.Quote(paths.CopilotGuardDir()),
			sandbox.ExecOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("executor: asking the box's Copilot %s: %w", what, err)
	}
	if !ready {
		return nil, fmt.Errorf("executor: asking the box's Copilot %s: %s", what, loginShellEnded(ctx, box, paths, res, opts))
	}
	if res.ExitCode == copilotNoStart {
		// ITS LAST WORD, the failure: a notice of a checkout may stand before it.
		why := res.Stderr
		if i := strings.LastIndex(why, "notehelper: "); i >= 0 {
			why = why[i+len("notehelper: "):]
		}
		return nil, fmt.Errorf("executor: %s", firstLine(why, copilotNoStartWords))
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("executor: asking the box's Copilot %s: exit %d: %s (Copilot answers `config --list "+
			"--json` from %s on)", what, res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit), copilotFloor())
	}
	return copilotGuardSections(said), nil
}

// copilotNoStart is the guard's exit where the helper could not name the
// checkout the run starts in, never one of Copilot's answer to it.
const copilotNoStart = 4

// copilotNoStartWords is the most of the helper's words a refusal gives: a path
// as long as Linux takes (PATH_MAX, 4096 bytes), and what is wrong with the
// file it names and what to do about it, which come after it.
const copilotNoStartWords = 5 << 10

// copilotGuardCommand is the shell printing, each after its mark, what the
// box's Copilot reads of the user settings (a copy of the home's, byte for
// byte, in a home of its own, [Paths.CopilotGuardDir]) and what it warned of
// them, and, where the run starts in a checkout whose config loads, what it reads of
// the repository's (`--repo`, `--local`), each its `config --list --json`;
// and the policy file's kind, owner and content. It follows
// [copilotAskPrologue]. A home's mcp-config.json Copilot rejects is not asked
// about: the run's own server starts beside it all the same (measured on
// 1.0.129, rejected whole or entry by entry).
func copilotGuardCommand(paths Paths, policy string) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`gd=%s; gh="$gd/home" ge="$gd/err"; trap 'rm -rf "$gd"' EXIT`, q(paths.CopilotGuardDir()))
	line(`rm -rf "$gd"; mkdir -p "$gh" || exit 1`)
	line(`if command -v copilot > /dev/null 2>&1; then`)
	// THE PERSON'S OWN, as held ([holdHomeAt]), not as another run holding the
	// file left it; none where a link leads nowhere.
	line(`  f=none; if [ -e %[1]s ]; then cp -- %[1]s "$gh/settings.json" || exit 1`, q(paths.CopilotHeldSettings()))
	line(`    case $(tr -d ' \t\r\n' < "$gh/settings.json") in ''|'{}') f=blank;; *) f=content;; esac; fi`)
	line(`  echo %s; echo "$f"`, q(copilotGuardMark+"file"))
	line(`  echo %s`, q(copilotGuardMark+"settings"))
	line(`  ask`)
	// THE CHECKOUT WHOSE SETTINGS COPILOT APPLIES, as the helper names it
	// (checkout-start): the repository's tiers are read of the directory Copilot
	// is asked in, and an untrusted start's are none the run goes by: a
	// disabledMcpServers there has no effect in an untrusted folder (1.0.129).
	line(`  gs=; [ ! -f %[1]s ] || { chmod 700 %[1]s && gs=$(%[1]s -adapter checkout-start -config %[2]s < /dev/null); } || exit %[3]d`,
		q(paths.CopilotNoteHelper()), q(paths.CopilotCheckoutLaunch()), copilotNoStart)
	line(`  [ -z "$gs" ] || cd "$gs" || exit 1`)
	// A REPOSITORY'S TIERS ONLY UNDER A `.git` (measured on 1.0.129: a
	// worktree's file, a directory with git off PATH; one naming no repository
	// holds none, and asking costs a start), so a run with no checkout saves
	// two starts.
	line(`  d=$PWD; while [ -n "$d" ] && [ ! -e "$d/.git" ]; do d=${d%%/*}; done`)
	line(`  if [ -e "$d/.git" ]; then`)
	line(`    echo %s`, q(copilotGuardMark+"repo"))
	line(`    ask --repo`)
	line(`    echo %s`, q(copilotGuardMark+"local"))
	line(`    ask --local`)
	line(`  fi`)
	line(`fi`)
	line(`echo %s`, q(copilotGuardMark+"policy"))
	line(`gp=%s`, q(policy))
	line(`if [ -L "$gp" ]; then echo symlink`)
	line(`elif [ -e "$gp" ]; then`)
	line(`  if [ -f "$gp" ]; then set -- $(ls -lnd -- "$gp"); echo "owner $3"; cat -- "$gp"; else echo other; fi`)
	line(`fi`)
	line(`exit 0`)
	return b.String()
}

// copilotGuardSections is the guard's answer by section: "file" (the home's
// settings.json none, blank or content), "settings", "repo", "local" and
// "policy", each present only where the answer holds its mark.
func copilotGuardSections(out string) map[string]string {
	sections := map[string]string{}
	name := ""
	var body strings.Builder
	flush := func() {
		if name != "" {
			sections[name] = body.String()
		}
		body.Reset()
	}
	for l := range strings.Lines(out) {
		if mark, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), copilotGuardMark); ok &&
			slices.Contains([]string{"file", "settings", "repo", "local", "policy"}, mark) && name != "policy" {
			flush()
			name = mark
			continue
		}
		body.WriteString(l)
	}
	flush()
	return sections
}

// copilotRead is what the guard holds against a run of Copilot's answers about
// the settings the run starts with ([copilotReadAnswers]), each value as
// Copilot prints it, nil where unset.
type copilotRead struct {
	applied                       bool // Copilot answered some key for the user settings
	enabled, mode, bypass, memory json.RawMessage
	disabledExtensions            []string
	disabledServers               map[string][]string // by the file that lists them
}

// copilotReadAnswers reads sections' `config --list --json` answers by exact
// key at every level: Copilot has already applied what it does to the file
// (a key in another case it folds, the last of a key's spellings winning, a
// value it rejects dropping the whole file to `{}`, as for one holding nothing
// it applies) and prints each value typed, where `config --list`
// prints the string "false" as the boolean's line (measured on 1.0.129).
// Extensions are printed resolved, `enabled` and `mode` both. An answer of
// another shape than Copilot prints refuses the run.
func copilotReadAnswers(sections map[string]string, paths Paths) (copilotRead, error) {
	read := copilotRead{disabledServers: map[string][]string{}}
	tiers := []struct{ section, file string }{{"settings", paths.CopilotSettings()},
		{"repo", ".github/copilot/settings.json"}, {"local", ".github/copilot/settings.local.json"}}
	for _, tier := range tiers {
		answer, asked := sections[tier.section]
		if !asked {
			continue
		}
		top, err := copilotAnswerObject(tier.file, "", json.RawMessage(answer))
		if err != nil {
			return copilotRead{}, err
		}
		if read.disabledServers[tier.file], err = copilotAnswerNames(tier.file, "disabledMcpServers",
			top["disabledMcpServers"]); err != nil {
			return copilotRead{}, err
		}
		if tier.section != "settings" {
			continue
		}
		read.applied, read.memory = len(top) > 0, top["memory"]
		extensions, err := copilotAnswerObject(tier.file, "extensions", top["extensions"])
		if err != nil {
			return copilotRead{}, err
		}
		read.enabled, read.mode = extensions["enabled"], extensions["mode"]
		if read.disabledExtensions, err = copilotAnswerNames(tier.file, "extensions.disabledExtensions",
			extensions["disabledExtensions"]); err != nil {
			return copilotRead{}, err
		}
		permissions, err := copilotAnswerObject(tier.file, "permissions", top["permissions"])
		if err != nil {
			return copilotRead{}, err
		}
		read.bypass = permissions["disableBypassPermissionsMode"]
	}
	return read, nil
}

// copilotAnswerObject is raw, the value at key of Copilot's answer about file,
// as an object by exact key; empty where unset, an error naming what it holds
// where it is no object, which Copilot never prints.
func copilotAnswerObject(file, key string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if raw == nil && key != "" {
		return object, nil
	}
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, copilotAnswerRefused(file, key, raw, "an object")
	}
	return object, nil
}

// copilotAnswerNames is raw, a list of names at key of Copilot's answer about
// file; empty where unset, an error naming what it holds where it is not.
func copilotAnswerNames(file, key string, raw json.RawMessage) ([]string, error) {
	var names []string
	if raw != nil && (json.Unmarshal(raw, &names) != nil || names == nil) {
		return nil, copilotAnswerRefused(file, key, raw, "a list of strings")
	}
	return names, nil
}

// copilotAnswerRefused says the box's copilot answered of file, at key (the
// whole answer where ""), what is not want.
func copilotAnswerRefused(file, key string, raw json.RawMessage, want string) error {
	at := "with " + strconv.Quote(firstLine(string(raw), transcriptDetailLimit))
	if key != "" {
		at = "with " + key + " " + codexShown(raw)
	}
	return fmt.Errorf("executor: the box's copilot answered `config --list --json` for %s %s, not %s as Copilot "+
		"%s prints: run Copilot %s or later", file, at, want, copilotFloor(), copilotFloor())
}

// copilotMemoryOff is the user settings file when Copilot reads Copilot Memory
// off there (memory false), "" where it does not. The user's file alone:
// 1.0.129 refuses `memory` at `config --repo` and `--local` as no setting a
// repository can override, and an interactive session ignores one written
// there by hand, `false` or `true`, beside the user's (measured, measured.txt).
func copilotMemoryOff(read copilotRead, paths Paths) string {
	if string(read.memory) == "false" {
		return paths.CopilotSettings()
	}
	return ""
}

// copilotGuardVerdict is each reason out of read, Copilot's answers about the
// settings the run starts with, to refuse the run, as FILE: KEY ENTRY; and the
// policy's, managed as [copilotPolicyShape] read it from file
// ([copilotPolicyVerdict]).
func copilotGuardVerdict(read copilotRead, req sandbox.RunRequest, paths Paths, file string,
	managed *copilotManaged, servers []string, notes bool) []string {
	settings := paths.CopilotSettings()
	var said []string
	if notes && (string(read.enabled) == "false" || string(read.mode) == `"disabled"`) {
		said = append(said, fmt.Sprintf(`%s turns extensions off (extensions.enabled false, or a legacy `+
			"extensions.mode of disabled or load_only), which loads no extension, the run's notes extension among "+
			"them", settings))
	}
	// EITHER NAME: the box's own, which Copilot obeys, or the one every box's begins
	// with, which a person can list for all of them and keep listed.
	for _, name := range []string{copilotExtensionName, path.Base(paths.CopilotExtension())} {
		if notes && slices.Contains(read.disabledExtensions, "user:"+name) {
			said = append(said, fmt.Sprintf("%s lists user:%s, the run's notes extension, in extensions.disabledExtensions",
				settings, name))
		}
	}
	// ONLY THE BOOLEAN false LEAVES --yolo ON (measured on 1.0.129).
	if read.bypass != nil && string(read.bypass) != "false" {
		said = append(said, fmt.Sprintf("%s sets permissions.disableBypassPermissionsMode to %s, which turns "+
			"--yolo off, so every call of the run's tools and its notes extension are refused", settings,
			codexShown(read.bypass)))
	}
	// A DISABLED SERVER OF THE RUN'S OWN, in the home's settings or the
	// repository's, which the run never enables back (measured on 1.0.129: the
	// bridge off).
	for _, tier := range []string{settings, ".github/copilot/settings.json", ".github/copilot/settings.local.json"} {
		for _, name := range read.disabledServers[tier] {
			if slices.Contains(servers, name) {
				said = append(said, fmt.Sprintf("%s lists %s, Crewlet's own MCP server, in disabledMcpServers, which "+
					"the run never switches back on", tier, name))
			}
		}
	}
	if managed != nil {
		said = append(said, copilotPolicyVerdict(file, *managed, req, servers, notes)...)
	}
	return said
}

// copilotMatcherKeys is the keys of a managed server list's entry, an object
// holding exactly one of them, of its type ([copilotMatcher]): Copilot rejects
// a policy whose list is no list or holds anything else, and does not start
// (measured on 1.0.129 in both lists: no list, a second key, an unknown key,
// a string, a number, a boolean or null for a string, a string for the command
// or a null in it, its place named as `allowedMcpServers.0.serverCommand.1`).
var copilotMatcherKeys = []string{"serverName", "serverUrl", "serverCommand"}

// copilotMatcher is one entry of a managed `allowedMcpServers` or
// `deniedMcpServers` list: a server's literal name, a URL pattern or a stdio
// server's command and arguments ([copilotServerLists]).
type copilotMatcher struct {
	ServerName    *string  `json:"serverName"`
	ServerURL     *string  `json:"serverUrl"`
	ServerCommand []string `json:"serverCommand"`
}

// copilotEntry is a server list's entry as the policy writes it and as
// [copilotDecodeMatcher] reads it.
type copilotEntry struct {
	copilotMatcher
	raw json.RawMessage
}

// copilotDecodeMatcher is raw, a server list's entry, read strictly: an object
// holding exactly one of [copilotMatcherKeys], of its type. Else, where
// Copilot's own refusal points below the entry (`.serverName` for that value,
// "" for the entry itself), and what is there.
func copilotDecodeMatcher(raw json.RawMessage) (copilotMatcher, string, json.RawMessage) {
	var m copilotMatcher
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil || len(fields) != 1 {
		return m, "", raw
	}
	for key, value := range fields {
		null := copilotNull(value)
		var bad bool
		switch key {
		case "serverName":
			bad = null || json.Unmarshal(value, &m.ServerName) != nil
		case "serverUrl":
			bad = null || json.Unmarshal(value, &m.ServerURL) != nil
		case "serverCommand":
			// ITEM BY ITEM: a []string decode reads a null item as "", which
			// Copilot refuses, naming the item.
			var items []json.RawMessage
			if bad = null || json.Unmarshal(value, &items) != nil; bad {
				break
			}
			m.ServerCommand = make([]string, len(items))
			for i, item := range items {
				if copilotNull(item) || json.Unmarshal(item, &m.ServerCommand[i]) != nil {
					return m, fmt.Sprintf(".serverCommand.%d", i), item
				}
			}
		default:
			return m, "", raw
		}
		if bad {
			return m, "." + key, value
		}
	}
	return m, "", nil
}

// copilotListRule is what Copilot holds a managed server list to (measured on
// 1.0.129, [copilotMatcherKeys]).
var copilotListRule = "Copilot holds allowedMcpServers and deniedMcpServers each to a list of objects holding " +
	"exactly one of " + words.Or(copilotMatcherKeys) + ", the first two a string and the last a list of strings"

// copilotPermissionsRule is what Copilot holds a policy's permissions to
// (measured on 1.0.129).
const copilotPermissionsRule = "Copilot holds permissions to an object, its deny to a list of strings and its " +
	"disableBypassPermissionsMode to a boolean or a string"

// copilotNull reports whether raw, a value off a policy, is JSON's null.
func copilotNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// copilotOn reports whether raw, a policy's switch, is on: set to anything
// but false, of any type, null included ([copilotPolicyVerdict]).
func copilotOn(raw json.RawMessage) bool {
	return len(raw) > 0 && string(bytes.TrimSpace(raw)) != "false"
}

// copilotManaged is the part of a managed policy the guard reads, as
// [copilotPolicyShape] read it: Allowed nil where it is not set, ManagedOnly,
// Strict and Bypass as written, nil where not.
type copilotManaged struct {
	Allowed     *[]copilotEntry
	Denied      []copilotEntry
	ManagedOnly json.RawMessage
	Strict      json.RawMessage
	Deny        []string
	Bypass      json.RawMessage
}

// copilotPolicyShape is the policy file's content as the guard reads it
// from its answer (its kind, owner and content), nil where there is no file,
// or the reason Copilot rejects it whole and does not start: the file is a
// symbolic link, not a regular file, not root's, not a JSON object (comments
// and trailing commas included), names an unknown rule family, sets a server
// list that is no list of its matchers ([copilotMatcherKeys]), null included,
// or permissions of another shape ([copilotPermissionsRule]), null for it or
// either key of it included; all measured on 1.0.129. Asked of every run,
// which Copilot fails to start alike.
func copilotPolicyShape(answer string, policy copilotPolicy) (*copilotManaged, string) {
	file := policy.path()
	closed := "so Copilot does not start"
	head, content, _ := strings.Cut(answer, "\n")
	switch {
	case head == "":
		return nil, ""
	case head == "symlink":
		return nil, fmt.Sprintf("%s is a symbolic link, which Copilot rejects, %s", file, closed)
	case head == "other":
		return nil, fmt.Sprintf("%s is not a regular file, which Copilot rejects, %s", file, closed)
	}
	if owner, _ := strings.CutPrefix(head, "owner "); owner != strconv.Itoa(policy.owner) {
		return nil, fmt.Sprintf("%s is not owned by root (uid %s), which Copilot rejects, %s", file, owner, closed)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &object); err != nil || object == nil {
		return nil, fmt.Sprintf("%s does not hold a JSON object (%v), which Copilot rejects, %s", file, err, closed)
	}
	refuse := func(place string, shown json.RawMessage, rule string) (*copilotManaged, string) {
		return nil, fmt.Sprintf("%s sets %s to %s, and %s, so it rejects the whole policy, %s", file, place,
			codexShown(shown), rule, closed)
	}
	// A TOP-LEVEL disableBypassPermissionsMode AND allowManagedHooksOnly ARE
	// IGNORED, of any type, and so are not read; null for permissions or
	// either key of it is no object, list or switch (all measured on 1.0.129).
	m := copilotManaged{ManagedOnly: object["allowManagedMcpServersOnly"],
		Strict: object["strictPluginOnlyCustomization"]}
	if raw, ok := object["permissions"]; ok {
		var perms map[string]json.RawMessage
		if json.Unmarshal(raw, &perms) != nil || perms == nil {
			return refuse("permissions", raw, copilotPermissionsRule)
		}
		if deny, ok := perms["deny"]; ok {
			var rules []json.RawMessage
			if json.Unmarshal(deny, &rules) != nil || rules == nil {
				return refuse("permissions.deny", deny, copilotPermissionsRule)
			}
			for i, entry := range rules {
				var rule string
				if copilotNull(entry) || json.Unmarshal(entry, &rule) != nil {
					return refuse(fmt.Sprintf("permissions.deny.%d", i), entry, copilotPermissionsRule)
				}
				family, _, _ := strings.Cut(rule, "(")
				if !slices.ContainsFunc(copilotRuleFamilies, func(f string) bool { return strings.EqualFold(f, family) }) {
					return nil, fmt.Sprintf("%s lists %q in permissions.deny, a rule family Copilot does not know, so "+
						"it rejects the whole policy, %s", file, rule, closed)
				}
				m.Deny = append(m.Deny, rule)
			}
		}
		if bypass, ok := perms["disableBypassPermissionsMode"]; ok {
			var on bool
			var named string
			if copilotNull(bypass) || (json.Unmarshal(bypass, &on) != nil && json.Unmarshal(bypass, &named) != nil) {
				return refuse("permissions.disableBypassPermissionsMode", bypass, copilotPermissionsRule)
			}
			m.Bypass = bypass
		}
	}
	for _, key := range []string{"deniedMcpServers", "allowedMcpServers"} {
		listed, ok := object[key]
		if !ok {
			continue
		}
		var raws []json.RawMessage
		if err := json.Unmarshal(listed, &raws); err != nil || raws == nil {
			return refuse(key, listed, copilotListRule)
		}
		entries := make([]copilotEntry, 0, len(raws))
		for i, raw := range raws {
			matcher, below, bad := copilotDecodeMatcher(raw)
			if bad != nil {
				return refuse(fmt.Sprintf("%s.%d%s", key, i, below), bad, copilotListRule)
			}
			entries = append(entries, copilotEntry{copilotMatcher: matcher, raw: raw})
		}
		if key == "deniedMcpServers" {
			m.Denied = entries
		} else {
			m.Allowed = &entries
		}
	}
	return &m, ""
}

// copilotPolicyVerdict is each reason a policy Copilot starts under
// ([copilotPolicyShape]), m read from file, gives to refuse the run: a deny
// entry matching a server, an allow list leaving it out,
// `allowManagedMcpServersOnly` (any value but false, null included), any
// `Mcp(...)` deny rule (every call is then refused for want of an approval),
// `strictPluginOnlyCustomization` (anything but false, locking both; null, a
// string or a list of any items included) and `disableBypassPermissionsMode`
// (true or any string, "false" and "" included; no extension loads either)
// switch the server or the extension off. All measured on 1.0.129.
func copilotPolicyVerdict(file string, m copilotManaged, req sandbox.RunRequest, servers []string,
	notes bool) []string {
	var said []string
	if copilotOn(m.Bypass) {
		said = append(said, fmt.Sprintf("%s sets permissions.disableBypassPermissionsMode to %s, which turns --yolo "+
			"off, so every call of the run's tools is refused and its notes extension does not load", file,
			bytes.TrimSpace(m.Bypass)))
	}
	strict := copilotOn(m.Strict)
	if notes && strict {
		said = append(said, fmt.Sprintf("%s sets strictPluginOnlyCustomization to %s, which locks extensions to "+
			"plugins and the policy, the run's notes extension among them", file, codexShown(m.Strict)))
	}
	if len(servers) == 0 {
		return said
	}
	for _, rule := range m.Deny {
		if family, _, found := strings.Cut(rule, "("); found && strings.EqualFold(family, "Mcp") {
			said = append(said, fmt.Sprintf("%s lists %q in permissions.deny, under which Copilot refuses every call "+
				"of an MCP server's tools, the run's own among them", file, rule))
		}
	}
	if strict {
		said = append(said, fmt.Sprintf("%s sets strictPluginOnlyCustomization to %s, which locks MCP servers to "+
			"plugins and the policy, the run's own among them", file, codexShown(m.Strict)))
	}
	if copilotOn(m.ManagedOnly) {
		said = append(said, fmt.Sprintf("%s sets allowManagedMcpServersOnly to %s, which admits no server "+
			"the run adds, its own among them", file, codexShown(m.ManagedOnly)))
	}
	for _, name := range servers {
		said = append(said, copilotServerLists(file, name, req.MCPServers[name], m)...)
	}
	return said
}

// copilotServerLists is each reason the policy's server lists give to block
// the server name, s: a deny entry matching it, or an allow list, empty
// included, with no entry admitting it. An entry matches by the server's
// literal name, case kept; an HTTP server by a URL pattern
// ([copilotURLMatches]); a stdio server by its whole command and arguments,
// never a prefix of them. In an allow list holding a URL entry an HTTP
// server's name no longer counts, and in one holding a command entry a stdio
// server's no longer does, each kind counting for its own transport alone.
// All measured on 1.0.129.
func copilotServerLists(file, name string, s sandbox.MCPServer, m copilotManaged) []string {
	remote := s.Transport == sandbox.TransportHTTP
	argv := append([]string{s.Command}, s.Args...)
	matches := func(e copilotMatcher, byName bool) bool {
		switch {
		case byName && e.ServerName != nil && *e.ServerName == name:
			return true
		case remote:
			return e.ServerURL != nil && copilotURLMatches(*e.ServerURL, s.URL)
		default:
			return e.ServerCommand != nil && slices.Equal(e.ServerCommand, argv)
		}
	}
	var said []string
	for _, e := range m.Denied {
		if matches(e.copilotMatcher, true) {
			said = append(said, fmt.Sprintf("%s lists %s in deniedMcpServers, which blocks the server %s",
				file, codexShown(e.raw), name))
		}
	}
	if m.Allowed == nil {
		return said
	}
	byName := !slices.ContainsFunc(*m.Allowed, func(e copilotEntry) bool {
		return remote && e.ServerURL != nil || !remote && e.ServerCommand != nil
	})
	if !slices.ContainsFunc(*m.Allowed, func(e copilotEntry) bool { return matches(e.copilotMatcher, byName) }) {
		raws := make([]json.RawMessage, 0, len(*m.Allowed))
		for _, e := range *m.Allowed {
			raws = append(raws, e.raw)
		}
		shown, _ := json.Marshal(raws)
		said = append(said, fmt.Sprintf("%s sets allowedMcpServers to %s, which leaves the server %s out",
			file, codexShown(shown), name))
	}
	return said
}

// copilotURLMatches reports whether pattern, a managed list's serverUrl,
// matches url as Copilot does: `*` stands for any run of characters, anywhere
// (a host, a port, a path's tail, the whole head), the scheme compares without
// case and the path with it, and another port is another URL (measured on
// 1.0.129). The host compares without case too (measured: `localhost` and
// `LOCALHOST` each matched the other).
func copilotURLMatches(pattern, url string) bool {
	pattern, url = copilotFoldOrigin(pattern), copilotFoldOrigin(url)
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == url
	}
	rest, ok := strings.CutPrefix(url, parts[0])
	if !ok {
		return false
	}
	for _, part := range parts[1 : len(parts)-1] {
		at := strings.Index(rest, part)
		if at < 0 {
			return false
		}
		rest = rest[at+len(part):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

// copilotFoldOrigin is u with its scheme and host lowercased, up to the path:
// a URL's scheme and host name no case.
func copilotFoldOrigin(u string) string {
	at := strings.Index(u, "://")
	if at < 0 {
		return u
	}
	end := len(u)
	if slash := strings.IndexByte(u[at+3:], '/'); slash >= 0 {
		end = at + 3 + slash
	}
	return strings.ToLower(u[:end]) + u[end:]
}
