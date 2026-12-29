package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// A CHANGE OF A NODE'S SETTINGS IS A RESTART WITH ONE MORE STEP: as the order is taken, the changed file takes the place
// of the one the node goes by, and the node's next start tries it (internal/settingsfile). So whatever holds a restart
// up holds up a change, and what the file comes to say is judged beside that. Where any of it refuses, the file is as it
// was and the node stays at work.
//
// THE NODE JUDGES IT ITSELF, whichever one took the request (fleetnodes.go): the file, the environment it is read in and
// the flags that go over it are on its machine alone. Where its engine is down, what stands in for that does (downchange.go).

// SettingsChange is a change of a node's settings file, as somebody asks for it.
type SettingsChange struct {
	// Patch is a JSON merge patch (RFC 7396) of what the node says the file gives ([NodeSettings.Settings]).
	Patch json.RawMessage
	// Base is the tag of what the node said as that was read ([NodeSettings.Tag]), "" for whatever it is now.
	Base string
	// Check is to judge the change as it would be judged, and do nothing.
	Check bool
	// Trusted is whether By may change what only a person may ([config.SettingPerson]).
	Trusted bool
	// Now and Force are a restart's ([NodeOrder]), but that nothing forces a file on a node that wouldn't start with it.
	Now, Force bool
	// By is who asks.
	By iam.Actor
}

// SettingsChanged is what comes of a change.
type SettingsChanged struct {
	Node string
	// Moves is each setting that comes to hold something else. With none of them nothing is written and nothing restarts.
	Moves []config.SettingMove
	// Warnings are those of the changed file, and which of them it brings.
	Warnings []config.CheckedWarning
	// NeedsKeeping is that the node goes back to what it had unless somebody who gets in with the change has it keep
	// that ([FleetNodes.KeepSettings]).
	NeedsKeeping bool
	// TriedBy is what has the node try it, empty where nothing changes.
	TriedBy SettingsTriedBy
	// Away is what the node says of itself from then on, nil where it does nothing.
	Away *AwayNode
}

// SettingsTriedBy is what has a node try a change of its settings, and so when it does.
type SettingsTriedBy string

const (
	// TriedByRestart is a node that runs its engine, and restarts with the change.
	TriedByRestart SettingsTriedBy = "restart"
	// TriedByStart is one whose engine can't run, which is started with the change at once.
	TriedByStart SettingsTriedBy = "start"
	// TriedByNextStart is one that somebody stopped: it stays so, and tries the change once it is started.
	TriedByNextStart SettingsTriedBy = "next_start"
)

// SettingsTriers is everything that has a node try one.
func SettingsTriers() []SettingsTriedBy {
	return []SettingsTriedBy{TriedByRestart, TriedByStart, TriedByNextStart}
}

// ErrSettingsMoved is a change of settings that aren't what the node says of them any more.
var ErrSettingsMoved = errors.New("engine: the node's settings aren't what they were when they were read")

// SettingsInvalid is a change that makes a file of a node's settings no node starts with, by the rules of the release
// that runs there.
type SettingsInvalid struct{ Problems []config.Problem }

func (s *SettingsInvalid) Error() string {
	return "engine: the changed settings are refused: " + s.Why()
}

// Why is every rule the file would break, a line each.
func (s *SettingsInvalid) Why() string {
	var lines []string
	for _, problem := range s.Problems {
		if !slices.Contains(lines, problem.Message) {
			lines = append(lines, problem.Message)
		}
	}
	return strings.Join(lines, "\n")
}

// PersonOnly is a change refused for the settings in it that only a person changes ([config.SettingRule]), asked for by
// somebody who may not.
type PersonOnly struct{ Moves []config.SettingMove }

