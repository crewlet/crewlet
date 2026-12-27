package executor_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotGuardStandIn is a `copilot` that answers the guard as Copilot 1.0.129
// does, from the row's planted answers, never writing to stderr: `config
// --list --json` prints the settings it was asked about (`{}` where there are
// none or they are empty) or $HOME/answer.settings in their place, and keeps
// the settings, environment and flags it was asked under ($HOME/asked.*); with
// --repo or --local it prints $HOME/answer.repo or answer.local, `{}` where
// there is none. Where $HOME/answer.fails is planted it exits 2, as an older
// Copilot does. It records any other question ($HOME/asked.other). As the run
// it records its arguments ($HOME/started) and the home's settings
// ($HOME/run.settings), saves --experimental into them, and finishes.
const copilotGuardStandIn = `#!/bin/sh
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; esac
case " $* " in *" config --list --json"*) : > "$HOME/asked.flags"
  while [ "$1" != config ]; do printf '%s\n' "$1" >> "$HOME/asked.flags"; shift; done;; esac
case "$1 $2 $3" in
"config --list --json")
  [ ! -f "$HOME/answer.fails" ] || exit 2
  case "$4" in --repo|--local)
    if [ -f "$HOME/answer.${4#--}" ]; then printf '%s\n' "$(cat "$HOME/answer.${4#--}")"; else echo '{}'; fi; exit 0;; esac
  [ ! -e "$COPILOT_HOME/settings.json" ] || cp "$COPILOT_HOME/settings.json" "$HOME/asked.settings"
  env > "$HOME/asked.env"
  if [ -f "$HOME/answer.settings" ]; then printf '%s\n' "$(cat "$HOME/answer.settings")"
  elif [ -s "$COPILOT_HOME/settings.json" ]; then printf '%s\n' "$(cat "$COPILOT_HOME/settings.json")"
  else echo '{}'; fi; exit 0;;
esac
case "$1" in mcp|config) printf '%s\n' "$*" >> "$HOME/asked.other"; exit 0;; esac
s= p=; for a; do [ "$p" = --session-id ] && s=$a; p=$a; done
cat > /dev/null; printf '%s\n' "$@" > "$HOME/started"
[ ! -e "$COPILOT_HOME/settings.json" ] || cp "$COPILOT_HOME/settings.json" "$HOME/run.settings"
for a; do [ "$a" != --experimental ] || ` + copilotSaves + `done
printf '{"type":"session.start","data":{"sessionId":"%s"}}\n' "$s"
[ ! -f "$COPILOT_HOME/extensions/$CREWLET_COPILOT_EXTENSION/extension.mjs" ] ||
  echo '{"type":"session.info","data":{"message":"crewlet: the run'"'"'s extension is running"}}'
echo '{"type":"assistant.message","data":{"messageId":"m1","content":"done","toolRequests":[]}}'
printf '{"type":"result","sessionId":"%s","exitCode":0}\n' "$s"
`

