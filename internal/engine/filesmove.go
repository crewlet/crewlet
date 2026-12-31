package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/move"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/words"
)

// THE COMPANY'S FILES GO WHERE THE WHOLE FLEET IS TOLD TO KEEP THEM ([config.FleetSettings.Files]), moved by one node at a time while the
// company works. internal/objstore/move holds the steps, each of them one write of the fleet's record of where they are. Here is what a
// step goes by: which store somebody wants, which nodes run and what each says of itself ([Engine.filesStatus]), and which files there are.
//
// NOTHING THAT A STEP NEEDS IS KEPT ONLY HERE, so a holder that dies in the middle is followed by one that goes on from the record.
// Whoever asks how far the files are reads what the holder last wrote of it ([coord.FilesMove]).

// filesMoveDutyName is the fleet singleton that moves them, on the `worker:{duty}` lease ([Engine.workerDuty]): a node with the company's
// data, which knows what files there are. Two at once do no harm ([move.Mover]).
const filesMoveDutyName = "files-move"

const (
	// filesMoveLook is how often each such node looks while nothing is on its way. A change of the settings ends the wait.
	filesMoveLook = 30 * time.Second

	// filesMoveStep is how often the holder looks while the files come nearer, and filesMoveQuiet how long they may not have before it looks
	// as often as ever: most steps wait for what each node says of itself, which it writes as soon as that changes.
	filesMoveStep  = time.Second
	filesMoveQuiet = time.Minute

	// filesMovePass is how often it looks while files are being copied, and so how old a count of them is that somebody reads. The end of
	// that ends the wait.
	filesMovePass = 10 * time.Second

	// filesMoveAsk bounds each question that a look asks, and each of its writes. The look itself has no end, since the copying lives on
	// its context.
	filesMoveAsk = 10 * time.Second

	// filesMoveDutyTTL is three looks, the ratio every singleton here uses.
	filesMoveDutyTTL = 3 * filesMoveLook
)

// filesMoveRecords is the fleet's store, as this duty needs it.
type filesMoveRecords interface {
	coord.FleetSettingsRecords
	coord.ObjectStores
}

// filesMoveDuty is this node's part in it: the duty while it holds it.
type filesMoveDuty struct {
	claim   schedule.DutyFunc // nil on a node with no fleet, which always holds it
	held    bool              // by the last answer
	claimed time.Time         // when it last asked, by this machine's clock

	// declines is why this node leaves the duty to another now ([Engine.declinesFiles]), nil where nothing is ever in the way, and giveBack
	// gives up the claim it may hold then ([Engine.workerGiveBack]).
	declines func(context.Context) declineReason
	declined dutyDecline
	giveBack func(context.Context) (bool, error)

	records filesMoveRecords
	rows    filesRows
	mover   *move.Mover
	brought time.Time // when the last look at what they left behind ended that this node spoke of
	failing string    // what it last said to fail of the broker's own bucket ([move.Progress.OwnFails]), "" for nothing
	node    string
	now     func() time.Time // the fleet's time

	raises *fleetSettingsRaises
	loop   *wakeful
}

// filesMoveOver is this node's part in it, over refs, all that names the company's files, of which copies are those that go by
// this node's copy of a log.
func (e *Engine) filesMoveOver(refs collect.References, copies []string) (*filesMoveDuty, error) {
	f := &filesMoveDuty{claim: e.workerDuty(filesMoveDutyName, filesMoveDutyTTL), giveBack: e.workerGiveBack(filesMoveDutyName),
		declines: func(ctx context.Context) declineReason { return e.declinesFiles(ctx, copies) },
		records:  e.backends.Fleet, rows: filesRows{refs, e.unseen}, node: e.id,
		now: func() time.Time { return coord.CutAt(e.FleetTime()) }, raises: &e.fleetSettingsRaised, loop: newWakeful()}
	var err error
	if f.mover, err = move.NewMover(e.filesMovedBy(f)); err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	return f, nil
}

