package worklet

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// The whole-document objects (a view, a tag set, a person, a project, the two
// catalogues) are small enough to travel as FULL POST-STATE: one upsert, so a
// replay is one statement whose result cannot depend on what the row held.
//
// EVERY ONE CARRIES THE SAME VERSION GUARD, and it is a SKIP rather than an
// error: a redelivered record is ordinary traffic, and a constraint violation
// would abort this transaction identically on every node and stall the log.

// applyDocument writes one whole-document object.
func (a *Applier) applyDocument(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	subject := c.subject()
	table, key, err := documentTable(subject)
	if err != nil {
		return 0, err
	}
	// WHAT THIS RECORD MOVES, READ BEFORE THE UPSERT REPLACES IT: the
	// applier's delta, as in [Applier.applyTask], since a document write
	// almost never carries a wake to take one from. See `deltas.go`.
	moved, err := documentDeltas(ctx, tx, subject, c.record.Mutation)
	if err != nil {
		return 0, err
	}
	rows, err := a.upsertDocument(ctx, tx, table, key, c)
	if err != nil {
		return 0, err
	}
	// THE CHILDREN FOLLOW THE DOCUMENT'S OWN VERSION GUARD: the explode
	// below DELETES and re-inserts, so running it for a record the upsert
	// skipped (a redelivery, a stale reprocess) would leave the children
	// disagreeing with the document. Zero rows is exactly "this record did
	// not write the document", since an upsert that runs affects one.
	extra := 0
	if rows > 0 {
		if extra, err = a.explode(ctx, tx, subject, c); err != nil {
			return 0, err
		}
	} else {
		// SKIPPED, yet the history row is still written, from the
		// writer's own statement ([statedDeltas]).
		moved = statedDeltas(c)
	}
	// None of these has an item key or a containing project.
	history, err := a.writeHistory(ctx, tx, c, subjectKeys{}, moved)
	if err != nil {
		return 0, err
	}
	return rows + extra + history, nil
}

// documentTable maps a subject to the table and key its document lives at: a
// table per kind, because each is FILTERED differently (a view by container, a
// project by key, a person by handle) and one polymorphic table would make
// every one of those a scan.
func documentTable(s Subject) (table, key string, err error) {
	switch s.Kind {
	case KindProject:
		return "tracker_projects", s.ID, nil
	case KindTags:
		return "tracker_tagsets", s.ID, nil
	case KindCatalogue:
		return "tracker_catalogues", s.ID, nil
	case KindView:
		return "tracker_views", s.ID, nil
	case KindPerson:
		return "tracker_persons", s.ID, nil
	case KindFile:
		return "tracker_files", s.ID, nil
	}
	return "", "", fmt.Errorf("worklet: %s is not a whole-document object", s.Kind)
}

