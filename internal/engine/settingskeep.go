package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER ANYBODY STILL GETS IN IS WHAT A NODE CAN'T TELL. It may be at work with a change of who gets in, or where
// ([config.Entrance]), that shut everybody out, and nobody could take that back but at its machine. So such a change of
// the only node that takes requests stays once SOMEBODY WHO GOT IN WITH IT says so, and where nobody does within
// [NodeReturnWait] of the node being at work, it restarts with the settings from before.
//
// NOTHING ELSE IS TAKEN FOR THAT WORD, a request that happened to come in least of all: the one that keeps a change passes
// all that the one that takes it back would have to.

// SettingsKeep is somebody having a node keep the change of its settings that it is at work with.
type SettingsKeep struct {
	// Trusted is whether By may change what only a person may, as in [SettingsChange].
	Trusted bool
	By      iam.Actor
}

// ErrNothingToKeep is a node that no change of its settings is being tried on.
var ErrNothingToKeep = errors.New("engine: the node tries no change of its settings that could be kept")

// takesRequests reports whether the node called id has an API to ask, once it runs with b.
func takesRequests(b *config.Bootstrap, id string) bool {
	return b.API.Port != 0 && b.Profile(id).RunsIngress()
}

// mayShutOut reports whether a change of settings may shut everybody out of the node called id, which comes to run with b, so
// that it stays only once somebody has it kept: it moves who gets in or where, and no other node is known to take requests. NOT
// WHERE THIS ONE TAKES NONE ANY MORE EITHER, which was forced on it: nobody could ever have it keep that.
func mayShutOut(id string, settings []string, b *config.Bootstrap, where fleetOnce) bool {
	if !slices.ContainsFunc(settings, config.Entrance) || !takesRequests(b, id) {
		return false
	}
	all, err := where()
	return err != nil || !slices.ContainsFunc(all.atWorkBeside(id), placement.NodeProfile.RunsIngress)
}

// MayShutOut is [mayShutOut] of a change that this node is at work with. WHO ELSE TAKES REQUESTS MAY BE ANOTHER BY THEN than as
// the change was made: a node that was stopped tries it whenever somebody has it started.
func (e *Engine) MayShutOut(ctx context.Context, settings []string) bool {
	ctx, cancel := context.WithTimeout(ctx, nodeJudgeWait)
	defer cancel()
	return mayShutOut(e.id, settings, e.boot, func() (fleetWhere, error) { return e.whereAll(ctx) })
}

