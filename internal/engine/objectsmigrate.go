package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/migrate"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// MOVING THE FLEET'S FILES TO AN S3 BUCKET: `crewlet objects migrate --to s3`.
// A COPY PASS, on a live fleet as often as wanted, copies (verified) every named
// object the target lacks, resuming a stopped pass ([migrate.Run]); it moves nothing.
//
// The FINAL pass moves the fleet, safe only where no object can be named that it
// did not copy ([Engine.fenced]): in maintenance mode, where no data node publishes a
// record, with no admission to publish held ([coord.AdmissionRecords]) and this
// node's estate current and complete. It copies the rest, closes the store it leaves
// ([Engine.closeStore]), copies the harness memory filed to wait meanwhile, and moves
// the fleet's recorded backend by a compare-and-set ([coord.ObjectStores]); a node
// still naming the old store then refuses to start.

// ErrMigrationRefused is a migration this node will not run as asked. It
// wraps a sentence saying why and what to change.
var ErrMigrationRefused = errors.New("engine: the object store migration was refused")

// ObjectMigration is one `crewlet objects migrate --to s3` request.
type ObjectMigration struct {
	// Target is an absolute path ON THIS NODE'S HOST to a Tier A file, a
	// regular file of at most 1 MiB, whose store.objects block names the
	// bucket the files move to: the file every node runs with once the move
	// is made. Its ${VAR} references resolve from this node's environment,
	// so a credential never crosses the API.
	Target string

	// Final runs the final pass, which moves the fleet's record: see the
	// file comment for what it requires.
	Final bool
}

// ObjectMigrationReport is what a migration did.
type ObjectMigrationReport struct {
	// From and To are the fleet's object store before and after, as the
	// fleet records each.
	From string `json:"from"`
	To   string `json:"to"`

	// Final is whether this was the final pass, Sealed whether it sealed
	// the broker's bucket, and Moved whether the fleet's record now names
	// To.
	Final  bool `json:"final"`
	Sealed bool `json:"sealed"`
	Moved  bool `json:"moved"`

	// DirectUpload is what the target's boot probe found: whether the
	// fleet will offer direct uploads once it runs on the bucket.
	DirectUpload string `json:"direct_upload"`

	// Pass is what the copy found and did.
	Pass migrate.Report `json:"pass"`

	// Next is what the operator does now.
	Next string `json:"next"`
}

// sealer is a backend that can be made read-only for good: the broker's own
// bucket ([natsobj.Backend.Seal]). A provider's bucket cannot, and needs no
// seal: the maintenance window is its fence.
type sealer interface {
	Seal(ctx context.Context) error
}

// MigrateObjects runs one migration pass: see the file comment.
func (e *Engine) MigrateObjects(ctx context.Context, req ObjectMigration) (ObjectMigrationReport, error) {
	if e.objects == nil || e.backends == nil {
		return ObjectMigrationReport{}, migrationRefused("this node runs no object store")
	}
	if !filepath.IsAbs(req.Target) {
		return ObjectMigrationReport{}, migrationRefused("the target %q is not an absolute path; it "+
			"names a Tier A file on this node's host, not the caller's", req.Target)
	}
	target, err := e.migrationTarget(req.Target)
	if err != nil {
		return ObjectMigrationReport{}, err
	}
	objects := target.Store.Objects
	if objects.BackendOrDefault() != config.ObjectBackendS3 {
		return ObjectMigrationReport{}, migrationRefused("the target file's store.objects names the %q "+
			"backend; the files move to an S3-compatible bucket (backend: s3)",
			objects.BackendOrDefault())
	}
	report := ObjectMigrationReport{From: e.backends.objectsIn(), To: objects.Identity(), Final: req.Final}
	if report.From == report.To {
		return report, migrationRefused("the fleet's files are already in %s", report.To)
	}
	refs, err := e.migrationReferences()
	if err != nil {
		return report, err
	}
	return e.migrateTo(ctx, req.Final, objects, refs, report)
}

