package executor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A MUSE CODE RUN'S HOOK REFUSES ITS SCHEDULING TOOLS AND NOTHING ELSE: run on
// the PreToolUse inputs Muse 1.4.25 handed it in a recorded run
// (testdata/muse/1.4.25/cron-off/hook-inputs.jsonl), it answers Muse's deny,
// with a reason, for each of cron_create, cron_delete and cron_list, and
// nothing for a shell or read call, one whose input names cron_create
// included. The plugin's one hook is that script, on PreToolUse, with no
// `matcher`, which 1.4.25 refuses on a native plugin. Mutations, each red:
// drop a tool from the list; match the tool's name anywhere in the input;
// answer allow; leave the reason out; key the hook on another event.
func TestAMuseRunsHookRefusesItsSchedulingToolsAndNothingElse(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the run's hook", "install a POSIX shell")
	raw, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", "cron-off", "hook-inputs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]bool{}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		input := lines.Text()
		var call struct {
			Tool string `json:"tool_name"`
		}
		if err := json.Unmarshal([]byte(input), &call); err != nil || call.Tool == "" {
			t.Fatalf("a recorded hook input does not read: %v\n%s", err, input)
		}
		cmd := exec.Command(sh, "-c", museCronOffScript())
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the hook on %s: %v", call.Tool, err)
		}
		if len(out) == 0 {
			if slices.Contains(museSchedulingTools, call.Tool) {
				t.Errorf("the hook let %s through", call.Tool)
			}
			continue
		}
		var answer struct {
			Specific struct {
				Event    string `json:"hookEventName"`
				Decision string `json:"permissionDecision"`
				Reason   string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out, &answer); err != nil {
			t.Fatalf("the hook's answer to %s is no JSON: %v\n%s", call.Tool, err, out)
		}
		if a := answer.Specific; a.Event != "PreToolUse" || a.Decision != "deny" || a.Reason == "" {
			t.Errorf("the hook answered %s with %+v, want a PreToolUse deny with a reason", call.Tool, a)
		}
		if !slices.Contains(museSchedulingTools, call.Tool) {
			t.Errorf("the hook refused %s, which schedules nothing", call.Tool)
		}
		refused[call.Tool] = true
	}
	for _, tool := range museSchedulingTools {
		if !refused[tool] {
			t.Errorf("no recorded input of %s was refused: the fixture lacks it or the hook let it through", tool)
		}
	}
	manifest, err := museCronOffManifest()
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name         string `json:"name"`
		Capabilities struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Capabilities.Hooks) != 1 || m.Name != museCronOffPlugin {
		t.Fatalf("the plugin %q has hooks %v, want one", m.Name, m.Capabilities.Hooks)
	}
	h := m.Capabilities.Hooks[0]
	if _, matcher := h["matcher"]; matcher || h["event"] != "PreToolUse" || h["id"] != museCronOffHookID ||
		!slices.Equal(anyStrings(h["command"]), []string{"sh", museCronOffScriptPath}) {
		t.Errorf("the plugin's hook is %v, want %s on PreToolUse running sh %s, no matcher", h, museCronOffHookID,
			museCronOffScriptPath)
	}
}

// anyStrings is a decoded JSON array of strings.
func anyStrings(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	return out
}