// forPersons is moves refused so, nil where there is none like it among them, or trusted says that whoever asks may.
func forPersons(moves []config.SettingMove, trusted bool) error {
	persons := slices.DeleteFunc(slices.Clone(moves), func(m config.SettingMove) bool { return !m.Person })
	if trusted || len(persons) == 0 {
		return nil
	}
	return &PersonOnly{Moves: persons}
}

func (p *PersonOnly) Error() string {
	return "engine: only a person changes " + words.And(settingsSaid(p.Moves))
}

// settingsSaid is the path of each of moves, as a sentence says it.
func settingsSaid(moves []config.SettingMove) []words.Said {
	out := make([]words.Said, len(moves))
	for i, move := range moves {
		out[i] = words.Said(move.Path)
	}
	return out
}

// settingsJudged is a change that a node's settings file can take. Without moves it changes nothing.
type settingsJudged struct {
	// base is what the file holds, and text what it is to hold.
	base, text []byte
	moves      []config.SettingMove
	// since is the path of all that isn't as the node last got to work with it: more than moves, where this joins a
	// change that wasn't tried yet. needsKeeping is [mayShutOut] of that.
	since        []string
	needsKeeping bool
	// was and is are what the node runs with by the one and by the other, its command line over both. was is nil where the
	// node couldn't be started with it.
	was, is *config.Bootstrap
}

// moved reports whether the setting at path comes to hold something else.
func (j settingsJudged) moved(path string) bool {
	return slices.ContainsFunc(j.moves, func(m config.SettingMove) bool { return m.Path == path })
}

// judge is what c makes of the file that by goes by.
//
// WHAT IS WRONG WITH THE CHANGE COMES BEFORE WHAT KEEPS THE FILE from being changed, so that whoever has to write it into
// the file by hand is given one that the node would start with.
func (s *SettingsFile) judge(by settingsReader, c SettingsChange) (settingsJudged, error) {
	var none settingsJudged
	is, err := s.read(by)
	switch {
	case err != nil:
		return none, err
	case is.holds == nil:
		return none, is.says.Refusal
	case c.Base != "" && c.Base != is.says.Tag:
		return none, ErrSettingsMoved
	}
	patch, err := c.patch()
	if err != nil {
		return none, err
	}
	changed, err := is.holds.Change(patch, nil)
	if err == nil {
		err = s.Flags.Overrides(changed.Moves)
	}
	if err != nil {
		return none, refusedSettings(err)
	}
	if err = forPersons(changed.Moves, c.Trusted); err != nil || len(changed.Moves) == 0 {
		return none, err
	}
	if err = s.Over(changed.Is); err != nil {
		return none, refusedSettings(err)
	}
	switch {
	case is.says.Refusal != nil:
		return none, is.says.Refusal
	case changed.Text == nil:
		return none, &SettingsRefusal{Code: SettingsByHand, Detail: changed.ByHand}
	}
	out := settingsJudged{base: is.lies.Text(), text: changed.Text, moves: changed.Moves, is: changed.Is}
	if held, unread := is.holds.Change(map[string]any{}, nil); unread == nil && s.Over(held.Is) == nil {
		out.was = held.Is
	}
	proven, err := is.lies.Proven(by.node)
	if err != nil {
		return none, err
	}
	out.since, err = config.SettingsBetween(proven.Text(), out.text)
	return out, err
}

// patch is [SettingsChange.Patch] read, each number as it was written.
func (c SettingsChange) patch() (map[string]any, error) {
	patch, ok := patchFrom(c.Patch)
	if !ok {
		return nil, fmt.Errorf("%w: a change of its settings is a JSON object of them", ErrInvalidNodeOrder)
	}
	return patch, nil
}

// patchFrom is text, a JSON merge patch, each number as it was written. False is one that is no object.
func patchFrom(text json.RawMessage) (map[string]any, bool) {
	numbers := json.NewDecoder(bytes.NewReader(text))
	numbers.UseNumber()
	var patch map[string]any
	err := numbers.Decode(&patch)
	return patch, err == nil && patch != nil
}

