package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A MUSE CODE RUN SCHEDULES NOTHING FOR LATER (docs/concepts/code-sandbox.md,
// "A run schedules nothing for later"). Measured on 1.4.25: cron_create writes
// its job to the session's cron.db, and the job fires in a later run that
// continues the session. Muse has no switch for one tool: `run.toolset` is an
// allowlist that also drops read_skill, write_todos, work_status and
// snooze_reminder, and refuses those names. So a plugin of the run's own
// refuses the three tools through a PreToolUse hook (the tool answers "tool
// blocked by hook: <reason>" and no job is written), the script confirms Muse
// reports the hook live before the harness starts, and the session's cron.db
// is removed before every launch, so a job an earlier build or a person wrote
// never fires in a run. Subagents are offered none of the three (measured).

// museCronOffPlugin is the plugin whose hook refuses Muse Code's scheduling
// tools, and museCronOffHookID that hook's id: a plugin of its own, so a
// person's switch-off of the notes plugin keeps meaning what it meant.
const (
	museCronOffPlugin = "crewlet-cron-off"
	museCronOffHookID = "pretooluse-cron-off"
)

// museSchedulingTools are Muse Code 1.4.25's scheduling tools
// (testdata/muse/1.4.25/plans/measured.txt), each refused to a run.
var museSchedulingTools = []string{"cron_create", "cron_delete", "cron_list"}

// museCronOffDeny is the hook's answer to a call of one of
// [museSchedulingTools]: Muse's PreToolUse deny, its reason handed to the model.
const museCronOffDeny = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny",` +
	`"permissionDecisionReason":"Crewlet switches Muse Code's scheduling off: a run schedules nothing for later."}}`

// museCronOffScript is the hook's script: the deny for a call whose tool_name
// is one of [museSchedulingTools], in Muse's compact JSON or spaced, nothing
// for any other; a tool_name inside a call's input is escaped, so never
// matches. FAILS OPEN WITHIN ITS RUN: Muse goes on without a hook it timed out
// or killed ([museHookTimeout]; measured for PostToolUse), so a call then
// schedules, the model is told so, and a recurrence could fire in that run.
// The window is a short script's; the cron.db removal ([museCronJobsGone])
// holds every later run, and alone covers a release that renames tool_name or
// adds a tool until its bump re-measures the tools.
func museCronOffScript() string {
	var cases []string
	for _, tool := range museSchedulingTools {
		cases = append(cases, `*'"tool_name":"`+tool+`"'*`, `*'"tool_name": "`+tool+`"'*`)
	}
	return "i=$(cat)\ncase \"$i\" in " + strings.Join(cases, "|") + ") printf '%s' " +
		shellword.Quote(museCronOffDeny) + ";; esac\n"
}

// museCronOffScriptPath is the hook script's path in the plugin's package:
// Muse reads an argument after the interpreter as a file of the package, and
// refuses to install a plugin naming one it cannot read (measured on 1.4.25).
const museCronOffScriptPath = "hooks/cron-off.sh"

// museCronOffManifest is the plugin's manifest: the one PreToolUse hook. A
// `matcher` would narrow it to the three tools, but 1.4.25 refuses the field
// on a native plugin, so the script picks the calls.
func museCronOffManifest() ([]byte, error) {
	hooks := []map[string]any{{"id": museCronOffHookID, "event": "PreToolUse",
		"command": []string{"sh", museCronOffScriptPath}, "timeoutMs": museHookTimeout.Milliseconds(), "async": false}}
	return json.MarshalIndent(map[string]any{
		"schemaVersion": 1, "name": museCronOffPlugin, "displayName": "Crewlet scheduling off", "version": "1.0.0",
		"description": "Refuses Muse Code's scheduling tools to a Crewlet run, which schedules nothing for later.",
		"compat":      map[string]string{"source": "native", "manifestDir": ".muse-plugin"},
		"capabilities": map[string]any{"skills": []any{}, "developerPrompts": []any{}, "mcpServers": []any{},
			"commands": []any{}, "reminders": []any{}, "hooks": hooks},
	}, "", "  ")
}

// writeMuseCronOff writes the plugin's package ([Paths.MuseCronOffPlugin]).
func writeMuseCronOff(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	manifest, err := museCronOffManifest()
	if err != nil {
		return err
	}
	dir := paths.MuseCronOffPlugin()
	if err = box.WriteFile(ctx, dir+"/.muse-plugin/plugin.json", manifest); err != nil {
		return fmt.Errorf("executor: writing the run's plugin that switches Muse Code's scheduling off: %w", err)
	}
	if err = box.WriteFile(ctx, dir+"/"+museCronOffScriptPath, []byte(museCronOffScript())); err != nil {
		return fmt.Errorf("executor: writing the run's hook that switches Muse Code's scheduling off: %w", err)
	}
	return nil
}

// museCronOff is the part of a run's script that installs and approves the
// plugin and refuses the run unless `muse plugins inspect` then reports it
// active and its hook trusted and enabled: anything else, a managed policy or
// an answer of another shape included, would leave the tools on, so it fails
// closed, and so does an active plugin whose package digest is not the one
// Muse gave for the run's install (the digest the notes plugin's hooks are
// counted by). A person's switch-off (the plugin disabled, the hook rejected)
// is read first and refuses the run, which never switches it back on. It comes
// before the MCP servers are added, since an approval rewrites the settings.
func museCronOff(paths Paths) string {
	q := shellword.Quote
	errs := q(paths.WorkDir() + "/muse-cron-off-error")
	installed := q(paths.MuseCronOffInstall())
	digest := func(at string) string { return "awk -v at=" + at + " " + shellword.Quote(museJSONAt) }
	inspect := `muse plugins inspect ` + museCronOffPlugin + ` --json < /dev/null 2> /dev/null`
	refuse := `printf 'crewlet: %s. The run was refused before Muse Code started.\n' "$cw" >&2; exit 1`
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`ci=$(%s); cw=`, inspect)
	line(`case "$ci" in *'"active": false'*|*'"status": "trusted_disabled"'*) cw="the box home switches off Muse Code's plugin %[1]s, which refuses its scheduling tools to the run, and the run never switches it back on (muse plugins enable %[1]s, or approve it)"; %[2]s;; esac`,
		museCronOffPlugin, refuse)
	line(`muse plugins remove %s --json < /dev/null > /dev/null 2>&1`, museCronOffPlugin)
	line(`if ! { muse plugins install %s --scope user --json < /dev/null > %s 2> %s && muse plugins approve %s --json < /dev/null > /dev/null 2>> %s; }; then cw="Muse Code would not install the run's plugin %s, which refuses its scheduling tools: $(head -c 400 %s 2> /dev/null)"; %s; fi`,
		q(paths.MuseCronOffPlugin()), installed, errs, museCronOffPlugin, errs, museCronOffPlugin, errs, refuse)
	line(`rm -f %s; ci=$(%s)`, errs, inspect)
	line(`case "$ci" in *'"active": true'*) case "$ci" in *'"status": "trusted_enabled"'*) ;; *) cw="Muse Code reports the hook of the run's plugin %[1]s, which refuses its scheduling tools, as $(printf '%%s' "$ci" | sed -n 's/.*"status": "\([a-z_]*\)".*/\1/p' | head -n 1), not trusted and enabled"; %[2]s;; esac;; *) cw="Muse Code does not report the run's plugin %[1]s, which refuses its scheduling tools, as active"; %[2]s;; esac`,
		museCronOffPlugin, refuse)
	line(`gi=$(%[1]s < %[2]s 2> /dev/null); ga=$(printf '%%s\n' "$ci" | %[5]s); [ -n "$gi" ] && [ "$ga" = "$gi" ] || { cw="Muse Code's active plugin %[3]s, which refuses its scheduling tools, is not the package the run installed (it reports ${ga:-no digest}, the install ${gi:-none})"; %[4]s; }`,
		digest("installed.package_sha256"), installed, museCronOffPlugin, refuse, digest("record.package_sha256"))
	return b.String()
}

