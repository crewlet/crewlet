package usage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// WHAT ONLY THIS NODE'S ROWS STILL HOLD, saved before it can go.
//
// A usage log restored from an older copy lost days that are in the nodes' rows alone, and
// a day is gone from the fleet once the last rows holding it are replaced: only its own
// node could derive it again, while its event log reaches back so far. So its record is
// copied into this node's own file (usage_owed), whichever node's day it is, before the
// first record of a new generation is applied ([Saver.Lost]) and before a snapshot is
// installed ([Saver.Unheld]). putback.go puts it back on the log.
//
// TOO MANY COST LITTLE, one too few a day: a record the log turns out to hold is dropped
// as it is put back. So each save asks only what is cheap to be sure of.

// Owed is where the records are kept. Satisfied by [store.DB].
type Owed interface {
	UsageSaved(ctx context.Context) (store.UsageSaved, bool, error)
	SetUsageSaved(ctx context.Context, saved store.UsageSaved) error
	KeepUsageOwed(ctx context.Context, records []store.UsageOwed,
		merge func(kept, more store.UsageOwed) ([]byte, bool)) error
}

// Saver copies usage records out of replicated rows. One day at a time: a day of forty
// seats on three nodes is under 2 MB, and the whole history some 300.
type Saver struct {
	Estate Estate
	Owed   Owed
}