// keepSettings has this node keep the change of its settings that it is at work with, and answers what became of that. One
// that is kept already is answered as one that is. from is the node that took the request.
func (e *Engine) keepSettings(ctx context.Context, keep SettingsKeep, from string) (*settingsfile.Change, error) {
	done, err := e.orders.taking.take(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	// AS A DRAIN IS TAKEN: by a node that has started, and not by one on its way down, whose next start goes back.
	if _, err = e.takes(NodeOrder{Op: NodeDrain, By: keep.By}); err != nil {
		return nil, err
	}
	switch {
	case !e.orders.atWork.is():
		return nil, ErrNodeStarting
	case e.settingsFile == nil:
		return nil, errNoSettingsFile
	}
	last, err := e.settingsFile.File.Change(e.id)
	switch {
	case err != nil:
		return nil, err
	case last != nil && last.State == settingsfile.ChangeKept:
		return last, nil
	case last == nil || last.State != settingsfile.ChangeTrying:
		return nil, ErrNothingToKeep
	}
	if persons := personsAmong(last.Settings); len(persons) > 0 && !keep.Trusted {
		return nil, &PersonOnly{Moves: persons}
	}
	unkept := e.settingsFile.Keep()
	// WHAT LIES THERE SAYS WHETHER IT STAYS, though not all of that could be written down.
	last, err = e.settingsFile.File.Change(e.id)
	if err != nil || last == nil || last.State != settingsfile.ChangeKept {
		return nil, fmt.Errorf("engine: the change of its settings couldn't be kept, and the node still goes back to "+
			"what it had: %w", errors.Join(unkept, err))
	}
	log.WarnContext(ctx, "node_settings_kept", "node", e.id, "settings", last.Settings, "by", keep.By.Name,
		"by_kind", string(keep.By.Kind), "operator_id", keep.By.OperatorID, "asked_by", from)
	return last, nil
}

// personsAmong is those of settings that only a person changes, as a refusal names them.
func personsAmong(settings []string) []config.SettingMove {
	var out []config.SettingMove
	for _, path := range settings {
		if rule := config.RuleOf(path); rule.Class == config.SettingPerson {
			out = append(out, config.SettingMove{Path: path, SettingRule: rule})
		}
	}
	return out
}

// GoBack has this node restart with the settings from before the change that it tries, since nobody had it keep that in
// time. It asks again until the node goes, somebody has the change kept after all, or ctx ends. FOR THE REST OF THE FLEET IT
// WAITS ONLY SO LONG: nobody may get in to put right what holds it, a node that was stopped for a week say.
//
// NOT SO FOR A COPY THAT IS KNOWN TO LACK WHAT ITS OWN HOLD: nobody was asked whether that may be lost. Where it can't be told
// any more the time begins anew, so one look that fails doesn't have it go past what the last one found. Where they are the
// last whole ones and no longer written, no copy makes up for that, and the node stays as it is for good ([LastCopies]). And
// where another node came back from a crash a moment ago it waits a little longer ([crashWait]).
func (e *Engine) GoBack(ctx context.Context) {
	defer e.goingBack.Store(nil)
	for since, held := time.Now(), ""; ; {
		err := e.goesBack(ctx, time.Since(since))
		if err == nil || ctx.Err() != nil {
			return
		}
		stays := knownToCost(err)
		if stays {
			since = time.Now()
		}
		says := goesBackLater{by: since.Add(returnWithin), stays: stays}
		if by, last := toldBy(err), says.by.Add(crashWait); by.After(last) {
			says.by = last
		} else if by.After(says.by) {
			says.by = by
		}
		e.goingBack.Store(&says)
		detail := says.why(err)
		if why := waitsFor(err) + detail; why != held {
			held = why
			log.WarnContext(ctx, "settings_change_not_taken_back", "node", e.id, "error", err.Error(), "detail", detail)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.orders.pause()):
		}
	}
}

// crashWait is how much longer than [returnWithin] a node that goes back waits for others that came back from a crash a
// moment ago, whose copies aren't told of yet: two such waits in full, for a second node or a second crash. WITHOUT AN END
// two nodes that crash in turn would hold it for hours.
var crashWait = 2 * shortcopy.SettlesWithin()

// goesBackLater is what holds a node that is to go back to its settings from before: until by at the latest, or for as long as
// it stays so.
type goesBackLater struct {
	by    time.Time
	stays bool
}

// why is what whoever runs the node reads of that beside err, which holds it.
func (g goesBackLater) why(err error) string {
	const unkept = "nobody had the node keep its changed settings, and it "
	latest := "It goes back at " + g.by.UTC().Format(time.TimeOnly) + " UTC at the latest"
	more, _ := errors.AsType[*HoldsMore](err)
	switch {
	case more != nil && more.Last != nil && (more.Last.Known() || !g.stays):
		last := more.Last
		keep := "eep them with `crewlet fleet set " + last.Node + " -keep`"
		if !more.Early() { // Which ends by itself, and may still show that force loses more.
			keep += ", or " + more.Way(last.copyThen("restart it with crewlet fleet restart "+last.Node+" -force"))
		}
		if g.stays {
			return unkept + "can't go back to those from before: " + last.Risk() + ". It stays on the changed settings. K" + keep
		}
		first := ". Before that, "
		if len(last.Down) > 0 {
			first += "start " + words.AndMore(last.Down, namesSaid) + ", whose copies may be whole, or "
		}
		return unkept + "can't go back to those from before yet: " + last.Risk() + ". " + latest + ", " + MayLose + first + "k" + keep
	case more != nil && len(more.Lacking) > 0:
		return unkept + "can't restart with those from before yet. It tries again until it can, which is not before the copies on " +
			words.And(more.Lacking) + " hold all the messages that its own do"
	case more != nil && len(more.settling) > 0:
		again, first := byStarts(more.settling)
		return unkept + "can't restart with those from before yet, since it can't be told yet whether the copies on " +
			words.And(slices.Concat(first, again)) + " hold all the messages that its own do. " + latest + ", " + MayLose
	case more != nil:
		return unkept + "can't restart with those from before yet. " + latest + ", " + MayLose
	}
	if _, waits := whyHeld(err); waits && !isRefused(err) {
		return unkept + "can't restart with those from before yet. " + latest
	}
	return unkept + "can't restart with those from before yet. It tries again until it can"
}

