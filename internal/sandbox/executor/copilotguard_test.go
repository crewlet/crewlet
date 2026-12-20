package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// copilotGuardStandIn is a `copilot` that answers the guard as Copilot 1.0.129
// does, from the row's planted answers: `config --list` prints
// $HOME/answer.settings (its stdout and stderr, as the guard reads them
// together) and keeps the settings it was asked about, and with --repo or
// --local $HOME/answer.repo or answer.local; it records any other question
// ($HOME/asked.other). As the run it records its start and its arguments
// ($HOME/started) and finishes.
const copilotGuardStandIn = `#!/bin/sh
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; esac
case "$1 $2" in
"config --list") case "$3" in --repo|--local) cat "$HOME/answer.${3#--}" 2> /dev/null; exit 0;; esac
  cp "$COPILOT_HOME/settings.json" "$HOME/asked.settings"; cat "$HOME/answer.settings" 2> /dev/null; exit 0;;
mcp\ *|config\ *) printf '%s\n' "$*" >> "$HOME/asked.other"; exit 0;;
esac
s= p=; for a; do [ "$p" = --session-id ] && s=$a; p=$a; done
cat > /dev/null; printf '%s\n' "$@" > "$HOME/started"
printf '{"type":"session.start","data":{"sessionId":"%s"}}\n' "$s"
[ ! -f "$COPILOT_HOME/extensions/crewlet-notes/extension.mjs" ] ||
  echo '{"type":"session.info","data":{"message":"crewlet: the run'"'"'s extension is running"}}'
echo '{"type":"assistant.message","data":{"messageId":"m1","content":"done","toolRequests":[]}}'
printf '{"type":"result","sessionId":"%s","exitCode":0}\n' "$s"
`

