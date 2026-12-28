package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/words"
)

// A CHANGE OF A NODE'S SETTINGS, through whichever node takes the request: PATCH /fleet/settings/{node}?confirm={node}
// with `{"settings": {…}}`, a JSON merge patch (RFC 7396) of the `settings` that GET answers. The node judges it, puts
// the changed file in the place of the one it goes by and restarts with it ([engine.SettingsChange]); `crewlet fleet set`
// is a client. `dry_run=true` judges it and makes nothing of it, `now` and `force` are a restart's, and If-Match names
// the answer that the change was made from.

// settingsChangeMax is the most that is read of one, many times a whole settings file, which is a few KiB.
const settingsChangeMax = 256 << 10

// opSettingsChange and opSettingsKeep are what the log and the audit call the two, beside the orders' own names
// ([engine.NodeOps]).
const (
	opSettingsChange = "change"
	opSettingsKeep   = "keep"
)

// nodeSettingsChanged is the answer to a change that the node makes, or would make.
type nodeSettingsChanged struct {
	Node string `json:"node"`
	// Changed is whether a setting comes to hold something else. Without one the file is left as it is, and the node
	// goes on.
	Changed bool                 `json:"changed"`
	Moves   []config.SettingMove `json:"moves"`
	// Warnings are about the whole changed file, each saying whether the change introduces it.
	Warnings []config.CheckedWarning `json:"warnings"`
	// NeedsKeeping is whether the node, once it is at work with that, goes back unless somebody has it keep it.
	NeedsKeeping bool `json:"needs_keeping"`
	// TriedBy is what has the node try it, left out where nothing changes.
	TriedBy engine.SettingsTriedBy `json:"tried_by,omitempty"`
	// Away is the node's entry of GET /fleet's `away`, null where it does nothing.
	Away *engine.AwayNode `json:"away"`
}

// settingsAsked is a change as a request asks for it.
type settingsAsked struct {
	node   string
	change engine.SettingsChange
	// patch is [engine.SettingsChange.Patch] read, and settings what that names, by path.
	patch    map[string]any
	settings []string
}

func (a *App) changeNodeSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	asked, ok := settingsAskedOf(w, r)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	trusted := a.trusts(r.Context(), caller)
	change := &asked.change
	change.By, change.Trusted = iam.ActorFor(caller), trusted.Allowed
	// WithoutCancel, as [App.serveNodeOrder] has it.
	out, err := a.fleetNodes.Change(context.WithoutCancel(r.Context()), asked.node, *change)
	refusal := renderChangeRefusal(asked.node, err, asked.patch, trusted)
	if !change.Check && (err != nil || out.Away != nil) {
		a.auditNodeOrder(r, change.By, types.NodeOrdered{Ordered: asked.node, Action: opSettingsChange,
			Settings: asked.settings, Now: change.Now, Force: change.Force}, err, refusal)
	}
	answerSettingsChange(w, r, asked, out, err, refusal)
}

// answerSettingsChange logs what a node made of the change that r asks for, and answers it: out, or refusal, which is err
// rendered.
func answerSettingsChange(w http.ResponseWriter, r *http.Request, asked settingsAsked, out engine.SettingsChanged,
	err error, refusal FleetRefusal) {

	change := asked.change
	said := []any{"by", change.By.Name, "operator", change.By.OperatorID, "node", asked.node, "op", opSettingsChange,
		"settings", asked.settings, "now", change.Now, "force", change.Force}
	if err != nil {
		log.WarnContext(r.Context(), "api_node_order_refused", append(said, "check", change.Check, "code", refusal.Code,
			"error", err)...)
		refusal.Write(w)
		return
	}
	status := http.StatusOK
	if out.Away != nil {
		log.WarnContext(r.Context(), "api_node_ordered", said...)
		status = http.StatusAccepted
	}
	writeJSON(w, status, nodeSettingsChanged{Node: out.Node, Changed: len(out.Moves) > 0, Moves: out.Moves,
		Warnings: out.Warnings, NeedsKeeping: out.NeedsKeeping, TriedBy: out.TriedBy, Away: out.Away})
}

// trusts is whether caller may change what only a person changes. WHAT THAT IS the node with the file alone can say, so
// whoever asks is judged for it beforehand and the node is told what came of that.
func (a *App) trusts(ctx context.Context, caller iam.Principal) authz.Decision {
	return authz.Decide(ctx, caller, authz.ActionFleetTrust, authz.Object{Kind: authz.KindCompany}, authz.NoChart{}, a.fleet)
}

// nodeSettingsKept is the answer to a node having been told to keep a change of its settings.
type nodeSettingsKept struct {
	Node string `json:"node"`
	// Change is the change, as GET answers it.
	Change *settingsfile.Change `json:"change"`
}

