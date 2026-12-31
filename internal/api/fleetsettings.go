package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	apiOperator "github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

// THE SETTINGS THERE ARE, AND WHAT THE WHOLE FLEET HAS ONE VALUE OF, changed through whichever node takes the request:
// PATCH /fleet/settings with `{"settings": {…}}`, a JSON merge patch (RFC 7396) shaped like a node's settings file. No file
// changes and nothing restarts: the change is one record, which the running streams are brought to
// ([engine.FleetSettings]), and GET says how far they are. So nobody confirms a node, and there is nothing to force. WHERE THE
// COMPANY'S FILES ARE is a person's to say ([App.trusts]), as what a node trusts is.
// `dry_run=true` judges it and makes nothing of it, and If-Match names the `fleet.tag` that it was made from; `crewlet
// fleet set` without a node is a client.

// FleetSettingsControl says what the whole fleet has one value of, and changes it ([engine.FleetSettings]). Every engine
// has one, so it is required like [FleetNodeControl].
type FleetSettingsControl interface {
	Said(ctx context.Context) (engine.FleetSettingsSaid, error)
	Change(ctx context.Context, c engine.FleetSettingsChange) (engine.FleetSettingsChanged, error)
	// GiveUp gives up an object store that the company's files are on their way out of. See objectsgiveup.go.
	GiveUp(ctx context.Context, store string, check bool) (engine.StoreGivenUp, error)
}

// FleetSettings is GET /fleet/settings' answer: the settings there are.
type FleetSettings struct {
	Settings []FleetSetting `json:"settings"`
	// Fleet is the last change of what the whole fleet has one value of. Null, with the reason in FleetError, where that
	// couldn't be read; the settings there are don't wait for it.
	Fleet      *FleetSettingsSet `json:"fleet"`
	FleetError string            `json:"fleet_error,omitempty"`
	// Files is where the company's files are, which some of the settings say, and how far they have come. Null as Fleet is.
	Files *engine.FilesSaid `json:"files"`
}

// FleetSetting is one of them, with what the fleet has where it has one value of it.
type FleetSetting struct {
	config.Setting
	Fleet *engine.FleetSettingSaid `json:"fleet,omitempty"`
}

// FleetSettingsSet is the last change of what the whole fleet has one value of.
type FleetSettingsSet struct {
	// Tag is what a change made from this answer names, and the answer's ETag. IT IS OF WHAT IS SET: how far the streams
	// are moves without anybody having changed anything.
	Tag string `json:"tag"`
	// By is who made it, and At when, "" and null where nobody ever has.
	By string     `json:"by"`
	At *time.Time `json:"at"`
}

// serveSettingsThereAre says what a node's settings file can hold, and what each setting takes, as this build has it. A
// node of another release refuses what it doesn't know itself. `class` keeps those of one class, and `q` those whose path
// or description holds every word of it: the whole list is more than Ask Crewlet reads in one step.
func (a *App) serveSettingsThereAre(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	class := config.SettingClass(r.URL.Query().Get("class"))
	if class != "" && !class.Valid() {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidQuery, httpjson.Detail{
			"detail": fmt.Sprintf("no setting is of class %q", class),
			"hint":   "a setting is " + words.Or(config.SettingClasses())})
		return
	}
	answer := FleetSettings{Settings: []FleetSetting{}}
	said, err := a.fleetSettings.Said(r.Context())
	if err != nil {
		log.WarnContext(r.Context(), "api_fleet_settings_unread", "error", err)
		answer.FleetError = httpjson.Sentence(fleetSettingsUnread)
	} else {
		w.Header().Set("ETag", strconv.Quote(said.Tag))
		answer.Fleet, answer.Files = &FleetSettingsSet{Tag: said.Tag, By: said.By}, &said.Files
		if !said.At.IsZero() {
			answer.Fleet.At = &said.At
		}
	}
	sought := strings.Fields(strings.ToLower(r.URL.Query().Get("q")))
	for _, setting := range config.Settings() {
		text := strings.ToLower(setting.Path + " " + setting.Description)
		if class != "" && setting.Class != class ||
			slices.ContainsFunc(sought, func(word string) bool { return !strings.Contains(text, word) }) {
			continue
		}
		row := FleetSetting{Setting: setting}
		if is, are := said.Settings[setting.Path]; are {
			row.Fleet = &is
		}
		answer.Settings = append(answer.Settings, row)
	}
	writeJSON(w, http.StatusOK, answer)
}

