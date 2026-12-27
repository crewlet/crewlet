package setupapi

import (
	"cmp"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// ModuleState is what a screen has to be told of a connection to an installed
// module, where it knows a built-in integration by its key.
type ModuleState struct {
	// Name is the module's under `modules`, which more connections than one
	// may be to.
	Name     string          `json:"name"`
	Version  string          `json:"version"`
	Title    string          `json:"title"`
	Category module.Category `json:"category"`

	// Announce is what a person does at the vendor once the connection is
	// made, with the address its events arrive at.
	Announce []setup.Step `json:"announce,omitempty"`

	// Kept are the values the engine keeps for the connection that nobody
	// typed, the secret a person pastes at the vendor among them.
	Kept []connection.Kept `json:"kept,omitempty"`

	of *connection.Connection
}

// installed is the module the state is of a connection to, "" for a surface this
// build has itself: what every row about it carries ([integration.State.Module]).
//
// READ FROM THE SETTINGS A REQUEST WORKS ON, never asked of the engine: a node
// runs what was just saved a moment later, and a row that names no module is
// taken for a newer build's and never cleared.
func (s ToolState) installed() string {
	if s.Module == nil {
		return ""
	}
	return s.Module.Name
}

// ingress says who keeps the address kind's events arrive at: at a module's
// vendor, a person typed it.
func ingress(kind integration.Kind, state ToolState) integration.Ingress {
	if state.Module != nil && state.InboundPath != "" {
		return integration.IngressOperator
	}
	return kind.Ingress()
}

// refuseUnread answers for a module this node has not read yet, which works
// again shortly.
func refuseUnread(w http.ResponseWriter, installed string) {
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds, httpjson.Detail{
		"reason": "this node has not read the package of the module " + installed})
}

// refuseKind answers a name setup has nothing for: one the company neither
// connected nor installed, or a module this node has not read yet, which is no
// fault of the name.
func refuseKind(w http.ResponseWriter, company *config.Company, kind integration.Kind) {
	var known []string
	for _, k := range integration.Kinds {
		known = append(known, string(k))
	}
	for _, name := range connection.Names(company) {
		if name == string(kind) {
			refuseUnread(w, cmp.Or(company.Integrations.Connections[name].Module, name))
			return
		}
		known = append(known, name)
	}
	httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownKind, map[string]string{
		"detail": "there is no integration called " + string(kind) + " to set up",
		"hint":   "one of " + words.Or(known),
	})
}
