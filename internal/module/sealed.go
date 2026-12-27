package module

import (
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
)

// SecretName is the name a connection's value is sealed under: the company's,
// or an agent's where one is named by its handle.
//
// A MODULE'S AUTHOR CHOOSES THESE NAMES, so they get a space of their own:
// MODULE_STRIPE__SECRET_KEY, and MODULE_STRIPE__TOKEN__SRE for an agent's. A
// module called crewlet that asks for a master_key would otherwise be handed
// the node's. The parts stand two underscores apart, which none of them holds,
// so no two connections, values or agents ever meet in one name.
func SecretName(connection, value, agent string) string {
	if agent != "" {
		agent = "_" + agent
	}
	return envref.SealedName("module_"+connection+"_", value, agent)
}

// AgentSecret reports a name that one of a connection's values is sealed under
// for an agent, whichever agent and value that is.
func AgentSecret(connection, name string) bool {
	value, ours := strings.CutPrefix(name, SecretName(connection, "", ""))
	return ours && strings.Contains(value, "__")
}