// A HOME OR A MACHINE'S POLICY CANNOT SWITCH COPILOT'S BRIDGE OR NOTES
// EXTENSION OFF UNSEEN (1.0.129 ranks nothing of the run's above them). Before
// any write, a run is refused naming file, key and entry where Copilot's answer
// for its user or repository settings (asked under a .git) disables the bridge
// or the extension or --yolo, where the policy blocks either, or Copilot
// rejects it whole (a plain run too); else it starts on the home's settings,
// held aside where Copilot answers {} for them, the home's again after; asked
// about the home's bytes in a scratch home, gone after. Mutations, red: drop
// the guard or any check; hold nothing aside on {}; say so for a blank file;
// ask about other bytes; fold a key's, a name's or a URL's case; read an answer
// of no object as unset; mistake memory's tier; ask outside a repository; keep
// the scratch; ask outside the run's environment or without its flags.
func TestCopilotsBridgeAndExtensionCannotBeSwitchedOffUnseen(t *testing.T) {
	t.Parallel()
	const (
		policy   = "/policy/managed-settings.json"
		settings = "/.copilot/settings.json"
		closed   = "so Copilot does not start"
		yoloOn   = `{"disableBypassPermissionsMode":false,"disableBypassPermissionsmode":true}`
		yoloOff  = `{"disableBypassPermissionsMode":true,"disableBypassPermissionsmode":false}`
	)
	for name, tc := range map[string]struct {
		home, policy          string
		emptyHome             bool   // the home's settings.json is there and empty
		homeLinked            bool   // the home's settings.json is a link to the person's file
		answer                string // `config --list --json`'s answer in place of the file's own
		aside, quiet          bool   // the run starts with the home's settings held aside, saying so unless quiet
		repo, local           string // `--repo` and `--local`'s answers
		askFails              bool   // it answers no --json, exiting 2
		linked, notOwned, dir bool
		bridgeOnly, notesOnly bool
		asksOnly              bool   // the run asks how it ends, with neither bridge nor notes
		plain                 bool   // neither bridge nor notes
		outside               bool   // no .git above the start directory, repo or local planted
		mcpFile               string // the home's mcp-config.json
		memoryOff             bool   // the run starts without --enable-memory
		switchOffCase
	}{
		"nothing switches either off": {},
		"entries naming others, and values Copilot keeps": {
			home: `{"model":"m","extensions":{"mode":"load_and_augment","disabledExtensions":["user:other",` +
				`"crewlet-notes"]},"disabledMcpServers":["other"]}`,
			repo: `{"disabledMcpServers":["Crewlet"]}`, local: `{"disabledMcpServers":["other"]}`,
			policy: `{"deniedMcpServers":[{"serverName":"other"},{"serverName":"Crewlet"},{"serverUrl":"http://127.0.0.1:9/MCP/*"}],
				"allowedMcpServers":[{"serverUrl":"HTTP://127.0.0.1:9/*"},{"serverName":"other"}],"allowManagedHooksOnly":true,
				"disableBypassPermissionsMode":5,"permissions":{"deny":["Shell(rm)","shell(git push)"]}}`},
		// COPILOT READS WHAT THE ENGINE'S OWN PARSE WOULD REFUSE, so the guard
		// asks it about the home's bytes, as the run starts on them.
		"a home with comments and a trailing comma": {
			home:   "// mine\n{\"model\":\"m\",\n \"memory\": false,\n}\n",
			answer: `{"model":"m","memory":false}`, memoryOff: true},
		// A RUN WITHOUT NOTES OR A CAP STARTS: its extension would hand
		// only checkouts, so it is not written and the run says so once.
		"the extension's switches on a run without it": {bridgeOnly: true,
			home:          `{"extensions":{"mode":"Disabled","disabledExtensions":["user:crewlet-notes"]}}`,
			answer:        `{"extensions":{"enabled":false,"mode":"disabled","disabledExtensions":["user:crewlet-notes"]}}`,
			switchOffCase: switchOffCase{says: []string{"a repository cloned during the run is not handed"}}},
		"the bridge's switches on a run without it": {notesOnly: true,
			home:   `{"disabledMcpServers":["crewlet"]}`,
			policy: `{"deniedMcpServers":[{"serverName":"crewlet"}],"allowedMcpServers":[],"permissions":{"deny":["Mcp(crewlet)"]}}`},
		// A PERSON'S "memory": false WINS: the flag would outrank it.
		"the home turns memory off": {home: `{"memory":false}`, memoryOff: true},
		"memory off on a run with neither bridge nor notes": {plain: true, home: `{"memory":false}`,
			memoryOff: true},
		"memory on, and unset, keep the flag": {home: `{"memory":true}`, repo: `{"memorySomething":false}`},
		// THE USER'S FILE ALONE: 1.0.129 refuses `memory` in a repository's
		// files and ignores it there, either way (measured.txt).
		"the repository's false leaves memory on": {repo: `{"memory":false}`},
		"the local file's false leaves memory on": {local: `{"memory":false}`},
		"the repository's true leaves the home's false": {home: `{"memory":false}`, repo: `{"memory":true}`,
			memoryOff: true},
		"the local file's true leaves the home's false": {home: `{"memory":false}`, local: `{"memory":true}`,
			memoryOff: true},
		// NO REPOSITORY, NO REPOSITORY TIER: Copilot reads none there.
		"a repository's tiers outside a repository are not asked": {outside: true,
			local: `{"disabledMcpServers":["crewlet"]}`},
		"unset on a run with neither bridge nor notes": {plain: true},
		// A POLICY COPILOT REJECTS WHOLE stops a run with neither too.
		"a policy link on a run with neither bridge nor notes": {plain: true, linked: true, policy: `{}`,
			switchOffCase: switchOffCase{fails: []string{policy + " is a symbolic link", closed}}},
		"a policy entry Copilot rejects on a run with neither bridge nor notes": {plain: true,
			policy:        `{"deniedMcpServers":["other"]}`,
			switchOffCase: switchOffCase{fails: []string{policy + ` sets deniedMcpServers.0 to "other"`, closed}}},
		"a policy blocking the bridge on a run with neither bridge nor notes": {plain: true,
			policy: `{"allowedMcpServers":[],"permissions":{"deny":["Mcp(crewlet)"]}}`},
		"the home disables the bridge": {home: `{"disabledMcpServers":["other","crewlet"]}`,
			switchOffCase: switchOffCase{fails: []string{settings + " lists crewlet, Crewlet's own MCP server, in disabledMcpServers"}}},
		"the repository disables the bridge": {repo: `{"disabledMcpServers":["crewlet"]}`,
			switchOffCase: switchOffCase{fails: []string{".github/copilot/settings.json lists crewlet, Crewlet's own MCP server"}}},
		"the repository's local file disables the bridge": {local: `{"disabledMcpServers":["crewlet"]}`,
			switchOffCase: switchOffCase{fails: []string{".github/copilot/settings.local.json lists crewlet"}}},
		// COPILOT ANSWERS EXTENSIONS RESOLVED, `enabled` and `mode` both.
		"the home switches extensions off": {
			home:          `{"extensions":{"enabled":false}}`,
			answer:        `{"extensions":{"enabled":false,"mode":"disabled"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " turns extensions off"}}},
		"the home switches extensions off on a run that only asks how it ends": {asksOnly: true,
			home:          `{"extensions":{"enabled":false}}`,
			answer:        `{"extensions":{"enabled":false,"mode":"disabled"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " turns extensions off"}}},
		"the home's legacy mode switches extensions off": {
			home:          `{"extensions":{"mode":"load_only"}}`,
			answer:        `{"extensions":{"enabled":false,"mode":"disabled"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " turns extensions off"}}},
		"the home's enabled outranks its legacy mode": {
			home:   `{"extensions":{"mode":"disabled","enabled":true}}`,
			answer: `{"extensions":{"enabled":true,"mode":"load_and_augment"}}`},
		"the home disables the run's extension": {
			home:          `{"extensions":{"disabledExtensions":["user:other","user:crewlet-notes"]}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " lists user:crewlet-notes, the run's notes extension, in extensions.disabledExtensions"}}},
		// COPILOT APPLIES NONE OF A FILE IT ANSWERS `{}` FOR: one it rejects,
		// under any key, which then loads no extension even under
		// --experimental, or one holding nothing it applies (measured on
		// 1.0.129). The run starts with it held aside, saying so where it held
		// anything; no warning of Copilot's decides it.
		"Copilot rejects the home's settings for an unrelated value": {
			home: `{"memory":"off"}`, answer: `{}`, aside: true},
		"Copilot rejects the home's settings for a value of another type": {
			home: `{"model":5}`, answer: `{}`, aside: true},
		"Copilot answers the home's settings with nothing, rejecting none": {
			home: `{"theme":5}`, answer: `{}`, aside: true},
		"Copilot rejects the home's settings for their extensions": {
			home: `{"extensions":{"mode":"Disabled"}}`, answer: `{}`, aside: true},
		"Copilot rejects the home's settings turning --yolo off": {bridgeOnly: true,
			home: `{"memory":"off","permissions":{"disableBypassPermissionsMode":true}}`, answer: `{}`, aside: true},
		"Copilot rejects the home's linked settings": {homeLinked: true,
			home: `{"model":5}`, answer: `{}`, aside: true},
		"the home's settings hold a comment alone": {home: "// mine\n", answer: `{}`, aside: true},
		"the home's settings are empty":            {emptyHome: true, aside: true, quiet: true},
		"the home's settings are an object":        {home: " {}\n", answer: `{}`, aside: true, quiet: true},
		// THE HOME'S BYPASS SWITCH AS COPILOT'S ANSWER HAS IT: true or any
		// string turns --yolo off and only the boolean false leaves it on; a
		// top-level key's case it folds or not, of two spellings the last
		// winning, and inside `permissions` only the exact key counts in either
		// order (measured on 1.0.129).
		"the home turns --yolo off": {bridgeOnly: true, home: `{"permissions":{"disableBypassPermissionsMode":true}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " sets permissions.disableBypassPermissionsMode to true", "--yolo"}}},
		"the home's legacy disable turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"disable"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "disable"`}}},
		"a value of the home's it does not know turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"x"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "x"`}}},
		"the home's disabled turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"disabled"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "disabled"`}}},
		"the home's string false turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":"false"}}`,
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to "false"`}}},
		"the home's empty string turns --yolo off": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsMode":""}}`,
			switchOffCase: switchOffCase{fails: []string{settings + ` sets permissions.disableBypassPermissionsMode to ""`}}},
		"the home's false leaves --yolo on": {home: `{"permissions":{"disableBypassPermissionsMode":false}}`},
		"the home's switch under a key Copilot reads in another case": {bridgeOnly: true,
			home:          `{"Permissions":{"disableBypassPermissionsMode":true}}`,
			answer:        `{"permissions":{"disableBypassPermissionsMode":true}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " sets permissions.disableBypassPermissionsMode to true"}}},
		// AN UNKNOWN KEY ALONE IS ANSWERED, so the file is not held aside.
		"the home's switch under a key Copilot ignores in another case": {
			home: `{"permissionS":{"disableBypassPermissionsMode":true}}`},
		"the home's switch beside a spelling Copilot ignores": {bridgeOnly: true,
			home:          `{"permissions":` + yoloOff + `}`,
			switchOffCase: switchOffCase{fails: []string{settings + " sets permissions.disableBypassPermissionsMode to true"}}},
		"the home's switch after a spelling Copilot ignores": {bridgeOnly: true,
			home:          `{"permissions":{"disableBypassPermissionsmode":false,"disableBypassPermissionsMode":true}}`,
			switchOffCase: switchOffCase{fails: []string{settings + " sets permissions.disableBypassPermissionsMode to true"}}},
		"a spelling of the home's switch Copilot ignores": {home: `{"permissions":` + yoloOn + `}`},
		"a spelling of the home's switch Copilot ignores, first": {
			home: `{"permissions":{"disableBypassPermissionsmode":true,"disableBypassPermissionsMode":false}}`},
		// AN ANSWER OF NO OBJECT, or a Copilot without --json, refuses the run.
		"Copilot answers its JSON listing with no object": {
			answer: "error: unexpected argument '--json' found",
			switchOffCase: switchOffCase{fails: []string{"answered `config --list --json` for", settings +
				` with "error: unexpected argument '--json' found", not an object`}}},
		"Copilot answers its JSON listing with permissions of another type": {
			answer: `{"permissions":true}`,
			switchOffCase: switchOffCase{fails: []string{"answered `config --list --json` for", settings +
				" with permissions true, not an object"}}},
		"Copilot answers its JSON listing with servers of another type": {
			answer: `{"disabledMcpServers":"crewlet"}`,
			switchOffCase: switchOffCase{fails: []string{"answered `config --list --json` for", settings +
				` with disabledMcpServers "crewlet", not a list of strings`}}},
		"Copilot answers no JSON listing": {home: `{"model":"m"}`, askFails: true,
			switchOffCase: switchOffCase{fails: []string{"copilot config --list --json exited 2", "from 1.0.129 on"}}},
		// EVERY HOME MCP FILE 1.0.129 WAS MEASURED ON starts the run: its own
		// server answered beside each, whole files rejected and entries alike.
		"Copilot rejects the home's MCP file: cut short": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"local","command":"python3","args":["-I","m.py"],"tools":["*"]}},`},
		"Copilot rejects the home's MCP file: servers a number": {bridgeOnly: true, mcpFile: `{"mcpServers":5}`},
		"Copilot rejects the home's MCP file: an unknown type": {bridgeOnly: true,
			mcpFile: `{"mcpServers":{"mini":{"type":"nosuch"}}}`},
		"Copilot rejects the home's MCP file: not JSON":   {bridgeOnly: true, mcpFile: "not json"},
		"Copilot rejects the home's MCP file: an array":   {bridgeOnly: true, mcpFile: "[]"},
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
		// COPILOT READS THE POLICY'S KEYS EXACTLY at every level, in either
		// order: a key in another case is one it ignores, or in a server
		// list's entry one it rejects (measured on 1.0.129).
		"the policy's switch under a key in another case": {policy: `{"Permissions":{"disableBypassPermissionsMode":true}}`},
		"the policy's switch in another case":             {policy: `{"permissions":{"disableBypassPermissionsmode":true}}`},
		"the policy's switch beside a spelling in another case": {notesOnly: true,
			policy:        `{"permissions":` + yoloOff + `}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets permissions.disableBypassPermissionsMode to true"}}},
		"the policy's switch after a spelling in another case": {notesOnly: true,
			policy:        `{"permissions":{"disableBypassPermissionsmode":false,"disableBypassPermissionsMode":true}}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets permissions.disableBypassPermissionsMode to true"}}},
		"a spelling of the policy's switch in another case": {policy: `{"permissions":` + yoloOn + `}`},
		"a spelling of the policy's switch in another case, first": {
			policy: `{"permissions":{"disableBypassPermissionsmode":true,"disableBypassPermissionsMode":false}}`},
		"the policy's strict lock in another case": {policy: `{"StrictPluginOnlyCustomization":true}`},
		"the policy's allow list in another case":  {policy: `{"allowedmcpservers":[]}`},
		"a server list's entry naming its key in another case": {plain: true,
			policy:        `{"deniedMcpServers":[{"servername":"mini"}]}`,
			switchOffCase: switchOffCase{fails: []string{policy + " sets deniedMcpServers.0 to {", closed}}},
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
			paths := executor.PathsFor(box)
			owner := os.Getuid()
			if tc.notOwned {
				owner++
			}
			runner := executor.NewCopilotUnderPolicy(home+policy, owner)
			if err = runner.Install(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			writeBoxStandIn(t, box, paths.BinDir()+"/copilot", copilotGuardStandIn)
			// A login profile turning Copilot offline and naming a provider, which
			// the run unsets, and a token Copilot would sign in by, which it drops.
			plant(t, box, map[string]string{".profile": "export COPILOT_OFFLINE=true " +
				"COPILOT_PROVIDER_BASE_URL=http://profile.invalid GITHUB_COPILOT_GITHUB_TOKEN=gho_profile\n"})
			switch {
			case tc.homeLinked:
				plant(t, box, map[string]string{"dotfiles/copilot-settings.json": tc.home})
				if err = os.MkdirAll(home+"/.copilot", 0o700); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(home+"/dotfiles/copilot-settings.json", home+settings); err != nil {
					t.Fatal(err)
				}
			case tc.home != "" || tc.emptyHome:
				plant(t, box, map[string]string{".copilot/settings.json": tc.home})
			}
			for file, answer := range map[string]string{"answer.settings": tc.answer,
				"answer.repo": tc.repo, "answer.local": tc.local} {
				if answer != "" {
					plant(t, box, map[string]string{file: answer})
				}
			}
			if tc.askFails {
				plant(t, box, map[string]string{"answer.fails": ""})
			}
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
			req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Steer: loadsSteer,
				Env: map[string]string{"CREWLET_GUARD_RUN_ENV": "the-runs-own", "GH_TOKEN": "gho_runs"}}
			if tc.bridgeOnly {
				req.Steer = sandbox.SteerWiring{}
			}
			if tc.notesOnly || tc.plain {
				req.MCPServers = nil
			}
			if tc.plain {
				req.Steer = sandbox.SteerWiring{}
			}
			if tc.asksOnly {
				req.MCPServers, req.Steer, req.Hold = nil, sandbox.SteerWiring{}, "http://127.0.0.1:9/hold"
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
				if !strings.Contains(string(args), "--experimental\n") {
					t.Errorf("copilot was started without --experimental, so it loads no extension:\n%s", args)
				}
				started := tc.home
				if tc.aside {
					started = ""
				}
				checkSettingsAre(t, home, "run.settings", "the run started on", started, tc.home != "" || tc.emptyHome)
				// THE HOME'S OWN AGAIN once the run ends, Copilot's save undone.
				after, afterErr := os.ReadFile(home + settings)
				if had := tc.home != "" || tc.emptyHome; had != (afterErr == nil) || string(after) != tc.home {
					t.Errorf("the home's settings read %q (%v) after the run, want its own %q", after, afterErr, tc.home)
				}
				if fi, lerr := os.Lstat(home + settings); tc.homeLinked && (lerr != nil || fi.Mode()&os.ModeSymlink == 0) {
					t.Errorf("the home's linked settings are no link after the run (%v)", lerr)
				}
				stderr := boxFile(t, box, paths.Err())
				note := "Copilot applies none of " + home + settings + " (its `config --list --json` answers {})"
				if said := strings.Contains(stderr, "Copilot applies none of"); said != (tc.aside && !tc.quiet) ||
					said && !strings.Contains(stderr, note) {
					t.Errorf("the run's stderr says the settings are held aside %v, want %v, as %q:\n%s", said,
						tc.aside && !tc.quiet, note, stderr)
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
			}
			if _, left := os.Lstat(paths.CopilotGuardDir()); left == nil {
				t.Errorf("the guard left its scratch %s behind", paths.CopilotGuardDir())
			}
			if tc.askFails {
				return
			}
			checkSettingsAre(t, home, "asked.settings", "Copilot was asked about", tc.home, tc.home != "" || tc.emptyHome)
			env, _ := os.ReadFile(filepath.Join(home, "asked.env"))
			for _, want := range []string{"COPILOT_HOME=" + paths.CopilotGuardDir() + "/home\n", "COPILOT_AUTO_UPDATE=false\n",
				"CREWLET_GUARD_RUN_ENV=the-runs-own\n",
				"COPILOT_GITHUB_TOKEN=gho_runs\n"} {
				if !strings.Contains("\n"+string(env), "\n"+want) {
					t.Errorf("Copilot was asked without %q in the run's environment:\n%s", want, env)
				}
			}
			flags, _ := os.ReadFile(filepath.Join(home, "asked.flags"))
			for _, want := range []string{"--experimental\n", "--yolo\n"} {
				if !strings.Contains("\n"+string(flags), "\n"+want) {
					t.Errorf("Copilot was asked without the run's %q:\n%s", strings.TrimSpace(want), flags)
				}
			}
			for _, unset := range []string{"COPILOT_OFFLINE", "COPILOT_PROVIDER_BASE_URL", "GITHUB_COPILOT_GITHUB_TOKEN"} {
				if strings.Contains("\n"+string(env), "\n"+unset+"=") {
					t.Errorf("Copilot was asked with the profile's %s, which the run unsets:\n%s", unset, env)
				}
			}
			if raw, _ := os.ReadFile(filepath.Join(home, "asked.other")); len(raw) > 0 {
				t.Errorf("the guard asked Copilot more than the settings: %s", raw)
			}
		})
	}
}

