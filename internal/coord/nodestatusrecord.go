package coord

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A node's STATUS RECORD: what it says of its MCP servers, models, runners and
// infra, read by the whole fleet (company-wide, current value only: a model's
// sit-out on one node decides another node's retry).
//
// Not on the presence lease, which is rewritten every beat and held to
// [MaxLeaseMetaBytes]; these rows grow with the configuration. A loop of its
// own writes them, each a key of its own (nodestatusrows.go), on change and
// at least every [ReconcileInterval]. The bucket's age is [StatusFreshness],
// so a dead node's rows age out with no sweep (ADR-0142). A record counts
// only at its writer's presence epoch ([LiveNodeStatuses], like
// [LiveMCPListings]), so an earlier incarnation is never drawn.

// NodeStatusRecord is one node's status record: the rows it reports of itself
// beside its presence, under the presence epoch it wrote them at.
//
// It carries no struct tags: the wire shape is [NodeStatusRecord.Rows] and
// [AssembleNodeStatusRecords], written by hand over the row encoders, so a key
// this build does not know is ignored rather than refused, for the reason
// [StatusFromMeta] gives. A listing fills only the parts its reader asked for
// ([NodeStatusRead]): MCP, Models, Growth, Machine, BoxPods, Errors, Alarms, Mail and Clock are nil
// where not read.
type NodeStatusRecord struct {
	// Node is the node the record describes. A store files every row under
	// it and stamps it from the key, so a node can describe only itself.
	Node string

	// Epoch is the presence epoch the node held when it wrote its own row,
	// which a reader counts it at ([LiveNodeStatuses]) and every other row
	// only at ([AssembleNodeStatusRecords]).
	Epoch int64

	// At is when the node wrote it, on its own clock.
	At time.Time

	// MCP is what this node's MCP servers did when it last started them,
	// one row per configured server. Nil is "this node started none".
	MCP []MCPServerStatus

	// Models is what this node knows about each configured model entry,
	// one row per entry of its ACTIVE revision ([ModelStatus]). Nil is
	// "this node runs none".
	//
	// Each node's own: a model's sit-out, its last answer and its last
	// refusal are its node's (a node's process meets the vendor's limit,
	// and its memory keeps the window), and the Models page reading one
	// listing of the records answers for the fleet without asking each
	// node in turn. A node with no record counted is a column of its own
	// on that page, never a row of zeros.
	Models []ModelStatus

	// Runners is whether each executor cell can start a box on this node,
	// as its runner probe last found it. Nil is a node that has not probed
	// (one that runs no executor, or one still booting).
	Runners *RunnerStatus

	// Infra is what this node says of what it runs on ([NodeInfra]), read
	// once from its own file at boot. The zero value says nothing.
	Infra NodeInfra

	// ResumesBlocked is the runs of seats this node holds whose executor's
	// job finished and whose last resume here failed on a condition only an
	// operator clears ([ResumesBlocked]). Nil is a node holding no such run,
	// or one that does not say: one running no executor, or a build from
	// before it. ON THE RECORD, since a satellite holding the seat judges
	// only what it measures of itself; the count and the longest-waiting run, never how long it has
	// waited (the package doc's "A node's runs waiting for an operator").
	ResumesBlocked *ResumesBlocked

	// HarnessReads is which harness memory that waits this node can open. Nil
	// is a node not saying. ON THE RECORD, since any node may be the one that
	// ends what no node can open, and only a node knows its own ring.
	HarnessReads *HarnessReads

	// Backups is where this node's own backup schedule stands
	// ([BackupSchedule]). Nil is a node that runs none (its Tier A leaves
	// backups to somebody else, or it holds no company data), or one that does
	// not say.
	Backups *BackupSchedule

	// Clock is this node's clock where an app of the company's refuses what the node
	// signs with its time ([RefusedClock]), read by every node's platform notices
	// (internal/notice). Nil is a node none refuses. ON THE RECORD because each node
	// signs by its own clock.
	Clock *RefusedClock

	// Growth is what this node's growth products met at their vendors that an
	// administrator must act on (internal/growth's Signals), read by every
	// node's platform notices (internal/notice). Nil is a node that met
	// nothing, or one that does not say. ON THE RECORD because only the node
	// whose process met the vendor knows, and its clock is its own.
	Growth *GrowthSignals

	// Machine is what this node's machine is doing, as its meter last read it
	// (internal/machine): its processors, memory, volumes and network. Nil is a
	// node that has not read it yet, or one that does not say. ON THE RECORD
	// because a node's kernel answers that node alone.
	Machine *machine.Reading

	// BoxPods is what the company's boxes on Kubernetes use together, as this node
	// last counted them, nil on every node but the one that does. ON THE RECORD so
	// that it goes with the node: one that dies or gives the duty up leaves no
	// reading behind for a reader to take for now's.
	BoxPods *BoxPods

	// Errors is what this node logged at error within the last hour, by name
	// (internal/errorcount), at most [MaxNodeErrors] of them. Nil is a node that logged
	// none. ON THE RECORD because a node's log is its own, and what keeps going wrong is
	// judged over the fleet's (internal/advisor).
	Errors []NodeError

	// Alarms is the company's alarms as this node's table judges them, at most
	// [MaxAlarmRuns] of them. Nil is a node that has judged none: one without `data`, or one
	// whose table has not run yet. ON THE RECORD, each by name, since the list grows with
	// the configuration.
	Alarms *AlarmRuns

	// Mail is this node's part in the company's email. Every node of a build that knows
	// email says it, so nil is a build that doesn't, which carries nothing of it. ON THE
	// RECORD, since a mail server opens only while every node's says it may.
	Mail *MailStatus
}

// NodeError is one name a node logged at error within the last hour, and how often.
type NodeError struct {
	// Name is the line's fixed name, and Component the subsystem that logged it.
	Name, Component string
	// Lines is how many came within the hour.
	Lines int
	// Since is the first line that no hour without one lies after, and Last the newest:
	// the writer's clock, shown only, never judged.
	Since, Last time.Time
	// Recurring is the node's own word that it keeps coming back.
	Recurring bool
	// Said is the newest line's own words, redacted. They can quote whoever answered.
	Said string
}

// Bounds on a node's errors. MaxNodeErrors names at once is one cause that many
// subsystems met, and its first sixteen say so as well as all of them. A name is at most
// MaxErrorNameBytes where it is counted (internal/errorcount); a subsystem's is cut to it.
// MaxErrorSaidBytes bounds the words as [MaxMCPErrorBytes] does a server's. At their
// widest they store 12,904 bytes.
const (
	MaxNodeErrors     = 16
	MaxErrorNameBytes = 64
	MaxErrorSaidBytes = 512
)

// errorsMeta is a node's errors as their row, nil where it logged none.
func errorsMeta(errs []NodeError) map[string]any {
	if len(errs) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, min(len(errs), MaxNodeErrors))
	for _, e := range errs[:min(len(errs), MaxNodeErrors)] {
		out = append(out, map[string]any{"name": fitBytes(e.Name, MaxErrorNameBytes),
			"component": fitBytes(e.Component, MaxErrorNameBytes), "lines": e.Lines,
			"since": stamp(e.Since), "last": stamp(e.Last), "recurring": e.Recurring,
			"said": fitWithin(e.Said, MaxErrorSaidBytes)})
	}
	return map[string]any{"errors": out}
}

// errorsFromMeta reads a node's error row, nil where it names none: one with no name or
// counting no line, which no build writes, is dropped, and the list is read to its bound.
func errorsFromMeta(row map[string]any) []NodeError {
	var out []NodeError
	for _, item := range listFromMeta(row["errors"]) {
		m, ok := item.(map[string]any)
		e := NodeError{Name: textcut.Bytes(stringFromMeta(m["name"]), MaxErrorNameBytes),
			Component: textcut.Bytes(stringFromMeta(m["component"]), MaxErrorNameBytes),
			Lines:     intFromMeta(m["lines"]), Since: instant(m["since"]), Last: instant(m["last"]),
			Said: textcut.Within(stringFromMeta(m["said"]), MaxErrorSaidBytes)}
		e.Recurring, _ = m["recurring"].(bool)
		if !ok || e.Name == "" || e.Lines <= 0 || len(out) == MaxNodeErrors {
			continue
		}
		out = append(out, e)
	}
	return out
}

// Bounds on a machine's row. MaxMachineVolumes is past what a node writes to,
// one volume for each of [machine.Holdings] at most, and MaxMachineNameBytes
// holds a mount's path or a system's name: a longer one is cut, never the row
// refused. Of the boxes the row keeps the MaxMachineBoxes that hold the most
// memory, whatever they are counted beside them, and cuts nothing a node writes
// of one: MaxMachineBoxNameBytes is the longest an agent's handle and a check's
// name may be, and MaxMachineBoxIDBytes holds a UUID, which a box's and a turn's
// ids are. At their widest they store 15,698 bytes.
const (
	MaxMachineVolumes      = 16
	MaxMachineNameBytes    = 256
	MaxMachineBoxes        = 16
	MaxMachineBoxNameBytes = 64
	MaxMachineBoxIDBytes   = 40
)

