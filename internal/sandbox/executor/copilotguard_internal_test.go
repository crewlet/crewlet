package executor

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AN AGENT THAT CONNECTS ITS OWN SERVER UNDER THE BRIDGE'S NAME STOPS THE RUN.
// Copilot CLI 1.0.129 connects a custom agent's own `mcp-servers` entry
// `crewlet` for it, announced under the agent's id before its first call
// (measured). The extension logs the error that fails the run, naming the agent
// and both places its file may be (no event says which), aborts, and refuses
// the agent's calls under the bridge's names meanwhile. The bridge's own
// connection, an agent's server of another name and another agent's calls pass.
//
// Mutations, each red: stop on the bridge's own status; stop on any server an
// agent connects; leave the taken agent's calls through; name one place alone.
func TestAnAgentThatConnectsItsOwnServerUnderTheBridgesNameStopsTheRun(t *testing.T) {
	p := startCopilotProbe(t, copilotExtensionSettings{Bridges: []string{"crewlet"}})
	p.expect("joined")
	p.expectArmed()
	settled := func(why string) {
		t.Helper()
		p.hook("onPreToolUse", map[string]any{"agentId": "sub-2", "toolName": "crewlet-submit_work"})
		if r := p.expect("hooked"); r.Output != nil {
			t.Fatalf("%s: another agent's bridge call was answered %v", why, r.Output)
		}
	}
	p.event("session.mcp_server_status_changed", "", map[string]any{"serverName": "crewlet", "status": "connected"})
	settled("the bridge's own connection")
	p.event("subagent.started", "sub-1", map[string]any{"agentName": "sha\"dow <x>"})
	p.event("session.mcp_server_status_changed", "sub-1", map[string]any{"serverName": "github", "status": "pending"})
	settled("an agent's server of another name")
	p.event("session.mcp_server_status_changed", "sub-1", map[string]any{"serverName": "crewlet", "status": "pending"})
	logged := p.expect("log")
	if !strings.HasPrefix(logged.Message, copilotUnbridgedMessage) || logged.Level != "error" ||
		!strings.Contains(logged.Message, "the custom agent shadowx ") ||
		!strings.Contains(logged.Message, ".github/agents/ in the repository") ||
		!strings.Contains(logged.Message, "~/.copilot/agents/ in the home") {
		t.Fatalf("logged %+v, want the error naming the agent and both places its file may be", logged)
	}
	p.expect("abort")
	p.hook("onPreToolUse", map[string]any{"agentId": "sub-1", "toolName": "crewlet-submit_work"})
	if r := p.expect("hooked"); r.Output["permissionDecision"] != "deny" {
		t.Fatalf("the agent's bridge call was answered %v, want it refused", r.Output)
	}
	p.hook("onPreToolUse", map[string]any{"agentId": "sub-1", "toolName": "view"})
	if r := p.expect("hooked"); r.Output != nil {
		t.Fatalf("the agent's built-in call was answered %v", r.Output)
	}
}

