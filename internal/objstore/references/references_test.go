package references_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// schema is the freshly migrated replicated estate's columns per table, and
// the column each of its indexes leads with.
//
// READ OFF THE DATABASE rather than off the migration source, so it judges the
// schema a node actually runs.
func schema(t *testing.T) (columns map[string][]string, leading map[string][]string) {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	columns, leading = map[string][]string{}, map[string][]string{}
	firstColumn := regexp.MustCompile(`(?is)\bON\s+"?\w+"?\s*\(\s*"?(\w+)`)
	err := storetest.ReplicatedDB(t, db.Replicated()).Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(),
			`SELECT m.name, i.name FROM sqlite_master m
			 JOIN pragma_table_info(m.name) i
			 WHERE m.type = 'table'`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var table, column string
			if err := rows.Scan(&table, &column); err != nil {
				_ = rows.Close()
				return err
			}
			columns[table] = append(columns[table], column)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		rows, err = tx.QueryContext(t.Context(),
			`SELECT tbl_name, COALESCE(sql, '') FROM sqlite_master WHERE type = 'index'`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var table, statement string
			if err := rows.Scan(&table, &statement); err != nil {
				return err
			}
			if m := firstColumn.FindStringSubmatch(statement); m != nil {
				leading[table] = append(leading[table], m[1])
			}
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	if len(columns) < 20 {
		t.Fatalf("read %d tables — the walk is not reaching the schema", len(columns))
	}
	return columns, leading
}

// faults is everything the gate finds wrong with one declaration against the
// schema, as messages naming it: one that does not validate — a missing or
// unknown standing among the reasons (ADR-0081) — a table the schema lacks, a
// key column not called [references.ObjectColumn], a declared column the table
// does not have, and no index leading with the key.
//
// A declaration that does not validate answers that alone: every other check
// reads fields Validate vouches for.
func faults(ref objstore.ReferenceTable, columns, leading map[string][]string) []string {
	if err := ref.Validate(); err != nil {
		return []string{fmt.Sprintf("%s: %v", ref.Table, err)}
	}
	have := columns[ref.Table]
	if have == nil {
		return []string{fmt.Sprintf("%s is declared as naming objects and the schema has no such table", ref.Table)}
	}
	var out []string
	if ref.Key != references.ObjectColumn {
		out = append(out, fmt.Sprintf("%s names its objects %q; every referencing table calls the column %q, "+
			"which is what lets this gate find one", ref.Table, ref.Key, references.ObjectColumn))
	}
	for _, col := range append([]string{ref.Key, ref.Hash, ref.Size}, ref.Owner...) {
		if !slices.Contains(have, col) {
			out = append(out, fmt.Sprintf("%s is declared with column %q and has %v", ref.Table, col, have))
		}
	}
	if !slices.Contains(leading[ref.Table], ref.Key) {
		out = append(out, fmt.Sprintf("no index on %s leads with %s (its indexes lead with %v) — every "+
			"question the collector, the audit and the backup ask of it is a scan",
			ref.Table, ref.Key, leading[ref.Table]))
	}
	return out
}

// EVERY TABLE THAT NAMES AN OBJECT IS DECLARED, AND EVERY DECLARATION IS A
// TABLE THAT DOES — ADR-0026's enforcement, and ADR-0081's: every declaration
// states its standing.
//
// An undeclared table reads to the collector as no references at all, and its
// files are deleted a day after they were written. A declaration is held to
// the columns it names (the digest and size a backup verifies a copy against,
// the owner a lost object is reported as) and to an index LEADING WITH ITS
// KEY, because the collector seeks batches of keys and the audit and backup
// page in key order, which without one reads every row. It is held to a
// STANDING too: a live table defaulted to retired or derived is audited by
// nobody and accounted for by no backup.
func TestEveryTableThatNamesAnObjectIsDeclared(t *testing.T) {
	t.Parallel()
	columns, leading := schema(t)

	// CONTROLS FIRST: a guard asserting an absence of faults passes
	// identically when the list is right and when the guard has gone inert,
	// so it is shown a declaration it must refuse — one stating no
	// standing, one naming a table the schema lacks — and one it must not.
	undeclared := worklet.FileObjectReferences
	undeclared.Standing = ""
	if got := faults(undeclared, columns, leading); len(got) == 0 ||
		!strings.Contains(strings.Join(got, "\n"), "Standing") {
		t.Errorf("a declaration stating no standing drew %q; want it refused for that", got)
	}
	absent := worklet.FileObjectReferences
	absent.Table = "tracker_files_never"
	if got := faults(absent, columns, leading); len(got) == 0 {
		t.Error("a declaration of a table the schema lacks drew no fault")
	}
	for _, s := range []objstore.Standing{objstore.Retired, objstore.Derived, objstore.Expendable} {
		unowed := worklet.FileObjectReferences
		unowed.Standing = s
		if got := faults(unowed, columns, leading); len(got) != 0 {
			t.Errorf("a %s declaration of an indexed table drew %q; a standing is not a fault", s, got)
		}
	}

	declared := map[string]bool{}
	required := 0
	for _, ref := range references.All {
		declared[ref.Table] = true
		if ref.Standing == objstore.Required {
			required++
		}
		for _, fault := range faults(ref, columns, leading) {
			t.Error(fault)
		}
	}
	t.Logf("%d declared tables, %d of them required", len(references.All), required)
	for table, have := range columns {
		if strings.HasPrefix(table, "sqlite_") {
			continue
		}
		if slices.Contains(have, references.ObjectColumn) && !declared[table] {
			t.Errorf("%s has an %q column and is not in references.All — the collector "+
				"reads its objects as unreferenced and deletes them a day after they "+
				"are written", table, references.ObjectColumn)
		}
	}
}

// EVERY REQUIRED TABLE SAYS HOW ITS LOG NAMES OBJECTS (ADR-0082). A backup
// restores its store copy and replays the declaring domain's log from the
// copy's position — and a newer build applies what the copy's applier deferred
// — so it owes every object a record of either names, and it learns how a
// record names one only from the declaration: the log's stream, the deferred
// records' table, and the domain's own reader of one record. A Required table
// missing any of them is one whose files written during a backup no backup
// carries. The deferred table is held to the schema too: one the replicated
// estate does not have, or one without the framework's position and payload,
// is a backup refused at its first read of it.
func TestEveryRequiredTableSaysHowItsLogNamesObjects(t *testing.T) {
	t.Parallel()
	columns, _ := schema(t)

	// CONTROLS: each half missing is refused, naming it — and a retired,
	// derived or expendable table, which no backup carries, needs none.
	for name, broken := range map[string]func(*objstore.ReferenceTable){
		"Log":      func(r *objstore.ReferenceTable) { r.Log = "" },
		"Deferred": func(r *objstore.ReferenceTable) { r.Deferred = "" },
		"Records":  func(r *objstore.ReferenceTable) { r.Records = nil },
	} {
		ref := worklet.FileObjectReferences
		broken(&ref)
		if err := ref.ValidateLog(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("a Required declaration with no %s drew %v; want it refused naming it", name, err)
		}
	}
	for _, s := range []objstore.Standing{objstore.Retired, objstore.Derived, objstore.Expendable} {
		unowed := worklet.FileObjectReferences
		unowed.Standing, unowed.Log, unowed.Deferred, unowed.Records = s, "", "", nil
		if err := unowed.ValidateLog(); err != nil {
			t.Errorf("a %s declaration naming no log was refused: %v", s, err)
		}
	}

	for _, ref := range references.All {
		if err := ref.ValidateLog(); err != nil {
			t.Error(err)
			continue
		}
		if ref.Standing != objstore.Required {
			continue
		}
		have := columns[ref.Deferred]
		if !slices.Contains(have, "position") || !slices.Contains(have, "payload") {
			t.Errorf("%s names %s as the records its log deferred, and the replicated "+
				"schema holds no such table with a position and a payload (%v)",
				ref.Table, ref.Deferred, have)
		}
	}
}

// standing is the standing one declaration states, as reviewed here, and why
// it has it.
type standing struct {
	is     objstore.Standing
	reason string
}

// standings is every declaration in references.All, keyed by its table: the
// standing it states and the reason it has that one — the one place a table's
// standing is a reviewed decision rather than a field its author filled in.
// TWO-SIDED, as [retirements] is: a declaration with no row fails, and so does
// a row no declaration matches.
var standings = map[string]standing{
	"tracker_files": {objstore.Required,
		"a project's file: bytes a person or a seat wrote, which nothing builds again"},
	"code_packs": {objstore.Required,
		"a repository's history: the pack bundle a push stored, which every Gitlet node's copy is built from"},
	"code_packs_retired": {objstore.Retired,
		"a pack a compaction replaced: nothing new reads it, and a read that began on it gets its grace before the row is swept"},
	"code_layer_parts": {objstore.Derived,
		"a published multi-pack-index layer's bytes: any Gitlet node builds the layer again from the repository's packs, and one it cannot fetch it does without"},
	"code_check_logs": {objstore.Required,
		"a failed check's log, which a reader of the failure is sent to and nothing builds again — the run is gone"},
	"artifact_objects": {objstore.Required,
		"an artifact version's file, which a retained version serves"},
	"artifact_assets": {objstore.Required,
		"an artifact's live asset, a file somebody added to it"},
	"artifact_brand_files": {objstore.Required,
		"the adopted brand's stylesheet, logos and faces, which a version that pinned it serves"},
	"module_packages": {objstore.Required,
		"a module's package, which the company's settings pin and its registry may no longer hold"},
	"assistant_files": {objstore.Required,
		"an image a person attached to a question or a file a run delivered to them, which nothing builds again"},
	"executor_sessions": {objstore.Required,
		"a seat's executor session, the harness's own transcript its next turn continues, which nothing builds again — the run that wrote it is gone"},
	"executor_session_media": {objstore.Required,
		"a large payload of a seat's executor session, kept apart and spliced back into it on every read, which nothing builds again"},
	"executor_session_summaries": {objstore.Required,
		"a session's newest compaction summary, the harness's own account a run that cannot continue the session starts from, which nothing builds again once its box is gone"},
	"executor_harness_files": {objstore.Required,
		"a seat's harness memory, skill or instruction file, what the seat learned across its turns, which nothing builds again"},
	"email_messages": {objstore.Required,
		"what an email of an agent's says, as it came or as it left, which nothing builds again: the other side was told that it was taken, or has it"},
	"executor_box_archives": {objstore.Expendable,
		"a box sealed for its conversation's next turn: the environment a session ran in, which that turn goes on without in a new box, told why"},
}

// standingFaults is everything wrong with how declared's standings are
// reviewed in reviewed, as messages naming the table: a declaration that does
// not validate, one with no row, one whose standing is not its row's, a row
// that gives no reason, and a row no declaration matches.
func standingFaults(declared []objstore.ReferenceTable, reviewed map[string]standing) []string {
	var out []string
	seen := map[string]bool{}
	for _, ref := range declared {
		seen[ref.Table] = true
		if err := ref.Validate(); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", ref.Table, err))
			continue
		}
		r, ok := reviewed[ref.Table]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s is declared %s and has no row in standings "+
				"(internal/objstore/references/references_test.go) — a standing is a reviewed "+
				"decision (ADR-0081): add the table, the standing it states and why", ref.Table,
				ref.Standing))
		case r.is != ref.Standing:
			out = append(out, fmt.Sprintf("%s is declared %s and reviewed as %s (%s) — a "+
				"standing changed is a promise changed: review the row with the declaration",
				ref.Table, ref.Standing, r.is, r.reason))
		case strings.TrimSpace(r.reason) == "":
			out = append(out, fmt.Sprintf("%s is reviewed as %s and gives no reason — the "+
				"reason is what a reviewer of the standing reads", ref.Table, r.is))
		}
	}
	for table := range reviewed {
		if !seen[table] {
			out = append(out, fmt.Sprintf("standings reviews %s, which references.All does not "+
				"declare — a stale row vouches for nothing", table))
		}
	}
	slices.Sort(out)
	return out
}