// keepNodeSettings has a node keep the change of its settings that it is at work with: POST /fleet/settings/{node}/keep,
// without a body. WHOEVER ASKS GOT IN with those settings, which is all that the node waits for ([engine.SettingsKeep]).
func (a *App) keepNodeSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	node, ok := nodeNamed(w, r)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by, trusted := iam.ActorFor(caller), a.trusts(r.Context(), caller)
	kept, err := a.fleetNodes.KeepSettings(context.WithoutCancel(r.Context()), node,
		engine.SettingsKeep{Trusted: trusted.Allowed, By: by})
	refusal := renderKeepRefusal(node, err, trusted)
	record := types.NodeOrdered{Ordered: node, Action: opSettingsKeep}
	if err == nil {
		record.Settings = kept.Settings
	}
	said := []any{"by", by.Name, "operator", by.OperatorID, "node", node, "op", opSettingsKeep, "settings", record.Settings}
	a.auditNodeOrder(r, by, record, err, refusal)
	if err != nil {
		log.WarnContext(r.Context(), "api_node_order_refused", append(said, "code", refusal.Code, "error", err)...)
		refusal.Write(w)
		return
	}
	log.WarnContext(r.Context(), "api_node_ordered", said...)
	writeJSON(w, http.StatusOK, nodeSettingsKept{Node: node, Change: kept})
}

// renderKeepRefusal renders err, for which node wasn't told to keep its settings, as [renderChangeRefusal] does.
func renderKeepRefusal(node string, err error, trusted authz.Decision) FleetRefusal {
	if errors.Is(err, engine.ErrNothingToKeep) {
		return FleetRefusal{Status: http.StatusConflict, Code: httpjson.CodeNodeSettingsNothingToKeep,
			Fields: httpjson.Detail{"detail": err.Error(),
				"hint": "read the node's settings: `change` says what came of the last change"}}
	}
	if persons, are := errors.AsType[*engine.PersonOnly](err); are {
		return renderPersonOnly(persons, trusted, func(settings string) string {
			return "only an administrator signed in as themselves has a node keep a change of who gets in to it and what " +
				"it trusts, and this one changed " + settings + "; confirm who you are and send it again"
		})
	}
	return renderChangeRefusal(node, err, nil, trusted)
}

// settingsAskedOf is what r asks to change in the settings of which node, less who asks. False is a request that asks
// for nothing, and is answered.
func settingsAskedOf(w http.ResponseWriter, r *http.Request) (settingsAsked, bool) {
	var out settingsAsked
	// THE CHECK BEFORE ANYTHING ELSE: one misread for a change restarts a node.
	for _, flag := range []struct {
		name, hint string
		into       *bool
	}{
		{authz.DryRunQuery, dryRunHint, &out.change.Check},
		{"now", "now=true has the node restart without waiting for its work; leave it out to wait", &out.change.Now},
		{"force", "force=true has it restart although another node is away or the fleet needs it; leave it out to be " +
			"told of that", &out.change.Force},
	} {
		set, ok := httpjson.Flag(w, r, flag.name, flag.hint)
		if !ok {
			return out, false
		}
		*flag.into = set
	}
	var ok bool
	if out.node, ok = nodeConfirmed(w, r); !ok {
		return out, false
	}
	if out.change.Base, ok = settingsBase(w, r, "ETag that GET answered the settings with"); !ok {
		return out, false
	}
	if out.change.Patch, out.patch, ok = settingsPatch(w, r, "the `settings` that GET answers"); !ok {
		return out, false
	}
	out.settings = config.SettingsNamed(out.patch)
	return out, true
}

// dryRunHint is what a change of settings takes `dry_run` for.
const dryRunHint = "dry_run=true judges the change and makes nothing of it; leave it out to make the change"

// settingsPatch is the merge patch in r's body, as it was sent and read, with every digit of its numbers. False is a body
// that holds none, and is answered with what to send, shaped like what like names.
func settingsPatch(w http.ResponseWriter, r *http.Request, like string) (json.RawMessage, map[string]any, bool) {
	shape := ", with what is to change and null for what is to go"
	if !httpjson.SendsMergePatch(w, r, "send {\"settings\": {…}}, in it a JSON Merge Patch (RFC 7396): an object shaped "+
		"like "+like+shape) {
		return nil, nil, false
	}
	body, err := httpjson.ReadBody(w, r, settingsChangeMax)
	if err != nil {
		httpjson.Refuse(w, err)
		return nil, nil, false
	}
	var sent struct {
		Settings json.RawMessage `json:"settings"`
	}
	var patch map[string]any
	if err = httpjson.DecodeStrict(body, &sent); err == nil {
		numbers := json.NewDecoder(bytes.NewReader(sent.Settings))
		numbers.UseNumber()
		if err = numbers.Decode(&patch); err != nil || patch == nil {
			err = errors.New("`settings` is an object of the settings to change")
		}
	}
	if err != nil {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": err.Error(),
			"hint": "send {\"settings\": {…}}, an object shaped like " + like + shape})
		return nil, nil, false
	}
	return sent.Settings, patch, true
}