// migrateTo is [Engine.MigrateObjects] once the target is loaded and the
// estate's references are in hand.
func (e *Engine) migrateTo(ctx context.Context, final bool, objects config.StoreObjects,
	refs collect.References, report ObjectMigrationReport) (ObjectMigrationReport, error) {

	if err := e.objectsFit(objects); err != nil {
		return report, err
	}
	if final {
		if err := e.fenced(ctx); err != nil {
			return report, err
		}
	}
	bucket, err := s3obj.Open(ctx, bucketConfig(objects.S3))
	if err != nil {
		return report, migrationRefused("the target bucket did not pass its probe: %v", err)
	}
	report.DirectUpload = "available"
	if ok, why := bucket.DirectUpload(); !ok {
		report.DirectUpload = "unavailable (" + why + ")"
	}
	log.InfoContext(ctx, "objects_migration_started", "from", report.From, "to", report.To,
		"final", final)
	options := migrate.Options{
		Source: e.objects.store, Target: bucket, References: refs,
		// A BARRIER ONLY WHERE THIS NODE MAY APPEND ONE: a maintenance
		// node reads what it holds, which nothing is changing.
		Pin: e.Mode().Publishes(),
		Waiting: func(ctx context.Context) ([]objstore.Key, error) {
			keys, readErr := coord.HarnessPendingObjects(ctx, e.backends.Fleet)
			if errors.Is(readErr, coord.ErrHarnessPendingUnread) {
				// NO NODE IN MAINTENANCE MODE REMOVES ONE, however long it waits.
				return nil, migrationRefused("the files it names cannot be told, so the pass could leave one "+
					"behind: %v. A node in normal mode removes such a record a day after its memory was "+
					"taken: start one with `crewlet run`, wait until the alarm `harness_memory_held_up` no "+
					"longer names it, and run this again", readErr)
			}
			return keys, readErr
		},
	}
	if final {
		options.Fence = func(ctx context.Context) error { return e.closeStore(ctx, &report) }
	}
	report.Pass, err = migrate.Run(ctx, options)
	if err != nil {
		if report.Sealed {
			err = fmt.Errorf("the fleet's own bucket is sealed and the fleet has not moved, so run the final "+
				"pass again before any node leaves maintenance mode: %w", err)
		}
		return report, err
	}
	if !final {
		report.Next = "Every referenced object the store can give back is in the bucket. " +
			"To move the fleet, restart every node with `crewlet fleet restart <node> " +
			"-mode maintenance` and run this again with -final."
		log.InfoContext(ctx, "objects_migration_copied", "to", report.To,
			"copied", report.Pass.Copied, "present", report.Pass.Present,
			"unreadable", report.Pass.Unreadable, "derived_copied", report.Pass.Derived.Copied,
			"derived_present", report.Pass.Derived.Present,
			"derived_unreadable", report.Pass.Derived.Unreadable,
			"waiting_copied", report.Pass.Waiting.Copied,
			"waiting_unreadable", report.Pass.Waiting.Unreadable)
		return report, nil
	}
	if !report.Pass.Done() {
		return report, migrationRefused("the estate this node read is not complete (it holds a record " +
			"it could not apply), so an object the pass did not see may be named; upgrade " +
			"the node that cannot apply it and run this again")
	}
	if err := pointObjects(ctx, e.backends.Fleet, report.From, objects); err != nil {
		return report, fmt.Errorf("engine: move the fleet's object store record to %s: %w", report.To, err)
	}
	report.Moved = true
	report.Next = "The fleet's files are in " + report.To + ". Give every node the target " +
		"file's store.objects block and restart it with no -mode; a node still " +
		"naming the old store refuses to start. The old store is left whole for you to delete " +
		"once the fleet runs on the bucket."
	log.InfoContext(ctx, "objects_migrated", "from", report.From, "to", report.To,
		"copied", report.Pass.Copied, "present", report.Pass.Present,
		"unreadable", report.Pass.Unreadable, "derived_copied", report.Pass.Derived.Copied,
		"derived_present", report.Pass.Derived.Present,
		"derived_unreadable", report.Pass.Derived.Unreadable, "waiting_copied", report.Pass.Waiting.Copied,
		"waiting_unreadable", report.Pass.Waiting.Unreadable, "sealed", report.Sealed)
	return report, nil
}

// closeStore is a final pass's fence ([migrate.Options.Fence]): the broker's
// bucket is SEALED, so a node not yet restarted has its uploads refused rather
// than stored where nobody looks, and no process that stored an object before can
// still file it to wait. A SEAL IS NEVER UNDONE, so whether any node may still
// store one is asked again right before it, since the copy [Engine.fenced] asked
// ahead of may have taken hours, and once more behind it.
func (e *Engine) closeStore(ctx context.Context, report *ObjectMigrationReport) error {
	if err := e.stillStoring(ctx); err != nil {
		return err
	}
	if s, ok := e.backends.Objects.Kept().In.Backend.(sealer); ok {
		if err := s.Seal(ctx); err != nil {
			return fmt.Errorf("engine: seal the fleet's object bucket before the move: %w", err)
		}
		report.Sealed = true
	}
	return e.stillStoring(ctx)
}

