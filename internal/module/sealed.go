package module

import (
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
)

// Space is where one connection's values are sealed, apart from every other's
// and from the engine's own.
//
// A MODULE'S AUTHOR CHOOSES ITS VALUES' NAMES, and a company its connections':
// a module called crewlet that asks for a master_key would otherwise be handed
// the node's. The parts of a name stand two underscores apart, which none of
// them holds, so no two connections, values or agents ever meet in one.
type Space string

// SpaceOf is the space of a connection to the module installed as installed:
// MODULE_STRIPE__… for one of the module's own name.
//
// ONE CALLED ANYTHING ELSE HAS BOTH NAMES IN IT, CONNECTION_BILLING__STRIPE__…,
// because it keeps its own when its owner points it at another app, which must
// not be handed what was given to the first.
func SpaceOf(connection, installed string) Space {
	if connection == installed {
		return Space("module_" + installed)
	}
	return Space("connection_" + connection + "__" + installed)
}

// SecretName is the name a value is sealed under there: the company's, or an
// agent's where one is named by its handle.
func (s Space) SecretName(value, agent string) string {
	if agent != "" {
		agent = "_" + agent
	}
	return envref.SealedName(string(s)+"_", value, agent)
}

// AgentSecret reports a name that one of an agent's values is sealed under at
// the connection, whichever agent and value that is, and whatever module the
// connection was to when it was sealed.
func AgentSecret(connection, name string) bool {
	value, ours := strings.CutPrefix(name, SpaceOf(connection, connection).SecretName("", ""))
	if !ours {
		value, ours = strings.CutPrefix(name, Space("connection_"+connection).SecretName("", ""))
		_, value, _ = strings.Cut(value, "__") // the module's name
	}
	return ours && strings.Contains(value, "__")
}
