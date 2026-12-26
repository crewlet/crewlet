package executor

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A BOX CANNOT SWITCH A HERMES RUN'S OWN SERVER OR PLUGIN OFF UNSEEN. The
// overlay takes its servers' leaves back ([hermesOwnLeaves]); Hermes's own loader
// and gates judge the rest before it starts (the carry script's `guard`,
// measured on 0.23.3): a sticky `active_profile`; HERMES_SAFE_MODE or
// HERMES_IGNORE_USER_CONFIG set; a disabled toolset or a cli toolset list
// leaving the server out; a header beside the run's own; an `env` Hermes
// finds suspicious or a malformed `tool_costs`; the plugin gated off, which
// holds the run's record, notes and skill loads; a box file's own switch the
// overlay would state back (`enabled: false`, `disabled: true`, a `tools`
// list hiding its tools). What only cuts the nested hand short
// ([hermesGateCommand]), and entries naming another server, toolset or plugin,
// refuse nothing.

// hermesGuarded is the servers the guard judges: Crewlet's own, the run's and
// a fresh session's ([crewletServers]), sorted.
func hermesGuarded(req sandbox.RunRequest) []string {
	names := crewletServers(req.MCPServers)
	if f := req.FreshWiring; f != nil {
		names = append(names, crewletServers(f.MCPServers)...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// hermesGuard is the part of a run's script that ends it before Hermes starts
// where the guard refuses it, saying why. A part of the guard that cannot be
// judged, as on a newer release that moved what it reads, refuses nothing:
// Hermes's own load decides then, and the run says which ([hermesUnchecked]).
func hermesGuard(req sandbox.RunRequest) string {
	type entry struct {
		Headers []string `json:"headers"`
		Tools   []string `json:"tools"`
	}
	own := map[string]entry{}
	add := func(servers map[string]sandbox.MCPServer) {
		for _, name := range crewletServers(servers) {
			e := own[name]
			e.Headers = slices.Compact(slices.Sorted(slices.Values(slices.Concat(e.Headers,
				slices.Collect(maps.Keys(servers[name].Headers))))))
			e.Tools = slices.Compact(slices.Sorted(slices.Values(slices.Concat(e.Tools, servers[name].Tools))))
			own[name] = e
		}
	}
	add(req.MCPServers)
	if f := req.FreshWiring; f != nil {
		add(f.MCPServers)
	}
	raw, _ := json.Marshal(own) // names and header names always marshal
	skills := []string{}
	for _, s := range req.Skills {
		skills = append(skills, s.Listed())
	}
	listed, _ := json.Marshal(skills) // names always marshal
	return fmt.Sprintf(`hg=$(hcarry guard %s %s %s); case "$hg" in 'crewlet-carry refused '*) printf 'crewlet: Hermes Agent would not start with the run'"'"'s own plugin and MCP servers as written: %%s. The run was refused before Hermes Agent started.\n' "${hg#crewlet-carry refused }" >&2; exit 1;; %s esac
`, hermesPluginName, shellword.Quote(string(raw)), shellword.Quote(string(listed)),
		hermesUnchecked("hg", "whether the box's own configuration switches off the run's plugin, tools or skills was not checked"))
}

// hermesQuiet is the part of a run's script that ends it before Hermes starts
// where the gateway of a home of the run's own ([hermesOwnHome]) would connect
// a chat platform though the overlay states each off, naming the setting it
// comes from. APART FROM THE GUARD, WHOSE SILENCE STARTS A RUN: here only
// `none` does, so a Hermes that cannot be asked refuses it.
const hermesQuiet = `if [ -n "$hhown" ]; then hg=$(hcarry connects); case "$hg" in
'crewlet-carry none') ;;
'crewlet-carry connects '*) printf "crewlet: the gateway of the run's own Hermes home would connect to the chat platforms %s, and a run's own gateway connects to none. The run was refused before Hermes Agent started.\n" "${hg#crewlet-carry connects }" >&2; exit 1;;
*) ` + hermesPlatformsUnasked + `;; esac; fi
`

// hermesPlatformsUnasked ends a run with a Hermes home of its own whose Hermes
// could not be asked about the chat platforms, saying the ways out: here, and
// where the overlay could not state each off ([hermesInstallOverlay]).
const hermesPlatformsUnasked = `echo "crewlet: Hermes Agent $n could not be asked which chat platforms the gateway of the run's own Hermes home would connect to, and that gateway connects to none. Keep this box's Hermes home in the box instead of linking it, or its state.db, config.yaml or .env, out of it, or install a Hermes Agent release that answers. The run was refused before Hermes Agent started." >&2; exit 1`