// upsertDocument writes the object's own row, with a statement per table since
// each table's key and extracted columns differ.
func (a *Applier) upsertDocument(ctx context.Context, tx *sql.Tx, table, key string,
	c applyContext) (int, error) {

	var res sql.Result
	var err error
	// extra is what a document's own explosion wrote, counted with the
	// upsert because the applier's row count is what the drain rate is
	// measured in.
	extra := 0
	switch table {
	case "tracker_projects":
		var project Project
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := decodePayload(c.record.Mutation, &project); err != nil {
			return 0, fmt.Errorf("worklet: decode the project at %s: %w", c.position, err)
		}
		// A project's field declarations explode into nothing
		// ([Applier.explodeCatalogue]): they are read through the
		// document this upsert writes.
		//
		// THE MAINTAINED COLUMNS ARE LITERALS ON THE INSERT AND ABSENT
		// FROM THE UPDATE, keeping the document apart from its work: a
		// create starts the census at zero and the last-change stamp at
		// NOTHING (a new project has no work), and a rename, move or
		// archive leaves both alone, since settings are not work.
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_projects
				(key, name, purpose, unit, chart_epoch, default_assignee,
				 target_date, stuck_after_hours, policy_version, archived,
				 rank_respread_pending, rank_duplicate_pending, open_count,
				 active_count, done_count, closed_count, last_change_at,
				 last_change_actor, last_change_actor_kind, last_change_seq,
				 created_at, updated_at, version, document)
			VALUES (?,?,?,?,?,?,?,?,?,?,0,0,0,0,0,0,NULL,'','',0,?,?,?,?)
			ON CONFLICT (key) DO UPDATE SET
				name = excluded.name, purpose = excluded.purpose,
				unit = excluded.unit, chart_epoch = excluded.chart_epoch,
				default_assignee = excluded.default_assignee,
				target_date = excluded.target_date,
				stuck_after_hours = excluded.stuck_after_hours,
				policy_version = excluded.policy_version,
				archived = excluded.archived, updated_at = excluded.updated_at,
				version = excluded.version, document = excluded.document
			WHERE excluded.version > tracker_projects.version`,
			key, project.Name, project.Purpose, project.Unit, project.ChartEpoch,
			project.DefaultAssignee, nullableStringPtr(&project.TargetDate),
			nullableHours(project.StuckAfterHours),
			project.PolicyVersion, boolInt(project.Archived),
			store.EncodeTime(project.CreatedAt), store.EncodeTime(project.UpdatedAt),
			c.packed, []byte(c.record.Mutation))
	case "tracker_tagsets":
		var set TagSet
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := decodePayload(c.record.Mutation, &set); err != nil {
			return 0, fmt.Errorf("worklet: decode the tag set at %s: %w", c.position, err)
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_tagsets (project_key, tags_version, version, document)
			VALUES (?,?,?,?)
			ON CONFLICT (project_key) DO UPDATE SET
				tags_version = excluded.tags_version, version = excluded.version,
				document = excluded.document
			WHERE excluded.version > tracker_tagsets.version`,
			key, set.TagsVersion, c.packed, []byte(c.record.Mutation))
	case "tracker_catalogues":
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_catalogues (name, version, document)
			VALUES (?,?,?)
			ON CONFLICT (name) DO UPDATE SET
				version = excluded.version, document = excluded.document
			WHERE excluded.version > tracker_catalogues.version`,
			key, c.packed, []byte(c.record.Mutation))
	case "tracker_views":
		var view View
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := decodePayload(c.record.Mutation, &view); err != nil {
			return 0, fmt.Errorf("worklet: decode the view at %s: %w", c.position, err)
		}
		// A DELETED VIEW KEEPS ITS ROW, stamped ([Writer.DeleteView]),
		// so the version guard below still has something to compare a
		// redelivered save against.
		var deletedAt any
		if view.DeletedAt != nil {
			deletedAt = store.EncodeTime(*view.DeletedAt)
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_views
				(id, container_kind, container_id, name, type, owner, protected,
				 is_default, rank, icon, params_json, deleted_at, version, document)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET
				container_kind = excluded.container_kind,
				container_id = excluded.container_id, name = excluded.name,
				type = excluded.type, owner = excluded.owner,
				protected = excluded.protected, is_default = excluded.is_default,
				rank = excluded.rank, icon = excluded.icon,
				params_json = excluded.params_json, deleted_at = excluded.deleted_at,
				version = excluded.version, document = excluded.document
			WHERE excluded.version > tracker_views.version`,
			key, view.Container.Kind, view.Container.ID, view.Name,
			string(view.Type), view.Owner, boolInt(view.Protected),
			boolInt(view.Default), string(view.Rank), view.Icon,
			jsonOf(view.Params), deletedAt, c.packed, []byte(c.record.Mutation))
	case "tracker_persons":
		var person Person
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := decodePayload(c.record.Mutation, &person); err != nil {
			return 0, fmt.Errorf("worklet: decode the person at %s: %w", c.position, err)
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_persons
				(handle, generation, seen_through, seen_through_stream, read_json,
				 unread_json, snoozed_json, primary_reasons_json, priorities_json,
				 pinned_views_json, favorites_json, priorities_set_by,
				 priorities_set_at, version)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (handle) DO UPDATE SET
				generation = excluded.generation,
				seen_through = excluded.seen_through,
				seen_through_stream = excluded.seen_through_stream,
				read_json = excluded.read_json, unread_json = excluded.unread_json,
				snoozed_json = excluded.snoozed_json,
				primary_reasons_json = excluded.primary_reasons_json,
				priorities_json = excluded.priorities_json,
				pinned_views_json = excluded.pinned_views_json,
				favorites_json = excluded.favorites_json,
				priorities_set_by = excluded.priorities_set_by,
				priorities_set_at = excluded.priorities_set_at,
				version = excluded.version
			WHERE excluded.version > tracker_persons.version`,
			key, person.Generation, int64(person.SeenThrough.Packed()),
			person.SeenThrough.Stream, jsonOf(person.Read), jsonOf(person.Unread),
			jsonOf(person.Snoozed), jsonOf(person.PrimaryReasons),
			jsonOf(person.Priorities), jsonOf(person.PinnedViews),
			jsonOf(person.Favorites), person.PrioritiesSetBy,
			store.EncodeTime(person.PrioritiesSetAt), c.packed)
	case "tracker_files":
		// The one reading of a file record, shared with a backup's
		// reader of the log ([decodeFile]).
		file, ferr := decodeFile(c.record.Mutation, key)
		if ferr != nil {
			return 0, fmt.Errorf("worklet: the file record at %s: %w", c.position, ferr)
		}
		var removedAt any
		if file.RemovedAt != nil {
			removedAt = store.EncodeTime(*file.RemovedAt)
		}
		// NULL FOR A ROW NAMING NO OBJECT — a removal — which every
		// statement the object store builds leaves out by name.
		var object any
		if !file.Object.IsZero() {
			object = file.Object.String()
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_files
				(id, project_key, path, content_type, hash, size, object,
				 created_by, created_at, updated_by, updated_at,
				 removed_by, removed_at, version, document)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET
				project_key = excluded.project_key, path = excluded.path,
				content_type = excluded.content_type, hash = excluded.hash,
				size = excluded.size, object = excluded.object,
				created_by = excluded.created_by, created_at = excluded.created_at,
				updated_by = excluded.updated_by, updated_at = excluded.updated_at,
				removed_by = excluded.removed_by, removed_at = excluded.removed_at,
				version = excluded.version, document = excluded.document
			WHERE excluded.version > tracker_files.version`,
			key, file.Project, file.Path, file.ContentType, string(file.Hash),
			file.Size, object, file.CreatedBy,
			store.EncodeTime(file.CreatedAt), file.UpdatedBy,
			store.EncodeTime(file.UpdatedAt), file.RemovedBy, removedAt,
			c.packed, []byte(c.record.Mutation))
	default:
		return 0, fmt.Errorf("worklet: %s has no upsert", table)
	}
	if err != nil {
		return 0, fmt.Errorf("worklet: write %s at %s: %w", table, c.position, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("worklet: read the %s write's effect: %w", table, err)
	}
	return int(n) + extra, nil
}

