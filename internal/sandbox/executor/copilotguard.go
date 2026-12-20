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
// settings.json switching the extension off or `--yolo` off, or a value there
// it rejects (which drops the whole file, the run's `experimental` with it), or
// the machine's managed policy ([copilotPolicyVerdict]), one it rejects whole
// keeping it from starting at all ([copilotPolicyShape]); all measured on
// 1.0.129. So before anything is written, the launch asks the box's Copilot
// which user settings it loads, reads the policy file, and refuses the run
// naming the file, the key and the entry ([copilotGuard]), a
// `disabledMcpServers` entry naming the bridge, the home's or a repository's,
// among them; a server of the bridge's name in any MCP file the run's
// `--additional-mcp-config` replaces (measured).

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

// copilotGuardWait bounds the guard's starts of the box's copilot, each about
// 0.2 s on the build VM (1.0.129, no network): one for the user settings, two
// more for a repository's where it starts in one. A loaded box has room, and a box that
// cannot answer in that time cannot start the run either.
const copilotGuardWait = 30 * time.Second

// copilotGuardMark opens each section of the guard's answer: what Copilot says
// of the user settings and the repository's, and the policy file.
const copilotGuardMark = "crewlet-guard: "

// copilotRuleFamilies is every rule family a managed `permissions.deny` entry
// may name, in any case (`shell(rm)` and `mcp(other)` are read as Shell's and
// Mcp's); under any other Copilot does not start (measured on 1.0.129).
var copilotRuleFamilies = []string{"Bash", "Shell", "PowerShell", "Read", "Edit", "Write", "Domain", "Mcp",
	"CustomTool"}