// checkSettingsAre fails t unless the stand-in's record file under home holds
// the home's settings byte for byte, or is absent where the home had none.
func checkSettingsAre(t *testing.T, home, file, what, want string, there bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, file))
	switch {
	case !there && err == nil:
		t.Errorf("%s settings %q in a home that has none", what, raw)
	case there && (err != nil || string(raw) != want):
		t.Errorf("%s settings %q (%v), want the home's %q byte for byte", what, raw, err, want)
	}
}

// A COPILOT RUN IS ASKED ABOUT THE PERSON'S OWN SETTINGS WHILE ANOTHER RUN
// HOLDS THEM: two boxes' settings.json lead to one file another box's run
// holds and saved its own into. The run is asked about the person's bytes,
// starts on the file as it stands and leaves it held; the other run's
// put-back then gives the person's back. A refused run gives its hold up at
// once.
// Mutations, each red: ask about the file as it stands; hold after the guard;
// keep a refused run's hold.
func TestACopilotRunIsAskedAboutThePersonsOwnWhileAnotherRunHoldsThem(t *testing.T) {
	const person = "{\n  \"theme\": \"dark\"\n}\n"
	const saved = `{"experimental":true,"theme":"dark"}`
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "started", true: "refused"}[refused], func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(target, []byte(person), 0o600); err != nil {
				t.Fatal(err)
			}
			runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotGuardStandIn})
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			other, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { other.Close(t.Context()) })
			paths, otherPaths := executor.PathsFor(box), executor.PathsFor(other)
			for _, p := range []executor.Paths{paths, otherPaths} {
				if err = os.MkdirAll(p.CopilotHome(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(target, p.CopilotSettings()); err != nil {
					t.Fatal(err)
				}
			}
			if err = executor.HoldCopilotSettings(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(target, []byte(saved), 0o600); err != nil {
				t.Fatal(err)
			}
			req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Steer: loadsSteer}
			if refused {
				plant(t, box, map[string]string{"answer.fails": ""})
				if _, err = runner.Start(t.Context(), box, req); err == nil {
					t.Fatal("a run whose Copilot does not answer the guard started")
				}
			} else {
				runToEnd(t, runner, box, req)
				checkSettingsAre(t, paths.Home, "asked.settings", "Copilot was asked about", person, true)
				checkSettingsAre(t, paths.Home, "run.settings", "the run started on", saved, true)
			}
			// AS THE RUNS LEFT IT, the run's own Copilot save on the other's.
			want := saved
			if !refused {
				want = "{\n  \"experimental\": true,\n  \"theme\": \"dark\"\n}"
			}
			if raw, _ := os.ReadFile(target); string(raw) != want {
				t.Errorf("the file the other run still holds is %q after the run, want %q as the runs left it", raw, want)
			}
			if left, _ := filepath.Glob(paths.CopilotHeldSettings() + "*"); len(left) != 0 {
				t.Errorf("the run's hold stands after it: %q", left)
			}
			if err = executor.PutBackCopilotSettings(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if raw, _ := os.ReadFile(target); string(raw) != person {
				t.Errorf("once both runs ended the file holds %q, want the person's own %q", raw, person)
			}
			if left, _ := filepath.Glob(target + ".crewlet-*"); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
		})
	}
}