// refusedSettings is err, by which a changed file was refused, as an answer that crosses to whoever asked.
func refusedSettings(err error) error {
	if steps, ok := errors.AsType[*config.ProcedureError](err); ok {
		return steps
	}
	if fleet, ok := errors.AsType[*config.FleetSettingError](err); ok {
		return fleet
	}
	return &SettingsInvalid{Problems: config.Problems(err)}
}

// make has the file hold what was judged, for by.
func (s *SettingsFile) make(node string, judged settingsJudged, by iam.Actor, at time.Time) error {
	err := s.File.Make(node, judged.base, judged.text, settingsfile.Asked{By: by.Name, ByKind: by.Kind,
		OperatorID: by.OperatorID, At: at.UTC(), Settings: judged.since, NeedsKeeping: judged.needsKeeping})
	// WHAT WASN'T SO AS IT WAS JUDGED, a moment ago.
	fixed, isFixed := errors.AsType[*settingsfile.Fixed](err)
	switch {
	case isFixed:
		return &SettingsRefusal{Code: SettingsUnwritable, Detail: fixed.Why}
	case errors.Is(err, settingsfile.ErrTrying):
		return &SettingsRefusal{Code: SettingsChanging}
	case errors.Is(err, settingsfile.ErrEdited):
		return ErrSettingsMoved
	}
	return err
}

// settingsOutcome is what comes of a change, as the node that judged it says so.
type settingsOutcome struct {
	Moves        []config.SettingMove    `json:"moves"`
	Warnings     []config.CheckedWarning `json:"warnings"`
	NeedsKeeping bool                    `json:"needs_keeping"`
	TriedBy      SettingsTriedBy         `json:"tried_by,omitempty"`
	// entry is what that node says of itself from then on, nil where it does nothing.
	entry *coord.NodeAway
}

// nothingMoves is what comes of a change by which nothing comes to hold something else.
func nothingMoves() settingsOutcome {
	return settingsOutcome{Moves: []config.SettingMove{}, Warnings: []config.CheckedWarning{}}
}

// outcome is what comes of a change that the node called id tries by what by says.
func (j settingsJudged) outcome(id string, by SettingsTriedBy, where fleetOnce) settingsOutcome {
	return settingsOutcome{Moves: j.moves, Warnings: j.warnings(id, where), NeedsKeeping: j.needsKeeping, TriedBy: by}
}

// paths is the path of each setting that comes to hold something else.
func (j settingsJudged) paths() []string {
	out := make([]string, len(j.moves))
	for i, move := range j.moves {
		out[i] = move.Path
	}
	return out
}

// changeSettings judges c and has this node carry it out. from is the node that took the request.
func (e *Engine) changeSettings(ctx context.Context, c SettingsChange, from string) (settingsOutcome, error) {
	none := nothingMoves()
	done, err := e.orders.taking.take(ctx)
	if err != nil {
		return none, e.unchanged(ctx, err)
	}
	defer done()
	t, err := e.takes(NodeOrder{Op: NodeRestart, Mode: e.askedMode, Now: c.Now, Force: c.Force, By: c.By})
	switch {
	case err != nil:
		return none, err
	case t.before != nil && t.before.Reason == coord.AwayStop:
		return none, ErrNodeStopping // A restart would have it come back, which this doesn't ask for.
	case t.again:
		t.order.Mode, t.entry.Mode = statelog.MaintenanceMode(t.before.Mode), t.before.Mode
	}
	judged, err := e.settingsFile.judge(e.settingsReader(), c)
	if err != nil || len(judged.moves) == 0 {
		return none, err
	}
	where := readOnce(ctx, e.whereAll)
	if err = e.sparesSettings(ctx, judged, where); err != nil && (!c.Force || isRefused(err)) {
		return none, e.unchanged(ctx, err)
	}
	starts := func(ctx context.Context) error { return e.settingsFile.startsWith(ctx, e.id, judged.text) }
	switch {
	case t.again || c.Force:
		if err = undecided(starts(ctx)); err == nil && !c.Force {
			err = e.staysForLast(ctx, e.orders.goesPast()) // Where it stays, nothing is to be changed.
		}
	default:
		err = e.mayGo(ctx, &t, starts)
	}
	if err != nil && (!c.Force || isRefused(err)) {
		return none, e.unchanged(ctx, err)
	}
	judged.needsKeeping = mayShutOut(e.id, judged.since, judged.is, where)
	out := judged.outcome(e.id, TriedByRestart, where)
	if c.Check {
		return out, nil
	}
	if t.settings = judged.paths(); c.Force {
		e.forcesLast(ctx, &t)
	}
	entry, err := e.carryOut(ctx, t, from, func() error { return e.settingsFile.make(e.id, judged, c.By, e.now()) })
	if err != nil {
		return none, err
	}
	out.entry = &entry
	return out, nil
}

