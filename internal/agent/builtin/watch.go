package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/watch"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Watching an outside check for a work item: `watch_work_item`, a wait the
// engine checks (internal/watch, ADR-0162). Registering one is the item's
// assignee's; stopping one is also its project lead's or an administrator's.

// ---- watch_work_item ----------------------------------------------------- //

type watchWorkItem struct {
	itemTarget
	deps WorkDeps
}

var _ tools.SeatCallable = (*watchWorkItem)(nil)

// watches reports whether d serves watch_work_item: the watch side, the item
// read and write a registration makes beside it, and the fleet's time its end
// is converted to.
func watches(d WorkDeps) bool {
	return d.Watches != nil && d.Writer != nil && d.Reader != nil && !d.Fleet.IsZero()
}

func (t *watchWorkItem) Name() string { return worklet.WatchWorkItemTool }

func (t *watchWorkItem) Description() string {
	return "Set your item in progress aside while the engine watches an outside check with no " +
		"turn of yours; it comes back once when the result changes, passes or fails, or at " +
		"`until`. `stop` ends a watch."
}

func (t *watchWorkItem) Parameters() map[string]any {
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"item": map[string]any{
				"type":        "string",
				"description": "Your item in progress. " + itemRef,
			},
			"check": checkSchema(),
			"every": map[string]any{
				"type":    "integer",
				"minimum": 1,
				"description": fmt.Sprintf("Minutes between reads, at least %d.",
					int(watch.MinProbeInterval.Minutes())),
			},
			"until": map[string]any{
				"type": "string",
				"description": fmt.Sprintf("When it comes back regardless, spelled as `due` on %s; at most %d days ahead.",
					UpdateWorkItemTool, int(watch.MaxDuration.Hours()/24)),
			},
			"wake_on": map[string]any{
				"type":        "string",
				"enum":        wakeOnNames(),
				"description": "Default `change`: a result unlike the first.",
			},
			"stop": map[string]any{
				"type": "string",
				"description": "A watch's id (" + GetWorkItemTool + " lists `watches`) to end it; " +
					"only `item` beside it.",
			},
		},
		"required": []any{"item"},
	})
}

// checkSchema is a watch's check: the kinds a watch runs, with their fields.
func checkSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"description": "A `vendor_probe` bound to the company's values, or a `public_url` on " +
			"a company host.",
		"properties": map[string]any{
			"kind": map[string]any{
				"type":        "string",
				"description": words.Or(watchableKinds()) + ".",
			},
			"integration": map[string]any{"type": "string"},
			"probe":       map[string]any{"type": "string"},
			"target": map[string]any{
				"type": "object",
				"description": "vendor_probe: its parameters ({\"repo\": \"acme/web\", " +
					"\"workflow\": \"deploy.yml\"}).",
				"additionalProperties": map[string]any{"type": "string"},
			},
			"field": map[string]any{"type": "string"},
			"url": map[string]any{
				"type":        "object",
				"description": "public_url: a company host and path, or a Play listing.",
				"properties": map[string]any{
					"host":    map[string]any{"type": "string"},
					"path":    map[string]any{"type": "string"},
					"listing": map[string]any{"type": "string"},
				},
			},
			"cond": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"op":    map[string]any{"type": "string", "enum": checkOpNames()},
					"value": map[string]any{"type": "string"},
				},
				"required": []any{"op"},
			},
		},
		"required": []any{"kind"},
	}
}

// watchableKinds are the check kinds a watch runs, read off the watch's own
// cadence table so the schema cannot offer one it refuses.
func watchableKinds() []check.Kind {
	var out []check.Kind
	for _, k := range check.Kinds {
		if _, ok := watch.MinInterval(k); ok {
			out = append(out, k)
		}
	}
	return out
}

func checkOpNames() []any {
	out := make([]any, 0, len(check.Ops))
	for _, op := range check.Ops {
		out = append(out, string(op))
	}
	return out
}