// copilotSavedDark is settings of a dark theme as Copilot saves them once it starts: every value of
// the person's and its own.
const copilotSavedDark = "{\n  \"theme\": \"dark\",\n  \"experimental\": true\n}"

// failsToStart is a box whose run's script is written but never starts: as
// it fails, the home's settings have been saved as saves, where set.
type failsToStart struct {
	homeBox

	t     *testing.T
	saves string
}

func (b failsToStart) StartBackground(context.Context, string, sandbox.ExecOptions) (string, error) {
	if b.saves != "" {
		if err := os.WriteFile(executor.PathsFor(b.homeBox).CopilotSettings(), []byte(b.saves), 0o600); err != nil {
			b.t.Fatal(err)
		}
	}
	return "", errors.New("the box would not start the job")
}

// beganThenFailed is a box whose start fails after its job began: the job's
// wrapper took its claim and its harness wrote the home's settings.json, then
// the box lost the job's exec. script, where set, is what the job's script
// recorded of its end protocol, over a harness of it over and marked so, and
// end answers an end request.
type beganThenFailed struct {
	homeBox

	t      *testing.T
	script string
	over   bool
	end    func(script int) error
	ended  *[]string
}

func (b beganThenFailed) StartBackground(ctx context.Context, _ string, _ sandbox.ExecOptions) (string, error) {
	p := executor.PathsFor(b.homeBox)
	takeJobClaim(ctx, b.t, b.homeBox)
	if b.over {
		if err := os.WriteFile(p.Done(), []byte("harness-over\n"), 0o600); err != nil {
			b.t.Fatal(err)
		}
	}
	if b.script != "" {
		if err := os.WriteFile(p.JobScript(), []byte(b.script), 0o600); err != nil {
			b.t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.CopilotSettings(), []byte(copilotSavedDark), 0o600); err != nil {
		b.t.Fatal(err)
	}
	return "", errors.New("the box lost the job's exec once it began")
}

func (b beganThenFailed) EndJob(_ context.Context, commandID string, script int) error {
	*b.ended = append(*b.ended, fmt.Sprintf("end %q %d", commandID, script))
	return b.end(script)
}

// A START THAT FAILS AFTER ITS JOB BEGAN ENDS THE JOB, THEN PUTS BACK: its
// caller abandons the box, killing it with no trap run and no clear to follow,
// so the start asks the job's script to end by the box's last job (no handle)
// and puts the person's own back once it ended: once it marks its end, once
// it is no process of the job (its box killed it, as a direct box does), or
// at once where it never published its script, which a late one then finds
// itself refused by ([executor.Paths.JobRefused]). A job that does not end
// within [sandbox.JobKillWait] keeps the hold, saying so, for the next clear.
//
// Mutations, each red: put nothing back under a begun job; put back without
// asking it to end; wait for no end; let a script that begins late go on; take
// a harness over, with another to follow, for the job's end.
func TestAStartThatFailsAfterItsJobBeganEndsTheJobThenPutsBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, script string
		end          func(done string) error
		putBack      bool
		asked        bool
		over         bool
	}{
		{"a job its box killed", "1 4242", func(string) error { return sandbox.ErrNotJobProcess }, true, true, false},
		{"a job that ends when asked", "1 4242", func(done string) error { return os.WriteFile(done, []byte("0\n"), 0o600) },
			true, true, false},
		{"a job between two harnesses", "1 4242", func(done string) error { return os.WriteFile(done, []byte("0\n"), 0o600) },
			true, true, true},
		{"a job that never reached its script", "", nil, true, false, false},
		{"a job that never ends", "1 4242", func(string) error { return nil }, false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const person = "{\n  \"theme\": \"dark\"\n}\n"
			runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotGuardStandIn})
			paths := executor.PathsFor(box)
			plant(t, box, map[string]string{".copilot/settings.json": person})
			var ended []string
			failing := beganThenFailed{homeBox: asHomeBox(box), t: t, script: c.script, over: c.over, ended: &ended,
				end: func(int) error { return c.end(paths.Done()) }}
			_, err := runner.Start(t.Context(), failing, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
				Steer: loadsSteer})
			if err == nil || !strings.Contains(err.Error(), "the box lost the job's exec") {
				t.Fatalf("the start answered %v, want its failure", err)
			}
			if want := map[bool][]string{true: {`end "" 4242`}}[c.asked]; !slices.Equal(ended, want) {
				t.Errorf("the start asked %q to end, want %q", ended, want)
			}
			raw, _ := os.ReadFile(paths.CopilotSettings())
			held, _ := filepath.Glob(paths.CopilotHeldSettings() + "*")
			if c.putBack {
				if string(raw) != person || len(held) != 0 {
					t.Errorf("once the job ended the home's settings.json holds %q, the hold %q, want the person's "+
						"own %q put back", raw, held, person)
				}
				if c.script != "" {
					return
				}
				// THE SCRIPT BEGINS AFTER ALL: refused before its harness, over a
				// home put back with nothing held.
				late, err := box.Exec(t.Context(), "sh "+shellword.Quote(paths.HarnessScript()), sandbox.ExecOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if raw, _ := os.ReadFile(paths.CopilotSettings()); late.ExitCode == 0 || string(raw) != person ||
					!strings.Contains(late.Stderr, "this run's start failed before its script began") {
					t.Errorf("a script that began after the put-back exited %d (%q), settings.json %q; want it refused "+
						"and the person's own kept", late.ExitCode, late.Stderr, raw)
				}
				return
			}
			if !strings.Contains(err.Error(), "did not end within") || string(raw) != copilotSavedDark ||
				len(held) == 0 {
				t.Errorf("under a job that never ended: %v, settings.json %q, hold %q; want the hold kept, saying so",
					err, raw, held)
			}
			if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			if raw, _ := os.ReadFile(paths.CopilotSettings()); string(raw) != person {
				t.Errorf("after the next clear the home's settings.json holds %q, want the person's own %q", raw, person)
			}
		})
	}
}