// knownToCost is whether err holds a node whose restart is known to lose messages: a copy elsewhere lacks
// what the node's own holds, or that is one of its [LastCopies].
func knownToCost(err error) bool {
	more, _ := errors.AsType[*HoldsMore](err)
	return more != nil && (len(more.Lacking) > 0 || more.Last != nil && more.Last.Known())
}

// toldBy is when it can be told at the latest whether copies elsewhere lack what those of the node that err holds do, since
// their members came back from a crash a moment ago: for the first time in a row or not. Zero is that nobody did.
func toldBy(err error) (by time.Time) {
	if more, is := errors.AsType[*HoldsMore](err); is {
		for _, s := range more.settling {
			if s.Until.After(by) {
				by = s.Until
			}
		}
	}
	return by
}

// goesBack is nil once this node is on its way to that, or has nothing to go back from any more. waited is how long it has
// waited for the rest of the fleet. NOTHING GETS PAST A START THAT WOULD FAIL: a node that nobody gets in to goes on with the
// work of its agents, and one that is down does nothing. Nor past what is [knownToCost].
func (e *Engine) goesBack(ctx context.Context, waited time.Duration) error {
	overdue := waited >= returnWithin
	ctx, cancel := context.WithTimeout(ctx, nodeJudgeWait)
	defer cancel()
	done, err := e.orders.taking.take(ctx)
	if err != nil {
		return err
	}
	defer done()
	last, err := e.settingsFile.File.Change(e.id)
	if err != nil {
		return err
	}
	says, told := e.away.current()
	if last == nil || last.State != settingsfile.ChangeTrying ||
		told && says.State != coord.AwayJoining && says.Reason != coord.AwayDrain { // It goes down for somebody already.
		return nil
	}
	// NOBODY GETS IN WHILE IT WAITS for the work it runs, which the next start takes up again.
	t, err := e.takes(NodeOrder{Op: NodeRestart, Mode: e.askedMode, Now: true, Force: overdue,
		By: iam.Actor{Name: "engine", Kind: iam.ActorSystem}})
	if err != nil {
		return err
	}
	t.past.all = true // Of a copy that stops until it goes, however long it waited: nobody may be there to be told.
	held := e.mayGo(ctx, &t, e.startsAgain)
	if held != nil {
		held = e.unchanged(ctx, held)
		if !overdue || isRefused(held) || knownToCost(held) || waited < returnWithin+crashWait && toldBy(held).After(time.Now()) {
			return held
		}
	}
	if _, err = e.carryOut(ctx, t, e.id, func() error { return nil }); err != nil || held == nil {
		return err
	}
	detail := "nobody had the node keep its changed settings, and it has waited for the rest of the fleet as long as it " +
		"does. So it restarts with those from before all the same"
	if _, unsure := errors.AsType[*HoldsMore](held); unsure {
		detail += ", " + MayLose
	}
	log.WarnContext(ctx, "settings_change_taken_back_unspared", "node", e.id, "error", held.Error(), "detail", detail)
	return nil
}

// nodeKeepsSettings has a node keep the change of its settings that it is at work with. It is no order ([NodeOps]): the node
// goes on as it does.
const nodeKeepsSettings NodeOp = "keep"

// KeepSettings has node keep the change of its settings that it is at work with, and answers what became of that.
func (f *FleetNodes) KeepSettings(ctx context.Context, node string, keep SettingsKeep) (*settingsfile.Change, error) {
	if node == f.e.id {
		judged, cancel := context.WithTimeout(ctx, nodeJudgeWait)
		defer cancel()
		return f.e.keepSettings(judged, keep, f.e.id)
	}
	req := orderRequest(NodeOrder{Op: nodeKeepsSettings, By: keep.By})
	req.Trusted = keep.Trusted
	reply, err := f.passOn(ctx, node, req)
	switch {
	case err != nil:
		return nil, err
	case reply.Code != "" || reply.Kept == nil:
		return nil, reply.refusal()
	}
	return reply.Kept, nil
}

// keepSettings refuses it of a node whose engine is down: whatever was being tried there is taken back.
func (n *DownNode) keepSettings(context.Context, SettingsKeep, string) (*settingsfile.Change, error) {
	return nil, ErrNothingToKeep
}