// applyCounter writes a project's key sequence, on its own subject so a key
// mint, the busiest write, never contends with an edit to the project's
// settings, the rarest.
func (a *Applier) applyCounter(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var counter Counter
	if err := decodePayload(c.record.Mutation, &counter); err != nil {
		return 0, fmt.Errorf("worklet: decode the counter at %s: %w", c.position, err)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_counters (project_key, last, version) VALUES (?,?,?)
		ON CONFLICT (project_key) DO UPDATE SET
			last = excluded.last, version = excluded.version
		WHERE excluded.version > tracker_counters.version`,
		c.subject().ID, counter.Last, c.packed)
	if err != nil {
		return 0, fmt.Errorf("worklet: write the counter at %s: %w", c.position, err)
	}
	return affected(res)
}

// applyRoster writes the chart's seat order: the roster's own row, and each
// seat's place in `tracker_seat_places`, the key `sort=assignee` joins.
//
// THE PLACES FOLLOW THE ROSTER'S VERSION GUARD, as a document's children do:
// a redelivered or reprocessed older roster rewrites nothing.
func (a *Applier) applyRoster(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var roster Roster
	if err := decodePayload(c.record.Mutation, &roster); err != nil {
		return 0, fmt.Errorf("worklet: decode the roster at %s: %w", c.position, err)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_rosters (name, chart_epoch, version, document)
		VALUES (?,?,?,?)
		ON CONFLICT (name) DO UPDATE SET
			chart_epoch = excluded.chart_epoch, version = excluded.version,
			document = excluded.document
		WHERE excluded.version > tracker_rosters.version`,
		c.subject().ID, roster.ChartEpoch, c.packed, []byte(c.record.Mutation))
	if err != nil {
		return 0, fmt.Errorf("worklet: write the roster at %s: %w", c.position, err)
	}
	rows, err := affected(res)
	if err != nil || rows == 0 {
		return rows, err
	}
	cleared, err := tx.ExecContext(ctx, `DELETE FROM tracker_seat_places`)
	if err != nil {
		return 0, fmt.Errorf("worklet: clear the seats' places at %s: %w", c.position, err)
	}
	n, err := affected(cleared)
	if err != nil {
		return 0, err
	}
	written, err := store.InsertRows(ctx, tx, c.maxVariables,
		`INSERT INTO tracker_seat_places (handle, place) VALUES`, `(?,?)`, "",
		len(roster.Seats), func(i int) []any { return []any{roster.Seats[i], i} })
	if err != nil {
		return 0, fmt.Errorf("worklet: write the seats' places at %s: %w", c.position, err)
	}
	return rows + n + written, nil
}