// fleetSettingsUnread is what a person is told of a store that gives no answer, and not the errors that it came as, which
// the log has.
const fleetSettingsUnread = "the store that keeps what the whole fleet has set can't be read now"

// FleetSettingsChanged is the answer to a change that the fleet has from then on, or would have.
type FleetSettingsChanged struct {
	// Changed is whether a setting comes to hold something else. Without one nothing is written.
	Changed bool                 `json:"changed"`
	Moves   []config.SettingMove `json:"moves"`
	// Deletes is what goes for good by it, in a sentence, and Files what becomes of the company's files, "" for nothing.
	Deletes  string                  `json:"deletes"`
	Files    string                  `json:"files"`
	Warnings []config.CheckedWarning `json:"warnings"`
	// Tag names what the fleet has set from then on, as GET's `fleet.tag` does.
	Tag string `json:"tag"`
}

func (a *App) changeFleetSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	change, settings, ok := fleetSettingsAskedOf(w, r)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	trusted := a.trusts(r.Context(), caller)
	change.By, change.Trusted = iam.ActorFor(caller), trusted.Allowed
	// WithoutCancel: what became of a write that nobody waits for any more is told by the record alone.
	out, err := a.fleetSettings.Change(context.WithoutCancel(r.Context()), change)
	refusal := renderFleetSettingsRefusal(err, trusted)
	if !change.Check && (err != nil || len(out.Moves) > 0) {
		a.auditFleetSettings(r, change.By, settings, out.Moves, err, refusal)
	}
	said := []any{"by", change.By.Name, "operator", change.By.OperatorID, "settings", settings}
	if err != nil {
		log.WarnContext(r.Context(), "api_fleet_settings_refused", append(said, "check", change.Check, "code", refusal.Code,
			"error", err)...)
		refusal.Write(w)
		return
	}
	status := http.StatusOK
	if !change.Check && len(out.Moves) > 0 {
		log.WarnContext(r.Context(), "api_fleet_settings_changed", append(said, "tag", out.Tag)...)
		status = http.StatusAccepted
	}
	writeJSON(w, status, FleetSettingsChanged{Changed: len(out.Moves) > 0, Moves: out.Moves, Deletes: out.Deletes,
		Files: out.Files, Warnings: out.Warnings, Tag: out.Tag})
}

// fleetSettingsAskedOf is what r asks to change in what the whole fleet has, less who asks, and the path of each setting it
// names. False is a request that asks for nothing, and is answered.
func fleetSettingsAskedOf(w http.ResponseWriter, r *http.Request) (change engine.FleetSettingsChange, settings []string, ok bool) {
	// THE CHECK BEFORE ANYTHING ELSE, as [settingsAskedOf] has it.
	if change.Check, ok = httpjson.Flag(w, r, authz.DryRunQuery, dryRunHint); !ok {
		return change, nil, false
	}
	if change.Base, ok = settingsBase(w, r, "`fleet.tag` that GET answered"); !ok {
		return change, nil, false
	}
	sent, patch, ok := settingsPatch(w, r, "a node's settings file")
	if !ok {
		return change, nil, false
	}
	change.Patch = sent
	return change, config.SettingsNamed(patch), true
}

