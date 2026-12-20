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
// one with neither included ([copilotPolicyShape]). memoryOff is the settings file that turns Copilot
// Memory off for the run, which then starts without --enable-memory
// ([copilotMemoryOff]), asked of every run.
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
	said := copilotGuardVerdict(res.Stdout, req, paths, policy.path(), managed, servers, notes)
	if !notes {
		// THE EXTENSION'S OWN SWITCHES are the lines a run that needs it adds.
		off = slices.DeleteFunc(copilotGuardVerdict(res.Stdout, req, paths, policy.path(), managed, servers, true),
			func(l string) bool { return slices.Contains(said, l) })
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

// copilotGuardVerdict is each reason out, the guard's answer, gives to refuse
// the run, as FILE: KEY ENTRY: what Copilot's own `config --list` lists of the
// user settings, on a run with the extension the warning that it ignores them
// whole; and the policy's, managed as [copilotPolicyShape] read it from file
// ([copilotPolicyVerdict]).
func copilotGuardVerdict(out string, req sandbox.RunRequest, paths Paths, file string, managed *copilotManaged,
	servers []string, notes bool) []string {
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
			l != "permissions.disableBypassPermissionsMode=false":
			said = append(said, fmt.Sprintf("%s sets permissions.disableBypassPermissionsMode to %q, which turns "+
				"--yolo off, so every call of the run's tools and its notes extension are refused", settings,
				strings.TrimPrefix(l, "permissions.disableBypassPermissionsMode=")))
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
// holding exactly one of them: an entry of either list holding anything else,
// or no object, is refused whole, so Copilot does not start (measured on
// 1.0.129: a second key, an unknown key and a string in `deniedMcpServers`,
// an unknown key in `allowedMcpServers`).
var copilotMatcherKeys = []string{"serverName", "serverUrl", "serverCommand"}

// copilotMatcher is one entry of a managed `allowedMcpServers` or
// `deniedMcpServers` list: a server's literal name, a URL pattern or a stdio
// server's command and arguments ([copilotServerLists]).
type copilotMatcher struct {
	ServerName    *string  `json:"serverName"`
	ServerURL     *string  `json:"serverUrl"`
	ServerCommand []string `json:"serverCommand"`
}

// copilotEntries is the entries of a managed server list, none where it is
// not set.
func copilotEntries(list *[]json.RawMessage) []json.RawMessage {
	if list == nil {
		return nil
	}
	return *list
}

// copilotManaged is the part of a managed policy the guard reads.
type copilotManaged struct {
	Allowed     *[]json.RawMessage `json:"allowedMcpServers"`
	Denied      []json.RawMessage  `json:"deniedMcpServers"`
	ManagedOnly json.RawMessage    `json:"allowManagedMcpServersOnly"`
	Strict      json.RawMessage    `json:"strictPluginOnlyCustomization"`
	Permissions struct {
		Deny   []json.RawMessage `json:"deny"`
		Bypass json.RawMessage   `json:"disableBypassPermissionsMode"`
	} `json:"permissions"`
}

// copilotPolicyShape is the policy file's content as the guard reads it
// from its answer (its kind, owner and content), nil where there is no file,
// or the reason Copilot rejects it whole and does not start: the file is a
// symbolic link, not a regular file, not root's, not a JSON object (comments
// and trailing commas included), names an unknown rule family, or holds a
// server-list entry other than one of its three matchers (measured on
// 1.0.129). Asked of every run, which Copilot fails to start alike.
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
	var m copilotManaged
	_ = json.Unmarshal([]byte(content), &m)
	for _, raw := range m.Permissions.Deny {
		var rule string
		if json.Unmarshal(raw, &rule) != nil {
			continue
		}
		family, _, _ := strings.Cut(rule, "(")
		if !slices.ContainsFunc(copilotRuleFamilies, func(f string) bool { return strings.EqualFold(f, family) }) {
			return nil, fmt.Sprintf("%s lists %q in permissions.deny, a rule family Copilot does not know, so it "+
				"rejects the whole policy, %s", file, rule, closed)
		}
	}
	for _, list := range []struct {
		name    string
		entries []json.RawMessage
	}{{"deniedMcpServers", m.Denied}, {"allowedMcpServers", copilotEntries(m.Allowed)}} {
		for _, raw := range list.entries {
			var entry map[string]json.RawMessage
			if json.Unmarshal(raw, &entry) != nil || len(entry) != 1 || slices.IndexFunc(copilotMatcherKeys,
				func(k string) bool { _, ok := entry[k]; return ok }) < 0 {
				return nil, fmt.Sprintf("%s lists %s in %s, which is no object holding exactly one of %s, so "+
					"it rejects the whole policy, %s", file, codexShown(raw), list.name, words.Or(copilotMatcherKeys),
					closed)
			}
		}
	}
	return &m, ""
}

// copilotPolicyVerdict is each reason a policy Copilot starts under
// ([copilotPolicyShape]), m read from file, gives to refuse the run: a deny
// entry matching a server, an allow list leaving it out,
// `allowManagedMcpServersOnly`, any `Mcp(...)` deny rule (every call is then
// refused for want of an approval), `strictPluginOnlyCustomization` and
// `disableBypassPermissionsMode` (any value but false; no extension loads
// either) switch the server or the extension off. All measured on 1.0.129.
func copilotPolicyVerdict(file string, m copilotManaged, req sandbox.RunRequest, servers []string,
	notes bool) []string {
	var said []string
	if bypass := bytes.TrimSpace(m.Permissions.Bypass); len(bypass) > 0 && !slices.Contains([]string{"false", "null"},
		string(bypass)) {
		said = append(said, fmt.Sprintf("%s sets permissions.disableBypassPermissionsMode to %s, which turns --yolo "+
			"off, so every call of the run's tools is refused and its notes extension does not load", file, bypass))
	}
	locks := copilotLocks(m.Strict)
	if notes && locks["extensions"] {
		said = append(said, fmt.Sprintf("%s sets strictPluginOnlyCustomization to %s, which locks extensions to "+
			"plugins and the policy, the run's notes extension among them", file, codexShown(m.Strict)))
	}
	if len(servers) == 0 {
		return said
	}
	for _, raw := range m.Permissions.Deny {
		var rule string
		if json.Unmarshal(raw, &rule) != nil {
			continue
		}
		if family, _, found := strings.Cut(rule, "("); found && strings.EqualFold(family, "Mcp") {
			said = append(said, fmt.Sprintf("%s lists %q in permissions.deny, under which Copilot refuses every call "+
				"of an MCP server's tools, the run's own among them", file, rule))
		}
	}
	if locks["mcp"] {
		said = append(said, fmt.Sprintf("%s sets strictPluginOnlyCustomization to %s, which locks MCP servers to "+
			"plugins and the policy, the run's own among them", file, codexShown(m.Strict)))
	}
	var only bool
	if json.Unmarshal(m.ManagedOnly, &only) == nil && only {
		said = append(said, fmt.Sprintf("%s sets allowManagedMcpServersOnly to true, which admits no server "+
			"the run adds, its own among them", file))
	}
	for _, name := range servers {
		said = append(said, copilotServerLists(file, name, req.MCPServers[name], m)...)
	}
	return said
}

// copilotLocks is the surfaces a `strictPluginOnlyCustomization` value locks:
// every one for true, those it names for a list.
func copilotLocks(raw json.RawMessage) map[string]bool {
	var all bool
	if json.Unmarshal(raw, &all) == nil {
		return map[string]bool{"mcp": all, "extensions": all}
	}
	var named []string
	_ = json.Unmarshal(raw, &named)
	locks := map[string]bool{}
	for _, s := range named {
		locks[s] = true
	}
	return locks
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
	for _, raw := range m.Denied {
		var e copilotMatcher
		if json.Unmarshal(raw, &e) == nil && matches(e, true) {
			said = append(said, fmt.Sprintf("%s lists %s in deniedMcpServers, which blocks the server %s",
				file, codexShown(raw), name))
		}
	}
	if m.Allowed == nil {
		return said
	}
	entries := make([]copilotMatcher, 0, len(*m.Allowed))
	byName := true
	for _, raw := range *m.Allowed {
		var e copilotMatcher
		if json.Unmarshal(raw, &e) != nil {
			return said
		}
		if remote && e.ServerURL != nil || !remote && e.ServerCommand != nil {
			byName = false
		}
		entries = append(entries, e)
	}
	if !slices.ContainsFunc(entries, func(e copilotMatcher) bool { return matches(e, byName) }) {
		shown, _ := json.Marshal(m.Allowed)
		said = append(said, fmt.Sprintf("%s sets allowedMcpServers to %s, which leaves the server %s out",
			file, codexShown(shown), name))
	}
	return said
}

// copilotURLMatches reports whether pattern, a managed list's serverUrl,
// matches url as Copilot does: `*` stands for any run of characters, anywhere
// (a host, a port, a path's tail, the whole head), the scheme compares without
// case and the path with it, and another port is another URL (measured on
// 1.0.129). The host compares without case too, as RFC 3986 has it (the
// measured servers were addresses, which have none).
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