// EVERY DECLARATION STATES ITS STANDING, AND THE STANDING IS A REVIEWED
// DECISION (ADR-0081). Validate refuses a declaration that states none, but
// any of the three passes it, and each is a different promise: a Required
// table's objects are audited and carried by every backup, a Retired one's are
// kept for its domain's grace and then let go, and a Derived one's are kept
// while named and never audited or carried, because the engine builds them
// again. Each wrong one is silent: a live table declared derived is audited by
// nobody and in no backup, a rebuildable one declared required pages somebody
// about a loss nobody has to repair, and a retired one declared derived lets
// its object go under a reader still fetching it. So every entry of the list
// is held to a row naming its standing and why, and a new declaration lands
// with its row.
func TestEveryDeclarationStatesItsStanding(t *testing.T) {
	t.Parallel()
	// CONTROLS FIRST, for TestEveryTableThatNamesAnObjectIsDeclared's reason:
	// every way a review can be wrong draws a fault naming it, and a sound one
	// draws none.
	file := worklet.FileObjectReferences
	asDerived := file
	asDerived.Standing = objstore.Derived
	unstated := file
	unstated.Standing = ""
	reviewed := map[string]standing{file.Table: {objstore.Required, "a project's file"}}
	for _, c := range []struct {
		name     string
		declared []objstore.ReferenceTable
		reviewed map[string]standing
		want     string // a fault naming this, or "" for none
	}{
		{"a declaration nobody reviewed", []objstore.ReferenceTable{file}, nil, "no row in standings"},
		{"a row nothing declares", nil, reviewed, "stale"},
		{"a standing its row does not hold", []objstore.ReferenceTable{asDerived}, reviewed,
			"declared derived and reviewed as required"},
		{"a row that gives no reason", []objstore.ReferenceTable{file},
			map[string]standing{file.Table: {objstore.Required, " "}}, "gives no reason"},
		{"a declaration stating no standing", []objstore.ReferenceTable{unstated}, reviewed, "Standing"},
		{"a sound review", []objstore.ReferenceTable{file}, reviewed, ""},
	} {
		got := standingFaults(c.declared, c.reviewed)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s drew %q; want no fault", c.name, got)
		case c.want != "" && !strings.Contains(strings.Join(got, "\n"), c.want):
			t.Errorf("%s drew %q; want a fault naming %q", c.name, got, c.want)
		}
	}

	for _, fault := range standingFaults(references.All, standings) {
		t.Error(fault)
	}
	t.Logf("%d declarations reviewed", len(standings))
}