// renderFleetSettingsRefusal renders err, for which the fleet's settings weren't changed. trusted is what was decided of whoever asks
// about what only a person changes.
func renderFleetSettingsRefusal(err error, trusted authz.Decision) FleetRefusal {
	var invalid *engine.SettingsInvalid
	var own *config.NodeSettingError
	var persons *engine.PersonOnly
	var rests *engine.CopiesRestedOn
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.As(err, &invalid):
		out := refusedFor(http.StatusBadRequest, httpjson.CodeValidationError, invalid.Why(),
			"nothing was changed. Put that right in the change and send it again")
		out.Fields["problems"] = invalid.Problems
		return out
	case errors.As(err, &own):
		out := refusedFor(http.StatusConflict, httpjson.CodeFleetSettingsNode, own.Error(),
			"leave that out, or change it on one node after another, each by its own PATCH /fleet/settings/{node}")
		out.Fields["settings"] = own.Paths
		return out
	case errors.As(err, &persons):
		return renderPersonOnly(persons, trusted, func(settings string) string {
			return "only an administrator signed in as themselves says where the company's files are, and this would change " + settings +
				"; confirm who you are and send it again, or leave that out"
		})
	case errors.As(err, &rests):
		out := refusedFor(http.StatusConflict, httpjson.CodeFleetSettingsNeeded, rests.Why(),
			"set `stream.sync: always` on each of them first, or keep that many copies")
		out.Fields["nodes"] = rests.Nodes
		return out
	case errors.Is(err, engine.ErrFleetSettingsMoved):
		return refusedFor(http.StatusPreconditionFailed, httpjson.CodeVersionMoved, "somebody has changed the fleet's settings since "+
			"they were read", "read them again, and send the change if it still holds")
	case errors.Is(err, engine.ErrFleetSettingsUnread):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, fleetSettingsUnread+", so nothing was changed",
			"ask again in a moment")
	case errors.Is(err, engine.ErrFleetSettingsUnanswered):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "the store gave no answer to the change, which "+
			"may have been made all the same", "read the settings before you ask again")
	}
	if out, gone := renderAskerGone(err); gone {
		return out
	}
	return refusedFor(http.StatusInternalServerError, httpjson.CodeFleetSettingsFailed, err.Error(), "look at this node's log")
}

// renderAskerGone renders err where a change of what the whole fleet has wasn't made because whoever asked for it isn't let in
// any more, in the words of what they are refused with now, or nobody can tell.
func renderAskerGone(err error) (FleetRefusal, bool) {
	switch ended, gone := errors.AsType[*auth.Ended](err); {
	case !gone:
		return FleetRefusal{}, false
	case ended.Refusal == nil:
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "whether whoever asked for this is still signed in "+
			"can't be read now, so nothing was changed", "send it again in a moment"), true
	case ended.Refusal.Status == http.StatusUnauthorized:
		return refusedFor(ended.Refusal.Status, ended.Refusal.Code, ended.Refusal.Detail, "sign in and send it again; nothing was changed"), true
	default:
		return refusedFor(ended.Refusal.Status, ended.Refusal.Code, ended.Refusal.Detail, "nothing was changed; send it again once that is put right"), true
	}
}

// auditFleetSettings puts on record what became of a change by by of what the whole fleet has, which names settings and
// moves moves.
func (a *App) auditFleetSettings(r *http.Request, by iam.Actor, settings []string, moves []config.SettingMove, err error,
	refusal FleetRefusal) {

	record := types.FleetSettingsChanged{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
		Remote: a.guard.Client(r), Outcome: types.AuditApplied, Settings: []types.FleetSettingMove{}}
	switch {
	case err == nil:
	case errors.Is(err, engine.ErrFleetSettingsUnanswered):
		record.Outcome = types.AuditUnknown
	case refusal.Status == http.StatusInternalServerError:
		record.Outcome = types.AuditFailed
	default:
		record.Outcome, record.Refusal = types.AuditRefused, string(refusal.Code)
	}
	if record.Outcome == types.AuditApplied || record.Outcome == types.AuditUnknown {
		for _, move := range moves {
			record.Settings = append(record.Settings, types.FleetSettingMove{Name: move.Path, Before: auditedValue(move.Before),
				After: auditedValue(move.After)})
		}
	} else {
		for _, path := range settings {
			record.Settings = append(record.Settings, types.FleetSettingMove{Name: path})
		}
	}
	apiOperator.Audit(r.Context(), a.audit, types.NewFleetSettingsChanged(record))
}

// auditedValue is value as the record has it, "" for none.
func auditedValue(value any) string {
	if value == nil {
		return ""
	}
	if text, err := json.Marshal(value); err == nil {
		return string(text)
	}
	return fmt.Sprint(value)
}
