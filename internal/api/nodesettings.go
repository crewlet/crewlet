package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
)

// nodeSettings is GET /fleet/settings/{node}'s answer: what the node says of its own settings file
// ([engine.NodeSettings]).
type nodeSettings struct {
	engine.NodeSettings
	// Refusal is why nothing in the file is changed from here, and null where it is.
	Refusal *settingsUnchanged `json:"refusal"`
}

// settingsUnchanged is why nothing in a node's settings file is changed from here, in the words that a change is refused in.
type settingsUnchanged struct {
	Code    httpjson.Code `json:"error"`
	Message string        `json:"message"`
	Detail  string        `json:"detail"`
	Hint    string        `json:"hint"`
	// ByHand is that a person can still make a change, in the file itself: one that is asked for is answered with what to
	// write there.
	ByHand bool `json:"by_hand"`
}

// settingsPath is the route of the settings there are, and nodeSettingsPath that of a node's own.
const (
	settingsPath     = "/fleet/settings"
	nodeSettingsPath = settingsPath + "/{node}"
)

// settingsThereAre is GET /fleet/settings' answer.
type settingsThereAre struct {
	Settings []config.Setting `json:"settings"`
}

// serveSettingsThereAre says what a node's settings file can hold, and what each setting takes, as this build has it. A
// node of another release refuses what it doesn't know itself. `q` keeps those whose path or description holds every
// word of it: the whole list is more than Ask Crewlet reads in one step.
func serveSettingsThereAre(w http.ResponseWriter, r *http.Request) {
	all, sought := config.Settings(), strings.Fields(strings.ToLower(r.URL.Query().Get("q")))
	settings := slices.DeleteFunc(all, func(s config.Setting) bool {
		text := strings.ToLower(s.Path + " " + s.Description)
		return slices.ContainsFunc(sought, func(word string) bool { return !strings.Contains(text, word) })
	})
	writeJSON(w, http.StatusOK, settingsThereAre{Settings: settings})
}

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
	answer := nodeSettings{NodeSettings: says}
	if says.Refusal != nil {
		answer.Refusal = renderSettingsRefusal(says.Refusal)
	}
	writeJSON(w, http.StatusOK, answer)
}

// RenderNodeSettingsRefusal renders err, which kept node's settings from being read. AS AN ORDER'S REFUSAL IS
// ([RenderNodeRefusal]), whose codes say the same of a node here, but that nothing was asked for that the node
// may be doing.
func RenderNodeSettingsRefusal(node string, err error) FleetRefusal {
	refusal, known := renderNodeUnasked(node, err)
	if !known {
		return FleetRefusal{Status: http.StatusInternalServerError, Code: httpjson.CodeNodeSettingsFailed,
			Fields: httpjson.Detail{"detail": err.Error(), "hint": "look at that node's log"}}
	}
	return refusal
}

// renderNodeUnasked is [RenderNodeRefusal] for a node that was only asked what it says of itself.
func renderNodeUnasked(node string, err error) (FleetRefusal, bool) {
	refusal, known := RenderNodeRefusal(node, err)
	if errors.Is(err, engine.ErrNodeUnanswered) || errors.Is(err, engine.ErrNodeStopping) {
		refusal.Fields["hint"] = "ask again in a moment, or ask the node itself at its own address"
	}
	return refusal, known
}

// renderSettingsRefusal renders why, which a read says and a change is refused with.
func renderSettingsRefusal(why *engine.SettingsRefusal) *settingsUnchanged {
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
	return &settingsUnchanged{Code: code, Message: code.Message(), Detail: httpjson.Sentence(why.Why()),
		Hint: httpjson.Sentence(hint), ByHand: byHand}
}