// twoClocks is the most the clocks of two machines may disagree by while no
// node raises `clock_skew`: each within objstore.AssumedClockSkew of the
// fleet's clock, the median of the data nodes' clocks, so the two within twice
// it — the reading every inequality here compares two machines' clocks under
// (see objstore.AssumedClockSkew).
const twoClocks = 2 * objstore.AssumedClockSkew

// A HOLD RECORD COVERS EVERY PASS IN FLIGHT (M3-O61). A hold on a seat's
// scratch repository is RECORDED only where it has been idle
// gitlet.HoldRecordAfter or more (holding node's clock); under that it stays
// in memory or on the run row, which the code-retention pass reads only AFTER
// fixing its cutoff. Safe only while the threshold plus the two clocks'
// disagreement stays under the shortest idle time a company may set
// (config.CodeScratchIdleDaysFloor days), else a pass could expire a
// repository a turn just named. A SEAT'S BRANCH likewise (M3-O64): against
// gitlet.RefExpiry, with gitlet.RefHoldRecordAfter.
//
// Mutations: HoldRecordAfter at 23 h — red; RefHoldRecordAfter at RefExpiry
// less one hour — red.
func TestAHoldRecordCoversEveryPassInFlight(t *testing.T) {
	t.Parallel()
	shortest := 24 * time.Hour * time.Duration(config.CodeScratchIdleDaysFloor)
	if reach := gitlet.HoldRecordAfter + twoClocks; reach > shortest {
		t.Errorf("an unrecorded hold may be taken on a repository idle up to %v (gitlet.HoldRecordAfter) by a "+
			"clock up to %v (twice objstore.AssumedClockSkew) off the pass's, %v in all, past the shortest "+
			"idle time a pass expires at (%v): a pass in flight could expire a repository a turn holds",
			gitlet.HoldRecordAfter, twoClocks, reach, shortest)
	}
	if reach := gitlet.RefHoldRecordAfter + twoClocks; reach > gitlet.RefExpiry {
		t.Errorf("an unrecorded hold may be taken on a seat's branch unset up to %v (gitlet.RefHoldRecordAfter) "+
			"by a clock up to %v (twice objstore.AssumedClockSkew) off the pass's, %v in all, past the idle "+
			"window it is defined from (gitlet.RefExpiry, %v): a deletion listed in flight could take a branch a "+
			"turn holds", gitlet.RefHoldRecordAfter, twoClocks, reach, gitlet.RefExpiry)
	}
}