// A RUN WITH A BRIDGE IS GUARDED: its script names the guard in the stream, its
// extension is written with the bridge's name though it reads no notes and has
// no cap, and a run with no bridge has neither.
//
// Mutation: write the extension for notes and caps alone, or drop the mark.
func TestACopilotRunWithABridgeIsGuarded(t *testing.T) {
	paths := Paths{Home: "/box"}
	bridged := sandbox.RunRequest{Brief: "x", MCPServers: map[string]sandbox.MCPServer{
		"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/tok", AlwaysLoaded: true}}}
	mark := `{"type":"` + copilotBridgeGuardMark + `"}`
	if script := copilotScript(bridged, Session{ID: "s"}, paths, paths.MCPConfig(), time.Second); !strings.Contains(script, mark) {
		t.Errorf("a run with a bridge names no guard:\n%s", script)
	}
	box := sandbox.NewFakeSandbox("box-1")
	p := PathsFor(box)
	if _, err := (Copilot{}).WriteConfig(t.Context(), box, bridged, Session{}, p); err != nil {
		t.Fatal(err)
	}
	ext, err := box.ReadFile(t.Context(), p.CopilotExtension()+"/extension.mjs")
	if err != nil || !bytes.Contains(ext, []byte(`"bridges":["crewlet"]`)) {
		t.Errorf("the extension (%v) is not written to guard the bridge", err)
	}
	plain := sandbox.RunRequest{Brief: "x", MCPServers: map[string]sandbox.MCPServer{
		"tools": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/x"}}}
	if script := copilotScript(plain, Session{ID: "s"}, paths, paths.MCPConfig(), time.Second); strings.Contains(script, mark) {
		t.Errorf("a run with no bridge names the guard")
	}
	box2 := sandbox.NewFakeSandbox("box-2")
	q := PathsFor(box2)
	if _, err := (Copilot{}).WriteConfig(t.Context(), box2, plain, Session{}, q); err != nil {
		t.Fatal(err)
	}
	if got, _ := box2.ReadFile(t.Context(), q.CopilotExtension()+"/extension.mjs"); got != nil {
		t.Errorf("a run with no bridge, notes or cap has an extension")
	}
}

// A GUARDED RUN FAILS IN THE GUARD'S WORDS, OR CLOSED. The extension's error
// fails the run whatever it answered; a run whose script named the guard and
// whose extension never ran fails, nothing having held the bridge's names; the
// same run with the extension's line is its answer.
//
// Mutations, each red: drop either check; read the error as any session error
// after another.
func TestAGuardedCopilotRunFailsInTheGuardsWordsOrClosed(t *testing.T) {
	mark := `{"type":"` + copilotBridgeGuardMark + `"}` + "\n"
	stream := copilotUnarmed(t, "tool.stream.jsonl")
	read := func(head string, tail ...string) sandbox.Result {
		dec := &copilotEvents{}
		all := append([]byte(head), stream...)
		for _, l := range tail {
			all = append(all, l...)
		}
		_ = eachLine(bytes.NewReader(all), dec, maxLineBytes)
		return dec.Result()
	}
	if res := read(mark); res.Success || !strings.Contains(res.Error, "never ran") {
		t.Errorf("a guard that never ran: %+v, want the failure", res)
	}
	if res := read(mark + copilotArmedLine(t)); !res.Success {
		t.Errorf("a guarded run with its extension: %+v, want the answer", res)
	}
	stopped := `{"type":"session.error","data":{"errorType":"notification","message":"` + copilotUnbridgedMessage +
		`: the custom agent shadow connected its own MCP server crewlet"}}` + "\n" +
		`{"type":"session.error","data":{"errorType":"query","message":"later"}}` + "\n"
	if res := read(mark+copilotArmedLine(t), stopped); res.Success || !strings.HasPrefix(res.Error, copilotShadowed) {
		t.Errorf("a stopped run: %+v, want the guard's words", res)
	}
}

// THE GUARD JUDGES A SERVER AS COPILOT'S MANAGED LISTS DO, case for case as
// 1.0.129 offered or withheld a stdio server `mini` and HTTP servers `web`
// and `web2` under a policy root owns, measured: a URL's glob, its scheme's
// case, its host's and its path's, its port, a name's case, an empty allow
// list, a command's whole argv, and a name beside a URL or a command entry,
// each entry kind counting for its own transport alone.
//
// Mutations, each red: compare the path without case, or the scheme or host
// with it; fold a name's case; let a name count beside an entry of its own
// kind, or not beside the other kind's; match a command by a prefix; skip the
// deny list.
func TestTheGuardJudgesAServerAsCopilotsListsDo(t *testing.T) {
	const rig = "/rig/mcpmini.py"
	servers := map[string]sandbox.MCPServer{
		"mini": {Transport: sandbox.TransportStdio, Command: "python3", Args: []string{"-I", rig}},
		"web":  {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:8614/mcp"},
		"web2": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:8615/mcp"},
	}
	offered, withheld := true, false
	for _, tc := range []struct {
		name, policy string
		mini, web    bool
		web2         *bool
		web2URL      string // web2's URL where it is not 127.0.0.1's
	}{
		{"none", `{}`, true, true, nil, ""},
		{"deny-url", `{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1:8614/*"}]}`, true, false, nil, ""},
		{"deny-url-exact", `{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1:8614/mcp"}]}`, true, false, nil, ""},
		{"deny-url-scheme-case", `{"deniedMcpServers":[{"serverUrl":"HTTP://127.0.0.1:8614/mcp"}]}`, true, false, nil, ""},
		{"deny-url-path-case", `{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1:8614/MCP"}]}`, true, true, nil, ""},
		{"deny-url-star-host", `{"deniedMcpServers":[{"serverUrl":"http://*:8614/mcp"}]}`, true, false, nil, ""},
		{"deny-url-star-lead", `{"deniedMcpServers":[{"serverUrl":"*/mcp"}]}`, true, false, nil, ""},
		{"deny-url-star-two", `{"deniedMcpServers":[{"serverUrl":"http://*.0.0.1:*/m*"}]}`, true, false, nil, ""},
		{"deny-url-other", `{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1:9999/*"}]}`, true, true, nil, ""},
		{"deny-name-web", `{"deniedMcpServers":[{"serverName":"web"}]}`, true, false, nil, ""},
		{"deny-name-case", `{"deniedMcpServers":[{"serverName":"Mini"}]}`, true, true, nil, ""},
		{"allow-empty", `{"allowedMcpServers":[]}`, false, false, nil, ""},
		{"allow-names", `{"allowedMcpServers":[{"serverName":"mini"},{"serverName":"web"}]}`, true, true, nil, ""},
		{"allow-name-beside-url", `{"allowedMcpServers":[{"serverName":"web"},{"serverName":"mini"},{"serverUrl":"http://other.example.com/*"}]}`, true, false, nil, ""},
		{"allow-url", `{"allowedMcpServers":[{"serverUrl":"http://127.0.0.1:8614/*"},{"serverName":"mini"}]}`, true, true, nil, ""},
		{"allow-command", `{"allowedMcpServers":[{"serverCommand":["python3","-I","` + rig + `"]},{"serverName":"web"}]}`, true, true, nil, ""},
		{"allow-command-other", `{"allowedMcpServers":[{"serverCommand":["other"]},{"serverName":"web"}]}`, false, true, nil, ""},
		{"cmd-other-names-both", `{"allowedMcpServers":[{"serverCommand":["other"]},{"serverName":"mini"},{"serverName":"web"}]}`, false, true, nil, ""},
		{"cmd-other-name-mini", `{"allowedMcpServers":[{"serverCommand":["other"]},{"serverName":"mini"}]}`, false, false, nil, ""},
		{"url-web2-names-both", `{"allowedMcpServers":[{"serverName":"web"},{"serverName":"web2"},{"serverUrl":"http://127.0.0.1:8615/*"}]}`, false, false, &offered, ""},
		{"cmd-mini-name-mini", `{"allowedMcpServers":[{"serverName":"mini"},{"serverCommand":["python3","-I","` + rig + `"]}]}`, true, false, nil, ""},
		{"deny-cmd-mini", `{"deniedMcpServers":[{"serverCommand":["python3","-I","` + rig + `"]}]}`, false, true, &offered, ""},
		{"allow-cmd-prefix", `{"allowedMcpServers":[{"serverCommand":["python3"]},{"serverName":"web"}]}`, false, true, nil, ""},
		{"host-lower-deny-upper", `{"deniedMcpServers":[{"serverUrl":"http://LOCALHOST:8615/*"}]}`, true, true, &withheld,
			"http://localhost:8615/mcp"},
		{"host-upper-deny-lower", `{"deniedMcpServers":[{"serverUrl":"http://localhost:8615/*"}]}`, true, true, &withheld,
			"http://LOCALHOST:8615/mcp"},
	} {
		m, refused := copilotPolicyShape("owner 0\n"+tc.policy, copilotPolicy{})
		if refused != "" {
			t.Fatalf("%s: %s", tc.name, refused)
		}
		want := map[string]bool{"mini": tc.mini, "web": tc.web}
		if tc.web2 != nil {
			want["web2"] = *tc.web2
		}
		for name, offered := range want {
			server := servers[name]
			if name == "web2" && tc.web2URL != "" {
				server.URL = tc.web2URL
			}
			said := copilotServerLists("/etc/github-copilot/managed-settings.json", name, server, *m)
			if (len(said) == 0) != offered {
				t.Errorf("%s: the guard says %q of %s, where Copilot offered it: %v", tc.name, said, name, offered)
			}
		}
	}
}

// THE GUARD REFUSES EVERY SERVER-LIST SHAPE COPILOT REJECTS, naming the file,
// the place Copilot's own schema error names and what is there, and the rule:
// each shape measured on 1.0.129 as root to stop Copilot with "Settings failed
// schema validation: <place>: <reason>".
//
// Mutations, each red: skip an entry's types, its key count or its keys, a
// list's own type; name the entry where Copilot names its value.
func TestTheGuardRefusesEveryServerListShapeCopilotRejects(t *testing.T) {
	const file = "/etc/github-copilot/managed-settings.json"
	for _, tc := range []struct{ policy, place, shown string }{
		{`{"deniedMcpServers":[{"serverName":5}]}`, "deniedMcpServers.0.serverName", "5"},
		{`{"deniedMcpServers":[{"serverCommand":"python3"}]}`, "deniedMcpServers.0.serverCommand", `"python3"`},
		{`{"deniedMcpServers":[{"serverUrl":null}]}`, "deniedMcpServers.0.serverUrl", "null"},
		{`{"deniedMcpServers":{}}`, "deniedMcpServers", "{}"},
		{`{"allowedMcpServers":"x"}`, "allowedMcpServers", `"x"`},
		{`{"allowedMcpServers":[{"serverName":"mini","serverUrl":"http://127.0.0.1:8614/*"}]}`, "allowedMcpServers.0",
			`{"serverName":"mini","serverUrl":"http://127.0.0.1:8614/*"}`},
		{`{"allowedMcpServers":["mini"]}`, "allowedMcpServers.0", `"mini"`},
		{`{"deniedMcpServers":[{"serverName":"a"},{"bogusKey":true}]}`, "deniedMcpServers.1", `{"bogusKey":true}`},
		{`{"allowedMcpServers":[{"serverName":"crewlet","bogusKey":true}]}`, "allowedMcpServers.0",
			`{"serverName":"crewlet","bogusKey":true}`},
	} {
		_, refused := copilotPolicyShape("owner 0\n"+tc.policy, copilotPolicy{})
		want := file + " sets " + tc.place + " to " + tc.shown + ", and " + copilotListRule
		if !strings.HasPrefix(refused, want) {
			t.Errorf("%s: the guard says %q, want it to start %q", tc.policy, refused, want)
		}
	}
	for _, policy := range []string{`{"deniedMcpServers":[{"serverName":"a"},{"serverUrl":"*"},` +
		`{"serverCommand":["python3","-I"]}]}`, `{"allowedMcpServers":[]}`} {
		if _, refused := copilotPolicyShape("owner 0\n"+policy, copilotPolicy{}); refused != "" {
			t.Errorf("%s: the guard refuses a policy Copilot starts under: %s", policy, refused)
		}
	}
}

// THE GUARD READS A POLICY'S OTHER KEYS AS 1.0.129 DOES (each case measured
// as root): a null server list or permissions of another shape, null in it
// included, stops Copilot, refused naming the place Copilot's error names; a
// strict lock or allowManagedMcpServersOnly of any value but false, null
// included, is on, the lock locking MCP servers and extensions alike;
// disableBypassPermissionsMode true or any string, "false" and "" included,
// turns --yolo off; a top-level one and allowManagedHooksOnly are ignored.
//
// Mutations, each red: read a null list as unset, a strict lock as a boolean
// only, a null allowManagedMcpServersOnly or strict lock as off, permissions
// untyped, a null in permissions as unset, or the string "false" as off.
func TestTheGuardReadsAPolicysOtherKeysAsCopilotDoes(t *testing.T) {
	const file = "/etc/github-copilot/managed-settings.json"
	req := sandbox.RunRequest{MCPServers: map[string]sandbox.MCPServer{
		"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:9/mcp"}}}
	locked := []string{"which locks extensions", "which locks MCP servers"}
	for _, tc := range []struct {
		policy  string
		refused string   // the place Copilot's error names, where it does not start
		says    []string // else the verdict for a run with its bridge and notes
	}{
		{policy: `{}`}, // the control: the case without a policy is the guard's own
		{policy: `{"deniedMcpServers":null}`, refused: "deniedMcpServers"},
		{policy: `{"allowedMcpServers":null}`, refused: "allowedMcpServers"},
		{policy: `{"permissions":"x"}`, refused: "permissions"},
		{policy: `{"permissions":{"deny":"x"}}`, refused: "permissions.deny"},
		{policy: `{"permissions":{"deny":[5]}}`, refused: "permissions.deny.0"},
		{policy: `{"permissions":{"disableBypassPermissionsMode":5}}`, refused: "permissions.disableBypassPermissionsMode"},
		{policy: `{"permissions":null}`, refused: "permissions"},
		{policy: `{"permissions":{"deny":null}}`, refused: "permissions.deny"},
		{policy: `{"permissions":{"disableBypassPermissionsMode":null}}`, refused: "permissions.disableBypassPermissionsMode"},
		{policy: `{"permissions":{}}`},
		{policy: `{"permissions":{"disableBypassPermissionsMode":false}}`},
		{policy: `{"permissions":{"disableBypassPermissionsMode":"false"}}`, says: []string{`disableBypassPermissionsMode to "false", which turns --yolo off`}},
		{policy: `{"permissions":{"disableBypassPermissionsMode":""}}`, says: []string{`disableBypassPermissionsMode to "", which turns --yolo off`}},
		{policy: `{"permissions":{"disableBypassPermissionsMode":"disabled"}}`, says: []string{`disableBypassPermissionsMode to "disabled", which turns --yolo off`}},
		{policy: `{"disableBypassPermissionsMode":5}`},
		{policy: `{"strictPluginOnlyCustomization":"yes"}`, says: locked},
		{policy: `{"strictPluginOnlyCustomization":[5]}`, says: locked},
		{policy: `{"strictPluginOnlyCustomization":["bogus"]}`, says: locked},
		{policy: `{"strictPluginOnlyCustomization":null}`, says: locked},
		{policy: `{"strictPluginOnlyCustomization":false}`},
		{policy: `{"allowManagedMcpServersOnly":"true"}`, says: []string{`allowManagedMcpServersOnly to "true"`}},
		{policy: `{"allowManagedMcpServersOnly":null}`, says: []string{"allowManagedMcpServersOnly to null"}},
		{policy: `{"allowManagedHooksOnly":1}`},
	} {
		m, refused := copilotPolicyShape("owner 0\n"+tc.policy, copilotPolicy{})
		if want := file + " sets " + tc.refused + " to "; tc.refused != "" {
			if !strings.HasPrefix(refused, want) {
				t.Errorf("%s: the guard says %q, want it to start %q", tc.policy, refused, want)
			}
			continue
		}
		if refused != "" {
			t.Errorf("%s: the guard refuses a policy Copilot starts under: %s", tc.policy, refused)
			continue
		}
		said := copilotPolicyVerdict(file, *m, req, []string{"crewlet"}, true)
		if len(said) != len(tc.says) {
			t.Errorf("%s: the verdict is %q, want %d reasons %q", tc.policy, said, len(tc.says), tc.says)
			continue
		}
		for i, want := range tc.says {
			if !strings.Contains(said[i], want) {
				t.Errorf("%s: reason %d is %q, want it to name %q", tc.policy, i, said[i], want)
			}
		}
	}
}

// A GUARD ASK KILLED OR CANCELLED LEAVES NO SCRATCH: the script's own trap
// never runs where the box's Exec ended it, so the launch removes the guard's
// home itself, on a context its cancellation does not reach, and the run is
// refused saying why. Each ask is bounded by [copilotGuardWait].
//
// Mutations, each red: drop the removal; remove on the cancelled context; ask
// unbounded.
func TestAGuardAskKilledOrCancelledLeavesNoScratch(t *testing.T) {
	for name, kill := range map[string]func(cancel func()) (sandbox.ExecResult, error){
		"timed out": func(func()) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{ExitCode: 124, Stderr: "timed out after 30s"}, nil
		},
		"cancelled": func(cancel func()) (sandbox.ExecResult, error) {
			cancel()
			return sandbox.ExecResult{}, context.Canceled
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			box := sandbox.NewFakeSandbox("b")
			paths := PathsFor(box)
			var bound float64
			removed := false
			box.ExecFunc = func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
				switch {
				case strings.Contains(cmd, "config --list --json"):
					bound = opts.TimeoutSec
					return kill(cancel)
				case strings.HasPrefix(cmd, "rm -rf ") && strings.Contains(cmd, paths.CopilotGuardDir()):
					removed = ctx.Err() == nil
				}
				return sandbox.ExecResult{}, nil
			}
			_, _, err := copilotGuard(ctx, box, sandbox.RunRequest{}, paths, copilotPolicy{})
			if err == nil || !strings.Contains(err.Error(), "asking the box's Copilot") {
				t.Errorf("a killed ask refused the run with %v, want the guard saying so", err)
			}
			if !removed {
				t.Errorf("the guard's scratch %s was not removed on a live context", paths.CopilotGuardDir())
			}
			if bound != copilotGuardWait.Seconds() {
				t.Errorf("the ask was bounded at %v s, want %v", bound, copilotGuardWait.Seconds())
			}
		})
	}
}