// settingsBase is the tag of the settings that If-Match names, and "" where any will do. False is a header that names
// none, and is answered: tag is what it takes.
func settingsBase(w http.ResponseWriter, r *http.Request, tag string) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("If-Match"))
	if header == "" || header == "*" {
		return "", true
	}
	base := strings.TrimSuffix(strings.TrimPrefix(header, `"`), `"`)
	if base == "" || strings.ContainsAny(base, "\", \t") {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeBadIfMatch, httpjson.Detail{
			"detail": "If-Match takes the one " + tag,
			"hint":   "read the settings again and send that, or leave the header out"})
		return "", false
	}
	return base, true
}

// renderChangeRefusal renders err, for which the settings of node weren't changed. patch is the change as it was sent, for
// whoever has to make it by hand, and trusted what was decided of whoever asks about what only a person changes.
func renderChangeRefusal(node string, err error, patch map[string]any, trusted authz.Decision) FleetRefusal {
	conflict := func(code httpjson.Code, fields httpjson.Detail) FleetRefusal {
		return FleetRefusal{Status: http.StatusConflict, Code: code, Fields: fields}
	}
	var invalid *engine.SettingsInvalid
	var fleets *config.FleetSettingError
	var steps *config.ProcedureError
	var persons *engine.PersonOnly
	var kept *engine.SettingsRefusal
	var fails *engine.WouldNotStart
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.As(err, &invalid):
		return FleetRefusal{Status: http.StatusBadRequest, Code: httpjson.CodeValidationError, Fields: httpjson.Detail{
			"detail": invalid.Why(), "problems": invalid.Problems,
			"hint": "the file is as it was. Put that right in the change and send it again"}}
	case errors.As(err, &fleets):
		return conflict(httpjson.CodeNodeSettingsFleet, httpjson.Detail{"detail": fleets.Error(),
			"settings": settingPaths(fleets.Moves),
			"hint":     "leave that out, or change it for every node at once, by PATCH /fleet/settings without a node"})
	case errors.As(err, &steps):
		return conflict(httpjson.CodeNodeSettingsProcedure, httpjson.Detail{"detail": steps.Error(),
			"settings": settingPaths(steps.Moves),
			"hint":     "leave that out of the change, and follow the steps on the page that the detail names"})
	case errors.As(err, &persons):
		return renderPersonOnly(persons, trusted, func(settings string) string {
			return "only an administrator signed in as themselves changes who gets in to a node and what it trusts, and " +
				"this would change " + settings + "; confirm who you are and send it again, or leave that out"
		})
	case errors.Is(err, engine.ErrSettingsMoved):
		return FleetRefusal{Status: http.StatusPreconditionFailed, Code: httpjson.CodeVersionMoved, Fields: httpjson.Detail{
			"detail": "the node's settings have changed since they were read",
			"hint":   "read them again, and send the change if it still holds"}}
	case errors.As(err, &kept):
		says := renderSettingsRefusal(kept)
		fields := httpjson.Detail{"detail": says.Detail, "hint": says.Hint}
		if says.ByHand {
			if theirs, unwritten := config.NewHandChange(patch); unwritten == nil {
				fields["change"] = theirs
			}
		}
		out := conflict(says.Code, fields)
		if says.Code == httpjson.CodeNodeSettingsUndecided {
			out.Status, out.RetryAfter = http.StatusServiceUnavailable, authz.RetryUndecidedSeconds
		}
		return out
	case errors.As(err, &fails):
		// NOTHING FORCES A NODE TO START WITH A FILE IT CAN'T START WITH, so nobody is offered to.
		return conflict(httpjson.CodeNodeWouldNotStart, httpjson.Detail{"detail": fails.Why(),
			"hint": "the file is as it was. Put that right and send the change again"})
	}
	if refusal, known := renderNodeRefusal(node, err, true); known {
		return refusal
	}
	return FleetRefusal{Status: http.StatusInternalServerError, Code: httpjson.CodeNodeSettingsFailed,
		Fields: httpjson.Detail{"detail": err.Error(), "hint": "look at that node's log"}}
}

// renderPersonOnly is the authority table's own refusal for the settings in a change that only a person changes, naming
// them, with what hint says of them, and what Ask Crewlet's model tells its person where the request was its.
func renderPersonOnly(persons *engine.PersonOnly, d authz.Decision, hint func(settings string) string) FleetRefusal {
	if d.Unknown() {
		return FleetRefusal{Status: http.StatusServiceUnavailable, Code: httpjson.CodeUnavailable,
			RetryAfter: authz.RetryUndecidedSeconds}
	}
	status, code, fields := authz.RefusalFields(d)
	if fields == nil {
		fields = httpjson.Detail{}
	}
	paths := settingPaths(persons.Moves)
	fields["settings"] = paths
	if d.Reason == authz.ReasonAssistRefused {
		fields["detail"] = authz.AssistNeverSentence(authz.ActionFleetTrust)
	}
	said := make([]words.Said, len(paths))
	for i, path := range paths {
		said[i] = words.Said(path)
	}
	fields["hint"] = hint(words.And(said))
	return FleetRefusal{Status: status, Code: code, Fields: fields}
}

func settingPaths(moves []config.SettingMove) []string {
	out := make([]string, len(moves))
	for i, move := range moves {
		out[i] = move.Path
	}
	return out
}