// filesMovedBy is how f moves them: what it reads and writes, and whom it asks.
func (e *Engine) filesMovedBy(f *filesMoveDuty) move.Config {
	cfg := move.Config{Records: askedStores{e.backends.Fleet}, Rows: f.rows,
		Name: objectStoreNamed, Kept: e.backends.Objects.Kept, Nodes: e.filesNodes, Now: f.now, Changed: f.loop.wake,
		Hinders: func(ctx context.Context, wish coord.ObjectBackend, anew bool) (string, error) {
			return e.filesHindered(ctx, f.rows, wish, anew)
		},
		// NO SEALED BOX GOES INTO THE BROKER'S BUCKET, where none is restored from ([boxArchives.Sealing]).
		Spares: func(in coord.ObjectBackend) bool {
			name, unread := objectStoreNamed(in)
			return unread == nil && name == objectsOnBroker
		}}
	if own := e.brokersOwn(); own != nil {
		// AN UPLOAD THERE HAS ENDED BY WHEN THE COLLECTOR TAKES IT FOR NOBODY'S: no row names an object for the first time any more by then.
		cfg.Own, cfg.Stays, cfg.Ends, cfg.Clock = own, filesStayBehind, collect.PendingGrace, e.FleetTime
	}
	return cfg
}

// declinesFiles is why this node leaves the company's files to another now, the zero value where it doesn't: its copy of the rows that say which
// files there are is out of service, or it can't use a store that the files are or may still be in, while a node that may hold the duty can.
//
// WHERE NO OTHER CAN, OR NOBODY CAN TELL, IT STAYS HERE: somebody has to say what the files wait for, and to see that it is over.
func (e *Engine) declinesFiles(ctx context.Context, copies []string) declineReason {
	if out := copyDeclineReason(ctx, filesMoveDecline, e.copyOutOfService, copies); out.key != "" {
		return out
	}
	record := e.backends.Objects.Record()
	store := outOfReach(e.backends.Objects.State(), record)
	if store == "" {
		return declineReason{}
	}
	all, err := e.filesUsers(ctx, record)
	if err != nil {
		return declineReason{}
	}
	var can []words.Said
	for _, n := range all {
		if n.Name != e.id && n.mayMove && n.Says != nil && n.Says.Version == record.Version && outOfReach(*n.Says, record) == "" {
			can = append(can, words.Said(n.Name))
		}
	}
	if len(can) == 0 {
		return declineReason{}
	}
	return declineReason{key: "unopened:" + store, attrs: []any{"reason", "unopened", "store", store}, level: slog.LevelInfo, resumed: slog.LevelInfo,
		detail: fmt.Sprintf("this node can't use %s, which the company's files are or may still be in, and %s can, so it does not hold %s",
			store, words.AndMore(can, namesSaid), filesMoveDecline.duty),
		resumedDetail: fmt.Sprintf("this node can use every store that the company's files are in, or no other one can any more, so it claims %s again",
			filesMoveDecline.duty)}
}

// outOfReach is the first store that the company's files are or may still be in by record and that the node which says that can't use, "" for none.
func outOfReach(says objwhereabouts.State, record coord.ObjectBackends) string {
	for _, u := range says.Unopened {
		if u.At <= len(record.Also) { // NOT THE ONE THAT IS ONLY TO COME, which a move waits for whoever holds it.
			return u.Name
		}
	}
	return ""
}

// start has it look from now on, until [filesMoveDuty.stop]: beside the collector ([Engine.stopObjectCollector]), since a pass
// pins the estate as that one's do.
func (f *filesMoveDuty) start(ctx context.Context) {
	said := ""
	startWakeful(ctx, f.loop, "files_move", f.records.WatchFleetSettings, func(u coord.FleetSettingsUpdate) bool { return u.Current },
		func(ctx context.Context) time.Duration {
			next, err := f.look(ctx)
			if ctx.Err() == nil {
				said = sayFailing(ctx, said, err, "files_move_not_looked_at", "files_move_looked_at_again",
					"the company's files stay as they are until a node can look")
			}
			return next
		}, nil)
}

// stop ends it, and what it copies. Nil-safe.
func (f *filesMoveDuty) stop() {
	if f != nil {
		f.loop.stop()
		f.mover.End()
	}
}