// A HOME OR A MACHINE'S POLICY CANNOT SWITCH COPILOT'S BRIDGE OR NOTES
// EXTENSION OFF UNSEEN (1.0.129 ranks nothing of the run's above them). Before
// any write, a run is refused naming file, key and entry where its user or
// repository settings (asked only under a .git) disable the bridge, switch the
// extension or --yolo off or are ignored whole, the policy blocks either, or
// Copilot rejects the policy whole (a plain run too); else it starts, a home
// MCP file Copilot rejects too. The user's memory off drops --enable-memory, a
// plain run too; a repository's changes nothing. Mutations, each red: drop the
// guard or any check; skip a plain run's policy shape; ask without the run's
// key; check what the run lacks; fold a name's case or a URL's path; read an
// allow list's names beside its URLs; name no entry; mistake memory's flag or
// tier; ask a repository's tiers outside one; read the home's bypass as printed.
func TestCopilotsBridgeAndExtensionCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const (
		policy   = "/policy/managed-settings.json"
		settings = "/.copilot/settings.json"
		closed   = "so Copilot does not start"
		dropped  = "Warning: Ignoring values from settings.json because it could not be loaded. Check the file for invalid settings.\n"
	)
	for name, tc := range map[string]struct {
		home, settings, policy string
		repo, local            string // `config --list --repo` and `--local`
		linked, notOwned, dir  bool
		bridgeOnly, notesOnly  bool
		plain                  bool   // neither bridge nor notes
		outside                bool   // no .git above the start directory, repo or local planted
		mcpFile                string // the home's mcp-config.json
		memoryOff              bool   // the run starts without --enable-memory
		switchOffCase
	}{
		"nothing switches either off": {settings: "experimental=true\n"},
		"entries naming others, and values Copilot keeps": {
			home:     `{"model":"m","extensions":{"mode":"load_and_augment"}}`,
			settings: "experimental=true\nextensions.mode=load_and_augment\nextensions.disabledExtensions=user:other\nextensions.disabledExtensions=crewlet-notes\nmodel=m\ndisabledMcpServers=other\n",
			repo:     "disabledMcpServers=Crewlet\n", local: "disabledMcpServers=other\n",
			policy: `{"deniedMcpServers":[{"serverName":"other"},{"serverName":"Crewlet"},{"serverUrl":"http://127.0.0.1:9/MCP/*"}],
				"allowedMcpServers":[{"serverUrl":"HTTP://127.0.0.1:9/*"},{"serverName":"other"}],"allowManagedHooksOnly":true,
				"disableBypassPermissionsMode":5,"permissions":{"deny":["Shell(rm)","shell(git push)"]}}`},
		// A RUN WITHOUT NOTES OR A CAP STARTS: its extension would hand
		// only checkouts, so it is not written and the run says so once.
		"the extension's switches on a run without it": {bridgeOnly: true,
			settings:      dropped + "extensions.mode=disabled\nextensions.disabledExtensions=user:crewlet-notes\n",
			switchOffCase: switchOffCase{says: []string{"a repository cloned during the run is not handed"}}},
		"the bridge's switches on a run without it": {notesOnly: true,
			settings: "disabledMcpServers=crewlet\n",
			policy:   `{"deniedMcpServers":[{"serverName":"crewlet"}],"allowedMcpServers":[],"permissions":{"deny":["Mcp(crewlet)"]}}`},
		// A PERSON'S "memory": false WINS: the flag would outrank it.
		"the home turns memory off": {settings: "experimental=true\nmemory=false\n", memoryOff: true},
		"memory off on a run with neither bridge nor notes": {plain: true, settings: "memory=false\n",
			memoryOff: true},
		"memory on, and unset, keep the flag": {settings: "memory=true\n", repo: "memorySomething=false\n"},
		// THE USER'S FILE ALONE: 1.0.129 refuses `memory` in a repository's
		// files and ignores it there, either way (measured.txt).
		"the repository's false leaves memory on": {repo: "memory=false\n"},
		"the local file's off leaves memory on":   {local: "memory=off\n"},
		"the repository's true leaves the home's false": {settings: "memory=false\n", repo: "memory=true\n",
			memoryOff: true},
		"the local file's true leaves the home's false": {settings: "memory=false\n", local: "memory=true\n",
			memoryOff: true},
		// NO REPOSITORY, NO REPOSITORY TIER: Copilot reads none there.
		"a repository's tiers outside a repository are not asked": {outside: true,
			local: "disabledMcpServers=crewlet\n"},
		"unset on a run with neither bridge nor notes": {plain: true},
		// A POLICY COPILOT REJECTS WHOLE stops a run with neither too.
		"a policy link on a run with neither bridge nor notes": {plain: true, linked: true, policy: `{}`,
			switchOffCase: switchOffCase{fails: []string{policy + " is a symbolic link", closed}}},
		"a policy entry Copilot rejects on a run with neither bridge nor notes": {plain: true,
			policy:        `{"deniedMcpServers":["other"]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets deniedMcpServers.0 to "other"`, closed}}},
		"a policy blocking the bridge on a run with neither bridge nor notes": {plain: true,
			policy: `{"allowedMcpServers":[],"permissions":{"deny":["Mcp(crewlet)"]}}`},
		"the home disables the bridge": {settings: "experimental=true\ndisabledMcpServers=other\ndisabledMcpServers=crewlet\n",
			switchOffCase: switchOffCase{fails: []string{settings + " lists crewlet, Crewlet's own MCP server, in disabledMcpServers"}}},
		"the repository disables the bridge": {repo: "disabledMcpServers=crewlet\n",
			switchOffCase: switchOffCase{fails: []string{".github/copilot/settings.json lists crewlet, Crewlet's own MCP server"}}},
		"the repository's local file disables the bridge": {local: "disabledMcpServers=crewlet\n",
			switchOffCase: switchOffCase{fails: []string{".github/copilot/settings.local.json lists crewlet"}}},
		// `config --list` prints the mode Copilot resolves from both keys.
		"the home switches extensions off": {
			home:          `{"extensions":{"enabled":false}}`,
			settings:      "experimental=true\nextensions.enabled=false\nextensions.mode=disabled\n",
			switchOffCase: switchOffCase{fails: []string{settings + " turns extensions off"}}},
		"the home's legacy mode switches extensions off": {
			home:          `{"extensions":{"mode":"load_only"}}`,
			settings:      "experimental=true\nextensions.enabled=false\nextensions.mode=disabled\n",
			switchOffCase: switchOffCase{fails: []string{settings + " turns extensions off"}}},
		"the home's enabled outranks its legacy mode": {
			home:     `{"extensions":{"mode":"disabled","enabled":true}}`,
			settings: "experimental=true\nextensions.enabled=true\nextensions.mode=load_and_augment\n"},
		"the home disables the run's extension": {settings: "extensions.disabledExtensions=user:other\nextensions.disabledExtensions=user:crewlet-notes\n",
			switchOffCase: switchOffCase{fails: []string{settings + " lists user:crewlet-notes, the run's notes extension, in extensions.disabledExtensions"}}},
		"Copilot ignores the home's settings whole": {
			home:          `{"extensions":{"mode":"Disabled"}}`,
			settings:      dropped,
			switchOffCase: switchOffCase{fails: []string{settings + " holds a value Copilot rejects", "Ignoring values from settings.json"}}},
		// THE HOME'S BYPASS SWITCH BY ITS JSON: true or any string turns --yolo
		// off and only the boolean false leaves it on, though `config --list`
		// prints the string "false" as the boolean's line (measured on 1.0.129).
		"the home turns --yolo off": {bridgeOnly: true, home: `{"permissions":{"disableBypassPermissionsMode":true}}`,
			settings:      "permissions.disableBypassPermissionsMode=true\n",
			switchOffCase: switchOffCase{fails: []string{settings + " sets permissions.disableBypassPermissionsMode to true", "--yolo"}}},
		"the home's legacy disable turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"disable"}}`,
			settings:      "permissions.disableBypassPermissionsMode=disable\n",
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "disable"`}}},
		"a value of the home's it does not know turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"x"}}`,
			settings:      "permissions.disableBypassPermissionsMode=x\n",
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "x"`}}},
		"the home's disabled turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"disabled"}}`,
			settings:      "permissions.disableBypassPermissionsMode=disabled\n",
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "disabled"`}}},
		"the home's string false turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"false"}}`,
			settings:      "permissions.disableBypassPermissionsMode=false\n",
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "false"`}}},
		"the home's empty string turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":""}}`,
			settings:      "permissions.disableBypassPermissionsMode=\n",
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to ""`}}},
		"the home's false leaves --yolo on": {home: `{"permissions":{"disableBypassPermissionsMode":false}}`,
			settings: "permissions.disableBypassPermissionsMode=false\n"},
		// EVERY HOME MCP FILE 1.0.129 WAS MEASURED ON starts the run: its own
		// server answered beside each, whole files rejected and entries alike.
		"Copilot rejects the home's MCP file: cut short": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"local","command":"python3","args":["-I","m.py"],"tools":["*"]}},`},
		"Copilot rejects the home's MCP file: servers a number": {bridgeOnly: true, mcpFile: `{"mcpServers":5}`},
		"Copilot rejects the home's MCP file: an unknown type": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"nosuch"}}}`},
		"Copilot rejects the home's MCP file: not JSON":   {bridgeOnly: true, mcpFile: "not json"},
		"Copilot rejects the home's MCP file: an array":   {bridgeOnly: true, settings: "experimental=true\n", mcpFile: "[]"},
		"Copilot rejects the home's MCP file: no servers": {bridgeOnly: true, mcpFile: "{}"},
		"Copilot rejects an entry of the home's MCP file": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"local","command":"python3","args":["-I","m.py"],"tools":["*"]},"broken":{"type":"local"}}}`},
		"Copilot loads the home's MCP file": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"local","command":"python3","args":["-I","m.py"],"tools":["*"]}}}`},
		"the policy denies the bridge by name": {policy: `{"deniedMcpServers":[{"serverUrl":"http://other.example.com/*"},{"serverName":"crewlet"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` lists {"serverName":"crewlet"} in deniedMcpServers`}}},
		"the policy denies the bridge's URL": {policy: `{"deniedMcpServers":[{"serverUrl":"HTTP://*:9/mcp/*"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` lists {"serverUrl":"HTTP://*:9/mcp/*"} in deniedMcpServers`}}},
		"the policy allows no server": {policy: `{"allowedMcpServers":[]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers to [], which leaves the server crewlet out"}}},
		"the policy allows the bridge by name beside a URL": {policy: `{"allowedMcpServers":[{"serverName":"crewlet"},{"serverUrl":"http://other.example.com/*"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets allowedMcpServers to [{"serverName":"crewlet"},`}}},
		"the policy admits only its own servers": {policy: `{"allowManagedMcpServersOnly":true,"allowedMcpServers":[{"serverUrl":"http://127.0.0.1:9/*"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowManagedMcpServersOnly to true"}}},
		"the policy denies another server's tools": {policy: `{"permissions":{"deny":["Mcp(other/x)"]}}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` lists "Mcp(other/x)" in permissions.deny`}}},
		// A STRICT LOCK OF ANY VALUE BUT false LOCKS BOTH (measured on 1.0.129).
		"a strict list naming no surface locks MCP servers": {bridgeOnly: true,
			policy:        `{"strictPluginOnlyCustomization":["bogus"]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets strictPluginOnlyCustomization to ["bogus"], which locks MCP servers`}}},
		"a strict string locks extensions": {notesOnly: true, policy: `{"strictPluginOnlyCustomization":"yes"}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets strictPluginOnlyCustomization to "yes", which locks extensions`}}},
		"a null server list stops copilot": {plain: true, policy: `{"allowedMcpServers":null}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers to null", closed}}},
		// A NULL ANYWHERE IN A SERVER LIST'S ENTRY, or a boolean for a name,
		// stops Copilot, which names the place (measured on 1.0.129).
		"a null command stops copilot": {plain: true, policy: `{"allowedMcpServers":[{"serverCommand":[null]}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers.0.serverCommand.0 to null", closed}}},
		"a null argument stops copilot": {plain: true, policy: `{"allowedMcpServers":[{"serverCommand":["node",null]}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers.0.serverCommand.1 to null", closed}}},
		"a denied null command stops copilot": {plain: true, policy: `{"deniedMcpServers":[{"serverCommand":[null]}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0.serverCommand.0 to null", closed}}},
		"a denied null argument stops copilot": {plain: true, policy: `{"deniedMcpServers":[{"serverCommand":["node",null]}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0.serverCommand.1 to null", closed}}},
		"a null allowed URL stops copilot": {plain: true, policy: `{"allowedMcpServers":[{"serverUrl":null}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers.0.serverUrl to null", closed}}},
		"a null denied URL stops copilot": {plain: true, policy: `{"deniedMcpServers":[{"serverUrl":null}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0.serverUrl to null", closed}}},
		"a null allowed name stops copilot": {plain: true, policy: `{"allowedMcpServers":[{"serverName":null}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowedMcpServers.0.serverName to null", closed}}},
		"a null denied name stops copilot": {plain: true, policy: `{"deniedMcpServers":[{"serverName":null}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0.serverName to null", closed}}},
		"a boolean denied name stops copilot": {plain: true, policy: `{"deniedMcpServers":[{"serverName":false}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0.serverName to false", closed}}},
		"permissions of another shape stop copilot": {policy: `{"permissions":{"deny":[5]}}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets permissions.deny.0 to 5, and Copilot holds " +
				"permissions to an object", closed}}},
		"a null allowManagedMcpServersOnly admits only the policy's servers": {bridgeOnly: true,
			policy:        `{"allowManagedMcpServersOnly":null}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets allowManagedMcpServersOnly to null"}}},
		"the policy locks every surface": {policy: `{"strictPluginOnlyCustomization":true}`,
			switchOffCase: switchOffCase{fails: []string{"which locks MCP servers", "which locks extensions"}}},
		"the policy turns --yolo off": {notesOnly: true, policy: `{"permissions":{"disableBypassPermissionsMode":true}}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets permissions.disableBypassPermissionsMode to true"}}},
		"a policy value it does not know turns --yolo off": {notesOnly: true,
			policy:        `{"permissions":{"disableBypassPermissionsMode":"enabled"}}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets permissions.disableBypassPermissionsMode to "enabled"`}}},
		"the policy's false leaves --yolo on": {policy: `{"permissions":{"disableBypassPermissionsMode":false}}`},
		"the policy names an unknown rule family": {policy: `{"permissions":{"deny":["Shell(rm)","crewlet"]}}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` lists "crewlet" in permissions.deny, a rule family Copilot does not know`, closed}}},
		"the policy holds a comment": {policy: "// the machine's\n{\"allowManagedHooksOnly\":true}",
			switchOffCase: switchOffCase{fails: []string{policy + " does not hold a JSON object", closed}}},
		"the policy is not root's": {notOwned: true, policy: `{}`,
			switchOffCase: switchOffCase{fails: []string{policy + " is not owned by root", closed}}},
		"the policy is a link": {linked: true, policy: `{}`,
			switchOffCase: switchOffCase{fails: []string{policy + " is a symbolic link", closed}}},
		"the policy is a directory": {dir: true,
			switchOffCase: switchOffCase{fails: []string{policy + " is not a regular file", closed}}},
		"the policy is an array": {policy: `[]`,
			switchOffCase: switchOffCase{fails: []string{policy + " does not hold a JSON object", closed}}},
		"the policy holds a trailing comma": {policy: `{"permissions":{"deny":[]},}`,
			switchOffCase: switchOffCase{fails: []string{policy + " does not hold a JSON object", closed}}},
		"a deniedMcpServers entry holds a key Copilot does not know": {
			policy: `{"deniedMcpServers":[{"serverName":"other","bogusKey":true}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets deniedMcpServers.0 to ` +
				`{"serverName":"other","bogusKey":true}, and Copilot holds allowedMcpServers and deniedMcpServers each to ` +
				`a list of objects holding exactly one of "serverName", "serverUrl" or "serverCommand"`, closed}}},
		"a deniedMcpServers entry holds two matchers": {
			policy:        `{"deniedMcpServers":[{"serverName":"other","serverUrl":"http://other.example.com/*"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0 to {", closed}}},
		"a deniedMcpServers entry is a name alone": {policy: `{"deniedMcpServers":["crewlet"]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets deniedMcpServers.0 to "crewlet"`, closed}}},
		"an allowedMcpServers entry holds a key Copilot does not know": {
			policy: `{"allowedMcpServers":[{"serverName":"crewlet","bogusKey":true}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets allowedMcpServers.0 to ` +
				`{"serverName":"crewlet","bogusKey":true}`, closed}}},
		"a server list Copilot rejects on a run with its bridge": {policy: `{"allowedMcpServers":"x"}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets allowedMcpServers to "x"`, closed}}},
		"a rule family named in lower case denies MCP calls": {policy: `{"permissions":{"deny":["mcp(other)"]}}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` lists "mcp(other)" in permissions.deny, under which ` +
				`Copilot refuses every call`}}},
		"a rule family named in lower case is known": {policy: `{"permissions":{"deny":["shell(rm)"]}}`},
		"an unknown key beside the rule families is ignored": {
			policy: `{"permissions":{"deny":["CustomTool(x)","Domain(example.com)"],"bogusKey":true}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { box.Close(t.Context()) })
			home := box.Home()
			owner := os.Getuid()
			if tc.notOwned {
				owner++
			}
			runner := executor.NewCopilotUnderPolicy(home+policy, owner)
			if err = runner.Install(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/copilot", copilotGuardStandIn)
			if tc.home != "" {
				plant(t, box, map[string]string{".copilot/settings.json": tc.home})
			}
			plant(t, box, map[string]string{"answer.settings": tc.settings, "answer.repo": tc.repo,
				"answer.local": tc.local})
			if tc.mcpFile != "" {
				plant(t, box, map[string]string{".copilot/mcp-config.json": tc.mcpFile})
			}
			if (tc.repo != "" || tc.local != "") && !tc.outside {
				plant(t, box, map[string]string{".git/HEAD": "ref: refs/heads/main\n"})
			}
			if tc.dir {
				if err = os.MkdirAll(home+policy, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.policy != "" {
				target := "policy/managed-settings.json"
				if tc.linked {
					target = "policy/real.json"
				}
				plant(t, box, map[string]string{target: tc.policy})
				if tc.linked {
					if err = os.Symlink("real.json", home+policy); err != nil {
						t.Fatal(err)
					}
				}
			}
			req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Steer: loadsSteer}
			if tc.bridgeOnly {
				req.Steer = sandbox.SteerWiring{}
			}
			if tc.notesOnly || tc.plain {
				req.MCPServers = nil
			}
			if tc.plain {
				req.Steer = sandbox.SteerWiring{}
			}
			if len(tc.fails) == 0 {
				_, res := runToEnd(t, runner, box, req)
				checkSwitchOff(t, box, res, tc.switchOffCase)
				args, readErr := os.ReadFile(filepath.Join(home, "started"))
				if readErr != nil {
					t.Errorf("copilot never started for a run nothing switched off: %v", readErr)
				}
				if on := strings.Contains(string(args), "--enable-memory\n"); on == tc.memoryOff {
					t.Errorf("copilot was started with --enable-memory %v where the settings turn memory "+
						"off %v:\n%s", on, tc.memoryOff, args)
				}
				if tc.plain {
					return
				}
			} else {
				before, _ := os.ReadFile(home + settings)
				if _, err = runner.Start(t.Context(), box, req); err == nil {
					t.Fatal("a run whose bridge or extension something switched off started")
				}
				for _, want := range tc.fails {
					if strings.HasPrefix(want, "/") {
						want = home + want
					}
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal does not say %q:\n%v", want, err)
					}
				}
				if _, started := os.Stat(filepath.Join(home, "started")); started == nil {
					t.Error("copilot started for a refused run")
				}
				if after, _ := os.ReadFile(home + settings); string(after) != string(before) {
					t.Errorf("a refused run changed the home's settings from %q to %q", before, after)
				}
				if _, written := os.Stat(home + "/.copilot/config.json"); written == nil {
					t.Error("a refused run wrote the home's config.json")
				}
				return
			}
			var asked map[string]any
			if raw, _ := os.ReadFile(filepath.Join(home, "asked.settings")); json.Unmarshal(raw, &asked) != nil ||
				asked["experimental"] != true {
				t.Errorf("Copilot was asked about settings %s, want the run's own beside the home's", raw)
			}
			if raw, _ := os.ReadFile(filepath.Join(home, "asked.other")); len(raw) > 0 {
				t.Errorf("the guard asked Copilot more than the settings: %s", raw)
			}
		})
	}
}