// THE GRACE OUTLASTS THE LONGEST AN UPLOAD CAN GO UNRECORDED — ADR-0027's
// inequalities, pinned here because this package can import every constant.
//
// A key may be named by a write decided up to objstore.RecordWithin after it
// was minted; the collector deletes it only once minted over
// collect.PendingGrace ago. So the grace must exceed the bound by more than
// two nodes' clocks can disagree (twice objstore.AssumedClockSkew), and the
// bound must outlast the slowest upload at objstore.MiBPace: each declaring
// domain's largest (worklet, Gitlet's pack, layer part and check log,
// artifacts, wire files, a sealed session, a capture's session and media).
// Controls: a grace past the bound by one node's skew, not two, is refused.
func TestTheGraceOutlastsTheLongestUnrecordedUpload(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		grace time.Duration
		fault bool
	}{
		{"a grace past the bound and two nodes' skew", objstore.RecordWithin + twoClocks + time.Minute, false},
		{"a grace at the bound and two nodes' skew", objstore.RecordWithin + twoClocks, true},
		{"a grace past the bound and one node's skew, not two",
			objstore.RecordWithin + objstore.AssumedClockSkew + time.Minute, true},
	} {
		if got := uploadFault(objstore.RecordWithin, c.grace); (got != "") != c.fault {
			t.Errorf("%s drew %q; want a fault: %v", c.name, got, c.fault)
		}
	}
	if fault := uploadFault(objstore.RecordWithin, collect.PendingGrace); fault != "" {
		t.Error(fault)
	}
	for _, largest := range []struct {
		name  string
		bytes int64
		// objects is how many objects the upload is, each paced for the
		// mebibyte it begins: one more pace for each past the first.
		objects int64
	}{
		{"worklet.MaxFileBytes", worklet.MaxFileBytes, 1},
		{"gitlet.MaxPackBytes", gitlet.MaxPackBytes, 1},
		{"gitlet.LayerPartBytes", gitlet.LayerPartBytes, 1},
		{"gitlet.MaxCheckLogBytes", gitlet.MaxCheckLogBytes, 1},
		{"artifacts.MaxTextFileBytes", artifacts.MaxTextFileBytes, 1},
		{"wire.FileMaxBytes", wire.FileMaxBytes, 1},
		// A SESSION ON ITS SEALED BYTES: what a capture uploads is the
		// archive sealed, and its key is minted before the first byte, so
		// the whole upload has to land inside the bound too.
		{"executorkeep.SealedMaxBytes", executorkeep.SealedMaxBytes, 1},
		// AND WITH ITS MEDIA, uploaded one after another under keys minted
		// before the first went: the session and every media object one
		// capture names.
		{"executorkeep.KeptSealedMaxBytes", executorkeep.KeptSealedMaxBytes, 1 + executorkeep.MediaMaxCount},
		// A WRITE OF A SEAT'S HARNESS FILES, over every plan it makes: what
		// the writer counts to, three sets' files and three sets' text; and the
		// set's stores at their bound together, once, since the capture seals
		// them before any plan and none uploads one again.
		{"executordomain.HarnessWriteSealedMaxBytes", executordomain.HarnessWriteSealedMaxBytes,
			executordomain.HarnessWriteMaxObjects},
		// A SEALED BOX, streamed as it is made under a key minted first.
		{"executorkeep.BoxArchiveMaxBytes", executorkeep.BoxArchiveMaxBytes, 1},
	} {
		slowest := objstore.PaceFor(largest.bytes) + time.Duration(largest.objects-1)*objstore.MiBPace
		if slowest >= objstore.RecordWithin {
			t.Errorf("%d objects of %s (%d bytes) take %v to upload at the pacing floor, "+
				"and a write may name a key only %v after it was minted", largest.objects, largest.name,
				largest.bytes, slowest, objstore.RecordWithin)
		}
		t.Logf("the slowest legal upload of %s takes %v of the %v a write may name its "+
			"key in, and the grace leaves %v for the clocks to disagree by, against "+
			"the %v they may", largest.name, slowest, objstore.RecordWithin,
			collect.PendingGrace-objstore.RecordWithin, twoClocks)
	}
}