// look takes one look, and answers when the next is due.
func (f *filesMoveDuty) look(ctx context.Context) (time.Duration, error) {
	held, err := f.holds(ctx)
	switch {
	case err != nil:
		return filesMoveLook, err // WHOSE IT IS ISN'T KNOWN, so what is being copied goes on.
	case !held:
		f.mover.End()
		f.raises.files(nil)
		return filesMoveLook, nil
	}
	set, _, err := askBriefly(ctx, f.records.FleetSettings)
	if err != nil {
		return filesMoveLook, fmt.Errorf("read where the company's files are to be: %w", err)
	}
	was, _, err := askBriefly(ctx, f.records.FilesMove)
	if err != nil {
		return filesMoveLook, fmt.Errorf("read how far the company's files have come: %w", err)
	}
	var at move.Progress
	wish, unread := filesWished(set)
	// A LOOK THAT FAILS SAYS NOTHING OF FILES THAT WERE ALL WHERE THEY ARE TO BE, or that nobody ever wanted elsewhere: the log has it.
	there := was.Done && was.Of == set.Version || unread == nil && wish == nil && (was.Done || was.Version == 0)
	if unread == nil {
		at, unread = f.mover.Look(ctx, wish)
	}
	if unread != nil {
		if there || ctx.Err() != nil {
			return filesMoveLook, unread
		}
		at.Step, at.Emptying = move.Step{Waits: "what comes next can't be told: " + unread.Error()}, was.Emptying
		at.Record.Version = cmp.Or(at.Record.Version, was.Record)
	}
	is := f.stands(set.Version, was, at)
	if unread == nil {
		f.say(ctx, was, is, at) // Or else whoever has it look logs why it can't tell.
	}
	if err = f.keep(ctx, was, is); err != nil {
		return filesMoveLook, errors.Join(unread, err)
	}
	f.raises.files(&filesRaised{is: is, wish: *cmp.Or(wish, &at.Record.In), looks: at.Own.GoesBy})
	if unread != nil {
		return filesMoveLook, unread
	}
	return f.next(is, at), nil
}

// holds reports whether the duty is this node's, by a claim of now or of the last [filesMoveLook].
func (f *filesMoveDuty) holds(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	switch {
	case f.declines != nil && f.declined.record(ctx, filesMoveDecline, f.declines(ctx)):
		f.declined.giveBack(ctx, filesMoveDecline, f.giveBack)
		f.held = false
		return false, nil
	case f.claim == nil || f.held && time.Since(f.claimed) < filesMoveLook:
		return true, nil
	}
	f.claimed = time.Now()
	held, err := f.claim(ctx)
	f.held = held && err == nil
	return held, err
}

// filesWished is the store that set has the whole fleet keep the company's files in ([filesToldBy]).
func filesWished(set coord.FleetSettings) (*coord.ObjectBackend, error) {
	given, err := config.ReadFleetSettings(set.Settings)
	if err != nil {
		return nil, err
	}
	return filesToldBy(given)
}

// filesToldBy is the store that given has the whole fleet keep the company's files in, as the record of where they are has it, nil
// where nobody says: they come together where new ones go.
func filesToldBy(given config.FleetSettings) (*coord.ObjectBackend, error) {
	o, told, err := given.Files()
	if err != nil || !told {
		return nil, err
	}
	settings, err := o.Told()
	if err != nil {
		return nil, err
	}
	return &coord.ObjectBackend{Settings: settings, Told: true}, nil
}

// stands is how far the files are by at, of a fleet whose settings are at version of, was being what the record says of it.
//
// THEY STAY WHERE THEY WERE TO BE while a node has yet to hear what else the record of where they are says by now, as it does with each step of
// what they left behind: nobody is told that they wait for that, and then that they are there once more.
func (f *filesMoveDuty) stands(of uint64, was coord.FilesMove, at move.Progress) coord.FilesMove {
	if at.Unheard && was.Done && was.Of == of {
		at.Step = move.Step{}
	}
	is := coord.FilesMove{Of: of, Record: at.Record.Version, Done: at.Step == move.Step{}, GoesBy: at.GoesBy,
		Waits: filesWait(at), Pass: was.Pass, Emptying: at.Emptying, Node: f.node, At: f.now(), Extra: was.Extra, Version: was.Version}
	if is.Emptying != nil {
		is.Emptying.Waits = coord.FitText(is.Emptying.Waits, coord.MaxFilesMoveWaitsBytes)
	}
	if at.Report != nil {
		is.Pass = &coord.FilesPass{Record: at.Record.Version, Held: filesAmount(at.Report.Held), Copied: filesAmount(at.Report.Copied),
			Damaged: filesFound(at.Report.Damaged), Failed: filesFound(at.Report.Failed), Lost: filesFound(at.Report.Lost), Ended: at.Ended}
	}
	if is.Done {
		return is
	}
	is.Since = was.Since
	if was.Since.IsZero() || was.Of != is.Of || was.Record != is.Record || nearer(was.Pass, is.Pass, is.Waits) {
		is.Since = is.At
	}
	return is
}