// museCronJobsGone is the part of a run's script that removes the jobs the
// session's directory holds, its cron.db and that store's journal, write-ahead
// and rebuild files, subagents' included, before the harness starts: Muse
// fires a job in whichever later run continues its session (measured on
// 1.4.25), and rebuilds an empty store. A removal that fails refuses the run.
func museCronJobsGone(paths Paths) string {
	return fmt.Sprintf(`for z in %s/*/*/*/"$s"; do [ ! -d "$z" ] || find "$z" -name 'cron.db*' -exec rm -f {} + || { echo 'crewlet: the jobs Muse Code'"'"'s session holds could not be removed, so they could fire in the run, and it does not start' >&2; exit 1; }; done
`, shellword.Quote(paths.MuseSessions()))
}

// museJSONAt is the awk printing the one string a JSON document on stdin
// holds at the dotted path `at`, as Muse Code answers it (the install's
// `installed.package_sha256`, inspect's `record.package_sha256`, measured on
// 1.4.25), however it is laid out: nothing where the document is cut short, or
// holds no string there or more than one, so no line elsewhere is read as it.
const museJSONAt = `{ doc = doc $0 "\n" }
END {
	n = length(doc); d = 0; hits = 0
	for (i = 1; i <= n; i++) {
		c = substr(doc, i, 1)
		if (c == "\"") {
			s = ""
			for (i++; i <= n; i++) {
				c = substr(doc, i, 1)
				if (c == "\\") { s = s c substr(doc, i + 1, 1); i++; continue }
				if (c == "\"") break
				s = s c
			}
			if (d > 0 && obj[d] && wantkey[d]) { key[d] = s; wantkey[d] = 0; continue }
			p = ""
			for (j = 1; j <= d; j++) p = p (j > 1 ? "." : "") key[j]
			if (p == at) { hits++; got = s }
		} else if (c == "{") { d++; obj[d] = 1; wantkey[d] = 1; key[d] = "" }
		else if (c == "[") { d++; obj[d] = 0; key[d] = "[]" }
		else if (c == "}" || c == "]") d--
		else if (c == "," && obj[d]) wantkey[d] = 1
	}
	if (hits == 1 && d == 0) print got
}`