func wakeOnNames() []any {
	out := make([]any, 0, len(worklet.WakeOns))
	for _, w := range worklet.WakeOns {
		out = append(out, string(w))
	}
	return out
}

func (t *watchWorkItem) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *watchWorkItem) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	const tool = worklet.WatchWorkItemTool
	actor, err := t.deps.actor(ctx, turn)
	if err != nil {
		//nolint:nilerr // A tool failure is a RESULT the caller reads.
		return unattributed(tool, err), nil
	}
	if !watches(t.deps) {
		return unconfigured(tool), nil
	}
	actor, denied := t.deps.bindOperation(actor, tool, args)
	if denied != "" {
		return failed(denied), nil
	}
	ref := strings.TrimSpace(argString(args, "item"))
	if ref == "" {
		return failed(tool + " needs an `item`: a key like ENG-42, or an id."), nil
	}
	item, err := t.deps.Reader.Task(ctx, ref, worklet.DetailWants{}, seatRead)
	switch {
	case errors.Is(err, worklet.ErrNoTask):
		return refusedBy(tools.RefusalNotFound, err, fmt.Sprintf("There is no work item %q.",
			clip(ref))), nil
	case err != nil:
		return readFailure(ctx, tool, err), nil
	}
	watcher := t.deps.Watches(actor)
	if id := strings.TrimSpace(argString(args, "stop")); id != "" {
		for _, other := range []string{"check", "every", "until", "wake_on"} {
			if _, held := args[other]; held {
				return failed(fmt.Sprintf("%s was given `stop` and `%s`: a call either "+
					"starts a watch or stops one. Give `stop` with only `item`. Nothing "+
					"was written.", tool, other)), nil
			}
		}
		return t.stop(ctx, actor, watcher, item, id, args)
	}
	return t.register(ctx, actor, watcher, item, args)
}