func filesAmount(a objstore.Amount) coord.FilesAmount {
	return coord.FilesAmount{Files: a.Objects, Bytes: a.Bytes}
}

// filesFound is o with the first of them by the files that people know them by, where one is known.
func filesFound(o move.Objects) coord.FilesFound {
	out := coord.FilesFound{Count: o.Count}
	for _, one := range o.First[:min(len(o.First), coord.MaxFilesNamed)] {
		out.First = append(out.First, coord.FitText(cmp.Or(one.NamedBy, one.Name), coord.MaxFilesNamedBytes))
	}
	return out
}

// nearer reports whether is has brought the files any nearer than was, the last word of a pass, which may be the same one.
//
// WHAT IT ONLY FOUND THERE COUNTS WHILE NOTHING IS WAITED FOR: one that is run again for a file that no store gives back finds all the
// others there each time, and nobody would ever be called for that one.
func nearer(was, is *coord.FilesPass, waits string) bool {
	if is == nil {
		return false
	}
	before := coord.FilesPass{}
	// ONE THAT FOUND LESS IS ANOTHER: a pass begins anew with each holder of the duty.
	if was != nil && was.Record == is.Record && (was.Ended.IsZero() || was.Ended.Equal(is.Ended)) &&
		is.Held.Files >= was.Held.Files && is.Copied.Files >= was.Copied.Files {
		before = *was
	}
	return is.Copied.Files > before.Copied.Files || waits == "" && is.Held.Files > before.Held.Files
}

// say logs what changed between two looks: each step, what the files wait for, what had been lost before, and that they are all there.
func (f *filesMoveDuty) say(ctx context.Context, was, is coord.FilesMove, at move.Progress) {
	if to := at.Write; to != nil {
		log.InfoContext(ctx, "files_move_step", "in", storesNamed(to.In), "also", storesNamed(to.Also...), "closed", to.Closed,
			"next", storesNamed(nextStore(*to)...))
	}
	if is.Waits != "" && is.Waits != was.Waits {
		log.InfoContext(ctx, "files_move_waits", "waits", is.Waits) // A node that can't open a store warns of it itself.
	}
	if p := is.Pass; p != nil && p.Lost.Count > 0 && (was.Pass == nil || was.Pass.Record != p.Record || was.Pass.Lost.Count != p.Lost.Count) {
		log.WarnContext(ctx, "files_lost", "files", p.Lost.Count, "first", strings.Join(p.Lost.First, ", "),
			"detail", "the company's records name them and no object store had them any more before they were moved: restore them from a backup")
	}
	if is.Done && !was.Done && was.Version > 0 {
		log.InfoContext(ctx, "files_move_done", "in", storesNamed(at.Record.In))
	}
	f.sayEmptying(ctx, was.Emptying, is.Emptying, at)
}