// fitMachine is m within its row's bounds.
func fitMachine(m machine.Reading) machine.Reading {
	m.Volumes = slices.Clone(m.Volumes[:min(len(m.Volumes), MaxMachineVolumes)])
	for i := range m.Volumes {
		m.Volumes[i].Mount = fitBytes(m.Volumes[i].Mount, MaxMachineNameBytes)
	}
	if m.Crewlet != nil {
		uses := *m.Crewlet
		uses.Boxes = slices.Clone(uses.Boxes[:min(len(uses.Boxes), MaxMachineBoxes)])
		for i := range uses.Boxes {
			b := &uses.Boxes[i]
			b.ID, b.TurnID = fitBytes(b.ID, MaxMachineBoxIDBytes), fitBytes(b.TurnID, MaxMachineBoxIDBytes)
			b.Agent, b.Check = fitBytes(b.Agent, MaxMachineBoxNameBytes), fitBytes(b.Check, MaxMachineBoxNameBytes)
		}
		m.Crewlet = &uses
	}
	m.System.OS = fitWithin(m.System.OS, MaxMachineNameBytes)
	m.System.Kernel = fitWithin(m.System.Kernel, MaxMachineNameBytes)
	return m
}

// GrowthSignals is a node's growth signals as its record carries them, at most
// [MaxGrowthSignals] of them.
type GrowthSignals struct {
	Deprecations []GrowthDeprecation
}

// GrowthDeprecation is a vendor saying the API version a product calls is
// deprecated, retiring on Retires (zero where it gave no date).
type GrowthDeprecation struct {
	Product, Version string
	Retires, Since   time.Time
}

// MaxGrowthSignals bounds [GrowthSignals] on the wire, and MaxGrowthSignalBytes
// each name in them: internal/growth's own bounds. A full list stores 7,726
// bytes at its widest, inside the growth row's [MaxNodeStatusRowBytes]; 69
// signals would not fit.
const (
	MaxGrowthSignals     = 32
	MaxGrowthSignalBytes = 64
)

// RefusedClock is a node's clock standing apart from an app's, which refuses for it what
// the node signs with its time.
type RefusedClock struct {
	// Connection is the company's connection to the app, bounded to
	// [MaxClockConnectionBytes].
	Connection string
	// Ahead is how far the node's clock is in front of the app's, below zero behind it,
	// to the second.
	Ahead time.Duration
	// Since is when the app first refused, on the node's own clock.
	Since time.Time
}

// MaxClockConnectionBytes bounds [RefusedClock.Connection] on the wire: 64, past the
// longest name a connection may have (40, internal/config).
const MaxClockConnectionBytes = 64

func refusedClockFromMeta(v any) *RefusedClock {
	row, ok := v.(map[string]any)
	connection := textcut.Within(stringFromMeta(row["connection"]), MaxClockConnectionBytes)
	if !ok || connection == "" {
		return nil
	}
	return &RefusedClock{Connection: connection, Since: instant(row["since"]),
		Ahead: time.Duration(intFromMeta(row["ahead_seconds"])) * time.Second}
}

// ResumesBlocked is what a node says of the runs of seats it holds whose
// executor's job finished and whose last resume there failed on a condition
// only an operator clears ([NodeStatusRecord.ResumesBlocked]):
// internal/sandbox's Coordinator.ResumesBlocked, as the record carries it.
type ResumesBlocked struct {
	// Runs is how many there are; at least one wherever the row says any.
	Runs int

	// Seat is the handle of the seat whose run has waited longest, bounded
	// to [iam.MaxLogin], the longest handle a chart may name; Kind the
	// condition its last resume failed on, one of internal/agent/builtin's
	// kinds, bounded to [MaxResumeBlockedKindBytes]; and Since when the first
	// such failure in a row was met, on the node's own clock.
	Seat  string
	Kind  string
	Since time.Time
}

// MaxResumeBlockedKindBytes bounds [ResumesBlocked.Kind] on the wire: 64
// bytes, past the longest kind internal/agent/builtin names (24), so a build
// that adds one travels whole and a value nothing names cannot grow the record.
const MaxResumeBlockedKindBytes = 64

// BackupSchedule is what a node says of its own backup schedule:
// internal/backupschedule's Status, in numbers and codes. NO ERROR'S TEXT, which
// names files and is the node's log's and its history's, but a bucket's
// ([BackupCopies.Failure]), which neither has.
type BackupSchedule struct {
	// Dir is where its backups go, on its own host, bounded to
	// [MaxBackupDirBytes], and Interval how old the newest may be before another
	// is taken.
	Dir      string
	Interval time.Duration

	// Kept is how many finished ones there are, Bytes what they take up and
	// Newest when the last of them began, zero where there is none.
	Kept   int
	Bytes  int64
	Newest time.Time

	// Next is when another may begin, and Taking when the one being written did,
	// zero while none is.
	Next, Taking time.Time

	// Owed is why the one that is due was not taken, one of
	// internal/backupschedule's reasons bounded to [MaxBackupOwedBytes], empty
	// where none is owed, and Since when that was first so. Needs and Free are the
	// bytes a disk without the room wanted and had, Needs zero where nobody could
	// say.
	Owed        string
	Since       time.Time
	Needs, Free int64

	Tests BackupTests

	// Copies is where their copies in a bucket stand, nil on a node that makes none.
	Copies *BackupCopies
}

// BackupTests is where a node's test restores of those backups stand:
// internal/backupschedule's TestStatus.
type BackupTests struct {
	// Passed is when the last one that passed ended, zero where none has, and
	// Refused when the backup began that the last one found no restore would take,
	// zero where it passed. InARow is how many in a row have come to that.
	Passed, Refused time.Time
	InARow          int

	// Since is when one was first due that has not passed, zero where none is, and
	// Owed why it could not be run, as [BackupSchedule.Owed] is, with the bytes the
	// disk wanted and had.
	Since       time.Time
	Owed        string
	Needs, Free int64

	// Unproven is the node's own word, on its own clock, that nothing shows its
	// backups would restore (TestStatus.Unproven). A reader goes by this: the
	// instants above are the writer's clock, shown only.
	Unproven bool
}

// BackupCopies is where a node's copies of those backups in a bucket stand:
// internal/backupschedule's CopyStatus.
type BackupCopies struct {
	// Where is the node's part of the bucket, bounded to [MaxBackupWhereBytes].
	Where string

	// Kept is how many finished ones are there, Newest when the backup began that the
	// last of them is of, zero where there is none, and Copying when the one on its way
	// there did, zero while none is.
	Kept            int
	Newest, Copying time.Time

	// Since is when the node first had a backup newer than any there, zero where it has
	// none, and Failure why the last try to copy it did not, bounded to
	// [MaxBackupCopyFailureBytes], empty where none has failed.
	Since   time.Time
	Failure string

	// Overdue is the node's own word, on its own clock, that one has waited too long
	// (CopyStatus.Overdue). A reader goes by this, as by [BackupTests.Unproven].
	Overdue bool
}

// MaxBackupWhereBytes bounds [BackupCopies.Where], S3's own bound on a key, and
// MaxBackupCopyFailureBytes [BackupCopies.Failure], as [MaxMCPErrorBytes] a server's.
const (
	MaxBackupWhereBytes       = 1024
	MaxBackupCopyFailureBytes = 512
)

// MaxBackupOwedBytes bounds [BackupSchedule.Owed] and [BackupTests.Owed] on the
// wire, past the longest reason this build names (8 bytes), so one a newer build
// adds travels whole.
const MaxBackupOwedBytes = 32