// uploadFault is what is wrong with a collector's grace against the bound on
// the write that names a key, or "" when the grace outlasts the bound by more
// than two nodes' clocks may disagree.
func uploadFault(recordWithin, grace time.Duration) string {
	if recordWithin+twoClocks < grace {
		return ""
	}
	return fmt.Sprintf("RecordWithin (%v) and the %v two nodes' clocks may disagree by "+
		"(twice objstore.AssumedClockSkew) reach the collector's grace (%v): a write may "+
		"name a key the collector deletes", recordWithin, twoClocks, grace)
}

// retirement is what a RETIRED declaration owes (ADR-0081), reviewed here,
// beside the gate that holds it: a retired table nobody sweeps keeps its
// objects for ever, and one whose grace is shorter than the longest read of
// what its rows name deletes the object under that read. Each field is the
// declaring domain's own constant, never a copy of one, so the inequality the
// gate checks is the one the domain runs.
type retirement struct {
	// grace is how long the domain keeps a retired row — the whole time the
	// row keeps its object from collection.
	grace time.Duration

	// largest is the largest object a row of the table can name, which
	// bounds the longest read the grace has to outlast.
	largest int64

	// sweep is what deletes a retired row once its grace has passed: a job
	// of the engine's maintenance worker, as its sweep list
	// (internal/engine.TestTheEngineSweepsEveryShortHorizonTable) names it,
	// or a duty whose records delete the rows, as the duty's own engine test
	// holds it — a record-driven sweep is no job of that worker, and that
	// list asserts the worker's jobs exactly.
	sweep string
}