// isRefused reports whether err is a rule that settings break, or a start that they fail, which nothing gets past.
func isRefused(err error) bool {
	_, breaks := errors.AsType[*SettingsInvalid](err)
	_, fails := errors.AsType[*WouldNotStart](err)
	return breaks || fails
}

// unchanged is err, for which this node keeps its settings and doesn't restart, as a restart's refusal is where force gets
// past it: beside what the node's copies hold.
func (e *Engine) unchanged(ctx context.Context, err error) error {
	if isRefused(err) {
		return err
	}
	return e.besideItsCopies(ctx, coord.AwayRestart, err)
}

// sparesSettings is nil where the changed settings leave the company and the broker what they need of this node: a role
// that no other node has, and room for what the broker's streams have reserved here.
func (e *Engine) sparesSettings(ctx context.Context, judged settingsJudged, where fleetOnce) error {
	if judged.moved(brokerLimitSetting) {
		if err := e.brokerHolds(ctx, judged.is.Stream.StoreMaxBytes); err != nil {
			return err
		}
	}
	return judged.sparesRoles(e.profile, e.roleNeeded, where)
}

// sparesRoles is nil where the change leaves the company each role that it takes from node and that is needed, by another
// node, and [undecided] otherwise.
func (j settingsJudged) sparesRoles(node placement.NodeProfile, needed func(placement.NodeRole) bool, where fleetOnce) error {
	if !j.moved("node.roles") && !j.moved("api.port") {
		return nil
	}
	all, err := where()
	if err != nil {
		return undecided(err)
	}
	roles := j.is.Profile(node.ID).Roles
	return rolesSpared(node, all.atWorkBeside(node.ID), needed, func(role placement.NodeRole) bool {
		return roles.Has(role) && (role != placement.RoleIngress || takesRequests(j.is, node.ID))
	})
}

const brokerLimitSetting = "stream.store_max_bytes"

// brokerHolds is nil where this node's own broker can start again under limit, which counts whole reservations and not
// what is stored of them. A limit of 0 is the broker's to work out as it starts.
func (e *Engine) brokerHolds(ctx context.Context, limit int64) error {
	broker, reads := e.backends.Queue.(budgetReader)
	if !reads || limit == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, jsprovision.LookupBudget)
	defer cancel()
	budget, err := broker.StreamBudget(ctx)
	switch {
	case err != nil:
		return undecided(err)
	case budget.Source != jetstream.BudgetServerStore || budget.Committed <= limit:
		return nil
	}
	return &SettingsInvalid{Problems: config.Problems(&config.Fault{Path: config.Path{"stream", "store_max_bytes"},
		Kind: config.ErrOutOfRange, Detail: fmt.Sprintf("the broker's streams have reserved %d bytes on this node, and "+
			"it takes no less for them to be there again. Give it at least that, or set a log to a smaller size first "+
			"(`crewlet fleet set`, docs/guides/retention.md)", budget.Committed)})}
}