// stillStoring refuses while any node may still store an object the pass does not
// copy: one admitted to publish a record that names it, or one that may file it
// to wait ([Engine.stillTaking]).
func (e *Engine) stillStoring(ctx context.Context) error {
	nodes, err := e.publishing(ctx)
	if err != nil {
		return fmt.Errorf("engine: read which nodes may publish: %w", err)
	}
	if len(nodes) > 0 {
		return migrationRefused("these nodes may still publish records naming objects, since "+
			"each holds an admission: %s. Restart each in maintenance mode, and it withdraws its "+
			"own. Have the fleet do without one that is gone for good (`crewlet fleet remove`)", words.And(nodes))
	}
	return e.stillTaking(ctx)
}

// publishing is the nodes that may be publishing, in node order: each that holds an
// admission, but for one that was removed and that nothing was heard of since. That goes by
// its positions row, which a node with an admission writes for as long as it runs, whether or not
// it can be read here, and by its presence, which one that joined unasked has before.
func (e *Engine) publishing(ctx context.Context) ([]string, error) {
	records, err := e.backends.Fleet.NodeRecords(ctx,
		coord.NodeRecordsRead{Positions: true, Unread: true, Admissions: true, Removals: true})
	if err != nil {
		return nil, err
	}
	live, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, err
	}
	gone, rows := map[string]coord.NodeRemoval{}, map[string]coord.Stored[coord.InPositions]{}
	for _, r := range records.Removals {
		gone[r.Node] = r
	}
	for _, lease := range live {
		if node, ok := coord.ClassNode.Name(lease.Resource); ok {
			delete(gone, node)
		}
	}
	for _, row := range slices.Concat(records.Positions, records.Unread) {
		rows[row.NodeID] = row.StoredAt
	}
	var nodes []string
	for _, a := range records.Admissions {
		if r := gone[a.NodeID]; !r.Gone(a.StoredAt) || !r.Gone(rows[a.NodeID]) {
			nodes = append(nodes, a.NodeID)
		}
	}
	slices.Sort(nodes)
	return nodes, nil
}