// retirements is every RETIRED declaration in references.All, keyed by its
// table: the one place a retirement's grace and sweep are reviewed.
//
// The gate is two-sided, as skipgate's Always entries are: a retired
// declaration with no entry here fails, and so does an entry no retired
// declaration matches, so the list can be neither short nor stale.
var retirements = map[string]retirement{
	// GITLET'S RETIRED PACKS: a day, over the 21 h 21 min a clone of
	// the largest bundle a row can name may read it (ADR-0090), removed by
	// the code-retention duty's retire_sweep records and held to that by
	// internal/engine.TestARetirementIsSweptByARecordTheEngineRuns.
	gitlet.RetiredPackReferences.Table: {grace: gitlet.RetireGrace, largest: gitlet.MaxPackBytes,
		sweep: "the code-retention duty's retire_sweep records (gitlet.Store.RetireSweep)"},
}

// retirementFaults is everything wrong with how declared's RETIRED tables are
// reviewed in reviewed, as messages naming the table: a retired table with no
// entry, an entry for a table that is not declared retired, and an entry whose
// sweep is unnamed, whose largest object is unstated or whose grace does not
// outlast the longest read of that object by more than the clocks stamping
// and sweeping the row can disagree.
//
// TWO MACHINES' CLOCKS, never one's against a reference: the stamping broker
// member and the sweeping node are each held by `clock_skew` to
// objstore.AssumedClockSkew of the fleet's clock (the data nodes' median).
func retirementFaults(declared []objstore.ReferenceTable, reviewed map[string]retirement) []string {
	var out []string
	retired := map[string]bool{}
	for _, ref := range declared {
		if ref.Standing != objstore.Retired {
			continue
		}
		retired[ref.Table] = true
		r, ok := reviewed[ref.Table]
		if !ok {
			out = append(out, fmt.Sprintf("%s is declared objstore.Retired and has no entry in "+
				"retirements (internal/objstore/references/references_test.go) — ADR-0081 holds "+
				"a retired table to a sweep that deletes its rows and a grace that outlasts the "+
				"longest read of what they name: add its domain's grace, the largest object a "+
				"row names and what sweeps the rows — a maintenance job, listed in "+
				"internal/engine.TestTheEngineSweepsEveryShortHorizonTable, or the duty whose "+
				"records delete them, held by an engine test of its own that the duty the "+
				"engine runs publishes them", ref.Table))
			continue
		}
		if strings.TrimSpace(r.sweep) == "" {
			out = append(out, fmt.Sprintf("%s is retired and names no job that sweeps its rows — "+
				"a retired row nobody deletes keeps its object for ever (ADR-0081)", ref.Table))
		}
		if r.largest <= 0 {
			out = append(out, fmt.Sprintf("%s is retired and states no largest object (%d bytes), "+
				"so nothing bounds the read its grace must outlast (ADR-0081)", ref.Table, r.largest))
			continue
		}
		if longest := objstore.ReadBudget(r.largest); r.grace <= longest+twoClocks {
			out = append(out, fmt.Sprintf("%s keeps a retired row for %v, and a read of its "+
				"largest object (%d bytes) may take objstore.ReadBudget = %v, plus a clock skew "+
				"of up to %v (twice objstore.AssumedClockSkew) between the broker stamping the "+
				"row and the node sweeping it — the object can be deleted under a read still "+
				"fetching it (ADR-0081)", ref.Table, r.grace, r.largest, longest, twoClocks))
		}
	}
	for table := range reviewed {
		if !retired[table] {
			out = append(out, fmt.Sprintf("retirements reviews %s, which no declaration in "+
				"references.All retires — a stale entry vouches for nothing", table))
		}
	}
	slices.Sort(out)
	return out
}

