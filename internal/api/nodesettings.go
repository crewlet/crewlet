package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
)

// nodeSettings is GET /fleet/settings/{node}'s answer: what the node says of its own settings file
// ([engine.NodeSettings]).
type nodeSettings struct {
	engine.NodeSettings
	// Refusal is why nothing in the file is changed from here, as the refusal of a change says it, and null
	// where it is.
	Refusal map[string]any `json:"refusal"`
}

// nodeSettingsPath is the route's.
const nodeSettingsPath = "/fleet/settings/{node}"

// serveNodeSettings answers for any node, which is asked as it is told an order: only a process on its own
// machine can read the file.
func (a *App) serveNodeSettings(w http.ResponseWriter, r *http.Request) {
	says, err := a.fleetNodes.Settings(r.Context(), r.PathValue("node"))
	answerNodeSettings(w, r, says, err)
}

// answerNodeSettings answers r with what the node it names says, or with err, which kept that from being read.
// `defaults=false` leaves out of `effective` what nobody gave.
//
// NO CACHE KEEPS IT, a refusal included, for the reason none keeps the company's configuration. A caller that has it
// names its entity tag and is told that nothing moved.
func answerNodeSettings(w http.ResponseWriter, r *http.Request, says engine.NodeSettings, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		refusal := RenderNodeSettingsRefusal(r.PathValue("node"), err)
		log.WarnContext(r.Context(), "api_node_settings_unread", "node", r.PathValue("node"), "code", refusal.Code,
			"error", err)
		refusal.Write(w)
		return
	}
	if r.URL.Query().Get("defaults") == "false" {
		says.Effective = slices.DeleteFunc(says.Effective,
			func(s config.SettingInForce) bool { return s.From == config.FromDefault })
	}
	if tag := `"` + says.Tag + `"`; says.Tag != "" { // A node of a release that gives none.
		w.Header().Set("ETag", tag)
		if httpjson.NoneMatch(r.Header.Get("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeJSON(w, http.StatusOK, nodeSettings{NodeSettings: says, Refusal: unchangedFor(says.Refusal)})
}

// RenderNodeSettingsRefusal renders err, which kept node's settings from being read. AS AN ORDER'S REFUSAL IS
// ([RenderNodeRefusal]), whose codes say the same of a node here, but that nothing was asked for that the node
// may be doing.
func RenderNodeSettingsRefusal(node string, err error) FleetRefusal {
	refusal, known := RenderNodeRefusal(node, err)
	switch {
	case !known:
		return FleetRefusal{Status: http.StatusInternalServerError, Code: httpjson.CodeNodeSettingsFailed,
			Fields: httpjson.Detail{"detail": err.Error(), "hint": "look at that node's log"}}
	case errors.Is(err, engine.ErrNodeUnanswered), errors.Is(err, engine.ErrNodeStopping):
		refusal.Fields["hint"] = "ask again in a moment, or ask the node itself at its own address"
	}
	return refusal
}

// unchangedFor is why nothing in a node's settings file is changed from here, nil where it is.
func unchangedFor(why *engine.SettingsRefusal) map[string]any {
	if why == nil {
		return nil
	}
	code, fields, _ := renderSettingsRefusal(why)
	return httpjson.Envelope(code, fields)
}

// renderSettingsRefusal renders why, and says whether what is left is for a person to make the change where the file is.
func renderSettingsRefusal(why *engine.SettingsRefusal) (code httpjson.Code, fields httpjson.Detail, byHand bool) {
	const theirs = "make the change in the file yourself, and restart the node"
	code, hint, byHand := httpjson.CodeNodeSettingsUndecided, "put that right, or "+theirs, true
	switch why.Code {
	case engine.SettingsManaged:
		code, hint = httpjson.CodeNodeSettingsManaged, "make the change where "+why.Tool+" takes the file from"
	case engine.SettingsUnreadable:
		code, byHand = httpjson.CodeNodeSettingsUnreadable, false
		hint = "put the file right on that node's machine: the node doesn't start with it as it is"
	case engine.SettingsUnwritable:
		code, hint = httpjson.CodeNodeSettingsUnwritable, theirs
	case engine.SettingsShared:
		code, hint = httpjson.CodeNodeSettingsShared, "give each node a file of its own, or make the change in the "+
			"file yourself, and restart them one after another"
	case engine.SettingsByHand:
		code, hint = httpjson.CodeNodeSettingsByHand, theirs
	case engine.SettingsChanging:
		code, byHand = httpjson.CodeNodeSettingsChanging, false
		if hint = "wait until the node is at work, or has gone back to the settings before"; why.AtWork {
			hint = "have the node keep that first, or restart it to have it go back"
		}
	case engine.SettingsEdited:
		code, byHand = httpjson.CodeNodeSettingsEdited, false
		hint = "restart the node, which then runs with what the file says"
	}
	return code, httpjson.Detail{"detail": why.Why(), "hint": hint}, byHand
}