// register starts a watch: the watch's record, then the item's wait, ended
// again where the wait cannot be written.
func (t *watchWorkItem) register(ctx context.Context, actor Actor, watcher WorkWatcher,
	item worklet.TaskDetail, args map[string]any) (tools.Result, error) {

	const tool = worklet.WatchWorkItemTool
	task := item.Task
	switch {
	case task.Assignee != actor.Handle:
		holder := "nobody"
		if task.Assignee != "" {
			holder = task.Assignee
		}
		return refused(tools.RefusalForbidden, fmt.Sprintf("%s: %s is assigned to %s, not to "+
			"you, and only an item's assignee sets it aside to watch something. Watch for an "+
			"item of your own, or take this one first with %s and `assignee`. Nothing was "+
			"written.", tool, item.Named(), holder, UpdateWorkItemTool)), nil
	case task.Status != worklet.StatusInProgress:
		return failed(fmt.Sprintf("%s: %s is %s, not %s, and a watch holds work you are doing: "+
			"it ends when the item leaves %s. Move it to %s with %s first. Nothing was written.",
			tool, item.Named(), task.Status, worklet.StatusInProgress, worklet.StatusInProgress,
			worklet.StatusInProgress, UpdateWorkItemTool)), nil
	case !watcher.WatchPickup():
		return refusedBy(tools.RefusalUnavailable, waitless(), fmt.Sprintf("%s: work pickup is "+
			"off, so nothing would hand the item back when the watch wakes it. Set the item "+
			"aside until a date with %s and `wait_until` instead, or ask an administrator to "+
			"turn on scheduling.work_pickup. Nothing was written.", tool, UpdateWorkItemTool)), nil
	}

	// ONE READING judges the agent's until and converts it: this node's clock,
	// then the fleet's time pinned after it (watch.Registration.End).
	now := t.deps.now()
	fleet := t.deps.Fleet.Pinned()
	asked, refusal := t.readRegistration(args, now)
	if refusal != "" {
		return failed(refusal), nil
	}
	if refused := t.validate(ctx, actor, watcher, task, &asked, now); refused != nil {
		return *refused, nil
	}

	said := watch.Said(asked.Check)
	until := asked.End(now, fleet)
	start := until.Shown()
	spec, err := json.Marshal(asked.Check)
	if err != nil {
		return failed(fmt.Sprintf("%s: the check could not be kept (%v). Nothing was written.", tool, err)), nil
	}
	id := watchIDFor(actor, tool, task.ID, args)
	var call callOutcome
	registered, err := watcher.RecordWatch(ctx, opIDFor(actor, tool, "watch", task.ID, args),
		worklet.WatchRecord{
			Watch: id, Task: task.ID, Event: worklet.WatchRegistered, Seat: actor.Handle,
			Check: spec, Every: int64(asked.Every / time.Second), Until: &until,
			WakeOn: asked.WakeOn, Said: said,
		})
	switch {
	case err != nil:
		return writeFailure(ctx, actor, tool, err), nil
	case registered.Outcome == statelog.OutcomeUnknown:
		return unknownWrite(actor, tool, fmt.Sprintf("the watch on %s started", item.Named()),
			opIDFor(actor, tool, "watch", task.ID, args), registered.Unvouched,
			unknownNext(registered.Unvouched, sameCall(actor, tool),
				fmt.Sprintf("Read %s with %s: its `watches` say whether this one runs",
					item.Address(), GetWorkItemTool),
				"it starts a second watch on the same check")), nil
	}
	t.deps.settle(ctx, registered.Position)
	call.add(registered.Result)

	// The item waits through its own start and reason, which a watch's record
	// never writes (worklet's watch records).
	reason := waitReasonOf(said)
	patch := worklet.TaskPatch{StartAt: &start, WaitReason: &reason}
	waited, err := t.deps.Writer(actor).UpdateTask(ctx, opIDFor(actor, tool, "wait", task.ID, args),
		task.ID, task.Project, worklet.NoIfMatch, patch, worklet.ChangeFields,
		worklet.Wake{Kind: worklet.ChangeFields, Before: task, After: patched(task, patch)}.Notify(t.deps.Leads))
	// NEVER ENDED OVER A WAIT THAT MAY HAVE LANDED: the item would wait with no watch.
	unanswered := mayHaveLanded(err)
	if err != nil && !unanswered {
		return t.rollback(ctx, actor, item, id, args, writeFailure(ctx, actor, tool, err)), nil
	}
	if unanswered || waited.Outcome == statelog.OutcomeUnknown {
		return unknownWrite(actor, tool, fmt.Sprintf("%s was set aside for the watch, which "+
			"started", item.Named()), opIDFor(actor, tool, "wait", task.ID, args), waited.Unvouched,
			unknownNext(waited.Unvouched, sameCall(actor, tool),
				fmt.Sprintf("Read %s with %s: a `start_at` of %s means it waits",
					item.Address(), GetWorkItemTool, start.Format(time.RFC3339)),
				"it starts a second watch on the same check")), nil
	}
	t.deps.settle(ctx, waited.Position)
	call.add(waited.Result)

	answer := ReceiptOf(map[string]any{
		"id": id, "version": waited.Version,
		"said": fmt.Sprintf("%s every %s until %s; %s waits until then or %s.", capitalize(said),
			cadenceWords(asked.Every), untilWords(start, t.deps.zone()), item.Named(),
			wakeWords(asked.WakeOn)),
	}, item)
	call.stamp(answer)
	return jsonResult(withOperation(answer, actor))
}