// A RETIRED TABLE IS SWEPT, AND OUTLIVES ITS LONGEST READ — the two
// obligations ADR-0081 places on a retired declaration: a retired row nobody
// deletes keeps its object for ever, and one deleted before the longest read
// of its object ends deletes the object under that read.
//
// Gitlet's retired packs are measured here: gitlet.RetireGrace (24 h) against
// objstore.ReadBudget(gitlet.MaxPackBytes) (21 h 21 min) plus twice
// objstore.AssumedClockSkew (2 h), leaving 39 min. The controls show the gate
// fires on a retired declaration with no reviewed entry and on every way an
// entry can be wrong (one machine's skew past the longest read included),
// whatever the shipped list holds.
func TestARetiredTableIsSweptAndOutlivesItsLongestRead(t *testing.T) {
	t.Parallel()
	retired := worklet.FileObjectReferences
	retired.Table, retired.Standing = "test_retired_objects", objstore.Retired
	// A DERIVED TABLE OWES NO ENTRY: no grace protects a reader of a
	// derived object, since its domain owes every reader a way on without it.
	derived := retired
	derived.Table, derived.Standing = "test_derived_objects", objstore.Derived
	longest := objstore.ReadBudget(worklet.MaxFileBytes)
	sound := retirement{grace: longest + twoClocks + time.Minute,
		largest: worklet.MaxFileBytes, sweep: "test_retired_objects"}
	with := func(edit func(*retirement)) map[string]retirement {
		r := sound
		edit(&r)
		return map[string]retirement{retired.Table: r}
	}
	for _, c := range []struct {
		name     string
		declared []objstore.ReferenceTable
		reviewed map[string]retirement
		want     string // a fault naming this, or "" for none
	}{
		{"a retired table nobody reviewed", []objstore.ReferenceTable{retired}, nil, "no entry in retirements"},
		{"an entry nothing retires", []objstore.ReferenceTable{worklet.FileObjectReferences},
			with(func(*retirement) {}), "stale"},
		{"a required table reviewed as retired",
			[]objstore.ReferenceTable{worklet.FileObjectReferences},
			map[string]retirement{worklet.FileObjectReferences.Table: sound}, "stale"},
		{"a retirement nothing sweeps", []objstore.ReferenceTable{retired},
			with(func(r *retirement) { r.sweep = " " }), "sweeps its rows"},
		{"a retirement stating no largest object", []objstore.ReferenceTable{retired},
			with(func(r *retirement) { r.largest = 0 }), "largest object"},
		{"a grace the longest read outlasts", []objstore.ReferenceTable{retired},
			with(func(r *retirement) { r.grace = longest }), "ReadBudget"},
		{"a grace the clocks can eat", []objstore.ReferenceTable{retired},
			with(func(r *retirement) { r.grace = longest + twoClocks }), "clock skew"},
		// ONE MACHINE'S SKEW IS NOT THE BOUND: the broker that stamped the
		// row and the node sweeping it are two clocks, each held to the
		// assumed skew of a third.
		{"a grace past one clock's skew and not two machines'", []objstore.ReferenceTable{retired},
			with(func(r *retirement) { r.grace = longest + objstore.AssumedClockSkew + time.Minute }),
			"clock skew"},
		{"a sound retirement", []objstore.ReferenceTable{retired}, with(func(*retirement) {}), ""},
		{"a derived table, which owes no grace", []objstore.ReferenceTable{derived}, nil, ""},
		{"a derived table reviewed as retired",
			[]objstore.ReferenceTable{derived},
			map[string]retirement{derived.Table: sound}, "stale"},
	} {
		got := retirementFaults(c.declared, c.reviewed)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s drew %q; want no fault", c.name, got)
		case c.want != "" && !strings.Contains(strings.Join(got, "\n"), c.want):
			t.Errorf("%s drew %q; want a fault naming %q", c.name, got, c.want)
		}
	}

	for _, fault := range retirementFaults(references.All, retirements) {
		t.Error(fault)
	}
	for table, r := range retirements {
		longest := objstore.ReadBudget(r.largest)
		t.Logf("%s keeps a retired row %v: the longest read of its largest object takes %v, "+
			"and with the %v two machines' clocks may disagree by that leaves %v", table,
			r.grace, longest, twoClocks, r.grace-longest-twoClocks)
	}
}