// Lost keeps every record the rows hold that the log lost, once for each generation of
// each copy of the rows. at is the checkpoint the rows go on from, before any record
// past it is applied.
//
// A re-anchor opens a generation at the last sequence the rows and the log agree on, so
// a row of an earlier generation past that sequence was applied from a record the log no
// longer holds, a rebuilt log's every row among them.
func (s Saver) Lost(ctx context.Context, at statelog.Position) error {
	var instance string
	if err := s.Estate.Read(ctx, func(tx *sql.Tx) (err error) {
		instance, err = statelog.EstateInstance(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("usage: read which copy of the estate the usage rows are in: %w", err)
	}
	now := store.UsageSaved{Generation: at.Generation, EstateInstance: instance}
	saved, ok, err := s.Owed.UsageSaved(ctx)
	if err != nil {
		return err
	}
	if ok && saved == now {
		return nil
	}
	lost := func(o heldObject) bool {
		row := statelog.Unpack(at.Stream, o.version)
		return row.Generation < at.Generation && row.Seq > at.Seq
	}
	if err := s.save(ctx, "the usage log lost their records",
		func(context.Context, *sql.Tx, string) (func(heldObject) bool, error) { return lost, nil }); err != nil {
		return err
	}
	return s.Owed.SetUsageSaved(ctx, now)
}

// Unheld keeps every record the rows hold that copied, a snapshot about to replace them,
// does not hold the same. The caller has stopped the usage applier.
//
// BY THE ROWS THEMSELVES, never by their versions: a version is a position, and after a
// restore the log gives the same sequences out again, so two files can hold two records
// of one day under one version, in one generation too until this node re-anchors.
func (s Saver) Unheld(ctx context.Context, copied Estate) error {
	return s.save(ctx, "a snapshot that lacks them is about to replace them",
		func(ctx context.Context, tx *sql.Tx, day string) (func(heldObject) bool, error) {
			// THE TWO FILES AT ONCE: nothing else runs on either, and a history takes
			// half as long.
			var there map[Subject]contents
			read := make(chan error, 1)
			go func() {
				read <- copied.Read(ctx, func(tx *sql.Tx) (err error) {
					there, err = contentsOn(ctx, tx, day)
					return err
				})
			}()
			here, err := contentsOn(ctx, tx, day)
			if copyErr := <-read; copyErr != nil {
				err = errors.Join(err, fmt.Errorf("read the snapshot: %w", copyErr))
			}
			if err != nil {
				return nil, err
			}
			return func(o heldObject) bool { return here[o.subject] != there[o.subject] }, nil
		})
}

// save keeps every record of the rows that owedOn's answer for its day picks, and every
// record these rows hold unread: what it says only a build that reads it can tell.
func (s Saver) save(ctx context.Context, why string,
	owedOn func(ctx context.Context, tx *sql.Tx, day string) (func(heldObject) bool, error)) error {

	began := time.Now() //fleettime:local how long the save took
	var days []string
	if err := s.Estate.Read(ctx, func(tx *sql.Tx) (err error) {
		days, err = daysHeld(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("usage: list the days the usage rows hold: %w", err)
	}
	records, nodes := 0, map[string]bool{}
	for _, day := range days {
		var batch []store.UsageOwed
		if err := s.Estate.Read(ctx, func(tx *sql.Tx) error {
			batch = nil
			objects, err := objectsOn(ctx, tx, day)
			if err != nil {
				return err
			}
			owed, err := owedOn(ctx, tx, day)
			if err != nil {
				return err
			}
			for _, o := range objects {
				if !owed(o) {
					continue
				}
				body, err := recordHeld(ctx, tx, o.subject)
				if err != nil {
					// ONE RECORD IS NO REASON TO STOP THE APPLIER or the adoption, which
					// would replace a damaged row with a good one. A file that answers
					// nothing any more is: the next try may save them all.
					if _, gone := versionOf(ctx, tx, o.subject); gone != nil {
						return err
					}
					log.ErrorContext(ctx, "usage_day_not_saved", "subject", o.subject.String(), "err", err,
						"detail", "the rows of this usage day can't be read or don't make a valid record, "+
							"so it can't be put back on the usage log, and "+why)
					continue
				}
				batch = append(batch, store.UsageOwed{Object: o.subject.String(), Body: body})
				nodes[o.subject.Node] = true
			}
			return nil
		}); err != nil {
			return fmt.Errorf("usage: save the usage records of %s: %w", day, err)
		}
		if err := s.Owed.KeepUsageOwed(ctx, batch, mergeOwed); err != nil {
			return err
		}
		records += len(batch)
	}
	unread, err := s.unread(ctx)
	if err != nil {
		return err
	}
	if records+unread == 0 {
		return nil
	}
	log.WarnContext(ctx, "usage_days_saved", "records", records, "unread", unread,
		"nodes", sorted(nodes), "took", time.Since(began).String(), //fleettime:local
		"detail", "these usage days are in this node's rows and "+why+", so they're kept in "+
			"its own file until they're on the log again")
	return nil
}

// recordHeld is the record an object's rows make, encoded.
func recordHeld(ctx context.Context, tx *sql.Tx, s Subject) ([]byte, error) {
	held, err := appliedIn(ctx, tx, s)
	if err != nil {
		return nil, err
	}
	return held.rec.Encode()
}

// unread keeps the records these rows hold unread, whole as the log held them.
func (s Saver) unread(ctx context.Context) (int, error) {
	var batch []store.UsageOwed
	if err := s.Estate.Read(ctx, func(tx *sql.Tx) error {
		batch = nil
		rows, err := tx.QueryContext(ctx, `
			SELECT subject_kind, subject_id, payload FROM usage_log_deferred ORDER BY position`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var kind, id string
			rec := store.UsageOwed{Framed: true}
			if err := rows.Scan(&kind, &id, &rec.Body); err != nil {
				return err
			}
			rec.Object = kind + "." + id
			batch = append(batch, rec)
		}
		return rows.Err()
	}); err != nil {
		return 0, fmt.Errorf("usage: read the usage records this build cannot read: %w", err)
	}
	if len(batch) == 0 {
		return 0, nil
	}
	return len(batch), s.Owed.KeepUsageOwed(ctx, batch, mergeOwed)
}

// mergeOwed is what is owed of an object saved twice: both, joined, or of records
// nothing here can read the later. False where the two make no one record, as over one a
// newer build kept before a rollback, and both stay.
func mergeOwed(kept, more store.UsageOwed) ([]byte, bool) {
	if more.Framed || bytes.Equal(kept.Body, more.Body) {
		return more.Body, true
	}
	was, err := Decode(kept.Body)
	if err != nil {
		return nil, false
	}
	is, err := Decode(more.Body)
	if err != nil {
		return nil, false
	}
	body, err := Join(is, was).Encode()
	return body, err == nil
}

// heldObject is one object the rows hold, at the version they hold it in.
type heldObject struct {
	subject Subject
	version int64
}

// dayTables is every table a day's records are written to, by kind, with the columns past
// the day and the node that name the object, in [Subject.segments]' order. The rows of a
// head say which objects there are, and in which version. A schedule has two, either of
// which can hold a day the other lacks.
var dayTables = []struct {
	kind  Kind
	table string
	names []string
	head  bool
}{
	{KindSeat, "usage_turns", []string{"agent_id"}, true},
	{KindSeat, "usage_tokens", []string{"agent_id"}, false},
	{KindSeat, "usage_reads", []string{"agent_id"}, false},
	{KindSeat, "usage_tool_calls", []string{"agent_id"}, false},
	{KindSeat, "usage_turn_ledger", []string{"agent_id"}, false},
	{KindSeat, "usage_tool_refusals", []string{"agent_id"}, false},
	{KindSchedule, "usage_schedule_runs", []string{"scope_type", "scope_id", "name"}, true},
	{KindSchedule, "usage_schedule_superseded", []string{"scope_type", "scope_id", "name"}, true},
	{KindPerson, "usage_person_tokens", []string{"person"}, true},
	{KindRepoRead, "usage_repo_read_days", []string{"repo_id"}, true},
	{KindRepoRead, "usage_repo_reads", []string{"repo_id"}, false},
	{KindMeters, "usage_meter_days", nil, true},
	{KindMeters, "usage_meter_agent_days", nil, false},
}

// subjectOf is the object a row names: its node, then the values of its kind's names.
func subjectOf(kind Kind, day, node string, names []string) Subject {
	s := Subject{Kind: kind, Node: node, Day: day}
	switch kind {
	case KindSeat:
		s.Seat = names[0]
	case KindSchedule:
		s.ScopeType, s.ScopeID, s.Schedule = names[0], names[1], names[2]
	case KindPerson:
		s.Person = names[0]
	case KindRepoRead:
		s.Repo = names[0]
	}
	return s
}

// daysHeld lists every day the rows hold an object of, in order.
func daysHeld(ctx context.Context, tx *sql.Tx) ([]string, error) {
	days := map[string]bool{}
	for _, head := range dayTables {
		if !head.head {
			continue
		}
		if err := eachRow(ctx, tx, `SELECT DISTINCT day FROM `+head.table, nil, 1,
			func(cols []string, _ int64) { days[cols[0]] = true }); err != nil {
			return nil, err
		}
	}
	return sorted(days), nil
}

// objectsOn lists every object the rows hold of one day, each once at its newest version.
func objectsOn(ctx context.Context, tx *sql.Tx, day string) ([]heldObject, error) {
	newest := map[Subject]int64{}
	for _, head := range dayTables {
		if !head.head {
			continue
		}
		key := strings.Join(append([]string{"node"}, head.names...), ", ")
		if err := eachRow(ctx, tx, `SELECT `+key+`, MAX(version) FROM `+head.table+
			` WHERE day = ? GROUP BY `+key, []any{day}, 1+len(head.names),
			func(cols []string, version int64) {
				s := subjectOf(head.kind, day, cols[0], cols[1:])
				newest[s] = max(newest[s], version)
			}); err != nil {
			return nil, err
		}
	}
	out := make([]heldObject, 0, len(newest))
	for s, version := range newest {
		out = append(out, heldObject{subject: s, version: version})
	}
	slices.SortFunc(out, func(a, b heldObject) int {
		return strings.Compare(a.subject.String(), b.subject.String())
	})
	return out, nil
}

// contents is what an object's rows say, whatever order they are read in: the sum of their
// hashes.
type contents [4]uint64

// contentsOn is the contents of every object of one day, its versions left out. Whole
// tables a day at a time: read object by object it takes twice as long.
func contentsOn(ctx context.Context, tx *sql.Tx, day string) (map[Subject]contents, error) {
	out := map[Subject]contents{}
	for _, t := range dayTables {
		if err := func() error {
			rows, err := tx.QueryContext(ctx, `SELECT * FROM `+t.table+` WHERE day = ?`, day)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			columns, err := rows.Columns()
			if err != nil {
				return err
			}
			row, dest := make([]any, len(columns)), make([]any, len(columns))
			for i := range row {
				dest[i] = &row[i]
			}
			// Where the row names its node and its object.
			at := make([]int, 0, 1+len(t.names))
			for _, name := range append([]string{"node"}, t.names...) {
				at = append(at, slices.Index(columns, name))
			}
			key, buf := make([]string, len(at)), []byte(nil)
			for rows.Next() {
				if err := rows.Scan(dest...); err != nil {
					return err
				}
				buf = append(buf[:0], t.table...)
				for i, name := range columns {
					if name != "version" {
						buf = appendValue(append(append(buf, 0), name...), row[i])
					}
				}
				for i, column := range at {
					key[i], _ = row[column].(string)
				}
				s := subjectOf(t.kind, day, key[0], key[1:])
				hash, sum := sha256.Sum256(buf), out[s]
				for i := range sum {
					sum[i] += binary.LittleEndian.Uint64(hash[8*i:])
				}
				out[s] = sum
			}
			return rows.Err()
		}(); err != nil {
			return nil, fmt.Errorf("read %s: %w", t.table, err)
		}
	}
	return out, nil
}

// appendValue writes one column's value so that no two values read alike.
func appendValue(buf []byte, v any) []byte {
	switch v := v.(type) {
	case nil:
		return append(buf, 0, 'n')
	case int64:
		return strconv.AppendInt(append(buf, 0, 'i'), v, 10)
	case string:
		return append(binary.AppendUvarint(append(buf, 0, 's'), uint64(len(v))), v...)
	case []byte:
		return append(binary.AppendUvarint(append(buf, 0, 's'), uint64(len(v))), v...)
	default:
		return fmt.Appendf(append(buf, 0, 'v'), "%T %v", v, v)
	}
}

// eachRow reads rows of n text columns and, where the statement selects one past them, a
// version.
func eachRow(ctx context.Context, tx *sql.Tx, query string, args []any, n int,
	each func(cols []string, version int64)) error {

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	names, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		cols, version := make([]string, n), int64(0)
		dest := make([]any, 0, len(names))
		for i := range cols {
			dest = append(dest, &cols[i])
		}
		if len(names) > n {
			dest = append(dest, &version)
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		each(cols, version)
	}
	return rows.Err()
}

// sorted is a set's members in order.
func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}