// sayEmptying logs that of what they left behind on the broker: until when it stays, what keeps it there for longer, what was missing where the
// files are and brought along from there after all, and that it is gone.
func (f *filesMoveDuty) sayEmptying(ctx context.Context, was, is *coord.FilesEmptying, at move.Progress) {
	if is != nil && was == nil {
		log.InfoContext(ctx, "files_left_behind", "bytes", is.Bytes, "until", is.From.Shown(),
			"detail", "the company's files are elsewhere by now: what they left in the broker's own bucket is deleted then")
	}
	if is != nil && is.Waits != "" && (was == nil || is.Waits != was.Waits) {
		log.InfoContext(ctx, "files_left_behind_stay", "bytes", is.Bytes, "waits", is.Waits)
	}
	if l := at.Looked; l != nil && !l.Ended.Equal(f.brought) {
		if f.brought = l.Ended; l.Report.Copied.Objects > 0 {
			log.WarnContext(ctx, "files_brought_along_late", "files", l.Report.Copied.Objects, "bytes", l.Report.Copied.Bytes, "in", storesNamed(at.Record.In),
				"detail", "the company's records name them, and that store hadn't them any more, or not yet: they were copied from the broker's own bucket")
		}
	}
	switch did := at.Own; {
	case did.Through > 0:
		log.InfoContext(ctx, "files_left_behind_deleted", "through", did.Through)
	case did.Rest:
		log.InfoContext(ctx, "files_bucket_at_rest", "detail", "the broker's own bucket holds nothing any more, and is told to keep no room for files until they are to go there again")
	case did.Wake:
		log.InfoContext(ctx, "files_bucket_has_room", "detail", "the company's files go into the broker's own bucket again")
	}
	// WHETHER ANYTHING WAITS FOR IT OR NOT: one that can't be made to rest once it is empty is in nobody's way, and said nowhere else.
	f.failing = sayFailing(ctx, f.failing, at.OwnFails, "files_bucket_failing", "files_bucket_passing",
		"the broker's own bucket stays as it is until a look can change it")
}

func nextStore(b coord.ObjectBackends) []coord.ObjectBackend {
	if b.Next == nil {
		return nil
	}
	return []coord.ObjectBackend{*b.Next}
}

// storesNamed is which stores those are, for a log line.
func storesNamed(stores ...coord.ObjectBackend) string {
	var out []string
	for _, store := range stores {
		out = append(out, storeNamed(store))
	}
	return strings.Join(out, ", ")
}

// storeNamed is [objectStoreNamed] for somebody who reads it.
func storeNamed(store coord.ObjectBackend) string {
	name, err := objectStoreNamed(store)
	if err != nil {
		return "one that this build can't read"
	}
	return name
}

// keep has the record say is, where that says anything else than was.
func (f *filesMoveDuty) keep(ctx context.Context, was, is coord.FilesMove) error {
	same, err := samefar(was, is)
	if same || err != nil {
		return err
	}
	_, _, err = askBriefly(ctx, func(ctx context.Context) (coord.FilesMove, bool, error) { return f.records.SetFilesMove(ctx, is) })
	if err != nil {
		return fmt.Errorf("keep how far the company's files have come: %w", err)
	}
	return nil // ONE THAT ANOTHER NODE WROTE MEANWHILE is no failure: the next look goes by it.
}

// samefar reports whether two words of how far the files are differ in nothing but who wrote them, and when.
func samefar(a, b coord.FilesMove) (bool, error) {
	a.Node, a.At, b.Node, b.At = "", time.Time{}, "", time.Time{}
	was, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	is, err := json.Marshal(b)
	return string(was) == string(is), err
}

// next is when the next look is due.
func (f *filesMoveDuty) next(is coord.FilesMove, at move.Progress) time.Duration {
	switch did := at.Own; {
	case did.Write != nil, did.Through > 0, did.Rest, did.Wake:
		return filesMoveStep // And no longer, so that what follows it does soon.
	case is.Done:
		return filesMoveLook
	case at.Report != nil && at.Ended.IsZero():
		return filesMovePass
	case is.At.Sub(is.Since) < filesMoveQuiet:
		return filesMoveStep
	}
	return filesMoveLook
}

// askBriefly is what ask answers within [filesMoveAsk].
func askBriefly[T any](ctx context.Context, ask func(context.Context) (T, bool, error)) (T, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	return ask(ctx)
}

// askedStores is the fleet's record of where the files are, each question and write of it bounded ([askBriefly]).
type askedStores struct{ coord.ObjectStores }

func (s askedStores) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	return askBriefly(ctx, s.ObjectStores.ObjectBackends)
}

func (s askedStores) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	return askBriefly(ctx, func(ctx context.Context) (coord.ObjectBackends, bool, error) {
		return s.ObjectStores.SetObjectBackends(ctx, b)
	})
}

// filesRows is what names the company's files, as a move of them asks it.
type filesRows struct {
	collect.References
	unseen func(context.Context) (string, error) // [Engine.unseen]
}