// warnings is every advisory about the changed file of the node called id, with those it brings told apart from those the
// node runs with already, and one for each setting that the other nodes are to have alike.
func (j settingsJudged) warnings(id string, where fleetOnce) []config.CheckedWarning {
	var held []config.Warning
	if j.was != nil {
		held = BootstrapWarnings(j.was)
	}
	out := config.CheckedWarnings(BootstrapWarnings(j.is), held)
	alike := slices.DeleteFunc(slices.Clone(j.moves),
		func(m config.SettingMove) bool { return !config.FleetWide(m.Path) })
	if len(alike) == 0 {
		return out
	}
	others := "every other node"
	if all, err := where(); err == nil {
		names := all.namesBeside(id)
		if len(names) == 0 {
			return out
		}
		others = words.AndMore(names, namesSaid)
	}
	for _, move := range alike {
		then := "Change it on "
		if config.Entrance(move.Path) {
			then = "Sign in at this one with it first, then change it on "
		}
		out = append(out, config.CheckedWarning{Introduced: true, Warning: config.AdvisoryAt(move.Path,
			"whichever node a request reaches goes by its own, so the whole fleet should have this alike. "+then+
				others+" as well, one after another")})
	}
	return out
}

// nodeChangesSettings has a node change its settings file and restart. It is no order of its own ([NodeOps]), and NEVER A
// RESTART WITH A FIELD MORE: a node of an older release would pass over that and restart.
const nodeChangesSettings NodeOp = "change"

// settingsRequest is what a [nodeRequest] asks for beside what an order does.
type settingsRequest struct {
	Patch json.RawMessage `json:"patch"`
	Base  string          `json:"base,omitempty"`
	Check bool            `json:"check,omitempty"`
}

// changeRequest is the request that says c ([nodeRequest.change]).
func changeRequest(c SettingsChange) nodeRequest {
	req := orderRequest(NodeOrder{Op: nodeChangesSettings, Now: c.Now, Force: c.Force, By: c.By})
	req.Trusted, req.Change = c.Trusted, &settingsRequest{Patch: c.Patch, Base: c.Base, Check: c.Check}
	return req
}

func (r nodeRequest) change() SettingsChange {
	order := r.order()
	out := SettingsChange{Trusted: r.Trusted, Now: order.Now, Force: order.Force, By: order.By}
	if what := r.Change; what != nil {
		out.Patch, out.Base, out.Check = what.Patch, what.Base, what.Check
	}
	return out
}

// Change has node change its settings file as c says and restart with it, and answers what comes of that.
func (f *FleetNodes) Change(ctx context.Context, node string, c SettingsChange) (SettingsChanged, error) {
	if node == f.e.id {
		judged, cancel := context.WithTimeout(ctx, nodeJudgeWait)
		defer cancel()
		out, err := f.e.changeSettings(judged, c, f.e.id)
		if err != nil {
			return SettingsChanged{}, err
		}
		return settingsChanged(node, out, f.e.FleetTime()), nil
	}
	reply, err := f.passOn(ctx, node, changeRequest(c))
	switch {
	case err != nil:
		return SettingsChanged{}, err
	case reply.Code != "" || reply.Changed == nil:
		return SettingsChanged{}, reply.refusal()
	}
	out := *reply.Changed
	out.entry = reply.Entry
	return settingsChanged(node, out, f.e.FleetTime()), nil
}

// settingsChanged is out, by which node answered, as whoever asked is told of it at now.
func settingsChanged(node string, out settingsOutcome, now fleettime.Clock) SettingsChanged {
	changed := SettingsChanged{Node: node, Moves: out.Moves, Warnings: out.Warnings, NeedsKeeping: out.NeedsKeeping,
		TriedBy: out.TriedBy}
	if out.entry != nil {
		away := awayNode(*out.entry, now)
		changed.Away = &away
	}
	return changed
}