// placeTask writes one placement of a rank order INTO THE MOVED TASK'S
// DOCUMENT, not its rank column alone ([rewriteOther]): the task's next record
// is merged from the document, so a column-only rank would be undone by the
// next edit. Only a task in the order's project: a task filed elsewhere has no
// position in it, and writing one would exceed the record's declared scope.
func placeTask(ctx context.Context, tx *sql.Tx, c applyContext, project string,
	placement Placement) (int, error) {

	return rewriteOther(ctx, tx, placement.Task, c, movedColumns{rank: true}, func(task *Task) bool {
		if task.Project != project {
			return false
		}
		task.Rank = placement.Rank
		return true
	})
}

// rankDuplicateStatement is the duplicate-rank probe [Applier.applyRankOrder]
// runs for each key it wrote, named for the plan test.
const rankDuplicateStatement = `
		UPDATE tracker_projects SET rank_duplicate_pending = 1
		WHERE key = ? AND EXISTS (
			SELECT 1 FROM tracker_tasks t
			WHERE t.project_key = ? AND t.rank = ? AND t.id <> ?)`

// respreadPendingStatement is the re-spread hand-off [Applier.applyRankOrder]
// sets and clears. Named for the plan test, and a variable because [longRank]
// spells its threshold.
var respreadPendingStatement = `
		UPDATE tracker_projects SET rank_respread_pending = EXISTS (
			SELECT 1 FROM tracker_tasks t INDEXED BY tracker_tasks_respread_idx
			WHERE t.project_key = ? AND t.removed_at IS NULL
			  AND ` + longRank("t.rank") + `)
		WHERE key = ?`

// applyRankOrder writes a project's manual order. The version lands on the
// order's own row and every moved task takes `scoped_through`: stamping a
// task's `version` would make its next write form an expectation the broker
// refuses for ever, since this record was published on another subject.
func (a *Applier) applyRankOrder(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var order RankOrder
	if err := decodePayload(c.record.Mutation, &order); err != nil {
		return 0, fmt.Errorf("worklet: decode the rank order at %s: %w", c.position, err)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_rank_orders (project_key, version, scoped_through)
		VALUES (?,?,NULL)
		ON CONFLICT (project_key) DO UPDATE SET version = excluded.version
		WHERE excluded.version > tracker_rank_orders.version`,
		c.subject().ID, c.packed)
	if err != nil {
		return 0, fmt.Errorf("worklet: write the rank order at %s: %w", c.position, err)
	}
	rows, err := affected(res)
	if err != nil {
		return 0, err
	}
	if rows == 0 {
		// The order's row refused the version: applying the placements
		// anyway would move ranks backwards on a redelivery.
		return 0, nil
	}
	for _, placement := range order.Placements {
		n, err := placeTask(ctx, tx, c, order.Project, placement)
		if err != nil {
			return 0, fmt.Errorf("worklet: move task %s at %s: %w",
				placement.Task, c.position, err)
		}
		rows += n
	}
	// A DUPLICATE RANK IS A REPAIRABLE OBSERVABLE, not a refusal (a unique
	// index would turn a cosmetic anomaly into a fleet-wide stalled log).
	// The probe is ONE INDEXED SEEK PER KEY THIS RECORD WROTE, on
	// (project_key, rank, id), never a GROUP BY over the project: a
	// duplicate can only involve a rank this record just wrote, and an
	// aggregate on every drag would cost every node an unindexed scan.
	for _, placement := range order.Placements {
		if _, err := tx.ExecContext(ctx, rankDuplicateStatement,
			order.Project, order.Project, string(placement.Rank),
			placement.Task); err != nil {
			return 0, fmt.Errorf("worklet: probe for a duplicate of rank %s "+
				"in %s: %w", placement.Rank, order.Project, err)
		}
	}
	// THE RE-SPREAD HAND-OFF, SET AND CLEARED FROM ONE PROBE: a key past
	// the renormalisation threshold needs the duty's paced walk. The
	// applier owns the flag both ways, since it is derived from this
	// node's rows and a RECORD clearing it would let a lagging node clear
	// a flag its own rows still justify. The probe uses the partial index
	// over long keys ([longRank]), a fraction of the project.
	if _, err := tx.ExecContext(ctx, respreadPendingStatement,
		order.Project, order.Project); err != nil {
		return 0, fmt.Errorf("worklet: set %s's re-spread hand-off: %w",
			order.Project, err)
	}
	return rows, nil
}

// applyEviction writes the gate that drops a node's records. A readmission is
// the inverse commit rather than a delete, so an eviction's history survives a
// replay and an evicted, readmitted and re-evicted node is not one long absence;
// one of a node never evicted here is kept too ([statelog.EvictionTable.Readmit]).
func (a *Applier) applyEviction(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var eviction Eviction
	if err := decodePayload(c.record.Mutation, &eviction); err != nil {
		return 0, fmt.Errorf("worklet: decode the eviction at %s: %w", c.position, err)
	}
	if eviction.Readmitted {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO tracker_evictions
				(node_id, log_stream, from_position, at, by, readmitted_position,
				 readmitted_at)
			VALUES (?,?,?,?,'',?,?)
			ON CONFLICT (node_id, log_stream) DO UPDATE SET
				readmitted_position = excluded.readmitted_position,
				readmitted_at = excluded.readmitted_at`,
			eviction.NodeID, c.position.Stream, c.packed-1,
			store.EncodeTime(c.brokerAt), c.packed, store.EncodeTime(c.brokerAt))
		if err != nil {
			return 0, fmt.Errorf("worklet: readmit node %s at %s: %w",
				eviction.NodeID, c.position, err)
		}
		return affected(res)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_evictions
			(node_id, log_stream, from_position, at, by, readmitted_position,
			 readmitted_at)
		VALUES (?,?,?,?,?,NULL,NULL)
		ON CONFLICT (node_id, log_stream) DO UPDATE SET
			from_position = excluded.from_position, at = excluded.at,
			by = excluded.by, readmitted_position = NULL, readmitted_at = NULL
		WHERE excluded.from_position > tracker_evictions.from_position`,
		eviction.NodeID, c.position.Stream, c.packed,
		store.EncodeTime(c.brokerAt), eviction.EvictedBy)
	if err != nil {
		return 0, fmt.Errorf("worklet: evict node %s at %s: %w",
			eviction.NodeID, c.position, err)
	}
	return affected(res)
}

// applyGeneration records a reanchor, CREATE-ONLY: two operators deriving the
// same number race at the broker and one wins, so the table is an audit trail
// rather than a mutable pointer.
func (a *Applier) applyGeneration(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var gen Generation
	if err := decodePayload(c.record.Mutation, &gen); err != nil {
		return 0, fmt.Errorf("worklet: decode the generation at %s: %w", c.position, err)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_log_generations
			(generation, at, by, prev_stream_created_at, new_stream_created_at,
			 prev_last_seq_seen, reason, record_id)
		VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT (generation) DO NOTHING`,
		gen.Gen, store.EncodeTime(c.brokerAt), gen.ReanchoredBy,
		store.EncodeTime(gen.PrevStreamCreatedAt),
		store.EncodeTime(gen.NewStreamCreatedAt), int64(gen.PrevLastSeqSeen),
		gen.Reason, c.record.OpID)
	if err != nil {
		return 0, fmt.Errorf("worklet: record generation %d at %s: %w",
			gen.Gen, c.position, err)
	}
	written, err := affected(res)
	if err != nil {
		return 0, err
	}
	carried, err := carryEvictions(ctx, tx, c, gen.Gates.Evicted)
	return written + carried, err
}