// validate holds a registration to the caps, then its check to the company's
// bounds, every fault at once; a kind no watch runs is told alone, since its
// binding is beside the point.
func (t *watchWorkItem) validate(ctx context.Context, actor Actor, watcher WorkWatcher,
	task worklet.Task, asked *watch.Registration, now time.Time) *tools.Result {

	const tool = worklet.WatchWorkItemTool
	bySeat, all, err := watcher.WatchCounts(ctx, actor.Handle)
	if err != nil {
		return refusalOf(readFailure(ctx, tool, err))
	}
	asked.Item, asked.Seat = task.ID, actor.Handle
	faults := asked.Validate(now, watch.Running{Seat: bySeat, Company: all})
	if !errors.Is(faults, watch.ErrNotWatchable) {
		bounds, err := watcher.WatchBounds(ctx)
		if err != nil {
			return refusalOf(readFailure(ctx, tool, err))
		}
		faults = errors.Join(asked.Check.Validate(bounds), faults)
	}
	if faults == nil {
		return nil
	}
	class, next := tools.RefusalInvalid, "Change it and call again."
	if onlyCaps(faults) {
		class, next = tools.RefusalConflict, "Stop a watch you no longer need (`stop` with its "+
			"id), or wait for one to end."
	}
	return refusalOf(refusedBy(class, faults, fmt.Sprintf("%s: %s. %s Nothing was written.", tool,
		faultsOf(faults), next)))
}

// waitReasonOf is the item's wait reason while a watch with said holds it,
// held to the bound a wait reason has.
func waitReasonOf(said string) string {
	reason := capitalize(said)
	for len(reason) > worklet.MaxWaitReason {
		_, size := utf8.DecodeLastRuneInString(reason)
		reason = reason[:len(reason)-size]
	}
	return reason
}

// readRegistration reads a registration's check, cadence, end and wake, or
// the refusal naming the argument to change.
func (t *watchWorkItem) readRegistration(args map[string]any, now time.Time) (watch.Registration, string) {
	const tool = worklet.WatchWorkItemTool
	var r watch.Registration
	raw, held := args["check"]
	if !held || raw == nil {
		return r, tool + " needs a `check`: what to watch, a vendor_probe or a public_url. " +
			"Nothing was written."
	}
	if err := decodeArg(raw, &r.Check); err != nil {
		return r, fmt.Sprintf("%s: `check` does not have the shape its schema describes (%v). It "+
			"takes kind, integration, probe, target, field, url {host, path, listing} and cond "+
			"{op, value}. Nothing was written.", tool, err)
	}
	minutes, ok := argIntValue(args["every"])
	switch {
	case args["every"] == nil:
		return r, fmt.Sprintf("%s needs `every`: how often to read the check, in whole minutes "+
			"(at least %d). Nothing was written.", tool, int(watch.MinProbeInterval.Minutes()))
	case !ok || minutes < 1:
		return r, fmt.Sprintf("%s could not read `every`: it is a whole number of minutes, such "+
			"as %d. Nothing was written.", tool, int(watch.MinProbeInterval.Minutes()))
	}
	r.Every = time.Duration(minutes) * time.Minute
	token := strings.TrimSpace(argString(args, "until"))
	if token == "" {
		return r, fmt.Sprintf("%s needs `until`: when the watch ends and the item comes back "+
			"whatever the check says, at most %d days ahead. Nothing was written.", tool,
			int(watch.MaxDuration.Hours()/24))
	}
	anchor, err := period.Resolve(token, now, t.deps.zone())
	if err != nil {
		return r, fmt.Sprintf("%s could not read `until`: %s Nothing was written.", tool,
			worklet.Sentence(err))
	}
	r.Until = anchor.At
	r.WakeOn = worklet.WakeOnChange
	if raw := strings.TrimSpace(argString(args, "wake_on")); raw != "" {
		r.WakeOn = worklet.WakeOn(raw)
	}
	return r, ""
}