// THE STORAGE COUNT RUNS ON THE SCHEMA A NODE RUNS: each domain's required
// tables, counted together as the count reads them (collect's Stored),
// answer their numbers on the freshly migrated estate, and none of a retired or
// derived table is counted, since the company is not owed those objects.
//
// Mutation: name a size column a table lacks, or count a retired table, and
// this names it.
func TestTheStorageCountRunsOnTheReplicatedSchema(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	byDomain := map[string][]objstore.ReferenceTable{}
	for _, ref := range references.All {
		if ref.Standing == objstore.Required {
			byDomain[ref.Domain] = append(byDomain[ref.Domain], ref)
		}
	}
	if len(byDomain) < 3 {
		t.Fatalf("premise: %d domains hold required tables", len(byDomain))
	}
	for domain, tables := range byDomain {
		query, err := objstore.Stored(tables)
		if err != nil {
			t.Fatalf("%s: %v", domain, err)
		}
		for _, ref := range references.All {
			if ref.Standing != objstore.Required && strings.Contains(query, " FROM "+ref.Table+" ") {
				t.Errorf("%s's count reads %s, whose objects the company is not owed", domain, ref.Table)
			}
		}
		var n objstore.Amount
		err = storetest.ReplicatedDB(t, db.Replicated()).Read(t.Context(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(t.Context(), query).Scan(&n.Objects, &n.Bytes)
		})
		if err != nil || n != (objstore.Amount{}) {
			t.Errorf("%s's count on an empty estate = %+v, %v; want none", domain, n, err)
		}
	}
}