// THE JOBS A MUSE SESSION HOLDS ARE GONE BEFORE ITS RUN STARTS: its cron.db
// and that store's other files, a subagent's included, are removed from the
// session's directory, and another session's are left; the script removes
// them after its session is settled and before Muse starts. Measured on
// 1.4.25: a job fires in a later run continuing its session, with its tools
// gone too, and none fires once the store is removed, Muse rebuilding it
// empty. Mutations, each red: remove nothing; one file name alone; the run's
// session alone, not its subagents'; every session's; run it after the launch.
func TestAMuseSessionsJobsAreGoneBeforeItsRunStarts(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	paths := Paths{Home: t.TempDir()}
	const run, other = "11111111-2222-4333-8444-555555555555", "99999999-2222-4333-8444-555555555555"
	day := filepath.Join(paths.MuseSessions(), "2026", "12", "17")
	jobs := []string{"cron.db", "cron.db-wal", "cron.db-shm", "cron.db-journal", "cron.db-rebuild",
		"subagent/child/cron.db"}
	for _, session := range []string{run, other} {
		for _, f := range append([]string{"session.jsonl"}, jobs...) {
			path := filepath.Join(day, session, f)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out, err := exec.Command(sh, "-c", "s="+run+"\n"+museCronJobsGone(paths)).CombinedOutput(); err != nil {
		t.Fatalf("the removal: %v\n%s", err, out)
	}
	for _, f := range jobs {
		if _, err := os.Stat(filepath.Join(day, run, f)); !os.IsNotExist(err) {
			t.Errorf("the run's session still holds %s (%v)", f, err)
		}
		if _, err := os.Stat(filepath.Join(day, other, f)); err != nil {
			t.Errorf("another session's %s went: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(day, run, "session.jsonl")); err != nil {
		t.Errorf("the run's conversation went with its jobs: %v", err)
	}
	script := museScript(sandbox.RunRequest{Brief: "go"}, Session{ID: run}, paths, sandbox.JobStopGrace)
	gone, launch := strings.Index(script, museCronJobsGone(paths)), strings.Index(script, "muse exec")
	if gone < 0 || launch < 0 || gone > launch || gone < strings.Index(script, "s="+run) {
		t.Errorf("the script removes the jobs at %d, its session settled at %d and Muse launched at %d", gone,
			strings.Index(script, "s="+run), launch)
	}
}

// A RECORDED MUSE RUN UNDER THIS SCRIPT SCHEDULED NOTHING AND FIRED NOTHING
// (testdata/muse/1.4.25/cron-off/measured.txt, the hook's inputs beside it):
// each scheduling call answered Muse's "tool blocked by hook: " and the hook's
// reason, joined to its input by call id, every other call ran, and the store
// stayed empty; a job written with the plugin switched off around `muse exec`
// fired in no request of the run continuing its session, its store removed
// first. The case goes red where the hook's reason is changed unmeasured.
func TestARecordedMuseRunScheduledNothingAndFiredNoJobItsSessionHeld(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "muse", "1.4.25", "cron-off")
	raw, err := os.ReadFile(filepath.Join(dir, "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var deny struct {
		Specific struct {
			Reason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(museCronOffDeny), &deny); err != nil {
		t.Fatal(err)
	}
	record, seeded, ok := strings.Cut(string(raw), "\n# run b: ")
	if !ok || strings.Count(string(raw), "\ncron_jobs: []\n") != 2 {
		t.Fatalf("the record lacks its two runs or an empty store after each:\n%s", raw)
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(record, "\n") {
		var item struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(line), &item) == nil && item.Type == "function_call_output" {
			outputs[item.CallID] = item.Output
		}
	}
	inputs, err := os.ReadFile(filepath.Join(dir, "hook-inputs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(inputs)), "\n") {
		var call struct {
			Tool string `json:"tool_name"`
			ID   string `json:"tool_use_id"`
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		out, found := outputs[call.ID]
		blocked := out == "tool blocked by hook: "+deny.Specific.Reason
		if !found || blocked != slices.Contains(museSchedulingTools, call.Tool) {
			t.Errorf("Muse answered %s (%s) with %q (recorded: %v)", call.Tool, call.ID, out, found)
		}
	}
	first, continued, ok := strings.Cut(seeded, `"content": "SECONDBRIEF finish"`)
	if !ok || !strings.Contains(first, `"output": "Scheduled `) || strings.Contains(continued, "SCHEDFIRE") {
		t.Errorf("the record does not show a job written and then fired in no request of the continuing run:\n%s", seeded)
	}
}

// A MUSE RUN STARTS ONLY WHERE MUSE REPORTS THE PLUGIN THAT REFUSES ITS
// SCHEDULING TOOLS LIVE: active, its hook trusted_enabled, as 1.4.25's `muse
// plugins inspect --json` answers once installed and approved (measured;
// review_needed before the approval, trusted_disabled after a rejection), and
// the package digest the install's answer gave (both report one, measured). A
// person's switch-off refuses the run untouched; an install Muse refuses, an
// answer of another status, digest or none refuse it too. Mutations, each
// red: skip the first inspect; accept any status, any digest, or an answer
// without "active": true; drop the install's error.
func TestAMuseRunStartsOnlyWhereMuseReportsItsSchedulingOffLive(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	const ours = "sha256:c0ff"
	inspect := func(active bool, status, digest string) string {
		return fmt.Sprintf("{\n  \"active\": %v,\n  \"record\": {\n    \"package_sha256\": %q\n  },\n  \"runtime_capabilities\": [\n    {\n      \"status\": %q\n    }\n  ]\n}\n",
			active, digest, status)
	}
	live := inspect(true, "trusted_enabled", ours)
	installAnswer := "{\n  \"installed\": {\n    \"package_sha256\": \"" + ours + "\"\n  }\n}\n"
	for name, tc := range map[string]struct {
		before, after, installErr string
		answer                    string   // the install's answer, ours where empty
		fails                     []string // nil: the script passes
		installs                  bool
	}{
		"installed and approved":      {after: live, installs: true},
		"an earlier run's copy, live": {before: live, after: live, installs: true},
		"a person disabled it":        {before: inspect(false, "trusted_enabled", ours), fails: []string{"switches off", "muse plugins enable crewlet-cron-off"}},
		"a person rejected its hook":  {before: inspect(true, "trusted_disabled", ours), fails: []string{"switches off", "never switches it back on"}},
		"Muse refused the install":    {installErr: "plugin file is not readable", installs: true, fails: []string{"would not install", "plugin file is not readable"}},
		"its hook awaits review":      {after: inspect(true, "review_needed", ours), installs: true, fails: []string{"as review_needed, not trusted and enabled"}},
		"inspect answers nothing":     {installs: true, fails: []string{"does not report the run's plugin crewlet-cron-off", "as active"}},
		"another package is active": {after: inspect(true, "trusted_enabled", "sha256:beef"), installs: true,
			fails: []string{"is not the package the run installed (it reports sha256:beef, the install " + ours + ")"}},
		"the install names no digest": {answer: "{\n}\n", after: live, installs: true,
			fails: []string{"is not the package the run installed (it reports " + ours + ", the install none)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			paths := Paths{Home: dir}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.answer == "" {
				tc.answer = installAnswer
			}
			for f, body := range map[string]string{"before": tc.before, "after": tc.after, "install-error": tc.installErr,
				"answer": tc.answer,
				"muse": `#!/bin/sh
printf '%s\n' "$*" >> "$D/calls"
case "$1 $2" in
"plugins inspect") if [ -e "$D/installed" ]; then cat "$D/after"; else cat "$D/before"; fi;;
"plugins install") if [ -s "$D/install-error" ]; then cat "$D/install-error" >&2; exit 1; fi; : > "$D/installed"; cat "$D/answer";;
esac
`} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(sh, "-c", museCronOff(paths)+"echo LAUNCHED")
			cmd.Env = append(os.Environ(), "D="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if installed := strings.Contains(string(calls), "plugins install "+paths.MuseCronOffPlugin()); installed != tc.installs {
				t.Errorf("the script installed the plugin: %v, want %v:\n%s", installed, tc.installs, calls)
			}
			if tc.fails == nil {
				if err != nil || !strings.HasSuffix(string(out), "LAUNCHED\n") {
					t.Fatalf("a run Muse reports live did not start: %v\n%s", err, out)
				}
				if !strings.Contains(string(calls), "plugins approve crewlet-cron-off") {
					t.Errorf("the script did not approve the plugin's hook:\n%s", calls)
				}
				return
			}
			if err == nil || strings.Contains(string(out), "LAUNCHED") {
				t.Fatalf("the run started:\n%s", out)
			}
			for _, want := range append(tc.fails, "The run was refused before Muse Code started.") {
				if !strings.Contains(string(out), want) {
					t.Errorf("the refusal does not say %q:\n%s", want, out)
				}
			}
		})
	}
}

// MUSE'S PACKAGE DIGEST IS READ AT ITS PATH, AND ONLY THERE: the run's check
// reads Muse Code 1.4.25's real answers (an install's, testdata/muse/1.4.25,
// and an approved inspect's of a probe plugin, its cron-off directory) at
// `installed.package_sha256` and `record.package_sha256`, under every awk a
// box may carry; a key of that name elsewhere, a path holding two strings, or
// an answer cut short reads as none, so the check refuses. Mutations, each
// red: read the first package_sha256 anywhere; take the last of two; read a
// cut answer.
func TestMusesPackageDigestIsReadAtItsPathAndOnlyThere(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	inspect := read("cron-off/inspect-approved.json")
	cases := []struct{ doc, at, want string }{
		{read("plugin-install.json"), "installed.package_sha256",
			"sha256:bf6b9b8c173702da61ca05d5b607aec0e1946cc50e6ae1294c31fec64ca0574c"},
		{inspect, "record.package_sha256", "sha256:3e685693ec6e8d0b8d9135d6e2fe9048c251e01cae92fb64dfb1a8caa693c627"},
		{inspect, "package_sha256", ""},
		{inspect[:strings.Index(inspect, `"source"`)], "record.package_sha256", ""}, // past its digest, cut
		{`{"record":{"package_sha256":"sha256:a","package_sha256":"sha256:b"}}`, "record.package_sha256", ""},
		{`{"plugin":{"package_sha256":"sha256:a"},"record":{"x":["a\"b",{"package_sha256":"sha256:c"}],"package_sha256":"sha256:d"}}`,
			"record.package_sha256", "sha256:d"},
	}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for i, c := range cases {
			cmd := exec.Command("sh", "-c", awk.with("awk -v at="+c.at+" "+shellword.Quote(museJSONAt)))
			cmd.Stdin = strings.NewReader(c.doc)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("case %d: %v", i, err)
			}
			if got := strings.TrimSuffix(string(out), "\n"); got != c.want {
				t.Errorf("case %d reads %q at %s, want %q", i, got, c.at, c.want)
			}
		}
	})
}