// A RUN THAT FAILS TO START GIVES THE PERSON'S OWN SETTINGS BACK: a start that
// fails after the run's configuration is written (here as its job would not
// start) puts back what the run held of the box home, saying why it failed,
// so nothing of its hold, shared or not, is left beside the file.
//
// Mutation: put nothing back where the start fails past the configuration,
// and this goes red.
func TestARunThatFailsToStartGivesThePersonsOwnSettingsBack(t *testing.T) {
	const person = "{\n  \"theme\": \"dark\"\n}\n"
	for name, saves := range map[string]string{"nothing saved": "", "saved as Copilot does": copilotSavedDark} {
		t.Run(name, func(t *testing.T) {
			runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotGuardStandIn})
			paths := executor.PathsFor(box)
			plant(t, box, map[string]string{".copilot/settings.json": person})
			_, err := runner.Start(t.Context(), failsToStart{homeBox: asHomeBox(box), t: t, saves: saves}, sandbox.RunRequest{Brief: "go",
				MCPServers: loadsBridge, Steer: loadsSteer})
			if err == nil || !strings.Contains(err.Error(), "the box would not start the job") {
				t.Fatalf("the start answered %v, want its failure", err)
			}
			if raw, _ := os.ReadFile(paths.CopilotSettings()); string(raw) != person {
				t.Errorf("after the failed start the home's settings.json holds %q, want the person's own %q", raw, person)
			}
			if left, _ := filepath.Glob(paths.CopilotSettings() + ".crewlet-*"); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
			if left, _ := filepath.Glob(paths.CopilotHeldSettings() + "*"); len(left) != 0 {
				t.Errorf("the run's hold stands after its failed start: %q", left)
			}
		})
	}
}