// meta is the tests' part of a schedule, nil where there is nothing to say of any.
func (t BackupTests) meta() map[string]any {
	out := map[string]any{}
	for key, at := range map[string]time.Time{"passed": t.Passed, "refused": t.Refused, "since": t.Since} {
		if !at.IsZero() {
			out[key] = stamp(at)
		}
	}
	if t.InARow != 0 {
		out["in_a_row"] = t.InARow
	}
	if t.Unproven {
		out["unproven"] = true
	}
	if t.Owed != "" {
		out["owed"] = map[string]any{"why": fitWithin(t.Owed, MaxBackupOwedBytes), "needs": t.Needs, "free": t.Free}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// backupTestsFromMeta reads what a schedule says of its tests, zero where it says
// nothing.
func backupTestsFromMeta(v any) BackupTests {
	row, _ := v.(map[string]any)
	t := BackupTests{Passed: instant(row["passed"]), Refused: instant(row["refused"]),
		InARow: intFromMeta(row["in_a_row"]), Since: instant(row["since"])}
	t.Unproven, _ = row["unproven"].(bool)
	if owed, ok := row["owed"].(map[string]any); ok {
		t.Owed = stringFromMeta(owed["why"])
		t.Needs, _ = int64FromMeta(owed["needs"])
		t.Free, _ = int64FromMeta(owed["free"])
	}
	return t
}

// meta is the copies' part of a schedule, nil where a node makes none.
func (c *BackupCopies) meta() map[string]any {
	if c == nil {
		return nil
	}
	out := map[string]any{"where": fitWithin(c.Where, MaxBackupWhereBytes), "kept": c.Kept}
	for key, at := range map[string]time.Time{"newest": c.Newest, "copying": c.Copying, "since": c.Since} {
		if !at.IsZero() {
			out[key] = stamp(at)
		}
	}
	if c.Failure != "" {
		out["failure"] = fitWithin(c.Failure, MaxBackupCopyFailureBytes)
	}
	if c.Overdue {
		out["overdue"] = true
	}
	return out
}

// backupCopiesFromMeta reads what a schedule says of its copies, nil where it says
// nothing.
func backupCopiesFromMeta(v any) *BackupCopies {
	row, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	c := &BackupCopies{Where: stringFromMeta(row["where"]), Kept: intFromMeta(row["kept"]),
		Newest: instant(row["newest"]), Copying: instant(row["copying"]), Since: instant(row["since"]),
		Failure: stringFromMeta(row["failure"])}
	c.Overdue, _ = row["overdue"].(bool)
	return c
}

// meta is the schedule's part of a node's own row, nil where there is none.
func (b *BackupSchedule) meta() map[string]any {
	if b == nil {
		return nil
	}
	out := map[string]any{
		"dir": fitWithin(b.Dir, MaxBackupDirBytes), "interval_ms": millisUp(b.Interval),
		"kept": b.Kept, "bytes": b.Bytes, "next": stamp(b.Next),
	}
	if !b.Newest.IsZero() {
		out["newest"] = stamp(b.Newest)
	}
	if !b.Taking.IsZero() {
		out["taking"] = stamp(b.Taking)
	}
	if b.Owed != "" {
		out["owed"] = map[string]any{"why": fitWithin(b.Owed, MaxBackupOwedBytes), "since": stamp(b.Since),
			"needs": b.Needs, "free": b.Free}
	}
	if tests := b.Tests.meta(); tests != nil {
		out["tests"] = tests
	}
	if copies := b.Copies.meta(); copies != nil {
		out["copies"] = copies
	}
	return out
}

// backupsFromMeta reads a node's schedule, nil where its row names none.
func backupsFromMeta(v any) *BackupSchedule {
	row, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	b := &BackupSchedule{Dir: stringFromMeta(row["dir"]), Interval: millis(row["interval_ms"]),
		Kept: intFromMeta(row["kept"]), Newest: instant(row["newest"]), Next: instant(row["next"]),
		Taking: instant(row["taking"]), Tests: backupTestsFromMeta(row["tests"]),
		Copies: backupCopiesFromMeta(row["copies"])}
	b.Bytes, _ = int64FromMeta(row["bytes"])
	if owed, ok := row["owed"].(map[string]any); ok {
		b.Owed, b.Since = stringFromMeta(owed["why"]), instant(owed["since"])
		b.Needs, _ = int64FromMeta(owed["needs"])
		b.Free, _ = int64FromMeta(owed["free"])
	}
	return b
}

// NodeStatusRecords is the fleet's status records, each node's filed as rows
// (nodestatusrows.go).
type NodeStatusRecords interface {
	// PutNodeStatusRow writes one row, replacing it, and refreshes its age,
	// UNLESS the key holds a row at a later epoch, which stands and is no
	// error: a node's keys are written by its incarnations, and an earlier
	// one's write still in flight never lands over a later one's. A row past
	// [MaxNodeStatusRowBytes] is refused as [ErrValueTooLarge].
	PutNodeStatusRow(ctx context.Context, row NodeStatusRow) error

	// RemoveNodeStatusRow removes one row where it was written at an epoch
	// no later than through, for [NodeStatusRecords.DeleteNodeStatus]'s
	// reason: a server or entry no longer configured, or growth signals
	// gone. A row that is not there is no error.
	RemoveNodeStatusRow(ctx context.Context, key NodeStatusRowKey, through int64) error

	// NodeStatusRecords is every node's record the store still holds,
	// ordered by node, each counted whole or not at all
	// ([AssembleNodeStatusRecords]), from its own row and the classes read
	// names, in one certified pass: an unreadable store is an error, never a
	// fleet that reports nothing. Readers count them through
	// [LiveNodeStatuses].
	NodeStatusRecords(ctx context.Context, read NodeStatusRead) ([]NodeStatusRecord, error)

	// DeleteNodeStatus removes every row of a node written at an epoch no
	// later than through, its own row first: a node that stops cleanly says
	// so rather than leaving its rows for the age to remove. A row that is
	// not there is no error, and neither is one written at a LATER epoch,
	// which is left as it stands.
	//
	// UP TO AN EPOCH, never whatever the key holds: presence epochs only
	// grow, so a row past through is a later incarnation's of the same
	// node id — one started before this one finished stopping — and removing
	// it would read that live node as not saying until its writer next
	// wrote. Through rather than at, so a stopping node also removes a row
	// whose write it saw fail that landed after all.
	DeleteNodeStatus(ctx context.Context, node string, through int64) error
}

// ErrNoNodeStatus is a status record a store cannot file: one naming no node,
// or no presence epoch it was written under.
var ErrNoNodeStatus = errors.New("coord: a node status record needs its node and its presence epoch")

// Check refuses a record a store cannot file ([ErrNoNodeStatus]).
func (r NodeStatusRecord) Check() error {
	if r.Node == "" || r.Epoch <= 0 {
		return fmt.Errorf("%w (node %q, epoch %d)", ErrNoNodeStatus, r.Node, r.Epoch)
	}
	return nil
}

// meta is the signals' row, bounded, each name fitted to [MaxGrowthSignalBytes]
// as stored, nil where they say nothing: absent reads as none.
func (g *GrowthSignals) meta() map[string]any {
	if g == nil || len(g.Deprecations) == 0 {
		return nil
	}
	deprecations := make([]map[string]any, 0, min(len(g.Deprecations), MaxGrowthSignals))
	for _, d := range g.Deprecations[:min(len(g.Deprecations), MaxGrowthSignals)] {
		row := map[string]any{"product": fitWithin(d.Product, MaxGrowthSignalBytes),
			"version": fitWithin(d.Version, MaxGrowthSignalBytes), "since": stamp(d.Since)}
		if !d.Retires.IsZero() {
			row["retires"] = stamp(d.Retires)
		}
		deprecations = append(deprecations, row)
	}
	return map[string]any{"deprecations": deprecations}
}

// growthFromMeta reads a node's growth row, nil where it carries none: a
// deprecation naming no product or no version is dropped, and the list is read
// to its bound.
func growthFromMeta(row map[string]any) *GrowthSignals {
	g := &GrowthSignals{}
	for _, item := range listFromMeta(row["deprecations"]) {
		m, ok := item.(map[string]any)
		product := textcut.Within(stringFromMeta(m["product"]), MaxGrowthSignalBytes)
		version := textcut.Within(stringFromMeta(m["version"]), MaxGrowthSignalBytes)
		if !ok || product == "" || version == "" || len(g.Deprecations) == MaxGrowthSignals {
			continue
		}
		g.Deprecations = append(g.Deprecations, GrowthDeprecation{Product: product, Version: version,
			Retires: instant(m["retires"]), Since: instant(m["since"])})
	}
	if len(g.Deprecations) == 0 {
		return nil
	}
	return g
}

// resumesBlockedFromMeta reads a record's runs waiting for an operator, nil
// where it names none: no row, one that is not a map, or one counting no run,
// which no build writes.
func resumesBlockedFromMeta(v any) *ResumesBlocked {
	row, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	runs := intFromMeta(row["runs"])
	if runs <= 0 {
		return nil
	}
	return &ResumesBlocked{Runs: runs, Seat: stringFromMeta(row["seat"]), Kind: stringFromMeta(row["kind"]),
		Since: instant(row["since"])}
}

// SortNodeStatusRecords orders records by node, the order every listing of
// them answers in.
func SortNodeStatusRecords(records []NodeStatusRecord) {
	slices.SortFunc(records, func(a, b NodeStatusRecord) int { return cmp.Compare(a.Node, b.Node) })
}

// LiveNodeStatuses is the records readers count, by node: each one whose node
// holds its presence now AT THE EPOCH the record was written under, presence
// being [Backend.ListLive] of [ClassNode].
//
// THE ONE FILTER, for every reader, as [LiveMCPListings] is for the listings:
// a node that died, drained or restarted stops counting the moment its
// presence lapses or moves to a new epoch, and a reader that filtered on the
// node alone would draw a restarted node's previous incarnation, its sit-outs
// and its failures, until the new one wrote over it. A live node with no
// record counted is absent from the answer: a node not saying, never one with
// nothing to say.
func LiveNodeStatuses(records []NodeStatusRecord, presence []Lease) map[string]NodeStatusRecord {
	live := make(map[string]int64, len(presence))
	for _, lease := range presence {
		if node, ok := NodeID(lease.Resource); ok {
			live[node] = lease.Epoch
		}
	}
	out := make(map[string]NodeStatusRecord, len(records))
	for _, r := range records {
		if epoch, ok := live[r.Node]; ok && epoch == r.Epoch {
			out[r.Node] = r
		}
	}
	return out
}

// LiveNodeStatusesKept is [LiveNodeStatuses] for a reader that judges the fleet
// over and over, an alarm evaluation above all: last is what it counted on its
// previous read, and a live node whose record is not counted now keeps the
// record last holds for it while its presence stands at the epoch that record
// was written under. A live node whose record is not counted is a node not
// saying, never one whose rows went away; a node whose presence is gone or
// moved to a new epoch keeps nothing (the package doc's "A live node not
// saying keeps what it said").
func LiveNodeStatusesKept(records []NodeStatusRecord, presence []Lease,
	last map[string]NodeStatusRecord) map[string]NodeStatusRecord {
	out := LiveNodeStatuses(records, presence)
	for _, lease := range presence {
		node, ok := NodeID(lease.Resource)
		if !ok {
			continue
		}
		if _, counted := out[node]; counted {
			continue
		}
		if kept, ok := last[node]; ok && kept.Epoch == lease.Epoch {
			out[node] = kept
		}
	}
	return out
}

// ModelStatus is one configured model entry, as ONE node holds it when it
// writes its status record.
//
// THE NODE'S OWN VIEW, never the fleet's: the sign-in route is what THIS node
// resolves (a variable may be set in one node's environment and not
// another's), and the sit-out, the last answer and the last failure are this
// node's memory of its own calls. The reader joins the rows across nodes.
type ModelStatus struct {
	// Key is the entry's key in `providers.llm`.
	Key string

	// Plan is the first [ModelPlanChars] hex characters of the entry's
	// sign-in identity, and "" when nothing signs it in. A PREFIX AND
	// NEVER THE WHOLE: it is enough for a reader to say "these entries
	// share one sign-in", which is all a reader of the record needs, and the
	// whole identity is a credential's fingerprint nothing publishes.
	Plan string

	// SignIn is the route this node resolves the entry's sign-in through,
	// in harness's words (token, credentials, api-key, env, inherit-env,
	// environment, none), and Resolves whether its credential resolved
	// here.
	SignIn   string
	Resolves bool

	// SittingOut is the window the entry sits out on this node, nil when
	// it sits out none.
	SittingOut *ModelSitOut

	// LastAnswer is when the entry's sign-in last answered a call on this
	// node, zero when it has not since this process started: the writer's
	// clock, shown only, never judged. AnsweredAgo is how long before the
	// row was built that was, which a reader judges ([ModelStatus.AnswerAge]).
	LastAnswer  time.Time
	AnsweredAgo time.Duration

	// LastFailure is the latest failure of the entry's sign-in on this
	// node, nil when there is none.
	LastFailure *ModelFailure

	// Parked is the seats THIS node holds parked on a chain naming the
	// entry, by agent id as MCP rows name seats (ADR-0013). On the wire it is
	// the [MaxModelParkedSeats] longest-waiting of them; ParkedCount is how
	// many there are and ParkedSince when the first of them parked, so a
	// reader says "and N more" and dates the wait without the whole list.
	// ParkedFor is how long that first one had waited when the row was
	// built: what a reader judges the wait by ([ModelStatus.Waited]), since
	// ParkedSince is the writer's clock and only shown.
	Parked      []ParkedSeat
	ParkedCount int
	ParkedSince time.Time
	ParkedFor   time.Duration

	// HostLogin is the entry's harness login on this node's disk, only for an
	// entry that signs in with credential files: nil for every other.
	HostLogin *HostLogin

	// Limits are the windows of the entry's sign-in as this node's calls last
	// heard the vendor report them, at most [MaxModelLimits].
	Limits []ModelLimit

	// Homes are the seat jobs whose last piece of work on an LLM fleet this
	// node gave the entry, the most recent first, as many as the row holds
	// beside its other parts and Running ([fitFleetWork]).
	Homes []FleetHome

	// Running are the seat jobs and helpers with work in flight on the entry
	// on this node now, the longest running first, as many as the row holds
	// beside its other parts: what it serves. Fleet is empty for pinned work.
	Running []FleetRunning

	// HomesCount and RunningCount are how many homes and how much work in
	// flight the row's writer had where its lists name fewer, zero where they
	// name every one: a reader under-reports past the lists, and knows by how
	// much. A writer's own count is kept where it is the larger.
	HomesCount, RunningCount int

	// StoredAt is when the node status bucket took the row, on its own
	// clock, zero on a row this node built from its memory. Not on the wire.
	StoredAt Stored[InNodeStatus]
}

// SitOutLeft is what is left of the row's window by now, zero where it sits
// none out: [ModelSitOut.Left] less the row's age on the node status
// bucket's clock (ADR-0210). The writer built Left before the bucket stamped
// the row, so the end is late by at most that write, never early, and no
// node's clock enters. A row this node built, unstamped, has all of Left.
func (m ModelStatus) SitOutLeft(now StoreNow[InNodeStatus]) time.Duration {
	if m.SittingOut == nil {
		return 0
	}
	return max(m.StoredAt.Until(now, m.SittingOut.Left), 0)
}

// Waited is how long the row's first parked seat has waited by now, false
// where none is parked: [ModelStatus.ParkedFor] plus the row's age on the
// node status bucket's clock, short by the write's latency, never long.
func (m ModelStatus) Waited(now StoreNow[InNodeStatus]) (time.Duration, bool) {
	if len(m.Parked) == 0 && m.ParkedCount == 0 {
		return 0, false
	}
	return m.ParkedFor + m.StoredAt.Age(now), true
}

// AnswerAge is how long before now the row's last answer was, false where it
// has none: [ModelStatus.AnsweredAgo] plus the row's age on the node status
// bucket's clock (ADR-0210), short by at most the write, so an answer reads
// younger than it was, never older. A row this node built, unstamped, keeps
// the span it was built with.
func (m ModelStatus) AnswerAge(now StoreNow[InNodeStatus]) (time.Duration, bool) {
	if m.LastAnswer.IsZero() {
		return 0, false
	}
	return m.AnsweredAgo + m.StoredAt.Age(now), true
}

// FailureAge is how long before now the row's last failure was, false where
// it has none, judged as [ModelStatus.AnswerAge] is.
func (m ModelStatus) FailureAge(now StoreNow[InNodeStatus]) (time.Duration, bool) {
	if m.LastFailure == nil {
		return 0, false
	}
	return m.LastFailure.Ago + m.StoredAt.Age(now), true
}

// LimitAge is how long before now the row's reading l was heard, judged as
// [ModelStatus.AnswerAge] is: a reading goes stale late, never early.
func (m ModelStatus) LimitAge(l ModelLimit, now StoreNow[InNodeStatus]) time.Duration {
	return l.SeenAgo + m.StoredAt.Age(now)
}

// LimitLeft is what is left of the row's window l by now, false where nobody
// said when it turns over: [ModelLimit.ResetsIn] less the row's age on the
// node status bucket's clock, long by at most the write, so a window turns
// over late, never early.
func (m ModelStatus) LimitLeft(l ModelLimit, now StoreNow[InNodeStatus]) (time.Duration, bool) {
	if l.ResetsIn == nil {
		return 0, false
	}
	return max(m.StoredAt.Until(now, *l.ResetsIn), 0), true
}

// HomeAge is how long before now the row's home h was taken, judged as
// [ModelStatus.AnswerAge] is.
func (m ModelStatus) HomeAge(h FleetHome, now StoreNow[InNodeStatus]) time.Duration {
	return h.Ago + m.StoredAt.Age(now)
}

// RunningAge is how long before now the row's work in flight r started,
// judged as [ModelStatus.AnswerAge] is.
func (m ModelStatus) RunningAge(r FleetRunning, now StoreNow[InNodeStatus]) time.Duration {
	return r.Ago + m.StoredAt.Age(now)
}

// SignInRefused reports whether a refusal failed long ago stands over the
// newest answer, answered long ago (answers false for none): the one order
// the Models page, the Fleets view and the model alarms read, on spans no
// node's clock enters. A TIE READS REFUSED: each age is short by at most its
// row's write and a millisecond of rounding, so the order can flip only for
// events closer than that, and a sign-in that may be refused is shown so.
func SignInRefused(failed, answered time.Duration, answers bool) bool {
	return !answers || failed <= answered
}

// FleetRunning is one job's work in flight on an entry: the fleet that gave
// it the work (none when pinned), the seat's handle or the helper, the job,
// and since when. Since is the writer's clock, shown only, never judged; Ago
// is how long before the row was built that was ([ModelStatus.RunningAge]).
type FleetRunning struct {
	Fleet, Subject, Job string
	Since               time.Time
	Ago                 time.Duration
}

// FleetHome is one seat job's home on an LLM fleet: the fleet, the seat's
// handle (or a helper's name), the job, and when the entry took its work.
// At is the writer's clock, shown only, never judged; Ago is how long before
// the row was built that was, which a reader judges ([ModelStatus.HomeAge]).
type FleetHome struct {
	Fleet, Subject, Job string
	At                  time.Time
	Ago                 time.Duration
}

// MaxFleetHomeNameBytes bounds a home's fleet, subject and job on the wire:
// 64, past a fleet key (63) and a seat's handle.
const MaxFleetHomeNameBytes = 64

// ModelLimit is one of a sign-in's limit windows on the wire, in harness's
// words (llm.LimitReading), with when a call last heard it.
type ModelLimit struct {
	Window string
	Hours  int
	Model  string
	State  string
	Used   *float64
	// ResetsAt is the vendor's reset as the writer heard it and Seen when a
	// call heard it on the writer's clock: shown only, never judged.
	ResetsAt, Seen time.Time
	// SeenAgo is how long before the row was built the reading was heard,
	// and ResetsIn what was left of the window then, nil where the vendor
	// named no reset: what a reader judges ([ModelStatus.LimitAge],
	// [ModelStatus.LimitLeft]).
	SeenAgo  time.Duration
	ResetsIn *time.Duration
	// Read is a reading from the plan's own read, dated when it was made:
	// the only kind that may end a sit-out.
	Read bool
}

// MaxModelLimits bounds the windows a model row carries: every one a sign-in
// keeps (harness.MaxLimits).
const MaxModelLimits = 8

// MaxModelLimitModelBytes bounds the models a window is of ("opus") on the wire.
const MaxModelLimitModelBytes = 32

// ModelSitOut is a sit-out window on the wire.
type ModelSitOut struct {
	// Until is when the entry is tried again, ResetsAt when the vendor said
	// the limit lifts (zero where it named no instant), and Since the
	// report that opened the window: the writer's instants, shown and never
	// judged off its node ([ModelStatus.SitOutLeft] is).
	Until, ResetsAt, Since time.Time

	// Left is how long the window had left when the row was built, zero or
	// less for none.
	Left time.Duration

	// Window is which of the vendor's limits it is, in harness's words
	// (session, weekly, model, unknown), and Of the models a model's own is of,
	// as the vendor names them ([ModelLimit.Model]); "" where its report named
	// none.
	Window, Of string

	// Said is the head of the vendor's own sentence, bounded to
	// [MaxModelSaidBytes].
	Said string
}

// ModelFailure is a failure on the wire: its llm kind (auth, rate_limit,
// timeout, server, fatal), when, and the head of what the harness said, bounded to
// [MaxModelSaidBytes]. At is the writer's clock, shown only, never judged;
// Ago is how long before the row was built it failed ([ModelStatus.FailureAge]).
type ModelFailure struct {
	Kind string
	At   time.Time
	Ago  time.Duration
	Said string
}

// ParkedSeat is one seat parked on a chain naming an entry, since when.
type ParkedSeat struct {
	Seat  uuid.UUID
	Since time.Time
}

// HostLoginState is a harness login's state as its own status command reports it.
type HostLoginState string

const (
	// HostSignedIn is a status command that exited 0.
	HostSignedIn HostLoginState = "signed_in"
	// HostSignedOut is one that exited 1, the harnesses' own "not logged in".
	HostSignedOut HostLoginState = "signed_out"
	// HostLoginUnknown is anything else: the command could not run, timed
	// out, or exited with a code that is no answer.
	HostLoginUnknown HostLoginState = "unknown"
)

// Valid reports whether the state is one this build names.
func (s HostLoginState) Valid() bool {
	switch s {
	case HostSignedIn, HostSignedOut, HostLoginUnknown:
		return true
	}
	return false
}

// HostLogin is an entry's harness login on one node's disk.
type HostLogin struct {
	State HostLoginState

	// Method is how it signed in, as the harness says (claude.ai, console,
	// chatgpt), and Account the account it names, bounded to
	// [MaxModelAccountBytes]. Either may be empty: not every harness says.
	Method, Account string

	// Detail is why the state is unknown, bounded to [MaxModelSaidBytes].
	Detail string

	// CheckedAt is when the status command last ran.
	CheckedAt time.Time
}

// RunnerState is whether one executor cell can start a box on a node.
type RunnerState string

const (
	// RunnerReady is a cell whose probe passed.
	RunnerReady RunnerState = "ready"
	// RunnerNotReady is a declared cell whose probe failed.
	RunnerNotReady RunnerState = "not_ready"
	// RunnerUnconfigured is a cell `providers.sandbox` does not declare.
	RunnerUnconfigured RunnerState = "unconfigured"
)

// Valid reports whether the state is one this build names.
func (s RunnerState) Valid() bool {
	switch s {
	case RunnerReady, RunnerNotReady, RunnerUnconfigured:
		return true
	}
	return false
}

// RunnerStatus is each executor cell's readiness on one node.
type RunnerStatus struct {
	Direct, Container, Kubernetes RunnerCell
}

// RunnerCell is one cell's probe result: its state, what the probe found, and
// for a cell that is not ready the one thing to do about it. Detail and Fix
// are bounded to [MaxModelSaidBytes].
type RunnerCell struct {
	State     RunnerState
	Detail    string
	Fix       string
	CheckedAt time.Time
}

// ModelPlanChars is how much of a sign-in identity a status record carries: twelve
// hex characters, 48 bits, which tells a company's handful of sign-ins apart
// and reverses to nothing.
const ModelPlanChars = 12

// MaxModelSaidBytes bounds the text a model row or a runner cell carries: the
// vendor's sentence behind a sit-out or a failure, a login's detail, a probe's
// finding and its fix.
//
// 240, because the useful part is the head: "You've hit your session limit ·
// resets 4:30pm (America/Vancouver)" is 66 bytes, a harness's auth refusal is a
// line, and a probe's fix is one sentence. A row carries text only while a
// failure or a sit-out stands, so the bound costs a healthy entry nothing on a
// record rewritten every [ReconcileInterval]; the whole sentence is in the node's
// own `harness_limit_reported` line.
const MaxModelSaidBytes = 240

// MaxModelParkedSeats bounds the parked seats a model row names on the wire:
// EIGHT, the longest-waiting first. A row's size must not grow with the
// company: every seat of a hundred-seat company parked on one plan would put
// a hundred ids on a record rewritten every [ReconcileInterval]. Eight is what a
// person reads before "and N more", and the count and the earliest instant
// travel whole beside them.
const MaxModelParkedSeats = 8

// MaxModelAccountBytes bounds a host login's account (an email or an org
// name): 120 bytes, past any real address, so a harness that printed something
// else there cannot grow the record.
const MaxModelAccountBytes = 120

// MCPServerStatus is one configured MCP server, as ONE node runs it when it
// writes its status record.
//
// AGGREGATED PER SERVER, NOT PER CHILD. A per-role server is a template with
// one child per seat this node holds, and a row per child would put a
// company's seat count times its per-role servers on a record every node
// rewrites — to answer a question ("is the jira server working on this
// node?") the counts answer as well.
type MCPServerStatus struct {
	// Server is the config's own name for it — `mcp_servers[].name`, never
	// a per-seat instance name, since the row stands for every instance.
	Server string

	// Shared is true for the one company-wide child, false for a per-role
	// template.
	Shared bool

	// Started is how many instances are serving: started, listed their
	// tools, and still up as of this record. A child that died since is not
	// counted here but under Failed until its bridge has brought it back.
	Started int

	// Failed is how many are not: a child that would not start or list
	// its tools, one that died after starting and is being restarted, a
	// config that did not resolve into a launchable spec, and a seat's
	// child whose credential resolves to nothing that nothing will mint,
	// or that the integration minting it cannot mint until a person acts.
	Failed int

	// Waiting is how many this node holds back UNSTARTED, and on purpose:
	// a seat's child whose credential a provisioning pass mints for it and
	// has not sealed yet, where nothing that pass last reported stops it.
	// Neither started nor failed, because nothing is wrong — it starts
	// once the seal reaches the node — and counting it with either would
	// tell the person reading it the opposite of that.
	Waiting int

	// Tools is how many tools one started instance serves — the largest,
	// where the instances of one template disagree.
	Tools int

	// Error is ONE failed instance's reason, and ErrorSeat its seat's agent
	// id (uuid.Nil for a shared server). One, for the size argument above:
	// the instance DownSince dates, the longest down (ties to the lower agent
	// id), so reason, seat, class and outage start are one instance's facts
	// and equal failures publish the same row.
	//
	// The id, not the handle: a peer reads this row against its OWN org and
	// resolves the id (derived from the handle, ADR-0013) itself.
	Error     string
	ErrorSeat uuid.UUID

	// ErrorClass is why that instance failed, in internal/mcp's FailureClass
	// words (kept a string here, as a record carries it, for a reader to
	// judge), "" where no class fits.
	ErrorClass string

	// DownSince is when the longest-failed instance on this node stopped
	// serving, or first failed to start; zero when none has failed. What an
	// alarm measures a server's outage against, and the same instant in
	// every record written during one outage, so a record carrying the same
	// facts is the same bytes and its writer does not write it again.
	DownSince time.Time

	// Restarts is how many times this node brought the server's instances
	// back since each was started from its spec, summed over them: a count
	// that climbs while the server stays up is a server that flaps.
	Restarts int

	// Wait is ONE waiting instance's sentence (the variables it waits for
	// and the integration that mints them), and WaitSeat its seat: the one
	// WaitingSince dates, chosen and bounded as Error and ErrorSeat are.
	Wait     string
	WaitSeat uuid.UUID

	// WaitingSince is when the longest-waiting instance on this node was
	// first held back for its credential; zero when none waits. What an alarm
	// measures a wait against, kept across the passes that hold it back
	// again, as DownSince is across retries.
	WaitingSince time.Time

	// Unlisted are the entry's tool_annotations keys that NO instance this
	// node started lists a tool for, sorted. Such a key overrides nothing
	// here. Only the row can say it: one instance's listing is not the
	// server's, because a per-role child serves what its seat's credentials
	// reach, and a key one seat's child lacks may be exactly right for the
	// next one's. Across nodes the same intersection is the status answer's.
	//
	// Whole keys: one cut short would name a tool nobody wrote. All of them
	// but past what the row holds ([MaxNodeStatusRowBytes]), then the first
	// by sort, UnlistedCount saying how many in all (zero where whole), so
	// an intersection across nodes under-reports, never names one listed.
	Unlisted      []string
	UnlistedCount int

	// Refused are tools an instance on this node lists that are not offered
	// for their name: one no model can be handed (characters, length) or one
	// a built-in holds. Shadowed are tools another server's tool of the same
	// name is offered in place of, each with that server's configured name.
	// Each over every instance, once per tool and reason (or server), sorted
	// by tool, at most [MaxMCPToolNotes] of them; RefusedCount and
	// ShadowedCount are how many there are in all, the ones listed included.
	//
	// BOUNDED, unlike Unlisted: these are bounded by what the server lists,
	// not by the entry, and a server with a long prefix can refuse every
	// tool it has. The count still says how many.
	Refused       []MCPToolRefusal
	RefusedCount  int
	Shadowed      []MCPToolShadow
	ShadowedCount int
}

// MCPToolRefusal is one tool not offered for its name, by the name it would
// have been filed under, and the reason (internal/mcp's NameRefusal: kept a
// string here, as a record carries it, for a reader to judge).
type MCPToolRefusal struct {
	Tool   string
	Reason string
}

// MCPToolShadow is one tool another server's tool of the same name is offered
// in place of, and that server's configured name.
type MCPToolShadow struct {
	Tool string
	By   string
}

// connectionServer parts a connection's name from its server's. The name of a
// server in `mcp_servers` never holds it.
const connectionServer = "/"

// ConnectionServer is what a node runs the server under that an installed app
// names for the agents of a connection.
func ConnectionServer(connection, server string) string {
	return connection + connectionServer + server
}

// Connection is the connection the server is of ([ConnectionServer]), and false
// for one of the company's own `mcp_servers`.
func (m MCPServerStatus) Connection() (string, bool) {
	name, _, of := strings.Cut(m.Server, connectionServer)
	return name, of
}

// MaxMCPToolNotes bounds [MCPServerStatus.Refused] and
// [MCPServerStatus.Shadowed] on the wire: EIGHT, the first by tool name, as a
// model row names its parked seats ([MaxModelParkedSeats]). What a person
// reads before "and N more", and what a record rewritten every
// [ReconcileInterval] can carry for each server however many tools it
// refuses; the counts travel whole beside them.
const MaxMCPToolNotes = 8

// MaxMCPToolNameBytes bounds a tool's name on the wire: 128 bytes, the
// longest name the MCP specification says a server's tool should have, so a
// name any conforming server lists travels whole and one that is not cannot
// grow the record.
const MaxMCPToolNameBytes = 128

// MaxMCPErrorBytes bounds [MCPServerStatus.Error] and [MCPServerStatus.Wait]
// on the wire.
//
// A start failure's text is a handshake error or a child's last stderr line,
// useful at its head ("command not found", "401"). The engine's own sentence
// for a held-back server is useful whole: the variable, then each remedy, the
// last naming the key to declare optional. Those run about 300 bytes (the
// tools guide's `NPM_CONFIG_REGISTRY` case) to 380 (a per-role child awaiting
// its token), which 240 cut short; 512 carries both. Only a failed or
// waiting row has text, so a healthy row pays nothing; the full text is in the
// node's log (`mcp_server_failed`, `mcp_server_credential_missing`).
const MaxMCPErrorBytes = 512

// meta is one MCP row on the wire, filed under its server's name. Every
// optional part is OMITTED when unset, so a healthy server's row is its
// counts.
func (m MCPServerStatus) meta() map[string]any {
	row := map[string]any{
		"shared":  m.Shared,
		"started": m.Started,
		"failed":  m.Failed,
		"tools":   m.Tools,
	}
	if m.Error != "" {
		row["error"] = fitWithin(m.Error, MaxMCPErrorBytes)
	}
	if m.ErrorSeat != uuid.Nil {
		row["error_seat"] = m.ErrorSeat.String()
	}
	// OMITTED WHEN UNSET, which is every healthy row: absent reads
	// as no class, no outage and no restart.
	if m.ErrorClass != "" {
		row["error_class"] = fitWithin(m.ErrorClass, MaxMCPToolNameBytes)
	}
	if !m.DownSince.IsZero() {
		row["down_since"] = m.DownSince.UTC().Format(time.RFC3339)
	}
	if m.Restarts > 0 {
		row["restarts"] = m.Restarts
	}
	// OMITTED WHEN NOTHING WAITS, which is every row but a
	// seat's during provisioning: absent reads as zero.
	if m.Waiting > 0 {
		row["waiting"] = m.Waiting
	}
	if m.Wait != "" {
		row["wait"] = fitWithin(m.Wait, MaxMCPErrorBytes)
	}
	if m.WaitSeat != uuid.Nil {
		row["wait_seat"] = m.WaitSeat.String()
	}
	if !m.WaitingSince.IsZero() {
		row["waiting_since"] = m.WaitingSince.UTC().Format(time.RFC3339)
	}
	// OMITTED WHEN NOTHING IS REFUSED OR SHADOWED, which is every
	// row of a company whose names are in order.
	if m.RefusedCount > 0 {
		notes := make([]map[string]any, 0, min(len(m.Refused), MaxMCPToolNotes))
		for _, r := range m.Refused[:min(len(m.Refused), MaxMCPToolNotes)] {
			notes = append(notes, map[string]any{
				"tool":   fitWithin(r.Tool, MaxMCPToolNameBytes),
				"reason": fitWithin(r.Reason, MaxMCPToolNameBytes),
			})
		}
		row["refused"], row["refused_count"] = notes, m.RefusedCount
	}
	if m.ShadowedCount > 0 {
		notes := make([]map[string]any, 0, min(len(m.Shadowed), MaxMCPToolNotes))
		for _, s := range m.Shadowed[:min(len(m.Shadowed), MaxMCPToolNotes)] {
			notes = append(notes, map[string]any{
				"tool": fitWithin(s.Tool, MaxMCPToolNameBytes),
				"by":   fitWithin(s.By, MaxMCPToolNameBytes),
			})
		}
		row["shadowed"], row["shadowed_count"] = notes, m.ShadowedCount
	}
	if len(m.Unlisted) > 0 {
		fitUnlisted(row, m.Unlisted)
	}
	return row
}

// fitUnlisted sets a row's unlisted keys LAST, after every other part: each
// whole, sorted, as many as fit [MaxNodeStatusRowBytes] beside the rest with
// the epoch at its widest, and their count where not all do.
func fitUnlisted(row map[string]any, keys []string) {
	keys = slices.Sorted(slices.Values(keys))
	row["epoch"], row["unlisted"], row["unlisted_count"] = int64(math.MaxInt64), []string{}, len(keys)
	size, kept := len(mustMarshal(row)), 0
	for _, key := range keys {
		grows := jsonTextBytes(key) + len(`""`) + min(kept, 1)
		if size+grows > MaxNodeStatusRowBytes {
			break
		}
		size, kept = size+grows, kept+1
	}
	delete(row, "epoch")
	row["unlisted"] = keys[:kept]
	if kept == len(keys) {
		delete(row, "unlisted_count")
	}
}

// mustMarshal is a row's JSON, which a map of strings, numbers and lists
// always has.
func mustMarshal(row map[string]any) []byte {
	raw, _ := json.Marshal(row)
	return raw
}

// meta is one model row on the wire, filed under its entry's key. Every
// optional part is OMITTED when unset, so a healthy entry's row is its plan
// and its route.
func (m ModelStatus) meta() map[string]any {
	row := map[string]any{"sign_in": fitWithin(m.SignIn, MaxModelWordBytes), "resolves": m.Resolves}
	if m.Plan != "" {
		row["plan"] = fitBytes(m.Plan, ModelPlanChars)
	}
	if o := m.SittingOut; o != nil {
		sit := map[string]any{
			"until":  stamp(o.Until),
			"since":  stamp(o.Since),
			"left":   millisUp(o.Left),
			"window": fitWithin(o.Window, MaxModelWordBytes),
			"said":   fitWithin(o.Said, MaxModelSaidBytes),
		}
		if !o.ResetsAt.IsZero() {
			sit["resets_at"] = stamp(o.ResetsAt)
		}
		if o.Of != "" {
			sit["of"] = fitBytes(o.Of, MaxModelLimitModelBytes)
		}
		row["sitting_out"] = sit
	}
	if !m.LastAnswer.IsZero() {
		row["last_answer"] = stamp(m.LastAnswer)
		row["answered_ago"] = millisDown(m.AnsweredAgo)
	}
	if f := m.LastFailure; f != nil {
		row["last_failure"] = map[string]any{
			"kind": fitWithin(f.Kind, MaxModelWordBytes), "at": stamp(f.At),
			"failed_ago": millisDown(f.Ago), "said": fitWithin(f.Said, MaxModelSaidBytes),
		}
	}
	if len(m.Parked) > 0 {
		named := slices.Clone(m.Parked)
		slices.SortFunc(named, func(a, b ParkedSeat) int {
			if c := a.Since.Compare(b.Since); c != 0 {
				return c
			}
			return strings.Compare(a.Seat.String(), b.Seat.String())
		})
		count, since := max(m.ParkedCount, len(named)), named[0].Since
		if !m.ParkedSince.IsZero() && m.ParkedSince.Before(since) {
			since = m.ParkedSince
		}
		named = named[:min(len(named), MaxModelParkedSeats)]
		parked := make([]map[string]any, len(named))
		for i, p := range named {
			parked[i] = map[string]any{"seat": p.Seat.String(), "since": stamp(p.Since)}
		}
		row["parked"] = parked
		row["parked_count"] = count
		row["parked_since"] = stamp(since)
		row["parked_for"] = millisDown(m.ParkedFor)
	}
	if h := m.HostLogin; h != nil {
		login := map[string]any{"state": fitWithin(string(h.State), MaxModelWordBytes),
			"checked_at": stamp(h.CheckedAt)}
		if h.Method != "" {
			login["method"] = fitWithin(h.Method, MaxModelSaidBytes)
		}
		if h.Account != "" {
			login["account"] = fitWithin(h.Account, MaxModelAccountBytes)
		}
		if h.Detail != "" {
			login["detail"] = fitWithin(h.Detail, MaxModelSaidBytes)
		}
		row["host_login"] = login
	}
	if len(m.Limits) > 0 {
		limits := make([]map[string]any, 0, min(len(m.Limits), MaxModelLimits))
		for _, l := range m.Limits[:min(len(m.Limits), MaxModelLimits)] {
			limits = append(limits, l.meta())
		}
		row["limits"] = limits
	}
	var running, homes []map[string]any
	for _, r := range m.Running {
		running = append(running, map[string]any{
			"fleet":     textcut.Bytes(r.Fleet, MaxFleetHomeNameBytes),
			"subject":   textcut.Bytes(r.Subject, MaxFleetHomeNameBytes),
			"job":       textcut.Bytes(r.Job, MaxFleetHomeNameBytes),
			"since":     stamp(r.Since),
			"since_ago": millisDown(r.Ago),
		})
	}
	named := slices.Clone(m.Homes)
	slices.SortStableFunc(named, func(a, b FleetHome) int { return b.At.Compare(a.At) })
	for _, h := range named {
		homes = append(homes, map[string]any{
			"fleet":    textcut.Bytes(h.Fleet, MaxFleetHomeNameBytes),
			"subject":  textcut.Bytes(h.Subject, MaxFleetHomeNameBytes),
			"job":      textcut.Bytes(h.Job, MaxFleetHomeNameBytes),
			"at":       stamp(h.At),
			"home_ago": millisDown(h.Ago),
		})
	}
	fitFleetWork(row, fleetList{"running", running, max(m.RunningCount, len(m.Running))},
		fleetList{"homes", homes, max(m.HomesCount, len(m.Homes))})
	return row
}

// fleetList is one of a model row's fleet work lists on the wire, and how
// many its writer had.
type fleetList struct {
	key   string
	items []map[string]any
	whole int
}

// fitFleetWork sets a model row's fleet work LAST, after every other part:
// its work in flight, then its homes, each in its order, as many of each as
// fit [MaxNodeStatusRowBytes] beside the rest with the epoch at its widest, and
// each list's whole count where it names fewer. Each list is fitted beside
// the counts of the lists after it, the least a list with work takes (an
// entry is longer than any count), so one that then names nothing still has
// room for its count, and beside its own only where it is not kept whole.
// The row's bytes are the only bound: at their widest the lists take 25 KB,
// so a count cap could not hold the row, and one below what fits would only
// drop work a reader could have had, uncounted.
func fitFleetWork(row map[string]any, lists ...fleetList) {
	row["epoch"] = int64(math.MaxInt64)
	for _, list := range lists {
		if list.whole > 0 {
			row[list.key+"_count"] = list.whole
		}
	}
	for _, list := range lists {
		if list.whole == 0 {
			continue
		}
		row[list.key] = []map[string]any{}
		delete(row, list.key+"_count")
		kept := fitted(len(mustMarshal(row)), list.items)
		if kept < list.whole {
			row[list.key+"_count"] = list.whole
			kept = fitted(len(mustMarshal(row)), list.items)
		}
		row[list.key] = list.items[:kept]
		if kept == 0 {
			delete(row, list.key)
		}
	}
	delete(row, "epoch")
}

// fitted is how many of items, in order, a row of size bytes holding their
// list empty takes within [MaxNodeStatusRowBytes].
func fitted(size int, items []map[string]any) int {
	for kept, item := range items {
		if size += len(mustMarshal(item)) + min(kept, 1); size > MaxNodeStatusRowBytes {
			return kept
		}
	}
	return len(items)
}

// meta is one limit window on the wire, its unsaid parts omitted.
func (l ModelLimit) meta() map[string]any {
	out := map[string]any{"window": fitWithin(l.Window, MaxModelWordBytes),
		"state": fitWithin(l.State, MaxModelWordBytes), "seen": stamp(l.Seen),
		"seen_ago": millisDown(l.SeenAgo)}
	if l.Hours > 0 {
		out["hours"] = l.Hours
	}
	if l.Model != "" {
		out["model"] = fitBytes(l.Model, MaxModelLimitModelBytes)
	}
	if l.Used != nil {
		out["used"] = *l.Used
	}
	if !l.ResetsAt.IsZero() {
		out["resets_at"] = stamp(l.ResetsAt)
		if l.ResetsIn != nil {
			out["resets_in"] = millisUp(max(*l.ResetsIn, 0))
		}
	}
	if l.Read {
		out["read"] = true
	}
	return out
}

// meta is one runner cell on the wire.
func (c RunnerCell) meta() map[string]any {
	cell := map[string]any{"state": fitWithin(string(c.State), MaxModelWordBytes),
		"checked_at": stamp(c.CheckedAt)}
	if c.Detail != "" {
		cell["detail"] = fitWithin(c.Detail, MaxModelSaidBytes)
	}
	if c.Fix != "" {
		cell["fix"] = fitWithin(c.Fix, MaxModelSaidBytes)
	}
	return cell
}

// millisUp is d on the wire in whole milliseconds, rounded up: a window's
// time left read back is never shorter than its writer's.
func millisUp(d time.Duration) int64 {
	ms := int64(d / time.Millisecond)
	if d%time.Millisecond > 0 {
		ms++
	}
	return ms
}

// millisDown is d on the wire in whole milliseconds, rounded down: an age
// read back is never longer than its writer's, so it ages late, never early.
func millisDown(d time.Duration) int64 {
	ms := int64(d / time.Millisecond)
	if d%time.Millisecond < 0 {
		ms--
	}
	return ms
}

// millis reads a span in milliseconds back, held to what a Duration holds.
func millis(v any) time.Duration {
	ms, _ := int64FromMeta(v)
	const most = math.MaxInt64 / int64(time.Millisecond)
	return time.Duration(min(max(ms, -most), most)) * time.Millisecond
}

// stamp is an instant on the wire: RFC 3339 in UTC to the nanosecond, so a
// model's last answer and its last failure on two nodes still order the way
// they happened when they land in the same second.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// instant reads [stamp]'s spelling back, zero for anything else.
func instant(v any) time.Time {
	at, err := time.Parse(time.RFC3339Nano, stringFromMeta(v))
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// mcpFromMeta reads one MCP row filed under server.
func mcpFromMeta(server string, row map[string]any) MCPServerStatus {
	m := MCPServerStatus{
		Server:       server,
		Started:      intFromMeta(row["started"]),
		Failed:       intFromMeta(row["failed"]),
		Tools:        intFromMeta(row["tools"]),
		Error:        stringFromMeta(row["error"]),
		ErrorSeat:    seatFromMeta(row["error_seat"]),
		ErrorClass:   stringFromMeta(row["error_class"]),
		DownSince:    instant(row["down_since"]),
		Restarts:     max(intFromMeta(row["restarts"]), 0),
		Waiting:      intFromMeta(row["waiting"]),
		Wait:         stringFromMeta(row["wait"]),
		WaitSeat:     seatFromMeta(row["wait_seat"]),
		Unlisted:     stringsFromMeta(row["unlisted"]),
		WaitingSince: instant(row["waiting_since"]),
	}
	m.Shared, _ = row["shared"].(bool)
	for _, n := range listFromMeta(row["refused"]) {
		if note, ok := n.(map[string]any); ok && stringFromMeta(note["tool"]) != "" {
			m.Refused = append(m.Refused, MCPToolRefusal{
				Tool: stringFromMeta(note["tool"]), Reason: stringFromMeta(note["reason"]),
			})
		}
	}
	for _, n := range listFromMeta(row["shadowed"]) {
		if note, ok := n.(map[string]any); ok && stringFromMeta(note["tool"]) != "" {
			m.Shadowed = append(m.Shadowed, MCPToolShadow{
				Tool: stringFromMeta(note["tool"]), By: stringFromMeta(note["by"]),
			})
		}
	}
	// A COUNT IS AT LEAST WHAT IT LISTS, whatever a peer wrote.
	m.RefusedCount = max(intFromMeta(row["refused_count"]), len(m.Refused))
	m.ShadowedCount = max(intFromMeta(row["shadowed_count"]), len(m.Shadowed))
	if count := intFromMeta(row["unlisted_count"]); count > len(m.Unlisted) {
		m.UnlistedCount = count
	}
	return m
}

// modelFromMeta reads one model row filed under key.
func modelFromMeta(key string, row map[string]any) ModelStatus {
	m := ModelStatus{
		Key:         key,
		Plan:        stringFromMeta(row["plan"]),
		SignIn:      stringFromMeta(row["sign_in"]),
		LastAnswer:  instant(row["last_answer"]),
		AnsweredAgo: millis(row["answered_ago"]),
	}
	m.Resolves, _ = row["resolves"].(bool)
	if sit, ok := row["sitting_out"].(map[string]any); ok {
		m.SittingOut = &ModelSitOut{
			Until:    instant(sit["until"]),
			ResetsAt: instant(sit["resets_at"]),
			Since:    instant(sit["since"]),
			Left:     millis(sit["left"]),
			Window:   stringFromMeta(sit["window"]),
			Of:       stringFromMeta(sit["of"]),
			Said:     stringFromMeta(sit["said"]),
		}
	}
	if f, ok := row["last_failure"].(map[string]any); ok {
		m.LastFailure = &ModelFailure{
			Kind: stringFromMeta(f["kind"]),
			At:   instant(f["at"]),
			Ago:  millis(f["failed_ago"]),
			Said: stringFromMeta(f["said"]),
		}
	}
	m.ParkedCount = intFromMeta(row["parked_count"])
	m.ParkedSince = instant(row["parked_since"])
	m.ParkedFor = millis(row["parked_for"])
	for _, p := range listFromMeta(row["parked"]) {
		seat, ok := p.(map[string]any)
		if !ok {
			continue
		}
		// A row naming no seat is a park nobody can be told about, and
		// is dropped for [seatFromMeta]'s reason.
		if id := seatFromMeta(seat["seat"]); id != uuid.Nil {
			m.Parked = append(m.Parked, ParkedSeat{Seat: id, Since: instant(seat["since"])})
		}
	}
	if h, ok := row["host_login"].(map[string]any); ok {
		m.HostLogin = &HostLogin{
			State:     HostLoginState(stringFromMeta(h["state"])),
			Method:    stringFromMeta(h["method"]),
			Account:   stringFromMeta(h["account"]),
			Detail:    stringFromMeta(h["detail"]),
			CheckedAt: instant(h["checked_at"]),
		}
	}
	for _, v := range listFromMeta(row["limits"]) {
		if l, ok := limitFromMeta(v); ok && len(m.Limits) < MaxModelLimits {
			m.Limits = append(m.Limits, l)
		}
	}
	m.HomesCount, m.RunningCount = intFromMeta(row["homes_count"]), intFromMeta(row["running_count"])
	for _, v := range listFromMeta(row["homes"]) {
		h, ok := v.(map[string]any)
		if !ok {
			continue
		}
		// A home naming no fleet or subject steers no pick, and is dropped.
		home := FleetHome{Fleet: stringFromMeta(h["fleet"]), Subject: stringFromMeta(h["subject"]),
			Job: stringFromMeta(h["job"]), At: instant(h["at"]), Ago: millis(h["home_ago"])}
		if home.Fleet != "" && home.Subject != "" {
			m.Homes = append(m.Homes, home)
		}
	}
	for _, v := range listFromMeta(row["running"]) {
		r, ok := v.(map[string]any)
		if !ok {
			continue
		}
		// Work naming no subject serves nobody, and is dropped.
		running := FleetRunning{Fleet: stringFromMeta(r["fleet"]), Subject: stringFromMeta(r["subject"]),
			Job: stringFromMeta(r["job"]), Since: instant(r["since"]), Ago: millis(r["since_ago"])}
		if running.Subject != "" {
			m.Running = append(m.Running, running)
		}
	}
	return m
}

// limitFromMeta reads one limit window, false for one naming no window or
// state, which a reader could not draw.
func limitFromMeta(v any) (ModelLimit, bool) {
	row, ok := v.(map[string]any)
	if !ok {
		return ModelLimit{}, false
	}
	l := ModelLimit{Window: stringFromMeta(row["window"]), Hours: intFromMeta(row["hours"]),
		Model: stringFromMeta(row["model"]), State: stringFromMeta(row["state"]),
		ResetsAt: instant(row["resets_at"]), Seen: instant(row["seen"]), SeenAgo: millis(row["seen_ago"])}
	l.Read, _ = row["read"].(bool)
	if _, said := row["resets_in"]; said && !l.ResetsAt.IsZero() {
		in := millis(row["resets_in"])
		l.ResetsIn = &in
	}
	if l.Window == "" || l.State == "" {
		return ModelLimit{}, false
	}
	if used, ok := floatFromMeta(row["used"]); ok {
		l.Used = &used
	}
	return l, true
}

// cellFromMeta reads one runner cell; a cell the peer did not send reads with
// an empty state, which [RunnerState.Valid] tells apart from every answer.
func cellFromMeta(v any) RunnerCell {
	cell, ok := v.(map[string]any)
	if !ok {
		return RunnerCell{}
	}
	return RunnerCell{
		State:     RunnerState(stringFromMeta(cell["state"])),
		Detail:    stringFromMeta(cell["detail"]),
		Fix:       stringFromMeta(cell["fix"]),
		CheckedAt: instant(cell["checked_at"]),
	}
}
