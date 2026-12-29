package module

import (
	"cmp"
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

// Ref is what a connection is to: an installed module, by its name under `modules`, or
// one of that module's products.
type Ref struct {
	Installed string

	// Product is empty for the module itself.
	Product string
}

// Own is the name a connection to r gets unless its owner chooses another.
func (r Ref) Own() string { return cmp.Or(r.Product, r.Installed) }

// Space is the space of the connection to r of that name: MODULE_STRIPE__… for one to a
// module and of its name.
//
// ANY OTHER HAS ALL ITS NAMES IN IT, CONNECTION_BILLING__STRIPE__… or, for a product,
// PRODUCT_ADS__GOOGLE__GOOGLE_ADS__…, because it keeps its own when its owner points it
// at another app, which must not be handed what was given to the first.
func (r Ref) Space(connection string) Space {
	if r.Product == "" && connection == r.Installed {
		return Space("module_" + r.Installed)
	}
	head, tail := r.around()
	return Space(head + connection + tail)
}

// around is what a space of r's has before the connection's name and after it.
func (r Ref) around() (head, tail string) {
	if r.Product != "" {
		return "product_", "__" + r.Installed + "__" + r.Product
	}
	return "connection_", "__" + r.Installed
}

// ConnectionAt is the connection to r whose own value, no agent's, is sealed under name,
// and false where that is the name of none. The company may have no such connection.
func (r Ref) ConnectionAt(name, value string) (string, bool) {
	called := r.Installed
	if r.Product != "" || name != r.Space(called).SecretName(value, "") {
		head, tail := r.around()
		called = strings.TrimPrefix(name, strings.ToUpper(head))
		called = strings.ToLower(strings.TrimSuffix(called, Space(tail).SecretName(value, "")))
	}
	return called, IsName(called) && name == r.Space(called).SecretName(value, "")
}

// SecretName is the name a value is sealed under there: the company's, or an
// agent's where one is named by its handle.
func (s Space) SecretName(value, agent string) string {
	if agent != "" {
		agent = "_" + agent
	}
	return envref.SealedName(string(s)+"_", value, agent)
}

// RenewedOwner is whose keys in the engine's own part of the store, which no ${NAME}
// reaches, the values are that modules' connections renew.
const RenewedOwner = "module"

// Renewed is the name there of a value of the company's that is fetched with one that works
// once ([Issued.Next]).
func (s Space) Renewed(value string) string { return RenewedOwner + "/" + string(s) + "/" + value }

// RenewedAt reports the name of such a value of the connection's, whatever module the
// connection was to when it was kept.
func RenewedAt(connection, name string) bool {
	space, ours := strings.CutPrefix(name, RenewedOwner+"/")
	space, _, _ = strings.Cut(space, "/")
	return ours && (space == "module_"+connection ||
		strings.HasPrefix(space, "connection_"+connection+"__") || strings.HasPrefix(space, "product_"+connection+"__"))
}

// AgentSecret reports a name that one of an agent's values is sealed under at
// the connection, whichever agent and value that is, and whatever module the
// connection was to when it was sealed.
func AgentSecret(connection, name string) bool {
	for i, space := range []string{"module_", "connection_", "product_"} {
		value, ours := strings.CutPrefix(name, Space(space+connection).SecretName("", ""))
		if !ours {
			continue
		}
		for range i { // the module's name and the product's
			_, value, _ = strings.Cut(value, "__")
		}
		return strings.Contains(value, "__")
	}
	return false
}