// copilotGuard refuses req's run where something the run cannot undo switches
// off its own servers ([crewletServers]) or, for a run with notes or a cap,
// its notes extension. settings is the home's settings.json as the run will
// write it, which the box's Copilot is asked about in a home of its own, so a
// value the run's own key replaces is not held against it. A box with no
// copilot is the script's to refuse; its policy file is still read. off is
// what switches the extension off for a run that needs it for its checkouts
// alone, which never refuses the run (copilotExtensionOff); nil for a run with
// neither servers nor notes. A policy Copilot rejects whole refuses every run,
// one with neither included ([copilotPolicyShape]). memoryOff is the settings
// file that turns Copilot Memory off for the run, which then starts without
// --enable-memory ([copilotMemoryOff]), asked of every run.
func copilotGuard(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths,
	policy copilotPolicy, settings []byte) (off []string, memoryOff string, err error) {
	servers := crewletServers(req.MCPServers)
	notes := req.Steer.Set() || req.Limits.MaxTurns > 0
	if err = box.WriteFile(ctx, paths.CopilotGuardSettings(), settings); err != nil {
		return nil, "", fmt.Errorf("executor: writing the settings the launch asks Copilot about: %w", err)
	}
	// A LOGIN SHELL WITH THE BOX'S BIN DIRECTORY FIRST, as the run's wrapper
	// finds its copilot.
	res, err := box.Exec(ctx, "sh -lc "+shellword.Quote(copilotGuardCommand(paths, policy.path())),
		sandbox.ExecOptions{TimeoutSec: copilotGuardWait.Seconds()})
	if err != nil {
		return nil, "", fmt.Errorf("executor: asking the box's Copilot what it loads for the run: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, "", fmt.Errorf("executor: asking the box's Copilot what it loads for the run: exit %d: %s",
			res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	managed, refused := copilotPolicyShape(copilotGuardSections(res.Stdout)["policy"], policy)
	if refused != "" {
		return nil, "", fmt.Errorf("executor: Copilot would not start on this box: %s. Fix that file, or run on a "+
			"box without it", refused)
	}
	memoryOff = copilotMemoryOff(res.Stdout, paths)
	if len(servers) == 0 && !notes {
		return nil, memoryOff, nil
	}
	bypass := copilotSettingsBypass(settings)
	said := copilotGuardVerdict(res.Stdout, req, paths, bypass, policy.path(), managed, servers, notes)
	if !notes {
		// THE EXTENSION'S OWN SWITCHES are the lines a run that needs it adds.
		all := copilotGuardVerdict(res.Stdout, req, paths, bypass, policy.path(), managed, servers, true)
		off = slices.DeleteFunc(all, func(l string) bool { return slices.Contains(said, l) })
	}
	if len(said) == 0 {
		return off, memoryOff, nil
	}
	return nil, "", fmt.Errorf("executor: Copilot would start without what the run's tools or notes rest on, and no "+
		"setting of the run's undoes it: %s. Change those entries, or run on a box without them",
		strings.Join(said, "; "))
}

// copilotGuardCommand is the shell printing, each after its mark, what the
// box's Copilot says of the user settings ([Paths.CopilotGuardSettings], moved
// into a home of its own) and, where the start directory is in a repository,
// the repository's (`--repo`, `--local`) with `config --list`; and the policy
// file's kind, owner and content. A home's mcp-config.json Copilot rejects is
// not asked about: the run's own server starts beside it all the same
// (measured on 1.0.129, rejected whole or entry by entry).
func copilotGuardCommand(paths Paths, policy string) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH`, q(paths.BinDir()))
	line(`unset %s`, strings.Join(copilotSwitchesOff, " "))
	line(`COPILOT_AUTO_UPDATE=false COPILOT_TELEMETRY_DISABLED=true; export COPILOT_AUTO_UPDATE COPILOT_TELEMETRY_DISABLED`)
	line(`gs=%s; gt=; trap 'rm -rf "$gt" "$gs"' EXIT`, q(paths.CopilotGuardSettings()))
	line(`if command -v copilot > /dev/null 2>&1; then`)
	line(`  gt=$(mktemp -d) && mv -f "$gs" "$gt/settings.json" || exit 1`)
	line(`  echo %s`, q(copilotGuardMark+"settings"))
	line(`  COPILOT_HOME="$gt" copilot config --list < /dev/null 2>&1`)
	// A REPOSITORY'S TIERS ONLY UNDER A `.git` (measured on 1.0.129: a
	// worktree's file, a directory with git off PATH; one naming no repository
	// holds none, and asking costs a start); the workspace a run starts in has
	// none, which saves two starts.
	line(`  d=$PWD; while [ -n "$d" ] && [ ! -e "$d/.git" ]; do d=${d%%/*}; done`)
	line(`  if [ -e "$d/.git" ]; then`)
	line(`    echo %s`, q(copilotGuardMark+"repo"))
	line(`    COPILOT_HOME="$gt" copilot config --list --repo < /dev/null 2>&1`)
	line(`    echo %s`, q(copilotGuardMark+"local"))
	line(`    COPILOT_HOME="$gt" copilot config --list --local < /dev/null 2>&1`)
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

// copilotGuardSections is the guard's answer by section: "settings", "repo",
// "local" and "policy", each present only where the answer holds its mark.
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
			slices.Contains([]string{"settings", "repo", "local", "policy"}, mark) && name != "policy" {
			flush()
			name = mark
			continue
		}
		body.WriteString(l)
	}
	flush()
	return sections
}

// copilotSettingsBypass is permissions.disableBypassPermissionsMode as
// settings, the user settings the guard asks Copilot about, set it; nil where
// unset. `config --list` prints the string "false" as `=false`, the boolean's
// line, yet the string turns --yolo off and only the boolean leaves it on
// (measured on 1.0.129), so the file's JSON decides.
func copilotSettingsBypass(settings []byte) json.RawMessage {
	var file struct {
		Permissions struct {
			Bypass json.RawMessage `json:"disableBypassPermissionsMode"`
		} `json:"permissions"`
	}
	// A permissions OF ANOTHER TYPE makes Copilot ignore the file whole, which
	// it warns of; settings is always an object ([copilotMergedSettings]).
	_ = json.Unmarshal(settings, &file)
	return file.Permissions.Bypass
}

// copilotGuardVerdict is each reason out, the guard's answer, gives to refuse
// the run, as FILE: KEY ENTRY: what Copilot's own `config --list` lists of the
// user settings, its bypass switch judged by bypass, the value the file holds
// ([copilotSettingsBypass]), on a run with the extension the warning that it
// ignores them whole; and the policy's, managed as [copilotPolicyShape] read
// it from file ([copilotPolicyVerdict]).
func copilotGuardVerdict(out string, req sandbox.RunRequest, paths Paths, bypass json.RawMessage, file string,
	managed *copilotManaged, servers []string, notes bool) []string {
	sections := copilotGuardSections(out)
	settings := paths.CopilotSettings()
	extension := "user:" + path.Base(paths.CopilotExtension())
	var said []string
	for l := range strings.Lines(sections["settings"]) {
		l = strings.TrimSuffix(l, "\n")
		switch {
		case notes && strings.HasPrefix(l, "Warning: Ignoring values from settings.json"):
			said = append(said, fmt.Sprintf("%s holds a value Copilot rejects, so it ignores every setting there, "+
				"the run's experimental (without which it loads no extension) among them; it says %q", settings, l))
		case notes && l == "extensions.mode=disabled":
			// `config --list` prints the mode Copilot resolves: extensions.enabled
			// false, or no enabled and a legacy mode of disabled or load_only.
			said = append(said, fmt.Sprintf(`%s turns extensions off (extensions.enabled false, or a legacy `+
				"extensions.mode of disabled or load_only), which loads no extension, the run's notes extension among "+
				"them", settings))
		case notes && l == "extensions.disabledExtensions="+extension:
			said = append(said, fmt.Sprintf("%s lists %s, the run's notes extension, in extensions.disabledExtensions",
				settings, extension))
		case strings.HasPrefix(l, "permissions.disableBypassPermissionsMode=") &&
			string(bytes.TrimSpace(bypass)) != "false":
			// ONLY THE BOOLEAN false LEAVES --yolo ON; a listed switch the file
			// does not hold, which never happens, is read as on.
			shown := strconv.Quote(strings.TrimPrefix(l, "permissions.disableBypassPermissionsMode="))
			if len(bypass) > 0 {
				shown = codexShown(bypass)
			}
			said = append(said, fmt.Sprintf("%s sets permissions.disableBypassPermissionsMode to %s, which turns "+
				"--yolo off, so every call of the run's tools and its notes extension are refused", settings, shown))
		}
	}
	// A DISABLED SERVER OF THE RUN'S OWN, in the home's settings or the
	// repository's (`config --list`, `--repo`, `--local`, one line an item),
	// which the run never enables back (measured on 1.0.129: the bridge off).
	for section, file := range map[string]string{"settings": settings,
		"repo": ".github/copilot/settings.json", "local": ".github/copilot/settings.local.json"} {
		for l := range strings.Lines(sections[section]) {
			name, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "disabledMcpServers=")
			if ok && slices.Contains(servers, name) {
				said = append(said, fmt.Sprintf("%s lists %s, Crewlet's own MCP server, in disabledMcpServers, which "+
					"the run never switches back on", file, name))
			}
		}
	}
	if managed != nil {
		said = append(said, copilotPolicyVerdict(file, *managed, req, servers, notes)...)
	}
	return said
}

// copilotMemoryOff is the user settings file when it turns Copilot Memory off
// (`config --list`), "" where it does not. The user's file alone: 1.0.129
// refuses `memory` at `config --repo` and `--local` as no setting a repository
// can override, and an interactive session ignores one written there by hand,
// `false` or `true`, beside the user's (measured, measured.txt).
func copilotMemoryOff(out string, paths Paths) string {
	for l := range strings.Lines(copilotGuardSections(out)["settings"]) {
		if v, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "memory="); ok && (v == "false" || v == "off") {
			return paths.CopilotSettings()
		}
	}
	return ""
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