// applyAlias claims a key for a task: upserted, never deleted by a task apply
// and never lowered from current, since a former key pasted into chat must go
// on resolving. A key another task holds is LEFT AS IT IS, rather than
// silently re-pointing every reference to it.
//
// It writes no collision flag: `key_collision` describes the key the task
// holds NOW and is derived by the re-keying apply ([Applier.maintainKeys]),
// which lands after this one; and its writer claims only a key nobody else
// holds ([Writer.claimAlias]). Its subject is the key's own address
// ([subjectPath]), ordering it with every record that claims, frees or hands
// that key on.
func (a *Applier) applyAlias(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var alias KeyAlias
	if err := decodePayload(c.record.Mutation, &alias); err != nil {
		return 0, fmt.Errorf("worklet: decode the alias at %s: %w", c.position, err)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_task_keys (key, task_id, current) VALUES (?,?,?)
		ON CONFLICT (key) DO UPDATE SET current = MAX(current, excluded.current)
		WHERE tracker_task_keys.task_id = excluded.task_id`,
		alias.Key, alias.TaskID, boolInt(alias.Current))
	if err != nil {
		return 0, fmt.Errorf("worklet: claim key %s at %s: %w", alias.Key, c.position, err)
	}
	return affected(res)
}

// The small conversions, in one place so a nil pointer means the same thing at
// every call site.

func affected(res sql.Result) (int, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("worklet: read a statement's effect: %w", err)
	}
	return int(n), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return store.EncodeTime(*t)
}

// jsonOf encodes a value for a JSON column, answering "null" rather than
// failing: a failure would be a row this node skips and its peer writes, a
// divergence the identity claim reports without naming its cause.
func jsonOf(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(body)
}

func jsonUnmarshal(raw []byte, into any) error { return json.Unmarshal(raw, into) }