// rollback ends the watch a registration started when the item's wait did
// not land, so no watch runs for an item that is not set aside for it.
func (t *watchWorkItem) rollback(ctx context.Context, actor Actor, item worklet.TaskDetail,
	id string, args map[string]any, failure tools.Result) tools.Result {

	const tool = worklet.WatchWorkItemTool
	ctx = context.WithoutCancel(ctx)
	ended, err := t.deps.Watches(actor).RecordWatch(ctx,
		opIDFor(actor, tool, "unwatch", item.Task.ID, args), worklet.WatchRecord{
			Watch: id, Task: item.Task.ID, Event: worklet.WatchEnded, End: worklet.WatchStopped,
			By: actor.Handle,
		})
	if err == nil && ended.Outcome != statelog.OutcomeUnknown {
		t.deps.settle(ctx, ended.Position)
		failure.Output += " The watch it had started was ended again, so nothing runs for it."
		return failure
	}
	log.WarnContext(ctx, "watch_rollback_failed", "watch", id, "item", item.Task.ID,
		"error", fmt.Sprint(err))
	failure.Output += fmt.Sprintf(" The watch it had started (%s) could not be ended again: stop "+
		"it with %s, `item` %s and `stop` %s.", id, tool, item.Address(), id)
	return failure
}

// stop ends a running watch, and takes off the item's wait where that wait is
// still this watch's own and no other watch runs for the item.
func (t *watchWorkItem) stop(ctx context.Context, actor Actor, watcher WorkWatcher,
	item worklet.TaskDetail, id string, args map[string]any) (tools.Result, error) {

	const tool = worklet.WatchWorkItemTool
	w, found, err := watcher.Watch(ctx, id)
	switch {
	case err != nil:
		return readFailure(ctx, tool, err), nil
	case !found || w.Task != item.Task.ID:
		return refused(tools.RefusalNotFound, fmt.Sprintf("%s has no watch "+
			"%q. Read the item with %s: its `watches` list each one with its id.", item.Named(),
			clip(id), GetWorkItemTool)), nil
	}
	if actor.Handle != item.Task.Assignee {
		if denied := t.deps.mayWrite(ctx, authz.ActionWorkWatchStop, authz.Object{
			Kind: authz.KindProject, Container: item.Task.Project,
		}); denied != nil {
			return *denied, nil
		}
	}
	if !w.Active() {
		if w.End == worklet.WatchStopped {
			// Already stopped: the same stop made again, or somebody's before it.
			answer := ReceiptOf(map[string]any{"id": w.ID,
				"said": fmt.Sprintf("Stopped %s.", w.Said)}, item)
			callOutcome{}.stamp(answer)
			return jsonResult(withOperation(answer, actor))
		}
		return failed(fmt.Sprintf("%s: watch %s on %s already ended (%s), so there is nothing to "+
			"stop.", tool, w.ID, item.Named(), w.End)), nil
	}
	var call callOutcome
	ended, err := watcher.RecordWatch(ctx, opIDFor(actor, tool, "stop", w.ID, args),
		worklet.WatchRecord{Watch: w.ID, Task: w.Task, Event: worklet.WatchEnded,
			End: worklet.WatchStopped, By: actor.Handle})
	switch {
	case err != nil:
		return writeFailure(ctx, actor, tool, err), nil
	case ended.Outcome == statelog.OutcomeUnknown:
		return unknownWrite(actor, tool, fmt.Sprintf("watch %s on %s stopped", w.ID, item.Named()),
			opIDFor(actor, tool, "stop", w.ID, args), ended.Unvouched,
			unknownNext(ended.Unvouched, sameCall(actor, tool),
				fmt.Sprintf("Read %s with %s: its `watches` say whether this one still runs",
					item.Address(), GetWorkItemTool),
				"it is answered as already stopped")), nil
	}
	t.deps.settle(ctx, ended.Position)
	call.add(ended.Result)

	said := fmt.Sprintf("Stopped %s; %s no longer waits on it.", w.Said, item.Named())
	if waits, other := t.heldBy(item, w); waits && !other {
		patch := worklet.TaskPatch{ClearStart: true}
		released, err := t.deps.Writer(actor).UpdateTask(ctx,
			opIDFor(actor, tool, "release", item.Task.ID, args), item.Task.ID, item.Task.Project,
			worklet.NoIfMatch, patch, worklet.ChangeFields, worklet.Wake{Kind: worklet.ChangeFields,
				Before: item.Task, After: patched(item.Task, patch)}.Notify(t.deps.Leads))
		if err == nil && released.Outcome == statelog.OutcomeUnknown {
			err = fmt.Errorf("%w: taking the wait off %s", ErrOutcomeUnknown, item.Task.ID)
		}
		if err != nil {
			return partlyWritten(writeFailure(ctx, actor, tool, err), fmt.Sprintf("watch %s "+
				"stopped", w.ID), fmt.Sprintf("taking %s's wait off, which still holds it "+
				"until %s", item.Named(), untilWords(*item.Task.StartAt, t.deps.zone())), call), nil
		}
		t.deps.settle(ctx, released.Position)
		call.add(released.Result)
	} else if waits {
		said = fmt.Sprintf("Stopped %s; %s still waits until %s for another watch.", w.Said,
			item.Named(), untilWords(*item.Task.StartAt, t.deps.zone()))
	}
	answer := ReceiptOf(map[string]any{"id": w.ID, "said": said}, item)
	call.stamp(answer)
	return jsonResult(withOperation(answer, actor))
}