// stillTaking refuses while any process may still take what a run left and file
// its harness memory to wait (ADR-0211), naming its node: one holding a seat,
// or one that is stopping, whose taker lease outlives its presence until its
// last take has ended ([coord.ClassTaker]). THE ADMISSIONS SAY NOTHING OF
// THESE: a node without data runs seats and holds none. One that is up, gave its
// seats up and still finishes a take reads as a maintenance node: what it files
// behind the last listing keeps its text and loses its database, named on its run.
func (e *Engine) stillTaking(ctx context.Context) error {
	live := func(class coord.Class) ([]coord.Lease, error) {
		leases, err := e.backends.Coord.ListLive(ctx, class)
		if err != nil {
			return nil, fmt.Errorf("engine: list the live %s leases: %w", class, err)
		}
		return leases, nil
	}
	seats, err := live(coord.ClassSeat)
	if err != nil {
		return err
	}
	// THE TAKERS BEFORE THE PRESENCES: a process that gives its presence up
	// between the two reads as stopping, never as gone.
	takers, err := live(coord.ClassTaker)
	if err != nil {
		return err
	}
	presences, err := live(coord.ClassNode)
	if err != nil {
		return err
	}
	present := map[string]bool{e.incarnation: true}
	for _, lease := range presences {
		present[lease.Owner] = true
	}
	nodes := map[string]bool{}
	for _, lease := range seats {
		nodes[incarnation.Node(lease.Owner)] = true
	}
	for _, lease := range takers {
		if !present[lease.Owner] {
			nodes[incarnation.Node(lease.Owner)] = true
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	return migrationRefused("these nodes still run seats, or are stopping and still keep what their runs "+
		"left, so each may store an object the pass does not copy: %s. Restart each in maintenance mode, "+
		"let any that is stopping end, and run this again", words.And(slices.Sorted(maps.Keys(nodes))))
}

// objectsFit refuses a move to objects that this node could not keep its
// floors through: its lines sized on the memory it read as it booted, as it
// sizes them then, its work the pass's ([Engine.migrationBudget]), held to
// the floors it is refused at then ([Engine.floorsOn]), before a byte is
// copied. A node that sized no lines (its memory unread) is held to none, as
// it was at boot.
func (e *Engine) objectsFit(objects config.StoreObjects) error {
	sized := e.boxMemory.Load()
	if sized == nil {
		return nil
	}
	budget := e.migrationBudget(objects)
	m := nodememory.Memory{Bytes: sized.memory, From: sized.from}
	if err := e.floorsOn(e.boot, budget, m, sized.gitlet); err != nil {
		return fmt.Errorf("%w: this node's memory cannot keep its floors while it copies its files to %s, "+
			"holding that store's buffers beside its own store's: %w", ErrMigrationRefused,
			objects.Identity(), err)
	}
	return nil
}

// migrationBudget is this node's work through a pass to objects and once it
// restarts on them, each term at the larger of the two: its own
// ([Engine.budgetNode]) with the target's buffers beside its store's
// ([nodeshape.ObjectBuffers]), since the pass reads through the one and writes through
// the other, and a seal and its restores where either store is a bucket
// ([executor.NodeWork.Archives]), since a node running seats seals there. No line
// for its agents' email, its modules' programs or Ask Crewlet's box, without which it
// starts ([Engine.holdCompanyWork]).
// Neither the pass nor the moved node holds a term this leaves out, whatever
// the figures: a check passed here is never refused at the restart, after
// the final pass has sealed the old store.
func (e *Engine) migrationBudget(objects config.StoreObjects) nodebudget.Node {
	budget := e.budgetNode(e.boot)
	moved := *e.boot
	moved.Store.Objects = objects
	budget.Work.ObjectBuffers += nodeshape.ObjectBuffers(objects)
	budget.Work.Archives = budget.Work.Archives || nodeshape.Work(e.profile, &moved).Archives
	budget.Programs, budget.Assistant, budget.Email = false, false, 0
	return budget
}

// migrationReferences is every declared table this node's estate holds, the
// ones the collector reads ([objectEstatesFor]: only a native data node holds
// them); the pass copies every object a Required or a Derived row names
// ([objstore.PassMove]).
func (e *Engine) migrationReferences() (collect.References, error) {
	n := e.native.Load()
	if n == nil {
		return nil, migrationRefused("this node holds no copy of the company's records; run the " +
			"migration against a data node")
	}
	estates := objectEstatesFor(n, e.ArtifactsReader(), e.AssistantReader(), e.ExecutorReader(),
		e.EmailLogReader())
	if len(estates) == 0 {
		return nil, migrationRefused("this node holds no copy of the company's records; run the " +
			"migration against a data node")
	}
	refs, err := collect.Sources(references.All, estates...)
	if err != nil {
		return nil, fmt.Errorf("engine: the estate's object references: %w", err)
	}
	return refs, nil
}

// fenced refuses a final pass on a fleet that could still name an object the
// pass does not copy: see the file comment.
func (e *Engine) fenced(ctx context.Context) error {
	if mode := e.Mode(); mode != statelog.ModeMaintenance {
		return migrationRefused("the final pass runs only where nothing publishes, and this node runs "+
			"in %s mode: restart every node with `crewlet fleet restart <node> -mode "+
			"maintenance` first", mode)
	}
	if err := e.stillStoring(ctx); err != nil {
		return err
	}
	if !e.StateLogHydrated(ctx) {
		return migrationRefused("this node has not applied the company's records to the end of " +
			"their logs, so the pass could miss an object; wait for it to catch up and " +
			"run this again")
	}
	// WHAT THIS BUILD CANNOT SEE ([Engine.unseen]): the pass copies only what
	// this build's declarations name, and the operator deletes the old store,
	// so another build's objects would go with it.
	why, err := e.unseen(ctx)
	if err != nil {
		return fmt.Errorf("engine: read what this node cannot see that may name an object: %w", err)
	}
	if why != "" {
		return migrationRefused("the final pass would leave objects behind in the store it is "+
			"leaving: %s. Run it again once that is settled", why)
	}
	return nil
}

// migrationRefused is [ErrMigrationRefused] with why.
func migrationRefused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMigrationRefused, fmt.Sprintf(format, args...))
}