// Named is [collect.References.Named], and with current all that may name a file was read only where this node knows of every log.
func (r filesRows) Named(ctx context.Context, among []objstore.Key, current bool) (map[objstore.Key]objstore.Reference, bool, error) {
	unread := ""
	if current {
		var err error
		if unread, err = r.unseen(ctx); err != nil {
			return nil, false, err
		}
	}
	named, whole, err := r.References.Named(ctx, among, current)
	return named, whole && unread == "", err
}

// Lacking is [collect.References.Lacking], and what this node can't read of what may name a file.
func (r filesRows) Lacking(ctx context.Context, in objstore.Backend, found func(ref objstore.Reference, open bool) error) (unread string, err error) {
	if unread, err = r.unseen(ctx); err != nil {
		return "", err
	}
	whole, err := r.References.Lacking(ctx, in, found)
	if err == nil && !whole {
		unread = cmp.Or(unread, "this node can't read every row that names a file")
	}
	return unread, err
}

// filesUser is a node whose engine runs, so that the company's files go through it.
type filesUser struct {
	move.Node

	// mayMove is whether it may hold the duty: it has the company's data, and runs its duties.
	mayMove bool
}

// filesUsers is every such node, taking work or not ([Engine.whereAll]), with what it last said of where the files are ([coord.FilesStatus]), in its
// status or in its entry among the nodes away: the stores named as record has them, and nothing for one that says nothing. THIS NODE ISN'T READ BUT
// ASKED: what the fleet has of it is older, and there is none before its presence is there.
func (e *Engine) filesUsers(ctx context.Context, record coord.ObjectBackends) ([]filesUser, error) {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	all, err := e.whereAll(ctx)
	if err != nil {
		return nil, err
	}
	records, err := e.backends.Fleet.NodeStatusRecords(ctx, coord.NodeStatusRead{Files: true})
	if err != nil {
		return nil, fmt.Errorf("read what the nodes say of where the company's files are: %w", err)
	}
	var held []coord.Lease
	for _, at := range all.nodes {
		if at.held != nil {
			held = append(held, *at.held)
		}
	}
	status := coord.LiveNodeStatuses(records, held)
	user := func(node string, says *coord.FilesStatus, does placement.NodeProfile, known bool) filesUser {
		return filesUser{Node: move.Node{Name: node, Says: e.filesSaidBy(says, record)}, mayMove: known && does.HoldsData() && does.RunsWorkers()}
	}
	out := []filesUser{user(e.id, e.filesStatus(), e.profile, true)}
	for node, at := range all.nodes {
		if _, runs := at.engine(); !runs || node == e.id {
			continue
		}
		says := status[node].Files
		if entry := at.entry(); entry != nil {
			says = entry.Files
		}
		does, known := at.profile(node)
		out = append(out, user(node, says, does, known))
	}
	slices.SortFunc(out, func(a, b filesUser) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// filesNodes is [Engine.filesUsers] for [move.Mover], which waits for each of them.
func (e *Engine) filesNodes(ctx context.Context, record coord.ObjectBackends) (out []move.Node, err error) {
	all, err := e.filesUsers(ctx, record)
	for _, n := range all {
		out = append(out, n.Node)
	}
	return out, err
}

// filesSaidBy is what a node says of the stores that record names, nil for one that says nothing.
func (e *Engine) filesSaidBy(is *coord.FilesStatus, record coord.ObjectBackends) *objwhereabouts.State {
	if is == nil {
		return nil
	}
	out := &objwhereabouts.State{Version: is.Version, Puts: is.Puts}
	if is.Version != record.Version {
		return out // THE REST IS OF OTHER STORES, and nobody asks one that goes by another record.
	}
	if left := is.Signed.Until(e.FleetTime()); left > 0 {
		out.Signed = coord.CutAt(e.FleetTime()).Add(left)
	}
	named := record.Named()
	for _, u := range is.Unopened {
		if u.At < 0 || u.At >= len(named) {
			continue
		}
		name, err := objectStoreNamed(named[u.At])
		if err != nil {
			name = string(named[u.At].Settings) // As the mover calls it then.
		}
		out.Unopened = append(out.Unopened, objwhereabouts.Unopened{At: u.At, Name: name, Why: errors.New(u.Why)})
	}
	return out
}