// heldBy reports whether item still waits on w (its wait is the one w set,
// not yet passed) and whether another watch still runs for it.
func (t *watchWorkItem) heldBy(item worklet.TaskDetail, w worklet.Watch) (waits, other bool) {
	start := item.Task.StartAt
	waits = start != nil && start.After(worklet.TrackerNow(t.deps.Fleet)) &&
		item.Task.WaitReason == waitReasonOf(w.Said)
	other = slices.ContainsFunc(item.Watches, func(o worklet.Watch) bool {
		return o.Active() && o.ID != w.ID
	})
	return waits, other
}

// watchIDFor is a new watch's id, derived from the call's operation as a
// created task's is, so the same call made again names the same watch.
func watchIDFor(actor Actor, tool, task string, args map[string]any) string {
	opID := opIDFor(actor.asBegun(), tool, "watch", task, args)
	return uuid.NewSHA1(watchNamespace, []byte(opID)).String()
}

// watchNamespace is the uuid namespace a watch's id derives under. Fixed: it
// is durable in every watch row.
var watchNamespace = uuid.MustParse("5b0f6a3e-2d41-4c8e-9a17-3e6d2c8b4f90")

// faultsOf is a refusal's faults as one clause, each without the sentinel it
// wraps.
func faultsOf(err error) string {
	sentinels := []error{check.ErrInvalid, check.ErrNotBound, watch.ErrNotWatchable, watch.ErrCap,
		watch.ErrInvalid}
	var out []string
	for _, fault := range faultList(err) {
		said := fault.Error()
		for _, s := range sentinels {
			said = strings.TrimPrefix(said, s.Error()+": ")
		}
		out = append(out, said)
	}
	return strings.Join(out, "; ")
}

// faultList is every fault a joined error holds, joins within it opened.
func faultList(err error) []error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var out []error
	for _, fault := range joined.Unwrap() {
		out = append(out, faultList(fault)...)
	}
	return out
}

// onlyCaps reports whether every fault of a registration is a cap, which
// frees once a watch ends, rather than something to change.
func onlyCaps(err error) bool {
	for _, fault := range faultList(err) {
		if !errors.Is(fault, watch.ErrCap) {
			return false
		}
	}
	return true
}

// cadenceWords is a watch's cadence as a sentence says it: "5 minutes".
func cadenceWords(every time.Duration) string {
	if every%time.Hour == 0 {
		return words.Count(int(every/time.Hour), "hour", "hours")
	}
	return words.Count(int(every/time.Minute), "minute", "minutes")
}

// untilWords is an instant as a sentence names it, in the company's zone.
func untilWords(at time.Time, loc *time.Location) string {
	return at.In(loc).Format("2 Jan 2006, 15:04 MST")
}

// wakeWords is what hands the item back, as a sentence ends.
func wakeWords(on worklet.WakeOn) string {
	switch on {
	case worklet.WakeOnPass:
		return "until the check passes"
	case worklet.WakeOnFail:
		return "until the check fails"
	}
	return "until the result changes"
}
